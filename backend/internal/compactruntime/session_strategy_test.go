package compactruntime

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestCompactSessionSummaryUsesFrozenContextOnlyForCodex(t *testing.T) {
	for _, strategy := range []string{agentconfig.CompactSessionCodex, agentconfig.CompactSessionNew} {
		t.Run(strategy, func(t *testing.T) {
			runtime, provider, req := customHandoffFixture(t)
			card := provider.capabilities["m"]
			card.CompactSessionStrategy = strategy
			provider.capabilities["m"] = card
			req.Mode, req.Force = ModeSummary, true
			directory := prompt.NewInstructionMessage(types.InstructionScopeSession, "team_directory", "teams")
			turn := prompt.NewInstructionMessage(types.InstructionScopeTurn, "temporary", "current only")
			prefix := prompt.SessionUserContext{Environment: "environment"}
			req.SummaryContext = prefix.Inject([]types.Message{*directory, *turn})
			req.History = []types.Message{*types.NewSystemMessage("policy"), *types.NewUserMessage("first"),
				*types.NewAssistantMessage("reply"), *types.NewUserMessage("pending")}
			result, status, err := runtime.MaybeCompact(t.Context(), req)
			require.NoError(t, err)
			require.NotNil(t, result, status.Reason)
			var sent []string
			for _, row := range provider.lastRequest.Messages {
				sent = append(sent, row.Content)
			}
			want := []string{"policy"}
			if strategy == agentconfig.CompactSessionCodex {
				want = append(want, "teams", "environment")
			}
			require.Equal(t, append(want, "first", "reply", localCompactionPrompt), sent)
			for _, row := range result.ReplacementHistory {
				require.NotEqual(t, "teams", row.Content)
				require.False(t, prompt.IsSessionUserContext(row))
			}
		})
	}
}

func TestCompactSessionNativeFrozenContextOnWire(t *testing.T) {
	for _, mode := range []string{"opaque", "text", "echo_only"} {
		t.Run(mode, func(t *testing.T) {
			type wireRequest struct {
				Instructions string           `json:"instructions"`
				Input        []map[string]any `json:"input"`
			}
			wire := make(chan wireRequest, 1)
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				var body wireRequest
				if request.URL.Path != "/v1/responses/compact" || json.NewDecoder(request.Body).Decode(&body) != nil || len(body.Input) == 0 {
					http.Error(writer, "unexpected request", http.StatusBadRequest)
					return
				}
				wire <- body
				output := []any{body.Input[0]}
				switch mode {
				case "opaque":
					output = append(output, map[string]any{"type": "compaction", "encrypted_content": "opaque-item"})
				case "text":
					output = append(output, map[string]any{"type": "message", "role": "assistant",
						"content": []any{map[string]any{"type": "output_text", "text": "new synopsis"}}})
				}
				writer.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(writer).Encode(map[string]any{"output": output}); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			provider, err := llm.NewProvider(&llm.ProviderConfig{
				Name: "test", Type: "codex", BaseURL: server.URL, DefaultModel: "m",
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"m": {SupportsRemoteCompact: new(true)}},
			})
			require.NoError(t, err)
			runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "test", DefaultModel: "m"})
			defer runtime.Responses.Close()
			require.NoError(t, runtime.RegisterProvider("test", provider))
			directory := prompt.NewInstructionMessage(types.InstructionScopeSession, "team_directory", "teams")
			turn := prompt.NewInstructionMessage(types.InstructionScopeTurn, "temporary", "current only")
			prefix := prompt.SessionUserContext{Workspace: "workspace", Environment: "environment"}
			recall := types.NewAssistantMessage("transient recall")
			types.MarkRequestScopedContext(recall, "recall")
			history := []types.Message{*types.NewSystemMessage("policy"), *types.NewUserMessage("first"), *recall,
				*types.NewAssistantMessage("reply"), *types.NewUserMessage("pending")}
			result, status, err := New(runtime, nil).MaybeCompact(t.Context(), Request{
				Provider: "test", Model: "m", Mode: ModeNative, Force: true, PendingInput: true, History: history,
				SummaryContext: prefix.Inject([]types.Message{*directory, *directory, *turn, *types.NewUserMessage("not context")}),
			})
			require.NoError(t, err)
			require.Len(t, wire, 1)
			sent := <-wire
			require.Equal(t, "policy\n\nteams", sent.Instructions)
			require.Len(t, sent.Input, 3)
			require.Equal(t, "user", sent.Input[0]["role"])
			require.Equal(t, []any{map[string]any{"type": "input_text", "text": "workspace"},
				map[string]any{"type": "input_text", "text": "environment"}}, sent.Input[0]["content"])
			require.Equal(t, []any{map[string]any{"type": "input_text", "text": "first"}}, sent.Input[1]["content"])
			require.Equal(t, "assistant", sent.Input[2]["role"])
			if mode == "echo_only" {
				require.Nil(t, result)
				require.Equal(t, "remote_compact_missing_checkpoint", status.Reason)
				return
			}
			require.NotNil(t, result, status.Reason)
			rows := result.ReplacementHistory
			require.Len(t, rows, 4)
			require.Equal(t, "policy", rows[0].Content)
			require.Equal(t, "first", rows[1].Content)
			require.True(t, types.IsCompactionMessage(rows[2]))
			require.NotContains(t, rows[2].Content, "environment")
			require.NotContains(t, rows[2].Content, "transient recall")
			if mode == "text" {
				require.Contains(t, rows[2].Content, "new synopsis")
			} else {
				require.True(t, rows[2].Metadata.GetBool("portable_checkpoint", false))
			}
			require.Equal(t, "pending", rows[3].Content)
		})
	}
}

