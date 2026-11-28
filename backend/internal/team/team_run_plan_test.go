package team

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTeamPlanRunTestFixture(t *testing.T) (*SQLiteStore, *TeamPlan, *TeamPlanRevision) {
	t.Helper()
	store, _, blueprintRevision := newPublishedTeamPlanFixture(t)
	plan, revision, err := store.CompileTeamPlan(
		context.Background(),
		teamPlanCompileRequestFor(blueprintRevision, "team-run-plan-fixture"),
	)
	require.NoError(t, err)
	require.NotNil(t, plan)
	require.NotNil(t, revision)
	return store, plan, revision
}

func teamRunPlanRuntimeConfig() json.RawMessage {
	return json.RawMessage(`{
		"strategy":"guided",
		"lead_session_id":"session-lead",
		"instructions":"Execute only the pinned Plan tasks.",
		"members":[
			{"id":"lead","name":"Lead","session_id":"session-lead","state":"idle"},
			{"id":"backend","name":"Backend","session_id":"session-backend","state":"idle"}
		]
	}`)
}

func TestSQLiteTeamRunDraftPinsPlanRevisionAndProjectsItThroughLegacyRuntime(t *testing.T) {
	ctx := context.Background()
	store, plan, revision := newTeamPlanRunTestFixture(t)
	request := TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		PlanID:         plan.ID,
		PlanRevision:   revision.Revision,
		Goal:           "Ship the feature",
		Config:         teamRunPlanRuntimeConfig(),
		IdempotencyKey: "team-run-from-pinned-plan",
		RequestID:      "plan-run-request",
	}

	run, err := store.CreateTeamRunDraft(ctx, request)
	require.NoError(t, err)
	require.NotNil(t, run)
	assert.Empty(t, run.DefinitionID)
	assert.Equal(t, plan.ID, run.PlanID)
	assert.Equal(t, revision.Revision, run.PlanRevision)
	assert.Equal(t, revision.ID, run.PlanRevisionID)
	assert.Equal(t, revision.ContentHash, run.PlanContentHash)
	assert.Equal(t, revision.BlueprintDefinitionID, run.BlueprintDefinitionID)
	assert.Equal(t, revision.BlueprintVersion, run.BlueprintVersion)
	assert.Equal(t, revision.BlueprintRevisionID, run.BlueprintRevisionID)
	assert.Equal(t, revision.BlueprintContentHash, run.BlueprintContentHash)

	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	assert.Equal(t, plan.ID, envelope.PlanID)
	assert.Equal(t, revision.Revision, envelope.PlanRevision)
	assert.Equal(t, revision.ID, envelope.PlanRevisionID)
	assert.Equal(t, revision.ContentHash, envelope.PlanContentHash)
	assert.Equal(t, revision.BlueprintDefinitionID, envelope.BlueprintDefinitionID)
	assert.Equal(t, revision.BlueprintVersion, envelope.BlueprintVersion)
	assert.Equal(t, revision.BlueprintRevisionID, envelope.BlueprintRevisionID)
	assert.Equal(t, revision.BlueprintContentHash, envelope.BlueprintContentHash)
	assert.JSONEq(t, string(revision.Config), string(envelope.PlanConfig))
	assert.Equal(t, revision.ResolvedProfiles, envelope.ResolvedProfiles)
	assert.Equal(t, revision.ResolvedWorkflow, envelope.ResolvedWorkflow)

	var executableConfig teamRunStartConfig
	require.NoError(t, json.Unmarshal(envelope.Config, &executableConfig))
	require.Len(t, executableConfig.Members, 2)
	require.Len(t, executableConfig.Tasks, 2)
	assert.Equal(t, "discovery.scope", executableConfig.Tasks[0].ID)
	assert.Equal(t, "Define the scope for Ship the feature", executableConfig.Tasks[0].Goal)
	assert.Equal(t, "lead", executableConfig.Tasks[0].Assignee)
	assert.Equal(t, "implementation.build", executableConfig.Tasks[1].ID)
	assert.Equal(t, "backend", executableConfig.Tasks[1].Assignee)
	require.Len(t, executableConfig.Dependencies, 1)
	assert.Equal(t, "implementation.build", executableConfig.Dependencies[0].TaskID)
	assert.Equal(t, "discovery.scope", executableConfig.Dependencies[0].DependsOnID)

	preview, err := PreviewTeamRunPrompt(*run, "lead", "discovery.scope")
	require.NoError(t, err)
	assert.Contains(t, preview.Composition.EffectivePrompt, "Define the scope for Ship the feature")

	// A later compile may advance the Plan registry, but this Run remains
	// pinned to revision 1 and its already-frozen executable task graph.
	blueprintRevision, err := store.GetTeamDefinitionVersion(
		ctx, "owner-a", "workspace-a", revision.BlueprintDefinitionID, revision.BlueprintVersion,
	)
	require.NoError(t, err)
	require.NotNil(t, blueprintRevision)
	appendRequest := teamPlanCompileRequestFor(blueprintRevision, "team-run-plan-revision-2")
	appendRequest.PlanID = plan.ID
	appendRequest.ExpectedRevision = revision.Revision
	appendRequest.Goal = "Ship a changed feature"
	_, revisionTwo, err := store.CompileTeamPlan(ctx, appendRequest)
	require.NoError(t, err)
	require.Equal(t, int64(2), revisionTwo.Revision)
	require.NotEqual(t, revision.ContentHash, revisionTwo.ContentHash)

	replayedDraft, err := store.CreateTeamRunDraft(ctx, request)
	require.NoError(t, err)
	require.NotNil(t, replayedDraft)
	assert.Equal(t, run.ID, replayedDraft.ID)
	assert.Equal(t, run.SnapshotChecksum, replayedDraft.SnapshotChecksum)

	// Reloading the Run validates the persisted snapshot without consulting the
	// current Plan revision.
	reloaded, err := store.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, err)
	require.NotNil(t, reloaded)
	assert.Equal(t, revision.ID, reloaded.PlanRevisionID)
	assert.Equal(t, revision.ContentHash, reloaded.PlanContentHash)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-plan-derived-run",
		RequestID:       "start-plan-run-request",
	})
	require.NoError(t, err)
	require.NotNil(t, started)
	assert.Equal(t, plan.ID, started.PlanID)
	assert.Equal(t, revision.Revision, started.PlanRevision)

	tasks, err := store.ListTasks(ctx, TaskFilter{TeamID: started.LegacyTeamID})
	require.NoError(t, err)
	require.Len(t, tasks, 2)
	tasksByTitle := make(map[string]Task, len(tasks))
	for _, task := range tasks {
		tasksByTitle[task.Title] = task
	}
	scopeTask, ok := tasksByTitle["scope"]
	require.True(t, ok)
	assert.Equal(t, "Define the scope for Ship the feature", scopeTask.Goal)
	buildTask, ok := tasksByTitle["build"]
	require.True(t, ok)
	assert.Equal(t, "Implement the approved scope", buildTask.Goal)
	require.NotNil(t, buildTask.Assignee)
	backendMate, err := store.GetTeammate(ctx, *buildTask.Assignee)
	require.NoError(t, err)
	require.NotNil(t, backendMate)
	assert.Equal(t, "Backend", backendMate.Name)

	dependencies, err := store.ListTaskDependencyRecords(ctx, TaskDependencyFilter{TaskID: buildTask.ID})
	require.NoError(t, err)
	require.Len(t, dependencies, 1)
	assert.Equal(t, scopeTask.ID, dependencies[0].DependsOnID)

	replayedStart, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-plan-derived-run",
		RequestID:       "start-plan-run-replay",
	})
	require.NoError(t, err)
	assert.Equal(t, started.ID, replayedStart.ID)
	assert.Equal(t, started.LegacyTeamID, replayedStart.LegacyTeamID)
	assert.Equal(t, started.EventSeq, replayedStart.EventSeq)
}

