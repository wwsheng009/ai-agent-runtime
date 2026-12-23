package team

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

// setupFencedTask creates a team, an idle teammate, and a ready task, then
// claims it, returning the claimed record (with fencing token) for assertions.
func setupFencedTask(t *testing.T, usePathClaims bool) (*SQLiteStore, string, string, *agentcontrol.TaskRecord) {
	t.Helper()
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	mateID, err := store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-a",
		TeamID:    teamID,
		Name:      "mate-a",
		MemberKey: "worker",
		SessionID: "session-a",
		State:     RunWorkerStateIdle,
	})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-b",
		TeamID:    teamID,
		Name:      "mate-b",
		MemberKey: "worker",
		SessionID: "session-b",
		State:     RunWorkerStateIdle,
	})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:     teamID,
		Title:      "fenced",
		Goal:       "run",
		Status:     TaskStatusReady,
		WritePaths: []string{"src/fenced.go"},
	})
	require.NoError(t, err)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)

	registry := NewAgentControlTaskRegistry(store)
	request := agentcontrol.TaskClaimRequest{
		ID:              taskID,
		Workflow:        agentcontrol.WorkflowSpawnTeam,
		TeamID:          teamID,
		Assignee:        mateID,
		LeaseUntil:      time.Now().UTC().Add(5 * time.Minute),
		ExpectedVersion: task.Version,
	}
	if usePathClaims {
		request.UsePathClaims = true
		request.WorkspaceRoot = "workspace"
		request.ReadPaths = task.ReadPaths
		request.WritePaths = task.WritePaths
	}
	record, claimed, err := registry.ClaimAgentControlTask(ctx, request)
	require.NoError(t, err)
	require.True(t, claimed)
	require.NotNil(t, record)
	require.NotEmpty(t, record.FencingToken, "claim must mint a fencing token")
	require.Equal(t, 1, record.Attempt, "first claim must be attempt 1")
	return store, teamID, taskID, record
}

func taskTeamID(t *testing.T, ctx context.Context, store *SQLiteStore, taskID string) string {
	t.Helper()
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	return task.TeamID
}

// TestClaimRotatesFencingToken verifies that each claim mints a fresh fencing
// token and bumps the attempt counter (P4 items 1-2).
func TestClaimRotatesFencingToken(t *testing.T) {
	ctx := context.Background()
	store, _, taskID, first := setupFencedTask(t, false)

	// Release the first attempt, then claim again.
	registry := NewAgentControlTaskRegistry(store)
	_, err := registry.ReleaseAgentControlTask(ctx, agentcontrol.TaskReleaseRequest{
		ID:           taskID,
		Workflow:     agentcontrol.WorkflowSpawnTeam,
		Status:       string(TaskStatusReady),
		FencingToken: first.FencingToken,
	})
	require.NoError(t, err)

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	second, claimed, err := registry.ClaimAgentControlTask(ctx, agentcontrol.TaskClaimRequest{
		ID:              taskID,
		Workflow:        agentcontrol.WorkflowSpawnTeam,
		TeamID:          task.TeamID,
		Assignee:        first.Assignee,
		LeaseUntil:      time.Now().UTC().Add(5 * time.Minute),
		ExpectedVersion: task.Version,
	})
	require.NoError(t, err)
	require.True(t, claimed)
	require.NotNil(t, second)
	require.Equal(t, 2, second.Attempt, "second claim must bump the attempt counter")
	require.NotEqual(t, first.FencingToken, second.FencingToken, "fencing token must rotate per claim")
}

