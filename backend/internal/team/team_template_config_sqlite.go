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

func (s *SQLiteStore) ValidateTeamTemplate(ctx context.Context, request TeamTemplateRevisionRequest) (*TeamTemplateValidationReport, error) {
	ownerID, workspaceID, templateID, err := validateTeamTemplateConfigRequest(request, false)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, ErrTeamTemplateNotFound
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	definition, err := loadTeamTemplate(ctx, db, ownerID, templateID)
	if err != nil {
		return nil, err
	}
	if definition == nil || definition.WorkspaceID != workspaceID {
		return nil, ErrTeamTemplateNotFound
	}
	if request.ExpectedVersion > 0 && definition.Version != request.ExpectedVersion {
		return nil, fmt.Errorf("%w: expected %d, current %d", ErrTeamTemplateVersionConflict, request.ExpectedVersion, definition.Version)
	}

	_, blueprint, findings := ValidateTeamTemplateConfig(definition.Config)
	report := &TeamTemplateValidationReport{
		TemplateID: definition.ID,
		Version:    definition.Version,
		Valid:      len(findings) == 0,
		Findings:   append([]TeamTemplateFinding(nil), findings...),
	}
	if len(findings) > 0 {
		return report, nil
	}
	bindingWarnings, err := teamTemplateMemberBindingValidationWarnings(ctx, db, workspaceID, blueprint)
	if err != nil {
		return nil, err
	}
	report.Findings = append(report.Findings, bindingWarnings...)
	return report, nil
}

