package team

import (
	"encoding/json"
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
