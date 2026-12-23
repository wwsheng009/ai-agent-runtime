package team

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

func newTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	// 内存 DSN 必须唯一：粗粒度时钟下同一 tick 内建的两个 store 会共享
	// cache=shared 库，测试之间互相看到对方的 team/task 行。
	dsn := "file:team_test_" + uuid.NewString() + "?mode=memory&cache=shared"
	store, err := NewSQLiteStore(&StoreConfig{DSN: dsn})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

type cancelAwareSessionClient struct {
	cancel func()
	result *SessionResult
}

func (c *cancelAwareSessionClient) SubmitPrompt(ctx context.Context, sessionID, prompt string, runMeta *RunMeta) (*SessionResult, error) {
	if c.cancel != nil {
		c.cancel()
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(20 * time.Millisecond):
	}
	return c.result, nil
}

type notifyingClaimStore struct {
	Store
	claimed chan struct{}
	once    sync.Once
}

func newNotifyingClaimStore(store Store) *notifyingClaimStore {
	return &notifyingClaimStore{
		Store:   store,
		claimed: make(chan struct{}),
	}
}

func (s *notifyingClaimStore) ClaimTask(ctx context.Context, id string, assignee string, leaseUntil time.Time, expectedVersion int64) (bool, error) {
	claimed, err := s.Store.ClaimTask(ctx, id, assignee, leaseUntil, expectedVersion)
	if claimed {
		s.once.Do(func() {
			close(s.claimed)
		})
	}
	return claimed, err
}

func (s *notifyingClaimStore) ClaimTaskWithOwnerFence(ctx context.Context, id string, assignee string, leaseUntil time.Time, expectedVersion int64, ownerID, ownerToken string) (bool, error) {
	claimer, ok := s.Store.(agentControlOwnerFencedTaskClaimer)
	if !ok {
		return false, agentcontrol.ErrTaskFencingUnsupported
	}
	claimed, err := claimer.ClaimTaskWithOwnerFence(ctx, id, assignee, leaseUntil, expectedVersion, ownerID, ownerToken)
	if claimed {
		s.once.Do(func() {
			close(s.claimed)
		})
	}
	return claimed, err
}

func (s *notifyingClaimStore) ClaimTaskWithPathClaimsAndOwnerFence(ctx context.Context, task Task, assignee string, leaseUntil time.Time, workspaceRoot, ownerID, ownerToken string) (bool, error) {
	claimer, ok := s.Store.(agentControlOwnerFencedTaskClaimer)
	if !ok {
		return false, agentcontrol.ErrTaskFencingUnsupported
	}
	claimed, err := claimer.ClaimTaskWithPathClaimsAndOwnerFence(ctx, task, assignee, leaseUntil, workspaceRoot, ownerID, ownerToken)
	if claimed {
		s.once.Do(func() {
			close(s.claimed)
		})
	}
	return claimed, err
}

func (s *notifyingClaimStore) WatchMail(ctx context.Context, teamID string) (<-chan MailMessage, func()) {
	if watcher, ok := s.Store.(MailWatcherStore); ok {
		return watcher.WatchMail(ctx, teamID)
	}
	return make(chan MailMessage), func() {}
}

func (s *notifyingClaimStore) LastMailSeq(ctx context.Context, teamID string) (int64, error) {
	if sequencer, ok := s.Store.(MailSequenceStore); ok {
		return sequencer.LastMailSeq(ctx, teamID)
	}
	return 0, nil
}

func (s *notifyingClaimStore) WatchAgentControlWake(ctx context.Context, filter agentcontrol.WakeFilter) (<-chan agentcontrol.WakeEvent, func()) {
	if watcher, ok := s.Store.(agentControlWakeRegistryStore); ok {
		return watcher.WatchAgentControlWake(ctx, filter)
	}
	return make(chan agentcontrol.WakeEvent), func() {}
}

func (s *notifyingClaimStore) LastAgentControlWakeSeq(ctx context.Context, filter agentcontrol.WakeFilter) (int64, error) {
	if sequencer, ok := s.Store.(agentControlWakeRegistryStore); ok {
		return sequencer.LastAgentControlWakeSeq(ctx, filter)
	}
	return 0, nil
}

type testAgentControlTaskWakeSource struct {
	events chan agentcontrol.TaskWakeEvent
	mu     sync.Mutex
	seq    int64
}

func newTestAgentControlTaskWakeSource() *testAgentControlTaskWakeSource {
	return &testAgentControlTaskWakeSource{
		events: make(chan agentcontrol.TaskWakeEvent, 1),
	}
}

func (s *testAgentControlTaskWakeSource) WatchAgentControlTaskWake(ctx context.Context, filter agentcontrol.TaskWakeFilter) (<-chan agentcontrol.TaskWakeEvent, func()) {
	return s.events, func() {}
}

func (s *testAgentControlTaskWakeSource) LastAgentControlTaskWakeSeq(ctx context.Context, filter agentcontrol.TaskWakeFilter) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq, nil
}

func (s *testAgentControlTaskWakeSource) Wake(teamID, taskID string) {
	s.mu.Lock()
	s.seq++
	seq := s.seq
	s.mu.Unlock()
	s.events <- agentcontrol.TaskWakeEvent{
		Seq:       seq,
		Workflow:  agentcontrol.WorkflowSpawnTeam,
		TeamID:    teamID,
		TaskID:    taskID,
		Kind:      "test.wake",
		Status:    string(TaskStatusReady),
		CreatedAt: time.Now().UTC(),
	}
}

