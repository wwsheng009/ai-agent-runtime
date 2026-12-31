package llm

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestCompactSessionInputLayout(t *testing.T) {
	checkpoint := types.NewUserMessage("checkpoint")
	checkpoint.Metadata.Set(types.MetadataKeyContextStage, "compaction")
	checkpoint.Metadata.Set(CompactStrategyKey, agentconfig.CompactSessionCodex)
	directory := prompt.NewInstructionMessage(types.InstructionScopeSession, "team_directory", "teams")
	environment := prompt.SessionUserContext{Environment: "workspace"}
	history := environment.Inject([]types.Message{
		*types.NewSystemMessage("policy"), *directory, *types.NewUserMessage("first"), *types.NewUserMessage("second"),
		*checkpoint, *types.NewUserMessage("pending"), *types.NewAssistantMessage("answer"), *types.NewUserMessage("next"),
	})
	bodyFor := func(rows []types.Message, lite bool) []string {
		config := RequestView{History: rows, Protocol: "codex", Model: "sample"}.Project()
		require.NoError(t, config.ProjectionError)
		config.UseResponsesLite = lite
		body := (&adapter.CodexAdapter{}).BuildRequest(config)
		var texts []string
		for _, item := range decodeSliceOfMaps(body["input"]) {
			parts := decodeSliceOfMaps(item["content"])
			require.NotEmpty(t, parts)
			texts = append(texts, fmt.Sprint(parts[0]["text"]))
		}
		return texts
	}
	want := []string{"policy", "first", "teams", "workspace", "second", "checkpoint", "pending", "answer", "next"}
	require.Equal(t, want, bodyFor(history, true))
	require.Equal(t, want[1:], bodyFor(history, false))
	require.Equal(t, "teams", history[1].Content)
	require.Equal(t, "workspace", history[2].Content)
	require.Equal(t, "first", history[3].Content)
	require.Equal(t, []string{"policy", "teams", "workspace", "first", "second"}, bodyFor(history[:5], true))
	history[5].Metadata.Set(CompactStrategyKey, agentconfig.CompactSessionNew)
	require.Equal(t, []string{"policy", "teams", "workspace", "checkpoint", "pending", "answer", "next"}, bodyFor(history, true))
}

func TestCompactSessionWebSocketBoundary(t *testing.T) {
	for _, strategy := range []string{agentconfig.CompactSessionCodex, agentconfig.CompactSessionNew} {
		for _, startup := range []string{"off", "prewarm"} {
			t.Run(strategy+"/"+startup, func(t *testing.T) {
				server := llmtest.NewResponses(t, nil)
				config := incrementalConfig()
				config.IdentityMode = "full"
				config.Websocket.Startup = startup
				runtime := responsesRuntime(t, server, "direct-aggregate", config)
				ctx := new(CodexTurnState).WithContext(t.Context())
				for generation := 1; generation <= 2; generation++ {
					thread, epoch := "stable", generation
					if strategy == agentconfig.CompactSessionNew {
						thread, epoch = fmt.Sprintf("fresh-%d", generation), 0
					}
					session := SessionContext{ThreadID: thread, RootID: thread, TurnID: "turn", Epoch: epoch, CompactStrategy: strategy, CompactCacheKey: thread}
					request := &LLMRequest{
						Provider: "p", Model: "gpt-test", Stream: true, Session: session,
						Messages: []types.Message{*types.NewUserMessage("checkpoint")},
						Metadata: map[string]any{"prompt_cache_key": SessionPromptCacheKey(session, thread)},
					}
					require.NoError(t, runSample(ctx, runtime, "direct-aggregate", request))
					frames := server.Frames()
					require.Len(t, frames, generation)
					frame := frames[generation-1]
					require.Equal(t, generation, frame.Connection)
					require.Equal(t, thread, frame.Header.Get("Session-Id"))
					require.Equal(t, fmt.Sprintf("%s:%d", thread, epoch), frame.Header.Get("X-Codex-Window-Id"))
					require.NotContains(t, frame.Body, "previous_response_id")
					require.NotContains(t, frame.Body, "generate")
					require.Len(t, frame.Body["input"], 1)
				}
			})
		}
	}
}

func TestCompactSessionRejectsStaleServerHistory(t *testing.T) {
	for _, mode := range []string{"legacy", "headers", "full"} {
		view := RequestView{
			Protocol: "codex", Model: "sample", Stream: true,
			Session:  SessionContext{ThreadID: "local", CompactStrategy: agentconfig.CompactSessionCodex},
			Codex:    agentconfig.CodexConfig{IdentityMode: mode},
			Metadata: map[string]any{"store": true, "extra_body": map[string]any{"previous_response_id": "stale"}},
		}
		client := &adapter.CodexAdapter{}
		body := client.BuildRequest(view.Project())
		require.Equal(t, false, body["store"])
		require.NotContains(t, body, "previous_response_id")
		headers := client.BuildHeaders(adapter.AdapterConfig{RequestBody: body})
		require.Equal(t, "text/event-stream", headers["Accept"])
	}
}

func TestCompactSessionMessageProvenance(t *testing.T) {
	correction := types.NewAssistantMessage("local-session-only")
	correction.Metadata[types.MetadataKeyContextStage] = "correction"
	recall := types.NewAssistantMessage("retrieved text")
	recall.Metadata[types.MetadataKeyContextStage] = "recall"
	history := []types.Message{*types.NewUserMessage("question"), *correction, *recall, *types.NewAssistantMessage("Authoritative context correction: quoted")}
	view := RequestView{History: history, Protocol: "codex", Model: "sample"}
	projected := view.Project()
	require.NoError(t, projected.ProjectionError)
	require.Len(t, projected.Messages, 3)
	require.Equal(t, "user", projected.Messages[1]["role"])
	require.Equal(t, "assistant", projected.Messages[2]["role"])
	data, err := json.Marshal(projected.Messages)
	require.NoError(t, err)
	require.NotContains(t, string(data), "local-session-only")
	require.Contains(t, string(data), "retrieved text")
	require.Equal(t, "assistant", history[2].Role)
}

func TestCompactSessionFactLedgerKeepsDeveloperRole(t *testing.T) {
	question := types.NewUserMessage("remember this constraint")
	checkpoint := types.NewUserMessage("summary")
	checkpoint.Metadata.Set(types.MetadataKeyContextStage, "compaction")
	checkpoint.Metadata.Set(CompactStrategyKey, agentconfig.CompactSessionCodex)
	ledger := types.NewDeveloperMessage(question.Content)
	types.MarkRequestScopedContext(ledger, "fact_ledger")
	history := []types.Message{*question, *checkpoint, *types.NewUserMessage("continue"), *ledger}
	for _, lite := range []bool{true, false} {
		t.Run(fmt.Sprintf("lite=%t", lite), func(t *testing.T) {
			config := RequestView{History: history, Protocol: "codex", Model: "sample"}.Project()
			require.NoError(t, config.ProjectionError)
			config.UseResponsesLite = lite
			body := (&adapter.CodexAdapter{}).BuildRequest(config)
			input := decodeSliceOfMaps(body["input"])
			require.Len(t, input, len(history))
			for index, message := range history {
				require.Equal(t, message.Role, input[index]["role"])
				parts := decodeSliceOfMaps(input[index]["content"])
				require.Len(t, parts, 1)
				require.Equal(t, message.Content, parts[0]["text"])
			}
			require.Equal(t, 3, measureCodexInput(input, len(input)).Users)
		})
	}
}
