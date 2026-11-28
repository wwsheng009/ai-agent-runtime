package team

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validTeamWorkflowConfig() json.RawMessage {
	raw, err := json.Marshal(TeamWorkflowConfig{
		SchemaVersion: TeamWorkflowSchemaVersion,
		WorkflowKey:   "feature-delivery",
		Name:          "Feature Delivery",
		Description:   "A bounded feature delivery workflow",
		Phases: []TeamWorkflowPhase{
			{
				PhaseKey: "discovery",
				Name:     "Discovery",
				TaskTemplates: []TeamWorkflowTaskTemplate{
					{
						TaskKey:      "scope",
						Role:         "lead",
						GoalTemplate: "Define the scope for {{goal}}",
						Deliverables: []string{"scope"},
						Required:     true,
					},
				},
			},
			{
				PhaseKey: "implementation",
				Name:     "Implementation",
				TaskTemplates: []TeamWorkflowTaskTemplate{
					{
						TaskKey:      "build",
						Role:         "backend",
						GoalTemplate: "Implement the approved scope",
						Deliverables: []string{"code"},
						DependsOn:    []string{"discovery.scope"},
						Required:     true,
					},
				},
				Gate: &TeamWorkflowGate{
					GateKey:   "implementation-review",
					Condition: "review_verdict == approved",
					OnFail:    "bounded_fix_cycle",
				},
			},
		},
		Limits: TeamWorkflowLimits{
			MaxFixCycles:    2,
			MaxDynamicTasks: 8,
		},
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func TestValidateTeamWorkflowCanonicalizesAndRejectsUnsafeExtensions(t *testing.T) {
	canonical, config, findings := ValidateTeamWorkflowJSON(json.RawMessage(`{
		"schema_version": 1,
		"workflow_key": "  feature-delivery ",
		"name": " Feature Delivery ",
		"description": " bounded workflow ",
		"phases": [
			{
				"phase_key": "discovery",
				"name": "Discovery",
				"task_templates": [{
					"task_key": "scope",
					"role": "lead",
					"goal_template": "Define scope",
					"deliverables": ["scope"],
					"required": true
				}]
			}
		],
		"limits": {"max_fix_cycles": 1, "max_dynamic_tasks": 2}
	}`))
	require.Empty(t, findings)
	assert.Equal(t, "feature-delivery", config.WorkflowKey)
	assert.JSONEq(t, `{
		"schema_version": 1,
		"workflow_key": "feature-delivery",
		"name": "Feature Delivery",
		"description": "bounded workflow",
		"phases": [{
			"phase_key": "discovery",
			"name": "Discovery",
			"task_templates": [{
				"task_key": "scope",
				"role": "lead",
				"goal_template": "Define scope",
				"deliverables": ["scope"],
				"required": true
			}]
		}],
		"limits": {"max_fix_cycles": 1, "max_dynamic_tasks": 2}
	}`, string(canonical))

	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(canonical, &object))
	var phases []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(object["phases"], &phases))
	var tasks []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(phases[0]["task_templates"], &tasks))
	tasks[0]["unexpected"] = json.RawMessage(`true`)
	phases[0]["task_templates"], _ = json.Marshal(tasks)
	object["phases"], _ = json.Marshal(phases)
	raw, err := json.Marshal(object)
	require.NoError(t, err)
	_, _, findings = ValidateTeamWorkflowJSON(raw)
	require.NotEmpty(t, findings)
	assert.Equal(t, "config.unexpected", findings[0].Path)
	assert.Equal(t, "unknown_field", findings[0].Code)
}

func TestValidateTeamWorkflowRejectsCyclesAndUnsupportedGateContract(t *testing.T) {
	raw := json.RawMessage(`{
		"schema_version": 1,
		"workflow_key": "cyclic-workflow",
		"name": "Cyclic Workflow",
		"phases": [{
			"phase_key": "build",
			"name": "Build",
			"task_templates": [
				{"task_key": "one", "role": "backend", "goal_template": "one", "depends_on": ["build.two"], "required": true},
				{"task_key": "two", "role": "backend", "goal_template": "two", "depends_on": ["build.one"], "required": true}
			],
			"gate": {
				"gate_key": "review",
				"condition": "review_verdict == needs_work",
				"on_fail": "run_code"
			}
		}],
		"limits": {"max_fix_cycles": 0, "max_dynamic_tasks": 1}
	}`)
	_, _, findings := ValidateTeamWorkflowJSON(raw)
	require.NotEmpty(t, findings)
	codes := make(map[string]bool, len(findings))
	for _, finding := range findings {
		codes[finding.Code] = true
	}
	assert.True(t, codes["dependency_cycle"])
	assert.True(t, codes["unsupported_gate_condition"])
	assert.True(t, codes["unsupported_gate_action"])
}

