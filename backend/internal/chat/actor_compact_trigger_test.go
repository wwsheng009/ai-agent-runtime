package chat

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextledger"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSessionActorPreTurnCompactTriggers(t *testing.T) {
	const limit = 4096
	for _, tc := range []struct {
		name       string
		observed   int
		roundLimit int
		trigger    string
		workspace  string
		pending    bool
	}{
		{name: "anchored", observed: limit - 1},
		{name: "prefix anchored", workspace: "workspace rules", observed: limit - 1},
		{name: "prefix estimate", workspace: "workspace rules"},
		{name: "prefix over", workspace: strings.Repeat("workspace rules\n", 900), trigger: "context_limit"},
		{name: "legacy", observed: limit},
		{name: "over", observed: limit + 1, trigger: "context_limit"},
		{name: "pending", observed: limit + 1, trigger: "context_limit", pending: true},
		{name: "pending recovery", trigger: "prompt_preflight_recovery", pending: true},
		{name: "pending manual", trigger: "manual", pending: true},
		{name: "round", roundLimit: 1, trigger: "round_limit"},
		{name: "round below", roundLimit: 3},
		{name: "round with prefix", roundLimit: 3, workspace: "workspace rules", trigger: "round_limit"},
		{name: "manual", trigger: "manual"},
		{name: "manual prefix", workspace: "workspace rules", trigger: "manual"},
		{name: "manual prefix anchored", workspace: "workspace rules", observed: limit - 1, trigger: "manual"},
		{name: "preflight", trigger: "prompt_preflight_recovery"},
		{name: "preflight prefix", workspace: "workspace rules", trigger: "prompt_preflight_recovery"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "test", DefaultModel: "m"})
			provider, err := llm.NewProvider(&llm.ProviderConfig{
				Name: "test", Type: "openai", DefaultModel: "m", BaseURL: "http://127.0.0.1:1",
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{
					"m": {MaxContextTokens: 128000, AutoCompactTokenLimit: limit,
						AutoCompactMode: compactruntime.ModeDeterministic, AutoCompactRoundLimit: tc.roundLimit},
				},
			})
			require.NoError(t, err)
			require.NoError(t, rt.RegisterProvider("test", provider))
			session := NewSession("pre-turn")
			session.AddMessage(*types.NewUserMessage("Investigate the log."))
			session.AddMessage(*types.NewAssistantMessage(strings.Repeat("long log line\n", 400)))
			if tc.pending {
				ctx = agent.WithTurnID(ctx, "turn")
				pending := types.NewUserMessage("继续")
				pending.Metadata[types.MetadataKeyMessageID] = "input"
				session.AddMessage(*pending)
				session.SetContext(historyguard.RequestProgressKey, session.RequestProgress().AdmitInputs(*pending))
			}
			history := session.GetMessages()
			var prefix prompt.SessionUserContext
			if tc.workspace != "" {
				prefix = prompt.SessionUserContext{Workspace: tc.workspace, Environment: "frozen environment"}
			}
			projected := prefix.Inject(history)
			tools := []types.ToolDefinition{{Name: "view", Description: "Read log files."}}
			actor := &SessionActor{
				id: session.ID, llmRuntime: rt, eventBus: runtimeevents.NewBus(),
				agent: agent.NewAgentWithLLM(&agent.Config{Name: "test", Provider: "test", Model: "m", UserContext: prefix}, nil, rt),
				state: &RuntimeState{StableToolSurfaceSet: true, StableToolSurface: tools},
			}
			defer actor.agent.Close()
			budget, schema := agent.CompactTriggerBudget(rt, actor.agent, actor.compactToolSurface(ctx, "turn"))
			require.Equal(t, limit, budget)
			require.Greater(t, schema, 1)
			require.Less(t, rt.CountMessagesTokens(history)+schema, limit)
			if tc.name == "legacy" {
				setRuntimeSessionObservedTokenUsage(session, tc.observed)
			} else if tc.observed > 0 {
				storeRuntimeSessionContextObservation(session, contextledger.Observation{
					PromptTokens: tc.observed, MessageEstimate: rt.CountMessagesTokens(projected),
					MessageCount: len(projected), Fingerprint: agent.PromptMessageFingerprint(projected),
					ToolFingerprint: agent.ToolDefinitionsFingerprint(tools), Provider: "test", Model: "m",
				})
			}
			var events []runtimeevents.Event
			var echoes []string
			actor.eventBus.SubscribeLocalDisplay(func() string { return session.ID }, func(e runtimeevents.Event) {
				if len(e.LocalUserEcho) != 0 {
					require.Equal(t, EventSessionCompactCompleted, e.Type)
					require.Equal(t, "turn", e.Payload["turn_id"])
					echoes = append(echoes, e.LocalUserEcho...)
				}
			})
			for _, kind := range []string{EventSessionCompactStarted, EventSessionCompactCompleted, EventSessionCompactSkipped, EventSessionCompactFailed} {
				actor.eventBus.Subscribe(kind, func(e runtimeevents.Event) { events = append(events, e) })
			}
			switch tc.trigger {
			case "manual":
				_, _, err = actor.runManualCompact(ctx, session, compactruntime.ModeAuto)
			case "prompt_preflight_recovery":
				_, _, err = runManualCompactSafely(actor, ctx, session)
			default:
				err = actor.maybeAutoCompactSession(ctx, session, "turn", nil, false)
			}
			require.NoError(t, err)
			if tc.pending && tc.trigger != "manual" {
				require.Equal(t, []string{"继续"}, echoes)
			} else {
				require.Empty(t, echoes)
			}
			if tc.trigger == "" {
				require.Len(t, events, 1)
				require.Equal(t, EventSessionCompactSkipped, events[0].Type)
				require.Equal(t, "below_limit", events[0].Payload["reason"])
				require.Equal(t, history, session.GetMessages())
			} else {
				require.Len(t, events, 2)
				require.Equal(t, EventSessionCompactStarted, events[0].Type)
				require.Equal(t, EventSessionCompactCompleted, events[1].Type)
				replacement := session.GetMessages()
				require.Equal(t, rt.CountMessagesTokens(replacement), events[1].Payload["token_after"])
				require.LessOrEqual(t, rt.CountMessagesTokens(prefix.Inject(replacement))+schema, budget)
				for _, e := range events {
					require.Empty(t, e.LocalUserEcho)
					require.Equal(t, compactruntime.PhasePreTurn, e.Payload["phase"])
					require.Equal(t, tc.trigger, e.Payload["trigger_reason"])
					require.Equal(t, tc.trigger == "manual", e.Payload["manual"] == true)
				}
			}
			reserved := rt.CountMessagesTokens(prefix.Inject(nil))
			for _, e := range events {
				require.Equal(t, budget, e.Payload["effective_input_budget"])
				require.Equal(t, schema, e.Payload["tool_schema_tokens"])
				require.Equal(t, max(1, budget-schema-reserved), e.Payload["replacement_token_limit"])
				require.Equal(t, tc.observed > 0 || reserved > 0, e.Payload["token_before_includes_tools"])
			}
			if tc.observed > 0 {
				require.Equal(t, tc.observed, events[0].Payload["token_before"])
				require.Equal(t, limit, events[0].Payload["trigger_token_limit"])
			} else if tc.workspace != "" {
				require.Equal(t, rt.CountMessagesTokens(projected)+schema, events[0].Payload["token_before"])
				require.Equal(t, limit, events[0].Payload["trigger_token_limit"])
			}
			for _, msg := range session.GetMessages() {
				require.False(t, prompt.IsSessionUserContext(msg))
				require.NotContains(t, msg.Content, "workspace rules")
				require.NotContains(t, msg.Content, "frozen environment")
			}
		})
	}
}
