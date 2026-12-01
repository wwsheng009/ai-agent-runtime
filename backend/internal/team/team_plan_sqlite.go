package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// CompileTeamPlan persists the result of a pure Blueprint/Workflow
// compilation. The immutable revision is written together with the mutable
// Plan projection and its idempotency fence, so a retry cannot create a
// second revision for the same request.
func (s *SQLiteStore) CompileTeamPlan(ctx context.Context, request TeamPlanCompileRequest) (*TeamPlan, *TeamPlanRevision, error) {
	request, err := normalizeTeamPlanCompileRequest(request)
	if err != nil {
		return nil, nil, err
	}
	if s == nil {
		return nil, nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, nil, err
	}

	db, err := s.dbHandle()
	if err != nil {
		return nil, nil, err
	}
	blueprintRevision, err := loadTeamDefinitionVersion(ctx, db, request.OwnerID, request.WorkspaceID, request.BlueprintID, request.BlueprintVersion)
	if err != nil {
		if errors.Is(err, ErrTeamDefinitionVersionNotFound) {
			return nil, nil, ErrTeamPlanBlueprintNotFound
		}
		return nil, nil, err
	}
	if blueprintRevision == nil {
		return nil, nil, ErrTeamPlanBlueprintNotFound
	}
	compilation, err := CompileTeamPlanFromBlueprint(blueprintRevision, request.Goal)
	if err != nil {
		return nil, nil, err
	}
	requestHash := teamPlanCompileRequestHash(request, compilation.ContentHash)

	var (
		planRevision *TeamPlanRevision
		plan         *TeamPlan
	)
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		existing, err := loadTeamPlanIdempotencyTx(ctx, tx, request.OwnerID, request.WorkspaceID, request.IdempotencyKey)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.RequestHash != requestHash {
				return fmt.Errorf("%w: request key already belongs to another compile request", ErrTeamPlanIdempotencyConflict)
			}
			if request.PlanID != "" && request.PlanID != existing.PlanID {
				return fmt.Errorf("%w: request key belongs to another Plan", ErrTeamPlanIdempotencyConflict)
			}
			plan, err = loadTeamPlanTx(ctx, tx, request.OwnerID, request.WorkspaceID, existing.PlanID)
			if err != nil {
				return err
			}
			if plan == nil {
				return ErrTeamPlanNotFound
			}
			planRevision, err = loadTeamPlanRevisionTx(ctx, tx, request.OwnerID, request.WorkspaceID, existing.PlanID, existing.Revision)
			if err != nil {
				return err
			}
			if planRevision == nil {
				return ErrTeamPlanRevisionNotFound
			}
			return nil
		}

		var (
			blueprintStatus string
			archivedAt      sql.NullString
		)
		err = tx.QueryRowContext(ctx, `
			SELECT status, archived_at
			FROM team_definitions
			WHERE id = ? AND owner_id = ? AND workspace_id = ?
		`, request.BlueprintID, request.OwnerID, request.WorkspaceID).Scan(&blueprintStatus, &archivedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTeamPlanBlueprintNotFound
		}
		if err != nil {
			return fmt.Errorf("check Team Blueprint compile eligibility: %w", err)
		}
		if archivedAt.Valid || blueprintStatus == TeamDefinitionStatusArchived {
			return ErrTeamPlanBlueprintArchived
		}
		currentBlueprintRevision, err := loadTeamDefinitionVersionTx(
			ctx, tx, request.OwnerID, request.WorkspaceID, request.BlueprintID, request.BlueprintVersion,
		)
		if err != nil {
			if errors.Is(err, ErrTeamDefinitionVersionNotFound) {
				return ErrTeamPlanBlueprintNotFound
			}
			return err
		}
		if currentBlueprintRevision == nil ||
			currentBlueprintRevision.ID != blueprintRevision.ID ||
			currentBlueprintRevision.ContentHash != blueprintRevision.ContentHash {
			return ErrTeamPlanBlueprintNotFound
		}

		planID := request.PlanID
		creating := planID == ""
		if creating {
			planID = newTeamPlanID()
		} else {
			plan, err = loadTeamPlanTx(ctx, tx, request.OwnerID, request.WorkspaceID, planID)
			if err != nil {
				return err
			}
			if plan == nil {
				return ErrTeamPlanNotFound
			}
			if request.ExpectedRevision <= 0 {
				return fmt.Errorf("%w: expected_revision must be positive when appending to a Plan", ErrTeamPlanInvalid)
			}
			if plan.LatestRevision != request.ExpectedRevision {
				return fmt.Errorf("%w: expected %d, current %d", ErrTeamPlanVersionConflict, request.ExpectedRevision, plan.LatestRevision)
			}
		}

		now := time.Now().UTC()
		revisionNumber := int64(1)
		if !creating {
			revisionNumber = plan.LatestRevision + 1
		}
		compiledGoal := compilation.Config.Goal
		planRevision = newTeamPlanRevision(planID, revisionNumber, request, compilation, now)

		if creating {
			plan = &TeamPlan{
				ID:                    planID,
				OwnerID:               request.OwnerID,
				WorkspaceID:           request.WorkspaceID,
				BlueprintDefinitionID: request.BlueprintID,
				BlueprintVersion:      request.BlueprintVersion,
				Goal:                  compiledGoal,
				Status:                TeamPlanStatusCompiled,
				LatestRevision:        revisionNumber,
				CreatedAt:             now,
				UpdatedAt:             now,
			}
			if err := insertTeamPlanTx(ctx, tx, plan); err != nil {
				return err
			}
		} else {
			result, err := tx.ExecContext(ctx, `
				UPDATE team_plans
				SET blueprint_definition_id = ?, blueprint_version = ?, goal = ?,
					status = ?, latest_revision = ?, updated_at = ?
				WHERE id = ? AND owner_id = ? AND workspace_id = ?
					AND latest_revision = ?
			`, request.BlueprintID, request.BlueprintVersion, compiledGoal,
				TeamPlanStatusCompiled, revisionNumber, formatTime(now),
				plan.ID, request.OwnerID, request.WorkspaceID, request.ExpectedRevision)
			if err != nil {
				return fmt.Errorf("update Team Plan projection: %w", err)
			}
			if affected, err := result.RowsAffected(); err != nil {
				return fmt.Errorf("count Team Plan projection rows: %w", err)
			} else if affected != 1 {
				return fmt.Errorf("%w: expected %d, current revision changed", ErrTeamPlanVersionConflict, request.ExpectedRevision)
			}
			plan.BlueprintDefinitionID = request.BlueprintID
			plan.BlueprintVersion = request.BlueprintVersion
			plan.Goal = compiledGoal
			plan.Status = TeamPlanStatusCompiled
			plan.LatestRevision = revisionNumber
			plan.UpdatedAt = now
		}

		if err := insertTeamPlanRevisionTx(ctx, tx, planRevision); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO team_plan_idempotency (
				owner_id, workspace_id, idempotency_key, request_hash,
				plan_id, revision, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?)
		`, request.OwnerID, request.WorkspaceID, request.IdempotencyKey, requestHash,
			planRevision.PlanID, planRevision.Revision, formatTime(now)); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "team_plan_idempotency") {
				return fmt.Errorf("%w: request key was concurrently claimed", ErrTeamPlanIdempotencyConflict)
			}
			return fmt.Errorf("insert Team Plan idempotency fence: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return cloneTeamPlan(plan), cloneTeamPlanRevision(planRevision), nil
}

func normalizeTeamPlanCompileRequest(request TeamPlanCompileRequest) (TeamPlanCompileRequest, error) {
	var err error
	request.OwnerID, err = validateTeamResourceOwner(request.OwnerID)
	if err != nil {
		return TeamPlanCompileRequest{}, fmt.Errorf("%w: %v", ErrTeamPlanInvalid, err)
	}
	request.WorkspaceID, err = validateTeamResourceWorkspace(request.WorkspaceID)
	if err != nil {
		return TeamPlanCompileRequest{}, fmt.Errorf("%w: %v", ErrTeamPlanInvalid, err)
	}
	request.BlueprintID = strings.TrimSpace(request.BlueprintID)
	if request.BlueprintID == "" || len(request.BlueprintID) > maxTeamResourceKeyLength {
		return TeamPlanCompileRequest{}, fmt.Errorf("%w: blueprint_id is required and must be at most %d bytes", ErrTeamPlanInvalid, maxTeamResourceKeyLength)
	}
	if request.BlueprintVersion <= 0 {
		return TeamPlanCompileRequest{}, fmt.Errorf("%w: blueprint_version must be positive", ErrTeamPlanInvalid)
	}
	request.Goal, err = validateTeamRunGoal(request.Goal)
	if err != nil {
		return TeamPlanCompileRequest{}, fmt.Errorf("%w: %v", ErrTeamPlanInvalid, err)
	}
	request.PlanID = strings.TrimSpace(request.PlanID)
	if request.PlanID != "" && len(request.PlanID) > maxTeamResourceKeyLength {
		return TeamPlanCompileRequest{}, fmt.Errorf("%w: plan_id must be at most %d bytes", ErrTeamPlanInvalid, maxTeamResourceKeyLength)
	}
	if request.ExpectedRevision < 0 {
		return TeamPlanCompileRequest{}, fmt.Errorf("%w: expected_revision cannot be negative", ErrTeamPlanInvalid)
	}
	if request.PlanID == "" && request.ExpectedRevision != 0 {
		return TeamPlanCompileRequest{}, fmt.Errorf("%w: expected_revision requires plan_id", ErrTeamPlanInvalid)
	}
	request.IdempotencyKey = strings.TrimSpace(request.IdempotencyKey)
	if request.IdempotencyKey == "" || len(request.IdempotencyKey) > maxTeamPlanRequestKeyLength {
		return TeamPlanCompileRequest{}, fmt.Errorf("%w: idempotency_key is required and must be at most %d bytes", ErrTeamPlanInvalid, maxTeamPlanRequestKeyLength)
	}
	request.CreatedBy, err = validateTeamProfileCreatedByOrOwner(request.CreatedBy, request.OwnerID)
	if err != nil {
		return TeamPlanCompileRequest{}, fmt.Errorf("%w: %v", ErrTeamPlanInvalid, err)
	}
	return request, nil
}

type teamPlanCompileRequestDigest struct {
	OwnerID          string `json:"owner_id"`
	WorkspaceID      string `json:"workspace_id"`
	BlueprintID      string `json:"blueprint_id"`
	BlueprintVersion int64  `json:"blueprint_version"`
	PlanID           string `json:"plan_id,omitempty"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
	Goal             string `json:"goal"`
	CreatedBy        string `json:"created_by"`
	ContentHash      string `json:"content_hash"`
}

