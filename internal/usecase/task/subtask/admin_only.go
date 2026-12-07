package subtask

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"time"

	"github.com/ArtemHvozdov/bestieverse.git/internal/config"
	"github.com/ArtemHvozdov/bestieverse.git/internal/domain/entity"
	"github.com/ArtemHvozdov/bestieverse.git/internal/domain/repository"
	"github.com/ArtemHvozdov/bestieverse.git/pkg/formatter"
	"github.com/ArtemHvozdov/bestieverse.git/pkg/logger"
	"github.com/rs/zerolog"
	tele "gopkg.in/telebot.v3"
)

// ImageGenerator generates AI images from a text prompt.
// *openai.Client satisfies this interface.
type ImageGenerator interface {
	GenerateCollage(ctx context.Context, prompt string) ([]byte, error)
}

// maxErrorAnswerRunes caps each answer quoted in the collage error message, so that
// the whole message stays within Telegram's 4096-character limit.
const maxErrorAnswerRunes = 400

// answeredQuestion is one question-answer pair of the collage error message.
type answeredQuestion struct {
	Question string
	Answer   string
}

// TaskFinalizer finalizes a task of a game.
// *finalize.FinalizeRouter satisfies this interface.
type TaskFinalizer interface {
	Finalize(ctx context.Context, game *entity.Game, task *config.Task) error
}

// adminProgressData holds persisted state between questions in task_12.
type adminProgressData struct {
	Answers       map[string]string `json:"answers"`
	QuestionMsgID int               `json:"q_msg_id"`
}

// AdminOnlyHandler manages the admin-only sequential questions subtask (task_12).
// Only the game admin can answer; produces an OpenAI-generated collage upon completion.
type AdminOnlyHandler struct {
	subtaskProgressRepo repository.SubtaskProgressRepository
	taskResponseRepo    repository.TaskResponseRepository
	taskResultRepo      repository.TaskResultRepository
	playerStateRepo     repository.PlayerStateRepository
	openai              ImageGenerator
	sender              Sender
	msgs                *config.Messages
	timings             *config.Timings
	supportURL          string
	finalizer           TaskFinalizer
	log                 zerolog.Logger
}

func NewAdminOnlyHandler(
	subtaskProgressRepo repository.SubtaskProgressRepository,
	taskResponseRepo repository.TaskResponseRepository,
	taskResultRepo repository.TaskResultRepository,
	playerStateRepo repository.PlayerStateRepository,
	openai ImageGenerator,
	sender Sender,
	msgs *config.Messages,
	timings *config.Timings,
	supportURL string,
	finalizer TaskFinalizer,
	log zerolog.Logger,
) *AdminOnlyHandler {
	return &AdminOnlyHandler{
		subtaskProgressRepo: subtaskProgressRepo,
		taskResponseRepo:    taskResponseRepo,
		taskResultRepo:      taskResultRepo,
		playerStateRepo:     playerStateRepo,
		openai:              openai,
		sender:              sender,
		msgs:                msgs,
		timings:             timings,
		supportURL:          supportURL,
		finalizer:           finalizer,
		log:                 log,
	}
}

