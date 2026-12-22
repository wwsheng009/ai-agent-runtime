package team

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// GetTeamRunPlan returns the Run aggregate that owns the editable or frozen
// Plan. There is no separate Plan state to load.
func (s *SQLiteStore) GetTeamRunPlan(ctx context.Context, ownerID, workspaceID, runID string) (*TeamRun, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, ErrTeamRunNotFound
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	run, err := loadTeamRun(ctx, db, ownerID, strings.TrimSpace(runID))
	if err != nil {
		return nil, err
	}
	if run == nil || run.WorkspaceID != workspaceID {
		return nil, ErrTeamRunNotFound
	}
	return run, nil
}

// UpdateTeamRunPlan updates the single Plan embedded in the draft Run
// snapshot. The Run version is the only CAS fence; no second Plan revision or
// idempotency table is maintained.
func (s *SQLiteStore) UpdateTeamRunPlan(ctx context.Context, request TeamRunPlanUpdateRequest) (*TeamRun, error) {
	ownerID, err := validateTeamResourceOwner(request.OwnerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err := validateTeamResourceWorkspace(request.WorkspaceID)
	if err != nil {
		return nil, err
	}
	runID := strings.TrimSpace(request.RunID)
	if runID == "" || request.ExpectedVersion <= 0 {
		return nil, fmt.Errorf("%w: run_id and positive expected_version are required", ErrTeamResourceInvalid)
	}
	canonicalPlan, planConfig, findings := ValidateTeamPlanJSON(request.PlanConfig)
	if len(findings) > 0 {
		return nil, &TeamPlanValidationError{Findings: findings}
	}
	proposalHash := strings.TrimSpace(request.ProposalHash)
	if len(proposalHash) > maxTeamResourceKeyLength {
		return nil, fmt.Errorf("%w: proposal_hash must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}

	var updated *TeamRun
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		current, err := loadTeamRunTx(ctx, tx, ownerID, runID)
		if err != nil {
			return err
		}
		if current == nil || current.WorkspaceID != workspaceID {
			return ErrTeamRunNotFound
		}
		if !teamRunIsDraft(current) {
			return ErrTeamRunNotEditable
		}
		if current.Version != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamRunVersionConflict, request.ExpectedVersion, current.Version)
		}

		var envelope teamRunSnapshotEnvelope
		if err := json.Unmarshal(current.Snapshot, &envelope); err != nil {
			return fmt.Errorf("%w: decode working snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
		}
		updatedEnvelope, err := buildTeamRunSnapshotWithPlan(envelope, planConfig, canonicalPlan)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		updatedEnvelope.PlanUpdatedBy = firstNonEmptyString(strings.TrimSpace(request.CreatedBy), ownerID)
		updatedEnvelope.PlanUpdatedAt = formatTime(now)
		updatedEnvelope.PlanProposalHash = proposalHash
		updatedSnapshot, err := json.Marshal(updatedEnvelope)
		if err != nil {
			return fmt.Errorf("encode updated Team Run snapshot: %w", err)
		}
		if len(updatedSnapshot) > maxTeamRunSnapshotBytes {
			return fmt.Errorf("%w: Run snapshot exceeds %d bytes", ErrTeamResourceInvalid, maxTeamRunSnapshotBytes)
		}
		if err := updateTeamRunPlanSnapshotTx(ctx, tx, current, updatedEnvelope.SchemaVersion, updatedSnapshot); err != nil {
			return err
		}
		updated, err = loadTeamRunTx(ctx, tx, ownerID, runID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// Editing a legacy draft upgrades the envelope. Its row version, serialized
// bytes and checksum must advance together in the edit transaction.
func updateTeamRunPlanSnapshotTx(ctx context.Context, tx *sql.Tx, current *TeamRun, schema int, snapshot []byte) error {
	result, err := tx.ExecContext(ctx, `
		UPDATE team_runs
		SET snapshot_schema_version = ?, config_snapshot_json = ?, snapshot_checksum = ?,
			version = version + 1
		WHERE owner_id = ? AND workspace_id = ? AND id = ? AND version = ?
	`, schema, string(snapshot), digestTeamResource(snapshot),
		current.OwnerID, current.WorkspaceID, current.ID, current.Version)
	if err != nil {
		return fmt.Errorf("update Team Run Plan: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrTeamRunVersionConflict
	}
	return nil
}

func buildTeamRunSnapshotWithPlan(
	envelope teamRunSnapshotEnvelope,
	planConfig TeamPlanConfig,
	canonicalPlan json.RawMessage,
) (teamRunSnapshotEnvelope, error) {
	runtimeConfig, err := teamRunRuntimeConfigWithoutPlanFields(envelope.Config)
	if err != nil {
		return teamRunSnapshotEnvelope{}, err
	}
	executionConfig, err := teamPlanConfigToRunConfig(planConfig, runtimeConfig)
	if err != nil {
		return teamRunSnapshotEnvelope{}, err
	}
	// Project the proposed tasks, not the old Plan. In particular a Plan edit
	// can add or remove the last task assigned to the implicit lead.
	envelope.Config = executionConfig
	if err := validateTeamRunPlanMembers(planConfig, envelope); err != nil {
		return teamRunSnapshotEnvelope{}, err
	}

	blueprint, templateConfig, err := TeamTemplateConfigFromJSON(envelope.TemplateConfig)
	if err != nil && len(bytes.TrimSpace(envelope.TemplateConfig)) > 0 {
		return teamRunSnapshotEnvelope{}, err
	}
	effectiveSettings, err := BuildTeamRunEffectiveSettings(TeamRunEffectiveSettingsInput{
		Template: blueprint,
		Config:   executionConfig,
	})
	if err != nil {
		return teamRunSnapshotEnvelope{}, err
	}
	envelope.PlanSource = TeamRunPlanSourceManual
	envelope.PlanContentHash = digestTeamResource(canonicalPlan)
	if len(bytes.TrimSpace(templateConfig)) > 0 {
		envelope.TemplateConfig = append(json.RawMessage(nil), templateConfig...)
	}
	envelope.PlanConfig = append(json.RawMessage(nil), canonicalPlan...)
	envelope.EffectiveSettings = effectiveSettings
	envelope.EffectiveSettingsHash = EffectiveTeamRunSettingsHash(effectiveSettings)
	envelope.SchemaVersion = TeamRunSnapshotSchemaVersion
	return envelope, nil
}

func teamRunRuntimeConfigWithoutPlanFields(raw json.RawMessage) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return json.RawMessage(`{}`), nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, fmt.Errorf("%w: runtime config must be a JSON object", ErrTeamRunPlanInvalid)
	}
	for _, field := range []string{
		"tasks", "dependencies", "gates", "role_assignments", "plan_config",
	} {
		delete(object, field)
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("%w: encode runtime config: %v", ErrTeamRunPlanInvalid, err)
	}
	return encoded, nil
}

func validateTeamRunPlanMembers(planConfig TeamPlanConfig, envelope teamRunSnapshotEnvelope) error {
	config, err := decodeTeamRunStartConfig(envelope.Config)
	if err != nil {
		return &TeamRunPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("config", "runtime_config_invalid", err.Error()),
		}}
	}
	specs, pendingLead, err := teamRunPreviewMemberSpecs(config, envelope)
	if err != nil {
		return err
	}
	members := make(map[string]struct{}, len(specs)+1)
	if pendingLead || strings.TrimSpace(config.LeadSessionID) != "" {
		members["lead"] = struct{}{}
	}
	for index, member := range specs {
		id := strings.TrimSpace(member.ID)
		if id == "" {
			id = fmt.Sprintf("member-%d", index+1)
		}
		members[id] = struct{}{}
	}
	findings := make([]TeamPlanFinding, 0)
	for index, assignment := range planConfig.RoleAssignments {
		memberKey := strings.TrimSpace(assignment.MemberKey)
		if memberKey == "" {
			continue
		}
		if _, exists := members[memberKey]; !exists {
			findings = append(findings, teamPlanFinding(
				fmt.Sprintf("role_assignments[%d].member_key", index),
				"runtime_member_missing",
				"role assignment does not match a runtime member in the Run snapshot",
			))
		}
	}
	for index, task := range planConfig.Tasks {
		assignee := strings.TrimSpace(task.Assignee)
		if assignee == "" {
			continue
		}
		if _, exists := members[assignee]; !exists {
			findings = append(findings, teamPlanFinding(
				fmt.Sprintf("tasks[%d].assignee", index),
				"runtime_member_missing",
				"task assignee does not match a runtime member in the Run snapshot",
			))
		}
	}
	if len(findings) > 0 {
		return &TeamRunPlanValidationError{Findings: findings}
	}
	return nil
}

var _ TeamRunPlanEditor = (*SQLiteStore)(nil)
