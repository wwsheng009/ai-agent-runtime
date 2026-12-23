package team

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReconcileTerminalRunStateDoesNotDuplicateSummarySideEffects(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		Status:        RunStatusActive,
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		ID:      "task-1",
		TeamID:  teamID,
		Title:   "done task",
		Status:  TaskStatusDone,
		Summary: "finished",
	})
	require.NoError(t, err)

	planner := &LeadPlanner{
		Sessions: &staticSessionClient{
			result: &SessionResult{
				Success: true,
				Output:  "final team summary",
			},
		},
		Store: store,
	}
	mailbox := NewMailboxService(store)

	first, err := ReconcileTerminalRunState(ctx, TerminalRunServices{
		Store:   store,
		Planner: planner,
		Mailbox: mailbox,
	}, teamID)
	require.NoError(t, err)
	require.NotNil(t, first)
	assert.True(t, first.Terminal)
	assert.Equal(t, RunStatusDone, first.Status)
	assert.Equal(t, "final team summary", first.Summary)

	second, err := ReconcileTerminalRunState(ctx, TerminalRunServices{
		Store:   store,
		Planner: planner,
		Mailbox: mailbox,
	}, teamID)
	require.NoError(t, err)
	require.NotNil(t, second)
	assert.True(t, second.Terminal)
	assert.Equal(t, RunStatusDone, second.Status)
	assert.Equal(t, "final team summary", second.Summary)

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)

	eventCounts := map[string]int{}
	for _, event := range events {
		eventCounts[event.Type]++
	}
	assert.Equal(t, 1, eventCounts["team.completed"])
	assert.Equal(t, 1, eventCounts["team.summary"])

	messages, err := store.ListMail(ctx, MailFilter{
		TeamID: teamID,
		Kind:   "done",
	})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "lead", messages[0].FromAgent)
	assert.Equal(t, "*", messages[0].ToAgent)
	assert.Equal(t, "final team summary", messages[0].Body)
}

func TestReconcileTerminalRunStateConcurrentCallsPublishOneSummary(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{Status: RunStatusActive})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		ID:      "task-concurrent",
		TeamID:  teamID,
		Title:   "concurrent terminal task",
		Status:  TaskStatusDone,
		Summary: "finished once",
	})
	require.NoError(t, err)
	mailbox := NewMailboxService(store)

	const workers = 8
	start := make(chan struct{})
	errors := make(chan error, workers)
	var waitGroup sync.WaitGroup
	for index := 0; index < workers; index++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			<-start
			_, reconcileErr := ReconcileTerminalRunState(ctx, TerminalRunServices{
				Store:   store,
				Mailbox: mailbox,
			}, teamID)
			errors <- reconcileErr
		}()
	}
	close(start)
	waitGroup.Wait()
	close(errors)
	for reconcileErr := range errors {
		require.NoError(t, reconcileErr)
	}

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	eventCounts := map[string]int{}
	for _, event := range events {
		eventCounts[event.Type]++
	}
	assert.Equal(t, 1, eventCounts["team.completed"])
	assert.Equal(t, 1, eventCounts["team.summary"])

	messages, err := store.ListMail(ctx, MailFilter{TeamID: teamID, Kind: "done"})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Contains(t, messages[0].Body, "finished once")
}

func TestReconcileTerminalRunStatePreservesPartialResults(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{Status: RunStatusActive})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{ID: "task-ok", TeamID: teamID, Title: "successful task", Status: TaskStatusDone, Summary: "kept result"})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{ID: "task-failed", TeamID: teamID, Title: "failed task", Status: TaskStatusFailed, Summary: "retry this"})
	require.NoError(t, err)

	result, err := ReconcileTerminalRunState(ctx, TerminalRunServices{Store: store}, teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, RunStatusPartiallyCompleted, result.Status)
	assert.Contains(t, result.Summary, "kept result")
	assert.Contains(t, result.Summary, "retry this")

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID, EventType: "team.summary"})
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "partially_completed", events[0].Payload["status"])
	assert.Len(t, events[0].Payload["successful_tasks"], 1)
	assert.Len(t, events[0].Payload["failed_tasks"], 1)
	assert.Len(t, events[0].Payload["retryable_tasks"], 1)
}

