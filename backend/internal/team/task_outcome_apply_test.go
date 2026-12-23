package team

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

func TestApplyBlockedTaskOutcomeBlocksAndReplans(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "blocked task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)

	result, err := ApplyBlockedTaskOutcome(ctx, TaskOutcomeApplyServices{
		Store:   store,
		Mailbox: NewMailboxService(store),
		Planner: &LeadPlanner{
			Sessions: &staticSessionClient{
				result: &SessionResult{
					Success: true,
					Output:  `{"tasks":[{"id":"task-followup","title":"follow up","goal":"collect missing info","difficulty":"hard","difficulty_rationale":"Recovery changes shared plan."},{"id":"task-verify","title":"verify follow up","goal":"verify missing info","difficulty":"normal","difficulty_rationale":"Check replan result."}],"dependencies":[{"task":"task-verify","depends_on":"task-followup"}]}`,
				},
			},
			Store: store,
		},
	}, BlockedTaskOutcomeRequest{
		Run: RunRecord{
			ID:            teamID,
			LeadSessionID: "lead-session",
		},
		Task:       *task,
		ReporterID: "mate-1",
		Outcome: TaskOutcomeContract{
			Summary: "waiting on architecture review",
		},
		Route: &TaskExecutionRoute{
			Difficulty:      TaskDifficultyHard,
			Provider:        "remote-strong",
			Model:           "strong-model",
			ReasoningEffort: "high",
			Source:          "difficulty_level",
			Warnings:        []string{"provider_fallback_parent"},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, TaskStatusBlocked, result.Task.Status)
	assert.Equal(t, "waiting on architecture review", result.Summary)
	assert.True(t, result.AutoReplan)
	assert.True(t, result.Replanned())
	require.NotNil(t, result.PlanResult)
	require.Len(t, result.PlanResult.Tasks, 2)
	require.Len(t, result.PlanResult.Dependencies, 1)
	assert.Equal(t, "follow up", result.PlanResult.Tasks[0].Title)
	assert.Equal(t, TaskDifficultyHard, result.PlanResult.Tasks[0].Difficulty)
	assert.Equal(t, "Recovery changes shared plan.", result.PlanResult.Tasks[0].DifficultyRationale)
	require.NotNil(t, result.Message)
	assert.Equal(t, "lead", result.Message.ToAgent)
	assert.Equal(t, "warning", result.Message.Kind)
	assert.Equal(t, TaskLifecycleControlMessageType, result.Message.Metadata["message_type"])
	assert.Equal(t, TaskLifecycleControlAction, result.Message.Metadata["control_action"])
	assert.Equal(t, TaskAssignmentWorkflow, result.Message.Metadata["workflow"])
	assert.Equal(t, TaskLifecycleMailboxKind, result.Message.Metadata["mailbox_kind"])
	assert.Equal(t, "task.blocked", result.Message.Metadata["event_type"])
	assert.Equal(t, taskID, result.Message.Metadata["task_id"])
	assert.Equal(t, "mate-1", result.Message.Metadata["blocked_by"])
	assert.Equal(t, "remote-strong", result.Message.Metadata["route_provider"])
	assert.Equal(t, "strong-model", result.Message.Metadata["route_model"])
	assert.Equal(t, "high", result.Message.Metadata["route_reasoning_effort"])
	assert.Equal(t, "difficulty_level", result.Message.Metadata["route_source"])

	records, err := NewAgentControlTaskRegistry(store).ListAgentControlTasks(ctx, agentcontrol.TaskFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
		Status:   []string{string(TaskStatusPending)},
	})
	require.NoError(t, err)
	require.Len(t, records, 2)
	recordTitles := []string{records[0].Title, records[1].Title}
	assert.Contains(t, recordTitles, "follow up")
	assert.Contains(t, recordTitles, "verify follow up")
	difficultyByTitle := map[string]string{}
	rationaleByTitle := map[string]string{}
	for _, record := range records {
		assert.Equal(t, agentcontrol.WorkflowSpawnTeam, record.Workflow)
		difficultyByTitle[record.Title] = record.Difficulty
		rationaleByTitle[record.Title] = record.DifficultyRationale
	}
	assert.Equal(t, TaskDifficultyHard, difficultyByTitle["follow up"])
	assert.Equal(t, "Recovery changes shared plan.", rationaleByTitle["follow up"])
	assert.Equal(t, TaskDifficultyNormal, difficultyByTitle["verify follow up"])
	assert.Equal(t, "Check replan result.", rationaleByTitle["verify follow up"])
	deps, err := store.ListTaskDependencies(ctx, result.PlanResult.Dependencies[0].TaskID)
	require.NoError(t, err)
	require.Equal(t, []string{result.PlanResult.Dependencies[0].DependsOnID}, deps)

	mate, err := store.GetRunWorker(ctx, "mate-1")
	require.NoError(t, err)
	require.NotNil(t, mate)
	assert.Equal(t, RunWorkerStateBlocked, mate.State)
}

func TestApplyBlockedTaskOutcomeDoesNotExpandProductRunPlan(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	runID := "trun_product-replan"
	_, err := store.CreateRun(ctx, RunRecord{
		ID:            runID,
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   runID,
		Title:    "frozen plan task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)

	plannerSession := &staticSessionClient{result: &SessionResult{
		Success: true,
		Output:  `{"tasks":[{"id":"follow-up","title":"follow up","goal":"recover blocked work"}]}`,
	}}
	result, err := ApplyBlockedTaskOutcome(ctx, TaskOutcomeApplyServices{
		Store: store,
		Planner: &LeadPlanner{
			Sessions: plannerSession,
			Store:    store,
		},
	}, BlockedTaskOutcomeRequest{
		Run:        RunRecord{ID: runID, LeadSessionID: "lead-session"},
		Task:       *task,
		ReporterID: assignee,
		Outcome:    TaskOutcomeContract{Summary: "waiting for required input"},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, TaskStatusBlocked, result.Task.Status)
	assert.False(t, result.AutoReplan)
	assert.Nil(t, result.PlanResult)
	assert.Contains(t, result.ReplanError, "Plan is frozen")
	assert.Empty(t, plannerSession.prompt, "product Run block must not ask the Lead to expand the frozen task graph")

	tasks, err := store.ListTasks(ctx, TaskFilter{TeamID: runID})
	require.NoError(t, err)
	require.Len(t, tasks, 1, "blocking a product Run task must not persist an unprojected follow-up task")
}

func TestApplyBlockedTaskOutcomeHandoffSkipsReplan(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session-1",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-2",
		TeamID:    teamID,
		SessionID: "mate-session-2",
		State:     RunWorkerStateIdle,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "handoff task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)

	result, err := ApplyBlockedTaskOutcome(ctx, TaskOutcomeApplyServices{
		Store:   store,
		Mailbox: NewMailboxService(store),
		Planner: &LeadPlanner{
			Sessions: &staticSessionClient{
				result: &SessionResult{
					Success: true,
					Output:  `{"tasks":[{"id":"should-not-run","title":"unused","goal":"unused"}]}`,
				},
			},
			Store: store,
		},
	}, BlockedTaskOutcomeRequest{
		Run: RunRecord{
			ID:            teamID,
			LeadSessionID: "lead-session",
		},
		Task:       *task,
		ReporterID: "mate-1",
		Outcome: TaskOutcomeContract{
			Status:    TaskOutcomeHandoff,
			Summary:   "pass to reviewer",
			Blocker:   "need review",
			HandoffTo: "mate-2",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, TaskStatusBlocked, result.Task.Status)
	assert.Equal(t, "mate-2", result.HandoffTo)
	assert.False(t, result.AutoReplan)
	assert.False(t, result.Replanned())
	assert.Nil(t, result.PlanResult)
	require.NotNil(t, result.Message)
	assert.Equal(t, "mate-2", result.Message.ToAgent)
	assert.Equal(t, "handoff", result.Message.Kind)
	assert.Equal(t, TaskLifecycleControlMessageType, result.Message.Metadata["message_type"])
	assert.Equal(t, TaskLifecycleControlAction, result.Message.Metadata["control_action"])
	assert.Equal(t, TaskAssignmentWorkflow, result.Message.Metadata["workflow"])
	assert.Equal(t, TaskLifecycleMailboxKind, result.Message.Metadata["mailbox_kind"])
	assert.Equal(t, "task.handoff", result.Message.Metadata["event_type"])
	assert.Equal(t, "mate-2", result.Message.Metadata["handoff_to"])
	assert.Equal(t, taskID, result.Message.Metadata["task_id"])
}

func TestApplyBlockedTaskOutcomeCapturesStructuredReplanFailure(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "blocked task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)

	result, err := ApplyBlockedTaskOutcome(ctx, TaskOutcomeApplyServices{
		Store:   store,
		Mailbox: NewMailboxService(store),
		Planner: &LeadPlanner{
			Sessions: &staticSessionClient{
				result: &SessionResult{
					Success:   false,
					Error:     "prompt preflight budget exceeded",
					TraceID:   "trace-replan-preflight",
					ErrorType: "prompt_preflight",
					ErrorMetadata: map[string]interface{}{
						"failure_reason_code":         "prompt_still_exceeds_budget_after_compaction",
						"replacement_history_applied": true,
					},
				},
				err: assert.AnError,
			},
			Store: store,
		},
	}, BlockedTaskOutcomeRequest{
		Run: RunRecord{
			ID:            teamID,
			LeadSessionID: "lead-session",
		},
		Task:       *task,
		ReporterID: "mate-1",
		Outcome: TaskOutcomeContract{
			Summary: "waiting on architecture review",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "trace-replan-preflight", result.ReplanTraceID)
	assert.Equal(t, "prompt_preflight", result.ReplanErrorType)
	assert.Equal(t, "prompt_still_exceeds_budget_after_compaction", result.ReplanErrorMetadata["failure_reason_code"])
	assert.Equal(t, true, result.ReplanErrorMetadata["replacement_history_applied"])
	assert.Contains(t, result.ReplanError, "assert.AnError")
	assert.Nil(t, result.PlanResult)
}

func TestApplyTerminalTaskOutcomeReleasesTaskAndSetsResultRef(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "terminal task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	registry := NewAgentControlTaskRegistry(store)
	wakeFilter := agentcontrol.TaskWakeFilter{
		Workflow: agentcontrol.WorkflowSpawnTeam,
		TeamID:   teamID,
	}
	startSeq, err := registry.LastAgentControlTaskWakeSeq(ctx, wakeFilter)
	require.NoError(t, err)

	resultRef := "artifact://build-1"
	result, err := ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{
		Store: store,
	}, TerminalTaskOutcomeRequest{
		Task:          *task,
		ReporterID:    "mate-1",
		ResultRef:     &resultRef,
		DefaultStatus: TaskOutcomeDone,
		Outcome: TaskOutcomeContract{
			Summary: "artifact published",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, TaskStatusDone, result.Status)
	assert.Equal(t, "artifact published", result.Summary)
	require.NotNil(t, result.Task.ResultRef)
	assert.Equal(t, "artifact://build-1", *result.Task.ResultRef)
	assert.Nil(t, result.Task.Assignee)
	assert.Nil(t, result.Task.LeaseUntil)

	mate, err := store.GetRunWorker(ctx, "mate-1")
	require.NoError(t, err)
	require.NotNil(t, mate)
	assert.Equal(t, RunWorkerStateIdle, mate.State)

	seq, err := registry.LastAgentControlTaskWakeSeq(ctx, wakeFilter)
	require.NoError(t, err)
	assert.Equal(t, startSeq+1, seq)

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "task.completed", events[0].Type)
	assert.Equal(t, taskID, events[0].Payload["task_id"])
	assert.Equal(t, "mate-1", events[0].Payload["assignee"])
	assert.Equal(t, "artifact published", events[0].Payload["summary"])
	assert.Equal(t, "artifact://build-1", events[0].Payload["result_ref"])
}

func TestApplyTerminalTaskOutcomeRequiresAttemptTokenForClaimedTask(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     RunWorkerStateIdle,
	})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "claimed terminal task",
		Status: TaskStatusReady,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)

	record, claimed, err := NewAgentControlTaskRegistry(store).ClaimAgentControlTask(ctx, agentcontrol.TaskClaimRequest{
		ID:              taskID,
		Workflow:        agentcontrol.WorkflowSpawnTeam,
		TeamID:          teamID,
		Assignee:        "mate-1",
		ExpectedVersion: task.Version,
		LeaseUntil:      time.Now().UTC().Add(time.Minute),
	})
	require.NoError(t, err)
	require.True(t, claimed)
	require.NotNil(t, record)
	require.NotEmpty(t, record.FencingToken)

	claimedTask, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, claimedTask)
	_, err = ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{Store: store}, TerminalTaskOutcomeRequest{
		Task:          *claimedTask,
		ReporterID:    "mate-spoofed",
		DefaultStatus: TaskOutcomeDone,
		Outcome:       TaskOutcomeContract{Summary: "unauthorized completion"},
		RequestID:     "request-stale-terminal",
	})
	require.ErrorIs(t, err, agentcontrol.ErrTaskFencingMismatch)

	unchanged, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, unchanged)
	require.Equal(t, TaskStatusRunning, unchanged.Status)
	require.Equal(t, record.FencingToken, unchanged.FencingToken)

	rejected, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID, EventType: TaskOutcomeRejectedEvent})
	require.NoError(t, err)
	require.Len(t, rejected, 1)
	assert.Equal(t, "task.outcome.rejected", rejected[0].Type)
	assert.Equal(t, taskID, rejected[0].Payload["task_id"])
	assert.Equal(t, float64(TaskOutcomeRejectedEventSchemaVersion), rejected[0].Payload["schema_version"])
	assert.Equal(t, "fencing_token_mismatch", rejected[0].Payload["rejection_reason_code"])
	assert.Equal(t, "rejected", rejected[0].Payload["apply_result"])
	assert.Equal(t, "mate-1", rejected[0].Payload["assignee"])
	assert.Equal(t, "mate-spoofed", rejected[0].Payload["reported_by_claim"])
	assert.NotContains(t, rejected[0].Payload, "reported_by")
	assert.Equal(t, "request-stale-terminal", rejected[0].Payload["request_id"])
	assert.NotContains(t, rejected[0].Payload, "fencing_token")
	assert.NotContains(t, rejected[0].Payload, "summary")
}

