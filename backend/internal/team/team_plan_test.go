package team

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newPublishedTeamPlanFixture(t *testing.T) (*SQLiteStore, *TeamDefinition, *TeamDefinitionVersion) {
	t.Helper()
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
	_, err = store.PublishTeamWorkflow(ctx, TeamWorkflowPublishRequest{
		ID: workflow.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
		ExpectedVersion: 1, Version: 1,
	})
	require.NoError(t, err)

	definition, err := store.CreateTeamDefinition(ctx, TeamDefinitionCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Engineering",
		Config: validTeamBlueprintConfigWithWorkflow("engineering", "engineering", 1, 1, "feature-delivery", 1),
	})
	require.NoError(t, err)
	_, revision, err := store.PublishTeamDefinition(ctx, TeamDefinitionBlueprintRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", DefinitionID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "owner-a",
	})
	require.NoError(t, err)
	require.NotNil(t, revision)
	return store, definition, revision
}

func teamPlanCompileRequestFor(revision *TeamDefinitionVersion, key string) TeamPlanCompileRequest {
	return TeamPlanCompileRequest{
		OwnerID:          "owner-a",
		WorkspaceID:      "workspace-a",
		BlueprintID:      revision.DefinitionID,
		BlueprintVersion: revision.Version,
		Goal:             "Ship the feature",
		IdempotencyKey:   key,
		CreatedBy:        "owner-a",
	}
}

func refreshTeamPlanTestBlueprintHash(t *testing.T, revision *TeamDefinitionVersion) {
	t.Helper()
	canonical, _, findings := ValidateTeamBlueprint(revision.Config)
	require.Empty(t, findings)
	envelope, err := json.Marshal(struct {
		Config           json.RawMessage                         `json:"config"`
		ResolvedProfiles []TeamBlueprintResolvedProfileReference `json:"resolved_profiles"`
		ResolvedWorkflow *TeamWorkflowResolvedReference          `json:"resolved_workflow,omitempty"`
	}{
		Config:           canonical,
		ResolvedProfiles: revision.ResolvedProfiles,
		ResolvedWorkflow: revision.ResolvedWorkflow,
	})
	require.NoError(t, err)
	revision.ContentHash = digestTeamResource(envelope)
}

func TestCompileTeamPlanFromBlueprintIsDeterministicAndCanonical(t *testing.T) {
	_, _, revision := newPublishedTeamPlanFixture(t)

	templatedRevision := *revision
	var blueprintConfig map[string]json.RawMessage
	var err error
	require.NoError(t, json.Unmarshal(revision.Config, &blueprintConfig))
	blueprintConfig["goal_template"] = json.RawMessage(`"Deliver: {{user_goal}}"`)
	templatedRevision.Config, err = json.Marshal(blueprintConfig)
	require.NoError(t, err)
	refreshTeamPlanTestBlueprintHash(t, &templatedRevision)

	first, err := CompileTeamPlanFromBlueprint(&templatedRevision, "  Ship the feature  ")
	require.NoError(t, err)
	second, err := CompileTeamPlanFromBlueprint(&templatedRevision, "Ship the feature")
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
	unresolved.ResolvedWorkflow = nil
	refreshTeamPlanTestBlueprintHash(t, &unresolved)
	_, err := CompileTeamPlanFromBlueprint(&unresolved, "Ship it")
	require.ErrorIs(t, err, ErrTeamPlanWorkflowUnresolved)

	invalidRole := *revision
	invalidRole.ResolvedProfiles = cloneTeamBlueprintResolvedProfiles(revision.ResolvedProfiles)
	invalidRole.ResolvedWorkflow = cloneTeamWorkflowResolvedReference(revision.ResolvedWorkflow)
	workflow := *invalidRole.ResolvedWorkflow
	var config TeamWorkflowConfig
	require.NoError(t, json.Unmarshal(workflow.Config, &config))
	config.Phases[1].TaskTemplates[0].Role = "unconfigured"
	workflow.Config, err = json.Marshal(config)
	require.NoError(t, err)
	canonicalWorkflow, _, findings := ValidateTeamWorkflowJSON(workflow.Config)
	require.Empty(t, findings)
	workflow.Config = canonicalWorkflow
	workflow.ContentHash = digestTeamResource(canonicalWorkflow)
	invalidRole.ResolvedWorkflow = &workflow
	refreshTeamPlanTestBlueprintHash(t, &invalidRole)
	_, err = CompileTeamPlanFromBlueprint(&invalidRole, "Ship it")
	require.ErrorIs(t, err, ErrTeamPlanRoleUnavailable)
}

