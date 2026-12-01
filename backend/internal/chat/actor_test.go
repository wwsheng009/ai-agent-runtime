package chat

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	agentconfig "github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	"github.com/wwsheng009/ai-agent-runtime/internal/checkpoint"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextledger"
	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSessionActorSubmitPromptReturnsAfterActorStopped(t *testing.T) {
	actor := &SessionActor{
		cmdCh: make(chan Command, 1),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	actor.Stop()

	resultCh := make(chan error, 1)
	go func() {
		_, err := actor.SubmitPrompt(context.Background(), "retry", nil)
		resultCh <- err
	}()

	select {
	case err := <-resultCh:
		require.ErrorIs(t, err, ErrSessionActorStopped)
	case <-time.After(250 * time.Millisecond):
		t.Fatal("SubmitPrompt blocked after the actor had stopped")
	}
}

func TestReplaceSessionHistoryAndAdvancePromptCacheEpoch(t *testing.T) {
	session := NewSession("prompt-cache-user")
	session.AddMessage(*types.NewUserMessage("original"))

	previous := replaceSessionHistoryAndAdvancePromptCacheEpoch(session, []types.Message{
		*types.NewUserMessage("replacement"),
	})
	require.Zero(t, previous)
	require.Equal(t, 1, contextIntValue(session.Metadata.Context, agent.PromptCacheEpochSessionContextKey))
	require.Len(t, session.History, 1)
	require.Equal(t, "replacement", session.History[0].Content)

	original := session.GetMessages()
	previous = replaceSessionHistoryAndAdvancePromptCacheEpoch(session, []types.Message{
		*types.NewUserMessage("second replacement"),
	})
	require.Equal(t, 1, previous)
	require.Equal(t, 2, contextIntValue(session.Metadata.Context, agent.PromptCacheEpochSessionContextKey))

	restoreSessionHistoryAndPromptCacheEpoch(session, original, previous)
	require.Equal(t, 1, contextIntValue(session.Metadata.Context, agent.PromptCacheEpochSessionContextKey))
	require.Equal(t, original, session.GetMessages())
}

type blockingRuntimeStateStore struct {
	started chan struct{}
	release chan struct{}
}

type failingRuntimeStateStore struct {
	saveCalls atomic.Int32
}

type panicChatProvider struct{}

func (panicChatProvider) Name() string {
	return "panic-chat-provider"
}

func (panicChatProvider) Call(context.Context, *llm.LLMRequest) (*llm.LLMResponse, error) {
	panic("injected provider panic")
}

func (panicChatProvider) Stream(context.Context, *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	panic("injected provider stream panic")
}

func (panicChatProvider) CountTokens(string) int {
	return 1
}

func (panicChatProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{
		MaxContextTokens: 128000,
		MaxOutputTokens:  4096,
		SupportsTools:    true,
	}
}

func (panicChatProvider) CheckHealth(context.Context) error {
	return nil
}

func (s *failingRuntimeStateStore) SaveState(ctx context.Context, state *RuntimeState) error {
	s.saveCalls.Add(1)
	return errors.New("save state failed")
}

func (s *failingRuntimeStateStore) LoadState(ctx context.Context, sessionID string) (*RuntimeState, error) {
	return nil, nil
}

func (s *failingRuntimeStateStore) DeleteState(ctx context.Context, sessionID string) error {
	return nil
}

func (s *blockingRuntimeStateStore) SaveState(ctx context.Context, state *RuntimeState) error {
	select {
	case s.started <- struct{}{}:
	default:
	}
	<-s.release
	return nil
}

func (s *blockingRuntimeStateStore) LoadState(ctx context.Context, sessionID string) (*RuntimeState, error) {
	return nil, nil
}

func (s *blockingRuntimeStateStore) DeleteState(ctx context.Context, sessionID string) error {
	return nil
}

func TestSessionActorStopContextTimesOutWhileCommandIsStuckInSaveState(t *testing.T) {
	store := &blockingRuntimeStateStore{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	actor := &SessionActor{
		id:         "stop-timeout-session",
		cmdCh:      make(chan Command, 4),
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
		stateStore: store,
	}
	actor.Start()

	reply := make(chan InterruptOutcome, 1)
	actor.cmdCh <- Interrupt{Ctx: context.Background(), Reply: reply}
	select {
	case <-store.started:
	case <-time.After(2 * time.Second):
		t.Fatal("interrupt handler did not reach SaveState")
	}

	stateCh := make(chan *RuntimeState, 1)
	go func() {
		stateCh <- actor.State()
	}()
	select {
	case <-stateCh:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("State blocked while SaveState was in flight")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	startedAt := time.Now()
	err := actor.StopContext(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected StopContext deadline, got %v", err)
	}
	if time.Since(startedAt) > 500*time.Millisecond {
		t.Fatalf("StopContext blocked for too long: %s", time.Since(startedAt))
	}

	close(store.release)
	select {
	case <-actor.done:
	case <-time.After(2 * time.Second):
		t.Fatal("actor did not finish stopping after SaveState was released")
	}
}

func TestSessionActorUpdateStateDoesNotInstallFailedSave(t *testing.T) {
	store := &failingRuntimeStateStore{}
	actor := &SessionActor{
		id: "transactional-state-session",
		state: &RuntimeState{
			SessionID: "transactional-state-session",
			Status:    SessionIdle,
			UpdatedAt: time.Now().UTC(),
		},
		stateStore: store,
	}

	err := actor.updateState(context.Background(), func(state *RuntimeState) error {
		state.Status = SessionRunning
		state.CurrentTurnID = "turn_not_durable"
		state.PendingQuestion = &toolbroker.UserQuestionRequest{ID: "question_not_durable"}
		return nil
	})
	require.EqualError(t, err, "save state failed")
	require.Equal(t, int32(3), store.saveCalls.Load())

	state := actor.State()
	require.NotNil(t, state)
	require.Equal(t, SessionIdle, state.Status)
	require.Empty(t, state.CurrentTurnID)
	require.Nil(t, state.PendingQuestion)
}

func TestSessionActorUpdateStateConvergentAdvancesLocalStateAfterFailedSave(t *testing.T) {
	store := &failingRuntimeStateStore{}
	actor := &SessionActor{
		id: "convergent-state-session",
		state: &RuntimeState{
			SessionID:     "convergent-state-session",
			Status:        SessionRunning,
			CurrentTurnID: "turn_stalled",
			UpdatedAt:     time.Now().UTC(),
		},
		stateStore: store,
	}

	err := actor.updateStateConvergent(context.Background(), func(state *RuntimeState) error {
		if state.CurrentTurnID != "turn_stalled" {
			return nil
		}
		state.Status = SessionStopped
		state.CurrentTurnID = ""
		state.UpdatedAt = time.Now().UTC()
		return nil
	})
	require.EqualError(t, err, "save state failed")
	require.Equal(t, int32(3), store.saveCalls.Load())

	state := actor.State()
	require.NotNil(t, state)
	require.Equal(t, SessionStopped, state.Status)
	require.Empty(t, state.CurrentTurnID)
}

func TestSessionActorSubmitPromptAsyncWithReceiptReturnsStateFailure(t *testing.T) {
	ctx := context.Background()
	sessionStore := NewInMemoryStorage()
	session := NewSession("receipt-state-failure")
	require.NoError(t, sessionStore.Save(ctx, session))

	stateStore := &failingRuntimeStateStore{}
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        agent.NewAgent(&agent.Config{Name: "receipt-state-failure"}, nil),
		SessionStore: sessionStore,
		StateStore:   stateStore,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	resultCh, err := actor.SubmitPromptAsyncWithReceipt(ctx, "wake parent", nil)
	require.Nil(t, resultCh, "a failed state claim must not produce a prompt receipt")
	require.EqualError(t, err, "save state failed")

	persisted, err := sessionStore.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, persisted)
	require.Contains(t, persisted.LastMessage().Content, "wake parent")
	require.Equal(t, SessionIdle, actor.State().Status,
		"failed runtime-state persistence must not install a running state")
}

func TestSessionActorRunPanicReleasesRunWithoutFinalizingTurn(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	session, err := NewSessionManager(storage, nil).CreateSession(ctx, "panic-user")
	require.NoError(t, err)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "panic-model",
		MaxRetries:   1,
	})
	provider := panicChatProvider{}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	require.NoError(t, runtime.RegisterProviderAlias("panic-model", provider.Name()))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "panic-agent",
		Model:    "panic-model",
		MaxSteps: 1,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(32)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	result, err := actor.SubmitPrompt(ctx, "panic now", nil)
	require.Error(t, err)
	require.Nil(t, result)
	require.Contains(t, err.Error(), "session run panicked")

	state := actor.StateForInspection()
	require.NotNil(t, state)
	require.Equal(t, SessionStopped, state.Status)
	require.Empty(t, state.CurrentTurnID)
	require.Equal(t, ParentTurnPhaseCanceled, state.TurnPhase)
	require.Empty(t, state.FinalizedTurnID)
	require.Empty(t, state.SuspendedTurnID)

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	sessionEndCount := 0
	finalizedCount := 0
	for _, event := range events {
		if event.Type == EventSessionEnd {
			sessionEndCount++
		}
		if event.Type == "parent.turn.finalized" {
			finalizedCount++
		}
	}
	require.Equal(t, 1, sessionEndCount, "panic must publish at most one terminal session event")
	require.Zero(t, finalizedCount, "panic must not claim parent-turn finalization")
}

func TestSessionActorPanicCleanupCompletesReplyWhenRunFinishedHookPanics(t *testing.T) {
	reply := make(chan SubmitResult, 1)
	run := &sessionRunControl{
		generation: 1,
		turnID:     "turn_panic_cleanup",
		reply:      reply,
	}
	actor := &SessionActor{
		id: "panic-cleanup-session",
		state: &RuntimeState{
			SessionID:       "panic-cleanup-session",
			Status:          SessionRunning,
			CurrentTurnID:   run.turnID,
			TurnPhase:       ParentTurnPhaseRunning,
			SuspendedTurnID: "turn_suspended",
		},
		activeRun: run,
		onRunFinished: func() {
			panic("injected run-finished hook panic")
		},
	}

	require.NotPanics(t, func() {
		actor.finishSessionRunAfterPanic(nil, run.turnID, run, "injected execution panic")
	})
	require.Nil(t, actor.activeRun, "panic cleanup must release the active run even if the host callback panics")
	require.Equal(t, ParentTurnPhaseCanceled, actor.StateForInspection().TurnPhase)
	require.Equal(t, "turn_suspended", actor.StateForInspection().SuspendedTurnID,
		"panic cleanup must preserve the suspension")
	require.Empty(t, actor.StateForInspection().FinalizedTurnID)

	select {
	case result := <-reply:
		require.Error(t, result.Err)
		require.Contains(t, result.Err.Error(), "session run panicked")
	default:
		t.Fatal("panic cleanup did not complete the waiting caller")
	}
	select {
	case extra := <-reply:
		t.Fatalf("panic cleanup completed the reply more than once: %+v", extra)
	default:
	}
}

func TestSessionActorStartupPanicReleasesRunWithoutFinalizingSuspension(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	session, err := NewSessionManager(storage, nil).CreateSession(ctx, "startup-panic-user")
	require.NoError(t, err)

	runtimeStore := NewInMemoryRuntimeStore(32)
	const turnID = "turn_startup_panic"
	require.NoError(t, runtimeStore.SaveState(ctx, &RuntimeState{
		SessionID:       session.ID,
		Status:          SessionRunning,
		CurrentTurnID:   turnID,
		TurnPhase:       ParentTurnPhaseRunning,
		SuspendedTurnID: "turn_suspended",
		UpdatedAt:       time.Now().UTC(),
	}))

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        agent.NewAgent(&agent.Config{Name: "startup-panic-agent"}, nil),
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
		PrepareRun: func(context.Context, *Session, bool) error {
			panic("injected startup panic")
		},
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	reply := make(chan SubmitResult, 1)
	run := actor.claimSessionRun(turnID, nil, reply)
	go actor.startSessionRun(ctx, session, "startup panic", false, turnID, nil, nil, nil, reply, false, run)

	select {
	case result := <-reply:
		require.Nil(t, result.Result)
		require.Error(t, result.Err)
		require.Contains(t, result.Err.Error(), "session run panicked")
	case <-time.After(2 * time.Second):
		t.Fatal("startup panic did not complete the waiting caller")
	}

	require.Nil(t, actor.activeRun, "startup panic must release the active run")
	state := actor.StateForInspection()
	require.Equal(t, SessionStopped, state.Status)
	require.Empty(t, state.CurrentTurnID)
	require.Equal(t, ParentTurnPhaseCanceled, state.TurnPhase)
	require.Equal(t, "turn_suspended", state.SuspendedTurnID,
		"startup panic must preserve the existing suspension")
	require.Empty(t, state.FinalizedTurnID)

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	sessionEndCount := 0
	finalizedCount := 0
	for _, event := range events {
		if event.Type == EventSessionEnd {
			sessionEndCount++
		}
		if event.Type == "parent.turn.finalized" {
			finalizedCount++
		}
	}
	require.Equal(t, 1, sessionEndCount, "startup panic must publish at most one terminal session event")
	require.Zero(t, finalizedCount, "startup panic must not claim parent-turn finalization")
}

func TestSessionActorClaimDoesNotCancelFinalizingRun(t *testing.T) {
	previousReply := make(chan SubmitResult, 1)
	previous := &sessionRunControl{
		generation: 1,
		turnID:     "turn_previous",
		reply:      previousReply,
	}
	previous.finalizing.Store(true)
	actor := &SessionActor{
		id:        "finalizing-replacement-session",
		state:     &RuntimeState{SessionID: "finalizing-replacement-session", Status: SessionIdle},
		activeRun: previous,
	}

	next := actor.claimSessionRun("turn_next", nil, make(chan SubmitResult, 1))
	require.NotNil(t, next)
	require.Same(t, next, actor.activeRun)
	require.False(t, previous.abandoned.Load())
	require.False(t, previous.interrupted.Load())
	require.Zero(t, len(previousReply), "replacement must not synthesize cancellation for a completed run")

	expected := &agent.Result{Success: true, TurnID: previous.turnID}
	previous.complete(SubmitResult{Result: expected})
	select {
	case outcome := <-previousReply:
		require.Same(t, expected, outcome.Result)
		require.NoError(t, outcome.Err)
	case <-time.After(time.Second):
		t.Fatal("finalizing run could not complete its original reply")
	}
}

func TestCloneLoopConfigForRunRequiresBoundTeamTaskForCompleteTask(t *testing.T) {
	base := &agent.LoopReActConfig{
		CompletionRequirement: agent.CompletionRequirementCompleteTask,
	}
	tests := []struct {
		name    string
		runMeta *team.RunMeta
		want    string
	}{
		{
			name: "persisted base without run meta is ignored",
			want: agent.CompletionRequirementNone,
		},
		{
			name: "standalone child requirement is ignored",
			runMeta: &team.RunMeta{
				CompletionRequirement: "complete_task",
			},
			want: agent.CompletionRequirementNone,
		},
		{
			name: "team without current task is ignored",
			runMeta: &team.RunMeta{
				CompletionRequirement: "complete_task",
				Team:                  &team.TeamRunMeta{TeamID: "team-1"},
			},
			want: agent.CompletionRequirementNone,
		},
		{
			name: "bound teammate task keeps explicit requirement",
			runMeta: &team.RunMeta{
				CompletionRequirement: "complete_task",
				Team: &team.TeamRunMeta{
					TeamID:        "team-1",
					CurrentTaskID: "task-1",
				},
			},
			want: agent.CompletionRequirementCompleteTask,
		},
		{
			name: "explicit none overrides persisted base for team run",
			runMeta: &team.RunMeta{
				CompletionRequirement: "none",
				Team: &team.TeamRunMeta{
					TeamID:        "team-1",
					CurrentTaskID: "task-1",
				},
			},
			want: agent.CompletionRequirementNone,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := cloneLoopConfigForRun(base, nil, tt.runMeta)
			require.NotNil(t, got)
			assert.Equal(t, tt.want, got.CompletionRequirement)
		})
	}
}

// TestCloneLoopConfigForRunPreservesTurnBudgetTokens 钉住 runtimechat actor 的 per-run
// 克隆不会丢掉 PR-4 §6.4 的会话预算：cloneLoopConfigWithRouteOverride 走结构体拷贝，
// routeOverride 只改 route 维度字段。若这里退化成逐字段构造，主 chat 的
// --budget-tokens 会在每一轮静默失效。
func TestCloneLoopConfigForRunPreservesTurnBudgetTokens(t *testing.T) {
	base := &agent.LoopReActConfig{TurnBudgetTokens: 42000}
	got := cloneLoopConfigForRun(base, &RunRouteOverride{Model: "route-model"}, nil)
	require.NotNil(t, got)
	require.Equal(t, 42000, got.TurnBudgetTokens)
	require.Equal(t, "route-model", got.Model)

	require.Nil(t, cloneLoopConfigForRun(nil, nil, nil))
}

func TestCloneLoopConfigForRunAppliesPerRunBudgetOverride(t *testing.T) {
	base := &agent.LoopReActConfig{TurnBudgetTokens: 42000}
	got := cloneLoopConfigForRun(base, nil, &team.RunMeta{BudgetTokens: 1200})
	require.Equal(t, 1200, got.TurnBudgetTokens)

	keep := cloneLoopConfigForRun(base, nil, &team.RunMeta{})
	require.Equal(t, 42000, keep.TurnBudgetTokens)

	fromMeta := cloneLoopConfigForRun(nil, nil, &team.RunMeta{BudgetTokens: 900})
	require.NotNil(t, fromMeta)
	require.Equal(t, 900, fromMeta.TurnBudgetTokens)

	teamBound := cloneLoopConfigForRun(&agent.LoopReActConfig{TurnBudgetTokens: 900}, nil, &team.RunMeta{
		BudgetTokens: 1200,
		Team:         &team.TeamRunMeta{TeamID: "team-1", CurrentTaskID: "task-1"},
	})
	require.Equal(t, 900, teamBound.TurnBudgetTokens, "Team budget cannot widen a stricter session token cap")
}

func TestCloneLoopConfigForRunAppliesStricterToolAndWallLimits(t *testing.T) {
	base := &agent.LoopReActConfig{
		MaxToolCalls:   20,
		MaxRunDuration: 10 * time.Minute,
	}
	got := cloneLoopConfigForRun(base, nil, &team.RunMeta{
		MaxToolCalls:   5,
		MaxRunDuration: 2 * time.Minute,
	})
	require.NotNil(t, got)
	require.Equal(t, 5, got.MaxToolCalls)
	require.Equal(t, 2*time.Minute, got.MaxRunDuration)

	looserRun := cloneLoopConfigForRun(base, nil, &team.RunMeta{
		MaxToolCalls:   50,
		MaxRunDuration: 30 * time.Minute,
	})
	require.Equal(t, 20, looserRun.MaxToolCalls)
	require.Equal(t, 10*time.Minute, looserRun.MaxRunDuration)

	fromMeta := cloneLoopConfigForRun(nil, nil, &team.RunMeta{
		MaxToolCalls:   7,
		MaxRunDuration: time.Minute,
	})
	require.NotNil(t, fromMeta)
	require.Equal(t, 7, fromMeta.MaxToolCalls)
	require.Equal(t, time.Minute, fromMeta.MaxRunDuration)

	deadline := time.Now().Add(30 * time.Second)
	withDeadline := cloneLoopConfigForRun(base, nil, &team.RunMeta{Deadline: &deadline})
	require.NotNil(t, withDeadline)
	require.Positive(t, withDeadline.MaxRunDuration)
	require.LessOrEqual(t, withDeadline.MaxRunDuration, 30*time.Second)
}

func TestRunRouteOverrideCloneCarriesSkillRouteGate(t *testing.T) {
	original := &RunRouteOverride{DisableSkillRoute: true, Thinking: &types.ThinkingConfig{}}
	clone := original.Clone()
	require.NotNil(t, clone)
	require.True(t, clone.DisableSkillRoute)
	require.NotSame(t, original.Thinking, clone.Thinking)
}

func TestCloneLoopConfigWithRouteOverrideAppliesMaxStepsAndThinking(t *testing.T) {
	budget := 2048
	thinking := &types.ThinkingConfig{Type: "enabled", BudgetTokens: &budget}
	base := &agent.LoopReActConfig{MaxSteps: 4}

	got := cloneLoopConfigWithRouteOverride(base, &RunRouteOverride{
		MaxSteps: 12,
		Thinking: thinking,
	})

	require.NotNil(t, got)
	require.Equal(t, 12, got.MaxSteps)
	require.NotNil(t, got.Thinking)
	require.Equal(t, "enabled", got.Thinking.Type)
	require.NotSame(t, thinking, got.Thinking)
	require.NotSame(t, thinking.BudgetTokens, got.Thinking.BudgetTokens)
	require.Equal(t, 2048, *got.Thinking.BudgetTokens)

	// Zero means "no per-run override", not an explicit zero-step loop.
	kept := cloneLoopConfigWithRouteOverride(base, &RunRouteOverride{})
	require.Equal(t, 4, kept.MaxSteps)
	require.Nil(t, kept.Thinking)
}

func TestAppendSessionActorToolErrorPayloadDistinguishesRecoveredErrors(t *testing.T) {
	payload := map[string]interface{}{}
	appendSessionActorToolErrorPayload(payload, &agent.Result{
		Success:                   true,
		ToolErrorCount:            3,
		RecoveredToolErrorCount:   2,
		UnrecoveredToolErrorCount: 1,
	})

	require.Equal(t, 3, payload["tool_error_count"])
	require.Equal(t, 2, payload["recovered_tool_error_count"])
	require.Equal(t, 1, payload["unrecovered_tool_error_count"])
}

