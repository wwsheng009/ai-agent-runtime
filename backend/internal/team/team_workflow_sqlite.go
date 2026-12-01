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

const maxTeamWorkflowListLimit = 500

func (s *SQLiteStore) CreateTeamWorkflow(ctx context.Context, request TeamWorkflowCreateRequest) (*TeamWorkflow, error) {
	ownerID, workspaceID, createdBy, canonical, config, err := prepareTeamWorkflowWrite(
		request.OwnerID, request.WorkspaceID, request.CreatedBy, request.Config,
	)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	workflow := &TeamWorkflow{
		ID:            newTeamWorkflowID(),
		OwnerID:       ownerID,
		WorkspaceID:   workspaceID,
		WorkflowKey:   config.WorkflowKey,
		Name:          config.Name,
		Description:   config.Description,
		Status:        TeamWorkflowStatusDraft,
		LatestVersion: 1,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	version := newTeamWorkflowVersion(workflow, 1, canonical, createdBy, now)
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		if err := insertTeamWorkflowTx(ctx, tx, workflow); err != nil {
			return err
		}
		return insertTeamWorkflowVersionTx(ctx, tx, version)
	})
	if err != nil {
		return nil, err
	}
	return workflow, nil
}

func (s *SQLiteStore) GetTeamWorkflow(ctx context.Context, ownerID, workspaceID, workflowID string) (*TeamWorkflow, error) {
	ownerID, workspaceID, workflowID, err := validateTeamWorkflowScope(ownerID, workspaceID, workflowID)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	return loadTeamWorkflow(ctx, db, ownerID, workspaceID, workflowID)
}

func (s *SQLiteStore) GetTeamWorkflowByKey(ctx context.Context, ownerID, workspaceID, workflowKey string) (*TeamWorkflow, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamWorkflowInvalid, err)
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamWorkflowInvalid, err)
	}
	workflowKey = strings.TrimSpace(workflowKey)
	if workflowKey == "" || len(workflowKey) > 64 || !teamBlueprintKeyPattern.MatchString(workflowKey) {
		return nil, fmt.Errorf("%w: workflow_key is invalid", ErrTeamWorkflowInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	return loadTeamWorkflowByKey(ctx, db, ownerID, workspaceID, workflowKey)
}

func (s *SQLiteStore) ListTeamWorkflows(ctx context.Context, ownerID, workspaceID, status string, limit int) ([]TeamWorkflow, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamWorkflowInvalid, err)
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamWorkflowInvalid, err)
	}
	status = strings.TrimSpace(status)
	switch status {
	case "", TeamWorkflowStatusDraft, TeamWorkflowStatusPublished, TeamWorkflowStatusArchived:
	default:
		return nil, fmt.Errorf("%w: invalid status", ErrTeamWorkflowInvalid)
	}
	if limit < 0 {
		return nil, fmt.Errorf("%w: limit cannot be negative", ErrTeamWorkflowInvalid)
	}
	if limit > maxTeamWorkflowListLimit {
		limit = maxTeamWorkflowListLimit
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return []TeamWorkflow{}, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	query := strings.Builder{}
	query.WriteString(`
		SELECT id, owner_id, workspace_id, workflow_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		FROM team_workflows
		WHERE owner_id = ? AND workspace_id = ?
	`)
	args := []interface{}{ownerID, workspaceID}
	if status == "" {
		query.WriteString(" AND status <> ?")
		args = append(args, TeamWorkflowStatusArchived)
	} else {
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
		return nil, fmt.Errorf("list Team Workflows: %w", err)
	}
	defer rows.Close()
	workflows := make([]TeamWorkflow, 0)
	for rows.Next() {
		workflow, err := scanTeamWorkflow(rows)
		if err != nil {
			return nil, err
		}
		workflows = append(workflows, workflow)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Team Workflows: %w", err)
	}
	return workflows, nil
}

