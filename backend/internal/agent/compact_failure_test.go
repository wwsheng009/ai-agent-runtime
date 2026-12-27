package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type rejectingSummaryProvider struct {
	SequenceLLMProvider
	windowError bool
}

func (p *rejectingSummaryProvider) Call(ctx context.Context, req *llm.LLMRequest) (*llm.LLMResponse, error) {
	if p.windowError {
		p.requests = append(p.requests, cloneLLMRequest(req))
		return nil, errors.New("HTTP 400: Your input exceeds the context window of this model")
	}
	return p.SequenceLLMProvider.Call(ctx, req)
}

func (p *rejectingSummaryProvider) Stream(_ context.Context, req *llm.LLMRequest) (<-chan llm.StreamChunk, error) {
	p.requests = append(p.requests, cloneLLMRequest(req))
	return nil, errors.New(`HTTP 400: {"error":{"code":"invalid_request_error","message":"本站不支持上下文压缩，请直接新开一个会话继续"}}`)
}

func TestReActLoop_CompactDenialStopsAndReportsResolvedMode(t *testing.T) {
	for _, tc := range []struct {
		event, phase, trigger string
		recovery              bool
	}{
		{"context.mid_turn_compact.failed", compactruntime.PhaseMidTurn, "context_limit", false},
		{"session_compact_failed", compactruntime.PhasePreTurn, "provider_context_window_recovery", true},
	} {
		t.Run(tc.event, func(t *testing.T) {
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "test", DefaultModel: "m", MaxRetries: 3})
			provider := &rejectingSummaryProvider{windowError: tc.recovery, SequenceLLMProvider: SequenceLLMProvider{
				name: "test", defaultModel: "m",
				modelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
					"m": {MaxContextTokens: 10000, AutoCompactTokenLimit: 2500, AutoCompactMode: "summary", SupportsRemoteCompact: new(false)},
				},
				responses: []*llm.LLMResponse{{
					Content: "Inspect the log.", Model: "m",
					ToolCalls: []types.ToolCall{{ID: "call-1", Name: "read_logs", Args: map[string]any{"path": "app.log"}}},
				}},
			}}
			require.NoError(t, rt.RegisterProvider("test", provider))
			a := NewAgentWithLLM(&Config{Name: "agent", Provider: "test", Model: "m", DefaultMaxTokens: 256},
				&MockSequenceMCPManager{output: strings.Repeat("verified tool evidence line\n", 500)}, rt)
			bus := runtimeevents.NewBus()
			var failures []runtimeevents.Event
			bus.Subscribe(tc.event, func(e runtimeevents.Event) { failures = append(failures, e) })
			a.SetEventBus(bus)
			session := newTestHistorySession("denied")
			session.messages = []types.Message{*types.NewUserMessage("initial request"), *types.NewAssistantMessage("progress")}
			loop := NewReActLoop(a, rt, &LoopReActConfig{MaxSteps: 3, EnableToolCalls: true})
			result, err := loop.RunWithSession(context.Background(), "continue", session)
			require.True(t, llm.IsHistoryRejection(err), "err=%v", err)
			require.NotNil(t, result.Failure)
			require.Equal(t, "UPSTREAM_COMPACTION_DENIED", result.Failure.ErrorCode)
			require.Len(t, provider.requests, 2, "one model step and one summary, no replay")
			require.Equal(t, "summary", provider.requests[1].Metadata["compact_mode"])
			require.Len(t, failures, 1)
			payload := failures[0].Payload
			require.Equal(t, "auto", payload["requested_mode"])
			require.Equal(t, "summary", payload["mode"])
			require.Equal(t, tc.phase, payload["phase"])
			require.Equal(t, tc.trigger, payload["trigger_reason"])
			require.Equal(t, "upstream_compaction_denied", payload["reason"])
			require.Equal(t, result.Failure.ErrorCode, payload["error_code"])
			require.Equal(t, false, payload["retryable"])
			require.Contains(t, joinedMessageContents(session.GetMessages()), "initial request")
			for _, msg := range session.GetMessages() {
				require.NotEqual(t, "compaction", msg.Metadata.GetString("context_stage", ""))
			}
		})
	}
}