func TestPersistSessionPreservesBrokerHandleAliasesFromLatestStoredSession(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryStorage()
	session := NewSession("alias-owner")
	require.NoError(t, store.Save(ctx, session))

	staleActorSession, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	latestBrokerSession, err := store.Load(ctx, session.ID)
	require.NoError(t, err)

	aliases := map[string]interface{}{
		"sessions": map[string]interface{}{
			"alias_to_actual": map[string]interface{}{
				"session_ref_test": "child-1",
			},
		},
	}
	latestBrokerSession.SetContext(toolbroker.SessionHandleAliasesContextKey, aliases)
	require.NoError(t, store.Update(ctx, latestBrokerSession))

	staleActorSession.Metadata.Title = "actor update"
	hookPrepared := staleActorSession.Clone()
	hookPrepared.Metadata.Title = "hook update"
	actor := &SessionActor{
		sessionStore: store,
		persistHook: func(context.Context, *Session) (*Session, error) {
			return hookPrepared, nil
		},
	}
	require.NoError(t, actor.persistSession(ctx, staleActorSession))

	persisted, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	assert.Equal(t, "hook update", persisted.Metadata.Title)
	got, ok := persisted.GetContext(toolbroker.SessionHandleAliasesContextKey)
	require.True(t, ok)
	assert.Equal(t, aliases, got)
}

// TestPersistSessionPreservesRuntimeWrittenMCPOverrides 钉住会话级 MCP 覆盖
// （停用/临时启用名单）在 chat actor 回合末整行持久化时不被旧快照抹掉：
// runtime-server 管理接口把覆盖写到 store 副本，而 actor 的快照里没有这些键，
// persistSession 必须按 store 最新值合并（与 broker 别名同一模式）。
func TestPersistSessionPreservesRuntimeWrittenMCPOverrides(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryStorage()
	session := NewSession("mcp-override-owner")
	session.ID = "session-mcp-override"
	require.NoError(t, store.Save(ctx, session))

	staleActorSession, err := store.Load(ctx, session.ID)
	require.NoError(t, err)

	// 回合进行中：管理接口直接写 store 副本（本会话停用 chrome-devtools，
	// 临时启用 demo-off）。
	latest, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	latest.SetContext(SessionMCPDisabledContextKey, []string{"chrome-devtools"})
	latest.SetContext(SessionMCPEnabledContextKey, []string{"demo-off"})
	require.NoError(t, store.Update(ctx, latest))

	// actor 持有旧快照做回合末整行写入。
	actor := &SessionActor{sessionStore: store}
	require.NoError(t, actor.persistSession(ctx, staleActorSession))

	persisted, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	// storage 往返会把 []string 归一成 []interface{}（与 runtimeapi 读取端兼容）。
	stringList := func(value interface{}) []string {
		switch typed := value.(type) {
		case []string:
			return typed
		case []interface{}:
			out := make([]string, 0, len(typed))
			for _, item := range typed {
				if text, ok := item.(string); ok {
					out = append(out, text)
				}
			}
			return out
		default:
			return nil
		}
	}
	disabled, ok := persisted.GetContext(SessionMCPDisabledContextKey)
	require.True(t, ok, "session MCP disabled override must survive the actor persist")
	assert.Equal(t, []string{"chrome-devtools"}, stringList(disabled))
	enabled, ok := persisted.GetContext(SessionMCPEnabledContextKey)
	require.True(t, ok, "session MCP temp-enabled override must survive the actor persist")
	assert.Equal(t, []string{"demo-off"}, stringList(enabled))
}

func TestSessionActorStopAsyncFromOwnRunGoroutineDoesNotDeadlock(t *testing.T) {
	// Regression for the 25840 deadlock: the close tool executed on the
	// actor's own run goroutine used to call Stop/StopContext, which waits
	// for a.done. done only closes after the actor loop drains
	// activeRunWG — which includes the caller's own run goroutine, so the
	// wait never completes. StopAsync breaks the cycle: it signals the stop
	// and cancels in-flight runs but never waits.
	store := &failingRuntimeStateStore{}
	actor := &SessionActor{
		id:         "self-stop-session",
		cmdCh:      make(chan Command, 4),
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
		stateStore: store,
	}
	actor.Start()

	// An in-flight run is holding activeRunWG; the Close-tool invocation is
	// modelled after it as an extra run goroutine (the tool executes in a
	// run goroutine, not on the actor loop).
	actor.activeRunWG.Add(1)

	stopped := make(chan struct{})
	go func() {
		actor.StopAsync()
		close(stopped)
		// The cancelled run unwinds and returns (provider call aborted by
		// the run cancellation / response-header guard).
		actor.activeRunWG.Done()
	}()

	select {
	case <-stopped:
		// StopAsync returned promptly; the old synchronous Stop would
		// still be blocked on <-done here.
	case <-time.After(500 * time.Millisecond):
		t.Fatal("StopAsync blocked: synchronous stop inside a run goroutine deadlocks")
	}

	select {
	case <-actor.done:
		// The loop drained activeRunWG and exited once the run returned.
	case <-time.After(2 * time.Second):
		t.Fatal("actor did not finish stopping after the run returned")
	}
}

func TestSessionActorSubmitPromptReturnsWhenLoopExitsBeforeReply(t *testing.T) {
	actor := &SessionActor{
		cmdCh: make(chan Command, 1),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	actor.startOnce.Do(func() {})

	resultCh := make(chan error, 1)
	go func() {
		_, err := actor.SubmitPrompt(context.Background(), "retry", nil)
		resultCh <- err
	}()

	require.Eventually(t, func() bool { return len(actor.cmdCh) == 1 }, 250*time.Millisecond, time.Millisecond)
	close(actor.done)

	select {
	case err := <-resultCh:
		if !errors.Is(err, ErrSessionActorStopped) {
			t.Fatalf("expected stopped actor error, got %v", err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("SubmitPrompt blocked after the actor loop exited")
	}
}

type capturingSequenceProvider struct {
	name         string
	responses    []*llm.LLMResponse
	requests     []*llm.LLMRequest
	callCount    int
	capabilities map[string]agentconfig.ModelCapabilitySpec
}

func (p *capturingSequenceProvider) Name() string {
	return p.name
}

func (p *capturingSequenceProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	if req != nil {
		cloned := &llm.LLMRequest{
			Provider:        req.Provider,
			Model:           req.Model,
			Tools:           append([]types.ToolDefinition(nil), req.Tools...),
			MaxTokens:       req.MaxTokens,
			Temperature:     req.Temperature,
			ReasoningEffort: req.ReasoningEffort,
			Thinking:        types.CloneThinkingConfig(req.Thinking),
			Stream:          req.Stream,
		}
		if len(req.Metadata) > 0 {
			cloned.Metadata = make(map[string]interface{}, len(req.Metadata))
			for key, value := range req.Metadata {
				cloned.Metadata[key] = value
			}
		}
		if len(req.Messages) > 0 {
			cloned.Messages = make([]types.Message, len(req.Messages))
			for index := range req.Messages {
				cloned.Messages[index] = *req.Messages[index].Clone()
			}
		}
		p.requests = append(p.requests, cloned)
	}
	if p.callCount >= len(p.responses) {
		return &llm.LLMResponse{Content: "done", Model: p.name}, nil
	}
	response := p.responses[p.callCount]
	p.callCount++
	return response, nil
}

func (p *capturingSequenceProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	response, err := p.Call(ctx, req)
	ch := make(chan llm.StreamChunk, 2)
	go func() {
		defer close(ch)
		if err != nil {
			ch <- llm.StreamChunk{Type: llm.EventTypeError, Error: err.Error(), Done: true}
			return
		}
		if response != nil && strings.TrimSpace(response.Content) != "" {
			ch <- llm.StreamChunk{Type: llm.EventTypeText, Content: response.Content}
		}
		ch <- llm.StreamChunk{Type: llm.EventTypeDone, Done: true}
	}()
	return ch, nil
}

func (p *capturingSequenceProvider) CountTokens(text string) int {
	return len(text) / 4
}

func (p *capturingSequenceProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{
		MaxContextTokens:  128000,
		MaxOutputTokens:   4096,
		SupportsTools:     true,
		SupportsStreaming: true,
		SupportsJSONMode:  true,
	}
}

func (p *capturingSequenceProvider) CheckHealth(ctx context.Context) error {
	return nil
}

func (p *capturingSequenceProvider) ResolveModelCapability(requestedModel string) (string, agentconfig.ModelCapabilitySpec, bool) {
	capability, ok := llm.ResolveModelCapabilitySpec(requestedModel, p.capabilities)
	return requestedModel, capability, ok
}

// remoteUnsupportedProvider models a ProviderWrapper whose protocol is not
// codex: it satisfies llm.RemoteCompactionProvider but reports the same
// ErrRemoteCompactUnsupported the production wrapper returns for non-codex
// providers.
type remoteUnsupportedProvider struct {
	*capturingSequenceProvider
}

func (p *remoteUnsupportedProvider) RemoteCompact(ctx context.Context, req llm.RemoteCompactRequest) (*llm.RemoteCompactResponse, error) {
	return nil, llm.ErrRemoteCompactUnsupported
}

type simpleEchoMCPManager struct {
	callCount int
	messages  []string
}

func (m *simpleEchoMCPManager) FindTool(toolName string) (skill.ToolInfo, error) {
	if toolName != "team_echo" {
		return skill.ToolInfo{}, fmt.Errorf("tool not found: %s", toolName)
	}
	return skill.ToolInfo{
		Name:          toolName,
		Description:   "Echo tool for tests",
		MCPName:       "test-mcp",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
		Enabled:       true,
	}, nil
}

func (m *simpleEchoMCPManager) CallTool(ctx interface{}, mcpName, toolName string, args map[string]interface{}) (interface{}, error) {
	message, _ := args["message"].(string)
	m.callCount++
	m.messages = append(m.messages, strings.TrimSpace(message))
	if strings.TrimSpace(message) == "" {
		return "ok", nil
	}
	return "echo: " + strings.TrimSpace(message), nil
}

func (m *simpleEchoMCPManager) ListTools() []skill.ToolInfo {
	info, _ := m.FindTool("team_echo")
	return []skill.ToolInfo{info}
}

func requestMessagesContain(messages []types.Message, role, content string) bool {
	for _, message := range messages {
		if message.Role == role && strings.Contains(message.Content, content) {
			return true
		}
	}
	return false
}

type failingLLMProvider struct {
	name     string
	err      error
	requests []*llm.LLMRequest
}

func (p *failingLLMProvider) Name() string {
	return p.name
}

func (p *failingLLMProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	if req != nil {
		p.requests = append(p.requests, &llm.LLMRequest{
			Provider: req.Provider,
			Model:    req.Model,
		})
	}
	return nil, p.err
}

func (p *failingLLMProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	return nil, p.err
}

func (p *failingLLMProvider) CountTokens(text string) int {
	return len(text) / 4
}

func (p *failingLLMProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{
		MaxContextTokens: 128000,
		SupportsTools:    true,
	}
}

func (p *failingLLMProvider) CheckHealth(ctx context.Context) error {
	return nil
}

type cancelBlockingLLMProvider struct {
	name    string
	entered chan struct{}
}

type ignoreCancelLLMCall struct {
	release  chan struct{}
	returned chan struct{}
	response string
}

// ignoreCancelLLMProvider 模拟无视 ctx 取消的挂死 provider。每次调用有独立
// release，测试可先完成新 run、继续挂住旧 run，再单独放行旧 run 收尾。
type ignoreCancelLLMProvider struct {
	name      string
	entered   chan *ignoreCancelLLMCall
	shutdown  chan struct{}
	responses int32
}

func (p *ignoreCancelLLMProvider) Name() string { return p.name }

func (p *ignoreCancelLLMProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	sequence := atomic.AddInt32(&p.responses, 1)
	call := &ignoreCancelLLMCall{
		release:  make(chan struct{}),
		returned: make(chan struct{}),
		response: fmt.Sprintf("released-%d", sequence),
	}
	defer close(call.returned)
	select {
	case p.entered <- call:
	case <-p.shutdown:
		return nil, errors.New("provider shut down")
	}
	select {
	case <-call.release:
	case <-p.shutdown:
		return nil, errors.New("provider shut down")
	}
	return &llm.LLMResponse{
		Content: call.response,
		Usage: &types.TokenUsage{
			PromptTokens:     10,
			CompletionTokens: 5,
			TotalTokens:      15,
		},
		Model: "test-model",
	}, nil
}

func (p *ignoreCancelLLMProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	return nil, fmt.Errorf("streaming is not supported")
}

func (p *ignoreCancelLLMProvider) CountTokens(text string) int {
	return len(text) / 4
}

func (p *ignoreCancelLLMProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{
		MaxContextTokens: 128000,
		SupportsTools:    true,
	}
}

func (p *ignoreCancelLLMProvider) CheckHealth(ctx context.Context) error { return nil }

func (p *cancelBlockingLLMProvider) Name() string {
	return p.name
}

func (p *cancelBlockingLLMProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	select {
	case p.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (p *cancelBlockingLLMProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	return nil, fmt.Errorf("streaming is not supported")
}

func (p *cancelBlockingLLMProvider) CountTokens(text string) int {
	return len(text) / 4
}

func (p *cancelBlockingLLMProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{
		MaxContextTokens: 128000,
		SupportsTools:    true,
	}
}

func (p *cancelBlockingLLMProvider) CheckHealth(ctx context.Context) error {
	return nil
}

func TestNewPendingToolInvocationGeneratesDeterministicStandaloneID(t *testing.T) {
	argsJSON := []byte(`{"prompt":"Need confirmation","required":true}`)

	first, err := newPendingToolInvocation(context.Background(), "", toolbroker.ToolAskUserQuestion, argsJSON)
	require.NoError(t, err)
	second, err := newPendingToolInvocation(context.Background(), "", toolbroker.ToolAskUserQuestion, argsJSON)
	require.NoError(t, err)

	require.Equal(t, first.ToolCallID, second.ToolCallID)
	require.True(t, strings.HasPrefix(first.ToolCallID, "toolcall_pending_"))
	require.Len(t, first.BatchToolCalls, 1)
	require.Equal(t, first.ToolCallID, first.BatchToolCalls[0].ToolCallID)
}

func TestNewPendingToolInvocationInfersStableCurrentBatchToolCallID(t *testing.T) {
	firstArgs := map[string]interface{}{"message": "first"}
	secondArgs := map[string]interface{}{"message": "second"}
	firstID := types.DeterministicToolCallID("toolcall_", 0, "team_echo", firstArgs)
	secondID := types.DeterministicToolCallID("toolcall_", 1, "team_echo", secondArgs)

	ctx := agent.WithToolBatchContext(context.Background(), []types.ToolCall{
		{Name: "team_echo", Args: firstArgs},
		{Name: "team_echo", Args: secondArgs},
	}, "", []types.Message{
		*types.NewToolMessage(firstID, "echo: first"),
	})

	first, err := newPendingToolInvocation(ctx, "", "team_echo", []byte(`{"message":"second"}`))
	require.NoError(t, err)
	second, err := newPendingToolInvocation(ctx, "", "team_echo", []byte(`{"message":"second"}`))
	require.NoError(t, err)

	require.Equal(t, secondID, first.ToolCallID)
	require.Equal(t, first.ToolCallID, second.ToolCallID)
	require.Len(t, first.BatchToolCalls, 2)
	require.Equal(t, firstID, first.BatchToolCalls[0].ToolCallID)
	require.Equal(t, secondID, first.BatchToolCalls[1].ToolCallID)
}

func TestSessionActorRequestApprovalExpiresWithStructuredError(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "approval-expiry-user")
	require.NoError(t, err)

	apiAgent := agent.NewAgent(&agent.Config{
		Name:     "approval-expiry-agent",
		Model:    "test-model",
		MaxSteps: 1,
	}, nil)
	runtimeStore := NewInMemoryRuntimeStore(32)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	_, err = actor.RequestApproval(ctx, runtimepolicy.ApprovalRequest{
		ID:         "approval-expiry",
		SessionID:  session.ID,
		ToolCallID: "tool-expiry",
		ToolName:   "write_file",
		ExpiresAt:  time.Now().UTC().Add(40 * time.Millisecond),
	})
	require.Error(t, err)
	require.True(t, runtimeerrors.Is(err, runtimeerrors.ErrApprovalExpired), "unexpected error: %v", err)

	state := actor.State()
	require.NotNil(t, state)
	require.Equal(t, SessionIdle, state.Status)
	require.Nil(t, state.PendingApproval)
	require.Nil(t, state.PendingTool)

	events, listErr := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, listErr)
	require.NotEmpty(t, events)
	last := events[len(events)-1]
	require.Equal(t, EventApprovalResolved, last.Type)
	require.Equal(t, string(runtimeerrors.ErrApprovalExpired), last.Payload["error_code"])
}

func TestSessionActorLeaseLostFencesDurableWrites(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "lease-lost-user")
	require.NoError(t, err)

	apiAgent := agent.NewAgent(&agent.Config{Name: "lease-lost-agent", Model: "test-model"}, nil)
	runtimeStore := NewInMemoryRuntimeStore(16)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	actor.MarkLeaseLost(errors.New("renew failed"))
	require.True(t, actor.LeaseLost())
	require.ErrorIs(t, actor.updateState(ctx, func(*RuntimeState) error { return nil }), ErrSessionLeaseLost)
	require.ErrorIs(t, actor.persistSession(ctx, session), ErrSessionLeaseLost)
	actor.publish(runtimeevents.Event{Type: EventSessionEnd})
	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	require.Empty(t, events, "lease-lost publish must not append durable events")

	actor.ClearLeaseLost()
	require.NoError(t, actor.updateState(ctx, func(state *RuntimeState) error {
		state.Status = SessionIdle
		return nil
	}))
}

func TestSessionActorApplyRunOverridesRestoresContextAndToolPolicy(t *testing.T) {
	apiAgent := agent.NewAgent(&agent.Config{
		Name:    "run-override-agent",
		Options: map[string]interface{}{"team_id": "old-team"},
	}, nil)
	previousPolicy := agent.NewToolExecutionPolicy([]string{"read_file"}, false)
	apiAgent.SetToolExecutionPolicy(previousPolicy)
	actor := &SessionActor{agent: apiAgent}

	restore := actor.applyRunOverrides(&RunRouteOverride{
		TeamID:       "team-run",
		TaskID:       "task-run",
		DisableTools: true,
	})
	cfg := apiAgent.GetConfig()
	assert.Equal(t, "team-run", cfg.Options["team_id"])
	assert.Equal(t, "task-run", cfg.Options["task_id"])
	assert.Equal(t, true, cfg.Options[llm.MetadataKeyDisableTools])
	assert.False(t, apiAgent.GetToolExecutionPolicy().AllowsTool("read_file"))

	restore()
	assert.Equal(t, "old-team", cfg.Options["team_id"])
	_, hasTask := cfg.Options["task_id"]
	assert.False(t, hasTask)
	_, hasDisable := cfg.Options[llm.MetadataKeyDisableTools]
	assert.False(t, hasDisable)
	assert.Same(t, previousPolicy, apiAgent.GetToolExecutionPolicy())
}

func TestSessionActorSubmitPromptUpdatesSession(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "gpt-4",
		MaxRetries:   1,
	})
	mockProvider := NewMockLLMProviderForChat()
	runtime.RegisterProvider(mockProvider.Name(), mockProvider)
	_ = runtime.RegisterProviderAlias("gpt-4", mockProvider.Name())

	agentCfg := &agent.Config{
		Name:         "actor-test-agent",
		Model:        "gpt-4",
		MaxSteps:     3,
		SystemPrompt: "You are a helpful assistant.",
	}
	apiAgent := agent.NewAgentWithLLM(agentCfg, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	result, err := actor.SubmitPrompt(ctx, "Hello there", nil)
	require.NoError(t, err)
	require.NotNil(t, result)

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.GreaterOrEqual(t, len(updated.History), 1)
	require.Equal(t, "assistant", updated.History[len(updated.History)-1].Role)

	state := actor.State()
	require.NotNil(t, state)
	require.Equal(t, SessionIdle, state.Status)

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	require.NotEmpty(t, events)
}

func TestSessionActorInterruptClearsBusyRuntimeState(t *testing.T) {
	ctx := context.Background()
	runtimeStore := NewInMemoryRuntimeStore(64)
	sessionID := "actor-interrupt-state"
	require.NoError(t, runtimeStore.SaveState(ctx, &RuntimeState{
		SessionID:     sessionID,
		Status:        SessionRunning,
		CurrentTurnID: "turn_busy",
		CurrentRunMeta: &team.RunMeta{
			PermissionMode: "default",
		},
		FrozenTurnTools:    []types.ToolDefinition{{Name: "grep"}},
		FrozenTurnToolsSet: true,
		PendingTool: &PendingToolInvocation{
			ToolCallID: "tool_busy",
			ToolName:   "grep",
		},
		PendingApproval: &runtimepolicy.ApprovalRequest{
			ID:       "approval_busy",
			ToolName: "grep",
		},
		PendingQuestion: &toolbroker.UserQuestionRequest{
			ID:     "question_busy",
			Prompt: "continue?",
		},
	}))

	actor := &SessionActor{
		id:         sessionID,
		stateStore: runtimeStore,
		eventStore: runtimeStore,
		eventBus:   runtimeevents.NewBus(),
	}
	require.NoError(t, actor.loadState(ctx))

	reply := make(chan InterruptOutcome, 1)
	actor.handleInterrupt(Interrupt{Reply: reply})
	<-reply

	state, err := runtimeStore.LoadState(ctx, sessionID)
	require.NoError(t, err)
	require.NotNil(t, state)
	require.Equal(t, SessionStopped, state.Status)
	require.Empty(t, state.CurrentTurnID)
	require.Nil(t, state.CurrentRunMeta)
	require.Nil(t, state.PendingTool)
	require.Nil(t, state.PendingApproval)
	require.Nil(t, state.PendingQuestion)
	require.False(t, state.FrozenTurnToolsSet)
	require.Empty(t, state.FrozenTurnTools)
}

func TestSessionActorRecoversOrphanedRunningStateAndAcceptsPrompt(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-recovered-running-user")
	require.NoError(t, err)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "gpt-4",
		MaxRetries:   1,
	})
	mockProvider := NewMockLLMProviderForChat()
	require.NoError(t, runtime.RegisterProvider(mockProvider.Name(), mockProvider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-4", mockProvider.Name()))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-recovered-running-agent",
		Model:    "gpt-4",
		MaxSteps: 3,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(64)
	require.NoError(t, runtimeStore.SaveState(ctx, &RuntimeState{
		SessionID:     session.ID,
		Status:        SessionRunning,
		CurrentTurnID: "turn_orphaned",
		CurrentRunMeta: &team.RunMeta{
			PermissionMode: "default",
		},
		FrozenTurnTools:    []types.ToolDefinition{{Name: "grep"}},
		FrozenTurnToolsSet: true,
		UpdatedAt:          time.Now().UTC().Add(-time.Minute),
	}))

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
		RecoverStale: true,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	recovered := actor.State()
	require.NotNil(t, recovered)
	require.Equal(t, SessionStopped, recovered.Status)
	require.Empty(t, recovered.CurrentTurnID)
	require.Nil(t, recovered.CurrentRunMeta)
	require.False(t, recovered.FrozenTurnToolsSet)
	require.Empty(t, recovered.FrozenTurnTools)

	persisted, err := runtimeStore.LoadState(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, persisted)
	require.Equal(t, SessionStopped, persisted.Status)
	require.Empty(t, persisted.CurrentTurnID)

	result, err := actor.SubmitPrompt(ctx, "continue after restore", nil)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, SessionIdle, actor.State().Status)
}