// TestTerminalRejectsStaleAttempt verifies that a late terminal result from a
// previous attempt is rejected and cannot overwrite the current attempt
// (P4 items 4-5, acceptance: old attempt result must not overwrite the new one).
func TestTerminalRejectsStaleAttempt(t *testing.T) {
	ctx := context.Background()
	store, _, taskID, first := setupFencedTask(t, false)

	// The task is reclaimed and re-assigned to a new attempt.
	registry := NewAgentControlTaskRegistry(store)
	_, err := registry.ReleaseAgentControlTask(ctx, agentcontrol.TaskReleaseRequest{
		ID:           taskID,
		Workflow:     agentcontrol.WorkflowSpawnTeam,
		Status:       string(TaskStatusReady),
		FencingToken: first.FencingToken,
	})
	require.NoError(t, err)
	second, claimed, err := registry.ClaimAgentControlTask(ctx, agentcontrol.TaskClaimRequest{
		ID:         taskID,
		Workflow:   agentcontrol.WorkflowSpawnTeam,
		TeamID:     taskTeamID(t, ctx, store, taskID),
		Assignee:   "mate-b",
		LeaseUntil: time.Now().UTC().Add(5 * time.Minute),
	})
	require.NoError(t, err)
	require.True(t, claimed)
	require.NotNil(t, second)
	require.Equal(t, 2, second.Attempt)
	require.NotEqual(t, first.FencingToken, second.FencingToken)

	// Old attempt reports done with its stale token: must be rejected.
	_, err = registry.UpdateAgentControlTaskTerminal(ctx, agentcontrol.TaskTerminalUpdateRequest{
		ID:           taskID,
		Workflow:     agentcontrol.WorkflowSpawnTeam,
		Status:       string(TaskStatusDone),
		Summary:      "late result from attempt 1",
		FencingToken: first.FencingToken,
	})
	require.ErrorIs(t, err, agentcontrol.ErrTaskFencingMismatch)

	// The task must still be owned by the new attempt and unchanged.
	current, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Equal(t, TaskStatusRunning, current.Status)
	require.Equal(t, 2, current.Attempt)
	require.Equal(t, second.FencingToken, current.FencingToken)
	require.Equal(t, "mate-b", *current.Assignee)

	// The new attempt's token still works.
	done, err := registry.UpdateAgentControlTaskTerminal(ctx, agentcontrol.TaskTerminalUpdateRequest{
		ID:           taskID,
		Workflow:     agentcontrol.WorkflowSpawnTeam,
		Status:       string(TaskStatusDone),
		Summary:      "fresh result from attempt 2",
		FencingToken: second.FencingToken,
	})
	require.NoError(t, err)
	require.NotNil(t, done)
	require.Equal(t, string(TaskStatusDone), done.Status)
}

// TestRenewRejectsStaleFencingToken verifies that only the current attempt can
// renew the task lease (P4 item 4, acceptance: path claims and leases are not
// extended by stale attempts).
func TestRenewRejectsStaleFencingToken(t *testing.T) {
	ctx := context.Background()
	store, _, taskID, first := setupFencedTask(t, false)

	registry := NewAgentControlTaskRegistry(store)
	_, err := registry.RenewAgentControlTaskLease(ctx, agentcontrol.TaskLeaseRenewRequest{
		ID:           taskID,
		Workflow:     agentcontrol.WorkflowSpawnTeam,
		LeaseUntil:   time.Now().UTC().Add(5 * time.Minute),
		FencingToken: "stale-token",
	})
	require.ErrorIs(t, err, agentcontrol.ErrTaskFencingMismatch)

	current, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Equal(t, first.FencingToken, current.FencingToken, "lease must stay owned by the original attempt")

	// The correct token renews successfully.
	renewed := time.Now().UTC().Add(9 * time.Minute)
	_, err = registry.RenewAgentControlTaskLease(ctx, agentcontrol.TaskLeaseRenewRequest{
		ID:           taskID,
		Workflow:     agentcontrol.WorkflowSpawnTeam,
		LeaseUntil:   renewed,
		FencingToken: first.FencingToken,
	})
	require.NoError(t, err)
	current, err = store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.NotNil(t, current.LeaseUntil)
	require.WithinDuration(t, renewed, *current.LeaseUntil, time.Second)
}

func TestReclaimPendingRenewalExtendsTaskAndPathClaimTogether(t *testing.T) {
	ctx := context.Background()
	store, teamID, taskID, first := setupFencedTask(t, true)
	expired := time.Now().UTC().Add(-time.Minute)
	require.NoError(t, store.RenewTaskLeaseWithFencing(ctx, taskID, expired, first.FencingToken))

	manager := NewLeaseManager(store, nil)
	reclaimAt := time.Now().UTC()
	_, err := manager.ReclaimExpiredTasks(ctx, teamID, reclaimAt, 0, false)
	require.NoError(t, err)

	current, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Equal(t, TaskStatusReclaimPending, current.Status)
	require.NotNil(t, current.LeaseUntil)
	require.WithinDuration(t, reclaimAt, *current.LeaseUntil, time.Second)
	claims, err := store.ListPathClaims(ctx, teamID)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.WithinDuration(t, *current.LeaseUntil, claims[0].LeaseUntil, time.Second)

	renewedUntil := time.Now().UTC().Add(7 * time.Minute)
	_, err = NewAgentControlTaskRegistry(store).RenewAgentControlTaskLease(ctx, agentcontrol.TaskLeaseRenewRequest{
		ID:           taskID,
		Workflow:     agentcontrol.WorkflowSpawnTeam,
		LeaseUntil:   renewedUntil,
		FencingToken: first.FencingToken,
	})
	require.NoError(t, err)

	current, err = store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.NotNil(t, current.LeaseUntil)
	require.WithinDuration(t, renewedUntil, *current.LeaseUntil, time.Second)
	claims, err = store.ListPathClaims(ctx, teamID)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.WithinDuration(t, renewedUntil, claims[0].LeaseUntil, time.Second)
}