func teamPlanCompileRequestHash(request TeamPlanCompileRequest, contentHash string) string {
	raw, err := json.Marshal(teamPlanCompileRequestDigest{
		OwnerID:          request.OwnerID,
		WorkspaceID:      request.WorkspaceID,
		BlueprintID:      request.BlueprintID,
		BlueprintVersion: request.BlueprintVersion,
		PlanID:           request.PlanID,
		ExpectedRevision: request.ExpectedRevision,
		Goal:             request.Goal,
		CreatedBy:        request.CreatedBy,
		ContentHash:      contentHash,
	})
	if err != nil {
		return ""
	}
	return digestTeamResource(raw)
}

func newTeamPlanID() string {
	return "tplan_" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

func newTeamPlanRevisionID() string {
	return "tplanv_" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

func newTeamPlanRevision(planID string, revision int64, request TeamPlanCompileRequest, compilation *TeamPlanCompilation, createdAt time.Time) *TeamPlanRevision {
	return &TeamPlanRevision{
		ID:                    newTeamPlanRevisionID(),
		PlanID:                planID,
		Revision:              revision,
		SchemaVersion:         TeamPlanSchemaVersion,
		BlueprintDefinitionID: compilation.BlueprintDefinitionID,
		BlueprintVersion:      compilation.BlueprintVersion,
		BlueprintRevisionID:   compilation.BlueprintRevisionID,
		BlueprintContentHash:  compilation.BlueprintContentHash,
		ResolvedProfiles:      cloneTeamBlueprintResolvedProfiles(compilation.ResolvedProfiles),
		ResolvedWorkflow:      cloneTeamWorkflowResolvedReference(compilation.ResolvedWorkflow),
		Config:                append(json.RawMessage(nil), compilation.Canonical...),
		ContentHash:           compilation.ContentHash,
		CreatedBy:             request.CreatedBy,
		CreatedAt:             createdAt,
		Compiled:              true,
	}
}

func insertTeamPlanTx(ctx context.Context, tx *sql.Tx, plan *TeamPlan) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO team_plans (
			id, owner_id, workspace_id, blueprint_definition_id, blueprint_version,
			goal, status, latest_revision, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, plan.ID, plan.OwnerID, plan.WorkspaceID, plan.BlueprintDefinitionID,
		plan.BlueprintVersion, plan.Goal, plan.Status, plan.LatestRevision,
		formatTime(plan.CreatedAt), formatTime(plan.UpdatedAt))
	if err != nil {
		return fmt.Errorf("insert Team Plan: %w", err)
	}
	return nil
}

func insertTeamPlanRevisionTx(ctx context.Context, tx *sql.Tx, revision *TeamPlanRevision) error {
	profiles, err := json.Marshal(revision.ResolvedProfiles)
	if err != nil {
		return fmt.Errorf("encode Team Plan resolved Profiles: %w", err)
	}
	workflow := "null"
	if revision.ResolvedWorkflow != nil {
		raw, err := json.Marshal(revision.ResolvedWorkflow)
		if err != nil {
			return fmt.Errorf("encode Team Plan resolved Workflow: %w", err)
		}
		workflow = string(raw)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO team_plan_revisions (
			id, plan_id, revision, schema_version, blueprint_definition_id,
			blueprint_version, blueprint_revision_id, blueprint_content_hash,
			resolved_profiles_json, resolved_workflow_json, config_json,
			content_hash, created_by, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, revision.ID, revision.PlanID, revision.Revision, revision.SchemaVersion,
		revision.BlueprintDefinitionID, revision.BlueprintVersion,
		revision.BlueprintRevisionID, revision.BlueprintContentHash,
		string(profiles), workflow, string(revision.Config), revision.ContentHash,
		revision.CreatedBy, formatTime(revision.CreatedAt))
	if err != nil {
		return fmt.Errorf("insert Team Plan revision: %w", err)
	}
	return nil
}

func (s *SQLiteStore) GetTeamPlan(ctx context.Context, ownerID, workspaceID, planID string) (*TeamPlan, error) {
	ownerID, workspaceID, planID, err := validateTeamPlanScope(ownerID, workspaceID, planID)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, ErrTeamPlanNotFound
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	plan, err := loadTeamPlan(ctx, db, ownerID, workspaceID, planID)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, ErrTeamPlanNotFound
	}
	return cloneTeamPlan(plan), nil
}

func (s *SQLiteStore) ListTeamPlans(ctx context.Context, ownerID, workspaceID, status string, limit int) ([]TeamPlan, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamPlanInvalid, err)
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamPlanInvalid, err)
	}
	status = strings.TrimSpace(status)
	if status != "" && status != TeamPlanStatusCompiled {
		return nil, fmt.Errorf("%w: invalid status", ErrTeamPlanInvalid)
	}
	if limit < 0 {
		return nil, fmt.Errorf("%w: limit cannot be negative", ErrTeamPlanInvalid)
	}
	if limit > maxTeamPlanRevisionListLimit {
		limit = maxTeamPlanRevisionListLimit
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return []TeamPlan{}, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	query := strings.Builder{}
	query.WriteString(`
		SELECT id, owner_id, workspace_id, blueprint_definition_id, blueprint_version,
			goal, status, latest_revision, created_at, updated_at
		FROM team_plans
		WHERE owner_id = ? AND workspace_id = ?
	`)
	args := []interface{}{ownerID, workspaceID}
	if status != "" {
		query.WriteString(" AND status = ?")
		args = append(args, status)
	}
	query.WriteString(" ORDER BY updated_at DESC, id ASC")
	if limit > 0 {
		query.WriteString(" LIMIT ?")
		args = append(args, limit)
	}
	rows, err := db.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("list Team Plans: %w", err)
	}
	defer rows.Close()
	plans := make([]TeamPlan, 0)
	for rows.Next() {
		plan, err := scanTeamPlan(rows)
		if err != nil {
			return nil, err
		}
		if plan != nil {
			plans = append(plans, *plan)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Team Plans: %w", err)
	}
	return plans, nil
}

