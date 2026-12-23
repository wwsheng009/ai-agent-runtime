package team

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTeamPlanRunTestFixture(t *testing.T) (*SQLiteStore, *TeamTemplate, *TeamTemplateVersion) {
	t.Helper()
	return newPublishedTeamPlanFixture(t)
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

func newWorkflowRunCreateRequest(definition *TeamTemplate, config json.RawMessage, key string) TeamRunCreateRequest {
	return TeamRunCreateRequest{
		OwnerID:                 "owner-a",
		WorkspaceID:             "workspace-a",
		TemplateID:              definition.ID,
		ExpectedTemplateVersion: definition.Version,
		Goal:                    "Ship the feature",
		Config:                  config,
		IdempotencyKey:          key,
	}
}

func TestSQLiteTeamRunDraftCompilesWorkflowPlanIntoSnapshot(t *testing.T) {
	ctx := context.Background()
	store, definition, revision := newTeamPlanRunTestFixture(t)
	request := newWorkflowRunCreateRequest(definition, teamRunPlanRuntimeConfig(), "team-run-from-workflow-blueprint")
	request.RequestID = "workflow-run-request"

	run, err := store.CreateTeamRunDraft(ctx, request)
	require.NoError(t, err)
	require.NotNil(t, run)
	compilation, err := CompileTeamPlanFromTemplate(revision, "Ship the feature")
	require.NoError(t, err)
	assert.Equal(t, definition.ID, run.TemplateID)
	assert.Equal(t, compilation.ContentHash, run.PlanContentHash)
	require.NotNil(t, run.TemplateVersion)
	assert.Equal(t, revision.Version, *run.TemplateVersion)
	assert.Equal(t, revision.ID, run.TemplateRevisionID)
	assert.Equal(t, revision.ContentHash, run.TemplateContentHash)

	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	assert.Equal(t, TeamRunPlanSourceCompiled, envelope.PlanSource)
	assert.Equal(t, compilation.ContentHash, envelope.PlanContentHash)
	assert.Equal(t, definition.ID, envelope.TemplateID)
	require.NotNil(t, envelope.TemplateVersion)
	assert.Equal(t, revision.Version, *envelope.TemplateVersion)
	assert.Equal(t, revision.ID, envelope.TemplateRevisionID)
	assert.Equal(t, revision.ContentHash, envelope.TemplateContentHash)
	assert.JSONEq(t, string(compilation.Canonical), string(envelope.PlanConfig))
	var blueprint TeamTemplateConfig
	require.NoError(t, json.Unmarshal(envelope.TemplateConfig, &blueprint))
	require.NotNil(t, blueprint.Workflow)
	assert.Equal(t, "feature-delivery", blueprint.Workflow.WorkflowKey)

	var executableConfig teamRunStartConfig
	require.NoError(t, json.Unmarshal(envelope.Config, &executableConfig))
	require.Len(t, executableConfig.Members, 2)
	require.Len(t, executableConfig.Tasks, 3)
	assert.Equal(t, "discovery.scope", executableConfig.Tasks[0].ID)
	assert.Equal(t, "Define the scope for Ship the feature", executableConfig.Tasks[0].Goal)
	assert.Equal(t, "lead", executableConfig.Tasks[0].Assignee)
	assert.Equal(t, "implementation.build", executableConfig.Tasks[1].ID)
	assert.Equal(t, "backend", executableConfig.Tasks[1].Assignee)
	assert.Equal(t, "implementation.review", executableConfig.Tasks[2].ID)
	assert.Equal(t, "review_gate", executableConfig.Tasks[2].TaskType)
	assert.Equal(t, "implementation-review", executableConfig.Tasks[2].TaskSubject)
	require.Len(t, executableConfig.Dependencies, 2)
	assert.Equal(t, "implementation.build", executableConfig.Dependencies[0].TaskID)
	assert.Equal(t, "discovery.scope", executableConfig.Dependencies[0].DependsOnID)
	assert.Equal(t, "implementation.review", executableConfig.Dependencies[1].TaskID)
	assert.Equal(t, "implementation.build", executableConfig.Dependencies[1].DependsOnID)

	preview, err := PreviewTeamRunPrompt(*run, "lead", "discovery.scope")
	require.NoError(t, err)
	assert.Contains(t, preview.Composition.EffectivePrompt, "Define the scope for Ship the feature")

	replayedDraft, err := store.CreateTeamRunDraft(ctx, request)
	require.NoError(t, err)
	require.NotNil(t, replayedDraft)
	assert.Equal(t, run.ID, replayedDraft.ID)
	assert.Equal(t, run.SnapshotChecksum, replayedDraft.SnapshotChecksum)
}

func TestTeamRunPlanFrozenRoleFeedsPreviewAndTeammateExecution(t *testing.T) {
	ctx := context.Background()
	store, definition, _ := newTeamPlanRunTestFixture(t)
	run, err := store.CreateTeamRunDraft(ctx, newWorkflowRunCreateRequest(
		definition, teamRunPlanRuntimeConfig(), "team-run-plan-frozen-profile",
	))
	require.NoError(t, err)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		IdempotencyKey:  "start-plan-frozen-profile",
	})
	require.NoError(t, err)
	require.NotNil(t, started)

	preview, err := PreviewTeamRunPrompt(*started, "backend", "implementation.build")
	require.NoError(t, err)
	require.NotNil(t, preview)
	assert.Contains(t, preview.Composition.EffectivePrompt, "Backend Engineer")
	assert.Contains(t, preview.Composition.EffectivePrompt, "Work as a focused member of the Team.")
	assert.Empty(t, preview.Composition.Manifest.UnavailableSections)

	tasks, err := store.ListTasks(ctx, TaskFilter{TeamID: started.ID})
	require.NoError(t, err)
	var buildTask Task
	for _, candidate := range tasks {
		if candidate.Title == "build" {
			buildTask = candidate
			break
		}
	}
	require.NotEmpty(t, buildTask.ID)
	require.NotNil(t, buildTask.Assignee)
	backendMate, err := store.GetRunWorker(ctx, *buildTask.Assignee)
	require.NoError(t, err)
	require.NotNil(t, backendMate)

	mutableTask := buildTask
	mutableTask.Title = "Mutable task title must not override the Run snapshot"
	mutableTask.Goal = "Mutable task goal must not override the Run snapshot"
	mutableTask.ReadPaths = []string{"mutable/read"}
	mutableTask.WritePaths = []string{"mutable/write"}
	client := &capturingSessionClient{
		result: &SessionResult{Success: true, Output: "summary: completed"},
	}
	result, err := (&WorkerRunner{Sessions: client}).StartTask(ctx, *mustGetTeam(t, store, started.ID), *backendMate, mutableTask)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Contains(t, client.prompt, "Backend Engineer")
	assert.Contains(t, client.prompt, "Work as a focused member of the Team.")
	assert.NotContains(t, client.prompt, "Mutable task title must not override the Run snapshot")
	assert.NotContains(t, client.prompt, "Mutable task goal must not override the Run snapshot")
	assert.NotContains(t, client.prompt, "mutable/read")
	assert.NotContains(t, client.prompt, "mutable/write")
	assert.Contains(t, client.prompt, preview.Composition.EffectivePrompt)
	assert.Contains(t, client.prompt, "Implement the approved scope")
	assert.Equal(t, 1, strings.Count(client.prompt, "Implement the approved scope"))
	assert.Equal(t, 1, strings.Count(client.prompt, "Task specification"))
	assert.Contains(t, client.prompt, "Plan task ID: implementation.build")
	assert.Contains(t, client.prompt, "Never pass a Plan task ID")
	assert.NotContains(t, client.prompt, "Current task:")
	assert.Contains(t, client.prompt, "Treat the immutable Run snapshot task specification above as authoritative")
	assert.Contains(t, client.prompt, "Use team_task_report for done/failed/blocked/handoff outcomes")
	assert.NotContains(t, client.prompt, "block_current_task")
}