type renewBeforeReclaimListStore struct {
	*SQLiteStore
	taskID       string
	fence        string
	renewUntil   time.Time
	listedStatus TaskStatus
	renewed      bool
}

func (s *renewBeforeReclaimListStore) ListTasks(ctx context.Context, filter TaskFilter) ([]Task, error) {
	tasks, err := s.SQLiteStore.ListTasks(ctx, filter)
	if err != nil || s.renewed {
		return tasks, err
	}
	for _, status := range filter.Status {
		if status != s.listedStatus {
			continue
		}
		for _, task := range tasks {
			if task.ID != s.taskID {
				continue
			}
			if err := s.SQLiteStore.RenewTaskLeaseWithFencing(ctx, s.taskID, s.renewUntil, s.fence); err != nil {
				return nil, err
			}
			s.renewed = true
			break
		}
	}
	return tasks, nil
}

func TestLeaseReclaimSweepTreatsConcurrentRenewalAsBenignMiss(t *testing.T) {
	ctx := context.Background()
	store, teamID, taskID, claim := setupFencedTask(t, false)
	expired := time.Now().UTC().Add(-time.Minute)
	require.NoError(t, store.RenewTaskLeaseWithFencing(ctx, taskID, expired, claim.FencingToken))

	renewedUntil := time.Now().UTC().Add(5 * time.Minute)
	racingStore := &renewBeforeReclaimListStore{
		SQLiteStore:  store,
		taskID:       taskID,
		fence:        claim.FencingToken,
		renewUntil:   renewedUntil,
		listedStatus: TaskStatusRunning,
	}
	manager := NewLeaseManager(racingStore, nil)
	reclaimed, err := manager.ReclaimExpiredTasks(ctx, teamID, time.Now().UTC(), 0, false)
	require.NoError(t, err, "a heartbeat that wins the reclaim CAS must not fail the sweep")
	require.Empty(t, reclaimed)
	require.True(t, racingStore.renewed)

	current, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Equal(t, TaskStatusRunning, current.Status)
	require.NotNil(t, current.LeaseUntil)
	require.WithinDuration(t, renewedUntil, *current.LeaseUntil, time.Second)
	require.Equal(t, claim.FencingToken, current.FencingToken)
}

func TestLeaseGraceReclaimSweepHonorsRenewalAfterStaleRead(t *testing.T) {
	ctx := context.Background()
	store, teamID, taskID, claim := setupFencedTask(t, true)
	expired := time.Now().UTC().Add(-time.Minute)
	require.NoError(t, store.RenewTaskLeaseWithFencing(ctx, taskID, expired, claim.FencingToken))

	manager := NewLeaseManager(store, nil)
	manager.ReclaimGrace = time.Minute
	_, err := manager.ReclaimExpiredTasks(ctx, teamID, time.Now().UTC(), 0, false)
	require.NoError(t, err)

	pending, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Equal(t, TaskStatusReclaimPending, pending.Status)
	require.NotNil(t, pending.LeaseUntil)
	graceExpiredAt := pending.LeaseUntil.Add(manager.ReclaimGrace + time.Second)
	renewedUntil := time.Now().UTC().Add(5 * time.Minute)
	racingStore := &renewBeforeReclaimListStore{
		SQLiteStore:  store,
		taskID:       taskID,
		fence:        claim.FencingToken,
		renewUntil:   renewedUntil,
		listedStatus: TaskStatusReclaimPending,
	}

	reclaimed, err := NewLeaseManager(racingStore, nil).ReclaimExpiredTasks(
		ctx, teamID, graceExpiredAt, 0, false,
	)
	require.NoError(t, err, "the grace-phase sweep must not reclaim a task renewed after its read")
	require.Empty(t, reclaimed)
	require.True(t, racingStore.renewed)

	current, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Equal(t, TaskStatusReclaimPending, current.Status)
	require.NotNil(t, current.LeaseUntil)
	require.WithinDuration(t, renewedUntil, *current.LeaseUntil, time.Second)
	require.Equal(t, claim.FencingToken, current.FencingToken)
	claims, err := store.ListPathClaims(ctx, teamID)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	require.WithinDuration(t, renewedUntil, claims[0].LeaseUntil, time.Second)
}