func (s *SQLiteStore) GetTeamPlanRevision(ctx context.Context, ownerID, workspaceID, planID string, revision int64) (*TeamPlanRevision, error) {
	ownerID, workspaceID, planID, err := validateTeamPlanScope(ownerID, workspaceID, planID)
	if err != nil {
		return nil, err
	}
	if revision <= 0 {
		return nil, fmt.Errorf("%w: revision must be positive", ErrTeamPlanInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, ErrTeamPlanRevisionNotFound
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	plan, err := loadTeamPlan(ctx, db, ownerID, workspaceID, planID)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, ErrTeamPlanNotFound
	}
	result, err := loadTeamPlanRevision(ctx, db, ownerID, workspaceID, planID, revision)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, ErrTeamPlanRevisionNotFound
	}
	return cloneTeamPlanRevision(result), nil
}

func (s *SQLiteStore) ListTeamPlanRevisions(ctx context.Context, ownerID, workspaceID, planID string) ([]TeamPlanRevision, error) {
	ownerID, workspaceID, planID, err := validateTeamPlanScope(ownerID, workspaceID, planID)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return []TeamPlanRevision{}, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	plan, err := loadTeamPlan(ctx, db, ownerID, workspaceID, planID)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, ErrTeamPlanNotFound
	}
	rows, err := db.QueryContext(ctx, `
		SELECT r.id, r.plan_id, r.revision, r.schema_version,
			r.blueprint_definition_id, r.blueprint_version, r.blueprint_revision_id,
			r.blueprint_content_hash, r.resolved_profiles_json,
			r.resolved_workflow_json, r.config_json, r.content_hash,
			r.created_by, r.created_at
		FROM team_plan_revisions r
		JOIN team_plans p ON p.id = r.plan_id
		WHERE r.plan_id = ? AND p.owner_id = ? AND p.workspace_id = ?
		ORDER BY r.revision DESC
	`, planID, ownerID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list Team Plan revisions: %w", err)
	}
	defer rows.Close()
	revisions := make([]TeamPlanRevision, 0)
	for rows.Next() {
		revision, err := loadTeamPlanRevisionFromRow(rows)
		if err != nil {
			return nil, err
		}
		if revision != nil {
			revisions = append(revisions, *revision)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Team Plan revisions: %w", err)
	}
	return revisions, nil
}

