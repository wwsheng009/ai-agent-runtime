package team

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type gateRunFixture struct {
	store  *SQLiteStore
	run    *TeamRun
	teamID string
	scope  Task
	build  Task
	review Task
	gate   TeamRunGate
}

func newGateRunFixture(t *testing.T) gateRunFixture {
	t.Helper()
	return newConfiguredGateRunFixture(t, validTeamWorkflowConfig(), teamRunPlanRuntimeConfig())
}

func newConfiguredGateRunFixture(t *testing.T, workflow, runtime json.RawMessage) gateRunFixture {
	t.Helper()
	ctx := context.Background()
	store, definition, _ := newPublishedTeamPlanWithWorkflow(t, workflow)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:                 "owner-a",
		WorkspaceID:             "workspace-a",
		TemplateID:              definition.ID,
		ExpectedTemplateVersion: definition.Version,
		Goal:                    "Ship the feature",
		Config:                  runtime,
		IdempotencyKey:          "gate-run-fixture",
	})
	require.NoError(t, err)
	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "gate-run-start",
	})
	require.NoError(t, err)
	require.NotEmpty(t, started.ID)

	tasks, err := store.ListTasks(ctx, TaskFilter{TeamID: started.ID})
	require.NoError(t, err)
	fixture := gateRunFixture{store: store, run: started, teamID: started.ID}
	for _, task := range tasks {
		switch {
		case task.TaskType == "review_gate":
			fixture.review = task
		case task.Title == "build":
			fixture.build = task
		case task.Title == "scope":
			fixture.scope = task
		}
	}
	require.NotEmpty(t, fixture.review.ID)
	require.NotEmpty(t, fixture.build.ID)
	require.NotEmpty(t, fixture.scope.ID)

	gates, err := store.ListTeamRunGates(ctx, "owner-a", "workspace-a", run.ID)
	require.NoError(t, err)
	require.Len(t, gates, 1)
	fixture.gate = gates[0]
	return fixture
}

func (f gateRunFixture) complete(t *testing.T, task Task) {
	t.Helper()
	_, err := ApplyTerminalTaskOutcome(context.Background(), TaskOutcomeApplyServices{Store: f.store}, TerminalTaskOutcomeRequest{
		Task:            task,
		Outcome:         TaskOutcomeContract{Status: TaskOutcomeDone, Summary: "done"},
		DefaultStatus:   TaskOutcomeDone,
		SkipStateUpdate: true,
	})
	require.NoError(t, err)
}

