package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type receiptLoopWaitController struct {
	toolbroker.AgentSessionController
	flow toolbroker.AgentWaitFlow
}

func (c receiptLoopWaitController) Wait(ctx context.Context, args toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
	return c.flow.Run(ctx, args)
}

func TestChildWaitReceiptLoopAcknowledgesOnlyCommittedCurrentResult(t *testing.T) {
	for _, mode := range []string{"committed", "write_failed", "append_during_write"} {
		t.Run(mode, func(t *testing.T) {
			store, fixture, bus, _ := newChildResultReadFixture(t, mode, string(subagentbatch.BatchCompleted))
			runtime := fixture.agent.llmRuntime
			provider := &routingRecordingProvider{script: []*llm.LLMResponse{
				{Model: "test-model", FinishReason: "tool_calls", ToolCalls: []types.ToolCall{
					{ID: "receipt-loop-wait", Name: toolbroker.ToolSubagentWait, Type: "function", Args: map[string]interface{}{}},
				}},
				{Model: "test-model", FinishReason: "stop", Content: "review finished"},
			}}
			require.NoError(t, runtime.RegisterProvider("test-provider", provider))
			const body = "complete child output at the real history boundary"
			materialized := false
			fixture.agent.SetToolBroker(&ToolBroker{AgentSessions: receiptLoopWaitController{flow: toolbroker.AgentWaitFlow{
				Ledger: func(context.Context) ([]toolbroker.AgentWaitObligation, []string, bool, string) {
					return receiptReadRow(), nil, false, "sess-read|turn-read"
				},
				Wait: func(context.Context, toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
					t.Fatal("a settled cohort must not open another wait window")
					return nil, nil
				},
				TerminalRead: func(context.Context, toolbroker.AgentWaitObligation) ([]toolbroker.AgentStatusResult, error) {
					materialized = true
					return []toolbroker.AgentStatusResult{{ID: "child-read", Exists: true, Status: "completed", Output: body}}, nil
				},
			}}})
			loop := NewReActLoop(fixture.agent, runtime, &LoopReActConfig{
				MaxSteps: 3, EnableToolCalls: true, Provider: "test-provider", Model: "test-model",
			})
			ctx := WithEpisodeID(WithTurnID(context.Background(), "turn-read"), "ep-read")
			committed, acked, writes := false, false, 0
			bus.Subscribe("tool_loop.child_results_received", func(event events.Event) {
				if event.Payload["results_consumed"] == true {
					require.True(t, committed, "even the real observer must run after history commit")
					acked = true
				}
			})
			_, err := loop.run(ctx, "read and review the child result", loopRunOptions{
				SessionID: "sess-read", IncludePrompt: true,
				PersistHistory: func(messages []types.Message) error {
					for _, message := range messages {
						if message.Role != "tool" || message.ToolCallID != "receipt-loop-wait" || !strings.Contains(message.Content, body) {
							continue
						}
						writes++
						if committed {
							return nil // a later final-answer write may repeat the history
						}
						record, found, readErr := store.GetTurnSuspension(ctx, "sess-read", "turn-read")
						require.NoError(t, readErr)
						require.True(t, found)
						require.False(t, record.ResultsConsumed, "not during tool execution, rendering, or the write callback")
						require.False(t, acked)
						if mode == "write_failed" {
							return errors.New("parent history commit failed")
						}
						if mode == "append_during_write" {
							require.True(t, record.AppendObligation("batch-new"))
							require.NoError(t, store.ParkTurnSuspension(ctx, record))
						}
						committed = true
						break
					}
					return nil
				},
			})
			if mode == "write_failed" {
				require.ErrorContains(t, err, "parent history commit failed")
			} else {
				require.NoError(t, err)
			}
			require.True(t, materialized, "exercise the native terminal wait materializer")
			require.Positive(t, writes, "the actual result must reach the real persistence callback")
			record, found, err := store.(subagentbatch.TurnStateStore).GetTurn(ctx, "sess-read", "turn-read")
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, mode == "committed", record.ResultsConsumed)
			require.Equal(t, mode == "committed", acked)
			require.Zero(t, record.Attempt, "a user turn, including a failed write, must not spend automatic resume attempts")
		})
	}
}
