package team

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSQLiteTeamRunPlanCASAndStartFreeze(t *testing.T) {
	ctx := context.Background()
	store, definition, revision := newTeamPlanRunTestFixture(t)
	compilation, err := CompileTeamPlanFromTemplate(revision, "Ship the feature")
	require.NoError(t, err)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID:                 "owner-a",
		WorkspaceID:             "workspace-a",
		TemplateID:              definition.ID,
		ExpectedTemplateVersion: definition.Version,
		Goal:                    "Ship the feature",
		Config:                  teamRunPlanRuntimeConfig(),
		IdempotencyKey:          "plan-edit-run",
	})
	require.NoError(t, err)
	assert.Equal(t, compilation.ContentHash, run.PlanContentHash)
	assert.Equal(t, int64(1), run.Version)

	_, err = store.UpdateTeamRunPlan(ctx, TeamRunPlanUpdateRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: 999,
		PlanConfig:      compilation.Canonical,
		CreatedBy:       "owner-a",
	})
	require.ErrorIs(t, err, ErrTeamRunVersionConflict)

	var editedPlan map[string]interface{}
	require.NoError(t, json.Unmarshal(compilation.Canonical, &editedPlan))
	tasks, ok := editedPlan["tasks"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, tasks)
	firstTask, ok := tasks[0].(map[string]interface{})
	require.True(t, ok)
	firstTask["goal"] = "Edited run-scoped plan goal"
	editedPlanConfig, err := json.Marshal(editedPlan)
	require.NoError(t, err)

	updated, err := store.UpdateTeamRunPlan(ctx, TeamRunPlanUpdateRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		PlanConfig:      editedPlanConfig,
		CreatedBy:       "owner-a",
		ProposalHash:    "proposal-hash-1",
	})
	require.NoError(t, err)
	require.NotNil(t, updated)
	assert.Equal(t, run.Version+1, updated.Version)
	assert.Equal(t, digestTeamResource(updated.Snapshot), updated.SnapshotChecksum)
	var editedSnapshot teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(updated.Snapshot, &editedSnapshot))
	assert.Equal(t, TeamRunPlanSourceManual, editedSnapshot.PlanSource)
	assert.Equal(t, "owner-a", editedSnapshot.PlanUpdatedBy)
	assert.NotEmpty(t, editedSnapshot.PlanUpdatedAt)
	assert.Equal(t, "proposal-hash-1", editedSnapshot.PlanProposalHash)
	assert.Equal(t, digestTeamResource(editedSnapshot.PlanConfig), updated.PlanContentHash)

	// The Run version is the only CAS fence. Replaying a stale version after a
	// successful edit is a conflict rather than a second PlanEdit record.
	_, err = store.UpdateTeamRunPlan(ctx, TeamRunPlanUpdateRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: run.Version,
		PlanConfig:      editedPlanConfig,
		CreatedBy:       "owner-a",
	})
	require.ErrorIs(t, err, ErrTeamRunVersionConflict)

	planRun, err := store.GetTeamRunPlan(ctx, "owner-a", "workspace-a", run.ID)
	require.NoError(t, err)
	require.NotNil(t, planRun)
	assert.Equal(t, updated.Version, planRun.Version)
	assert.Equal(t, updated.SnapshotChecksum, planRun.SnapshotChecksum)

	assert.False(t, sqliteTableExists(t, store.db, "team_run_plan_edits"))
	assert.False(t, sqliteTableExists(t, store.db, "team_run_execution_snapshots"))
	assert.False(t, sqliteColumnExists(t, store.db, "team_runs", "plan_edit_revision"))
	assert.False(t, sqliteColumnExists(t, store.db, "team_runs", "execution_snapshot_id"))
	assert.False(t, sqliteColumnExists(t, store.db, "team_runs", "execution_snapshot_checksum"))

	preview, err := PreviewTeamRunPrompt(*updated, "backend", "implementation.build")
	require.NoError(t, err)
	assert.Empty(t, preview.Composition.Manifest.UnavailableSections)
	assert.Contains(t, preview.Composition.EffectivePrompt, "Backend Engineer")
	_, err = PreviewTeamRunPrompt(*updated, "lead", "implementation.build")
	assert.ErrorIs(t, err, ErrTeamPromptPreviewInvalid)
	assertPlanMemberSettings(t, updated)

	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: updated.Version,
		IdempotencyKey:  "start-plan-edit-run",
	})
	require.NoError(t, err)
	require.NotNil(t, started)
	assert.Equal(t, updated.SnapshotChecksum, started.SnapshotChecksum)
	assert.Equal(t, string(updated.Snapshot), string(started.Snapshot))

	projected, err := store.ListTasks(ctx, TaskFilter{TeamID: started.ID})
	require.NoError(t, err)
	var build Task
	for _, task := range projected {
		if task.Title == "build" {
			build = task
		}
	}
	require.NotEmpty(t, build.ID)
	fixture := gateRunFixture{store: store, run: started, teamID: started.ID}
	prompt := fixture.submit(t, build)
	assert.Contains(t, prompt, preview.Composition.EffectivePrompt)
	assert.Contains(t, prompt, "Backend Engineer")

	_, err = store.UpdateTeamRunPlan(ctx, TeamRunPlanUpdateRequest{
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		RunID:           run.ID,
		ExpectedVersion: started.Version,
		PlanConfig:      compilation.Canonical,
		CreatedBy:       "owner-a",
	})
	require.ErrorIs(t, err, ErrTeamRunNotEditable)
}

