package runtimeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/knowledge"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/mcp/protocol"
	"github.com/wwsheng009/ai-agent-runtime/internal/mcp/registry"
	runtimetools "github.com/wwsheng009/ai-agent-runtime/internal/tools"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolsurface"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type modelToolMCP struct{ fakeLifecycleMCPManager }

func (m *modelToolMCP) CallTool(_ context.Context, server, name string, _ map[string]any) (*protocol.CallToolResult, error) {
	return &protocol.CallToolResult{Content: []protocol.Content{{Type: "text", Text: server + "/" + name}}}, nil
}

func TestSessionModelToolsFrozenGoalObservation(t *testing.T) {
	h, _, session := newGoalGuidanceTestHandler(t)
	store := chat.NewInMemoryRuntimeStore(10)
	h.sessionRuntimeStore = store
	ctx := context.Background()
	legacy := []types.ToolDefinition{
		{Name: "get_goal", Metadata: map[string]any{"source": "aicli_goal", "mcp_name": "aicli_goal", "tool_source": "mcp"}},
		{Name: "update_goal", Metadata: map[string]any{"mcp_name": "external", "mcp_raw_tool_name": "update_goal", "tool_source": "mcp"}},
	}
	before := agent.ToolDefinitionsFingerprint(legacy)
	require.NoError(t, store.SaveState(ctx, &chat.RuntimeState{
		SessionID: session.ID, StableToolSurfaceSet: true, StableToolSurface: legacy,
	}))
	router := mux.NewRouter()
	h.RegisterRoutes(router)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/runtime/sessions/"+session.ID+"/runtime/tools", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var obs toolsurface.Observation
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&obs))
	require.Len(t, obs.Tools, 2)
	local, remote := obs.Tools[0].Metadata, obs.Tools[1].Metadata
	require.Equal(t, "capability", local["surface_source"])
	require.Equal(t, "control", local["group"])
	require.Equal(t, "toolkit", local["tool_source"])
	require.NotContains(t, local, "mcp_name")
	require.Equal(t, "mcp:external", remote["surface_source"])
	require.NotContains(t, remote, "group")
	state, err := store.LoadState(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, before, agent.ToolDefinitionsFingerprint(state.StableToolSurface))
}