func (s *SQLiteStore) ListTeamWorkflowVersions(ctx context.Context, ownerID, workspaceID, workflowID string) ([]TeamWorkflowVersion, error) {
	ownerID, workspaceID, workflowID, err := validateTeamWorkflowScope(ownerID, workspaceID, workflowID)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return []TeamWorkflowVersion{}, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	workflow, err := loadTeamWorkflow(ctx, db, ownerID, workspaceID, workflowID)
	if err != nil {
		return nil, err
	}
	if workflow == nil {
		return nil, ErrTeamWorkflowNotFound
	}
	rows, err := db.QueryContext(ctx, `
		SELECT v.id, v.workflow_id, v.version, v.schema_version, v.workflow_json,
			v.content_hash, v.created_by, v.created_at,
			CASE WHEN w.published_version = v.version THEN 1 ELSE 0 END
		FROM team_workflow_versions v
		JOIN team_workflows w ON w.id = v.workflow_id
		WHERE w.id = ? AND w.owner_id = ? AND w.workspace_id = ?
		ORDER BY v.version DESC
	`, workflowID, ownerID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list Team Workflow versions: %w", err)
	}
	defer rows.Close()
	versions := make([]TeamWorkflowVersion, 0)
	for rows.Next() {
		version, err := scanTeamWorkflowVersion(rows)
		if err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Team Workflow versions: %w", err)
	}
	return versions, nil
}