// TestTerminalStaleAttemptKeepsPathClaims verifies that rejecting a stale
// terminal result also keeps path claims owned by the current attempt
// (P4 item 4, acceptance: path claims are not released by stale attempts).
func TestTerminalStaleAttemptKeepsPathClaims(t *testing.T) {
	ctx := context.Background()
	store, teamID, taskID, _ := setupFencedTask(t, true)

	claimsBefore, err := store.ListPathClaims(ctx, teamID)
	require.NoError(t, err)
	require.NotEmpty(t, claimsBefore)

	registry := NewAgentControlTaskRegistry(store)
	_, err = registry.UpdateAgentControlTaskTerminal(ctx, agentcontrol.TaskTerminalUpdateRequest{
		ID:           taskID,
		Workflow:     agentcontrol.WorkflowSpawnTeam,
		Status:       string(TaskStatusDone),
		Summary:      "stale done",
		FencingToken: "stale-token",
	})
	require.ErrorIs(t, err, agentcontrol.ErrTaskFencingMismatch)

	current, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.NotNil(t, current.Assignee)
	claimsAfter, err := store.ListPathClaims(ctx, teamID)
	require.NoError(t, err)
	require.Equal(t, len(claimsBefore), len(claimsAfter), "stale terminal result must not release path claims")
	for _, claim := range claimsAfter {
		require.Equal(t, *current.Assignee, claim.OwnerAgentID, "path claims must stay owned by the current attempt")
	}
}

func TestSQLiteFencedLifecycleScopesPathClaimsByTaskTeam(t *testing.T) {
	for _, action := range []string{"renew", "release", "retry", "block", "terminal"} {
		t.Run(action, func(t *testing.T) {
			ctx := context.Background()
			store := newTestStore(t)
			teamA, err := store.CreateRun(ctx, RunRecord{Status: RunStatusActive})
			require.NoError(t, err)
			teamB, err := store.CreateRun(ctx, RunRecord{Status: RunStatusActive})
			require.NoError(t, err)
			_, err = store.UpsertRunWorker(ctx, RunWorker{
				ID:        "scoped-mate",
				TeamID:    teamA,
				SessionID: "scoped-session",
				State:     RunWorkerStateIdle,
			})
			require.NoError(t, err)

			const taskID = "shared-path-task-id"
			_, err = store.CreateTask(ctx, Task{
				ID:         taskID,
				TeamID:     teamA,
				Title:      "scoped task",
				Status:     TaskStatusReady,
				WritePaths: []string{"team-a.txt"},
			})
			require.NoError(t, err)
			foreignLease := time.Now().UTC().Add(2 * time.Minute)
			require.NoError(t, store.CreatePathClaims(ctx, []PathClaim{{
				TeamID:       teamB,
				TaskID:       taskID,
				OwnerAgentID: "foreign-owner",
				Path:         "workspace/team-b.txt",
				Mode:         PathClaimWrite,
				LeaseUntil:   foreignLease,
			}}))

			task, err := store.GetTask(ctx, taskID)
			require.NoError(t, err)
			require.NotNil(t, task)
			claimed, err := store.ClaimTaskWithPathClaims(
				ctx, *task, "scoped-mate", time.Now().UTC().Add(5*time.Minute), "workspace",
			)
			require.NoError(t, err)
			require.True(t, claimed)
			current, err := store.GetTask(ctx, taskID)
			require.NoError(t, err)
			require.NotNil(t, current)

			registry := NewAgentControlTaskRegistry(store).WithClaims(NewPathClaimManager(store, "workspace"))
			renewedUntil := time.Now().UTC().Add(9 * time.Minute)
			switch action {
			case "renew":
				_, err = registry.RenewAgentControlTaskLease(ctx, agentcontrol.TaskLeaseRenewRequest{
					ID:           taskID,
					Workflow:     agentcontrol.WorkflowSpawnTeam,
					LeaseUntil:   renewedUntil,
					FencingToken: current.FencingToken,
				})
			case "release":
				_, err = registry.ReleaseAgentControlTask(ctx, agentcontrol.TaskReleaseRequest{
					ID:           taskID,
					Workflow:     agentcontrol.WorkflowSpawnTeam,
					Status:       string(TaskStatusReady),
					FencingToken: current.FencingToken,
				})
			case "retry":
				_, err = registry.RetryAgentControlTask(ctx, agentcontrol.TaskRetryRequest{
					ID:           taskID,
					Workflow:     agentcontrol.WorkflowSpawnTeam,
					Status:       string(TaskStatusReady),
					FencingToken: current.FencingToken,
				})
			case "block":
				_, err = registry.BlockAgentControlTask(ctx, agentcontrol.TaskBlockRequest{
					ID:           taskID,
					Workflow:     agentcontrol.WorkflowSpawnTeam,
					Summary:      "blocked",
					FencingToken: current.FencingToken,
				})
			case "terminal":
				_, err = registry.UpdateAgentControlTaskTerminal(ctx, agentcontrol.TaskTerminalUpdateRequest{
					ID:           taskID,
					Workflow:     agentcontrol.WorkflowSpawnTeam,
					Status:       string(TaskStatusDone),
					Summary:      "finished",
					FencingToken: current.FencingToken,
				})
			}
			require.NoError(t, err)

			foreignClaims, err := store.ListPathClaims(ctx, teamB)
			require.NoError(t, err)
			require.Len(t, foreignClaims, 1,
				"lifecycle mutations must not remove another team's claim sharing a task id")
			require.WithinDuration(t, foreignLease, foreignClaims[0].LeaseUntil, time.Second,
				"lifecycle mutations must not update another team's claim sharing a task id")

			teamAClaims, err := store.ListPathClaims(ctx, teamA)
			require.NoError(t, err)
			if action == "renew" {
				require.Len(t, teamAClaims, 1)
				require.WithinDuration(t, renewedUntil, teamAClaims[0].LeaseUntil, time.Second)
			} else {
				require.Empty(t, teamAClaims)
			}
		})
	}
}

