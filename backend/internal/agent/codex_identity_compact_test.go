package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	runtimehooks "github.com/wwsheng009/ai-agent-runtime/internal/hooks"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	runtimetools "github.com/wwsheng009/ai-agent-runtime/internal/tools"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// Check the actual upgrade headers, not just the cache key in response.create:
// an already open WebSocket cannot change its Session-Id mid-connection.
func TestCodexWebSocketAutoCompactWindow(t *testing.T) {
	server := llmtest.NewResponses(t, llmtest.ToolThenText)
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
	defer rt.Responses.Close()
	provider, err := llm.NewProvider(&llm.ProviderConfig{
		Name: "p", Type: "codex", BaseURL: server.URL, DefaultModel: "m",
		Codex: agentconfig.CodexConfig{
			IdentityMode: "full", SupportsWebsockets: new(true),
			Websocket: agentconfig.CodexWebSocketConfig{Reuse: new(true), Incremental: new(true), Startup: "off"},
		},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"m": {
			AutoCompactMode: agentconfig.CompactModeDeterministic, AutoCompactRoundMode: "request", AutoCompactRoundLimit: 80,
		}},
	})
	require.NoError(t, err)
	require.NoError(t, rt.RegisterProvider("p", provider))
	cfg := &Config{Name: "tester", Provider: "p", Model: "m", MaxSteps: 3, Options: map[string]any{"stream": true}}
	cfg.UserContext.Environment = "workspace prefix"
	worker := NewAgentWithLLM(cfg, &MockSequenceMCPManager{output: "log evidence"}, rt)
	defer worker.Close()
	session := &testContextHistorySession{testHistorySession: newTestHistorySession("thread")}
	progress := historyguard.RequestProgress{SessionID: session.SessionID()}
	session.SetContext(historyguard.RequestProgressKey, progress.With(historyguard.RequestCount{Provider: "p", Model: "m", Count: 79}))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, turn := range []string{"investigate", "continue"} {
		loop := NewReActLoop(worker, rt, &LoopReActConfig{MaxSteps: 3, EnableToolCalls: true})
		result, err := loop.RunWithSession(WithTurnID(ctx, turn), turn, session)
		require.NoError(t, err)
		require.True(t, result.Success)
		require.Equal(t, 1, sessionPromptCacheEpoch(session))
	}
	frames := server.Frames()
	require.Len(t, frames, 3)
	require.NotEqual(t, frames[0].Connection, frames[1].Connection)
	require.NotContains(t, frames[1].Body, "previous_response_id")
	history := session.GetMessages()
	require.NotEmpty(t, history)
	require.Equal(t, "investigate", history[0].Content)
	require.True(t, types.IsCompactionMessage(history[1]))
	input := frames[1].Body["input"].([]any)
	var users []string
	for _, raw := range input {
		item := raw.(map[string]any)
		if item["role"] == "user" {
			users = append(users, fmt.Sprint(item["content"]))
		}
	}
	require.Len(t, users, 3)
	require.Contains(t, users[0], "workspace prefix")
	require.Contains(t, users[1], "investigate")
	require.Contains(t, users[2], history[1].Content)
	require.Contains(t, fmt.Sprint(input), "function_call_output")
	for i, frame := range frames {
		key := "thread"
		if i > 0 {
			require.Equal(t, "thread:1", frame.Header.Get("X-Codex-Window-Id"))
		}
		require.Equal(t, key, frame.Body["prompt_cache_key"])
		require.Equal(t, key, frame.Header.Get("Session-Id"))
		require.Equal(t, "thread", frame.Header.Get("Thread-Id"))
	}
}

