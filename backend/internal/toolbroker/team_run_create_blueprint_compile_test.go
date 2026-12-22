package toolbroker

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func seedBlueprintWithWorkflowForRunCreateTest(t *testing.T, store *team.SQLiteStore) *team.TeamTemplate {
	t.Helper()
	ctx := context.Background()

	definition, err := store.CreateTeamTemplate(ctx, team.TeamTemplateCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Software Engineering Team",
		Config: json.RawMessage(`{
			"schema_version":1,
			"template_key":"software-engineering-team",
			"name":"Software Engineering Team",
			"description":"A reusable engineering team",
			"goal_template":"{{user_goal}}",
			"lead":{"schema_version":1,"name":"Engineering Lead","role_prompt":"Work as a focused member of the Team."},
			"members":[{"member_key":"backend","display_name":"Backend Engineer","role":{"schema_version":1,"name":"Backend Engineer","role_prompt":"Work as a focused member of the Team."},"capacity":1,"task_assignment_mode":"role-match","enabled":true}],
			"workflow":{
				"schema_version":1,
				"workflow_key":"feature-delivery",
				"name":"Feature Delivery",
				"description":"A bounded feature delivery workflow",
				"phases":[
					{"phase_key":"discovery","name":"Discovery","task_templates":[
						{"task_key":"scope","role":"lead","goal_template":"Define the scope for {{goal}}","deliverables":["scope"],"required":true}
					]},
					{"phase_key":"implementation","name":"Implementation","task_templates":[
						{"task_key":"build","role":"backend","goal_template":"Implement the approved scope","deliverables":["code"],"depends_on":["discovery.scope"],"required":true}
					],"gate":{"gate_key":"implementation-review","condition":"review_verdict == approved","on_fail":"bounded_fix_cycle"}}
				],
				"limits":{"max_fix_cycles":2,"max_dynamic_tasks":8}
			},
			"policy":{},
			"preferences":{},
			"limits":{"max_teammates":2,"max_tasks":30,"max_replan_cycles":1}
		}`),
	})
	require.NoError(t, err)
	_, _, err = store.PublishTeamTemplate(ctx, team.TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "owner-a",
	})
	require.NoError(t, err)
	return definition
}

func TestExecuteTeamRunCreateFromBlueprintAutoCompilesPlan(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	seedBlueprintWithWorkflowForRunCreateTest(t, store)

	broker := &Broker{TeamStore: store}
	identityCtx := team.WithProductIdentity(ctx, team.ProductIdentity{OwnerID: "owner-a", WorkspaceID: "workspace-a"})
	result, _, err := broker.ExecuteToolCall(identityCtx, "session-1", types.ToolCall{
		ID:   "call-1",
		Name: ToolTeamRunCreate,
		Args: map[string]interface{}{
			"template_key":     "software-engineering-team",
			"version":          int64(1),
			"goal":             "Ship the feature",
			"provider":         "magpie",
			"model":            "workbuddy/hy4flash-free",
			"reasoning_effort": "high",
		},
	})
	require.NoError(t, err)
	created, ok := result.(teamRunCreateToolResult)
	require.True(t, ok, "result type = %T", result)
	assert.NotEmpty(t, created.Run.TemplateRevisionID, "template-only create must compile its Workflow into the Run snapshot")
	assert.Equal(t, int64(1), created.Run.TemplateVersion)
	require.NotNil(t, created.Preflight)

	run, err := store.GetTeamRun(ctx, "owner-a", created.Run.ID)
	require.NoError(t, err)
	require.NotNil(t, run)
	var snapshot struct {
		Config struct {
			Tasks           []json.RawMessage `json:"tasks"`
			RoutingOverride *struct {
				Provider        string `json:"provider"`
				Model           string `json:"model"`
				ReasoningEffort string `json:"reasoning_effort"`
			} `json:"routing_override"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal(run.Snapshot, &snapshot))
	assert.GreaterOrEqual(t, len(snapshot.Config.Tasks), 2,
		"compiled Plan must project the Workflow task graph into the Run snapshot")
	require.NotNil(t, snapshot.Config.RoutingOverride, "routing override must be frozen into the Run snapshot")
	assert.Equal(t, "magpie", snapshot.Config.RoutingOverride.Provider)
	assert.Equal(t, "workbuddy/hy4flash-free", snapshot.Config.RoutingOverride.Model)
	assert.Equal(t, "high", snapshot.Config.RoutingOverride.ReasoningEffort)
}
