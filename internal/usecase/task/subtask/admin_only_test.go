package subtask_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/ArtemHvozdov/bestieverse.git/internal/config"
	"github.com/ArtemHvozdov/bestieverse.git/internal/domain/entity"
	"github.com/ArtemHvozdov/bestieverse.git/internal/domain/repository/mocks"
	"github.com/ArtemHvozdov/bestieverse.git/internal/usecase/task/subtask"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	tele "gopkg.in/telebot.v3"
)

// ---- test doubles ----

type mockImageGenerator struct {
	imageBytes []byte
	err        error
}

func (m *mockImageGenerator) GenerateCollage(_ context.Context, _ string) ([]byte, error) {
	return m.imageBytes, m.err
}

// ---- helpers ----

func testAdminTask() *config.Task {
	return &config.Task{
		ID:    "task_12",
		Order: 12,
		Type:  "admin_only",
		Questions: []config.TaskQuestion{
			{ID: "city", Text: "Куди поїдемо?", ButtonLabel: "Поділитися мрією"},
			{ID: "concert", Text: "Який концерт?", ButtonLabel: "Поділитися мрією"},
		},
		OpenAI: &config.TaskOpenAI{
			PromptTemplate: "Місто: {{index .Answers \"city\"}}",
		},
		Summary: config.TaskSummary{
			Type:        "openai_collage",
			SendingText: "Генеруємо...",
			ReadyText:   "Готово!",
		},
	}
}

func testAdminMsgs() *config.Messages {
	return &config.Messages{
		Task12OnlyAdmin:       "{{.Mention}} тільки адмін",
		Task12AwaitingAnswer:  []string{"Пиши!"},
		Task12Reply:           []string{"Дякую!"},
		Task12AlreadyAnswered: []string{"На це питання ти вже відповів"},
		AlreadyAnswered:       []string{"{{.Mention}} вже відповів"},
	}
}

func testAdminGame() *entity.Game {
	return &entity.Game{
		ID:          testGameID,
		ChatID:      testChatID,
		Status:      entity.GameActive,
		AdminUserID: 55, // same as testPlayer().TelegramUserID
	}
}

func testNonAdminPlayer() *entity.Player {
	return &entity.Player{
		ID:             20,
		GameID:         testGameID,
		TelegramUserID: 99, // different from admin
		Username:       "other",
		FirstName:      "Other",
	}
}

type mockFinalizer struct{ calls int }

func (m *mockFinalizer) Finalize(_ context.Context, _ *entity.Game, _ *config.Task) error {
	m.calls++
	return nil
}

func makeAdminHandler(
	progressRepo *mocks.MockSubtaskProgressRepository,
	taskResponseRepo *mocks.MockTaskResponseRepository,
	taskResultRepo *mocks.MockTaskResultRepository,
	playerStateRepo *mocks.MockPlayerStateRepository,
	gen *mockImageGenerator,
	sender *testSender,
	finalizers ...*mockFinalizer,
) *subtask.AdminOnlyHandler {
	finalizer := &mockFinalizer{}
	if len(finalizers) > 0 {
		finalizer = finalizers[0]
	}
	return subtask.NewAdminOnlyHandler(
		progressRepo,
		taskResponseRepo,
		taskResultRepo,
		playerStateRepo,
		gen,
		sender,
		testAdminMsgs(),
		&config.Timings{DeleteMessageDelay: time.Millisecond, CollageGenerationTimeout: time.Minute},
		"https://t.me/support",
		finalizer,
		zerolog.Nop(),
	)
}

// ---- HandleRequestAnswer tests ----

