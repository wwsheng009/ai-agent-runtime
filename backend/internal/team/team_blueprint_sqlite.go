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

type teamDefinitionRevisionEnvelope struct {
	Config           json.RawMessage                         `json:"config"`
	ResolvedProfiles []TeamBlueprintResolvedProfileReference `json:"resolved_profiles"`
	ResolvedWorkflow *TeamWorkflowResolvedReference          `json:"resolved_workflow,omitempty"`
}

type teamBlueprintProfileReferenceItem struct {
	path        string
	ref         TeamBlueprintProfileReference
	memberKey   string
	memberIndex int
	isLead      bool
}

func (s *SQLiteStore) ValidateTeamDefinition(ctx context.Context, request TeamDefinitionBlueprintRequest) (*TeamBlueprintValidationReport, error) {
	ownerID, workspaceID, definitionID, err := validateTeamBlueprintRequest(request, false)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, ErrTeamDefinitionNotFound
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	definition, err := loadTeamDefinition(ctx, db, ownerID, definitionID)
	if err != nil {
		return nil, err
	}
	if definition == nil || definition.WorkspaceID != workspaceID {
		return nil, ErrTeamDefinitionNotFound
	}
	if request.ExpectedVersion > 0 && definition.Version != request.ExpectedVersion {
		return nil, fmt.Errorf("%w: expected %d, current %d", ErrTeamDefinitionVersionConflict, request.ExpectedVersion, definition.Version)
	}

	_, blueprint, findings := ValidateTeamBlueprint(definition.Config)
	report := &TeamBlueprintValidationReport{
		DefinitionID: definition.ID,
		Version:      definition.Version,
		Valid:        len(findings) == 0,
		Findings:     append([]TeamBlueprintFinding(nil), findings...),
	}
	if len(findings) > 0 {
		return report, nil
	}
	warnings, err := teamBlueprintProfileValidationWarnings(ctx, db, ownerID, workspaceID, blueprint)
	if err != nil {
		return nil, err
	}
	report.Findings = append(report.Findings, warnings...)
	if blueprint.WorkflowRef != nil {
		workflowWarnings, err := teamBlueprintWorkflowValidationWarnings(ctx, db, ownerID, workspaceID, blueprint)
		if err != nil {
			return nil, err
		}
		report.Findings = append(report.Findings, workflowWarnings...)
	}
	bindingWarnings, err := teamBlueprintMemberBindingValidationWarnings(ctx, db, workspaceID, blueprint)
	if err != nil {
		return nil, err
	}
	report.Findings = append(report.Findings, bindingWarnings...)
	// Draft validation intentionally treats unresolved or unpublished external
	// references as warnings. Publish performs the same resolution transactionally
	// and turns those warnings into blockers.
	return report, nil
}

