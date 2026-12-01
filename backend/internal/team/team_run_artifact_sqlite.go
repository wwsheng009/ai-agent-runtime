package team

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

type teamRunArtifactQueryer interface {
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}

type teamRunArtifactRowScanner interface {
	Scan(dest ...interface{}) error
}

type teamRunArtifactSweepCandidate struct {
	id    string
	runID string
	bytes int64
}

func normalizeTeamRunArtifactStoreConfig(cfg StoreConfig, storePath string) StoreConfig {
	cfg.ArtifactRoot = strings.TrimSpace(cfg.ArtifactRoot)
	if cfg.ArtifactRoot == "" && strings.TrimSpace(storePath) != "" {
		cfg.ArtifactRoot = filepath.Join(filepath.Dir(storePath), "team-artifacts")
	}
	if cfg.ArtifactRoot != "" {
		cfg.ArtifactRoot = filepath.Clean(cfg.ArtifactRoot)
	}
	if cfg.ArtifactMaxBytes <= 0 {
		cfg.ArtifactMaxBytes = TeamRunArtifactDefaultMaxBytes
	}
	if cfg.ArtifactMaxRunBytes <= 0 {
		cfg.ArtifactMaxRunBytes = TeamRunArtifactDefaultMaxRunBytes
	}
	if cfg.ArtifactStandardRetention <= 0 {
		cfg.ArtifactStandardRetention = TeamRunArtifactDefaultStandardRetention
	}
	if cfg.ArtifactEphemeralRetention <= 0 {
		cfg.ArtifactEphemeralRetention = TeamRunArtifactDefaultEphemeralRetention
	}
	return cfg
}

// TeamRunArtifactPolicy returns the effective limits and retention windows.
func (s *SQLiteStore) TeamRunArtifactPolicy() TeamRunArtifactPolicy {
	if s == nil {
		return TeamRunArtifactPolicy{}
	}
	return TeamRunArtifactPolicy{
		Enabled:                   strings.TrimSpace(s.cfg.ArtifactRoot) != "",
		MaxFileBytes:              s.cfg.ArtifactMaxBytes,
		MaxRunBytes:               s.cfg.ArtifactMaxRunBytes,
		StandardRetentionSeconds:  int64(s.cfg.ArtifactStandardRetention / time.Second),
		EphemeralRetentionSeconds: int64(s.cfg.ArtifactEphemeralRetention / time.Second),
	}
}

// TeamRunArtifactStorageEnabled reports whether this store has a content root.
func (s *SQLiteStore) TeamRunArtifactStorageEnabled() bool {
	if s == nil {
		return false
	}
	return strings.TrimSpace(s.cfg.ArtifactRoot) != ""
}

func normalizeTeamRunArtifactListLimit(limit int) int {
	if limit <= 0 {
		return TeamRunArtifactDefaultListLimit
	}
	if limit > TeamRunArtifactMaxListLimit {
		return TeamRunArtifactMaxListLimit
	}
	return limit
}

func normalizeTeamRunArtifactPruneLimit(limit int) int {
	if limit <= 0 {
		return TeamRunArtifactDefaultPruneLimit
	}
	if limit > TeamRunArtifactMaxPruneLimit {
		return TeamRunArtifactMaxPruneLimit
	}
	return limit
}

func normalizeTeamRunArtifactRetentionClass(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", TeamRunArtifactRetentionStandard:
		return TeamRunArtifactRetentionStandard, nil
	case TeamRunArtifactRetentionEphemeral:
		return TeamRunArtifactRetentionEphemeral, nil
	case TeamRunArtifactRetentionPermanent:
		return TeamRunArtifactRetentionPermanent, nil
	default:
		return "", fmt.Errorf("%w: retention_class must be ephemeral, standard, or permanent", ErrTeamRunArtifactInvalid)
	}
}

func normalizeTeamRunArtifactName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("%w: name is required", ErrTeamRunArtifactInvalid)
	}
	if len(name) > 255 {
		return "", fmt.Errorf("%w: name must be at most 255 bytes", ErrTeamRunArtifactInvalid)
	}
	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("%w: name must be a single file name without path separators", ErrTeamRunArtifactInvalid)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: name contains control characters", ErrTeamRunArtifactInvalid)
		}
	}
	return name, nil
}