func TestCodexWebSocketSuccessfulToolContinuation(t *testing.T) {
	for _, lite := range []bool{true, false} {
		t.Run(fmt.Sprintf("lite=%t", lite), func(t *testing.T) {
			server := llmtest.NewResponses(t, func(conn *websocket.Conn, index int) bool {
				if index == 1 {
					return conn.WriteJSON(json.RawMessage(`{"type":"response.completed","response":{"id":"warm","status":"completed","output":[]}}`)) == nil
				}
				return llmtest.ToolThenText(conn, index-1)
			})
			runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
			defer runtime.Responses.Close()
			provider, err := llm.NewProvider(&llm.ProviderConfig{
				Name: "p", Type: "codex", BaseURL: server.URL, DefaultModel: "m",
				Codex: agentconfig.CodexConfig{
					IdentityMode: "full", SupportsWebsockets: new(true),
					Websocket: agentconfig.CodexWebSocketConfig{Reuse: new(true), Incremental: new(true), Startup: "prewarm"},
				},
				ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"m": {UseResponsesLite: &lite}},
			})
			require.NoError(t, err)
			require.NoError(t, runtime.RegisterProvider("p", provider))
			tools := &MockSequenceMCPManager{output: "log evidence"}
			cfg := &Config{Name: "tester", Provider: "p", Model: "m", SystemPrompt: "private instructions", Options: map[string]any{"stream": true}}
			worker := NewAgentWithLLM(cfg, tools, runtime)
			defer worker.Close()
			loop := NewReActLoop(worker, runtime, &LoopReActConfig{MaxSteps: 3, EnableToolCalls: true})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			result, err := loop.RunWithSession(WithTurnID(ctx, "turn"), "investigate", newTestHistorySession("thread"))
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Equal(t, 1, tools.callCount)
			require.Equal(t, [3]int{1, 3, 0}, server.Counts())
			frames := server.Frames()
			warm, first, next := frames[0].Body, frames[1].Body, frames[2].Body
			require.Equal(t, false, warm["generate"])
			require.Empty(t, warm["input"])
			require.NotContains(t, warm, "instructions")
			require.NotContains(t, warm, "tools")
			if lite {
				require.Equal(t, "warm", first["previous_response_id"])
			} else {
				require.NotContains(t, first, "previous_response_id")
				require.Contains(t, first["instructions"], "private instructions")
			}
			require.Equal(t, "first", next["previous_response_id"])
			require.Len(t, next["input"], 1)
			item := next["input"].([]any)[0].(map[string]any)
			require.Equal(t, "function_call_output", item["type"])
			require.Equal(t, "call_a", item["call_id"])
			require.Contains(t, item["output"], "log evidence")
		})
	}
}

func TestCustomHandoffWriteRespectsPolicy(t *testing.T) {
	workspace := t.TempDir()
	manager := runtimetools.NewAgentAdapter(runtimetools.NewDefaultManager(nil))
	worker := NewAgent(&Config{Name: "test", Options: map[string]any{"workspace_path": workspace}}, manager)
	defer worker.Close()
	call := types.ToolCall{ID: "doc", Name: "write", Args: map[string]any{"file_path": "notes.md", "content": "milestone"}}
	_, err := worker.HandoffWrite(WithToolWhitelist(t.Context(), []string{"view"}), "thread", call, nil)
	require.Error(t, err)
	worker.SetToolExecutionPolicy(&ToolExecutionPolicy{ReadOnly: true})
	_, err = worker.HandoffWrite(t.Context(), "thread", call, nil)
	require.ErrorContains(t, err, "read-only")
	require.NoFileExists(t, filepath.Join(workspace, "notes.md"))
}

func TestCustomHandoffSwitchesUpstreamSession(t *testing.T) {
	t.Run("generated", func(t *testing.T) { checkHandoffSession(t, "{{file}}") })
	t.Run("workspace_default", func(t *testing.T) { checkHandoffSession(t, "./.tmp/{{file}}") })
	t.Run("subdirectory", func(t *testing.T) { checkHandoffSession(t, "./tmp/{{file}}") })
	t.Run("fixed", func(t *testing.T) { checkHandoffSession(t, "notes/next.md") })
}

