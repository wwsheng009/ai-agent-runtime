package llm

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type wireBudgetStore struct {
	mu   sync.Mutex
	data []byte
}

func (s *wireBudgetStore) BudgetData(_ context.Context, _ string, fn func([]byte) ([]byte, error)) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn == nil {
		return s.data, nil
	}
	data, err := fn(s.data)
	if err == nil {
		s.data = data
	}
	return data, err
}
func wireBudget(t *testing.T, policy agentconfig.SessionPolicy) (context.Context, func() *historyguard.SessionMonitor) {
	s := new(wireBudgetStore)
	ctx := historyguard.WithBudgetStore(t.Context(), s, "thread")
	b := BudgetFor(historyguard.RequestProgress{SessionID: "thread"}, "p", policy, nil)
	return historyguard.WithBudgetRequest(ctx, b), func() *historyguard.SessionMonitor {
		m, err := historyguard.ReadMonitor(ctx, s, "thread")
		require.NoError(t, err)
		require.NotNil(t, m)
		return m
	}
}

func TestSessionBudgetWireLimits(t *testing.T) {
	for _, path := range responsesPaths {
		t.Run(path, func(t *testing.T) {
			s := llmtest.NewResponses(t, nil)
			httpOnly := path == "direct-stream" || path == "gateway-aggregate"
			n := 80
			policy := agentconfig.SessionPolicy{AutoCompactAssistantTurnLimit: new(80), AutoCompactCallLimit: new(95)}
			if httpOnly {
				s.Handshake = func(int, http.Header) int { return 426 }
				n = 95
				policy.AutoCompactAssistantTurnLimit = nil
			}
			policy.SessionRequirements = &agentconfig.SessionRequirements{MinUserInteractions: new(2)}
			rt := responsesRuntime(t, s, path, fullResponsesConfig())
			ctx, snapshot := wireBudget(t, policy)
			// Replay a single admitted submission. An unmet minimum never buys
			// an extra attempt at either hard limit.
			input := types.NewUserMessage("hello")
			types.EnsureMessageIdentity(input, "turn")
			b := historyguard.CurrentBudget(ctx)
			b.Progress = b.Progress.AdmitInputs(*input)
			ctx = historyguard.WithBudgetRequest(ctx, b)
			for i := range n {
				req := &LLMRequest{Provider: "p", Model: "gpt-test", Stream: true,
					Session:  SessionContext{RootID: "thread", ThreadID: "thread", TurnID: "turn"},
					Messages: []types.Message{*input}}
				require.NoError(t, runSample(ctx, rt, path, req), "request %d", i+1)
			}
			require.Error(t, sampleResponses(ctx, rt, path, "blocked"))
			totals := s.Counts()
			require.Equal(t, n, totals[1]+totals[2])
			if httpOnly {
				require.Equal(t, n, totals[2])
			} else {
				require.Equal(t, n, totals[1])
			}
			m := snapshot()
			require.Equal(t, 1, m.Current.UserInteractions)
			require.Equal(t, "unmet", m.Current.Requirements.Status)
			require.Equal(t, n, m.Current.ModelAttempts)
			require.Equal(t, n, m.Current.AssistantTurns)
			require.Zero(t, m.Current.Pending)
			require.Equal(t, n, m.Current.Successes)
			require.Equal(t, 2*n, m.Current.InputTokens)
		})
	}
}

func TestSessionBudgetWebSocketFallback(t *testing.T) {
	for _, path := range responsesPaths {
		t.Run(path, func(t *testing.T) {
			server := llmtest.NewResponses(t, func(conn *websocket.Conn, _ int) bool {
				// The server saw response.create, unlike a rejected handshake.
				conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseMessageTooBig, ""), time.Now().Add(time.Second))
				return false
			})
			rt := responsesRuntime(t, server, path, fullResponsesConfig())
			ctx, read := wireBudget(t, agentconfig.SessionPolicy{AutoCompactCallLimit: new(2)})
			require.NoError(t, sampleResponses(ctx, rt, path, "turn"))
			require.Error(t, sampleResponses(ctx, rt, path, "blocked"))
			require.Equal(t, [3]int{1, 1, 1}, server.Counts())
			m := read()
			require.Equal(t, 2, m.Current.ModelAttempts)
			require.Equal(t, 1, m.Current.RetryAttempts)
			require.Equal(t, 1, m.Current.LogicalRequests)
			require.Len(t, m.Requests, 2)
			require.Equal(t, "ws", m.Requests[0].Transport)
			require.Equal(t, "http", m.Requests[1].Transport)
			require.Equal(t, &historyguard.TransportIssue{Kind: "ws_close", Code: 1009}, m.Requests[0].Issue)
			require.Equal(t, m.Requests[0].ID, m.Requests[1].RetryOf)
			require.Nil(t, m.Requests[1].Issue)
		})
	}
}

