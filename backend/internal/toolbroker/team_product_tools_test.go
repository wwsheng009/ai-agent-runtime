package toolbroker

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
)

func TestTeamProductToolsExposeAuthoringAndPlanOperations(t *testing.T) {
	broker := &Broker{TeamStore: newTeamStore(t)}
	definitions := broker.Definitions()
	byName := make(map[string]map[string]interface{}, len(definitions))
	for _, definition := range definitions {
		byName[definition.Name] = definition.Parameters
	}

	for _, name := range []string{
		ToolTeamProfileList, ToolTeamProfileRead, ToolTeamProfileCreate, ToolTeamProfileUpdate, ToolTeamProfilePublish,
		ToolTeamWorkflowList, ToolTeamWorkflowRead, ToolTeamWorkflowCreate, ToolTeamWorkflowUpdate, ToolTeamWorkflowPublish,
		ToolTeamDefinitionList, ToolTeamDefinitionRead, ToolTeamDefinitionCreate, ToolTeamDefinitionUpdate,
		ToolTeamDefinitionValidate, ToolTeamDefinitionPublish, ToolTeamDefinitionReadVersion,
		ToolTeamPlanList, ToolTeamPlanCompile, ToolTeamPlanRead,
	} {
		require.Contains(t, byName, name, "missing chat-callable Team product operation %s", name)
		assert.IsType(t, map[string]interface{}{}, byName[name])
	}

	runCreate := byName[ToolTeamRunCreate]
	require.NotNil(t, runCreate)
	properties, ok := runCreate["properties"].(map[string]interface{})
	require.True(t, ok)
	assert.Contains(t, properties, "plan_id", "team_run_create must support a compiled Team Plan")
	assert.Contains(t, properties, "plan_revision", "a Run must pin an exact immutable Plan revision")
}

func TestTeamProductToolNamesFollowCanonicalNamingContract(t *testing.T) {
	broker := &Broker{TeamStore: newTeamStore(t)}
	productNames := map[string]bool{
		ToolTeamProfileList: true, ToolTeamProfileRead: true, ToolTeamProfileCreate: true,
		ToolTeamProfileUpdate: true, ToolTeamProfilePublish: true,
		ToolTeamWorkflowList: true, ToolTeamWorkflowRead: true, ToolTeamWorkflowCreate: true,
		ToolTeamWorkflowUpdate: true, ToolTeamWorkflowPublish: true,
		ToolTeamDefinitionList: true, ToolTeamDefinitionRead: true, ToolTeamDefinitionCreate: true,
		ToolTeamDefinitionUpdate: true, ToolTeamDefinitionValidate: true, ToolTeamDefinitionPublish: true,
		ToolTeamDefinitionReadVersion: true, ToolTeamPlanList: true, ToolTeamPlanCompile: true, ToolTeamPlanRead: true,
	}
	for _, definition := range broker.Definitions() {
		if !productNames[definition.Name] {
			continue
		}
		require.True(t, broker.IsBrokerTool(definition.Name), "advertised %s must dispatch through Broker", definition.Name)
		require.Equal(t, definition.Name, toolregistry.Normalize(definition.Name))
		entry, ok := toolregistry.Lookup(definition.Name)
		require.True(t, ok, "advertised %s must be registered", definition.Name)
		require.Equal(t, definition.Name, entry.Name)
		match := namingContractDomainToolShape.FindStringSubmatch(definition.Name)
		require.NotNil(t, match, definition.Name)
		require.Equal(t, "team", match[1])
		verb := strings.SplitN(match[2], "_", 2)[0]
		require.True(t, namingContractVerbs[verb], "%s uses an unapproved verb %s", definition.Name, verb)
	}
}

