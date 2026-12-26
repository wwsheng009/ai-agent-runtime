package profile_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/profile"
	"github.com/wwsheng009/ai-agent-runtime/internal/profileinput"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
)

func TestSoloTemplateExcludesOnlySubagentTools(t *testing.T) {
	root := t.TempDir()
	_, _, err := profile.EnsureBuiltinProfiles(root, false)
	require.NoError(t, err)
	resolve := func(name string) *policy.ToolExecutionPolicy {
		t.Helper()
		agent, err := profile.Resolve(profile.ResolveOptions{Root: filepath.Join(root, name)})
		require.NoError(t, err)
		inputs, err := profileinput.BuildResolvedAgentInputs(profileinput.AdaptFromProfile(agent))
		require.NoError(t, err)
		require.NotNil(t, inputs.ToolPolicy)
		return inputs.ToolPolicy
	}
	base, solo := resolve("default"), resolve("solo")
	for _, entry := range toolregistry.Entries() {
		if strings.HasPrefix(entry.Name, "subagent_") {
			for _, name := range append([]string{entry.Name}, entry.Aliases...) {
				require.False(t, solo.AllowsTool(name), name)
				require.True(t, solo.DeniesTool(name), name)
				require.Error(t, solo.AllowTool(name), name)
			}
			continue
		}
		require.Equal(t, base.AllowTool(entry.Name) == nil, solo.AllowTool(entry.Name) == nil, entry.Name)
	}
}
