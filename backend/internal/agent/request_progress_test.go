package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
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

func TestRequestProgressReActResumeAndMidTurn(t *testing.T) {
	const p, m = "test-provider", "test-model"
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: p, DefaultModel: m})
	provider := &SequenceLLMProvider{
		name: p, defaultModel: m,
		modelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
			m: {AutoCompactRoundMode: "request", AutoCompactRoundLimit: 2},
		},
		responses: []*llm.LLMResponse{
			{Content: "First answer.", Model: m},
			{Content: "Inspect the logs.", Model: m, ToolCalls: []types.ToolCall{
				{ID: "read-1", Name: "read_logs", Args: map[string]any{"path": "test.log"}},
			}},
			{Content: "Checkpoint: inspected the log.", Model: m},
			{Content: "Second answer.", Model: m},
			{Content: "Third answer.", Model: m},
			{Content: "Checkpoint: ready to continue.", Model: m},
			{Content: "Fourth answer.", Model: m},
		},
	}
	require.NoError(t, runtime.RegisterProvider(p, provider))
	a := NewAgentWithLLM(&Config{Name: "test", Provider: p, Model: m, DefaultMaxTokens: 256},
		&MockSequenceMCPManager{output: "evidence"}, runtime)
	session := &testContextHistorySession{testHistorySession: newTestHistorySession("progress")}
	run := func(prompt, want string, users, assistants, generation int) {
		t.Helper()
		// A new loop must recover counters from the session, not loop state.
		loop := NewReActLoop(a, runtime, &LoopReActConfig{EnableToolCalls: true})
		result, err := loop.RunWithSession(context.Background(), prompt, session)
		require.NoError(t, err)
		require.Equal(t, want, result.Output)
		raw, ok := session.GetContext(historyguard.RequestProgressKey)
		require.True(t, ok)
		item := historyguard.DecodeRequestProgress(session.id, raw).Get(p, m)
		require.Equal(t, users+assistants, item.Count)
		require.Equal(t, users, item.UserRequests)
		require.Equal(t, assistants, item.AssistantRequests)
		require.Equal(t, generation, item.Generation)
	}
	run("First question", "First answer.", 1, 0, 0)
	run("Investigate the failure", "Second answer.", 0, 1, 1)
	run("Continue", "Third answer.", 1, 1, 1)
	run("Finish", "Fourth answer.", 1, 0, 2)
	require.Len(t, provider.requests, 7)
	for i, req := range provider.requests {
		isSummary := req.Metadata["compact_mode"] == compactruntime.ModeSummary
		require.Equal(t, i == 2 || i == 5, isSummary, "provider call %d", i)
	}
	require.Contains(t, joinedMessageContents(provider.requests[3].Messages), "inspected the log")
	require.Contains(t, joinedMessageContents(provider.requests[6].Messages), "Finish")
}
