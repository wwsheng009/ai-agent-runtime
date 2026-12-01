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

func (s *SQLiteStore) CreateTeamProfile(ctx context.Context, request TeamProfileCreateRequest) (*TeamProfile, error) {
	ownerID, workspaceID, createdBy, config, profile, err := prepareTeamProfileWrite(request.OwnerID, request.WorkspaceID, request.CreatedBy, request.Config)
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
	created := &TeamProfile{
		ID:            newTeamProfileID(),
		OwnerID:       ownerID,
		WorkspaceID:   workspaceID,
		ProfileKey:    profile.ProfileKey,
		Name:          profile.Name,
		Description:   profile.Description,
		Status:        TeamProfileStatusDraft,
		LatestVersion: 1,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	version := newTeamProfileVersion(created, 1, config, createdBy, now)
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		if err := insertTeamProfileTx(ctx, tx, created); err != nil {
			return err
		}
		return insertTeamProfileVersionTx(ctx, tx, version)
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (s *SQLiteStore) GetTeamProfile(ctx context.Context, ownerID, workspaceID, profileID string) (*TeamProfile, error) {
	ownerID, workspaceID, profileID, err := validateTeamProfileScope(ownerID, workspaceID, profileID)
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
	return loadTeamProfile(ctx, db, ownerID, workspaceID, profileID)
}

func (s *SQLiteStore) GetTeamProfileByKey(ctx context.Context, ownerID, workspaceID, profileKey string) (*TeamProfile, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamProfileInvalid, err)
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamProfileInvalid, err)
	}
	profileKey = strings.TrimSpace(profileKey)
	if profileKey == "" || len(profileKey) > 64 || !teammateProfileKeyPattern.MatchString(profileKey) {
		return nil, fmt.Errorf("%w: profile_key is invalid", ErrTeamProfileInvalid)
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
	return loadTeamProfileByKey(ctx, db, ownerID, workspaceID, profileKey)
}

func (s *SQLiteStore) ListTeamProfiles(ctx context.Context, ownerID, workspaceID, status string, limit int) ([]TeamProfile, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamProfileInvalid, err)
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTeamProfileInvalid, err)
	}
	status, err = validateTeamProfileStatus(strings.TrimSpace(status))
	if err != nil {
		return nil, err
	}
	limit, err = validateTeamProfileLimit(limit)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return []TeamProfile{}, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}

	query := strings.Builder{}
	query.WriteString(`
		SELECT id, owner_id, workspace_id, profile_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		FROM team_profiles
		WHERE owner_id = ? AND workspace_id = ?
	`)
	args := []interface{}{ownerID, workspaceID}
	if status == "" {
		query.WriteString(" AND status <> ?")
		args = append(args, TeamProfileStatusArchived)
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
		return nil, fmt.Errorf("list Team Profiles: %w", err)
	}
	defer rows.Close()

	profiles := make([]TeamProfile, 0)
	for rows.Next() {
		profile, err := scanTeamProfile(rows)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, profile)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Team Profiles: %w", err)
	}
	return profiles, nil
}

func (s *SQLiteStore) ListTeamProfileVersions(ctx context.Context, ownerID, workspaceID, profileID string) ([]TeamProfileVersion, error) {
	ownerID, workspaceID, profileID, err := validateTeamProfileScope(ownerID, workspaceID, profileID)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return []TeamProfileVersion{}, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	profile, err := loadTeamProfile(ctx, db, ownerID, workspaceID, profileID)
	if err != nil {
		return nil, err
	}
	if profile == nil {
		return nil, ErrTeamProfileNotFound
	}
	rows, err := db.QueryContext(ctx, `
		SELECT v.id, v.profile_id, v.version, v.schema_version, v.config_json,
			v.content_hash, v.created_by, v.created_at,
			CASE WHEN p.published_version = v.version THEN 1 ELSE 0 END
		FROM team_profile_versions v
		JOIN team_profiles p ON p.id = v.profile_id
		WHERE p.id = ? AND p.owner_id = ? AND p.workspace_id = ?
		ORDER BY v.version DESC
	`, profileID, ownerID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list Team Profile versions: %w", err)
	}
	defer rows.Close()
	versions := make([]TeamProfileVersion, 0)
	for rows.Next() {
		version, err := scanTeamProfileVersion(rows)
		if err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Team Profile versions: %w", err)
	}
	return versions, nil
}