func TestCompactSessionFreshOnlyReplaysPendingInputs(t *testing.T) {
	for _, mode := range []string{ModeSummary, ModeDeterministic, ModeCustom} {
		t.Run(mode, func(t *testing.T) {
			runtime, provider, req := customHandoffFixture(t)
			card := provider.capabilities["m"]
			card.CompactSessionStrategy = agentconfig.CompactSessionNew
			card.AutoCompactMode = mode
			provider.capabilities["m"] = card
			req.Force = true
			req.History = []types.Message{
				*types.NewSystemMessage("policy"), *types.NewUserMessage("old one"), *types.NewAssistantMessage("old reply"),
				*types.NewUserMessage("waiting"), *types.NewUserMessage("old two"), *types.NewAssistantMessage("old result"),
				*types.NewUserMessage("waiting"),
			}
			req.History[3].Metadata.Set(types.MetadataKeyMessageID, "pending-a")
			req.History[4].Metadata.Set(types.MetadataKeyMessageID, "consumed")
			req.History[6].Metadata.Set(types.MetadataKeyMessageID, "pending-b")
			call := types.NewAssistantMessage("")
			call.ToolCalls = []types.ToolCall{{ID: "previous", Name: "view"}}
			req.History = append(req.History, *call, *types.NewToolMessage("previous", "old tool result"))
			req.Inputs = historyguard.InputConsumption{"pending-a": false, "consumed": true, "pending-b": false}
			result, status, err := runtime.MaybeCompact(t.Context(), req)
			require.NoError(t, err)
			require.NotNil(t, result, status.Reason)
			rows := result.ReplacementHistory
			require.Len(t, rows, 4)
			require.Equal(t, "policy", rows[0].Content)
			require.True(t, types.IsCompactionMessage(rows[1]))
			require.Equal(t, "pending-a", types.MessageID(rows[2]))
			require.Equal(t, "pending-b", types.MessageID(rows[3]))
			require.Equal(t, "waiting", req.History[3].Content)
			if mode == ModeCustom {
				require.Contains(t, rows[1].Content, "Read HANDOFF-")
				require.NotContains(t, rows[1].Content, "old one")
				require.Equal(t, 1, provider.writes)
			}
		})
	}
}

func TestCompactSessionWindowRecovery(t *testing.T) {
	runtime, provider, req := customHandoffFixture(t)
	req.Session.RootID, req.Session.TurnID = "old", "turn"
	req.Force = true
	provider.capabilities["*"] = agentconfig.ModelCapabilitySpec{CompactSessionStrategy: "new_session"}
	card := provider.capabilities["m"]
	card.AutoCompactMode = ModeAuto
	provider.capabilities["m"] = card
	req.Mode = ModeNative
	_, _, err := runtime.MaybeCompact(t.Context(), req)
	require.ErrorContains(t, err, "new_session")
	req.Mode = ModeAuto
	req.History = llmtest.History(2)
	result, status, err := runtime.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "new_session_requires_portable_summary", status.NativeFallbackReason)
	require.Equal(t, ModeSummary, result.Mode)
	require.Zero(t, provider.remoteCallCount)
	require.Len(t, result.ReplacementHistory, 2)
	require.True(t, types.IsCompactionMessage(result.ReplacementHistory[0]))
	require.Equal(t, "next", result.ReplacementHistory[1].Content)
	require.Equal(t, req.Session, req.activeSession())
	install := func(candidate *Result) llm.SessionContext {
		t.Helper()
		data, err := json.Marshal(candidate.ReplacementHistory)
		require.NoError(t, err)
		req.History = nil
		require.NoError(t, json.Unmarshal(data, &req.History))
		req.Session.Epoch++
		candidate.PublishCommitted()
		candidate.PublishCommitted()
		return req.activeSession()
	}
	first := install(result)
	require.NoError(t, uuid.Validate(first.ThreadID))
	require.Equal(t, first.ThreadID, first.RootID)
	require.Equal(t, first.ThreadID, req.cacheKey())
	require.Zero(t, first.Epoch)
	require.NotEqual(t, "turn", first.TurnID)
	card.CompactSessionStrategy = "codex"
	provider.capabilities["m"] = card
	require.Equal(t, first, req.activeSession())
	req.History = append(req.History, *types.NewAssistantMessage("answer"), *types.NewUserMessage("unconsumed"))
	req.Mode = ModeCustom
	second, _, err := runtime.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, second)
	require.Equal(t, first.ThreadID, provider.lastRequest.Session.ThreadID)
	require.Equal(t, first.ThreadID, provider.lastRequest.Metadata["prompt_cache_key"])
	continued := install(second)
	require.Equal(t, first.ThreadID, continued.ThreadID)
	require.Equal(t, first.TurnID, continued.TurnID)
	require.Equal(t, first.ThreadID, req.cacheKey())
	require.Equal(t, 1, continued.Epoch)
	require.Equal(t, "next", req.History[0].Content)
	require.Equal(t, "unconsumed", req.History[len(req.History)-1].Content)
	card.CompactSessionStrategy = "new_session"
	provider.capabilities["m"] = card
	req.Mode = ModeDeterministic
	third, _, err := runtime.MaybeCompact(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, third)
	fresh := install(third)
	require.NotEqual(t, first.ThreadID, fresh.ThreadID)
	require.Zero(t, fresh.Epoch)
	require.Len(t, req.History, 2)
}
