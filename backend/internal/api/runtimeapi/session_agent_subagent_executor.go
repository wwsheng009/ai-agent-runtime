package runtimeapi

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimehost"
)

// RunChildSession executes one scheduler-prepared batch task through the same
// Session + SessionActor runtime as a direct subagent_spawn child. The batch
// coordinator remains responsible for task selection, retries, dependencies and
// result contracts; this host adapter only materializes the durable session,
// registers the actor and submits the standard prompt.
func (c *sessionAgentController) RunChildSession(ctx context.Context, req agent.SubagentChildSessionRequest) (*agent.Result, error) {
	if c == nil || c.handler == nil || c.handler.sessionManager == nil {
		return nil, fmt.Errorf("api subagent session runtime is not configured")
	}
	h := c.handler
	hub := h.getSessionHub()
	if hub == nil {
		return nil, fmt.Errorf("api session hub is not configured")
	}
	store := h.sessionManager.GetStorage()
	if ctx == nil {
		ctx = context.Background()
	}
	childSession, _, err := runtimehost.EnsureSubagentChildSession(ctx, store, req)
	if err != nil {
		return nil, fmt.Errorf("materialize subagent child session: %w", err)
	}
	childSessionID := strings.TrimSpace(childSession.ID)
	actor, _ := hub.Get(childSessionID)
	if actor != nil {
		if req.Agent != nil && !actor.UsesAgent(req.Agent) {
			_ = req.Agent.Close()
		}
		// The existing actor owns the original agent, or the duplicate was just
		// released here; either way the scheduler must not close it again.
		req.ClaimAgent()
	}
	if actor == nil {
		deps := h.SessionDeps(childSessionID)
		deps.OnRunPrepare = func(runCtx context.Context, session *chat.Session, _ bool) error {
			return h.prepareSessionAgentForRunPolicy(runCtx, req.Agent, nil, false, session, false)
		}
		built, buildErr := runtimehost.BuildSubagentChildSessionActor(childSessionID, deps, req)
		if buildErr != nil {
			// No actor took ownership yet; the scheduler's deferred cleanup
			// closes the prepared agent after retries are exhausted.
			return nil, fmt.Errorf("build subagent child session actor: %w", buildErr)
		}
		registered, inserted := hub.RegisterOrGet(childSessionID, built)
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