func TestLoadRuntimeStateForInspectionReconcilesRunningStateWithoutLiveLease(t *testing.T) {
	ctx := context.Background()
	runtimeStore := NewInMemoryRuntimeStore(64)
	sessionID := "inspection-stale-running"
	require.NoError(t, runtimeStore.SaveState(ctx, &RuntimeState{
		SessionID:     sessionID,
		Status:        SessionRunning,
		CurrentTurnID: "turn-stale",
		UpdatedAt:     time.Now().UTC().Add(-time.Minute),
	}))
	_, err := runtimeStore.AcquireLease(ctx, LeaseRequest{
		SessionID: sessionID,
		OwnerID:   "owner-stale",
		OwnerKind: "test",
		TTL:       time.Second,
		Now:       time.Now().UTC().Add(-time.Minute),
	})
	require.NoError(t, err)

	state, err := LoadRuntimeStateForInspection(ctx, runtimeStore, sessionID)
	require.NoError(t, err)
	require.NotNil(t, state)
	require.Equal(t, SessionStopped, state.Status)
	require.Empty(t, state.CurrentTurnID)

	persisted, err := runtimeStore.LoadState(ctx, sessionID)
	require.NoError(t, err)
	require.Equal(t, SessionStopped, persisted.Status)
}

func TestLoadRuntimeStateForInspectionPreservesRunningStateWithLiveLease(t *testing.T) {
	ctx := context.Background()
	runtimeStore := NewInMemoryRuntimeStore(64)
	sessionID := "inspection-live-running"
	require.NoError(t, runtimeStore.SaveState(ctx, &RuntimeState{
		SessionID:     sessionID,
		Status:        SessionRunning,
		CurrentTurnID: "turn-live",
		UpdatedAt:     time.Now().UTC(),
	}))
	_, err := runtimeStore.AcquireLease(ctx, LeaseRequest{
		SessionID: sessionID,
		OwnerID:   "owner-live",
		OwnerKind: "test",
		TTL:       time.Minute,
	})
	require.NoError(t, err)

	state, err := LoadRuntimeStateForInspection(ctx, runtimeStore, sessionID)
	require.NoError(t, err)
	require.NotNil(t, state)
	require.Equal(t, SessionRunning, state.Status)
	require.Equal(t, "turn-live", state.CurrentTurnID)
}

func TestSessionActorSubmitPromptRouteOverrideAppliesToNextLLMRequestOnly(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-route-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "base-provider",
		DefaultModel:    "base-model",
		MaxRetries:      0,
	})
	baseProvider := &capturingSequenceProvider{
		name: "base-provider",
		responses: []*llm.LLMResponse{{
			Content: "base reply",
			Model:   "base-model",
		}},
	}
	routeProvider := &capturingSequenceProvider{
		name: "route-provider",
		responses: []*llm.LLMResponse{{
			Content: "route reply",
			Model:   "route-model",
		}},
	}
	require.NoError(t, runtime.RegisterProvider(baseProvider.Name(), baseProvider))
	require.NoError(t, runtime.RegisterProvider(routeProvider.Name(), routeProvider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-route-test",
		Provider: "base-provider",
		Model:    "base-model",
		MaxSteps: 1,
	}, nil, runtime)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   NewInMemoryRuntimeStore(64),
	})
	require.NoError(t, err)

	first, err := actor.SubmitPrompt(ctx, "Use the routed model for this run.", nil, SubmitPromptOption{
		RouteOverride: &RunRouteOverride{
			Provider:        "route-provider",
			Model:           "route-model",
			ReasoningEffort: "high",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, first)

	require.Len(t, routeProvider.requests, 1)
	require.Equal(t, "route-provider", routeProvider.requests[0].Provider)
	require.Equal(t, "route-model", routeProvider.requests[0].Model)
	require.Equal(t, "high", routeProvider.requests[0].ReasoningEffort)
	require.Empty(t, baseProvider.requests)

	second, err := actor.SubmitPrompt(ctx, "Use the base model for this run.", nil)
	require.NoError(t, err)
	require.NotNil(t, second)

	require.Len(t, routeProvider.requests, 1)
	require.Len(t, baseProvider.requests, 1)
	require.Equal(t, "base-provider", baseProvider.requests[0].Provider)
	require.Equal(t, "base-model", baseProvider.requests[0].Model)
	require.Empty(t, baseProvider.requests[0].ReasoningEffort)

	cfg := apiAgent.GetConfig()
	require.NotNil(t, cfg)
	require.Equal(t, "base-provider", cfg.Provider)
	require.Equal(t, "base-model", cfg.Model)
}

func TestSessionActorApproveToolResumeUsesRouteOverrideFromRunMeta(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-route-approval-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "base-provider",
		DefaultModel:    "base-model",
		MaxRetries:      0,
	})
	baseProvider := &capturingSequenceProvider{
		name: "base-provider",
		responses: []*llm.LLMResponse{{
			Content: "base reply",
			Model:   "base-model",
		}},
	}
	routeProvider := &capturingSequenceProvider{
		name: "route-provider",
		responses: []*llm.LLMResponse{
			{
				Content: "route needs approval",
				Model:   "route-model",
				ToolCalls: []types.ToolCall{{
					ID:   "tool_route_approval",
					Name: "team_echo",
					Args: map[string]interface{}{"message": "hello"},
				}},
			},
			{
				Content: "route resumed",
				Model:   "route-model",
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider(baseProvider.Name(), baseProvider))
	require.NoError(t, runtime.RegisterProvider(routeProvider.Name(), routeProvider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-route-approval-test",
		Provider: "base-provider",
		Model:    "base-model",
		MaxSteps: 3,
	}, &simpleEchoMCPManager{}, runtime)
	apiAgent.SetPermissionEngine(&agent.PermissionEngine{
		Callback: func(ctx context.Context, req runtimepolicy.EvalRequest) (runtimepolicy.Decision, string, error) {
			if req.ToolName == "team_echo" {
				return runtimepolicy.Decision{Type: runtimepolicy.DecisionAsk}, "manual approval", nil
			}
			return runtimepolicy.Decision{Type: runtimepolicy.DecisionAllow}, "", nil
		},
	})

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor1, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	runMeta := &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:               "team-route-approval",
			AgentID:              "mate-route-approval",
			CurrentTaskID:        "task-route-approval",
			RouteProvider:        "route-provider",
			RouteModel:           "route-model",
			RouteReasoningEffort: "high",
		},
	}
	resultCh := make(chan *agent.Result, 1)
	errCh := make(chan error, 1)
	go func() {
		result, submitErr := actor1.SubmitPrompt(ctx, "Start routed approval flow.", runMeta, SubmitPromptOption{
			RouteOverride: &RunRouteOverride{
				Provider:        "route-provider",
				Model:           "route-model",
				ReasoningEffort: "high",
			},
		})
		resultCh <- result
		errCh <- submitErr
	}()

	var requestID string
	require.Eventually(t, func() bool {
		state := actor1.State()
		if state == nil || state.PendingApproval == nil || state.PendingTool == nil {
			return false
		}
		if state.Status != SessionWaitingApproval || state.PendingTool.ToolCallID != "tool_route_approval" {
			return false
		}
		requestID = state.PendingApproval.ID
		return requestID != ""
	}, 5*time.Second, 20*time.Millisecond)

	actor2, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	require.NoError(t, actor2.ApproveTool(context.Background(), requestID, true))

	require.Eventually(t, func() bool {
		state := actor2.State()
		if state == nil || state.Status != SessionIdle || state.PendingApproval != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(context.Background(), session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) == 0 {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "route resumed"
	}, 5*time.Second, 20*time.Millisecond)

	require.Len(t, routeProvider.requests, 2)
	for _, request := range routeProvider.requests {
		require.Equal(t, "route-provider", request.Provider)
		require.Equal(t, "route-model", request.Model)
		require.Equal(t, "high", request.ReasoningEffort)
	}
	require.Empty(t, baseProvider.requests)

	cancel()
	select {
	case <-errCh:
	case <-time.After(2 * time.Second):
		t.Fatal("original routed approval submit did not exit after cancellation")
	}
	select {
	case <-resultCh:
	default:
	}
}

func TestRunRouteOverrideFromRunMetaUsesCurrentTeamRoute(t *testing.T) {
	assert.Nil(t, runRouteOverrideFromRunMeta(nil))
	assert.Nil(t, runRouteOverrideFromRunMeta(&team.RunMeta{
		Team: &team.TeamRunMeta{
			Difficulty: "hard",
		},
	}))

	override := runRouteOverrideFromRunMeta(&team.RunMeta{
		Team: &team.TeamRunMeta{
			RouteProvider:        " route-provider ",
			RouteModel:           " route-model ",
			RouteReasoningEffort: " high ",
		},
	})
	require.NotNil(t, override)
	assert.Equal(t, "route-provider", override.Provider)
	assert.Equal(t, "route-model", override.Model)
	assert.Equal(t, "high", override.ReasoningEffort)
}

func TestSessionActorContinueUsesTransientPromptAndStripsIt(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	session.AddMessage(*types.NewAssistantMessage("previous result"))
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-continue-model",
		MaxRetries:   0,
	})
	provider := &capturingSequenceProvider{
		name: "test-continue-model",
		responses: []*llm.LLMResponse{{
			Content: "audit complete",
			Model:   "test-continue-model",
		}},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:  "actor-continue-test-agent",
		Model: "test-continue-model",
	}, nil, runtime)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   NewInMemoryRuntimeStore(64),
	})
	require.NoError(t, err)

	result, err := actor.Continue(ctx, nil, ContinueOption{
		ContinuationPrompt: "hidden completion audit",
		ContinuationMetadata: map[string]interface{}{
			"hidden_goal_audit": true,
		},
		StripMetadataKeys: []string{"hidden_goal_audit"},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotEmpty(t, provider.requests)
	require.True(t, requestMessagesContain(provider.requests[0].Messages, "user", "hidden completion audit"))

	loaded, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.False(t, requestMessagesContain(loaded.History, "user", "hidden completion audit"))
	require.True(t, requestMessagesContain(loaded.History, "assistant", "audit complete"))
}

func TestSessionActorSubmitPromptRollsBackPromptWhenInitialLLMRequestFails(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	session.AddMessage(*types.NewUserMessage("previous"))
	session.AddMessage(*types.NewAssistantMessage("ack"))
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "failing-provider",
		DefaultModel:    "gpt-5.5",
		MaxRetries:      0,
	})
	provider := &failingLLMProvider{
		name: "failing-provider",
		err:  fmt.Errorf("HTTP 503: model_not_found"),
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5.5", provider.Name()))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-failure-test",
		Provider: provider.Name(),
		Model:    "gpt-5.5",
		MaxSteps: 3,
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	result, err := actor.SubmitPrompt(ctx, "ls", nil)
	require.Error(t, err)
	require.NotNil(t, result)

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, updated.History, 2)
	require.Equal(t, "previous", updated.History[0].Content)
	require.Equal(t, "ack", updated.History[1].Content)
	require.Len(t, provider.requests, 1)
}

func TestNewSessionActor_DefaultLoopConfigEnablesBoundedParallelTools(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	apiAgent := agent.NewAgent(&agent.Config{
		Name:         "actor-fallback-test",
		Model:        "test-model",
		MaxSteps:     3,
		SystemPrompt: "You are a helpful assistant.",
	}, nil)

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		SessionStore: storage,
	})
	require.NoError(t, err)
	require.NotNil(t, actor)
	require.NotNil(t, actor.loopConfig)
	assert.True(t, actor.loopConfig.EnableParallelTools)
	assert.Equal(t, 4, actor.loopConfig.MaxParallelToolCalls)
}

type reasoningOnlyActorProvider struct{}

func (*reasoningOnlyActorProvider) Name() string { return "reasoning-only-actor-provider" }

func (*reasoningOnlyActorProvider) Call(context.Context, *llm.LLMRequest) (*llm.LLMResponse, error) {
	return &llm.LLMResponse{
		Content: "",
		Model:   "reasoning-only-model",
		ReasoningBlock: &types.ReasoningBlock{
			Provider:   "reasoning-only-actor-provider",
			Format:     "summary",
			Summary:    "authoritative reasoning without assistant text",
			Visibility: types.ReasoningVisibilitySummary,
		},
		Usage: &types.TokenUsage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5},
	}, nil
}

func (p *reasoningOnlyActorProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	ch := make(chan llm.StreamChunk, 1)
	close(ch)
	return ch, nil
}

func (*reasoningOnlyActorProvider) CountTokens(text string) int { return len(text) / 4 }

func (*reasoningOnlyActorProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{
		MaxContextTokens: 128000, MaxOutputTokens: 4096,
		SupportsTools: true, SupportsStreaming: false,
	}
}

func (*reasoningOnlyActorProvider) CheckHealth(context.Context) error { return nil }

func TestSessionActorSubmitPrompt_PublishesAssistantMessageBeforeSessionEnd(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "gpt-4",
		MaxRetries:   1,
	})
	mockProvider := NewMockLLMProviderForChat()
	runtime.RegisterProvider(mockProvider.Name(), mockProvider)
	_ = runtime.RegisterProviderAlias("gpt-4", mockProvider.Name())

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-order-test",
		Model:        "gpt-4",
		MaxSteps:     3,
		SystemPrompt: "You are a helpful assistant.",
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	result, err := actor.SubmitPrompt(ctx, "Hello there", &team.RunMeta{Source: "driver:goal"})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotEmpty(t, strings.TrimSpace(result.Output))

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)

	assistantIndex := -1
	sessionEndIndex := -1
	var sessionStartTurnID string
	var assistantPayload map[string]interface{}
	var assistantDeltas []runtimeevents.Event
	var sessionEndPayload map[string]interface{}
	for index, event := range events {
		switch event.Type {
		case EventSessionStart:
			sessionStartTurnID, _ = event.Payload["turn_id"].(string)
		case EventAssistantDelta:
			assistantDeltas = append(assistantDeltas, event)
		case EventAssistantMessage:
			if assistantIndex < 0 {
				assistantIndex = index
				assistantPayload = event.Payload
			}
		case EventSessionEnd:
			if sessionEndIndex < 0 {
				sessionEndIndex = index
				sessionEndPayload = event.Payload
			}
		}
	}

	require.GreaterOrEqual(t, assistantIndex, 0)
	require.GreaterOrEqual(t, sessionEndIndex, 0)
	require.Less(t, assistantIndex, sessionEndIndex)
	require.NotEmpty(t, sessionStartTurnID)
	require.Equal(t, sessionStartTurnID, result.TurnID)
	require.Equal(t, result.TurnID, assistantPayload["turn_id"])
	require.Equal(t, "snapshot", assistantPayload["mode"])
	if len(assistantDeltas) > 0 {
		streamID, _ := assistantPayload["stream_id"].(string)
		require.NotEmpty(t, streamID)
		for index, event := range assistantDeltas {
			require.Equal(t, result.TurnID, event.Payload["turn_id"])
			require.Equal(t, streamID, event.Payload["stream_id"])
			require.Equal(t, "append", event.Payload["mode"])
			require.EqualValues(t, index+1, event.Payload["sequence"])
		}
		require.EqualValues(t, len(assistantDeltas)+1, assistantPayload["sequence"])
	}
	require.NotNil(t, result.Usage)
	require.Equal(t, result.Usage.PromptTokens, sessionEndPayload["usage_prompt_tokens"])
	require.Equal(t, result.Usage.CompletionTokens, sessionEndPayload["usage_completion_tokens"])
	require.Equal(t, result.Usage.TotalTokens, sessionEndPayload["usage_total_tokens"])
	require.Equal(t, "driver:goal", sessionEndPayload["run_source"],
		"session_end must carry the run source so host drivers can scope tolerance")
	require.Equal(t, true, sessionEndPayload["output_present"],
		"session_end must distinguish a real text answer from an empty continuation")

	// Provider usage must be persisted as the observed context measurement so
	// the next pre-turn auto-compact trigger uses real prompt_tokens instead of
	// the heuristic estimator.
	reloaded, err := manager.Get(ctx, session.ID)
	require.NoError(t, err)
	require.EqualValues(t, result.Usage.PromptTokens, runtimeSessionObservedTokenUsage(reloaded),
		"provider prompt_tokens must survive as the session's observed context usage")
}

func TestSessionActorSubmitPrompt_PublishesReasoningOnlyAssistantMessage(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-reasoning-only-user")
	require.NoError(t, err)

	provider := &reasoningOnlyActorProvider{}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: provider.Name(),
		DefaultModel:    "reasoning-only-model",
		MaxRetries:      1,
	})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name: "actor-reasoning-only-test", Provider: provider.Name(),
		Model: "reasoning-only-model", MaxSteps: 3,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent: apiAgent, LLMRuntime: runtime, SessionStore: storage,
		StateStore: runtimeStore, EventStore: runtimeStore,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	result, err := actor.SubmitPrompt(ctx, "Reason without answer text.", nil)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "", result.Output)
	require.NotNil(t, result.Reasoning)

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	assistantIndex, sessionEndIndex := -1, -1
	var assistantPayload map[string]interface{}
	for index, event := range events {
		switch event.Type {
		case EventAssistantMessage:
			assistantIndex = index
			assistantPayload = event.Payload
		case EventSessionEnd:
			sessionEndIndex = index
		}
	}
	require.GreaterOrEqual(t, assistantIndex, 0)
	require.GreaterOrEqual(t, sessionEndIndex, 0)
	require.Less(t, assistantIndex, sessionEndIndex)
	require.Contains(t, assistantPayload, "content")
	require.Equal(t, "", assistantPayload["content"])
	require.Equal(t, "snapshot", assistantPayload["mode"])
	require.Equal(t, result.TurnID, assistantPayload["turn_id"])
	require.Equal(t, result.AssistantStreamID, assistantPayload["stream_id"])
	require.NotEmpty(t, assistantPayload["stream_id"])
	require.EqualValues(t, result.AssistantStreamSequence+1, assistantPayload["sequence"])
	finalReasoning := types.ReasoningBlockFromMap(assistantPayload["reasoning"])
	require.NotNil(t, finalReasoning)
	require.Equal(t, result.Reasoning.RawDisplayText(), finalReasoning.RawDisplayText())
}

