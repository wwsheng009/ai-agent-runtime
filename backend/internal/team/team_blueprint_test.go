package team

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validTeamBlueprintConfig(leadKey, memberKey string, leadVersion, memberVersion int64) json.RawMessage {
	raw, err := json.Marshal(map[string]interface{}{
		"schema_version": 1,
		"blueprint_key":  "software-engineering-team",
		"name":           "Software Engineering Team",
		"description":    "A reusable engineering team",
		"goal_template":  "{{user_goal}}",
		"lead_profile_ref": map[string]interface{}{
			"profile_key": leadKey,
			"version":     leadVersion,
		},
		"members": []interface{}{
			map[string]interface{}{
				"member_key":           "backend",
				"display_name":         "Backend Engineer",
				"profile_ref":          map[string]interface{}{"profile_key": memberKey, "version": memberVersion},
				"capacity":             1,
				"task_assignment_mode": "role-match",
				"enabled":              true,
			},
		},
		"policy":      map[string]interface{}{},
		"preferences": map[string]interface{}{},
		"limits": map[string]interface{}{
			"max_teammates":     2,
			"max_tasks":         30,
			"max_replan_cycles": 1,
		},
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func validTeamProfileConfig(key, name string) json.RawMessage {
	raw, err := json.Marshal(TeammateProfile{
		SchemaVersion: 1,
		ProfileKey:    key,
		Name:          name,
		RolePrompt:    "Work as a focused member of the Team.",
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func validTeamBlueprintConfigWithWorkflow(leadKey, memberKey string, leadVersion, memberVersion int64, workflowKey string, workflowVersion int64) json.RawMessage {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(validTeamBlueprintConfig(leadKey, memberKey, leadVersion, memberVersion), &object); err != nil {
		panic(err)
	}
	object["workflow_ref"], _ = json.Marshal(TeamBlueprintWorkflowReference{
		WorkflowKey: workflowKey,
		Version:     workflowVersion,
	})
	raw, err := json.Marshal(object)
	if err != nil {
		panic(err)
	}
	return raw
}

func TestValidateTeamBlueprintCanonicalizesAndReportsFieldPaths(t *testing.T) {
	canonical, blueprint, findings := ValidateTeamBlueprint(json.RawMessage(`{
		"schema_version": 1,
		"blueprint_key": "  engineering-team ",
		"name": " Engineering ",
		"goal_template": "{{user_goal}}",
		"lead_profile_ref": {"profile_key": "lead", "version": 0},
		"members": [{
			"member_key": "backend",
			"display_name": "Backend",
			"profile_ref": {"profile_key": "backend", "version": 0},
			"capacity": 1,
			"enabled": true
		}],
		"limits": {"max_teammates": 1, "max_tasks": 10, "max_replan_cycles": 0},
		"policy": {},
		"preferences": {}
	}`))
	require.Empty(t, findings)
	assert.Equal(t, "engineering-team", blueprint.BlueprintKey)
	assert.JSONEq(t, `{"schema_version":1,"blueprint_key":"engineering-team","name":"Engineering","goal_template":"{{user_goal}}","lead_profile_ref":{"profile_key":"lead"},"members":[{"member_key":"backend","display_name":"Backend","profile_ref":{"profile_key":"backend"},"capacity":1,"enabled":true}],"policy":{},"preferences":{},"limits":{"max_teammates":1,"max_tasks":10,"max_replan_cycles":0}}`, string(canonical))

	_, _, findings = ValidateTeamBlueprint(json.RawMessage(`{
		"schema_version": 1,
		"blueprint_key": "engineering-team",
		"name": "Engineering",
		"goal_template": "{{user_goal}}",
		"lead_profile_ref": {"profile_key": "lead", "version": 1},
		"members": [{
			"member_key": "backend",
			"display_name": "Backend",
			"profile_ref": {"profile_key": "backend", "version": 1},
			"capacity": 1,
			"enabled": true,
			"unexpected": true
		}],
		"limits": {"max_teammates": 1, "max_tasks": 10, "max_replan_cycles": 0}
	}`))
	require.NotEmpty(t, findings)
	assert.Equal(t, "members[0].unexpected", findings[0].Path)
	assert.Equal(t, "unknown_field", findings[0].Code)
}

func TestValidateTeamBlueprintRejectsUnknownFieldsInNestedSchemas(t *testing.T) {
	canonical, _, findings := ValidateTeamBlueprint(validTeamBlueprintConfig("lead", "worker", 1, 1))
	require.Empty(t, findings)
	var base map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(canonical, &base))

	tests := []struct {
		name  string
		field string
		value string
		path  string
	}{
		{name: "limits", field: "limits", value: `{"max_teammates":2,"max_tasks":30,"max_replan_cycles":1,"future":true}`, path: "limits.future"},
		{name: "policy", field: "policy", value: `{"collaboration":{"future":true}}`, path: "policy"},
		{name: "preferences", field: "preferences", value: `{"execution":{"future":true}}`, path: "preferences"},
		{name: "skill policy", field: "skill_policy", value: `{"mode":"auto","future":true}`, path: "skill_policy.future"},
		{name: "tool policy", field: "tool_policy", value: `{"allowlist":["read"],"future":true}`, path: "tool_policy.future"},
		{name: "output contract", field: "output_contract", value: `{"format":"markdown","future":true}`, path: "output_contract.future"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := make(map[string]json.RawMessage, len(base)+1)
			for key, value := range base {
				config[key] = append(json.RawMessage(nil), value...)
			}
			config[test.field] = json.RawMessage(test.value)
			raw, err := json.Marshal(config)
			require.NoError(t, err)
			_, _, findings := ValidateTeamBlueprint(raw)
			require.NotEmpty(t, findings)
			assert.Equal(t, test.path, findings[0].Path)
			assert.Equal(t, "error", findings[0].Severity)
		})
	}
}

func TestSQLiteTeamBlueprintPublishPinsPublishedProfileRevisions(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	lead, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", CreatedBy: "owner-a",
		Config: validTeamProfileConfig("team-lead", "Team Lead"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: lead.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)

	backend, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", CreatedBy: "owner-a",
		Config: validTeamProfileConfig("backend-engineer", "Backend Engineer"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: backend.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)

	definition, err := store.CreateTeamDefinition(ctx, TeamDefinitionCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: validTeamBlueprintConfig("team-lead", "backend-engineer", 1, 1),
	})
	require.NoError(t, err)
	assert.Equal(t, TeamDefinitionStatusDraft, definition.Status)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedDefinitionVersion: definition.Version, Goal: "Implement a feature",
		IdempotencyKey: "blueprint-compat-run",
	})
	require.NoError(t, err)

	report, err := store.ValidateTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	assert.True(t, report.Valid)
	assert.Empty(t, report.Findings)

	published, revision, err := store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "owner-a",
	})
	require.NoError(t, err)
	require.NotNil(t, published)
	require.NotNil(t, revision)
	assert.Equal(t, TeamDefinitionStatusPublished, published.Status)
	assert.Equal(t, int64(1), published.PublishedVersion)
	assert.True(t, revision.Published)
	assert.Len(t, revision.ResolvedProfiles, 2)
	assert.Equal(t, "lead", revision.ResolvedProfiles[0].MemberKey)
	assert.Equal(t, "backend", revision.ResolvedProfiles[1].MemberKey)
	assert.NotEmpty(t, revision.ResolvedProfiles[0].VersionID)
	assert.NotEmpty(t, revision.ResolvedProfiles[0].ContentHash)

	read, err := store.GetTeamDefinitionVersion(ctx, "owner-a", "workspace-a", definition.ID, 1)
	require.NoError(t, err)
	assert.Equal(t, revision.ID, read.ID)
	assert.JSONEq(t, string(revision.Config), string(read.Config))
	assert.Equal(t, revision.ContentHash, read.ContentHash)
	assert.True(t, read.Published)

	// Re-publication is idempotent and does not resolve a new mutable revision.
	publishedAgain, revisionAgain, err := store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	assert.Equal(t, published.ID, publishedAgain.ID)
	assert.Equal(t, revision.ID, revisionAgain.ID)

	var editedBlueprint TeamBlueprint
	require.NoError(t, json.Unmarshal(definition.Config, &editedBlueprint))
	editedBlueprint.Name = "Engineering v2"
	editedConfig, err := json.Marshal(editedBlueprint)
	require.NoError(t, err)
	updated, err := store.UpdateTeamDefinition(ctx, TeamDefinitionUpdateRequest{
		ID: definition.ID, OwnerID: "owner-a", ExpectedVersion: definition.Version,
		Name: "Engineering v2", Config: editedConfig,
	})
	require.NoError(t, err)
	assert.Equal(t, TeamDefinitionStatusDraft, updated.Status)
	assert.Equal(t, int64(1), updated.PublishedVersion, "editing preserves the last published pointer")

	updated, revisionV2, err := store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: updated.Version, CreatedBy: "owner-a",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(2), updated.PublishedVersion)
	assert.Equal(t, int64(2), revisionV2.Version)
	revisionV1After, err := store.GetTeamDefinitionVersion(ctx, "owner-a", "workspace-a", definition.ID, 1)
	require.NoError(t, err)
	assert.JSONEq(t, string(revision.Config), string(revisionV1After.Config))

	runAfterPublish, err := store.GetTeamRun(ctx, "owner-a", run.ID)
	require.NoError(t, err)
	require.NotNil(t, runAfterPublish)
	assert.JSONEq(t, string(run.Snapshot), string(runAfterPublish.Snapshot))
	var runCount int
	require.NoError(t, store.db.QueryRowContext(ctx, `SELECT count(*) FROM team_runs`).Scan(&runCount))
	assert.Equal(t, 1, runCount, "Blueprint publication must not create or mutate Team Runs")
}