func normalizeTeamRunArtifactMediaType(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "application/octet-stream", nil
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil || strings.TrimSpace(mediaType) == "" {
		return "", fmt.Errorf("%w: media_type is invalid", ErrTeamRunArtifactInvalid)
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if len(mediaType) > 255 {
		return "", fmt.Errorf("%w: media_type is too long", ErrTeamRunArtifactInvalid)
	}
	return mediaType, nil
}

func validateTeamRunArtifactOptionalTaskID(raw string) (string, error) {
	taskID := strings.TrimSpace(raw)
	if taskID == "" {
		return "", nil
	}
	if len(taskID) > 256 {
		return "", fmt.Errorf("%w: task_id is too long", ErrTeamRunArtifactInvalid)
	}
	for _, r := range taskID {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: task_id contains control characters", ErrTeamRunArtifactInvalid)
		}
	}
	return taskID, nil
}

func validTeamRunArtifactPathSegment(value string) bool {
	if value == "" || value == "." || value == ".." || len(value) > 160 {
		return false
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

func teamRunArtifactFilePath(root, runID, artifactID string) (string, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return "", ErrTeamRunArtifactStorageUnavailable
	}
	if !validTeamRunArtifactPathSegment(runID) || !validTeamRunArtifactPathSegment(artifactID) {
		return "", ErrTeamRunArtifactStorageKeyInvalid
	}
	root = filepath.Clean(root)
	target := filepath.Join(root, "team-runs", runID, artifactID)
	relative, err := filepath.Rel(root, target)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) || filepath.IsAbs(relative) {
		return "", ErrTeamRunArtifactStorageKeyInvalid
	}
	return target, nil
}

func expectedTeamRunArtifactStorageKey(runID, artifactID string) string {
	return filepath.ToSlash(filepath.Join("team-runs", runID, artifactID))
}

func normalizeTeamRunArtifactCreateRequest(request TeamRunArtifactCreateRequest) (TeamRunArtifactCreateRequest, error) {
	ownerID, err := validateTeamResourceOwner(request.OwnerID)
	if err != nil {
		return TeamRunArtifactCreateRequest{}, err
	}
	workspaceID, err := validateTeamResourceWorkspace(request.WorkspaceID)
	if err != nil {
		return TeamRunArtifactCreateRequest{}, err
	}
	runID := strings.TrimSpace(request.RunID)
	if !validTeamRunArtifactPathSegment(runID) {
		return TeamRunArtifactCreateRequest{}, fmt.Errorf("%w: run_id is invalid", ErrTeamRunArtifactInvalid)
	}
	taskID, err := validateTeamRunArtifactOptionalTaskID(request.TaskID)
	if err != nil {
		return TeamRunArtifactCreateRequest{}, err
	}
	name, err := normalizeTeamRunArtifactName(request.Name)
	if err != nil {
		return TeamRunArtifactCreateRequest{}, err
	}
	mediaType, err := normalizeTeamRunArtifactMediaType(request.MediaType)
	if err != nil {
		return TeamRunArtifactCreateRequest{}, err
	}
	retentionClass, err := normalizeTeamRunArtifactRetentionClass(request.RetentionClass)
	if err != nil {
		return TeamRunArtifactCreateRequest{}, err
	}
	idempotencyKey := strings.TrimSpace(request.IdempotencyKey)
	if idempotencyKey == "" {
		return TeamRunArtifactCreateRequest{}, fmt.Errorf("%w: idempotency key is required", ErrTeamRunArtifactInvalid)
	}
	if len(idempotencyKey) > 512 {
		return TeamRunArtifactCreateRequest{}, fmt.Errorf("%w: idempotency key is too long", ErrTeamRunArtifactInvalid)
	}
	createdBy := strings.TrimSpace(request.CreatedBy)
	if createdBy == "" {
		createdBy = ownerID
	}
	if len(createdBy) > maxTeamResourceOwnerIDLength {
		return TeamRunArtifactCreateRequest{}, fmt.Errorf("%w: created_by is too long", ErrTeamRunArtifactInvalid)
	}
	return TeamRunArtifactCreateRequest{
		OwnerID:        ownerID,
		WorkspaceID:    workspaceID,
		RunID:          runID,
		TaskID:         taskID,
		Name:           name,
		MediaType:      mediaType,
		RetentionClass: retentionClass,
		IdempotencyKey: idempotencyKey,
		CreatedBy:      createdBy,
	}, nil
}

func teamRunArtifactIdempotencyHash(ownerID, runID, key string) string {
	return digestTeamResource([]byte("team_run_artifact\x00" + ownerID + "\x00" + runID + "\x00" + strings.TrimSpace(key)))
}

