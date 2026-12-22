package team

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newPublishedTeamPlanFixture(t *testing.T) (*SQLiteStore, *TeamTemplate, *TeamTemplateVersion) {
	t.Helper()
	return newPublishedTeamPlanWithWorkflow(t, validTeamWorkflowConfig())
}

func newPublishedTeamPlanWithWorkflow(t *testing.T, workflowConfig json.RawMessage) (*SQLiteStore, *TeamTemplate, *TeamTemplateVersion) {
	t.Helper()
	ctx := context.Background()
	store := newTestStore(t)

	canonicalWorkflow, _, workflowFindings := ValidateTeamWorkflowJSON(workflowConfig)
	require.Empty(t, workflowFindings)
	var templateConfig map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(validTeamTemplateConfigConfig(), &templateConfig))
	delete(templateConfig, "planning_mode")
	templateConfig["workflow"] = canonicalWorkflow
	config, err := json.Marshal(templateConfig)
	require.NoError(t, err)

	definition, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: config,
	})
	require.NoError(t, err)
	_, revision, err := store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "owner-a",
	})
	require.NoError(t, err)
	require.NotNil(t, revision)
	return store, definition, revision
}

func refreshTeamPlanTestBlueprintHash(t *testing.T, revision *TeamTemplateVersion) {
	t.Helper()
	canonical, _, findings := ValidateTeamTemplateConfig(revision.Config)
	require.Empty(t, findings)
	revision.ContentHash = digestTeamResource(canonical)
}

func TestCompileTeamPlanFromTemplateIsDeterministicAndCanonical(t *testing.T) {
	_, _, revision := newPublishedTeamPlanFixture(t)

	templatedRevision := *revision
	var templateConfig map[string]json.RawMessage
	var err error
	require.NoError(t, json.Unmarshal(revision.Config, &templateConfig))
	templateConfig["goal_template"] = json.RawMessage(`"Deliver: {{user_goal}}"`)
	templatedRevision.Config, err = json.Marshal(templateConfig)
	require.NoError(t, err)
	refreshTeamPlanTestBlueprintHash(t, &templatedRevision)

	first, err := CompileTeamPlanFromTemplate(&templatedRevision, "  Ship the feature  ")
	require.NoError(t, err)
	second, err := CompileTeamPlanFromTemplate(&templatedRevision, "Ship the feature")
	require.NoError(t, err)
	assert.Equal(t, first.Canonical, second.Canonical)
	assert.Equal(t, first.ContentHash, second.ContentHash)
	assert.Equal(t, "Deliver: Ship the feature", first.Config.Goal)
	require.Len(t, first.Config.Tasks, 3)
	assert.Equal(t, "discovery.scope", first.Config.Tasks[0].ID)
	assert.Equal(t, "Define the scope for Deliver: Ship the feature", first.Config.Tasks[0].Goal)
	assert.Equal(t, []string{"discovery.scope"}, first.Config.Tasks[1].DependsOn)
	assert.Equal(t, "implementation.build", first.Config.Tasks[1].ID)
	assert.Equal(t, "implementation.review", first.Config.Tasks[2].ID)
	assert.Equal(t, "review_gate", first.Config.Tasks[2].Kind)
	assert.Equal(t, "implementation-review", first.Config.Tasks[2].GateKey)
	assert.Equal(t, []string{"implementation.build"}, first.Config.Tasks[2].DependsOn)
	require.Len(t, first.Config.Gates, 1)
	assert.Equal(t, "implementation", first.Config.Gates[0].PhaseKey)
	assert.Equal(t, []string{"implementation.build"}, first.Config.Gates[0].TaskIDs)
	assert.Equal(t, "lead", first.Config.Gates[0].ReviewerRole)
	assert.Equal(t, "implementation.review", first.Config.Gates[0].ReviewTaskID)

	reordered := cloneTeamPlanConfig(first.Config)
	reordered.Tasks[0], reordered.Tasks[1] = reordered.Tasks[1], reordered.Tasks[0]
	reordered.RoleAssignments[0], reordered.RoleAssignments[1] = reordered.RoleAssignments[1], reordered.RoleAssignments[0]
	raw, err := json.Marshal(reordered)
	require.NoError(t, err)
	canonical, _, findings := ValidateTeamPlanJSON(raw)
	require.Empty(t, findings)
	assert.Equal(t, first.Canonical, canonical)
}

