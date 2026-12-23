package team

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type budgetRunFixture struct {
	store  *SQLiteStore
	run    *TeamRun
	teamID string
	tasks  []Task
}

func newBudgetRunFixture(t *testing.T, budgetJSON string) budgetRunFixture {
	t.Helper()
	ctx := context.Background()
	store, definition, _ := newTeamPlanRunTestFixture(t)
	config := json.RawMessage(`{
		"strategy":"guided",
		"lead_session_id":"session-lead",
		"members":[
			{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"},
			{"id":"backend","name":"Backend","session_id":"session-backend","state":"idle"}
		],
		"preferences":{"budget":` + budgetJSON + `}
	}`)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:                 "owner-a",
		WorkspaceID:             "workspace-a",
		TemplateID:              definition.ID,
		ExpectedTemplateVersion: definition.Version,
		Goal:                    "Ship within the frozen budget",
		Config:                  config,
		IdempotencyKey:          "budget-run-fixture-" + budgetJSON,
	})
	require.NoError(t, err)
	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "budget-start-" + budgetJSON,
	})
	require.NoError(t, err)
	tasks, err := store.ListTasks(ctx, TaskFilter{TeamID: started.ID})
	require.NoError(t, err)
	require.NotEmpty(t, tasks)
	return budgetRunFixture{
		store:  store,
		run:    started,
		teamID: started.ID,
		tasks:  tasks,
	}
}

func TestTeamRunBudgetUsageAndExhaustion(t *testing.T) {
	ctx := context.Background()
	fixture := newBudgetRunFixture(t, `{"token_budget":100,"tool_call_budget":5,"wall_time_seconds":3600}`)

	budget, err := fixture.store.GetTeamRunBudget(ctx, "owner-a", "workspace-a", fixture.run.ID)
	require.NoError(t, err)
	require.NotNil(t, budget)
	assert.True(t, budget.Active)
	assert.True(t, budget.Configured)
	assert.Equal(t, int64(100), budget.Limits.TokenBudget)
	assert.Equal(t, int64(5), budget.Limits.ToolCallBudget)
	assert.Equal(t, int64(3600), budget.Limits.WallTimeSeconds)
	assert.Equal(t, int64(0), budget.Used.Tokens)
	require.NotNil(t, budget.Remaining.Tokens)
	assert.Equal(t, int64(100), *budget.Remaining.Tokens)
	assert.False(t, budget.Exhausted)

	task := fixture.tasks[0]
	status, err := fixture.store.RecordTeamRunTaskUsage(ctx, fixture.teamID, TeamRunTaskUsageRecord{
		TaskID:    task.ID,
		AgentID:   "mate-1",
		Attempt:   1,
		Tokens:    60,
		ToolCalls: 2,
		ElapsedMS: 250,
	})
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.Equal(t, int64(60), status.Used.Tokens)
	assert.Equal(t, int64(2), status.Used.ToolCalls)
	require.NotNil(t, status.Remaining.Tokens)
	assert.Equal(t, int64(40), *status.Remaining.Tokens)
	require.NotNil(t, status.Remaining.ToolCalls)
	assert.Equal(t, int64(3), *status.Remaining.ToolCalls)
	assert.False(t, status.Exhausted)

	status, err = fixture.store.RecordTeamRunTaskUsage(ctx, fixture.teamID, TeamRunTaskUsageRecord{
		TaskID:    task.ID,
		AgentID:   "mate-1",
		Attempt:   1,
		Tokens:    110,
		ToolCalls: 6,
		ElapsedMS: 500,
	})
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.True(t, status.Exhausted)
	assert.Equal(t, TeamRunBudgetReasonTokens, status.ExhaustedReason)
	assert.Nil(t, status.ExhaustedAt, "the scheduler owns the durable exhaustion transition")
	marked, err := fixture.store.MarkTeamRunBudgetExhausted(ctx, fixture.teamID, status.ExhaustedReason)
	require.NoError(t, err)
	assert.True(t, marked)

	reloaded, err := fixture.store.GetTeamRunBudget(ctx, "owner-a", "workspace-a", fixture.run.ID)
	require.NoError(t, err)
	require.NotNil(t, reloaded)
	assert.True(t, reloaded.Exhausted)
	assert.Equal(t, TeamRunBudgetReasonTokens, reloaded.ExhaustedReason)
	require.NotNil(t, reloaded.ExhaustedAt)

	otherWorkspace, err := fixture.store.GetTeamRunBudget(ctx, "owner-a", "workspace-b", fixture.run.ID)
	require.ErrorIs(t, err, ErrTeamRunNotFound)
	require.Nil(t, otherWorkspace)
}

