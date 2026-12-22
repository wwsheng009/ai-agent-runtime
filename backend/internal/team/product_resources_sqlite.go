package team

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (s *SQLiteStore) CreateTeamTemplate(ctx context.Context, request TeamTemplateCreateRequest) (*TeamTemplate, error) {
	ownerID, err := validateTeamResourceOwner(request.OwnerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err := validateTeamResourceWorkspace(request.WorkspaceID)
	if err != nil {
		return nil, err
	}
	name, err := validateTeamTemplateName(request.Name)
	if err != nil {
		return nil, err
	}
	description, err := validateTeamTemplateDescription(request.Description)
	if err != nil {
		return nil, err
	}
	config, err := NormalizeTeamProductConfigJSON(request.Config, maxTeamTemplateConfigBytes)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	definition := &TeamTemplate{
		ID:          "tdef_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		OwnerID:     ownerID,
		WorkspaceID: workspaceID,
		Name:        name,
		Description: description,
		Version:     1,
		Status:      TeamTemplateStatusDraft,
		Config:      config,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO team_templates (
			id, owner_id, workspace_id, name, description, status, version,
			published_version, config_json, archived_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?, NULL, ?, ?)
	`, definition.ID, definition.OwnerID, definition.WorkspaceID, definition.Name,
		definition.Description, definition.Status, definition.Version, string(definition.Config),
		formatTime(now), formatTime(now))
	if err != nil {
		return nil, fmt.Errorf("insert Team Template: %w", err)
	}
	return definition, nil
}

func (s *SQLiteStore) GetTeamTemplate(ctx context.Context, ownerID, templateID string) (*TeamTemplate, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	templateID = strings.TrimSpace(templateID)
	if templateID == "" {
		return nil, fmt.Errorf("%w: template_id is required", ErrTeamResourceInvalid)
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
	return loadTeamTemplate(ctx, db, ownerID, templateID)
}

func (s *SQLiteStore) ListTeamTemplates(ctx context.Context, ownerID, workspaceID string, limit int) ([]TeamTemplate, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	if limit < 0 {
		return nil, fmt.Errorf("%w: limit cannot be negative", ErrTeamResourceInvalid)
	}
	if limit > 500 {
		limit = 500
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return []TeamTemplate{}, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}

	query := `
		SELECT id, owner_id, workspace_id, name, description, status, version,
			published_version, config_json, archived_at, created_at, updated_at
		FROM team_templates
		WHERE owner_id = ? AND workspace_id = ? AND archived_at IS NULL
		ORDER BY updated_at DESC, id ASC
	`
	args := []interface{}{ownerID, workspaceID}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list Team Templates: %w", err)
	}
	defer rows.Close()
	definitions := make([]TeamTemplate, 0)
	for rows.Next() {
		definition, err := scanTeamTemplate(rows)
		if err != nil {
			return nil, err
		}
		definitions = append(definitions, definition)
	}
	return definitions, rows.Err()
}

func (s *SQLiteStore) ListPublishedTeamTemplates(ctx context.Context, ownerID, workspaceID string, limit int) ([]TeamTemplate, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	if limit < 0 {
		return nil, fmt.Errorf("%w: limit cannot be negative", ErrTeamResourceInvalid)
	}
	if limit > 500 {
		limit = 500
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return []TeamTemplate{}, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}

	query := `
		SELECT id, owner_id, workspace_id, name, description, status, version,
			published_version, config_json, archived_at, created_at, updated_at
		FROM team_templates
		WHERE owner_id = ? AND workspace_id = ? AND status = ? AND published_version IS NOT NULL
			AND archived_at IS NULL
		ORDER BY updated_at DESC, id ASC
	`
	args := []interface{}{ownerID, workspaceID, TeamTemplateStatusPublished}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list published Team Templates: %w", err)
	}
	defer rows.Close()
	definitions := make([]TeamTemplate, 0)
	for rows.Next() {
		definition, err := scanTeamTemplate(rows)
		if err != nil {
			return nil, err
		}
		definitions = append(definitions, definition)
	}
	return definitions, rows.Err()
}

func (s *SQLiteStore) UpdateTeamTemplate(ctx context.Context, request TeamTemplateUpdateRequest) (*TeamTemplate, error) {
	ownerID, err := validateTeamResourceOwner(request.OwnerID)
	if err != nil {
		return nil, err
	}
	templateID := strings.TrimSpace(request.ID)
	if templateID == "" || request.ExpectedVersion <= 0 {
		return nil, fmt.Errorf("%w: template_id and positive expected_version are required", ErrTeamResourceInvalid)
	}
	name, err := validateTeamTemplateName(request.Name)
	if err != nil {
		return nil, err
	}
	description, err := validateTeamTemplateDescription(request.Description)
	if err != nil {
		return nil, err
	}
	config, err := NormalizeTeamProductConfigJSON(request.Config, maxTeamTemplateConfigBytes)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	result, err := db.ExecContext(ctx, `
		UPDATE team_templates
		SET name = ?, description = ?, config_json = ?, status = ?, version = version + 1, updated_at = ?
		WHERE id = ? AND owner_id = ? AND version = ? AND archived_at IS NULL
	`, name, description, string(config), TeamTemplateStatusDraft, formatTime(now), templateID, ownerID, request.ExpectedVersion)
	if err != nil {
		return nil, fmt.Errorf("update Team Template: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("count updated Team Template rows: %w", err)
	}
	if affected == 0 {
		current, err := loadTeamTemplate(ctx, db, ownerID, templateID)
		if err != nil {
			return nil, err
		}
		if current == nil {
			return nil, ErrTeamTemplateNotFound
		}
		if current.ArchivedAt != nil {
			return nil, ErrTeamTemplateArchived
		}
		return nil, fmt.Errorf("%w: expected %d, current %d", ErrTeamTemplateVersionConflict, request.ExpectedVersion, current.Version)
	}
	return loadTeamTemplate(ctx, db, ownerID, templateID)
}

func (s *SQLiteStore) CreateTeamRunDraft(ctx context.Context, request TeamRunCreateRequest) (*TeamRun, error) {
	ownerID, err := validateTeamResourceOwner(request.OwnerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err := validateTeamResourceWorkspace(request.WorkspaceID)
	if err != nil {
		return nil, err
	}
	goal, err := validateTeamRunGoal(request.Goal)
	if err != nil {
		return nil, err
	}
	idempotencyKey := strings.TrimSpace(request.IdempotencyKey)
	if idempotencyKey == "" || len(idempotencyKey) > maxTeamResourceKeyLength {
		return nil, fmt.Errorf("%w: idempotency_key is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	requestID := strings.TrimSpace(request.RequestID)
	if len(requestID) > maxTeamResourceKeyLength {
		return nil, fmt.Errorf("%w: request_id must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	sourceSessionID := strings.TrimSpace(request.SourceSessionID)
	if len(sourceSessionID) > maxTeamResourceKeyLength {
		return nil, fmt.Errorf("%w: source_session_id must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	requestedBy := strings.TrimSpace(request.RequestedBy)
	if requestedBy == "" {
		requestedBy = ownerID
	}
	if len(requestedBy) > maxTeamResourceOwnerIDLength {
		return nil, fmt.Errorf("%w: requested_by must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceOwnerIDLength)
	}
	templateID := strings.TrimSpace(request.TemplateID)
	if templateID == "" && request.ExpectedTemplateVersion != 0 {
		return nil, fmt.Errorf("%w: expected_template_version requires template_id", ErrTeamResourceInvalid)
	}
	if templateID != "" && request.ExpectedTemplateVersion <= 0 {
		return nil, fmt.Errorf("%w: positive expected_template_version is required with template_id", ErrTeamResourceInvalid)
	}
	var inlineConfig json.RawMessage
	if templateID == "" {
		inlineConfig, err = NormalizeTeamProductConfigJSON(request.Config, maxTeamTemplateConfigBytes)
		if err != nil {
			return nil, err
		}
	} else if len(bytesTrimSpace(request.Config)) > 0 {
		inlineConfig, err = NormalizeTeamProductConfigJSON(request.Config, maxTeamTemplateConfigBytes)
		if err != nil {
			return nil, &TeamRunPlanValidationError{Findings: []TeamPlanFinding{
				teamPlanFinding("config", "runtime_config_invalid", err.Error()),
			}}
		}
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}

	keyHash := digestTeamResource([]byte("create_team_run_draft\x00" + idempotencyKey))
	requestBody := struct {
		Action          string          `json:"action"`
		OwnerID         string          `json:"owner_id"`
		WorkspaceID     string          `json:"workspace_id"`
		SourceSessionID string          `json:"source_session_id,omitempty"`
		RequestedBy     string          `json:"requested_by"`
		TemplateID      string          `json:"template_id,omitempty"`
		TemplateVersion int64           `json:"template_version,omitempty"`
		Goal            string          `json:"goal"`
		Config          json.RawMessage `json:"config,omitempty"`
	}{
		Action:          "create_team_run_draft",
		OwnerID:         ownerID,
		WorkspaceID:     workspaceID,
		SourceSessionID: sourceSessionID,
		RequestedBy:     requestedBy,
		TemplateID:      templateID,
		TemplateVersion: request.ExpectedTemplateVersion,
		Goal:            goal,
		Config:          inlineConfig,
	}
	requestBytes, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("encode Team Run request digest: %w", err)
	}
	requestDigest := digestTeamResource(requestBytes)

	var created *TeamRun
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		existing, err := loadTeamRunByIdempotencyTx(ctx, tx, ownerID, keyHash)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.RequestDigest != requestDigest {
				return ErrTeamRunIdempotencyConflict
			}
			created = existing
			return nil
		}

		config := inlineConfig
		var templateVersion *int64
		var canonicalPlanConfig json.RawMessage
		var blueprint *TeamTemplateConfig
		var templateConfig json.RawMessage
		var resolvedMemberBindings []TeamRunResolvedMemberBinding
		var planSource string
		var planContentHash string
		var templateRevisionID string
		var templateContentHash string
		if templateID != "" {
			definition, err := loadTeamTemplateTx(ctx, tx, ownerID, templateID)
			if err != nil {
				return err
			}
			if definition == nil {
				return ErrTeamTemplateNotFound
			}
			if definition.ArchivedAt != nil {
				return ErrTeamTemplateArchived
			}
			if definition.WorkspaceID != workspaceID {
				return ErrTeamTemplateNotFound
			}
			if definition.Version != request.ExpectedTemplateVersion {
				return fmt.Errorf("%w: expected %d, current %d", ErrTeamTemplateVersionConflict, request.ExpectedTemplateVersion, definition.Version)
			}
			version := definition.Version
			templateVersion = &version
			if blueprint, templateConfig, err = TeamTemplateConfigFromJSON(definition.Config); err != nil {
				return fmt.Errorf("decode Team Template config for Run snapshot: %w", err)
			}
			if blueprint != nil && blueprint.Workflow != nil {
				if definition.PublishedVersion <= 0 || definition.PublishedVersion != definition.Version {
					return fmt.Errorf("%w: workflow-backed Team Template must be published before Run creation", ErrTeamResourceInvalid)
				}
				revision, err := loadTeamTemplateVersionTx(ctx, tx, ownerID, workspaceID, definition.ID, definition.PublishedVersion)
				if err != nil {
					return err
				}
				if revision == nil || !revision.Published {
					return ErrTeamTemplateVersionNotFound
				}
				compilation, err := CompileTeamPlanFromTemplate(revision, goal)
				if err != nil {
					return err
				}
				runtimeConfig := inlineConfig
				if len(bytesTrimSpace(runtimeConfig)) == 0 {
					runtimeConfig = json.RawMessage(`{}`)
				}
				config, err = teamPlanConfigToRunConfig(compilation.Config, runtimeConfig)
				if err != nil {
					return err
				}
				canonicalPlanConfig = append(json.RawMessage(nil), compilation.Canonical...)
				planSource = TeamRunPlanSourceCompiled
				planContentHash = compilation.ContentHash
				templateRevisionID = compilation.TemplateRevisionID
				templateContentHash = compilation.TemplateContentHash
				blueprint, templateConfig, err = TeamTemplateConfigFromJSON(revision.Config)
				if err != nil {
					return fmt.Errorf("decode published Team Template for Run snapshot: %w", err)
				}
			} else {
				if len(bytesTrimSpace(inlineConfig)) > 0 {
					return fmt.Errorf("%w: runtime config requires a Template with a Workflow", ErrTeamResourceInvalid)
				}
				if blueprint != nil {
					// Template-backed goal-driven drafts keep the template
					// in TemplateConfig and start with an empty runtime
					// binding config. Session bindings are added separately.
					config = json.RawMessage(`{}`)
				} else {
					config = definition.Config
				}
			}
			resolvedMemberBindings, err = loadTeamTemplateMemberBindingsTx(ctx, tx, workspaceID, blueprint)
			if err != nil {
				return err
			}
		}
		config, err = seedTeamRunLeadSession(config, sourceSessionID)
		if err != nil {
			return err
		}
		effectiveSettings, err := BuildTeamRunEffectiveSettings(TeamRunEffectiveSettingsInput{
			Template: blueprint,
			Config:   config,
		})
		if err != nil {
			return fmt.Errorf("resolve effective Team settings for Run snapshot: %w", err)
		}
		effectiveSettingsHash := EffectiveTeamRunSettingsHash(effectiveSettings)

		snapshotEnvelope := teamRunSnapshotEnvelope{
			SchemaVersion:          TeamRunSnapshotSchemaVersion,
			OwnerID:                ownerID,
			WorkspaceID:            workspaceID,
			SourceSessionID:        sourceSessionID,
			RequestedBy:            requestedBy,
			Goal:                   goal,
			TemplateID:             templateID,
			TemplateVersion:        templateVersion,
			PlanContentHash:        planContentHash,
			PlanSource:             planSource,
			TemplateRevisionID:     templateRevisionID,
			TemplateContentHash:    templateContentHash,
			PlanConfig:             canonicalPlanConfig,
			ResolvedMemberBindings: resolvedMemberBindings,
			TemplateConfig:         templateConfig,
			EffectiveSettings:      effectiveSettings,
			EffectiveSettingsHash:  effectiveSettingsHash,
			Config:                 config,
			RequestID:              requestID,
			IdempotencyHash:        keyHash,
		}
		snapshot, err := json.Marshal(snapshotEnvelope)
		if err != nil {
			return fmt.Errorf("encode immutable Team Run snapshot: %w", err)
		}
		if len(snapshot) > maxTeamRunSnapshotBytes {
			return fmt.Errorf("%w: Run snapshot exceeds %d bytes", ErrTeamResourceInvalid, maxTeamRunSnapshotBytes)
		}
		now := time.Now().UTC()
		runID := "trun_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		_, err = tx.ExecContext(ctx, `
			INSERT INTO team_runs (
				id, owner_id, workspace_id, source_session_id, requested_by,
				template_id, template_version,
				goal, status, phase, snapshot_schema_version,
				config_snapshot_json, snapshot_checksum, version, event_seq, summary_state,
				idempotency_key_hash, request_digest, request_id, created_at, started_at, terminal_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 0, ?, ?, ?, ?, ?, NULL, NULL)
		`, runID, ownerID, workspaceID, nullString(sourceSessionID), requestedBy,
			nullString(templateID), nullInt64(templateVersion),
			goal, TeamRunStatusDraft, TeamRunPhaseDraft,
			TeamRunSnapshotSchemaVersion, string(snapshot), digestTeamResource(snapshot),
			TeamRunSummaryNotApplicable, keyHash, requestDigest, nullString(requestID), formatTime(now))
		if err != nil {
			return fmt.Errorf("insert Team Run draft: %w", err)
		}
		created, err = loadTeamRunTx(ctx, tx, ownerID, runID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (s *SQLiteStore) GetTeamRun(ctx context.Context, ownerID, runID string) (*TeamRun, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, fmt.Errorf("%w: run_id is required", ErrTeamResourceInvalid)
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
	return loadTeamRun(ctx, db, ownerID, runID)
}

func (s *SQLiteStore) ListTeamRuns(ctx context.Context, ownerID, workspaceID string, limit int) ([]TeamRun, error) {
	return s.listTeamRuns(ctx, ownerID, workspaceID, "", limit)
}

func (s *SQLiteStore) ListTeamRunsBySourceSession(
	ctx context.Context,
	ownerID, workspaceID, sourceSessionID string,
	limit int,
) ([]TeamRun, error) {
	sourceSessionID = strings.TrimSpace(sourceSessionID)
	if sourceSessionID == "" || len(sourceSessionID) > maxTeamResourceKeyLength {
		return nil, fmt.Errorf("%w: source_session_id is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	return s.listTeamRuns(ctx, ownerID, workspaceID, sourceSessionID, limit)
}

func (s *SQLiteStore) listTeamRuns(
	ctx context.Context,
	ownerID, workspaceID, sourceSessionID string,
	limit int,
) ([]TeamRun, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	if limit < 0 {
		return nil, fmt.Errorf("%w: limit cannot be negative", ErrTeamResourceInvalid)
	}
	if limit > 500 {
		limit = 500
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return []TeamRun{}, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	query := `
		SELECT id
		FROM team_runs
		WHERE owner_id = ? AND workspace_id = ?
	`
	args := []interface{}{ownerID, workspaceID}
	if sourceSessionID != "" {
		query += " AND source_session_id = ?"
		args = append(args, sourceSessionID)
	}
	query += " ORDER BY created_at DESC, id ASC"
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list Team Runs: %w", err)
	}
	runIDs := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan Team Run id: %w", err)
		}
		runIDs = append(runIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	runs := make([]TeamRun, 0, len(runIDs))
	for _, id := range runIDs {
		run, err := loadTeamRun(ctx, db, ownerID, id)
		if err != nil {
			return nil, err
		}
		if run == nil {
			continue
		}
		runs = append(runs, *run)
	}
	return runs, nil
}

type teamTemplateRowScanner interface {
	Scan(dest ...any) error
}

func loadTeamTemplate(ctx context.Context, db *sql.DB, ownerID, templateID string) (*TeamTemplate, error) {
	row := db.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, name, description, status, version,
			published_version, config_json, archived_at, created_at, updated_at
		FROM team_templates WHERE owner_id = ? AND id = ?
	`, ownerID, templateID)
	definition, err := scanTeamTemplate(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &definition, nil
}

func loadTeamTemplateTx(ctx context.Context, tx *sql.Tx, ownerID, templateID string) (*TeamTemplate, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, name, description, status, version,
			published_version, config_json, archived_at, created_at, updated_at
		FROM team_templates WHERE owner_id = ? AND id = ?
	`, ownerID, templateID)
	definition, err := scanTeamTemplate(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &definition, nil
}

func scanTeamTemplate(row teamTemplateRowScanner) (TeamTemplate, error) {
	var (
		definition    TeamTemplate
		config        string
		published     sql.NullInt64
		archivedAtRaw sql.NullString
		createdAtRaw  string
		updatedAtRaw  string
	)
	if err := row.Scan(
		&definition.ID, &definition.OwnerID, &definition.WorkspaceID,
		&definition.Name, &definition.Description, &definition.Status, &definition.Version,
		&published, &config,
		&archivedAtRaw, &createdAtRaw, &updatedAtRaw,
	); err != nil {
		return TeamTemplate{}, fmt.Errorf("scan Team Template: %w", err)
	}
	definition.Config = json.RawMessage(config)
	if strings.TrimSpace(definition.Status) == "" {
		definition.Status = TeamTemplateStatusDraft
	}
	if published.Valid {
		definition.PublishedVersion = published.Int64
	}
	definition.CreatedAt = parseTime(createdAtRaw)
	definition.UpdatedAt = parseTime(updatedAtRaw)
	if archivedAtRaw.Valid && strings.TrimSpace(archivedAtRaw.String) != "" {
		archived := parseTime(archivedAtRaw.String)
		definition.ArchivedAt = &archived
	}
	return definition, nil
}

func loadTeamRunByIdempotencyTx(ctx context.Context, tx *sql.Tx, ownerID, keyHash string) (*TeamRun, error) {
	var runID string
	err := tx.QueryRowContext(ctx, `
		SELECT id FROM team_runs WHERE owner_id = ? AND idempotency_key_hash = ?
	`, ownerID, keyHash).Scan(&runID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("find Team Run idempotency record: %w", err)
	}
	return loadTeamRunTx(ctx, tx, ownerID, runID)
}

func loadTeamRun(ctx context.Context, db *sql.DB, ownerID, runID string) (*TeamRun, error) {
	return scanTeamRun(db.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, COALESCE(source_session_id, ''), COALESCE(requested_by, ''),
			COALESCE(template_id, ''), template_version,
			goal, status, phase,
			snapshot_schema_version, config_snapshot_json, snapshot_checksum, version,
			event_seq, summary_state, idempotency_key_hash, request_digest,
			COALESCE(request_id, ''), created_at, started_at, terminal_at,
			COALESCE(start_idempotency_key_hash, ''), COALESCE(start_request_digest, ''),
			COALESCE(start_operation_id, ''), COALESCE(start_operation_request_id, ''),
			COALESCE(retry_of_run_id, ''),
			COALESCE(attempt_number, 1), COALESCE(last_operation_id, '')
		FROM team_runs WHERE owner_id = ? AND id = ?
	`, ownerID, runID))
}

