package team

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ErrTeamRunNotDeletable marks a Run that cannot be deleted because it has left
// the draft phase. Terminal Runs are the record of what actually happened, so
// they stay; only never-started drafts are removable.
var ErrTeamRunNotDeletable = fmt.Errorf("%w: only draft Team Runs can be deleted", ErrTeamResourceInvalid)

// ArchiveTeamDefinition soft-deletes a Definition by stamping archived_at.
//
// Definitions were previously undeletable, so every experiment left a row in
// the list forever. Archiving keeps Run history resolvable (a Run references
// definition_id + version) while removing the Definition from listings.
func (s *SQLiteStore) ArchiveTeamDefinition(ctx context.Context, ownerID, workspaceID, definitionID string) error {
	owner, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return err
	}
	workspace, err := validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return err
	}
	definitionID = strings.TrimSpace(definitionID)
	if definitionID == "" {
		return fmt.Errorf("%w: definition_id is required", ErrTeamResourceInvalid)
	}
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE team_definitions
		SET status = ?, archived_at = ?, updated_at = ?
		WHERE id = ? AND owner_id = ? AND workspace_id = ? AND archived_at IS NULL
	`, TeamDefinitionStatusArchived, formatTime(time.Now().UTC()), formatTime(time.Now().UTC()), definitionID, owner, workspace)
	if err != nil {
		return fmt.Errorf("archive team definition: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("archive team definition: %w", err)
	}
	if affected == 0 {
		return ErrTeamDefinitionNotFound
	}
	return nil
}

// DeleteTeamRunDraft removes a never-started Run draft owned by ownerID.
func (s *SQLiteStore) DeleteTeamRunDraft(ctx context.Context, ownerID, workspaceID, runID string) error {
	owner, err := validateTeamResourceOwner(ownerID)
	if err != nil {
		return err
	}
	workspace, err := validateTeamResourceWorkspace(workspaceID)
	if err != nil {
		return err
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return fmt.Errorf("%w: run_id is required", ErrTeamResourceInvalid)
	}
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	if err := s.ensure(); err != nil {
		return err
	}
	run, err := loadTeamRun(ctx, s.db, owner, runID)
	if err != nil {
		return err
	}
	if run == nil || run.WorkspaceID != workspace {
		return ErrTeamRunNotFound
	}
	if run.Status != TeamRunStatusDraft || run.Phase != TeamRunPhaseDraft {
		return ErrTeamRunNotDeletable
	}
	result, err := s.db.ExecContext(ctx, `
		DELETE FROM team_runs WHERE id = ? AND owner_id = ? AND workspace_id = ? AND status = ? AND phase = ?
	`, runID, owner, workspace, TeamRunStatusDraft, TeamRunPhaseDraft)
	if err != nil {
		return fmt.Errorf("delete team run draft: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete team run draft: %w", err)
	}
	if affected == 0 {
		return ErrTeamRunNotFound
	}
	return nil
}
