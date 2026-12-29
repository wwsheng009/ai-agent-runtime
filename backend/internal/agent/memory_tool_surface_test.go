package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/profile"
	"github.com/wwsheng009/ai-agent-runtime/internal/profileinput"
	runtimetools "github.com/wwsheng009/ai-agent-runtime/internal/tools"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestCachedMemoryToolSurfaceRechecksLiveGates(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Workspace.Root = t.TempDir()
	cfg.Memory.Mode = "on"
	cfg.Memory.Tools.Enabled = true
	manager := runtimetools.NewAgentAdapter(runtimetools.NewDefaultManagerWithRuntimeConfig(nil, cfg))
	a := NewAgent(&Config{Name: "memory-test", Options: map[string]any{}}, manager)
	defer a.Close()
	loop := NewReActLoop(a, llm.NewLLMRuntime(nil), &LoopReActConfig{EnableToolCalls: true})
	snapshot := &testSessionStableToolSurfaceSnapshot{set: true, tools: []types.ToolDefinition{
		{Name: "view"}, {Name: "memory_search"}, {Name: "memory_read"},
	}}
	ctx := WithTurnToolSurfaceSnapshot(context.Background(), snapshot)
	assertNames := func(whitelist []string, want ...string) {
		t.Helper()
		defs, err := loop.getAvailableTools(ctx, "continue", whitelist)
		require.NoError(t, err)
		require.ElementsMatch(t, want, toolDefinitionNames(defs))
		require.Len(t, snapshot.tools, 3, "a request projection must not mutate the frozen snapshot")
	}
	a.SetToolExecutionPolicy(NewToolExecutionPolicy([]string{"view"}, false))
	assertNames(nil, "view")
	a.SetToolExecutionPolicy(NewToolExecutionPolicy(nil, false))
	assertNames([]string{"memory_read"}, "memory_read")
	assertNames([]string{})
	assertNames(nil, "view", "memory_search", "memory_read")

	// disable_tools retains registered schemas, not removed capabilities.
	a.config.Options[llm.MetadataKeyDisableTools] = true
	effective := loop.summarizeEffectiveToolSurface(snapshot.tools, nil)
	require.Equal(t, true, effective["disable_tools"])
	require.Zero(t, effective["count"])
	require.Equal(t, 3, effective["catalog_count"])
	call := types.ToolCall{ID: "previously-approved", Name: "memory_search", Args: map[string]any{"query": "test"}}
	replay, err := a.ExecuteApprovedToolCall(ctx, "session", call, nil)
	require.NoError(t, err)
	require.NotNil(t, replay)
	require.Contains(t, replay.Metadata["tool_error"], "disable_tools")
	a.SetToolExecutionPolicy(NewToolExecutionPolicy([]string{}, false))
	assertNames(nil, "view", "memory_search", "memory_read")
	for _, mode := range []string{"off", "shadow", "on"} {
		cfg.Memory.Mode = mode
		cfg.Memory.Tools.Enabled = mode != "on"
		assertNames(nil, "view")
		status := a.MemoryToolStatus("session")
		require.Equal(t, []string{}, status.Registered)
		require.Equal(t, []string{}, status.PolicyAllowed)
		_, err := manager.FindTool("memory_search")
		require.Error(t, err)
		_, err = manager.CallTool(ctx, "", "memory_search", map[string]any{"query": "test"})
		require.Error(t, err)
	}
	cfg.Memory.Tools.Enabled = true
	assertNames(nil, "view", "memory_search", "memory_read")
}

func TestMemoryToolStatusWithoutManagerOrSerializer(t *testing.T) {
	a := NewAgent(&Config{Name: "no-tools"}, nil)
	defer a.Close()
	a.observeMemoryToolRequest(context.Background(), &llm.LLMRequest{
		Metadata: map[string]any{"session_id": "session", "llm_request_id": "request"},
		Tools:    []types.ToolDefinition{{Name: "memory_read"}, {Name: "memory_external"}},
	}, false)
	status := a.MemoryToolStatus("session")
	require.Nil(t, status.Registered)
	require.Nil(t, status.PolicyAllowed)
	require.NotNil(t, status.LastRequest)
	require.Nil(t, status.LastRequest.Serialized)
	require.Equal(t, []string{"memory_read"}, status.LastRequest.Prepared)
	status.LastRequest.Prepared[0] = "changed"
	require.Equal(t, []string{"memory_read"}, a.MemoryToolStatus("session").LastRequest.Prepared)
}