func loadTeamRunTx(ctx context.Context, tx *sql.Tx, ownerID, runID string) (*TeamRun, error) {
	return scanTeamRun(tx.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, COALESCE(source_session_id, ''), COALESCE(requested_by, ''),
			COALESCE(template_id, ''), template_version,
			goal, status, phase,
			snapshot_schema_version, config_snapshot_json, snapshot_checksum, version,
			event_seq, summary_state, idempotency_key_hash, request_digest,
			COALESCE(request_id, ''), created_at, started_at, terminal_at,
			COALESCE(start_idempotency_key_hash, ''), COALESCE(start_request_digest, ''),
			COALESCE(start_operation_id, ''), COALESCE(start_operation_request_id, ''),
			COALESCE(retry_of_run_id, ''),
			COALESCE(attempt_number, 1), COALESCE(last_operation_id, '')
		FROM team_runs WHERE owner_id = ? AND id = ?
	`, ownerID, runID))
}

type teamRunRowScanner interface {
	Scan(dest ...any) error
}

func scanTeamRun(row teamRunRowScanner) (*TeamRun, error) {
	var (
		run                TeamRun
		sourceSessionID    string
		requestedBy        string
		templateID         sql.NullString
		templateVersion    sql.NullInt64
		snapshot           string
		createdAtRaw       string
		startedAtRaw       sql.NullString
		terminalAtRaw      sql.NullString
		startKeyHash       string
		startRequestDigest string
		startOperationID   string
		startOperationReq  string
	)
	err := row.Scan(
		&run.ID, &run.OwnerID, &run.WorkspaceID, &sourceSessionID, &requestedBy,
		&templateID, &templateVersion,
		&run.Goal, &run.Status, &run.Phase,
		&run.SnapshotSchema, &snapshot, &run.SnapshotChecksum, &run.Version,
		&run.EventSeq, &run.SummaryState, &run.IdempotencyKeyHash, &run.RequestDigest,
		&run.RequestID, &createdAtRaw, &startedAtRaw, &terminalAtRaw,
		&startKeyHash, &startRequestDigest, &startOperationID, &startOperationReq,
		&run.RetryOfRunID, &run.AttemptNumber, &run.LastOperationID,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("scan Team Run: %w", err)
	}
	run.TemplateID = templateID.String
	run.SourceSessionID = sourceSessionID
	run.RequestedBy = requestedBy
	if templateVersion.Valid {
		version := templateVersion.Int64
		run.TemplateVersion = &version
	}
	run.StartIdempotencyKeyHash = startKeyHash
	run.StartRequestDigest = startRequestDigest
	run.StartOperationID = startOperationID
	run.StartOperationRequestID = startOperationReq
	run.Snapshot = json.RawMessage(snapshot)
	run.CreatedAt = parseTime(createdAtRaw)
	if startedAtRaw.Valid && strings.TrimSpace(startedAtRaw.String) != "" {
		started := parseTime(startedAtRaw.String)
		run.StartedAt = &started
	}
	if terminalAtRaw.Valid && strings.TrimSpace(terminalAtRaw.String) != "" {
		terminal := parseTime(terminalAtRaw.String)
		run.TerminalAt = &terminal
	}
	if len(run.Snapshot) == 0 || digestTeamResource(run.Snapshot) != run.SnapshotChecksum {
		return nil, ErrTeamRunSnapshotCorrupt
	}
	var envelope teamRunSnapshotEnvelope
	if err := json.Unmarshal(run.Snapshot, &envelope); err != nil {
		return nil, fmt.Errorf("%w: decode: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	if envelope.SchemaVersion != run.SnapshotSchema ||
		!isSupportedTeamRunSnapshotSchema(envelope.SchemaVersion) ||
		envelope.OwnerID != run.OwnerID ||
		envelope.WorkspaceID != run.WorkspaceID ||
		envelope.SourceSessionID != run.SourceSessionID ||
		envelope.RequestedBy != run.RequestedBy ||
		envelope.Goal != run.Goal ||
		envelope.TemplateID != run.TemplateID ||
		!sameOptionalInt64(envelope.TemplateVersion, run.TemplateVersion) ||
		envelope.IdempotencyHash != run.IdempotencyKeyHash ||
		envelope.RequestID != run.RequestID {
		return nil, fmt.Errorf("%w: snapshot metadata does not match Run row", ErrTeamRunSnapshotCorrupt)
	}
	if _, err := NormalizeTeamProductConfigJSON(envelope.Config, maxTeamTemplateConfigBytes); err != nil {
		return nil, fmt.Errorf("%w: invalid config in snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	if err := validateTeamRunPlanSnapshot(envelope); err != nil {
		return nil, err
	}
	run.PlanContentHash = envelope.PlanContentHash
	run.TemplateRevisionID = envelope.TemplateRevisionID
	run.TemplateContentHash = envelope.TemplateContentHash
	return &run, nil
}

func digestTeamResource(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func bytesTrimSpace(raw json.RawMessage) []byte {
	return []byte(strings.TrimSpace(string(raw)))
}

func nullString(value string) interface{} {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return strings.TrimSpace(value)
}

func nullInt64(value *int64) interface{} {
	if value == nil {
		return nil
	}
	return *value
}

func sameOptionalInt64(left, right *int64) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

var _ TeamTemplateRunStore = (*SQLiteStore)(nil)
