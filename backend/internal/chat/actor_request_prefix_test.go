package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/compactruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	"github.com/wwsheng009/ai-agent-runtime/internal/prompt"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type prefixMemoryStore struct {
	selections int
	revoked    bool
}

func (*prefixMemoryStore) V2InjectionEnabled() bool { return true }

func (*prefixMemoryStore) SelectForInject(memorystore.InjectOptions) ([]memorystore.Note, error) {
	return nil, nil
}

func (s *prefixMemoryStore) SelectForInjectV2(opts memorystore.InjectOptions) (memorystore.Selection, error) {
	s.selections++
	id := "mem_old"
	if strings.HasPrefix(opts.CurrentGoal, "change") {
		id = "mem_new"
	}
	s.revoked = opts.CurrentGoal == "revoke"
	return memorystore.Selection{
		Stable: []memorystore.Record{{ID: "mem_stable", Kind: "decision", Text: "stable context", Pinned: true}},
		Recall: []memorystore.Record{{ID: id, Kind: "workflow", Text: "recall context"}},
		IDs:    []string{"mem_stable", id},
	}, nil
}

func (s *prefixMemoryStore) ProjectionCurrent(context.Context, memorystore.ProjectionSources) bool {
	return !s.revoked
}

func TestActorGeminiRequestPrefix(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			testActorGeminiRequestPrefix(t, stream)
		})
	}
}

