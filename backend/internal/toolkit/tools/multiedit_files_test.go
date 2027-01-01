package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
)

func editFileGroup(path string, ops ...map[string]any) map[string]any {
	return map[string]any{"file_path": path, "edits": ops}
}

func editReplacement(old, next string) map[string]any {
	return map[string]any{"old_string": old, "new_string": next}
}

func TestMultieditFilesResults(t *testing.T) {
	root := t.TempDir()
	m := NewMultieditTool()
	m.SetBasePath(root)
	ctx := toolmutation.BindDispatch(t.Context(), "edit", "multiedit")
	a, b := filepath.Join(root, "a.txt"), filepath.Join(root, "b.txt")
	require.NoError(t, os.WriteFile(a, []byte("A A"), 0600))
	require.NoError(t, os.WriteFile(b, []byte("BB"), 0600))
	all := editReplacement("B", "C")
	all["replace_all"] = true
	res, err := m.Execute(ctx, map[string]any{"files": []any{
		editFileGroup("a.txt", editReplacement("A", "X"), editReplacement("Z", "!"), editReplacement("X", "Y")),
		editFileGroup("missing.txt", editReplacement("A", "B")),
		editFileGroup("b.txt", all),
	}})
	require.NoError(t, err)
	require.NoError(t, res.Error)
	require.True(t, res.Success)
	for path, want := range map[string]string{a: "Y A", b: "CC"} {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, want, string(data))
		require.Contains(t, res.Metadata["patch"], filepath.Base(path))
	}
	require.Equal(t, []string{a, b}, toolresult.MutatedPaths(res.Metadata))
	require.Equal(t, 3, res.Metadata["files_requested"])
	require.Equal(t, 2, res.Metadata["files_written"])
	require.Equal(t, 5, res.Metadata["requested_count"])
	require.Equal(t, 3, res.Metadata["succeeded_count"])
	require.Equal(t, 4, res.Metadata["edits_applied"])
	require.Equal(t, 2, res.Metadata["failed_count"])
	require.Equal(t, true, res.Metadata["partial_failure"])
	rows := res.Metadata["file_results"].([]map[string]any)
	require.Len(t, rows, 3)
	require.Equal(t, true, rows[0]["partial_failure"])
	require.NotContains(t, rows[0], "patch")
	require.Equal(t, false, rows[1]["success"])
	require.Equal(t, true, rows[2]["success"])
	failures := res.Metadata["failed_items"].([]map[string]any)
	require.Len(t, failures, 2)
	require.Equal(t, "files[0].edits[1]", failures[0]["ref"])
	require.Equal(t, 1, failures[0]["edit_index"])
	require.Equal(t, "files[1]", failures[1]["ref"])
	require.Equal(t, "missing.txt", failures[1]["path"])

	res, err = m.Execute(ctx, map[string]any{"files": []any{
		editFileGroup("a.txt", editReplacement("no match", "!")),
		editFileGroup("missing.txt", editReplacement("A", "B")),
	}})
	require.NoError(t, err)
	require.Error(t, res.Error)
	require.False(t, res.Success)
	require.Empty(t, toolresult.MutatedPaths(res.Metadata))
	require.Equal(t, false, res.Metadata["partial_failure"])
	require.Equal(t, 2, res.Metadata["failed_count"])
	require.Len(t, res.Metadata["failed_items"], 2)
}

func TestMultieditFilesUnwrittenCounts(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.txt")
	require.NoError(t, os.WriteFile(path, []byte("A"), 0600))
	m := NewMultieditTool()
	m.SetBasePath(root)
	ctx := toolmutation.BindDispatch(t.Context(), "edit", "multiedit")
	res, err := m.Execute(ctx, map[string]any{"files": []any{
		editFileGroup("a.txt", editReplacement("A", "B"), editReplacement("B", "A")),
		editFileGroup("missing.txt", editReplacement("A", "B")),
	}})
	require.NoError(t, err)
	require.Error(t, res.Error)
	require.Equal(t, 0, res.Metadata["files_written"])
	require.Empty(t, toolresult.MutatedPaths(res.Metadata))
	require.Equal(t, 3, res.Metadata["failed_count"])
	rows := res.Metadata["file_results"].([]map[string]any)
	require.Len(t, rows, 2)
	for i, n := range []int{2, 1} {
		t.Run(filepath.Base(rows[i]["file_path"].(string)), func(t *testing.T) {
			require.Equal(t, n, rows[i]["requested_count"])
			require.Equal(t, n, rows[i]["failed_count"])
			require.Equal(t, n, rows[i]["edits_failed"])
			require.Equal(t, 0, rows[i]["succeeded_count"])
			require.Equal(t, 0, rows[i]["edits_applied"])
			require.Equal(t, false, rows[i]["partial_failure"])
		})
	}
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "A", string(data))
}

func TestMultieditFilesPreflight(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.txt")
	outside := filepath.Join(t.TempDir(), "other.txt")
	for _, p := range []string{path, outside} {
		require.NoError(t, os.WriteFile(p, []byte("A"), 0600))
	}
	m := NewMultieditTool()
	m.SetBasePath(root)
	m.SetSandbox(executor.NewSandbox(&executor.SandboxConfig{Enabled: true, AllowedPaths: []string{root}}))
	ctx := toolmutation.BindDispatch(t.Context(), "edit", "multiedit")
	op := editReplacement("A", "B")
	first := editFileGroup("a.txt", op)
	large := strings.Repeat("x", maxInlineFileMutationFieldBytes)
	for name, second := range map[string]map[string]any{
		"sandbox":      editFileGroup(outside, op),
		"duplicate":    editFileGroup(path, op),
		"missing new":  editFileGroup("b.txt", map[string]any{"old_string": "A"}),
		"invalid flag": editFileGroup("b.txt", map[string]any{"old_string": "A", "new_string": "B", "replace_all": 1}),
		"nested path":  editFileGroup("b.txt", map[string]any{"old_string": "A", "new_string": "B", "path": "c.txt"}),
		"single limit": editFileGroup("b.txt", editReplacement("B", large+"!")),
		"total limit":  editFileGroup("b.txt", editReplacement(large, large)),
	} {
		t.Run(name, func(t *testing.T) {
			res, err := m.Execute(ctx, map[string]any{"files": []map[string]any{first, second}})
			require.NoError(t, err)
			require.Error(t, res.Error)
			require.False(t, res.Success)
			for _, p := range []string{path, outside} {
				data, err := os.ReadFile(p)
				require.NoError(t, err)
				require.Equal(t, "A", string(data))
			}
		})
	}
}

func TestMultieditFilesLegacyEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.txt")
	require.NoError(t, os.WriteFile(path, []byte("AB"), 0600))
	m := NewMultieditTool()
	ctx := toolmutation.BindDispatch(t.Context(), "multiedit", "multiedit")
	group := editFileGroup(path, editReplacement("A", ""))
	for _, args := range []map[string]any{
		{"files": []any{group}},
		editFileGroup(path, map[string]any{"file_path": "other.txt", "old_string": "A", "new_string": "C"}),
	} {
		res, err := m.Execute(ctx, args)
		require.NoError(t, err)
		require.Error(t, res.Error)
	}
	res, err := m.Execute(ctx, group)
	require.NoError(t, err)
	require.NoError(t, res.Error)
	require.True(t, res.Success)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "B", string(data))
}
