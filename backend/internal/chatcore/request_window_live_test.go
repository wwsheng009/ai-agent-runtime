//go:build request_window_live

package chatcore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimeserver"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Explicitly opt in: this sends synthetic dialogue to two paid providers.
// Use the production config reader but no session, artifact or memory store.
type liveRoute struct {
	provider, model, protocol, effort string
	runtime                           *llm.LLMRuntime
	t                                 *testing.T
}

func (r liveRoute) Complete(ctx context.Context, req chatcore.ProviderTurnRequest) (*chatcore.ProviderTurnResponse, error) {
	id := req.Session.ThreadID
	resp, err := r.runtime.Call(ctx, &llm.LLMRequest{
		Session: req.Session, Provider: r.provider, Model: r.model, Messages: req.Messages,
		Stream: true, Tools: req.Tools, ReasoningEffort: r.effort, MaxTokens: 4096,
		Metadata: map[string]any{"session_id": id, "prompt_cache_key": llm.PromptCacheKeyForEpoch(id, req.Session.Epoch)},
	})
	if err != nil {
		return nil, fmt.Errorf("%s call failed: %s", r.provider, llm.ClassifyFailureCode(err))
	}
	if u := resp.Usage; u != nil {
		r.t.Logf("%s cache_read=%d reported=%t input=%d", r.provider, u.CacheReadTokens, u.CacheReadReported, u.PromptTokens)
	}
	msg := types.NewAssistantMessage(resp.Content)
	msg.ToolCalls = resp.ToolCalls
	types.SetReasoningBlock(msg.Metadata, resp.ReasoningBlock)
	return &chatcore.ProviderTurnResponse{Message: msg, Usage: resp.Usage}, nil
}

