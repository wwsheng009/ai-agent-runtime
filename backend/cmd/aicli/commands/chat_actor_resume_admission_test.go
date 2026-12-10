package commands

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/style"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func seedResumeAdmissionLease(t *testing.T, store runtimechat.SessionLeaseStore, ownership string) {
	t.Helper()
	if ownership == "" {
		return
	}
	hostname, err := os.Hostname()
	require.NoError(t, err)
	req := runtimechat.LeaseRequest{
		SessionID: "parent", OwnerID: "test-owner", OwnerKind: "aicli",
		PID: os.Getpid(), Hostname: hostname, TTL: time.Hour, Now: time.Now().UTC(),
	}
	switch ownership {
	case "foreign":
		req.PID++
	case "foreign_host":
		req.Hostname += "-other-host"
	case "expired":
		req.Now = req.Now.Add(-2 * time.Hour)
	}
	_, err = store.AcquireLease(context.Background(), req)
	require.NoError(t, err)
}

func TestLocalResumeAdmissionPrefersLeaseStore(t *testing.T) {
	for _, tt := range []struct {
		name      string
		dedicated string
		runtime   string
		want      bool
	}{
		{"dedicated_owner_beats_stale_runtime", "owned", "foreign", true},
		{"dedicated_foreign_denies_runtime_owner", "foreign", "owned", false},
		{"dedicated_missing_denies_runtime_owner", "", "owned", false},
		{"dedicated_expired_denies_runtime_owner", "expired", "owned", false},
		{"dedicated_other_host_denies_same_pid", "foreign_host", "owned", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runtimeStore := runtimechat.NewInMemoryRuntimeStore(8)
			leaseStore := runtimechat.NewInMemoryRuntimeStore(8)
			seedResumeAdmissionLease(t, runtimeStore, tt.runtime)
			seedResumeAdmissionLease(t, leaseStore, tt.dedicated)
			host := &localChatRuntimeHost{
				RuntimeStore: runtimeStore, LeaseStore: leaseStore,
				supervisionWake: &supervision.ResumeDispatcher{
					Runnable: func(context.Context, string, string, string) bool { return true },
				},
			}
			require.Same(t, leaseStore, host.sessionLeaseStore())
			require.Equal(t, tt.want, host.turnResumeRunnable()(context.Background(), "parent", "parent", ""))
		})
	}
}

func TestLocalResumeAdmissionRuntimeLeaseFallbackAndHostGate(t *testing.T) {
	ctx := context.Background()
	for _, ownership := range []string{"owned", "foreign", "expired", ""} {
		t.Run("fallback_"+ownership, func(t *testing.T) {
			store := runtimechat.NewInMemoryRuntimeStore(8)
			seedResumeAdmissionLease(t, store, ownership)
			host := &localChatRuntimeHost{RuntimeStore: store, supervisionWake: &supervision.ResumeDispatcher{}}
			require.Same(t, store, host.sessionLeaseStore())
			require.Equal(t, ownership == "owned", host.turnResumeRunnable()(ctx, "parent", "parent", ""))
		})
	}

	var actorReady = true
	host := &localChatRuntimeHost{
		// Legacy/test hosts without a lease capability remain supported.
		supervisionWake: &supervision.ResumeDispatcher{
			Runnable: func(context.Context, string, string, string) bool { return actorReady },
		},
	}
	runnable := host.turnResumeRunnable()
	require.True(t, runnable(ctx, "parent", "parent", ""))
	release, err := host.acquireActorTurnGate(ctx, "parent")
	require.NoError(t, err)
	defer release()
	require.False(t, runnable(ctx, "parent", "parent", ""), "actor idle does not imply host admission")
	release()
	require.True(t, runnable(ctx, "parent", "parent", ""))
	actorReady = false
	require.False(t, runnable(ctx, "parent", "parent", ""), "host gate must not bypass actor readiness")
}

type resumeAdmissionProvider struct {
	*runtimellm.MockProvider
	calls         atomic.Int32
	resumeStarted chan struct{}
	finishResume  chan struct{}
	resumeCtx     context.Context
}

