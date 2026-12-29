package runtimehost

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

func TestSessionIdentityBatchRetryBinding(t *testing.T) {
	child := chat.NewSession("user")
	child.SetContext(agentcontrol.SessionContextBatchID, "b")
	child.SetContext(agentcontrol.SessionContextBatchTaskID, "t")
	child.SetContext(agentcontrol.SessionContextParentSessionID, "parent")
	child.SetContext(agentcontrol.SessionContextRootSessionID, "root")
	child.SetContext(agentcontrol.SessionContextParentTurnID, "later-mail")
	ctx := agent.WithTurnID(context.Background(), "turn_child_t")
	opts := agent.SessionRunOptions{Delegation: llm.DelegatedSession(child.ID, "turn_child_t", "parent", "", llm.SessionContext{})}
	req := agent.SubagentChildSessionRequest{ChildSessionID: child.ID, Task: agent.SubagentTask{ID: "t"}, RunOptions: agent.SubagentRunOptions{BatchID: "b"}, SessionRunOptions: &opts}
	require.Same(t, &opts, batchChildRunOptions(ctx, child, req), "legacy session: no proof")
	child.SetContext(agentcontrol.SessionContextBatchParentTurnID, "pt")
	child.SetContext(agentcontrol.SessionContextBatchRootTurnID, "rt")
	got := batchChildRunOptions(ctx, child, req)
	require.Equal(t, "rt", got.Delegation.RootTurnID)
	require.Equal(t, "pt", got.Delegation.ParentTurnID)
	require.Empty(t, opts.Delegation.RootTurnID, "do not modify caller's snapshot")
	require.Same(t, &opts, batchChildRunOptions(agent.WithTurnID(ctx, "later"), child, req))
	for name, change := range map[string]func(*agent.SubagentChildSessionRequest){
		"batch":       func(r *agent.SubagentChildSessionRequest) { r.RunOptions.BatchID = "other" },
		"task":        func(r *agent.SubagentChildSessionRequest) { r.Task.ID = "other" },
		"thread":      func(r *agent.SubagentChildSessionRequest) { r.SessionRunOptions.Delegation.ThreadID = "other" },
		"parent":      func(r *agent.SubagentChildSessionRequest) { r.SessionRunOptions.Delegation.ParentThreadID = "other" },
		"parent turn": func(r *agent.SubagentChildSessionRequest) { r.SessionRunOptions.Delegation.ParentTurnID = "other" },
		"root":        func(r *agent.SubagentChildSessionRequest) { r.SessionRunOptions.Delegation.RootID = "other" },
		"explicit":    func(r *agent.SubagentChildSessionRequest) { r.SessionRunOptions.Delegation.RootTurnID = "explicit" },
	} {
		t.Run(name, func(t *testing.T) {
			request, overrides := req, opts
			request.SessionRunOptions = &overrides
			change(&request)
			require.Same(t, &overrides, batchChildRunOptions(ctx, child, request))
		})
	}
}