func TestCompileTeamPlanRejectsNonIndependentReviewerAndTaskLimit(t *testing.T) {
	_, _, revision := newPublishedTeamPlanFixture(t)

	nonIndependent := *revision
	nonIndependent.ResolvedWorkflow = cloneTeamWorkflowResolvedReference(revision.ResolvedWorkflow)
	workflow := *nonIndependent.ResolvedWorkflow
	var config TeamWorkflowConfig
	var err error
	require.NoError(t, json.Unmarshal(workflow.Config, &config))
	config.Phases[1].Gate.ReviewerRole = "backend"
	workflow.Config, err = json.Marshal(config)
	require.NoError(t, err)
	canonicalWorkflow, _, findings := ValidateTeamWorkflowJSON(workflow.Config)
	require.Empty(t, findings)
	workflow.Config = canonicalWorkflow
	workflow.ContentHash = digestTeamResource(canonicalWorkflow)
	nonIndependent.ResolvedWorkflow = &workflow
	refreshTeamPlanTestBlueprintHash(t, &nonIndependent)
	_, err = CompileTeamPlanFromBlueprint(&nonIndependent, "Ship it")
	var validationErr *TeamPlanValidationError
	require.ErrorAs(t, err, &validationErr)
	assert.Contains(t, teamPlanFindingCodes(validationErr.Findings), "reviewer_role_unavailable")

	overLimit := *revision
	var blueprintConfig map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(overLimit.Config, &blueprintConfig))
	blueprintConfig["limits"] = json.RawMessage(`{"max_teammates":2,"max_tasks":2,"max_replan_cycles":1}`)
	overLimit.Config, err = json.Marshal(blueprintConfig)
	require.NoError(t, err)
	refreshTeamPlanTestBlueprintHash(t, &overLimit)
	_, err = CompileTeamPlanFromBlueprint(&overLimit, "Ship it")
	require.ErrorAs(t, err, &validationErr)
	assert.Contains(t, teamPlanFindingCodes(validationErr.Findings), "task_limit_exceeded")
}

