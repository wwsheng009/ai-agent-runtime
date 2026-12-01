package team

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (s *SQLiteStore) GetTeamRunPlan(ctx context.Context, ownerID, workspaceID, runID string) (*TeamRunPlanState, error) {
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
	state := &TeamRunPlanState{Run: run}
	edit, err := loadLatestTeamRunPlanEdit(ctx, db, run.ID)
	if err != nil {
		return nil, err
	}
	state.PlanEdit = edit
	if strings.TrimSpace(run.ExecutionSnapshotID) != "" {
		snapshot, err := loadTeamRunExecutionSnapshot(ctx, db, run.ID)
		if err != nil {
			return nil, err
		}
		state.ExecutionSnapshot = snapshot
	}
	return state, nil
}

func (s *SQLiteStore) BindTeamRunPlan(ctx context.Context, request TeamRunPlanBindRequest) (*TeamRunPlanState, error) {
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
	idempotencyKey := strings.TrimSpace(request.IdempotencyKey)
	if idempotencyKey == "" || len(idempotencyKey) > maxTeamResourceKeyLength {
		return nil, fmt.Errorf("%w: idempotency_key is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	source := strings.TrimSpace(request.Source)
	if source == "" {
		switch {
		case strings.TrimSpace(request.PlanID) != "":
			source = TeamRunPlanEditSourceBoundRevision
		case strings.TrimSpace(request.BlueprintID) != "":
			source = TeamRunPlanEditSourceCompiled
		default:
			return nil, fmt.Errorf("%w: plan_id/revision or blueprint_id/version is required", ErrTeamRunPlanInvalid)
		}
	}
	switch source {
	case TeamRunPlanEditSourceBoundRevision:
		if strings.TrimSpace(request.PlanID) == "" || request.PlanRevision <= 0 {
			return nil, fmt.Errorf("%w: plan_id and positive plan_revision are required", ErrTeamRunPlanInvalid)
		}
		if strings.TrimSpace(request.BlueprintID) != "" || request.BlueprintVersion != 0 {
			return nil, fmt.Errorf("%w: supply either plan binding or blueprint compile, not both", ErrTeamRunPlanInvalid)
		}
	case TeamRunPlanEditSourceCompiled:
		if strings.TrimSpace(request.BlueprintID) == "" || request.BlueprintVersion <= 0 {
			return nil, fmt.Errorf("%w: blueprint_id and positive blueprint_version are required", ErrTeamRunPlanInvalid)
		}
		if strings.TrimSpace(request.PlanID) != "" || request.PlanRevision != 0 {
			return nil, fmt.Errorf("%w: supply either plan binding or blueprint compile, not both", ErrTeamRunPlanInvalid)
		}
	default:
		return nil, fmt.Errorf("%w: unsupported plan edit source %q", ErrTeamRunPlanInvalid, source)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}

	keyHash := digestTeamResource([]byte("bind_team_run_plan\x00" + ownerID + "\x00" + runID + "\x00" + idempotencyKey))
	requestBody := struct {
		Source           string `json:"source"`
		PlanID           string `json:"plan_id,omitempty"`
		PlanRevision     int64  `json:"plan_revision,omitempty"`
		BlueprintID      string `json:"blueprint_id,omitempty"`
		BlueprintVersion int64  `json:"blueprint_version,omitempty"`
		Goal             string `json:"goal,omitempty"`
		ExpectedVersion  int64  `json:"expected_version"`
	}{
		Source:           source,
		PlanID:           strings.TrimSpace(request.PlanID),
		PlanRevision:     request.PlanRevision,
		BlueprintID:      strings.TrimSpace(request.BlueprintID),
		BlueprintVersion: request.BlueprintVersion,
		Goal:             strings.TrimSpace(request.Goal),
		ExpectedVersion:  request.ExpectedVersion,
	}
	requestBytes, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("encode Team Run plan bind request: %w", err)
	}
	requestDigest := digestTeamResource(requestBytes)

	var state *TeamRunPlanState
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		current, err := loadTeamRunTx(ctx, tx, ownerID, runID)
		if err != nil {
			return err
		}
		if current == nil || current.WorkspaceID != workspaceID {
			return ErrTeamRunNotFound
		}
		if existing, err := loadTeamRunPlanEditByIdempotencyTx(ctx, tx, runID, keyHash); err != nil {
			return err
		} else if existing != nil {
			if existing.RequestDigest != requestDigest {
				return ErrTeamRunPlanIdempotencyConflict
			}
			state, err = loadTeamRunPlanStateTx(ctx, tx, ownerID, workspaceID, runID)
			return err
		}
		if current.Status != TeamRunStatusDraft || current.Phase != TeamRunPhaseDraft || strings.TrimSpace(current.LegacyTeamID) != "" {
			return ErrTeamRunNotEditable
		}
		if current.Version != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamRunVersionConflict, request.ExpectedVersion, current.Version)
		}

		var envelope teamRunSnapshotEnvelope
		if err := json.Unmarshal(current.Snapshot, &envelope); err != nil {
			return fmt.Errorf("%w: decode working snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
		}
		planConfig, canonicalPlan, planEdit, provenance, err := resolveBoundTeamRunPlanTx(ctx, tx, ownerID, workspaceID, source, request)
		if err != nil {
			return err
		}
		updatedEnvelope, err := buildTeamRunSnapshotWithPlan(envelope, planConfig, canonicalPlan, provenance)
		if err != nil {
			return err
		}
		updatedSnapshot, err := json.Marshal(updatedEnvelope)
		if err != nil {
			return fmt.Errorf("encode updated Team Run snapshot: %w", err)
		}
		if len(updatedSnapshot) > maxTeamRunSnapshotBytes {
			return fmt.Errorf("%w: Run snapshot exceeds %d bytes", ErrTeamResourceInvalid, maxTeamRunSnapshotBytes)
		}
		revision := current.PlanEditRevision + 1
		now := time.Now().UTC()
		edit := TeamRunPlanEdit{
			ID:                 "tpe_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
			RunID:              runID,
			Revision:           revision,
			Source:             source,
			PlanID:             planEdit.PlanID,
			PlanRevision:       planEdit.Revision,
			PlanContentHash:    planEdit.ContentHash,
			PlanConfig:         canonicalPlan,
			ContentHash:        planEdit.ContentHash,
			IdempotencyKeyHash: keyHash,
			RequestDigest:      requestDigest,
			CreatedBy:          firstNonEmptyString(strings.TrimSpace(request.CreatedBy), ownerID),
			CreatedAt:          now,
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO team_run_plan_edits (
				id, run_id, revision, source, plan_id, plan_revision, plan_content_hash,
				plan_config_json, content_hash, idempotency_key_hash, request_digest,
				created_by, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, edit.ID, edit.RunID, edit.Revision, edit.Source, edit.PlanID, edit.PlanRevision,
			edit.PlanContentHash, string(edit.PlanConfig), edit.ContentHash, edit.IdempotencyKeyHash,
			edit.RequestDigest, edit.CreatedBy, formatTime(edit.CreatedAt)); err != nil {
			return fmt.Errorf("insert Team Run plan edit: %w", err)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE team_runs
			SET config_snapshot_json = ?, snapshot_checksum = ?, plan_edit_revision = ?,
				version = version + 1
			WHERE owner_id = ? AND workspace_id = ? AND id = ? AND version = ?
		`, string(updatedSnapshot), digestTeamResource(updatedSnapshot), revision,
			ownerID, workspaceID, runID, request.ExpectedVersion)
		if err != nil {
			return fmt.Errorf("update Team Run Plan: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected != 1 {
			return ErrTeamRunVersionConflict
		}
		state, err = loadTeamRunPlanStateTx(ctx, tx, ownerID, workspaceID, runID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return state, nil
}

func (s *SQLiteStore) UpdateTeamRunPlan(ctx context.Context, request TeamRunPlanUpdateRequest) (*TeamRunPlanState, error) {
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
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}

	var state *TeamRunPlanState
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		current, err := loadTeamRunTx(ctx, tx, ownerID, runID)
		if err != nil {
			return err
		}
		if current == nil || current.WorkspaceID != workspaceID {
			return ErrTeamRunNotFound
		}
		if current.Status != TeamRunStatusDraft || current.Phase != TeamRunPhaseDraft || strings.TrimSpace(current.LegacyTeamID) != "" {
			return ErrTeamRunNotEditable
		}
		if current.Version != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamRunVersionConflict, request.ExpectedVersion, current.Version)
		}

		var envelope teamRunSnapshotEnvelope
		if err := json.Unmarshal(current.Snapshot, &envelope); err != nil {
			return fmt.Errorf("%w: decode working snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
		}
		updatedEnvelope, err := buildTeamRunSnapshotWithPlan(envelope, planConfig, canonicalPlan, teamRunPlanProvenance{
			Source:      TeamRunPlanEditSourceManual,
			PlanID:      envelope.PlanID,
			Revision:    envelope.PlanRevision,
			RevisionID:  envelope.PlanRevisionID,
			ContentHash: envelope.PlanContentHash,
		})
		if err != nil {
			return err
		}
		updatedSnapshot, err := json.Marshal(updatedEnvelope)
		if err != nil {
			return fmt.Errorf("encode updated Team Run snapshot: %w", err)
		}
		if len(updatedSnapshot) > maxTeamRunSnapshotBytes {
			return fmt.Errorf("%w: Run snapshot exceeds %d bytes", ErrTeamResourceInvalid, maxTeamRunSnapshotBytes)
		}
		revision := current.PlanEditRevision + 1
		now := time.Now().UTC()
		edit := TeamRunPlanEdit{
			ID:              "tpe_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
			RunID:           runID,
			Revision:        revision,
			Source:          TeamRunPlanEditSourceManual,
			PlanID:          envelope.PlanID,
			PlanRevision:    envelope.PlanRevision,
			PlanContentHash: envelope.PlanContentHash,
			PlanConfig:      canonicalPlan,
			ContentHash:     digestTeamResource(canonicalPlan),
			CreatedBy:       firstNonEmptyString(strings.TrimSpace(request.CreatedBy), ownerID),
			CreatedAt:       now,
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO team_run_plan_edits (
				id, run_id, revision, source, plan_id, plan_revision, plan_content_hash,
				plan_config_json, content_hash, idempotency_key_hash, request_digest,
				created_by, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, '', ?, ?)
		`, edit.ID, edit.RunID, edit.Revision, edit.Source, edit.PlanID, edit.PlanRevision,
			edit.PlanContentHash, string(edit.PlanConfig), edit.ContentHash,
			edit.CreatedBy, formatTime(edit.CreatedAt)); err != nil {
			return fmt.Errorf("insert Team Run plan edit: %w", err)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE team_runs
			SET config_snapshot_json = ?, snapshot_checksum = ?, plan_edit_revision = ?,
				version = version + 1
			WHERE owner_id = ? AND workspace_id = ? AND id = ? AND version = ?
		`, string(updatedSnapshot), digestTeamResource(updatedSnapshot), revision,
			ownerID, workspaceID, runID, request.ExpectedVersion)
		if err != nil {
			return fmt.Errorf("update Team Run Plan: %w", err)
		}
		affected, _ := result.RowsAffected()
		if affected != 1 {
			return ErrTeamRunVersionConflict
		}
		state, err = loadTeamRunPlanStateTx(ctx, tx, ownerID, workspaceID, runID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return state, nil
}

func (s *SQLiteStore) GetTeamRunExecutionSnapshot(ctx context.Context, ownerID, workspaceID, runID string) (*TeamRunExecutionSnapshot, error) {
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
	if strings.TrimSpace(run.ExecutionSnapshotID) == "" {
		return nil, ErrTeamRunExecutionSnapshotNotFound
	}
	return loadTeamRunExecutionSnapshot(ctx, db, run.ID)
}

func resolveBoundTeamRunPlanTx(
	ctx context.Context,
	tx *sql.Tx,
	ownerID, workspaceID, source string,
	request TeamRunPlanBindRequest,
) (TeamPlanConfig, json.RawMessage, teamRunPlanProvenance, teamRunPlanProvenance, error) {
	_ = workspaceID
	switch source {
	case TeamRunPlanEditSourceBoundRevision:
		revision, err := loadTeamPlanRevisionTx(ctx, tx, ownerID, workspaceID, strings.TrimSpace(request.PlanID), request.PlanRevision)
		if err != nil {
			return TeamPlanConfig{}, nil, teamRunPlanProvenance{}, teamRunPlanProvenance{}, err
		}
		if revision == nil {
			return TeamPlanConfig{}, nil, teamRunPlanProvenance{}, teamRunPlanProvenance{}, ErrTeamPlanRevisionNotFound
		}
		canonical, planConfig, err := validateTeamPlanRevisionForRun(revision)
		if err != nil {
			return TeamPlanConfig{}, nil, teamRunPlanProvenance{}, teamRunPlanProvenance{}, err
		}
		provenance := teamRunPlanProvenance{
			Source:               source,
			PlanID:               revision.PlanID,
			Revision:             revision.Revision,
			RevisionID:           revision.ID,
			ContentHash:          revision.ContentHash,
			BlueprintID:          revision.BlueprintDefinitionID,
			BlueprintVersion:     revision.BlueprintVersion,
			BlueprintRevisionID:  revision.BlueprintRevisionID,
			BlueprintContentHash: revision.BlueprintContentHash,
			ResolvedProfiles:     cloneTeamBlueprintResolvedProfiles(revision.ResolvedProfiles),
			ResolvedWorkflow:     cloneTeamWorkflowResolvedReference(revision.ResolvedWorkflow),
		}
		return planConfig, canonical, provenance, provenance, nil
	case TeamRunPlanEditSourceCompiled:
		blueprintRevision, err := loadTeamDefinitionVersionTx(ctx, tx, ownerID, workspaceID, strings.TrimSpace(request.BlueprintID), request.BlueprintVersion)
		if err != nil {
			return TeamPlanConfig{}, nil, teamRunPlanProvenance{}, teamRunPlanProvenance{}, err
		}
		if blueprintRevision == nil {
			return TeamPlanConfig{}, nil, teamRunPlanProvenance{}, teamRunPlanProvenance{}, ErrTeamPlanBlueprintNotFound
		}
		goal := strings.TrimSpace(request.Goal)
		if goal == "" {
			return TeamPlanConfig{}, nil, teamRunPlanProvenance{}, teamRunPlanProvenance{}, fmt.Errorf("%w: goal is required for Blueprint plan compilation", ErrTeamRunPlanInvalid)
		}
		compilation, err := CompileTeamPlanFromBlueprint(blueprintRevision, goal)
		if err != nil {
			return TeamPlanConfig{}, nil, teamRunPlanProvenance{}, teamRunPlanProvenance{}, err
		}
		provenance := teamRunPlanProvenance{
			Source:               source,
			ContentHash:          compilation.ContentHash,
			BlueprintID:          compilation.BlueprintDefinitionID,
			BlueprintVersion:     compilation.BlueprintVersion,
			BlueprintRevisionID:  compilation.BlueprintRevisionID,
			BlueprintContentHash: compilation.BlueprintContentHash,
			ResolvedProfiles:     cloneTeamBlueprintResolvedProfiles(compilation.ResolvedProfiles),
			ResolvedWorkflow:     cloneTeamWorkflowResolvedReference(compilation.ResolvedWorkflow),
		}
		canonical, planConfig, findings := ValidateTeamPlanJSON(mustMarshalTeamPlan(compilation.Config))
		if len(findings) > 0 {
			return TeamPlanConfig{}, nil, teamRunPlanProvenance{}, teamRunPlanProvenance{}, &TeamPlanValidationError{Findings: findings}
		}
		return planConfig, canonical, provenance, provenance, nil
	default:
		return TeamPlanConfig{}, nil, teamRunPlanProvenance{}, teamRunPlanProvenance{}, ErrTeamRunPlanInvalid
	}
}

type teamRunPlanProvenance struct {
	Source               string
	PlanID               string
	Revision             int64
	RevisionID           string
	ContentHash          string
	BlueprintID          string
	BlueprintVersion     int64
	BlueprintRevisionID  string
	BlueprintContentHash string
	ResolvedProfiles     []TeamBlueprintResolvedProfileReference
	ResolvedWorkflow     *TeamWorkflowResolvedReference
}

func buildTeamRunSnapshotWithPlan(
	envelope teamRunSnapshotEnvelope,
	planConfig TeamPlanConfig,
	canonicalPlan json.RawMessage,
	provenance teamRunPlanProvenance,
) (teamRunSnapshotEnvelope, error) {
	runtimeConfig, err := teamRunRuntimeConfigWithoutPlanFields(envelope.Config)
	if err != nil {
		return teamRunSnapshotEnvelope{}, err
	}
	if err := validateTeamRunPlanAgainstRuntimeConfig(planConfig, runtimeConfig); err != nil {
		return teamRunSnapshotEnvelope{}, err
	}
	executionConfig, err := teamPlanConfigToRunConfig(planConfig, runtimeConfig)
	if err != nil {
		return teamRunSnapshotEnvelope{}, err
	}

	blueprint, blueprintConfig, err := TeamBlueprintFromConfig(envelope.BlueprintConfig)
	if err != nil && len(bytes.TrimSpace(envelope.BlueprintConfig)) > 0 {
		return teamRunSnapshotEnvelope{}, err
	}
	effectiveSettings, err := BuildTeamRunEffectiveSettings(TeamRunEffectiveSettingsInput{
		Blueprint:        blueprint,
		Config:           executionConfig,
		ResolvedProfiles: provenance.ResolvedProfiles,
	})
	if err != nil {
		return teamRunSnapshotEnvelope{}, err
	}
	envelope.PlanSource = provenance.Source
	if provenance.Source == TeamRunPlanEditSourceManual {
		// A manual edit is a Run-scoped plan override, not a new registry
		// revision. Clear the registry binding from the authoritative snapshot;
		// the plan edit row retains the original source metadata for audit.
		envelope.PlanID = ""
		envelope.PlanRevision = 0
		envelope.PlanRevisionID = ""
		envelope.PlanContentHash = ""
	} else {
		envelope.PlanID = provenance.PlanID
		envelope.PlanRevision = provenance.Revision
		envelope.PlanRevisionID = provenance.RevisionID
		envelope.PlanContentHash = provenance.ContentHash
		envelope.BlueprintDefinitionID = provenance.BlueprintID
		envelope.BlueprintVersion = provenance.BlueprintVersion
		envelope.BlueprintRevisionID = provenance.BlueprintRevisionID
		envelope.BlueprintContentHash = provenance.BlueprintContentHash
	}
	if len(provenance.ResolvedProfiles) > 0 {
		envelope.ResolvedProfiles = cloneTeamBlueprintResolvedProfiles(provenance.ResolvedProfiles)
	}
	if provenance.ResolvedWorkflow != nil {
		envelope.ResolvedWorkflow = cloneTeamWorkflowResolvedReference(provenance.ResolvedWorkflow)
	}
	if len(bytes.TrimSpace(blueprintConfig)) > 0 {
		envelope.BlueprintConfig = append(json.RawMessage(nil), blueprintConfig...)
	}
	envelope.PlanConfig = append(json.RawMessage(nil), canonicalPlan...)
	envelope.Config = append(json.RawMessage(nil), executionConfig...)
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
		"plan_id", "plan_revision",
	} {
		delete(object, field)
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("%w: encode runtime config: %v", ErrTeamRunPlanInvalid, err)
	}
	return encoded, nil
}

func validateTeamRunPlanAgainstRuntimeConfig(planConfig TeamPlanConfig, runtimeConfig json.RawMessage) error {
	var config teamRunStartConfig
	if err := json.Unmarshal(runtimeConfig, &config); err != nil {
		return &TeamRunPlanValidationError{Findings: []TeamPlanFinding{
			teamPlanFinding("config", "runtime_config_invalid", err.Error()),
		}}
	}
	members := make(map[string]struct{}, len(config.Members)+len(config.Teammates))
	for index, member := range append(append([]teamRunMemberSpec(nil), config.Members...), config.Teammates...) {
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

func loadTeamRunPlanStateTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, runID string) (*TeamRunPlanState, error) {
	run, err := loadTeamRunTx(ctx, tx, ownerID, runID)
	if err != nil {
		return nil, err
	}
	if run == nil || run.WorkspaceID != workspaceID {
		return nil, ErrTeamRunNotFound
	}
	state := &TeamRunPlanState{Run: run}
	edit, err := loadLatestTeamRunPlanEditTx(ctx, tx, runID)
	if err != nil {
		return nil, err
	}
	state.PlanEdit = edit
	if strings.TrimSpace(run.ExecutionSnapshotID) != "" {
		snapshot, err := loadTeamRunExecutionSnapshotTx(ctx, tx, runID)
		if err != nil {
			return nil, err
		}
		state.ExecutionSnapshot = snapshot
	}
	return state, nil
}

func loadLatestTeamRunPlanEdit(ctx context.Context, db *sql.DB, runID string) (*TeamRunPlanEdit, error) {
	return scanTeamRunPlanEdit(db.QueryRowContext(ctx, `
		SELECT id, run_id, revision, source, plan_id, plan_revision, plan_content_hash,
			plan_config_json, content_hash, COALESCE(idempotency_key_hash, ''),
			request_digest, created_by, created_at
		FROM team_run_plan_edits WHERE run_id = ? ORDER BY revision DESC LIMIT 1
	`, runID))
}

func loadLatestTeamRunPlanEditTx(ctx context.Context, tx *sql.Tx, runID string) (*TeamRunPlanEdit, error) {
	return scanTeamRunPlanEdit(tx.QueryRowContext(ctx, `
		SELECT id, run_id, revision, source, plan_id, plan_revision, plan_content_hash,
			plan_config_json, content_hash, COALESCE(idempotency_key_hash, ''),
			request_digest, created_by, created_at
		FROM team_run_plan_edits WHERE run_id = ? ORDER BY revision DESC LIMIT 1
	`, runID))
}

func loadTeamRunPlanEditByIdempotencyTx(ctx context.Context, tx *sql.Tx, runID, keyHash string) (*TeamRunPlanEdit, error) {
	return scanTeamRunPlanEdit(tx.QueryRowContext(ctx, `
		SELECT id, run_id, revision, source, plan_id, plan_revision, plan_content_hash,
			plan_config_json, content_hash, COALESCE(idempotency_key_hash, ''),
			request_digest, created_by, created_at
		FROM team_run_plan_edits
		WHERE run_id = ? AND idempotency_key_hash = ?
		LIMIT 1
	`, runID, keyHash))
}

type teamRunPlanEditScanner interface {
	Scan(dest ...interface{}) error
}

func scanTeamRunPlanEdit(row teamRunPlanEditScanner) (*TeamRunPlanEdit, error) {
	var (
		edit      TeamRunPlanEdit
		configRaw string
		createdAt string
	)
	if err := row.Scan(
		&edit.ID, &edit.RunID, &edit.Revision, &edit.Source,
		&edit.PlanID, &edit.PlanRevision, &edit.PlanContentHash,
		&configRaw, &edit.ContentHash, &edit.IdempotencyKeyHash,
		&edit.RequestDigest, &edit.CreatedBy, &createdAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("scan Team Run plan edit: %w", err)
	}
	edit.PlanConfig = json.RawMessage(configRaw)
	edit.CreatedAt = parseTime(createdAt)
	return &edit, nil
}

func loadTeamRunExecutionSnapshot(ctx context.Context, db *sql.DB, runID string) (*TeamRunExecutionSnapshot, error) {
	return scanTeamRunExecutionSnapshot(db.QueryRowContext(ctx, `
		SELECT run_id, snapshot_id, schema_version, snapshot_json, checksum, frozen_by, frozen_at
		FROM team_run_execution_snapshots WHERE run_id = ?
	`, runID))
}

func loadTeamRunExecutionSnapshotTx(ctx context.Context, tx *sql.Tx, runID string) (*TeamRunExecutionSnapshot, error) {
	return scanTeamRunExecutionSnapshot(tx.QueryRowContext(ctx, `
		SELECT run_id, snapshot_id, schema_version, snapshot_json, checksum, frozen_by, frozen_at
		FROM team_run_execution_snapshots WHERE run_id = ?
	`, runID))
}

type teamRunExecutionSnapshotScanner interface {
	Scan(dest ...interface{}) error
}

func scanTeamRunExecutionSnapshot(row teamRunExecutionSnapshotScanner) (*TeamRunExecutionSnapshot, error) {
	var (
		snapshot TeamRunExecutionSnapshot
		raw      string
		frozenAt string
	)
	if err := row.Scan(
		&snapshot.RunID, &snapshot.SnapshotID, &snapshot.SchemaVersion,
		&raw, &snapshot.Checksum, &snapshot.FrozenBy, &frozenAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("scan Team Run execution snapshot: %w", err)
	}
	snapshot.Snapshot = json.RawMessage(raw)
	snapshot.FrozenAt = parseTime(frozenAt)
	return &snapshot, nil
}

func freezeTeamRunExecutionSnapshotTx(ctx context.Context, tx *sql.Tx, run *TeamRun, frozenBy, requestID string) (*TeamRunExecutionSnapshot, error) {
	if run == nil {
		return nil, ErrTeamRunNotFound
	}
	existing, err := loadTeamRunExecutionSnapshotTx(ctx, tx, run.ID)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		if existing.Checksum != run.SnapshotChecksum || len(existing.Snapshot) == 0 {
			return nil, fmt.Errorf("%w: execution snapshot does not match the working snapshot", ErrTeamRunSnapshotCorrupt)
		}
		return existing, nil
	}
	checksum := digestTeamResource(run.Snapshot)
	if checksum != run.SnapshotChecksum {
		return nil, ErrTeamRunSnapshotCorrupt
	}
	snapshotID := "tsnap_" + digestTeamResource([]byte("team-run-execution\x00" + run.ID + "\x00" + checksum))[:32]
	now := time.Now().UTC()
	snapshot := &TeamRunExecutionSnapshot{
		RunID:         run.ID,
		SnapshotID:    snapshotID,
		SchemaVersion: run.SnapshotSchema,
		Snapshot:      append(json.RawMessage(nil), run.Snapshot...),
		Checksum:      checksum,
		FrozenBy:      firstNonEmptyString(strings.TrimSpace(frozenBy), requestID, run.OwnerID),
		FrozenAt:      now,
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO team_run_execution_snapshots (
			run_id, snapshot_id, schema_version, snapshot_json, checksum, frozen_by, frozen_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)
	`, snapshot.RunID, snapshot.SnapshotID, snapshot.SchemaVersion, string(snapshot.Snapshot),
		snapshot.Checksum, snapshot.FrozenBy, formatTime(snapshot.FrozenAt)); err != nil {
		return nil, fmt.Errorf("insert Team Run execution snapshot: %w", err)
	}
	return snapshot, nil
}

var _ TeamRunPlanEditor = (*SQLiteStore)(nil)
