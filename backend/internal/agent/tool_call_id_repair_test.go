package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func testResponseOutputItems(raw interface{}) []map[string]interface{} {
	switch items := raw.(type) {
	case []map[string]interface{}:
		return items
	case []interface{}:
		out := make([]map[string]interface{}, 0, len(items))
		for _, rawItem := range items {
			if item := asStringInterfaceMap(rawItem); item != nil {
				out = append(out, item)
			}
		}
		return out
	default:
		return nil
	}
}

func testResponseOutputCallIDs(raw interface{}) []string {
	items := testResponseOutputItems(raw)
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, strings.TrimSpace(stringValue(item["call_id"])))
	}
	return ids
}

func testReasoningOutputItemsFromMessage(metadata types.Metadata) interface{} {
	reasoningDetails := asStringInterfaceMap(metadata[reasoningDetailsMetadataKey])
	if len(reasoningDetails) == 0 {
		return nil
	}
	reasoningMetadata := asStringInterfaceMap(reasoningDetails["metadata"])
	if len(reasoningMetadata) == 0 {
		return nil
	}
	return reasoningMetadata[responseOutputItemsMetadataKey]
}

func TestRepairDuplicateActionToolCallIDsRewritesHistoryCollision(t *testing.T) {
	history := NewMessageBuilder(nil)
	history.Add(types.Message{
		Role: "assistant",
		ToolCalls: []types.ToolCall{{
			ID:       "exec-dup",
			Type:     "custom_tool_call",
			Name:     "apply_patch",
			RawInput: "*** Begin Patch\n*** End Patch",
		}},
	})
	history.Add(*types.NewToolMessage("exec-dup", "applied"))

	// The compacted prompt view may no longer contain the earlier call; the
	// durable builder still does, so collision detection must scan both.
	compactedPrompt := NewMessageBuilder(nil)

	newResponseItem := map[string]interface{}{
		"type":    "custom_tool_call",
		"id":      "ctc_new",
		"call_id": "exec-dup",
		"name":    "apply_patch",
		"input":   "*** Begin Patch\n*** End Patch",
	}
	action := &AgentAction{
		Content: "retry patch",
		ToolCalls: []types.ToolCall{{
			ID:       "exec-dup",
			Type:     "custom_tool_call",
			Name:     "apply_patch",
			RawInput: "*** Begin Patch\n*** End Patch",
		}},
		Reasoning: &types.ReasoningBlock{
			Format:     "openai_responses",
			Visibility: types.ReasoningVisibilityOpaque,
			Metadata: map[string]interface{}{
				responseOutputItemsMetadataKey: []map[string]interface{}{newResponseItem},
			},
		},
		MessageMetadata: types.Metadata{
			reasoningDetailsMetadataKey: map[string]interface{}{
				"format": "openai_responses",
				"metadata": map[string]interface{}{
					responseOutputItemsMetadataKey: []map[string]interface{}{newResponseItem},
				},
			},
		},
	}

	repairs := repairDuplicateActionToolCallIDs(action, history, compactedPrompt, "turn_dup", 39)
	require.Len(t, repairs, 1)
	require.Equal(t, "history", repairs[0].Scope)
	require.Equal(t, "exec-dup", repairs[0].OldID)
	require.NotEmpty(t, repairs[0].NewID)
	require.NotEqual(t, "exec-dup", repairs[0].NewID)
	require.Equal(t, repairs[0].NewID, action.ToolCalls[0].ID)

	require.Equal(t, []string{repairs[0].NewID}, testResponseOutputCallIDs(action.Reasoning.Metadata[responseOutputItemsMetadataKey]))
	require.Equal(t, []string{repairs[0].NewID}, testResponseOutputCallIDs(testReasoningOutputItemsFromMessage(action.MessageMetadata)))

	// The same turn/step collision must repair deterministically.
	replayAction := &AgentAction{
		Content: "retry patch",
		ToolCalls: []types.ToolCall{{
			ID:       "exec-dup",
			Type:     "custom_tool_call",
			Name:     "apply_patch",
			RawInput: "*** Begin Patch\n*** End Patch",
		}},
		Reasoning: &types.ReasoningBlock{
			Metadata: map[string]interface{}{
				responseOutputItemsMetadataKey: []map[string]interface{}{newResponseItem},
			},
		},
	}
	replayRepairs := repairDuplicateActionToolCallIDs(replayAction, history, compactedPrompt, "turn_dup", 39)
	require.Len(t, replayRepairs, 1)
	require.Equal(t, repairs[0].NewID, replayRepairs[0].NewID)
}

func TestRepairDuplicateActionToolCallIDsRewritesSameResponseCollision(t *testing.T) {
	action := &AgentAction{
		Content: "two identical ids in one response",
		ToolCalls: []types.ToolCall{
			{ID: "exec-same", Type: "custom_tool_call", Name: "apply_patch", RawInput: "patch-a"},
			{ID: "exec-same", Type: "custom_tool_call", Name: "apply_patch", RawInput: "patch-b"},
		},
		MessageMetadata: types.Metadata{
			responseOutputItemsMetadataKey: []interface{}{
				map[string]interface{}{"type": "custom_tool_call", "call_id": "exec-same", "name": "apply_patch", "input": "patch-a"},
				map[string]interface{}{"type": "custom_tool_call", "call_id": "exec-same", "name": "apply_patch", "input": "patch-b"},
			},
		},
	}

	repairs := repairDuplicateActionToolCallIDs(action, nil, nil, "turn_same_response", 2)
	require.Len(t, repairs, 1)
	require.Equal(t, "same_response", repairs[0].Scope)
	require.Equal(t, "exec-same", action.ToolCalls[0].ID)
	require.Equal(t, repairs[0].NewID, action.ToolCalls[1].ID)
	require.NotEqual(t, action.ToolCalls[0].ID, action.ToolCalls[1].ID)
	require.Equal(t,
		[]string{"exec-same", repairs[0].NewID},
		testResponseOutputCallIDs(action.MessageMetadata[responseOutputItemsMetadataKey]),
	)
}