func (f gateRunFixture) completeReview(t *testing.T, reviewTaskID string, outcome TaskOutcomeContract) {
	t.Helper()
	ctx := context.Background()
	task, err := f.store.GetTask(ctx, reviewTaskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	if outcome.Status == "" {
		outcome.Status = TaskOutcomeDone
	}
	if outcome.Summary == "" {
		outcome.Summary = "review complete"
	}
	_, err = ApplyTerminalTaskOutcome(ctx, TaskOutcomeApplyServices{Store: f.store}, TerminalTaskOutcomeRequest{
		Task:            *task,
		Outcome:         outcome,
		DefaultStatus:   TaskOutcomeDone,
		SkipStateUpdate: true,
	})
	require.NoError(t, err)
}

func (f gateRunFixture) markReady(t *testing.T) {
	t.Helper()
	_, err := f.store.MarkAgentControlTaskRecordsReady(context.Background(), f.teamID)
	require.NoError(t, err)
}

func (f gateRunFixture) listGates(t *testing.T) []TeamRunGate {
	t.Helper()
	gates, err := f.store.ListTeamRunGates(context.Background(), "owner-a", "workspace-a", f.run.ID)
	require.NoError(t, err)
	return gates
}

func (f gateRunFixture) findTaskByType(t *testing.T, taskType string) Task {
	t.Helper()
	tasks, err := f.store.ListTasks(context.Background(), TaskFilter{TeamID: f.teamID})
	require.NoError(t, err)
	for _, task := range tasks {
		if task.TaskType == taskType {
			return task
		}
	}
	t.Fatalf("task with type %q not found", taskType)
	return Task{}
}

func TestTeamRunGateApprovedAndBlockedOutcomes(t *testing.T) {
	t.Run("approved", func(t *testing.T) {
		f := newGateRunFixture(t)
		f.complete(t, f.scope)
		f.markReady(t)
		f.complete(t, f.build)
		f.markReady(t)

		gates := f.listGates(t)
		require.Len(t, gates, 1)
		assert.Equal(t, TeamRunGateStatusWaitingReview, gates[0].Status)

		f.completeReview(t, f.review.ID, TaskOutcomeContract{
			ReviewVerdict:  "approved",
			ReviewEvidence: []string{"go test ./internal/team"},
		})
		gates = f.listGates(t)
		assert.Equal(t, TeamRunGateStatusApproved, gates[0].Status)
		assert.Equal(t, "approved", gates[0].Verdict)

		tasks, err := f.store.ListTasks(context.Background(), TaskFilter{TeamID: f.teamID})
		require.NoError(t, err)
		assert.Len(t, tasks, 3, "an approved gate must not create fix/review tasks")
	})

	t.Run("blocked", func(t *testing.T) {
		f := newGateRunFixture(t)
		f.complete(t, f.scope)
		f.markReady(t)
		f.complete(t, f.build)
		f.markReady(t)
		f.completeReview(t, f.review.ID, TaskOutcomeContract{
			ReviewVerdict: "blocked",
			ReviewEvidence: []string{
				"compilation fails",
			},
		})
		gates := f.listGates(t)
		assert.Equal(t, TeamRunGateStatusFailed, gates[0].Status)
		assert.Equal(t, "blocked", gates[0].Verdict)

		result, err := ReconcileTerminalTeamState(context.Background(), TerminalTeamServices{
			Store:               f.store,
			IgnoreBusyTeammates: true,
		}, f.teamID)
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.True(t, result.Terminal)
		assert.Equal(t, TeamStatusPartiallyCompleted, result.Status,
			"completed phase work plus a failed gate must not report the Team as fully done")
	})

	t.Run("review task failure without verdict", func(t *testing.T) {
		f := newGateRunFixture(t)
		f.complete(t, f.scope)
		f.markReady(t)
		f.complete(t, f.build)
		f.markReady(t)
		reviewTask, err := f.store.GetTask(context.Background(), f.review.ID)
		require.NoError(t, err)
		require.NotNil(t, reviewTask)
		_, err = ApplyTerminalTaskOutcome(context.Background(), TaskOutcomeApplyServices{Store: f.store}, TerminalTaskOutcomeRequest{
			Task:            *reviewTask,
			DefaultStatus:   TaskOutcomeFailed,
			SkipStateUpdate: true,
			Outcome:         TaskOutcomeContract{Summary: "review runtime failed"},
		})
		require.NoError(t, err)

		gates := f.listGates(t)
		assert.Equal(t, TeamRunGateStatusFailed, gates[0].Status)
		require.Len(t, gates[0].Findings, 1)
		assert.Contains(t, gates[0].Findings[0].Summary, "review runtime failed")
		tasks, err := f.store.ListTasks(context.Background(), TaskFilter{TeamID: f.teamID})
		require.NoError(t, err)
		assert.Len(t, tasks, 3, "a failed review must not create rework tasks")
	})
}

func TestTeamRunGateChangesRequestedCreatesBoundedReworkAndExhausts(t *testing.T) {
	f := newGateRunFixture(t)
	f.complete(t, f.scope)
	f.markReady(t)
	f.complete(t, f.build)
	f.markReady(t)
	f.completeReview(t, f.review.ID, TaskOutcomeContract{
		ReviewVerdict: "changes_requested",
		ReviewFindings: []TaskReviewFinding{
			{Severity: "high", Summary: "Add the missing error path", File: "service.go", Line: 42},
		},
	})

	gates := f.listGates(t)
	require.Len(t, gates, 1)
	assert.Equal(t, TeamRunGateStatusFixRequired, gates[0].Status)
	assert.Equal(t, 1, gates[0].FixCycle)
	require.NotEmpty(t, gates[0].ReviewTaskID)
	assert.NotEqual(t, f.review.ID, gates[0].ReviewTaskID)
	require.Len(t, gates[0].Findings, 1)
	assert.Equal(t, "Add the missing error path", gates[0].Findings[0].Summary)

	tasks, err := f.store.ListTasks(context.Background(), TaskFilter{TeamID: f.teamID})
	require.NoError(t, err)
	require.Len(t, tasks, 5)
	gateFix := f.findTaskByType(t, "gate_fix")
	gateReview := f.findTaskByType(t, "review_gate")
	assert.NotEqual(t, f.review.ID, gateReview.ID)
	assert.Contains(t, gateFix.Goal, "Add the missing error path")
	require.NotNil(t, gateFix.Assignee)
	require.NotNil(t, gateReview.Assignee)
	assert.NotEqual(t, *gateFix.Assignee, *gateReview.Assignee)

	f.markReady(t)
	f.complete(t, gateFix)
	f.markReady(t)
	gates = f.listGates(t)
	assert.Equal(t, TeamRunGateStatusWaitingReview, gates[0].Status)

	// Cycle two is still within max_fix_cycles=2.
	f.completeReview(t, gateReview.ID, TaskOutcomeContract{
		ReviewVerdict: "changes_requested",
		ReviewFindings: []TaskReviewFinding{
			{Summary: "The first fix regressed another branch"},
		},
	})
	gates = f.listGates(t)
	assert.Equal(t, TeamRunGateStatusFixRequired, gates[0].Status)
	assert.Equal(t, 2, gates[0].FixCycle)
	tasks, err = f.store.ListTasks(context.Background(), TaskFilter{TeamID: f.teamID})
	require.NoError(t, err)
	require.Len(t, tasks, 7)

	// Cycle three exceeds the bound. The gate becomes terminal and no further
	// fix/review tasks are appended.
	var latestFix Task
	for _, task := range tasks {
		if task.TaskType == "gate_fix" && task.Status == TaskStatusPending {
			latestFix = task
			break
		}
	}
	require.NotEmpty(t, latestFix.ID)
	latestReviewID := gates[0].ReviewTaskID
	require.NotEmpty(t, latestReviewID)
	f.markReady(t)
	f.complete(t, latestFix)
	f.markReady(t)
	f.completeReview(t, latestReviewID, TaskOutcomeContract{
		ReviewVerdict: "changes_requested",
		ReviewFindings: []TaskReviewFinding{
			{Summary: "Still incomplete"},
		},
	})
	gates = f.listGates(t)
	assert.Equal(t, TeamRunGateStatusFailed, gates[0].Status)
	assert.Equal(t, "changes_requested", gates[0].Verdict)
	assert.Equal(t, 2, gates[0].FixCycle)
	tasks, err = f.store.ListTasks(context.Background(), TaskFilter{TeamID: f.teamID})
	require.NoError(t, err)
	assert.Len(t, tasks, 7)

	// A late approval for the same exhaustion review must not reopen a
	// terminal gate.
	f.completeReview(t, latestReviewID, TaskOutcomeContract{ReviewVerdict: "approved"})
	gates = f.listGates(t)
	assert.Equal(t, TeamRunGateStatusFailed, gates[0].Status)
}
func TestTeamRunGateFixFailureClosesReviewGate(t *testing.T) {
	f := newGateRunFixture(t)
	f.complete(t, f.scope)
	f.markReady(t)
	f.complete(t, f.build)
	f.markReady(t)
	f.completeReview(t, f.review.ID, TaskOutcomeContract{
		ReviewVerdict: "changes_requested",
		ReviewFindings: []TaskReviewFinding{
			{Summary: "Fix the failing branch"},
		},
	})
	gates := f.listGates(t)
	require.Len(t, gates, 1)
	require.Equal(t, TeamRunGateStatusFixRequired, gates[0].Status)

	gateFix := f.findTaskByType(t, "gate_fix")
	_, err := ApplyTerminalTaskOutcome(context.Background(), TaskOutcomeApplyServices{Store: f.store}, TerminalTaskOutcomeRequest{
		Task:            gateFix,
		DefaultStatus:   TaskOutcomeFailed,
		SkipStateUpdate: true,
		Outcome:         TaskOutcomeContract{Summary: "fix runtime failed"},
	})
	require.NoError(t, err)
	failures, err := ReconcileFailedTaskDependencies(context.Background(), f.store, f.teamID)
	require.NoError(t, err)
	require.NotEmpty(t, failures, "the pending re-review must fail when its fix dependency fails")

	gates = f.listGates(t)
	assert.Equal(t, TeamRunGateStatusFailed, gates[0].Status)
	require.NotEmpty(t, gates[0].Findings)
	assert.Contains(t, gates[0].Findings[0].Summary, "dependency")
}