type testAgentControlMailboxWakeSource struct {
	events chan agentcontrol.MailboxWakeEvent
	mu     sync.Mutex
	seq    int64
}

func newTestAgentControlMailboxWakeSource() *testAgentControlMailboxWakeSource {
	return &testAgentControlMailboxWakeSource{
		events: make(chan agentcontrol.MailboxWakeEvent, 1),
	}
}

func (s *testAgentControlMailboxWakeSource) WatchAgentControlMailboxWake(ctx context.Context, filter agentcontrol.MailboxWakeFilter) (<-chan agentcontrol.MailboxWakeEvent, func()) {
	return s.events, func() {}
}

func (s *testAgentControlMailboxWakeSource) LastAgentControlMailboxWakeSeq(ctx context.Context, filter agentcontrol.MailboxWakeFilter) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq, nil
}

func (s *testAgentControlMailboxWakeSource) Wake(teamID string) {
	s.mu.Lock()
	s.seq++
	seq := s.seq
	s.mu.Unlock()
	s.events <- agentcontrol.MailboxWakeEvent{
		Seq:       seq,
		Workflow:  agentcontrol.WorkflowSpawnTeam,
		TeamID:    teamID,
		MessageID: "test-mailbox-wake",
		Kind:      "test.wake",
		CreatedAt: time.Now().UTC(),
	}
}

func TestOrchestratorClaimReadyTasksHonorsMaxWriters(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{MaxWriters: 1})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-a", TeamID: teamID, SessionID: "session-mate-a", State: RunWorkerStateIdle})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-b", TeamID: teamID, SessionID: "session-mate-b", State: RunWorkerStateIdle})
	require.NoError(t, err)

	_, err = store.CreateTask(ctx, Task{
		TeamID:     teamID,
		Title:      "task-1",
		Status:     TaskStatusReady,
		WritePaths: []string{"a.txt"},
	})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		TeamID:     teamID,
		Title:      "task-2",
		Status:     TaskStatusReady,
		WritePaths: []string{"b.txt"},
	})
	require.NoError(t, err)

	orchestrator := NewOrchestrator(store, nil, nil)
	assignments, err := orchestrator.ClaimReadyTasks(ctx, teamID, 0)
	require.NoError(t, err)
	require.Len(t, assignments, 1)

	running, err := store.ListTasks(ctx, TaskFilter{
		TeamID: teamID,
		Status: []TaskStatus{TaskStatusRunning},
	})
	require.NoError(t, err)
	require.Len(t, running, 1)
}

func TestOrchestratorSerializesTasksSharingRuntimeSession(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	for _, mate := range []RunWorker{
		{ID: "mate-a", TeamID: teamID, SessionID: "session-shared", State: RunWorkerStateIdle},
		{ID: "mate-b", TeamID: teamID, SessionID: "session-shared", State: RunWorkerStateIdle},
	} {
		_, err = store.UpsertRunWorker(ctx, mate)
		require.NoError(t, err)
	}
	mateB := "mate-b"
	taskB, err := store.CreateTask(ctx, Task{
		TeamID: teamID, Title: "pinned to mate-b", Status: TaskStatusReady, Assignee: &mateB,
		WritePaths: []string{"workspace/file-b.txt"},
	})
	require.NoError(t, err)
	mateA := "mate-a"
	_, err = store.CreateTask(ctx, Task{
		TeamID: teamID, Title: "pinned to mate-a", Status: TaskStatusReady, Assignee: &mateA,
		WritePaths: []string{"workspace/file-a.txt"},
	})
	require.NoError(t, err)

	orchestrator := NewOrchestrator(store, NewPathClaimManager(store, "workspace"), nil)
	first, err := orchestrator.ClaimReadyTasks(ctx, teamID, 0)
	require.NoError(t, err)
	require.Len(t, first, 1)
	require.Equal(t, taskB, first[0].Task.ID)
	require.Equal(t, "mate-b", first[0].Worker.ID)

	ready, err := store.ListTasks(ctx, TaskFilter{TeamID: teamID, Status: []TaskStatus{TaskStatusReady}})
	require.NoError(t, err)
	require.Len(t, ready, 1, "another alias of the active runtime session must remain queued")

	require.NoError(t, orchestrator.CompleteTask(ctx, first[0], "done"))
	second, err := orchestrator.ClaimReadyTasks(ctx, teamID, 0)
	require.NoError(t, err)
	require.Len(t, second, 1)
	require.Equal(t, "mate-a", second[0].Worker.ID)
}

func TestOrchestratorSerializesRuntimeSessionAcrossTeams(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamA, err := store.CreateRun(ctx, RunRecord{ID: "team-session-a"})
	require.NoError(t, err)
	teamB, err := store.CreateRun(ctx, RunRecord{ID: "team-session-b"})
	require.NoError(t, err)
	for _, mate := range []RunWorker{
		{ID: "mate-team-a", TeamID: teamA, SessionID: "session-shared", State: RunWorkerStateIdle},
		{ID: "mate-team-b", TeamID: teamB, SessionID: "session-shared", State: RunWorkerStateIdle},
	} {
		_, err = store.UpsertRunWorker(ctx, mate)
		require.NoError(t, err)
	}
	taskA, err := store.CreateTask(ctx, Task{ID: "task-team-a", TeamID: teamA, Status: TaskStatusReady})
	require.NoError(t, err)
	taskB, err := store.CreateTask(ctx, Task{ID: "task-team-b", TeamID: teamB, Status: TaskStatusReady})
	require.NoError(t, err)

	orchestratorA := NewOrchestrator(store, nil, nil)
	orchestratorB := NewOrchestrator(store, nil, nil)
	first, err := orchestratorA.ClaimReadyTasks(ctx, teamA, 0)
	require.NoError(t, err)
	require.Len(t, first, 1)
	require.Equal(t, taskA, first[0].Task.ID)

	blocked, err := orchestratorB.ClaimReadyTasks(ctx, teamB, 0)
	require.NoError(t, err)
	require.Empty(t, blocked, "a second Team must not claim a busy runtime session")
	queued, err := store.GetTask(ctx, taskB)
	require.NoError(t, err)
	require.NotNil(t, queued)
	require.Equal(t, TaskStatusReady, queued.Status)

	require.NoError(t, orchestratorA.CompleteTask(ctx, first[0], "done"))
	second, err := orchestratorB.ClaimReadyTasks(ctx, teamB, 0)
	require.NoError(t, err)
	require.Len(t, second, 1, "the waiting Team can claim the session after the prior task completes")
	require.Equal(t, taskB, second[0].Task.ID)
}