func (p *resumeAdmissionProvider) Call(ctx context.Context, req *runtimellm.LLMRequest) (*runtimellm.LLMResponse, error) {
	if p.calls.Add(1) == 2 {
		p.resumeCtx = ctx
		close(p.resumeStarted)
		select {
		case <-p.finishResume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &runtimellm.LLMResponse{Content: "parent response", Model: req.Model}, nil
}

func (p *resumeAdmissionProvider) Stream(ctx context.Context, req *runtimellm.LLMRequest) (<-chan runtimellm.StreamChunk, error) {
	result, err := p.Call(ctx, req)
	if err != nil {
		return nil, err
	}
	ch := make(chan runtimellm.StreamChunk, 2)
	ch <- runtimellm.StreamChunk{Type: runtimellm.EventTypeText, Content: result.Content}
	ch <- runtimellm.StreamChunk{Type: runtimellm.EventTypeDone, Done: true}
	close(ch)
	return ch, nil
}

// Use the real foreground executor and real host delivery/actor receipt. The
// terminal callback below is only a barrier that exposes the gap between actor
// idle and host gate release; it does not deliver or retry anything.
func TestLocalResumeAdmissionGateReleaseAutomaticallyResumesSameTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	batches := newDurableTestSubagentBatchStore(t)
	store := runtimechat.NewInMemoryStorage()
	parent := runtimechat.NewSession("tester")
	parent.ID = "parent"
	require.NoError(t, store.Save(ctx, parent))
	now := time.Now().UTC()
	_, err := batches.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID: "child-batch", RootScopeID: parent.ID, ParentSessionID: parent.ID,
		ParentTurnID: "original-turn", Status: subagentbatch.BatchRunning,
		CreatedAt: now, UpdatedAt: now,
	}, nil)
	require.NoError(t, err)
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: parent.ID, RootScopeID: parent.ID, TurnID: "original-turn", EpisodeID: "original-episode",
		ObligationIDs: []string{"child-batch"}, ParkedAt: now.Add(-time.Minute),
	}))
	runtimeStore := runtimechat.NewInMemoryRuntimeStore(64)
	require.NoError(t, runtimeStore.SaveState(ctx, &runtimechat.RuntimeState{
		SessionID: parent.ID, Status: runtimechat.SessionIdle, SuspendedTurnID: "original-turn",
		SuspendedEpisodeID: "original-episode", UpdatedAt: now,
	}))
	leaseStore := runtimechat.NewInMemoryRuntimeStore(8)
	seedResumeAdmissionLease(t, leaseStore, "owned")
	provider := &resumeAdmissionProvider{
		MockProvider:  runtimellm.NewMockProvider("mock", 0),
		resumeStarted: make(chan struct{}), finishResume: make(chan struct{}),
	}
	var finishOnce sync.Once
	finishResume := func() { finishOnce.Do(func() { close(provider.finishResume) }) }
	defer finishResume()
	llmRuntime := runtimellm.NewLLMRuntime(&runtimellm.RuntimeConfig{DefaultProvider: "mock", DefaultModel: "mock-model"})
	require.NoError(t, llmRuntime.RegisterProvider("mock", provider))
	host := &localChatRuntimeHost{
		SubagentBatches: batches, SessionStore: store, RuntimeStore: runtimeStore, EventStore: runtimeStore,
		LeaseStore: leaseStore, EventBus: runtimeevents.NewBusWithRetention(64),
	}
	session := &ChatSession{
		RuntimeSession: parent, LocalRuntimeHost: host, SessionDir: t.TempDir(),
	}
	session.Interaction = newTestChatInteractionCoordinator(t, session)
	host.BaseSession = session
	bridge := newChatRuntimeEventBridge(session)
	bridge.writeLine = func(string) {}
	session.RuntimeEventBridge = bridge
	t.Cleanup(func() { bridge.stopProcessor() })
	host.SessionHub = runtimechat.NewSessionHub(func(id string) (*runtimechat.SessionActor, error) {
		apiAgent := agent.NewAgentWithLLM(&agent.Config{
			Name: "admission-test", Provider: "mock", Model: "mock-model", MaxSteps: 4,
		}, nil, llmRuntime)
		apiAgent.SetSubagentBatchCoordinator(agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{Store: batches}))
		return runtimechat.NewSessionActor(id, runtimechat.SessionActorConfig{
			Agent: apiAgent, LLMRuntime: llmRuntime, SessionStore: store, StateStore: runtimeStore,
			EventStore: runtimeStore, EventBus: host.EventBus,
			LoopConfig: &agent.LoopReActConfig{MaxSteps: 4, EnableToolCalls: false},
		})
	})
	host.ActorRegistry = newLocalActorRegistry(host)
	t.Cleanup(host.Close)
	var deliveries atomic.Int32
	resumeContext := make(chan *supervision.ResumeContext, 1)
	host.supervisionWake = &supervision.ResumeDispatcher{
		Runnable: func(ctx context.Context, _, parent, _ string) bool {
			state, err := runtimeStore.LoadState(ctx, parent)
			return err == nil && state != nil && state.Summary().AcceptsResume()
		},
		DeliverResume: func(ctx context.Context, parent, root string, _ *supervision.Digest, _ []string, resume *supervision.ResumeContext) error {
			deliveries.Add(1)
			resumeContext <- resume
			// A terminal lifecycle projection owns only the delivery attempt:
			// its context is disposed as soon as the durable receipt returns.
			ctx, cancelProjection := context.WithCancel(ctx)
			defer cancelProjection()
			prompt, ready := host.localSupervisionResumePrompt(ctx, parent, resume)
			return host.deliverSupervisionWake(ctx, parent, root, nil, prompt, resume, ready)
		},
	}
	// No sweep and no session_end nudge subscription: this test deliberately
	// requires the real executor release edge, not a lucky retry or second
	// manual Nudge after the parent has become admissible.
	firstEnd := make(chan runtimeevents.Event, 1)
	secondEnd := make(chan runtimeevents.Event, 1)
	releaseForeground := make(chan struct{})
	var releaseOnce sync.Once
	unblockForeground := func() { releaseOnce.Do(func() { close(releaseForeground) }) }
	defer unblockForeground()
	var ended atomic.Int32
	unsubscribe := host.EventBus.SubscribeCancelable(runtimechat.EventSessionEnd, func(event runtimeevents.Event) {
		if ended.Add(1) == 1 {
			firstEnd <- event
			select {
			case <-releaseForeground:
			case <-ctx.Done():
			}
		} else {
			secondEnd <- event
		}
	})
	defer unsubscribe()
	executed := make(chan error, 1)
	go func() {
		_, err := newAICLIActorChatExecutor().Execute(ctx, session, "foreground episode")
		executed <- err
	}()
	select {
	case event := <-firstEnd:
		require.Equal(t, "original-turn", event.Payload["turn_id"])
	case <-ctx.Done():
		t.Fatal("foreground did not reach the terminal host-gate barrier")
	}
	require.False(t, host.actorTurnGateAvailable(parent.ID))
	actor, ok := host.SessionHub.Get(parent.ID)
	require.True(t, ok)
	require.False(t, actor.RunInFlight(), "session_end follows actor ownership release, not host gate release")
	_, err = batches.UpdateBatch(ctx, "child-batch", -1, func(batch *subagentbatch.SubagentBatch) {
		batch.Status = subagentbatch.BatchCompleted
	})
	require.NoError(t, err)
	delivered, err := supervisionNudgeParent(ctx, host, parent.ID, parent.ID)
	require.NoError(t, err)
	require.False(t, delivered)
	require.Eventually(t, func() bool {
		host.subagentMu.Lock()
		defer host.subagentMu.Unlock()
		nudge := host.supervisionNudges[localSupervisionNudgeKey{root: parent.ID, parent: parent.ID}]
		return nudge != nil && nudge.retries > 0 && nudge.deferred
	}, time.Second, time.Millisecond, "completion while busy must reach deferred backoff")
	require.Zero(t, deliveries.Load())
	record, found, err := batches.GetTurnSuspension(ctx, parent.ID, "original-turn")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusParked, record.Status)
	require.Zero(t, record.Attempt, "busy admission must not spend the durable delivery budget")

	unblockForeground()
	select {
	case err := <-executed:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("foreground executor did not return")
	}
	select {
	case <-provider.resumeStarted:
	case <-time.After(time.Second): // first automatic backoff is 1.5s
		t.Fatal("gate release did not wake the parent before the retry timer")
	}
	resume := <-resumeContext
	require.Equal(t, "original-turn", resume.TurnID)
	require.True(t, resume.Terminal)
	host.asyncWG.Wait() // receipt accepted; model run is still held by provider
	require.NoError(t, provider.resumeCtx.Err(), "disposing the projection must not cancel an accepted parent run")
	require.EqualValues(t, 1, deliveries.Load())
	state, err := runtimeStore.LoadState(ctx, parent.ID)
	require.NoError(t, err)
	require.Equal(t, "original-turn", state.CurrentTurnID, "actual actor admission must reuse the parked turn")
	// The real durable prompt receipt consumes this terminal cohort before
	// releasing the asynchronous delivery worker; no synthetic receipt is needed.
	record, found, err = batches.GetTurnSuspension(ctx, parent.ID, "original-turn")
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, record.ResultsConsumed, "actual prompt receipt must consume the resumed cohort")
	finishResume()
	select {
	case event := <-secondEnd:
		require.Equal(t, "original-turn", event.Payload["turn_id"])
		require.Equal(t, true, event.Payload["success"])
		require.Empty(t, event.Payload["error"])
	case <-ctx.Done():
		t.Fatal("same-turn resume did not finish")
	}
	require.Eventually(t, func() bool { return host.actorTurnGateAvailable(parent.ID) }, time.Second, time.Millisecond)
	require.EqualValues(t, 1, deliveries.Load())
	require.EqualValues(t, 2, provider.calls.Load(), "one foreground episode and exactly one automatic resume")
	state, err = runtimeStore.LoadState(ctx, parent.ID)
	require.NoError(t, err)
	require.Equal(t, runtimechat.ParentTurnPhaseFinalized, state.TurnPhase)
	require.Equal(t, "original-turn", state.FinalizedTurnID)
	// Exercise the actual visible model, not just session_end or a consumed
	// suspension receipt: internal runs bypass foreground CompleteWaiting.
	session.Interaction.CompleteWaiting() // a late foreground teardown must be harmless
	session.Interaction.mu.Lock()
	model := cloneChatStatusLineModelPointer(session.Interaction.dynamicStatusModel)
	session.Interaction.mu.Unlock()
	require.NotNil(t, model, "successful resumed turn must publish its own completion summary")
	require.Contains(t, style.StatusLineDocument(*model, 160).PlainText(), "Worked for ")
}
