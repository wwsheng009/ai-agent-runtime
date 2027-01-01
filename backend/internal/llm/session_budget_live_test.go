//go:build live_budget

package llm_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm/llmtest"
	"github.com/wwsheng009/ai-agent-runtime/internal/runtimeserver"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/usageanalytics"
	"gopkg.in/yaml.v3"
)

// The only tool registered in this run reads a fixed, non-sensitive fixture.
type stockTool struct{ calls atomic.Int32 }

func (*stockTool) FindTool(name string) (skill.ToolInfo, error) {
	if name != "get_stock" {
		return skill.ToolInfo{}, errors.New("unexpected tool")
	}
	return skill.ToolInfo{
		Name: name, Description: "Read the current stock count for the shipment.", Enabled: true,
		MCPName: "inventory", MCPTrustLevel: "local", ExecutionMode: "local_mcp",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	}, nil
}

func (s *stockTool) ListTools() []skill.ToolInfo {
	tool, _ := s.FindTool("get_stock")
	return []skill.ToolInfo{tool}
}

func (s *stockTool) CallTool(_ any, _, name string, _ map[string]any) (any, error) {
	if name != "get_stock" || s.calls.Add(1) != 1 {
		return nil, errors.New("unexpected stock lookup")
	}
	return "{\"stock\":437}", nil
}

type budgetTransport func(*http.Request) (*http.Response, error)

func (f budgetTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type wireSend struct {
	id            int64
	bytes, status int
	lite          bool
}

// Independently verify the mapped HTTP body, rather than assuming the requested
// model/effort reached the transport. Never persist bodies or log headers.
type wireAudit struct {
	mu          sync.Mutex
	host, model string
	first       string
	sends       []wireSend
	rejection   string
}

func (w *wireAudit) wrap(next http.RoundTripper) http.RoundTripper {
	return budgetTransport(func(r *http.Request) (*http.Response, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		n := len(w.sends) + 1
		reject := func(reason string) (*http.Response, error) {
			w.rejection = reason
			return nil, errors.New(reason)
		}
		if n > 4 || r.URL.Host != w.host || r.Method != http.MethodPost || r.Body == nil {
			if r.Body != nil {
				r.Body.Close()
			}
			return reject("live request boundary exceeded")
		}
		body, err := io.ReadAll(r.Body)
		r.Body.Close()
		type tool struct {
			Type, Name string
			Tools      []tool
		}
		var req struct {
			Model     string
			Reasoning struct{ Effort string }
			Stream    bool
			Tools     []tool
			Input     []struct {
				Type, Role string
				Tools      []tool
			}
			Previous string `json:"previous_response_id"`
		}
		if err != nil || json.Unmarshal(body, &req) != nil || req.Model != w.model || req.Reasoning.Effort != "high" || !req.Stream {
			return reject("live request model, effort or stream mismatch")
		}
		tools := req.Tools
		lite := false
		for i, item := range req.Input {
			if item.Type != "additional_tools" {
				continue
			}
			if i != 0 || item.Role != "developer" || tools != nil || len(item.Tools) != 1 ||
				item.Tools[0].Type != "namespace" || item.Tools[0].Name != "functions" {
				return reject("unexpected live Lite declaration")
			}
			lite, tools = true, item.Tools[0].Tools
		}
		if len(tools) != 1 || tools[0].Type != "function" || tools[0].Name != "get_stock" {
			return reject("unexpected live tool catalog")
		}
		if n == 2 {
			evidence := historyguard.InspectWire(body)
			if len(evidence.Calls) != 1 || len(evidence.Results) != 1 {
				return reject("expected one tool exchange, not a retry")
			}
			for call, count := range evidence.Calls {
				if call == "" || count != 1 || evidence.Results[call] != 1 {
					return reject("tool call/result mismatch")
				}
			}
		}
		id := r.Header.Get("Session-Id")
		if n == 1 {
			w.first = id
		}
		if id == "" || (n < 4 && id != w.first) || (n == 4 && (id == w.first || req.Previous != "" || bytes.Count(body, []byte("PICK-709")) != 1)) {
			return reject("live handoff identity or input mismatch")
		}
		attempt := llm.BudgetAttemptIDForTest(r)
		if attempt <= 0 || n > 1 && attempt <= w.sends[n-2].id {
			return reject("missing or repeated budget reservation")
		}
		w.sends = append(w.sends, wireSend{id: attempt, bytes: len(body), lite: lite})
		r.Body = io.NopCloser(bytes.NewReader(body))
		resp, err := next.RoundTrip(r)
		if resp != nil {
			w.sends[n-1].status = resp.StatusCode
		}
		return resp, err
	})
}

// This test can incur charges. It requires a build tag AND an explicitly
// selected local Codex provider/model. Nothing is written to the source config.
func TestSessionBudgetLive(t *testing.T) {
	name, model := os.Getenv("AICLI_BUDGET_LIVE_PROVIDER"), os.Getenv("AICLI_BUDGET_LIVE_MODEL")
	if name == "" || model == "" {
		t.Skip("live budget test requires explicit provider and model")
	}
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(home, ".aicli", "config.yaml"))
	require.NoError(t, err)
	var cfg agentconfig.Config
	if yaml.Unmarshal(raw, &cfg) != nil {
		t.Fatal("cannot decode provider configuration")
	}
	selected := cfg.Providers.Items[name]
	require.True(t, selected.Enabled && selected.GetType() == "codex" && slices.Contains(selected.SupportedModels, model))
	endpoint, err := url.Parse(selected.BaseURL)
	if err != nil || endpoint.Hostname() != "127.0.0.1" || endpoint.User != nil {
		t.Fatal("live budget test requires a local gateway")
	}
	cfg.Providers.Items = map[string]agentconfig.Provider{name: selected}
	base := runtimeserver.BuildRuntimeProviderConfigs(&cfg)[name]
	if base == nil || base.APIKey == "" {
		t.Fatal("local provider credentials unavailable")
	}
	runBudgetInventory(t, name, model, endpoint.Host, base)
}