func (s *SQLiteStore) GetTeamWorkflowVersion(ctx context.Context, ownerID, workspaceID, workflowID string, version int64) (*TeamWorkflowVersion, error) {
	ownerID, workspaceID, workflowID, err := validateTeamWorkflowScope(ownerID, workspaceID, workflowID)
	if err != nil {
		return nil, err
	}
	if version <= 0 {
		return nil, fmt.Errorf("%w: version must be positive", ErrTeamWorkflowInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, ErrTeamWorkflowNotFound
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	workflow, err := loadTeamWorkflow(ctx, db, ownerID, workspaceID, workflowID)
	if err != nil {
		return nil, err
	}
	if workflow == nil {
		return nil, ErrTeamWorkflowNotFound
	}
	return loadTeamWorkflowVersion(ctx, db, ownerID, workspaceID, workflowID, version)
}

func (s *SQLiteStore) UpdateTeamWorkflow(ctx context.Context, request TeamWorkflowUpdateRequest) (*TeamWorkflow, error) {
	ownerID, workspaceID, workflowID, err := validateTeamWorkflowScope(request.OwnerID, request.WorkspaceID, request.ID)
	if err != nil {
		return nil, err
	}
	if request.ExpectedVersion <= 0 {
		return nil, fmt.Errorf("%w: expected_version must be positive", ErrTeamWorkflowInvalid)
	}
	ownerID, workspaceID, createdBy, canonical, config, err := prepareTeamWorkflowWrite(
		ownerID, workspaceID, request.CreatedBy, request.Config,
	)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}
	var updated *TeamWorkflow
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		current, err := loadTeamWorkflowTx(ctx, tx, ownerID, workspaceID, workflowID)
		if err != nil {
			return err
		}
		if current == nil {
			return ErrTeamWorkflowNotFound
		}
		if current.ArchivedAt != nil {
			return ErrTeamWorkflowArchived
		}
		if current.LatestVersion != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamWorkflowVersionConflict, request.ExpectedVersion, current.LatestVersion)
		}
		if config.WorkflowKey != current.WorkflowKey {
			return fmt.Errorf("%w: workflow_key is stable and cannot be changed", ErrTeamWorkflowInvalid)
		}
		now := time.Now().UTC()
		nextVersion := current.LatestVersion + 1
		version := newTeamWorkflowVersion(current, nextVersion, canonical, createdBy, now)
		if err := insertTeamWorkflowVersionTx(ctx, tx, version); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE team_workflows
			SET name = ?, description = ?, status = ?, latest_version = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND workspace_id = ? AND latest_version = ? AND archived_at IS NULL
		`, config.Name, config.Description, TeamWorkflowStatusDraft, nextVersion, formatTime(now),
			workflowID, ownerID, workspaceID, request.ExpectedVersion)
		if err != nil {
			return teamWorkflowDBError("update Team Workflow", err)
		}
		if err := requireTeamWorkflowRowUpdated(result, "update Team Workflow"); err != nil {
			return fmt.Errorf("%w: expected %d", ErrTeamWorkflowVersionConflict, request.ExpectedVersion)
		}
		updated, err = loadTeamWorkflowTx(ctx, tx, ownerID, workspaceID, workflowID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (s *SQLiteStore) PublishTeamWorkflow(ctx context.Context, request TeamWorkflowPublishRequest) (*TeamWorkflow, error) {
	ownerID, workspaceID, workflowID, err := validateTeamWorkflowScope(request.OwnerID, request.WorkspaceID, request.ID)
	if err != nil {
		return nil, err
	}
	if request.ExpectedVersion <= 0 || request.Version < 0 {
		return nil, fmt.Errorf("%w: expected_version must be positive and version cannot be negative", ErrTeamWorkflowInvalid)
	}
	targetVersion := request.Version
	if targetVersion == 0 {
		targetVersion = request.ExpectedVersion
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}
	var published *TeamWorkflow
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		current, err := loadTeamWorkflowTx(ctx, tx, ownerID, workspaceID, workflowID)
		if err != nil {
			return err
		}
		if current == nil {
			return ErrTeamWorkflowNotFound
		}
		if current.ArchivedAt != nil {
			return ErrTeamWorkflowArchived
		}
		if current.LatestVersion != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamWorkflowVersionConflict, request.ExpectedVersion, current.LatestVersion)
		}
		if _, err := loadTeamWorkflowVersionTx(ctx, tx, ownerID, workspaceID, workflowID, targetVersion); err != nil {
			return err
		}
		now := time.Now().UTC()
		result, err := tx.ExecContext(ctx, `
			UPDATE team_workflows
			SET status = ?, published_version = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND workspace_id = ? AND latest_version = ? AND archived_at IS NULL
		`, TeamWorkflowStatusPublished, targetVersion, formatTime(now), workflowID,
			ownerID, workspaceID, request.ExpectedVersion)
		if err != nil {
			return fmt.Errorf("publish Team Workflow: %w", err)
		}
		if err := requireTeamWorkflowRowUpdated(result, "publish Team Workflow"); err != nil {
			return fmt.Errorf("%w: expected %d", ErrTeamWorkflowVersionConflict, request.ExpectedVersion)
		}
		published, err = loadTeamWorkflowTx(ctx, tx, ownerID, workspaceID, workflowID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return published, nil
}

func (s *SQLiteStore) ArchiveTeamWorkflow(ctx context.Context, request TeamWorkflowArchiveRequest) error {
	ownerID, workspaceID, workflowID, err := validateTeamWorkflowScope(request.OwnerID, request.WorkspaceID, request.ID)
	if err != nil {
		return err
	}
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	return s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		current, err := loadTeamWorkflowTx(ctx, tx, ownerID, workspaceID, workflowID)
		if err != nil {
			return err
		}
		if current == nil {
			return ErrTeamWorkflowNotFound
		}
		if current.ArchivedAt != nil {
			return nil
		}
		now := time.Now().UTC()
		result, err := tx.ExecContext(ctx, `
			UPDATE team_workflows
			SET status = ?, archived_at = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND workspace_id = ? AND archived_at IS NULL
		`, TeamWorkflowStatusArchived, formatTime(now), formatTime(now), workflowID, ownerID, workspaceID)
		if err != nil {
			return fmt.Errorf("archive Team Workflow: %w", err)
		}
		return requireTeamWorkflowRowUpdated(result, "archive Team Workflow")
	})
}

func (s *SQLiteStore) CloneTeamWorkflow(ctx context.Context, request TeamWorkflowCloneRequest) (*TeamWorkflow, error) {
	ownerID, workspaceID, workflowID, err := validateTeamWorkflowScope(request.OwnerID, request.WorkspaceID, request.ID)
	if err != nil {
		return nil, err
	}
	createdBy, err := validateTeamProfileCreatedByOrOwner(request.CreatedBy, ownerID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamWorkflowInvalid, err)
	}
	if request.SourceVersion < 0 {
		return nil, fmt.Errorf("%w: source_version cannot be negative", ErrTeamWorkflowInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}
	var clone *TeamWorkflow
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		source, err := loadTeamWorkflowTx(ctx, tx, ownerID, workspaceID, workflowID)
		if err != nil {
			return err
		}
		if source == nil {
			return ErrTeamWorkflowNotFound
		}
		sourceVersion := request.SourceVersion
		if sourceVersion == 0 {
			sourceVersion = source.PublishedVersion
			if sourceVersion == 0 {
				sourceVersion = source.LatestVersion
			}
		}
		version, err := loadTeamWorkflowVersionTx(ctx, tx, ownerID, workspaceID, workflowID, sourceVersion)
		if err != nil {
			return err
		}
		var config TeamWorkflowConfig
		if err := json.Unmarshal(version.Config, &config); err != nil {
			return fmt.Errorf("%w: decode source Workflow version: %v", ErrTeamWorkflowInvalid, err)
		}
		if requestedKey := strings.TrimSpace(request.WorkflowKey); requestedKey != "" {
			config.WorkflowKey = requestedKey
		} else {
			config.WorkflowKey += "-copy"
		}
		if name := strings.TrimSpace(request.Name); name != "" {
			config.Name = name
		} else {
			config.Name = defaultTeamProfileCloneName(config.Name)
		}
		if description := strings.TrimSpace(request.Description); description != "" {
			config.Description = description
		}
		raw, err := json.Marshal(config)
		if err != nil {
			return fmt.Errorf("%w: encode cloned Workflow: %v", ErrTeamWorkflowInvalid, err)
		}
		canonical, normalized, findings := ValidateTeamWorkflowJSON(raw)
		if len(findings) > 0 {
			return &TeamWorkflowValidationError{Findings: findings}
		}
		now := time.Now().UTC()
		clone = &TeamWorkflow{
			ID:            newTeamWorkflowID(),
			OwnerID:       ownerID,
			WorkspaceID:   workspaceID,
			WorkflowKey:   normalized.WorkflowKey,
			Name:          normalized.Name,
			Description:   normalized.Description,
			Status:        TeamWorkflowStatusDraft,
			LatestVersion: 1,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		cloneVersion := newTeamWorkflowVersion(clone, 1, canonical, createdBy, now)
		if err := insertTeamWorkflowTx(ctx, tx, clone); err != nil {
			return err
		}
		return insertTeamWorkflowVersionTx(ctx, tx, cloneVersion)
	})
	if err != nil {
		return nil, err
	}
	return clone, nil
}

func prepareTeamWorkflowWrite(ownerID, workspaceID, createdBy string, raw json.RawMessage) (string, string, string, json.RawMessage, TeamWorkflowConfig, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return "", "", "", nil, TeamWorkflowConfig{}, fmt.Errorf("%w: %v", ErrTeamWorkflowInvalid, err)
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return "", "", "", nil, TeamWorkflowConfig{}, fmt.Errorf("%w: %v", ErrTeamWorkflowInvalid, err)
	}
	createdBy, err = validateTeamProfileCreatedByOrOwner(createdBy, ownerID)
	if err != nil {
		return "", "", "", nil, TeamWorkflowConfig{}, fmt.Errorf("%w: %v", ErrTeamWorkflowInvalid, err)
	}
	canonical, config, findings := ValidateTeamWorkflowJSON(raw)
	if len(findings) > 0 {
		return "", "", "", nil, TeamWorkflowConfig{}, &TeamWorkflowValidationError{Findings: findings}
	}
	return ownerID, workspaceID, createdBy, canonical, config, nil
}

func validateTeamWorkflowScope(ownerID, workspaceID, workflowID string) (string, string, string, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrTeamWorkflowInvalid, err)
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrTeamWorkflowInvalid, err)
	}
	workflowID = strings.TrimSpace(workflowID)
	if workflowID == "" || len(workflowID) > maxTeamResourceKeyLength {
		return "", "", "", fmt.Errorf("%w: workflow_id is required and must be at most %d bytes", ErrTeamWorkflowInvalid, maxTeamResourceKeyLength)
	}
	return ownerID, workspaceID, workflowID, nil
}

func newTeamWorkflowID() string {
	return "twf_" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

func newTeamWorkflowVersion(workflow *TeamWorkflow, version int64, config json.RawMessage, createdBy string, createdAt time.Time) TeamWorkflowVersion {
	return TeamWorkflowVersion{
		ID:            "twfv_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		WorkflowID:    workflow.ID,
		Version:       version,
		SchemaVersion: TeamWorkflowSchemaVersion,
		Config:        append(json.RawMessage(nil), config...),
		ContentHash:   digestTeamResource(config),
		CreatedBy:     createdBy,
		CreatedAt:     createdAt,
		Published:     workflow.PublishedVersion == version,
	}
}

func insertTeamWorkflowTx(ctx context.Context, tx *sql.Tx, workflow *TeamWorkflow) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO team_workflows (
			id, owner_id, workspace_id, workflow_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?)
	`, workflow.ID, workflow.OwnerID, workflow.WorkspaceID, workflow.WorkflowKey,
		workflow.Name, workflow.Description, workflow.Status, workflow.LatestVersion,
		formatTime(workflow.CreatedAt), formatTime(workflow.UpdatedAt))
	if err != nil {
		return teamWorkflowDBError("insert Team Workflow", err)
	}
	return nil
}

