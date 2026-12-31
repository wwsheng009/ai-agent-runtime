package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/providerhealth"
)

// Safe transport failures may resample within the current step. Neither a
// partial tool call nor a failed model sample may start a tool execution.
func TestCodexAgentNoReplay(test *testing.T) {
	for _, kind := range []string{"empty", "created", "text", "tool", "rejected", "malformed", "status", "redirect", "truncated", "empty-result"} {
		test.Run(kind, func(test *testing.T) {
			enabled := true
			server := llmtest.NewResponses(test, llmtest.Fault(kind))
			counts := [3]int{1, 1, 0}
			wantOutput := ""
			switch kind {
			case "empty", "created", "text":
				counts = [3]int{3, 3, 1}
				wantOutput = "ok"
				if kind == "text" {
					wantOutput = "sampleok"
				}
			case "status", "truncated":
				server.FailFallback(kind)
				counts = [3]int{1, 0, 4}
			case "redirect", "empty-result":
				server.FailFallback(kind)
				counts = [3]int{1, 0, 1}
			}
			runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "base", MaxRetries: 3,
				RetryTuning: llm.RetryTuning{Schedule: []time.Duration{time.Millisecond}}})
			defer runtime.Responses.Close()
			// Inject the fault into the generation request. A generate=false
			// startup probe would otherwise consume the fixture's first frame.
			provider, err := llm.NewProvider(&llm.ProviderConfig{
				Name: "p", Type: "codex", BaseURL: server.URL, DefaultModel: "base", MaxRetries: 3,
				Codex: agentconfig.CodexConfig{SupportsWebsockets: &enabled, Websocket: agentconfig.CodexWebSocketConfig{Startup: "off"}},
			})
			require.NoError(test, err)
			require.NoError(test, runtime.RegisterProvider("p", provider))
			tools := &MockSequenceMCPManager{output: "unexpected"}
			worker := NewAgentWithLLM(&Config{Name: "tester", Provider: "p", Model: "base", MaxSteps: 3, Options: map[string]interface{}{"stream": true}}, tools, runtime)
			loop := NewReActLoop(worker, runtime, &LoopReActConfig{Provider: "p", Model: "base", MaxSteps: 3})
			ctx, cancel := context.WithTimeout(WithTurnID(test.Context(), "turn"), 4*time.Second)
			defer cancel()
			result, err := loop.run(ctx, "check", loopRunOptions{IncludePrompt: true, SessionID: "thread"})
			require.Equal(test, counts, server.Counts())
			require.Zero(test, tools.callCount)
			if wantOutput != "" {
				require.NoError(test, err)
				require.True(test, result.Success)
				require.Equal(test, wantOutput, result.Output)
				return
			}
			require.True(test, llm.ReplayBlocked(err), "%v", err)
			if kind == "rejected" {
				require.NotNil(test, result.Usage)
				require.EqualValues(test, 3, result.Usage.TotalTokens)
			}
		})
	}
}