func TestCompileTeamPlanRejectsUnresolvedWorkflowAndUnconfiguredRole(t *testing.T) {
	_, _, revision := newPublishedTeamPlanFixture(t)

	unresolved := *revision
	var unresolvedConfig map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(unresolved.Config, &unresolvedConfig))
	delete(unresolvedConfig, "workflow")
	unresolved.Config, _ = json.Marshal(unresolvedConfig)
	refreshTeamPlanTestBlueprintHash(t, &unresolved)
	_, err := CompileTeamPlanFromTemplate(&unresolved, "Ship it")
	require.ErrorIs(t, err, ErrTeamPlanInvalid)
	var validationErr *TeamPlanValidationError
	require.ErrorAs(t, err, &validationErr)
	assert.Contains(t, teamPlanFindingCodes(validationErr.Findings), "workflow_required")

	invalidRole := *revision
	_, invalidBlueprint, findings := ValidateTeamTemplateConfig(revision.Config)
	require.Empty(t, findings)
	config := *invalidBlueprint.Workflow
	config.Phases[1].TaskTemplates[0].Role = "unconfigured"
	workflowRaw, err := json.Marshal(config)
	require.NoError(t, err)
	canonicalWorkflow, _, workflowFindings := ValidateTeamWorkflowJSON(workflowRaw)
	require.Empty(t, workflowFindings)
	var invalidConfig map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(revision.Config, &invalidConfig))
	invalidConfig["workflow"] = canonicalWorkflow
	invalidRole.Config, _ = json.Marshal(invalidConfig)
	refreshTeamPlanTestBlueprintHash(t, &invalidRole)
	_, err = CompileTeamPlanFromTemplate(&invalidRole, "Ship it")
	require.ErrorIs(t, err, ErrTeamPlanRoleUnavailable)
}

func TestCompileTeamPlanRejectsNonIndependentReviewerAndTaskLimit(t *testing.T) {
	_, _, revision := newPublishedTeamPlanFixture(t)

	nonIndependent := *revision
	_, nonIndependentBlueprint, findings := ValidateTeamTemplateConfig(revision.Config)
	require.Empty(t, findings)
	config := *nonIndependentBlueprint.Workflow
	config.Phases[1].Gate.ReviewerRole = "backend"
	workflowRaw, err := json.Marshal(config)
	require.NoError(t, err)
	canonicalWorkflow, _, workflowFindings := ValidateTeamWorkflowJSON(workflowRaw)
	require.Empty(t, workflowFindings)
	var nonIndependentConfig map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(revision.Config, &nonIndependentConfig))
	nonIndependentConfig["workflow"] = canonicalWorkflow
	nonIndependent.Config, _ = json.Marshal(nonIndependentConfig)
	refreshTeamPlanTestBlueprintHash(t, &nonIndependent)
	_, err = CompileTeamPlanFromTemplate(&nonIndependent, "Ship it")
	var validationErr *TeamPlanValidationError
	require.ErrorAs(t, err, &validationErr)
	assert.Contains(t, teamPlanFindingCodes(validationErr.Findings), "reviewer_role_unavailable")

	overLimit := *revision
	var templateConfig map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(overLimit.Config, &templateConfig))
	templateConfig["limits"] = json.RawMessage(`{"max_teammates":2,"max_tasks":2,"max_replan_cycles":1}`)
	overLimit.Config, err = json.Marshal(templateConfig)
	require.NoError(t, err)
	refreshTeamPlanTestBlueprintHash(t, &overLimit)
	_, err = CompileTeamPlanFromTemplate(&overLimit, "Ship it")
	require.ErrorAs(t, err, &validationErr)
	assert.Contains(t, teamPlanFindingCodes(validationErr.Findings), "task_limit_exceeded")
}