func validateTeamPlanScope(ownerID, workspaceID, planID string) (string, string, string, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrTeamPlanInvalid, err)
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrTeamPlanInvalid, err)
	}
	planID = strings.TrimSpace(planID)
	if planID == "" || len(planID) > maxTeamResourceKeyLength {
		return "", "", "", fmt.Errorf("%w: plan_id is required and must be at most %d bytes", ErrTeamPlanInvalid, maxTeamResourceKeyLength)
	}
	return ownerID, workspaceID, planID, nil
}

type teamPlanIdempotencyRecord struct {
	RequestHash string
	PlanID      string
	Revision    int64
}

func loadTeamPlanIdempotencyTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, key string) (*teamPlanIdempotencyRecord, error) {
	var record teamPlanIdempotencyRecord
	err := tx.QueryRowContext(ctx, `
		SELECT request_hash, plan_id, revision
		FROM team_plan_idempotency
		WHERE owner_id = ? AND workspace_id = ? AND idempotency_key = ?
	`, ownerID, workspaceID, key).Scan(&record.RequestHash, &record.PlanID, &record.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load Team Plan idempotency fence: %w", err)
	}
	return &record, nil
}

func loadTeamPlan(ctx context.Context, db *sql.DB, ownerID, workspaceID, planID string) (*TeamPlan, error) {
	return loadTeamPlanFromRow(db.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, blueprint_definition_id, blueprint_version,
			goal, status, latest_revision, created_at, updated_at
		FROM team_plans
		WHERE id = ? AND owner_id = ? AND workspace_id = ?
	`, planID, ownerID, workspaceID))
}

func loadTeamPlanTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, planID string) (*TeamPlan, error) {
	return loadTeamPlanFromRow(tx.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, blueprint_definition_id, blueprint_version,
			goal, status, latest_revision, created_at, updated_at
		FROM team_plans
		WHERE id = ? AND owner_id = ? AND workspace_id = ?
	`, planID, ownerID, workspaceID))
}

