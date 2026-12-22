package team

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
)

func validEmbeddedRole(name string) agentdef.RoleSpec {
	return agentdef.RoleSpec{
		SchemaVersion: agentdef.RoleSpecSchemaVersion,
		Name:          name,
		Description:   name + " role",
		RolePrompt:    "Work as a focused member of the Team.",
	}
}

func validTeamTemplateConfigConfig() json.RawMessage {
	raw, err := json.Marshal(map[string]interface{}{
		"schema_version": 1,
		"template_key":   "software-engineering-team",
		"name":           "Software Engineering Team",
		"description":    "A reusable engineering team",
		"goal_template":  "{{user_goal}}",
		"planning_mode":  TeamTemplatePlanningModeGoalDriven,
		"lead":           validEmbeddedRole("Team Lead"),
		"members": []interface{}{
			map[string]interface{}{
				"member_key":           "backend",
				"display_name":         "Backend Engineer",
				"role":                 validEmbeddedRole("Backend Engineer"),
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

func validTeamTemplateConfigConfigWithWorkflow(workflowKey string) json.RawMessage {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(validTeamTemplateConfigConfig(), &object); err != nil {
		panic(err)
	}
	delete(object, "planning_mode")
	var workflow TeamWorkflowConfig
	if err := json.Unmarshal(validTeamWorkflowConfig(), &workflow); err != nil {
		panic(err)
	}
	workflow.WorkflowKey = workflowKey
	workflow.Name = workflowKey
	object["workflow"], _ = json.Marshal(workflow)
	raw, err := json.Marshal(object)
	if err != nil {
		panic(err)
	}
	return raw
}

func TestValidateTeamTemplateConfigCanonicalizesAndReportsFieldPaths(t *testing.T) {
	canonical, blueprint, findings := ValidateTeamTemplateConfig(json.RawMessage(`{
		"schema_version": 1,
		"template_key": "  engineering-team ",
		"name": " Engineering ",
		"goal_template": "{{user_goal}}",
		"planning_mode": "goal_driven",
		"lead": {"schema_version": 1, "name": " Lead ", "role_prompt": " Coordinate "},
		"members": [{
			"member_key": "backend",
			"display_name": "Backend",
			"role": {"schema_version": 1, "name": " Backend ", "role_prompt": " Implement "},
			"capacity": 1,
			"enabled": true
		}],
		"limits": {"max_teammates": 1, "max_tasks": 10, "max_replan_cycles": 0},
		"policy": {},
		"preferences": {}
	}`))
	require.Empty(t, findings)
	assert.Equal(t, "engineering-team", blueprint.TemplateKey)
	assert.Equal(t, "Lead", blueprint.Lead.Name)
	assert.Equal(t, "Backend", blueprint.Members[0].Role.Name)
	assert.JSONEq(t, `{"schema_version":1,"template_key":"engineering-team","name":"Engineering","goal_template":"{{user_goal}}","planning_mode":"goal_driven","lead":{"schema_version":1,"name":"Lead","role_prompt":"Coordinate"},"members":[{"member_key":"backend","display_name":"Backend","role":{"schema_version":1,"name":"Backend","role_prompt":"Implement"},"capacity":1,"enabled":true}],"policy":{},"preferences":{},"limits":{"max_teammates":1,"max_tasks":10,"max_replan_cycles":0}}`, string(canonical))

	_, _, findings = ValidateTeamTemplateConfig(json.RawMessage(`{
		"schema_version": 1,
		"template_key": "engineering-team",
		"name": "Engineering",
		"goal_template": "{{user_goal}}",
		"lead": {"schema_version": 1, "name": "Lead"},
		"members": [{
			"member_key": "backend",
			"display_name": "Backend",
			"role": {"schema_version": 1, "name": "Backend"},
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

func TestValidateTeamTemplateConfigRejectsUnknownFieldsInNestedSchemas(t *testing.T) {
	canonical, _, findings := ValidateTeamTemplateConfig(validTeamTemplateConfigConfig())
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
		{name: "lead role", field: "lead", value: `{"schema_version":1,"name":"Lead","future":true}`, path: "lead.future"},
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
			_, _, findings := ValidateTeamTemplateConfig(raw)
			require.NotEmpty(t, findings)
			assert.Equal(t, test.path, findings[0].Path)
			assert.Equal(t, "error", findings[0].Severity)
		})
	}
}

func TestValidateTeamTemplateConfigRejectsLegacyProfileAndAgentRefs(t *testing.T) {
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(validTeamTemplateConfigConfig(), &object))

	// Legacy lead_profile_ref is an unknown field now that the lead embeds a agentdef.RoleSpec.
	legacyLead := make(map[string]json.RawMessage, len(object)+1)
	for key, value := range object {
		legacyLead[key] = append(json.RawMessage(nil), value...)
	}
	legacyLead["lead_profile_ref"] = json.RawMessage(`{"profile_key":"lead","version":1}`)
	rawLead, err := json.Marshal(legacyLead)
	require.NoError(t, err)
	_, _, findings := ValidateTeamTemplateConfig(rawLead)
	require.NotEmpty(t, findings)
	assert.Equal(t, "unknown_field", findings[0].Code)

	// Member profile_ref and agent_ref are both rejected.
	var members []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(object["members"], &members))
	members[0]["profile_ref"] = json.RawMessage(`{"profile_key":"backend","version":1}`)
	members[0]["agent_ref"] = json.RawMessage(`{"source":"project","key":"reviewer"}`)
	rawMembers, err := json.Marshal(members)
	require.NoError(t, err)
	object["members"] = rawMembers
	raw, err := json.Marshal(object)
	require.NoError(t, err)
	_, _, findings = ValidateTeamTemplateConfig(raw)
	require.NotEmpty(t, findings)
	assert.Equal(t, "unknown_field", findings[0].Code)
}

func TestValidateTeamTemplateConfigRejectsInvalidEmbeddedRole(t *testing.T) {
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(validTeamTemplateConfigConfig(), &object))
	object["lead"] = json.RawMessage(`{"schema_version":1,"name":"Lead","tool_policy":{"allowlist":["shell"],"denylist":["SHELL"]}}`)
	raw, err := json.Marshal(object)
	require.NoError(t, err)
	_, _, findings := ValidateTeamTemplateConfig(raw)
	require.NotEmpty(t, findings)
	assert.Equal(t, "lead.tool_policy", findings[0].Path)
	assert.Equal(t, "invalid_role", findings[0].Code)
}

func TestSQLiteTeamTemplateConfigPublishFreezesEmbeddedRoles(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	definition, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: validTeamTemplateConfigConfig(),
	})
	require.NoError(t, err)
	assert.Equal(t, TeamTemplateStatusDraft, definition.Status)

	report, err := store.ValidateTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	assert.True(t, report.Valid)
	assert.Empty(t, report.Findings)

	published, revision, err := store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "owner-a",
	})
	require.NoError(t, err)
	require.NotNil(t, published)
	require.NotNil(t, revision)
	assert.Equal(t, TeamTemplateStatusPublished, published.Status)
	assert.Equal(t, int64(1), published.PublishedVersion)
	assert.True(t, revision.Published)
	assert.Equal(t, digestTeamResource(revision.Config), revision.ContentHash)

	var frozen TeamTemplateConfig
	require.NoError(t, json.Unmarshal(revision.Config, &frozen))
	assert.Equal(t, "Team Lead", frozen.Lead.Name)
	require.Len(t, frozen.Members, 1)
	assert.Equal(t, "Backend Engineer", frozen.Members[0].Role.Name)

	// Re-publication is idempotent and does not create a new revision.
	publishedAgain, revisionAgain, err := store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	assert.Equal(t, published.ID, publishedAgain.ID)
	assert.Equal(t, revision.ID, revisionAgain.ID)

	// Editing the draft leaves the published revision untouched.
	var editedBlueprint TeamTemplateConfig
	require.NoError(t, json.Unmarshal(definition.Config, &editedBlueprint))
	editedBlueprint.Name = "Engineering v2"
	editedBlueprint.Members[0].Role.RolePrompt = "Updated implementation instructions."
	editedConfig, err := json.Marshal(editedBlueprint)
	require.NoError(t, err)
	updated, err := store.UpdateTeamTemplate(ctx, TeamTemplateUpdateRequest{
		ID: definition.ID, OwnerID: "owner-a", ExpectedVersion: definition.Version,
		Name: "Engineering v2", Config: editedConfig,
	})
	require.NoError(t, err)
	assert.Equal(t, TeamTemplateStatusDraft, updated.Status)
	assert.Equal(t, int64(1), updated.PublishedVersion, "editing preserves the last published pointer")

	updated, revisionV2, err := store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: updated.Version, CreatedBy: "owner-a",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(2), updated.PublishedVersion)
	assert.Equal(t, int64(2), revisionV2.Version)
	assert.NotEqual(t, revision.ContentHash, revisionV2.ContentHash)

	revisionV1After, err := store.GetTeamTemplateVersion(ctx, "owner-a", "workspace-a", definition.ID, 1)
	require.NoError(t, err)
	assert.JSONEq(t, string(revision.Config), string(revisionV1After.Config))
}

func TestSQLiteTeamTemplateConfigVersionReadIsScopedAndImmutable(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	definition, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: validTeamTemplateConfigConfig(),
	})
	require.NoError(t, err)
	_, revision, err := store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: 1,
	})
	require.NoError(t, err)

	_, err = store.GetTeamTemplateVersion(ctx, "owner-b", "workspace-a", definition.ID, 1)
	require.ErrorIs(t, err, ErrTeamTemplateVersionNotFound)
	_, err = store.GetTeamTemplateVersion(ctx, "owner-a", "workspace-b", definition.ID, 1)
	require.ErrorIs(t, err, ErrTeamTemplateVersionNotFound)

	_, err = store.db.ExecContext(ctx, `UPDATE team_template_versions SET content_hash = 'changed' WHERE id = ?`, revision.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "immutable")
	_, err = store.db.ExecContext(ctx, `DELETE FROM team_template_versions WHERE id = ?`, revision.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "immutable")

	require.NoError(t, store.ArchiveTeamTemplate(ctx, "owner-a", "workspace-a", definition.ID))
	_, _, err = store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: 1,
	})
	require.ErrorIs(t, err, ErrTeamTemplateArchived)
}

func TestSQLiteTeamTemplateConfigEmbeddedWorkflowValidationAndSnapshot(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	definition, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: validTeamTemplateConfigConfigWithWorkflow("feature-delivery"),
	})
	require.NoError(t, err)

	report, err := store.ValidateTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	require.True(t, report.Valid)
	require.Empty(t, report.Findings)

	_, revision, err := store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version,
	})
	require.NoError(t, err)
	require.NotNil(t, revision)
	var blueprint TeamTemplateConfig
	require.NoError(t, json.Unmarshal(revision.Config, &blueprint))
	require.NotNil(t, blueprint.Workflow)
	assert.Equal(t, "feature-delivery", blueprint.Workflow.WorkflowKey)
	require.Len(t, blueprint.Workflow.Phases, 2)

	read, err := store.GetTeamTemplateVersion(ctx, "owner-a", "workspace-a", definition.ID, revision.Version)
	require.NoError(t, err)
	require.NotNil(t, read)
	assert.Equal(t, revision.ContentHash, read.ContentHash)
}
