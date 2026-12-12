package agent

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func newChildResultReadFixture(t *testing.T, name, batchStatus string) (subagentbatch.BatchStore, *ReActLoop, *events.Bus, *events.Event) {
	t.Helper()
	ctx := context.Background()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), name+".db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	created, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         "batch-read",
		RootScopeID:     "sess-read",
		ParentSessionID: "sess-read",
		ParentTurnID:    "turn-read",
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchStatus(batchStatus),
		Version:         1,
	}, nil)
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-read",
		EpisodeID:     "ep-read",
		SessionID:     "sess-read",
		RootScopeID:   "sess-read",
		ObligationIDs: []string{"batch-read"},
	}))

	ag := NewAgentWithLLM(&Config{Name: "child-result-read"}, nil, llm.NewLLMRuntime(nil))
	ag.SetSubagentBatchCoordinator(NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store}))
	bus := events.NewBus()
	var received events.Event
	bus.Subscribe("tool_loop.child_results_received", func(event events.Event) { received = event })
	ag.SetEventBus(bus)
	loop := &ReActLoop{
		agent:     ag,
		turnID:    "turn-read",
		episodeID: "ep-read",
		config: &LoopReActConfig{
			CommitDurableTranscript: func(context.Context, []runtimetypes.Message) error { return nil },
		},
	}
	return store, loop, bus, &received
}

// Tool success or even a terminal lifecycle row is not a receipt for every
// result of a turn. Empty/progress/section/window reads must remain fail closed.
func TestChildResultReadsDoNotAcknowledgeWholeCohort(t *testing.T) {
	for _, tc := range []struct{ name, tool, body string }{
		{"empty_events", toolbroker.ToolSubagentEvents, `{"events":[]}`},
		{"progress", toolbroker.ToolSubagentEvents, `{"events":[{"type":"progress"}]}`},
		{"one_child", toolbroker.ToolSubagentEvents, `{"events":[{"type":"agent_completed","output":"one child"}]}`},
		{"usage", toolbroker.ToolSubagentInspectTask, `{"usage":{"tokens":42}}`},
		{"missing", toolbroker.ToolSubagentInspectTask, `{"source":"none","error_code":"no_result_recorded"}`},
		{"truncated", toolbroker.ToolSubagentInspectTask, `{"summary":"partial","truncated":true}`},
		{"read_result", toolbroker.ToolReadAgentResult, `{"output":"one child"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, loop, _, received := newChildResultReadFixture(t, tc.name, string(subagentbatch.BatchCompleted))
			result := toolExecutionResult{Call: runtimetypes.ToolCall{ID: tc.name, Name: tc.tool}, Output: tc.body}
			persistChildWaitResult(t, loop, "sess-read", result)
			record, found, err := store.GetTurnSuspension(ctx, "sess-read", "turn-read")
			require.NoError(t, err)
			require.True(t, found)
			require.False(t, record.ResultsConsumed)
			require.Nil(t, received.Payload, "a control-plane read must not emit a consumption receipt")
		})
	}
}
