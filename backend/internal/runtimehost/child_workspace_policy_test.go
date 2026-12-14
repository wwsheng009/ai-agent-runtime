package runtimehost

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

func TestChildWorkspaceAdmission(t *testing.T) {
	root, sibling, skills := t.TempDir(), t.TempDir(), t.TempDir()
	ctx := toolctx.WithWorkspaceRoot(context.Background(), root)
	for _, tc := range []struct {
		name       string
		role       bool
		source     agentdef.Source
		skillRead  bool
		stage      string
		admissions int
	}{
		{"plain", false, "", false, "external_dir", 1}, {"general", true, agentdef.SourceBuiltin, false, "external_dir", 1},
		{"plain-skill", false, "", true, "readonly_auto", 0}, {"general-skill", true, agentdef.SourceBuiltin, true, "readonly_auto", 0},
		{"project", true, agentdef.SourceProject, false, "policy", 0}, {"user-skill", true, agentdef.SourceUser, true, "policy", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project, home := root, t.TempDir()
			if tc.source == agentdef.SourceProject || tc.source == agentdef.SourceUser {
				project = t.TempDir()
				dir := filepath.Join(project, ".agents", "agents")
				if tc.source == agentdef.SourceUser {
					dir = filepath.Join(home, ".aicli", "agents")
				}
				require.NoError(t, os.MkdirAll(dir, 0700))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "general.md"), []byte("---\nname: general\ndescription: scoped\nsandbox: workspace\n---\nScoped."), 0600))
			}
			parent := agent.NewToolExecutionPolicy(nil, false)
			a := agent.NewAgent(&agent.Config{Name: "child", Provider: "test", Model: "test"}, nil)
			a.SetToolExecutionPolicy(parent.DeriveChild(nil, false))
			if tc.role {
				catalog, err := agentdef.Discover(agentdef.DiscoverOptions{ProjectRoot: project, UserHome: home, ProfileRoot: t.TempDir()})
				require.NoError(t, err)
				def, ok := catalog.Get("general")
				require.True(t, ok)
				require.Equal(t, tc.source, def.Source)
				binding, err := agentdef.BuildBinding(def)
				require.NoError(t, err)
				_, err = ApplyChildAgentdefToolPolicy(a, binding, def.Name, root, root)
				require.NoError(t, err)
			}
			hits := 0
			engine := &policy.Engine{Mode: policy.ModeBypassPermissions, Policy: a.GetToolExecutionPolicy(), ExternalDirTempRoots: []string{t.TempDir()}, ExternalReadOnlyRoots: []string{skills}, ApproveExternalDir: func(dirs []string) { hits += len(dirs) }}
			target := filepath.Join(sibling, "example.txt")
			if tc.skillRead {
				target = filepath.Join(skills, "skill.yaml")
			}
			d, err := engine.Evaluate(ctx, policy.EvalRequest{ToolName: "view", ToolInfo: &skill.ToolInfo{Name: "view", MCPTrustLevel: "local", ExecutionMode: "local_mcp"}, Args: map[string]interface{}{"file_path": target}})
			require.NoError(t, err)
			t.Logf("source=%s decision=%v stage=%v admissions=%d reason=%v", tc.source, d.Type, d.Stage, hits, d.Reason)
			require.Equal(t, tc.stage, string(d.Stage))
			require.Equal(t, tc.admissions, hits)
			if tc.stage == "policy" {
				require.Equal(t, policy.DecisionDeny, d.Type)
				require.Contains(t, d.Reason, "outside sandbox allowlist")
			} else {
				require.Equal(t, policy.DecisionAllow, d.Type)
			}
			require.Nil(t, parent.Sandbox)
		})
	}
}

func TestChildSandboxConstraintsIntersectWithoutWidening(t *testing.T) {
	parentRoot, roleRoot := t.TempDir(), t.TempDir()
	parent := agent.NewToolExecutionPolicy(nil, true)
	parent.ShellDisabled = true
	parent.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled: true, AllowedPaths: []string{parentRoot}, BlockNetwork: true,
	})
	parent.DeniedTools = map[string]bool{"job_start": true}
	child := agent.NewAgent(&agent.Config{Name: "child", Provider: "test", Model: "test"}, nil)
	child.SetToolExecutionPolicy(parent)
	def := &agentdef.Definition{
		Name: "general", Sandbox: "workspace", Source: agentdef.SourceProject,
	}
	binding, err := agentdef.BuildBinding(def)
	require.NoError(t, err)
	_, err = ApplyChildAgentdefToolPolicy(child, binding, "general", roleRoot, parentRoot)
	require.NoError(t, err)

	effective := child.GetToolExecutionPolicy()
	require.NotSame(t, parent, effective)
	require.Equal(t, 2, len(effective.SandboxPolicies()))
	require.Equal(t, []string{parentRoot}, effective.SandboxPolicies()[0].Config().AllowedPaths)
	require.Equal(t, []string{roleRoot}, effective.SandboxPolicies()[1].Config().AllowedPaths)
	require.True(t, effective.ReadOnly)
	require.True(t, effective.ShellDisabled)
	require.Error(t, effective.AllowTool("write"))
	require.Error(t, effective.AllowTool("shell"))
	require.Error(t, effective.AllowTool("job_start"))
	require.True(t, parent.ReadOnly)
	require.True(t, parent.ShellDisabled)
	require.Empty(t, parent.SandboxConstraints)

	engine := &policy.Engine{Mode: policy.ModeBypassPermissions, Policy: effective}
	ctx := toolctx.WithWorkspaceRoot(context.Background(), roleRoot)
	for _, target := range []string{
		filepath.Join(parentRoot, "parent.txt"),
		filepath.Join(roleRoot, "role.txt"),
	} {
		decision, err := engine.Evaluate(ctx, policy.EvalRequest{
			ToolName: "view", ToolInfo: &skill.ToolInfo{Name: "view", MCPTrustLevel: "local", ExecutionMode: "local_mcp"},
			Args: map[string]interface{}{"file_path": target},
		})
		require.NoError(t, err)
		require.Equal(t, policy.DecisionDeny, decision.Type, target)
		require.Equal(t, policy.StagePolicy, decision.Stage, target)
	}
}