func TestRepairDuplicateActionToolCallIDsDetectsMetadataOnlyHistoryID(t *testing.T) {
	prompt := NewMessageBuilder(nil)
	prompt.Add(types.Message{
		Role: "assistant",
		Metadata: types.Metadata{
			reasoningDetailsMetadataKey: map[string]interface{}{
				"metadata": map[string]interface{}{
					responseOutputItemsMetadataKey: []interface{}{
						map[string]interface{}{"type": "custom_tool_call", "call_id": "exec-meta-only", "name": "apply_patch"},
					},
				},
			},
		},
	})
	action := &AgentAction{
		ToolCalls: []types.ToolCall{{ID: "exec-meta-only", Type: "custom_tool_call", Name: "apply_patch"}},
	}

	repairs := repairDuplicateActionToolCallIDs(action, nil, prompt, "turn_meta", 3)
	require.Len(t, repairs, 1)
	require.Equal(t, "history", repairs[0].Scope)
	require.Equal(t, repairs[0].NewID, action.ToolCalls[0].ID)
}

func TestRepairDuplicateActionToolCallIDsLeavesUniqueIDsUntouched(t *testing.T) {
	action := &AgentAction{
		ToolCalls: []types.ToolCall{{ID: "call_unique", Name: "write_file"}},
	}
	repairs := repairDuplicateActionToolCallIDs(action, nil, nil, "turn_unique", 1)
	require.Empty(t, repairs)
	require.Equal(t, "call_unique", action.ToolCalls[0].ID)
}

func TestReActLoop_RepairsProviderReusedToolCallIDBeforeExecution(t *testing.T) {
	llmRuntime := llm.NewLLMRuntime(nil)
	provider := &SequenceLLMProvider{
		name: "test-provider",
		responses: []*llm.LLMResponse{
			{
				Content: "first write", Model: "test-model",
				ToolCalls: []types.ToolCall{{ID: "exec-reused", Type: "function", Name: "write_file", Args: map[string]interface{}{"path": "a.txt", "content": "one"}}},
				Metadata: map[string]interface{}{
					reasoningDetailsMetadataKey: map[string]interface{}{
						"format": "openai_responses",
						"metadata": map[string]interface{}{
							responseOutputItemsMetadataKey: []map[string]interface{}{{
								"type": "function_call", "id": "fc_first", "call_id": "exec-reused",
								"name": "write_file", "arguments": `{"path":"a.txt","content":"one"}`,
							}},
						},
					},
				},
			},
			{
				Content: "retry write", Model: "test-model",
				ToolCalls: []types.ToolCall{{ID: "exec-reused", Type: "function", Name: "write_file", Args: map[string]interface{}{"path": "a.txt", "content": "one"}}},
				Metadata: map[string]interface{}{
					reasoningDetailsMetadataKey: map[string]interface{}{
						"format": "openai_responses",
						"metadata": map[string]interface{}{
							responseOutputItemsMetadataKey: []map[string]interface{}{{
								"type": "function_call", "id": "fc_second", "call_id": "exec-reused",
								"name": "write_file", "arguments": `{"path":"a.txt","content":"one"}`,
							}},
						},
					},
				},
			},
			{Content: "done", Model: "test-model"},
		},
	}
	require.NoError(t, llmRuntime.RegisterProvider("test-provider", provider))

	agent := NewAgentWithLLM(&Config{
		Name: "repair-agent", Provider: "test-provider", Model: "test-model", MaxSteps: 5,
	}, &MockMCPManager{}, llmRuntime)
	loop := NewReActLoop(agent, llmRuntime, &LoopReActConfig{MaxSteps: 5, EnableToolCalls: true})
	session := newTestHistorySession("session-repaired-call-id")

	result, err := loop.RunWithSession(context.Background(), "do it", session)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, "done", result.Output)
	require.Len(t, provider.requests, 3)

	seen := map[string]struct{}{}
	for _, message := range session.GetMessages() {
		for _, call := range message.ToolCalls {
			require.NotEmpty(t, call.ID)
			_, duplicate := seen[call.ID]
			require.False(t, duplicate, "tool call id %q must be unique in session history", call.ID)
			seen[call.ID] = struct{}{}
			items := testResponseOutputItems(testReasoningOutputItemsFromMessage(message.Metadata))
			if len(items) > 0 {
				require.Equal(t, call.ID, items[0]["call_id"])
			}
		}
		if message.Role == "tool" && message.ToolCallID != "" {
			_, exists := seen[message.ToolCallID]
			require.True(t, exists, "tool result %q must match a recorded call id", message.ToolCallID)
		}
	}
	require.Len(t, seen, 2, "both executions must remain in history under distinct call ids")
}
