package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestRequestProgressEventsIncludeToolContinuationInTurnMode(t *testing.T) {
	const p, m = "provider", "route/model"
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: p, DefaultModel: m})
	provider := &SequenceLLMProvider{
		name: p, defaultModel: m,
		modelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			m: {AutoCompactRoundLimit: 80},
		},
		responses: []*llm.LLMResponse{
			{Model: m, ToolCalls: []types.ToolCall{
				{ID: "read-1", Name: "read_logs", Args: map[string]any{"path": "test.log"}},
			}},
			{Model: m, Content: "Done."},
			{Model: m, Content: "Second answer."},
			{Model: m, Content: "Resumed."},
		},
	}
	require.NoError(t, runtime.RegisterProvider(p, provider))
	a := NewAgentWithLLM(&Config{Name: "test", Provider: p, Model: m, DefaultMaxTokens: 256},
		&MockSequenceMCPManager{output: "evidence"}, runtime)
	session := &testContextHistorySession{testHistorySession: newTestHistorySession("progress")}
	bus := events.NewBus()
	a.SetEventBus(bus)
	var started, finished []events.Event
	bus.Subscribe("llm.request.started", func(event events.Event) { started = append(started, event) })
	bus.Subscribe("llm.request.finished", func(event events.Event) { finished = append(finished, event) })
	loop := NewReActLoop(a, runtime, &LoopReActConfig{EnableToolCalls: true})
	// The actor writes the user message before entering the loop.
	session.ReplaceHistory([]types.Message{*types.NewUserMessage("Read the logs")})
	_, err := loop.RunWithSession(context.Background(), "Read the logs", session)
	require.NoError(t, err)
	_, err = loop.RunWithSession(context.Background(), "Second question", session)
	require.NoError(t, err)
	_, err = loop.ContinueWithSession(context.Background(), session)
	require.NoError(t, err)
	require.Len(t, started, 4)
	require.Len(t, finished, 4)
	users, assistants := 0, 0
	for i := range started {
		source := []string{"user", "assistant", "user", "assistant"}[i]
		require.Equal(t, source, started[i].Payload["compact_request_source"])
		require.Equal(t, users, started[i].Payload["compact_user_requests"])
		require.Equal(t, assistants, started[i].Payload["compact_assistant_requests"])
		if source == "user" {
			users++
		} else {
			assistants++
		}
		require.Equal(t, users, finished[i].Payload["compact_user_requests"])
		require.Equal(t, assistants, finished[i].Payload["compact_assistant_requests"])
		require.NotEmpty(t, started[i].Payload["llm_request_id"])
		require.Equal(t, started[i].Payload["llm_request_id"], finished[i].Payload["llm_request_id"])
		require.Equal(t, i+1, started[i].Payload["compact_request_number"])
		require.Equal(t, i+1, finished[i].Payload["compact_request_count"])
		require.Equal(t, 0, started[i].Payload["compact_request_generation"])
		require.Equal(t, 0, finished[i].Payload["compact_request_generation"])
	}
}