func TestApplyBlockedTaskOutcomePersistsRejectedFencingEvent(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "stale blocked outcome",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	teamRecord, err := store.GetRun(ctx, teamID)
	require.NoError(t, err)
	require.NotNil(t, teamRecord)

	_, err = ApplyBlockedTaskOutcome(ctx, TaskOutcomeApplyServices{Store: store}, BlockedTaskOutcomeRequest{
		Run:          *teamRecord,
		Task:         *task,
		ReporterID:   assignee,
		FencingToken: "stale-attempt-token",
		Outcome: TaskOutcomeContract{
			Status:  TaskOutcomeBlocked,
			Summary: "blocked by stale attempt",
			Blocker: "stale attempt",
		},
		RequestID: "request-stale-blocked",
	})
	require.ErrorIs(t, err, agentcontrol.ErrTaskFencingMismatch)

	unchanged, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, unchanged)
	require.Equal(t, TaskStatusRunning, unchanged.Status)

	rejected, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID, EventType: TaskOutcomeRejectedEvent})
	require.NoError(t, err)
	require.Len(t, rejected, 1)
	assert.Equal(t, "task.outcome.rejected", rejected[0].Type)
	assert.Equal(t, "blocked", rejected[0].Payload["outcome_status"])
	assert.Equal(t, "fencing_token_mismatch", rejected[0].Payload["rejection_reason_code"])
	assert.Equal(t, "request-stale-blocked", rejected[0].Payload["request_id"])
	assert.NotContains(t, rejected[0].Payload, "fencing_token")
}