func insertTeamWorkflowVersionTx(ctx context.Context, tx *sql.Tx, version TeamWorkflowVersion) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO team_workflow_versions (
			id, workflow_id, version, schema_version, workflow_json, content_hash, created_by, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, version.ID, version.WorkflowID, version.Version, version.SchemaVersion,
		string(version.Config), version.ContentHash, version.CreatedBy, formatTime(version.CreatedAt))
	if err != nil {
		return teamWorkflowDBError("insert Team Workflow version", err)
	}
	return nil
}

func teamWorkflowDBError(operation string, err error) error {
	if err == nil {
		return nil
	}
	if strings.Contains(strings.ToLower(err.Error()), "unique constraint failed: team_workflows.owner_id, team_workflows.workspace_id, team_workflows.workflow_key") {
		return fmt.Errorf("%w: %v", ErrTeamWorkflowKeyConflict, err)
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func requireTeamWorkflowRowUpdated(result sql.Result, operation string) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count %s rows: %w", operation, err)
	}
	if affected != 1 {
		return fmt.Errorf("%s affected %d rows, expected one", operation, affected)
	}
	return nil
}

func loadTeamWorkflow(ctx context.Context, db *sql.DB, ownerID, workspaceID, workflowID string) (*TeamWorkflow, error) {
	return loadTeamWorkflowFromRow(db.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, workflow_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		FROM team_workflows WHERE id = ? AND owner_id = ? AND workspace_id = ?
	`, workflowID, ownerID, workspaceID))
}

func loadTeamWorkflowByKey(ctx context.Context, db *sql.DB, ownerID, workspaceID, workflowKey string) (*TeamWorkflow, error) {
	return loadTeamWorkflowFromRow(db.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, workflow_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		FROM team_workflows WHERE workflow_key = ? AND owner_id = ? AND workspace_id = ?
	`, workflowKey, ownerID, workspaceID))
}

func loadTeamWorkflowByKeyTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, workflowKey string) (*TeamWorkflow, error) {
	return loadTeamWorkflowFromRow(tx.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, workflow_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		FROM team_workflows WHERE workflow_key = ? AND owner_id = ? AND workspace_id = ?
	`, workflowKey, ownerID, workspaceID))
}

func loadTeamWorkflowTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, workflowID string) (*TeamWorkflow, error) {
	return loadTeamWorkflowFromRow(tx.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, workflow_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		FROM team_workflows WHERE id = ? AND owner_id = ? AND workspace_id = ?
	`, workflowID, ownerID, workspaceID))
}

func loadTeamWorkflowFromRow(row teamProfileRowScanner) (*TeamWorkflow, error) {
	workflow, err := scanTeamWorkflow(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &workflow, nil
}

func scanTeamWorkflow(row teamProfileRowScanner) (TeamWorkflow, error) {
	var (
		workflow         TeamWorkflow
		publishedVersion sql.NullInt64
		archivedAtRaw    sql.NullString
		createdAtRaw     string
		updatedAtRaw     string
	)
	if err := row.Scan(
		&workflow.ID, &workflow.OwnerID, &workflow.WorkspaceID, &workflow.WorkflowKey,
		&workflow.Name, &workflow.Description, &workflow.Status, &workflow.LatestVersion,
		&publishedVersion, &archivedAtRaw, &createdAtRaw, &updatedAtRaw,
	); err != nil {
		return TeamWorkflow{}, fmt.Errorf("scan Team Workflow: %w", err)
	}
	if publishedVersion.Valid {
		workflow.PublishedVersion = publishedVersion.Int64
	}
	if archivedAtRaw.Valid && strings.TrimSpace(archivedAtRaw.String) != "" {
		archivedAt := parseTime(archivedAtRaw.String)
		workflow.ArchivedAt = &archivedAt
	}
	workflow.CreatedAt = parseTime(createdAtRaw)
	workflow.UpdatedAt = parseTime(updatedAtRaw)
	return workflow, nil
}

func loadTeamWorkflowVersion(ctx context.Context, db *sql.DB, ownerID, workspaceID, workflowID string, version int64) (*TeamWorkflowVersion, error) {
	return loadTeamWorkflowVersionFromRow(db.QueryRowContext(ctx, `
		SELECT v.id, v.workflow_id, v.version, v.schema_version, v.workflow_json,
			v.content_hash, v.created_by, v.created_at,
			CASE WHEN w.published_version = v.version THEN 1 ELSE 0 END
		FROM team_workflow_versions v
		JOIN team_workflows w ON w.id = v.workflow_id
		WHERE w.id = ? AND w.owner_id = ? AND w.workspace_id = ? AND v.version = ?
	`, workflowID, ownerID, workspaceID, version))
}

func loadTeamWorkflowVersionTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, workflowID string, version int64) (*TeamWorkflowVersion, error) {
	return loadTeamWorkflowVersionFromRow(tx.QueryRowContext(ctx, `
		SELECT v.id, v.workflow_id, v.version, v.schema_version, v.workflow_json,
			v.content_hash, v.created_by, v.created_at,
			CASE WHEN w.published_version = v.version THEN 1 ELSE 0 END
		FROM team_workflow_versions v
		JOIN team_workflows w ON w.id = v.workflow_id
		WHERE w.id = ? AND w.owner_id = ? AND w.workspace_id = ? AND v.version = ?
	`, workflowID, ownerID, workspaceID, version))
}

func loadTeamWorkflowVersionFromRow(row teamProfileRowScanner) (*TeamWorkflowVersion, error) {
	version, err := scanTeamWorkflowVersion(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTeamWorkflowVersionNotFound
		}
		return nil, err
	}
	return &version, nil
}

func scanTeamWorkflowVersion(row teamProfileRowScanner) (TeamWorkflowVersion, error) {
	var (
		version   TeamWorkflowVersion
		config    string
		createdAt string
		published int
	)
	if err := row.Scan(
		&version.ID, &version.WorkflowID, &version.Version, &version.SchemaVersion,
		&config, &version.ContentHash, &version.CreatedBy, &createdAt, &published,
	); err != nil {
		return TeamWorkflowVersion{}, fmt.Errorf("scan Team Workflow version: %w", err)
	}
	version.Config = json.RawMessage(config)
	version.CreatedAt = parseTime(createdAt)
	version.Published = published != 0
	return version, nil
}

var _ TeamWorkflowRegistry = (*SQLiteStore)(nil)