func TestSQLiteTeamRunDraftPlanScopeRevisionAndRuntimeConfigValidation(t *testing.T) {
	ctx := context.Background()
	store, plan, revision := newTeamPlanRunTestFixture(t)

	base := TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		PlanID:         plan.ID,
		PlanRevision:   1,
		Goal:           "Ship the feature",
		Config:         teamRunPlanRuntimeConfig(),
		IdempotencyKey: "team-run-plan-invalid-base",
	}

	foreignOwner := base
	foreignOwner.OwnerID = "owner-b"
	foreignOwner.IdempotencyKey = "team-run-plan-foreign-owner"
	_, err := store.CreateTeamRunDraft(ctx, foreignOwner)
	require.ErrorIs(t, err, ErrTeamPlanNotFound)

	foreignWorkspace := base
	foreignWorkspace.WorkspaceID = "workspace-b"
	foreignWorkspace.IdempotencyKey = "team-run-plan-foreign-workspace"
	_, err = store.CreateTeamRunDraft(ctx, foreignWorkspace)
	require.ErrorIs(t, err, ErrTeamPlanNotFound)

	missingPlan := base
	missingPlan.PlanID = "missing-plan"
	missingPlan.IdempotencyKey = "team-run-plan-missing-plan"
	_, err = store.CreateTeamRunDraft(ctx, missingPlan)
	require.ErrorIs(t, err, ErrTeamPlanNotFound)

	missingRevision := base
	missingRevision.PlanRevision = 99
	missingRevision.IdempotencyKey = "team-run-plan-missing-revision"
	_, err = store.CreateTeamRunDraft(ctx, missingRevision)
	require.ErrorIs(t, err, ErrTeamPlanRevisionNotFound)

	tamperedRevision := *revision
	var planConfig TeamPlanConfig
	require.NoError(t, json.Unmarshal(tamperedRevision.Config, &planConfig))
	planConfig.Tasks[0].Goal = "Changed without changing the content hash"
	tamperedConfig, err := json.Marshal(planConfig)
	require.NoError(t, err)
	canonicalTamperedConfig, _, findings := ValidateTeamPlanJSON(tamperedConfig)
	tamperedRevision.Config = canonicalTamperedConfig
	require.Empty(t, findings)
	_, _, err = validateTeamPlanRevisionForRun(&tamperedRevision)
	require.ErrorIs(t, err, ErrTeamPlanInvalid)

	tests := []struct {
		field string
		value string
	}{
		{field: "tasks", value: `[]`},
		{field: "dependencies", value: `[]`},
		{field: "gates", value: `[]`},
		{field: "role_assignments", value: `[]`},
		{field: "plan_config", value: `{}`},
		{field: "plan_id", value: `"other-plan"`},
		{field: "plan_revision", value: `99`},
	}
	for _, test := range tests {
		t.Run("reject runtime "+test.field, func(t *testing.T) {
			request := base
			request.IdempotencyKey = "team-run-plan-runtime-" + test.field
			var config map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(request.Config, &config))
			config[test.field] = json.RawMessage(test.value)
			request.Config, err = json.Marshal(config)
			require.NoError(t, err)

			_, err := store.CreateTeamRunDraft(ctx, request)
			require.ErrorIs(t, err, ErrTeamRunPlanInvalid)
			var validationErr *TeamRunPlanValidationError
			require.True(t, errors.As(err, &validationErr))
			require.Len(t, validationErr.Findings, 1)
			assert.Equal(t, "config."+test.field, validationErr.Findings[0].Path)
		})
	}
}