func TestRejectedTaskOutcomeEventSurvivesSQLiteReopen(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "team-outcome-rejection.db")
	store, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "persist rejected outcome",
		Status: TaskStatusRunning,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)

	_, err = ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{Store: store}, TerminalTaskOutcomeRequest{
		Task:          *task,
		FencingToken:  "stale-attempt-token",
		DefaultStatus: TaskOutcomeDone,
		Outcome:       TaskOutcomeContract{Summary: "must not be applied"},
		RequestID:     "request-persisted-rejection",
	})
	require.ErrorIs(t, err, agentcontrol.ErrTaskFencingMismatch)
	rejected, err := store.ListTeamEvents(ctx, TeamEventFilter{
		TeamID:    teamID,
		EventType: TaskOutcomeRejectedEvent,
	})
	require.NoError(t, err)
	require.Len(t, rejected, 1)
	rejectedSeq := rejected[0].Seq
	require.NoError(t, store.Close())

	reopened, err := NewSQLiteStore(&StoreConfig{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })

	unchanged, err := reopened.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, unchanged)
	assert.Equal(t, TaskStatusRunning, unchanged.Status)

	replayed, err := reopened.ListTeamEvents(ctx, TeamEventFilter{
		TeamID:    teamID,
		EventType: TaskOutcomeRejectedEvent,
	})
	require.NoError(t, err)
	require.Len(t, replayed, 1)
	assert.Equal(t, rejectedSeq, replayed[0].Seq)
	assert.Equal(t, "request-persisted-rejection", replayed[0].Payload["request_id"])
	assert.Equal(t, "fencing_token_mismatch", replayed[0].Payload["rejection_reason_code"])

	nextSeq, err := reopened.AppendTeamEvent(ctx, TeamEvent{
		TeamID:  teamID,
		Type:    "team.test.sequence",
		Payload: map[string]interface{}{"after_reopen": true},
	})
	require.NoError(t, err)
	assert.Equal(t, rejectedSeq+1, nextSeq)
}

