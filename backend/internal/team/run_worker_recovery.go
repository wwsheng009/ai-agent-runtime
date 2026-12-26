package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

// RecoverRunWorkers restores a roster once on loop entry. Validate ownership
// inside the write transaction so a stale host cannot repair another Run.
func (s *SQLiteStore) RecoverRunWorkers(ctx context.Context, lease OrchestratorLease) error {
	return s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		valid, err := validateOrchestratorOwner(ctx, tx, lease.TeamID, lease.OwnerID, lease.FencingToken)
		if err != nil {
			return err
		}
		if !valid {
			return ErrOrchestratorLeaseLost
		}
		run, err := loadTeamRunByIDTx(ctx, tx, lease.TeamID)
		if err != nil || run == nil || run.StartedAt == nil || run.Status != string(RunStatusActive) {
			return err
		}
		// CreateRun writes a runtime-only snapshot without a member list.
		// Its only recoverable roster is the one implied by outstanding work.
		runtimeOnly := run.OwnerID == "runtime" && run.StartIdempotencyKeyHash == "" && run.TemplateID == ""
		if runtimeOnly {
			var hasWorkers bool
			err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM team_run_workers WHERE run_id = ?)", run.ID).Scan(&hasWorkers)
			if err != nil || hasWorkers {
				return err
			}
		}
		tasks, err := loadRunTaskStatesTx(ctx, tx, run.ID)
		if err != nil {
			return err
		}
		outstanding := tasks[:0]
		busy := make(map[string]bool)
		for _, task := range tasks {
			switch task.Status {
			case TaskStatusRunning, TaskStatusReclaimPending:
				busy[taskAssigneeID(task)] = true
			case TaskStatusReady, TaskStatusPending:
			default:
				continue
			}
			outstanding = append(outstanding, task)
		}
		if len(outstanding) == 0 {
			return nil
		}
		var envelope teamRunSnapshotEnvelope
		if err := json.Unmarshal(run.Snapshot, &envelope); err != nil {
			return err
		}
		workers, err := recoveryRoster(*run, envelope, outstanding, runtimeOnly)
		if err != nil {
			return err
		}
		// Older runtime Runs used global mate-N IDs. Keep them when free,
		// but never take a different Run's slot for unassigned work.
		unassigned := runtimeOnly
		for _, task := range outstanding {
			if taskAssigneeID(task) != "" {
				unassigned = false
				break
			}
		}
		for i, worker := range workers {
			if busy[worker.ID] {
				worker.State = RunWorkerStateBusy
			}
			err := restoreRunWorkerTx(ctx, tx, worker)
			var conflict *RunWorkerConflictError
			if unassigned && errors.As(err, &conflict) {
				worker.ID = deterministicTeamRunProjectionID("mate_", run.ID, worker.ID, i)
				err = restoreRunWorkerTx(ctx, tx, worker)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func restoreRunWorkerTx(ctx context.Context, tx *sql.Tx, worker RunWorker) error {
	var owner string
	err := tx.QueryRowContext(ctx, "SELECT run_id FROM team_run_workers WHERE id = ?", worker.ID).Scan(&owner)
	if err == nil {
		if owner != worker.TeamID {
			return &RunWorkerConflictError{RunWorkerID: worker.ID, ExistingRunID: owner, RequestedRunID: worker.TeamID}
		}
		// Preserve current availability, heartbeat and session bindings.
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := insertTeamRunWorkerTx(ctx, tx, worker); err != nil {
		return err
	}
	session, path := agentControlTaskAssigneeProjection(worker.TeamID, worker.ID, &worker)
	_, err = tx.ExecContext(ctx, `
		UPDATE agent_control_task_records SET session_id = ?, agent_path = ?
		WHERE workflow = ? AND team_id = ? AND assignee = ?
	`, session, path, agentcontrol.WorkflowSpawnTeam, worker.TeamID, worker.ID)
	return err
}

var runtimeWorkerSessionSegment = regexp.MustCompile(`[^a-z0-9]+`)

func recoveryRoster(run TeamRun, envelope teamRunSnapshotEnvelope, tasks []Task, runtimeOnly bool) ([]RunWorker, error) {
	if !runtimeOnly {
		// Reuse Start's deterministic worker IDs, role keys, capabilities and
		// provisioned sessions. Never derive product identities from task IDs.
		projection, err := buildTeamRunProjection(run, envelope, time.Now().UTC(), false)
		if err != nil {
			return nil, err
		}
		if len(projection.Workers) == 0 {
			return nil, ErrTeamRunSnapshotCorrupt
		}
		return projection.Workers, nil
	}
	config, err := decodeTeamRunStartConfig(envelope.Config)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var workers []RunWorker
	for _, task := range tasks {
		id := taskAssigneeID(task)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		segment := strings.Trim(runtimeWorkerSessionSegment.ReplaceAllString(strings.ToLower(id), "_"), "_")
		if segment == "" {
			segment = "mate"
		}
		workers = append(workers, RunWorker{ID: id, TeamID: run.ID, Name: id, SessionID: run.ID + "__" + segment})
	}
	if len(workers) > 0 {
		return workers, nil
	}
	count := len(tasks)
	if config.MaxTeammates > 0 && count > config.MaxTeammates {
		count = config.MaxTeammates
	}
	for i := 1; i <= count; i++ {
		workers = append(workers, RunWorker{
			ID:        fmt.Sprintf("mate-%d", i),
			TeamID:    run.ID,
			Name:      fmt.Sprintf("Teammate %d", i),
			SessionID: fmt.Sprintf("%s__mate_%d", run.ID, i),
		})
	}
	return workers, nil
}