func teamRunArtifactRequestDigest(request TeamRunArtifactCreateRequest, bytes int64, sha256Hex string) (string, error) {
	raw, err := json.Marshal(struct {
		Name           string `json:"name"`
		MediaType      string `json:"media_type"`
		TaskID         string `json:"task_id"`
		RetentionClass string `json:"retention_class"`
		Bytes          int64  `json:"bytes"`
		SHA256         string `json:"sha256"`
		CreatedBy      string `json:"created_by"`
	}{
		Name:           request.Name,
		MediaType:      request.MediaType,
		TaskID:         request.TaskID,
		RetentionClass: request.RetentionClass,
		Bytes:          bytes,
		SHA256:         sha256Hex,
		CreatedBy:      request.CreatedBy,
	})
	if err != nil {
		return "", err
	}
	return digestTeamResource(raw), nil
}

func (s *SQLiteStore) teamRunArtifactRetentionUntil(retentionClass string, now time.Time) *time.Time {
	switch retentionClass {
	case TeamRunArtifactRetentionPermanent:
		return nil
	case TeamRunArtifactRetentionEphemeral:
		value := now.Add(s.cfg.ArtifactEphemeralRetention)
		return &value
	default:
		value := now.Add(s.cfg.ArtifactStandardRetention)
		return &value
	}
}

func loadTeamRunArtifactRow(scanner teamRunArtifactRowScanner) (*TeamRunArtifact, error) {
	var (
		artifact       TeamRunArtifact
		retentionUntil sql.NullString
		deletedAt      sql.NullString
		createdAt      string
	)
	if err := scanner.Scan(
		&artifact.ID,
		&artifact.RunID,
		&artifact.TaskID,
		&artifact.Name,
		&artifact.MediaType,
		&artifact.Bytes,
		&artifact.SHA256,
		&artifact.StorageKey,
		&artifact.RetentionClass,
		&retentionUntil,
		&artifact.Visibility,
		&artifact.CreatedBy,
		&createdAt,
		&deletedAt,
		&artifact.IdempotencyKeyHash,
		&artifact.RequestDigest,
	); err != nil {
		return nil, err
	}
	artifact.CreatedAt = parseTime(createdAt)
	if retentionUntil.Valid && strings.TrimSpace(retentionUntil.String) != "" {
		value := parseTime(retentionUntil.String)
		artifact.RetentionUntil = &value
	}
	if deletedAt.Valid && strings.TrimSpace(deletedAt.String) != "" {
		value := parseTime(deletedAt.String)
		artifact.DeletedAt = &value
	}
	if !validTeamRunArtifactPathSegment(artifact.ID) || !validTeamRunArtifactPathSegment(artifact.RunID) {
		return nil, ErrTeamRunArtifactStorageKeyInvalid
	}
	if strings.TrimSpace(artifact.StorageKey) != expectedTeamRunArtifactStorageKey(artifact.RunID, artifact.ID) {
		return nil, ErrTeamRunArtifactStorageKeyInvalid
	}
	return &artifact, nil
}

const teamRunArtifactSelectColumns = `
	id, run_id, COALESCE(task_id, ''), name, media_type, bytes, sha256,
	storage_key, retention_class, retention_until, visibility, created_by,
	created_at, deleted_at, idempotency_key_hash, request_digest
`

func teamRunArtifactExpired(artifact *TeamRunArtifact, run *TeamRun, now time.Time) bool {
	if artifact == nil || artifact.RetentionUntil == nil || run == nil || run.TerminalAt == nil {
		return false
	}
	return !artifact.RetentionUntil.After(now)
}

func decorateTeamRunArtifact(artifact *TeamRunArtifact, run *TeamRun, now time.Time) {
	if artifact == nil {
		return
	}
	artifact.Expired = artifact.DeletedAt == nil && teamRunArtifactExpired(artifact, run, now)
	artifact.Downloadable = artifact.DeletedAt == nil && !artifact.Expired
}

func (s *SQLiteStore) validateTeamRunArtifactTask(ctx context.Context, queryer teamRunArtifactQueryer, run *TeamRun, taskID string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil
	}
	if run == nil || strings.TrimSpace(run.LegacyTeamID) == "" {
		return fmt.Errorf("%w: task_id is not available before Start", ErrTeamRunArtifactInvalid)
	}
	var exists int
	err := queryer.QueryRowContext(ctx, `
		SELECT 1 FROM agent_control_task_records
		WHERE workflow = ? AND task_id = ? AND team_id = ?
		LIMIT 1
	`, agentcontrol.WorkflowSpawnTeam, taskID, run.LegacyTeamID).Scan(&exists)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: task_id does not belong to this Run", ErrTeamRunArtifactInvalid)
		}
		return fmt.Errorf("validate Team Run artifact task: %w", err)
	}
	return nil
}

