package commands

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolcore/mutatecore"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	"github.com/wwsheng009/ai-agent-runtime/internal/tools"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestCustomHandoffLocalWrite(t *testing.T) {
	root := t.TempDir()
	catalog := newAICLIFunctionCatalog("openai", nil)
	session := &ChatSession{FunctionCatalog: catalog, WorkspaceAnchor: root}
	manager := tools.NewDefaultManager(nil)
	for _, desc := range manager.ListTools() {
		if desc.Name == "write" {
			registerRuntimeBuiltinTool(catalog, manager, desc)
		}
	}
	call := types.ToolCall{ID: "doc", Name: "write", Args: map[string]any{"file_path": "custom/next.md", "content": "progress"}}
	_, _, err := catalog.ExecuteFunctionWithMeta(t.Context(), call.Name, map[string]any{"file_path": filepath.Join(root, "custom/next.md"), "content": "test"})
	require.ErrorContains(t, err, "parent directory")
	ctx := mutatecore.WithHandoffWrite(t.Context())
	session.DisableTools = true
	_, err = session.handoffWrite(ctx, "session", call, nil)
	require.Error(t, err)
	require.NoDirExists(t, filepath.Join(root, "custom"))
	session.DisableTools = false
	receipt, err := session.handoffWrite(ctx, "session", call, nil)
	require.NoError(t, err)
	require.Equal(t, mutatecore.Revision(true, "progress"), receipt["new_sha256"])
	body, err := os.ReadFile(filepath.Join(root, "custom/next.md"))
	require.NoError(t, err)
	require.Equal(t, "progress", string(body))
}

func TestFunctionCatalogMutationChoices(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sample.txt")
	c := newAICLIFunctionCatalog("openai", nil)
	s := &ChatSession{FunctionCatalog: c}
	register := func(manager *tools.Manager, only string) {
		for _, desc := range manager.ListTools() {
			if (only == "" || only == desc.Name) && toolmutation.Local(desc.Name, desc.Metadata) {
				registerRuntimeBuiltinTool(c, manager, desc)
			}
		}
	}
	register(tools.NewDefaultManager(nil), "")
	check := func(names []string, merged bool) {
		t.Helper()
		active, _ := c.SelectRequestFunctions(s, "edit the file")
		for _, selection := range []*aicliFunctionSelection{active, c.SelectStableSessionFunctions(s)} {
			require.ElementsMatch(t, names, selection.BuiltinFunctions)
			require.ElementsMatch(t, names, selection.FinalFunctionNames)
			require.Len(t, selection.Schemas, len(names))
			for _, d := range toolDefinitionsFromSelection(selection) {
				require.Equal(t, merged, toolmutation.Merged(d), "%s", d.Name)
				if d.Name == "edit" {
					require.Equal(t, merged, toolmutation.HasEditFiles(d))
				}
			}
		}
	}
	check([]string{"edit", "write"}, true)
	appendArgs := map[string]any{"mode": "append", "file_path": path, "content": "B", "expected_offset": 1}
	editArgs := map[string]any{"file_path": path, "edits": []any{map[string]any{"old_string": "AB", "new_string": "C"}}}
	_, err := c.ExecuteFunction(ctx, "write", map[string]any{"mode": "create", "file_path": path, "content": "A"})
	require.NoError(t, err)
	_, meta, err := c.ExecuteFunctionWithMeta(ctx, "write", appendArgs)
	require.NoError(t, err)
	require.Equal(t, true, meta["appended"])
	_, meta, err = c.ExecuteFunctionWithMeta(ctx, "edit", editArgs)
	require.NoError(t, err)
	require.Equal(t, 1, meta["edits_applied"])
	c.SetToolPolicy(policy.NewToolExecutionPolicy([]string{"write", "edit"}, false))
	check([]string{"edit", "write"}, false)
	_, err = c.ExecuteFunction(ctx, "write", appendArgs)
	require.ErrorContains(t, err, "append_write")
	_, err = c.ExecuteFunction(ctx, "edit", editArgs)
	require.ErrorContains(t, err, "multiedit")
	c.SetToolPolicy(policy.NewToolExecutionPolicy([]string{"append_write", "multiedit"}, false))
	check([]string{"append_write", "multiedit"}, false)
	_, err = c.ExecuteFunction(ctx, "append_write", map[string]any{"file_path": path, "content": "D"})
	require.NoError(t, err)
	c.SetToolPolicy(nil)
	register(tools.NewDefaultManager(nil), "append_write")
	_, err = c.ExecuteFunction(ctx, "write", appendArgs)
	require.ErrorContains(t, err, "same host")
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "CD", string(content))
}

func TestFunctionCatalogMutationChoicesEditFiles(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	a, b := filepath.Join(root, "a.txt"), filepath.Join(root, "b.txt")
	for _, path := range []string{a, b, outside} {
		require.NoError(t, os.WriteFile(path, []byte("A"), 0600))
	}
	c := newAICLIFunctionCatalog("openai", nil)
	c.workspaceRootResolver = func() string { return root }
	register := func(manager *tools.Manager, name string) {
		for _, d := range manager.ListTools() {
			if d.Name == name {
				registerRuntimeBuiltinTool(c, manager, d)
				return
			}
		}
		t.Fatalf("missing tool %s", name)
	}
	manager := tools.NewDefaultManager(nil)
	register(manager, "edit")
	register(manager, "multiedit")
	args := func(second string) map[string]any {
		return map[string]any{"files": []map[string]any{
			{"file_path": "a.txt", "edits": []any{map[string]any{"old_string": "A", "new_string": "B"}}},
			{"file_path": second, "edits": []any{map[string]any{"old_string": "A", "new_string": "C"}}},
		}}
	}
	ctx := t.Context()
	c.SetToolPolicy(policy.NewToolExecutionPolicy([]string{"edit"}, false))
	_, err := c.ExecuteFunction(ctx, "edit", args("b.txt"))
	require.ErrorContains(t, err, "multiedit")
	p := policy.NewToolExecutionPolicy([]string{"edit", "multiedit"}, false)
	p.Sandbox = executor.NewSandbox(&executor.SandboxConfig{Enabled: true, AllowedPaths: []string{root}})
	c.SetToolPolicy(p)
	_, err = c.ExecuteFunction(ctx, "edit", args(outside))
	require.Error(t, err)
	_, err = c.ExecuteFunction(ctx, "multiedit", args("b.txt"))
	require.Error(t, err)
	register(tools.NewDefaultManager(nil), "multiedit")
	_, err = c.ExecuteFunction(ctx, "edit", args("b.txt"))
	require.ErrorContains(t, err, "same host")
	register(manager, "multiedit")
	_, meta, err := c.ExecuteFunctionWithMeta(ctx, "edit", args("b.txt"))
	require.NoError(t, err)
	require.Equal(t, 2, meta["files_written"])
	require.Len(t, meta["file_results"], 2)
	for path, want := range map[string]string{a: "B", b: "C", outside: "A"} {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, want, string(data))
	}
}
