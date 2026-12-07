package team

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	maxTeamMemberBindingUserIDLength  = 256
	maxTeamMemberBindingDisplayLength = 128
	maxTeamMemberBindingListLimit     = 100
)

func (s *SQLiteStore) CreateTeamMemberBinding(
	ctx context.Context,
	request TeamMemberBindingRequest,
) (*TeamMemberBinding, error) {
	workspaceID, userID, profileKey, displayName, capacity, err := normalizeTeamMemberBindingRequest(request, false)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return nil, err
	}
	id := "tbind_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	now := time.Now().UTC()
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO team_member_bindings (
			id, workspace_id, user_id, profile_key, display_name, capacity,
			enabled, version, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
	`, id, workspaceID, userID, profileKey, displayName, capacity, boolInt(request.Enabled),
		formatTime(now), formatTime(now))
	if err != nil {
		if isSQLiteConstraintError(err) {
			return nil, fmt.Errorf("%w: workspace/user/profile is already bound", ErrTeamMemberBindingConflict)
		}
		return nil, fmt.Errorf("create Team member binding: %w", err)
	}
	return loadTeamMemberBinding(ctx, db, workspaceID, id)
}

func (s *SQLiteStore) GetTeamMemberBinding(
	ctx context.Context,
	workspaceID, bindingID string,
) (*TeamMemberBinding, error) {
	workspaceID, err := validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	bindingID = strings.TrimSpace(bindingID)
	if bindingID == "" || len(bindingID) > maxTeamResourceKeyLength {
		return nil, fmt.Errorf("%w: binding_id is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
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
	return loadTeamMemberBinding(ctx, db, workspaceID, bindingID)
}

func (s *SQLiteStore) ListTeamMemberBindings(
	ctx context.Context,
	workspaceID, profileKey string,
	limit int,
) ([]TeamMemberBinding, error) {
	workspaceID, err := validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	profileKey = strings.TrimSpace(profileKey)
	if profileKey != "" && !teamBlueprintKeyPattern.MatchString(profileKey) {
		return nil, fmt.Errorf("%w: profile_key must be a lowercase kebab-case key", ErrTeamResourceInvalid)
	}
	if limit <= 0 || limit > maxTeamMemberBindingListLimit {
		limit = maxTeamMemberBindingListLimit
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return []TeamMemberBinding{}, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	query := `
		SELECT id, workspace_id, user_id, profile_key, display_name, capacity,
			enabled, version, created_at, updated_at
		FROM team_member_bindings
		WHERE workspace_id = ?
	`
	args := []interface{}{workspaceID}
	if profileKey != "" {
		query += " AND profile_key = ?"
		args = append(args, profileKey)
	}
	query += " ORDER BY profile_key ASC, display_name ASC, user_id ASC, id ASC LIMIT ?"
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list Team member bindings: %w", err)
	}
	defer rows.Close()
	bindings := make([]TeamMemberBinding, 0)
	for rows.Next() {
		binding, err := scanTeamMemberBinding(rows)
		if err != nil {
			return nil, fmt.Errorf("scan Team member binding: %w", err)
		}
		bindings = append(bindings, *binding)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Team member bindings: %w", err)
	}
	return bindings, nil
}

func (s *SQLiteStore) UpdateTeamMemberBinding(
	ctx context.Context,
	request TeamMemberBindingRequest,
) (*TeamMemberBinding, error) {
	workspaceID, userID, profileKey, displayName, capacity, err := normalizeTeamMemberBindingRequest(request, true)
	if err != nil {
		return nil, err
	}
	bindingID := strings.TrimSpace(request.ID)
	if bindingID == "" || len(bindingID) > maxTeamResourceKeyLength {
		return nil, fmt.Errorf("%w: binding_id is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamResourceKeyLength)
	}
	if request.ExpectedVersion <= 0 {
		return nil, fmt.Errorf("%w: expected_version must be positive", ErrTeamResourceInvalid)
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
		UPDATE team_member_bindings
		SET user_id = ?, profile_key = ?, display_name = ?, capacity = ?,
			enabled = ?, version = version + 1, updated_at = ?
		WHERE id = ? AND workspace_id = ? AND version = ?
	`, userID, profileKey, displayName, capacity, boolInt(request.Enabled),
		formatTime(now), bindingID, workspaceID, request.ExpectedVersion)
	if err != nil {
		if isSQLiteConstraintError(err) {
			return nil, fmt.Errorf("%w: workspace/user/profile is already bound", ErrTeamMemberBindingConflict)
		}
		return nil, fmt.Errorf("update Team member binding: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("count updated Team member binding rows: %w", err)
	}
	if affected == 0 {
		current, loadErr := loadTeamMemberBinding(ctx, db, workspaceID, bindingID)
		if loadErr != nil {
			return nil, loadErr
		}
		if current == nil {
			return nil, ErrTeamMemberBindingNotFound
		}
		return nil, fmt.Errorf("%w: expected %d, current %d",
			ErrTeamMemberBindingVersionConflict, request.ExpectedVersion, current.Version)
	}
	return loadTeamMemberBinding(ctx, db, workspaceID, bindingID)
}