func loadTeamRunArtifactByID(ctx context.Context, queryer teamRunArtifactQueryer, runID, artifactID string) (*TeamRunArtifact, error) {
	artifact, err := loadTeamRunArtifactRow(queryer.QueryRowContext(ctx, `
		SELECT `+teamRunArtifactSelectColumns+`
		FROM team_run_artifacts
		WHERE run_id = ? AND id = ?
	`, runID, artifactID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTeamRunArtifactNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load Team Run artifact: %w", err)
	}
	return artifact, nil
}

func loadTeamRunArtifactByIdempotencyTx(ctx context.Context, tx *sql.Tx, runID, keyHash string) (*TeamRunArtifact, error) {
	artifact, err := loadTeamRunArtifactRow(tx.QueryRowContext(ctx, `
		SELECT `+teamRunArtifactSelectColumns+`
		FROM team_run_artifacts
		WHERE run_id = ? AND idempotency_key_hash = ?
	`, runID, keyHash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load idempotent Team Run artifact: %w", err)
	}
	return artifact, nil
}

// CreateTeamRunArtifact streams one file into the Run's content directory,
// computes its SHA-256, and commits metadata only after the content is safely
// renamed into place. The bool result is true for a newly created artifact and
// false for an idempotent replay.
func (s *SQLiteStore) CreateTeamRunArtifact(ctx context.Context, request TeamRunArtifactCreateRequest, content io.Reader) (*TeamRunArtifact, bool, error) {
	if s == nil {
		return nil, false, fmt.Errorf("team store is not initialized")
	}
	if !s.TeamRunArtifactStorageEnabled() {
		return nil, false, ErrTeamRunArtifactStorageUnavailable
	}
	request, err := normalizeTeamRunArtifactCreateRequest(request)
	if err != nil {
		return nil, false, err
	}
	if content == nil {
		return nil, false, fmt.Errorf("%w: content is required", ErrTeamRunArtifactInvalid)
	}
	if err := s.ensure(); err != nil {
		return nil, false, err
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, false, err
	}
	run, err := loadTeamRun(ctx, db, request.OwnerID, request.RunID)
	if err != nil {
		return nil, false, err
	}
	if run == nil || run.WorkspaceID != request.WorkspaceID {
		return nil, false, ErrTeamRunNotFound
	}
	if err := s.validateTeamRunArtifactTask(ctx, db, run, request.TaskID); err != nil {
		return nil, false, err
	}

	// Retention cleanup is best-effort and bounded so an upload never becomes a
	// denial-of-service sweep. Prune failures do not hide a successful upload.
	_, _ = s.sweepExpiredTeamRunArtifacts(ctx, request.OwnerID, request.WorkspaceID, run.ID, TeamRunArtifactDefaultPruneLimit, time.Now().UTC())

	runDir, err := teamRunArtifactRunDir(s.cfg.ArtifactRoot, request.RunID)
	if err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return nil, false, fmt.Errorf("%w: create artifact directory: %v", ErrTeamRunArtifactStorageUnavailable, err)
	}
	artifactID := "tart_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	tempFile, err := os.CreateTemp(runDir, ".upload-"+artifactID+"-*")
	if err != nil {
		return nil, false, fmt.Errorf("%w: create temporary artifact: %v", ErrTeamRunArtifactStorageUnavailable, err)
	}
	tempPath := tempFile.Name()
	defer func() {
		if tempPath != "" {
			_ = os.Remove(tempPath)
		}
	}()

	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tempFile, hasher), io.LimitReader(content, s.cfg.ArtifactMaxBytes+1))
	if copyErr != nil {
		_ = tempFile.Close()
		return nil, false, fmt.Errorf("%w: stream artifact: %v", ErrTeamRunArtifactStorageUnavailable, copyErr)
	}
	if written > s.cfg.ArtifactMaxBytes {
		_ = tempFile.Close()
		return nil, false, fmt.Errorf("%w: limit is %d bytes", ErrTeamRunArtifactTooLarge, s.cfg.ArtifactMaxBytes)
	}
	if err := tempFile.Sync(); err != nil {
		_ = tempFile.Close()
		return nil, false, fmt.Errorf("%w: sync temporary artifact: %v", ErrTeamRunArtifactStorageUnavailable, err)
	}
	if err := tempFile.Close(); err != nil {
		return nil, false, fmt.Errorf("%w: close temporary artifact: %v", ErrTeamRunArtifactStorageUnavailable, err)
	}

	now := time.Now().UTC()
	sha256Hex := hex.EncodeToString(hasher.Sum(nil))
	requestDigest, err := teamRunArtifactRequestDigest(request, written, sha256Hex)
	if err != nil {
		return nil, false, err
	}
	keyHash := teamRunArtifactIdempotencyHash(request.OwnerID, request.RunID, request.IdempotencyKey)
	retentionUntil := s.teamRunArtifactRetentionUntil(request.RetentionClass, now)
	storageKey := expectedTeamRunArtifactStorageKey(request.RunID, artifactID)
	finalPath, err := teamRunArtifactFilePath(s.cfg.ArtifactRoot, request.RunID, artifactID)
	if err != nil {
		return nil, false, err
	}

	var (
		artifact  *TeamRunArtifact
		created   bool
		finalized bool
	)
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		currentRun, err := loadTeamRunTx(ctx, tx, request.OwnerID, request.RunID)
		if err != nil {
			return err
		}
		if currentRun == nil || currentRun.WorkspaceID != request.WorkspaceID {
			return ErrTeamRunNotFound
		}
		if err := s.validateTeamRunArtifactTask(ctx, tx, currentRun, request.TaskID); err != nil {
			return err
		}
		existing, err := loadTeamRunArtifactByIdempotencyTx(ctx, tx, request.RunID, keyHash)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.RequestDigest != requestDigest {
				return ErrTeamRunArtifactIdempotencyConflict
			}
			if existing.DeletedAt != nil {
				return ErrTeamRunArtifactDeleted
			}
			decorateTeamRunArtifact(existing, currentRun, now)
			artifact = existing
			created = false
			return nil
		}

		var usedBytes int64
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(bytes), 0)
			FROM team_run_artifacts
			WHERE run_id = ? AND deleted_at IS NULL
		`, request.RunID).Scan(&usedBytes); err != nil {
			return fmt.Errorf("load Team Run artifact usage: %w", err)
		}
		if usedBytes+written > s.cfg.ArtifactMaxRunBytes {
			return fmt.Errorf("%w: limit is %d bytes", ErrTeamRunArtifactQuotaExceeded, s.cfg.ArtifactMaxRunBytes)
		}
		if err := os.Rename(tempPath, finalPath); err != nil {
			return fmt.Errorf("%w: finalize artifact content: %v", ErrTeamRunArtifactStorageUnavailable, err)
		}
		finalized = true
		tempPath = ""

		var retentionRaw interface{}
		if retentionUntil != nil {
			retentionRaw = formatTime(*retentionUntil)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO team_run_artifacts (
				id, run_id, task_id, name, media_type, bytes, sha256, storage_key,
				retention_class, retention_until, visibility, created_by,
				idempotency_key_hash, request_digest, created_at, deleted_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
		`, artifactID, request.RunID, request.TaskID, request.Name, request.MediaType,
			written, sha256Hex, storageKey, request.RetentionClass, retentionRaw,
			TeamRunArtifactVisibilityRunOwner, request.CreatedBy, keyHash, requestDigest,
			formatTime(now)); err != nil {
			return fmt.Errorf("insert Team Run artifact: %w", err)
		}
		artifact = &TeamRunArtifact{
			ID:                 artifactID,
			RunID:              request.RunID,
			TaskID:             request.TaskID,
			Name:               request.Name,
			MediaType:          request.MediaType,
			Bytes:              written,
			SHA256:             sha256Hex,
			RetentionClass:     request.RetentionClass,
			RetentionUntil:     retentionUntil,
			Visibility:         TeamRunArtifactVisibilityRunOwner,
			CreatedBy:          request.CreatedBy,
			CreatedAt:          now,
			StorageKey:         storageKey,
			IdempotencyKeyHash: keyHash,
			RequestDigest:      requestDigest,
		}
		decorateTeamRunArtifact(artifact, currentRun, now)
		created = true
		return nil
	})
	if err != nil {
		if finalized {
			_ = os.Remove(finalPath)
		}
		return nil, false, err
	}
	return artifact, created, nil
}