func TestOrchestratorKeepsDistinctRuntimeSessionsParallel(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	for _, mate := range []RunWorker{
		{ID: "mate-a", TeamID: teamID, SessionID: "session-a", State: RunWorkerStateIdle},
		{ID: "mate-b", TeamID: teamID, SessionID: "session-b", State: RunWorkerStateIdle},
	} {
		_, err = store.UpsertRunWorker(ctx, mate)
		require.NoError(t, err)
	}
	_, err = store.CreateTask(ctx, Task{ID: "task-a", TeamID: teamID, Status: TaskStatusReady})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{ID: "task-b", TeamID: teamID, Status: TaskStatusReady})
	require.NoError(t, err)

	assignments, err := NewOrchestrator(store, nil, nil).ClaimReadyTasks(ctx, teamID, 0)
	require.NoError(t, err)
	require.Len(t, assignments, 2)
	require.NotEqual(t, assignments[0].Worker.SessionID, assignments[1].Worker.SessionID)
}

func TestOrchestratorExecuteAssignmentCompletesAfterCallerContextCanceled(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, Task{
		ID:       "task-1",
		TeamID:   teamID,
		Title:    "task-1",
		Status:   TaskStatusRunning,
		Assignee: stringPtr("mate-1"),
	})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "session-1",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner := &WorkerRunner{
		Sessions: &cancelAwareSessionClient{
			cancel: cancel,
			result: &SessionResult{
				Success: true,
				Output:  "```json\n{\"task_status\":\"done\",\"summary\":\"all done\"}\n```",
			},
		},
	}
	orchestrator := &Orchestrator{
		Store:  store,
		Runner: runner,
	}

	orchestrator.executeAssignment(runCtx, teamID, Assignment{
		Task: Task{
			ID:       taskID,
			TeamID:   teamID,
			Title:    "task-1",
			Status:   TaskStatusRunning,
			Assignee: stringPtr("mate-1"),
		},
		Worker: RunWorker{
			ID:        "mate-1",
			TeamID:    teamID,
			SessionID: "session-1",
			State:     RunWorkerStateBusy,
		},
	})

	task, err := store.GetTask(context.Background(), taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, TaskStatusDone, task.Status)
	assert.Equal(t, "all done", task.Summary)

	mate, err := store.GetRunWorker(context.Background(), "mate-1")
	require.NoError(t, err)
	require.NotNil(t, mate)
	assert.Equal(t, RunWorkerStateIdle, mate.State)
}

func TestOrchestratorClaimReadyTasksHonorsExpertConcurrencyLimit(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-active", TeamID: teamID, State: RunWorkerStateBusy})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-a", TeamID: teamID, SessionID: "session-mate-a", State: RunWorkerStateIdle})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-b", TeamID: teamID, SessionID: "session-mate-b", State: RunWorkerStateIdle})
	require.NoError(t, err)

	activeAssignee := "mate-active"
	leaseUntil := time.Now().UTC().Add(time.Minute)
	_, err = store.CreateTask(ctx, Task{
		TeamID:     teamID,
		Title:      "active expert",
		Status:     TaskStatusRunning,
		Difficulty: TaskDifficultyExpert,
		Assignee:   &activeAssignee,
		LeaseUntil: &leaseUntil,
	})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		TeamID:     teamID,
		Title:      "ready expert",
		Status:     TaskStatusReady,
		Difficulty: TaskDifficultyExpert,
	})
	require.NoError(t, err)
	normalTaskID, err := store.CreateTask(ctx, Task{
		TeamID:     teamID,
		Title:      "ready normal",
		Status:     TaskStatusReady,
		Difficulty: TaskDifficultyNormal,
	})
	require.NoError(t, err)

	orchestrator := NewOrchestrator(store, nil, nil)
	orchestrator.ExpertConcurrencyLimit = 1
	assignments, err := orchestrator.ClaimReadyTasks(ctx, teamID, 0)
	require.NoError(t, err)
	require.Len(t, assignments, 1)
	require.Equal(t, normalTaskID, assignments[0].Task.ID)

	running, err := store.ListTasks(ctx, TaskFilter{
		TeamID: teamID,
		Status: []TaskStatus{TaskStatusRunning},
	})
	require.NoError(t, err)
	expertRunning := 0
	normalRunning := 0
	for _, task := range running {
		switch task.Difficulty {
		case TaskDifficultyExpert:
			expertRunning++
		case TaskDifficultyNormal:
			normalRunning++
		}
	}
	require.Equal(t, 1, expertRunning)
	require.Equal(t, 1, normalRunning)
}

