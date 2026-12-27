package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestRecordMemoryReadIDsCollectsOnlySuccessfulReads(t *testing.T) {
	loop := &ReActLoop{}
	loop.recordMemoryReadIDs([]toolExecutionResult{
		{Call: types.ToolCall{Name: "memory_read", Args: map[string]interface{}{"id": "mem_2"}}},
		{Call: types.ToolCall{Name: "MEMORY_READ", Args: map[string]interface{}{"id": "mem_1"}}},
		{Call: types.ToolCall{Name: "memory_read", Args: map[string]interface{}{"id": "mem_denied"}}, Error: "denied"},
		{Call: types.ToolCall{Name: "memory_search", Args: map[string]interface{}{"query": "ignored"}}},
	})
	require.Equal(t, []string{"mem_1", "mem_2"}, loop.memoryReadIDsSnapshot())
	loop.resetMemoryReadIDs()
	require.Empty(t, loop.memoryReadIDsSnapshot())
}

func TestCoreContextIDIsNotAddedToOrdinaryMemoryIDs(t *testing.T) {
	metadata := map[string]interface{}{
		"project_core_id":      "core_reviewed",
		"project_memory_ids":   []string{"mem_record"},
		"memory_ids":           []interface{}{"mem_recall"},
		"project_core_version": int64(3),
	}
	require.Equal(t, []string{"core_reviewed"}, coreIDsFromContextMetadata(metadata))
	require.Equal(t, []string{"mem_record", "mem_recall"}, memoryIDsFromContextMetadata(metadata))
}

func TestContextMemoryIDsAccumulateAcrossSteps(t *testing.T) {
	loop := &ReActLoop{}
	messages := []types.Message{*types.NewUserMessage("mem_a")}
	for _, id := range []string{"a", "b", "omitted"} {
		msg := types.NewAssistantMessage("body " + id)
		msg.Metadata["context_stage"] = "project_memory"
		msg.Metadata["memory_version"] = 2
		msg.Metadata["memory_ids"] = []string{"mem_" + id}
		msg.Metadata["project_core_id"] = "core_" + id
		messages = append(messages, *msg)
	}
	require.Empty(t, loop.rememberSentBlocks(messages, nil))
	require.Empty(t, loop.sentMemoryBlocks)
	for range 20 {
		require.Equal(t, []string{"mem_a", "core_a"}, loop.rememberSentBlocks(messages, []bool{true, false, false}))
	}
	require.Equal(t, []string{"mem_b", "core_b"}, loop.rememberSentBlocks(messages, []bool{false, true, false}))
	require.Len(t, loop.sentMemoryBlocks, 2)
	require.NotContains(t, loop.sentMemoryBlocks, "body omitted")
}