func testActorGeminiRequestPrefix(t *testing.T, stream bool) {
	type request struct {
		System   json.RawMessage   `json:"systemInstruction"`
		Contents []json.RawMessage `json:"contents"`
	}
	wire := make(chan request, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		wire <- body
		w.Header().Set("Content-Type", "application/json")
		last := string(body.Contents[len(body.Contents)-1])
		if strings.Contains(last, `"text":"fail"`) {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"message":"invalid test request"}}`)
			return
		}
		// A preserved prefix can have unknown or zero cache reads, and even
		// a changed first item can have a provider-reported partial hit.
		cache := ""
		switch {
		case strings.Contains(last, `"text":"retry"`):
			cache = `,"cachedContentTokenCount":0`
		case strings.Contains(last, `"text":"change"`):
			cache = `,"cachedContentTokenCount":75`
		}
		answer := `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],` +
			`"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":1,"totalTokenCount":101` + cache + `}}`
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", answer)
			return
		}
		fmt.Fprint(w, answer)
	}))
	defer server.Close()
	const model = "gemini-3.8-flash"
	provider, err := llm.NewProvider(&llm.ProviderConfig{Type: "gemini", Name: "local", DefaultModel: model, BaseURL: server.URL})
	require.NoError(t, err)
	rt := llm.NewLLMRuntime(&llm.RuntimeConfig{DefaultProvider: "local", DefaultModel: model})
	require.NoError(t, rt.RegisterProvider("local", provider))
	a := agent.NewAgentWithLLM(&agent.Config{Name: "prefix", Provider: "local", Model: model,
		UserContext: prompt.SessionUserContext{Workspace: "workspace rules", Environment: "frozen environment"},
		Options:     map[string]any{"context_project_memory": false, "disable_retries": true, "tool_base_path": t.TempDir(), "stream": stream},
	}, nil, rt)
	defer a.Close()
	memory := &prefixMemoryStore{}
	a.GetContextManager().ProjectMemory = memory
	bus := events.NewBus()
	a.SetEventBus(bus)
	finished := make(chan map[string]any, 10)
	bus.Subscribe("llm.request.finished", func(e events.Event) { finished <- e.Payload })
	store := newTestSQLiteSessionStorage(t, nil)
	session := NewSession("prefix-test")
	session.UpdateTitle("fixed title")
	require.NoError(t, store.Save(t.Context(), session))
	states := NewInMemoryRuntimeStore(64)
	actor, err := NewSessionActor(session.ID, SessionActorConfig{
		Agent: a, LLMRuntime: rt, SessionStore: store, StateStore: states, EventStore: states,
		EventBus: bus, CheckpointInterval: -1, TurnDigestSink: historyIdentitySink{},
	})
	require.NoError(t, err)
	defer actor.Stop()
	debug := make(chan map[string]any, 10)
	ctx := llm.WithHTTPDebugReporter(t.Context(), func(e llm.HTTPDebugEvent) {
		if e.Phase == "request" {
			debug <- e.RequestMetadata
		}
	})
	directoryText := "team directory"
	send := func(text string) (request, map[string]any) {
		t.Helper()
		directory := prompt.NewInstructionMessage(types.InstructionScopeSession, "team_directory", directoryText)
		_, err := actor.SubmitPrompt(ctx, text, nil, SubmitPromptOption{TurnSystemMessages: []types.Message{*directory}})
		if text == "fail" {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
		require.Len(t, wire, 1)
		require.Len(t, finished, 1)
		require.Len(t, debug, 1)
		body, result, metadata := <-wire, <-finished, <-debug
		diagnostics := llm.HTTPDebugRequestDiagnostics(metadata)
		if text == "retry" {
			// Withdrawal rotates the durable key, not the comparison window.
			require.Equal(t, 1, metadata["prompt_cache_epoch"])
		}
		require.Equal(t, len(body.Contents), diagnostics["contents_count"])
		require.NotEmpty(t, diagnostics["systemInstruction_sha256"])
		require.Contains(t, string(body.System), directoryText)
		require.Equal(t, 1, strings.Count(string(body.System), "team directory"))
		require.NotContains(t, string(body.System), "mem_")
		for _, item := range body.Contents {
			require.NotContains(t, string(item), "team directory")
		}
		require.Contains(t, string(body.Contents[0]), "workspace rules")
		require.Contains(t, string(body.Contents[0]), "frozen environment")
		for _, key := range []string{"prefix_reason", "prefix_previous_request_id", "prefix_items",
			"previous_items", "prefix_first_changed_index", "prefix_first_changed_part"} {
			require.Equal(t, result[key], diagnostics[key], "%s: %s", text, key)
		}
		return body, result
	}
	one, cold := send("first")
	require.Equal(t, "cold", cold["prefix_reason"])
	require.Contains(t, string(one.Contents[0]), "mem_stable")
	require.Contains(t, string(one.Contents[0]), "mem_old")
	two, repeated := send("same selection")
	require.Equal(t, one.Contents, two.Contents[:len(one.Contents)])
	require.Equal(t, "prefix_preserved", repeated["prefix_reason"])
	require.Equal(t, len(one.Contents), repeated["prefix_items"])
	require.Equal(t, cold["llm_request_id"], repeated["prefix_previous_request_id"])
	require.Equal(t, "not_reported_by_provider", repeated["usage_cache_status"])
	require.Equal(t, false, repeated["usage_cache_read_reported"])
	require.NotContains(t, repeated, "usage_cache_hit_ratio")
	_, failed := send("fail")
	require.Equal(t, "prefix_preserved", failed["prefix_reason"])
	require.Equal(t, repeated["llm_request_id"], failed["prefix_previous_request_id"])
	retry, retried := send("retry")
	require.Equal(t, two.Contents, retry.Contents[:len(two.Contents)])
	require.Equal(t, "prefix_preserved", retried["prefix_reason"])
	require.Equal(t, len(two.Contents), retried["previous_items"])
	require.Equal(t, len(two.Contents), retried["prefix_items"])
	require.Equal(t, repeated["llm_request_id"], retried["prefix_previous_request_id"])
	require.Equal(t, "reported_zero", retried["usage_cache_status"])
	require.Equal(t, true, retried["usage_cache_read_reported"])
	require.Equal(t, 0.0, retried["usage_cache_hit_ratio"])
	changed, delta := send("change")
	require.Equal(t, "input_changed", delta["prefix_reason"])
	require.Equal(t, 0, delta["prefix_first_changed_index"])
	// Workspace, environment, original question and durable memory still match.
	require.Equal(t, 4, delta["prefix_first_changed_part"])
	require.Equal(t, "hit", delta["usage_cache_status"])
	require.Equal(t, 75, delta["usage_cache_read_tokens"])
	require.Equal(t, 0.75, delta["usage_cache_hit_ratio"])
	require.Contains(t, string(changed.Contents[0]), "mem_stable")
	require.Contains(t, string(changed.Contents[len(changed.Contents)-1]), "mem_new")
	for _, item := range changed.Contents {
		require.NotContains(t, string(item), "mem_old")
	}
	again, same := send("change repeated")
	require.Equal(t, changed.Contents, again.Contents[:len(changed.Contents)])
	require.Equal(t, "prefix_preserved", same["prefix_reason"])

	// Returning to the original selection must compare against the last
	// successful request, not against an older request with the same recall.
	back, partial := send("original selection")
	index := len(changed.Contents) - 1
	require.Positive(t, index)
	require.Equal(t, again.Contents[:index], back.Contents[:index])
	require.Equal(t, same["llm_request_id"], partial["prefix_previous_request_id"])
	require.Equal(t, len(again.Contents), partial["previous_items"])
	require.Equal(t, "input_changed", partial["prefix_reason"])
	require.Equal(t, index, partial["prefix_items"])
	require.Equal(t, index, partial["prefix_first_changed_index"])
	require.Equal(t, 1, partial["prefix_first_changed_part"])
	require.Contains(t, string(back.Contents[len(back.Contents)-1]), "mem_old")
	require.Equal(t, "not_reported_by_provider", partial["usage_cache_status"])

	revoked, removed := send("revoke")
	require.Equal(t, "input_changed", removed["prefix_reason"])
	require.Equal(t, 0, removed["prefix_first_changed_index"])
	require.Equal(t, 3, removed["prefix_first_changed_part"])
	for _, item := range revoked.Contents {
		require.NotContains(t, string(item), "mem_")
	}
	require.Equal(t, 8, memory.selections, "every new turn must run selection")

	// After a committed compaction, compare only within the new window.
	// A directory refresh changes the layout, not the Gemini user parts.
	compact, status, err := actor.Compact(ctx, compactruntime.ModeDeterministic)
	require.NoError(t, err)
	require.NotNil(t, compact, status.Reason)
	compacted, fresh := send("after compact")
	require.Equal(t, "cold", fresh["prefix_reason"])
	require.NotContains(t, fresh, "prefix_previous_request_id")
	directoryText = "updated team directory"
	updated, layout := send("directory changed")
	require.Equal(t, compacted.Contents, updated.Contents[:len(compacted.Contents)])
	require.Equal(t, fresh["llm_request_id"], layout["prefix_previous_request_id"])
	require.Equal(t, "layout_changed", layout["prefix_reason"])
	require.Equal(t, 0, layout["prefix_items"])
	require.NotContains(t, layout, "prefix_first_changed_index")
	require.NotContains(t, layout, "prefix_first_changed_part")
	_, preserved := send("directory unchanged")
	require.Equal(t, layout["llm_request_id"], preserved["prefix_previous_request_id"])
	require.Equal(t, "prefix_preserved", preserved["prefix_reason"])

	canonical, err := store.loadCanonicalMessagesReadOnly(ctx, session.ID)
	require.NoError(t, err)
	require.NotEmpty(t, canonical)
	for _, msg := range canonical {
		require.False(t, types.IsProjectMemoryProjection(msg))
		require.False(t, prompt.IsSessionUserContext(msg))
		require.NotContains(t, msg.Content, "team directory")
		require.NotContains(t, msg.Content, "mem_")
		require.NotEqual(t, "fail", msg.Content)
	}

	// An actual rewind, unlike withdrawing a failed input, replaces the window.
	require.NoError(t, actor.applyConversationPrefix(ctx, 2))
	_, reset := send("after rewind")
	require.Equal(t, "cold", reset["prefix_reason"])
	require.NotContains(t, reset, "prefix_previous_request_id")
}