// Rehearse the exact actor, wire checks and policy change without reading a
// local provider configuration or consuming any of the live request budget.
func TestSessionBudgetOffline(t *testing.T) {
	for _, model := range []string{"gpt-test", "mdkj/gpt-6.1-sol"} {
		t.Run(model, func(t *testing.T) { runOfflineInventory(t, model) })
	}
	t.Run("forward_limit", func(t *testing.T) {
		w := wireAudit{host: "127.0.0.1", sends: make([]wireSend, 4)}
		req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1", strings.NewReader("{}"))
		require.NoError(t, err)
		transport := w.wrap(budgetTransport(func(*http.Request) (*http.Response, error) {
			t.Fatal("unexpected fifth forward")
			return nil, nil
		}))
		_, err = transport.RoundTrip(req)
		require.EqualError(t, err, "live request boundary exceeded")
		require.Len(t, w.sends, 4)
	})
}

func runOfflineInventory(t *testing.T, model string) {
	server := llmtest.NewResponses(t, nil)
	server.Post = func(w http.ResponseWriter, _ *http.Request) {
		n := server.Counts()[2]
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			fmt.Fprint(w, `data: {"type":"response.completed","response":{"id":"lookup","status":"completed","output":[{"type":"function_call","call_id":"stock","name":"get_stock","arguments":"{}"}]}}`+"\n\n")
			return
		}
		answer := []string{"437", "398", "381"}[n-2]
		reply := bytes.Replace(llmtest.Completed(n), []byte(`"ok"`), []byte(`"`+answer+`"`), 1)
		if n == 2 || n == 3 {
			details := fmt.Sprintf(`"input_tokens_details":{"cached_tokens":%d},`, n-2)
			reply = bytes.Replace(reply, []byte(`"usage":{`), []byte(`"usage":{`+details), 1)
		}
		fmt.Fprintf(w, "data: %s\n\n", reply)
	}
	endpoint, err := url.Parse(server.URL)
	require.NoError(t, err)
	m := runBudgetInventory(t, "offline", model, endpoint.Host, &llm.ProviderConfig{
		Name: "offline", Type: "codex", BaseURL: server.URL,
		Codex: agentconfig.CodexConfig{IdentityMode: "full"},
	})
	require.Equal(t, [3]int{0, 0, 4}, server.Counts())
	// Missing provider usage can still yield a local token estimate, but
	// never a reported cache miss.
	require.Nil(t, m.Requests[0].Cached)
	require.Equal(t, new(0), m.Requests[1].Cached)
	require.Equal(t, new(1), m.Requests[2].Cached)
	require.True(t, m.Requests[3].UsageReported)
	require.Nil(t, m.Requests[3].Cached)
	require.Equal(t, 2, m.Local.CacheReports)
	require.Equal(t, 4, m.Local.ReportedInput)
}

