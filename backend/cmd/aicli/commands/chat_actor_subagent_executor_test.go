package commands

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimebootstrap "github.com/wwsheng009/ai-agent-runtime/internal/bootstrap"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type batchWorkerRecordingProvider struct {
	name     string
	requests []*runtimellm.LLMRequest
}

func (p *batchWorkerRecordingProvider) Name() string { return p.name }

func (p *batchWorkerRecordingProvider) Call(_ context.Context, req *runtimellm.LLMRequest) (*runtimellm.LLMResponse, error) {
	if req != nil {
		cloned := *req
		cloned.Messages = append([]types.Message(nil), req.Messages...)
		p.requests = append(p.requests, &cloned)
	}
	return &runtimellm.LLMResponse{Content: "batch child done", Model: "mock-model"}, nil
}

func (p *batchWorkerRecordingProvider) Stream(context.Context, *runtimellm.LLMRequest) (<-chan runtimellm.StreamChunk, error) {
	return nil, nil
}

func (p *batchWorkerRecordingProvider) CountTokens(text string) int { return len(text) / 4 }

func (p *batchWorkerRecordingProvider) GetCapabilities() *runtimellm.ModelCapabilities {
	return &runtimellm.ModelCapabilities{MaxContextTokens: 128000, SupportsTools: true}
}

func (p *batchWorkerRecordingProvider) CheckHealth(context.Context) error { return nil }

func newCLIBatchWorkerHost(t *testing.T, provider runtimellm.Provider) (*localChatRuntimeHost, *agent.SubagentScheduler) {
	t.Helper()
	ctx := context.Background()
	store := runtimechat.NewInMemoryStorage()
	root := runtimechat.NewSession("batch-exec-user")
	root.ID = "batch-exec-root"
	require.NoError(t, store.Save(ctx, root))

	bootstrapManager, err := runtimebootstrap.NewManager(&runtimebootstrap.Options{
		Config: runtimecfg.DefaultRuntimeConfig(),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = bootstrapManager.Stop() })
	llmRuntime := bootstrapManager.LLMRuntime()
	require.NoError(t, llmRuntime.RegisterProvider("mock", provider))
	require.NoError(t, llmRuntime.RegisterProviderAlias("mock-model", "mock"))

	hub := runtimechat.NewSessionHub(func(string) (*runtimechat.SessionActor, error) {
		return nil, errors.New("normal actor factory must not be used for a prepared batch worker")
	})
	t.Cleanup(hub.StopAll)
	eventStore := runtimechat.NewInMemoryRuntimeStore(64)
	host := &localChatRuntimeHost{
		Bootstrap:    bootstrapManager,
		RuntimeStore: runtimechat.NewInMemoryRuntimeStore(64),
		EventStore:   eventStore,
		SessionStore: store,
		SessionUser:  "batch-exec-user",
		SessionHub:   hub,
	}
	host.BaseSession = &ChatSession{
		RuntimeSession:   root,
		SessionUserID:    "batch-exec-user",
		LocalRuntimeHost: host,
	}
	host.SubagentBatches = newTestSubagentBatchStore(t)
	host.ActorRegistry = newLocalActorRegistry(host)

	parent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "parent",
		Provider: "mock",
		Model:    "mock-model",
	}, nil, llmRuntime)
	t.Cleanup(func() { _ = parent.Close() })
	scheduler := agent.NewSubagentScheduler(parent, agent.SubagentSchedulerConfig{
		MaxConcurrent:        1,
		MaxDepth:             2,
		ChildSessionExecutor: host.ActorRegistry,
	})
	return host, scheduler
}

