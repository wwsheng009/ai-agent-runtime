package chat

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
)

func TestCodexCompactContinuationWindow(test *testing.T) {
	server := llmtest.NewResponses(test, llmtest.ToolThenText)
	enabled := true
	provider, err := llm.NewProvider(&llm.ProviderConfig{
		Type: "codex", Name: "test", DefaultModel: "gpt-test", APIKey: "test", BaseURL: server.URL,
		Codex: agentconfig.CodexConfig{
			IdentityMode: "headers", SupportsWebsockets: &enabled,
			Websocket: agentconfig.CodexWebSocketConfig{Reuse: &enabled, Incremental: &enabled, Startup: "off"},
		},
	})
	require.NoError(test, err)
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "test"})
	test.Cleanup(runtime.Responses.Close)
	require.NoError(test, runtime.RegisterProvider("test", provider))
	ctx := agent.WithTurnID(test.Context(), "turn")
	session := NewSession("compact-test")
	sample := func(epoch int) {
		test.Helper()
		identity := RequestSession(ctx, session)
		require.Equal(test, epoch, identity.Epoch)
		_, err := runtime.Call(ctx, &llm.LLMRequest{
			Provider: "test", Model: "gpt-test", Stream: true, Session: identity, Messages: session.GetMessages(),
		})
		require.NoError(test, err)
	}

	session.ReplaceHistory(llmtest.History(0))
	sample(0)
	session.ReplaceHistory(llmtest.History(1))
	undo := session.ApplyCompactHistory(llmtest.History(0))
	require.Equal(test, 1, RequestSession(ctx, session).Epoch)
	undo()
	sample(0)
	session.ApplyCompactHistory(llmtest.History(2))
	sample(1)

	require.Equal(test, [3]int{1, 3, 0}, server.Counts())
	frames := server.Frames()
	require.Equal(test, "first", frames[1].Body["previous_response_id"])
	require.Len(test, frames[1].Body["input"], 1)
	require.NotContains(test, frames[2].Body, "previous_response_id")
	require.Len(test, frames[2].Body["input"], 5)
}