func runBudgetInventory(t *testing.T, name, model, host string, base *llm.ProviderConfig) *historyguard.SessionMonitor {
	dir := t.TempDir()
	t.Setenv("USERPROFILE", dir)
	t.Setenv("HOME", dir)
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: name, DefaultModel: model})
	defer rt.Responses.Close()
	wire := &wireAudit{host: host, model: model}
	install := func(limit, reserve, history int) {
		t.Helper()
		p := *base
		p.DefaultModel, p.MaxRetries, p.MaxTransportRetries = model, 0, 0
		p.SessionTitle.Enabled = new(false)
		p.Codex.SupportsWebsockets, p.Codex.Websocket.Startup = new(false), "off"
		card := p.ModelCapabilities[model]
		card.PreferWebsockets = new(false)
		card.CompactSessionStrategy, card.AutoCompactMode = agentconfig.CompactSessionNew, "deterministic"
		card.SessionPolicy = agentconfig.SessionPolicy{
			AutoCompactAssistantTurnLimit: new(80), AutoCompactAssistantTurnReserve: new(5),
			AutoCompactCallLimit: &limit, AutoCompactCallReserve: &reserve,
			SessionRequirements: &agentconfig.SessionRequirements{
				MinUserInteractions: new(2), MinHistoryAssistantMessages: &history,
				RequireSystemInstruction: new(true), RequireValidToolDefinition: new(true), MinPairedToolCalls: new(1),
			},
		}
		require.NoError(t, card.SessionPolicy.Validate(card.CompactSessionStrategy))
		p.ModelCapabilities = map[string]agentconfig.ModelCapabilitySpec{model: card, "*": base.ModelCapabilities["*"]}
		provider, err := llm.NewProvider(&p)
		require.NoError(t, err)
		llm.WrapBudgetHTTPForTest(provider, wire.wrap)
		require.NoError(t, rt.ReplaceProviderRegistration(name, provider))
	}
	install(95, 5, 15)
	store, err := chat.NewSQLiteSessionStorage(chat.PersistentSessionStorageConfig{Path: filepath.Join(dir, "sessions.sqlite")})
	require.NoError(t, err)
	defer store.CloseStorage()
	s := chat.NewSession("budget-test")
	require.NoError(t, store.Save(ctx, s))
	tools := &stockTool{}
	worker := agent.NewAgentWithLLM(&agent.Config{
		Name: "inventory", Provider: name, Model: model, Options: map[string]any{"stream": true},
		SystemPrompt: "Answer inventory questions. Use get_stock only when explicitly asked. Return the requested integer only.",
	}, tools, rt)
	defer worker.Close()
	// The runtime also registers control-plane tools independently of the MCP manager.
	policy := agent.NewToolExecutionPolicy([]string{"get_stock"}, true)
	policy.DeniedTools = policy.ContractualTools
	worker.SetToolExecutionPolicy(policy)
	bus, states := events.NewBus(), chat.NewInMemoryRuntimeStore(128)
	path := filepath.Join(dir, "usage.sqlite")
	archive, err := usageanalytics.Attach(bus, usageanalytics.Options{
		Config: usageanalytics.Config{Path: path}, Lookup: inventoryLookup{store},
	})
	require.NoError(t, err)
	defer archive.Close()
	worker.SetEventBus(bus)
	actor, err := chat.NewSessionActor(s.ID, chat.SessionActorConfig{
		Agent: worker, LLMRuntime: rt, EventBus: bus, SessionStore: store, StateStore: states, EventStore: states,
		CheckpointInterval: -1, LoopConfig: &agent.LoopReActConfig{
			ReasoningEffort: "high", MaxSteps: 2, EnableToolCalls: true, EnableThought: true,
		},
	})
	require.NoError(t, err)
	defer actor.Stop()

	var previous []historyguard.RequestMetric
	submit := func(prompt, expected string, sends int) *historyguard.SessionMonitor {
		t.Helper()
		result, callErr := actor.SubmitPrompt(ctx, prompt, nil)
		m, err := chat.SessionMonitor(ctx, store, s.ID)
		wire.mu.Lock()
		defer wire.mu.Unlock()
		wire.logNew(t, m, len(previous))
		require.NoError(t, err)
		require.NotNil(t, m)
		require.Empty(t, wire.rejection)
		if callErr != nil || result == nil || !result.Success {
			t.Fatalf("actor submission failed (error type %T, blocked=%t)", callErr, llm.IsBudgetBlocked(callErr))
		}
		require.True(t, strings.TrimSpace(result.Output) == expected, "unexpected inventory response")
		require.EqualValues(t, 1, tools.calls.Load())
		require.Equal(t, "client_sends", m.Scope)
		require.Equal(t, 1, m.Local.ToolExecutions)
		require.Equal(t, 1, m.Local.ToolContinuations)
		require.Zero(t, m.Local.RetryAttempts)
		require.Zero(t, m.Local.CompactAttempts)
		require.Equal(t, sends, m.Local.ModelAttempts)
		require.Equal(t, sends, m.Local.Successes)
		require.Zero(t, m.Current.Pending)
		require.Len(t, wire.sends, sends)
		require.Len(t, m.Requests, sends)
		if previous != nil {
			require.Equal(t, previous, m.Requests[:len(previous)])
		}
		wire.check(t, m)
		previous = m.Requests
		return m
	}
	first := submit("Call get_stock exactly once for shipment X. How many units are in stock?", "437", 2)
	require.Equal(t, 1, first.Current.ToolPairs)
	require.Equal(t, 1, first.Current.UserInteractions)
	require.Equal(t, 3, first.Current.Requirements.Passed)
	require.Contains(t, first.Current.Requirements.Checks, historyguard.Check{
		Name: "history_assistant_messages", Source: "input", Actual: 1, Minimum: 15, Missing: 14, Status: "unmet",
	})
	require.Equal(t, "unmet", first.Current.Requirements.Status)
	require.Equal(t, 73, first.Current.Turns.UntilHandoff)
	require.Equal(t, 88, first.Current.Calls.UntilHandoff)

	// Use the same ledger under a small, valid policy. Never generate extra
	// requests or seed history to force the production 15/80/95 boundaries.
	install(4, 1, 2)
	second := submit("From that stock, allocate 39 units to order A. How many remain? Do not call tools.", "398", 3)
	require.Equal(t, 1, second.Current.Generation)
	require.Equal(t, 2, second.Current.UserInteractions)
	require.Equal(t, 5, second.Current.Requirements.Passed)
	require.Equal(t, "met", second.Current.Requirements.Status)
	require.Zero(t, second.Current.Calls.UntilHandoff)
	require.Positive(t, second.Current.Turns.UntilHandoff)

	last := submit("PICK-709: reserve another 17 units from the remainder after order A. How many are left? Do not call tools.", "381", 4)
	require.Len(t, last.Rotations, 1)
	require.Equal(t, []string{"session_call_limit"}, last.Rotations[0].Reasons)
	require.Equal(t, 3, last.Rotations[0].ModelAttempts)
	require.Equal(t, second.Current.Requirements, last.Rotations[0].Requirements)
	require.Equal(t, 2, last.Current.Generation)
	require.Equal(t, 1, last.Current.UserInteractions)
	require.Equal(t, 1, last.Current.ModelAttempts)
	require.Equal(t, "unmet", last.Current.Requirements.Status)
	require.Zero(t, last.Current.ToolPairs)
	require.Equal(t, 1, last.Local.ToolPairs)
	require.Equal(t, 3, last.Local.UserInteractions)
	t.Logf("revision=%d totals=%+v", last.Revision, last.Local)
	archive.Close() // Drain the event-driven writer before reopening read-only.
	checkInventoryArchive(t, path, s.ID, last)
	return last
}