func TestApplyTerminalTaskOutcomeDistinguishesIdempotentReplayFromTerminalConflict(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "terminal replay",
		Status: TaskStatusDone,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)

	_, err = ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{Store: store}, TerminalTaskOutcomeRequest{
		Task:          *task,
		DefaultStatus: TaskOutcomeDone,
		Outcome:       TaskOutcomeContract{Summary: "same terminal state replay"},
		RequestID:     "request-same-terminal-replay",
	})
	require.NoError(t, err)

	rejected, err := store.ListTeamEvents(ctx, TeamEventFilter{
		TeamID:    teamID,
		EventType: TaskOutcomeRejectedEvent,
	})
	require.NoError(t, err)
	require.Empty(t, rejected)

	_, err = ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{Store: store}, TerminalTaskOutcomeRequest{
		Task:          *task,
		DefaultStatus: TaskOutcomeFailed,
		Outcome:       TaskOutcomeContract{Summary: "conflicting terminal state"},
		RequestID:     "request-conflicting-terminal",
	})
	require.Error(t, err)

	current, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, current)
	assert.Equal(t, TaskStatusDone, current.Status)

	rejected, err = store.ListTeamEvents(ctx, TeamEventFilter{
		TeamID:    teamID,
		EventType: TaskOutcomeRejectedEvent,
	})
	require.NoError(t, err)
	require.Len(t, rejected, 1)
	assert.Equal(t, "task_already_terminal", rejected[0].Payload["rejection_reason_code"])
	assert.Equal(t, "request-conflicting-terminal", rejected[0].Payload["request_id"])
}