func TestSessionActorInterruptConvergesStoppedStateAndTelemetry(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-cancel-user")
	require.NoError(t, err)

	provider := &cancelBlockingLLMProvider{
		name:    "cancel-blocking-provider",
		entered: make(chan struct{}, 1),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-cancel-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 3,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	type submitResponse struct {
		result *agent.Result
		err    error
	}
	responseCh := make(chan submitResponse, 1)
	go func() {
		result, submitErr := actor.SubmitPrompt(ctx, "wait until interrupted", nil)
		responseCh <- submitResponse{result: result, err: submitErr}
	}()

	select {
	case <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("provider did not start")
	}
	time.Sleep(20 * time.Millisecond)
	require.NoError(t, actor.Interrupt(ctx))

	var response submitResponse
	select {
	case response = <-responseCh:
	case <-time.After(2 * time.Second):
		t.Fatal("SubmitPrompt did not return after interrupt")
	}
	require.ErrorIs(t, response.err, context.Canceled)
	require.NotNil(t, response.result)
	require.GreaterOrEqual(t, response.result.Steps, 1)
	require.Greater(t, response.result.Duration.GetDuration(), time.Duration(0))

	state := actor.State()
	require.Equal(t, SessionStopped, state.Status)
	require.Empty(t, state.CurrentTurnID)

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	var sessionEnd map[string]interface{}
	for _, event := range events {
		if event.Type == EventSessionEnd {
			sessionEnd = event.Payload
		}
	}
	require.NotNil(t, sessionEnd)
	require.Equal(t, SessionStopped, sessionEnd["status"])
	require.Equal(t, "user_interrupt", sessionEnd["cancel_source"])
	require.Equal(t, "user_interrupt", sessionEnd["cancel_cause"])
	require.GreaterOrEqual(t, sessionEnd["steps"].(int), 1)
	require.Greater(t, sessionEnd["duration"].(int64), int64(0))
}

// 父上下文（CLI/web 的 turn ctx）被取消时，session_end 仍按既有契约记
// execution_context，但 cancel_cause 必须指出取消来自父侧，便于定位
// 「工具执行中被取消」的真实来源。
func TestSessionActorParentContextCancelRecordsCancelCause(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-parent-cancel-user")
	require.NoError(t, err)

	provider := &cancelBlockingLLMProvider{
		name:    "parent-cancel-blocking-provider",
		entered: make(chan struct{}, 1),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-parent-cancel-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 3,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	type submitResponse struct {
		result *agent.Result
		err    error
	}
	responseCh := make(chan submitResponse, 1)
	submitCtx, cancelSubmit := context.WithCancel(ctx)
	go func() {
		result, submitErr := actor.SubmitPrompt(submitCtx, "wait for parent cancel", nil)
		responseCh <- submitResponse{result: result, err: submitErr}
	}()

	select {
	case <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("provider did not start")
	}
	cancelSubmit()

	var response submitResponse
	select {
	case response = <-responseCh:
	case <-time.After(2 * time.Second):
		t.Fatal("SubmitPrompt did not return after parent ctx cancel")
	}
	require.ErrorIs(t, response.err, context.Canceled)
	require.Eventually(t, func() bool { return actor.State().Status == SessionStopped },
		2*time.Second, 20*time.Millisecond, "session state must converge to stopped")

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	var sessionEnd map[string]interface{}
	for _, event := range events {
		if event.Type == EventSessionEnd {
			sessionEnd = event.Payload
		}
	}
	require.NotNil(t, sessionEnd)
	require.Equal(t, "execution_context", sessionEnd["cancel_source"])
	require.Equal(t, "parent_context", sessionEnd["cancel_cause"])
}

// 用户中断路径会先同步打标（MarkUserInterrupt）再硬停 actor。即使命令式
// Interrupt 没来得及处理，session_end 也必须记为 user_interrupt，而不是把
// 硬停来源 actor_stop 暴露成 execution_context。
func TestSessionActorMarkUserInterruptBeforeStopKeepsUserInterruptSource(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-mark-interrupt-user")
	require.NoError(t, err)

	provider := &cancelBlockingLLMProvider{
		name:    "mark-interrupt-blocking-provider",
		entered: make(chan struct{}, 1),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-mark-interrupt-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 3,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	type submitResponse struct {
		result *agent.Result
		err    error
	}
	responseCh := make(chan submitResponse, 1)
	go func() {
		result, submitErr := actor.SubmitPrompt(ctx, "wait for interrupt then stop", nil)
		responseCh <- submitResponse{result: result, err: submitErr}
	}()

	select {
	case <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("provider did not start")
	}
	require.NotNil(t, actor.MarkUserInterrupt())

	stopCtx, cancelStop := context.WithTimeout(ctx, 2*time.Second)
	defer cancelStop()
	require.NoError(t, actor.StopContext(stopCtx))

	var response submitResponse
	select {
	case response = <-responseCh:
	case <-time.After(2 * time.Second):
		t.Fatal("SubmitPrompt did not return after stop")
	}
	require.ErrorIs(t, response.err, context.Canceled)

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	var sessionEnd map[string]interface{}
	for _, event := range events {
		if event.Type == EventSessionEnd {
			sessionEnd = event.Payload
		}
	}
	require.NotNil(t, sessionEnd)
	require.Equal(t, "user_interrupt", sessionEnd["cancel_source"])
	require.Equal(t, "user_interrupt", sessionEnd["cancel_cause"])
}

// A6：宿主硬停 actor（StopAsync/StopContext）时登记的停因必须落到
// session_end.cancel_reason。事故复盘（2026-09-27 会话 session_20260927073805_QbWBceF5）：
// 运行时刷新停 actor 时现场只有 actor_stop + context canceled，无法定位发起者。
func TestSessionActorHostStopReasonLandsInSessionEnd(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-host-stop-reason")
	require.NoError(t, err)

	provider := &cancelBlockingLLMProvider{
		name:    "host-stop-blocking-provider",
		entered: make(chan struct{}, 1),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-host-stop-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 3,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	responseCh := make(chan error, 1)
	go func() {
		_, submitErr := actor.SubmitPrompt(ctx, "wait until the host stops the actor", nil)
		responseCh <- submitErr
	}()
	select {
	case <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("provider did not start")
	}
	time.Sleep(20 * time.Millisecond)
	actor.SetNextStopReason("runtime_refresh:model")
	actor.StopAsync()

	select {
	case submitErr := <-responseCh:
		require.ErrorIs(t, submitErr, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("SubmitPrompt did not return after StopAsync")
	}

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	var sessionEnd map[string]interface{}
	for _, event := range events {
		if event.Type == EventSessionEnd {
			sessionEnd = event.Payload
		}
	}
	require.NotNil(t, sessionEnd)
	require.Equal(t, "execution_context", sessionEnd["cancel_source"])
	require.Equal(t, "actor_stop", sessionEnd["cancel_cause"])
	require.Equal(t, "runtime_refresh:model", sessionEnd["cancel_reason"])
}

func TestSessionActorInterruptDuringPrepareRunDoesNotStartProvider(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-interrupt-prepare-user")
	require.NoError(t, err)

	provider := &cancelBlockingLLMProvider{
		name:    "prepare-interrupt-provider",
		entered: make(chan struct{}, 1),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-prepare-interrupt-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 2,
	}, nil, runtime)

	prepareEntered := make(chan struct{})
	releasePrepare := make(chan struct{})
	runtimeStore := NewInMemoryRuntimeStore(32)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
		PrepareRun: func(ctx context.Context, session *Session, resume bool) error {
			close(prepareEntered)
			<-releasePrepare
			return nil
		},
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	// Pending recovery may enter startSessionRun outside the actor command loop.
	// Build that shape directly so Interrupt can race a blocked PrepareRun.
	turnID := "turn_prepare_interrupt"
	reply := make(chan SubmitResult, 1)
	run := actor.claimSessionRun(turnID, nil, reply)
	require.NoError(t, actor.updateState(ctx, func(state *RuntimeState) error {
		state.Status = SessionRunning
		state.CurrentTurnID = turnID
		state.UpdatedAt = time.Now().UTC()
		return nil
	}))
	go actor.startSessionRun(ctx, session, "do not execute", false, turnID, nil, nil, nil, reply, false, run)

	select {
	case <-prepareEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("PrepareRun did not start")
	}
	require.NoError(t, actor.Interrupt(ctx))
	close(releasePrepare)

	select {
	case outcome := <-reply:
		require.Nil(t, outcome.Result)
		require.ErrorIs(t, outcome.Err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("interrupted startup did not release its caller")
	}
	select {
	case <-provider.entered:
		t.Fatal("provider started after PrepareRun was interrupted")
	case <-time.After(100 * time.Millisecond):
	}

	state := actor.State()
	require.NotNil(t, state)
	require.Equal(t, SessionStopped, state.Status)
	require.Empty(t, state.CurrentTurnID)

	stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.NoError(t, actor.StopContext(stopCtx))
}

func TestSessionActorCanceledContextDuringPrepareRunDoesNotStartProvider(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-canceled-prepare-user")
	require.NoError(t, err)

	provider := &failingLLMProvider{
		name: "canceled-prepare-provider",
		err:  errors.New("provider must not be called"),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-canceled-prepare-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 2,
	}, nil, runtime)

	prepareEntered := make(chan struct{})
	releasePrepare := make(chan struct{})
	runtimeStore := NewInMemoryRuntimeStore(32)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
		PrepareRun: func(ctx context.Context, session *Session, resume bool) error {
			close(prepareEntered)
			<-releasePrepare
			return nil
		},
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	turnID := "turn_canceled_prepare"
	reply := make(chan SubmitResult, 1)
	run := actor.claimSessionRun(turnID, nil, reply)
	require.NoError(t, actor.updateState(ctx, func(state *RuntimeState) error {
		state.Status = SessionRunning
		state.CurrentTurnID = turnID
		state.UpdatedAt = time.Now().UTC()
		return nil
	}))
	runCtx, cancelRun := context.WithCancel(ctx)
	startupReturned := make(chan struct{})
	go func() {
		defer close(startupReturned)
		actor.startSessionRun(runCtx, session, "do not execute", false, turnID, nil, nil, nil, reply, false, run)
	}()

	select {
	case <-prepareEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("PrepareRun did not start")
	}
	cancelRun()
	close(releasePrepare)

	select {
	case outcome := <-reply:
		require.Nil(t, outcome.Result)
		require.ErrorIs(t, outcome.Err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("canceled startup did not release its caller")
	}
	select {
	case <-startupReturned:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled startup did not finish")
	}
	require.Empty(t, provider.requests, "provider started with an already canceled run context")

	state := actor.State()
	require.NotNil(t, state)
	require.Equal(t, SessionStopped, state.Status)
	require.Empty(t, state.CurrentTurnID)

	stopCtx, cancelStop := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelStop()
	require.NoError(t, actor.StopContext(stopCtx))
}

func TestSessionActorInterruptReleasesCallerWhenProviderIgnoresCancellation(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-ignore-cancel-interrupt-user")
	require.NoError(t, err)

	provider := &ignoreCancelLLMProvider{
		name:     "interrupt-ignore-cancel-provider",
		entered:  make(chan *ignoreCancelLLMCall, 1),
		shutdown: make(chan struct{}),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-ignore-cancel-interrupt-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 2,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(32)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		close(provider.shutdown)
		actor.Stop()
	})

	type submitOutcome struct {
		result *agent.Result
		err    error
	}
	done := make(chan submitOutcome, 1)
	go func() {
		result, submitErr := actor.SubmitPrompt(ctx, "ignore interrupt cancellation", nil)
		done <- submitOutcome{result: result, err: submitErr}
	}()

	var call *ignoreCancelLLMCall
	select {
	case call = <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("provider did not start")
	}
	require.NoError(t, actor.Interrupt(ctx))

	select {
	case outcome := <-done:
		require.Nil(t, outcome.result)
		require.ErrorIs(t, outcome.err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("interrupt did not release the SubmitPrompt caller")
	}
	require.Equal(t, SessionStopped, actor.State().Status)
	require.Empty(t, actor.State().CurrentTurnID)

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, actor.StopContext(stopCtx),
		"an interrupted provider that ignores cancellation must be detached from actor shutdown")

	// The provider goroutine is still deliberately blocked even though actor
	// shutdown completed. Release it so the test leaves no background work.
	close(call.release)
	select {
	case <-call.returned:
	case <-time.After(2 * time.Second):
		t.Fatal("provider call did not return after release")
	}
}

func TestSessionActorRunStallWatchdogAbortsHungRun(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-stall-user")
	require.NoError(t, err)

	bus := runtimeevents.NewBus()
	provider := &cancelBlockingLLMProvider{
		name:    "stall-blocking-provider",
		entered: make(chan struct{}, 1),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-stall-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 3,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(64)

	stalledTurn := make(chan string, 1)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:           apiAgent,
		LLMRuntime:      runtime,
		SessionStore:    storage,
		StateStore:      runtimeStore,
		EventStore:      runtimeStore,
		EventBus:        bus,
		RunStallTimeout: 300 * time.Millisecond,
		OnRunStalled: func(turnID string) {
			stalledTurn <- turnID
		},
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	type submitResponse struct {
		result *agent.Result
		err    error
	}
	responseCh := make(chan submitResponse, 1)
	go func() {
		result, submitErr := actor.SubmitPrompt(ctx, "hang forever", nil)
		responseCh <- submitResponse{result: result, err: submitErr}
	}()

	select {
	case <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("provider did not start")
	}

	var response submitResponse
	select {
	case response = <-responseCh:
	case <-time.After(3 * time.Second):
		t.Fatal("SubmitPrompt did not return after stall watchdog")
	}
	require.ErrorIs(t, response.err, context.Canceled)

	state := actor.State()
	require.Equal(t, SessionStopped, state.Status, "stall watchdog must release the busy state")
	require.Empty(t, state.CurrentTurnID)

	select {
	case turnID := <-stalledTurn:
		require.NotEmpty(t, turnID)
	case <-time.After(2 * time.Second):
		t.Fatal("OnRunStalled was not invoked")
	}

	require.Eventually(t, func() bool {
		events, listErr := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
		if listErr != nil {
			return false
		}
		for _, event := range events {
			if event.Type == EventSessionInterrupted {
				if reason, _ := event.Payload["reason"].(string); reason == "stall_timeout" {
					return true
				}
			}
		}
		return false
	}, 2*time.Second, 10*time.Millisecond,
		"expected a session_interrupted event with reason=stall_timeout")

	// The session must accept a new prompt right away instead of staying busy.
	resumeCh := make(chan submitResponse, 1)
	go func() {
		result, submitErr := actor.SubmitPrompt(context.Background(), "continue after stall", nil)
		resumeCh <- submitResponse{result: result, err: submitErr}
	}()
	select {
	case <-provider.entered:
		// 第二次进入 LLM 调用，说明 busy 锁已解除、新 turn 正常开始。
	case <-time.After(2 * time.Second):
		t.Fatal("new prompt was not accepted after stall watchdog released the busy state")
	}
	require.NoError(t, actor.Interrupt(context.Background()))
	select {
	case <-resumeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("resume did not return after interrupt")
	}
}

func TestSessionActorRunStallWatchdogToleratesSlowStreaming(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-stall-slow-user")
	require.NoError(t, err)

	bus := runtimeevents.NewBus()
	provider := &cancelBlockingLLMProvider{
		name:    "slow-stream-provider",
		entered: make(chan struct{}, 1),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-stall-slow-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 3,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(64)

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:           apiAgent,
		LLMRuntime:      runtime,
		SessionStore:    storage,
		StateStore:      runtimeStore,
		EventStore:      runtimeStore,
		EventBus:        bus,
		RunStallTimeout: 500 * time.Millisecond,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	go func() {
		_, _ = actor.SubmitPrompt(ctx, "slow but alive", nil)
	}()
	select {
	case <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("provider did not start")
	}

	// 模拟慢流式输出：持续发布 assistant_delta，watchdog 不应误杀。
	stopDelta := make(chan struct{})
	deltaDone := make(chan struct{})
	go func() {
		defer close(deltaDone)
		ticker := time.NewTicker(60 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopDelta:
				return
			case <-ticker.C:
				bus.Publish(runtimeevents.Event{
					Type:      "assistant_delta",
					SessionID: session.ID,
					Payload:   map[string]interface{}{"content": "x"},
				})
			}
		}
	}()

	time.Sleep(900 * time.Millisecond)
	if got := actor.State().Status; got != SessionRunning {
		t.Fatalf("slow streaming run was wrongly aborted, status=%s", got)
	}

	close(stopDelta)
	<-deltaDone

	// 停发 delta 后 watchdog 应最终触发（阻塞 provider 一直无结果）。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if actor.State().Status == SessionStopped {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	require.Equal(t, SessionStopped, actor.State().Status, "stall must trigger once deltas stop")
}

// TestSessionActorRunStallWatchdogToleratesToolProgress 回归：tool.progress
// （toolprotocol.EventTypeProgress）必须算作进展。长任务可能长时间只上报进度、
// 没有 tool.completed，watchdog 若只认 tool.completed 就会把这类 run 误判为
// 挂死并以 context.Canceled 结束整个 turn。
func TestSessionActorRunStallWatchdogToleratesToolProgress(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-stall-progress-user")
	require.NoError(t, err)

	bus := runtimeevents.NewBus()
	provider := &cancelBlockingLLMProvider{
		name:    "progress-only-provider",
		entered: make(chan struct{}, 1),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-stall-progress-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 3,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(64)

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:           apiAgent,
		LLMRuntime:      runtime,
		SessionStore:    storage,
		StateStore:      runtimeStore,
		EventStore:      runtimeStore,
		EventBus:        bus,
		RunStallTimeout: 500 * time.Millisecond,
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	go func() {
		_, _ = actor.SubmitPrompt(ctx, "long tool call, progress only", nil)
	}()
	select {
	case <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("provider did not start")
	}

	// 只上报 tool.progress：没有任何 tool.completed / assistant_delta。
	stopProgress := make(chan struct{})
	progressDone := make(chan struct{})
	go func() {
		defer close(progressDone)
		ticker := time.NewTicker(60 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopProgress:
				return
			case <-ticker.C:
				bus.Publish(runtimeevents.Event{
					Type:      "tool.progress",
					SessionID: session.ID,
					Payload: map[string]interface{}{
						"tool_call_id": "call-progress",
						"message":      "still running",
					},
				})
			}
		}
	}()

	time.Sleep(900 * time.Millisecond)
	if got := actor.State().Status; got != SessionRunning {
		t.Fatalf("progress-only run was wrongly aborted, status=%s", got)
	}

	close(stopProgress)
	<-progressDone

	// 停发进度后 watchdog 仍应最终触发（阻塞 provider 一直无结果）。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if actor.State().Status == SessionStopped {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	require.Equal(t, SessionStopped, actor.State().Status, "stall must trigger once progress stops")
}

func TestSessionActorRunStallWatchdogOldRunTailDoesNotClobberNewTurn(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-stall-clobber-user")
	require.NoError(t, err)

	bus := runtimeevents.NewBus()
	provider := &ignoreCancelLLMProvider{
		name:     "ignore-cancel-provider",
		entered:  make(chan *ignoreCancelLLMCall, 4),
		shutdown: make(chan struct{}),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-stall-clobber-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 2,
	}, nil, runtime)
	runtimeStore := NewInMemoryRuntimeStore(64)

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:           apiAgent,
		LLMRuntime:      runtime,
		SessionStore:    storage,
		StateStore:      runtimeStore,
		EventStore:      runtimeStore,
		EventBus:        bus,
		RunStallTimeout: 300 * time.Millisecond,
	})
	require.NoError(t, err)
	// shutdown 必须先于 Stop：若测试在 watchdog 完成所有权转移前失败，
	// 仍要唤醒无视 ctx 的 provider，避免清理阶段阻塞。
	t.Cleanup(func() {
		close(provider.shutdown)
		actor.Stop()
	})

	// 第一轮挂死：provider 无视 ctx 取消，run goroutine 卡在 LLM 调用里。
	type submitOutcome struct {
		result *agent.Result
		err    error
	}
	firstDone := make(chan submitOutcome, 1)
	go func() {
		result, submitErr := actor.SubmitPrompt(ctx, "first hang", nil)
		firstDone <- submitOutcome{result: result, err: submitErr}
	}()
	var firstCall *ignoreCancelLLMCall
	select {
	case firstCall = <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first provider call did not start")
	}
	firstTurnID := actor.State().CurrentTurnID
	require.NotEmpty(t, firstTurnID)

	// watchdog 触发中止，busy 状态应被释放（旧 run goroutine 仍未返回）。
	require.Eventually(t, func() bool {
		return actor.State().Status == SessionStopped
	}, 3*time.Second, 20*time.Millisecond)
	require.Equal(t, SessionStopped, actor.State().Status, "watchdog must abort the hung first run")
	var first submitOutcome
	select {
	case first = <-firstDone:
	case <-time.After(2 * time.Second):
		t.Fatal("watchdog did not release the blocked SubmitPrompt caller")
	}
	require.Nil(t, first.result)
	require.ErrorIs(t, first.err, context.Canceled)
	runWaitDrained := make(chan struct{})
	go func() {
		actor.activeRunWG.Wait()
		close(runWaitDrained)
	}()
	select {
	case <-runWaitDrained:
	case <-time.After(2 * time.Second):
		t.Fatal("watchdog-abandoned provider kept the actor run wait group busy")
	}

	// 第二轮立即开始。每轮有独立 release，因此可以只放行旧调用，让旧 tail
	// 在新 run 仍明确处于 running 时返回并尝试收尾。
	secondDone := make(chan submitOutcome, 1)
	go func() {
		result, submitErr := actor.SubmitPrompt(ctx, "second run", nil)
		secondDone <- submitOutcome{result: result, err: submitErr}
	}()
	var secondCall *ignoreCancelLLMCall
	select {
	case secondCall = <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("second provider call did not start")
	}

	require.Equal(t, SessionRunning, actor.State().Status,
		"old run tail must not clobber the new turn's running state")
	secondTurnID := actor.State().CurrentTurnID
	require.NotEmpty(t, secondTurnID)
	require.NotEqual(t, firstTurnID, secondTurnID)

	close(firstCall.release)
	select {
	case <-firstCall.returned:
	case <-time.After(5 * time.Second):
		t.Fatal("first provider call did not return after release")
	}

	// Keep the successor watchdog alive while giving the stale goroutine ample
	// time to execute its tail. Any stale state write is observed immediately.
	require.Never(t, func() bool {
		bus.Publish(runtimeevents.Event{
			Type:      "assistant_delta",
			SessionID: session.ID,
			Payload:   map[string]interface{}{"turn_id": secondTurnID},
		})
		state := actor.State()
		return state.Status != SessionRunning || state.CurrentTurnID != secondTurnID
	}, 250*time.Millisecond, 10*time.Millisecond,
		"old run tail must not overwrite an active successor")

	persistedAfterOldTail, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, persistedAfterOldTail)
	historyAfterOldTail, err := json.Marshal(persistedAfterOldTail.GetMessages())
	require.NoError(t, err)
	historyText := string(historyAfterOldTail)
	require.Contains(t, historyText, "first hang")
	require.Contains(t, historyText, "second run",
		"old run tail must not overwrite the successor's durable prompt")
	require.NotContains(t, historyText, firstCall.response,
		"the abandoned run's assistant response must not reach durable history")
	require.NotContains(t, historyText, secondCall.response)

	close(secondCall.release)
	var second submitOutcome
	select {
	case second = <-secondDone:
	case <-time.After(5 * time.Second):
		t.Fatal("second run did not finish")
	}
	require.NoError(t, second.err)
	require.NotNil(t, second.result)
	require.Equal(t, secondTurnID, second.result.TurnID)
	require.Equal(t, SessionIdle, actor.State().Status)
	require.Empty(t, actor.State().CurrentTurnID)

	// Stop the actor after the successor finishes. The detached stale tail was
	// released and given the explicit quiescence window above.
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	require.NoError(t, actor.StopContext(stopCtx))
	stopCancel()
	require.Equal(t, SessionIdle, actor.State().Status,
		"old run tail must not overwrite the finished second run")
	require.Empty(t, actor.State().CurrentTurnID)

	persistedAfterSuccessor, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, persistedAfterSuccessor)
	finalHistory, err := json.Marshal(persistedAfterSuccessor.GetMessages())
	require.NoError(t, err)
	finalHistoryText := string(finalHistory)
	require.Contains(t, finalHistoryText, "first hang")
	require.Contains(t, finalHistoryText, "second run")
	require.Contains(t, finalHistoryText, secondCall.response)
	require.NotContains(t, finalHistoryText, firstCall.response)

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	terminalSequence := make([]string, 0, 2)
	stallInterrupts := 0
	for _, event := range events {
		turnID, _ := event.Payload["turn_id"].(string)
		switch event.Type {
		case EventAssistantMessage, EventSessionEnd:
			terminalSequence = append(terminalSequence, event.Type+":"+turnID)
		case EventSessionInterrupted:
			reason, _ := event.Payload["reason"].(string)
			if reason == "stall_timeout" && turnID == firstTurnID && event.TraceID == firstTurnID {
				stallInterrupts++
			}
		}
	}
	require.Equal(t, []string{
		EventAssistantMessage + ":" + secondTurnID,
		EventSessionEnd + ":" + secondTurnID,
	}, terminalSequence, "only the successor may publish terminal events, in order")
	require.Equal(t, 1, stallInterrupts)
}