func TestTeamRunBudgetFailsOnlyUnstartedTasks(t *testing.T) {
	ctx := context.Background()
	fixture := newBudgetRunFixture(t, `{"token_budget":1}`)
	require.GreaterOrEqual(t, len(fixture.tasks), 2)

	running := fixture.tasks[0]
	require.NoError(t, fixture.store.UpdateTaskStatus(ctx, running.ID, TaskStatusRunning, "already running"))
	_, err := fixture.store.RecordTeamRunTaskUsage(ctx, fixture.teamID, TeamRunTaskUsageRecord{
		TaskID:  running.ID,
		Attempt: 1,
		Tokens:  2,
	})
	require.NoError(t, err)
	marked, err := fixture.store.MarkTeamRunBudgetExhausted(ctx, fixture.teamID, TeamRunBudgetReasonTokens)
	require.NoError(t, err)
	assert.True(t, marked)

	failed, err := fixture.store.FailUnstartedTasksForBudget(ctx, fixture.teamID, TeamRunBudgetReasonTokens)
	require.NoError(t, err)
	require.NotEmpty(t, failed)
	failedIDs := make(map[string]struct{}, len(failed))
	for _, task := range failed {
		failedIDs[task.ID] = struct{}{}
		assert.Equal(t, TaskStatusFailed, task.Status)
		assert.Contains(t, task.Summary, "budget exhausted")
	}
	_, runningFailed := failedIDs[running.ID]
	assert.False(t, runningFailed, "a running task must not be failed by the scheduling budget gate")

	tasks, err := fixture.store.ListTasks(ctx, TaskFilter{TeamID: fixture.teamID})
	require.NoError(t, err)
	for _, task := range tasks {
		if task.ID == running.ID {
			assert.Equal(t, TaskStatusRunning, task.Status)
			continue
		}
		assert.Equal(t, TaskStatusFailed, task.Status)
	}
}

func TestMarkTeamRunBudgetExhaustedTransitionsOnce(t *testing.T) {
	ctx := context.Background()
	fixture := newBudgetRunFixture(t, `{"token_budget":100}`)
	marked, err := fixture.store.MarkTeamRunBudgetExhausted(ctx, fixture.teamID, TeamRunBudgetReasonWallTime)
	require.NoError(t, err)
	assert.True(t, marked)
	marked, err = fixture.store.MarkTeamRunBudgetExhausted(ctx, fixture.teamID, TeamRunBudgetReasonTokens)
	require.NoError(t, err)
	assert.False(t, marked)

	status, err := fixture.store.GetTeamRunBudgetForRun(ctx, fixture.teamID)
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.True(t, status.Exhausted)
	assert.Equal(t, TeamRunBudgetReasonWallTime, status.ExhaustedReason)
	require.NotNil(t, status.ExhaustedAt)
}

func TestTeamRunBudgetWallTimeExhaustion(t *testing.T) {
	ctx := context.Background()
	fixture := newBudgetRunFixture(t, `{"wall_time_seconds":1}`)
	startedAt := time.Now().UTC().Add(-5 * time.Second)
	_, err := fixture.store.db.ExecContext(ctx, `
		UPDATE team_runs SET started_at = ? WHERE id = ?
	`, formatTime(startedAt), fixture.run.ID)
	require.NoError(t, err)

	status, err := fixture.store.GetTeamRunBudget(ctx, "owner-a", "workspace-a", fixture.run.ID)
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.True(t, status.Exhausted)
	assert.Equal(t, TeamRunBudgetReasonWallTime, status.ExhaustedReason)
	assert.GreaterOrEqual(t, status.Used.ElapsedMS, int64(1000))
}