func TestAdminHandleRequestAnswer_NonAdmin_SendsDismissal(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	progressRepo := mocks.NewMockSubtaskProgressRepository(ctrl)
	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	playerStateRepo := mocks.NewMockPlayerStateRepository(ctrl)
	sender := &testSender{}

	// Non-admin player should not trigger any DB writes
	progressRepo.EXPECT().Get(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	taskResponseRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Times(0)

	h := makeAdminHandler(progressRepo, taskResponseRepo, taskResultRepo, playerStateRepo, nil, sender)

	game := testAdminGame()
	nonAdmin := testNonAdminPlayer()
	task := testAdminTask()

	err := h.HandleRequestAnswer(context.Background(), game, nonAdmin, task)
	require.NoError(t, err)

	// A dismissal message should be sent and scheduled for deletion
	assert.Len(t, sender.sent, 1)
	time.Sleep(5 * time.Millisecond)
	assert.Equal(t, 1, sender.deleted)
}

func TestAdminHandleRequestAnswer_Admin_SendsFirstQuestion(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	progressRepo := mocks.NewMockSubtaskProgressRepository(ctrl)
	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	playerStateRepo := mocks.NewMockPlayerStateRepository(ctrl)
	sender := &testSender{}

	player := testPlayer() // TelegramUserID=55 matches AdminUserID=55

	taskResponseRepo.EXPECT().
		GetByPlayerAndTask(gomock.Any(), testGameID, testPlayerID, "task_12").
		Return(nil, nil)

	progressRepo.EXPECT().
		Get(gomock.Any(), testGameID, testPlayerID, "task_12").
		Return(nil, nil)

	playerStateRepo.EXPECT().
		Upsert(gomock.Any(), gomock.Any()).
		Return(nil)

	// First question send + progress save
	progressRepo.EXPECT().
		Upsert(gomock.Any(), gomock.Any()).
		Return(nil)

	h := makeAdminHandler(progressRepo, taskResponseRepo, taskResultRepo, playerStateRepo, nil, sender)

	game := testAdminGame()
	task := testAdminTask()

	err := h.HandleRequestAnswer(context.Background(), game, player, task)
	require.NoError(t, err)

	// One message sent: the first question with button
	assert.Len(t, sender.sent, 1)
	assert.Equal(t, 0, sender.deleted)
}

func TestAdminHandleRequestAnswer_AlreadyAnswered_SendsDismissal(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	progressRepo := mocks.NewMockSubtaskProgressRepository(ctrl)
	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	playerStateRepo := mocks.NewMockPlayerStateRepository(ctrl)
	sender := &testSender{}

	player := testPlayer()

	taskResponseRepo.EXPECT().
		GetByPlayerAndTask(gomock.Any(), testGameID, testPlayerID, "task_12").
		Return(&entity.TaskResponse{Status: entity.ResponseAnswered}, nil)

	// No progress or state changes expected
	progressRepo.EXPECT().Get(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	playerStateRepo.EXPECT().Upsert(gomock.Any(), gomock.Any()).Times(0)

	h := makeAdminHandler(progressRepo, taskResponseRepo, taskResultRepo, playerStateRepo, nil, sender)

	game := testAdminGame()
	task := testAdminTask()

	err := h.HandleRequestAnswer(context.Background(), game, player, task)
	require.NoError(t, err)
	assert.Len(t, sender.sent, 1)
	time.Sleep(5 * time.Millisecond)
	assert.Equal(t, 1, sender.deleted)
}

// ---- HandleButtonPress tests ----

func TestAdminHandleButtonPress_NonAdmin_SendsDismissal(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	progressRepo := mocks.NewMockSubtaskProgressRepository(ctrl)
	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	playerStateRepo := mocks.NewMockPlayerStateRepository(ctrl)
	sender := &testSender{}

	// Non-admin player should never trigger a progress lookup.
	progressRepo.EXPECT().Get(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	h := makeAdminHandler(progressRepo, taskResponseRepo, taskResultRepo, playerStateRepo, nil, sender)

	game := testAdminGame()
	nonAdmin := testNonAdminPlayer()
	task := testAdminTask()

	err := h.HandleButtonPress(context.Background(), game, nonAdmin, task, "city")
	require.NoError(t, err)

	assert.Len(t, sender.sent, 1)
	time.Sleep(5 * time.Millisecond)
	assert.Equal(t, 1, sender.deleted)
}

func TestAdminHandleButtonPress_NotAnsweredYet_SendsAwaitingAnswer(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	progressRepo := mocks.NewMockSubtaskProgressRepository(ctrl)
	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	playerStateRepo := mocks.NewMockPlayerStateRepository(ctrl)
	sender := &testSender{}

	initialPD, _ := json.Marshal(map[string]interface{}{
		"answers":  map[string]string{},
		"q_msg_id": 100,
	})
	progress := &entity.SubtaskProgress{
		GameID:        testGameID,
		PlayerID:      testPlayerID,
		TaskID:        "task_12",
		QuestionIndex: 0,
		AnswersData:   initialPD,
	}

	progressRepo.EXPECT().
		Get(gomock.Any(), testGameID, testPlayerID, "task_12").
		Return(progress, nil)

	h := makeAdminHandler(progressRepo, taskResponseRepo, taskResultRepo, playerStateRepo, nil, sender)

	game := testAdminGame()
	player := testPlayer()
	task := testAdminTask()

	err := h.HandleButtonPress(context.Background(), game, player, task, "city")
	require.NoError(t, err)

	// Sends awaiting_answer and schedules it for deletion.
	assert.Len(t, sender.sent, 1)
	time.Sleep(5 * time.Millisecond)
	assert.Equal(t, 1, sender.deleted)
}

func TestAdminHandleButtonPress_NoProgressYet_SendsAwaitingAnswer(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	progressRepo := mocks.NewMockSubtaskProgressRepository(ctrl)
	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	playerStateRepo := mocks.NewMockPlayerStateRepository(ctrl)
	sender := &testSender{}

	progressRepo.EXPECT().
		Get(gomock.Any(), testGameID, testPlayerID, "task_12").
		Return(nil, nil)

	h := makeAdminHandler(progressRepo, taskResponseRepo, taskResultRepo, playerStateRepo, nil, sender)

	game := testAdminGame()
	player := testPlayer()
	task := testAdminTask()

	err := h.HandleButtonPress(context.Background(), game, player, task, "city")
	require.NoError(t, err)

	assert.Len(t, sender.sent, 1)
	time.Sleep(5 * time.Millisecond)
	assert.Equal(t, 1, sender.deleted)
}

func TestAdminHandleButtonPress_AlreadyAnswered_SendsNotice(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	progressRepo := mocks.NewMockSubtaskProgressRepository(ctrl)
	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	playerStateRepo := mocks.NewMockPlayerStateRepository(ctrl)
	sender := &testSender{}

	initialPD, _ := json.Marshal(map[string]interface{}{
		"answers":  map[string]string{"city": "Київ"},
		"q_msg_id": 100,
	})
	progress := &entity.SubtaskProgress{
		GameID:        testGameID,
		PlayerID:      testPlayerID,
		TaskID:        "task_12",
		QuestionIndex: 1,
		AnswersData:   initialPD,
	}

	progressRepo.EXPECT().
		Get(gomock.Any(), testGameID, testPlayerID, "task_12").
		Return(progress, nil)

	// Already-answered notice must not touch progress or player state.
	progressRepo.EXPECT().Upsert(gomock.Any(), gomock.Any()).Times(0)
	progressRepo.EXPECT().Delete(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Times(0)
	playerStateRepo.EXPECT().Upsert(gomock.Any(), gomock.Any()).Times(0)
	playerStateRepo.EXPECT().SetIdle(gomock.Any(), gomock.Any(), gomock.Any()).Times(0)

	h := makeAdminHandler(progressRepo, taskResponseRepo, taskResultRepo, playerStateRepo, nil, sender)

	game := testAdminGame()
	player := testPlayer()
	task := testAdminTask()

	err := h.HandleButtonPress(context.Background(), game, player, task, "city")
	require.NoError(t, err)

	assert.Len(t, sender.sent, 1)
	time.Sleep(5 * time.Millisecond)
	assert.Equal(t, 1, sender.deleted)
}

// ---- HandleAnswer tests ----

func TestAdminHandleAnswer_IntermediateQuestion_SendsNext(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	progressRepo := mocks.NewMockSubtaskProgressRepository(ctrl)
	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	playerStateRepo := mocks.NewMockPlayerStateRepository(ctrl)
	sender := &testSender{}

	player := testPlayer()

	initialPD, _ := json.Marshal(map[string]interface{}{
		"answers":  map[string]string{},
		"q_msg_id": 100,
	})
	progress := &entity.SubtaskProgress{
		GameID:        testGameID,
		PlayerID:      testPlayerID,
		TaskID:        "task_12",
		QuestionIndex: 0,
		AnswersData:   initialPD,
	}

	progressRepo.EXPECT().
		Get(gomock.Any(), testGameID, testPlayerID, "task_12").
		Return(progress, nil)

	// Save progress after advancing to next question
	progressRepo.EXPECT().
		Upsert(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, p *entity.SubtaskProgress) error {
			assert.Equal(t, 1, p.QuestionIndex)
			return nil
		})

	h := makeAdminHandler(progressRepo, taskResponseRepo, taskResultRepo, playerStateRepo, nil, sender)

	game := testAdminGame()
	task := testAdminTask()

	msg := &tele.Message{Text: "Київ"}
	err := h.HandleAnswer(context.Background(), game, player, task, msg)
	require.NoError(t, err)

	// Question message stays in chat; only the reply auto-deletes.
	time.Sleep(5 * time.Millisecond)
	assert.Equal(t, 1, sender.deleted) // reply deleted
	assert.Len(t, sender.sent, 2)      // reply + next question
}

func TestAdminHandleAnswer_LastQuestion_CallsOpenAIAndSavesResponse(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	progressRepo := mocks.NewMockSubtaskProgressRepository(ctrl)
	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	playerStateRepo := mocks.NewMockPlayerStateRepository(ctrl)
	sender := &testSender{}

	player := testPlayer()

	// Progress at last question (index=1, only 2 questions)
	initialPD, _ := json.Marshal(map[string]interface{}{
		"answers":  map[string]string{"city": "Київ"},
		"q_msg_id": 200,
	})
	progress := &entity.SubtaskProgress{
		GameID:        testGameID,
		PlayerID:      testPlayerID,
		TaskID:        "task_12",
		QuestionIndex: 1,
		AnswersData:   initialPD,
	}

	progressRepo.EXPECT().
		Get(gomock.Any(), testGameID, testPlayerID, "task_12").
		Return(progress, nil)

	var capturedResponse *entity.TaskResponse
	taskResponseRepo.EXPECT().
		Create(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, r *entity.TaskResponse) error {
			capturedResponse = r
			return nil
		})

	taskResultRepo.EXPECT().
		Create(gomock.Any(), gomock.Any()).
		Return(nil)

	progressRepo.EXPECT().
		Delete(gomock.Any(), testGameID, testPlayerID, "task_12").
		Return(nil)

	playerStateRepo.EXPECT().
		SetIdle(gomock.Any(), testGameID, testPlayerID).
		Return(nil)

	gen := &mockImageGenerator{imageBytes: []byte("fake-png-data")}
	finalizer := &mockFinalizer{}
	h := makeAdminHandler(progressRepo, taskResponseRepo, taskResultRepo, playerStateRepo, gen, sender, finalizer)

	game := testAdminGame()
	task := testAdminTask()

	msg := &tele.Message{Text: "The Beatles"}
	err := h.HandleAnswer(context.Background(), game, player, task, msg)
	require.NoError(t, err)

	// The game is finished right after the collage.
	assert.Equal(t, 1, finalizer.calls)

	// Response created with correct status
	require.NotNil(t, capturedResponse)
	assert.Equal(t, entity.ResponseAnswered, capturedResponse.Status)
	assert.Equal(t, "task_12", capturedResponse.TaskID)

	// Response data contains both answers
	var respData map[string]interface{}
	require.NoError(t, json.Unmarshal(capturedResponse.ResponseData, &respData))
	answers, ok := respData["answers"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "Київ", answers["city"])
	assert.Equal(t, "The Beatles", answers["concert"])

	// Question message stays in chat; no reply is sent for the last question.
	time.Sleep(5 * time.Millisecond)
	assert.Equal(t, 0, sender.deleted)
	assert.GreaterOrEqual(t, len(sender.sent), 1)
}

func TestAdminHandleAnswer_GenerationFails_SendsErrorMessage(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	progressRepo := mocks.NewMockSubtaskProgressRepository(ctrl)
	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	playerStateRepo := mocks.NewMockPlayerStateRepository(ctrl)
	sender := &testSender{}

	initialPD, _ := json.Marshal(map[string]interface{}{
		"answers": map[string]string{"city": "Київ"},
	})
	progressRepo.EXPECT().
		Get(gomock.Any(), testGameID, testPlayerID, "task_12").
		Return(&entity.SubtaskProgress{QuestionIndex: 1, AnswersData: initialPD}, nil)

	// All answers, including the last one, are saved and the admin is released.
	taskResponseRepo.EXPECT().
		Create(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, r *entity.TaskResponse) error {
			var data struct {
				Answers    map[string]string `json:"answers"`
				AnsweredAt time.Time         `json:"answered_at"`
			}
			require.NoError(t, json.Unmarshal(r.ResponseData, &data))
			assert.Equal(t, map[string]string{"city": "Київ", "concert": "The Beatles"}, data.Answers)
			assert.WithinDuration(t, time.Now(), data.AnsweredAt, time.Minute)
			return nil
		})
	playerStateRepo.EXPECT().SetIdle(gomock.Any(), testGameID, testPlayerID).Return(nil)
	progressRepo.EXPECT().Delete(gomock.Any(), testGameID, testPlayerID, "task_12").Return(nil)
	taskResultRepo.EXPECT().
		Create(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, r *entity.TaskResult) error {
			assert.JSONEq(t, `{"answers":{"city":"Київ","concert":"The Beatles"},"image_generated":false}`, string(r.ResultData))
			return nil
		})

	genErr := errors.New("openai unavailable")
	finalizer := &mockFinalizer{}
	h := makeAdminHandler(progressRepo, taskResponseRepo, taskResultRepo, playerStateRepo, &mockImageGenerator{err: genErr}, sender, finalizer)

	task := testAdminTask()
	task.ErrorGeneratingCollage = `<a href="{{.SupportURL}}">техпідтримка</a>{{range .Answers}}
{{.Question}} - {{.Answer}}{{end}}`

	err := h.HandleAnswer(context.Background(), testAdminGame(), testPlayer(), task, &tele.Message{Text: "The Beatles"})
	require.ErrorIs(t, err, genErr)
	assert.Equal(t, 1, finalizer.calls) // the game is finished right away

	// "generating" notice followed by the error message, which is not auto-deleted.
	require.Len(t, sender.sent, 2)
	assert.Equal(t, `<a href="https://t.me/support">техпідтримка</a>
Куди поїдемо? - Київ
Який концерт? - The Beatles`, sender.sent[1])
	assert.Contains(t, sender.opts[1], tele.NoPreview)
	time.Sleep(5 * time.Millisecond)
	assert.Equal(t, 0, sender.deleted)
}

