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
	run, err := s.runForExecutionRead(ctx, ownerID, workspaceID, runID)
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

// ListTeamRunWorkers returns the worker records for a Run.
func (s *SQLiteStore) ListTeamRunWorkers(
	ctx context.Context,
	ownerID, workspaceID, runID string,
) ([]RunWorker, error) {
	run, err := s.runForExecutionRead(ctx, ownerID, workspaceID, runID)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, ErrTeamRunNotFound
	}
	workers, err := s.ListRunWorkers(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	return workers, nil
}

func (s *SQLiteStore) runForExecutionRead(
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
