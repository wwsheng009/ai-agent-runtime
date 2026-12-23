package team

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func goalDrivenBlueprintRevisionFixture(t *testing.T) (*SQLiteStore, *TeamTemplateVersion) {
	t.Helper()
	ctx := context.Background()
	store := newTestStore(t)
	definition, err := store.CreateTeamTemplate(ctx, TeamTemplateCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", Name: "Goal Team", Config: validTeamTemplateConfigConfig(),
	})
	require.NoError(t, err)
	_, revision, err := store.PublishTeamTemplate(ctx, TeamTemplateRevisionRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: definition.ID,
		ExpectedVersion: definition.Version, CreatedBy: "owner-a",
	})
	require.NoError(t, err)
	return store, revision
}

func TestParseLeadPlanProposalNormalizesAgainstFrozenBlueprint(t *testing.T) {
	_, revision := goalDrivenBlueprintRevisionFixture(t)
	blueprint, _, err := TeamTemplateConfigFromJSON(revision.Config)
	require.NoError(t, err)
	require.Equal(t, TeamTemplatePlanningModeGoalDriven, blueprint.PlanningMode)

	raw := `{
		"schema_version": 1,
		"plan_config": {
			"goal": "model supplied goal is overwritten",
			"template_key": "wrong-key",
			"tasks": [
				{
					"id": "review.backend",
					"task_key": "backend",
					"phase_key": "review",
					"phase_name": "Review",
					"role": "backend",
					"assignee": "backend",
					"goal": "Review the backend change",
					"required": true,
					"priority": 2
				},
				{
					"id": "review.integrate",
					"task_key": "integrate",
					"phase_key": "review",
					"phase_name": "Review",
					"role": "lead",
					"assignee": "lead",
					"goal": "Integrate the findings",
					"depends_on": ["review.backend"],
					"required": true,
					"priority": 1
				}
			]
		},
		"rationale": ["Review then integrate."],
		"questions": []
	}`
	provenance := LeadPlanProvenance{
		RequestID: "lead-plan-1", Adapter: LeadPlanAdapterLLM,
		BaseRunVersion: 3, BaseSnapshotChecksum: "checksum-3",
		TemplateKey: blueprint.TemplateKey,
	}
	canonical, proposal, findings := ParseLeadPlanProposalText(raw, provenance, blueprint, "Ship the change")
	require.Empty(t, findings)
	require.True(t, proposal.Valid)
	require.NotEmpty(t, canonical)
	assert.Equal(t, "Ship the change", proposal.PlanConfig.Goal)
	assert.Equal(t, blueprint.TemplateKey, proposal.PlanConfig.TemplateKey)
	assert.Equal(t, LeadPlanGoalDrivenWorkflowKey, proposal.PlanConfig.WorkflowKey)
	assert.Len(t, proposal.PlanConfig.RoleAssignments, 2)
	assert.Equal(t, 30, proposal.PlanConfig.Limits.MaxTasks)
	assert.Equal(t, proposal.ContentHash, LeadPlanProposalContentHash(proposal))
}

func TestParseLeadPlanProposalRejectsUnknownMemberAndStaleProvenanceShape(t *testing.T) {
	_, revision := goalDrivenBlueprintRevisionFixture(t)
	blueprint, _, err := TeamTemplateConfigFromJSON(revision.Config)
	require.NoError(t, err)
	raw := `{
		"schema_version": 1,
		"plan_config": {
			"tasks": [{
				"id": "review.security",
				"task_key": "security",
				"phase_key": "review",
				"phase_name": "Review",
				"role": "security",
				"assignee": "security",
				"goal": "Review security",
				"required": true,
				"priority": 1
			}]
		}
	}`
	_, proposal, findings := ParseLeadPlanProposalText(raw, LeadPlanProvenance{
		RequestID: "lead-plan-2", Adapter: LeadPlanAdapterLLM,
		BaseRunVersion: 1, BaseSnapshotChecksum: "checksum-1",
	}, blueprint, "Review it")
	require.NotEmpty(t, findings)
	require.False(t, proposal.Valid)
	codes := make(map[string]bool, len(findings))
	for _, finding := range findings {
		codes[finding.Code] = true
	}
	assert.True(t, codes["role_slot_unavailable"] || codes["role_not_in_template"], "%+v", findings)
}