func checkHandoffSession(t *testing.T, target string) {
	workspace := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "source.txt"), []byte("log evidence"), 0600))
	prompt, nextPrompt := "write progress to "+target, "read "+target+" then continue"
	if target == "./tmp/{{file}}" {
		prompt = "写入./tmp目录的{{file}}"
	}
	turns := []string{"investigate"}
	if target == "{{file}}" {
		turns = append(turns, "more")
	}
	filename := regexp.MustCompile(`HANDOFF-[0-9a-f-]{36}\.md`)
	wire := make(chan compactStepWire, 10)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		request := compactStepWire{Header: req.Header.Clone(), Path: req.URL.Path}
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		wire <- request
		path := strings.ReplaceAll(target, "{{file}}", filename.FindString(string(request.Input)))
		var response string
		switch attempts.Add(1) {
		case 1:
			response = `{"id":"resp_1","status":"completed","output":[{"type":"function_call","call_id":"call_1","name":"view","arguments":"{\"file_path\":\"source.txt\"}"}]}`
		case 2:
			response = fmt.Sprintf(`{"id":"resp_doc","status":"completed","output":[{"type":"function_call","call_id":"call_doc","name":"write","arguments":"{\"file_path\":\"%s\",\"content\":\"verified milestone\"}"}]}`, path)
		default:
			if target != "{{file}}" && attempts.Load() == 3 {
				response = fmt.Sprintf(`{"id":"resp_read","status":"completed","output":[{"type":"function_call","call_id":"call_read","name":"view","arguments":"{\"file_path\":\"%s\"}"}]}`, path)
			} else {
				response = `{"id":"resp_final","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}`
			}
		}
		if request.Stream {
			writer.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(writer, `data: {"type":"response.completed","response":%s}`+"\n\n", response)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		io.WriteString(writer, response)
	}))
	defer server.Close()
	runtime := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "p", DefaultModel: "m"})
	provider, err := llm.NewProvider(&llm.ProviderConfig{
		Name: "p", Type: "codex", BaseURL: server.URL, DefaultModel: "m",
		Codex: agentconfig.CodexConfig{IdentityMode: "full"},
		ModelCapabilities: map[string]agentconfig.ModelCapabilitySpec{"m": {
			AutoCompactMode: "custom", SupportsRemoteCompact: new(true), AutoCompactRoundMode: "request", AutoCompactRoundLimit: 2,
			CompactSessionStrategy: agentconfig.CompactSessionNew,
			AutoCompactPrompt:      prompt, AutoCompactResumePrompt: nextPrompt,
			InputModalities: []string{"text", "image"}, NativeTools: agentconfig.NativeToolCapabilities{ImageGeneration: true},
		}},
	})
	require.NoError(t, err)
	require.NoError(t, runtime.RegisterProvider("p", provider))
	manager := runtimetools.NewAgentAdapter(runtimetools.NewDefaultManager(nil))
	worker := NewAgentWithLLM(&Config{Name: "test", Provider: "p", Model: "m", MaxSteps: 3, Options: map[string]any{"workspace_path": workspace}}, manager, runtime)
	defer worker.Close()
	// The generated handoff must work under the minimal profile, not just
	// with an unrestricted tool policy.
	if target == "{{file}}" {
		worker.SetToolExecutionPolicy(memoryTemplatePolicy(t, "minimal"))
	}
	session := &testContextHistorySession{testHistorySession: newTestHistorySession("thread")}
	var echoes []string
	defer worker.GetEventBus().SubscribeLocalDisplay(session.SessionID, func(e events.Event) {
		if len(e.LocalUserEcho) > 0 {
			require.Equal(t, "context.mid_turn_compact.completed", e.Type)
			require.Equal(t, "investigate", e.Payload["turn_id"])
			echoes = append(echoes, e.LocalUserEcho...)
		}
	})()
	progress := historyguard.RequestProgress{SessionID: session.SessionID()}
	session.SetContext(historyguard.RequestProgressKey, progress.With(historyguard.RequestCount{Provider: "p", Model: "m", Count: 1}))
	for _, turn := range turns {
		loop := NewReActLoop(worker, runtime, &LoopReActConfig{MaxSteps: 3, EnableToolCalls: true})
		result, err := loop.RunWithSession(WithTurnID(t.Context(), turn), turn, session)
		require.NoError(t, err)
		require.True(t, result.Success, "requests: %d; result: %+v", attempts.Load(), result)
	}
	require.Len(t, wire, 4)
	first, write, resume, next := <-wire, <-wire, <-wire, <-wire
	require.Equal(t, first.Header.Get("Thread-Id"), write.Header.Get("Thread-Id"))
	require.Equal(t, "/v1/responses", write.Path)
	require.NotContains(t, write.Header.Get("X-Codex-Turn-Metadata"), "compaction")
	require.Contains(t, string(write.Input), "log evidence")
	require.NotEqual(t, first.Header.Get("Thread-Id"), resume.Header.Get("Thread-Id"))
	require.Equal(t, resume.Key, next.Key)
	require.Equal(t, resume.Key, resume.Header.Get("Thread-Id"))
	files, err := filepath.Glob(filepath.Join(workspace, "HANDOFF-*.md"))
	require.NoError(t, err)
	require.Len(t, write.Tools, 1)
	require.Equal(t, "write", write.Tools[0].Name)
	require.Equal(t, "required", write.ToolChoice)
	name := filename.FindString(string(write.Input))
	if strings.Contains(target, "{{file}}") {
		require.NotEmpty(t, name)
		require.NotContains(t, name, resume.Key)
	} else {
		require.Empty(t, name)
	}
	if target != "{{file}}" {
		require.Empty(t, files)
		require.Contains(t, string(next.Input), "verified milestone")
		require.NotContains(t, string(next.Input), "log evidence")
	} else {
		require.Len(t, files, 1)
		require.Equal(t, name, filepath.Base(files[0]))
	}
	data, err := os.ReadFile(filepath.Join(workspace, strings.ReplaceAll(target, "{{file}}", name)))
	require.NoError(t, err)
	require.Equal(t, "verified milestone", string(data))
	require.Contains(t, string(write.Input), strings.ReplaceAll(prompt, "{{file}}", name))
	instruction := strings.ReplaceAll(nextPrompt, "{{file}}", name)
	require.Equal(t, []string{instruction}, echoes)
	require.Equal(t, 1, strings.Count(string(resume.Input), instruction))
	require.NotContains(t, string(resume.Input), "verified milestone")
	require.NotContains(t, string(resume.Input), "log evidence")
}

