package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSessionBudgetCheckpointUpdate(t *testing.T) {
	files, err := NewFileStorage(t.TempDir())
	require.NoError(t, err)
	for name, store := range map[string]SessionStorage{
		"sqlite": newTestSQLiteSessionStorage(t, nil), "memory": NewInMemoryStorage(), "file": files,
	} {
		t.Run(name, func(t *testing.T) {
			s := NewSession("owner")
			s.AddMessage(*types.NewUserMessage("task"))
			ctx := WithBudgetOwner(t.Context(), store, s.ID)
			require.NoError(t, store.Save(ctx, s))
			load := func() *Session {
				fresh, err := store.Load(ctx, s.ID)
				require.NoError(t, err)
				return fresh
			}
			policy := agentconfig.SessionPolicy{AutoCompactCallLimit: new(3)}
			account := func(s *Session) historyguard.BudgetRequest {
				return llm.BudgetFor(s.RequestProgress(), "p", policy, s.GetMessages())
			}
			before := account(s)
			a, err := before.Reserve(ctx, historyguard.Send{})
			require.NoError(t, err)
			require.NoError(t, a.Finish(ctx, historyguard.Outcome{Success: true}))
			s = load()
			row := types.NewUserMessage("checkpoint")
			row.Metadata[types.MetadataKeyContextStage] = "compaction"
			row.Metadata[llm.CompactStrategyKey] = agentconfig.CompactSessionCodex
			row.Metadata[llm.HandoffSourceKey] = s.ID
			s.ApplyCompactHistory([]types.Message{*row})
			require.NoError(t, store.Update(ctx, s))
			s = load()
			_, err = before.Reserve(ctx, historyguard.Send{})
			require.ErrorIs(t, err, historyguard.ErrBudgetBlocked)
			current := account(s)
			a, err = current.Reserve(ctx, historyguard.Send{})
			require.NoError(t, err)
			row = row.Clone()
			row.Metadata[llm.CompactStrategyKey] = agentconfig.CompactSessionNew
			row.Metadata[llm.HandoffThreadKey] = uuid.NewString()
			s.ApplyCompactHistory([]types.Message{*row})
			next := account(s)
			_, err = next.Reserve(ctx, historyguard.Send{})
			require.ErrorIs(t, err, historyguard.ErrBudgetBlocked)
			require.ErrorIs(t, store.Update(ctx, s), historyguard.ErrBudgetBlocked)
			require.Equal(t, current.Thread, account(load()).Thread)
			require.NoError(t, a.Finish(ctx, historyguard.Outcome{}))
			require.NoError(t, store.Update(ctx, s))
			require.Equal(t, next.Thread, account(load()).Thread)
			_, err = current.Reserve(ctx, historyguard.Send{})
			require.ErrorIs(t, err, historyguard.ErrBudgetBlocked)
			m, err := SessionMonitor(ctx, store, s.ID)
			require.NoError(t, err)
			require.Equal(t, 2, m.Current.Generation)
			require.Zero(t, m.Current.ModelAttempts)
			require.Len(t, m.Rotations, 1)
			require.Equal(t, 2, m.Rotations[0].ModelAttempts)
			require.Equal(t, 1, m.Rotations[0].Uncertain)
		})
	}
}