func (s *SQLiteStore) DeleteTeamMemberBinding(
	ctx context.Context,
	workspaceID, bindingID string,
	expectedVersion int64,
) error {
	workspaceID, err := validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return err
	}
	bindingID = strings.TrimSpace(bindingID)
	if bindingID == "" || len(bindingID) > maxTeamResourceKeyLength || expectedVersion <= 0 {
		return fmt.Errorf("%w: binding_id and positive expected_version are required", ErrTeamResourceInvalid)
	}
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	db, err := s.dbHandle()
	if err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `
		DELETE FROM team_member_bindings
		WHERE id = ? AND workspace_id = ? AND version = ?
	`, bindingID, workspaceID, expectedVersion)
	if err != nil {
		return fmt.Errorf("delete Team member binding: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count deleted Team member binding rows: %w", err)
	}
	if affected == 1 {
		return nil
	}
	current, loadErr := loadTeamMemberBinding(ctx, db, workspaceID, bindingID)
	if loadErr != nil {
		return loadErr
	}
	if current == nil {
		return ErrTeamMemberBindingNotFound
	}
	return fmt.Errorf("%w: expected %d, current %d",
		ErrTeamMemberBindingVersionConflict, expectedVersion, current.Version)
}

func normalizeTeamMemberBindingRequest(
	request TeamMemberBindingRequest,
	requireExisting bool,
) (workspaceID, userID, profileKey, displayName string, capacity int, err error) {
	workspaceID, err = validateTeamResourceWorkspace(request.WorkspaceID)
	if err != nil {
		return "", "", "", "", 0, err
	}
	userID = strings.TrimSpace(request.UserID)
	if userID == "" || len(userID) > maxTeamMemberBindingUserIDLength {
		return "", "", "", "", 0, fmt.Errorf("%w: user_id is required and must be at most %d bytes", ErrTeamResourceInvalid, maxTeamMemberBindingUserIDLength)
	}
	profileKey = strings.TrimSpace(request.ProfileKey)
	if profileKey == "" || !teamBlueprintKeyPattern.MatchString(profileKey) {
		return "", "", "", "", 0, fmt.Errorf("%w: profile_key must be a lowercase kebab-case key", ErrTeamResourceInvalid)
	}
	displayName = strings.TrimSpace(request.DisplayName)
	if displayName == "" {
		displayName = userID
	}
	if !validProfileText(displayName, maxTeamMemberBindingDisplayLength) {
		return "", "", "", "", 0, fmt.Errorf("%w: display_name must be valid text of at most %d characters", ErrTeamResourceInvalid, maxTeamMemberBindingDisplayLength)
	}
	capacity = request.Capacity
	if capacity < 1 || capacity > maxTeamBlueprintMembers {
		return "", "", "", "", 0, fmt.Errorf("%w: capacity must be between 1 and %d", ErrTeamResourceInvalid, maxTeamBlueprintMembers)
	}
	if requireExisting && strings.TrimSpace(request.ID) == "" {
		return "", "", "", "", 0, fmt.Errorf("%w: binding_id is required", ErrTeamResourceInvalid)
	}
	return workspaceID, userID, profileKey, displayName, capacity, nil
}

func loadTeamMemberBinding(ctx context.Context, db *sql.DB, workspaceID, bindingID string) (*TeamMemberBinding, error) {
	row := db.QueryRowContext(ctx, `
		SELECT id, workspace_id, user_id, profile_key, display_name, capacity,
			enabled, version, created_at, updated_at
		FROM team_member_bindings
		WHERE workspace_id = ? AND id = ?
	`, workspaceID, bindingID)
	binding, err := scanTeamMemberBinding(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load Team member binding: %w", err)
	}
	return binding, nil
}

func loadTeamMemberBindingTx(ctx context.Context, tx *sql.Tx, workspaceID, bindingID string) (*TeamMemberBinding, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT id, workspace_id, user_id, profile_key, display_name, capacity,
			enabled, version, created_at, updated_at
		FROM team_member_bindings
		WHERE workspace_id = ? AND id = ?
	`, workspaceID, bindingID)
	binding, err := scanTeamMemberBinding(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load Team member binding: %w", err)
	}
	return binding, nil
}

type teamMemberBindingScanner interface {
	Scan(...interface{}) error
}

func scanTeamMemberBinding(scanner teamMemberBindingScanner) (*TeamMemberBinding, error) {
	var (
		binding   TeamMemberBinding
		enabled   int
		createdAt string
		updatedAt string
	)
	if err := scanner.Scan(
		&binding.ID, &binding.WorkspaceID, &binding.UserID, &binding.ProfileKey,
		&binding.DisplayName, &binding.Capacity, &enabled, &binding.Version,
		&createdAt, &updatedAt,
	); err != nil {
		return nil, err
	}
	binding.Enabled = enabled != 0
	binding.CreatedAt = parseTime(createdAt)
	binding.UpdatedAt = parseTime(updatedAt)
	return &binding, nil
}

func isSQLiteConstraintError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "constraint")
}

var _ TeamMemberBindingStore = (*SQLiteStore)(nil)