func TestApplyTerminalTaskOutcomePublishesRouteMetadata(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "routed terminal task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)

	_, err = ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{
		Store: store,
	}, TerminalTaskOutcomeRequest{
		Task:          *task,
		ReporterID:    "mate-1",
		DefaultStatus: TaskOutcomeDone,
		Outcome: TaskOutcomeContract{
			Summary: "routed result",
		},
		Route: &TaskExecutionRoute{
			Difficulty:          TaskDifficultyHard,
			DifficultySource:    "explicit",
			DifficultyRationale: "Touches route projection.",
			Provider:            "remote-strong",
			Model:               "strong-model",
			ReasoningEffort:     "high",
			Source:              "difficulty_level",
			Warnings:            []string{"budget_tokens_capped_by_route"},
			FallbackUsed:        true,
			FallbackReason:      "provider_fallback_parent",
			Attempt:             2,
		},
	})
	require.NoError(t, err)

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	require.Len(t, events, 1)
	payload := events[0].Payload
	assert.Equal(t, "task.completed", events[0].Type)
	assert.Equal(t, taskID, payload["task_id"])
	assert.Equal(t, "routed result", payload["summary"])
	assert.Equal(t, TaskDifficultyHard, payload["difficulty"])
	assert.Equal(t, "explicit", payload["difficulty_source"])
	assert.Equal(t, "Touches route projection.", payload["difficulty_rationale"])
	assert.Equal(t, "remote-strong", payload["route_provider"])
	assert.Equal(t, "strong-model", payload["route_model"])
	assert.Equal(t, "high", payload["route_reasoning_effort"])
	assert.Equal(t, "difficulty_level", payload["route_source"])
	assert.Equal(t, []interface{}{"budget_tokens_capped_by_route"}, payload["route_warnings"])
	assert.Equal(t, true, payload["fallback_used"])
	assert.Equal(t, "provider_fallback_parent", payload["fallback_reason"])
	assert.Equal(t, float64(2), payload["route_attempt"])
}