func TestAppendStructuredRunErrorPayload_UsesPromptPreflightMetadata(t *testing.T) {
	payload := map[string]interface{}{
		"error": "prompt preflight budget exceeded",
	}
	err := &agent.PromptPreflightError{
		PromptTokens:                  1400,
		PromptBudget:                  900,
		Code:                          "active_turn_not_compactable",
		Reason:                        "active-turn replay cannot be compacted further",
		SuggestedAction:               "请开启新一轮对话、减少上下文，或提高预算。",
		ResolvedProvider:              "test-provider",
		ResolvedModel:                 "test-model",
		ActiveTurnMessageCount:        5,
		LatestReplayBlockMessageCount: 2,
		ReplacementHistory: []types.Message{
			*types.NewUserMessage("继续处理"),
			*types.NewAssistantMessage("Compacted earlier tool replay in current turn: ..."),
		},
		ReplacementHistoryApplied: true,
	}

	appendStructuredRunErrorPayload(payload, err)

	require.Equal(t, "prompt_preflight", payload["error_type"])
	require.Equal(t, "active_turn_not_compactable", payload["failure_reason_code"])
	require.Equal(t, "active-turn replay cannot be compacted further", payload["failure_reason"])
	require.Equal(t, "请开启新一轮对话、减少上下文，或提高预算。", payload["suggested_action"])
	require.Equal(t, "test-provider", payload["resolved_provider"])
	require.Equal(t, "test-model", payload["resolved_model"])
	require.Equal(t, true, payload["replacement_history_available"])
	require.Equal(t, true, payload["replacement_history_applied"])
	require.Equal(t, 2, payload["replacement_history_message_count"])
}

func TestSessionActorMaybeAutoCompactSessionReplacesHistory(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-compact-user")
	require.NoError(t, err)
	session.ReplaceHistory([]types.Message{
		*types.NewSystemMessage("You are a helpful assistant."),
		*types.NewUserMessage(strings.Repeat("older user context ", 80)),
		*types.NewAssistantMessage(strings.Repeat("older assistant context ", 80)),
		*types.NewUserMessage(strings.Repeat("recent user context ", 80)),
		*types.NewAssistantMessage(strings.Repeat("recent assistant context ", 80)),
	})
	setRuntimeSessionObservedTokenUsage(session, 140)
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "compact-provider",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &capturingSequenceProvider{
		name: "compact-provider",
		responses: []*llm.LLMResponse{
			{Content: "Preserve the prior investigation details and continue from the latest turn.", Model: "gpt-5"},
		},
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 120},
		},
	}
	require.NoError(t, runtime.RegisterProvider("compact-provider", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "compact-provider"))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-compact-test",
		Provider: "compact-provider",
		Model:    "gpt-5",
		Options: map[string]interface{}{
			"context_keep_recent_messages": 1,
		},
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	loaded, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	actor.maybeAutoCompactSession(ctx, loaded, "trace-compact", nil, false)

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, updated.History, 3)
	require.Equal(t, "system", updated.History[0].Role)
	require.Equal(t, "user", updated.History[1].Role)
	require.Equal(t, "user", updated.History[2].Role)
	require.Equal(t, "compaction", updated.History[1].Metadata["context_stage"])
	require.Contains(t, updated.History[2].Content, "recent user context")
	require.Equal(t, 140, runtimeSessionObservedTokenUsage(updated))
	require.Equal(t, 1, provider.callCount)
	// Compaction must not change the user-visible title: the derived title
	// stays sticky and generation is tracked as diagnostic context only.
	require.Equal(t, sessionTitleSourceDerived, updated.Metadata.TitleSource)
	require.Contains(t, updated.Metadata.Title, "older user context")
	require.NotContains(t, updated.Metadata.Title, " · compact")
	require.NotContains(t, updated.Metadata.Title, "Preserve the prior investigation")
	require.Equal(t, 1, contextIntValue(updated.Metadata.Context, ContextCompactGeneration))
	require.Equal(t, 1, contextIntValue(updated.Metadata.Context, agent.PromptCacheEpochSessionContextKey))

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	eventTypes := make([]string, 0, len(events))
	for _, event := range events {
		eventTypes = append(eventTypes, event.Type)
	}
	require.Contains(t, eventTypes, EventSessionCompactStarted)
	require.Contains(t, eventTypes, EventSessionCompactCompleted)
}

// A capability may declare supports_remote_compact while the provider protocol
// cannot serve it: only codex exposes /responses/compact and every other
// ProviderWrapper reports remote_compact_unsupported. Pre-turn compaction must
// fall back to the local adapter instead of silently skipping — the skip left
// the history growing into the send gate.
func TestSessionActorMaybeAutoCompactSessionFallsBackToLocalWhenRemoteUnsupported(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-compact-remote-user")
	require.NoError(t, err)
	session.ReplaceHistory([]types.Message{
		*types.NewSystemMessage("You are a helpful assistant."),
		*types.NewUserMessage(strings.Repeat("older user context ", 80)),
		*types.NewAssistantMessage(strings.Repeat("older assistant context ", 80)),
		*types.NewUserMessage(strings.Repeat("recent user context ", 80)),
		*types.NewAssistantMessage(strings.Repeat("recent assistant context ", 80)),
	})
	setRuntimeSessionObservedTokenUsage(session, 140)
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "compact-remote-provider",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &remoteUnsupportedProvider{capturingSequenceProvider: &capturingSequenceProvider{
		name: "compact-remote-provider",
		responses: []*llm.LLMResponse{
			{Content: "Preserve the prior investigation details and continue from the latest turn.", Model: "gpt-5"},
		},
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 120, SupportsRemoteCompact: true},
		},
	}}
	require.NoError(t, runtime.RegisterProvider("compact-remote-provider", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "compact-remote-provider"))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-compact-remote-test",
		Provider: "compact-remote-provider",
		Model:    "gpt-5",
		Options: map[string]interface{}{
			"context_keep_recent_messages": 1,
		},
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	loaded, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	actor.maybeAutoCompactSession(ctx, loaded, "trace-compact-remote", nil, false)

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, updated.History, 3, "remote-unsupported capability must fall back to local compaction")
	require.Equal(t, "compaction", updated.History[1].Metadata["context_stage"])
	require.Contains(t, updated.History[2].Content, "recent user context")

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	var completed map[string]interface{}
	for _, event := range events {
		if event.Type == EventSessionCompactCompleted {
			completed = event.Payload
		}
	}
	require.NotNil(t, completed)
	require.Equal(t, compactruntime.ModeLocal, completed["mode"])
	require.Equal(t, compactruntime.ModeRemote, completed["fallback_from_mode"])
	require.Equal(t, "remote_compact_unsupported", completed["fallback_reason"])
	require.Equal(t, false, completed["canonical_transcript_changed"])
}

func TestSessionActorMaybeAutoCompactSessionUsesObservedContextSnapshot(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-compact-observed-context")
	require.NoError(t, err)
	session.ReplaceHistory([]types.Message{
		*types.NewSystemMessage("You are a helpful assistant."),
		*types.NewUserMessage("short user context"),
		*types.NewAssistantMessage("short assistant context"),
	})
	setRuntimeSessionObservedTokenUsage(session, 140)
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "compact-provider",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &capturingSequenceProvider{
		name: "compact-provider",
		responses: []*llm.LLMResponse{
			{Content: "Keep the compacted facts.", Model: "gpt-5"},
		},
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 120},
		},
	}
	require.NoError(t, runtime.RegisterProvider("compact-provider", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "compact-provider"))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-compact-observed-context-test",
		Provider: "compact-provider",
		Model:    "gpt-5",
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	loaded, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	actor.maybeAutoCompactSession(ctx, loaded, "trace-compact-observed", nil, false)

	require.Equal(t, 1, provider.callCount)
	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	var started runtimeevents.Event
	for _, event := range events {
		if event.Type == EventSessionCompactStarted {
			started = event
			break
		}
	}
	require.Equal(t, EventSessionCompactStarted, started.Type)
	require.Equal(t, 140, started.Payload["token_before"])
	require.Equal(t, 120, started.Payload["trigger_token_limit"])
}

func TestSessionActorMaybeAutoCompactSessionIgnoresCumulativeTokenCount(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-compact-cumulative-ignored")
	require.NoError(t, err)
	session.ReplaceHistory([]types.Message{
		*types.NewSystemMessage("sys"),
		*types.NewUserMessage("u"),
		*types.NewAssistantMessage("a"),
	})
	if session.Metadata.Context == nil {
		session.Metadata.Context = make(map[string]interface{})
	}
	session.Metadata.Context["aicli_token_count"] = 99999
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "compact-provider",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &capturingSequenceProvider{
		name: "compact-provider",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 120},
		},
	}
	require.NoError(t, runtime.RegisterProvider("compact-provider", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "compact-provider"))
	require.Less(t, countRuntimeChatContextTokens(runtime, session.GetMessages()), 120)

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-compact-cumulative-ignored-test",
		Provider: "compact-provider",
		Model:    "gpt-5",
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	loaded, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	actor.maybeAutoCompactSession(ctx, loaded, "trace-compact-cumulative", nil, false)

	require.Equal(t, 0, provider.callCount)
	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	require.NotEmpty(t, events)
	last := events[len(events)-1]
	require.Equal(t, EventSessionCompactSkipped, last.Type)
	require.Equal(t, "below_limit", last.Payload["reason"])
}

func TestRuntimeSessionActiveContextTokensAddsPendingAfterLastAssistant(t *testing.T) {
	session := NewSession("actor-compact-pending-context")
	setRuntimeSessionObservedTokenUsage(session, 100)
	history := []types.Message{
		*types.NewSystemMessage("sys"),
		*types.NewUserMessage("earlier user"),
		*types.NewAssistantMessage("earlier assistant"),
		*types.NewUserMessage(strings.Repeat("pending user context ", 80)),
	}

	tokens, hasObserved := runtimeSessionActiveContextTokens(nil, session, history, 0, "", "", "")

	require.True(t, hasObserved)
	require.Greater(t, tokens, 100)
}

// TestRuntimeSessionActiveContextTokensUsesStructuredAnchor pins the actor
// side of the 2026-10-11 fix: a structured provider observation (with prompt
// identity) drives the projection, and any identity change invalidates it.
func TestRuntimeSessionActiveContextTokensUsesStructuredAnchor(t *testing.T) {
	session := NewSession("actor-context-ledger-anchor")
	history := []types.Message{
		*types.NewSystemMessage("sys"),
		// Sized so the provider-anchor/local-estimate ratio stays within the
		// ledger's plausibility guard (16x), like a real session would.
		*types.NewUserMessage(strings.Repeat("context ", 800)),
	}
	storeRuntimeSessionContextObservation(session, contextledger.Observation{
		PromptTokens:    9000,
		MessageEstimate: 50,
		Fingerprint:     agent.PromptMessageFingerprint(history),
		MessageCount:    len(history),
		ToolFingerprint: "tools-v1",
		Epoch:           0,
		Provider:        "compact-provider",
		Model:           "gpt-5",
		Source:          contextledger.SourceProviderReported,
	})

	tokens, hasObserved := runtimeSessionActiveContextTokens(nil, session, history, 0, "tools-v1", "compact-provider", "gpt-5")
	require.True(t, hasObserved)
	require.GreaterOrEqual(t, tokens, 9000, "provider anchor must dominate the local estimate")

	// Tool surface change invalidates the anchor; the projection falls back to
	// the local estimate.
	tokens, _ = runtimeSessionActiveContextTokens(nil, session, history, 0, "tools-v2", "compact-provider", "gpt-5")
	require.Less(t, tokens, 9000)

	// A rewritten prefix (compaction) invalidates it as well.
	rewritten := append([]types.Message{}, history...)
	rewritten[1] = *types.NewUserMessage("rewritten")
	tokens, _ = runtimeSessionActiveContextTokens(nil, session, rewritten, 0, "tools-v1", "compact-provider", "gpt-5")
	require.Less(t, tokens, 9000)
}

// TestStoreRuntimeSessionContextObservationWritesCanonicalTwin pins the
// 2026-10-12 fix: the loop-written anchor must occupy both the legacy and the
// canonical token-count keys so canonical-first readers cannot resolve a stale
// canonical value left by an earlier CLI sync.
func TestStoreRuntimeSessionContextObservationWritesCanonicalTwin(t *testing.T) {
	session := NewSession("actor-context-canonical-twin")
	storeRuntimeSessionContextObservation(session, contextledger.Observation{
		PromptTokens:    33000,
		MessageEstimate: 1000,
		Fingerprint:     "fp",
		MessageCount:    2,
		Source:          contextledger.SourceProviderReported,
	})
	require.Equal(t, 33000, session.Metadata.Context[aicliRuntimeContextCanonicalTokenCountKey])
	require.Equal(t, 33000, session.Metadata.Context[aicliRuntimeContextTokenCountKey])

	setRuntimeSessionObservedTokenUsage(session, 0)
	_, hasCanonical := session.Metadata.Context[aicliRuntimeContextCanonicalTokenCountKey]
	_, hasLegacy := session.Metadata.Context[aicliRuntimeContextTokenCountKey]
	require.False(t, hasCanonical, "canonical twin must be dropped with the anchor")
	require.False(t, hasLegacy, "legacy anchor must be dropped")
}

func TestSessionActorMaybeAutoCompactSessionSkipsWhenContextBelowLimit(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-compact-zero-used")
	require.NoError(t, err)
	session.ReplaceHistory([]types.Message{
		*types.NewSystemMessage("You are a helpful assistant."),
		*types.NewUserMessage(strings.Repeat("older user context ", 80)),
		*types.NewAssistantMessage(strings.Repeat("older assistant context ", 80)),
		*types.NewUserMessage(strings.Repeat("recent user context ", 80)),
		*types.NewAssistantMessage(strings.Repeat("recent assistant context ", 80)),
	})
	setRuntimeSessionObservedTokenUsage(session, 0)
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "compact-provider",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &capturingSequenceProvider{
		name: "compact-provider",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 100000},
		},
	}
	require.NoError(t, runtime.RegisterProvider("compact-provider", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "compact-provider"))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-compact-zero-used-test",
		Provider: "compact-provider",
		Model:    "gpt-5",
		Options: map[string]interface{}{
			"context_keep_recent_messages": 1,
		},
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	loaded, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	actor.maybeAutoCompactSession(ctx, loaded, "trace-compact-zero", nil, false)

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, updated.History, 5)
	require.Equal(t, 0, runtimeSessionObservedTokenUsage(updated))
	require.Equal(t, 0, provider.callCount)

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	require.NotEmpty(t, events)
	last := events[len(events)-1]
	require.Equal(t, EventSessionCompactSkipped, last.Type)
	require.Equal(t, "below_limit", last.Payload["reason"])
	tokenBefore, ok := last.Payload["token_before"].(int)
	require.True(t, ok)
	require.Greater(t, tokenBefore, 0)
}

func TestSessionActorMaybeAutoCompactSessionSkipsPendingToolState(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-compact-pending")
	require.NoError(t, err)
	session.ReplaceHistory([]types.Message{
		*types.NewUserMessage(strings.Repeat("older user context ", 80)),
		*types.NewAssistantMessage(strings.Repeat("older assistant context ", 80)),
		*types.NewUserMessage(strings.Repeat("latest user context ", 80)),
	})
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "compact-provider",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &capturingSequenceProvider{
		name: "compact-provider",
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 80},
		},
	}
	require.NoError(t, runtime.RegisterProvider("compact-provider", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "compact-provider"))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-compact-pending-test",
		Provider: "compact-provider",
		Model:    "gpt-5",
		Options: map[string]interface{}{
			"context_keep_recent_messages": 1,
		},
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	require.NoError(t, actor.updateState(ctx, func(state *RuntimeState) error {
		state.PendingTool = &PendingToolInvocation{ToolCallID: "tool-1", ToolName: "echo"}
		return nil
	}))

	loaded, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	original := loaded.GetMessages()
	actor.maybeAutoCompactSession(ctx, loaded, "trace-pending", nil, false)

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, original, updated.GetMessages())
	require.Equal(t, 0, provider.callCount)

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	found := false
	for _, event := range events {
		if event.Type == EventSessionCompactSkipped && event.Payload["reason"] == "pending_tool" {
			found = true
			break
		}
	}
	require.True(t, found)
}

func TestSessionActorCompactForcesCompaction(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-manual-compact")
	require.NoError(t, err)
	session.ReplaceHistory([]types.Message{
		*types.NewSystemMessage("You are a helpful assistant."),
		*types.NewUserMessage(strings.Repeat("older user context ", 40)),
		*types.NewAssistantMessage(strings.Repeat("older assistant context ", 40)),
		*types.NewUserMessage(strings.Repeat("latest user context ", 20)),
	})
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "compact-provider",
		DefaultModel:    "gpt-5",
		MaxRetries:      0,
	})
	provider := &capturingSequenceProvider{
		name: "compact-provider",
		responses: []*llm.LLMResponse{
			{Content: "Preserve the earlier context and continue from the latest turn.", Model: "gpt-5"},
		},
		capabilities: map[string]agentconfig.ModelCapabilitySpec{
			"gpt-5": {AutoCompactTokenLimit: 5000},
		},
	}
	require.NoError(t, runtime.RegisterProvider("compact-provider", provider))
	require.NoError(t, runtime.RegisterProviderAlias("gpt-5", "compact-provider"))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-manual-compact-test",
		Provider: "compact-provider",
		Model:    "gpt-5",
		Options: map[string]interface{}{
			"context_keep_recent_messages": 1,
		},
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	stableTools := []types.ToolDefinition{{
		Name:        "view",
		Description: "read a file",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"file_path": map[string]interface{}{"type": "string"},
			},
			"required": []interface{}{"file_path"},
		},
	}}
	require.NoError(t, actor.updateState(ctx, func(state *RuntimeState) error {
		state.StableToolSurface = cloneRuntimeToolDefinitions(stableTools)
		state.StableToolSurfaceSet = true
		return nil
	}))

	result, status, err := actor.Compact(ctx, compactruntime.ModeLocal)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, compactruntime.ModeLocal, result.Mode)
	require.Equal(t, compactruntime.ModeLocal, status.Mode)
	require.Equal(t, 1, provider.callCount)
	require.Len(t, provider.requests, 1)
	require.Equal(t, stableTools, provider.requests[0].Tools,
		"manual compaction must retain the session-frozen tool surface")
	require.Equal(t, "none", provider.requests[0].Metadata["tool_choice"])

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, updated.History, 3)
	require.Equal(t, "compaction", updated.History[1].Metadata["context_stage"])
	require.Equal(t, "user", updated.History[2].Role)
	require.Equal(t, 0, runtimeSessionObservedTokenUsage(updated))
}

