package team

import (
	"context"
	"fmt"
	"strings"
)

// ListTeamRunTasks returns the execution tasks for a Run. The Run ID is the
// runtime execution identity; draft Runs simply have no task rows yet.
func (s *SQLiteStore) ListTeamRunTasks(
	ctx context.Context,
	ownerID, workspaceID, runID string,
	filter TaskFilter,
) ([]Task, error) {
	run, err := s.teamRunForExecutionRead(ctx, ownerID, workspaceID, runID)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, ErrTeamRunNotFound
	}
	filter.TeamID = run.ID
	tasks, err := s.ListTasks(ctx, filter)
	if err != nil {
		return nil, err
	}
	return tasks, nil
}

// ListTeamRunTeammates returns the worker records for a Run.
func (s *SQLiteStore) ListTeamRunTeammates(
	ctx context.Context,
	ownerID, workspaceID, runID string,
) ([]Teammate, error) {
	run, err := s.teamRunForExecutionRead(ctx, ownerID, workspaceID, runID)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, ErrTeamRunNotFound
	}
	teammates, err := s.ListTeammates(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	return teammates, nil
}

func (s *SQLiteStore) teamRunForExecutionRead(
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

var _ TeamRunExecutionReader = (*SQLiteStore)(nil)