func assertPlanMemberSettings(t *testing.T, run *TeamRun) {
	t.Helper()
	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &envelope))
	settings := envelope.EffectiveSettings
	require.NotNil(t, settings)
	assert.Equal(t, EffectiveTeamRunSettingsHash(settings), envelope.EffectiveSettingsHash)
	assert.Len(t, settings.Members, 2)
	assert.NotNil(t, TeamEffectiveSettingsForMember(settings, "backend"))
	assert.NotNil(t, TeamEffectiveSettingsForMember(settings, "lead"))
	for _, member := range settings.Members {
		assert.NotEmpty(t, member.RoleName, member.MemberKey)
	}
}

func TestSQLiteTeamRunPlanBeforeBlueprintProvisioning(t *testing.T) {
	ctx := context.Background()
	store, definition, _ := newTeamPlanRunTestFixture(t)
	provisioner := &cleanupRecordingProvisioner{}
	store.SetTeamRunSessionProvisioner(provisioner)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a",
		TemplateID: definition.ID, ExpectedTemplateVersion: definition.Version,
		Goal: "Ship the feature", IdempotencyKey: "plan-edit-implicit-members",
	})
	require.NoError(t, err)
	assertPlanMemberSettings(t, run)
	planRun, err := store.GetTeamRunPlan(ctx, run.OwnerID, run.WorkspaceID, run.ID)
	require.NoError(t, err)
	require.NotNil(t, planRun)
	var envelope teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(planRun.Snapshot, &envelope))
	require.NotEmpty(t, envelope.PlanConfig)
	preview, err := PreviewTeamRunPrompt(*planRun, "backend", "implementation.build")
	require.NoError(t, err)
	require.Empty(t, preview.Composition.Manifest.UnavailableSections)
	edited, err := store.UpdateTeamRunPlan(ctx, TeamRunPlanUpdateRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID, ExpectedVersion: planRun.Version,
		PlanConfig: envelope.PlanConfig,
	})
	require.NoError(t, err)
	assertPlanMemberSettings(t, edited)
	lead, err := PreviewTeamRunPrompt(*edited, "lead", "discovery.scope")
	require.NoError(t, err)
	require.Empty(t, lead.Composition.Manifest.UnavailableSections)
	_, err = PreviewTeamRunPrompt(*edited, "unknown", "implementation.build")
	require.ErrorIs(t, err, ErrTeamPromptPreviewInvalid)
	_, err = PreviewTeamRunPrompt(*edited, "backend", "discovery.scope")
	require.ErrorIs(t, err, ErrTeamPromptPreviewInvalid)
	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
	})
	require.NoError(t, err)
	require.True(t, report.Ready, "%+v", report.Findings)
	require.Zero(t, provisioner.created)
	_, err = store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID, ExpectedVersion: edited.Version,
		IdempotencyKey: "start-implicit-members",
	})
	require.NoError(t, err)
	require.Equal(t, 2, provisioner.created)
}

