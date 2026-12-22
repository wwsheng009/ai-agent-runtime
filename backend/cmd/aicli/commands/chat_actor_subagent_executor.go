package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
)

// RunChildSession executes one scheduler-prepared batch task through the real
// Session + SessionActor runtime. Batch orchestration (task selection, retry,
// dependencies, concurrency, result contracts) stays in the scheduler; local
// host owns only session materialization, actor registration and standard run
// submission.
func (r *localActorRegistry) RunChildSession(ctx context.Context, req agent.SubagentChildSessionRequest) (*agent.Result, error) {
	if r == nil || r.Host == nil || r.Host.SessionStore == nil || r.Host.SessionHub == nil {
		return nil, fmt.Errorf("local subagent session runtime is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	childSession, _, err := runtimehost.EnsureSubagentChildSession(ctx, r.Host.SessionStore, req)
	if err != nil {
		return nil, fmt.Errorf("materialize subagent child session: %w", err)
	}
	childSessionID := strings.TrimSpace(childSession.ID)
	actor, _ := r.Host.SessionHub.Get(childSessionID)
	if actor != nil {
		if req.Agent != nil && !actor.UsesAgent(req.Agent) {
			// A live actor from an earlier execution already owns this
			// session's agent; reclaim the scheduler's newly prepared duplicate.
			_ = req.Agent.Close()
		}
		// The existing actor owns the original agent, or the duplicate was just
		// released here; either way the scheduler must not close it again.
		req.ClaimAgent()
	}
	if actor == nil {
		deps := r.Host.childSubagentSessionDeps(r.Host.SessionStore, childSessionID)
		built, buildErr := runtimehost.BuildSubagentChildSessionActor(childSessionID, deps, req)
		if buildErr != nil {
			// No actor took ownership yet; the scheduler's deferred cleanup
			// closes the prepared agent after retries are exhausted.
			return nil, fmt.Errorf("build subagent child session actor: %w", buildErr)
		}
		registered, inserted := r.Host.SessionHub.RegisterOrGet(childSessionID, built)
		if registered == nil {
			built.Stop()
			req.ClaimAgent()
			return nil, fmt.Errorf("register subagent child session actor: session %s rejected", childSessionID)
		}
		if !inserted && !registered.UsesAgent(req.Agent) {
			built.Stop()
		}
		req.ClaimAgent()
		actor = registered
	}
	return runtimehost.SubmitSubagentChildPrompt(ctx, actor, childSession, req)
}

func (h *localChatRuntimeHost) childSubagentSessionDeps(sessionStore runtimechat.SessionStorage, childSessionID string) runtimehost.Deps {
	sessionCtx, _ := deriveLocalSessionContext(sessionStore, childSessionID, false, "")
	leaseStore := h.LeaseStore
	if leaseStore == nil {
		if typed, ok := h.RuntimeStore.(runtimechat.SessionLeaseStore); ok {
			leaseStore = typed
		}
	}
	acquire := func(ctx context.Context, sid string) (*runtimechat.SessionLeaseHandle, error) {
		return acquireLocalChatSessionLease(ctx, leaseStore, sid)
	}
	return runtimehost.Deps{
		SessionContext:            sessionCtx,
		SessionStorage:            sessionStore,
		RuntimeStore:              h.RuntimeStore,
		EventStore:                h.EventStore,
		EventBus:                  h.EventBus,
		LLMRuntime:                aicliHostLLMRuntime(h),
		TurnDigestSink:            localTurnDigestSink(h),
		AcquireSessionLeaseNoWait: acquire,
		AcquireSessionLease:       acquire,
		OnProgress:                h.progressRecorderForSession(childSessionID),
		OnBudgetProgress:          h.budgetRecorderForSession(childSessionID),
		ApprovalTerminalGuard:     h.supervisionConfig.ApprovalTerminalGuard,
		TriggerTurnDrain:          h.supervisionConfig.TriggerTurnDrainEnabled(),
		PersistHook:               localGoalPersistHook(sessionStore),
		CheckpointInterval:        localChatSessionCheckpointIntervalFromEnv(),
		RunStallTimeout:           localChatRunStallTimeoutFromEnv(),
		// Child agents already inherit/apply tool policy in ChildAgentFactory;
		// localChatPrepareRunHook is a base-session-only hook.
		OnRunPrepare: nil,
	}
}
