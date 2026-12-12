package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestChildResultsReceiptRequiresDurableCommit(t *testing.T) {
	store, loop, _, _ := newChildResultReadFixture(t, "durable-commit", string(subagentbatch.BatchCompleted))
	result := nativeChildWaitResult(t, loop, "sess-read", receiptReadRow(), "succeeded")
	results := []toolExecutionResult{result}
	payloads := toolResultsToPayloads(results, "")
	builder := NewMessageBuilder(nil)
	builder.AppendToolResults([]types.ToolCall{result.Call}, DurableToolResultPayloads(payloads))

	commitErr := errors.New("durable transcript write failed")
	loop.config.CommitDurableTranscript = func(context.Context, []types.Message) error { return commitErr }
	err := loop.persistToolResultsWithReceipts(context.Background(), "trace", "sess-read", builder, 0,
		func([]types.Message) error { return nil }, results, payloads)
	require.ErrorIs(t, err, commitErr, "durable commit failure must fail closed")
	record, found, err := store.GetTurnSuspension(context.Background(), "sess-read", "turn-read")
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, record.ResultsConsumed, "a failed durable commit must not open the consumption CAS")
}

func TestChildResultsReceiptCallsDurableCommit(t *testing.T) {
	_, loop, _, _ := newChildResultReadFixture(t, "durable-commit-called", string(subagentbatch.BatchCompleted))
	result := nativeChildWaitResult(t, loop, "sess-read", receiptReadRow(), "succeeded")
	results := []toolExecutionResult{result}
	payloads := toolResultsToPayloads(results, "")
	builder := NewMessageBuilder(nil)
	builder.AppendToolResults([]types.ToolCall{result.Call}, DurableToolResultPayloads(payloads))

	called := 0
	loop.config.CommitDurableTranscript = func(_ context.Context, messages []types.Message) error {
		called++
		require.NotEmpty(t, messages)
		return nil
	}
	require.NoError(t, loop.persistToolResultsWithReceipts(context.Background(), "trace", "sess-read", builder, 0,
		func([]types.Message) error { return nil }, results, payloads))
	require.Equal(t, 1, called)
}