func (s *SQLiteStore) GetTeamProfileVersion(ctx context.Context, ownerID, workspaceID, profileID string, version int64) (*TeamProfileVersion, error) {
	ownerID, workspaceID, profileID, err := validateTeamProfileScope(ownerID, workspaceID, profileID)
	if err != nil {
		return nil, err
	}
	if version <= 0 {
		return nil, fmt.Errorf("%w: version must be positive", ErrTeamProfileInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, ErrTeamProfileNotFound
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	profile, err := loadTeamProfile(ctx, db, ownerID, workspaceID, profileID)
	if err != nil {
		return nil, err
	}
	if profile == nil {
		return nil, ErrTeamProfileNotFound
	}
	return loadTeamProfileVersion(ctx, db, ownerID, workspaceID, profileID, version)
}

func (s *SQLiteStore) UpdateTeamProfile(ctx context.Context, request TeamProfileUpdateRequest) (*TeamProfile, error) {
	ownerID, workspaceID, profileID, err := validateTeamProfileScope(request.OwnerID, request.WorkspaceID, request.ID)
	if err != nil {
		return nil, err
	}
	if request.ExpectedVersion <= 0 {
		return nil, fmt.Errorf("%w: expected_version must be positive", ErrTeamProfileInvalid)
	}
	createdBy, err := validateTeamProfileCreatedByOrOwner(request.CreatedBy, ownerID)
	if err != nil {
		return nil, err
	}
	config, profileConfig, err := normalizeTeamProfileConfig(request.Config)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}

	var updated *TeamProfile
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		current, err := loadTeamProfileTx(ctx, tx, ownerID, workspaceID, profileID)
		if err != nil {
			return err
		}
		if current == nil {
			return ErrTeamProfileNotFound
		}
		if current.ArchivedAt != nil {
			return ErrTeamProfileArchived
		}
		if current.LatestVersion != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamProfileVersionConflict, request.ExpectedVersion, current.LatestVersion)
		}
		if profileConfig.ProfileKey != current.ProfileKey {
			return fmt.Errorf("%w: profile_key is stable and cannot be changed", ErrTeamProfileInvalid)
		}
		now := time.Now().UTC()
		nextVersion := current.LatestVersion + 1
		version := newTeamProfileVersion(current, nextVersion, config, createdBy, now)
		if err := insertTeamProfileVersionTx(ctx, tx, version); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE team_profiles
			SET name = ?, description = ?, status = ?,
				latest_version = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND workspace_id = ? AND latest_version = ?
		`, profileConfig.Name, profileConfig.Description,
			TeamProfileStatusDraft, nextVersion, formatTime(now), profileID, ownerID,
			workspaceID, request.ExpectedVersion)
		if err != nil {
			return teamProfileDBError("update Team Profile", err)
		}
		if err := requireTeamProfileRowUpdated(result, "update Team Profile"); err != nil {
			return fmt.Errorf("%w: expected %d", ErrTeamProfileVersionConflict, request.ExpectedVersion)
		}
		updated, err = loadTeamProfileTx(ctx, tx, ownerID, workspaceID, profileID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (s *SQLiteStore) PublishTeamProfile(ctx context.Context, request TeamProfilePublishRequest) (*TeamProfile, error) {
	ownerID, workspaceID, profileID, err := validateTeamProfileScope(request.OwnerID, request.WorkspaceID, request.ID)
	if err != nil {
		return nil, err
	}
	if request.ExpectedVersion <= 0 {
		return nil, fmt.Errorf("%w: expected_version must be positive", ErrTeamProfileInvalid)
	}
	targetVersion := request.Version
	if targetVersion <= 0 {
		targetVersion = request.ExpectedVersion
	}
	if targetVersion <= 0 {
		return nil, fmt.Errorf("%w: version must be positive", ErrTeamProfileInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}

	var published *TeamProfile
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		current, err := loadTeamProfileTx(ctx, tx, ownerID, workspaceID, profileID)
		if err != nil {
			return err
		}
		if current == nil {
			return ErrTeamProfileNotFound
		}
		if current.ArchivedAt != nil {
			return ErrTeamProfileArchived
		}
		if current.LatestVersion != request.ExpectedVersion {
			return fmt.Errorf("%w: expected %d, current %d", ErrTeamProfileVersionConflict, request.ExpectedVersion, current.LatestVersion)
		}
		version, err := loadTeamProfileVersionTx(ctx, tx, ownerID, workspaceID, profileID, targetVersion)
		if err != nil {
			return err
		}
		if version == nil {
			return ErrTeamProfileVersionNotFound
		}
		now := time.Now().UTC()
		result, err := tx.ExecContext(ctx, `
			UPDATE team_profiles
			SET status = ?, published_version = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND workspace_id = ? AND latest_version = ?
		`, TeamProfileStatusPublished, targetVersion, formatTime(now), profileID, ownerID, workspaceID, request.ExpectedVersion)
		if err != nil {
			return fmt.Errorf("publish Team Profile: %w", err)
		}
		if err := requireTeamProfileRowUpdated(result, "publish Team Profile"); err != nil {
			return fmt.Errorf("%w: expected %d", ErrTeamProfileVersionConflict, request.ExpectedVersion)
		}
		published, err = loadTeamProfileTx(ctx, tx, ownerID, workspaceID, profileID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return published, nil
}

func (s *SQLiteStore) ArchiveTeamProfile(ctx context.Context, request TeamProfileArchiveRequest) error {
	ownerID, workspaceID, profileID, err := validateTeamProfileScope(request.OwnerID, request.WorkspaceID, request.ID)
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
		current, err := loadTeamProfileTx(ctx, tx, ownerID, workspaceID, profileID)
		if err != nil {
			return err
		}
		if current == nil {
			return ErrTeamProfileNotFound
		}
		if current.ArchivedAt != nil {
			return nil
		}
		now := time.Now().UTC()
		result, err := tx.ExecContext(ctx, `
			UPDATE team_profiles
			SET status = ?, archived_at = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND workspace_id = ? AND archived_at IS NULL
		`, TeamProfileStatusArchived, formatTime(now), formatTime(now), profileID, ownerID, workspaceID)
		if err != nil {
			return fmt.Errorf("archive Team Profile: %w", err)
		}
		return requireTeamProfileRowUpdated(result, "archive Team Profile")
	})
}

func (s *SQLiteStore) CloneTeamProfile(ctx context.Context, request TeamProfileCloneRequest) (*TeamProfile, error) {
	ownerID, workspaceID, profileID, err := validateTeamProfileScope(request.OwnerID, request.WorkspaceID, request.ID)
	if err != nil {
		return nil, err
	}
	createdBy, err := validateTeamProfileCreatedByOrOwner(request.CreatedBy, ownerID)
	if err != nil {
		return nil, err
	}
	if request.SourceVersion < 0 {
		return nil, fmt.Errorf("%w: source_version cannot be negative", ErrTeamProfileInvalid)
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}

	var clone *TeamProfile
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		source, err := loadTeamProfileTx(ctx, tx, ownerID, workspaceID, profileID)
		if err != nil {
			return err
		}
		if source == nil {
			return ErrTeamProfileNotFound
		}
		sourceVersion := request.SourceVersion
		if sourceVersion == 0 {
			sourceVersion = source.PublishedVersion
			if sourceVersion == 0 {
				sourceVersion = source.LatestVersion
			}
		}
		version, err := loadTeamProfileVersionTx(ctx, tx, ownerID, workspaceID, profileID, sourceVersion)
		if err != nil {
			return err
		}
		if version == nil {
			return ErrTeamProfileVersionNotFound
		}
		var profileConfig TeammateProfile
		if err := json.Unmarshal(version.Config, &profileConfig); err != nil {
			return fmt.Errorf("%w: decode source version: %v", ErrTeamProfileInvalid, err)
		}
		if request.ProfileKey = strings.TrimSpace(request.ProfileKey); request.ProfileKey != "" {
			profileConfig.ProfileKey = request.ProfileKey
		} else {
			profileConfig.ProfileKey += "-copy"
		}
		if name := strings.TrimSpace(request.Name); name != "" {
			profileConfig.Name = name
		} else {
			profileConfig.Name = defaultTeamProfileCloneName(profileConfig.Name)
		}
		if description := strings.TrimSpace(request.Description); description != "" {
			profileConfig.Description = description
		}
		var config json.RawMessage
		if strings.TrimSpace(request.ProfileKey) == "" {
			config, profileConfig, err = chooseTeamProfileCloneKey(ctx, tx, ownerID, workspaceID, profileConfig)
			if err != nil {
				return err
			}
		} else {
			raw, err := json.Marshal(profileConfig)
			if err != nil {
				return fmt.Errorf("%w: encode cloned profile: %v", ErrTeamProfileInvalid, err)
			}
			config, err = NormalizeTeammateProfileJSON(raw)
			if err != nil {
				return fmt.Errorf("%w: clone profile: %v", ErrTeamProfileInvalid, err)
			}
		}
		now := time.Now().UTC()
		clone = &TeamProfile{
			ID:            newTeamProfileID(),
			OwnerID:       ownerID,
			WorkspaceID:   workspaceID,
			ProfileKey:    profileConfig.ProfileKey,
			Name:          profileConfig.Name,
			Description:   profileConfig.Description,
			Status:        TeamProfileStatusDraft,
			LatestVersion: 1,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		cloneVersion := newTeamProfileVersion(clone, 1, config, createdBy, now)
		if err := insertTeamProfileTx(ctx, tx, clone); err != nil {
			return err
		}
		return insertTeamProfileVersionTx(ctx, tx, cloneVersion)
	})
	if err != nil {
		return nil, err
	}
	return clone, nil
}

func prepareTeamProfileWrite(ownerID, workspaceID, createdBy string, raw json.RawMessage) (string, string, string, json.RawMessage, TeammateProfile, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return "", "", "", nil, TeammateProfile{}, fmt.Errorf("%w: %v", ErrTeamProfileInvalid, err)
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return "", "", "", nil, TeammateProfile{}, fmt.Errorf("%w: %v", ErrTeamProfileInvalid, err)
	}
	createdBy, err = validateTeamProfileCreatedByOrOwner(createdBy, ownerID)
	if err != nil {
		return "", "", "", nil, TeammateProfile{}, err
	}
	config, profile, err := normalizeTeamProfileConfig(raw)
	if err != nil {
		return "", "", "", nil, TeammateProfile{}, err
	}
	return ownerID, workspaceID, createdBy, config, profile, nil
}

func validateTeamProfileCreatedByOrOwner(createdBy, ownerID string) (string, error) {
	if strings.TrimSpace(createdBy) == "" {
		return ownerID, nil
	}
	return validateTeamProfileCreatedBy(createdBy)
}

func validateTeamProfileScope(ownerID, workspaceID, profileID string) (string, string, string, error) {
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrTeamProfileInvalid, err)
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrTeamProfileInvalid, err)
	}
	profileID = strings.TrimSpace(profileID)
	if profileID == "" || len(profileID) > maxTeamResourceKeyLength {
		return "", "", "", fmt.Errorf("%w: profile_id is required and must be at most %d bytes", ErrTeamProfileInvalid, maxTeamResourceKeyLength)
	}
	return ownerID, workspaceID, profileID, nil
}

func newTeamProfileID() string {
	return "tprof_" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

func newTeamProfileVersion(profile *TeamProfile, version int64, config json.RawMessage, createdBy string, createdAt time.Time) TeamProfileVersion {
	return TeamProfileVersion{
		ID:            "tprofv_" + strings.ReplaceAll(uuid.NewString(), "-", ""),
		ProfileID:     profile.ID,
		Version:       version,
		SchemaVersion: TeammateProfileSchemaVersion,
		Config:        append(json.RawMessage(nil), config...),
		ContentHash:   digestTeamResource(config),
		CreatedBy:     createdBy,
		CreatedAt:     createdAt,
		Published:     profile.PublishedVersion == version,
	}
}

func insertTeamProfileTx(ctx context.Context, tx *sql.Tx, profile *TeamProfile) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO team_profiles (
			id, owner_id, workspace_id, profile_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?)
	`, profile.ID, profile.OwnerID, profile.WorkspaceID, profile.ProfileKey, profile.Name,
		profile.Description, profile.Status, profile.LatestVersion,
		formatTime(profile.CreatedAt), formatTime(profile.UpdatedAt))
	if err != nil {
		return teamProfileDBError("insert Team Profile", err)
	}
	return nil
}