// HandleRequestAnswer is called when a player presses "Хочу відповісти" on task_12.
// Non-admin players receive a dismissal message and the flow stops.
func (h *AdminOnlyHandler) HandleRequestAnswer(
	ctx context.Context,
	game *entity.Game,
	player *entity.Player,
	task *config.Task,
) error {
	chat := &tele.Chat{ID: game.ChatID}
	mention := formatter.Mention(player.TelegramUserID, player.Username, player.FirstName)

	if player.TelegramUserID != game.AdminUserID {
		text, _ := formatter.RenderTemplate(h.msgs.Task12OnlyAdmin, struct{ Mention string }{mention})
		msg, _ := h.sender.Send(chat, text, formatter.ParseMode)
		if msg != nil {
			deleteAfter(h.sender, msg, h.timings.DeleteMessageDelay)
		}
		return nil
	}

	existing, err := h.taskResponseRepo.GetByPlayerAndTask(ctx, game.ID, player.ID, task.ID)
	if err != nil {
		return fmt.Errorf("subtask.admin_only.HandleRequestAnswer: get response: %w", err)
	}
	if existing != nil {
		text, _ := formatter.RenderTemplate(config.Random(h.msgs.AlreadyAnswered), struct{ Mention string }{mention})
		msg, _ := h.sender.Send(chat, text, formatter.ParseMode)
		if msg != nil {
			deleteAfter(h.sender, msg, h.timings.DeleteMessageDelay)
		}
		return nil
	}

	progress, err := h.subtaskProgressRepo.Get(ctx, game.ID, player.ID, task.ID)
	if err != nil {
		return fmt.Errorf("subtask.admin_only.HandleRequestAnswer: get progress: %w", err)
	}
	if progress == nil {
		emptyData, _ := json.Marshal(adminProgressData{Answers: make(map[string]string)})
		progress = &entity.SubtaskProgress{
			GameID:        game.ID,
			PlayerID:      player.ID,
			TaskID:        task.ID,
			QuestionIndex: 0,
			AnswersData:   emptyData,
		}
	}

	state := &entity.PlayerState{
		GameID:   game.ID,
		PlayerID: player.ID,
		State:    entity.PlayerStateAwaitingAnswer,
		TaskID:   task.ID + ":admin",
	}
	if err := h.playerStateRepo.Upsert(ctx, state); err != nil {
		return fmt.Errorf("subtask.admin_only.HandleRequestAnswer: upsert state: %w", err)
	}

	// Send optional intro message before the first question.
	if task.RequestAnswerIntro != "" {
		h.sender.Send(chat, task.RequestAnswerIntro, formatter.ParseMode) //nolint:errcheck
		time.Sleep(h.timings.Task12IntroDelay)
	}

	msgID := h.sendQuestionMsg(chat, task, 0)
	pd := adminProgressData{Answers: make(map[string]string), QuestionMsgID: msgID}
	data, _ := json.Marshal(pd)
	progress.AnswersData = data
	progress.QuestionIndex = 0
	if err := h.subtaskProgressRepo.Upsert(ctx, progress); err != nil {
		return fmt.Errorf("subtask.admin_only.HandleRequestAnswer: save progress: %w", err)
	}

	h.log.Info().
		Str("chat", logger.ChatValue(game.ChatID, game.ChatName)).
		Str("user", logger.UserValue(player.TelegramUserID, player.Username)).
		Str("task", task.ID).
		Msg("admin_only: first question sent")

	return nil
}

// HandleButtonPress is called when a player clicks a question button (button_label).
// Non-admin players receive the same dismissal as HandleRequestAnswer, since the
// question message (and its button) stays visible to the whole chat after being sent.
// If the admin re-clicks an already-answered question, sends a dismissal notice instead
// of the "write your answer" prompt, since the question message is no longer removed
// from the chat after being answered.
func (h *AdminOnlyHandler) HandleButtonPress(
	ctx context.Context,
	game *entity.Game,
	player *entity.Player,
	task *config.Task,
	questionID string,
) error {
	chat := &tele.Chat{ID: game.ChatID}

	if player.TelegramUserID != game.AdminUserID {
		mention := formatter.Mention(player.TelegramUserID, player.Username, player.FirstName)
		text, _ := formatter.RenderTemplate(h.msgs.Task12OnlyAdmin, struct{ Mention string }{mention})
		msg, _ := h.sender.Send(chat, text, formatter.ParseMode)
		if msg != nil {
			deleteAfter(h.sender, msg, h.timings.DeleteMessageDelay)
		}
		return nil
	}

	progress, err := h.subtaskProgressRepo.Get(ctx, game.ID, player.ID, task.ID)
	if err != nil {
		return fmt.Errorf("subtask.admin_only.HandleButtonPress: get progress: %w", err)
	}

	if progress != nil {
		var pd adminProgressData
		if err := json.Unmarshal(progress.AnswersData, &pd); err == nil {
			if _, answered := pd.Answers[questionID]; answered {
				text := config.Random(h.msgs.Task12AlreadyAnswered)
				msg, _ := h.sender.Send(chat, text, formatter.ParseMode)
				if msg != nil {
					deleteAfter(h.sender, msg, h.timings.DeleteMessageDelay)
				}
				return nil
			}
		}
	}

	text := config.Random(h.msgs.Task12AwaitingAnswer)
	msg, _ := h.sender.Send(chat, text, formatter.ParseMode)
	if msg != nil {
		deleteAfter(h.sender, msg, h.timings.DeleteMessageDelay)
	}
	return nil
}

