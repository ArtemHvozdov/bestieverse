package finalize_test

import (
	tele "gopkg.in/telebot.v3"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ArtemHvozdov/bestieverse.git/internal/config"
	"github.com/ArtemHvozdov/bestieverse.git/internal/domain/entity"
	"github.com/ArtemHvozdov/bestieverse.git/internal/domain/repository/mocks"
	"github.com/ArtemHvozdov/bestieverse.git/internal/usecase/task/finalize"
	"github.com/rs/zerolog"
	"go.uber.org/mock/gomock"
)

// stubFinalizer is a test double for TaskFinalizer.
type stubFinalizer struct {
	summaryType string
	called      bool
	returnErr   error
}

func (s *stubFinalizer) SupportedSummaryType() string { return s.summaryType }
func (s *stubFinalizer) Finalize(_ context.Context, _ *entity.Game, _ *config.Task, _ []*entity.TaskResponse) error {
	s.called = true
	return s.returnErr
}

func makeRouter(
	ctrl *gomock.Controller,
	taskResponseRepo *mocks.MockTaskResponseRepository,
	taskResultRepo *mocks.MockTaskResultRepository,
	gameRepo *mocks.MockGameRepository,
	sender *mockSender,
	tasks []config.Task,
	finalizers ...finalize.TaskFinalizer,
) *finalize.FinalizeRouter {
	cfg := &config.Config{
		Tasks: tasks,
		Messages: config.Messages{
			NaAnswers: []string{"no answers"},
		},
		Game: config.GameMessages{
			FinalMessage1: "Final 1",
			FinalMessage2: "Final 2",

			FinalMessage2ButtonText: "Share",
			FinalMessage2ButtonURL:  "https://example.com/form",
		},
		Timings: config.Timings{TaskInfoInterval: time.Millisecond},
	}
	log := zerolog.Nop()
	return finalize.NewFinalizeRouter(taskResponseRepo, taskResultRepo, gameRepo, sender, noopMedia{}, cfg, log, finalizers...)
}

func TestRouter_NoResponses_SendsNaAnswers(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	gameRepo := mocks.NewMockGameRepository(ctrl)
	sender := &mockSender{}
	stub := &stubFinalizer{summaryType: "text"}

	game := &entity.Game{ID: 1, ChatID: 100}
	task := &config.Task{ID: "task_01", Order: 1, Summary: config.TaskSummary{Type: "text"}}

	taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResponseRepo.EXPECT().GetAllByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResultRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil)

	router := makeRouter(ctrl, taskResponseRepo, taskResultRepo, gameRepo, sender,
		[]config.Task{{Order: 1}, {Order: 2}}, stub)

	err := router.Finalize(context.Background(), game, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("expected 1 message, got %d", len(sender.sent))
	}
	if stub.called {
		t.Error("finalizer should not be called when no responses")
	}
}

func TestRouter_NoResponses_Predictions_CallsFinalizer(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	gameRepo := mocks.NewMockGameRepository(ctrl)
	sender := &mockSender{}
	stub := &stubFinalizer{summaryType: finalize.SummaryTypePredictions}

	game := &entity.Game{ID: 1, ChatID: 100}
	task := &config.Task{ID: "task_01", Order: 1, Summary: config.TaskSummary{Type: finalize.SummaryTypePredictions}}

	taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResponseRepo.EXPECT().GetAllByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)

	router := makeRouter(ctrl, taskResponseRepo, taskResultRepo, gameRepo, sender,
		[]config.Task{{Order: 1}, {Order: 2}}, stub)

	if err := router.Finalize(context.Background(), game, task); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !stub.called {
		t.Error("predictions finalizer should be called when nobody answered")
	}
	if len(sender.sent) != 0 {
		t.Errorf("no-answers message should not be sent, got %d messages", len(sender.sent))
	}
}