func TestTeamRunPlanSnapshotRejectsExecutableTaskTampering(t *testing.T) {
	ctx := context.Background()
	store, plan, revision := newTeamPlanRunTestFixture(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:        "owner-a",
		WorkspaceID:    "workspace-a",
		PlanID:         plan.ID,
		PlanRevision:   revision.Revision,
		Goal:           "Ship the feature",
		Config:         teamRunPlanRuntimeConfig(),
		IdempotencyKey: "team-run-plan-snapshot-integrity",
	})
	require.NoError(t, err)

	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	var config map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(envelope.Config, &config))
	config["tasks"] = json.RawMessage(`[{"id":"forged.task","title":"Forged","goal":"not in the pinned Plan"}]`)
	envelope.Config, err = json.Marshal(config)
	require.NoError(t, err)
	tamperedSnapshot, err := json.Marshal(envelope)
	require.NoError(t, err)

	tamperedRun := *run
	tamperedRun.Snapshot = tamperedSnapshot
	tamperedRun.SnapshotChecksum = digestTeamResource(tamperedSnapshot)
	_, err = PreviewTeamRunPrompt(tamperedRun, "lead", "forged.task")
	require.ErrorIs(t, err, ErrTeamRunSnapshotCorrupt)

	_, err = store.db.ExecContext(ctx, `
		UPDATE team_runs SET config_snapshot_json = ?, snapshot_checksum = ?
		WHERE owner_id = ? AND id = ?
	`, string(tamperedSnapshot), tamperedRun.SnapshotChecksum, run.OwnerID, run.ID)
	require.NoError(t, err)
	_, err = store.GetTeamRun(ctx, run.OwnerID, run.ID)
	require.ErrorIs(t, err, ErrTeamRunSnapshotCorrupt)
}
