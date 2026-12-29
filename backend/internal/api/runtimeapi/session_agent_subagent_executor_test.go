package runtimeapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type apiBatchWorkerProvider struct {
	name     string
	requests []*llm.LLMRequest
}

func (p *apiBatchWorkerProvider) Name() string { return p.name }

func (p *apiBatchWorkerProvider) Call(_ context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	if req != nil {
		cloned := *req
		cloned.Messages = append([]types.Message(nil), req.Messages...)
		p.requests = append(p.requests, &cloned)
	}
	return &llm.LLMResponse{Content: "api batch child done", Model: "mock-model"}, nil
}

func (p *apiBatchWorkerProvider) Stream(context.Context, *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	return nil, nil
}

func (p *apiBatchWorkerProvider) CountTokens(text string) int { return len(text) / 4 }

func (p *apiBatchWorkerProvider) GetCapabilities() *llm.ModelCapabilities {
	return &llm.ModelCapabilities{MaxContextTokens: 128000, SupportsTools: true}
}

func (p *apiBatchWorkerProvider) CheckHealth(context.Context) error { return nil }

func TestAPIBatchWorkerRunsThroughRealSessionActor(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	runtimeStore := chat.NewInMemoryRuntimeStore(64)
	handler.sessionRuntimeStore = runtimeStore
	handler.sessionEventStore = runtimeStore
	storage := chat.NewInMemoryStorage()
	sessionManager := chat.NewSessionManager(storage, nil)
	t.Cleanup(sessionManager.Stop)
	handler.SetSessionManager(sessionManager)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")

	root := chat.NewSession("api-batch-user")
	root.ID = "api-batch-root"
	require.NoError(t, storage.Save(ctx, root))

	provider := &apiBatchWorkerProvider{name: "mock"}
	llmRuntime := llm.NewLLMRuntime(&llm.RuntimeConfig{
		DefaultProvider: "mock",
		DefaultModel:    "mock-model",
		MaxRetries:      0,
	})
	require.NoError(t, llmRuntime.RegisterProvider("mock", provider))
	require.NoError(t, llmRuntime.RegisterProviderAlias("mock-model", "mock"))
	handler.llmRuntime = llmRuntime
	t.Cleanup(func() {
		if hub := handler.getSessionHub(); hub != nil {
			hub.StopAll()
		}
	})

	parent := agent.NewAgentWithLLM(&agent.Config{
		Name:     "parent",
		Provider: "mock",
		Model:    "mock-model",
	}, nil, llmRuntime)
	scheduler := agent.NewSubagentScheduler(parent, agent.SubagentSchedulerConfig{
		MaxConcurrent:        1,
		MaxDepth:             2,
		ChildSessionExecutor: &sessionAgentController{handler: handler},
	})

	const batchID = "batch_api_runtime_1"
	results, err := scheduler.RunChildren(ctx, agent.SubagentRunOptions{
		ParentSessionID:  root.ID,
		ParentTurnID:     "turn-api-parent",
		ParentEpisodeID:  "episode-api-parent",
		ParentToolCallID: "call-api-parent",
		Depth:            1,
		BatchID:          batchID,
	}, []agent.SubagentTask{{
		ID:   "api-worker-1",
		Role: "worker",
		Goal: "do api child work",
	}})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].Success, "result = %+v", results[0])
	childSessionID := strings.TrimSpace(results[0].SessionID)
	require.NotEmpty(t, childSessionID)
	require.Len(t, provider.requests, 1)
	require.Contains(t, provider.requests[0].Messages[len(provider.requests[0].Messages)-1].Content, "do api child work")
	identity := provider.requests[0].Session
	require.Equal(t, childSessionID, identity.ThreadID)
	require.Equal(t, root.ID, identity.RootID)
	require.Equal(t, root.ID, identity.ParentThreadID)
	require.Equal(t, "thread_spawn", identity.SubagentKind)
	require.Equal(t, "turn_child_api-worker-1", identity.TurnID)
	require.Equal(t, "turn-api-parent", identity.ParentTurnID)
	require.Equal(t, identity.ParentTurnID, identity.RootTurnID)

	child, err := storage.Load(ctx, childSessionID)
	require.NoError(t, err)
	require.Equal(t, batchID, agentcontrol.ContextString(child, toolbroker.AgentSessionContextBatchID))
	require.Equal(t, "api-worker-1", agentcontrol.ContextString(child, toolbroker.AgentSessionContextBatchTaskID))
	require.Equal(t, root.ID, agentcontrol.ContextString(child, toolbroker.AgentSessionContextParentSessionID))
	require.Equal(t, root.ID, agentcontrol.ContextString(child, toolbroker.AgentSessionContextRootSessionID))
	actor, ok := handler.getSessionHub().Get(childSessionID)
	require.True(t, ok, "batch worker actor must be registered in API SessionHub")
	require.NotNil(t, actor)
}