// A failed send must leave the task unfinalized so the scheduler retries it.
func TestRouter_NoResponses_SendFails_ResultNotSaved(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	gameRepo := mocks.NewMockGameRepository(ctrl)
	sendErr := errors.New("network down")
	sender := &mockSender{sendErr: sendErr}

	game := &entity.Game{ID: 1, ChatID: 100}
	task := &config.Task{ID: "task_01", Order: 1, Summary: config.TaskSummary{Type: "text"}}

	taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResponseRepo.EXPECT().GetAllByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	// No Create expectation: gomock fails the test if the result is saved.

	router := makeRouter(ctrl, taskResponseRepo, taskResultRepo, gameRepo, sender,
		[]config.Task{{Order: 1}, {Order: 2}})

	err := router.Finalize(context.Background(), game, task)
	if !errors.Is(err, sendErr) {
		t.Fatalf("expected send error, got %v", err)
	}
}

// TestRouter_NoResponses_AdminOnly_SendsFollowupText verifies that admin_only tasks
// use their own Followup text instead of the generic NaAnswers message.
func TestRouter_NoResponses_AdminOnly_SendsFollowupText(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	gameRepo := mocks.NewMockGameRepository(ctrl)
	sender := &mockSender{}
	stub := &stubFinalizer{summaryType: "openai_collage"}

	game := &entity.Game{ID: 1, ChatID: 100}
	task := &config.Task{
		ID:       "task_12",
		Order:    1,
		Type:     "admin_only",
		Summary:  config.TaskSummary{Type: "openai_collage"},
		Followup: []string{"Специфічне повідомлення для цієї таски"},
	}

	taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResponseRepo.EXPECT().GetAllByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResultRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil)

	router := makeRouter(ctrl, taskResponseRepo, taskResultRepo, gameRepo, sender,
		[]config.Task{{Order: 1}, {Order: 2}}, stub)

	err := router.Finalize(context.Background(), game, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("expected 1 message, got %d", len(sender.sent))
	}
	if got, ok := sender.sent[0].(string); !ok || got != "Специфічне повідомлення для цієї таски" {
		t.Errorf("expected followup text, got %v", sender.sent[0])
	}
	if stub.called {
		t.Error("finalizer should not be called when no responses")
	}
}

// TestRouter_NoResponses_NonAdminWithFollowup_SendsNaAnswers verifies that tasks
// other than admin_only (e.g. voting_collage) use the generic NaAnswers message
// even if they have a Followup field (used for a different purpose by subtask handlers).
func TestRouter_NoResponses_NonAdminWithFollowup_SendsNaAnswers(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	gameRepo := mocks.NewMockGameRepository(ctrl)
	sender := &mockSender{}
	stub := &stubFinalizer{summaryType: "collage"}

	game := &entity.Game{ID: 1, ChatID: 100}
	task := &config.Task{
		ID:       "task_02",
		Order:    1,
		Type:     "voting_collage",
		Summary:  config.TaskSummary{Type: "collage"},
		Followup: []string{"{{.Mention}} дякую, пандочко 🐼 Очікуй..."},
	}

	taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResponseRepo.EXPECT().GetAllByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResultRepo.EXPECT().Create(gomock.Any(), gomock.Any()).Return(nil)

	router := makeRouter(ctrl, taskResponseRepo, taskResultRepo, gameRepo, sender,
		[]config.Task{{Order: 1}, {Order: 2}}, stub)

	err := router.Finalize(context.Background(), game, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("expected 1 message, got %d", len(sender.sent))
	}
	if got, ok := sender.sent[0].(string); !ok || got != "no answers" {
		t.Errorf("expected generic NaAnswers text, got %v", sender.sent[0])
	}
}

