package finalize

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ArtemHvozdov/bestieverse.git/internal/config"
	"github.com/ArtemHvozdov/bestieverse.git/internal/domain/entity"
	"github.com/ArtemHvozdov/bestieverse.git/internal/domain/repository"
	"github.com/ArtemHvozdov/bestieverse.git/internal/infrastructure/media"
	"github.com/ArtemHvozdov/bestieverse.git/pkg/formatter"
	"github.com/ArtemHvozdov/bestieverse.git/pkg/logger"
	"github.com/rs/zerolog"
	tele "gopkg.in/telebot.v3"
)

// FinalizeRouter dispatches finalization to the correct TaskFinalizer based on summary.type.
type FinalizeRouter struct {
	finalizers       map[string]TaskFinalizer
	taskResponseRepo repository.TaskResponseRepository
	taskResultRepo   repository.TaskResultRepository
	gameRepo         repository.GameRepository
	sender           Sender
	media            media.Storage
	cfg              *config.Config
	log              zerolog.Logger
}

func NewFinalizeRouter(
	taskResponseRepo repository.TaskResponseRepository,
	taskResultRepo repository.TaskResultRepository,
	gameRepo repository.GameRepository,
	sender Sender,
	mediaStorage media.Storage,
	cfg *config.Config,
	log zerolog.Logger,
	finalizers ...TaskFinalizer,
) *FinalizeRouter {
	r := &FinalizeRouter{
		finalizers:       make(map[string]TaskFinalizer, len(finalizers)),
		taskResponseRepo: taskResponseRepo,
		taskResultRepo:   taskResultRepo,
		gameRepo:         gameRepo,
		sender:           sender,
		media:            mediaStorage,
		cfg:              cfg,
		log:              log,
	}
	for _, f := range finalizers {
		r.finalizers[f.SupportedSummaryType()] = f
	}
	return r
}

// Finalize is the entry point called by the scheduler.
func (r *FinalizeRouter) Finalize(ctx context.Context, game *entity.Game, task *config.Task) error {
	// Idempotency guard: skip if already finalized.
	existing, err := r.taskResultRepo.GetByTask(ctx, game.ID, task.ID)
	if err != nil {
		return fmt.Errorf("finalize.Router: check existing result: %w", err)
	}
	if existing != nil {
		// task_12 saves its result when the admin answers, before finalization, so an
		// existing result of the last task must still finish a game that is active.
		if game.Status == entity.GameActive && r.cfg.TaskByOrder(task.Order+1) == nil {
			return r.finishGame(ctx, game)
		}
		r.log.Debug().
			Str("chat", logger.ChatValue(game.ChatID, game.ChatName)).
			Uint64("game", game.ID).
			Str("task", task.ID).
			Msg("task already finalized, skipping")
		return nil
	}

	responses, err := r.taskResponseRepo.GetAllByTask(ctx, game.ID, task.ID)
	if err != nil {
		return fmt.Errorf("finalize.Router: get responses: %w", err)
	}

	chat := &tele.Chat{ID: game.ChatID}

	// Predictions go to every player, so they are sent even when nobody answered.
	if len(responses) == 0 && task.Summary.Type != SummaryTypePredictions {
		var text string
		// admin_only tasks define their own "no answer" message in task.Followup;
		// all other tasks fall back to the generic variative NaAnswers message.
		if task.Type == "admin_only" && len(task.Followup) > 0 {
			text = task.Followup[0]
		} else {
			text = config.Random(r.cfg.Messages.NaAnswers)
		}
		if _, err := r.sender.Send(chat, text, formatter.ParseMode, tele.NoPreview); err != nil {
			// Without a saved result the next scheduler tick sends the message again.
			// The retries stop when the next task is published. The last task has no
			// next publication, so it is finished anyway to not leave the game stuck.
			if r.cfg.TaskByOrder(task.Order+1) != nil {
				return fmt.Errorf("finalize.Router: send no-answers message: %w", err)
			}
			r.log.Error().Err(err).
				Str("chat", logger.ChatValue(game.ChatID, game.ChatName)).
				Uint64("game", game.ID).
				Str("task", task.ID).
				Msg("finalize.Router: no-answers message of the last task not sent")
		}

		resultData, _ := json.Marshal(map[string]string{"type": "no_answers"})
		if err := r.taskResultRepo.Create(ctx, &entity.TaskResult{
			GameID:      game.ID,
			TaskID:      task.ID,
			ResultData:  resultData,
			FinalizedAt: time.Now(),
		}); err != nil {
			return fmt.Errorf("finalize.Router: save no-answers result: %w", err)
		}

		r.log.Info().Str("chat", logger.ChatValue(game.ChatID, game.ChatName)).Uint64("game", game.ID).Str("task", task.ID).Msg("task finalized: no answers")

		if r.cfg.TaskByOrder(task.Order+1) == nil {
			return r.finishGame(ctx, game)
		}
		return nil
	}

	f, ok := r.finalizers[task.Summary.Type]
	if !ok {
		r.log.Error().Str("summary_type", task.Summary.Type).Msg("finalize.Router: unknown summary type")
		return fmt.Errorf("finalize.Router: unknown summary type: %s", task.Summary.Type)
	}

	if err := f.Finalize(ctx, game, task, responses); err != nil {
		return fmt.Errorf("finalize.Router: %w", err)
	}

	r.log.Info().
		Str("chat", logger.ChatValue(game.ChatID, game.ChatName)).
		Uint64("game", game.ID).
		Str("task", task.ID).
		Msg("task finalized")

	// Check if this was the last task.
	if r.cfg.TaskByOrder(task.Order+1) == nil {
		return r.finishGame(ctx, game)
	}

	return nil
}