func TestSessionActorSubmitPrompt_EmitsLimitNoticeToSessionAndEvents(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-step-limit-model",
		MaxRetries:   0,
	})
	provider := &runMetaSequenceProvider{
		name: "test-step-limit-model",
		responses: []*llm.LLMResponse{
			{
				Content: "先调用工具。",
				Model:   "test-step-limit-model",
				ToolCalls: []types.ToolCall{
					{
						ID:   "tool_limit",
						Name: "team_echo",
						Args: map[string]interface{}{"message": "hello"},
					},
				},
			},
			{
				Content: "这条回复不应出现。",
				Model:   "test-step-limit-model",
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-step-limit-test",
		Model:        provider.Name(),
		MaxSteps:     1,
		SystemPrompt: "You are a helpful assistant.",
	}, &runMetaCapturingMCPManager{}, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	result, err := actor.SubmitPrompt(ctx, "Start the flow.", &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        "team-limit",
			AgentID:       "mate-limit",
			CurrentTaskID: "task-limit",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.Success)
	require.True(t, result.LimitReached)
	require.Contains(t, result.Output, "maxSteps=1")

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.NotEmpty(t, updated.History)
	require.Equal(t, "assistant", updated.History[len(updated.History)-1].Role)
	require.Equal(t, result.Output, updated.History[len(updated.History)-1].Content)

	events, err := runtimeStore.ListEvents(ctx, session.ID, 0, 0)
	require.NoError(t, err)
	var (
		sawAssistantMessage bool
		sawSessionEnd       bool
	)
	for _, event := range events {
		switch event.Type {
		case EventAssistantMessage:
			if content, _ := event.Payload["content"].(string); content == result.Output {
				limitReached, _ := event.Payload["limit_reached"].(bool)
				stepLimit, _ := event.Payload["step_limit"].(int)
				require.True(t, limitReached)
				require.Equal(t, 1, stepLimit)
				sawAssistantMessage = true
			}
		case EventSessionEnd:
			limitReached, _ := event.Payload["limit_reached"].(bool)
			stepLimit, _ := event.Payload["step_limit"].(int)
			success, _ := event.Payload["success"].(bool)
			if limitReached && stepLimit == 1 {
				require.False(t, success)
				sawSessionEnd = true
			}
		}
	}
	require.True(t, sawAssistantMessage)
	require.True(t, sawSessionEnd)
}

func TestSessionActorStopReturnsWhenActorNeverStarted(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	session := NewSession("actor-user")
	require.NoError(t, storage.Save(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "gpt-4",
		MaxRetries:   1,
	})
	mockProvider := NewMockLLMProviderForChat()
	runtime.RegisterProvider(mockProvider.Name(), mockProvider)
	_ = runtime.RegisterProviderAlias("gpt-4", mockProvider.Name())

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-stop-test",
		Model:        "gpt-4",
		MaxSteps:     1,
		SystemPrompt: "You are a helpful assistant.",
	}, nil, runtime)

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   NewInMemoryRuntimeStore(8),
		EventStore:   NewInMemoryRuntimeStore(8),
	})
	require.NoError(t, err)

	stopped := make(chan struct{})
	go func() {
		actor.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out stopping actor before start")
	}
}

func TestSessionActorSubmitPrompt_RoutesMatchedSkillBeforeReAct(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-skill-test",
		Model:    "unused-model",
		MaxSteps: 2,
	}, nil, nil)
	require.NoError(t, apiAgent.RegisterSkill(&skill.Skill{
		Name:        "alpha_lookup",
		Description: "Alpha lookup",
		Triggers: []skill.Trigger{
			{Type: "keyword", Values: []string{"alpha"}, Weight: 1},
		},
		Handler: skill.SkillHandlerFunc(func(ctx interface{}, req *types.Request) (*types.Result, error) {
			return &types.Result{
				Success: true,
				Output:  "SKILL_RUNTIME_OK",
				Skill:   "alpha_lookup",
			}, nil
		}),
	}))

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	result, err := actor.SubmitPrompt(ctx, "please run alpha", nil)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.Success)
	require.Equal(t, "SKILL_RUNTIME_OK", result.Output)
	require.Equal(t, "alpha_lookup", result.Skill)

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.GreaterOrEqual(t, len(updated.History), 2)
	require.Equal(t, "assistant", updated.History[len(updated.History)-1].Role)
	require.Equal(t, "SKILL_RUNTIME_OK", updated.History[len(updated.History)-1].Content)
}

func TestSessionActorSubmitPrompt_DoesNotDirectRouteToolWorkflow(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "gpt-4",
		MaxRetries:   1,
	})
	mockProvider := NewMockLLMProviderForChat()
	runtime.RegisterProvider(mockProvider.Name(), mockProvider)
	_ = runtime.RegisterProviderAlias("gpt-4", mockProvider.Name())

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-workflow-route-guard-test",
		Model:    "gpt-4",
		MaxSteps: 2,
	}, nil, runtime)
	require.NoError(t, apiAgent.RegisterSkill(&skill.Skill{
		Name:        "run_shell_command",
		Description: "Run a shell workflow",
		Triggers: []skill.Trigger{
			{Type: "keyword", Values: []string{"shell command"}, Weight: 1},
		},
		Workflow: &skill.Workflow{Steps: []skill.WorkflowStep{{
			ID:   "run_command",
			Tool: "shell",
			Args: map[string]interface{}{"command": "{{prompt}}"},
		}}},
	}))

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	prompt := "Running shell commands=[3]\nCaptured output only; analyze why the agent stopped."
	result, err := actor.SubmitPrompt(ctx, prompt, nil)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.Success)
	require.Greater(t, result.Steps, 0, "the prompt must reach the LLM loop")
	require.NotEqual(t, "run_shell_command", result.Skill)
}

func TestSessionActorSubmitPrompt_BypassesMatchedSkillDuringTeamRun(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "gpt-4",
		MaxRetries:   1,
	})
	mockProvider := NewMockLLMProviderForChat()
	runtime.RegisterProvider(mockProvider.Name(), mockProvider)
	_ = runtime.RegisterProviderAlias("gpt-4", mockProvider.Name())

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-team-skill-bypass-test",
		Model:    "gpt-4",
		MaxSteps: 2,
	}, nil, runtime)
	require.NoError(t, apiAgent.RegisterSkill(&skill.Skill{
		Name:        "alpha_lookup",
		Description: "Alpha lookup",
		Triggers: []skill.Trigger{
			{Type: "keyword", Values: []string{"alpha"}, Weight: 1},
		},
		Handler: skill.SkillHandlerFunc(func(ctx interface{}, req *types.Request) (*types.Result, error) {
			return &types.Result{
				Success: true,
				Output:  "SKILL_RUNTIME_OK",
				Skill:   "alpha_lookup",
			}, nil
		}),
	}))

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	result, err := actor.SubmitPrompt(ctx, "please run alpha", &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        "team-1",
			AgentID:       "mate-1",
			CurrentTaskID: "task-1",
		},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.Success)
	require.NotEqual(t, "alpha_lookup", result.Skill)
	require.NotEqual(t, "SKILL_RUNTIME_OK", result.Output)

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.GreaterOrEqual(t, len(updated.History), 2)
	require.Equal(t, "assistant", updated.History[len(updated.History)-1].Role)
	require.NotEqual(t, "SKILL_RUNTIME_OK", updated.History[len(updated.History)-1].Content)
}

func TestSessionActorRewindConversationAppliesCheckpointManagerPlan(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)
	session.AddMessage(*types.NewUserMessage("first"))
	session.AddMessage(*types.NewAssistantMessage("second"))
	session.AddMessage(*types.NewUserMessage("third"))
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "gpt-4",
		MaxRetries:   1,
	})
	mockProvider := NewMockLLMProviderForChat()
	runtime.RegisterProvider(mockProvider.Name(), mockProvider)
	_ = runtime.RegisterProviderAlias("gpt-4", mockProvider.Name())

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-rewind-test",
		Model:        "gpt-4",
		MaxSteps:     1,
		SystemPrompt: "You are a helpful assistant.",
	}, nil, runtime)
	artifactStore, err := artifact.NewStore(nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = artifactStore.Close() })
	apiAgent.SetCheckpointManager(checkpoint.NewManager(artifactStore, nil))

	checkpointID, err := artifactStore.SaveCheckpoint(ctx, artifact.Checkpoint{
		SessionID:    session.ID,
		Reason:       "tool:edit",
		MessageCount: 1,
		Metadata: map[string]interface{}{
			"message_count": 1,
		},
	})
	require.NoError(t, err)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	require.NoError(t, actor.RewindTo(ctx, checkpointID, "conversation"))

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.Zero(t, updated.HeadOffset)
	require.Len(t, updated.GetMessages(), 1)
	require.Len(t, updated.History, 1)

	state := actor.State()
	require.NotNil(t, state)
	require.Zero(t, state.HeadOffset)
}

func TestSessionActorRewindConversationRestoresExactSnapshotWhenAvailable(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)
	session.AddMessage(*types.NewUserMessage("first"))
	session.AddMessage(*types.NewAssistantMessage("second"))
	session.AddMessage(*types.NewUserMessage("third"))
	session.AddMessage(*types.NewAssistantMessage("fourth"))
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "gpt-4",
		MaxRetries:   1,
	})
	mockProvider := NewMockLLMProviderForChat()
	runtime.RegisterProvider(mockProvider.Name(), mockProvider)
	_ = runtime.RegisterProviderAlias("gpt-4", mockProvider.Name())

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-rewind-snapshot-test",
		Model:        "gpt-4",
		MaxSteps:     1,
		SystemPrompt: "You are a helpful assistant.",
	}, nil, runtime)
	artifactStore, err := artifact.NewStore(nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = artifactStore.Close() })
	checkpointMgr := checkpoint.NewManager(artifactStore, nil)
	checkpointMgr.ConversationSnapshot = true
	apiAgent.SetCheckpointManager(checkpointMgr)

	pending := &checkpoint.PendingCheckpoint{
		SessionID:    session.ID,
		ToolName:     "execute_shell_command",
		ToolCallID:   "tool_1",
		MessageCount: 2,
		Conversation: []types.Message{
			*types.NewUserMessage("first"),
			*types.NewAssistantMessage("second"),
		},
	}
	checkpointID, err := checkpointMgr.AfterMutation(ctx, pending, nil, "")
	require.NoError(t, err)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	require.NoError(t, actor.RewindTo(ctx, checkpointID, "conversation"))

	updated, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.Zero(t, updated.HeadOffset)
	messages := updated.GetMessages()
	require.Len(t, messages, 2)
	require.Equal(t, "first", messages[0].Content)
	require.Equal(t, "second", messages[1].Content)

	state := actor.State()
	require.NotNil(t, state)
	require.Zero(t, state.HeadOffset)
}

func TestSessionActorAnswerQuestionResumesWithoutInMemoryWaiter(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-question-resume-model",
		MaxRetries:   0,
	})
	provider := &runMetaSequenceProvider{
		name: "test-question-resume-model",
		responses: []*llm.LLMResponse{
			{
				Content: "I need confirmation.",
				Model:   "test-question-resume-model",
				ToolCalls: []types.ToolCall{
					{
						ID:   "tool_question",
						Name: toolbroker.ToolAskUserQuestion,
						Args: map[string]interface{}{
							"prompt":   "Need confirmation",
							"required": true,
						},
					},
				},
			},
			{
				Content: "Finished after resume.",
				Model:   "test-question-resume-model",
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-question-resume-test",
		Model:        provider.Name(),
		MaxSteps:     3,
		SystemPrompt: "You are a helpful assistant.",
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor1, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	submitDone := make(chan error, 1)
	go func() {
		_, submitErr := actor1.SubmitPrompt(ctx, "Start the flow.", nil)
		submitDone <- submitErr
	}()

	var questionID string
	require.Eventually(t, func() bool {
		state := actor1.State()
		if state == nil || state.PendingQuestion == nil || state.PendingTool == nil {
			return false
		}
		if state.Status != SessionWaitingInput {
			return false
		}
		if state.PendingTool.ToolCallID != "tool_question" {
			return false
		}
		questionID = state.PendingQuestion.ID
		return questionID != ""
	}, 5*time.Second, 20*time.Millisecond)

	pendingSession, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, pendingSession)
	require.Len(t, pendingSession.History, 2)
	require.True(t, pendingSession.History[1].HasToolCalls())
	require.Len(t, pendingSession.History[1].ToolCalls, 1)
	require.Equal(t, "tool_question", pendingSession.History[1].ToolCalls[0].ID)
	require.Equal(t, toolbroker.ToolAskUserQuestion, pendingSession.History[1].ToolCalls[0].Name)

	actor2, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	require.NoError(t, actor2.AnswerQuestion(context.Background(), questionID, "yes"))

	require.Eventually(t, func() bool {
		state := actor2.State()
		if state == nil || state.Status != SessionIdle || state.PendingQuestion != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(context.Background(), session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) == 0 {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "Finished after resume."
	}, 5*time.Second, 20*time.Millisecond)

	cancel()
	select {
	case <-submitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("original actor submit did not exit after cancellation")
	}
}

func TestSessionActorAnswerQuestionResumesWithFrozenToolSurfaceWithinSameTurn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	teamStore, err := team.NewSQLiteStore(&team.StoreConfig{Path: t.TempDir() + "/team.db"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = teamStore.Close() })

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-question-frozen-tools-model",
		MaxRetries:   0,
	})
	provider := &capturingSequenceProvider{
		name: "test-question-frozen-tools-model",
		responses: []*llm.LLMResponse{
			{
				Content: "I will create a team and ask a question.",
				Model:   "test-question-frozen-tools-model",
				ToolCalls: []types.ToolCall{
					{
						ID:   "tool_spawn_team",
						Name: toolbroker.ToolTeamSpawn,
						Args: map[string]interface{}{
							"team_id":    "team-frozen-tools",
							"auto_start": false,
						},
					},
					{
						ID:   "tool_question",
						Name: toolbroker.ToolAskUserQuestion,
						Args: map[string]interface{}{
							"prompt":   "Need confirmation",
							"required": true,
						},
					},
				},
			},
			{
				Content: "Finished after question resume.",
				Model:   "test-question-frozen-tools-model",
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-question-frozen-tools-test",
		Model:        provider.Name(),
		MaxSteps:     3,
		SystemPrompt: "You are a helpful assistant.",
	}, nil, runtime)
	apiAgent.SetToolBroker(&toolbroker.Broker{TeamStore: teamStore})

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor1, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	submitDone := make(chan error, 1)
	go func() {
		_, submitErr := actor1.SubmitPrompt(ctx, "Start the flow.", nil)
		submitDone <- submitErr
	}()

	var questionID string
	require.Eventually(t, func() bool {
		state := actor1.State()
		if state == nil || state.PendingQuestion == nil || state.PendingTool == nil {
			return false
		}
		if state.Status != SessionWaitingInput {
			return false
		}
		if state.PendingTool.ToolCallID != "tool_question" {
			return false
		}
		if !state.FrozenTurnToolsSet {
			return false
		}
		questionID = state.PendingQuestion.ID
		return questionID != ""
	}, 5*time.Second, 20*time.Millisecond)

	state := actor1.State()
	require.NotNil(t, state)
	assert.True(t, state.FrozenTurnToolsSet)
	frozenNames := toolDefinitionNames(state.FrozenTurnTools)
	assert.Contains(t, frozenNames, toolbroker.ToolTeamSpawn)
	assert.NotContains(t, frozenNames, toolbroker.ToolTeamTaskSpec)
	assert.NotContains(t, frozenNames, toolbroker.ToolTeamTaskContext)
	assert.NotContains(t, frozenNames, toolbroker.ToolTeamSend)

	actor2, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	require.NoError(t, actor2.AnswerQuestion(context.Background(), questionID, "yes"))

	require.Eventually(t, func() bool {
		state := actor2.State()
		if state == nil || state.Status != SessionIdle || state.PendingQuestion != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(context.Background(), session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) == 0 {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "Finished after question resume."
	}, 5*time.Second, 20*time.Millisecond)

	cancel()
	select {
	case <-submitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("original actor submit did not exit after cancellation")
	}

	require.Len(t, provider.requests, 2)
	firstNames := toolDefinitionNames(provider.requests[0].Tools)
	secondNames := toolDefinitionNames(provider.requests[1].Tools)
	assert.Equal(t, firstNames, secondNames)
	assert.Contains(t, secondNames, toolbroker.ToolTeamSpawn)
	assert.NotContains(t, secondNames, toolbroker.ToolTeamTaskSpec)
	assert.NotContains(t, secondNames, toolbroker.ToolTeamTaskContext)
	assert.NotContains(t, secondNames, toolbroker.ToolTeamSend)
}

func TestSessionActorApproveToolResumesWithoutInMemoryWaiter(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-approval-resume-model",
		MaxRetries:   0,
	})
	provider := &runMetaSequenceProvider{
		name: "test-approval-resume-model",
		responses: []*llm.LLMResponse{
			{
				Content: "I need approval.",
				Model:   "test-approval-resume-model",
				ToolCalls: []types.ToolCall{
					{
						ID:   "tool_approval",
						Name: "team_echo",
						Args: map[string]interface{}{"message": "hello"},
					},
				},
			},
			{
				Content: "Finished after approval resume.",
				Model:   "test-approval-resume-model",
			},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	mcpManager := &runMetaCapturingMCPManager{}
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-approval-resume-test",
		Model:        provider.Name(),
		MaxSteps:     3,
		SystemPrompt: "You are a helpful assistant.",
	}, mcpManager, runtime)
	apiAgent.SetPermissionEngine(&agent.PermissionEngine{
		Callback: func(ctx context.Context, req runtimepolicy.EvalRequest) (runtimepolicy.Decision, string, error) {
			if req.ToolName == "team_echo" {
				return runtimepolicy.Decision{Type: runtimepolicy.DecisionAsk}, "manual approval", nil
			}
			return runtimepolicy.Decision{Type: runtimepolicy.DecisionAllow}, "", nil
		},
	})

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor1, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	runMeta := &team.RunMeta{
		Team: &team.TeamRunMeta{
			TeamID:        "team-approval",
			AgentID:       "mate-approval",
			CurrentTaskID: "task-approval",
		},
	}

	go func() {
		// 原 run 会一直阻塞在审批上（活跃会话）：本用例只验证「决定方 actor2
		// 没有内存 waiter」时仍能自愈恢复，因此刻意**不取消 run**。取消会让 run
		// 进入终态取消类（execution_context），按 P0-4 语义审批必须随 run 退役
		// （见 TestSessionActorApproveToolAfterTerminalRunDoesNotResume）；早期版本
		// 靠「SubmitPrompt 在 ctx 取消时先于 run 收尾返回」的竞态抢先断言，属于假绿。
		_, _ = actor1.SubmitPrompt(ctx, "Start approval flow.", runMeta)
	}()

	var requestID string
	require.Eventually(t, func() bool {
		state := actor1.State()
		if state == nil || state.PendingApproval == nil || state.PendingTool == nil {
			return false
		}
		if state.Status != SessionWaitingApproval {
			return false
		}
		if state.PendingTool.ToolCallID != "tool_approval" {
			return false
		}
		requestID = state.PendingApproval.ID
		return requestID != ""
	}, 5*time.Second, 20*time.Millisecond)

	pendingSession, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, pendingSession)
	require.Len(t, pendingSession.History, 2)
	require.True(t, pendingSession.History[1].HasToolCalls())
	require.Len(t, pendingSession.History[1].ToolCalls, 1)
	require.Equal(t, "tool_approval", pendingSession.History[1].ToolCalls[0].ID)
	require.Equal(t, "team_echo", pendingSession.History[1].ToolCalls[0].Name)

	// 活跃 run 把审批留在 waiting_approval：状态在 actor2 决策前保持不动。
	require.Eventually(t, func() bool {
		state := actor1.State()
		return state != nil && state.Status == SessionWaitingApproval &&
			state.PendingApproval != nil && state.PendingApproval.ID == requestID &&
			state.PendingTool != nil && state.PendingTool.ToolCallID == "tool_approval" &&
			state.CurrentRunMeta != nil && state.CurrentRunMeta.Team != nil &&
			state.FrozenTurnToolsSet
	}, 5*time.Second, 20*time.Millisecond)

	actor2, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	// The broker reaches this actor with the *calling* session's run context, so
	// the approval must go through with that foreign token attached: judging it
	// against this actor's own active run is what used to fail the call with
	// "session run was superseded" and left the child blocked on its approval.
	foreignCtx := withSessionRunControl(context.Background(), &sessionRunControl{
		sessionID:  "parent-session",
		generation: 2,
		turnID:     "turn-parent",
	})
	require.NoError(t, actor2.ApproveTool(foreignCtx, requestID, true))

	require.Eventually(t, func() bool {
		state := actor2.State()
		if state == nil || state.Status != SessionIdle || state.PendingApproval != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(context.Background(), session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) == 0 {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "Finished after approval resume."
	}, 5*time.Second, 20*time.Millisecond)

	require.Equal(t, 1, mcpManager.callCount)
	require.NotNil(t, mcpManager.lastMeta)
	require.NotNil(t, mcpManager.lastMeta.Team)
	require.Equal(t, "team-approval", mcpManager.lastMeta.Team.TeamID)
	require.Equal(t, "mate-approval", mcpManager.lastMeta.Team.AgentID)
	require.Equal(t, "task-approval", mcpManager.lastMeta.Team.CurrentTaskID)
	assertRuntimeEvent(t, runtimeStore, session.ID, EventToolReceiptRecorded, map[string]string{
		"tool_call_id": "tool_approval",
		"source":       "receipt_store",
	})

}

func TestApprovalRequestedEventPayloadIncludesRunMetaRouteAndPermission(t *testing.T) {
	state := &RuntimeState{
		CurrentRunMeta: &team.RunMeta{
			PermissionMode: string(runtimepolicy.ModeBypassPermissions),
			Team: &team.TeamRunMeta{
				TeamID:               "team-approval",
				AgentID:              "mate-approval",
				CurrentTaskID:        "task-approval",
				Difficulty:           "hard",
				DifficultySource:     "classifier",
				DifficultyRationale:  "requires parallel edits",
				RouteProvider:        "openai",
				RouteModel:           "gpt-test",
				RouteReasoningEffort: "high",
				RouteSource:          "difficulty_level",
				RouteWarnings:        []string{"provider_fallback_parent"},
				RouteFallbackUsed:    true,
				RouteFallbackReason:  "primary unavailable",
			},
		},
	}
	pending := &ApprovalRequest{ToolCallID: "tool_approval"}
	payload := approvalRequestedEventPayload(state, pending, runtimepolicy.ApprovalRequest{
		ID:         "approval-1",
		ToolCallID: "tool_approval",
		ToolName:   "team_echo",
		Reason:     "manual approval",
		RiskLevel:  "medium",
	})

	require.Equal(t, "approval-1", payload["request_id"])
	require.Equal(t, "tool_approval", payload["tool_call_id"])
	require.Equal(t, "team_echo", payload["tool_name"])
	require.Equal(t, "manual approval", payload["reason"])
	require.Equal(t, "medium", payload["risk_level"])
	require.Equal(t, string(runtimepolicy.ModeBypassPermissions), payload["permission_mode"])
	require.Equal(t, "team-approval", payload["team_id"])
	require.Equal(t, "mate-approval", payload["agent_id"])
	require.Equal(t, "mate-approval", payload["teammate_id"])
	require.Equal(t, "task-approval", payload["task_id"])
	require.Equal(t, "hard", payload["difficulty"])
	require.Equal(t, "classifier", payload["difficulty_source"])
	require.Equal(t, "requires parallel edits", payload["difficulty_rationale"])
	require.Equal(t, "openai", payload["route_provider"])
	require.Equal(t, "gpt-test", payload["route_model"])
	require.Equal(t, "high", payload["route_reasoning_effort"])
	require.Equal(t, "difficulty_level", payload["route_source"])
	require.Equal(t, []string{"provider_fallback_parent"}, payload["route_warnings"])
	require.Equal(t, true, payload["fallback_used"])
	require.Equal(t, "primary unavailable", payload["fallback_reason"])
}