func TestTeamProductToolsExecuteCodeReviewAuthoringFlow(t *testing.T) {
	store := newTeamStore(t)
	broker := &Broker{TeamStore: store}
	ctx := teamRunToolIdentityContext("owner-a", "workspace-a")

	for _, profile := range []struct {
		key  string
		name string
	}{
		{key: "structure-review", name: "Code Structure Reviewer"},
		{key: "security-review", name: "Security Reviewer"},
		{key: "test-review", name: "Test Reviewer"},
		{key: "code-lead", name: "Review Lead"},
	} {
		value, metadata, err := broker.Execute(ctx, "session-authoring", ToolTeamProfileCreate, map[string]interface{}{
			"config": map[string]interface{}{
				"schema_version": 1,
				"profile_key":    profile.key,
				"name":           profile.name,
				"role_prompt":    "Review the requested code changes and report evidence.",
			},
			"owner_id": "attacker-owner",
		})
		require.NoError(t, err)
		assert.Contains(t, metadata["ignored_args"], "owner_id")
		created := value.(teamProfileToolResult)
		require.NotNil(t, created.Profile)

		_, _, err = broker.Execute(ctx, "session-authoring", ToolTeamProfilePublish, map[string]interface{}{
			"profile_id":       created.Profile.ID,
			"expected_version": float64(created.Profile.LatestVersion),
		})
		require.NoError(t, err)
	}

	workflowValue, _, err := broker.Execute(ctx, "session-authoring", ToolTeamWorkflowCreate, map[string]interface{}{
		"config": codeReviewWorkflowConfig(),
	})
	require.NoError(t, err)
	workflow := workflowValue.(teamWorkflowToolResult)
	require.NotNil(t, workflow.Workflow)
	_, _, err = broker.Execute(ctx, "session-authoring", ToolTeamWorkflowPublish, map[string]interface{}{
		"workflow_id":      workflow.Workflow.ID,
		"expected_version": float64(workflow.Workflow.LatestVersion),
	})
	require.NoError(t, err)

	definitionValue, _, err := broker.Execute(ctx, "session-authoring", ToolTeamDefinitionCreate, map[string]interface{}{
		"name":        "Code Review Team",
		"description": "Parallel code quality, security, and test review.",
		"config":      codeReviewBlueprintConfig(),
	})
	require.NoError(t, err)
	definition := definitionValue.(teamDefinitionToolResult)
	require.NotNil(t, definition.Definition)

	validationValue, _, err := broker.Execute(ctx, "session-authoring", ToolTeamDefinitionValidate, map[string]interface{}{
		"definition_id": definition.Definition.ID,
	})
	require.NoError(t, err)
	validation := validationValue.(teamDefinitionToolResult)
	require.NotNil(t, validation.Validation)
	assert.True(t, validation.Validation.Valid, validation.Validation.Findings)

	publishedValue, _, err := broker.Execute(ctx, "session-authoring", ToolTeamDefinitionPublish, map[string]interface{}{
		"definition_id":    definition.Definition.ID,
		"expected_version": float64(definition.Definition.Version),
	})
	require.NoError(t, err)
	published := publishedValue.(teamDefinitionToolResult)
	require.NotNil(t, published.Revision)
	assert.Equal(t, "code-review", teamBlueprintKey(published.Revision.Config))

	planValue, _, err := broker.Execute(ctx, "session-authoring", ToolTeamPlanCompile, map[string]interface{}{
		"definition_id": published.Definition.ID,
		"goal":          "Review the authentication package for correctness and security.",
	})
	require.NoError(t, err)
	plan := planValue.(teamPlanToolResult)
	require.NotNil(t, plan.Plan)
	require.NotNil(t, plan.Revision)
	assert.Equal(t, 4, teamPlanTaskCount(plan.Revision))

	runValue, _, err := broker.Execute(ctx, "session-authoring", ToolTeamRunCreate, map[string]interface{}{
		"plan_id":       plan.Plan.ID,
		"plan_revision": float64(plan.Revision.Revision),
		"goal":          "Review the authentication package for correctness and security.",
	})
	require.NoError(t, err)
	run := runValue.(teamRunCreateToolResult)
	assert.Equal(t, team.TeamRunStatusDraft, run.Run.Status)
	assert.Equal(t, plan.Plan.ID, run.Run.PlanID)
	assert.Equal(t, plan.Revision.Revision, run.Run.PlanRevision)
	assert.False(t, run.Preflight != nil && run.Preflight.Ready,
		"the test store has no live teammate sessions; draft creation must still return authoritative blockers")
}

