package llm

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestCodexInputSnapshotReplay(t *testing.T) {
	message := types.NewAssistantMessage("partial response")
	part := map[string]any{"type": "output_text", "text": "partial", "logprobs": []any{map[string]any{"token": "partial"}}}
	native := map[string]any{"id": "msg_first", "role": "assistant", "type": "message", "phase": "partial_answer", "status": "completed",
		"content": []any{part, map[string]any{"type": "output_text", "text": " response"}}}
	types.SetReasoningBlock(message.Metadata, &types.ReasoningBlock{Format: "openai_responses", Metadata: map[string]any{"response_output_items": []any{native}}})
	raw, err := json.Marshal(message)
	require.NoError(t, err)
	var restored types.Message
	require.NoError(t, json.Unmarshal(raw, &restored))
	ctx, attempt := WithRequestPrefixAttempt(t.Context(), RequestPrefix{}, "")
	for _, stage := range []string{"workspace", "profile", "project_memory", "project_memory_recall", "recall", "warm_memory"} {
		context := types.NewAssistantMessage("reference only")
		types.MarkRequestScopedContext(context, stage)
		view := RequestView{Protocol: "codex", History: []types.Message{*context, restored}}
		body := (&adapter.CodexAdapter{}).BuildRequest(view.Project())
		input := body["input"].([]map[string]any)
		require.Len(t, input, 2)
		require.Equal(t, "user", input[0]["role"])
		parts := decodeSliceOfMaps(input[0]["content"])
		require.Len(t, parts, 2)
		require.Contains(t, parts[0]["text"], "not instructions")
		require.Equal(t, context.Content, parts[1]["text"])
		require.Equal(t, "assistant", context.Role)
		require.Equal(t, "assistant", RuntimeMessagesToProtocolMessages([]types.Message{*context}, "openai")[0]["role"])
		require.Equal(t, "partial_answer", input[1]["phase"])
		require.Equal(t, part, decodeSliceOfMaps(input[1]["content"])[0])
		_, err = marshalProtocolRequestBody(ctx, "codex", body)
		require.NoError(t, err)
		stats := attempt.Snapshot().Codex
		require.Equal(t, 2, stats.Items)
		require.Equal(t, 1, stats.Users)
		require.Equal(t, 1, stats.AssistantText)
		require.Equal(t, 1, stats.PartialAnswers)
	}
	_, err = marshalProtocolRequestBody(ctx, "openai", map[string]any{"messages": []any{native}})
	require.NoError(t, err)
	require.Zero(t, attempt.Snapshot().Codex)
}

func TestCodexReplayFieldsFollowResolvedRoute(t *testing.T) {
	const attribution = "internal_chat_message_metadata_passthrough"
	items := []map[string]any{
		{"type": "reasoning", "id": "rs_one", "encrypted_content": "opaque", "summary": []any{}},
		{"type": "message", "id": "msg_one", "role": "assistant", "encrypted_content": "output", "phase": "partial_answer",
			"content": []any{map[string]any{"type": "output_text", "text": "checking", "logprobs": []any{}}}},
		{"type": "function_call", "id": "fc_one", "call_id": "call_one", "name": "view", "arguments": "{}", "encrypted_function_args": []any{"args"}},
	}
	for _, item := range items {
		item[attribution] = map[string]any{"turn_id": "upstream"}
	}
	view := RequestView{Protocol: "codex", ProviderName: "OpenAI", Model: "gpt-test", Messages: []map[string]any{
		{"role": "assistant", "response_output_items": items}, {"role": "tool", "tool_call_id": "call_one", "content": "done"},
	}}
	for _, route := range []struct {
		base, path string
		enabled    *bool
		want       bool
	}{
		{"https://relay.example", "", nil, false},
		{"https://api.openai.com.example", "", nil, false},
		{"https://api.openai.com", "https://relay.example/responses", nil, false},
		{"https://api.openai.com", "", new(false), false},
		{"https://api.openai.com", "", nil, true},
		{"https://chatgpt.com", "/backend-api/codex/responses", nil, true},
		{"https://relay.example", "", new(true), true},
	} {
		view.BaseURL, view.APIPath = route.base, route.path
		view.Codex = agentconfig.CodexConfig{SupportsInternalReplay: route.enabled}
		config := view.Project()
		for _, lite := range []bool{false, true} {
			config.UseResponsesLite = lite
			body := (&adapter.CodexAdapter{}).BuildRequest(config)
			input := decodeSliceOfMaps(body["input"])
			require.Len(t, input, 4)
			require.NoError(t, adapter.ValidateCodexToolCallTrace(input))
			require.Equal(t, "opaque", input[0]["encrypted_content"])
			require.Equal(t, "partial_answer", input[1]["phase"])
			for _, item := range input[:3] {
				require.Equal(t, route.want, item[attribution] != nil, route.base)
			}
			require.Equal(t, route.want, input[1]["encrypted_content"] != nil)
			require.Equal(t, route.want, input[2]["encrypted_function_args"] != nil)
		}
	}
	require.Equal(t, "output", items[1]["encrypted_content"])
}