// HandleAnswer processes the admin's text response to the current question.
func (h *AdminOnlyHandler) HandleAnswer(
	ctx context.Context,
	game *entity.Game,
	player *entity.Player,
	task *config.Task,
	msg *tele.Message,
) error {
	chat := &tele.Chat{ID: game.ChatID}

	progress, err := h.subtaskProgressRepo.Get(ctx, game.ID, player.ID, task.ID)
	if err != nil {
		return fmt.Errorf("subtask.admin_only.HandleAnswer: get progress: %w", err)
	}
	if progress == nil {
		return fmt.Errorf("subtask.admin_only.HandleAnswer: no progress for player %d", player.ID)
	}

	var pd adminProgressData
	if err := json.Unmarshal(progress.AnswersData, &pd); err != nil {
		pd = adminProgressData{Answers: make(map[string]string)}
	}
	if pd.Answers == nil {
		pd.Answers = make(map[string]string)
	}

	if progress.QuestionIndex >= len(task.Questions) {
		return fmt.Errorf("subtask.admin_only.HandleAnswer: question index %d out of bounds", progress.QuestionIndex)
	}

	currentQ := task.Questions[progress.QuestionIndex]
	pd.Answers[currentQ.ID] = msg.Text

	progress.QuestionIndex++

	if progress.QuestionIndex < len(task.Questions) {
		// Intermediate question: acknowledge the answer, then send the next question.
		replyText := config.Random(h.msgs.Task12Reply)
		replyMsg, _ := h.sender.Send(chat, replyText, formatter.ParseMode)
		if replyMsg != nil {
			deleteAfter(h.sender, replyMsg, h.timings.DeleteMessageDelay)
		}

		nextMsgID := h.sendQuestionMsg(chat, task, progress.QuestionIndex)
		pd.QuestionMsgID = nextMsgID
		updatedData, _ := json.Marshal(pd)
		progress.AnswersData = updatedData
		if err := h.subtaskProgressRepo.Upsert(ctx, progress); err != nil {
			return fmt.Errorf("subtask.admin_only.HandleAnswer: save progress: %w", err)
		}
		return nil
	}

	// Last question answered — skip feedback and go straight to collage generation.
	return h.completeAdminTask(ctx, game, player, task, pd.Answers)
}

// sendQuestionMsg sends the question text with an inline button and returns the message ID.
func (h *AdminOnlyHandler) sendQuestionMsg(chat *tele.Chat, task *config.Task, idx int) int {
	q := task.Questions[idx]
	kbd := buildTask12QuestionKeyboard(q)
	sentMsg, _ := h.sender.Send(chat, q.Text, formatter.ParseMode, kbd)
	if sentMsg != nil {
		return sentMsg.ID
	}
	return 0
}

// completeAdminTask generates the OpenAI collage and finalises task_12.
func (h *AdminOnlyHandler) completeAdminTask(
	ctx context.Context,
	game *entity.Game,
	player *entity.Player,
	task *config.Task,
	answers map[string]string,
) error {
	chat := &tele.Chat{ID: game.ChatID}

	// Persist the answers and release the admin before generating: otherwise any
	// further message from them, during generation or after a failure, would be
	// taken as the last answer again and start another generation.
	// answered_at lets the finalizer tell a running generation from an interrupted one.
	responseData, _ := json.Marshal(map[string]interface{}{"answers": answers, "answered_at": time.Now()})
	resp := &entity.TaskResponse{
		GameID:       game.ID,
		PlayerID:     player.ID,
		TaskID:       task.ID,
		Status:       entity.ResponseAnswered,
		ResponseData: responseData,
	}
	if err := h.taskResponseRepo.Create(ctx, resp); err != nil {
		h.sendCollageError(chat, task, answers)
		return fmt.Errorf("subtask.admin_only.completeAdminTask: create response: %w", err)
	}

	if err := h.playerStateRepo.SetIdle(ctx, game.ID, player.ID); err != nil {
		h.log.Error().Err(err).Msg("admin_only: failed to set idle")
	}

	if err := h.subtaskProgressRepo.Delete(ctx, game.ID, player.ID, task.ID); err != nil {
		h.log.Warn().Err(err).Msg("admin_only: failed to delete progress")
	}

	// Render OpenAI prompt
	var prompt string
	if task.OpenAI != nil {
		rendered, err := formatter.RenderTemplate(task.OpenAI.PromptTemplate, struct {
			Answers map[string]string
		}{Answers: answers})
		if err != nil {
			h.log.Warn().Err(err).Msg("admin_only: failed to render prompt template, using raw template")
			prompt = task.OpenAI.PromptTemplate
		} else {
			prompt = rendered
		}
	}

	h.sender.Send(chat, task.Summary.SendingText, formatter.ParseMode) //nolint:errcheck

	genCtx, cancel := context.WithTimeout(ctx, h.timings.CollageGenerationTimeout)
	defer cancel()

	imageBytes, err := h.openai.GenerateCollage(genCtx, prompt)
	if err != nil {
		return h.failCollage(ctx, game, task, answers, fmt.Errorf("subtask.admin_only.completeAdminTask: generate collage: %w", err))
	}

	tmpPath, err := h.saveToTempFile(imageBytes)
	if err != nil {
		return h.failCollage(ctx, game, task, answers, fmt.Errorf("subtask.admin_only.completeAdminTask: save image: %w", err))
	}

	go func() {
		time.Sleep(5 * time.Second)
		os.Remove(tmpPath) //nolint:errcheck
	}()

	photo := &tele.Photo{
		File:    tele.FromDisk(tmpPath),
		Caption: task.Summary.ReadyText,
	}
	if _, err := h.sender.Send(chat, photo, formatter.ParseMode); err != nil {
		return h.failCollage(ctx, game, task, answers, fmt.Errorf("subtask.admin_only.completeAdminTask: send collage: %w", err))
	}

	h.log.Info().
		Str("chat", logger.ChatValue(game.ChatID, game.ChatName)).
		Str("user", logger.UserValue(player.TelegramUserID, player.Username)).
		Str("task", task.ID).
		Msg("admin_only: task completed, collage generated")

	if err := h.finishTask(ctx, game, task, answers, true); err != nil {
		return fmt.Errorf("subtask.admin_only.completeAdminTask: %w", err)
	}

	return nil
}

