package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Install the lazy reader; the materializer pins the settlement, not the call.
func nativeChildWaitResult(t *testing.T, loop *ReActLoop, sessionID string, rows []toolbroker.AgentWaitObligation, status string) toolExecutionResult {
	return nativeChildWaitResultWithOutput(t, loop, sessionID, rows, status, "")
}

func nativeChildWaitResultWithOutput(t *testing.T, loop *ReActLoop, sessionID string, rows []toolbroker.AgentWaitObligation, status, body string) toolExecutionResult {
	t.Helper()
	ctx := loop.withChildResultsReceiptSource(context.Background(), sessionID, toolbroker.ToolSubagentWait)
	wait, err := toolbroker.BuildTerminalAgentWaitResult(ctx, nil, rows, nil,
		func(_ context.Context, row toolbroker.AgentWaitObligation) ([]toolbroker.AgentStatusResult, error) {
			text := body
			if text == "" {
				text = "result for " + row.SubjectID
			}
			return []toolbroker.AgentStatusResult{{ID: row.SubjectID, SessionID: row.SubjectID,
				Exists: true, CurrentTaskStatus: status, Output: text}}, nil
		})
	require.NoError(t, err)
	result := toolExecutionResult{Call: types.ToolCall{ID: "wait-results", Name: toolbroker.ToolSubagentWait}, Output: wait,
		Envelope: &output.Envelope{ToolName: toolbroker.ToolSubagentWait, ToolCallID: "wait-results", OK: true}}
	result.childResultsReceipt = bindChildResultsReceipt(result)
	return result
}

func persistChildWaitResult(t *testing.T, loop *ReActLoop, sessionID string, result toolExecutionResult) {
	t.Helper()
	results := []toolExecutionResult{result}
	payloads := toolResultsToPayloads(results, "")
	builder := NewMessageBuilder(nil)
	builder.AppendToolResults([]types.ToolCall{result.Call}, DurableToolResultPayloads(payloads))
	require.NoError(t, loop.persistToolResultsWithReceipts(context.Background(), "trace", sessionID, builder, 0,
		func(messages []types.Message) error {
			require.NotEmpty(t, messages)
			return nil
		}, results, payloads))
}

func receiptReadRow() []toolbroker.AgentWaitObligation {
	return []toolbroker.AgentWaitObligation{{ObligationID: "batch-read", SubjectID: "batch-read", SubjectKind: "batch", Terminal: true}}
}

func TestChildWaitReceiptRequiresNativeCompleteMaterialization(t *testing.T) {
	for _, mode := range []string{"native", "json_roundtrip", "missing_attestation", "empty_result", "partial_cohort"} {
		t.Run(mode, func(t *testing.T) {
			store, loop, _, _ := newChildResultReadFixture(t, mode, string(subagentbatch.BatchCompleted))
			if mode == "partial_cohort" {
				record, _, err := store.GetTurnSuspension(context.Background(), "sess-read", "turn-read")
				require.NoError(t, err)
				require.True(t, record.AppendObligation("batch-other"))
				require.NoError(t, store.ParkTurnSuspension(context.Background(), record))
			}
			result := nativeChildWaitResult(t, loop, "sess-read", receiptReadRow(), "succeeded")
			switch mode {
			case "json_roundtrip":
				encoded, err := json.Marshal(result.Output)
				require.NoError(t, err)
				var decoded toolbroker.AgentWaitResult
				require.NoError(t, json.Unmarshal(encoded, &decoded))
				result.Output = &decoded
				result.childResultsReceipt = bindChildResultsReceipt(result)
			case "missing_attestation":
				result.childResultsReceipt = nil
			case "empty_result":
				readCtx := loop.withChildResultsReceiptSource(context.Background(), "sess-read", result.Call.Name)
				wait, err := toolbroker.BuildTerminalAgentWaitResult(readCtx, nil, receiptReadRow(), nil,
					func(context.Context, toolbroker.AgentWaitObligation) ([]toolbroker.AgentStatusResult, error) {
						return []toolbroker.AgentStatusResult{{ID: "child", Exists: true, CurrentTaskStatus: "succeeded"}}, nil
					})
				require.NoError(t, err)
				result.Output = wait
				result.childResultsReceipt = bindChildResultsReceipt(result)
			}
			persistChildWaitResult(t, loop, "sess-read", result)
			record, found, err := store.GetTurnSuspension(context.Background(), "sess-read", "turn-read")
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, mode == "native", record.ResultsConsumed)
		})
	}
}

func TestChildWaitReceiptCannotAcknowledgeLaterSegment(t *testing.T) {
	for _, mode := range []string{"append", "followup", "episode", "repark"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			store, loop, _, received := newChildResultReadFixture(t, mode, string(subagentbatch.BatchCompleted))
			result := nativeChildWaitResult(t, loop, "sess-read", receiptReadRow(), "succeeded")
			require.NotNil(t, result.childResultsReceipt)
			record, found, err := store.GetTurnSuspension(ctx, "sess-read", "turn-read")
			require.NoError(t, err)
			require.True(t, found)
			if mode == "append" {
				require.True(t, record.AppendObligation("batch-next"))
			} else if mode == "followup" {
				require.True(t, record.MarkObligationReengaged("batch-read"))
			} else if mode == "episode" {
				record.EpisodeID = "next-episode"
			} else {
				record.ParkedAt = record.ParkedAt.Add(time.Second)
			}
			require.NoError(t, store.ParkTurnSuspension(ctx, record))
			persistChildWaitResult(t, loop, "sess-read", result)
			record, _, err = store.GetTurnSuspension(ctx, "sess-read", "turn-read")
			require.NoError(t, err)
			require.False(t, record.ResultsConsumed, "wait followed by new work cannot ACK the newer segment")
			require.Equal(t, "stale", received.Payload["results_consumption_status"])
		})
	}
}