func (s *SQLiteStore) PublishTeamDefinition(ctx context.Context, request TeamDefinitionBlueprintRequest) (*TeamDefinition, *TeamDefinitionVersion, error) {
	ownerID, workspaceID, definitionID, err := validateTeamBlueprintRequest(request, true)
	if err != nil {
		return nil, nil, err
	}
	createdBy := strings.TrimSpace(request.CreatedBy)
	if createdBy == "" {
		createdBy = ownerID
	} else if createdBy, err = validateTeamProfileCreatedBy(createdBy); err != nil {
		return nil, nil, err
	}
	if s == nil {
		return nil, nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, nil, err
	}

	var publishedDefinition *TeamDefinition
	var revision *TeamDefinitionVersion
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		definition, err := loadTeamDefinitionTx(ctx, tx, ownerID, definitionID)
		if err != nil {
			return err
		}
		if definition == nil || definition.WorkspaceID != workspaceID {
			return ErrTeamDefinitionNotFound
		}
		if definition.ArchivedAt != nil || definition.Status == TeamDefinitionStatusArchived {
			return ErrTeamDefinitionArchived
		}
		if definition.Version != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamDefinitionVersionConflict, request.ExpectedVersion, definition.Version)
		}
		if definition.Status == "" {
			definition.Status = TeamDefinitionStatusDraft
		}

		// Publication is idempotent for the current immutable revision. Never
		// re-resolve mutable Profile metadata after a revision has been published.
		if definition.Status == TeamDefinitionStatusPublished &&
			definition.PublishedVersion == definition.Version {
			existing, err := loadTeamDefinitionVersionTx(ctx, tx, ownerID, workspaceID, definitionID, definition.Version)
			if err == nil {
				publishedDefinition = definition
				revision = existing
				return nil
			}
			if !errors.Is(err, ErrTeamDefinitionVersionNotFound) {
				return err
			}
		}

		_, blueprint, findings := ValidateTeamBlueprint(definition.Config)
		if len(findings) > 0 {
			return &TeamBlueprintValidationError{Findings: findings}
		}
		resolvedProfiles, err := resolveTeamBlueprintProfilesTx(ctx, tx, ownerID, workspaceID, &blueprint)
		if err != nil {
			return err
		}
		if err := resolveTeamBlueprintMemberBindingsTx(ctx, tx, workspaceID, &blueprint); err != nil {
			return err
		}
		var resolvedWorkflow *TeamWorkflowResolvedReference
		if blueprint.WorkflowRef != nil {
			resolvedWorkflow, err = resolveTeamBlueprintWorkflowTx(ctx, tx, ownerID, workspaceID, &blueprint)
			if err != nil {
				return err
			}
		}
		canonical, err := json.Marshal(blueprint)
		if err != nil {
			return fmt.Errorf("encode pinned Team Blueprint configuration: %w", err)
		}
		resolvedJSON, err := json.Marshal(resolvedProfiles)
		if err != nil {
			return fmt.Errorf("encode resolved Team Blueprint profiles: %w", err)
		}
		envelope, err := json.Marshal(teamDefinitionRevisionEnvelope{
			Config:           canonical,
			ResolvedProfiles: resolvedProfiles,
			ResolvedWorkflow: resolvedWorkflow,
		})
		if err != nil {
			return fmt.Errorf("encode Team Blueprint revision envelope: %w", err)
		}
		now := time.Now().UTC()
		revision = &TeamDefinitionVersion{
			ID:               "tdefv_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
			DefinitionID:     definition.ID,
			Version:          definition.Version,
			SchemaVersion:    TeamBlueprintSchemaVersion,
			Config:           append(json.RawMessage(nil), canonical...),
			ResolvedProfiles: resolvedProfiles,
			ResolvedWorkflow: resolvedWorkflow,
			ContentHash:      digestTeamResource(envelope),
			CreatedBy:        createdBy,
			CreatedAt:        now,
			Published:        true,
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO team_definition_versions (
				id, definition_id, owner_id, workspace_id, version, schema_version,
				config_json, resolved_profiles_json, resolved_workflow_json,
				content_hash, created_by, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, revision.ID, revision.DefinitionID, ownerID, workspaceID, revision.Version,
			revision.SchemaVersion, string(revision.Config), string(resolvedJSON),
			teamWorkflowReferenceJSON(resolvedWorkflow), revision.ContentHash,
			revision.CreatedBy, formatTime(revision.CreatedAt)); err != nil {
			return fmt.Errorf("insert Team Definition version: %w", err)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE team_definitions
			SET config_json = ?, status = ?, published_version = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND workspace_id = ?
				AND version = ? AND archived_at IS NULL
		`, string(canonical), TeamDefinitionStatusPublished, revision.Version, formatTime(now),
			definitionID, ownerID, workspaceID, request.ExpectedVersion)
		if err != nil {
			return fmt.Errorf("publish Team Definition: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("count published Team Definition rows: %w", err)
		}
		if affected != 1 {
			return fmt.Errorf("%w: expected %d, current version changed", ErrTeamDefinitionVersionConflict, request.ExpectedVersion)
		}
		definition.Status = TeamDefinitionStatusPublished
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

func (s *SQLiteStore) GetTeamDefinitionVersion(ctx context.Context, ownerID, workspaceID, definitionID string, version int64) (*TeamDefinitionVersion, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	definitionID = strings.TrimSpace(definitionID)
	if definitionID == "" || version <= 0 {
		return nil, fmt.Errorf("%w: definition_id and positive version are required", ErrTeamResourceInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, ErrTeamDefinitionVersionNotFound
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	return loadTeamDefinitionVersion(ctx, db, ownerID, workspaceID, definitionID, version)
}

func validateTeamBlueprintRequest(request TeamDefinitionBlueprintRequest, requireVersion bool) (string, string, string, error) {
	ownerID, err := validateTeamResourceOwner(request.OwnerID)
	if err != nil {
		return "", "", "", err
	}
	workspaceID, err := validateTeamResourceWorkspace(request.WorkspaceID)
	if err != nil {
		return "", "", "", err
	}
	definitionID := strings.TrimSpace(request.DefinitionID)
	if definitionID == "" || len(definitionID) > maxTeamResourceKeyLength {
		return "", "", "", fmt.Errorf("%w: definition_id is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	if requireVersion && request.ExpectedVersion <= 0 {
		return "", "", "", fmt.Errorf("%w: expected_version must be positive", ErrTeamResourceInvalid)
	}
	if request.ExpectedVersion < 0 {
		return "", "", "", fmt.Errorf("%w: expected_version cannot be negative", ErrTeamResourceInvalid)
	}
	return ownerID, workspaceID, definitionID, nil
}

func resolveTeamBlueprintProfilesTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID string, blueprint *TeamBlueprint) ([]TeamBlueprintResolvedProfileReference, error) {
	refs := make([]teamBlueprintProfileReferenceItem, 0, len(blueprint.Members)+1)
	refs = append(refs, teamBlueprintProfileReferenceItem{
		path: "lead_profile_ref", ref: blueprint.LeadProfileRef, memberKey: "lead", isLead: true,
	})
	for index, member := range blueprint.Members {
		refs = append(refs, teamBlueprintProfileReferenceItem{
			path:        fmt.Sprintf("members[%d].profile_ref", index),
			ref:         member.ProfileRef,
			memberKey:   member.MemberKey,
			memberIndex: index,
		})
	}

	resolved := make([]TeamBlueprintResolvedProfileReference, 0, len(refs))
	for _, item := range refs {
		profile, err := loadTeamProfileByKeyTx(ctx, tx, ownerID, workspaceID, strings.TrimSpace(item.ref.ProfileKey))
		if err != nil {
			return nil, err
		}
		if profile == nil || profile.ArchivedAt != nil || profile.Status == TeamProfileStatusArchived {
			return nil, teamDefinitionProfileReferenceError(
				ErrTeamDefinitionProfileUnresolved, item.path,
				"profile_unresolved", "Profile is not available in the requested owner/workspace scope",
			)
		}
		targetVersion := item.ref.Version
		if targetVersion == 0 {
			targetVersion = profile.PublishedVersion
		}
		if targetVersion <= 0 || targetVersion != profile.PublishedVersion {
			return nil, teamDefinitionProfileReferenceError(
				ErrTeamDefinitionProfileNotPublished, item.path+".version",
				"profile_version_unpublished", "Profile reference must resolve to the Profile's published version",
			)
		}
		profileVersion, err := loadTeamProfileVersionTx(ctx, tx, ownerID, workspaceID, profile.ID, targetVersion)
		if err != nil {
			if errors.Is(err, ErrTeamProfileVersionNotFound) {
				return nil, teamDefinitionProfileReferenceError(
					ErrTeamDefinitionProfileUnresolved, item.path+".version",
					"profile_version_unresolved", "Referenced Profile version does not exist",
				)
			}
			return nil, err
		}
		if !profileVersion.Published {
			return nil, teamDefinitionProfileReferenceError(
				ErrTeamDefinitionProfileNotPublished, item.path+".version",
				"profile_version_unpublished", "Referenced Profile version is not published",
			)
		}
		if item.isLead {
			blueprint.LeadProfileRef.Version = profileVersion.Version
		} else {
			blueprint.Members[item.memberIndex].ProfileRef.Version = profileVersion.Version
		}
		resolved = append(resolved, TeamBlueprintResolvedProfileReference{
			Path:        item.path,
			MemberKey:   item.memberKey,
			ProfileKey:  profile.ProfileKey,
			ProfileID:   profile.ID,
			VersionID:   profileVersion.ID,
			Version:     profileVersion.Version,
			ContentHash: profileVersion.ContentHash,
			Config:      append(json.RawMessage(nil), profileVersion.Config...),
		})
	}
	return resolved, nil
}

func teamDefinitionProfileReferenceError(cause error, path, code, message string) error {
	return &TeamDefinitionReferenceError{
		Cause: cause,
		Findings: []TeamBlueprintFinding{{
			Path:     path,
			Code:     code,
			Message:  message,
			Severity: "error",
		}},
	}
}

func resolveTeamBlueprintMemberBindingsTx(
	ctx context.Context,
	tx *sql.Tx,
	workspaceID string,
	blueprint *TeamBlueprint,
) error {
	_, err := loadTeamBlueprintMemberBindingsTx(ctx, tx, workspaceID, blueprint)
	return err
}

func loadTeamBlueprintMemberBindingsTx(
	ctx context.Context,
	tx *sql.Tx,
	workspaceID string,
	blueprint *TeamBlueprint,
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
			return nil, teamDefinitionMemberBindingError(
				ErrTeamMemberBindingNotFound,
				path,
				"member_binding_unresolved",
				"Member binding is not available in the requested workspace scope",
			)
		}
		if !binding.Enabled {
			return nil, teamDefinitionMemberBindingError(
				ErrTeamMemberBindingDisabled,
				path,
				"member_binding_disabled",
				"Member binding must be enabled before the Blueprint can be published",
			)
		}
		if binding.ProfileKey != strings.TrimSpace(member.ProfileRef.ProfileKey) {
			return nil, teamDefinitionMemberBindingError(
				ErrTeamMemberBindingProfileMismatch,
				path,
				"member_binding_profile_mismatch",
				"Member binding Profile does not match the role slot Profile",
			)
		}
		if binding.Capacity < member.Capacity {
			return nil, teamDefinitionMemberBindingError(
				ErrTeamMemberBindingProfileMismatch,
				path,
				"member_binding_capacity_insufficient",
				"Member binding capacity is lower than the role slot capacity",
			)
		}
		resolved = append(resolved, TeamRunResolvedMemberBinding{
			BindingID:   binding.ID,
			MemberKey:   member.MemberKey,
			UserID:      binding.UserID,
			ProfileKey:  binding.ProfileKey,
			DisplayName: binding.DisplayName,
			Capacity:    binding.Capacity,
		})
	}
	return resolved, nil
}

func teamDefinitionMemberBindingError(cause error, path, code, message string) error {
	return &TeamDefinitionReferenceError{
		Cause: cause,
		Findings: []TeamBlueprintFinding{{
			Path:     path,
			Code:     code,
			Message:  message,
			Severity: "error",
		}},
	}
}

func teamBlueprintProfileValidationWarnings(ctx context.Context, db *sql.DB, ownerID, workspaceID string, blueprint TeamBlueprint) ([]TeamBlueprintFinding, error) {
	refs := make([]teamBlueprintProfileReferenceItem, 0, len(blueprint.Members)+1)
	refs = append(refs, teamBlueprintProfileReferenceItem{
		path: "lead_profile_ref", ref: blueprint.LeadProfileRef,
	})
	for index, member := range blueprint.Members {
		refs = append(refs, teamBlueprintProfileReferenceItem{
			path: fmt.Sprintf("members[%d].profile_ref", index), ref: member.ProfileRef,
		})
	}
	findings := make([]TeamBlueprintFinding, 0)
	for _, item := range refs {
		profile, err := loadTeamProfileByKey(ctx, db, ownerID, workspaceID, strings.TrimSpace(item.ref.ProfileKey))
		if err != nil {
			return nil, err
		}
		if profile == nil || profile.ArchivedAt != nil || profile.Status == TeamProfileStatusArchived {
			findings = append(findings, TeamBlueprintFinding{
				Path: item.path, Code: "profile_unresolved",
				Message:  "Profile reference is not currently resolvable in this owner/workspace scope",
				Severity: "warning",
			})
			continue
		}
		if item.ref.Version == 0 {
			findings = append(findings, TeamBlueprintFinding{
				Path: item.path + ".version", Code: "profile_version_unpinned",
				Message:  "Publish resolves an unpinned draft reference to the current published Profile version",
				Severity: "warning",
			})
			continue
		}
		targetVersion := item.ref.Version
		if targetVersion <= 0 || targetVersion != profile.PublishedVersion {
			findings = append(findings, TeamBlueprintFinding{
				Path: item.path + ".version", Code: "profile_version_unpublished",
				Message:  "Draft may retain this reference, but publish requires the Profile's published version",
				Severity: "warning",
			})
		}
	}
	return findings, nil
}

func teamBlueprintMemberBindingValidationWarnings(
	ctx context.Context,
	db *sql.DB,
	workspaceID string,
	blueprint TeamBlueprint,
) ([]TeamBlueprintFinding, error) {
	findings := make([]TeamBlueprintFinding, 0)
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
			findings = append(findings, TeamBlueprintFinding{
				Path: path, Code: "member_binding_unresolved",
				Message:  "Member binding is not currently resolvable in this workspace scope",
				Severity: "warning",
			})
			continue
		}
		if !binding.Enabled {
			findings = append(findings, TeamBlueprintFinding{
				Path: path, Code: "member_binding_disabled",
				Message:  "Member binding is disabled and publish will be blocked",
				Severity: "warning",
			})
			continue
		}
		if binding.ProfileKey != strings.TrimSpace(member.ProfileRef.ProfileKey) {
			findings = append(findings, TeamBlueprintFinding{
				Path: path, Code: "member_binding_profile_mismatch",
				Message:  "Member binding Profile does not match the role slot Profile",
				Severity: "warning",
			})
			continue
		}
		if binding.Capacity < member.Capacity {
			findings = append(findings, TeamBlueprintFinding{
				Path: path, Code: "member_binding_capacity_insufficient",
				Message:  "Member binding capacity is lower than the role slot capacity",
				Severity: "warning",
			})
		}
	}
	return findings, nil
}

func teamBlueprintWorkflowValidationWarnings(ctx context.Context, db *sql.DB, ownerID, workspaceID string, blueprint TeamBlueprint) ([]TeamBlueprintFinding, error) {
	if blueprint.WorkflowRef == nil {
		return nil, nil
	}
	path := "workflow_ref"
	workflow, err := loadTeamWorkflowByKey(ctx, db, ownerID, workspaceID, strings.TrimSpace(blueprint.WorkflowRef.WorkflowKey))
	if err != nil {
		return nil, err
	}
	if workflow == nil || workflow.ArchivedAt != nil || workflow.Status == TeamWorkflowStatusArchived {
		return []TeamBlueprintFinding{{
			Path: path, Code: "workflow_unresolved",
			Message:  "Workflow reference is not currently resolvable in this owner/workspace scope",
			Severity: "warning",
		}}, nil
	}
	if blueprint.WorkflowRef.Version <= 0 || workflow.PublishedVersion <= 0 ||
		blueprint.WorkflowRef.Version != workflow.PublishedVersion {
		return []TeamBlueprintFinding{{
			Path: path + ".version", Code: "workflow_version_unpublished",
			Message:  "Draft may retain this reference, but publish requires the Workflow's published version",
			Severity: "warning",
		}}, nil
	}
	version, err := loadTeamWorkflowVersion(ctx, db, ownerID, workspaceID, workflow.ID, blueprint.WorkflowRef.Version)
	if err != nil {
		if errors.Is(err, ErrTeamWorkflowVersionNotFound) {
			return []TeamBlueprintFinding{{
				Path: path + ".version", Code: "workflow_version_unresolved",
				Message:  "Referenced Workflow version does not exist",
				Severity: "warning",
			}}, nil
		}
		return nil, err
	}
	if !version.Published {
		return []TeamBlueprintFinding{{
			Path: path + ".version", Code: "workflow_version_unpublished",
			Message:  "Referenced Workflow version is not published",
			Severity: "warning",
		}}, nil
	}
	return nil, nil
}

func resolveTeamBlueprintWorkflowTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID string, blueprint *TeamBlueprint) (*TeamWorkflowResolvedReference, error) {
	if blueprint == nil || blueprint.WorkflowRef == nil {
		return nil, nil
	}
	path := "workflow_ref"
	workflow, err := loadTeamWorkflowByKeyTx(ctx, tx, ownerID, workspaceID, strings.TrimSpace(blueprint.WorkflowRef.WorkflowKey))
	if err != nil {
		return nil, err
	}
	if workflow == nil || workflow.ArchivedAt != nil || workflow.Status == TeamWorkflowStatusArchived {
		return nil, teamDefinitionWorkflowReferenceError(
			ErrTeamDefinitionWorkflowUnresolved, path, "workflow_unresolved",
			"Workflow is not available in the requested owner/workspace scope",
		)
	}
	targetVersion := blueprint.WorkflowRef.Version
	if targetVersion <= 0 || workflow.PublishedVersion <= 0 || targetVersion != workflow.PublishedVersion {
		return nil, teamDefinitionWorkflowReferenceError(
			ErrTeamWorkflowNotPublished, path+".version", "workflow_version_unpublished",
			"Workflow reference must resolve to the Workflow's published version",
		)
	}
	workflowVersion, err := loadTeamWorkflowVersionTx(ctx, tx, ownerID, workspaceID, workflow.ID, targetVersion)
	if err != nil {
		if errors.Is(err, ErrTeamWorkflowVersionNotFound) {
			return nil, teamDefinitionWorkflowReferenceError(
				ErrTeamDefinitionWorkflowUnresolved, path+".version", "workflow_version_unresolved",
				"Referenced Workflow version does not exist",
			)
		}
		return nil, err
	}
	if !workflowVersion.Published {
		return nil, teamDefinitionWorkflowReferenceError(
			ErrTeamWorkflowNotPublished, path+".version", "workflow_version_unpublished",
			"Referenced Workflow version is not published",
		)
	}
	blueprint.WorkflowRef.Version = workflowVersion.Version
	return &TeamWorkflowResolvedReference{
		Path:        path,
		WorkflowKey: workflow.WorkflowKey,
		WorkflowID:  workflow.ID,
		VersionID:   workflowVersion.ID,
		Version:     workflowVersion.Version,
		ContentHash: workflowVersion.ContentHash,
		Config:      append(json.RawMessage(nil), workflowVersion.Config...),
	}, nil
}

func teamDefinitionWorkflowReferenceError(cause error, path, code, message string) error {
	return &TeamDefinitionReferenceError{
		Cause: cause,
		Findings: []TeamBlueprintFinding{{
			Path: path, Code: code, Message: message, Severity: "error",
		}},
	}
}

func teamWorkflowReferenceJSON(reference *TeamWorkflowResolvedReference) string {
	if reference == nil {
		return "null"
	}
	raw, err := json.Marshal(reference)
	if err != nil {
		return "null"
	}
	return string(raw)
}

func loadTeamProfileByKeyTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, profileKey string) (*TeamProfile, error) {
	return loadTeamProfileFromRow(tx.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, profile_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		FROM team_profiles
		WHERE profile_key = ? AND owner_id = ? AND workspace_id = ?
	`, profileKey, ownerID, workspaceID))
}

