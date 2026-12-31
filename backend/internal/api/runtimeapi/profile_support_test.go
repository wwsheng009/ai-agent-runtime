package runtimeapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	profilesys "github.com/wwsheng009/ai-agent-runtime/internal/profile"
)

func TestBuiltinProfileShellOutputOnAPIAgent(t *testing.T) {
	root, workspace := t.TempDir(), t.TempDir()
	_, _, err := profilesys.EnsureBuiltinProfiles(root, false)
	require.NoError(t, err)
	h := newProfileInheritanceHandler(t)
	for _, name := range profilesys.TemplateNames() {
		t.Run(name, func(t *testing.T) {
			state, err := h.resolveProfileSessionState(filepath.Join(root, name), "", workspace)
			require.NoError(t, err)
			require.NotNil(t, state)
			a := h.newAPIAgent(&agent.Config{Name: "test-agent"})
			h.applyAgentExecutionPolicy(a, workspace, state.RuntimeConfig, state.ToolPolicy)
			p := a.GetToolExecutionPolicy()
			require.NotNil(t, p)
			for _, tool := range []string{"shell", "job_output"} {
				require.Equal(t, name != "remote", p.AllowTool(tool) == nil, "tool %q", tool)
			}
		})
	}
}

func TestResolveProfileMCPAdapter_ProvidesLocalToolkitWithoutConfiguredMCP(t *testing.T) {
	handler := &Handler{}
	runtimeConfig := runtimecfg.DefaultRuntimeConfig()
	runtimeConfig.Workspace.Root = t.TempDir()

	adapter, manager, err := handler.resolveProfileMCPAdapter(context.Background(), nil, runtimeConfig, handler.profileGlobalMCPPath, handler.mcpManager)
	if err != nil {
		t.Fatalf("resolveProfileMCPAdapter failed: %v", err)
	}
	if manager != nil {
		t.Fatalf("expected nil external MCP manager, got %#v", manager)
	}
	if adapter == nil {
		t.Fatal("expected local runtime tool adapter")
	}
	if _, err := adapter.FindTool("execute_shell_command"); err != nil {
		t.Fatalf("expected execute_shell_command to be available: %v", err)
	}
}

func TestResolveProfileRuntimeConfig_AppliesSharedSessionDefaults(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "runtime.yaml")
	data := []byte("sessionRuntime:\n  storePath: private.sqlite\n  leaseStorePath: private-lease.sqlite\nsessions:\n  dir: sessions\n  storePath: private-history.sqlite\ngoal:\n  maxRounds: 17\n")
	if err := os.WriteFile(configPath, data, 0644); err != nil {
		t.Fatalf("write runtime config: %v", err)
	}

	host := runtimecfg.DefaultRuntimeConfig()
	host.Sessions.Dir = "shared"
	host.Sessions.StorePath = "host-history.sqlite"
	host.SessionRuntime.DefaultPersistence = "file"
	host.SessionRuntime.LeaseStorePath = "host-lease.sqlite"
	hostDir := t.TempDir()
	handler := &Handler{runtimeConfig: host, runtimeConfigFile: filepath.Join(hostDir, "runtime.yaml")}
	cfg, resolvedPath, err := handler.resolveProfileRuntimeConfig(UsageScope{}, &profilesys.ResolvedAgent{
		RuntimeConfig: configPath,
	})
	if err != nil {
		t.Fatalf("resolveProfileRuntimeConfig failed: %v", err)
	}
	if resolvedPath != configPath {
		t.Fatalf("unexpected runtime path: %q", resolvedPath)
	}
	sessionDir := filepath.Join(hostDir, "shared")
	require.Equal(t, 17, cfg.Goal.MaxRounds)
	require.Equal(t, "host-history.sqlite", cfg.Sessions.StorePath)
	require.Equal(t, filepath.Join(hostDir, "host-lease.sqlite"), cfg.SessionRuntime.LeaseStorePath)
	require.Equal(t, "shared", host.Sessions.Dir, "resolving a profile must not mutate the host")
	if cfg.Sessions.Dir != sessionDir {
		t.Fatalf("expected session dir %q, got %q", sessionDir, cfg.Sessions.Dir)
	}
	if cfg.SessionRuntime.StorePath != filepath.Join(sessionDir, "runtime", "session_runtime.sqlite") {
		t.Fatalf("unexpected session runtime store path: %q", cfg.SessionRuntime.StorePath)
	}
	if cfg.Background.StorePath != filepath.Join(sessionDir, "runtime", "background.sqlite") {
		t.Fatalf("unexpected background store path: %q", cfg.Background.StorePath)
	}
}
