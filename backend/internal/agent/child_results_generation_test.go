package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestChildWaitReceiptCapturesRefreshedSettlement(t *testing.T) {
	for _, mode := range []string{"append", "followup"} {
		t.Run(mode, func(t *testing.T) {
			store, loop, _, _ := newChildResultReadFixture(t, mode, string(subagentbatch.BatchCompleted))
			ctx := loop.withChildResultsReceiptSource(context.Background(), "sess-read", toolbroker.ToolSubagentWait)
			rows := receiptReadRow()
			waited := false
			loads := 0
			flow := toolbroker.AgentWaitFlow{
				Ledger: func(context.Context) ([]toolbroker.AgentWaitObligation, []string, bool, string) {
					snapshot := append([]toolbroker.AgentWaitObligation(nil), rows...)
					for i := range snapshot {
						snapshot[i].Terminal = waited
					}
					return snapshot, nil, !waited, "sess-read|turn-read"
				},
				Wait: func(ctx context.Context, _ toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
					record, _, err := store.GetTurnSuspension(ctx, "sess-read", "turn-read")
					require.NoError(t, err)
					if mode == "append" {
						require.True(t, record.AppendObligation("batch-next"))
						rows = append(rows, toolbroker.AgentWaitObligation{
							ObligationID: "batch-next", SubjectID: "batch-next", SubjectKind: "batch", Terminal: true})
					} else {
						require.True(t, record.MarkObligationReengaged("batch-read"))
					}
					require.NoError(t, store.ParkTurnSuspension(ctx, record))
					waited = true
					return &toolbroker.AgentWaitResult{}, nil
				},
				TerminalRead: func(_ context.Context, row toolbroker.AgentWaitObligation) ([]toolbroker.AgentStatusResult, error) {
					loads++
					return []toolbroker.AgentStatusResult{{ID: row.SubjectID, Exists: true,
						CurrentTaskStatus: "succeeded", Output: "new segment result for " + row.SubjectID}}, nil
				},
			}
			wait, err := flow.Run(ctx, toolbroker.WaitAgentArgs{})
			require.NoError(t, err)
			result := toolExecutionResult{Call: types.ToolCall{ID: "refreshed", Name: toolbroker.ToolSubagentWait}, Output: wait}
			result.childResultsReceipt = bindChildResultsReceipt(result)
			require.NotNil(t, result.childResultsReceipt)
			require.Equal(t, 1, result.childResultsReceipt.epoch, "pin the refreshed cohort, not the pre-wait epoch")
			require.Equal(t, len(rows), loads)
			persistChildWaitResult(t, loop, "sess-read", result)
			record, _, err := store.GetTurnSuspension(ctx, "sess-read", "turn-read")
			require.NoError(t, err)
			require.True(t, record.ResultsConsumed)
		})
	}
}

func TestChildWaitReceiptCannotUpgradeDuringMaterialization(t *testing.T) {
	for _, stage := range []string{"ledger", "result_load"} {
		t.Run(stage, func(t *testing.T) {
			store, loop, _, received := newChildResultReadFixture(t, stage, string(subagentbatch.BatchCompleted))
			ctx := loop.withChildResultsReceiptSource(context.Background(), "sess-read", toolbroker.ToolSubagentWait)
			reengage := func(ctx context.Context) {
				record, _, err := store.GetTurnSuspension(ctx, "sess-read", "turn-read")
				require.NoError(t, err)
				require.True(t, record.MarkObligationReengaged("batch-read"))
				require.NoError(t, store.ParkTurnSuspension(ctx, record))
			}
			flow := toolbroker.AgentWaitFlow{
				Ledger: func(ctx context.Context) ([]toolbroker.AgentWaitObligation, []string, bool, string) {
					if stage == "ledger" {
						reengage(ctx)
					}
					return receiptReadRow(), nil, false, "sess-read|turn-read"
				},
				Wait: func(context.Context, toolbroker.WaitAgentArgs) (*toolbroker.AgentWaitResult, error) {
					t.Fatal("terminal materialization must not open a wait window")
					return nil, nil
				},
				TerminalRead: func(ctx context.Context, _ toolbroker.AgentWaitObligation) ([]toolbroker.AgentStatusResult, error) {
					if stage == "result_load" {
						reengage(ctx)
					}
					return []toolbroker.AgentStatusResult{{ID: "batch-read", Exists: true,
						CurrentTaskStatus: "succeeded", Output: "old segment result"}}, nil
				},
			}
			wait, err := flow.Run(ctx, toolbroker.WaitAgentArgs{})
			require.NoError(t, err)
			result := toolExecutionResult{Call: types.ToolCall{ID: "old", Name: toolbroker.ToolSubagentWait}, Output: wait}
			result.childResultsReceipt = bindChildResultsReceipt(result)
			require.NotNil(t, result.childResultsReceipt)
			require.Zero(t, result.childResultsReceipt.epoch)
			persistChildWaitResult(t, loop, "sess-read", result)
			record, _, err := store.GetTurnSuspension(ctx, "sess-read", "turn-read")
			require.NoError(t, err)
			require.False(t, record.ResultsConsumed)
			require.Equal(t, "stale", received.Payload["results_consumption_status"])
		})
	}
}