type compactStepWire struct {
	Header     http.Header             `json:"-"`
	Path       string                  `json:"-"`
	Key        string                  `json:"prompt_cache_key"`
	Client     map[string]string       `json:"client_metadata"`
	Input      json.RawMessage         `json:"input"`
	Tools      []struct{ Name string } `json:"tools"`
	ToolChoice any                     `json:"tool_choice"`
	Stream     bool                    `json:"stream"`
}

func checkCompactSteps(t *testing.T, worker *Agent, runtime *llm.LLMRuntime, scenario string, wire <-chan compactStepWire) {
	t.Helper()
	session := &testContextHistorySession{testHistorySession: newTestHistorySession("thread")}
	session.SetContext(PromptCacheEpochSessionContextKey, 4)
	committed := 4
	if scenario == "mid_turn" {
		committed++
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	run := func(turn, prompt string) {
		t.Helper()
		loop := NewReActLoop(worker, runtime, &LoopReActConfig{MaxSteps: 3, EnableToolCalls: true, EnableThought: true})
		result, err := loop.RunWithSession(WithTurnID(ctx, turn), prompt, session)
		require.NoError(t, err)
		require.True(t, result.Success)
		require.Equal(t, "done", result.Output)
		require.Equal(t, committed, sessionPromptCacheEpoch(session))
	}
	projected := false
	check := func(epoch int, turn, implementation string) compactStepWire {
		t.Helper()
		require.NotEmpty(t, wire)
		request := <-wire
		key, path := "thread#prompt-cache-epoch-4", "/v1/responses"
		var detail map[string]any
		metadata := request.Client["x-codex-turn-metadata"]
		require.JSONEq(t, metadata, request.Header.Get("X-Codex-Turn-Metadata"))
		require.NoError(t, json.Unmarshal([]byte(metadata), &detail))
		if implementation != "" {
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
		if projected {
			require.True(t, strings.HasPrefix(request.Key, "projection_"))
		} else {
			require.Equal(t, key, request.Key)
		}
		require.Equal(t, request.Key, request.Header.Get("Session-Id"))
		require.Equal(t, "thread", request.Header.Get("Thread-Id"))
		require.Equal(t, float64(epoch), detail["window_number"])
		window := fmt.Sprintf("thread:%d", epoch)
		require.Equal(t, window, request.Header.Get("X-Codex-Window-Id"))
		require.Equal(t, window, request.Client["x-codex-window-id"])
		return request
	}
	if scenario == "mid_turn" {
		worker.config.UserContext.Environment = "stable workspace context"
		session.messages = []types.Message{*types.NewUserMessage("first task"), *types.NewAssistantMessage("old raw answer")}
	}
	run("first-turn", "Investigate the logs")
	check(4, "first-turn", "")
	check(4, "first-turn", "")
	if scenario == "mid_turn" {
		check(4, "first-turn", "native")
		summary := check(4, "first-turn", "summary")
		require.Equal(t, 1, strings.Count(string(summary.Input), "stable workspace context"))
	}
	projected = scenario == "prompt_rewrite"
	continuation := check(committed, "first-turn", "")
	require.Empty(t, wire)
	if scenario == "mid_turn" {
		run("next-turn", "Continue")
		require.Len(t, wire, 1)
		next := check(5, "next-turn", "")
		for i, request := range []compactStepWire{continuation, next} {
			var input []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			}
			require.NoError(t, json.Unmarshal(request.Input, &input))
			var users []string
			for _, item := range input {
				if item.Role == "user" {
					users = append(users, string(item.Content))
				}
			}
			require.Len(t, users, 4+i)
			require.Contains(t, users[0], "first task")
			require.Contains(t, users[1], "stable workspace context")
			require.Contains(t, users[2], "Investigate the logs")
			require.Contains(t, users[3], "Log checkpoint recorded.")
			require.Equal(t, 1, strings.Count(string(request.Input), "Log checkpoint recorded."))
			require.NotContains(t, string(request.Input), "old raw answer")
		}
		require.Contains(t, string(next.Input), "Continue")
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
