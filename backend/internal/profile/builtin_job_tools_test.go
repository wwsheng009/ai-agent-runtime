package profile_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/profile"
	"github.com/wwsheng009/ai-agent-runtime/internal/profileinput"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
)

// Check the shared CLI/API policy before a host can fill in missing tools.
func TestBuiltinProfileJobTools(t *testing.T) {
	root := t.TempDir()
	_, _, err := profile.EnsureBuiltinProfiles(root, false)
	require.NoError(t, err)

	const everyday = "job_output job_cancel job_list job_start job_input"
	for _, tc := range []struct {
		name string
		jobs string
	}{
		{"minimal", "job_output"},
		{"review", "job_output"},
		{"docs", "job_output job_cancel"},
		{"solo", everyday},
		{"default", everyday},
		{"coding", "*"},
		{"full", "*"},
		{"remote", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolved, err := profile.Resolve(profile.ResolveOptions{Root: filepath.Join(root, tc.name)})
			require.NoError(t, err)
			inputs, err := profileinput.BuildResolvedAgentInputs(profileinput.AdaptFromProfile(resolved))
			require.NoError(t, err)
			p := inputs.ToolPolicy
			require.NotNil(t, p)
			require.Equal(t, tc.name == "review", p.ReadOnly)
			require.Equal(t, tc.name != "remote", p.AllowTool("shell") == nil)
			if tc.name == "default" || tc.name == "solo" {
				for _, tool := range []string{"subagent_spawn_batch", "spawn_subagents"} {
					require.Equal(t, tc.name == "default", p.AllowTool(tool) == nil, "tool %q", tool)
				}
			}
			expected := make(map[string]bool)
			for _, name := range strings.Fields(tc.jobs) {
				expected[name] = true
			}
			for _, entry := range toolregistry.Entries() {
				if !strings.HasPrefix(entry.Name, "job_") {
					continue
				}
				allowed := expected["*"] || expected[entry.Name]
				for _, name := range append([]string{entry.Name}, entry.Aliases...) {
					require.Equal(t, allowed, p.AllowTool(name) == nil, "tool %q", name)
				}
			}
			if tc.name == "remote" {
				require.NoError(t, p.AllowTool("mcp__wsl__shell"))
				require.NoError(t, p.AllowTool("mcp__wsl__job_output"))
			} else {
				require.Equal(t, expected["*"], p.AllowTool("job_future_tool") == nil)
			}
		})
	}
}