func TestGoalDrivenPlanApplyPreflightAndStart(t *testing.T) {
	ctx := context.Background()
	store, revision := goalDrivenBlueprintRevisionFixture(t)
	provisioner := &cleanupRecordingProvisioner{}
	store.SetTeamRunSessionProvisioner(provisioner)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: revision.TemplateID,
		ExpectedTemplateVersion: revision.Version, Goal: "Ship the change",
		IdempotencyKey: "goal-driven-run",
	})
	require.NoError(t, err)
	planningContext, err := TeamRunPlanProposalContext(*run)
	require.NoError(t, err)
	require.Equal(t, TeamTemplatePlanningModeGoalDriven, planningContext.Mode)
	require.NotEmpty(t, planningContext.Template.Lead.Name)
	require.NotEmpty(t, planningContext.Template.Members[0].Role.Name)
	reportBeforePlan, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
	})
	require.NoError(t, err)
	require.False(t, reportBeforePlan.Ready)
	_, err = store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
		ExpectedVersion: run.Version, IdempotencyKey: "start-without-plan",
	})
	require.ErrorIs(t, err, ErrTeamRunPreflightBlocked)
	require.Zero(t, provisioner.created, "a draft without a Lead Plan must not provision Sessions")

	raw := `{
		"schema_version": 1,
		"plan_config": {
			"tasks": [
				{
					"id": "review.backend", "task_key": "backend", "phase_key": "review", "phase_name": "Review",
					"role": "backend", "assignee": "backend", "goal": "Review the backend change",
					"required": true, "priority": 2
				},
				{
					"id": "review.integrate", "task_key": "integrate", "phase_key": "review", "phase_name": "Review",
					"role": "lead", "assignee": "lead", "goal": "Integrate the findings",
					"depends_on": ["review.backend"], "required": true, "priority": 1
				}
			]
		}
	}`
	_, proposal, findings := ParseLeadPlanProposalText(raw, LeadPlanProvenance{
		RequestID: "goal-start-plan", Adapter: LeadPlanAdapterLLM,
		BaseRunVersion: run.Version, BaseSnapshotChecksum: run.SnapshotChecksum,
	}, planningContext.Template, planningContext.Goal)
	require.Empty(t, findings)
	require.True(t, proposal.Valid)

	planJSON, err := json.Marshal(proposal.PlanConfig)
	require.NoError(t, err)
	updated, err := store.UpdateTeamRunPlan(ctx, TeamRunPlanUpdateRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
		ExpectedVersion: run.Version, PlanConfig: planJSON, CreatedBy: run.OwnerID,
		ProposalHash: proposal.ContentHash,
	})
	require.NoError(t, err)
	require.NotNil(t, updated)
	var updatedSnapshot teamRunSnapshotEnvelope
	require.NoError(t, json.Unmarshal(updated.Snapshot, &updatedSnapshot))
	require.Equal(t, TeamRunPlanSourceManual, updatedSnapshot.PlanSource)
	require.Equal(t, proposal.ContentHash, updatedSnapshot.PlanProposalHash)
	backendPreview, err := PreviewTeamRunPrompt(*updated, "backend", "review.backend")
	require.NoError(t, err)
	require.Empty(t, backendPreview.Composition.Manifest.UnavailableSections)
	require.Contains(t, backendPreview.Composition.EffectivePrompt, "Work as a focused member")
	leadPreview, err := PreviewTeamRunPrompt(*updated, "lead", "review.integrate")
	require.NoError(t, err)
	require.Contains(t, leadPreview.Composition.EffectivePrompt, "Work as a focused member")

	report, err := store.PreflightTeamRun(ctx, TeamRunPreflightRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
	})
	require.NoError(t, err)
	require.True(t, report.Ready, "%+v", report.Findings)
	started, err := store.StartTeamRun(ctx, TeamRunStartRequest{
		OwnerID: run.OwnerID, WorkspaceID: run.WorkspaceID, RunID: run.ID,
		ExpectedVersion: updated.Version, IdempotencyKey: "start-goal-plan",
	})
	require.NoError(t, err)
	require.Equal(t, digestTeamResource(started.Snapshot), started.SnapshotChecksum)
	require.Equal(t, updated.PlanContentHash, started.PlanContentHash)
	require.NotEmpty(t, started.ID)
	require.Positive(t, provisioner.created)
}

func TestFrozenTeamRoleSnapshotComesFromRunSnapshot(t *testing.T) {
	ctx := context.Background()
	store, revision := goalDrivenBlueprintRevisionFixture(t)
	run, err := store.CreateTeamRunDraft(ctx, TeamRunCreateRequest{
		OwnerID: "owner-a", WorkspaceID: "workspace-a", TemplateID: revision.TemplateID,
		ExpectedTemplateVersion: revision.Version, Goal: "Review it",
		IdempotencyKey: "frozen-role-run",
	})
	require.NoError(t, err)
	snapshot, err := FrozenTeamRoleSnapshot(RunRecord{
		ExecutionPromptSnapshot: run.Snapshot,
		ExecutionPromptChecksum: run.SnapshotChecksum,
	}, "backend")
	require.NoError(t, err)
	require.NotNil(t, snapshot)
	require.Equal(t, "team_role", snapshot.Ref.Source)
	require.Equal(t, "backend", snapshot.Ref.Key)
	require.Contains(t, snapshot.Spec.RolePrompt, "Work as a focused member")
	encoded, err := json.Marshal(snapshot)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"role_spec"`)
	require.NotContains(t, string(encoded), `"definition"`)
	binding, err := snapshot.Binding()
	require.NoError(t, err)
	require.Contains(t, binding.PromptText, "Work as a focused member")

	missing, err := FrozenTeamRoleSnapshot(RunRecord{
		ExecutionPromptSnapshot: run.Snapshot,
		ExecutionPromptChecksum: run.SnapshotChecksum,
	}, "missing")
	require.NoError(t, err)
	require.Nil(t, missing)

	corrupt := RunRecord{ExecutionPromptSnapshot: run.Snapshot, ExecutionPromptChecksum: "bad"}
	_, err = FrozenTeamRoleSnapshot(corrupt, "backend")
	require.ErrorIs(t, err, ErrTeamRunSnapshotCorrupt)
}