func TestApplyTerminalTaskOutcomePublishesTerminalTaskEventOnce(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	events := NewTeamEventBus()

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "terminal task",
		Status: TaskStatusRunning,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)

	var published []TeamEvent
	events.Subscribe("", func(event TeamEvent) {
		published = append(published, event)
	})

	_, err = ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{
		Store:  store,
		Events: events,
	}, TerminalTaskOutcomeRequest{
		Task:          *task,
		ReporterID:    "mate-1",
		DefaultStatus: TaskOutcomeFailed,
		Outcome: TaskOutcomeContract{
			Summary: "preflight failed",
		},
		TraceID:   "trace-1",
		Error:     "prompt preflight budget exceeded",
		ErrorType: "prompt_preflight",
		ErrorMetadata: map[string]interface{}{
			"failure_reason_code": "prompt_still_exceeds_budget_after_compaction",
		},
	})
	require.NoError(t, err)

	updated, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	_, err = ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{
		Store:  store,
		Events: events,
	}, TerminalTaskOutcomeRequest{
		Task:          *updated,
		ReporterID:    "mate-1",
		DefaultStatus: TaskOutcomeFailed,
		Outcome: TaskOutcomeContract{
			Summary: "duplicate failed",
		},
	})
	require.NoError(t, err)

	persisted, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	require.Len(t, persisted, 1)
	assert.Equal(t, "task.failed", persisted[0].Type)
	assert.Equal(t, taskID, persisted[0].Payload["task_id"])
	assert.Equal(t, "mate-1", persisted[0].Payload["assignee"])
	assert.Equal(t, "trace-1", persisted[0].Payload["trace_id"])
	assert.Equal(t, "prompt_preflight", persisted[0].Payload["error_type"])
	assert.Equal(t, "prompt_still_exceeds_budget_after_compaction", persisted[0].Payload["failure_reason_code"])
	require.Len(t, published, 1)
	assert.Equal(t, "task.failed", published[0].Type)
}

func TestApplyTerminalTaskOutcomeConcurrentReplayPublishesEventOnce(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	events := NewTeamEventBus()

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "concurrent terminal task",
		Status: TaskStatusRunning,
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)

	published := make(chan TeamEvent, 2)
	events.Subscribe("", func(event TeamEvent) {
		published <- event
	})
	start := make(chan struct{})
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, applyErr := ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{
				Store:  store,
				Events: events,
			}, TerminalTaskOutcomeRequest{
				Task:          *task,
				DefaultStatus: TaskOutcomeDone,
				Outcome:       TaskOutcomeContract{Summary: "concurrent replay"},
			})
			errs <- applyErr
		}()
	}
	close(start)
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)

	persisted, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	require.Len(t, persisted, 1)
	require.Equal(t, "task.completed", persisted[0].Type)
	require.Equal(t, taskID, persisted[0].Payload["task_id"])
	require.Len(t, published, 1)
}