func TestSQLiteTeamRunPlanCompiledSnapshotIntegrityAndStart(t *testing.T) {
	ctx := context.Background()
	store, definition, revision := newTeamPlanRunTestFixture(t)
	compilation, err := CompileTeamPlanFromTemplate(revision, "Ship the feature")
	require.NoError(t, err)
	provisioner := &cleanupRecordingProvisioner{}
	store.SetTeamRunSessionProvisioner(provisioner)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a",
		TemplateID: definition.ID, ExpectedTemplateVersion: definition.Version,
		Goal: "Ship the feature", IdempotencyKey: "plan-edit-compiled",
	})
	require.NoError(t, err)
	require.Equal(t, compilation.ContentHash, run.PlanContentHash)
	planRun, err := store.GetTeamRunPlan(ctx, run.OwnerID, run.WorkspaceID, run.ID)
	require.NoError(t, err)
	preview, err := PreviewTeamRunPrompt(*planRun, "backend", "implementation.build")
	require.NoError(t, err)
	require.Empty(t, preview.Composition.Manifest.UnavailableSections)
	require.Contains(t, preview.Composition.EffectivePrompt, "Backend Engineer")
	assertPlanMemberSettings(t, planRun)
	var frozen teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(planRun.Snapshot, &frozen))
	for _, change := range []func(*teamRunSnapshotEnvelope){
		func(e *teamRunSnapshotEnvelope) { e.PlanContentHash = "stale" },
		func(e *teamRunSnapshotEnvelope) { e.TemplateRevisionID = "" },
		func(e *teamRunSnapshotEnvelope) { e.TemplateConfig = json.RawMessage(`{"schema_version":1}`) },
	} {
		altered := frozen
		change(&altered)
		require.ErrorIs(t, validateTeamRunPlanSnapshot(altered), ErrTeamRunSnapshotCorrupt)
	}
	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
	})
	require.NoError(t, err)
	require.True(t, report.Ready, "%+v", report.Findings)
	require.Zero(t, provisioner.created)
	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID, ExpectedVersion: planRun.Version,
		IdempotencyKey: "start-compiled",
	})
	require.NoError(t, err)
	require.Equal(t, 2, provisioner.created)
	require.Equal(t, compilation.ContentHash, started.PlanContentHash)
	require.Equal(t, digestTeamResource(started.Snapshot), started.SnapshotChecksum)
	frozenRun, err := store.GetTeamRunPlan(ctx, run.OwnerID, run.WorkspaceID, run.ID)
	require.NoError(t, err)
	require.Equal(t, started.SnapshotChecksum, frozenRun.SnapshotChecksum)
	require.Equal(t, string(started.Snapshot), string(frozenRun.Snapshot))
}

func TestSQLiteTeamRunFreezesMemberBindingFromBlueprint(t *testing.T) {
	ctx := context.Background()
	store, _, _ := newTeamPlanRunTestFixture(t)
	binding, err := store.CreateTeamMemberBinding(ctx, TeamMemberBindingRequest{
		WorkspaceID: "workspace-a", UserID: "selected-user", MemberKey: "backend",
		DisplayName: "Selected engineer", Capacity: 1, Enabled: true,
	})
	require.NoError(t, err)
	var blueprint TeamTemplateConfig
	require.NoError(t, json.Unmarshal(validTeamTemplateConfigConfigWithWorkflow("feature-delivery"), &blueprint))
	blueprint.TemplateKey = "selected-engineers"
	blueprint.Members[0].BindingID = binding.ID
	blueprint.Preferences = json.RawMessage(`{"execution":{"max_concurrency":1,"max_writers":1}}`)
	raw, err := json.Marshal(blueprint)
	require.NoError(t, err)
	def, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Selected engineers", Config: raw,
	})
	require.NoError(t, err)
	_, target, err := store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: def.ID, ExpectedVersion: def.Version,
	})
	require.NoError(t, err)
	require.NotNil(t, target)

	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a",
		TemplateID: def.ID, ExpectedTemplateVersion: def.Version,
		Goal: "Ship the feature", Config: teamRunPlanRuntimeConfig(), IdempotencyKey: "selected-engineers-run",
	})
	require.NoError(t, err)
	var frozen teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(run.Snapshot, &frozen))
	assert.JSONEq(t, string(target.Config), string(frozen.TemplateConfig))
	require.NotNil(t, frozen.EffectiveSettings)
	require.NotNil(t, frozen.EffectiveSettings.Team.Preferences.Execution)
	require.NotNil(t, frozen.EffectiveSettings.Team.Preferences.Execution.MaxConcurrency)
	require.Equal(t, 1, *frozen.EffectiveSettings.Team.Preferences.Execution.MaxConcurrency)
	require.Len(t, frozen.ResolvedMemberBindings, 1)
	require.Equal(t, "selected-user", frozen.ResolvedMemberBindings[0].UserID)

	_, err = store.UpdateTeamMemberBinding(ctx, TeamMemberBindingRequest{
		ID: binding.ID, WorkspaceID: binding.WorkspaceID, ExpectedVersion: binding.Version,
		UserID: "later-user", MemberKey: binding.MemberKey, DisplayName: binding.DisplayName, Capacity: 1, Enabled: true,
	})
	require.NoError(t, err)
	slots, err := teamRunSessionSlots(run.Snapshot)
	require.NoError(t, err)
	require.Len(t, slots, 2)
	require.Equal(t, "selected-user", slots[1].UserID)
}

func TestSQLiteTeamRunPlanRejectsUnknownRuntimeMember(t *testing.T) {
	ctx := context.Background()
	store, definition, _ := newTeamPlanRunTestFixture(t)
	_, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a",
		TemplateID: definition.ID, ExpectedTemplateVersion: definition.Version,
		Goal:           "Ship the feature",
		Config:         json.RawMessage(`{"members":[{"id":"lead","session_id":"session-lead","state":"idle"}]}`),
		IdempotencyKey: "plan-edit-missing-member",
	})
	require.ErrorIs(t, err, ErrTeamRunSnapshotCorrupt)
	assert.Contains(t, err.Error(), "does not match a runtime member")
}