func TestAPIMaterializedBatchWorkerIsListedMessageableWithoutDuplicate(t *testing.T) {
	ctx := context.Background()
	handler := NewHandler(skill.NewRegistry(nil), nil, nil)
	storage := chat.NewInMemoryStorage()
	sessionManager := chat.NewSessionManager(storage, nil)
	t.Cleanup(sessionManager.Stop)
	handler.SetSessionManager(sessionManager)
	handler.SetRuntimeConfig(runtimecfg.DefaultRuntimeConfig(), "")
	handler.SetSubagentBatchStore(newAPISupervisionBatchStore(t))
	controller := &sessionAgentController{handler: handler}

	root := chat.NewSession("api-list-user")
	root.ID = "api-list-root"
	require.NoError(t, storage.Save(ctx, root))
	const childSessionID = "subagent_api-list-materialized_abc"
	now := time.Now().UTC()
	batch := &subagentbatch.SubagentBatch{
		BatchID:         "batch_api_list_materialized",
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
	created, err := handler.getSubagentBatchStore().CreateBatch(ctx, batch, []subagentbatch.SubagentTaskRecord{{
		TaskID:         "api-list-worker",
		BatchID:        batch.BatchID,
		OrderIndex:     1,
		UpdatedAt:      now,
		Version:        1,
		ChildSessionID: childSessionID,
		Status:         subagentbatch.TaskRunning,
	}})
	require.NoError(t, err)
	require.True(t, created)

	child := chat.NewSession(root.UserID)
	child.ID = childSessionID
	child.SetContext(toolbroker.AgentSessionContextParentSessionID, root.ID)
	child.SetContext(toolbroker.AgentSessionContextRootSessionID, root.ID)
	child.SetContext(toolbroker.AgentSessionContextPath, "/root/"+childSessionID)
	child.SetContext(toolbroker.AgentSessionContextDepth, 1)
	child.SetContext(toolbroker.AgentSessionContextAgentID, childSessionID)
	child.SetContext(toolbroker.AgentSessionContextBatchID, batch.BatchID)
	child.SetContext(toolbroker.AgentSessionContextBatchTaskID, "api-list-worker")
	require.NoError(t, storage.Save(ctx, child))

	list, err := controller.List(ctx, root.ID, toolbroker.ListAgentsArgs{})
	require.NoError(t, err)
	require.Equal(t, 1, list.Count, "materialized worker row must not be duplicated")
	require.Equal(t, childSessionID, list.Agents[0].SessionID)
	require.Equal(t, batch.BatchID, list.Agents[0].BatchID)
	require.NotNil(t, list.Agents[0].Messageable)
	require.True(t, *list.Agents[0].Messageable)
	msgCtx := toolctx.WithSessionID(ctx, root.ID)
	require.NoError(t, controller.rejectAPIBatchTaskMessageTarget(msgCtx, toolbroker.ToolSubagentSend, childSessionID))

	snapshot, err := controller.snapshot(msgCtx, childSessionID)
	require.NoError(t, err)
	require.Equal(t, string(chat.SessionRunning), snapshot.Status, "non-terminal ledger task must stay pending even with an idle session row")
	require.Equal(t, batch.BatchID, snapshot.BatchID)
	require.Equal(t, "api-list-worker", snapshot.CurrentTaskID)
	require.NotNil(t, snapshot.Messageable)
	require.True(t, *snapshot.Messageable)
}
