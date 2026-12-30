package agent

import (
	"context"
	"errors"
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
	cfg := &Config{Name: "test", Provider: p, Model: m, DefaultMaxTokens: 256}
	cfg.UserContext.Environment = "workspace prefix"
	a := NewAgentWithLLM(cfg, &MockSequenceMCPManager{output: "evidence"}, runtime)
	session := &testContextHistorySession{testHistorySession: newTestHistorySession("progress")}
	bus := events.NewBus()
	a.SetEventBus(bus)
	var started, finished, updates []events.Event
	bus.Subscribe("context.window.updated", func(event events.Event) { updates = append(updates, event) })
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
	require.Len(t, provider.requests, len(started))
	require.NotEmpty(t, updates)
	require.Equal(t, 2, updates[0].Payload["window_users"])
	require.Equal(t, 3, updates[len(updates)-1].Payload["window_users"])
	require.Equal(t, 4, updates[len(updates)-1].Payload["window_assistants"])
	users, assistants := 0, 0
	for i := range started {
		// The prefix counts once in every request view, but is never a
		// submitted input that could turn a tool continuation into a user req.
		var inputs []string
		for _, msg := range provider.requests[i].Messages {
			if msg.Role == "user" {
				inputs = append(inputs, msg.Content)
			}
		}
		require.Len(t, inputs, []int{2, 2, 3, 3}[i])
		require.Equal(t, "workspace prefix", inputs[0])
		require.Equal(t, len(inputs), started[i].Payload["window_users"])
		require.Equal(t, i, started[i].Payload["window_assistants"])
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
		require.Equal(t, i, started[i].Payload["window_revision"])
		require.Equal(t, i+1, finished[i].Payload["window_revision"])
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
	bus := events.NewBus()
	a.SetEventBus(bus)
	var started, finished events.Event
	bus.Subscribe("llm.request.started", func(e events.Event) { started = e })
	bus.Subscribe("llm.request.finished", func(e events.Event) { finished = e })
	var checkpoints []events.Event
	for _, kind := range []string{"context.mid_turn_compact.completed", "context.pre_turn_compact.completed"} {
		bus.Subscribe(kind, func(e events.Event) { checkpoints = append(checkpoints, e) })
	}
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
		require.True(t, item.HasBreakdown())
		require.Len(t, checkpoints, generation)
		if generation > 0 {
			checkpoint := checkpoints[generation-1].Payload
			// The summary is sent as a user input but is not newly retained dialogue.
			require.Equal(t, checkpoint["retained_turns"].(int)+1, checkpoint["window_users"].(int)+checkpoint["window_assistants"].(int))
			for _, e := range []events.Event{checkpoints[generation-1], started, finished} {
				require.Equal(t, generation, e.Payload["compact_request_generation"])
				require.Equal(t, generation, e.Payload["window_id"])
			}
		}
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

func TestRequestProgressFailedPromptRecoveredOnContinue(t *testing.T) {
	const p, m = "test-provider", "test-model"
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: p, DefaultModel: m, MaxRetries: 0})
	provider := &RetrySequenceLLMProvider{name: p, errs: []error{errors.New("HTTP 400: invalid request")}}
	require.NoError(t, rt.RegisterProvider(p, provider))
	a := NewAgentWithLLM(&Config{Name: "test", Provider: p, Model: m, DefaultMaxTokens: 256}, nil, rt)
	session := &testContextHistorySession{testHistorySession: newTestHistorySession("progress")}
	snapshot := func() historyguard.RequestProgress {
		raw, _ := session.GetContext(historyguard.RequestProgressKey)
		return historyguard.DecodeRequestProgress(session.id, raw)
	}
	_, err := NewReActLoop(a, rt, &LoopReActConfig{}).RunWithSession(t.Context(), "retry me", session)
	require.Error(t, err)
	row := session.GetMessages()[0]
	require.True(t, snapshot().Inputs.Pending(row))
	require.Zero(t, snapshot().Get(p, m).Count)
	for i := range 2 {
		_, err := NewReActLoop(a, rt, &LoopReActConfig{}).ContinueWithSession(t.Context(), session)
		require.NoError(t, err)
		require.True(t, snapshot().Inputs[types.MessageID(row)])
		require.Equal(t, 1, snapshot().Get(p, m).UserRequests)
		require.Equal(t, i, snapshot().Get(p, m).AssistantRequests)
		require.Equal(t, 1, historyguard.IndexWindow(session.GetMessages()).Users)
	}
}

func TestRequestProgressLiveBatchAtToolBoundary(t *testing.T) {
	const p, m = "test-provider", "test-model"
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: p, DefaultModel: m})
	provider := &SequenceLLMProvider{name: p, defaultModel: m,
		responses: []*llm.LLMResponse{
			{Model: m, ToolCalls: []types.ToolCall{{ID: "read-1", Name: "read_logs", Args: map[string]any{"path": "test.log"}}}},
			{Model: m, Content: "done"},
		}}
	require.NoError(t, rt.RegisterProvider(p, provider))
	a := NewAgentWithLLM(&Config{Name: "test", Provider: p, Model: m, DefaultMaxTokens: 256},
		&MockSequenceMCPManager{output: "ok"}, rt)
	session := &testContextHistorySession{testHistorySession: newTestHistorySession("progress")}
	injected := false
	loop := NewReActLoop(a, rt, &LoopReActConfig{EnableToolCalls: true, LiveUserInputSource: func() LiveUserInputBatch {
		if len(provider.requests) != 1 || injected {
			return LiveUserInputBatch{}
		}
		injected = true
		return LiveUserInputBatch{Inputs: []string{"same", "same"}}
	}})
	_, err := loop.RunWithSession(t.Context(), "read", session)
	require.NoError(t, err)
	require.True(t, injected)
	raw, _ := session.GetContext(historyguard.RequestProgressKey)
	progress := historyguard.DecodeRequestProgress(session.id, raw)
	require.Equal(t, 2, progress.Get(p, m).UserRequests)
	require.Zero(t, progress.Get(p, m).AssistantRequests)
	require.Len(t, progress.Inputs, 3)
	for _, consumed := range progress.Inputs {
		require.True(t, consumed)
	}
	require.Equal(t, 3, historyguard.IndexWindow(session.GetMessages()).Users)
}