func teamRunArtifactRunDir(root, runID string) (string, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return "", ErrTeamRunArtifactStorageUnavailable
	}
	if !validTeamRunArtifactPathSegment(runID) {
		return "", ErrTeamRunArtifactStorageKeyInvalid
	}
	root = filepath.Clean(root)
	runDir := filepath.Join(root, "team-runs", runID)
	relative, err := filepath.Rel(root, runDir)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) || filepath.IsAbs(relative) {
		return "", ErrTeamRunArtifactStorageKeyInvalid
	}
	return runDir, nil
}

// ListTeamRunArtifacts returns active metadata newest-first. Expired rows on a
// terminal Run are tombstoned by a bounded sweep before the read. Expired rows
// on a non-terminal Run remain downloadable so active evidence is preserved.
func (s *SQLiteStore) ListTeamRunArtifacts(ctx context.Context, ownerID, workspaceID, runID string, limit int) ([]TeamRunArtifact, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if !s.TeamRunArtifactStorageEnabled() {
		return nil, ErrTeamRunArtifactStorageUnavailable
	}
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	runID = strings.TrimSpace(runID)
	if !validTeamRunArtifactPathSegment(runID) {
		return nil, ErrTeamRunNotFound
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
	run, err := loadTeamRun(ctx, db, ownerID, runID)
	if err != nil {
		return nil, err
	}
	if run == nil || run.WorkspaceID != workspaceID {
		return nil, ErrTeamRunNotFound
	}
	now := time.Now().UTC()
	_, _ = s.sweepExpiredTeamRunArtifacts(ctx, ownerID, workspaceID, run.ID, TeamRunArtifactDefaultPruneLimit, now)

	rows, err := db.QueryContext(ctx, `
		SELECT `+teamRunArtifactSelectColumns+`
		FROM team_run_artifacts
		WHERE run_id = ? AND deleted_at IS NULL
		ORDER BY created_at DESC, id DESC
		LIMIT ?
	`, run.ID, normalizeTeamRunArtifactListLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("list Team Run artifacts: %w", err)
	}
	defer rows.Close()
	artifacts := make([]TeamRunArtifact, 0)
	for rows.Next() {
		artifact, err := loadTeamRunArtifactRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan Team Run artifact: %w", err)
		}
		decorateTeamRunArtifact(artifact, run, now)
		artifacts = append(artifacts, *artifact)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Team Run artifacts: %w", err)
	}
	return artifacts, nil
}