func loadTeamDefinitionVersion(ctx context.Context, db *sql.DB, ownerID, workspaceID, definitionID string, version int64) (*TeamDefinitionVersion, error) {
	return loadTeamDefinitionVersionFromRow(db.QueryRowContext(ctx, `
		SELECT v.id, v.definition_id, v.version, v.schema_version, v.config_json,
			v.resolved_profiles_json, v.resolved_workflow_json,
			v.content_hash, v.created_by, v.created_at,
			CASE WHEN d.published_version = v.version THEN 1 ELSE 0 END
		FROM team_definition_versions v
		JOIN team_definitions d ON d.id = v.definition_id
		WHERE v.definition_id = ? AND v.owner_id = ? AND v.workspace_id = ?
			AND d.owner_id = ? AND d.workspace_id = ? AND v.version = ?
	`, definitionID, ownerID, workspaceID, ownerID, workspaceID, version))
}

func loadTeamDefinitionVersionTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, definitionID string, version int64) (*TeamDefinitionVersion, error) {
	return loadTeamDefinitionVersionFromRow(tx.QueryRowContext(ctx, `
		SELECT v.id, v.definition_id, v.version, v.schema_version, v.config_json,
			v.resolved_profiles_json, v.resolved_workflow_json,
			v.content_hash, v.created_by, v.created_at,
			CASE WHEN d.published_version = v.version THEN 1 ELSE 0 END
		FROM team_definition_versions v
		JOIN team_definitions d ON d.id = v.definition_id
		WHERE v.definition_id = ? AND v.owner_id = ? AND v.workspace_id = ?
			AND d.owner_id = ? AND d.workspace_id = ? AND v.version = ?
	`, definitionID, ownerID, workspaceID, ownerID, workspaceID, version))
}

