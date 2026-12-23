package commands

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

func TestSignalHandlerFirstInterruptCancelsActiveTeamRuns(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	runtimeStore := runtimechat.NewInMemoryRuntimeStore(32)
	host := &localChatRuntimeHost{
		TeamStore:    store,
		RuntimeStore: runtimeStore,
		EventStore:   runtimeStore,
	}

	teamID, err := store.CreateRun(ctx, team.RunRecord{
		ID:            "team-signal-interrupt",
		LeadSessionID: "parent-session",
		Status:        team.RunStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	assignee := "mate-1"
	leaseUntil := time.Now().UTC().Add(time.Minute)
	if _, err := store.UpsertRunWorker(ctx, team.RunWorker{
		ID:        assignee,
		TeamID:    teamID,
		SessionID: "child-session",
		State:     team.RunWorkerStateBusy,
	}); err != nil {
		t.Fatalf("UpsertTeammate: %v", err)
	}
	if _, err := store.CreateTask(ctx, team.Task{
		ID:         "task-signal-interrupt",
		TeamID:     teamID,
		Title:      "running task",
		Status:     team.TaskStatusRunning,
		Assignee:   &assignee,
		LeaseUntil: &leaseUntil,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	for _, sessionID := range []string{"parent-session", "child-session"} {
		if err := runtimeStore.SaveState(ctx, &runtimechat.RuntimeState{
			SessionID:     sessionID,
			Status:        runtimechat.SessionRunning,
			CurrentTurnID: "turn-1",
			CurrentRunMeta: &team.RunMeta{Team: &team.TeamRunMeta{
				TeamID: teamID,
			}},
			UpdatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("SaveState(%s): %v", sessionID, err)
		}
	}

	runtimeSession := runtimechat.NewSession("user-1")
	runtimeSession.ID = "parent-session"
	session := &ChatSession{
		RuntimeSession:   runtimeSession,
		SessionUserID:    "user-1",
		LocalRuntimeHost: host,
		ActiveTeam:       &chatTeamBinding{TeamID: teamID, AgentID: "lead"},
	}

	sigChan := make(chan os.Signal, 1)
	var shouldExit atomic.Bool
	stopSignalHandler := setupSignalHandler(session, sigChan, &shouldExit)
	defer stopSignalHandler()

	sigChan <- os.Interrupt
	waitForSignalInterruptTaskCancelled(t, store, runtimeStore, teamID, "task-signal-interrupt")
	if shouldExit.Load() {
		t.Fatal("first interrupt should cancel active work without requesting chat loop exit")
	}

	sigChan <- os.Interrupt
	deadline := time.Now().Add(2 * time.Second)
	for !shouldExit.Load() {
		if time.Now().After(deadline) {
			t.Fatal("expected second interrupt to request chat loop exit")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// A third interrupt must keep the listener alive and stay idempotent;
	// the old implementation closed the count channel and panicked here.
	sigChan <- os.Interrupt
	time.Sleep(50 * time.Millisecond)
	if !shouldExit.Load() {
		t.Fatal("expected exit request to survive a third interrupt")
	}
}

func TestSignalHandlerCleanupStopsListenerIdempotently(t *testing.T) {
	sigChan := make(chan os.Signal, 1)
	var shouldExit atomic.Bool
	stopSignalHandler := setupSignalHandler(nil, sigChan, &shouldExit)
	stopSignalHandler()
	stopSignalHandler()
	sigChan <- os.Interrupt
}

func waitForSignalInterruptTaskCancelled(t *testing.T, store team.Store, runtimeStore *runtimechat.InMemoryRuntimeStore, teamID, taskID string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		taskRecord, err := store.GetTask(context.Background(), taskID)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		teamRecord, err := store.GetRun(context.Background(), teamID)
		if err != nil {
			t.Fatalf("GetTeam: %v", err)
		}
		parentState, err := runtimeStore.LoadState(context.Background(), "parent-session")
		if err != nil {
			t.Fatalf("LoadState parent: %v", err)
		}
		childState, err := runtimeStore.LoadState(context.Background(), "child-session")
		if err != nil {
			t.Fatalf("LoadState child: %v", err)
		}
		if taskRecord != nil &&
			taskRecord.Status == team.TaskStatusCancelled &&
			taskRecord.Assignee == nil &&
			taskRecord.LeaseUntil == nil &&
			teamRecord != nil &&
			teamRecord.Status == team.RunStatusPaused &&
			parentState != nil &&
			parentState.Status == runtimechat.SessionStopped &&
			childState != nil &&
			childState.Status == runtimechat.SessionStopped {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected signal interrupt cleanup, got task=%+v team=%+v parent=%+v child=%+v", taskRecord, teamRecord, parentState, childState)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestInterruptActiveRunsPausesTeamAndStopsRuntimeStates(t *testing.T) {
	ctx := context.Background()
	store, err := team.NewSQLiteStore(&team.StoreConfig{Path: filepath.Join(t.TempDir(), "team.db")})
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer store.Close()

	runtimeStore := runtimechat.NewInMemoryRuntimeStore(32)
	host := &localChatRuntimeHost{
		TeamStore:    store,
		RuntimeStore: runtimeStore,
		EventStore:   runtimeStore,
	}

	teamID, err := store.CreateRun(ctx, team.RunRecord{
		ID:            "team-interrupt",
		LeadSessionID: "parent-session",
		Status:        team.RunStatusActive,
	})
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	if _, err := store.UpsertRunWorker(ctx, team.RunWorker{
		ID:        "mate-1",
		TeamID:    teamID,
		SessionID: "child-session",
		State:     team.RunWorkerStateBusy,
	}); err != nil {
		t.Fatalf("UpsertTeammate: %v", err)
	}
	assignee := "mate-1"
	leaseUntil := time.Now().UTC().Add(time.Minute)
	if _, err := store.CreateTask(ctx, team.Task{
		ID:         "task-1",
		TeamID:     teamID,
		Title:      "running task",
		Goal:       "keep running",
		Status:     team.TaskStatusRunning,
		Assignee:   &assignee,
		LeaseUntil: &leaseUntil,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	for _, sessionID := range []string{"parent-session", "child-session"} {
		if err := runtimeStore.SaveState(ctx, &runtimechat.RuntimeState{
			SessionID:     sessionID,
			Status:        runtimechat.SessionRunning,
			CurrentTurnID: "turn-1",
			CurrentRunMeta: &team.RunMeta{Team: &team.TeamRunMeta{
				TeamID: teamID,
			}},
			UpdatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("SaveState(%s): %v", sessionID, err)
		}
	}

	host.interruptActiveRuns(ctx, "parent-session", "", "")

	record, err := store.GetRun(ctx, teamID)
	if err != nil {
		t.Fatalf("GetTeam: %v", err)
	}
	if record.Status != team.RunStatusPaused {
		t.Fatalf("expected team paused, got %s", record.Status)
	}
	taskRecord, err := store.GetTask(ctx, "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if taskRecord.Status != team.TaskStatusCancelled {
		t.Fatalf("expected task cancelled, got %s", taskRecord.Status)
	}
	if taskRecord.Assignee != nil || taskRecord.LeaseUntil != nil {
		t.Fatalf("expected task lease released, got assignee=%v lease=%v", taskRecord.Assignee, taskRecord.LeaseUntil)
	}
	mate, err := store.GetRunWorker(ctx, "mate-1")
	if err != nil {
		t.Fatalf("GetTeammate: %v", err)
	}
	if mate.State != team.RunWorkerStateIdle {
		t.Fatalf("expected teammate idle, got %s", mate.State)
	}
	for _, sessionID := range []string{"parent-session", "child-session"} {
		state, err := runtimeStore.LoadState(ctx, sessionID)
		if err != nil {
			t.Fatalf("LoadState(%s): %v", sessionID, err)
		}
		if state == nil || state.Status != runtimechat.SessionStopped || state.CurrentTurnID != "" || state.CurrentRunMeta != nil {
			t.Fatalf("expected stopped clean state for %s, got %+v", sessionID, state)
		}
	}
	events, err := store.ListTeamEvents(ctx, team.TeamEventFilter{TeamID: teamID})
	if err != nil {
		t.Fatalf("ListTeamEvents: %v", err)
	}
	foundCancelledEvent := false
	for _, event := range events {
		if event.Type == "task.cancelled" &&
			payloadStringValue(event.Payload["task_id"]) == "task-1" &&
			payloadStringValue(event.Payload["assignee"]) == "mate-1" &&
			payloadStringValue(event.Payload["status"]) == string(team.TaskStatusCancelled) {
			foundCancelledEvent = true
			break
		}
	}
	if !foundCancelledEvent {
		t.Fatalf("expected task.cancelled team event, got %+v", events)
	}
	messages, err := runtimeStore.ListAgentControlMailbox(ctx, "child-session", 0, 0)
	if err != nil {
		t.Fatalf("ListAgentControlMailbox child: %v", err)
	}
	foundCancelledMailbox := false
	for _, message := range messages {
		if message.Kind == team.TaskLifecycleMailboxKind &&
			payloadStringValue(message.Metadata["event_type"]) == "task.cancelled" &&
			payloadStringValue(message.Metadata["task_id"]) == "task-1" &&
			payloadStringValue(message.Metadata["assignee"]) == "mate-1" {
			foundCancelledMailbox = true
			break
		}
	}
	if !foundCancelledMailbox {
		t.Fatalf("expected task.cancelled agent-control mailbox, got %+v", messages)
	}
}

func TestInterruptActiveRunsStopsDirectChildAgentState(t *testing.T) {
	ctx := context.Background()
	userID := "user-1"
	storage := runtimechat.NewInMemoryStorage()
	parent := runtimechat.NewSession(userID)
	parent.ID = "parent-session"
	if err := storage.Save(ctx, parent); err != nil {
		t.Fatalf("Save parent: %v", err)
	}
	child := runtimechat.NewSession(userID)
	child.ID = "child-agent-session"
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, parent.ID)
	if err := storage.Save(ctx, child); err != nil {
		t.Fatalf("Save child: %v", err)
	}

	runtimeStore := runtimechat.NewInMemoryRuntimeStore(32)
	if err := runtimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID:     child.ID,
		Status:        runtimechat.SessionRunning,
		CurrentTurnID: "turn-child",
		UpdatedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveState child: %v", err)
	}
	host := &localChatRuntimeHost{
		SessionStore: storage,
		RuntimeStore: runtimeStore,
	}

	host.interruptActiveRuns(ctx, parent.ID, userID, "")

	state, err := runtimeStore.LoadState(ctx, child.ID)
	if err != nil {
		t.Fatalf("LoadState child: %v", err)
	}
	if state == nil || state.Status != runtimechat.SessionStopped || state.CurrentTurnID != "" {
		t.Fatalf("expected stopped child state, got %+v", state)
	}
}

func TestInterruptActiveRunsStopsBaseSessionActor(t *testing.T) {
	ctx := context.Background()
	runtimeStore := runtimechat.NewInMemoryRuntimeStore(32)
	hub := buildTestSessionHub(t)
	host := &localChatRuntimeHost{
		SessionHub:   hub,
		RuntimeStore: runtimeStore,
	}
	t.Cleanup(hub.StopAll)

	actor, err := hub.GetOrCreate("session-1")
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	if err := runtimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID:     "session-1",
		Status:        runtimechat.SessionRunning,
		CurrentTurnID: "turn-1",
		UpdatedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveState: %v", err)
	}

	host.interruptActiveRuns(ctx, "session-1", "", "")

	state, err := runtimeStore.LoadState(ctx, "session-1")
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if state == nil || state.Status != runtimechat.SessionStopped || state.CurrentTurnID != "" {
		t.Fatalf("expected stopped base runtime state, got %+v", state)
	}
	actorState := actor.StateForInspection()
	if actorState == nil || actorState.Status != runtimechat.SessionStopped {
		t.Fatalf("expected base actor stopped state, got %+v", actorState)
	}
	if !actor.IsStopped() {
		t.Fatal("expected interrupted base actor to be fully stopped")
	}
	if _, ok := hub.Get("session-1"); ok {
		t.Fatal("expected interrupted actor to be removed from hub so the next prompt recreates it")
	}
}

func TestInterruptActiveRunsReleasesSessionLease(t *testing.T) {
	ctx := context.Background()
	runtimeStore := runtimechat.NewInMemoryRuntimeStore(32)
	const sessionID = "session-lease-1"
	const ownerID = "test-owner-interrupt-lease"

	hub := runtimechat.NewSessionHub(func(id string) (*runtimechat.SessionActor, error) {
		handle, err := runtimechat.AcquireSessionLease(ctx, runtimeStore, runtimechat.LeaseRequest{
			SessionID: id,
			OwnerID:   ownerID,
			OwnerKind: "test",
			TTL:       time.Minute,
		})
		if err != nil {
			return nil, err
		}
		llmRuntime := runtimellm.NewLLMRuntime(&runtimellm.RuntimeConfig{
			DefaultProvider: "mock",
			DefaultModel:    "mock-model",
		})
		provider := runtimellm.NewMockProvider("mock", 0)
		if err := llmRuntime.RegisterProvider("mock", provider); err != nil {
			_ = handle.Release(context.Background())
			return nil, err
		}
		a := agent.NewAgentWithLLM(&agent.Config{
			Name:     "lease-test-actor",
			Provider: "mock",
			Model:    "mock-model",
			MaxSteps: 1,
		}, nil, llmRuntime)
		return runtimechat.NewSessionActor(id, runtimechat.SessionActorConfig{
			Agent:      a,
			LLMRuntime: llmRuntime,
			OnStop: func() {
				_ = handle.Release(context.Background())
			},
		})
	})
	host := &localChatRuntimeHost{
		SessionHub:   hub,
		RuntimeStore: runtimeStore,
	}
	t.Cleanup(hub.StopAll)

	if _, err := hub.GetOrCreate(sessionID); err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	lease, err := runtimeStore.GetLease(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetLease before interrupt: %v", err)
	}
	if lease == nil || lease.OwnerID != ownerID {
		t.Fatalf("expected active lease before interrupt, got %+v", lease)
	}

	host.interruptActiveRuns(ctx, sessionID, "", "")

	lease, err = runtimeStore.GetLease(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetLease after interrupt: %v", err)
	}
	if lease != nil {
		t.Fatalf("expected lease released after interrupt stop, got %+v", lease)
	}
	if _, ok := hub.Get(sessionID); ok {
		t.Fatal("expected interrupted leased actor to be removed from hub")
	}
}

func TestWaitForInterruptCleanupWaitsForConcurrentCleanups(t *testing.T) {
	session := &ChatSession{}
	first := make(chan struct{})
	second := make(chan struct{})
	session.setInterruptCleanup(first)
	session.setInterruptCleanup(second)

	waited := make(chan struct{})
	go func() {
		session.waitForInterruptCleanup()
		close(waited)
	}()

	close(second)
	select {
	case <-waited:
		t.Fatal("cleanup wait returned before the first cleanup completed")
	case <-time.After(20 * time.Millisecond):
	}
	close(first)
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("cleanup wait did not return after all cleanups completed")
	}
}

func TestWaitForInterruptCleanupReturnsAfterHardTimeout(t *testing.T) {
	session := &ChatSession{}
	stuck := make(chan struct{})
	session.setInterruptCleanup(stuck)

	started := time.Now()
	session.waitForInterruptCleanupWithin(30 * time.Millisecond)
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("cleanup hard timeout returned too slowly: %s", elapsed)
	}

	session.interruptCleanupMu.Lock()
	defer session.interruptCleanupMu.Unlock()
	if session.interruptCleanupDone != nil {
		t.Fatal("expected timed-out cleanup signal to be detached")
	}
}

func TestTimedOutInterruptCleanupDoesNotReplaceNewCleanup(t *testing.T) {
	session := &ChatSession{}
	stuck := make(chan struct{})
	session.setInterruptCleanup(stuck)

	waited := make(chan struct{})
	go func() {
		session.waitForInterruptCleanupWithin(40 * time.Millisecond)
		close(waited)
	}()
	time.Sleep(10 * time.Millisecond)
	newer := make(chan struct{})
	session.setInterruptCleanup(newer)
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("cleanup wait did not return after its hard timeout")
	}

	session.interruptCleanupMu.Lock()
	current := session.interruptCleanupDone
	session.interruptCleanupMu.Unlock()
	if current == nil {
		t.Fatal("expected a newer cleanup signal to remain registered")
	}
	close(stuck)
	close(newer)
	session.waitForInterruptCleanupWithin(time.Second)
}

func TestReserveInterruptCleanupReusesInFlightCleanup(t *testing.T) {
	session := &ChatSession{}
	first, ok := session.reserveInterruptCleanup()
	if !ok {
		t.Fatal("first reserve should start an interrupt cleanup")
	}
	if second, ok := session.reserveInterruptCleanup(); ok {
		if second != nil {
			t.Fatal("second reserve should not register another cleanup")
		}
		t.Fatal("second reserve should reuse the in-flight cleanup")
	}

	close(first)
	third, ok := session.reserveInterruptCleanup()
	if !ok {
		t.Fatal("a completed cleanup should be replaceable")
	}
	close(third)
	session.waitForInterruptCleanupWithin(time.Second)
}

func TestInterruptActiveRunsStopsNestedChildAgentState(t *testing.T) {
	ctx := context.Background()
	userID := "user-1"
	storage := runtimechat.NewInMemoryStorage()

	parent := runtimechat.NewSession(userID)
	parent.ID = "parent-session"
	if err := storage.Save(ctx, parent); err != nil {
		t.Fatalf("Save parent: %v", err)
	}

	child := runtimechat.NewSession(userID)
	child.ID = "child-agent-session"
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, parent.ID)
	if err := storage.Save(ctx, child); err != nil {
		t.Fatalf("Save child: %v", err)
	}

	grandchild := runtimechat.NewSession(userID)
	grandchild.ID = "grandchild-agent-session"
	grandchild.SetContext(toolbroker.AgentSessionContextParentSessionID, child.ID)
	if err := storage.Save(ctx, grandchild); err != nil {
		t.Fatalf("Save grandchild: %v", err)
	}

	siblingParent := runtimechat.NewSession(userID)
	siblingParent.ID = "other-parent-session"
	if err := storage.Save(ctx, siblingParent); err != nil {
		t.Fatalf("Save sibling parent: %v", err)
	}

	sibling := runtimechat.NewSession(userID)
	sibling.ID = "sibling-child-session"
	sibling.SetContext(toolbroker.AgentSessionContextParentSessionID, siblingParent.ID)
	if err := storage.Save(ctx, sibling); err != nil {
		t.Fatalf("Save sibling: %v", err)
	}

	runtimeStore := runtimechat.NewInMemoryRuntimeStore(32)
	for _, sessionID := range []string{child.ID, grandchild.ID, sibling.ID} {
		if err := runtimeStore.SaveState(ctx, &runtimechat.RuntimeState{
			SessionID:     sessionID,
			Status:        runtimechat.SessionRunning,
			CurrentTurnID: "turn-" + sessionID,
			UpdatedAt:     time.Now().UTC(),
		}); err != nil {
			t.Fatalf("SaveState(%s): %v", sessionID, err)
		}
	}

	host := &localChatRuntimeHost{
		SessionStore: storage,
		RuntimeStore: runtimeStore,
	}

	host.interruptActiveRuns(ctx, parent.ID, userID, "")

	for _, sessionID := range []string{child.ID, grandchild.ID} {
		state, err := runtimeStore.LoadState(ctx, sessionID)
		if err != nil {
			t.Fatalf("LoadState(%s): %v", sessionID, err)
		}
		if state == nil || state.Status != runtimechat.SessionStopped || state.CurrentTurnID != "" {
			t.Fatalf("expected stopped descendant state for %s, got %+v", sessionID, state)
		}
	}

	state, err := runtimeStore.LoadState(ctx, sibling.ID)
	if err != nil {
		t.Fatalf("LoadState sibling: %v", err)
	}
	if state == nil || state.Status != runtimechat.SessionRunning || state.CurrentTurnID == "" {
		t.Fatalf("expected unrelated sibling to keep running, got %+v", state)
	}
}