func TestSQLiteTeamWorkflowRegistryLifecycleAndScope(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	created, err := store.CreateTeamWorkflow(ctx, TeamWorkflowCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		CreatedBy:   "owner-a",
		Config:      validTeamWorkflowConfig(),
	})
	require.NoError(t, err)
	assert.Equal(t, int64(1), created.LatestVersion)
	assert.Equal(t, TeamWorkflowStatusDraft, created.Status)

	byKey, err := store.GetTeamWorkflowByKey(ctx, "owner-a", "workspace-a", "feature-delivery")
	require.NoError(t, err)
	require.NotNil(t, byKey)
	assert.Equal(t, created.ID, byKey.ID)

	_, err = store.CreateTeamWorkflow(ctx, TeamWorkflowCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		CreatedBy:   "owner-a",
		Config:      validTeamWorkflowConfig(),
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamWorkflowKeyConflict)

	published, err := store.PublishTeamWorkflow(ctx, TeamWorkflowPublishRequest{
		ID:              created.ID,
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		ExpectedVersion: 1,
		Version:         1,
	})
	require.NoError(t, err)
	assert.Equal(t, TeamWorkflowStatusPublished, published.Status)
	assert.Equal(t, int64(1), published.PublishedVersion)

	versionOne, err := store.GetTeamWorkflowVersion(ctx, "owner-a", "workspace-a", created.ID, 1)
	require.NoError(t, err)
	assert.True(t, versionOne.Published)
	assert.NotEmpty(t, versionOne.ContentHash)

	updatedConfig := validTeamWorkflowConfig()
	var updatedObject map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(updatedConfig, &updatedObject))
	updatedObject["name"] = json.RawMessage(`"Feature Delivery v2"`)
	updatedConfig, err = json.Marshal(updatedObject)
	require.NoError(t, err)
	updated, err := store.UpdateTeamWorkflow(ctx, TeamWorkflowUpdateRequest{
		ID:              created.ID,
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		ExpectedVersion: 1,
		CreatedBy:       "owner-a",
		Config:          updatedConfig,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(2), updated.LatestVersion)
	assert.Equal(t, TeamWorkflowStatusDraft, updated.Status)
	assert.Equal(t, int64(1), updated.PublishedVersion)

	_, err = store.UpdateTeamWorkflow(ctx, TeamWorkflowUpdateRequest{
		ID:              created.ID,
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		ExpectedVersion: 1,
		CreatedBy:       "owner-a",
		Config:          updatedConfig,
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamWorkflowVersionConflict)

	published, err = store.PublishTeamWorkflow(ctx, TeamWorkflowPublishRequest{
		ID:              created.ID,
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		ExpectedVersion: 2,
		Version:         2,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(2), published.PublishedVersion)

	versions, err := store.ListTeamWorkflowVersions(ctx, "owner-a", "workspace-a", created.ID)
	require.NoError(t, err)
	require.Len(t, versions, 2)
	assert.Equal(t, int64(2), versions[0].Version)
	assert.True(t, versions[0].Published)
	assert.False(t, versions[1].Published)

	otherScope, err := store.GetTeamWorkflow(ctx, "owner-b", "workspace-a", created.ID)
	require.NoError(t, err)
	assert.Nil(t, otherScope)
	otherVersion, err := store.GetTeamWorkflowVersion(ctx, "owner-b", "workspace-a", created.ID, 1)
	require.Error(t, err)
	assert.Nil(t, otherVersion)
	assert.ErrorIs(t, err, ErrTeamWorkflowNotFound)
}

func TestSQLiteTeamWorkflowVersionImmutabilityCloneAndArchive(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	created, err := store.CreateTeamWorkflow(ctx, TeamWorkflowCreateRequest{
		OwnerID:     "owner-a",
		WorkspaceID: "workspace-a",
		CreatedBy:   "owner-a",
		Config:      validTeamWorkflowConfig(),
	})
	require.NoError(t, err)
	_, err = store.PublishTeamWorkflow(ctx, TeamWorkflowPublishRequest{
		ID:              created.ID,
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		ExpectedVersion: 1,
		Version:         1,
	})
	require.NoError(t, err)

	_, err = store.db.ExecContext(ctx, `UPDATE team_workflow_versions SET content_hash = 'changed' WHERE workflow_id = ?`, created.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "immutable")
	_, err = store.db.ExecContext(ctx, `DELETE FROM team_workflow_versions WHERE workflow_id = ?`, created.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "immutable")

	clone, err := store.CloneTeamWorkflow(ctx, TeamWorkflowCloneRequest{
		ID:            created.ID,
		OwnerID:       "owner-a",
		WorkspaceID:   "workspace-a",
		CreatedBy:     "owner-a",
		WorkflowKey:   "feature-delivery-copy",
		Name:          "Feature Delivery Copy",
		SourceVersion: 1,
	})
	require.NoError(t, err)
	assert.Equal(t, "feature-delivery-copy", clone.WorkflowKey)
	assert.Equal(t, int64(1), clone.LatestVersion)
	clonedVersion, err := store.GetTeamWorkflowVersion(ctx, "owner-a", "workspace-a", clone.ID, 1)
	require.NoError(t, err)
	var clonedConfig TeamWorkflowConfig
	require.NoError(t, json.Unmarshal(clonedVersion.Config, &clonedConfig))
	assert.Equal(t, "feature-delivery-copy", clonedConfig.WorkflowKey)
	assert.Equal(t, "Feature Delivery Copy", clonedConfig.Name)

	require.NoError(t, store.ArchiveTeamWorkflow(ctx, TeamWorkflowArchiveRequest{
		ID: created.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
	}))
	archived, err := store.GetTeamWorkflow(ctx, "owner-a", "workspace-a", created.ID)
	require.NoError(t, err)
	require.NotNil(t, archived)
	assert.Equal(t, TeamWorkflowStatusArchived, archived.Status)

	_, err = store.UpdateTeamWorkflow(ctx, TeamWorkflowUpdateRequest{
		ID:              created.ID,
		OwnerID:         "owner-a",
		WorkspaceID:     "workspace-a",
		ExpectedVersion: 1,
		Config:          validTeamWorkflowConfig(),
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTeamWorkflowArchived)
}

func TestTeamWorkflowErrorsRemainDiscoverableThroughErrorsIs(t *testing.T) {
	_, _, findings := ValidateTeamWorkflowJSON(json.RawMessage(`{"schema_version":1}`))
	require.NotEmpty(t, findings)
	err := &TeamWorkflowValidationError{Findings: findings}
	assert.True(t, errors.Is(err, ErrTeamWorkflowInvalid))
}
