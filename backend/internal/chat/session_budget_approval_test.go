package chat

import (
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type approvalBudgetTools struct {
	repeatToolEchoMCPManager
	calls atomic.Int32
	fail  bool
}

func (m *approvalBudgetTools) CallTool(_ any, _, _ string, _ map[string]any) (any, error) {
	m.calls.Add(1)
	if m.fail {
		return nil, errors.New("tool failed")
	}
	return "done", nil
}

func TestSessionBudgetApprovalRecovery(t *testing.T) {
	for _, mode := range []string{"denied", "failed", "approved", "interrupted"} {
		t.Run(mode, func(t *testing.T) { checkApprovalBudget(t, mode) })
	}
}

func checkApprovalBudget(t *testing.T, mode string) {
	store, s := NewInMemoryStorage(), NewSession("owner")
	ctx := WithBudgetOwner(agent.WithTurnID(t.Context(), "turn"), store, s.ID)
	server := llmtest.NewResponses(t, func(c *websocket.Conn, n int) bool {
		if n == 1 {
			return c.WriteJSON(json.RawMessage(`{"type":"response.completed","response":{"id":"first","status":"completed","output":[{"type":"function_call","call_id":"call_a","name":"team_echo","arguments":"{}"}]}}`)) == nil
		}
		return c.WriteMessage(websocket.TextMessage, llmtest.Completed(n)) == nil
	})
	policy := agentconfig.SessionPolicy{SessionRequirements: &agentconfig.SessionRequirements{MinPairedToolCalls: new(1)}}
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
	defer rt.Responses.Close()
	p, err := llm.NewProvider(&llm.ProviderConfig{
		Name: "p", Type: "codex", DefaultModel: "m", BaseURL: server.URL,
		Codex: agentconfig.CodexConfig{IdentityMode: "full", SupportsWebsockets: new(true),
			Websocket: agentconfig.CodexWebSocketConfig{Startup: "off", Incremental: new(false)}},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"m": {PreferWebsockets: new(true), SessionPolicy: policy}},
	})
	require.NoError(t, err)
	require.NoError(t, rt.RegisterProvider("p", p))
	sample := func() *llm.LLMResponse {
		t.Helper()
		b := llm.BudgetFor(s.RequestProgress(), "p", policy, s.GetMessages())
		res, err := rt.Call(historyguard.WithBudgetRequest(ctx, b), &llm.LLMRequest{
			Provider: "p", Model: "m", Stream: true, Session: llm.HandoffSession(RequestSession(ctx, s), s.ID, b.History),
			Messages: b.History, Tools: []types.ToolDefinition{{Name: "team_echo", Parameters: map[string]any{"type": "object"}}},
		})
		require.NoError(t, err)
		return res
	}
	read := func() *historyguard.SessionMonitor {
		t.Helper()
		m, err := SessionMonitor(ctx, store, s.ID)
		require.NoError(t, err)
		require.NotNil(t, m)
		return m
	}
	s.AddMessage(*types.NewUserMessage("inspect"))
	assistant := types.NewAssistantMessage("")
	assistant.ToolCalls = sample().ToolCalls
	require.Len(t, assistant.ToolCalls, 1)
	s.AddMessage(*assistant)
	require.NoError(t, store.Save(ctx, s))
	require.Equal(t, 1, *read().Current.PendingPairs)
	require.Zero(t, read().Current.ToolExecutions)
	states := NewInMemoryRuntimeStore(32)
	args := json.RawMessage(`{}`)
	pending := &PendingToolInvocation{ToolCallID: "call_a", ToolName: "team_echo", ArgsJSON: args}
	if mode == "interrupted" {
		pending.ExecutionState = PendingToolExecutionStarted // no receipt, effects unknown
	}
	require.NoError(t, states.SaveState(ctx, &RuntimeState{
		SessionID: s.ID, Status: SessionWaitingApproval, CurrentTurnID: "turn",
		PendingTool:     pending,
		PendingApproval: &ApprovalRequest{ID: "approve", SessionID: s.ID, ToolCallID: "call_a", ToolName: "team_echo", ArgsJSON: args},
	}))
	tools := &approvalBudgetTools{fail: mode == "failed"}
	a := agent.NewAgentWithLLM(&agent.Config{Name: "test", Provider: "p", Model: "m", MaxSteps: 2, Options: map[string]any{"stream": true}}, tools, rt)
	defer a.Close()
	actor, err := NewSessionActor(s.ID, SessionActorConfig{Agent: a, LLMRuntime: rt, SessionStore: store, StateStore: states, EventStore: states})
	require.NoError(t, err)
	defer actor.Stop()
	require.NoError(t, actor.ApproveTool(t.Context(), "approve", mode != "denied"))
	require.Eventually(t, func() bool {
		state := actor.State()
		return state.Status == SessionIdle && state.PendingTool == nil && state.PendingApproval == nil && !actor.RunInFlight()
	}, 5*time.Second, 10*time.Millisecond)
	require.Len(t, server.Frames(), 2)
	executions, failures, pairs, status := 1, 0, 1, "met"
	switch mode {
	case "denied":
		executions, pairs, status = 0, 0, "unmet"
	case "failed":
		failures, pairs, status = 1, 0, "unmet"
	case "interrupted":
		executions, pairs, status = 0, 0, "unknown"
	}
	check := func() {
		t.Helper()
		m := read()
		require.EqualValues(t, executions, tools.calls.Load())
		require.Equal(t, executions, m.Current.ToolExecutions)
		require.Equal(t, failures, m.Current.ToolFailures)
		require.Equal(t, pairs, m.Current.ToolPairs)
		require.Equal(t, status, m.Current.Requirements.Status)
		require.Zero(t, *m.Current.PendingPairs)
		require.Len(t, m.Tools, executions)
	}
	check()
	s, err = store.Load(ctx, s.ID)
	require.NoError(t, err)
	sample() // replay the stored result; never count it twice
	check()
	require.Equal(t, 3, read().Current.ModelAttempts)
	row := types.NewUserMessage("checkpoint")
	row.Metadata[types.MetadataKeyContextStage] = "compaction"
	row.Metadata[llm.CompactStrategyKey] = agentconfig.CompactSessionNew
	row.Metadata[llm.HandoffSourceKey] = s.ID
	row.Metadata[llm.HandoffThreadKey] = uuid.NewString()
	s.ApplyCompactHistory(append([]types.Message{*row}, s.GetMessages()...))
	require.NoError(t, store.Update(ctx, s))
	sample()
	m := read()
	require.Equal(t, 2, m.Current.Generation)
	require.Zero(t, m.Current.ToolPairs)
	require.Zero(t, m.Current.ToolExecutions)
	require.Equal(t, "unmet", m.Current.Requirements.Status)
	require.Equal(t, pairs, m.Local.ToolPairs)
	require.Equal(t, executions, m.Local.ToolExecutions)
	require.Len(t, server.Frames(), 4)
}
