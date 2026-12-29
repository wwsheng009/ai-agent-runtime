package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	runtimetools "github.com/wwsheng009/ai-agent-runtime/internal/tools"
)

func TestMemoryCitationStreamSplits(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"A<agent-memory-citation><entry id='x'/></agent-memory-citation>B", "AB"},
		{"α<AGENT-MEMORY-CITATION x='1'>private</AGENT-MEMORY-CITATION >β", "αβ"},
		{"ok<agent-memory-citation><entry id='secret'/>", "ok"},
		{"x < y && <a> > 1<ag", "x < y && <a> > 1<ag"},
		{"<agent-memory-citation>x</agent-memory-citation>ok<agent-memory-citation>y</agent-memory-citation>", "ok"},
		{"A<agent-memory-citation><agent-memory-citation>x</agent-memory-citation>private</agent-memory-citation>B", "AB"},
		{"A<agent-memory-citation><!-- </agent-memory-citation> -->private</agent-memory-citation>B", "AB"},
		{"A<agent-memory-citation><![CDATA[</agent-memory-citation>]]>private</agent-memory-citation>B", "AB"},
		{"A<agent-memory-citation><?pi </agent-memory-citation> ?>private</agent-memory-citation>B", "AB"},
		{"A<agent-memory-citation><!-- </agent-memory-citation> private", "A"},
		{"A<agent-memory-citation>x</agent-memory-citation \t\n>B<ag", "AB<ag"},
	} {
		require.Equal(t, tc.want, memorystore.ParseMemoryCitations(tc.raw, nil).CleanText, tc.raw)
		var singleByte memorystore.CitationFilter
		var visible strings.Builder
		for i := 0; i < len(tc.raw); i++ {
			visible.WriteString(singleByte.Push(tc.raw[i : i+1]))
		}
		visible.WriteString(singleByte.Finish())
		require.Equal(t, tc.want, visible.String(), tc.raw)
		for i := 0; i <= len(tc.raw); i++ {
			var stream memorystore.CitationFilter
			got := stream.Push(tc.raw[:i]) + stream.Push(tc.raw[i:]) + stream.Finish()
			require.Equal(t, tc.want, got, "split %d", i)
			require.Equal(t, "retry", stream.Push("retry"))
		}
	}
}

func TestMemoryCitationStreamCreditsOnlyExplicitSentIDs(t *testing.T) {
	for _, tc := range []struct {
		status  string
		chunks  []string
		invalid int
	}{
		{"cited", []string{"<ag", `ent-memory-citation><entry id="ID"/>`, `<entry id="unknown"/></agent-memory-cita`, "tion>"}, 1},
		{"omitted", nil, 0},
		{"no_valid_entry", []string{`<agent-memory-citation><entry id="unknown"/><entry id="unknown"/></agent-memory-citation>`}, 1},
		{"malformed", []string{`<agent-memory-citation><entry id="" id="ID"/></agent-memory-citation>`}, 0},
		{"malformed", []string{`<agent-memory-citation><entry id="ID"/><agent-memory-`, "citation></agent-memory-citation>", "private</agent-memory-citation>"}, 0},
	} {
		t.Run(tc.status, func(t *testing.T) {
			checkMemoryCitationStream(t, tc.status, tc.chunks, tc.invalid)
		})
	}
}