func memoryTemplatePolicy(t *testing.T, name string) *ToolExecutionPolicy {
	t.Helper()
	root := t.TempDir()
	files, err := profile.RenderTemplate(name, name, "")
	require.NoError(t, err)
	for rel, data := range files {
		path := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
		require.NoError(t, os.WriteFile(path, data, 0600))
	}
	resolved, err := profile.Resolve(profile.ResolveOptions{Root: root})
	require.NoError(t, err)
	policy, err := profileinput.BuildToolExecutionPolicy(profileinput.AdaptFromProfile(resolved).ToolPolicy)
	require.NoError(t, err)
	return policy
}

type memoryWireRequest struct {
	Tools []struct {
		Function struct{ Name, Description string }
	}
	ToolChoice string `json:"tool_choice"`
	Messages   []struct {
		Role    string
		Content json.RawMessage
	}
}

func (r memoryWireRequest) memoryNames() []string {
	var names []string
	for _, tool := range r.Tools {
		if strings.HasPrefix(tool.Function.Name, "memory_") {
			names = append(names, tool.Function.Name)
		}
	}
	return names
}

// The provider deliberately asks for both tools even when neither is advertised.
// Check the result messages on the next HTTP request, not just the catalog.
func TestMemoryToolProfileWireAndExecution(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Workspace.Root = t.TempDir()
	cfg.Memory.Mode = "on"
	cfg.Memory.Tools.Enabled = true
	store, err := memorystore.New(memorystore.Config{ProjectRoot: cfg.Workspace.Root, Mode: "on"})
	require.NoError(t, err)
	note, err := store.Append(memorystore.AppendNoteOptions{Text: "quartzmarker uses cerulean packaging", Kind: "fact"})
	require.NoError(t, err)
	require.NoError(t, store.Close())
	manager := runtimetools.NewAgentAdapter(runtimetools.NewDefaultManagerWithRuntimeConfig(nil, cfg))
	wire := make(chan memoryWireRequest, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request memoryWireRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) == 0 {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		wire <- request
		w.Header().Set("Content-Type", "application/json")
		if request.Messages[len(request.Messages)-1].Role == "user" {
			fmt.Fprintf(w, `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[
				{"id":"search-%d","type":"function","function":{"name":"memory_search","arguments":"{\"query\":\"quartzmarker\"}"}},
				{"id":"read-%d","type":"function","function":{"name":"memory_read","arguments":"{\"id\":\"%s\"}"}}
			]}}]}`, len(request.Messages), len(request.Messages), note.ID)
			return
		}
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	provider, err := llm.NewProvider(&llm.ProviderConfig{Type: "openai", BaseURL: server.URL, MaxRetries: 0})
	require.NoError(t, err)
	runtime := llm.NewLLMRuntime(nil)
	require.NoError(t, runtime.RegisterProvider("local", provider))
	newAgent := func() *Agent {
		return NewAgentWithLLM(&Config{Name: "memory-test", Provider: "local", Model: "gpt-4o-mini", Options: map[string]any{
			"tool_base_path": cfg.Workspace.Root, "context_project_memory": false, "stream": false,
		}}, manager, runtime)
	}
	loopConfig := &LoopReActConfig{MaxSteps: 3, EnableToolCalls: true, EnableParallelTools: true, MaxParallelToolCalls: 2}
	allowed := []string{"memory_read", "memory_search"}
	allow := NewToolExecutionPolicy(allowed, false)
	solo := memoryTemplatePolicy(t, "solo")
	deny, err := profileinput.BuildToolExecutionPolicy(profileinput.ResolvedToolPolicy{Allowlist: allowed, Denylist: []string{"memory_*"}})
	require.NoError(t, err)
	for _, tc := range []struct {
		name             string
		policy           *ToolExecutionPolicy
		canRun, disabled bool
	}{
		{"explicit-read", allow, true, false},
		{"default", memoryTemplatePolicy(t, "default"), true, false},
		{"docs", memoryTemplatePolicy(t, "docs"), true, false},
		{"review", memoryTemplatePolicy(t, "review"), true, false},
		{"solo", solo, true, false},
		{"disabled-solo", solo, false, true},
		{"minimal", memoryTemplatePolicy(t, "minimal"), false, false},
		{"custom-deny", deny, false, false},
		{"disable-tools", NewToolExecutionPolicy([]string{}, false), false, true},
		{"disabled-with-read-policy", allow, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAgent()
			defer a.Close()
			session := newTestHistorySession("memory-" + tc.name)
			snapshot := &testSessionStableToolSurfaceSnapshot{}
			ctx := WithTurnToolSurfaceSnapshot(context.Background(), snapshot)
			apply := func() {
				a.SetToolExecutionPolicy(tc.policy)
				a.config.Options[llm.MetadataKeyDisableTools] = tc.disabled
			}
			apply()
			loop := NewReActLoop(a, runtime, loopConfig)
			checkExchange := func(expected []string, canRun bool, denial string) {
				t.Helper()
				require.Len(t, wire, 2)
				first, follow := <-wire, <-wire
				require.ElementsMatch(t, expected, first.memoryNames())
				require.ElementsMatch(t, expected, follow.memoryNames())
				if tc.disabled && !canRun {
					require.Equal(t, "none", first.ToolChoice)
					require.Equal(t, "none", follow.ToolChoice)
					denial = "disable_tools"
				}
				// Previous turns can have the opposite grant. Only the latest
				// pair of tool results is evidence for this execution.
				require.GreaterOrEqual(t, len(follow.Messages), 2)
				for _, message := range follow.Messages[len(follow.Messages)-2:] {
					require.Equal(t, "tool", message.Role)
					if canRun {
						require.Contains(t, string(message.Content), "cerulean")
					} else {
						require.NotContains(t, string(message.Content), "cerulean")
						require.Contains(t, string(message.Content), denial)
					}
				}
				last := a.MemoryToolStatus(session.id).LastRequest
				require.NotNil(t, last)
				require.ElementsMatch(t, expected, last.Prepared)
				require.NotNil(t, last.Serialized)
				require.ElementsMatch(t, expected, last.Serialized)
			}
			_, err := loop.RunWithSession(ctx, "Investigate the packaging decision", session)
			require.NoError(t, err)
			status := a.MemoryToolStatus(session.id)
			require.Contains(t, status.Registered, "memory_search")
			require.NotNil(t, status.LastRequest)
			require.True(t, status.LastRequest.FromSnapshot)
			require.NotEmpty(t, status.LastRequest.ID)
			require.Nil(t, a.MemoryToolStatus("other").LastRequest)
			var want []string
			if tc.canRun || tc.policy == allow || tc.policy == solo {
				want = allowed
			} else {
				require.NotEmpty(t, status.Blocked["memory_search"])
			}
			require.ElementsMatch(t, want, status.PolicyAllowed)
			if tc.disabled {
				want = status.Registered
			}
			require.Equal(t, tc.disabled, status.LastRequest.DisableTools)
			checkExchange(want, tc.canRun, "execution policy")

			// Switch the same agent to the opposite policy and back, keeping
			// the actual previous request's snapshot and tool results.
			snapshot.refreshable = true
			checkSwitch := func(expected []string, canRun bool) {
				t.Helper()
				_, err := loop.RunWithSession(ctx, "Check packaging again after the switch", session)
				require.NoError(t, err)
				checkExchange(expected, canRun, "execution policy")
				require.ElementsMatch(t, expected, memoryToolNames(toolDefinitionNames(snapshot.tools)))
			}
			a.config.Options[llm.MetadataKeyDisableTools] = false
			if tc.canRun {
				a.SetToolExecutionPolicy(deny)
				checkSwitch(nil, false)
			} else {
				a.SetToolExecutionPolicy(allow)
				checkSwitch(allowed, true)
			}
			apply()
			if tc.disabled {
				want = allowed // retain the two cached definitions, not the entire registry
			}
			checkSwitch(want, tc.canRun)

			// A new agent resuming a frozen turn must never resurrect stale
			// definitions through either the snapshot or a turn-local pin.
			a = newAgent()
			defer a.Close()
			apply()
			require.Nil(t, a.MemoryToolStatus(session.id).LastRequest)
			snapshot.tools = []types.ToolDefinition{{Name: "memory_read"}, {Name: "memory_search"}}
			snapshot.refreshable = false
			history := append(session.GetMessages(), *types.NewUserMessage("Resume the packaging check"))
			session.ReplaceHistory(history)
			ctx = WithTurnPinnedTools(ctx, snapshot.tools)
			loop = NewReActLoop(a, runtime, loopConfig)
			_, err = loop.ContinueWithSession(ctx, session)
			require.NoError(t, err)
			checkExchange(want, tc.canRun, "execution policy")
			last := a.MemoryToolStatus(session.id).LastRequest
			require.True(t, last.FromSnapshot)
			if !tc.canRun && !tc.disabled {
				require.ElementsMatch(t, allowed, last.Filtered)
			}
			require.Len(t, snapshot.tools, 2)
			if tc.canRun {
				session.ReplaceHistory(history)
				_, err = loop.ContinueWithSessionOptions(ctx, session, &SessionRunOptions{ToolWhitelist: []string{}})
				require.NoError(t, err)
				checkExchange(nil, false, "tool not allowed for this agent")
			}
		})
	}
}