func TestSQLiteTeamBlueprintPublishRejectsUnpublishedProfileAndScopesVersionRead(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	profile, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", CreatedBy: "owner-a",
		Config: validTeamProfileConfig("backend-engineer", "Backend Engineer"),
	})
	require.NoError(t, err)
	definition, err := store.CreateTeamDefinition(ctx, TeamDefinitionCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: validTeamBlueprintConfig("backend-engineer", "backend-engineer", 1, 1),
	})
	require.NoError(t, err)

	_, _, err = store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamDefinitionProfileNotPublished)
	var referenceErr *TeamDefinitionReferenceError
	require.ErrorAs(t, err, &referenceErr)
	assert.Equal(t, "lead_profile_ref.version", referenceErr.Findings[0].Path)

	_, err = store.GetTeamDefinitionVersion(ctx, "owner-b", "workspace-a", definition.ID, 1)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamDefinitionVersionNotFound)

	// The profile remains draft; publishing it makes the same Blueprint
	// publishable without changing the draft definition.
	_, err = store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: profile.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)
	_, revision, err := store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	require.NotNil(t, revision)
}

func TestSQLiteTeamBlueprintArchiveAndRevisionImmutability(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	profile, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", CreatedBy: "owner-a",
		Config: validTeamProfileConfig("lead", "Lead"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: profile.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)
	definition, err := store.CreateTeamDefinition(ctx, TeamDefinitionCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: validTeamBlueprintConfig("lead", "lead", 1, 1),
	})
	require.NoError(t, err)
	_, revision, err := store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: 1,
	})
	require.NoError(t, err)

	_, err = store.db.ExecContext(ctx, `UPDATE team_definition_versions SET content_hash = 'changed' WHERE id = ?`, revision.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "immutable")
	_, err = store.db.ExecContext(ctx, `DELETE FROM team_definition_versions WHERE id = ?`, revision.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "immutable")

	require.NoError(t, store.ArchiveTeamDefinition(ctx, "owner-a", "workspace-a", definition.ID))
	_, _, err = store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: 1,
	})
	require.ErrorIs(t, err, ErrTeamDefinitionArchived)
}