func TestOrchestratorClaimReadyTasksRespectsPinnedAssignee(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-a", TeamID: teamID, SessionID: "session-mate-a", State: RunWorkerStateIdle})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-b", TeamID: teamID, SessionID: "session-mate-b", State: RunWorkerStateIdle})
	require.NoError(t, err)

	assignee := "mate-b"
	_, err = store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "pinned",
		Status:   TaskStatusReady,
		Assignee: &assignee,
	})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "unassigned",
		Status: TaskStatusReady,
	})
	require.NoError(t, err)

	orchestrator := NewOrchestrator(store, nil, nil)
	assignments, err := orchestrator.ClaimReadyTasks(ctx, teamID, 1)
	require.NoError(t, err)
	require.Len(t, assignments, 1)
	require.Equal(t, assignee, assignments[0].Worker.ID)
}

// A concurrency cap must limit how many teammates work at once, not which
// roster entries may claim. Pinning a ready task to a teammate that is not the
// first idle entry used to strand that task forever.
func TestOrchestratorClaimReadyTasksClaimsPinnedTaskBeyondRosterCapacity(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{MaxTeammates: 1, MaxWriters: 1})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-first", TeamID: teamID, SessionID: "session-mate-first", State: RunWorkerStateIdle})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-second", TeamID: teamID, SessionID: "session-mate-second", State: RunWorkerStateIdle})
	require.NoError(t, err)

	assignee := "mate-second"
	secondTaskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "pinned to second teammate",
		Status:   TaskStatusReady,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	orchestrator := NewOrchestrator(store, nil, nil)
	assignments, err := orchestrator.ClaimReadyTasks(ctx, teamID, 0)
	require.NoError(t, err)
	require.Len(t, assignments, 1)
	require.Equal(t, secondTaskID, assignments[0].Task.ID)
	require.Equal(t, assignee, assignments[0].Worker.ID)

	// The concurrency cap still applies: one teammate is busy, so the other
	// ready task cannot start in the same window.
	_, err = store.CreateTask(ctx, Task{TeamID: teamID, Title: "queued", Status: TaskStatusReady})
	require.NoError(t, err)
	more, err := orchestrator.ClaimReadyTasks(ctx, teamID, 0)
	require.NoError(t, err)
	require.Empty(t, more)
}

func TestOrchestratorClaimReadyTasksWithClaimsCreatesPathClaim(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-a", TeamID: teamID, SessionID: "session-mate-a", State: RunWorkerStateIdle})
	require.NoError(t, err)

	taskID, err := store.CreateTask(ctx, Task{
		TeamID:     teamID,
		Title:      "claimed-with-paths",
		Status:     TaskStatusReady,
		WritePaths: []string{"src/file.txt"},
	})
	require.NoError(t, err)

	claims := NewPathClaimManager(store, "workspace")
	orchestrator := NewOrchestrator(store, claims, nil)
	assignments, err := orchestrator.ClaimReadyTasks(ctx, teamID, 0)
	require.NoError(t, err)
	require.Len(t, assignments, 1)
	require.Equal(t, taskID, assignments[0].Task.ID)
	require.Equal(t, "mate-a", assignments[0].Worker.ID)

	pathClaims, err := store.ListPathClaims(ctx, teamID)
	require.NoError(t, err)
	require.Len(t, pathClaims, 1)
	assert.Equal(t, "workspace/src/file.txt", pathClaims[0].Path)
	assert.Equal(t, PathClaimWrite, pathClaims[0].Mode)

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	require.Equal(t, TaskStatusRunning, task.Status)
	require.NotNil(t, task.Assignee)
	assert.Equal(t, "mate-a", *task.Assignee)
}

func TestOrchestratorRunStopsWhenTeamNotActive(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{
		Status: RunStatusDone,
	})
	require.NoError(t, err)

	runCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	orchestrator := NewOrchestrator(store, nil, nil)
	orchestrator.TickInterval = 10 * time.Millisecond
	require.NoError(t, orchestrator.Run(runCtx, teamID))
}

func TestOrchestratorClaimReadyTasksDoesNotClaimForInactiveTeam(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{Status: RunStatusPaused})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-paused",
		TeamID:    teamID,
		SessionID: "session-paused",
		State:     RunWorkerStateIdle,
	})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "must remain queued",
		Status: TaskStatusPending,
	})
	require.NoError(t, err)

	assignments, err := NewOrchestrator(store, nil, nil).ClaimReadyTasks(ctx, teamID, 0)
	require.NoError(t, err)
	require.Empty(t, assignments)

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	require.Equal(t, TaskStatusPending, task.Status)
	mate, err := store.GetRunWorker(ctx, "mate-paused")
	require.NoError(t, err)
	require.NotNil(t, mate)
	require.Equal(t, RunWorkerStateIdle, mate.State)
}

func TestOrchestratorRunTicksImmediately(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-a", TeamID: teamID, SessionID: "session-mate-a", State: RunWorkerStateIdle})
	require.NoError(t, err)
	_, err = store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "ready task",
		Status: TaskStatusReady,
	})
	require.NoError(t, err)

	claimStore := newNotifyingClaimStore(store)
	orchestrator := NewOrchestrator(claimStore, nil, nil)
	orchestrator.TickInterval = time.Hour
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- orchestrator.Run(runCtx, teamID)
	}()

	select {
	case <-claimStore.claimed:
	case err := <-errCh:
		t.Fatalf("orchestrator exited before claiming a ready task: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("orchestrator did not claim a ready task immediately")
	}

	cancel()
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("orchestrator did not stop after context cancellation")
	}
}