func checkMemoryCitationStream(t *testing.T, status string, chunks []string, invalid int) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := memorystore.New(memorystore.Config{ProjectRoot: root, Mode: "on", InjectionMode: "hybrid"})
	require.NoError(t, err)
	defer store.Close()
	note, err := store.Append(memorystore.AppendNoteOptions{Text: "Use cerulean packaging for the quartzmarker.", Kind: "decision"})
	require.NoError(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memoryWireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		body, _ := json.Marshal(req.Messages)
		if !strings.Contains(string(body), note.ID) || !strings.Contains(string(body), "private footer") {
			t.Error("missing citation guidance or entry id")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, delta := range append([]string{"cerulean"}, chunks...) {
			data, _ := json.Marshal(strings.ReplaceAll(delta, "ID", note.ID))
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s}}]}\n\n", data)
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	provider, err := llm.NewProvider(&llm.ProviderConfig{Type: "openai", BaseURL: server.URL})
	require.NoError(t, err)
	rt := llm.NewLLMRuntime(nil)
	require.NoError(t, rt.RegisterProvider("local", provider))
	a := NewAgentWithLLM(&Config{Name: "citation", Provider: "local", Model: "gpt-4o-mini", Options: map[string]any{"tool_base_path": root, "context_project_memory": false, "stream": true}}, nil, rt)
	defer a.Close()
	a.GetContextManager().ProjectMemory = store
	bus := events.NewBus()
	var evidence map[string]any
	var visible, deltas strings.Builder
	bus.Subscribe("llm.request.finished", func(e events.Event) { evidence, _ = e.Payload["project_memory"].(map[string]any) })
	bus.Subscribe("assistant_delta", func(e events.Event) { deltas.WriteString(e.Payload["content"].(string)) })
	a.SetEventBus(bus)
	loop := NewReActLoop(a, rt, &LoopReActConfig{MaxSteps: 2, StreamSink: func(c llm.StreamChunk) {
		if c.Type == llm.EventTypeText {
			visible.WriteString(c.Content)
		}
	}})
	session := newTestHistorySession("citation-session")
	_, err = loop.RunWithSession(ctx, "What packaging does quartzmarker use?", session)
	require.NoError(t, err)
	require.Equal(t, "cerulean", visible.String())
	require.Equal(t, "cerulean", deltas.String())
	history := session.GetMessages()
	require.Equal(t, "cerulean", history[len(history)-1].Content)
	require.Equal(t, status, evidence["citation_status"], "%v", evidence)
	require.Equal(t, invalid, evidence["invalid_citation_count"])
	require.NotContains(t, fmt.Sprint(evidence), "unknown")
	got, err := store.GetRecord(ctx, note.ID)
	require.NoError(t, err)
	rows, err := store.ListUsage(ctx, memorystore.UsageFilter{MemoryID: note.ID})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	if status == "cited" {
		require.Equal(t, []string{note.ID}, evidence["cited_ids"])
		require.Equal(t, 1, got.UseCount)
		require.Equal(t, memorystore.UsageCited, rows[0].UseKind)
	} else {
		require.Empty(t, evidence["cited_ids"])
		require.Zero(t, got.UseCount)
		require.Equal(t, memorystore.UsageInjectedOnly, rows[0].UseKind)
	}
}

func TestMemoryCitationAfterReadWithoutInjectedRecords(t *testing.T) {
	ctx := context.Background()
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Workspace.Root = t.TempDir()
	cfg.Memory.Mode = "on"
	cfg.Memory.Tools.Enabled = true
	store, err := memorystore.New(memorystore.Config{ProjectRoot: cfg.Workspace.Root, Mode: "on"})
	require.NoError(t, err)
	defer store.Close()
	note, err := store.Append(memorystore.AppendNoteOptions{Text: "Package quartzmarker in cerulean.", Kind: "decision"})
	require.NoError(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req memoryWireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 {
			t.Error("invalid request")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "user" {
			guided := false
			for _, tool := range req.Tools {
				if tool.Function.Name == "memory_read" && strings.Contains(tool.Function.Description, "<agent-memory-citation>") {
					guided = true
				}
			}
			body, _ := json.Marshal(req.Messages)
			if !guided || strings.Contains(string(body), note.ID) {
				t.Error("expected citation guidance on memory_read with no automatic injection")
			}
			fmt.Fprintf(w, `{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[
				{"id":"read-1","type":"function","function":{"name":"memory_read","arguments":"{\"id\":\"%s\"}"}}
			]}}]}`, note.ID)
			return
		}
		if last.Role != "tool" || !strings.Contains(string(last.Content), "cerulean") {
			t.Error("missing read result")
		}
		fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"cerulean<agent-memory-citation><entry id='%s'/></agent-memory-citation>"},"finish_reason":"stop"}]}`, note.ID)
	}))
	defer server.Close()
	provider, err := llm.NewProvider(&llm.ProviderConfig{Type: "openai", BaseURL: server.URL})
	require.NoError(t, err)
	rt := llm.NewLLMRuntime(nil)
	require.NoError(t, rt.RegisterProvider("local", provider))
	manager := runtimetools.NewAgentAdapter(runtimetools.NewDefaultManagerWithRuntimeConfig(nil, cfg))
	a := NewAgentWithLLM(&Config{Name: "read", Provider: "local", Model: "gpt-4o-mini", Options: map[string]any{
		"tool_base_path": cfg.Workspace.Root, "context_project_memory": false, "context_project_memory_tokens": 0, "stream": false,
	}}, manager, rt)
	defer a.Close()
	a.GetContextManager().ProjectMemory = store
	a.SetToolExecutionPolicy(memoryTemplatePolicy(t, "default"))
	loop := NewReActLoop(a, rt, &LoopReActConfig{MaxSteps: 2, EnableToolCalls: true})
	session := newTestHistorySession("read-only")
	_, err = loop.RunWithSession(ctx, "Check the packaging decision.", session)
	require.NoError(t, err)
	history := session.GetMessages()
	require.Equal(t, "cerulean", history[len(history)-1].Content)
	usage, err := store.ListUsage(ctx, memorystore.UsageFilter{MemoryID: note.ID, Limit: 10})
	require.NoError(t, err)
	var kinds []memorystore.UsageKind
	for _, record := range usage {
		kinds = append(kinds, record.UseKind)
	}
	require.ElementsMatch(t, []memorystore.UsageKind{memorystore.UsageRead, memorystore.UsageCited}, kinds)
}