func TestChildWaitReceiptObserverCannotAcknowledgeBeforePersistence(t *testing.T) {
	ctx := context.Background()
	store, loop, _, received := newChildResultReadFixture(t, "pre-persist", string(subagentbatch.BatchCompleted))
	result := nativeChildWaitResult(t, loop, "sess-read", receiptReadRow(), "succeeded")
	require.NotNil(t, result.childResultsReceipt)
	results := []toolExecutionResult{result}
	payloads := toolResultsToPayloads(results, "")
	assertUnconsumed := func() {
		require.NoError(t, loop.observeChildWaitResults(ctx, "trace", "sess-read", results, payloads))
		record, _, err := store.GetTurnSuspension(ctx, "sess-read", "turn-read")
		require.NoError(t, err)
		require.False(t, record.ResultsConsumed)
		require.Equal(t, "unavailable", received.Payload["results_consumption_status"])
	}
	assertUnconsumed()
	builder := NewMessageBuilder(nil)
	builder.AppendToolResults([]types.ToolCall{result.Call}, DurableToolResultPayloads(payloads))
	require.NoError(t, loop.persistToolResultsWithReceipts(ctx, "trace", "sess-read", builder, 0,
		func([]types.Message) error {
			assertUnconsumed() // even the write callback has not committed yet
			return nil
		}, results, payloads))
	record, _, err := store.GetTurnSuspension(ctx, "sess-read", "turn-read")
	require.NoError(t, err)
	require.True(t, record.ResultsConsumed)
	require.False(t, result.childResultsReceipt.persisted, "do not leak promotion to an uncommitted result copy")
}

type receiptNoRereadStore struct {
	subagentbatch.BatchStore
	reads   int
	blocked bool
}

func (s *receiptNoRereadStore) GetTurnSuspension(ctx context.Context, sessionID, turnID string) (*subagentbatch.TurnSuspension, bool, error) {
	s.reads++
	if s.blocked {
		return nil, false, errors.New("identity reread forbidden")
	}
	return s.BatchStore.GetTurnSuspension(ctx, sessionID, turnID)
}

func (s *receiptNoRereadStore) MarkTurnResultsConsumedIfMatch(ctx context.Context, sessionID, turnID, episodeID string, parkedAt time.Time, epoch int) (bool, error) {
	return s.BatchStore.(subagentbatch.TurnResultsConsumptionCASStore).
		MarkTurnResultsConsumedIfMatch(ctx, sessionID, turnID, episodeID, parkedAt, epoch)
}

func TestChildWaitReceiptACKNeverRereadsCurrentIdentity(t *testing.T) {
	store, loop, _, _ := newChildResultReadFixture(t, "no-reread", string(subagentbatch.BatchCompleted))
	guard := &receiptNoRereadStore{BatchStore: store}
	loop.agent.SetSubagentBatchCoordinator(NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: guard}))
	result := nativeChildWaitResult(t, loop, "sess-read", receiptReadRow(), "succeeded")
	require.NotNil(t, result.childResultsReceipt)
	require.Equal(t, 1, guard.reads, "read identity only while generating the native packet")
	guard.blocked = true
	persistChildWaitResult(t, loop, "sess-read", result)
	require.Equal(t, 1, guard.reads, "ACK must use captured identity directly")
	record, _, err := store.GetTurnSuspension(context.Background(), "sess-read", "turn-read")
	require.NoError(t, err)
	require.True(t, record.ResultsConsumed)
}
