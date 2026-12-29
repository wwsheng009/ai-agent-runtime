package profile_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/profile"
	"github.com/wwsheng009/ai-agent-runtime/internal/profileinput"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
)

func TestSoloTemplateExcludesSubagentsAndAddsOnlyMemorySearchAndRead(t *testing.T) {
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
	for _, name := range []string{"default", "solo", "docs", "review", "minimal"} {
		p := resolve(name)
		for _, tool := range []string{"memory_read", "memory_search", "memory_future_tool"} {
			require.Equal(t, name != "minimal" && tool != "memory_future_tool", p.AllowTool(tool) == nil, "%s %s", name, tool)
		}
		for _, entry := range toolregistry.Entries() {
			if strings.HasPrefix(entry.Name, "memory_") && entry.Name != "memory_read" && entry.Name != "memory_search" {
				require.Error(t, p.AllowTool(entry.Name), "%s %s", name, entry.Name)
			}
		}
	}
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

	// Even explicit repair must not grant the new tools to an existing solo.
	path := filepath.Join(root, "solo", "profile.yaml")
	const legacy = `profile:
  name: solo
  default_agent: default
tools:
  allowlist: [view, grep]
  denylist: [subagent_*]
`
	require.NoError(t, os.WriteFile(path, []byte(legacy), 0600))
	for _, force := range []bool{false, true} {
		_, _, err = profile.EnsureBuiltinProfiles(root, force)
		require.NoError(t, err)
		kept, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, legacy, string(kept))
		existing := resolve("solo")
		require.Error(t, existing.AllowTool("memory_search"))
		require.Error(t, existing.AllowTool("memory_read"))
	}
}