func (s *SQLiteStore) PublishTeamTemplate(ctx context.Context, request TeamTemplateRevisionRequest) (*TeamTemplate, *TeamTemplateVersion, error) {
	ownerID, workspaceID, templateID, err := validateTeamTemplateConfigRequest(request, true)
	if err != nil {
		return nil, nil, err
	}
	createdBy := strings.TrimSpace(request.CreatedBy)
	if createdBy == "" {
		createdBy = ownerID
	} else if createdBy, err = validateTeamResourceOwner(createdBy); err != nil {
		return nil, nil, fmt.Errorf("%w: created_by must be a valid owner identity", ErrTeamResourceInvalid)
	}
	if s == nil {
		return nil, nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, nil, err
	}

	var publishedDefinition *TeamTemplate
	var revision *TeamTemplateVersion
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		definition, err := loadTeamTemplateTx(ctx, tx, ownerID, templateID)
		if err != nil {
			return err
		}
		if definition == nil || definition.WorkspaceID != workspaceID {
			return ErrTeamTemplateNotFound
		}
		if definition.ArchivedAt != nil || definition.Status == TeamTemplateStatusArchived {
			return ErrTeamTemplateArchived
		}
		if definition.Version != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamTemplateVersionConflict, request.ExpectedVersion, definition.Version)
		}
		if definition.Status == "" {
			definition.Status = TeamTemplateStatusDraft
		}

		// Publication is idempotent for the current immutable revision.
		if definition.Status == TeamTemplateStatusPublished &&
			definition.PublishedVersion == definition.Version {
			existing, err := loadTeamTemplateVersionTx(ctx, tx, ownerID, workspaceID, templateID, definition.Version)
			if err == nil {
				publishedDefinition = definition
				revision = existing
				return nil
			}
			if !errors.Is(err, ErrTeamTemplateVersionNotFound) {
				return err
			}
		}

		_, blueprint, findings := ValidateTeamTemplateConfig(definition.Config)
		if len(findings) > 0 {
			return &TeamTemplateValidationError{Findings: findings}
		}
		if err := resolveTeamTemplateMemberBindingsTx(ctx, tx, workspaceID, &blueprint); err != nil {
			return err
		}
		canonical, err := json.Marshal(blueprint)
		if err != nil {
			return fmt.Errorf("encode pinned Team Template configuration: %w", err)
		}
		now := time.Now().UTC()
		revision = &TeamTemplateVersion{
			ID:            "tdefv_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
			TemplateID:    definition.ID,
			Version:       definition.Version,
			SchemaVersion: TeamTemplateConfigSchemaVersion,
			Config:        append(json.RawMessage(nil), canonical...),
			ContentHash:   digestTeamResource(canonical),
			CreatedBy:     createdBy,
			CreatedAt:     now,
			Published:     true,
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO team_template_versions (
				id, template_id, owner_id, workspace_id, version, schema_version,
				config_json, content_hash, created_by, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, revision.ID, revision.TemplateID, ownerID, workspaceID, revision.Version,
			revision.SchemaVersion, string(revision.Config), revision.ContentHash,
			revision.CreatedBy, formatTime(revision.CreatedAt)); err != nil {
			return fmt.Errorf("insert Team Template version: %w", err)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE team_templates
			SET config_json = ?, status = ?, published_version = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND workspace_id = ?
				AND version = ? AND archived_at IS NULL
		`, string(canonical), TeamTemplateStatusPublished, revision.Version, formatTime(now),
			templateID, ownerID, workspaceID, request.ExpectedVersion)
		if err != nil {
			return fmt.Errorf("publish Team Template: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("count published Team Template rows: %w", err)
		}
		if affected != 1 {
			return fmt.Errorf("%w: expected %d, current version changed", ErrTeamTemplateVersionConflict, request.ExpectedVersion)
		}
		definition.Status = TeamTemplateStatusPublished
		definition.PublishedVersion = revision.Version
		definition.Config = append(json.RawMessage(nil), canonical...)
		definition.UpdatedAt = now
		publishedDefinition = definition
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return publishedDefinition, revision, nil
}

func (s *SQLiteStore) GetTeamTemplateVersion(ctx context.Context, ownerID, workspaceID, templateID string, version int64) (*TeamTemplateVersion, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	templateID = strings.TrimSpace(templateID)
	if templateID == "" || version <= 0 {
		return nil, fmt.Errorf("%w: template_id and positive version are required", ErrTeamResourceInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, ErrTeamTemplateVersionNotFound
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	return loadTeamTemplateVersion(ctx, db, ownerID, workspaceID, templateID, version)
}

func validateTeamTemplateConfigRequest(request TeamTemplateRevisionRequest, requireVersion bool) (string, string, string, error) {
	ownerID, err := validateTeamResourceOwner(request.OwnerID)
	if err != nil {
		return "", "", "", err
	}
	workspaceID, err := validateTeamResourceWorkspace(request.WorkspaceID)
	if err != nil {
		return "", "", "", err
	}
	templateID := strings.TrimSpace(request.TemplateID)
	if templateID == "" || len(templateID) > maxTeamResourceKeyLength {
		return "", "", "", fmt.Errorf("%w: template_id is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	if requireVersion && request.ExpectedVersion <= 0 {
		return "", "", "", fmt.Errorf("%w: expected_version must be positive", ErrTeamResourceInvalid)
	}
	if request.ExpectedVersion < 0 {
		return "", "", "", fmt.Errorf("%w: expected_version cannot be negative", ErrTeamResourceInvalid)
	}
	return ownerID, workspaceID, templateID, nil
}

func resolveTeamTemplateMemberBindingsTx(
	ctx context.Context,
	tx *sql.Tx,
	workspaceID string,
	blueprint *TeamTemplateConfig,
) error {
	_, err := loadTeamTemplateMemberBindingsTx(ctx, tx, workspaceID, blueprint)
	return err
}

func loadTeamTemplateMemberBindingsTx(
	ctx context.Context,
	tx *sql.Tx,
	workspaceID string,
	blueprint *TeamTemplateConfig,
) ([]TeamRunResolvedMemberBinding, error) {
	if blueprint == nil {
		return nil, nil
	}
	resolved := make([]TeamRunResolvedMemberBinding, 0)
	for index := range blueprint.Members {
		member := &blueprint.Members[index]
		bindingID := strings.TrimSpace(member.BindingID)
		if bindingID == "" {
			continue
		}
		path := fmt.Sprintf("members[%d].binding_id", index)
		binding, err := loadTeamMemberBindingTx(ctx, tx, workspaceID, bindingID)
		if err != nil {
			return nil, err
		}
		if binding == nil {
			return nil, teamTemplateMemberBindingError(
				ErrTeamMemberBindingNotFound,
				path,
				"member_binding_unresolved",
				"Member binding is not available in the requested workspace scope",
			)
		}
		if !binding.Enabled {
			return nil, teamTemplateMemberBindingError(
				ErrTeamMemberBindingDisabled,
				path,
				"member_binding_disabled",
				"Member binding must be enabled before the Team Template can be published",
			)
		}
		if binding.MemberKey != strings.TrimSpace(member.MemberKey) {
			return nil, teamTemplateMemberBindingError(
				ErrTeamMemberBindingRoleMismatch,
				path,
				"member_binding_role_mismatch",
				"Member binding does not match the Team Template member key",
			)
		}
		if binding.Capacity < member.Capacity {
			return nil, teamTemplateMemberBindingError(
				ErrTeamMemberBindingCapacityInsufficient,
				path,
				"member_binding_capacity_insufficient",
				"Member binding capacity is lower than the role slot capacity",
			)
		}
		resolved = append(resolved, TeamRunResolvedMemberBinding{
			BindingID:   binding.ID,
			MemberKey:   member.MemberKey,
			UserID:      binding.UserID,
			DisplayName: binding.DisplayName,
			Capacity:    binding.Capacity,
		})
	}
	return resolved, nil
}

func teamTemplateMemberBindingError(cause error, path, code, message string) error {
	return &TeamTemplateReferenceError{
		Cause: cause,
		Findings: []TeamTemplateFinding{{
			Path:     path,
			Code:     code,
			Message:  message,
			Severity: "error",
		}},
	}
}

func teamTemplateMemberBindingValidationWarnings(
	ctx context.Context,
	db *sql.DB,
	workspaceID string,
	blueprint TeamTemplateConfig,
) ([]TeamTemplateFinding, error) {
	findings := make([]TeamTemplateFinding, 0)
	for index, member := range blueprint.Members {
		bindingID := strings.TrimSpace(member.BindingID)
		if bindingID == "" {
			continue
		}
		path := fmt.Sprintf("members[%d].binding_id", index)
		binding, err := loadTeamMemberBinding(ctx, db, workspaceID, bindingID)
		if err != nil {
			return nil, err
		}
		if binding == nil {
			findings = append(findings, TeamTemplateFinding{
				Path: path, Code: "member_binding_unresolved",
				Message:  "Member binding is not currently resolvable in this workspace scope",
				Severity: "warning",
			})
			continue
		}
		if !binding.Enabled {
			findings = append(findings, TeamTemplateFinding{
				Path: path, Code: "member_binding_disabled",
				Message:  "Member binding is disabled and publish will be blocked",
				Severity: "warning",
			})
			continue
		}
		if binding.MemberKey != strings.TrimSpace(member.MemberKey) {
			findings = append(findings, TeamTemplateFinding{
				Path: path, Code: "member_binding_role_mismatch",
				Message:  "Member binding does not match the Team Template member key",
				Severity: "warning",
			})
			continue
		}
		if binding.Capacity < member.Capacity {
			findings = append(findings, TeamTemplateFinding{
				Path: path, Code: "member_binding_capacity_insufficient",
				Message:  "Member binding capacity is lower than the role slot capacity",
				Severity: "warning",
			})
		}
	}
	return findings, nil
}

func loadTeamTemplateVersion(ctx context.Context, db *sql.DB, ownerID, workspaceID, templateID string, version int64) (*TeamTemplateVersion, error) {
	return loadTeamTemplateVersionFromRow(db.QueryRowContext(ctx, `
		SELECT v.id, v.template_id, v.version, v.schema_version, v.config_json,
			v.content_hash, v.created_by, v.created_at,
			CASE WHEN d.published_version = v.version THEN 1 ELSE 0 END
		FROM team_template_versions v
		JOIN team_templates d ON d.id = v.template_id
		WHERE v.template_id = ? AND v.owner_id = ? AND v.workspace_id = ?
			AND d.owner_id = ? AND d.workspace_id = ? AND v.version = ?
	`, templateID, ownerID, workspaceID, ownerID, workspaceID, version))
}

func loadTeamTemplateVersionTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, templateID string, version int64) (*TeamTemplateVersion, error) {
	return loadTeamTemplateVersionFromRow(tx.QueryRowContext(ctx, `
		SELECT v.id, v.template_id, v.version, v.schema_version, v.config_json,
			v.content_hash, v.created_by, v.created_at,
			CASE WHEN d.published_version = v.version THEN 1 ELSE 0 END
		FROM team_template_versions v
		JOIN team_templates d ON d.id = v.template_id
		WHERE v.template_id = ? AND v.owner_id = ? AND v.workspace_id = ?
			AND d.owner_id = ? AND d.workspace_id = ? AND v.version = ?
	`, templateID, ownerID, workspaceID, ownerID, workspaceID, version))
}

type teamTemplateVersionRowScanner interface {
	Scan(dest ...any) error
}

func loadTeamTemplateVersionFromRow(row teamTemplateVersionRowScanner) (*TeamTemplateVersion, error) {
	var (
		version       TeamTemplateVersion
		config        string
		createdAt     string
		publishedFlag int
	)
	if err := row.Scan(
		&version.ID, &version.TemplateID, &version.Version, &version.SchemaVersion,
		&config, &version.ContentHash, &version.CreatedBy, &createdAt,
		&publishedFlag,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTeamTemplateVersionNotFound
		}
		return nil, fmt.Errorf("scan Team Template version: %w", err)
	}
	version.Config = json.RawMessage(config)
	version.CreatedAt = parseTime(createdAt)
	version.Published = publishedFlag != 0
	return &version, nil
}

var _ TeamTemplateRevisionStore = (*SQLiteStore)(nil)