func TestOrchestratorRunWithWakeProcessesReadyTaskBeforeFallbackTick(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-a", TeamID: teamID, SessionID: "session-mate-a", State: RunWorkerStateIdle})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-b", TeamID: teamID, State: RunWorkerStateBusy})
	require.NoError(t, err)
	assignee := "mate-b"
	_, err = store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "already running task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	claimStore := newNotifyingClaimStore(store)
	orchestrator := NewOrchestrator(claimStore, nil, nil)
	orchestrator.TickInterval = time.Hour
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	wake := make(chan struct{}, 1)

	errCh := make(chan error, 1)
	go func() {
		errCh <- orchestrator.RunWithWake(runCtx, teamID, wake)
	}()

	time.Sleep(25 * time.Millisecond)
	_, err = store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "wake task",
		Status: TaskStatusReady,
	})
	require.NoError(t, err)
	wake <- struct{}{}

	select {
	case <-claimStore.claimed:
	case err := <-errCh:
		t.Fatalf("orchestrator exited before wake task was claimed: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("orchestrator did not claim wake task before fallback tick")
	}

	cancel()
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("orchestrator did not stop after context cancellation")
	}
}

func TestOrchestratorRunWakesFromMailboxSequenceBeforeFallbackTick(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-a", TeamID: teamID, SessionID: "session-mate-a", State: RunWorkerStateIdle})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-b", TeamID: teamID, State: RunWorkerStateBusy})
	require.NoError(t, err)
	assignee := "mate-b"
	_, err = store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "already running task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	claimStore := newNotifyingClaimStore(store)
	orchestrator := NewOrchestrator(claimStore, nil, nil)
	orchestrator.TickInterval = time.Hour
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- orchestrator.Run(runCtx, teamID)
	}()

	time.Sleep(25 * time.Millisecond)
	_, err = store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "mailbox wake task",
		Status: TaskStatusReady,
	})
	require.NoError(t, err)
	_, err = store.InsertMail(ctx, MailMessage{
		TeamID:    teamID,
		FromAgent: "lead",
		ToAgent:   "orchestrator",
		Kind:      "wake",
		Body:      "ready task added",
	})
	require.NoError(t, err)

	select {
	case <-claimStore.claimed:
	case err := <-errCh:
		t.Fatalf("orchestrator exited before mailbox wake task was claimed: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("orchestrator did not claim mailbox wake task before fallback tick")
	}

	cancel()
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("orchestrator did not stop after context cancellation")
	}
}

func TestOrchestratorRunUsesAgentControlMailboxWakeSourceBeforeFallbackTick(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-a", TeamID: teamID, SessionID: "session-mate-a", State: RunWorkerStateIdle})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-b", TeamID: teamID, State: RunWorkerStateBusy})
	require.NoError(t, err)
	assignee := "mate-b"
	_, err = store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "already running task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	claimStore := newNotifyingClaimStore(store)
	wakeSource := newTestAgentControlMailboxWakeSource()
	orchestrator := NewOrchestrator(claimStore, nil, nil)
	orchestrator.MailboxWake = wakeSource
	orchestrator.TickInterval = time.Hour
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- orchestrator.Run(runCtx, teamID)
	}()

	time.Sleep(25 * time.Millisecond)
	_, err = store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "agent-control mailbox wake task",
		Status: TaskStatusReady,
	})
	require.NoError(t, err)
	wakeSource.Wake(teamID)

	select {
	case <-claimStore.claimed:
	case err := <-errCh:
		t.Fatalf("orchestrator exited before AgentControl mailbox wake task was claimed: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("orchestrator did not claim AgentControl mailbox wake task before fallback tick")
	}

	cancel()
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("orchestrator did not stop after context cancellation")
	}
}

func TestOrchestratorRunUsesGlobalMailboxWakeBeforeFallbackTick(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	globalStore, err := agentcontrol.NewSQLiteGlobalMailboxRegistryStore(&agentcontrol.GlobalMailboxStoreConfig{
		Path: filepath.Join(t.TempDir(), "agent-control-mailbox.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = globalStore.Close() })
	store.SetGlobalMailboxWriter(globalStore)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-a", TeamID: teamID, SessionID: "session-mate-a", State: RunWorkerStateIdle})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-b", TeamID: teamID, State: RunWorkerStateBusy})
	require.NoError(t, err)
	assignee := "mate-b"
	_, err = store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "already running task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	claimStore := newNotifyingClaimStore(store)
	orchestrator := NewOrchestrator(claimStore, nil, nil)
	orchestrator.MailboxWake = globalStore
	orchestrator.TickInterval = time.Hour
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- orchestrator.Run(runCtx, teamID)
	}()

	time.Sleep(25 * time.Millisecond)
	_, err = store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "global mailbox wake task",
		Status: TaskStatusReady,
	})
	require.NoError(t, err)
	_, err = store.InsertMail(ctx, MailMessage{
		TeamID:    teamID,
		FromAgent: "lead",
		ToAgent:   "orchestrator",
		Kind:      "wake",
		Body:      "ready task added",
	})
	require.NoError(t, err)

	select {
	case <-claimStore.claimed:
	case err := <-errCh:
		t.Fatalf("orchestrator exited before global mailbox wake task was claimed: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("orchestrator did not claim global mailbox wake task before fallback tick")
	}

	cancel()
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("orchestrator did not stop after context cancellation")
	}
}