func TestSessionBudgetActorRotation(t *testing.T) {
	store := newTestSQLiteSessionStorage(t, nil)
	s := NewSession("owner")
	s.AddMessage(*types.NewUserMessage("initial task"))
	ctx := WithBudgetOwner(t.Context(), store, s.ID)
	require.NoError(t, store.Save(ctx, s))
	server := llmtest.NewResponses(t, nil)
	policy := agentconfig.SessionPolicy{AutoCompactAssistantTurnLimit: new(80), AutoCompactCallLimit: new(95), AutoCompactAssistantTurnReserve: new(5), AutoCompactCallReserve: new(5)}
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "gpt-test"})
	defer rt.Responses.Close()
	provider, err := llm.NewProvider(&llm.ProviderConfig{Name: "p", Type: "codex", DefaultModel: "gpt-test", APIKey: "test", BaseURL: server.URL,
		Codex:             agentconfig.CodexConfig{IdentityMode: "full", SupportsWebsockets: new(true), Websocket: agentconfig.CodexWebSocketConfig{Startup: "off", Reuse: new(true)}},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"gpt-test": {PreferWebsockets: new(true), MaxContextTokens: 128000, AutoCompactMode: "deterministic", CompactSessionStrategy: agentconfig.CompactSessionNew, SessionPolicy: policy}}})
	require.NoError(t, err)
	require.NoError(t, rt.RegisterProvider("p", provider))
	actor := &SessionActor{id: s.ID, sessionStore: store, llmRuntime: rt, eventBus: events.NewBus(), state: &RuntimeState{}, agent: agent.NewAgentWithLLM(&agent.Config{Name: "test", Provider: "p", Model: "gpt-test"}, nil, rt)}
	defer actor.agent.Close()
	account := func() historyguard.BudgetRequest {
		return llm.BudgetFor(s.RequestProgress(), "p", policy, s.GetMessages())
	}
	// Seed known no-output rejections, then drive both thresholds with real frames.
	for range 15 {
		a, err := account().Reserve(ctx, historyguard.Send{Transport: "http"})
		require.NoError(t, err)
		require.NoError(t, a.Finish(ctx, historyguard.Outcome{NoOutput: true}))
	}
	call := func() error {
		b := account()
		identity := llm.HandoffSession(RequestSession(agent.WithTurnID(ctx, "turn"), s), s.ID, b.History)
		_, err := rt.Call(historyguard.WithBudgetRequest(ctx, b), &llm.LLMRequest{
			Provider: "p", Model: "gpt-test", Stream: true, Session: identity, Messages: b.History,
			Metadata: map[string]any{"prompt_cache_key": llm.SessionPromptCacheKey(identity, s.ID)},
		})
		return err
	}
	for range 75 {
		require.NoError(t, call())
	}
	require.Equal(t, 75, server.Counts()[1])
	s.AddMessage(*types.NewAssistantMessage(strings.Repeat("progress ", 150)))
	pending := types.NewUserMessage("pending-once")
	types.EnsureMessageIdentity(pending, "turn")
	s.AddMessage(*pending)
	s.SetContext(historyguard.RequestProgressKey, s.RequestProgress().AdmitInputs(*pending))
	require.NoError(t, store.Update(ctx, s))
	_, err = store.db.Exec(`CREATE TRIGGER reject_budget BEFORE UPDATE ON session_upstream_budget BEGIN SELECT RAISE(ABORT, 'budget write failed'); END`)
	require.NoError(t, err)
	require.ErrorIs(t, actor.maybeAutoCompactSession(ctx, s, "turn", nil, false), historyguard.ErrBudgetBlocked)
	_, err = store.db.Exec(`DROP TRIGGER reject_budget`)
	require.NoError(t, err)
	require.Equal(t, s.ID, account().Thread)
	require.Error(t, call())
	require.Equal(t, 75, server.Counts()[1])
	s, err = store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.Zero(t, s.RequestProgress().WindowID)
	require.NoError(t, actor.maybeAutoCompactSession(ctx, s, "turn", nil, false))
	s, err = store.Load(ctx, s.ID)
	require.NoError(t, err)
	require.NotEqual(t, s.ID, account().Thread)
	require.NoError(t, call())
	frames := server.Frames()
	require.Len(t, frames, 76)
	require.Equal(t, s.ID, frames[0].Header.Get("Session-Id"))
	require.Equal(t, account().Thread, frames[75].Header.Get("Session-Id"))
	require.NotContains(t, frames[75].Body, "previous_response_id")
	body, err := json.Marshal(frames[75].Body)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(body), "pending-once"))
	m, err := SessionMonitor(ctx, store, s.ID)
	require.NoError(t, err)
	require.Len(t, m.Rotations, 1)
	require.ElementsMatch(t, []string{"session_call_limit", "session_assistant_turn_limit"}, m.Rotations[0].Reasons)
	require.Equal(t, 1, m.Current.ModelAttempts)
	require.Equal(t, 91, m.Local.ModelAttempts)
}
