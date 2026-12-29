package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func legacyQuestionHistory() []types.Message {
	b := NewMessageBuilderWithIdentity(nil, NewBuilderIdentity("turn_question"))
	snapshot := types.NewAssistantMessage("memory")
	snapshot.Metadata.Set("context_stage", "warm_memory")
	snapshot.Metadata.Set("context_snapshot", true)
	calls := []types.ToolCall{{ID: "call_question", Type: "function", Name: toolbroker.ToolAskUserQuestion,
		Args: map[string]interface{}{"prompt": "Confirm?"}}}
	b.Add(*snapshot)
	b.AppendAssistantAction("", calls, nil, nil)
	b.Add(*snapshot)
	b.AppendAssistantAction("", calls, &types.ReasoningBlock{
		Provider: "test-codex", Format: "openai_responses",
		Metadata: map[string]interface{}{
			"response_output_items": []interface{}{map[string]interface{}{
				"type": "function_call", "call_id": calls[0].ID, "name": calls[0].Name,
				"id": "fc_provider_original", "status": "completed", "arguments": `{"prompt":"Confirm?"}`,
			}},
		},
	}, nil)
	b.AppendToolResults(calls, []ToolResultPayload{{ToolCallID: "call_question", Content: "yes"}})
	return b.Messages()
}

func TestLegacyPendingQuestionIsRemovedOnlyFromModelView(t *testing.T) {
	validate := func(messages []types.Message) error {
		return (&adapter.CodexAdapter{}).ValidateRequest(adapter.RequestConfig{
			Messages: llm.RuntimeMessagesToProtocolMessages(messages, "codex", "test-codex"),
		})
	}
	history := legacyQuestionHistory()
	require.ErrorContains(t, validate(history), "duplicate tool call_id")
	provider := &SequenceLLMProvider{name: "question-test"}
	runtime := llm.NewLLMRuntime(nil)
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	parent := NewAgentWithLLM(&Config{Name: "test", Provider: provider.Name(), Model: "test-model"}, nil, runtime)
	session := newTestHistorySession("resume")
	session.ReplaceHistory(history)
	_, err := NewReActLoop(parent, runtime, DefaultLoopReActConfig()).RunWithSession(t.Context(), "continue", session)
	require.NoError(t, err)
	require.Len(t, provider.requests, 1)
	input := provider.requests[0].Messages
	require.NoError(t, validate(input))
	var ids []string
	for _, message := range input {
		if types.TurnID(message) == "turn_question" {
			ids = append(ids, types.MessageID(message))
		}
	}
	require.Equal(t, []string{types.MessageID(history[0]), types.MessageID(history[3]), types.MessageID(history[4])}, ids)
	require.Equal(t, history, session.GetMessages()[:len(history)])
}

func TestLegacyPendingQuestionLeavesAmbiguousTracesIntact(t *testing.T) {
	for name, mutate := range map[string]func([]types.Message) []types.Message{
		"other turn": func(ms []types.Message) []types.Message {
			ms[1].Metadata.Set(types.MetadataKeyTurnID, "other")
			return ms
		},
		"different arguments": func(ms []types.Message) []types.Message {
			ms[1].ToolCalls[0].Args = map[string]interface{}{"prompt": "Other?"}
			return ms
		},
		"substantive assistant": func(ms []types.Message) []types.Message {
			ms[1].Content = "Keep this."
			return ms
		},
		"different snapshot": func(ms []types.Message) []types.Message {
			ms[2].Content = "updated"
			return ms
		},
		"no answer":   func(ms []types.Message) []types.Message { return ms[:4] },
		"two answers": func(ms []types.Message) []types.Message { return append(ms, ms[4]) },
	} {
		t.Run(name, func(t *testing.T) {
			history := mutate(legacyQuestionHistory())
			require.Equal(t, history, pendingQuestionPromptHistory(history))
		})
	}
}