func TestOrchestratorRunWakesFromTaskSignalBeforeFallbackTick(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-a", TeamID: teamID, SessionID: "session-mate-a", State: RunWorkerStateIdle})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-b", TeamID: teamID, State: RunWorkerStateBusy})
	require.NoError(t, err)
	assignee := "mate-b"
	_, err = store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "already running task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	claimStore := newNotifyingClaimStore(store)
	orchestrator := NewOrchestrator(claimStore, nil, nil)
	orchestrator.TickInterval = time.Hour
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- orchestrator.Run(runCtx, teamID)
	}()

	time.Sleep(25 * time.Millisecond)
	_, err = store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "task-signal wake task",
		Status: TaskStatusReady,
	})
	require.NoError(t, err)

	select {
	case <-claimStore.claimed:
	case err := <-errCh:
		t.Fatalf("orchestrator exited before task signal wake task was claimed: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("orchestrator did not claim task signal wake task before fallback tick")
	}

	cancel()
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("orchestrator did not stop after context cancellation")
	}
}

func TestOrchestratorRunUsesAgentControlTaskWakeSourceBeforeFallbackTick(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)

	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-a", TeamID: teamID, SessionID: "session-mate-a", State: RunWorkerStateIdle})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{ID: "mate-b", TeamID: teamID, State: RunWorkerStateBusy})
	require.NoError(t, err)
	assignee := "mate-b"
	_, err = store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "already running task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	claimStore := newNotifyingClaimStore(store)
	wakeSource := newTestAgentControlTaskWakeSource()
	orchestrator := NewOrchestrator(claimStore, nil, nil)
	orchestrator.TaskWake = wakeSource
	orchestrator.TickInterval = time.Hour
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- orchestrator.Run(runCtx, teamID)
	}()

	time.Sleep(25 * time.Millisecond)
	taskID, err := store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "agent-control wake task",
		Status: TaskStatusReady,
	})
	require.NoError(t, err)
	wakeSource.Wake(teamID, taskID)

	select {
	case <-claimStore.claimed:
	case err := <-errCh:
		t.Fatalf("orchestrator exited before AgentControl wake task was claimed: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("orchestrator did not claim AgentControl wake task before fallback tick")
	}

	cancel()
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("orchestrator did not stop after context cancellation")
	}
}

func TestOrchestratorExecuteAssignmentBlocksTaskAndReplans(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "blocked task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	orchestrator := NewOrchestrator(store, nil, nil)
	orchestrator.Mailbox = NewMailboxService(store)
	orchestrator.Runner = &WorkerRunner{
		Sessions: &staticSessionClient{
			result: &SessionResult{
				Success: true,
				Output:  "```json\n{\"task_status\":\"blocked\",\"summary\":\"waiting on architecture review\",\"blocker\":\"need architecture review\"}\n```",
			},
		},
	}
	orchestrator.LeadPlanner = &LeadPlanner{
		Sessions: &staticSessionClient{
			result: &SessionResult{
				Success: true,
				Output:  `{"tasks":[{"id":"task-followup","title":"follow up","goal":"collect missing info"}]}`,
			},
		},
		Store: store,
	}

	orchestrator.executeAssignment(ctx, teamID, Assignment{
		Task: Task{
			ID:     taskID,
			TeamID: teamID,
			Title:  "blocked task",
		},
		Worker: RunWorker{
			ID:        "mate-1",
			TeamID:    teamID,
			SessionID: "mate-session",
		},
	})

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, TaskStatusBlocked, task.Status)

	mate, err := store.GetRunWorker(ctx, "mate-1")
	require.NoError(t, err)
	require.NotNil(t, mate)
	assert.Equal(t, RunWorkerStateBlocked, mate.State)

	tasks, err := store.ListTasks(ctx, TaskFilter{TeamID: teamID})
	require.NoError(t, err)
	require.Len(t, tasks, 2)
}

func TestOrchestratorBlockedReplanFollowupClaimsDifferentIdleTeammate(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session-1",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-2",
		TeamID:    teamID,
		SessionID: "mate-session-2",
		State:     RunWorkerStateIdle,
	})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "blocked task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	orchestrator := NewOrchestrator(store, nil, nil)
	orchestrator.Mailbox = NewMailboxService(store)
	orchestrator.Runner = &WorkerRunner{
		Sessions: &staticSessionClient{
			result: &SessionResult{
				Success: true,
				Output:  "```json\n{\"task_status\":\"blocked\",\"summary\":\"waiting on architecture review\",\"blocker\":\"need architecture review\"}\n```",
			},
		},
	}
	orchestrator.LeadPlanner = &LeadPlanner{
		Sessions: &staticSessionClient{
			result: &SessionResult{
				Success: true,
				Output:  `{"tasks":[{"id":"task-followup","title":"follow up","goal":"collect missing info"}]}`,
			},
		},
		Store: store,
	}

	orchestrator.executeAssignment(ctx, teamID, Assignment{
		Task: Task{
			ID:     taskID,
			TeamID: teamID,
			Title:  "blocked task",
		},
		Worker: RunWorker{
			ID:        "mate-1",
			TeamID:    teamID,
			SessionID: "mate-session-1",
		},
	})

	assignments, err := orchestrator.ClaimReadyTasks(ctx, teamID, 0)
	require.NoError(t, err)
	require.Len(t, assignments, 1)
	assert.Equal(t, "follow up", assignments[0].Task.Title)
	assert.Equal(t, "mate-2", assignments[0].Worker.ID)

	followupTasks, err := store.ListTasks(ctx, TaskFilter{TeamID: teamID})
	require.NoError(t, err)
	var followupTask *Task
	for i := range followupTasks {
		if followupTasks[i].Title == "follow up" {
			followupTask = &followupTasks[i]
			break
		}
	}
	require.NotNil(t, followupTask)
	assert.Equal(t, TaskStatusRunning, followupTask.Status)
	require.NotNil(t, followupTask.Assignee)
	assert.Equal(t, "mate-2", *followupTask.Assignee)

	mate1, err := store.GetRunWorker(ctx, "mate-1")
	require.NoError(t, err)
	require.NotNil(t, mate1)
	assert.Equal(t, RunWorkerStateBlocked, mate1.State)

	mate2, err := store.GetRunWorker(ctx, "mate-2")
	require.NoError(t, err)
	require.NotNil(t, mate2)
	assert.Equal(t, RunWorkerStateBusy, mate2.State)
}