func TestApprovalResolvedEventPayloadIncludesRunMetaRouteAndPermission(t *testing.T) {
	state := &RuntimeState{
		PendingApproval: &ApprovalRequest{
			ToolCallID: "tool_approval",
			ToolName:   "team_echo",
		},
		CurrentRunMeta: &team.RunMeta{
			PermissionMode: string(runtimepolicy.ModeBypassPermissions),
			Team: &team.TeamRunMeta{
				TeamID:               "team-approval",
				AgentID:              "mate-approval",
				CurrentTaskID:        "task-approval",
				Difficulty:           "expert",
				RouteProvider:        "openai",
				RouteModel:           "gpt-test",
				RouteReasoningEffort: "high",
				RouteSource:          "difficulty_level",
				RouteWarnings:        []string{"provider_fallback_parent"},
				RouteFallbackUsed:    true,
				RouteFallbackReason:  "primary unavailable",
			},
		},
	}
	payload := approvalResolvedEventPayload(state, "approval-1", true)

	require.Equal(t, "approval-1", payload["request_id"])
	require.Equal(t, true, payload["allowed"])
	require.Equal(t, "tool_approval", payload["tool_call_id"])
	require.Equal(t, "team_echo", payload["tool_name"])
	require.Equal(t, string(runtimepolicy.ModeBypassPermissions), payload["permission_mode"])
	require.Equal(t, "team-approval", payload["team_id"])
	require.Equal(t, "mate-approval", payload["agent_id"])
	require.Equal(t, "mate-approval", payload["teammate_id"])
	require.Equal(t, "task-approval", payload["task_id"])
	require.Equal(t, "expert", payload["difficulty"])
	require.Equal(t, "openai", payload["route_provider"])
	require.Equal(t, "gpt-test", payload["route_model"])
	require.Equal(t, "high", payload["route_reasoning_effort"])
	require.Equal(t, "difficulty_level", payload["route_source"])
	require.Equal(t, []string{"provider_fallback_parent"}, payload["route_warnings"])
	require.Equal(t, true, payload["fallback_used"])
	require.Equal(t, "primary unavailable", payload["fallback_reason"])
}

func TestSessionActorApproveToolRecoversRemainingSiblingCallsBeforeResumingModel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-multi-pending-approval-model",
		MaxRetries:   0,
	})
	provider := &capturingSequenceProvider{
		name: "test-multi-pending-approval-model",
		responses: []*llm.LLMResponse{
			{
				Content: "I need approval for the first tool.",
				Model:   "test-multi-pending-approval-model",
				ToolCalls: []types.ToolCall{
					{
						ID:   "tool_approval_a",
						Name: "team_echo",
						Args: map[string]interface{}{"message": "hello-a"},
					},
					{
						ID:   "tool_approval_b",
						Name: "team_echo",
						Args: map[string]interface{}{"message": "hello-b"},
					},
				},
			},
			{Content: "Finished after multi-tool recovery.", Model: "test-multi-pending-approval-model"},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	mcpManager := &simpleEchoMCPManager{}
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-multi-pending-approval-test",
		Model:        provider.Name(),
		MaxSteps:     3,
		SystemPrompt: "You are a helpful assistant.",
	}, mcpManager, runtime)
	apiAgent.SetPermissionEngine(&agent.PermissionEngine{
		Callback: func(ctx context.Context, req runtimepolicy.EvalRequest) (runtimepolicy.Decision, string, error) {
			if req.ToolCallID == "tool_approval_a" {
				return runtimepolicy.Decision{Type: runtimepolicy.DecisionAsk}, "manual approval", nil
			}
			return runtimepolicy.Decision{Type: runtimepolicy.DecisionAllow}, "", nil
		},
	})

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor1, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	submitDone := make(chan error, 1)
	go func() {
		_, submitErr := actor1.SubmitPrompt(ctx, "Start approval flow.", nil)
		submitDone <- submitErr
	}()

	var requestID string
	require.Eventually(t, func() bool {
		state := actor1.State()
		if state == nil || state.PendingApproval == nil || state.PendingTool == nil {
			return false
		}
		if state.Status != SessionWaitingApproval || state.PendingTool.ToolCallID != "tool_approval_a" {
			return false
		}
		requestID = state.PendingApproval.ID
		return requestID != ""
	}, 5*time.Second, 20*time.Millisecond)

	state := actor1.State()
	require.NotNil(t, state)
	require.NotNil(t, state.PendingTool)
	require.Len(t, state.PendingTool.BatchToolCalls, 2)

	pendingSession, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, pendingSession)
	require.Len(t, pendingSession.History, 2)
	require.True(t, pendingSession.History[1].HasToolCalls())
	require.Len(t, pendingSession.History[1].ToolCalls, 2)

	actor2, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	require.NoError(t, actor2.ApproveTool(context.Background(), requestID, true))

	require.Eventually(t, func() bool {
		state := actor2.State()
		if state == nil || state.Status != SessionIdle || state.PendingApproval != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(context.Background(), session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) < 5 {
			return false
		}
		if messages[2].Role != "tool" || messages[2].ToolCallID != "tool_approval_a" {
			return false
		}
		if messages[3].Role != "tool" || messages[3].ToolCallID != "tool_approval_b" {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "Finished after multi-tool recovery."
	}, 5*time.Second, 20*time.Millisecond)

	updated, err := storage.Load(context.Background(), session.ID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.Len(t, updated.History, 5)
	require.Equal(t, "tool_approval_a", updated.History[2].ToolCallID)
	require.Contains(t, updated.History[2].Content, "echo: hello-a")
	require.Equal(t, "tool_approval_b", updated.History[3].ToolCallID)
	require.Contains(t, updated.History[3].Content, "echo: hello-b")
	require.Equal(t, 2, mcpManager.callCount)
	require.Equal(t, []string{"hello-a", "hello-b"}, mcpManager.messages)

	require.Len(t, provider.requests, 2)
	require.Len(t, provider.requests[1].Messages, 5)
	require.Equal(t, "system", provider.requests[1].Messages[0].Role)
	require.True(t, provider.requests[1].Messages[2].HasToolCalls())
	require.Len(t, provider.requests[1].Messages[2].ToolCalls, 2)
	require.Equal(t, "tool_approval_a", provider.requests[1].Messages[3].ToolCallID)
	require.Contains(t, provider.requests[1].Messages[3].Content, "echo: hello-a")
	require.Equal(t, "tool_approval_b", provider.requests[1].Messages[4].ToolCallID)
	require.Contains(t, provider.requests[1].Messages[4].Content, "echo: hello-b")
	require.NotContains(t, provider.requests[1].Messages[4].Content, "pending-tool recovery")

	cancel()
	select {
	case <-submitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("original actor submit did not exit after cancellation")
	}
}

func TestSessionActorApproveToolPersistsEarlierSiblingResultsBeforePendingPause(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-multi-pending-second-model",
		MaxRetries:   0,
	})
	provider := &capturingSequenceProvider{
		name: "test-multi-pending-second-model",
		responses: []*llm.LLMResponse{
			{
				Content: "The second tool needs approval.",
				Model:   "test-multi-pending-second-model",
				ToolCalls: []types.ToolCall{
					{
						ID:   "tool_before",
						Name: "team_echo",
						Args: map[string]interface{}{"message": "before"},
					},
					{
						ID:   "tool_pending",
						Name: "team_echo",
						Args: map[string]interface{}{"message": "pending"},
					},
				},
			},
			{Content: "Finished after pending-second recovery.", Model: "test-multi-pending-second-model"},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	mcpManager := &simpleEchoMCPManager{}
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-multi-pending-second-test",
		Model:        provider.Name(),
		MaxSteps:     3,
		SystemPrompt: "You are a helpful assistant.",
	}, mcpManager, runtime)
	apiAgent.SetPermissionEngine(&agent.PermissionEngine{
		Callback: func(ctx context.Context, req runtimepolicy.EvalRequest) (runtimepolicy.Decision, string, error) {
			if req.ToolCallID == "tool_pending" {
				return runtimepolicy.Decision{Type: runtimepolicy.DecisionAsk}, "manual approval", nil
			}
			return runtimepolicy.Decision{Type: runtimepolicy.DecisionAllow}, "", nil
		},
	})

	runtimeStore := NewInMemoryRuntimeStore(64)
	actor1, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	submitDone := make(chan error, 1)
	go func() {
		_, submitErr := actor1.SubmitPrompt(ctx, "Start approval flow.", nil)
		submitDone <- submitErr
	}()

	var requestID string
	require.Eventually(t, func() bool {
		state := actor1.State()
		if state == nil || state.PendingApproval == nil || state.PendingTool == nil {
			return false
		}
		if state.Status != SessionWaitingApproval || state.PendingTool.ToolCallID != "tool_pending" {
			return false
		}
		requestID = state.PendingApproval.ID
		return requestID != ""
	}, 5*time.Second, 20*time.Millisecond)

	state := actor1.State()
	require.NotNil(t, state)
	require.NotNil(t, state.PendingTool)
	require.Len(t, state.PendingTool.BatchToolCalls, 2)

	pendingSession, err := storage.Load(ctx, session.ID)
	require.NoError(t, err)
	require.NotNil(t, pendingSession)
	require.Len(t, pendingSession.History, 3)
	require.True(t, pendingSession.History[1].HasToolCalls())
	require.Len(t, pendingSession.History[1].ToolCalls, 2)
	require.Equal(t, "tool_before", pendingSession.History[2].ToolCallID)
	require.Contains(t, pendingSession.History[2].Content, "echo: before")

	actor2, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	require.NoError(t, actor2.ApproveTool(context.Background(), requestID, true))

	require.Eventually(t, func() bool {
		state := actor2.State()
		if state == nil || state.Status != SessionIdle || state.PendingApproval != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(context.Background(), session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) < 5 {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "Finished after pending-second recovery."
	}, 5*time.Second, 20*time.Millisecond)

	updated, err := storage.Load(context.Background(), session.ID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.Len(t, updated.History, 5)
	require.Equal(t, "tool_before", updated.History[2].ToolCallID)
	require.Contains(t, updated.History[2].Content, "echo: before")
	require.Equal(t, "tool_pending", updated.History[3].ToolCallID)
	require.Contains(t, updated.History[3].Content, "echo: pending")
	require.Equal(t, 2, mcpManager.callCount)
	require.Equal(t, []string{"before", "pending"}, mcpManager.messages)

	require.Len(t, provider.requests, 2)
	require.Len(t, provider.requests[1].Messages, 5)
	require.Equal(t, "system", provider.requests[1].Messages[0].Role)
	require.True(t, provider.requests[1].Messages[2].HasToolCalls())
	require.Len(t, provider.requests[1].Messages[2].ToolCalls, 2)
	require.Equal(t, "tool_before", provider.requests[1].Messages[3].ToolCallID)
	require.Contains(t, provider.requests[1].Messages[3].Content, "echo: before")
	require.Equal(t, "tool_pending", provider.requests[1].Messages[4].ToolCallID)
	require.Contains(t, provider.requests[1].Messages[4].Content, "echo: pending")
	require.NotContains(t, provider.requests[1].Messages[4].Content, "pending-tool recovery")

	cancel()
	select {
	case <-submitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("original actor submit did not exit after cancellation")
	}
}

func TestSessionActorApproveToolRecoversBatchFromSessionWhenPendingStateHasNoBatch(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)
	session.AddMessage(*types.NewUserMessage("Start approval flow."))
	assistant := types.NewAssistantMessage("")
	assistant.ToolCalls = []types.ToolCall{
		{
			ID:   "tool_legacy_a",
			Name: "team_echo",
			Args: map[string]interface{}{"message": "legacy-a"},
		},
		{
			ID:   "tool_legacy_b",
			Name: "team_echo",
			Args: map[string]interface{}{"message": "legacy-b"},
		},
	}
	session.AddMessage(*assistant)
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-legacy-pending-batch-model",
		MaxRetries:   0,
	})
	provider := &capturingSequenceProvider{
		name: "test-legacy-pending-batch-model",
		responses: []*llm.LLMResponse{
			{Content: "Finished after legacy pending recovery.", Model: "test-legacy-pending-batch-model"},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	mcpManager := &simpleEchoMCPManager{}
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-legacy-pending-batch-test",
		Model:        provider.Name(),
		MaxSteps:     2,
		SystemPrompt: "You are a helpful assistant.",
	}, mcpManager, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	require.NoError(t, runtimeStore.SaveState(ctx, &RuntimeState{
		SessionID:     session.ID,
		Status:        SessionWaitingApproval,
		CurrentTurnID: "turn_legacy_pending_batch",
		PendingTool: &PendingToolInvocation{
			ToolCallID: "tool_legacy_a",
			ToolName:   "team_echo",
			ArgsJSON:   []byte(`{"message":"legacy-a"}`),
			CreatedAt:  time.Now().UTC(),
		},
		PendingApproval: &ApprovalRequest{
			ID:         "tool_legacy_a",
			SessionID:  session.ID,
			ToolCallID: "tool_legacy_a",
			ToolName:   "team_echo",
			ArgsJSON:   []byte(`{"message":"legacy-a"}`),
			Reason:     "manual approval",
		},
		UpdatedAt: time.Now().UTC(),
	}))

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	require.NoError(t, actor.ApproveTool(context.Background(), "tool_legacy_a", true))

	require.Eventually(t, func() bool {
		state := actor.State()
		if state == nil || state.Status != SessionIdle || state.PendingApproval != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(context.Background(), session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) < 5 {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "Finished after legacy pending recovery."
	}, 5*time.Second, 20*time.Millisecond)

	updated, err := storage.Load(context.Background(), session.ID)
	require.NoError(t, err)
	require.NotNil(t, updated)
	require.Len(t, updated.History, 5)
	require.Equal(t, "tool_legacy_a", updated.History[2].ToolCallID)
	require.Contains(t, updated.History[2].Content, "echo: legacy-a")
	require.Equal(t, "tool_legacy_b", updated.History[3].ToolCallID)
	require.Contains(t, updated.History[3].Content, "echo: legacy-b")
	require.Equal(t, 2, mcpManager.callCount)
	require.Equal(t, []string{"legacy-a", "legacy-b"}, mcpManager.messages)

	require.Len(t, provider.requests, 1)
	require.Len(t, provider.requests[0].Messages, 5)
	require.Equal(t, "system", provider.requests[0].Messages[0].Role)
	require.True(t, provider.requests[0].Messages[2].HasToolCalls())
	require.Len(t, provider.requests[0].Messages[2].ToolCalls, 2)
	require.Equal(t, "tool_legacy_a", provider.requests[0].Messages[3].ToolCallID)
	require.Contains(t, provider.requests[0].Messages[3].Content, "echo: legacy-a")
	require.Equal(t, "tool_legacy_b", provider.requests[0].Messages[4].ToolCallID)
	require.Contains(t, provider.requests[0].Messages[4].Content, "echo: legacy-b")
	require.NotContains(t, provider.requests[0].Messages[4].Content, "pending-tool recovery")
}

// TestSessionActorRequiredQuestionRejectsEmptyAnswerBeforeSelfHeal 钉住
// 2026-10-17 真机 bug：required 的 ask_user_question 在用户从未作答时被空串
// resolve（question_asked 后 75ms 即 question_answered，answer=""），agent
// 带着空答案继续。空串不是回答：必答问题必须保持挂起，等待真实输入。
func TestSessionActorRequiredQuestionRejectsEmptyAnswerBeforeSelfHeal(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)
	session.AddMessage(*types.NewUserMessage("Start the flow."))
	assistant := types.NewAssistantMessage("")
	assistant.ToolCalls = []types.ToolCall{{
		ID:   "tool_question_empty",
		Name: toolbroker.ToolAskUserQuestion,
		Args: map[string]interface{}{"prompt": "Need confirmation", "required": true},
	}}
	session.AddMessage(*assistant)
	session.AddMessage(*types.NewToolMessage("tool_question_empty", "Already answered"))
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-empty-answer-question-model",
		MaxRetries:   0,
	})
	provider := &runMetaSequenceProvider{
		name: "test-empty-answer-question-model",
		responses: []*llm.LLMResponse{
			{Content: "Finished after empty-answer rejection.", Model: "test-empty-answer-question-model"},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-empty-answer-question-test",
		Model:        provider.Name(),
		MaxSteps:     2,
		SystemPrompt: "You are a helpful assistant.",
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	require.NoError(t, runtimeStore.SaveState(ctx, &RuntimeState{
		SessionID:     session.ID,
		Status:        SessionWaitingInput,
		CurrentTurnID: "turn_question_empty_answer",
		PendingTool: &PendingToolInvocation{
			ToolCallID: "tool_question_empty",
			ToolName:   toolbroker.ToolAskUserQuestion,
			ArgsJSON:   []byte(`{"prompt":"Need confirmation","required":true}`),
			CreatedAt:  time.Now().UTC(),
		},
		PendingQuestion: &UserQuestionRequest{
			ID:        "question_empty_answer",
			SessionID: session.ID,
			Prompt:    "Need confirmation",
			Required:  true,
			CreatedAt: time.Now().UTC(),
		},
		UpdatedAt: time.Now().UTC(),
	}))

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	// 空串 / 纯空白都不是回答：必须拒绝并保持挂起，不得触发恢复链。
	emptyErr := actor.AnswerQuestion(ctx, "question_empty_answer", "")
	require.Error(t, emptyErr)
	require.Contains(t, emptyErr.Error(), "rejects an empty answer")
	require.Error(t, actor.AnswerQuestion(ctx, "question_empty_answer", "   "))

	state := actor.State()
	require.NotNil(t, state)
	require.NotNil(t, state.PendingQuestion, "empty answers must not clear the pending question")
	require.Equal(t, "question_empty_answer", state.PendingQuestion.ID)
	require.Equal(t, SessionWaitingInput, state.Status)
	require.Equal(t, 0, provider.callCount, "rejected empty answers must not resume the run")

	// 真实回答仍走原有的自愈恢复链。
	require.NoError(t, actor.AnswerQuestion(ctx, "question_empty_answer", "yes"))
	require.Eventually(t, func() bool {
		state := actor.State()
		if state == nil || state.Status != SessionIdle || state.PendingQuestion != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(ctx, session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) == 0 {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "Finished after empty-answer rejection."
	}, 5*time.Second, 20*time.Millisecond)
}

// TestSessionActorFailQuestionFailsParkedQuestionWithoutFabricatingAnswer 钉住
// 失败关闭通道：宿主没有回答入口时用 FailQuestion 让挂起的 ask_user_question
// 以错误结束（工具调用失败），而不是伪造空答案交给模型。
func TestSessionActorFailQuestionFailsParkedQuestionWithoutFabricatingAnswer(t *testing.T) {
	actor := &SessionActor{questionWaiters: make(map[string]chan questionWaiterReply)}
	waiter := actor.registerQuestionWaiter("q-fail-closed")
	sentinel := fmt.Errorf("非交互模式（--no-interactive）无法回答运行时提问")
	require.True(t, actor.failQuestion("q-fail-closed", sentinel))
	reply := <-waiter
	require.ErrorIs(t, reply.Err, sentinel)
	require.Empty(t, reply.Answer, "fail-closed must not fabricate an answer")
	require.False(t, actor.failQuestion("q-fail-closed", sentinel), "second failure must be a no-op")
}

func TestSessionActorAnswerQuestionSelfHealsWhenToolResultAlreadyExists(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)
	session.AddMessage(*types.NewUserMessage("Start the flow."))
	assistant := types.NewAssistantMessage("")
	assistant.ToolCalls = []types.ToolCall{{
		ID:   "tool_question",
		Name: toolbroker.ToolAskUserQuestion,
		Args: map[string]interface{}{"prompt": "Need confirmation", "required": true},
	}}
	session.AddMessage(*assistant)
	session.AddMessage(*types.NewToolMessage("tool_question", "Already answered"))
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-self-heal-question-model",
		MaxRetries:   0,
	})
	provider := &runMetaSequenceProvider{
		name: "test-self-heal-question-model",
		responses: []*llm.LLMResponse{
			{Content: "Finished after self-heal.", Model: "test-self-heal-question-model"},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-self-heal-question-test",
		Model:        provider.Name(),
		MaxSteps:     2,
		SystemPrompt: "You are a helpful assistant.",
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	require.NoError(t, runtimeStore.SaveState(ctx, &RuntimeState{
		SessionID:     session.ID,
		Status:        SessionWaitingInput,
		CurrentTurnID: "turn_question_self_heal",
		PendingTool: &PendingToolInvocation{
			ToolCallID: "tool_question",
			ToolName:   toolbroker.ToolAskUserQuestion,
			ArgsJSON:   []byte(`{"prompt":"Need confirmation","required":true}`),
			CreatedAt:  time.Now().UTC(),
		},
		PendingQuestion: &UserQuestionRequest{
			ID:        "question_self_heal",
			SessionID: session.ID,
			Prompt:    "Need confirmation",
			Required:  true,
			CreatedAt: time.Now().UTC(),
		},
		UpdatedAt: time.Now().UTC(),
	}))

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	require.NoError(t, actor.AnswerQuestion(context.Background(), "question_self_heal", "yes"))

	require.Eventually(t, func() bool {
		state := actor.State()
		if state == nil || state.Status != SessionIdle || state.PendingQuestion != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(context.Background(), session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) != 4 {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "Finished after self-heal."
	}, 5*time.Second, 20*time.Millisecond)
}

func TestSessionActorApproveToolAvoidsDuplicateExecutionWhenResumeAlreadyStarted(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)
	session.AddMessage(*types.NewUserMessage("Start approval flow."))
	assistant := types.NewAssistantMessage("")
	assistant.ToolCalls = []types.ToolCall{{
		ID:   "tool_approval",
		Name: "team_echo",
		Args: map[string]interface{}{"message": "hello"},
	}}
	session.AddMessage(*assistant)
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-self-heal-approval-model",
		MaxRetries:   0,
	})
	provider := &runMetaSequenceProvider{
		name: "test-self-heal-approval-model",
		responses: []*llm.LLMResponse{
			{Content: "Finished after conservative approval resume.", Model: "test-self-heal-approval-model"},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	mcpManager := &runMetaCapturingMCPManager{}
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-self-heal-approval-test",
		Model:        provider.Name(),
		MaxSteps:     2,
		SystemPrompt: "You are a helpful assistant.",
	}, mcpManager, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	require.NoError(t, runtimeStore.SaveState(ctx, &RuntimeState{
		SessionID:     session.ID,
		Status:        SessionWaitingApproval,
		CurrentTurnID: "turn_approval_self_heal",
		PendingTool: &PendingToolInvocation{
			ToolCallID:         "tool_approval",
			ToolName:           "team_echo",
			ArgsJSON:           []byte(`{"message":"hello"}`),
			ExecutionState:     PendingToolExecutionStarted,
			ExecutionStartedAt: time.Now().UTC(),
			CreatedAt:          time.Now().UTC(),
		},
		PendingApproval: &ApprovalRequest{
			ID:         "tool_approval",
			SessionID:  session.ID,
			ToolCallID: "tool_approval",
			ToolName:   "team_echo",
			ArgsJSON:   []byte(`{"message":"hello"}`),
			Reason:     "manual approval",
		},
		UpdatedAt: time.Now().UTC(),
	}))

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	require.NoError(t, actor.ApproveTool(context.Background(), "tool_approval", true))

	require.Eventually(t, func() bool {
		state := actor.State()
		if state == nil || state.Status != SessionIdle || state.PendingApproval != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(context.Background(), session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) < 4 {
			return false
		}
		if messages[2].Role != "tool" {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "Finished after conservative approval resume."
	}, 5*time.Second, 20*time.Millisecond)

	require.Equal(t, 0, mcpManager.callCount)
}

func TestSessionActorApproveToolUsesStoredReceiptWhenExecutionCompleted(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)
	session.AddMessage(*types.NewUserMessage("Start approval flow."))
	assistant := types.NewAssistantMessage("")
	assistant.ToolCalls = []types.ToolCall{{
		ID:   "tool_approval_receipt",
		Name: "team_echo",
		Args: map[string]interface{}{"message": "hello"},
	}}
	session.AddMessage(*assistant)
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-approval-receipt-model",
		MaxRetries:   0,
	})
	provider := &runMetaSequenceProvider{
		name: "test-approval-receipt-model",
		responses: []*llm.LLMResponse{
			{Content: "Finished after receipt recovery.", Model: "test-approval-receipt-model"},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	mcpManager := &runMetaCapturingMCPManager{}
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-approval-receipt-test",
		Model:        provider.Name(),
		MaxSteps:     2,
		SystemPrompt: "You are a helpful assistant.",
	}, mcpManager, runtime)

	toolMessage := types.NewToolMessage("tool_approval_receipt", "stored receipt")
	receipt, err := encodePendingToolResultMessage(toolMessage)
	require.NoError(t, err)

	runtimeStore := NewInMemoryRuntimeStore(64)
	require.NoError(t, runtimeStore.SaveState(ctx, &RuntimeState{
		SessionID:     session.ID,
		Status:        SessionWaitingApproval,
		CurrentTurnID: "turn_approval_receipt",
		PendingTool: &PendingToolInvocation{
			ToolCallID:           "tool_approval_receipt",
			ToolName:             "team_echo",
			ArgsJSON:             []byte(`{"message":"hello"}`),
			ExecutionState:       PendingToolExecutionCompleted,
			ResultMessageJSON:    receipt,
			ExecutionCompletedAt: time.Now().UTC(),
			CreatedAt:            time.Now().UTC(),
		},
		PendingApproval: &ApprovalRequest{
			ID:         "tool_approval_receipt",
			SessionID:  session.ID,
			ToolCallID: "tool_approval_receipt",
			ToolName:   "team_echo",
			ArgsJSON:   []byte(`{"message":"hello"}`),
			Reason:     "manual approval",
		},
		UpdatedAt: time.Now().UTC(),
	}))

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	require.NoError(t, actor.ApproveTool(context.Background(), "tool_approval_receipt", true))

	require.Eventually(t, func() bool {
		state := actor.State()
		if state == nil || state.Status != SessionIdle || state.PendingApproval != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(context.Background(), session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) < 4 {
			return false
		}
		if messages[2].Role != "tool" || messages[2].Content != "stored receipt" {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "Finished after receipt recovery."
	}, 5*time.Second, 20*time.Millisecond)

	assertRuntimeEvent(t, runtimeStore, session.ID, EventToolReceiptReplayed, map[string]string{
		"tool_call_id": "tool_approval_receipt",
		"source":       "runtime_state",
	})
	require.Equal(t, 0, mcpManager.callCount)
}