func TestValidateTeamPlanJSONRejectsUnknownFieldsDependenciesCyclesAndLimits(t *testing.T) {
	_, _, blueprintRevision := newPublishedTeamPlanFixture(t)
	compilation, err := CompileTeamPlanFromBlueprint(blueprintRevision, "Ship it")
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
	compilation, err := CompileTeamPlanFromBlueprint(blueprintRevision, "Ship it")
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

func TestSQLiteTeamPlanRegistryIdempotencyRevisionsIsolationAndImmutability(t *testing.T) {
	ctx := context.Background()
	store, _, blueprintRevision := newPublishedTeamPlanFixture(t)
	request := teamPlanCompileRequestFor(blueprintRevision, "plan-create-1")

	plan, revision, err := store.CompileTeamPlan(ctx, request)
	require.NoError(t, err)
	require.NotNil(t, plan)
	require.NotNil(t, revision)
	assert.Equal(t, int64(1), plan.LatestRevision)
	assert.Equal(t, int64(1), revision.Revision)
	assert.True(t, revision.Compiled)

	retryPlan, retryRevision, err := store.CompileTeamPlan(ctx, request)
	require.NoError(t, err)
	assert.Equal(t, plan.ID, retryPlan.ID)
	assert.Equal(t, revision.ID, retryRevision.ID)

	conflictingRetry := request
	conflictingRetry.Goal = "Different goal"
	_, _, err = store.CompileTeamPlan(ctx, conflictingRetry)
	require.ErrorIs(t, err, ErrTeamPlanIdempotencyConflict)

	foreign, err := store.GetTeamPlan(ctx, "owner-b", "workspace-a", plan.ID)
	require.ErrorIs(t, err, ErrTeamPlanNotFound)
	assert.Nil(t, foreign)
	foreignRevision, err := store.GetTeamPlanRevision(ctx, "owner-a", "workspace-b", plan.ID, 1)
	require.ErrorIs(t, err, ErrTeamPlanNotFound)
	assert.Nil(t, foreignRevision)

	plans, err := store.ListTeamPlans(ctx, "owner-a", "workspace-a", TeamPlanStatusCompiled, 10)
	require.NoError(t, err)
	require.Len(t, plans, 1)
	assert.Equal(t, plan.ID, plans[0].ID)

	appendRequest := request
	appendRequest.PlanID = plan.ID
	appendRequest.ExpectedRevision = 1
	appendRequest.IdempotencyKey = "plan-append-1"
	appendRequest.Goal = "Ship a follow-up"
	updatedPlan, revisionTwo, err := store.CompileTeamPlan(ctx, appendRequest)
	require.NoError(t, err)
	assert.Equal(t, int64(2), updatedPlan.LatestRevision)
	assert.Equal(t, int64(2), revisionTwo.Revision)
	assert.Equal(t, plan.ID, revisionTwo.PlanID)

	revisionOneAfter, err := store.GetTeamPlanRevision(ctx, "owner-a", "workspace-a", plan.ID, 1)
	require.NoError(t, err)
	assert.Equal(t, revision.ContentHash, revisionOneAfter.ContentHash)
	assert.JSONEq(t, string(revision.Config), string(revisionOneAfter.Config))
	revisions, err := store.ListTeamPlanRevisions(ctx, "owner-a", "workspace-a", plan.ID)
	require.NoError(t, err)
	require.Len(t, revisions, 2)
	assert.Equal(t, int64(2), revisions[0].Revision)
	assert.Equal(t, int64(1), revisions[1].Revision)

	_, err = store.db.ExecContext(ctx, `
		UPDATE team_plan_revisions SET content_hash = 'tampered' WHERE id = ?
	`, revision.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "immutable")
	_, err = store.db.ExecContext(ctx, `DELETE FROM team_plan_revisions WHERE id = ?`, revision.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "immutable")
	_, err = store.db.ExecContext(ctx, `
		UPDATE team_plan_idempotency SET request_hash = 'tampered'
		WHERE idempotency_key = ?
	`, request.IdempotencyKey)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "immutable")
}