func mustGetTeam(t *testing.T, store *SQLiteStore, teamID string) *RunRecord {
	t.Helper()
	team, err := store.GetRun(context.Background(), teamID)
	require.NoError(t, err)
	require.NotNil(t, team)
	return team
}

func TestSQLiteTeamRunDraftWorkflowScopeAndRuntimeConfigValidation(t *testing.T) {
	ctx := context.Background()
	store, definition, revision := newTeamPlanRunTestFixture(t)

	base := newWorkflowRunCreateRequest(definition, teamRunPlanRuntimeConfig(), "team-run-plan-invalid-base")

	foreignOwner := base
	foreignOwner.OwnerID = "owner-b"
	foreignOwner.IdempotencyKey = "team-run-plan-foreign-owner"
	_, err := store.CreateTeamRunDraft(ctx, foreignOwner)
	require.ErrorIs(t, err, ErrTeamTemplateNotFound)

	foreignWorkspace := base
	foreignWorkspace.WorkspaceID = "workspace-b"
	foreignWorkspace.IdempotencyKey = "team-run-plan-foreign-workspace"
	_, err = store.CreateTeamRunDraft(ctx, foreignWorkspace)
	require.ErrorIs(t, err, ErrTeamTemplateNotFound)

	compilation, err := CompileTeamPlanFromTemplate(revision, "Ship the feature")
	require.NoError(t, err)
	var planConfig TeamPlanConfig
	require.NoError(t, json.Unmarshal(compilation.Canonical, &planConfig))
	planConfig.Tasks[0].Goal = "Changed without changing the content hash"
	tamperedConfig, err := json.Marshal(planConfig)
	require.NoError(t, err)
	canonicalTamperedConfig, _, findings := ValidateTeamPlanJSON(tamperedConfig)
	require.Empty(t, findings)
	var blueprint TeamTemplateConfig
	require.NoError(t, json.Unmarshal(revision.Config, &blueprint))
	require.NotNil(t, blueprint.Workflow)
	_, _, err = validateCompiledTeamPlanSnapshot(
		revision.TemplateID,
		revision.Version,
		revision.ID,
		revision.ContentHash,
		compilation.ContentHash,
		blueprint.Workflow,
		canonicalTamperedConfig,
	)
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

	unpublished, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Name:        "Unpublished workflow team",
		Config:      validTeamTemplateConfigConfigWithWorkflow("feature-delivery"),
	})
	require.NoError(t, err)
	_, err = store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:                 "owner-a",
		WorkspaceID:             "workspace-a",
		TemplateID:              unpublished.ID,
		ExpectedTemplateVersion: unpublished.Version,
		Goal:                    "Ship the feature",
		IdempotencyKey:          "team-run-unpublished-workflow",
	})
	require.ErrorIs(t, err, ErrTeamResourceInvalid)

	nonWorkflow, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		Name:        "Definition only team",
		Config:      validTeamTemplateConfigConfig(),
	})
	require.NoError(t, err)
	_, err = store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:                 "owner-a",
		WorkspaceID:             "workspace-a",
		TemplateID:              nonWorkflow.ID,
		ExpectedTemplateVersion: nonWorkflow.Version,
		Goal:                    "Ship the feature",
		Config:                  json.RawMessage(`{"routing_override":{"provider":"x"}}`),
		IdempotencyKey:          "team-run-non-workflow-runtime-config",
	})
	require.ErrorIs(t, err, ErrTeamResourceInvalid)
}

func TestTeamRunPlanSnapshotRejectsExecutableTaskTampering(t *testing.T) {
	ctx := context.Background()
	store, definition, _ := newTeamPlanRunTestFixture(t)
	run, err := store.CreateTeamRunDraft(ctx, newWorkflowRunCreateRequest(
		definition, teamRunPlanRuntimeConfig(), "team-run-plan-snapshot-integrity",
	))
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

func TestPreviewTeamRunPromptRejectsTaskAssigneeMismatch(t *testing.T) {
	ctx := context.Background()
	store, definition, _ := newTeamPlanRunTestFixture(t)
	run, err := store.CreateTeamRunDraft(ctx, newWorkflowRunCreateRequest(
		definition, teamRunPlanRuntimeConfig(), "team-run-plan-preview-assignee",
	))
	require.NoError(t, err)

	_, err = PreviewTeamRunPrompt(*run, "lead", "implementation.build")
	require.ErrorIs(t, err, ErrTeamPromptPreviewInvalid)

	preview, err := PreviewTeamRunPrompt(*run, "backend", "implementation.build")
	require.NoError(t, err)
	require.NotNil(t, preview)
}