func TestReconcileTerminalRunStateFailedStillPublishesFallbackSummary(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{Status: RunStatusActive})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{ID: "task-failed", TeamID: teamID, Status: TaskStatusFailed, Summary: "failure evidence"})
	require.NoError(t, err)

	result, err := ReconcileTerminalRunState(ctx, TerminalRunServices{Store: store}, teamID)
	require.NoError(t, err)
	assert.Equal(t, RunStatusFailed, result.Status)
	assert.Equal(t, FinalSummarySourceFallback, result.SummarySource)
	assert.Equal(t, FinalSummaryFallbackPlannerNotConfigured, result.SummaryFallbackReason)
	assert.Contains(t, result.Summary, "failure evidence")

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID, EventType: "team.summary"})
	require.NoError(t, err)
	require.Len(t, events, 1)
}

func TestReconcileTerminalRunStateDoesNotDowngradeTerminalDoneTeam(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		Status:        RunStatusDone,
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		ID:      "task-1",
		TeamID:  teamID,
		Title:   "late failed task",
		Status:  TaskStatusFailed,
		Summary: "context canceled",
	})
	require.NoError(t, err)

	result, err := ReconcileTerminalRunState(ctx, TerminalRunServices{
		Store: store,
	}, teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.Terminal)
	assert.False(t, result.Transition)
	assert.Equal(t, RunStatusDone, result.Status)

	record, err := store.GetRun(ctx, teamID)
	require.NoError(t, err)
	require.NotNil(t, record)
	assert.Equal(t, RunStatusDone, record.Status)

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "team.summary", events[0].Type)
	assert.Equal(t, "done", events[0].Payload["status"])
}

func TestReconcileTerminalRunStateDoesNotCompletePausedCancelledTeam(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		Status: RunStatusPaused,
	})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		ID:      "task-cancelled",
		TeamID:  teamID,
		Title:   "cancelled task",
		Status:  TaskStatusCancelled,
		Summary: "cancelled by user interrupt",
	})
	require.NoError(t, err)

	result, err := ReconcileTerminalRunState(ctx, TerminalRunServices{
		Store: store,
	}, teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Terminal)
	assert.False(t, result.Transition)
	assert.Equal(t, RunStatusPaused, result.Status)

	record, err := store.GetRun(ctx, teamID)
	require.NoError(t, err)
	require.NotNil(t, record)
	assert.Equal(t, RunStatusPaused, record.Status)

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	assert.Empty(t, events)
}

func TestReconcileTerminalRunStateDoesNotCompleteEmptyActiveTeam(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		Status: RunStatusActive,
	})
	require.NoError(t, err)

	result, err := ReconcileTerminalRunState(ctx, TerminalRunServices{
		Store: store,
	}, teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Terminal)
	assert.False(t, result.Transition)

	record, err := store.GetRun(ctx, teamID)
	require.NoError(t, err)
	require.NotNil(t, record)
	assert.Equal(t, RunStatusActive, record.Status)

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	assert.Empty(t, events)
}

func TestReconcileTerminalRunStateWaitsForReclaimPendingTask(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{Status: RunStatusActive})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		ID:           "task-reclaim-pending",
		TeamID:       teamID,
		Status:       TaskStatusReclaimPending,
		FencingToken: "attempt-token",
	})
	require.NoError(t, err)

	result, err := ReconcileTerminalRunState(ctx, TerminalRunServices{Store: store}, teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Terminal, "team must stay active during the reclaim grace window")

	record, err := store.GetRun(ctx, teamID)
	require.NoError(t, err)
	require.NotNil(t, record)
	assert.Equal(t, RunStatusActive, record.Status)
}

