package team

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func newOptionalReviewerDraft(t *testing.T) (*SQLiteStore, *TeamRun, TeamPlanConfig) {
	t.Helper()
	ctx := context.Background()
	var workflow TeamWorkflowConfig
	require.NoError(t, json.Unmarshal(validTeamWorkflowConfig(), &workflow))
	phase := &workflow.Phases[1]
	phase.TaskTemplates = append(phase.TaskTemplates, TeamWorkflowTaskTemplate{
		TaskKey: "extra-review", Role: "backend", GoalTemplate: "Review additional coverage", Required: false,
		Deliverables: []string{"coverage"}, DependsOn: []string{"discovery.scope"},
	})
	raw, err := json.Marshal(workflow)
	require.NoError(t, err)
	store, definition, revision := newPublishedTeamPlanWithWorkflow(t, raw)
	compilation, err := CompileTeamPlanFromTemplate(revision, "Ship the feature")
	require.NoError(t, err)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a",
		TemplateID: definition.ID, ExpectedTemplateVersion: definition.Version,
		Goal: "Ship the feature", Config: teamRunPlanRuntimeConfig(), IdempotencyKey: "legacy-review-run",
	})
	require.NoError(t, err)

	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	require.Equal(t, compilation.ContentHash, run.PlanContentHash)

	// A missing field would also decode to false, but is not this legacy case.
	require.Contains(t, string(envelope.PlanConfig), `"required":false`)
	var frozen TeamPlanConfig
	require.NoError(t, json.Unmarshal(envelope.PlanConfig, &frozen))
	var optional []string
	for _, task := range frozen.Tasks {
		if !task.Required {
			optional = append(optional, task.ID)
		}
	}
	require.Equal(t, []string{"implementation.extra-review"}, optional)
	return store, run, frozen
}

func startReviewerPolicyRun(t *testing.T, store *SQLiteStore, run *TeamRun, wantBestEffort bool) (gateRunFixture, Task) {
	t.Helper()
	ctx := context.Background()
	// Observe the actual preflight tasks, not the unrelated route strictness flag.
	previewed := make(map[string]bool)
	store.SetTeamRunRouteResolver(preflightRouteResolverFunc(func(_ context.Context, req TaskRouteRequest) (*TaskRouteResolution, error) {
		previewed[req.Task.ID] = req.Task.BestEffort
		return &TaskRouteResolution{Route: &TaskExecutionRoute{Provider: "preview"}}, nil
	}))
	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
	})
	store.SetTeamRunRouteResolver(nil)
	require.NoError(t, err)
	require.True(t, report.Ready, "%+v", report.Findings)
	require.Equal(t, run.SnapshotSchema, report.SnapshotSchema)
	require.Len(t, previewed, 4)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
		ExpectedVersion: run.Version, IdempotencyKey: "start-legacy-review",
	})
	require.NoError(t, err)
	require.NotEmpty(t, started.ID)
	require.Equal(t, run.SnapshotSchema, started.SnapshotSchema)
	require.Equal(t, run.SnapshotChecksum, started.SnapshotChecksum)

	tasks, err := store.ListTasks(ctx, TaskFilter{TeamID: started.ID})
	require.NoError(t, err)
	require.Len(t, tasks, 4)
	byTitle := make(map[string]Task)
	for _, task := range tasks {
		byTitle[task.Title] = task
	}
	f := gateRunFixture{
		store: store, run: started, teamID: started.ID,
		scope: byTitle["scope"], build: byTitle["build"], review: byTitle["review"],
	}
	reviewer := byTitle["extra-review"]
	want := map[string]bool{f.scope.ID: false, f.build.ID: false, f.review.ID: false, reviewer.ID: wantBestEffort}
	require.NotContains(t, want, "", "missing projected task")
	require.Equal(t, want, previewed, "preflight task policies")
	requireStoredTaskPolicies(t, store, f.teamID, want)
	return f, reviewer
}

func TestTeamRunDraftPlanUpdateKeepsCurrentSchema(t *testing.T) {
	ctx := context.Background()
	store, run, plan := newOptionalReviewerDraft(t)
	const editedGoal = "Review coverage of error paths"
	for i := range plan.Tasks {
		if plan.Tasks[i].ID == "implementation.extra-review" {
			plan.Tasks[i].Goal = editedGoal
		}
	}
	updated, err := store.UpdateTeamRunPlan(ctx, TeamRunPlanUpdateRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
		ExpectedVersion: run.Version, PlanConfig: mustMarshalTeamPlan(plan),
	})
	require.NoError(t, err)
	require.NotNil(t, updated)
	var updatedEnvelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(updated.Snapshot, &updatedEnvelope))
	require.Equal(t, TeamRunPlanSourceManual, updatedEnvelope.PlanSource)
	require.Equal(t, digestTeamResource(updatedEnvelope.PlanConfig), updated.PlanContentHash)

	edited, err := store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.NoError(t, err)
	require.NotNil(t, edited)
	require.Equal(t, run.Version+1, edited.Version)
	require.Equal(t, TeamRunSnapshotSchemaVersion, edited.SnapshotSchema)
	require.NotEqual(t, run.SnapshotChecksum, edited.SnapshotChecksum)
	require.Equal(t, digestTeamResource(edited.Snapshot), edited.SnapshotChecksum)
	_, reviewer := startReviewerPolicyRun(t, store, edited, true)
	require.Equal(t, editedGoal, reviewer.Goal)
}

func TestTeamRunRejectsStaleSnapshotChecksum(t *testing.T) {
	ctx := context.Background()
	store, run, _ := newOptionalReviewerDraft(t)
	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	envelope.Goal = "Tampered after checksum"
	snapshot, err := json.Marshal(envelope)
	require.NoError(t, err)
	_, err = store.db.ExecContext(ctx, `
		UPDATE team_runs SET config_snapshot_json = ?
		WHERE owner_id = ? AND id = ?
	`, string(snapshot), run.OwnerID, run.ID)
	require.NoError(t, err)
	_, err = store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
	})
	require.ErrorIs(t, err, ErrTeamRunSnapshotCorrupt)
	_, err = store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
		ExpectedVersion: run.Version, IdempotencyKey: "start-stale-review",
	})
	require.ErrorIs(t, err, ErrTeamRunSnapshotCorrupt)
}