func TestSQLiteTeamBlueprintDraftValidationAllowsUnpublishedReferences(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	definition, err := store.CreateTeamDefinition(ctx, TeamDefinitionCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Draft",
		Config: validTeamBlueprintConfig("missing-lead", "missing-worker", 1, 0),
	})
	require.NoError(t, err)
	report, err := store.ValidateTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
	})
	require.NoError(t, err)
	assert.True(t, report.Valid)
	require.NotEmpty(t, report.Findings)
	assert.Equal(t, "warning", report.Findings[0].Severity)
}

func TestSQLiteTeamBlueprintWorkflowReferenceLifecycleAndSnapshot(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	profile, err := store.CreateTeamProfile(ctx, TeamProfileCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", CreatedBy: "owner-a",
		Config: validTeamProfileConfig("engineering", "Engineering"),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: profile.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)

	workflow, err := store.CreateTeamWorkflow(ctx, TeamWorkflowCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", CreatedBy: "owner-a",
		Config: validTeamWorkflowConfig(),
	})
	require.NoError(t, err)
	definition, err := store.CreateTeamDefinition(ctx, TeamDefinitionCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: validTeamBlueprintConfigWithWorkflow("engineering", "engineering", 1, 1, "feature-delivery", 1),
	})
	require.NoError(t, err)

	report, err := store.ValidateTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	require.True(t, report.Valid)
	require.NotEmpty(t, report.Findings)
	assert.Equal(t, "workflow_version_unpublished", report.Findings[len(report.Findings)-1].Code)
	assert.Equal(t, "warning", report.Findings[len(report.Findings)-1].Severity)

	_, _, err = store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamWorkflowNotPublished)
	var referenceErr *TeamDefinitionReferenceError
	require.ErrorAs(t, err, &referenceErr)
	assert.Equal(t, "workflow_ref.version", referenceErr.Findings[0].Path)

	_, err = store.PublishTeamWorkflow(ctx, TeamWorkflowPublishRequest{
		ID: workflow.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)
	report, err = store.ValidateTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	assert.True(t, report.Valid)
	assert.Empty(t, report.Findings)

	_, revision, err := store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	require.NotNil(t, revision.ResolvedWorkflow)
	assert.Equal(t, workflow.ID, revision.ResolvedWorkflow.WorkflowID)
	assert.Equal(t, int64(1), revision.ResolvedWorkflow.Version)
	assert.NotEmpty(t, revision.ResolvedWorkflow.VersionID)
	assert.NotEmpty(t, revision.ResolvedWorkflow.ContentHash)
	assert.JSONEq(t, string(validTeamWorkflowConfig()), string(revision.ResolvedWorkflow.Config))

	read, err := store.GetTeamDefinitionVersion(ctx, "owner-a", "workspace-a", definition.ID, revision.Version)
	require.NoError(t, err)
	require.NotNil(t, read.ResolvedWorkflow)
	assert.Equal(t, revision.ResolvedWorkflow.VersionID, read.ResolvedWorkflow.VersionID)
	assert.Equal(t, revision.ContentHash, read.ContentHash)
}

func TestTeamDefinitionReferenceErrorsRemainDiscoverableThroughErrorsIs(t *testing.T) {
	err := teamDefinitionProfileReferenceError(ErrTeamDefinitionProfileNotPublished, "lead_profile_ref.version", "profile_version_unpublished", "not published")
	assert.True(t, errors.Is(err, ErrTeamDefinitionProfileNotPublished))
	var referenceErr *TeamDefinitionReferenceError
	assert.True(t, errors.As(err, &referenceErr))
}