func TestSQLiteTeamPlanUsesPinnedBlueprintSnapshotsAndRejectsArchivedBlueprint(t *testing.T) {
	ctx := context.Background()
	store, definition, blueprintRevision := newPublishedTeamPlanFixture(t)
	before, err := CompileTeamPlanFromBlueprint(blueprintRevision, "Ship it")
	require.NoError(t, err)

	profile, err := store.GetTeamProfileByKey(ctx, "owner-a", "workspace-a", "engineering")
	require.NoError(t, err)
	require.NotNil(t, profile)
	updatedProfileConfig := validTeamProfileConfig("engineering", "Engineering v2")
	_, err = store.UpdateTeamProfile(ctx, TeamProfileUpdateRequest{
		ID: profile.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
		ExpectedVersion: profile.LatestVersion, CreatedBy: "owner-a",
		Config: updatedProfileConfig,
	})
	require.NoError(t, err)
	_, err = store.PublishTeamProfile(ctx, TeamProfilePublishRequest{
		ID: profile.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
		ExpectedVersion: 2, Version: 2,
	})
	require.NoError(t, err)

	workflow, err := store.GetTeamWorkflowByKey(ctx, "owner-a", "workspace-a", "feature-delivery")
	require.NoError(t, err)
	require.NotNil(t, workflow)
	var workflowConfig TeamWorkflowConfig
	require.NoError(t, json.Unmarshal(validTeamWorkflowConfig(), &workflowConfig))
	workflowConfig.Name = "Feature Delivery v2"
	workflowRaw, err := json.Marshal(workflowConfig)
	require.NoError(t, err)
	_, err = store.UpdateTeamWorkflow(ctx, TeamWorkflowUpdateRequest{
		ID: workflow.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
		ExpectedVersion: workflow.LatestVersion, CreatedBy: "owner-a",
		Config: workflowRaw,
	})
	require.NoError(t, err)
	_, err = store.PublishTeamWorkflow(ctx, TeamWorkflowPublishRequest{
		ID: workflow.ID, OwnerID: "owner-a", WorkspaceID: "workspace-a",
		ExpectedVersion: 2, Version: 2,
	})
	require.NoError(t, err)

	readBlueprint, err := store.GetTeamDefinitionVersion(ctx, "owner-a", "workspace-a", definition.ID, blueprintRevision.Version)
	require.NoError(t, err)
	after, err := CompileTeamPlanFromBlueprint(readBlueprint, "Ship it")
	require.NoError(t, err)
	assert.Equal(t, before.ContentHash, after.ContentHash)
	assert.Equal(t, blueprintRevision.ResolvedWorkflow.Version, after.ResolvedWorkflow.Version)
	assert.Equal(t, blueprintRevision.ResolvedProfiles[0].Version, after.ResolvedProfiles[0].Version)

	_, compiledRevision, err := store.CompileTeamPlan(ctx, teamPlanCompileRequestFor(blueprintRevision, "plan-archived"))
	require.NoError(t, err)
	require.Len(t, compiledRevision.ResolvedProfiles, 2)
	assert.Equal(t, int64(1), compiledRevision.ResolvedProfiles[0].Version)
	require.NotNil(t, compiledRevision.ResolvedWorkflow)
	assert.Equal(t, int64(1), compiledRevision.ResolvedWorkflow.Version)
	assert.JSONEq(t, string(blueprintRevision.ResolvedWorkflow.Config), string(compiledRevision.ResolvedWorkflow.Config))
	require.NoError(t, store.ArchiveTeamDefinition(ctx, "owner-a", "workspace-a", definition.ID))
	archivedRequest := teamPlanCompileRequestFor(blueprintRevision, "plan-archived-new")
	_, _, err = store.CompileTeamPlan(ctx, archivedRequest)
	require.ErrorIs(t, err, ErrTeamPlanBlueprintArchived)

	// A retry for a completed idempotency key remains stable after archival.
	retryPlan, _, err := store.CompileTeamPlan(ctx, teamPlanCompileRequestFor(blueprintRevision, "plan-archived"))
	require.NoError(t, err)
	assert.NotEmpty(t, retryPlan.ID)
}

func TestSQLiteTeamPlanRegistryOptimisticRevisionConflict(t *testing.T) {
	ctx := context.Background()
	store, _, blueprintRevision := newPublishedTeamPlanFixture(t)
	plan, _, err := store.CompileTeamPlan(ctx, teamPlanCompileRequestFor(blueprintRevision, "plan-cas-create"))
	require.NoError(t, err)

	request := teamPlanCompileRequestFor(blueprintRevision, "plan-cas-stale")
	request.PlanID = plan.ID
	request.ExpectedRevision = 0
	_, _, err = store.CompileTeamPlan(ctx, request)
	require.ErrorIs(t, err, ErrTeamPlanInvalid)

	request.ExpectedRevision = 2
	request.IdempotencyKey = "plan-cas-mismatch"
	_, _, err = store.CompileTeamPlan(ctx, request)
	require.ErrorIs(t, err, ErrTeamPlanVersionConflict)
}