func TestReconcileTerminalRunStateWaitsForBusyTeammate(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		Status: RunStatusActive,
	})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:     "mate-busy",
		TeamID: teamID,
		State:  RunWorkerStateBusy,
	})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		ID:      "task-1",
		TeamID:  teamID,
		Title:   "done task",
		Status:  TaskStatusDone,
		Summary: "finished",
	})
	require.NoError(t, err)

	result, err := ReconcileTerminalRunState(ctx, TerminalRunServices{
		Store: store,
	}, teamID)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Terminal)

	record, err := store.GetRun(ctx, teamID)
	require.NoError(t, err)
	require.NotNil(t, record)
	assert.Equal(t, RunStatusActive, record.Status)

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	assert.Empty(t, events)
}

func TestReconcileTerminalRunStatePublishesFallbackSummaryFailureMetadata(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		Status:        RunStatusActive,
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		ID:      "task-1",
		TeamID:  teamID,
		Title:   "done task",
		Status:  TaskStatusDone,
		Summary: "finished",
	})
	require.NoError(t, err)

	planner := &LeadPlanner{
		Sessions: &staticSessionClient{
			result: &SessionResult{
				Success:   false,
				Error:     "prompt preflight budget exceeded",
				TraceID:   "trace-terminal-summary-preflight",
				ErrorType: "prompt_preflight",
				ErrorMetadata: map[string]interface{}{
					"failure_reason_code":         "prompt_still_exceeds_budget_after_compaction",
					"replacement_history_applied": true,
				},
			},
			err: assert.AnError,
		},
		Store: store,
	}
	mailbox := NewMailboxService(store)

	result, err := ReconcileTerminalRunState(ctx, TerminalRunServices{
		Store:   store,
		Planner: planner,
		Mailbox: mailbox,
	}, teamID)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.True(t, result.Terminal)
	assert.True(t, result.Transition)
	assert.Equal(t, RunStatusDone, result.Status)
	assert.Equal(t, FinalSummarySourceFallback, result.SummarySource)
	assert.True(t, result.SummaryUsedFallback)
	assert.Equal(t, FinalSummaryFallbackLeadSessionError, result.SummaryFallbackReason)
	assert.Equal(t, "trace-terminal-summary-preflight", result.SummaryTraceID)
	assert.Equal(t, "prompt_preflight", result.SummaryErrorType)
	assert.Equal(t, "prompt_still_exceeds_budget_after_compaction", result.SummaryErrorMetadata["failure_reason_code"])
	assert.Equal(t, true, result.SummaryErrorMetadata["replacement_history_applied"])
	assert.Contains(t, result.Summary, "Team "+teamID+" summary:")
	assert.Contains(t, result.Summary, "finished")

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	require.Len(t, events, 3)
	assert.Equal(t, "team.completed", events[0].Type)
	assert.Equal(t, "team.summary.failed", events[1].Type)
	assert.Equal(t, "team.summary", events[2].Type)
	assert.Equal(t, "prompt_preflight", events[1].Payload["error_type"])
	assert.Equal(t, FinalSummaryFallbackLeadSessionError, events[1].Payload["fallback_reason"])
	assert.Equal(t, "trace-terminal-summary-preflight", events[1].Payload["trace_id"])
	assert.Equal(t, "prompt_still_exceeds_budget_after_compaction", events[1].Payload["failure_reason_code"])
	assert.Equal(t, FinalSummarySourceFallback, events[2].Payload["summary_source"])
	assert.Equal(t, true, events[2].Payload["used_fallback"])
	assert.Equal(t, FinalSummaryFallbackLeadSessionError, events[2].Payload["fallback_reason"])
	assert.Equal(t, "prompt_preflight", events[2].Payload["error_type"])
	assert.Equal(t, "trace-terminal-summary-preflight", events[2].Payload["trace_id"])

	messages, err := store.ListMail(ctx, MailFilter{
		TeamID: teamID,
		Kind:   "done",
	})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, result.Summary, messages[0].Body)
}
