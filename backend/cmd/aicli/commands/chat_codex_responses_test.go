package commands

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/bootstrap"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
	"gopkg.in/yaml.v3"
)

func responsesChat(server *llmtest.Responses, reuse bool) *ChatSession {
	enabled, incremental := true, false
	cfg := agentconfig.CodexConfig{IdentityMode: "full", SupportsWebsockets: &enabled, Websocket: agentconfig.CodexWebSocketConfig{Reuse: &reuse, Incremental: &incremental, Startup: "off"}}
	session := &ChatSession{ProviderName: "p", Model: "gpt-test", Adapter: &adapter.CodexAdapter{}, BaseURL: server.URL, HTTPClient: server.Client(), RuntimeSession: chat.NewSession("u"), Provider: agentconfig.Provider{Protocol: "codex", Codex: cfg}}
	session.RuntimeSession.ID = "thread"
	return session
}

type responsesToolCounter struct{ calls int }

func (tools *responsesToolCounter) ExecuteTool(ctx context.Context, call types.ToolCall) chatcore.ToolResult {
	tools.calls++
	return chatcore.ToolResult{Content: "ok"}
}

func TestSharedChatCodexFullReuse(test *testing.T) {
	checkSharedChatCodexReuse(test, false)
}

func TestSharedChatCodexIncrementalReuse(test *testing.T) {
	checkSharedChatCodexReuse(test, true)
}

func TestCodexLiteProviderLimitIsNotRequestBudget(t *testing.T) {
	t.Setenv(llm.EnvMaxOutputTokens, "")
	const providerName = "magpie_codex"
	const configYAML = `
providers:
  items:
    magpie_codex:
      enabled: true
      protocol: codex
      default_model: pirten/gpt-6.3-astra
      max_tokens_limit: 128000
      codex:
        supports_websockets: true
      model_capabilities:
        pirten/gpt-6.3-astra:
          reasoning_model: true
          prefer_websockets: true
          max_context_tokens: 256000
`
	for _, tc := range []struct {
		name        string
		direct      bool
		env         string
		supportsMax *bool
		wantSent    bool
	}{
		{name: "agent"},
		{name: "direct", direct: true},
		{name: "agent-explicit", env: "32000", wantSent: true},
		{name: "direct-explicit", direct: true, env: "32000", wantSent: true},
		{name: "agent-opt-in", supportsMax: new(true), wantSent: true},
		{name: "direct-opt-in", direct: true, supportsMax: new(true), wantSent: true},
		{name: "agent-disabled", env: "32000", supportsMax: new(false)},
		{name: "direct-disabled", direct: true, env: "32000", supportsMax: new(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(llm.EnvAICLIMaxOutputTokens, tc.env)
			server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
				if index == 1 {
					return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"warm","status":"completed","output":[]}}`)) == nil
				}
				return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(index)) == nil
			})
			var cfg agentconfig.Config
			require.NoError(t, yaml.Unmarshal([]byte(configYAML), &cfg))
			provider := cfg.Providers.Items[providerName]
			require.Equal(t, 128000, provider.GetMaxTokensLimit())
			provider.BaseURL = server.URL
			provider.SupportsMaxOutputTokens = tc.supportsMax
			cfg.Providers.Items[providerName] = provider
			s := responsesChat(server, true)
			defer s.codexResponses.Close()
			s.ProviderName, s.Provider, s.Model = providerName, provider, provider.DefaultModel
			s.Stream, s.ReasoningEffort = true, "xhigh"
			ctx := agent.WithTurnID(t.Context(), "turn")
			if !tc.direct {
				p, err := llm.NewProvider(buildSkillsProviderConfigs(&cfg)[providerName])
				require.NoError(t, err)
				r := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: providerName})
				defer r.Responses.Close()
				require.NoError(t, r.RegisterProvider(providerName, p))
				a := buildLocalChatAgent(s, &localChatRuntimeHost{Bootstrap: &bootstrap.Manager{}}, nil, "", "", "")
				require.Equal(t, 32000, a.GetConfig().DefaultMaxTokens)
				require.Equal(t, tc.env == "", a.GetConfig().InferredMaxTokens == 32000)
				loop := agent.NewReActLoop(a, r, buildLocalChatLoopConfig(nil, s))
				_, err = loop.RunWithSession(ctx, "check", s.RuntimeSession)
				require.NoError(t, err)
			} else {
				executor := &aicliProviderTurnExecutor{session: s}
				_, err := executor.Complete(ctx, chatcore.ProviderTurnRequest{
					Session: sharedRequestSession(ctx, s), Stream: true, Messages: llmtest.History(0),
				})
				require.NoError(t, err)
			}
			require.Equal(t, [3]int{1, 2, 0}, server.Counts())
			frames := server.Frames()
			require.Equal(t, false, frames[0].Body["generate"])
			require.Equal(t, "warm", frames[1].Body["previous_response_id"])
			require.Equal(t, map[string]any{"context": "all_turns", "effort": "xhigh"}, frames[1].Body["reasoning"])
			for i, frame := range frames {
				value, present := frame.Body["max_output_tokens"]
				require.Equal(t, tc.wantSent, present, "frame %d: max_output_tokens=%v", i, value)
				if present {
					require.Equal(t, float64(32000), value, "frame %d", i)
				}
			}
		})
	}
}

func TestSharedChatCodexWebSocketDefaults(t *testing.T) {
	server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
		if index == 1 {
			return conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"warm","status":"completed","output":[]}}`)) == nil
		}
		return llmtest.ToolThenText(conn, index-1)
	})
	session := responsesChat(server, true)
	defer session.codexResponses.Close()
	enabled := true
	session.Provider.Codex = agentconfig.CodexConfig{SupportsWebsockets: &enabled}
	ctx := agent.WithTurnID(t.Context(), "turn")
	tools := new(responsesToolCounter)
	_, err := chatcore.ExecuteToolLoop(ctx, chatcore.ToolLoopRequest{
		Session: sharedRequestSession(ctx, session), Stream: true, Prompt: "check",
		Provider: &aicliProviderTurnExecutor{session: session}, ToolExecutor: tools,
	})
	require.NoError(t, err)
	require.Equal(t, 1, tools.calls)
	require.Equal(t, [3]int{1, 3, 0}, server.Counts())
	frames := server.Frames()
	require.Equal(t, false, frames[0].Body["generate"])
	require.Empty(t, frames[0].Body["input"])
	require.Len(t, frames[1].Body["input"], 1)
	require.Equal(t, "first", frames[2].Body["previous_response_id"])
	require.Len(t, frames[2].Body["input"], 1)
}