// GetTeamRunArtifact returns active metadata for one artifact.
func (s *SQLiteStore) GetTeamRunArtifact(ctx context.Context, ownerID, workspaceID, runID, artifactID string) (*TeamRunArtifact, error) {
	artifact, _, err := s.loadTeamRunArtifactScoped(ctx, ownerID, workspaceID, runID, artifactID)
	if err != nil {
		return nil, err
	}
	if artifact.DeletedAt != nil {
		return nil, ErrTeamRunArtifactDeleted
	}
	return artifact, nil
}

func (s *SQLiteStore) loadTeamRunArtifactScoped(ctx context.Context, ownerID, workspaceID, runID, artifactID string) (*TeamRunArtifact, *TeamRun, error) {
	if s == nil {
		return nil, nil, fmt.Errorf("team store is not initialized")
	}
	if !s.TeamRunArtifactStorageEnabled() {
		return nil, nil, ErrTeamRunArtifactStorageUnavailable
	}
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, nil, err
	}
	runID = strings.TrimSpace(runID)
	artifactID = strings.TrimSpace(artifactID)
	if !validTeamRunArtifactPathSegment(runID) || !validTeamRunArtifactPathSegment(artifactID) {
		return nil, nil, ErrTeamRunArtifactNotFound
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, nil, err
	} else if skip {
		return nil, nil, ErrTeamRunArtifactNotFound
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, nil, err
	}
	run, err := loadTeamRun(ctx, db, ownerID, runID)
	if err != nil {
		return nil, nil, err
	}
	if run == nil || run.WorkspaceID != workspaceID {
		return nil, nil, ErrTeamRunNotFound
	}
	artifact, err := loadTeamRunArtifactByID(ctx, db, run.ID, artifactID)
	if err != nil {
		return nil, nil, err
	}
	decorateTeamRunArtifact(artifact, run, time.Now().UTC())
	return artifact, run, nil
}

// OpenTeamRunArtifact revalidates scope, tombstone, and retention before
// opening the content file. The caller owns the returned reader.
func (s *SQLiteStore) OpenTeamRunArtifact(ctx context.Context, ownerID, workspaceID, runID, artifactID string) (*TeamRunArtifact, io.ReadCloser, error) {
	artifact, _, err := s.loadTeamRunArtifactScoped(ctx, ownerID, workspaceID, runID, artifactID)
	if err != nil {
		return nil, nil, err
	}
	if artifact.DeletedAt != nil {
		return nil, nil, ErrTeamRunArtifactDeleted
	}
	if artifact.Expired {
		return nil, nil, ErrTeamRunArtifactExpired
	}
	path, err := teamRunArtifactFilePath(s.cfg.ArtifactRoot, artifact.RunID, artifact.ID)
	if err != nil {
		return nil, nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, ErrTeamRunArtifactContentUnavailable
		}
		return nil, nil, fmt.Errorf("%w: open content: %v", ErrTeamRunArtifactStorageUnavailable, err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("%w: stat content: %v", ErrTeamRunArtifactStorageUnavailable, err)
	}
	if !info.Mode().IsRegular() || info.Size() != artifact.Bytes {
		_ = file.Close()
		return nil, nil, ErrTeamRunArtifactIntegrityFailed
	}
	return artifact, file, nil
}