func TestOrchestratorExecuteAssignmentFailsProtocolErrorOutput(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "protocol task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	orchestrator := NewOrchestrator(store, nil, nil)
	orchestrator.Runner = &WorkerRunner{
		Sessions: &staticSessionClient{
			result: &SessionResult{
				Success: true,
				Output:  "blocked: waiting on architecture review",
			},
		},
	}

	orchestrator.executeAssignment(ctx, teamID, Assignment{
		Task: Task{
			ID:     taskID,
			TeamID: teamID,
			Title:  "protocol task",
		},
		Worker: RunWorker{
			ID:        "mate-1",
			TeamID:    teamID,
			SessionID: "mate-session",
		},
	})

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, TaskStatusFailed, task.Status)
	assert.Contains(t, task.Summary, "protocol error")

	mate, err := store.GetRunWorker(ctx, "mate-1")
	require.NoError(t, err)
	require.NotNil(t, mate)
	assert.Equal(t, RunWorkerStateIdle, mate.State)
}

func TestOrchestratorExecuteAssignmentBlocksStrictRouteFailure(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:     teamID,
		Title:      "strict route task",
		Status:     TaskStatusRunning,
		Assignee:   &assignee,
		Difficulty: TaskDifficultyExpert,
	})
	require.NoError(t, err)

	control := &capturingTaskTriggerClient{
		result: &SessionResult{
			Success: true,
			Output:  "should not run",
		},
	}
	orchestrator := NewOrchestrator(store, nil, nil)
	orchestrator.Runner = &WorkerRunner{
		AgentControl: control,
		RouteResolver: &staticTaskRouteResolver{
			resolution: &TaskRouteResolution{
				Strict: true,
				Route: &TaskExecutionRoute{
					Difficulty: TaskDifficultyExpert,
					Source:     "difficulty_level",
				},
			},
			err: assert.AnError,
		},
	}

	orchestrator.executeAssignment(ctx, teamID, Assignment{
		Task: Task{
			ID:         taskID,
			TeamID:     teamID,
			Title:      "strict route task",
			Difficulty: TaskDifficultyExpert,
		},
		Worker: RunWorker{
			ID:        "mate-1",
			TeamID:    teamID,
			SessionID: "mate-session",
		},
	})

	assert.False(t, control.called)
	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, TaskStatusBlocked, task.Status)
	assert.Contains(t, task.Summary, assert.AnError.Error())
	require.NotNil(t, task.Assignee)
	assert.Equal(t, "mate-1", *task.Assignee)
	assert.Nil(t, task.LeaseUntil)

	mate, err := store.GetRunWorker(ctx, "mate-1")
	require.NoError(t, err)
	require.NotNil(t, mate)
	assert.Equal(t, RunWorkerStateBlocked, mate.State)

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	require.NotEmpty(t, events)
	var blocked TeamEventRecord
	for _, event := range events {
		if event.Type == "task.blocked" {
			blocked = event
			break
		}
	}
	require.Equal(t, "task.blocked", blocked.Type)
	assert.Equal(t, "difficulty_level", blocked.Payload["route_source"])
}

func TestOrchestratorExecuteAssignmentPublishesPromptPreflightFailureMetadata(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)
	taskID, err := store.CreateTask(ctx, Task{
		TeamID: teamID,
		Title:  "preflight task",
		Status: TaskStatusRunning,
	})
	require.NoError(t, err)

	orchestrator := NewOrchestrator(store, nil, nil)
	orchestrator.Runner = &WorkerRunner{
		RouteResolver: &staticTaskRouteResolver{
			resolution: &TaskRouteResolution{
				Route: &TaskExecutionRoute{
					Difficulty:      TaskDifficultyHard,
					Provider:        "remote-strong",
					Model:           "strong-model",
					ReasoningEffort: "high",
					Source:          "difficulty_level",
					Warnings:        []string{"provider_fallback_parent"},
				},
			},
		},
		AgentControl: &capturingTaskTriggerClient{
			result: &SessionResult{
				Success:   false,
				Error:     "prompt preflight budget exceeded",
				TraceID:   "trace-team-preflight",
				ErrorType: "prompt_preflight",
				ErrorMetadata: map[string]interface{}{
					"failure_reason_code":               "prompt_still_exceeds_budget_after_compaction",
					"replacement_history_applied":       true,
					"replacement_history_available":     true,
					"replacement_history_message_count": 4,
				},
			},
			err: assert.AnError,
		},
	}
	orchestrator.Events = NewTeamEventBus()

	var failedEvent *TeamEvent
	orchestrator.Events.Subscribe("task.failed", func(event TeamEvent) {
		cloned := event
		failedEvent = &cloned
	})

	orchestrator.executeAssignment(ctx, teamID, Assignment{
		Task: Task{
			ID:     taskID,
			TeamID: teamID,
			Title:  "preflight task",
		},
		Worker: RunWorker{
			ID:        "mate-1",
			TeamID:    teamID,
			SessionID: "mate-session",
		},
	})

	require.NotNil(t, failedEvent)
	assert.Equal(t, "task.failed", failedEvent.Type)
	assert.Equal(t, "trace-team-preflight", failedEvent.Payload["trace_id"])
	assert.Equal(t, "prompt_preflight", failedEvent.Payload["error_type"])
	assert.Equal(t, "prompt_still_exceeds_budget_after_compaction", failedEvent.Payload["failure_reason_code"])
	assert.Equal(t, true, failedEvent.Payload["replacement_history_applied"])
	assert.Equal(t, "remote-strong", failedEvent.Payload["route_provider"])
	assert.Equal(t, "strong-model", failedEvent.Payload["route_model"])
	assert.Equal(t, "high", failedEvent.Payload["route_reasoning_effort"])
	assert.Equal(t, "difficulty_level", failedEvent.Payload["route_source"])
}