func TestValidateTeamPlanJSONRejectsUnknownFieldsDependenciesCyclesAndLimits(t *testing.T) {
	_, _, blueprintRevision := newPublishedTeamPlanFixture(t)
	compilation, err := CompileTeamPlanFromTemplate(blueprintRevision, "Ship it")
	require.NoError(t, err)

	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(compilation.Canonical, &object))
	var tasks []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(object["tasks"], &tasks))
	tasks[0]["future_field"] = json.RawMessage(`true`)
	object["tasks"], err = json.Marshal(tasks)
	require.NoError(t, err)
	raw, err := json.Marshal(object)
	require.NoError(t, err)
	_, _, findings := ValidateTeamPlanJSON(raw)
	require.NotEmpty(t, findings)
	assert.Equal(t, "tasks[0].future_field", findings[0].Path)
	assert.Equal(t, "unknown_field", findings[0].Code)

	config := cloneTeamPlanConfig(compilation.Config)
	config.Tasks[0].DependsOn = []string{config.Tasks[1].ID}
	config.Tasks[1].DependsOn = []string{config.Tasks[0].ID}
	raw, err = json.Marshal(config)
	require.NoError(t, err)
	_, _, findings = ValidateTeamPlanJSON(raw)
	assert.Contains(t, teamPlanFindingCodes(findings), "dependency_cycle")

	config = cloneTeamPlanConfig(compilation.Config)
	config.Tasks[0].DependsOn = []string{"missing.task"}
	raw, err = json.Marshal(config)
	require.NoError(t, err)
	_, _, findings = ValidateTeamPlanJSON(raw)
	assert.Contains(t, teamPlanFindingCodes(findings), "unknown_dependency")

	config = cloneTeamPlanConfig(compilation.Config)
	config.Limits.MaxTasks = len(config.Tasks) - 1
	config.Limits.MaxDynamicTasks = maxTeamPlanDynamicTasks + 1
	config.Limits.MaxFixCycles = 0
	raw, err = json.Marshal(config)
	require.NoError(t, err)
	_, _, findings = ValidateTeamPlanJSON(raw)
	codes := teamPlanFindingCodes(findings)
	assert.Contains(t, codes, "task_limit_below_plan")
	assert.Contains(t, codes, "invalid_max_dynamic_tasks")
	assert.Contains(t, codes, "gate_requires_fix_cycle")

	config = cloneTeamPlanConfig(compilation.Config)
	config.Tasks[0].Role = "not-configured"
	raw, err = json.Marshal(config)
	require.NoError(t, err)
	_, _, findings = ValidateTeamPlanJSON(raw)
	assert.Contains(t, teamPlanFindingCodes(findings), "role_slot_unavailable")

	config = cloneTeamPlanConfig(compilation.Config)
	config.Gates[0].ReviewerRole = ""
	raw, err = json.Marshal(config)
	require.NoError(t, err)
	_, _, findings = ValidateTeamPlanJSON(raw)
	assert.Contains(t, teamPlanFindingCodes(findings), "reviewer_role_required")

	config = cloneTeamPlanConfig(compilation.Config)
	config.Gates[0].ReviewTaskID = ""
	raw, err = json.Marshal(config)
	require.NoError(t, err)
	_, _, findings = ValidateTeamPlanJSON(raw)
	assert.Contains(t, teamPlanFindingCodes(findings), "review_task_required")

	config = cloneTeamPlanConfig(compilation.Config)
	for index := range config.Tasks {
		if config.Tasks[index].Kind == "review_gate" {
			config.Tasks[index].Assignee = "backend"
			break
		}
	}
	raw, err = json.Marshal(config)
	require.NoError(t, err)
	_, _, findings = ValidateTeamPlanJSON(raw)
	assert.Contains(t, teamPlanFindingCodes(findings), "reviewer_not_independent")
}

func TestValidateTeamPlanJSONBoundsArrayExpansionAndFindings(t *testing.T) {
	taskCount := maxTeamPlanTasks + 20_000
	taskItems := strings.Repeat("{},", taskCount-1) + "{}"
	raw := json.RawMessage(`{"tasks":[` + taskItems + `]}`)
	_, _, findings := ValidateTeamPlanJSON(raw)
	require.Len(t, findings, 1)
	assert.Equal(t, "invalid_task_count", findings[0].Code)

	_, _, blueprintRevision := newPublishedTeamPlanFixture(t)
	compilation, err := CompileTeamPlanFromTemplate(blueprintRevision, "Ship it")
	require.NoError(t, err)
	config := cloneTeamPlanConfig(compilation.Config)
	config.Tasks[0].DependsOn = make([]string, maxTeamPlanTasks+1)
	raw, err = json.Marshal(config)
	require.NoError(t, err)
	_, _, findings = ValidateTeamPlanJSON(raw)
	require.Len(t, findings, 1)
	assert.Equal(t, "too_many_items", findings[0].Code)
	assert.Equal(t, "tasks[0].depends_on", findings[0].Path)

	config.Tasks = make([]TeamPlanTask, maxTeamPlanTasks)
	for index := range config.Tasks {
		config.Tasks[index] = TeamPlanTask{
			ID:        "invalid",
			TaskKey:   "invalid",
			PhaseKey:  "invalid",
			PhaseName: "invalid",
			Role:      "missing-role",
			Assignee:  "missing-assignee",
			Goal:      "invalid",
		}
	}
	raw, err = json.Marshal(config)
	require.NoError(t, err)
	_, _, findings = ValidateTeamPlanJSON(raw)
	require.Len(t, findings, maxTeamPlanFindings+1)
	assert.Equal(t, "validation_findings_truncated", findings[len(findings)-1].Code)
}

func teamPlanFindingCodes(findings []TeamPlanFinding) []string {
	codes := make([]string, 0, len(findings))
	for _, finding := range findings {
		codes = append(codes, finding.Code)
	}
	return codes
}