func TestRouter_DispatchesToFinalizer(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	gameRepo := mocks.NewMockGameRepository(ctrl)
	sender := &mockSender{}
	stub := &stubFinalizer{summaryType: "text"}

	game := &entity.Game{ID: 1, ChatID: 100}
	task := &config.Task{ID: "task_01", Order: 1, Summary: config.TaskSummary{Type: "text"}}
	responses := []*entity.TaskResponse{{ID: 1}}

	taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResponseRepo.EXPECT().GetAllByTask(gomock.Any(), game.ID, task.ID).Return(responses, nil)

	router := makeRouter(ctrl, taskResponseRepo, taskResultRepo, gameRepo, sender,
		[]config.Task{{Order: 1}, {Order: 2}}, stub)

	err := router.Finalize(context.Background(), game, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !stub.called {
		t.Error("finalizer should have been called")
	}
}

func TestRouter_UnknownSummaryType_ReturnsError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	gameRepo := mocks.NewMockGameRepository(ctrl)
	sender := &mockSender{}

	game := &entity.Game{ID: 1, ChatID: 100}
	task := &config.Task{ID: "task_01", Order: 1, Summary: config.TaskSummary{Type: "unknown_type"}}
	responses := []*entity.TaskResponse{{ID: 1}}

	taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResponseRepo.EXPECT().GetAllByTask(gomock.Any(), game.ID, task.ID).Return(responses, nil)

	router := makeRouter(ctrl, taskResponseRepo, taskResultRepo, gameRepo, sender, []config.Task{{Order: 1}, {Order: 2}})

	err := router.Finalize(context.Background(), game, task)
	if err == nil {
		t.Fatal("expected error for unknown summary type")
	}
	if len(sender.sent) != 0 {
		t.Error("should not send message on unknown type")
	}
}