func TestSessionBudgetRetryStopsAtReserve(t *testing.T) {
	for _, path := range responsesPaths {
		t.Run(path, func(t *testing.T) {
			s := llmtest.NewResponses(t, nil)
			s.FailFallback("server")
			rt := responsesRuntime(t, s, path, fullResponsesConfig())
			rt.config.RetryTuning.Schedule = []time.Duration{time.Millisecond}
			ctx, snapshot := wireBudget(t, agentconfig.SessionPolicy{AutoCompactCallLimit: new(3), AutoCompactCallReserve: new(1)})
			require.Error(t, sampleResponses(ctx, rt, path, "turn"))
			require.Equal(t, [3]int{1, 0, 2}, s.Counts())
			m := snapshot()
			require.Equal(t, 2, m.Current.ModelAttempts)
			require.Equal(t, 1, m.Current.RetryAttempts)
			require.Zero(t, m.Current.Pending)
			b := historyguard.CurrentBudget(ctx)
			b.Compact = true
			_, _, err := sendRemoteCompactRequest(historyguard.WithBudgetRequest(ctx, b), s.Client(), s.URL, nil, []byte("{}"))
			require.Error(t, err)
			_, _, err = sendRemoteCompactRequest(historyguard.WithBudgetRequest(ctx, b), s.Client(), s.URL, nil, []byte("{}"))
			require.ErrorIs(t, err, historyguard.ErrBudgetBlocked)
			require.Equal(t, 3, s.Counts()[2])
			require.Equal(t, 1, snapshot().Current.CompactAttempts)
		})
	}
}

func TestSessionBudgetInterruptedAndTurnRetry(t *testing.T) {
	for _, path := range responsesPaths {
		t.Run(path, func(t *testing.T) {
			// Buffered text allows a WS retry, but there is no allowance
			// left for HTTP fallback. Tool deltas already block replay.
			for _, tc := range []struct {
				kind  string
				sends int
			}{{"text", 2}, {"tool", 1}} {
				server := llmtest.NewResponses(t, llmtest.Fault(tc.kind))
				rt := responsesRuntime(t, server, path, fullResponsesConfig())
				ctx, read := wireBudget(t, agentconfig.SessionPolicy{AutoCompactAssistantTurnLimit: new(2)})
				err := sampleResponses(ctx, rt, path, "interrupted")
				require.True(t, ReplayBlocked(err), "%v", err)
				require.Equal(t, [3]int{tc.sends, tc.sends, 0}, server.Counts())
				require.Eventually(t, func() bool { return read().Current.Pending == 0 }, time.Second, time.Millisecond)
				first := read()
				require.Equal(t, tc.sends, first.Current.Uncertain)
				require.Equal(t, tc.sends, first.Current.AssistantTurns)
				require.Equal(t, tc.sends-1, first.Current.RetryAttempts)
				require.Equal(t, "uncertain", first.Requests[0].Status)
				require.Zero(t, first.Current.Successes)
				require.Zero(t, first.Current.ToolExecutions)
			}

			// A separate, replayable turn: only its first business send is a
			// whole-turn retry, even when several calls share the retry context.
			ok := llmtest.NewResponses(t, nil)
			rt := responsesRuntime(t, ok, path, fullResponsesConfig())
			ctx, read := wireBudget(t, agentconfig.SessionPolicy{AutoCompactCallLimit: new(2)})
			replay := WithTurnRetry(ctx)
			require.NoError(t, sampleResponses(replay, rt, path, "retry"))
			require.NoError(t, sampleResponses(replay, rt, path, "continue"))
			require.Error(t, sampleResponses(WithTurnRetry(ctx), rt, path, "blocked"))
			m := read()
			require.Equal(t, 2, ok.Counts()[1])
			require.Equal(t, 2, m.Current.ModelAttempts)
			require.Equal(t, 1, m.Current.RetryAttempts)
			require.True(t, m.Requests[0].Retry)
			require.False(t, m.Requests[1].Retry)
		})
	}
}