// A collage that Telegram rejects is handled like a failed generation.
func TestAdminHandleAnswer_PhotoSendFails_SendsErrorAndFinishes(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	progressRepo := mocks.NewMockSubtaskProgressRepository(ctrl)
	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	playerStateRepo := mocks.NewMockPlayerStateRepository(ctrl)
	sendErr := errors.New("telegram rejected the photo")
	sender := &testSender{photoErr: sendErr}
	finalizer := &mockFinalizer{}

	progressRepo.EXPECT().
		Get(gomock.Any(), testGameID, testPlayerID, "task_12").
		Return(&entity.SubtaskProgress{QuestionIndex: 1, AnswersData: []byte(`{"answers":{"city":"Київ"}}`)}, nil)
	taskResponseRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil)
	playerStateRepo.EXPECT().SetIdle(gomock.Any(), testGameID, testPlayerID).Return(nil)
	progressRepo.EXPECT().Delete(gomock.Any(), testGameID, testPlayerID, "task_12").Return(nil)
	taskResultRepo.EXPECT().
		Create(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, r *entity.TaskResult) error {
			assert.Contains(t, string(r.ResultData), `"image_generated":false`)
			return nil
		})

	gen := &mockImageGenerator{imageBytes: []byte("fake-png-data")}
	h := makeAdminHandler(progressRepo, taskResponseRepo, taskResultRepo, playerStateRepo, gen, sender, finalizer)

	task := testAdminTask()
	task.ErrorGeneratingCollage = "Щось пішло не так"

	err := h.HandleAnswer(context.Background(), testAdminGame(), testPlayer(), task, &tele.Message{Text: "The Beatles"})
	require.ErrorIs(t, err, sendErr)
	assert.Equal(t, task.ErrorGeneratingCollage, sender.sent[len(sender.sent)-1])
	assert.Equal(t, 1, finalizer.calls)
}