// DeleteTeamRunArtifact writes a tombstone and then removes content. A replay
// against an already tombstoned artifact is idempotent.
func (s *SQLiteStore) DeleteTeamRunArtifact(ctx context.Context, ownerID, workspaceID, runID, artifactID string) (*TeamRunArtifact, error) {
	artifact, run, err := s.loadTeamRunArtifactScoped(ctx, ownerID, workspaceID, runID, artifactID)
	if err != nil {
		return nil, err
	}
	if artifact.DeletedAt != nil {
		return artifact, nil
	}
	now := time.Now().UTC()
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_run_artifacts
			SET deleted_at = ?
			WHERE run_id = ? AND id = ? AND deleted_at IS NULL
		`, formatTime(now), artifact.RunID, artifact.ID); err != nil {
			return fmt.Errorf("tombstone Team Run artifact: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if path, pathErr := teamRunArtifactFilePath(s.cfg.ArtifactRoot, artifact.RunID, artifact.ID); pathErr == nil {
		if removeErr := os.Remove(path); removeErr != nil && !os.IsNotExist(removeErr) {
			// The tombstone is authoritative for authorization. Physical cleanup is
			// best-effort and can be retried by a future prune.
		}
	}
	artifact.DeletedAt = &now
	decorateTeamRunArtifact(artifact, run, now)
	return artifact, nil
}

func (s *SQLiteStore) PruneTeamRunArtifacts(ctx context.Context, ownerID, workspaceID, runID string, limit int) (*TeamRunArtifactPruneResult, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if !s.TeamRunArtifactStorageEnabled() {
		return nil, ErrTeamRunArtifactStorageUnavailable
	}
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	runID = strings.TrimSpace(runID)
	if !validTeamRunArtifactPathSegment(runID) {
		return nil, ErrTeamRunNotFound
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
	run, err := loadTeamRun(ctx, db, ownerID, runID)
	if err != nil {
		return nil, err
	}
	if run == nil || run.WorkspaceID != workspaceID {
		return nil, ErrTeamRunNotFound
	}
	return s.sweepExpiredTeamRunArtifacts(ctx, ownerID, workspaceID, run.ID, limit, time.Now().UTC())
}

func (s *SQLiteStore) SweepExpiredTeamRunArtifacts(ctx context.Context, ownerID, workspaceID string, limit int) (*TeamRunArtifactPruneResult, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if !s.TeamRunArtifactStorageEnabled() {
		return nil, ErrTeamRunArtifactStorageUnavailable
	}
	ownerID, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return nil, err
	}
	workspaceID, err = validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	return s.sweepExpiredTeamRunArtifacts(ctx, ownerID, workspaceID, "", limit, time.Now().UTC())
}

// sweepExpiredTeamRunArtifacts tombstones only content whose Run is already
// terminal. It deliberately never deletes evidence for a draft, active, or
// paused Run, even if a retention deadline has passed.
func (s *SQLiteStore) sweepExpiredTeamRunArtifacts(ctx context.Context, ownerID, workspaceID, runID string, limit int, now time.Time) (*TeamRunArtifactPruneResult, error) {
	result := &TeamRunArtifactPruneResult{
		RunID: strings.TrimSpace(runID),
		Limit: normalizeTeamRunArtifactPruneLimit(limit),
	}
	if s == nil {
		return result, fmt.Errorf("team store is not initialized")
	}
	if !s.TeamRunArtifactStorageEnabled() {
		return result, ErrTeamRunArtifactStorageUnavailable
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return result, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	nowRaw := formatTime(now)
	query := `
		SELECT a.id, a.run_id, a.bytes
		FROM team_run_artifacts a
		JOIN team_runs r ON r.id = a.run_id
		WHERE a.deleted_at IS NULL
		  AND a.retention_until IS NOT NULL
		  AND julianday(a.retention_until) <= julianday(?)
		  AND r.terminal_at IS NOT NULL
		  AND r.owner_id = ?
		  AND r.workspace_id = ?
	`
	args := []interface{}{nowRaw, ownerID, workspaceID}
	runID = strings.TrimSpace(runID)
	if runID != "" {
		query += ` AND a.run_id = ?`
		args = append(args, runID)
	}
	query += ` ORDER BY a.retention_until ASC, a.id ASC LIMIT ?`
	args = append(args, normalizeTeamRunArtifactPruneLimit(limit))
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("find expired Team Run artifacts: %w", err)
	}
	candidates := make([]teamRunArtifactSweepCandidate, 0, result.Limit)
	for rows.Next() {
		var item teamRunArtifactSweepCandidate
		if err := rows.Scan(&item.id, &item.runID, &item.bytes); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan expired Team Run artifact: %w", err)
		}
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate expired Team Run artifacts: %w", err)
	}
	_ = rows.Close()
	if len(candidates) == 0 {
		return result, nil
	}

	marked := make([]teamRunArtifactSweepCandidate, 0, len(candidates))
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		for _, item := range candidates {
			update, err := tx.ExecContext(ctx, `
				UPDATE team_run_artifacts
				SET deleted_at = ?
				WHERE run_id = ? AND id = ? AND deleted_at IS NULL
				  AND retention_until IS NOT NULL
				  AND julianday(retention_until) <= julianday(?)
			`, nowRaw, item.runID, item.id, nowRaw)
			if err != nil {
				return fmt.Errorf("tombstone expired Team Run artifact: %w", err)
			}
			if affected, _ := update.RowsAffected(); affected == 1 {
				marked = append(marked, item)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	result.Pruned = len(marked)
	for _, item := range marked {
		path, pathErr := teamRunArtifactFilePath(s.cfg.ArtifactRoot, item.runID, item.id)
		if pathErr != nil {
			continue
		}
		if removeErr := os.Remove(path); removeErr == nil || os.IsNotExist(removeErr) {
			result.BytesReclaimed += item.bytes
		}
	}
	return result, nil
}

func parseTeamRunArtifactResultRef(raw string) (artifactID, runID string, ok bool) {
	raw = strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(raw, "artifact://"):
		remainder := strings.TrimPrefix(raw, "artifact://")
		parts := strings.SplitN(remainder, "/", 2)
		if len(parts) != 2 {
			return "", "", false
		}
		runID = strings.TrimSpace(parts[0])
		artifactID = strings.TrimSpace(parts[1])
	case strings.HasPrefix(raw, "artifact:"):
		artifactID = strings.TrimSpace(strings.TrimPrefix(raw, "artifact:"))
	case strings.HasPrefix(raw, "tart_"):
		artifactID = raw
	default:
		return "", "", false
	}
	if !validTeamRunArtifactPathSegment(artifactID) {
		return "", "", false
	}
	if runID != "" && !validTeamRunArtifactPathSegment(runID) {
		return "", "", false
	}
	return artifactID, runID, true
}

// BindTeamRunArtifactResult binds a structured TaskOutcome result_ref to an
// already-registered artifact when the reference is an explicit artifact
// identifier for the same Run. Opaque references are left unchanged.
func (s *SQLiteStore) BindTeamRunArtifactResult(ctx context.Context, legacyTeamID, taskID, resultRef string) (bool, error) {
	if s == nil || !s.TeamRunArtifactStorageEnabled() {
		return false, nil
	}
	legacyTeamID = strings.TrimSpace(legacyTeamID)
	taskID = strings.TrimSpace(taskID)
	if legacyTeamID == "" || taskID == "" {
		return false, nil
	}
	artifactID, refRunID, ok := parseTeamRunArtifactResultRef(resultRef)
	if !ok {
		return false, nil
	}
	if skip, err := s.ensureForRead(); err != nil {
		return false, err
	} else if skip {
		return false, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return false, err
	}
	run, err := loadTeamRunByLegacyTeamID(ctx, db, legacyTeamID)
	if err != nil || run == nil {
		return false, err
	}
	if refRunID != "" && refRunID != run.ID {
		return false, nil
	}
	if err := s.validateTeamRunArtifactTask(ctx, db, run, taskID); err != nil {
		return false, nil
	}
	artifact, err := loadTeamRunArtifactByID(ctx, db, run.ID, artifactID)
	if err != nil {
		if errors.Is(err, ErrTeamRunArtifactNotFound) {
			return false, nil
		}
		return false, err
	}
	if artifact.DeletedAt != nil {
		return false, nil
	}
	if artifact.TaskID == taskID {
		return true, nil
	}
	if artifact.TaskID != "" {
		return false, nil
	}
	bound := false
	err = s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		update, err := tx.ExecContext(ctx, `
			UPDATE team_run_artifacts
			SET task_id = ?
			WHERE run_id = ? AND id = ? AND task_id = '' AND deleted_at IS NULL
		`, taskID, run.ID, artifactID)
		if err != nil {
			return fmt.Errorf("bind Team Run artifact result: %w", err)
		}
		if affected, _ := update.RowsAffected(); affected == 1 {
			bound = true
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return bound, nil
}