func TestTeamProductToolsAreHiddenInsideActiveTeamRun(t *testing.T) {
	store := newTeamStore(t)
	broker := &Broker{TeamStore: store}
	active := team.WithRunMeta(
		teamRunToolIdentityContext("owner-a", "workspace-a"),
		&team.RunMeta{Team: &team.TeamRunMeta{TeamID: "active-team", AgentID: "lead"}},
	)
	names := toolDefinitionNames(broker.DefinitionsForContext(active))
	for _, name := range []string{
		ToolTeamProfileCreate, ToolTeamWorkflowCreate, ToolTeamDefinitionCreate,
		ToolTeamDefinitionPublish, ToolTeamPlanCompile, ToolTeamRunCreate,
	} {
		assert.NotContains(t, names, name)
		_, _, err := broker.Execute(active, "active-worker", name, map[string]interface{}{})
		require.ErrorContains(t, err, "unavailable inside an active Team Run")
	}
}

func codeReviewWorkflowConfig() map[string]interface{} {
	return map[string]interface{}{
		"schema_version": 1,
		"workflow_key":   "code-review-flow",
		"name":           "Code Review Flow",
		"phases": []interface{}{
			map[string]interface{}{
				"phase_key": "analysis",
				"name":      "Parallel analysis",
				"task_templates": []interface{}{
					map[string]interface{}{
						"task_key":      "structure",
						"role":          "structure-review",
						"goal_template": "Review {{user_goal}} for structure and maintainability.",
						"deliverables":  []interface{}{"structure findings"},
						"required":      true,
					},
					map[string]interface{}{
						"task_key":      "security",
						"role":          "security-review",
						"goal_template": "Review {{user_goal}} for security risks.",
						"deliverables":  []interface{}{"security findings"},
						"required":      true,
					},
					map[string]interface{}{
						"task_key":      "tests",
						"role":          "test-review",
						"goal_template": "Review {{user_goal}} for test coverage and regression risk.",
						"deliverables":  []interface{}{"test findings"},
						"required":      true,
					},
				},
			},
			map[string]interface{}{
				"phase_key": "synthesis",
				"name":      "Synthesis",
				"task_templates": []interface{}{
					map[string]interface{}{
						"task_key":      "report",
						"role":          "lead",
						"goal_template": "Synthesize the code review results for {{user_goal}}.",
						"depends_on":    []interface{}{"analysis.structure", "analysis.security", "analysis.tests"},
						"deliverables":  []interface{}{"final review report"},
						"required":      true,
					},
				},
			},
		},
		"limits": map[string]interface{}{
			"max_fix_cycles":    0,
			"max_dynamic_tasks": 0,
		},
	}
}

func codeReviewBlueprintConfig() map[string]interface{} {
	profileRef := func(key string) map[string]interface{} {
		return map[string]interface{}{"profile_key": key, "version": 1}
	}
	member := func(key, displayName string, capacity int) map[string]interface{} {
		return map[string]interface{}{
			"member_key": key, "display_name": displayName, "profile_ref": profileRef(key),
			"capacity": capacity, "task_assignment_mode": "role-match", "enabled": true,
		}
	}
	return map[string]interface{}{
		"schema_version":   1,
		"blueprint_key":    "code-review",
		"name":             "Code Review Team",
		"description":      "Parallel code review roles.",
		"goal_template":    "{{user_goal}}",
		"lead_profile_ref": profileRef("code-lead"),
		"members": []interface{}{
			member("structure-review", "Structure Reviewer", 1),
			member("security-review", "Security Reviewer", 1),
			member("test-review", "Test Reviewer", 1),
		},
		"workflow_ref": map[string]interface{}{"workflow_key": "code-review-flow", "version": 1},
		"policy":       map[string]interface{}{},
		"preferences":  map[string]interface{}{},
		"limits":       map[string]interface{}{"max_teammates": 4, "max_tasks": 20, "max_replan_cycles": 0},
	}
}
