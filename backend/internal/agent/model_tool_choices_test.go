package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolsurface"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestModelToolChoicesRespectAvailabilityAndSource(t *testing.T) {
	for _, pair := range []struct{ primary, option, shortcut, source string }{
		{"code_references", "kind", "code_callers", toolresult.SourceToolkit},
		{"job_list", "query", "job_search", toolresult.SourceBroker},
		{"subagent_input", "interrupt", "subagent_followup", toolresult.SourceBroker},
	} {
		t.Run(pair.primary, func(t *testing.T) {
			primary := types.ToolDefinition{Name: pair.primary,
				Metadata:   map[string]any{"tool_source": pair.source},
				Parameters: map[string]any{"properties": map[string]any{pair.option: map[string]any{}}}}
			shortcut := types.ToolDefinition{Name: pair.shortcut, Metadata: map[string]any{"tool_source": pair.source}}
			both := []types.ToolDefinition{shortcut, primary}
			got := optimizeModelToolSurface(both)
			require.Len(t, got, 1)
			require.Equal(t, pair.primary, got[0].Name)
			require.Equal(t, got, optimizeModelToolSurface(got))
			require.Equal(t, pair.shortcut, optimizeModelToolSurface(both[:1])[0].Name)
			for _, index := range []int{0, 1} {
				remote := append([]types.ToolDefinition{}, both...)
				remote[index].Metadata = map[string]any{"mcp_name": "external"}
				require.Len(t, optimizeModelToolSurface(remote), 2)
			}
			both[1].Parameters = nil
			require.Len(t, optimizeModelToolSurface(both), 2)
			both[1].Parameters = map[string]any{"properties": map[string]any{pair.option: map[string]any{"type": "integer"}}}
			require.Len(t, optimizeModelToolSurface(both), 2)
			if pair.primary == "code_references" {
				for _, enum := range []any{[]string{"reference"}, []any{"reference"}} {
					both[1].Parameters = map[string]any{"properties": map[string]any{"kind": map[string]any{"enum": enum}}}
					require.Len(t, optimizeModelToolSurface(both), 2)
				}
			}
		})
	}
}

func TestModelToolChoicesNavigationKeepsFallbackAndOriginalSchema(t *testing.T) {
	props := map[string]any{"direction": map[string]any{"description": "refs"}, "path_prefix": map[string]any{}}
	nav := types.ToolDefinition{Name: "code_navigate", Parameters: map[string]any{"properties": props}}
	refs := types.ToolDefinition{Name: "code_references", Parameters: map[string]any{"properties": map[string]any{"kind": map[string]any{}}}}
	got := optimizeModelToolSurface([]types.ToolDefinition{nav, refs})[0]
	projected := got.Parameters["properties"].(map[string]any)
	require.NotContains(t, projected, "path_prefix")
	require.Equal(t, []string{"definition", "members"}, projected["direction"].(map[string]any)["enum"])
	require.Contains(t, props, "path_prefix")
	require.Equal(t, nav.Parameters, optimizeModelToolSurface([]types.ToolDefinition{nav})[0].Parameters)
}

func TestModelToolChoicesFrozenGoalSourceAndLegacyJobList(t *testing.T) {
	a := NewAgent(&Config{Name: "resume"}, nil)
	defer a.Close()
	loop := NewReActLoop(a, llm.NewLLMRuntime(nil), &LoopReActConfig{EnableToolCalls: true})
	legacy := []types.ToolDefinition{
		{Name: "get_goal", Metadata: map[string]any{"source": "aicli_goal", "mcp_name": "aicli_goal", "tool_source": "mcp"}},
		{Name: "update_goal", Metadata: map[string]any{"mcp_name": "aicli_goal", "mcp_raw_tool_name": "update_goal", "tool_source": "mcp"}},
		{Name: "job_list", Metadata: map[string]any{"tool_source": "broker"}, Parameters: map[string]any{"type": "object"}},
		{Name: "job_search", Metadata: map[string]any{"tool_source": "broker"}},
	}
	snapshot := &testSessionStableToolSurfaceSnapshot{set: true, tools: legacy}
	ctx := WithTurnToolSurfaceSnapshot(context.Background(), snapshot)
	before := ToolDefinitionsFingerprint(legacy)
	tools, frozen, removed, err := loop.resolveAvailableTools(ctx, "resume", nil)
	require.NoError(t, err)
	require.True(t, frozen)
	require.Empty(t, removed)
	require.Equal(t, []string{"get_goal", "update_goal", "job_list", "job_search"}, toolDefinitionNames(tools))
	require.Equal(t, "toolkit", tools[0].Metadata["tool_source"])
	require.NotContains(t, tools[0].Metadata, "mcp_name")
	require.Equal(t, legacy[1], tools[1])
	sources := toolsurface.SummarizeSources(tools, loop.toolSurfaceLedger())
	require.Equal(t, "capability", sources["get_goal"])
	require.Equal(t, "mcp:aicli_goal", sources["update_goal"])
	narrow, err := loop.getAvailableTools(ctx, "resume", []string{"read_goal", "job_search"})
	require.NoError(t, err)
	require.Equal(t, []string{"get_goal", "job_search"}, toolDefinitionNames(narrow))
	require.Equal(t, before, ToolDefinitionsFingerprint(snapshot.tools))
}