func TestSessionActorApproveToolUsesIndependentReceiptStore(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-user")
	require.NoError(t, err)
	require.NotNil(t, session)
	session.AddMessage(*types.NewUserMessage("Start approval flow."))
	assistant := types.NewAssistantMessage("")
	assistant.ToolCalls = []types.ToolCall{{
		ID:   "tool_approval_independent_receipt",
		Name: "team_echo",
		Args: map[string]interface{}{"message": "hello"},
	}}
	session.AddMessage(*assistant)
	require.NoError(t, storage.Update(ctx, session))

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "test-approval-independent-receipt-model",
		MaxRetries:   0,
	})
	provider := &runMetaSequenceProvider{
		name: "test-approval-independent-receipt-model",
		responses: []*llm.LLMResponse{
			{Content: "Finished after independent receipt recovery.", Model: "test-approval-independent-receipt-model"},
		},
	}
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))

	mcpManager := &runMetaCapturingMCPManager{}
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:         "actor-approval-independent-receipt-test",
		Model:        provider.Name(),
		MaxSteps:     2,
		SystemPrompt: "You are a helpful assistant.",
	}, mcpManager, runtime)

	toolMessage := types.NewToolMessage("tool_approval_independent_receipt", "stored independent receipt")
	receipt, err := encodePendingToolResultMessage(toolMessage)
	require.NoError(t, err)

	runtimeStore := NewInMemoryRuntimeStore(64)
	require.NoError(t, runtimeStore.SaveState(ctx, &RuntimeState{
		SessionID:     session.ID,
		Status:        SessionWaitingApproval,
		CurrentTurnID: "turn_approval_independent_receipt",
		PendingTool: &PendingToolInvocation{
			ToolCallID: "tool_approval_independent_receipt",
			ToolName:   "team_echo",
			ArgsJSON:   []byte(`{"message":"hello"}`),
			CreatedAt:  time.Now().UTC(),
		},
		PendingApproval: &ApprovalRequest{
			ID:         "tool_approval_independent_receipt",
			SessionID:  session.ID,
			ToolCallID: "tool_approval_independent_receipt",
			ToolName:   "team_echo",
			ArgsJSON:   []byte(`{"message":"hello"}`),
			Reason:     "manual approval",
		},
		UpdatedAt: time.Now().UTC(),
	}))
	require.NoError(t, runtimeStore.SaveToolReceipt(ctx, ToolExecutionReceipt{
		SessionID:   session.ID,
		ToolCallID:  "tool_approval_independent_receipt",
		ToolName:    "team_echo",
		MessageJSON: receipt,
		CreatedAt:   time.Now().UTC(),
	}))

	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)

	require.NoError(t, actor.ApproveTool(context.Background(), "tool_approval_independent_receipt", true))

	require.Eventually(t, func() bool {
		state := actor.State()
		if state == nil || state.Status != SessionIdle || state.PendingApproval != nil || state.PendingTool != nil {
			return false
		}
		updated, loadErr := storage.Load(context.Background(), session.ID)
		if loadErr != nil || updated == nil {
			return false
		}
		messages := updated.GetMessages()
		if len(messages) < 4 {
			return false
		}
		if messages[2].Role != "tool" || messages[2].Content != "stored independent receipt" {
			return false
		}
		last := messages[len(messages)-1]
		return last.Role == "assistant" && last.Content == "Finished after independent receipt recovery."
	}, 5*time.Second, 20*time.Millisecond)

	receiptAfter, err := runtimeStore.GetToolReceipt(ctx, session.ID, "tool_approval_independent_receipt")
	require.NoError(t, err)
	assert.Nil(t, receiptAfter)
	assertRuntimeEvent(t, runtimeStore, session.ID, EventToolReceiptReplayed, map[string]string{
		"tool_call_id": "tool_approval_independent_receipt",
		"source":       "receipt_store",
	})
	require.Equal(t, 0, mcpManager.callCount)
}

func TestPublishToolReceiptEventStoresOnlyMessageDiagnostics(t *testing.T) {
	store := NewInMemoryRuntimeStore(8)
	actor := &SessionActor{id: "receipt-event-session", eventStore: store}
	messageJSON := []byte(`{"role":"tool","content":"large result","tool_call_id":"call-1"}`)

	actor.publishToolReceiptEvent(EventToolReceiptRecorded, "trace-1", "receipt_store", ToolExecutionReceipt{
		SessionID:   actor.id,
		ToolCallID:  "call-1",
		ToolName:    "shell",
		MessageJSON: messageJSON,
		ArgsJSON:    []byte(`{"command":"echo hi"}`),
		CreatedAt:   time.Now().UTC(),
	})

	events, err := store.ListEvents(context.Background(), actor.id, 0, 0)
	require.NoError(t, err)
	require.Len(t, events, 1)
	receiptPayload, ok := events[0].Payload["receipt"].(map[string]interface{})
	require.True(t, ok)
	assert.NotContains(t, receiptPayload, "message_json")
	assert.Equal(t, len(messageJSON), receiptPayload["message_bytes"])
	assert.Equal(t, fmt.Sprintf("%x", sha256.Sum256(messageJSON)), receiptPayload["message_sha256"])
	assert.Equal(t, "call-1", receiptPayload["tool_call_id"])
	assert.Equal(t, "shell", receiptPayload["tool_name"])
	assert.Equal(t, "trace-1", events[0].Payload["turn_id"])
	assert.Equal(t, "trace-1", receiptPayload["turn_id"])
	// TraceID remains a compatibility alias for existing observers. Ownership
	// is now explicit in payload.turn_id and no consumer should infer it here.
	assert.Equal(t, "trace-1", events[0].TraceID)
	// The top-level payload is enriched with args + output so the trajectory can
	// reconstruct full tool info after recovery.
	assert.Equal(t, `{"command":"echo hi"}`, events[0].Payload["args"])
	assert.Equal(t, "large result", events[0].Payload["output"])
}

func assertRuntimeEvent(t *testing.T, store EventStore, sessionID, eventType string, payload map[string]string) {
	t.Helper()

	events, err := store.ListEvents(context.Background(), sessionID, 0, 0)
	require.NoError(t, err)

	var matched *runtimeevents.Event
	for i := range events {
		if events[i].Type != eventType {
			continue
		}
		ok := true
		for key, expected := range payload {
			if stringPayloadValue(events[i].Payload, key) != expected {
				ok = false
				break
			}
		}
		if ok {
			matched = &events[i]
			break
		}
	}

	if matched == nil {
		t.Fatalf("event %s with payload %v not found", eventType, payload)
	}
}

func stringPayloadValue(payload map[string]interface{}, key string) string {
	if payload == nil {
		return ""
	}
	value, _ := payload[key].(string)
	return value
}

func toolDefinitionNames(defs []types.ToolDefinition) []string {
	names := make([]string, 0, len(defs))
	for _, def := range defs {
		names = append(names, def.Name)
	}
	return names
}

// TestSessionActorSelfStopFromRunGoroutineDoesNotDeadlock reproduces the
// self-stop deadlock: a tool call executing on the actor's own run goroutine
// closes the current session (localActorRegistry.Close -> SessionHub.Stop,
// which waits for the actor loop to exit). The loop only exits after the run
// goroutine returns, so a synchronous stop could never complete. The fix:
// the close path delivers the stop asynchronously (StopAsync) and the run
// drains on its own because its run context is cancelled.
func TestSessionActorSelfStopFromRunGoroutineDoesNotDeadlock(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "actor-self-stop-user")
	require.NoError(t, err)

	provider := &cancelBlockingLLMProvider{
		name:    "self-stop-provider",
		entered: make(chan struct{}, 1),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-self-stop-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 2,
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(32)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = actor.StopContext(stopCtx)
	})

	turnID := "turn_self_stop"
	reply := make(chan SubmitResult, 1)
	run := actor.claimSessionRun(turnID, nil, reply)
	require.NoError(t, actor.updateState(ctx, func(state *RuntimeState) error {
		state.Status = SessionRunning
		state.CurrentTurnID = turnID
		state.UpdatedAt = time.Now().UTC()
		return nil
	}))
	go actor.startSessionRun(ctx, session, "close yourself", false, turnID, nil, nil, nil, reply, false, run)

	select {
	case <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("run did not reach the provider")
	}

	// Simulate the close tool running on the run goroutine: stopping the
	// current session must not wait for that run goroutine to return.
	actor.StopAsync()

	// The run drains promptly: the run context is cancelled, the blocked
	// provider call returns, and the run loop exits.
	select {
	case outcome := <-reply:
		require.NotNil(t, outcome.Result)
		require.False(t, outcome.Result.Success)
		require.ErrorIs(t, outcome.Err, context.Canceled)
	case <-time.After(3 * time.Second):
		t.Fatal("self-stop deadlocked: run goroutine never returned")
	}

	// The actor loop itself exits right after the run goroutine returns.
	stopCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	require.NoError(t, actor.StopContext(stopCtx))
	require.True(t, actor.IsStopped())
}

// TestSessionHubStopAsyncRemovesActorAndStopsRun verifies that StopAsync
// removes the actor from the hub immediately while the run still drains in
// the background (the shape used by the local-actor close tool).
func TestSessionHubStopAsyncRemovesActorAndStopsRun(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)
	session, err := manager.CreateSession(ctx, "hub-stopasync-user")
	require.NoError(t, err)

	provider := &cancelBlockingLLMProvider{
		name:    "hub-stopasync-provider",
		entered: make(chan struct{}, 1),
	}
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultModel: "test-model", MaxRetries: 1})
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "hub-stopasync-test",
		Provider: provider.Name(),
		Model:    "test-model",
		MaxSteps: 2,
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(32)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = actor.StopContext(stopCtx)
	})

	hub := NewSessionHub(func(sessionID string) (*SessionActor, error) {
		return actor, nil
	})
	stored, err := hub.GetOrCreate(session.ID)
	require.NoError(t, err)
	require.Same(t, actor, stored)

	turnID := "turn_hub_stop_async"
	reply := make(chan SubmitResult, 1)
	run := actor.claimSessionRun(turnID, nil, reply)
	require.NoError(t, actor.updateState(ctx, func(state *RuntimeState) error {
		state.Status = SessionRunning
		state.CurrentTurnID = turnID
		state.UpdatedAt = time.Now().UTC()
		return nil
	}))
	go actor.startSessionRun(ctx, session, "close via hub", false, turnID, nil, nil, nil, reply, false, run)

	select {
	case <-provider.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("run did not reach the provider")
	}

	hub.StopAsync(session.ID)

	// Removed from the hub immediately.
	_, present := hub.Get(session.ID)
	require.False(t, present)

	// Run drains in the background without any synchronous wait.
	select {
	case outcome := <-reply:
		require.NotNil(t, outcome.Result)
		require.False(t, outcome.Result.Success)
		require.ErrorIs(t, outcome.Err, context.Canceled)
	case <-time.After(3 * time.Second):
		t.Fatal("run goroutine never returned after StopAsync")
	}

	stopCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	require.NoError(t, actor.StopContext(stopCtx))
	require.True(t, actor.IsStopped())
}

func TestSessionActorOnRunFinishedFiresOncePerCompletedRun(t *testing.T) {
	ctx := context.Background()
	storage := NewInMemoryStorage()
	manager := NewSessionManager(storage, nil)

	session, err := manager.CreateSession(ctx, "actor-run-finished-user")
	require.NoError(t, err)
	require.NotNil(t, session)

	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultModel: "gpt-4",
		MaxRetries:   1,
	})
	mockProvider := NewMockLLMProviderForChat()
	runtime.RegisterProvider(mockProvider.Name(), mockProvider)
	_ = runtime.RegisterProviderAlias("gpt-4", mockProvider.Name())

	apiAgent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "actor-run-finished-agent",
		Model:    "gpt-4",
		MaxSteps: 3,
	}, nil, runtime)

	runtimeStore := NewInMemoryRuntimeStore(64)
	finished := make(chan struct{}, 4)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent:        apiAgent,
		LLMRuntime:   runtime,
		SessionStore: storage,
		StateStore:   runtimeStore,
		EventStore:   runtimeStore,
		OnRunFinished: func() {
			finished <- struct{}{}
		},
	})
	require.NoError(t, err)
	t.Cleanup(actor.Stop)

	// First completed run must fire OnRunFinished exactly once.
	for i := 0; i < 2; i++ {
		result, err := actor.SubmitPrompt(ctx, "Hello there", nil)
		require.NoError(t, err)
		require.NotNil(t, result)
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Fatalf("OnRunFinished was not fired after run %d", i+1)
		}
		select {
		case <-finished:
			t.Fatalf("OnRunFinished fired more than once after run %d", i+1)
		default:
		}
	}
}

// TestSessionActor_ForeignRunTokenIsDetached pins the fix for the
// subagent_approve / answer-question failures: the broker forwards the
// *caller's* run token into the target session's actor, and that foreign token
// must be dropped before any state write. A token this actor minted (even a
// stale generation) or a legacy token without an owner stays attached so the
// superseded-run guard keeps working for local runs.
func TestSessionActor_ForeignRunTokenIsDetached(t *testing.T) {
	actor := &SessionActor{id: "child-session"}

	foreign := &sessionRunControl{sessionID: "parent-session", generation: 4, turnID: "turn-parent"}
	foreignCtx := withSessionRunControl(context.Background(), foreign)
	detached := actor.detachForeignSessionRunControl(foreignCtx)
	if run, ok := sessionRunControlFromContext(detached); ok {
		t.Fatalf("foreign run token must be detached, got %#v", run)
	}

	own := &sessionRunControl{sessionID: "child-session", generation: 1, turnID: "turn-child"}
	ownCtx := withSessionRunControl(context.Background(), own)
	if got := actor.detachForeignSessionRunControl(ownCtx); got != ownCtx {
		t.Fatal("this actor's own run token must stay attached")
	}

	legacy := &sessionRunControl{generation: 3}
	legacyCtx := withSessionRunControl(context.Background(), legacy)
	if got := actor.detachForeignSessionRunControl(legacyCtx); got != legacyCtx {
		t.Fatal("an owner-less legacy token must stay attached")
	}

	plain := context.Background()
	if got := actor.detachForeignSessionRunControl(plain); got != plain {
		t.Fatal("a token-less context must be returned unchanged")
	}
	if got := (*SessionActor)(nil).detachForeignSessionRunControl(plain); got != plain {
		t.Fatal("a nil actor must not rewrite the context")
	}
}

func TestInterruptPublishesPendingResolution(t *testing.T) {
	bus := runtimeevents.NewBus()
	var approvalPayload map[string]interface{}
	var questionPayload map[string]interface{}
	bus.Subscribe(EventApprovalResolved, func(event runtimeevents.Event) {
		approvalPayload = event.Payload
	})
	bus.Subscribe(EventQuestionAnswered, func(event runtimeevents.Event) {
		questionPayload = event.Payload
	})

	actor := &SessionActor{id: "session-interrupt", eventBus: bus}
	actor.publishInterruptedPendingResolution(&RuntimeState{
		PendingApproval: &ApprovalRequest{ID: "approval-interrupt", ToolCallID: "call-interrupt"},
		PendingQuestion: &UserQuestionRequest{ID: "question-interrupt"},
	})

	require.Equal(t, "approval-interrupt", approvalPayload["request_id"])
	require.Equal(t, false, approvalPayload["allowed"])
	require.Equal(t, ApprovalResolutionRunTerminated, approvalPayload["resolution"])
	require.Equal(t, false, approvalPayload["resumed"])
	require.Equal(t, "user_interrupt", approvalPayload["run_terminal_reason"])
	require.Equal(t, "question-interrupt", questionPayload["question_id"])
	require.Equal(t, "interrupted", questionPayload["resolution"])

	resolution, resumed := actor.ApprovalOutcome("approval-interrupt")
	require.Equal(t, ApprovalResolutionRunTerminated, resolution)
	require.False(t, resumed)
}