func insertTeamProfileVersionTx(ctx context.Context, tx *sql.Tx, version TeamProfileVersion) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO team_profile_versions (
			id, profile_id, version, schema_version, config_json, content_hash,
			created_by, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, version.ID, version.ProfileID, version.Version, version.SchemaVersion,
		string(version.Config), version.ContentHash, version.CreatedBy,
		formatTime(version.CreatedAt))
	if err != nil {
		return teamProfileDBError("insert Team Profile version", err)
	}
	return nil
}

func requireTeamProfileRowUpdated(result sql.Result, operation string) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count %s rows: %w", operation, err)
	}
	if affected != 1 {
		return fmt.Errorf("%s affected %d rows, expected one", operation, affected)
	}
	return nil
}

func loadTeamProfile(ctx context.Context, db *sql.DB, ownerID, workspaceID, profileID string) (*TeamProfile, error) {
	return loadTeamProfileFromRow(db.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, profile_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		FROM team_profiles
		WHERE id = ? AND owner_id = ? AND workspace_id = ?
	`, profileID, ownerID, workspaceID))
}

func loadTeamProfileByKey(ctx context.Context, db *sql.DB, ownerID, workspaceID, profileKey string) (*TeamProfile, error) {
	return loadTeamProfileFromRow(db.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, profile_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		FROM team_profiles
		WHERE profile_key = ? AND owner_id = ? AND workspace_id = ?
	`, profileKey, ownerID, workspaceID))
}

func loadTeamProfileTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, profileID string) (*TeamProfile, error) {
	return loadTeamProfileFromRow(tx.QueryRowContext(ctx, `
		SELECT id, owner_id, workspace_id, profile_key, name, description, status,
			latest_version, published_version, archived_at, created_at, updated_at
		FROM team_profiles
		WHERE id = ? AND owner_id = ? AND workspace_id = ?
	`, profileID, ownerID, workspaceID))
}

type teamProfileRowScanner interface {
	Scan(dest ...any) error
}

func loadTeamProfileFromRow(row teamProfileRowScanner) (*TeamProfile, error) {
	profile, err := scanTeamProfile(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &profile, nil
}

func scanTeamProfile(row teamProfileRowScanner) (TeamProfile, error) {
	var (
		profile          TeamProfile
		publishedVersion sql.NullInt64
		archivedAtRaw    sql.NullString
		createdAtRaw     string
		updatedAtRaw     string
	)
	if err := row.Scan(
		&profile.ID, &profile.OwnerID, &profile.WorkspaceID, &profile.ProfileKey,
		&profile.Name, &profile.Description, &profile.Status,
		&profile.LatestVersion, &publishedVersion, &archivedAtRaw,
		&createdAtRaw, &updatedAtRaw,
	); err != nil {
		return TeamProfile{}, fmt.Errorf("scan Team Profile: %w", err)
	}
	if publishedVersion.Valid {
		profile.PublishedVersion = publishedVersion.Int64
	}
	if archivedAtRaw.Valid && strings.TrimSpace(archivedAtRaw.String) != "" {
		archivedAt := parseTime(archivedAtRaw.String)
		profile.ArchivedAt = &archivedAt
	}
	profile.CreatedAt = parseTime(createdAtRaw)
	profile.UpdatedAt = parseTime(updatedAtRaw)
	return profile, nil
}

func loadTeamProfileVersion(ctx context.Context, db *sql.DB, ownerID, workspaceID, profileID string, version int64) (*TeamProfileVersion, error) {
	return loadTeamProfileVersionFromRow(db.QueryRowContext(ctx, `
		SELECT v.id, v.profile_id, v.version, v.schema_version, v.config_json,
			v.content_hash, v.created_by, v.created_at,
			CASE WHEN p.published_version = v.version THEN 1 ELSE 0 END
		FROM team_profile_versions v
		JOIN team_profiles p ON p.id = v.profile_id
		WHERE p.id = ? AND p.owner_id = ? AND p.workspace_id = ? AND v.version = ?
	`, profileID, ownerID, workspaceID, version))
}

func loadTeamProfileVersionTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID, profileID string, version int64) (*TeamProfileVersion, error) {
	return loadTeamProfileVersionFromRow(tx.QueryRowContext(ctx, `
		SELECT v.id, v.profile_id, v.version, v.schema_version, v.config_json,
			v.content_hash, v.created_by, v.created_at,
			CASE WHEN p.published_version = v.version THEN 1 ELSE 0 END
		FROM team_profile_versions v
		JOIN team_profiles p ON p.id = v.profile_id
		WHERE p.id = ? AND p.owner_id = ? AND p.workspace_id = ? AND v.version = ?
	`, profileID, ownerID, workspaceID, version))
}