func TestModelToolChoicesPreserveMCPDefinitions(t *testing.T) {
	for _, name := range []string{"shell", "read", "grep", "todos", "code_callers", "job_search", "subagent_followup"} {
		t.Run(name, func(t *testing.T) {
			remote := types.ToolDefinition{
				Name: name, Description: "external",
				Parameters: map[string]any{"properties": map[string]any{"external": map[string]any{"type": "integer"}}},
				Metadata:   map[string]any{"surface_source": "mcp:external"},
			}
			got := optimizeModelToolSurface([]types.ToolDefinition{remote,
				{Name: "view"}, {Name: "bash"},
				{Name: "code_references", Parameters: map[string]any{"properties": map[string]any{"kind": map[string]any{}}}},
			})
			require.Contains(t, got, remote)
			require.Contains(t, toolDefinitionNames(got), "bash")
		})
	}
}

func TestModelToolChoicesAtSessionTurnBoundary(t *testing.T) {
	a := NewAgent(&Config{Name: "job-choices"}, nil)
	defer a.Close()
	a.SetToolBroker(&ToolBroker{})
	loop := NewReActLoop(a, llm.NewLLMRuntime(nil), &LoopReActConfig{EnableToolCalls: true})
	snapshot := &testSessionStableToolSurfaceSnapshot{refreshable: true}
	ctx := WithTurnToolSurfaceSnapshot(context.Background(), snapshot)
	choose := func(allow, whitelist []string, want string, reuse bool) []types.ToolDefinition {
		t.Helper()
		a.SetToolExecutionPolicy(NewToolExecutionPolicy(allow, false))
		tools, frozen, _, err := loop.resolveAvailableTools(ctx, "continue", whitelist)
		require.NoError(t, err)
		require.Equal(t, []string{want}, toolDefinitionNames(tools))
		require.Equal(t, reuse, frozen)
		return tools
	}
	narrow := []string{"job_search"}
	both := []string{"job_search", "job_list"}
	search := choose(narrow, nil, "job_search", false)
	require.NoError(t, snapshot.SaveTurnToolSurface(ctx, search))
	// A broadening at a new turn must pick up the broker replacement even
	// when no toolkit or MCP registration changed.
	list := choose(both, nil, "job_list", false)
	require.Contains(t, propertyNames(t, list[0]), "query")
	require.NoError(t, snapshot.SaveTurnToolSurface(ctx, list))
	choose(both, nil, "job_list", true)
	choose(both, narrow, "job_search", true)
	choose(narrow, nil, "job_search", false)
	require.Equal(t, list, snapshot.tools)

	// An old job_list schema lacks query. Only upgrade at a turn boundary.
	legacy := cloneToolDefinitions(list)
	legacy[0].Parameters["properties"] = cloneInterfaceMap(legacy[0].Parameters["properties"].(map[string]any))
	delete(legacy[0].Parameters["properties"].(map[string]any), "query")
	snapshot.tools = append(legacy, search...)
	snapshot.refreshable = false
	a.SetToolExecutionPolicy(NewToolExecutionPolicy(both, false))
	frozen, err := loop.getAvailableTools(ctx, "continue", nil)
	require.NoError(t, err)
	require.Equal(t, snapshot.tools, frozen)
	snapshot.refreshable = true
	refreshed := choose(both, nil, "job_list", false)
	require.Contains(t, propertyNames(t, refreshed[0]), "query")
	require.NotContains(t, propertyNames(t, snapshot.tools[0]), "query")
}