func TestRouter_LastTask_CallsSetFinished(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	gameRepo := mocks.NewMockGameRepository(ctrl)
	sender := &mockSender{}
	stub := &stubFinalizer{summaryType: "text"}

	game := &entity.Game{ID: 1, ChatID: 100}
	// Order 2 is the last task (no task with order 3 exists).
	task := &config.Task{ID: "task_02", Order: 2, Summary: config.TaskSummary{Type: "text"}}
	responses := []*entity.TaskResponse{{ID: 1}}

	taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResponseRepo.EXPECT().GetAllByTask(gomock.Any(), game.ID, task.ID).Return(responses, nil)
	gameRepo.EXPECT().SetFinished(gomock.Any(), game.ID).Return(nil)

	router := makeRouter(ctrl, taskResponseRepo, taskResultRepo, gameRepo, sender,
		[]config.Task{{Order: 1}, {Order: 2}}, stub)

	err := router.Finalize(context.Background(), game, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The last message (final_message_2) must carry the URL inline button.
	last := len(sender.sent) - 1
	if sender.sent[last] != "Final 2" {
		t.Fatalf("last message = %v, want Final 2", sender.sent[last])
	}
	var kb *tele.ReplyMarkup
	noPreview := false
	for _, o := range sender.opts[last] {
		if m, ok := o.(*tele.ReplyMarkup); ok {
			kb = m
		}
		if opt, ok := o.(tele.Option); ok && opt == tele.NoPreview {
			noPreview = true
		}
	}
	if !noPreview {
		t.Error("final_message_2 must be sent with tele.NoPreview (link preview disabled)")
	}
	if kb == nil || len(kb.InlineKeyboard) != 1 || len(kb.InlineKeyboard[0]) != 1 {
		t.Fatalf("final_message_2 must have one inline button, got %+v", kb)
	}
	btn := kb.InlineKeyboard[0][0]
	if btn.Text != "Share" || btn.URL != "https://example.com/form" {
		t.Errorf("unexpected button: %+v", btn)
	}
}

func TestRouter_NotLastTask_DoesNotCallSetFinished(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	gameRepo := mocks.NewMockGameRepository(ctrl)
	sender := &mockSender{}
	stub := &stubFinalizer{summaryType: "text"}

	game := &entity.Game{ID: 1, ChatID: 100}
	task := &config.Task{ID: "task_01", Order: 1, Summary: config.TaskSummary{Type: "text"}}
	responses := []*entity.TaskResponse{{ID: 1}}

	taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResponseRepo.EXPECT().GetAllByTask(gomock.Any(), game.ID, task.ID).Return(responses, nil)
	// gameRepo.SetFinished should NOT be called.

	router := makeRouter(ctrl, taskResponseRepo, taskResultRepo, gameRepo, sender,
		[]config.Task{{Order: 1}, {Order: 2}}, stub)

	err := router.Finalize(context.Background(), game, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRouter_FinalizerError_Propagates(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	gameRepo := mocks.NewMockGameRepository(ctrl)
	sender := &mockSender{}
	stub := &stubFinalizer{summaryType: "text", returnErr: errors.New("boom")}

	game := &entity.Game{ID: 1, ChatID: 100}
	task := &config.Task{ID: "task_01", Order: 1, Summary: config.TaskSummary{Type: "text"}}
	responses := []*entity.TaskResponse{{ID: 1}}

	taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(nil, nil)
	taskResponseRepo.EXPECT().GetAllByTask(gomock.Any(), game.ID, task.ID).Return(responses, nil)

	router := makeRouter(ctrl, taskResponseRepo, taskResultRepo, gameRepo, sender,
		[]config.Task{{Order: 1}, {Order: 2}}, stub)

	err := router.Finalize(context.Background(), game, task)
	if err == nil {
		t.Fatal("expected error to propagate")
	}
}

func TestRouter_AlreadyFinalized_Skips(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	taskResponseRepo := mocks.NewMockTaskResponseRepository(ctrl)
	taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
	gameRepo := mocks.NewMockGameRepository(ctrl)
	sender := &mockSender{}
	stub := &stubFinalizer{summaryType: "text"}

	game := &entity.Game{ID: 1, ChatID: 100}
	task := &config.Task{ID: "task_01", Order: 1, Summary: config.TaskSummary{Type: "text"}}

	// Existing result — task already finalized.
	existing := &entity.TaskResult{ID: 1, GameID: game.ID, TaskID: task.ID}
	taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(existing, nil)
	// GetAllByTask and finalizer.Finalize must NOT be called.

	router := makeRouter(ctrl, taskResponseRepo, taskResultRepo, gameRepo, sender,
		[]config.Task{{Order: 1}, {Order: 2}}, stub)

	err := router.Finalize(context.Background(), game, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stub.called {
		t.Error("finalizer should not be called for already-finalized task")
	}
	if len(sender.sent) != 0 {
		t.Error("no message should be sent for already-finalized task")
	}
}

// A result of the last task saved before finalization (task_12) must still finish
// an active game, and must not repeat the final messages for a finished one.
func TestRouter_ExistingResultOfLastTask(t *testing.T) {
	cases := []struct {
		name     string
		status   entity.GameStatus
		order    int
		finishes bool
	}{
		{"last task, active game", entity.GameActive, 2, true},
		{"last task, finished game", entity.GameFinished, 2, false},
		{"not the last task", entity.GameActive, 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			taskResultRepo := mocks.NewMockTaskResultRepository(ctrl)
			gameRepo := mocks.NewMockGameRepository(ctrl)
			sender := &mockSender{}

			game := &entity.Game{ID: 1, ChatID: 100, Status: tc.status}
			task := &config.Task{ID: "task", Order: tc.order}

			taskResultRepo.EXPECT().GetByTask(gomock.Any(), game.ID, task.ID).Return(&entity.TaskResult{}, nil)
			wantSent := 0
			if tc.finishes {
				gameRepo.EXPECT().SetFinished(gomock.Any(), game.ID).Return(nil)
				wantSent = 2
			}

			router := makeRouter(ctrl, mocks.NewMockTaskResponseRepository(ctrl), taskResultRepo, gameRepo, sender,
				[]config.Task{{Order: 1}, {Order: 2}})

			if err := router.Finalize(context.Background(), game, task); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(sender.sent) != wantSent {
				t.Errorf("expected %d messages, got %d", wantSent, len(sender.sent))
			}
		})
	}
}