// failCollage tells the chat that there is no collage and finishes the game the same
// way as after a successful generation. It returns cause so that it gets logged.
func (h *AdminOnlyHandler) failCollage(
	ctx context.Context,
	game *entity.Game,
	task *config.Task,
	answers map[string]string,
	cause error,
) error {
	h.sendCollageError(&tele.Chat{ID: game.ChatID}, task, answers)
	if err := h.finishTask(ctx, game, task, answers, false); err != nil {
		h.log.Error().Err(err).Uint64("game", game.ID).Msg("admin_only: failed to finish the game")
	}
	return cause
}

// finishTask saves the task result and finishes the game right away instead of
// waiting for the scheduler.
func (h *AdminOnlyHandler) finishTask(
	ctx context.Context,
	game *entity.Game,
	task *config.Task,
	answers map[string]string,
	imageGenerated bool,
) error {
	// The pause precedes saving: a saved result lets the scheduler finish the game
	// too, so nothing must delay our own finalization after it.
	time.Sleep(h.timings.TaskInfoInterval)

	h.saveTaskResult(ctx, game, task, answers, imageGenerated)

	if err := h.finalizer.Finalize(ctx, game, task); err != nil {
		return fmt.Errorf("finalize: %w", err)
	}
	return nil
}

// saveTaskResult records the outcome of the collage generation. imageGenerated is
// false when the collage has to be produced manually from the saved answers.
func (h *AdminOnlyHandler) saveTaskResult(
	ctx context.Context,
	game *entity.Game,
	task *config.Task,
	answers map[string]string,
	imageGenerated bool,
) {
	resultData, _ := json.Marshal(map[string]interface{}{"answers": answers, "image_generated": imageGenerated})
	taskResult := &entity.TaskResult{
		GameID:      game.ID,
		TaskID:      task.ID,
		ResultData:  resultData,
		FinalizedAt: time.Now(),
	}
	if err := h.taskResultRepo.Create(ctx, taskResult); err != nil {
		h.log.Warn().Err(err).Msg("admin_only: failed to save task result")
	}
}

// sendCollageError tells the game chat that the collage could not be generated
// and quotes the admin's answers in question order.
// A send failure is only logged so that the original error reaches the caller.
func (h *AdminOnlyHandler) sendCollageError(chat *tele.Chat, task *config.Task, answers map[string]string) {
	if task.ErrorGeneratingCollage == "" {
		return
	}
	pairs := make([]answeredQuestion, 0, len(task.Questions))
	for _, q := range task.Questions {
		answer := []rune(answers[q.ID])
		if len(answer) > maxErrorAnswerRunes {
			answer = append(answer[:maxErrorAnswerRunes], '…')
		}
		// Answers are user input and must not be parsed as HTML.
		pairs = append(pairs, answeredQuestion{Question: q.Text, Answer: html.EscapeString(string(answer))})
	}

	text, err := formatter.RenderTemplate(task.ErrorGeneratingCollage, struct {
		SupportURL string
		Answers    []answeredQuestion
	}{h.supportURL, pairs})
	if err != nil {
		h.log.Error().Err(err).Msg("admin_only: failed to render collage error message")
		return
	}
	// NoPreview hides the support account card and its "send message" button.
	if _, err := h.sender.Send(chat, text, formatter.ParseMode, tele.NoPreview); err != nil {
		h.log.Error().Err(err).Int64("chat_id", chat.ID).Msg("admin_only: failed to send collage error message")
	}
}

func (h *AdminOnlyHandler) saveToTempFile(data []byte) (string, error) {
	tmp, err := os.CreateTemp(os.TempDir(), "openai_collage_*.png")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	defer tmp.Close()
	if _, err := tmp.Write(data); err != nil {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("write temp file: %w", err)
	}
	return tmp.Name(), nil
}

// buildTask12QuestionKeyboard creates the inline keyboard with the single question button.
func buildTask12QuestionKeyboard(q config.TaskQuestion) *tele.ReplyMarkup {
	kbd := &tele.ReplyMarkup{}
	btn := kbd.Data(q.ButtonLabel, "task12_question", q.ID)
	kbd.Inline(kbd.Row(btn))
	return kbd
}