func TestChildWaitReceiptRequiresPersistedFullBody(t *testing.T) {
	for _, mode := range []string{"success", "write_failed", "no_writer", "truncated", "summary", "not_in_builder",
		"large_output", "old_call_id", "old_body_only", "durable_filtered", "prompt_only"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			store, loop, _, _ := newChildResultReadFixture(t, mode, string(subagentbatch.BatchCompleted))
			result := nativeChildWaitResult(t, loop, "sess-read", receiptReadRow(), "succeeded")
			if mode == "large_output" {
				result = nativeChildWaitResultWithOutput(t, loop, "sess-read", receiptReadRow(), "succeeded",
					strings.Repeat("large result ", 10000))
				require.NotNil(t, result.childResultsReceipt, "history truncation must reject a real large receipt")
			}
			results := []toolExecutionResult{result}
			payloads := toolResultsToPayloads(results, "")
			if mode == "truncated" {
				payloads[0].Content = payloads[0].Content[:len(payloads[0].Content)/2]
			}
			if mode == "summary" {
				payloads[0].Content = "one child completed; read artifact for full output"
			}
			builder := NewMessageBuilder(nil)
			resultHistoryStart := 0
			if mode == "old_call_id" || mode == "old_body_only" {
				builder.Add(*types.NewToolMessage(result.Call.ID, result.childResultsReceipt.body))
				resultHistoryStart = len(builder.history)
				// The prompt still has the full body, but the current durable
				// message does not. An old same-ID message cannot fill the gap.
				if mode == "old_call_id" {
					builder.AppendToolResults([]types.ToolCall{result.Call}, []ToolResultPayload{
						{ToolCallID: result.Call.ID, Content: "summary only"},
					})
				}
			} else if mode == "durable_filtered" {
				message := types.NewToolMessage(result.Call.ID, "summary only\n\n"+
					FormatSystemReminder(ReminderKindRuntimeAdvisory, result.childResultsReceipt.body))
				message.Metadata[MetaSystemReminder] = true
				message.Metadata[MetaSystemReminderDurable] = false
				builder.Add(*message)
			} else if mode == "prompt_only" {
				payloads[0].Content = "summary only\n\n" +
					FormatSystemReminder(ReminderKindRuntimeAdvisory, result.childResultsReceipt.body)
				payloads[0].Metadata[MetaSystemReminder] = true
				payloads[0].Metadata[MetaSystemReminderDurable] = false
				builder.AppendToolResults([]types.ToolCall{result.Call}, DurableToolResultPayloads(payloads))
			} else if mode != "not_in_builder" {
				builder.AppendToolResults([]types.ToolCall{result.Call}, DurableToolResultPayloads(payloads))
			}
			persist := func(messages []types.Message) error {
				before, _, err := store.GetTurnSuspension(ctx, "sess-read", "turn-read")
				require.NoError(t, err)
				require.False(t, before.ResultsConsumed, "never ACK before the history callback succeeds")
				if mode == "write_failed" {
					return errors.New("history write failed")
				}
				return nil
			}
			if mode == "no_writer" {
				persist = nil
				if loop.config != nil {
					loop.config.CommitDurableTranscript = nil
				}
			}
			err := loop.persistToolResultsWithReceipts(ctx, "trace", "sess-read", builder, resultHistoryStart, persist, results, payloads)
			if mode == "write_failed" {
				require.ErrorContains(t, err, "history write failed")
			} else {
				require.NoError(t, err)
			}
			record, _, err := store.GetTurnSuspension(ctx, "sess-read", "turn-read")
			require.NoError(t, err)
			require.Equal(t, mode == "success", record.ResultsConsumed)
		})
	}
}

func TestChildWaitReceiptObservesAllResults(t *testing.T) {
	store, loop, _, _ := newChildResultReadFixture(t, "all-results", string(subagentbatch.BatchCompleted))
	valid := nativeChildWaitResult(t, loop, "sess-read", receiptReadRow(), "succeeded")
	invalid := valid
	invalid.Call.ID = "unattested-first"
	invalid.childResultsReceipt = nil
	results := []toolExecutionResult{invalid, valid}
	payloads := toolResultsToPayloads(results, "")
	builder := NewMessageBuilder(nil)
	builder.AppendToolResults([]types.ToolCall{invalid.Call, valid.Call}, DurableToolResultPayloads(payloads))
	require.NoError(t, loop.persistToolResultsWithReceipts(context.Background(), "trace", "sess-read", builder, 0,
		func([]types.Message) error { return nil }, results, payloads))
	record, _, err := store.GetTurnSuspension(context.Background(), "sess-read", "turn-read")
	require.NoError(t, err)
	require.True(t, record.ResultsConsumed, "an untrusted first wait must not hide a later complete native result")
}