// TestHeartbeatLoopRenewsTaskLease verifies that the teammate runner heartbeat
// also renews the task lease with the current fencing token (P4 item 3).
func TestHeartbeatLoopRenewsTaskLease(t *testing.T) {
	ctx := context.Background()
	store, _, taskID, first := setupFencedTask(t, false)

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	require.Equal(t, first.FencingToken, task.FencingToken)

	runner := &WorkerRunner{
		Mailbox:           NewMailboxService(store),
		HeartbeatInterval: 20 * time.Millisecond,
		LeaseTTL:          time.Minute,
	}
	stop := runner.startHeartbeatLoop(ctx, *task.Assignee, *task)
	time.Sleep(80 * time.Millisecond)
	stop()

	updated, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.NotNil(t, updated.LeaseUntil)
	require.True(t, updated.LeaseUntil.After(time.Now().UTC()), "heartbeat loop must renew the task lease")
	require.Equal(t, first.FencingToken, updated.FencingToken, "renewal must not rotate the fencing token")
}

func TestReleaseRequiresCurrentTokenButCancellationCanRevoke(t *testing.T) {
	ctx := context.Background()
	store, _, taskID, claim := setupFencedTask(t, false)
	registry := NewAgentControlTaskRegistry(store)

	_, err := registry.ReleaseAgentControlTask(ctx, agentcontrol.TaskReleaseRequest{
		ID:       taskID,
		Workflow: agentcontrol.WorkflowSpawnTeam,
		Status:   string(TaskStatusReady),
	})
	require.ErrorIs(t, err, agentcontrol.ErrTaskFencingMismatch,
		"an ordinary release without the active attempt token must not revoke its claim")

	current, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Equal(t, TaskStatusRunning, current.Status)
	require.Equal(t, claim.FencingToken, current.FencingToken)

	cancelled, err := registry.ReleaseAgentControlTask(ctx, agentcontrol.TaskReleaseRequest{
		ID:       taskID,
		Workflow: agentcontrol.WorkflowSpawnTeam,
		Status:   string(TaskStatusCancelled),
		Summary:  "cancelled by control plane",
	})
	require.NoError(t, err, "control-plane cancellation intentionally revokes the current claim")
	require.NotNil(t, cancelled)
	require.Equal(t, string(TaskStatusCancelled), cancelled.Status)
}