func TestTeamRunBudgetUnsetIsUnlimited(t *testing.T) {
	ctx := context.Background()
	fixture := newBudgetRunFixture(t, `{}`)
	_, err := fixture.store.RecordTeamRunTaskUsage(ctx, fixture.teamID, TeamRunTaskUsageRecord{
		TaskID:    fixture.tasks[0].ID,
		Attempt:   1,
		Tokens:    1_000_000,
		ToolCalls: 10_000,
	})
	require.NoError(t, err)

	status, err := fixture.store.GetTeamRunBudgetForRun(ctx, fixture.teamID)
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.False(t, status.Configured)
	assert.False(t, status.Exhausted)
	assert.Nil(t, status.Remaining.Tokens)
	assert.Nil(t, status.Remaining.ToolCalls)
	assert.Nil(t, status.Remaining.WallTimeMS)
}

func TestOrchestratorRecordsTaskRunUsage(t *testing.T) {
	ctx := context.Background()
	fixture := newBudgetRunFixture(t, `{"token_budget":100,"tool_call_budget":10}`)
	orchestrator := NewOrchestrator(fixture.store, nil, nil)
	orchestrator.recordTaskRunUsage(ctx, fixture.teamID, Assignment{
		Task:   fixture.tasks[0],
		Worker: RunWorker{ID: "mate-1"},
	}, &TaskRunResult{
		ToolCalls: 3,
		Usage:     &types.TokenUsage{TotalTokens: 42},
		Duration:  150 * time.Millisecond,
	})

	status, err := fixture.store.GetTeamRunBudgetForRun(ctx, fixture.teamID)
	require.NoError(t, err)
	require.NotNil(t, status)
	assert.Equal(t, int64(42), status.Used.Tokens)
	assert.Equal(t, int64(3), status.Used.ToolCalls)
	assert.False(t, status.Exhausted)
}

func TestBuildTaskRunResultPreservesBudgetUsage(t *testing.T) {
	result := buildTaskRunResult(&SessionResult{
		Success:   true,
		Output:    "summary: done",
		ToolCalls: 3,
		Usage:     &types.TokenUsage{TotalTokens: 77},
		Duration:  2 * time.Second,
	})
	require.NotNil(t, result)
	assert.Equal(t, 3, result.ToolCalls)
	require.NotNil(t, result.Usage)
	assert.Equal(t, 77, result.Usage.TotalTokens)
	assert.Equal(t, 2*time.Second, result.Duration)
}

type fakeTaskBudgetReader struct {
	status *TeamRunBudgetStatus
}

func (f *fakeTaskBudgetReader) GetTeamRunBudget(context.Context, string, string, string) (*TeamRunBudgetStatus, error) {
	return f.status, nil
}

func (f *fakeTaskBudgetReader) GetTeamRunBudgetForRun(context.Context, string) (*TeamRunBudgetStatus, error) {
	return f.status, nil
}

type capturingBudgetSessionClient struct {
	called  bool
	runMeta *RunMeta
}

func (c *capturingBudgetSessionClient) SubmitPrompt(_ context.Context, _ string, _ string, runMeta *RunMeta) (*SessionResult, error) {
	c.called = true
	c.runMeta = runMeta.Clone()
	return &SessionResult{Success: true, Output: "summary: done"}, nil
}

