package toolmutation_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	"github.com/wwsheng009/ai-agent-runtime/internal/tools"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestProjectRequiresLiveSameHostPair(t *testing.T) {
	defs := func() map[string]types.ToolDefinition {
		out := map[string]types.ToolDefinition{}
		for _, d := range tools.NewDefaultManager(nil).ListTools() {
			out[d.Name] = types.ToolDefinition{Name: d.Name, Description: d.Description, Parameters: d.Parameters, Metadata: d.Metadata}
		}
		return out
	}
	first, second := defs(), defs()
	for _, name := range []string{"write", "edit"} {
		other := toolmutation.Companion(name)
		pair := []types.ToolDefinition{first[name], first[other]}
		before, err := json.Marshal(pair)
		require.NoError(t, err)
		projected := toolmutation.Project(pair)
		require.Len(t, projected, 1)
		require.True(t, toolmutation.Merged(projected[0]))
		require.Equal(t, projected, toolmutation.Project(projected))
		after, err := json.Marshal(pair)
		require.NoError(t, err)
		require.Equal(t, before, after)
		require.Len(t, toolmutation.Project([]types.ToolDefinition{first[name], second[other]}), 2)
		var persisted []types.ToolDefinition
		require.NoError(t, json.Unmarshal(before, &persisted))
		require.Len(t, toolmutation.Project(persisted), 2)
		for _, index := range []int{0, 1} {
			mixed := append([]types.ToolDefinition(nil), pair...)
			mixed[index].Parameters = nil
			require.Len(t, toolmutation.Project(mixed), 2)
			mixed[index] = pair[index]
			mixed[index].Metadata["mcp_name"] = "external"
			require.Len(t, toolmutation.Project(mixed), 2)
			delete(mixed[index].Metadata, "mcp_name")
		}
	}
}

func TestResolveMutationRawAndTyped(t *testing.T) {
	name, args, err := toolmutation.Resolve("write", map[string]any{"_raw": `{"path":"x","mode":"append","text":"ok","expected_offset":2}`})
	require.NoError(t, err)
	require.Equal(t, "append_write", name)
	require.Equal(t, "x", args["file_path"])
	require.Equal(t, "ok", args["content"])
	require.NotContains(t, args, "mode")
	name, args, err = toolmutation.Resolve("edit", map[string]any{"edits": []map[string]any{{"old": "A", "new": "B"}}})
	require.NoError(t, err)
	require.Equal(t, "multiedit", name)
	require.Equal(t, []any{map[string]any{"old_string": "A", "new_string": "B"}}, args["edits"])
}
