package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func validateInterruptedTrace(rows []types.Message) error {
	return (&adapter.CodexAdapter{}).ValidateRequest(adapter.RequestConfig{
		Messages: llm.RuntimeMessagesToProtocolMessages(rows, "codex"),
	})
}

func interruptedBatchHistory() []types.Message {
	b := NewMessageBuilderWithIdentity(nil, NewBuilderIdentity("turn_old"))
	b.Add(*types.NewUserMessage("inspect"))
	b.AppendAssistantAction("checking", []types.ToolCall{
		{ID: "a", Type: "function", Name: "shell"},
		{ID: "b", Type: "function", Name: "view"},
		{ID: "c", Type: "function", Name: "grep"},
	}, nil, nil)
	next := types.NewUserMessage("continue")
	NewBuilderIdentity("turn_next").GrantMessage(next)
	return append(b.Messages(), *next)
}

func TestInterruptedToolHistoryPreservesPartialResultsAndOrder(t *testing.T) {
	rows := interruptedBatchHistory()
	real := types.NewToolMessage("b", "already completed")
	NewBuilderIdentity("turn_old").GrantMessage(real)
	history := append(rows[:2:2], *real, rows[2])
	repaired := interruptedToolPromptHistory(history, "")
	require.NoError(t, validateInterruptedTrace(repaired))
	require.Len(t, repaired, 6)
	require.Equal(t, history[:3], repaired[:3])
	require.Equal(t, "a", repaired[3].ToolCallID)
	require.Equal(t, "c", repaired[4].ToolCallID)
	require.Equal(t, history[3], repaired[5])
	require.Equal(t, repaired, interruptedToolPromptHistory(repaired, ""))
	require.Equal(t, repaired[:5], interruptedToolPromptHistory(history[:3], "turn_next"))
}

func TestInterruptedToolHistoryLeavesOpenAndAmbiguousBatchesAlone(t *testing.T) {
	for name, change := range map[string]func([]types.Message) []types.Message{
		"pending": func(h []types.Message) []types.Message { return h[:2] },
		"same turn": func(h []types.Message) []types.Message {
			h[2].Metadata.Set(types.MetadataKeyTurnID, "turn_old")
			return h
		},
		"missing turn": func(h []types.Message) []types.Message {
			delete(h[2].Metadata, types.MetadataKeyTurnID)
			return h
		},
		"duplicate call": func(h []types.Message) []types.Message {
			h[1].ToolCalls[0].ID = "b"
			return h
		},
		"missing id": func(h []types.Message) []types.Message {
			h[1].ToolCalls[0].ID = ""
			return h
		},
		"another assistant": func(h []types.Message) []types.Message {
			h[2].Role = "assistant"
			return h
		},
		"late result": func(h []types.Message) []types.Message {
			return append(h, *types.NewToolMessage("a", "late"))
		},
		"wrong result": func(h []types.Message) []types.Message {
			wrong := types.NewToolMessage("other", "unrelated")
			NewBuilderIdentity("turn_old").GrantMessage(wrong)
			return append(h[:2:2], *wrong, h[2])
		},
		"wrong result turn": func(h []types.Message) []types.Message {
			wrong := types.NewToolMessage("a", "unrelated")
			NewBuilderIdentity("turn_next").GrantMessage(wrong)
			return append(h[:2:2], *wrong, h[2])
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := change(interruptedBatchHistory())
			want := cloneTestMessages(h)
			require.Equal(t, want, interruptedToolPromptHistory(h, ""))
		})
	}
}

func TestInterruptedToolHistoryResumesWithoutRewritingTranscript(t *testing.T) {
	history := interruptedBatchHistory()
	require.ErrorContains(t, validateInterruptedTrace(history), "tool_output_missing")
	provider := &SequenceLLMProvider{name: "resume-test"}
	runtime := llm.NewLLMRuntime(nil)
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	parent := NewAgentWithLLM(&Config{Name: "test", Provider: provider.Name(), Model: "test-model"}, nil, runtime)
	session := newTestHistorySession("resume")
	session.ReplaceHistory(history)
	_, err := NewReActLoop(parent, runtime, DefaultLoopReActConfig()).RunWithSession(t.Context(), "continue", session)
	require.NoError(t, err)
	require.Len(t, provider.requests, 1)
	input := provider.requests[0].Messages
	require.NoError(t, validateInterruptedTrace(input))
	var outputs []string
	for _, m := range input {
		if m.Role == "tool" {
			outputs = append(outputs, m.ToolCallID)
			require.Equal(t, "turn_old", types.TurnID(m))
			require.Contains(t, m.Content, "unknown")
			require.True(t, m.Metadata.GetBool("missing", false))
		}
	}
	require.Equal(t, []string{"a", "b", "c"}, outputs)
	require.Equal(t, history, session.GetMessages()[:len(history)])
}

type cancelBatchManager struct {
	RecoveringMCPManager
	cancel context.CancelFunc
}

func (m *cancelBatchManager) CallTool(_ interface{}, _, _ string, _ map[string]interface{}) (interface{}, error) {
	m.calls++
	if m.calls == 1 {
		return "first result", nil
	}
	m.cancel()
	return nil, context.Canceled
}

func TestInterruptedSerialBatchStopsDispatchAndKeepsResults(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	mgr := &cancelBatchManager{cancel: cancel}
	calls := []types.ToolCall{
		{ID: "one", Name: "write_file", Args: map[string]interface{}{"path": "one"}},
		{ID: "two", Name: "write_file", Args: map[string]interface{}{"path": "two"}},
		{ID: "three", Name: "write_file", Args: map[string]interface{}{"path": "three"}},
	}
	provider := &SequenceLLMProvider{name: "serial-test", responses: []*llm.LLMResponse{{Model: "test-model", ToolCalls: calls}}}
	runtime := llm.NewLLMRuntime(nil)
	require.NoError(t, runtime.RegisterProvider(provider.Name(), provider))
	parent := NewAgentWithLLM(&Config{Name: "test", Provider: provider.Name(), Model: "test-model"}, mgr, runtime)
	session := newTestHistorySession("cancel")
	loop := NewReActLoop(parent, runtime, &LoopReActConfig{EnableToolCalls: true, MaxSteps: 3})
	_, err := loop.RunWithSession(ctx, "run", session)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 2, mgr.calls)
	require.Len(t, provider.requests, 1)
	rows := session.GetMessages()
	require.NoError(t, validateInterruptedTrace(rows))
	require.GreaterOrEqual(t, len(rows), 4)
	results := rows[len(rows)-3:]
	for i, m := range results {
		require.Equal(t, calls[i].ID, m.ToolCallID)
	}
	require.Contains(t, results[0].Content, "first result")
	require.Contains(t, results[1].Content, "context canceled")
	require.Contains(t, results[2].Content, "not started")
	require.False(t, results[2].Metadata.GetBool("ok", true))
}