// A real difficulty report with a tool advances the step counter. The second
// expensive step trips the cost guard before dispatch, returning to A.
func TestCodexIdentityDynamicRoute(t *testing.T) {
	for _, protocol := range []string{"codex", "openai"} {
		t.Run(protocol, func(t *testing.T) {
			type wire struct {
				Header http.Header       `json:"-"`
				Model  string            `json:"model"`
				Key    string            `json:"prompt_cache_key"`
				Client map[string]string `json:"client_metadata"`
			}
			got := make(chan wire, 6)
			var seq atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				v := wire{Header: r.Header.Clone()}
				if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
					t.Error(err)
				}
				got <- v
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Codex-Turn-State", "state-"+v.Model)
				switch seq.Add(1) {
				case 1:
					io.WriteString(w, `{"id":"resp_1","status":"completed","output":[{"type":"function_call","call_id":"call_route","name":"predict_task_difficulty","arguments":"{\"difficulty\":\"hard\"}"},{"type":"function_call","call_id":"call_1","name":"read_logs","arguments":"{}"}]}`)
				case 2:
					if protocol == "openai" {
						io.WriteString(w, `{"id":"chatcmpl-2","model":"expensive","choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"call_2","type":"function","function":{"name":"read_logs","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
					} else {
						io.WriteString(w, `{"id":"resp_2","status":"completed","output":[{"type":"function_call","call_id":"call_2","name":"read_logs","arguments":"{}"}]}`)
					}
				default:
					io.WriteString(w, `{"id":"resp_3","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`)
				}
			}))
			defer server.Close()
			rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "a", DefaultModel: "base"})
			register := func(name, kind, model, mode string) {
				p, err := llm.NewProvider(&llm.ProviderConfig{Name: name, Type: kind, BaseURL: server.URL,
					DefaultModel: model, SupportedModels: []string{model}, Codex: agentconfig.CodexConfig{IdentityMode: mode}})
				require.NoError(t, err)
				require.NoError(t, rt.RegisterProvider(name, p))
			}
			register("a", "codex", "base", "full")
			if protocol == "codex" {
				register("b", protocol, "expensive", "headers")
			} else {
				register("b", protocol, "expensive", "")
			}
			register("offline", "codex", "unhealthy", "legacy")
			providerhealth.Default().Reset()
			t.Cleanup(providerhealth.Default().Reset)
			markMainAgentTargetUnhealthy(t, "offline", "unhealthy")
			cfg := mainAgentRouteTestConfig()
			cfg.Provider, cfg.Model = "a", "base"
			routing := cfg.MainAgentRouting
			routing.HealthGate.RespectProviderHealth = true
			routing.MaxConsecutiveExpensiveSteps = 2
			routing.Profiles = map[string]agentconfig.AICLISubagentRouteProfile{
				"normal": {Provider: "offline", Model: "unhealthy"},
				"hard":   {Provider: "b", Model: "expensive"},
			}
			mcp := &MockSequenceMCPManager{output: "log line"}
			a := NewAgentWithLLM(&Config{Name: "route-agent", Provider: "a", Model: "base", MaxSteps: 4}, mcp, rt)
			loop := NewReActLoop(a, rt, cfg)
			ctx, cancel := context.WithTimeout(WithTurnID(context.Background(), "turn-route"), 10*time.Second)
			defer cancel()
			result, err := loop.run(ctx, "check the logs", loopRunOptions{IncludePrompt: true, SessionID: "thread", PromptCacheEpoch: 3})
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Len(t, got, 3)
			first, middle, last := <-got, <-got, <-got
			for _, v := range []wire{first, last} {
				require.Equal(t, "base", v.Model)
				require.Equal(t, "thread", v.Header.Get("Thread-Id"))
				require.Equal(t, "thread#prompt-cache-epoch-3", v.Key)
				require.Equal(t, v.Key, v.Header.Get("Session-Id"))
				require.Equal(t, "thread:3", v.Client["x-codex-window-id"])
				require.Equal(t, "thread", v.Client["session_id"])
				require.Equal(t, "turn-route", v.Client["turn_id"])
			}
			require.Empty(t, first.Header.Get("X-Codex-Turn-State"))
			require.Equal(t, "expensive", middle.Model)
			require.Nil(t, middle.Client)
			require.Empty(t, middle.Header.Get("X-Codex-Turn-Metadata"))
			require.Empty(t, middle.Header.Get("X-Codex-Turn-State"))
			if protocol == "codex" {
				require.Equal(t, "thread", middle.Header.Get("Thread-Id"))
				require.Equal(t, first.Key, middle.Key)
			} else {
				require.Empty(t, middle.Header.Get("Thread-Id"))
				require.Empty(t, middle.Header.Get("X-Client-Request-Id"))
			}
			require.Equal(t, "state-base", last.Header.Get("X-Codex-Turn-State"))
		})
	}
}