func TestModelToolChoicesMutationSnapshot(t *testing.T) {
	a, l, _ := mutationAgent(t)
	both := []string{"write", "append_write", "edit", "multiedit", "apply_patch"}
	plain := []string{"write", "edit"}
	old := []string{"append_write", "multiedit"}
	setPolicy := func(names []string) {
		p := NewToolExecutionPolicy(names, false)
		p.DeniedTools = map[string]bool{"artifact_read": true}
		a.SetToolExecutionPolicy(p)
	}
	setPolicy(both)
	snap := &testSessionStableToolSurfaceSnapshot{refreshable: true}
	ctx := WithTurnToolSurfaceSnapshot(context.Background(), snap)
	get := func(whitelist []string, frozen bool, names ...string) []types.ToolDefinition {
		t.Helper()
		defs, reused, _, err := l.resolveAvailableTools(ctx, "continue", whitelist)
		require.NoError(t, err)
		require.Equal(t, frozen, reused)
		require.ElementsMatch(t, names, toolDefinitionNames(defs))
		return defs
	}
	full := get(nil, false, "write", "edit", "apply_patch")
	require.Equal(t, full, optimizeModelToolSurface(full))
	require.ElementsMatch(t, toolDefinitionNames(full), toolDefinitionNames(a.CollectToolCatalogDefinitions(ctx)))
	// JSON round-trip removes all live registration identities.
	encoded, err := json.Marshal(full)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(encoded, &snap.tools))
	snap.set = true
	before := ToolDefinitionsFingerprint(snap.tools)
	get(nil, true, "write", "edit", "apply_patch")
	for _, refresh := range []bool{false, true} {
		snap.refreshable = refresh
		get(old, true, old...)
		for _, d := range get(plain, true, plain...) {
			require.False(t, toolmutation.Merged(d))
		}
		require.Equal(t, before, ToolDefinitionsFingerprint(snap.tools))
	}
	// A persisted edit+edits definition predates files but is already merged.
	// Keep it stable during continuation, then upgrade at the turn boundary.
	for _, d := range snap.tools {
		if d.Name == "edit" {
			require.True(t, toolmutation.HasEditFiles(d))
			delete(d.Parameters["properties"].(map[string]any), "files")
			d.Parameters["required"] = []any{"file_path"}
			require.True(t, toolmutation.Merged(d))
		}
	}
	before = ToolDefinitionsFingerprint(snap.tools)
	for _, refresh := range []bool{false, true} {
		snap.refreshable = refresh
		for _, d := range get(nil, !refresh, "write", "edit", "apply_patch") {
			if d.Name == "edit" {
				require.Equal(t, refresh, toolmutation.HasEditFiles(d))
			}
		}
		require.Equal(t, before, ToolDefinitionsFingerprint(snap.tools))
	}
	setPolicy(plain)
	narrow := get(nil, false, plain...)
	for _, d := range narrow {
		require.False(t, toolmutation.Merged(d))
	}
	require.NoError(t, snap.SaveTurnToolSurface(ctx, narrow))
	setPolicy(both[:4])
	for _, d := range get(nil, false, plain...) {
		require.True(t, toolmutation.Merged(d))
	}
	// A pre-upgrade list with all five original schemas stays put during
	// the active continuation, then folds at the next turn boundary.
	setPolicy(both)
	snap.tools = nil
	for _, info := range a.GetMCPManager().ListTools() {
		if !whitelistAdmits(both, info.Name) {
			continue
		}
		d := mutationDefinition(info)
		delete(d.Metadata, toolmutation.LocalKey)
		if d.Name == "write" {
			delete(d.Parameters["properties"].(map[string]any), "mode")
		}
		snap.tools = append(snap.tools, d)
	}
	snap.refreshable = false
	before = ToolDefinitionsFingerprint(snap.tools)
	get(nil, true, both...)
	snap.refreshable = true
	get(nil, false, "write", "edit", "apply_patch")
	require.Equal(t, before, ToolDefinitionsFingerprint(snap.tools))
}