type teamPlanRowScanner interface {
	Scan(dest ...any) error
}

func loadTeamPlanFromRow(row teamPlanRowScanner) (*TeamPlan, error) {
	return scanTeamPlan(row)
}

func scanTeamPlan(row teamPlanRowScanner) (*TeamPlan, error) {
	var (
		plan      TeamPlan
		createdAt string
		updatedAt string
	)
	if err := row.Scan(
		&plan.ID, &plan.OwnerID, &plan.WorkspaceID,
		&plan.BlueprintDefinitionID, &plan.BlueprintVersion,
		&plan.Goal, &plan.Status, &plan.LatestRevision,
		&createdAt, &updatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("scan Team Plan: %w", err)
	}
	plan.CreatedAt = parseTime(createdAt)
	plan.UpdatedAt = parseTime(updatedAt)
	return &plan, nil
}

func loadTeamPlanRevision(ctx context.Context, db *sql.DB, ownerID, workspaceID, planID string, revision int64) (*TeamPlanRevision, error) {
	return loadTeamPlanRevisionFromRow(db.QueryRowContext(ctx, `
		SELECT r.id, r.plan_id, r.revision, r.schema_version,
			r.blueprint_definition_id, r.blueprint_version, r.blueprint_revision_id,
			r.blueprint_content_hash, r.resolved_profiles_json,
			r.resolved_workflow_json, r.config_json, r.content_hash,
			r.created_by, r.created_at
		FROM team_plan_revisions r
		JOIN team_plans p ON p.id = r.plan_id
		WHERE r.plan_id = ? AND r.revision = ?
			AND p.owner_id = ? AND p.workspace_id = ?
	`, planID, revision, ownerID, workspaceID))
}

func loadTeamPlanRevisionTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, planID string, revision int64) (*TeamPlanRevision, error) {
	return loadTeamPlanRevisionFromRow(tx.QueryRowContext(ctx, `
		SELECT r.id, r.plan_id, r.revision, r.schema_version,
			r.blueprint_definition_id, r.blueprint_version, r.blueprint_revision_id,
			r.blueprint_content_hash, r.resolved_profiles_json,
			r.resolved_workflow_json, r.config_json, r.content_hash,
			r.created_by, r.created_at
		FROM team_plan_revisions r
		JOIN team_plans p ON p.id = r.plan_id
		WHERE r.plan_id = ? AND r.revision = ?
			AND p.owner_id = ? AND p.workspace_id = ?
	`, planID, revision, ownerID, workspaceID))
}

func loadTeamPlanRevisionFromRow(row teamPlanRowScanner) (*TeamPlanRevision, error) {
	var (
		revision     TeamPlanRevision
		profilesJSON string
		workflowJSON string
		configJSON   string
		createdAt    string
	)
	if err := row.Scan(
		&revision.ID, &revision.PlanID, &revision.Revision,
		&revision.SchemaVersion, &revision.BlueprintDefinitionID,
		&revision.BlueprintVersion, &revision.BlueprintRevisionID,
		&revision.BlueprintContentHash, &profilesJSON, &workflowJSON,
		&configJSON, &revision.ContentHash, &revision.CreatedBy, &createdAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("scan Team Plan revision: %w", err)
	}
	if err := json.Unmarshal([]byte(profilesJSON), &revision.ResolvedProfiles); err != nil {
		return nil, fmt.Errorf("decode Team Plan resolved Profiles: %w", err)
	}
	if revision.ResolvedProfiles == nil {
		revision.ResolvedProfiles = []TeamBlueprintResolvedProfileReference{}
	}
	if strings.TrimSpace(workflowJSON) != "" && strings.TrimSpace(workflowJSON) != "null" {
		if err := json.Unmarshal([]byte(workflowJSON), &revision.ResolvedWorkflow); err != nil {
			return nil, fmt.Errorf("decode Team Plan resolved Workflow: %w", err)
		}
	}
	revision.Config = append(json.RawMessage(nil), []byte(configJSON)...)
	revision.CreatedAt = parseTime(createdAt)
	revision.Compiled = true
	return &revision, nil
}

func cloneTeamPlan(plan *TeamPlan) *TeamPlan {
	if plan == nil {
		return nil
	}
	cloned := *plan
	return &cloned
}

func cloneTeamPlanRevision(revision *TeamPlanRevision) *TeamPlanRevision {
	if revision == nil {
		return nil
	}
	cloned := *revision
	cloned.ResolvedProfiles = cloneTeamBlueprintResolvedProfiles(revision.ResolvedProfiles)
	cloned.ResolvedWorkflow = cloneTeamWorkflowResolvedReference(revision.ResolvedWorkflow)
	cloned.Config = append(json.RawMessage(nil), revision.Config...)
	return &cloned
}

var _ TeamPlanRegistry = (*SQLiteStore)(nil)
