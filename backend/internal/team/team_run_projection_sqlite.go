package team

import (
	"context"
	"fmt"
	"strings"
)

// ListTeamRunTasks returns the task projection for a started Run. Draft Runs
// have no legacy Team projection yet, so they return an empty list with an
// empty legacy_team_id instead of inventing an execution record.
func (s *SQLiteStore) ListTeamRunTasks(
	ctx context.Context,
	ownerID, workspaceID, runID string,
	filter TaskFilter,
) ([]Task, string, error) {
	run, err := s.teamRunForProjection(ctx, ownerID, workspaceID, runID)
	if err != nil {
		return nil, "", err
	}
	legacyTeamID := strings.TrimSpace(run.LegacyTeamID)
	if legacyTeamID == "" {
		return []Task{}, "", nil
	}
	filter.TeamID = legacyTeamID
	tasks, err := s.ListTasks(ctx, filter)
	if err != nil {
		return nil, legacyTeamID, err
	}
	return tasks, legacyTeamID, nil
}

// ListTeamRunTeammates returns the teammate projection for a started Run.
func (s *SQLiteStore) ListTeamRunTeammates(
	ctx context.Context,
	ownerID, workspaceID, runID string,
) ([]Teammate, string, error) {
	run, err := s.teamRunForProjection(ctx, ownerID, workspaceID, runID)
	if err != nil {
		return nil, "", err
	}
	legacyTeamID := strings.TrimSpace(run.LegacyTeamID)
	if legacyTeamID == "" {
		return []Teammate{}, "", nil
	}
	teammates, err := s.ListTeammates(ctx, legacyTeamID)
	if err != nil {
		return nil, legacyTeamID, err
	}
	return teammates, legacyTeamID, nil
}

func (s *SQLiteStore) teamRunForProjection(
	ctx context.Context,
	ownerID, workspaceID, runID string,
) (*TeamRun, error) {
	run, err := s.GetTeamRun(ctx, ownerID, runID)
	if err != nil {
		return nil, err
	}
	if run == nil || !strings.EqualFold(strings.TrimSpace(run.WorkspaceID), strings.TrimSpace(workspaceID)) {
		return nil, fmt.Errorf("%w: run_id=%s", ErrTeamRunNotFound, strings.TrimSpace(runID))
	}
	return run, nil
}

var _ TeamRunProjectionReader = (*SQLiteStore)(nil)
