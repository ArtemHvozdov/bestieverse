package finalize

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ArtemHvozdov/bestieverse.git/internal/config"
	"github.com/ArtemHvozdov/bestieverse.git/internal/domain/entity"
	"github.com/ArtemHvozdov/bestieverse.git/internal/domain/repository"
	"github.com/ArtemHvozdov/bestieverse.git/pkg/logger"
	"github.com/rs/zerolog"
)

// OpenAICollageFinalizer handles summary.type == "openai_collage" (task_12).
// The collage and task_result are created by the admin_only subtask handler at answer time.
// This finalizer covers the case when the result is missing: the generation is still
// running, or it was interrupted and the game has to be finished without it.
type OpenAICollageFinalizer struct {
	taskResultRepo repository.TaskResultRepository
	sender         Sender
	timeout        time.Duration
	log            zerolog.Logger
}

func NewOpenAICollageFinalizer(
	taskResultRepo repository.TaskResultRepository,
	sender Sender,
	generationTimeout time.Duration,
	log zerolog.Logger,
) *OpenAICollageFinalizer {
	return &OpenAICollageFinalizer{
		taskResultRepo: taskResultRepo,
		sender:         sender,
		timeout:        generationTimeout,
		log:            log,
	}
}

func (f *OpenAICollageFinalizer) SupportedSummaryType() string { return SummaryTypeOpenAICollage }

// Finalize returns nil once the task can be considered complete. It returns an error
// while the generation may still be running, so that the scheduler retries later.
// Final game messages are sent by FinalizeRouter.finishGame after this returns nil.
func (f *OpenAICollageFinalizer) Finalize(
	ctx context.Context,
	game *entity.Game,
	task *config.Task,
	responses []*entity.TaskResponse,
) error {
	result, err := f.taskResultRepo.GetByTask(ctx, game.ID, task.ID)
	if err != nil {
		return fmt.Errorf("openai_collage.Finalize: get task result: %w", err)
	}
	if result != nil {
		return nil
	}

	// A response without answered_at keeps the zero time and counts as interrupted.
	var data struct {
		Answers    map[string]string `json:"answers"`
		AnsweredAt time.Time         `json:"answered_at"`
	}
	if len(responses) > 0 {
		if err := json.Unmarshal(responses[0].ResponseData, &data); err != nil {
			f.log.Warn().Err(err).Uint64("game", game.ID).Msg("openai_collage: unreadable response data")
		}
	}
	if time.Since(data.AnsweredAt) < f.timeout {
		return fmt.Errorf("openai_collage.Finalize: collage generation still in progress for task %s", task.ID)
	}

	resultData, _ := json.Marshal(map[string]interface{}{"answers": data.Answers, "image_generated": false})
	if err := f.taskResultRepo.Create(ctx, &entity.TaskResult{
		GameID:      game.ID,
		TaskID:      task.ID,
		ResultData:  resultData,
		FinalizedAt: time.Now(),
	}); err != nil {
		return fmt.Errorf("openai_collage.Finalize: save result: %w", err)
	}

	f.log.Warn().
		Str("chat", logger.ChatValue(game.ChatID, game.ChatName)).
		Uint64("game", game.ID).
		Str("task", task.ID).
		Msg("openai_collage: generation was interrupted, collage must be sent manually")

	return nil
}