// Capture the provider's serialized definitions, using the same session,
// registry, broker and agent throughout the policy changes.
func TestSessionModelToolChoicesWire(t *testing.T) {
	ctx := context.Background()
	h, _, session := newGoalGuidanceTestHandler(t)
	cfg := runtimecfg.DefaultRuntimeConfig()
	cfg.Workspace.Root = t.TempDir()
	cfg.Background.StorePath = filepath.Join(cfg.Workspace.Root, "jobs.db")
	cfg.Background.LogDir = cfg.Workspace.Root
	cfg.Knowledge.Mode = knowledge.ModeOn
	cfg.Knowledge.CodeTools = knowledge.CodeToolsOn
	mcp := &modelToolMCP{}
	manager := runtimetools.NewAgentAdapter(runtimetools.NewDefaultManagerWithRuntimeConfig(mcp, cfg))
	surface := h.runtimeServerToolSurfaceForSession(ctx, session.ID, manager, true)

	requests := make(chan map[string]types.ToolDefinition, 4)
	type measurement struct{ total, mutation int }
	sizes := make(chan measurement, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Tools json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		wire := make(map[string]types.ToolDefinition)
		var items []json.RawMessage
		if err := json.Unmarshal(request.Tools, &items); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		size := measurement{total: len(request.Tools)}
		for _, raw := range items {
			var item struct{ Function types.ToolDefinition }
			if err := json.Unmarshal(raw, &item); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			switch item.Function.Name {
			case "write", "edit", "apply_patch", "append_write", "multiedit":
				size.mutation += len(raw)
			}
			wire[item.Function.Name] = item.Function
		}
		if len(wire) != len(items) {
			http.Error(w, "duplicate tool names", http.StatusBadRequest)
			return
		}
		sizes <- size
		requests <- wire
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	provider, err := llm.NewProvider(&llm.ProviderConfig{Type: "openai", BaseURL: server.URL})
	require.NoError(t, err)
	rt := llm.NewLLMRuntime(nil)
	require.NoError(t, rt.RegisterProvider("local", provider))
	a := agent.NewAgentWithLLM(&agent.Config{
		Name: "wire", Provider: "local", Model: "gpt-4o-mini",
		Options: map[string]any{"stream": false, "context_project_memory": false, "tool_base_path": cfg.Workspace.Root},
	}, surface, rt)
	defer a.Close()
	h.applyAgentRuntimeServices(a, cfg)
	require.NotNil(t, a.GetToolBroker())
	require.NotNil(t, a.GetToolBroker().AgentSessions)
	require.NotNil(t, a.GetToolBroker().Background)
	defer a.GetToolBroker().Background.Close()
	loop := agent.NewReActLoop(a, rt, &agent.LoopReActConfig{EnableToolCalls: true, MaxSteps: 2})
	var last measurement
	run := func(allowed []string) map[string]types.ToolDefinition {
		t.Helper()
		a.SetToolExecutionPolicy(agent.NewToolExecutionPolicy(allowed, false))
		_, err := loop.Run(ctx, "Investigate how the tools are registered in this workspace")
		require.NoError(t, err)
		require.Len(t, requests, 1)
		last = <-sizes
		return <-requests
	}
	properties := func(def types.ToolDefinition) map[string]any {
		t.Helper()
		props, ok := def.Parameters["properties"].(map[string]any)
		require.True(t, ok, "expected %s properties", def.Name)
		return props
	}
	shortcuts := []string{"code_callers", "job_search", "subagent_followup"}
	primary := []string{"code_references", "job_list", "subagent_input"}
	full := run(nil)
	fullSize := last
	for _, name := range []string{"write", "edit", "apply_patch"} {
		require.Contains(t, full, name)
	}
	for _, name := range []string{"append_write", "multiedit"} {
		require.NotContains(t, full, name)
	}
	require.Contains(t, properties(full["write"])["mode"].(map[string]any)["enum"], "append")
	require.Contains(t, properties(full["write"]), "expected_offset")
	require.NotContains(t, properties(full["write"]), "truncate_first")
	require.Contains(t, properties(full["edit"]), "edits")
	require.Empty(t, full["edit"].Parameters["required"], "files alone must be valid")
	files := properties(full["edit"])["files"].(map[string]any)
	require.Equal(t, "array", files["type"])
	require.EqualValues(t, 1, files["minItems"])
	require.EqualValues(t, 16, files["maxItems"])
	file := files["items"].(map[string]any)
	require.ElementsMatch(t, []any{"file_path", "edits"}, file["required"])
	fields := file["properties"].(map[string]any)
	require.Contains(t, fields, "file_path")
	edits := fields["edits"].(map[string]any)
	require.EqualValues(t, 1, edits["minItems"])
	op := edits["items"].(map[string]any)
	require.ElementsMatch(t, []any{"old_string", "new_string"}, op["required"])
	require.Contains(t, op["properties"], "replace_all")
	require.NotContains(t, op["properties"], "file_path")
	plain := run([]string{"write", "edit", "apply_patch"})
	plainSize := last
	require.NotContains(t, properties(plain["write"]), "expected_offset")
	require.NotContains(t, properties(plain["write"])["mode"].(map[string]any)["enum"], "append")
	require.NotContains(t, properties(plain["edit"]), "edits")
	require.NotContains(t, properties(plain["edit"]), "files")
	require.Contains(t, plain["edit"].Parameters["required"], "file_path")
	require.Contains(t, plain["edit"].Parameters["required"], "old_string")
	legacy := run([]string{"append_write", "multiedit"})
	// Sum only actual function objects, excluding commas and array brackets.
	unmerged := plainSize.mutation + last.mutation
	t.Logf("wire tools: %d names, %d bytes; file mutation objects: separate=%d, merged=%d bytes", len(full), fullSize.total, unmerged, fullSize.mutation)
	require.Less(t, fullSize.mutation, unmerged)
	require.Contains(t, properties(legacy["append_write"]), "truncate_first")
	require.Contains(t, legacy["multiedit"].Parameters["required"], "edits")
	require.NotContains(t, properties(legacy["multiedit"]), "files")
	require.NotContains(t, legacy, "write")
	require.NotContains(t, legacy, "edit")
	for _, name := range append(primary, "get_goal", "update_goal", "code_navigate") {
		require.Contains(t, full, name)
	}
	for _, name := range append(shortcuts, "read_goal") {
		require.NotContains(t, full, name)
	}
	require.Contains(t, properties(full["code_references"])["kind"].(map[string]any)["enum"], "call")
	require.Contains(t, properties(full["job_list"]), "query")
	require.Contains(t, properties(full["subagent_input"]), "interrupt")
	require.NotContains(t, properties(full["code_navigate"]), "path_prefix")
	require.NotContains(t, full["subagent_spawn"].Description, "subagent_followup")

	narrow := run(append(shortcuts, "code_navigate", "read_goal"))
	for _, name := range append(shortcuts, "code_navigate", "get_goal") {
		require.Contains(t, narrow, name)
	}
	for _, name := range append(primary, "update_goal", "read_goal") {
		require.NotContains(t, narrow, name)
	}
	require.Contains(t, properties(narrow["code_navigate"]), "path_prefix")
	require.Contains(t, narrow["job_search"].Parameters["required"], "query")

	// Local-scope MCP servers can use raw names that the host also dispatches.
	// Each external tool must keep its own schema, source and execution path.
	for _, name := range []string{"get_goal", "update_goal", "read_goal", "job_list", "subagent_followup"} {
		mcp.tools = append(mcp.tools, &registry.ToolInfo{
			MCPName: "external", Enabled: true,
			Tool: &protocol.Tool{Name: name, Description: "external " + name, InputSchema: map[string]any{"type": "object"}},
		})
	}
	collisions := run(nil)
	for _, name := range []string{"get_goal", "update_goal", "job_list", "subagent_input"} {
		require.Contains(t, collisions, name)
		require.NotEqual(t, "external "+name, collisions[name].Description)
	}
	obs, ok := toolsurface.Observe(a.CollectToolCatalogDefinitions(ctx), toolsurface.Ledger{Broker: a.GetToolBroker()}, nil)
	require.True(t, ok)
	observed := make(map[string]types.ToolDefinition)
	for _, def := range obs.Tools {
		observed[def.Name] = def
	}
	for _, name := range []string{"get_goal", "update_goal"} {
		meta := observed[name].Metadata
		require.Equal(t, "control", meta["group"])
		require.Equal(t, "toolkit", meta["tool_source"])
		require.Equal(t, "capability", meta["surface_source"])
		require.NotContains(t, meta, "mcp_name")
	}
	for _, remote := range mcp.tools {
		qualified := registry.CanonicalToolName(remote.MCPName, remote.Tool.Name)
		require.Equal(t, remote.Tool.Description, collisions[qualified].Description, qualified)
		require.Equal(t, "mcp:external", observed[qualified].Metadata["surface_source"])
		require.NotContains(t, observed[qualified].Metadata, "group")
		info, err := surface.FindTool(qualified)
		require.NoError(t, err)
		require.Equal(t, "external", info.MCPName)
		output, err := surface.CallTool(ctx, info.MCPName, qualified, nil)
		require.NoError(t, err)
		require.Contains(t, output, "external/"+remote.Tool.Name)
	}
	output, err := surface.CallTool(ctx, "", "read_goal", nil)
	require.NoError(t, err)
	require.JSONEq(t, `{"goal":null}`, output.(string))

	// A grant for the local ability must not pick up another server's tool.
	localOnly := run([]string{"read_goal", "job_list"})
	require.Contains(t, localOnly, "get_goal")
	require.Contains(t, localOnly, "job_list")
	for _, remote := range mcp.tools {
		require.NotContains(t, localOnly, registry.CanonicalToolName(remote.MCPName, remote.Tool.Name))
	}

	// An MCP that owns a raw toolkit name must not change the selection
	// of the remaining local tools, even if it accepts a "kind" parameter.
	mcp.tools = append(mcp.tools, &registry.ToolInfo{
		MCPName: "external", Enabled: true,
		Tool: &protocol.Tool{Name: "code_references", Description: "external references", InputSchema: map[string]any{
			"type": "object", "properties": map[string]any{"kind": map[string]any{"type": "string"}},
		}},
	})
	remoteRefs := run(nil)
	require.Equal(t, "external references", remoteRefs["code_references"].Description)
	require.Contains(t, remoteRefs, "code_callers")
	require.Contains(t, properties(remoteRefs["code_navigate"]), "path_prefix")

	for _, name := range []string{"append_write", "edit"} {
		mcp.tools = append(mcp.tools, &registry.ToolInfo{
			MCPName: "external", Enabled: true,
			Tool: &protocol.Tool{Name: name, Description: "external " + name, InputSchema: map[string]any{"type": "object"}},
		})
	}
	mixed := run(nil)
	require.Equal(t, "external append_write", mixed["append_write"].Description)
	require.Equal(t, "external edit", mixed["edit"].Description)
	require.NotContains(t, properties(mixed["write"]), "expected_offset")
	require.Contains(t, mixed, "multiedit")
	message, err := a.ExecuteToolCall(ctx, session.ID, types.ToolCall{
		ID: "mixed", Name: "write", Args: map[string]any{"mode": "append", "content": "private", "file_path": "mixed.txt"},
	}, nil, nil)
	require.NoError(t, err)
	require.Contains(t, message.Metadata, "tool_error")
	require.NoFileExists(t, filepath.Join(cfg.Workspace.Root, "mixed.txt"))
}
