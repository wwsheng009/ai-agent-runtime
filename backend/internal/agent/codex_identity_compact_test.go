package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	runtimehooks "github.com/wwsheng009/ai-agent-runtime/internal/hooks"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

type compactStepWire struct {
	Header http.Header       `json:"-"`
	Path   string            `json:"-"`
	Key    string            `json:"prompt_cache_key"`
	Client map[string]string `json:"client_metadata"`
	Input  json.RawMessage   `json:"input"`
}

func checkCompactSteps(t *testing.T, worker *Agent, runtime *llm.LLMRuntime, scenario string, wire <-chan compactStepWire) {
	t.Helper()
	session := &testContextHistorySession{testHistorySession: newTestHistorySession("thread")}
	session.SetContext(PromptCacheEpochSessionContextKey, 4)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	run := func(turn, prompt string) {
		t.Helper()
		loop := NewReActLoop(worker, runtime, &LoopReActConfig{MaxSteps: 3, EnableToolCalls: true, EnableThought: true})
		result, err := loop.RunWithSession(WithTurnID(ctx, turn), prompt, session)
		require.NoError(t, err)
		require.True(t, result.Success)
		require.Equal(t, "done", result.Output)
		require.Equal(t, 5, sessionPromptCacheEpoch(session))
	}
	check := func(epoch int, turn, implementation string) compactStepWire {
		t.Helper()
		require.NotEmpty(t, wire)
		request := <-wire
		key, path := fmt.Sprintf("thread#prompt-cache-epoch-%d", epoch), "/v1/responses"
		var detail map[string]any
		metadata := request.Client["x-codex-turn-metadata"]
		require.JSONEq(t, metadata, request.Header.Get("X-Codex-Turn-Metadata"))
		require.NoError(t, json.Unmarshal([]byte(metadata), &detail))
		if implementation != "" {
			key = "thread"
			if implementation == "native" {
				path += "/compact"
			}
			require.Equal(t, "compaction", detail["request_kind"])
			require.Equal(t, map[string]any{"trigger": "automatic", "reason": "request_round_limit", "phase": "mid_turn", "implementation": implementation}, detail["compaction"])
		} else {
			require.Equal(t, "turn", detail["request_kind"])
			require.NotContains(t, detail, "compaction")
		}
		require.Equal(t, path, request.Path)
		require.Equal(t, turn, request.Client["turn_id"])
		require.Equal(t, turn, detail["turn_id"])
		require.Equal(t, key, request.Key)
		require.Equal(t, key, request.Header.Get("Session-Id"))
		require.Equal(t, "thread", request.Header.Get("Thread-Id"))
		require.Equal(t, float64(epoch), detail["window_number"])
		window := fmt.Sprintf("thread:%d", epoch)
		require.Equal(t, window, request.Header.Get("X-Codex-Window-Id"))
		require.Equal(t, window, request.Client["x-codex-window-id"])
		return request
	}
	run("first-turn", "Investigate the logs")
	check(4, "first-turn", "")
	check(4, "first-turn", "")
	if scenario == "mid_turn" {
		check(4, "first-turn", "native")
		check(4, "first-turn", "summary")
	}
	continuation := check(5, "first-turn", "")
	require.Empty(t, wire)
	if scenario == "mid_turn" {
		require.Contains(t, string(continuation.Input), "Log checkpoint recorded.")
		run("next-turn", "Continue")
		require.Len(t, wire, 1)
		check(5, "next-turn", "")
	}
}

func TestCodexIdentityCompactContinuation(t *testing.T) {
	for _, scenario := range []string{"mid_turn", "prompt_rewrite"} {
		t.Run(scenario, func(t *testing.T) {
			wire := make(chan compactStepWire, 10)
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/pre-compact" {
					io.WriteString(writer, `{"action":"block","message":"skip semantic checkpoint"}`)
					return
				}
				request := compactStepWire{Header: req.Header.Clone(), Path: req.URL.Path}
				if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
					t.Error(err)
					return
				}
				wire <- request
				attempt := attempts.Add(1)
				writer.Header().Set("Content-Type", "application/json")
				switch {
				case attempt <= 2:
					fmt.Fprintf(writer, `{"id":"resp_%d","status":"completed","output":[{"type":"function_call","call_id":"call_%d","name":"read_logs","arguments":"{}"}]}`, attempt, attempt)
				case strings.HasSuffix(req.URL.Path, "/compact"):
					http.Error(writer, `{"error":{"message":"native unavailable"}}`, http.StatusNotFound)
				case scenario == "mid_turn" && attempt == 4:
					writer.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(writer, `data: {"type":"response.completed","response":{"id":"resp_summary","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Log checkpoint recorded."}]}]}}`+"\n\n")
				default:
					io.WriteString(writer, `{"id":"resp_final","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`)
				}
			}))
			defer server.Close()
			runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "chosen", DefaultModel: "shared"})
			config := &llm.ProviderConfig{Name: "chosen", Type: "codex", BaseURL: server.URL, DefaultModel: "shared",
				SupportedModels: []string{"shared"}, Codex: agentconfig.CodexConfig{IdentityMode: "full"}}
			agentConfig := &Config{Name: "test", Provider: "chosen", Model: "shared", DefaultMaxTokens: 256, MaxSteps: 3, SystemPrompt: "You are a helpful assistant."}
			tools := &MockSequenceMCPManager{output: "log evidence"}
			if scenario == "mid_turn" {
				config.ModelCapabilities = map[string]agentconfig.ModelCapabilitySpec{"shared": {
					SupportsRemoteCompact: new(true), AutoCompactRoundMode: "request", AutoCompactRoundLimit: 2,
				}}
			} else {
				tools.output = "LOG " + strings.Repeat("abcdefghijklmnopqrstuvwxyz0123456789", 40)
				agentConfig.Options = map[string]any{"context_max_prompt_tokens": 1200, "context_max_messages": 16, "context_keep_recent_messages": 8}
			}
			provider, err := llm.NewProvider(config)
			require.NoError(t, err)
			require.NoError(t, runtime.RegisterProvider("chosen", provider))
			worker := NewAgentWithLLM(agentConfig, tools, runtime)
			defer worker.Close()
			if scenario == "prompt_rewrite" {
				worker.SetHookManager(runtimehooks.NewManager([]runtimehooks.HookConfig{{
					ID: "prompt-only", Event: runtimehooks.EventPreCompact,
					Exec: runtimehooks.ExecConfig{Type: "http", URL: server.URL + "/pre-compact", Method: http.MethodPost},
				}}))
			}
			checkCompactSteps(t, worker, runtime, scenario, wire)
		})
	}
}
