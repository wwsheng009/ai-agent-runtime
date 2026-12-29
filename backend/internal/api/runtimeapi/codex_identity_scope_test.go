package runtimeapi

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/artifact"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentquota"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

// Observe the scope actually bound by the child loop, not a scope rebuilt
// from the identity we expect the provider to send.
type scopeProbeProvider struct {
	llm.Provider
	observe func(context.Context, llm.SessionContext)
}

func (p scopeProbeProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	p.observe(ctx, req.Session)
	return p.Provider.Call(ctx, req)
}

func (p scopeProbeProvider) Stream(ctx context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	p.observe(ctx, req.Session)
	return p.Provider.Stream(ctx, req)
}

func TestCodexIdentityDelegationScopes(t *testing.T) {
	server, got := apiIdentityServer(t, 0)
	dir := t.TempDir()
	h, sessions, scheduler, closeHost := apiIdentityHost(t, dir, server.URL, nil)
	defer closeHost()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	root := chat.NewSession("user")
	require.NoError(t, sessions.Save(ctx, root))
	batches, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{Path: filepath.Join(dir, "batches.db")})
	require.NoError(t, err)
	defer batches.Close()
	const quotaScope = "separate-admission-scope"
	gate := subagentquota.New(nil, batches, 1, 1)
	type observation struct {
		session llm.SessionContext
		scope   artifact.ReadScope
		quota   error
		logical error
	}
	seen := make(chan observation, 8)
	provider, err := h.llmRuntime.GetProvider("chosen")
	require.NoError(t, err)
	probe := scopeProbeProvider{provider, func(run context.Context, s llm.SessionContext) {
		scope, _ := toolctx.ArtifactReadScope(run)
		seen <- observation{s, scope,
			gate.AdmitSubagentBatch(run, s.ParentThreadID, quotaScope, 1),
			gate.AdmitSubagentBatch(run, s.ParentThreadID, root.ID, 1)}
	}}
	require.NoError(t, h.llmRuntime.ReplaceProviderRegistration("chosen", probe, "shared"))
	check := func(child, parent string) observation {
		t.Helper()
		require.Len(t, seen, 1)
		require.Len(t, got, 1)
		o, v := <-seen, <-got
		require.NoError(t, o.logical)
		require.Equal(t, child, o.session.ThreadID)
		require.Equal(t, child, v.Client["thread_id"])
		require.Equal(t, child, v.Key)
		require.Equal(t, root.ID, v.Client["session_id"])
		require.Equal(t, parent, v.Client["x-codex-parent-thread-id"])
		require.Equal(t, "root-turn", v.Client["root_turn_id"])
		require.Equal(t, o.session.ParentTurnID, v.Client["parent_turn_id"])
		require.Equal(t, "collab_spawn", v.Header.Get("X-OpenAI-Subagent"))
		return o
	}
	const parent = "ordinary-parent"
	spawn, err := h.getAgentSessionController().Spawn(agent.WithTurnID(ctx, "root-turn"), root.ID,
		toolbroker.SpawnAgentArgs{ID: parent, AgentType: "worker", Message: "delegate", Provider: "chosen", Model: "shared"})
	require.NoError(t, err)
	require.True(t, spawn.Queued)
	actor, ok := h.getSessionHub().Get(parent)
	require.True(t, ok)
	require.Eventually(t, func() bool {
		return len(got) > 0 && actor.StateForInspection().Status == chat.SessionIdle
	}, 5*time.Second, 10*time.Millisecond)
	outer := check(parent, root.ID)
	require.NoError(t, outer.quota)
	require.NotEmpty(t, outer.session.TurnID)

	// Same parent and turn, first without an actor, then through the
	// persistent batch coordinator and API child-session executor.
	a := agent.NewAgentWithLLM(&agent.Config{Name: "direct", Provider: "chosen", Model: "shared"}, nil, h.llmRuntime)
	defer a.Close()
	direct := agent.NewSubagentScheduler(a, agent.SubagentSchedulerConfig{MaxDepth: 3, MaxAttemptsPerTask: 1})
	results, err := direct.RunChildren(ctx, agent.SubagentRunOptions{
		ParentSessionID: parent, ParentTurnID: outer.session.TurnID, ParentIdentity: outer.session, Depth: 2,
	}, []agent.SubagentTask{{ID: "direct", Role: "worker", Goal: "direct task"}})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].Success)
	sibling := check(results[0].SessionID, parent)
	require.NoError(t, sibling.quota)

	coordinator := agent.NewSubagentBatchCoordinator(agent.SubagentBatchCoordinatorConfig{
		Store: batches, Scheduler: scheduler, LiveSlotGate: gate,
	})
	defer coordinator.Shutdown(ctx, "test complete")
	batch, err := coordinator.StartBackground(ctx, agent.BatchStartOptions{
		ParentSessionID: parent, ParentTurnID: outer.session.TurnID, ParentIdentity: outer.session,
		Depth: 2, RootScopeID: quotaScope,
	}, []agent.SubagentTask{{ID: "nested", Role: "worker", Goal: "batch task"}})
	require.NoError(t, err)
	var settled *subagentbatch.SubagentBatch
	require.Eventually(t, func() bool {
		settled, err = batches.GetBatch(ctx, batch.BatchID)
		return err == nil && settled != nil && settled.Status.Terminal()
	}, 10*time.Second, 10*time.Millisecond)
	require.Equal(t, subagentbatch.BatchCompleted, settled.Status)
	tasks, err := batches.ListTasks(ctx, batch.BatchID)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	worker := check(tasks[0].ChildSessionID, parent)
	require.ErrorContains(t, worker.quota, "thread limit reached")
	require.NoError(t, gate.AdmitSubagentBatch(ctx, parent, quotaScope, 1))

	files, err := artifact.NewStore(&artifact.StoreConfig{Path: filepath.Join(dir, "artifacts.db")})
	require.NoError(t, err)
	defer files.Close()
	for _, run := range []observation{sibling, worker} {
		require.Equal(t, outer.session.TurnID, run.session.ParentTurnID)
		for _, owner := range []string{worker.session.ThreadID, sibling.session.ThreadID, parent, root.ID, quotaScope, "unrelated"} {
			id, err := files.Put(ctx, artifact.Record{SessionID: owner, ToolName: "shell", Content: "output-" + owner})
			require.NoError(t, err)
			record, err := files.GetOwned(ctx, id, run.scope)
			if owner == run.session.ThreadID || owner == parent {
				require.NoError(t, err)
				require.NotNil(t, record)
				require.Equal(t, "output-"+owner, record.Content)
			} else {
				require.ErrorIs(t, err, artifact.ErrArtifactReadOutOfScope)
				require.Nil(t, record)
			}
		}
	}
}