func TestSessionBudgetGatewayPendingSendBeforeUnmeteredReplacement(t *testing.T) {
	ctx, read := wireBudget(t, agentconfig.SessionPolicy{AutoCompactCallLimit: new(3)})
	ctx = BeginBudget(ctx, historyguard.CurrentBudget(ctx))
	g := NewGatewayClient(nil, "model")
	route := func(limit int) context.Context {
		card := agentconfig.ModelCapabilitySpec{}
		card.AutoCompactCallLimit = &limit
		return g.bindSelectedBudget(ctx, &SelectedResource{Model: "model", Provider: &ProviderResource{
			Name: "p", Type: "codex", ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"model": card},
		}}, "model")
	}
	first := route(8)
	_, err := budgetFrom(first).send(first, "ws", nil, 10, false)
	require.NoError(t, err)
	require.Equal(t, 1, read().Current.Pending)
	replacement := route(0)
	_, err = budgetFrom(replacement).send(replacement, "http", nil, 20, false)
	require.NoError(t, err)
	require.Zero(t, read().Current.Pending)
	require.NoError(t, FinishBudget(replacement, &LLMResponse{}))
	m := read()
	require.Equal(t, 1, m.Current.ModelAttempts)
	require.Equal(t, 1, m.Current.Uncertain)
	require.Zero(t, m.Current.Successes)
	require.Equal(t, 8, m.Current.Calls.Limit)
}

func TestSessionBudgetGatewayReselection(t *testing.T) {
	for _, path := range []string{"gateway-stream", "gateway-aggregate"} {
		t.Run(path, func(t *testing.T) {
			server := llmtest.NewResponses(t, nil)
			server.Handshake = func(index int, _ http.Header) int {
				if index == 1 {
					return http.StatusUnauthorized
				}
				return 0
			}
			route := func(key string, limit *int) *SelectedResource {
				card := agentconfig.ModelCapabilitySpec{PreferWebsockets: new(true)}
				card.AutoCompactCallLimit = limit
				return &SelectedResource{KeyID: key, KeyValue: key, Model: "gpt-test", Provider: &ProviderResource{
					Name: "p", Type: "codex", BaseURL: server.URL, Codex: fullResponsesConfig(),
					ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"gpt-test": card},
				}}
			}
			rm := &gatewaySequenceResourceManager{selected: []*SelectedResource{
				route("one", new(8)), route("two", nil), route("two", new(1)),
			}}
			rt := NewLLMRuntime(&RuntimeConfig{DefaultProvider: "p", MaxRetries: 2})
			t.Cleanup(rt.Responses.Close)
			gateway := NewGatewayClient(rm, "gpt-test")
			gateway.SetMaxRetries(2)
			require.NoError(t, rt.RegisterProvider("p", gateway))
			ctx, read := wireBudget(t, agentconfig.SessionPolicy{AutoCompactCallLimit: new(3)})
			require.NoError(t, sampleResponses(ctx, rt, path, "first"))
			require.Equal(t, 2, rm.selectCalls)
			require.Equal(t, [3]int{2, 1, 0}, server.Counts())
			m := read()
			require.Equal(t, 1, m.Current.ModelAttempts)
			require.Zero(t, m.Current.RetryAttempts)
			require.Equal(t, 3, m.Current.Calls.Limit, "a rejected handshake must not change the replacement's defaults")
			require.Error(t, sampleResponses(ctx, rt, path, "blocked"))
			require.Equal(t, 1, server.Counts()[1])
			require.Equal(t, 1, read().Current.ModelAttempts)
		})
	}
}