func TestOrchestratorExecuteAssignmentMarksTeamDoneWhenLastTaskCompletes(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		Status:        RunStatusActive,
		LeadSessionID: "lead-session",
	})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "final task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	orchestrator := NewOrchestrator(store, nil, nil)
	orchestrator.Runner = &WorkerRunner{
		Sessions: &staticSessionClient{
			result: &SessionResult{
				Success: true,
				Output:  "```json\n{\"task_status\":\"done\",\"summary\":\"all done\"}\n```",
			},
		},
	}
	orchestrator.LeadPlanner = &LeadPlanner{
		Sessions: &staticSessionClient{
			result: &SessionResult{
				Success: true,
				Output:  "lead summary",
			},
		},
		Store: store,
	}

	orchestrator.executeAssignment(ctx, teamID, Assignment{
		Task: Task{
			ID:     taskID,
			TeamID: teamID,
			Title:  "final task",
		},
		Worker: RunWorker{
			ID:        "mate-1",
			TeamID:    teamID,
			SessionID: "mate-session",
		},
	})

	task, err := store.GetTask(ctx, taskID)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, TaskStatusDone, task.Status)

	teamRecord, err := store.GetRun(ctx, teamID)
	require.NoError(t, err)
	require.NotNil(t, teamRecord)
	assert.Equal(t, RunStatusDone, teamRecord.Status)

	events, err := store.ListTeamEvents(ctx, TeamEventFilter{TeamID: teamID})
	require.NoError(t, err)
	require.Len(t, events, 4)
	assert.Equal(t, "task.started", events[0].Type)
	assert.Equal(t, "task.completed", events[1].Type)
	assert.Equal(t, "all done", events[1].Payload["summary"])
	assert.Equal(t, "team.completed", events[2].Type)
	assert.Equal(t, "done", events[2].Payload["status"])
	assert.Equal(t, "team.summary", events[3].Type)
	assert.Equal(t, "lead summary", events[3].Payload["summary"])
}

func TestOrchestratorExecuteAssignmentSendsLeadProgressMailbox(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	teamID, err := store.CreateRun(ctx, RunRecord{
		Status: RunStatusActive,
	})
	require.NoError(t, err)
	_, err = store.UpsertRunWorker(ctx, RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "mate-session",
		State:     RunWorkerStateBusy,
	})
	require.NoError(t, err)
	assignee := "mate-1"
	taskID, err := store.CreateTask(ctx, Task{
		TeamID:   teamID,
		Title:    "final task",
		Status:   TaskStatusRunning,
		Assignee: &assignee,
	})
	require.NoError(t, err)

	orchestrator := NewOrchestrator(store, nil, nil)
	orchestrator.Mailbox = NewMailboxService(store)
	orchestrator.Runner = &WorkerRunner{
		Sessions: &staticSessionClient{
			result: &SessionResult{
				Success: true,
				Output:  "```json\n{\"task_status\":\"done\",\"summary\":\"all done\"}\n```",
			},
		},
	}

	orchestrator.executeAssignment(ctx, teamID, Assignment{
		Task: Task{
			ID:     taskID,
			TeamID: teamID,
			Title:  "final task",
		},
		Worker: RunWorker{
			ID:        "mate-1",
			TeamID:    teamID,
			SessionID: "mate-session",
		},
	})

	messages, err := store.ListMail(ctx, MailFilter{TeamID: teamID})
	require.NoError(t, err)
	require.Len(t, messages, 3)
	byKind := map[string]MailMessage{}
	var terminalSummary *MailMessage
	for _, message := range messages {
		if message.TaskID == nil {
			cloned := message
			terminalSummary = &cloned
			continue
		}
		byKind[message.Kind] = message
	}
	progress, ok := byKind["progress"]
	require.True(t, ok, "expected progress mailbox message")
	assert.Equal(t, "lead", progress.ToAgent)
	assert.Equal(t, "mate-1", progress.FromAgent)
	assert.Equal(t, taskID, *progress.TaskID)
	assert.Contains(t, progress.Body, "Started task")

	done, ok := byKind["done"]
	require.True(t, ok, "expected done mailbox message")
	assert.Equal(t, "lead", done.ToAgent)
	assert.Equal(t, "mate-1", done.FromAgent)
	assert.Equal(t, taskID, *done.TaskID)
	assert.Equal(t, "all done", done.Body)

	require.NotNil(t, terminalSummary, "expected terminal team summary mailbox message")
	assert.Equal(t, "*", terminalSummary.ToAgent)
	assert.Equal(t, "lead", terminalSummary.FromAgent)
	assert.Equal(t, "done", terminalSummary.Kind)
	assert.Contains(t, terminalSummary.Body, "all done")
}
