package commands

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestTurnRetryKeepsSharedInputID(t *testing.T) {
	s := &ChatSession{cancelCtx: t.Context(), RequestTimeout: time.Second}
	ctx := context.WithValue(t.Context(), prewrittenChatInputKey{}, "original-id")
	attempt, cancel := turnAutoRetryAttemptContext(ctx, s)
	defer cancel()
	require.Equal(t, "original-id", attempt.Value(prewrittenChatInputKey{}))
}

func TestSendMessageSessionBudgetTurnRetry(t *testing.T) {
	fastTurnAutoRetryDelays(t)
	t.Setenv(turnAutoRetryLimitEnv, "2")
	server := llmtest.NewResponses(t, func(conn *websocket.Conn, n int) bool {
		if n == 1 {
			return conn.WriteJSON(json.RawMessage(`{"type":"response.completed","response":{"id":"empty","status":"completed","output":[]}}`)) == nil
		}
		return conn.WriteMessage(websocket.TextMessage, llmtest.Completed(n)) == nil
	})
	s := responsesChat(server, true)
	s.Stream, s.NoInteractive, s.ActorFirstReady = true, true, true
	s.cancelCtx, s.RequestTimeout = t.Context(), 10*time.Second
	manager, user, dir, err := newChatSessionManager(t.TempDir())
	require.NoError(t, err)
	defer manager.Stop()
	s.SessionManager, s.SessionUserID, s.SessionDir = manager, user, dir
	s.RuntimeSession, err = manager.Create(t.Context(), user)
	require.NoError(t, err)
	s.Provider.ModelCapabilities = map[string]agentconfig.ModelCapabilitySpec{s.Model: {
		PreferWebsockets: new(true), CompactSessionStrategy: agentconfig.CompactSessionNew,
		SessionPolicy: agentconfig.SessionPolicy{AutoCompactCallLimit: new(3)},
	}}
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: s.Model})
	defer rt.Responses.Close()
	p, err := llm.NewProvider(&llm.ProviderConfig{
		Type: "codex", Name: "p", DefaultModel: s.Model, BaseURL: s.BaseURL,
		Codex: s.Provider.Codex, ModelCapabilities: s.Provider.ModelCapabilities,
		SessionTitle: agentconfig.SessionTitleConfig{Enabled: new(false)},
	})
	require.NoError(t, err)
	require.NoError(t, rt.RegisterProvider("p", p))
	host := &localChatRuntimeHost{EventBus: events.NewBusWithRetention(32), SessionStore: manager.GetStorage(), SessionUser: user, BaseSession: s}
	s.LocalRuntimeHost = host
	host.SessionHub = chat.NewSessionHub(func(id string) (*chat.SessionActor, error) {
		state := chat.NewInMemoryRuntimeStore(32)
		a := agent.NewAgentWithLLM(&agent.Config{Name: "test", Provider: "p", Model: s.Model, Options: map[string]any{"stream": true}}, nil, rt)
		t.Cleanup(func() { _ = a.Close() })
		return chat.NewSessionActor(id, chat.SessionActorConfig{Agent: a, LLMRuntime: rt,
			SessionStore: host.SessionStore, StateStore: state, EventStore: state, EventBus: host.EventBus})
	})
	defer host.SessionHub.StopAll()
	output, err := sendMessage(s, "single-submission")
	require.NoError(t, err)
	require.Equal(t, "ok", output)
	frames := server.Frames()
	require.Equal(t, 2, len(frames))
	m, err := chat.SessionMonitor(t.Context(), host.SessionStore, s.RuntimeSession.ID)
	require.NoError(t, err)
	require.NotNil(t, m)
	require.Equal(t, 2, m.Current.ModelAttempts)
	require.Equal(t, 1, m.Current.RetryAttempts)
	require.Equal(t, 1, m.Current.LogicalRequests)
	require.Equal(t, 1, m.Current.UserInteractions)
	require.Equal(t, 1, m.Current.UserMessages)
	for _, frame := range frames {
		raw, err := json.Marshal(frame.Body["input"])
		require.NoError(t, err)
		require.Equal(t, 1, strings.Count(string(raw), "single-submission"))
	}
	blocked := errors.Join(historyguard.ErrBudgetBlocked, newMalformedTurnError())
	_, err, attempted := maybeAutoRetryDegenerateTurn(t.Context(), s, s.ChatExecutor, "blocked", blocked)
	require.ErrorIs(t, err, historyguard.ErrBudgetBlocked)
	require.False(t, attempted)
	require.Equal(t, 2, len(server.Frames()))

	// A deliberate second submission is new even when its text is identical.
	_, err = sendMessage(s, "single-submission")
	require.NoError(t, err)
	require.Equal(t, 3, len(server.Frames()))
	m, err = chat.SessionMonitor(t.Context(), host.SessionStore, s.RuntimeSession.ID)
	require.NoError(t, err)
	require.Equal(t, 3, m.Current.ModelAttempts)
	require.Equal(t, 1, m.Current.RetryAttempts)
	require.Equal(t, 2, m.Current.LogicalRequests)
	require.Equal(t, 2, m.Current.UserInteractions)
	require.Equal(t, 2, m.Current.UserMessages)
	stored, err := host.SessionStore.Load(t.Context(), s.RuntimeSession.ID)
	require.NoError(t, err)
	var users []types.Message
	for _, msg := range stored.GetMessages() {
		if types.ConversationRole(msg) == "user" {
			users = append(users, msg)
		}
	}
	require.Len(t, users, 2)
	require.NotEqual(t, types.TurnID(users[0]), types.TurnID(users[1]))
	require.NotEqual(t, types.MessageID(users[0]), types.MessageID(users[1]))
	for i, frame := range server.Frames() {
		client, ok := frame.Body["client_metadata"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, types.TurnID(users[i/2]), client["turn_id"])
	}

	// An automatic retry delayed past the second submission cannot replay it.
	actor, ok := host.SessionHub.Get(s.RuntimeSession.ID)
	require.True(t, ok)
	stale := llm.WithTurnRetry(agent.WithTurnID(t.Context(), types.TurnID(users[0])))
	_, err = actor.SubmitPrompt(stale, "single-submission", nil, chat.SubmitPromptOption{RetryInputID: types.MessageID(users[0])})
	require.ErrorContains(t, err, "no longer owns the last turn")
	require.Equal(t, 3, len(server.Frames()))
}