type teamDefinitionVersionRowScanner interface {
	Scan(dest ...any) error
}

func loadTeamDefinitionVersionFromRow(row teamDefinitionVersionRowScanner) (*TeamDefinitionVersion, error) {
	var (
		version          TeamDefinitionVersion
		config           string
		resolved         string
		resolvedWorkflow string
		createdAt        string
		publishedFlag    int
	)
	if err := row.Scan(
		&version.ID, &version.DefinitionID, &version.Version, &version.SchemaVersion,
		&config, &resolved, &resolvedWorkflow, &version.ContentHash, &version.CreatedBy, &createdAt,
		&publishedFlag,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTeamDefinitionVersionNotFound
		}
		return nil, fmt.Errorf("scan Team Definition version: %w", err)
	}
	version.Config = json.RawMessage(config)
	if err := json.Unmarshal([]byte(resolved), &version.ResolvedProfiles); err != nil {
		return nil, fmt.Errorf("decode Team Definition resolved profiles: %w", err)
	}
	if version.ResolvedProfiles == nil {
		version.ResolvedProfiles = []TeamBlueprintResolvedProfileReference{}
	}
	if strings.TrimSpace(resolvedWorkflow) != "" && strings.TrimSpace(resolvedWorkflow) != "null" {
		if err := json.Unmarshal([]byte(resolvedWorkflow), &version.ResolvedWorkflow); err != nil {
			return nil, fmt.Errorf("decode Team Definition resolved Workflow: %w", err)
		}
	}
	version.CreatedAt = parseTime(createdAt)
	version.Published = publishedFlag != 0
	return &version, nil
}

var _ TeamDefinitionBlueprintStore = (*SQLiteStore)(nil)
