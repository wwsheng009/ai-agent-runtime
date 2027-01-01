package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type budgetBatchTools struct {
	calls atomic.Int32
	ready chan struct{}
}

func (*budgetBatchTools) FindTool(name string) (skill.ToolInfo, error) {
	info, err := (&repeatToolEchoMCPManager{}).FindTool(name)
	info.MaxParallelCalls = 5
	info.Metadata = map[string]any{types.ToolMetadataSupportsParallelKey: true}
	info.InputSchema = map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}}
	return info, err
}

func (b *budgetBatchTools) ListTools() []skill.ToolInfo {
	info, _ := b.FindTool("team_echo")
	return []skill.ToolInfo{info}
}

func (b *budgetBatchTools) CallTool(ctx any, _, _ string, args map[string]any) (any, error) {
	// The single-batch case must dispatch all five before any can complete.
	if b.calls.Add(1) == 5 && b.ready != nil {
		close(b.ready)
	}
	if b.ready != nil {
		call := ctx.(context.Context)
		select {
		case <-b.ready:
		case <-call.Done():
			return nil, call.Err()
		}
	}
	return fmt.Sprint(args["n"]), nil
}

func budgetToolReply(first, count int) []byte {
	var output []map[string]string
	for n := first; n < first+count; n++ {
		output = append(output, map[string]string{
			"type": "function_call", "call_id": fmt.Sprintf("call_%d", n),
			"name": "team_echo", "arguments": fmt.Sprintf(`{"n":%d}`, n),
		})
	}
	body, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{
		"id": fmt.Sprintf("batch_%d", first), "status": "completed", "output": output,
	}})
	return body
}

func TestSessionBudgetToolBatches(t *testing.T) {
	t.Setenv("AICLI_DISABLE_PARALLEL_TOOLS", "0")
	for _, tc := range []struct {
		name     string
		ws       bool
		attempts int
		turns    int
	}{
		{"parallel_ws", true, 2, 2},
		{"split_http_retry", false, 4, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := &budgetBatchTools{}
			server := llmtest.NewResponses(t, func(c *websocket.Conn, n int) bool {
				if n == 1 {
					return c.WriteMessage(websocket.TextMessage, budgetToolReply(0, 5)) == nil
				}
				return c.WriteMessage(websocket.TextMessage, llmtest.Completed(n)) == nil
			})
			if tc.ws {
				tools.ready = make(chan struct{})
			} else {
				server.Post = func(w http.ResponseWriter, r *http.Request) {
					n := server.Counts()[2]
					reply := llmtest.Completed(n)
					switch n {
					case 1:
						reply = budgetToolReply(0, 2)
					case 2:
						reply = budgetToolReply(2, 3)
					case 3:
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: %s\n\n", reply)
				}
			}
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{
				DefaultProvider: "p", DefaultModel: "m", MaxRetries: 2,
				RetryTuning: llm.RetryTuning{Schedule: []time.Duration{time.Millisecond}},
			})
			defer rt.Responses.Close()
			p, err := llm.NewProvider(&llm.ProviderConfig{
				Name: "p", Type: "codex", DefaultModel: "m", BaseURL: server.URL, MaxRetries: 2,
				Codex: agentconfig.CodexConfig{IdentityMode: "full", SupportsWebsockets: &tc.ws,
					Websocket: agentconfig.CodexWebSocketConfig{Startup: "off", Reuse: new(true), Incremental: new(true)}},
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"m": {
					PreferWebsockets: &tc.ws, CompactSessionStrategy: agentconfig.CompactSessionNew,
					SessionPolicy: agentconfig.SessionPolicy{AutoCompactCallLimit: new(10),
						SessionRequirements: &agentconfig.SessionRequirements{
							MinPairedToolCalls: new(5), MinHistoryAssistantMessages: new(tc.turns - 1),
						}},
				}},
			})
			require.NoError(t, err)
			require.NoError(t, rt.RegisterProvider("p", p))
			worker := agent.NewAgentWithLLM(&agent.Config{Name: "test", Provider: "p", Model: "m",
				Options: map[string]any{"stream": true}}, tools, rt)
			defer worker.Close()
			loop := agent.NewReActLoop(worker, rt, &agent.LoopReActConfig{
				MaxSteps: 4, EnableToolCalls: true, EnableParallelTools: true, MaxParallelToolCalls: 5,
			})
			s, store := NewSession("owner"), newTestSQLiteSessionStorage(t, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			require.NoError(t, store.Save(ctx, s))
			result, err := loop.RunWithSession(WithBudgetOwner(agent.WithTurnID(ctx, "turn"), store, s.ID), "inspect", s)
			require.NoError(t, err)
			require.True(t, result.Success)
			require.EqualValues(t, 5, tools.calls.Load())
			if tc.ws {
				require.Equal(t, [3]int{1, 2, 0}, server.Counts())
				next := server.Frames()[1].Body
				require.Equal(t, "batch_0", next["previous_response_id"])
				require.Len(t, next["input"], 5)
			} else {
				require.Equal(t, [3]int{0, 0, 4}, server.Counts())
			}
			m, err := SessionMonitor(ctx, store, s.ID)
			require.NoError(t, err)
			require.NotNil(t, m)
			require.Equal(t, tc.attempts, m.Current.ModelAttempts)
			require.Equal(t, tc.turns, m.Current.AssistantTurns)
			require.Equal(t, tc.turns, m.Current.LogicalRequests)
			require.Equal(t, tc.turns-1, m.Current.ToolContinuations)
			require.Equal(t, tc.attempts-tc.turns, m.Current.RetryAttempts)
			require.Len(t, m.Requests, tc.attempts)
			for _, row := range m.Requests {
				require.Equal(t, m.Requests[0].ID, row.TurnRef)
			}
			require.Equal(t, m.Requests[tc.attempts-1].ID, m.InputRequestID)
			if tc.ws {
				// Pair against the full projection but charge only the delta frame.
				require.Less(t, m.Requests[1].Bytes, m.Requests[1].FullBytes)
				require.EqualValues(t, m.Requests[0].Bytes+m.Requests[1].Bytes, m.Current.PayloadBytes)
			} else {
				require.Equal(t, "no_output", m.Requests[2].Status)
				require.Equal(t, &historyguard.TransportIssue{Kind: "http", Code: 429}, m.Requests[2].Issue)
				require.True(t, m.Requests[3].Retry)
				require.Equal(t, m.Requests[2].ID, m.Requests[3].RetryOf)
				require.Nil(t, m.Requests[3].Issue)
			}
			require.Equal(t, 1, m.Current.UserInteractions)
			require.Equal(t, 5, m.Current.ToolExecutions)
			require.Equal(t, 5, m.Current.ToolPairs)
			require.Len(t, m.Tools, 5)
			require.NotNil(t, m.Current.PendingPairs)
			require.Zero(t, *m.Current.PendingPairs)
			// Each completed tool batch is one assistant history row, including
			// in the same turn. Neither individual calls nor retries add rows.
			require.Len(t, m.Current.Requirements.Checks, 2)
			history := m.Current.Requirements.Checks[0]
			require.Equal(t, "history_assistant_messages", history.Name)
			require.Equal(t, tc.turns-1, history.Actual)
			require.Equal(t, "met", m.Current.Requirements.Status)
		})
	}
}