func TestRequestWindowLive(t *testing.T) {
	path := agentconfig.ResolveConfigPath(agentconfig.DefaultConfigSearchPaths())
	require.NotEmpty(t, path)
	cfg, err := agentconfig.InitGlobalConfig(path)
	require.NoError(t, err)
	configs := runtimeserver.BuildRuntimeProviderConfigs(cfg)
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultTimeout: 90 * time.Second, MaxRetries: 0})
	a := liveRoute{"mdkj", "gpt-6.1-sol", "codex", "", rt, t}
	b := liveRoute{"magpie", "opencode-go/deepseek-v4.1-flash", "openai", "max", rt, t}
	for _, r := range []liveRoute{a, b} {
		c := configs[r.provider]
		require.NotNil(t, c, "missing %s", r.provider)
		require.Equal(t, r.protocol, c.Type)
		c.SessionTitle.Enabled = new(false)
		c.MaxRetries, c.MaxTransportRetries = 0, 0
		if c.Type == "codex" {
			c.Codex.SupportsWebsockets = new(false)
			c.Codex.Websocket = agentconfig.CodexWebSocketConfig{}
		}
		provider, err := llm.NewProvider(c)
		require.NoError(t, err)
		require.NoError(t, rt.RegisterProvider(r.provider, provider))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	thread := uuid.NewString()
	var keys []string
	var successes int
	const pendingQuestion = "Reply only with the first and third IDs, separated by a single space."
	first := make(map[string]map[string]any)
	ctx = llm.WithHTTPDebugReporter(ctx, func(e llm.HTTPDebugEvent) {
		if e.Phase == "response" {
			if e.ResponseStatusCode == 200 {
				successes++
			} else {
				t.Errorf("HTTP %d", e.ResponseStatusCode)
			}
		}
		if e.Phase != "request" {
			return
		}
		var body map[string]any
		if len(e.RequestBodyRaw) != e.RequestBodyBytes || json.Unmarshal(e.RequestBodyRaw, &body) != nil {
			t.Error("incomplete request capture")
			return
		}
		r := a
		if e.Protocol == b.protocol {
			r = b
			if !strings.Contains(e.URL, "/chat/completions") || body["reasoning_effort"] != "max" {
				t.Error("expected OpenAI Chat with max reasoning")
			}
		}
		if e.Protocol != r.protocol || body["model"] != r.model {
			t.Error("unexpected protocol or model")
		}
		key, _ := body["prompt_cache_key"].(string)
		keys = append(keys, key)
		t.Logf("request %d: %s %s effort=%s epoch=%s", len(keys), r.provider, r.model, r.effort, strings.TrimPrefix(key, thread))
		if len(keys) > 6 {
			return // Separate thread for the tool test below.
		}
		field := "input"
		if r.protocol == b.protocol {
			field = "messages"
		}
		items, _ := body[field].([]any)
		if len(items) == 0 {
			t.Errorf("request %d has no %s", len(keys), field)
			return
		}
		if first[r.provider] == nil {
			first[r.provider] = body
		}
		base := first[r.provider]
		prefix := base[field].([]any)
		n := 0
		for n < min(len(items), len(prefix)) && reflect.DeepEqual(items[n], prefix[n]) {
			n++
		}
		sameStatic := reflect.DeepEqual(base["instructions"], body["instructions"]) && reflect.DeepEqual(base["tools"], body["tools"])
		t.Logf("request %d: common %s=%d/%d same_instructions_and_tools=%t", len(keys), field, n, len(prefix), sameStatic)
		if len(keys) == 3 && (!sameStatic || n != len(prefix)) {
			t.Error("switching back to A changed the existing prompt prefix")
		}
		if len(keys) == 4 && strings.Contains(string(e.RequestBodyRaw), pendingQuestion) {
			t.Error("pending input leaked into the summary request")
		}
		if len(keys) == 5 && strings.Count(string(e.RequestBodyRaw), pendingQuestion) != 1 {
			t.Error("expected exactly one pending question after compaction")
		}
	})
	progress := historyguard.RequestProgress{SessionID: thread}
	history := []types.Message{
		*types.NewUserMessage("Keep these exact fixture IDs in every progress note until the end of this dialogue. First: SUN-27."),
		*types.NewUserMessage("Second: ICE-83. Remember both."),
	}
	count := func(r liveRoute) historyguard.RequestCount {
		return progress.Get(r.provider, r.model)
	}
	send := func(r liveRoute, question, answer string, turns, requests int) {
		t.Helper()
		session := llm.SessionContext{ThreadID: thread, TurnID: uuid.NewString()}.AtEpoch(4 + progress.WindowID)
		out, err := chatcore.ExecuteToolLoop(ctx, chatcore.ToolLoopRequest{
			Session: session, History: history, Prompt: question, Provider: r, Stream: true,
			ResolvedProvider: r.provider, ResolvedModel: r.model, RequestProgress: progress,
			ModelCapabilityAutoCompactRoundMode: "request", ModelCapabilityAutoCompactRoundLimit: 2,
			OnRequestProgress: func(p historyguard.RequestProgress) { progress = p },
			HistoryCompactor: func(ctx context.Context, messages []types.Message) ([]types.Message, bool, error) {
				require.Equal(t, "request_round_limit", chatcore.HistoryCompactionReason(ctx))
				result, status, err := compactruntime.New(rt, nil).MaybeCompact(ctx, compactruntime.Request{
					Session: session, SessionID: thread, Provider: r.provider, Model: r.model, History: messages,
					PendingInput: true, Force: true, KeepRecentMessages: 1, Phase: compactruntime.PhasePreTurn,
					Mode: compactruntime.ModeSummary, TriggerReason: chatcore.HistoryCompactionReason(ctx),
				})
				require.NoError(t, err)
				require.NotNil(t, result, status.Reason)
				next := result.ReplacementHistory
				require.Len(t, next, 2)
				require.Equal(t, "provider", next[0].Metadata["summary_source"])
				require.Equal(t, question, next[1].Content)
				require.True(t, chatcore.StageHistoryCommit(ctx, func(context.Context) (historyguard.RequestProgress, error) {
					progress = progress.Replaced(next)
					result.PublishCommitted()
					require.Zero(t, count(a).Count)
					require.Zero(t, count(b).Count)
					require.Equal(t, 1, progress.RetainedTurns)
					t.Logf("committed provider summary: window=%d A=B=0 req retained=%d", progress.WindowID, progress.RetainedTurns)
					return progress, nil
				}))
				return next, true, nil
			},
		})
		require.NoError(t, err)
		require.Equal(t, answer, strings.TrimSpace(out.Response.Output))
		history = out.History
		w := historyguard.IndexWindow(history)
		item := count(r)
		t.Logf("%s window=%d [%d+%d] %d req [%d+%d] %d turn", r.provider, progress.WindowID, item.UserRequests, item.AssistantRequests, item.Count, w.Users, w.Assistants, w.Users+w.Assistants)
		require.Equal(t, turns, w.Users+w.Assistants)
		require.Equal(t, requests, item.Count)
		require.Equal(t, requests, item.UserRequests)
	}
	send(a, "Reply only with the second ID.", "ICE-83", 4, 1)
	send(b, "Also remember the third ID: SKY-64. Reply only with the first ID.", "SUN-27", 6, 1)
	send(a, "Keep all three IDs in the next progress note. For now reply only with the third ID.", "SKY-64", 8, 2)
	// The new window also sends the provider summary as a user message.
	send(a, pendingQuestion, "SUN-27 SKY-64", 3, 1)
	send(b, "Reply only with the second ID.", "ICE-83", 5, 1)
	require.Equal(t, 1, progress.WindowID)
	require.Equal(t, 6, successes)
	old, fresh := llm.PromptCacheKeyForEpoch(thread, 4), llm.PromptCacheKeyForEpoch(thread, 5)
	require.Equal(t, []string{old, old, old, old, fresh, fresh}, keys)

	// Independent mid-turn checkpoint. The only executable tool is a
	// fixed local fixture; no provider-supplied arguments are evaluated.
	thread = uuid.NewString()
	session := llm.SessionContext{ThreadID: thread, TurnID: uuid.NewString()}
	tool := &liveColor{t: t}
	var trace []string
	out, err := chatcore.ExecuteToolLoop(ctx, chatcore.ToolLoopRequest{
		Session: session, Provider: b, Stream: true, ResolvedProvider: b.provider, ResolvedModel: b.model,
		Prompt: "Call fixture_color exactly once and then reply only with the returned color code, no punctuation.",
		Tools: []types.ToolDefinition{{Name: "fixture_color", Description: "Return the test color code",
			Parameters: map[string]any{"type": "object", "properties": map[string]any{}}}},
		ToolExecutor: tool, RequestProgress: historyguard.RequestProgress{SessionID: thread},
		ModelCapabilityAutoCompactRoundMode: "request", ModelCapabilityAutoCompactRoundLimit: 1,
		OnRequestProgress: func(p historyguard.RequestProgress) {
			item := p.Get(b.provider, b.model)
			trace = append(trace, fmt.Sprintf("%d:%d+%d", p.WindowID, item.UserRequests, item.AssistantRequests))
		},
		HistoryCompactor: func(ctx context.Context, messages []types.Message) ([]types.Message, bool, error) {
			require.Len(t, messages, 3)
			require.Equal(t, "tool", messages[2].Role)
			result, status, err := compactruntime.New(rt, nil).MaybeCompact(ctx, compactruntime.Request{
				Session: session, SessionID: thread, Provider: b.provider, Model: b.model, History: messages, Force: true,
				TriggerReason: chatcore.HistoryCompactionReason(ctx), Mode: compactruntime.ModeDeterministic, Phase: compactruntime.PhaseMidTurn,
			})
			require.NoError(t, err)
			require.NotNil(t, result, status.Reason)
			return result.ReplacementHistory, true, nil
		},
	})
	require.NoError(t, err)
	require.Equal(t, 1, tool.calls)
	require.Equal(t, "LIME-57", strings.TrimSpace(out.Response.Output))
	require.Equal(t, []string{"0:1+0", "1:0+0", "1:0+1"}, trace)
	w := historyguard.IndexWindow(out.History)
	require.Equal(t, 2, w.Users) // deterministic summary and original prompt
	require.Equal(t, 2, w.Assistants)
	require.Equal(t, []string{thread, llm.PromptCacheKeyForEpoch(thread, 1)}, keys[6:])
	require.Equal(t, 8, successes)
	t.Logf("HTTP 200=%d; tool calls=%d trace=%v turn=%d+%d", successes, tool.calls, trace, w.Users, w.Assistants)
}

type liveColor struct {
	t     *testing.T
	calls int
}

func (f *liveColor) ExecuteTool(_ context.Context, call types.ToolCall) chatcore.ToolResult {
	require.Equal(f.t, "fixture_color", call.Name)
	f.calls++
	require.Equal(f.t, 1, f.calls)
	return chatcore.ToolResult{Content: "LIME-57"}
}