func TestMemoryToolSwitchDoesNotControlAutomaticInjection(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Workspace.Root = t.TempDir()
	cfg.Memory.Mode = "on"
	cfg.Memory.Tools.Enabled = false
	store, err := memorystore.New(memorystore.Config{ProjectRoot: cfg.Workspace.Root, Mode: "on", InjectionMode: "hybrid"})
	require.NoError(t, err)
	defer store.Close()
	pinned := true
	_, err = store.Append(memorystore.AppendNoteOptions{Text: "Use cerulean packaging.", Kind: "fact", Pinned: &pinned})
	require.NoError(t, err)
	wire := make(chan memoryWireRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request memoryWireRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		wire <- request
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	provider, err := llm.NewProvider(&llm.ProviderConfig{Type: "openai", BaseURL: server.URL})
	require.NoError(t, err)
	runtime := llm.NewLLMRuntime(nil)
	require.NoError(t, runtime.RegisterProvider("local", provider))
	manager := runtimetools.NewAgentAdapter(runtimetools.NewDefaultManagerWithRuntimeConfig(nil, cfg))
	a := NewAgentWithLLM(&Config{Name: "injection", Provider: "local", Model: "gpt-4o-mini"}, manager, runtime)
	defer a.Close()
	a.GetContextManager().ProjectMemory = store
	a.SetToolExecutionPolicy(memoryTemplatePolicy(t, "solo"))
	loop := NewReActLoop(a, runtime, &LoopReActConfig{MaxSteps: 1, EnableToolCalls: true})
	_, err = loop.RunWithSession(context.Background(), "What packaging should we use?", newTestHistorySession("injection"))
	require.NoError(t, err)
	require.Len(t, wire, 1)
	request := <-wire
	require.Empty(t, request.memoryNames())
	raw, err := json.Marshal(request.Messages)
	require.NoError(t, err)
	require.Contains(t, string(raw), "cerulean")
	require.Equal(t, []string{}, a.MemoryToolStatus("injection").LastRequest.Serialized)
}

func TestProjectMemoryWireDoesNotAccumulateAcrossContinuationsOrTurns(t *testing.T) {
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Workspace.Root = t.TempDir()
	cfg.Memory.Mode = "on"
	cfg.Memory.Tools.Enabled = true
	store, err := memorystore.New(memorystore.Config{
		ProjectRoot:   cfg.Workspace.Root,
		Mode:          "on",
		InjectionMode: "hybrid",
	})
	require.NoError(t, err)
	defer store.Close()
	_, err = store.Append(memorystore.AppendNoteOptions{
		Text: "wire-stable memory must appear once per final request",
		Kind: "decision",
	})
	require.NoError(t, err)

	wire := make(chan memoryWireRequest, 32)
	var callCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request memoryWireRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		wire <- request
		call := callCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if call <= 20 {
			fmt.Fprintf(w, `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[
				{"id":"wire-%d","type":"function","function":{"name":"memory_search","arguments":"{\"query\":\"wire-stable-%d\"}"}}
			]}}]}`, call, call)
			return
		}
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	provider, err := llm.NewProvider(&llm.ProviderConfig{Type: "openai", BaseURL: server.URL, MaxRetries: 0})
	require.NoError(t, err)
	runtime := llm.NewLLMRuntime(nil)
	require.NoError(t, runtime.RegisterProvider("local", provider))
	manager := runtimetools.NewAgentAdapter(runtimetools.NewDefaultManagerWithRuntimeConfig(nil, cfg))
	a := NewAgentWithLLM(&Config{
		Name: "wire-memory", Provider: "local", Model: "gpt-4o-mini",
		Options: map[string]any{
			"tool_base_path": cfg.Workspace.Root, "context_project_memory": false, "stream": false,
		},
	}, manager, runtime)
	defer a.Close()
	a.GetContextManager().ProjectMemory = store
	a.SetToolExecutionPolicy(NewToolExecutionPolicy([]string{"memory_search"}, false))
	bus := events.NewBus()
	a.SetEventBus(bus)
	var finished []map[string]any
	bus.Subscribe("llm.request.finished", func(e events.Event) {
		finished = append(finished, e.Payload)
	})
	loop := NewReActLoop(a, runtime, &LoopReActConfig{
		MaxSteps: 24, EnableToolCalls: true,
	})
	session := newTestHistorySession("wire-memory")
	_, err = loop.RunWithSession(context.Background(), "Continue with the wire-stable memory task.", session)
	require.NoError(t, err)
	require.Len(t, wire, 21, "twenty tool continuations plus the terminal request")
	require.Len(t, finished, 21)
	require.Equal(t, "cold", finished[0]["prefix_reason"])

	requests := make([]memoryWireRequest, 0, len(wire))
	for len(wire) > 0 {
		requests = append(requests, <-wire)
	}
	for index, request := range requests {
		require.Equal(t, 1, wireMemoryProjectionCount(request),
			"request %d must contain exactly one stable memory block", index+1)
		if index > 0 {
			require.Equal(t, "prefix_preserved", finished[index]["prefix_reason"], "step %d", index)
			require.Equal(t, len(requests[index-1].Messages), finished[index]["prefix_items"])
		}
	}
	for _, message := range session.GetMessages() {
		require.False(t, types.IsProjectMemoryProjection(message),
			"request projections must not become canonical session history")
	}

	_, err = loop.RunWithSession(context.Background(), "Start a separate follow-up turn.", session)
	require.NoError(t, err)
	require.Len(t, wire, 1, "the new turn should produce one terminal request")
	require.Equal(t, 1, wireMemoryProjectionCount(<-wire),
		"the new turn must rebuild one current block, not append the previous block")
	require.Len(t, finished, 22)
	require.Equal(t, "prefix_preserved", finished[21]["prefix_reason"])
	require.Equal(t, len(requests[20].Messages), finished[21]["prefix_items"])
}

func wireMemoryProjectionCount(request memoryWireRequest) int {
	count := 0
	for _, message := range request.Messages {
		var content string
		if json.Unmarshal(message.Content, &content) == nil &&
			strings.Contains(content, "Project durable memory") {
			count++
		}
	}
	return count
}