func TestFencedLifecycleDoesNotMutateAnotherTeamsTeammate(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	taskTeamID, err := store.CreateRun(ctx, RunRecord{Status: RunStatusActive})
	require.NoError(t, err)
	otherTeamID, err := store.CreateRun(ctx, RunRecord{Status: RunStatusActive})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:     "foreign-mate",
		TeamID: otherTeamID,
		State:  RunWorkerStateBusy,
	})
	require.NoError(t, err)

	registry := NewAgentControlTaskRegistry(store)
	createClaimedTask := func(id, token string) {
		t.Helper()
		assignee := "foreign-mate"
		_, createErr := store.CreateTask(ctx, Task{
			ID:       id,
			TeamID:   taskTeamID,
			Status:   TaskStatusRunning,
			Assignee: &assignee,
		})
		require.NoError(t, createErr)
		_, updateErr := store.db.ExecContext(ctx, `
			UPDATE agent_control_task_records
			SET fencing_token = ?
			WHERE workflow = ? AND task_id = ?
		`, token, agentcontrol.WorkflowSpawnTeam, id)
		require.NoError(t, updateErr)
	}
	assertForeignMateStillBusy := func() {
		t.Helper()
		mate, getErr := store.GetRunWorker(ctx, "foreign-mate")
		require.NoError(t, getErr)
		require.NotNil(t, mate)
		require.Equal(t, RunWorkerStateBusy, mate.State)
	}

	createClaimedTask("task-cross-team-release", "release-token")
	_, err = registry.ReleaseAgentControlTask(ctx, agentcontrol.TaskReleaseRequest{
		ID:           "task-cross-team-release",
		Workflow:     agentcontrol.WorkflowSpawnTeam,
		Status:       string(TaskStatusReady),
		FencingToken: "release-token",
	})
	require.NoError(t, err)
	assertForeignMateStillBusy()

	createClaimedTask("task-cross-team-retry", "retry-token")
	_, err = registry.RetryAgentControlTask(ctx, agentcontrol.TaskRetryRequest{
		ID:           "task-cross-team-retry",
		Workflow:     agentcontrol.WorkflowSpawnTeam,
		Status:       string(TaskStatusReady),
		FencingToken: "retry-token",
	})
	require.NoError(t, err)
	assertForeignMateStillBusy()

	createClaimedTask("task-cross-team-block", "block-token")
	_, err = registry.BlockAgentControlTask(ctx, agentcontrol.TaskBlockRequest{
		ID:           "task-cross-team-block",
		Workflow:     agentcontrol.WorkflowSpawnTeam,
		Summary:      "blocked",
		FencingToken: "block-token",
	})
	require.NoError(t, err)
	assertForeignMateStillBusy()
}

func TestFencedLifecycleRollsBackTaskWhenTeammateUpdateFails(t *testing.T) {
	for _, action := range []string{"block", "terminal"} {
		t.Run(action, func(t *testing.T) {
			ctx := context.Background()
			store, _, taskID, claim := setupFencedTask(t, false)
			_, err := store.db.ExecContext(ctx, `
				CREATE TRIGGER fail_teammate_state_update
				BEFORE UPDATE OF state ON team_run_workers
				WHEN NEW.id = 'mate-a'
				BEGIN
					SELECT RAISE(ABORT, 'injected teammate state failure');
				END;
			`)
			require.NoError(t, err)

			registry := NewAgentControlTaskRegistry(store)
			switch action {
			case "block":
				_, err = registry.BlockAgentControlTask(ctx, agentcontrol.TaskBlockRequest{
					ID:           taskID,
					Workflow:     agentcontrol.WorkflowSpawnTeam,
					Summary:      "blocked",
					FencingToken: claim.FencingToken,
				})
			case "terminal":
				_, err = registry.UpdateAgentControlTaskTerminal(ctx, agentcontrol.TaskTerminalUpdateRequest{
					ID:           taskID,
					Workflow:     agentcontrol.WorkflowSpawnTeam,
					Status:       string(TaskStatusDone),
					Summary:      "completed",
					FencingToken: claim.FencingToken,
				})
			}
			require.ErrorContains(t, err, "injected teammate state failure")

			task, err := store.GetTask(ctx, taskID)
			require.NoError(t, err)
			require.NotNil(t, task)
			require.Equal(t, TaskStatusRunning, task.Status, "task transition must roll back with the teammate update")
			require.Equal(t, claim.FencingToken, task.FencingToken, "the active attempt must remain current")

			mate, err := store.GetRunWorker(ctx, "mate-a")
			require.NoError(t, err)
			require.NotNil(t, mate)
			require.Equal(t, RunWorkerStateBusy, mate.State)
		})
	}
}
