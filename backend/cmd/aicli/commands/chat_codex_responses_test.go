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
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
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