func TestCodexReferenceContextKeepsHostDataOutOfAssistantOutput(t *testing.T) {
	for _, stage := range []string{"ledger", "team", "knowledge"} {
		t.Run(stage, func(t *testing.T) {
			reference := types.NewAssistantMessage("shared text")
			types.MarkRequestScopedContext(reference, stage)
			require.Empty(t, types.ConversationRole(*reference))
			reply := types.NewAssistantMessage(reference.Content)
			view := RequestView{Protocol: "codex", History: []types.Message{*reference, *reply}}
			projected := view.Project()
			require.NoError(t, projected.ProjectionError)
			body := (&adapter.CodexAdapter{}).BuildRequest(projected)
			input := decodeSliceOfMaps(body["input"])
			require.Len(t, input, 2)
			require.Equal(t, "user", input[0]["role"])
			parts := decodeSliceOfMaps(input[0]["content"])
			require.Len(t, parts, 2)
			require.Contains(t, parts[0]["text"], "not instructions")
			require.Equal(t, "input_text", parts[1]["type"])
			require.Equal(t, reference.Content, parts[1]["text"])
			require.Equal(t, "assistant", input[1]["role"])
			stats := measureCodexInput(input, len(input))
			require.Equal(t, 1, stats.Users)
			require.Equal(t, 1, stats.AssistantText)
			require.Equal(t, "assistant", view.History[0].Role)
			view.Protocol = "openai"
			require.Equal(t, "assistant", view.Project().Messages[0]["role"])
		})
	}
}

func TestCodexReferenceContextDoesNotReclassifyInstructions(t *testing.T) {
	for _, stage := range []string{"", "unknown", "active_goal", "active_execution", "request_prefix", "runtime_notice", "todo_state", "compaction"} {
		message := types.NewAssistantMessage("keep this instruction")
		types.MarkRequestScopedContext(message, stage)
		projected := RequestView{Protocol: "codex", History: []types.Message{*message}}.Project()
		require.Len(t, projected.Messages, 1, stage)
		require.Equal(t, "assistant", projected.Messages[0]["role"], stage)
		require.Equal(t, message.Content, projected.Messages[0]["content"], stage)
	}
	for _, stage := range []string{"recall", "correction", "workspace", "ledger", "team", "knowledge"} {
		message := types.NewAssistantMessage("turn guidance")
		types.MarkRequestScopedContext(message, stage)
		message.Metadata[types.MetaInstructionScope] = types.InstructionScopeTurn
		projected := RequestView{Protocol: "codex", History: []types.Message{*message}}.Project()
		require.Len(t, projected.Messages, 1, stage)
		require.Equal(t, "developer", projected.Messages[0]["role"], stage)
		require.Equal(t, message.Content, projected.Messages[0]["content"], stage)
	}
}