type teamProfileVersionRowScanner interface {
	Scan(dest ...any) error
}

func loadTeamProfileVersionFromRow(row teamProfileVersionRowScanner) (*TeamProfileVersion, error) {
	version, err := scanTeamProfileVersion(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTeamProfileVersionNotFound
		}
		return nil, err
	}
	return &version, nil
}

func scanTeamProfileVersion(row teamProfileVersionRowScanner) (TeamProfileVersion, error) {
	var (
		version   TeamProfileVersion
		config    string
		createdAt string
		published int
	)
	if err := row.Scan(
		&version.ID, &version.ProfileID, &version.Version, &version.SchemaVersion,
		&config, &version.ContentHash, &version.CreatedBy, &createdAt, &published,
	); err != nil {
		return TeamProfileVersion{}, fmt.Errorf("scan Team Profile version: %w", err)
	}
	version.Config = json.RawMessage(config)
	version.CreatedAt = parseTime(createdAt)
	version.Published = published != 0
	return version, nil
}

func chooseTeamProfileCloneKey(ctx context.Context, tx *sql.Tx, ownerID, workspaceID string, profile TeammateProfile) (json.RawMessage, TeammateProfile, error) {
	base := strings.TrimSuffix(profile.ProfileKey, "-copy")
	for attempt := 1; attempt <= 1000; attempt++ {
		suffix := "-copy"
		if attempt > 1 {
			suffix = fmt.Sprintf("-copy-%d", attempt)
		}
		candidateBase := base
		if len(candidateBase)+len(suffix) > 64 {
			candidateBase = candidateBase[:64-len(suffix)]
		}
		candidate := candidateBase + suffix
		var exists int
		err := tx.QueryRowContext(ctx, `
			SELECT 1 FROM team_profiles
			WHERE owner_id = ? AND workspace_id = ? AND profile_key = ?
			LIMIT 1
		`, ownerID, workspaceID, candidate).Scan(&exists)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, TeammateProfile{}, fmt.Errorf("check cloned Team Profile key: %w", err)
		}
		profile.ProfileKey = candidate
		raw, err := json.Marshal(profile)
		if err != nil {
			return nil, TeammateProfile{}, fmt.Errorf("%w: encode cloned profile key: %v", ErrTeamProfileInvalid, err)
		}
		normalized, err := NormalizeTeammateProfileJSON(raw)
		if err != nil {
			return nil, TeammateProfile{}, fmt.Errorf("%w: normalize cloned profile key: %v", ErrTeamProfileInvalid, err)
		}
		return normalized, profile, nil
	}
	return nil, TeammateProfile{}, fmt.Errorf("%w: could not allocate a clone profile key", ErrTeamProfileKeyConflict)
}

func defaultTeamProfileCloneName(name string) string {
	const suffix = " Copy"
	const maxNameRunes = 128
	runes := []rune(name)
	maxBaseRunes := maxNameRunes - len([]rune(suffix))
	if len(runes) > maxBaseRunes {
		runes = runes[:maxBaseRunes]
	}
	return string(runes) + suffix
}

func teamProfileDBError(operation string, err error) error {
	if err == nil {
		return nil
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "unique constraint failed") &&
		strings.Contains(lower, "team_profiles") &&
		strings.Contains(lower, "profile_key") {
		return ErrTeamProfileKeyConflict
	}
	return fmt.Errorf("%s: %w", operation, err)
}

var _ TeamProfileRegistry = (*SQLiteStore)(nil)