func TestWorkerRunnerAppliesBudgetWindowAndFailsClosed(t *testing.T) {
	tokens, calls, wallMS := int64(30), int64(4), int64(2_000)
	startedAt := time.Now().Add(-10 * time.Second)
	status := &TeamRunBudgetStatus{
		Configured: true,
		Limits: TeamRunBudgetLimits{
			TokenBudget: 100, ToolCallBudget: 10, WallTimeSeconds: 60,
		},
		Remaining: TeamRunBudgetRemaining{
			Tokens: &tokens, ToolCalls: &calls, WallTimeMS: &wallMS,
		},
		StartedAt: &startedAt,
	}
	client := &capturingBudgetSessionClient{}
	runner := &WorkerRunner{
		Sessions: client,
		Budget:   &fakeTaskBudgetReader{status: status},
	}
	_, err := runner.StartTask(context.Background(), RunRecord{ID: "team-budget"}, RunWorker{
		ID: "mate-1", Name: "Mate", SessionID: "session-1",
	}, Task{ID: "task-1", TeamID: "team-budget", Title: "Build", Goal: "Build"})
	require.NoError(t, err)
	require.True(t, client.called)
	require.NotNil(t, client.runMeta)
	assert.Equal(t, 30, client.runMeta.BudgetTokens)
	assert.Equal(t, 4, client.runMeta.MaxToolCalls)
	assert.Equal(t, 2*time.Second, client.runMeta.MaxRunDuration)
	require.NotNil(t, client.runMeta.Deadline)
	assert.Equal(t, startedAt.Add(60*time.Second), *client.runMeta.Deadline)

	status.Exhausted = true
	status.ExhaustedReason = TeamRunBudgetReasonTokens
	exhaustedClient := &capturingBudgetSessionClient{}
	exhaustedRunner := &WorkerRunner{
		Sessions: exhaustedClient,
		Budget:   &fakeTaskBudgetReader{status: status},
	}
	result, err := exhaustedRunner.StartTask(context.Background(), RunRecord{ID: "team-budget"}, RunWorker{
		ID: "mate-1", Name: "Mate", SessionID: "session-1",
	}, Task{ID: "task-2", TeamID: "team-budget", Title: "Build", Goal: "Build"})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Success)
	assert.Equal(t, "task_budget_exhausted", result.ErrorType)
	assert.False(t, exhaustedClient.called)
}

func TestOrchestratorBudgetExhaustionTerminatesWithoutPlannerSummary(t *testing.T) {
	ctx := context.Background()
	fixture := newBudgetRunFixture(t, `{"token_budget":1}`)
	task := fixture.tasks[0]
	_, err := fixture.store.RecordTeamRunTaskUsage(ctx, fixture.teamID, TeamRunTaskUsageRecord{
		TaskID:  task.ID,
		Attempt: 1,
		Tokens:  3,
	})
	require.NoError(t, err)

	events := NewTeamEventBus()
	orchestrator := NewOrchestrator(fixture.store, nil, nil)
	orchestrator.Events = events
	require.NoError(t, orchestrator.tick(ctx, fixture.teamID))

	teamRecord, err := fixture.store.GetRun(ctx, fixture.teamID)
	require.NoError(t, err)
	require.NotNil(t, teamRecord)
	assert.Equal(t, RunStatusFailed, teamRecord.Status)

	budgetEvents, err := fixture.store.ListTeamEvents(ctx, TeamEventFilter{
		TeamID: fixture.teamID, EventType: TeamRunBudgetExhaustedEvent, Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, budgetEvents, 1)
	assert.Equal(t, true, budgetEvents[0].Payload["exhausted"])

	summaryEvents, err := fixture.store.ListTeamEvents(ctx, TeamEventFilter{
		TeamID: fixture.teamID, EventType: "team.summary", Limit: 10,
	})
	require.NoError(t, err)
	require.NotEmpty(t, summaryEvents)
	assert.Equal(t, FinalSummaryFallbackBudgetExhausted, summaryEvents[len(summaryEvents)-1].Payload["fallback_reason"])

	// A second tick must not publish another budget exhaustion event.
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, orchestrator.tick(ctx, fixture.teamID))
	budgetEvents, err = fixture.store.ListTeamEvents(ctx, TeamEventFilter{
		TeamID: fixture.teamID, EventType: TeamRunBudgetExhaustedEvent, Limit: 10,
	})
	require.NoError(t, err)
	assert.Len(t, budgetEvents, 1)
}