func checkSharedChatCodexReuse(test *testing.T, incremental bool) {
	server := llmtest.NewResponses(test, llmtest.ToolThenText)
	session := responsesChat(server, true)
	session.Provider.Codex.Websocket.Incremental = &incremental
	defer session.codexResponses.Close()
	tools := new(responsesToolCounter)
	var history []types.Message
	for step, turn := range []string{"turn-a", "turn-b"} {
		if step == 1 {
			time.Sleep(30 * time.Millisecond)
		}
		ctx := agent.WithTurnID(test.Context(), turn)
		executor := &aicliProviderTurnExecutor{session: session}
		result, err := chatcore.ExecuteToolLoop(ctx, chatcore.ToolLoopRequest{Session: sharedRequestSession(ctx, session), Stream: true, Prompt: []string{"check", "next"}[step], History: history, Provider: executor, ToolExecutor: tools})
		require.NoError(test, err)
		history = result.History
	}
	require.Equal(test, 1, tools.calls)
	server.CheckReuse(test, incremental)
	server.Disconnect()
	require.Eventually(test, func() bool { return session.codexResponses.ActiveConnections() == 0 }, time.Second, time.Millisecond)
	require.Equal(test, [3]int{1, 3, 0}, server.Counts())
	ctx := agent.WithTurnID(test.Context(), "turn-b")
	executor := &aicliProviderTurnExecutor{session: session}
	_, err := executor.Complete(ctx, chatcore.ProviderTurnRequest{Session: sharedRequestSession(ctx, session), Stream: true, Messages: llmtest.History(2)})
	require.NoError(test, err)
	require.Equal(test, [3]int{2, 4, 0}, server.Counts())
	require.Empty(test, server.Frames()[3].Header.Get("X-Codex-Turn-State"))
	require.NotContains(test, server.Frames()[3].Body, "previous_response_id")
}

func TestSharedChatCodexFallbackNoReplay(test *testing.T) {
	for _, kind := range []string{"status", "redirect", "truncated", "empty-result"} {
		test.Run(kind, func(test *testing.T) {
			server := llmtest.NewResponses(test, nil)
			server.FailFallback(kind)
			session := responsesChat(server, true)
			defer session.codexResponses.Close()
			ctx, cancel := context.WithTimeout(agent.WithTurnID(test.Context(), "turn"), 2*time.Second)
			defer cancel()
			executor := &aicliProviderTurnExecutor{session: session}
			_, err := executor.Complete(ctx, chatcore.ProviderTurnRequest{Session: sharedRequestSession(ctx, session), Stream: true, Messages: llmtest.History(0)})
			require.Equal(test, [3]int{1, 0, 1}, server.Counts())
			require.True(test, llm.ReplayBlocked(err), "%v", err)
		})
	}
}

func TestSharedChatCodexNoReplay(test *testing.T) {
	for _, mode := range []string{"single", "reuse"} {
		for _, kind := range []string{"empty", "created", "text", "tool", "rejected", "partial", "flush", "malformed"} {
			test.Run(mode+"/"+kind, func(test *testing.T) {
				server := llmtest.NewResponses(test, llmtest.Fault(kind))
				session := responsesChat(server, mode == "reuse")
				defer session.codexResponses.Close()
				if kind == "partial" || kind == "flush" {
					session.HTTPClient = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
						conn, err := new(net.Dialer).DialContext(ctx, network, address)
						return &llmtest.FaultConn{Conn: conn, Mode: kind}, err
					}}}
				}
				tracker := llm.NewAttemptUsageTracker()
				ctx, cancel := context.WithTimeout(llm.WithAttemptUsageTracker(agent.WithTurnID(test.Context(), "turn"), tracker), 4*time.Second)
				defer cancel()
				executor := &aicliProviderTurnExecutor{session: session}
				tools := new(responsesToolCounter)
				_, err := chatcore.ExecuteToolLoop(ctx, chatcore.ToolLoopRequest{Session: sharedRequestSession(ctx, session), Stream: true, Prompt: "hello", Provider: executor, ToolExecutor: tools})
				require.Zero(test, tools.calls)
				require.True(test, llm.ReplayBlocked(err), "%v", err)
				want := [3]int{1, 1, 0}
				if kind == "partial" {
					want[1] = 0
				}
				require.Eventually(test, func() bool { return server.Counts() == want }, time.Second, time.Millisecond)
				require.LessOrEqual(test, tracker.Attempts(), 1)
				if kind == "rejected" {
					require.Equal(test, 1, tracker.Attempts())
				}
			})
		}
	}
}