func TestLocalBatchWorkerRunsThroughRealSessionActorAndIsMessageable(t *testing.T) {
	ctx := context.Background()
	provider := &batchWorkerRecordingProvider{name: "mock"}
	host, scheduler := newCLIBatchWorkerHost(t, provider)
	root := host.BaseSession.RuntimeSession
	const batchID = "batch_real_worker_1"
	results, err := scheduler.RunChildren(ctx, agent.SubagentRunOptions{
		ParentSessionID:  root.ID,
		ParentTurnID:     "turn-parent-batch",
		ParentEpisodeID:  "episode-parent-batch",
		ParentToolCallID: "call-parent-batch",
		Depth:            1,
		BatchID:          batchID,
	}, []agent.SubagentTask{{
		ID:   "worker-1",
		Role: "worker",
		Goal: "do child work",
	}})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].Success, "result = %+v", results[0])
	childSessionID := strings.TrimSpace(results[0].SessionID)
	require.NotEmpty(t, childSessionID)
	require.Len(t, provider.requests, 1)
	require.Contains(t, provider.requests[0].Messages[len(provider.requests[0].Messages)-1].Content, "do child work")
	identity := provider.requests[0].Session
	require.Equal(t, childSessionID, identity.ThreadID)
	require.Equal(t, root.ID, identity.RootID)
	require.Equal(t, root.ID, identity.ParentThreadID)
	require.Equal(t, "thread_spawn", identity.SubagentKind)
	require.Equal(t, "turn_child_worker-1", identity.TurnID)
	require.Equal(t, "turn-parent-batch", identity.ParentTurnID)
	require.Equal(t, identity.ParentTurnID, identity.RootTurnID)

	// The batch worker is a real durable session row carrying its batch/task
	// identity and parent chain, and its actor is the single live execution
	// object registered in SessionHub.
	child, err := host.SessionStore.Load(ctx, childSessionID)
	require.NoError(t, err)
	require.Equal(t, batchID, agentcontrol.ContextString(child, toolbroker.AgentSessionContextBatchID))
	require.Equal(t, "worker-1", agentcontrol.ContextString(child, toolbroker.AgentSessionContextBatchTaskID))
	require.Equal(t, root.ID, agentcontrol.ContextString(child, toolbroker.AgentSessionContextParentSessionID))
	require.Equal(t, root.ID, agentcontrol.ContextString(child, toolbroker.AgentSessionContextRootSessionID))
	require.Equal(t, "turn-parent-batch", agentcontrol.ContextString(child, toolbroker.AgentSessionContextParentTurnID))
	require.Equal(t, "episode-parent-batch", agentcontrol.ContextString(child, toolbroker.AgentSessionContextParentEpisodeID))
	actor, ok := host.SessionHub.Get(childSessionID)
	require.True(t, ok, "batch worker actor must be registered in SessionHub")
	require.NotNil(t, actor)

	// Once materialized, the batch worker accepts the same message path as a
	// direct child instead of being rejected by a batch-specific guard.
	sent, err := host.ActorRegistry.SendMessage(ctx, root.ID, toolbroker.AgentMessageArgs{
		Target:  childSessionID,
		Message: "steer the batch worker",
	})
	require.NoError(t, err)
	require.NotNil(t, sent)
	require.True(t, sent.Delivered, "result = %+v", sent)
}

func TestLocalMaterializedBatchWorkerIsListedMessageableWithoutDuplicate(t *testing.T) {
	ctx := context.Background()
	store := runtimechat.NewInMemoryStorage()
	root := runtimechat.NewSession("batch-list-user")
	root.ID = "batch-list-root"
	require.NoError(t, store.Save(ctx, root))
	host := &localChatRuntimeHost{
		SessionStore: store,
		SessionUser:  "batch-list-user",
		EventStore:   runtimechat.NewInMemoryRuntimeStore(64),
	}
	host.BaseSession = &ChatSession{RuntimeSession: root}
	host.SubagentBatches = newTestSubagentBatchStore(t)
	host.ActorRegistry = newLocalActorRegistry(host)

	const childSessionID = "subagent_list-materialized_abc"
	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         "batch_list_materialized",
		RootScopeID:     root.ID,
		ParentSessionID: root.ID,
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchRunning,
		TaskCount:       1,
		RunningCount:    1,
		HeartbeatAt:     now,
		CreatedAt:       now,
		UpdatedAt:       now,
		Version:         1,
	}
	created, err := host.SubagentBatches.CreateBatch(ctx, batch, []subagentbatch.SubagentTaskRecord{{
		TaskID:         "list-worker",
		BatchID:        batch.BatchID,
		OrderIndex:     1,
		UpdatedAt:      now,
		Version:        1,
		ChildSessionID: childSessionID,
		Status:         subagentbatch.TaskRunning,
	}})
	require.NoError(t, err)
	require.True(t, created)

	child := runtimechat.NewSession(root.UserID)
	child.ID = childSessionID
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, root.ID)
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, root.ID)
	child.SetContext(toolbroker.AgentSessionContextPath, "/root/"+childSessionID)
	child.SetContext(toolbroker.AgentSessionContextDepth, 1)
	child.SetContext(toolbroker.AgentSessionContextAgentID, childSessionID)
	child.SetContext(toolbroker.AgentSessionContextBatchID, batch.BatchID)
	child.SetContext(toolbroker.AgentSessionContextBatchTaskID, "list-worker")
	require.NoError(t, store.Save(ctx, child))

	list, err := host.ActorRegistry.List(ctx, root.ID, toolbroker.ListAgentsArgs{})
	require.NoError(t, err)
	require.Equal(t, 1, list.Count, "materialized worker row must not be duplicated")
	require.Equal(t, childSessionID, list.Agents[0].SessionID)
	require.Equal(t, batch.BatchID, list.Agents[0].BatchID)
	require.NotNil(t, list.Agents[0].Messageable)
	require.True(t, *list.Agents[0].Messageable)
	require.NoError(t, host.ActorRegistry.rejectLocalBatchTaskMessageTarget(ctx, toolbroker.ToolSubagentSend, childSessionID))

	snapshot, err := host.ActorRegistry.agentSnapshot(ctx, childSessionID)
	require.NoError(t, err)
	require.Equal(t, string(runtimechat.SessionRunning), snapshot.Status, "non-terminal ledger task must stay pending even with an idle session row")
	require.Equal(t, batch.BatchID, snapshot.BatchID)
	require.Equal(t, "list-worker", snapshot.CurrentTaskID)
	require.NotNil(t, snapshot.Messageable)
	require.True(t, *snapshot.Messageable)
}
