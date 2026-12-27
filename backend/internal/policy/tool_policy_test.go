package policy

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolargs"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestToolExecutionPolicy_AllowToolInfo_BlocksRemoteWrite(t *testing.T) {
	policy := NewToolExecutionPolicy(nil, false)
	err := policy.AllowToolInfo(skill.ToolInfo{
		Name:          "write_file",
		MCPTrustLevel: "untrusted_remote",
		ExecutionMode: "remote_mcp",
	})
	if err == nil {
		t.Fatal("expected remote write-like tool to be blocked")
	}
}

func TestToolExecutionPolicy_AllowToolInfo_AllowsLocalRead(t *testing.T) {
	policy := NewToolExecutionPolicy(nil, true)
	err := policy.AllowToolInfo(skill.ToolInfo{
		Name:          "read_file",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
	})
	if err != nil {
		t.Fatalf("expected local read tool to be allowed, got %v", err)
	}
}

func TestToolExecutionPolicy_AllowTool_KeepsShellVisibleInReadOnlyMode(t *testing.T) {
	policy := NewToolExecutionPolicy(nil, true)
	// Shell tools remain definition-visible under read-only; mutation risk is
	// enforced per-command in AllowToolCall.
	for _, name := range []string{"shell", "bash", "execute_shell_command", "shell_command", "aicli_exec"} {
		if err := policy.AllowTool(name); err != nil {
			t.Fatalf("expected read-only policy to keep shell surface visible for %q, got %v", name, err)
		}
	}
	for _, name := range []string{"background_task"} {
		if err := policy.AllowTool(name); err == nil {
			t.Fatalf("expected read-only policy to block %q", name)
		}
	}
}

func TestIsShellLikeToolName(t *testing.T) {
	for _, name := range []string{"shell", "bash", "execute_shell_command", "ShellTool", "run_shell"} {
		if !IsShellLikeToolName(name) {
			t.Fatalf("expected %q to be shell-like", name)
		}
	}
	for _, name := range []string{"", "view", "grep", "write", "apply_patch"} {
		if IsShellLikeToolName(name) {
			t.Fatalf("expected %q not to be shell-like", name)
		}
	}
}

func TestToolExecutionPolicy_AllowTool_BlocksDenylistedTool(t *testing.T) {
	policy := NewToolExecutionPolicy(nil, false)
	policy.DeniedTools = map[string]bool{"read_file": true}
	if err := policy.AllowTool("read_file"); err == nil {
		t.Fatal("expected denylisted tool to be blocked")
	}
}

func TestToolExecutionPolicy_AllowTool_RuntimeSearchGatedByAllowlist(t *testing.T) {
	policy := NewToolExecutionPolicy([]string{"view", "grep"}, true)
	// 自 2026-10-16 起 runtime essential 不再绕过 allowlist：窄名单连
	// search_tool 一起裁掉（需要控制面的 profile 用 ["*"] / ["search_tool"] 放行）。
	if err := policy.AllowTool("search_tool"); err == nil {
		t.Fatalf("expected narrow allowlist to gate runtime search meta-tool (essential bypass removed 2026-10-16), got %v", err)
	}
	// 显式 deny 恒优先：无论工具是否在名单里，deny 的报错口径不变。
	policy.DeniedTools = map[string]bool{"search_tool": true}
	for _, name := range []string{"search_tool", "Search_Tool"} {
		if err := policy.AllowTool(name); err == nil {
			t.Fatalf("expected explicit deny to override runtime search allowance for %q", name)
		}
	}
	policy.DeniedTools = map[string]bool{"Search_Tool": true}
	if err := policy.AllowTool("search_tool"); err == nil {
		t.Fatal("expected normalized explicit deny to block runtime search")
	}
}

func TestToolExecutionPolicy_AllowTool_EssentialsGatedByAllowlist(t *testing.T) {
	policy := NewToolExecutionPolicy([]string{"view", "grep"}, false)
	essentials := []string{
		"plan_enter", "plan_exit", "plan_review", "ask_user_question",
		"todos", "get_goal", "update_goal",
		"spawn_agent", "wait_agent", "resolve_agent_approval",
		"task_output", "search_tool",
	}
	for _, name := range essentials {
		if err := policy.AllowTool(name); err == nil {
			t.Fatalf("expected narrow allowlist to gate runtime-owned essential %q (essential bypass removed 2026-10-16)", name)
		}
		if !toolregistry.IsEssential(name) {
			t.Fatalf("expected %q to be classified as runtime-owned essential", name)
		}
	}
	// Regular toolkit tools still need to be on the allowlist.
	if err := policy.AllowTool("write"); err == nil {
		t.Fatal("expected non-essential write tool to remain allowlist-gated")
	}
	if err := policy.AllowTool("shell"); err == nil {
		t.Fatal("expected non-essential shell tool to remain allowlist-gated")
	}
	// 通配放行：["*"] 全量放行（essential 包含在内），prefix 模式按域放行；
	// deny 恒优先——通配 deny 同样拦得住通配 allow 放进来的工具。
	wildcard := NewToolExecutionPolicy([]string{"*"}, false)
	for _, name := range essentials {
		if err := wildcard.AllowTool(name); err != nil {
			t.Fatalf("expected wildcard allowlist to admit %q, got %v", name, err)
		}
	}
	prefixed := NewToolExecutionPolicy([]string{"subagent_*"}, false)
	if err := prefixed.AllowTool("subagent_spawn"); err != nil {
		t.Fatalf("expected prefix pattern to admit subagent_spawn, got %v", err)
	}
	// subagent_spawn_batch 的规范名落在 subagent_* 前缀内；旧拼写 spawn_subagents
	// 经 Normalize 折叠到同一规范名，因此前缀同样放行。要收窄控制面必须写更具体的
	// 模式，或改用 deny（deny 恒优先）。
	if err := prefixed.AllowTool("subagent_spawn_batch"); err != nil {
		t.Fatalf("expected prefix pattern to admit subagent_spawn_batch, got %v", err)
	}
	if err := prefixed.AllowTool("spawn_subagents"); err != nil {
		t.Fatalf("expected the spawn_subagents alias to fold into the subagent_* prefix, got %v", err)
	}
	if err := prefixed.AllowTool("job_start"); err == nil {
		t.Fatal("expected prefix pattern to keep job_start gated")
	}
	denyWins := NewToolExecutionPolicy([]string{"*"}, false)
	denyWins.DeniedTools = map[string]bool{"job_*": true}
	if err := denyWins.AllowTool("job_start"); err == nil {
		t.Fatal("expected wildcard deny to beat wildcard allow for job_start")
	}
	if err := denyWins.AllowTool("view"); err != nil {
		t.Fatalf("expected wildcard allow to keep view, got %v", err)
	}

	// Explicit deny still wins for exact entries.
	policy.DeniedTools = map[string]bool{"Plan_Enter": true}
	if err := policy.AllowTool("plan_enter"); err == nil {
		t.Fatal("expected normalized explicit deny to block enter_plan_mode")
	}
}

func TestToolExecutionPolicy_AllowTool_EmptyAllowlistBlocksEssentials(t *testing.T) {
	// DisableTools synthesizes an enabled empty allowlist; essentials must not
	// leak through that total-disable surface.
	policy := NewToolExecutionPolicy([]string{}, false)
	for _, name := range []string{"search_tool", "get_goal", "update_goal", "spawn_subagents", "todos"} {
		if err := policy.AllowTool(name); err == nil {
			t.Fatalf("expected empty allowlist to block essential %q", name)
		}
		if policy.AllowsDefinition(name) {
			t.Fatalf("expected empty allowlist to hide definition for %q", name)
		}
	}
}

func TestToolExecutionPolicy_AllowTool_AllowlistedToolsStillHonorCapabilityScope(t *testing.T) {
	// enter_plan_mode requires CapReadOnly + CapAskUser; network alone is insufficient.
	policy := NewCapabilityScopedToolExecutionPolicy([]string{"*"}, []Capability{CapReadOnly, CapAskUser, CapNetwork})
	if err := policy.AllowTool("plan_enter"); err != nil {
		t.Fatalf("expected plan_enter under read_only+ask_user+network scope, got %v", err)
	}
	// Without CapAskUser, enter_plan_mode is still capability-gated (allowlist bypass is not enough).
	narrow := NewCapabilityScopedToolExecutionPolicy([]string{"*"}, []Capability{CapReadOnly, CapNetwork})
	if err := narrow.AllowTool("plan_enter"); err == nil {
		t.Fatal("expected plan_enter to remain capability-gated without CapAskUser")
	}
	// Agent management still requires CapAgentManagement.
	if err := policy.AllowTool("spawn_agent"); err == nil {
		t.Fatal("expected spawn_agent to remain capability-gated without CapAgentManagement")
	}
}

func TestToolExecutionPolicy_AllowToolCall_BlocksPathOutsideSandbox(t *testing.T) {
	root := t.TempDir()
	policy := NewToolExecutionPolicy(nil, false)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:      true,
		AllowedPaths: []string{root},
	})

	err := policy.AllowToolCall(skill.ToolInfo{
		Name:          "read_file",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
	}, map[string]interface{}{
		"path": filepath.Join(root, "..", "outside.txt"),
	})
	if err == nil {
		t.Fatal("expected path outside sandbox to be blocked")
	}
}

func TestToolExecutionPolicy_AllowToolCall_BlocksDeniedCommand(t *testing.T) {
	policy := NewToolExecutionPolicy(nil, false)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:         true,
		AllowedCommands: []string{"git"},
		DeniedCommands:  []string{"powershell"},
	})

	err := policy.AllowToolCall(skill.ToolInfo{
		Name:          "run_command_readonly",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
	}, map[string]interface{}{
		"cmd": "powershell",
	})
	if err == nil {
		t.Fatal("expected denied command to be blocked")
	}
}

func TestToolExecutionPolicy_AllowToolCall_BlocksNestedPathOutsideSandbox(t *testing.T) {
	root := t.TempDir()
	policy := NewToolExecutionPolicy(nil, false)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:      true,
		AllowedPaths: []string{root},
	})

	err := policy.AllowToolCall(skill.ToolInfo{
		Name:          "read_file",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
	}, map[string]interface{}{
		"options": map[string]interface{}{
			"target": filepath.Join(root, "..", "outside.txt"),
		},
	})
	if err == nil {
		t.Fatal("expected nested path outside sandbox to be blocked")
	}
}

func TestToolExecutionPolicy_AllowToolCall_BlocksNestedShellCommandInReadOnlyMode(t *testing.T) {
	policy := NewToolExecutionPolicy(nil, true)

	err := policy.AllowToolCall(skill.ToolInfo{
		Name:          "run_command_readonly",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
	}, map[string]interface{}{
		"options": map[string]interface{}{
			"command": "bash",
		},
	})
	if err == nil {
		t.Fatal("expected shell-like command to be blocked in read-only mode")
	}
}

func TestToolExecutionPolicy_ReadOnlyDoesNotClassifyShellBatches(t *testing.T) {
	policy := NewToolExecutionPolicy(nil, true)
	shellInfo := skill.ToolInfo{
		Name:          "shell",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
	}

	err := policy.AllowToolCall(shellInfo, map[string]interface{}{
		"commands": []interface{}{
			map[string]interface{}{"command": "git status"},
			"go test ./...",
		},
	})
	assert.NoError(t, err)

	// All-plain-string batch with only read-only commands must pass.
	err = policy.AllowToolCall(shellInfo, map[string]interface{}{
		"commands": []string{"git status", "git diff"},
	})
	if err != nil {
		t.Fatalf("expected read-only plain-string batch to be allowed, got %v", err)
	}

	err = policy.AllowToolCall(shellInfo, map[string]interface{}{
		"commands": []interface{}{
			map[string]interface{}{"command": "git status"},
			map[string]interface{}{"cmd": "git commit -m x"},
		},
	})
	assert.NoError(t, err)
}

func TestCapabilityScopedPolicyExposesOnlyDeclaredCapabilitySurface(t *testing.T) {
	policy := NewCapabilityScopedToolExecutionPolicy(nil, []Capability{CapReadOnly, CapNetwork})
	assert.NoError(t, policy.AllowTool("read_file"))
	assert.NoError(t, policy.AllowTool("web_search"))
	assert.Error(t, policy.AllowTool("write_file"))
	assert.Error(t, policy.AllowTool("spawn_agent"))
	assert.Equal(t, []string{"network", "read_only"}, policy.AllowedCapabilityNames())
}

// TestToolExecutionPolicy_PlanWriteExemptionUnderNarrowAllowlist pins the §4.7
// narrow-allowlist exemption: with plan mode active, write/apply_patch may run
// for plan files even when the product allowlist only listed read tools, while
// explicit deny, read-only, capability scope, and the sandbox boundary keep
// their precedence.
//
// Patch texts are assembled with the helpers declared in engine_test.go so no
// literal patch marker appears in this source file.
func TestToolExecutionPolicy_PlanWriteExemptionUnderNarrowAllowlist(t *testing.T) {
	t.Parallel()

	workspace := t.TempDir()
	ctx := toolctx.WithWorkspaceRoot(context.Background(), workspace)
	writeInfo := skill.ToolInfo{Name: "write", MCPTrustLevel: "local", ExecutionMode: "local_mcp"}
	patchInfo := skill.ToolInfo{Name: "apply_patch", MCPTrustLevel: "local", ExecutionMode: "local_mcp"}
	narrowPlanPolicy := func() *ToolExecutionPolicy {
		return NewToolExecutionPolicy([]string{"view", "grep"}, false).
			SetPlanWriteExemption(true, []string{"plan.md"}, []string{filepath.Join(workspace, "plan.md")})
	}

	t.Run("plan file target is allowed", func(t *testing.T) {
		policy := narrowPlanPolicy()
		require.NoError(t, policy.AllowTool("write"))
		require.NoError(t, policy.AllowToolCallWithContext(ctx, writeInfo, map[string]interface{}{
			"file_path": "plan.md",
			"content":   "# plan",
		}))
	})

	t.Run("memory tools cannot inherit a plan path grant", func(t *testing.T) {
		policy := narrowPlanPolicy()
		for _, name := range []string{"memory_add", "memory_pin", "memory_feedback", "memory_correct", "memory_forget", "memory_rollback"} {
			require.False(t, policy.AllowsDefinition(name), name)
			require.Error(t, policy.AllowToolCallWithContext(ctx, skill.ToolInfo{Name: name}, map[string]any{"file_path": "plan.md"}), name)
		}
	})

	t.Run("non-plan target is denied", func(t *testing.T) {
		policy := narrowPlanPolicy()
		err := policy.AllowToolCallWithContext(ctx, writeInfo, map[string]interface{}{
			"file_path": "main.go",
			"content":   "package main",
		})
		require.Error(t, err)
	})

	t.Run("same base name in another directory is denied", func(t *testing.T) {
		policy := narrowPlanPolicy()
		err := policy.AllowToolCallWithContext(ctx, writeInfo, map[string]interface{}{
			"file_path": "other/plan.md",
			"content":   "# trap",
		})
		require.Error(t, err)
	})

	t.Run("apply_patch limited to the plan file is allowed", func(t *testing.T) {
		policy := narrowPlanPolicy()
		patchText := buildCodexPatch(codexUpdateFile+"plan.md", "@@", "+# step")
		require.NoError(t, policy.AllowToolCallWithContext(ctx, patchInfo, map[string]interface{}{
			"patch": patchText,
		}))
	})

	t.Run("apply_patch with an extra target is denied", func(t *testing.T) {
		policy := narrowPlanPolicy()
		patchText := buildCodexPatch(
			codexUpdateFile+"plan.md",
			"@@",
			"+# step",
			codexUpdateFile+"main.go",
			"@@",
			"+package main",
		)
		err := policy.AllowToolCallWithContext(ctx, patchInfo, map[string]interface{}{
			"patch": patchText,
		})
		require.Error(t, err)
	})

	t.Run("apply_patch without a parseable target is denied", func(t *testing.T) {
		policy := narrowPlanPolicy()
		err := policy.AllowToolCallWithContext(ctx, patchInfo, map[string]interface{}{
			"patch": "plan.md\nnot a patch header\n",
		})
		require.Error(t, err)
	})

	t.Run("without plan mode the narrow allowlist still applies", func(t *testing.T) {
		policy := NewToolExecutionPolicy([]string{"view", "grep"}, false)
		require.Error(t, policy.AllowTool("write"))
		require.Error(t, policy.AllowTool("apply_patch"))
	})

	t.Run("explicit deny wins over the plan exemption", func(t *testing.T) {
		policy := narrowPlanPolicy()
		policy.DeniedTools = map[string]bool{"write": true}
		require.Error(t, policy.AllowTool("write"))
	})

	t.Run("read-only policy still blocks plan writes", func(t *testing.T) {
		policy := NewToolExecutionPolicy([]string{"view"}, true).
			SetPlanWriteExemption(true, []string{"plan.md"}, []string{filepath.Join(workspace, "plan.md")})
		require.Error(t, policy.AllowTool("write"))
		require.Error(t, policy.AllowToolCallWithContext(ctx, writeInfo, map[string]interface{}{
			"file_path": "plan.md",
			"content":   "# plan",
		}))
	})

	t.Run("capability scope still blocks plan writes", func(t *testing.T) {
		policy := NewCapabilityScopedToolExecutionPolicy([]string{"view"}, []Capability{CapReadOnly}).
			SetPlanWriteExemption(true, []string{"plan.md"}, []string{filepath.Join(workspace, "plan.md")})
		require.Error(t, policy.AllowTool("write"))
	})

	t.Run("sandbox path boundary still blocks outside the root", func(t *testing.T) {
		root := t.TempDir()
		outside := filepath.Join(root, "..", "plan.md")
		policy := NewToolExecutionPolicy([]string{"view"}, false).
			SetPlanWriteExemption(true, nil, []string{outside})
		policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
			Enabled:      true,
			AllowedPaths: []string{root},
		})
		patchText := buildCodexPatch(codexHeader("Add File: ")+outside, "+# plan")
		err := policy.AllowToolCall(patchInfo, map[string]interface{}{
			"patch": patchText,
		})
		require.Error(t, err, "the plan exemption must not bypass the sandbox boundary")
	})
}

func TestDeriveChildForTaskNarrowsParentCapabilities(t *testing.T) {
	parent := NewCapabilityScopedToolExecutionPolicy(nil, []Capability{
		CapReadOnly, CapWriteFS, CapExecShell, CapNetwork, CapAgentManagement,
	})
	child := parent.DeriveChildForTask([]string{"read_file", "web_search", "write_file"}, true, "reviewer", nil)
	assert.True(t, child.ReadOnly)
	assert.Equal(t, []string{"network", "read_only"}, child.AllowedCapabilityNames())
	assert.NoError(t, child.AllowTool("web_search"))
	assert.Error(t, child.AllowTool("write_file"))
	assert.Error(t, child.AllowTool("spawn_agent"))
}

func TestToolExecutionPolicy_AllowToolCall_BlocksPatchPathOutsideSandbox(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "..", "outside.txt")

	policy := NewToolExecutionPolicy(nil, false)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:      true,
		AllowedPaths: []string{root},
	})

	patch := strings.Join([]string{
		"*** Begin Patch",
		"*** Add File: " + outside,
		"+hello",
		"*** End Patch",
	}, "\n")
	for _, key := range []string{"input", "patch"} {
		t.Run(key, func(t *testing.T) {
			err := policy.AllowToolCall(skill.ToolInfo{
				Name:          "apply_patch",
				MCPTrustLevel: "local",
				ExecutionMode: "local_mcp",
			}, map[string]interface{}{
				key: patch,
			})
			if err == nil {
				t.Fatalf("expected %s path outside sandbox to be blocked", key)
			}
		})
	}
}

func TestToolExecutionPolicy_AllowToolCall_BlocksDeniedURLHost(t *testing.T) {
	policy := NewToolExecutionPolicy(nil, false)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:      true,
		AllowedHosts: []string{"example.com"},
		DeniedHosts:  []string{"localhost"},
	})

	err := policy.AllowToolCall(skill.ToolInfo{
		Name:          "fetch_url",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
	}, map[string]interface{}{
		"options": map[string]interface{}{
			"url": "http://localhost:8080/data",
		},
	})
	if err == nil {
		t.Fatal("expected denied host url to be blocked")
	}
}

func TestToolExecutionPolicy_AllowToolCall_AllowsNestedURLWithinAllowedHosts(t *testing.T) {
	policy := NewToolExecutionPolicy(nil, false)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:      true,
		AllowedHosts: []string{"example.com"},
	})

	err := policy.AllowToolCall(skill.ToolInfo{
		Name:          "fetch_url",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
	}, map[string]interface{}{
		"request": map[string]interface{}{
			"url": "https://api.example.com/search",
		},
	})
	if err != nil {
		t.Fatalf("expected allowed host url to pass, got %v", err)
	}
}

func TestToolExecutionPolicy_DeriveChild_PreservesSandboxAndIntersectsAllowlist(t *testing.T) {
	root := t.TempDir()
	parent := NewToolExecutionPolicy([]string{"read_file", "git_log"}, false)
	parent.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:          true,
		AllowedPaths:     []string{root},
		AllowedHosts:     []string{"example.com"},
		MaxExecutionTime: 5 * time.Second,
	})

	child := parent.DeriveChild([]string{"read_file", "write_file"}, true)
	if child == nil {
		t.Fatal("expected child policy")
	}
	if !child.ReadOnly {
		t.Fatal("expected child policy to be read-only")
	}
	if !child.AllowlistEnabled {
		t.Fatal("expected child allowlist to remain enabled")
	}
	if len(child.AllowedTools) != 1 || !child.AllowedTools["read_file"] {
		t.Fatalf("expected child allowlist to intersect to read_file, got %#v", child.AllowedTools)
	}
	if err := child.AllowTool("write_file"); err == nil {
		t.Fatal("expected write_file to be blocked by derived allowlist")
	}
	if child.Sandbox == nil {
		t.Fatal("expected sandbox to be inherited")
	}
	cfg := child.Sandbox.Config()
	if cfg.MaxExecutionTime != 5*time.Second {
		t.Fatalf("expected sandbox timeout to be preserved, got %v", cfg.MaxExecutionTime)
	}
	if len(cfg.AllowedPaths) != 1 || cfg.AllowedPaths[0] != root {
		t.Fatalf("expected sandbox allowed path to be preserved, got %#v", cfg.AllowedPaths)
	}
}

func TestToolExecutionPolicy_BlockDelegationOverridesRuntimeEssentialBypass(t *testing.T) {
	policy := NewToolExecutionPolicy([]string{"view", "spawn_agent", "spawn_subagents"}, true)
	policy.BlockDelegation = true

	for _, name := range []string{"spawn_agent", "spawn_subagents"} {
		if err := policy.AllowTool(name); err == nil {
			t.Fatalf("expected inherited delegation boundary to block %q", name)
		} else if !strings.Contains(err.Error(), "nested delegation is disabled") {
			t.Fatalf("expected actionable delegation error for %q, got %v", name, err)
		}
	}
	if err := policy.AllowTool("view"); err != nil {
		t.Fatalf("expected non-delegation read tool to remain allowed, got %v", err)
	}

	child := policy.DeriveChild([]string{"spawn_agent"}, true)
	if !child.BlockDelegation {
		t.Fatal("expected delegation boundary to be inherited by derived child")
	}
}

// testPatchMarker keeps the Codex apply_patch markers out of the patch hunk
// that defines them.
const testPatchMarker = "***"

func TestToolExecutionPolicy_AllowToolCall_RejectsUninspectableArgumentKinds(t *testing.T) {
	root := t.TempDir()
	info := skill.ToolInfo{Name: "read_file", MCPTrustLevel: "local", ExecutionMode: "local_mcp"}
	newSandboxedPolicy := func() *ToolExecutionPolicy {
		policy := NewToolExecutionPolicy(nil, false)
		policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
			Enabled:      true,
			AllowedPaths: []string{root},
		})
		return policy
	}

	cases := []struct {
		name string
		args map[string]interface{}
		want string
	}{
		{
			name: "scalar path",
			args: map[string]interface{}{"path": 42},
			want: `"path" must be a string, got number`,
		},
		{
			name: "nested bool target",
			args: map[string]interface{}{"options": map[string]interface{}{"target": true}},
			want: `"target" must be a string, got bool`,
		},
		{
			name: "list with numeric entry",
			args: map[string]interface{}{"paths": []interface{}{"notes.txt", 7}},
			want: `"paths" must be a string, got number`,
		},
		{
			name: "object patch",
			args: map[string]interface{}{"patch": map[string]interface{}{"file_path": "notes.txt"}},
			want: `"patch" must be a patch/diff string, got object`,
		},
		{
			name: "numeric command",
			args: map[string]interface{}{"command": 1.5},
			want: `"command" must be a string, got number`,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := newSandboxedPolicy().AllowToolCall(info, testCase.args)
			if err == nil {
				t.Fatalf("expected %#v to be rejected instead of silently skipping sandbox checks", testCase.args)
			}
			if !strings.Contains(err.Error(), "cannot verify") {
				t.Fatalf("expected actionable policy error, got %v", err)
			}
			if !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("expected error to mention %q, got %v", testCase.want, err)
			}
		})
	}
}

func TestToolExecutionPolicy_AllowToolCall_KeepsInspectableArgumentsAllowed(t *testing.T) {
	root := t.TempDir()
	policy := NewToolExecutionPolicy(nil, false)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:      true,
		AllowedPaths: []string{root},
	})
	info := skill.ToolInfo{Name: "apply_patch", MCPTrustLevel: "local", ExecutionMode: "local_mcp"}

	inside := filepath.Join(root, "notes.txt")
	args := map[string]interface{}{
		"paths": []interface{}{inside},
		"options": map[string]interface{}{
			"workdir": root,
		},
		"patch": strings.Join([]string{
			testPatchMarker + " Begin Patch",
			testPatchMarker + " Add File: " + inside,
			"+hello",
			testPatchMarker + " End Patch",
		}, "\n"),
	}
	if err := policy.AllowToolCall(info, args); err != nil {
		t.Fatalf("expected inspectable in-sandbox arguments to pass, got %v", err)
	}

	// An empty patch carries no mutation and must not trip the kind check.
	if err := policy.AllowToolCall(info, map[string]interface{}{"patch": ""}); err != nil {
		t.Fatalf("expected empty patch to pass the kind check, got %v", err)
	}
}

func TestToolExecutionPolicy_AllowToolCall_KindCheckRequiresActiveEnforcement(t *testing.T) {
	// Without a sandbox and outside read-only mode there is nothing to bypass,
	// so the kind check must stay out of the way.
	policy := NewToolExecutionPolicy(nil, false)
	if err := policy.AllowToolCall(skill.ToolInfo{Name: "read_file"}, map[string]interface{}{"path": 42}); err != nil {
		t.Fatalf("expected no enforcement without sandbox or read-only mode, got %v", err)
	}
}

func TestToolExecutionPolicy_AllowToolCall_InspectsRawFallbackArguments(t *testing.T) {
	policy := NewToolExecutionPolicy(nil, true)
	info := skill.ToolInfo{Name: "read_file", MCPTrustLevel: "local", ExecutionMode: "local_mcp"}

	err := policy.AllowToolCall(info, map[string]interface{}{"_raw": `{"command": "bash"}`})
	if err == nil {
		t.Fatal("expected shell-like command hidden in the _raw fallback to be blocked")
	}

	if err := policy.AllowToolCall(info, map[string]interface{}{"_raw": `{"path": "notes.txt"}`}); err != nil {
		t.Fatalf("expected benign _raw fallback to stay allowed, got %v", err)
	}
}

func TestToolExecutionPolicy_AllowToolCall_MinesPathsFromPatchTextAlias(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "..", "outside.txt")
	policy := NewToolExecutionPolicy(nil, false)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:      true,
		AllowedPaths: []string{root},
	})

	patch := strings.Join([]string{
		testPatchMarker + " Begin Patch",
		testPatchMarker + " Add File: " + outside,
		"+hello",
		testPatchMarker + " End Patch",
	}, "\n")
	err := policy.AllowToolCall(skill.ToolInfo{
		Name:          "apply_patch",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
	}, map[string]interface{}{
		"patch_text": patch,
	})
	if err == nil {
		t.Fatal("expected path outside sandbox mined from patch_text to be blocked")
	}
}

func TestHasMutationHintsDetectsEveryMutationShape(t *testing.T) {
	beginPatchText := testPatchMarker + " Begin Patch"
	updateFileText := testPatchMarker + " Update File: a.go"
	mutating := []map[string]interface{}{
		{"patch": beginPatchText},
		{"patch_text": beginPatchText},
		{"diff": []interface{}{updateFileText}},
		{"patch": map[string]interface{}{"file_path": "a.go"}},
		{"mutated_paths": []interface{}{1}},
		{"mutated_files": []string{"a.go"}},
		{"changed_paths": 3},
		{"changed_files": map[string]interface{}{"a.go": true}},
	}
	for _, args := range mutating {
		if !HasMutationHints(args) {
			t.Fatalf("expected mutation hint for %#v", args)
		}
	}

	benign := []map[string]interface{}{
		nil,
		{},
		{"patch": ""},
		{"diff": "   "},
		{"mutated_paths": []interface{}{}},
		{"mutated_files": []string{}},
		{"path": "notes.txt"},
	}
	for _, args := range benign {
		if HasMutationHints(args) {
			t.Fatalf("expected no mutation hint for %#v", args)
		}
	}
}

// sandboxedPolicyAllowing builds the same shape of policy a directory-bound
// session uses: a sandbox that permits only the given paths.
func sandboxedPolicyAllowing(allowed ...string) *ToolExecutionPolicy {
	policy := NewToolExecutionPolicy(nil, false)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:      true,
		AllowedPaths: allowed,
	})
	return policy
}

func localToolInfo(name string) skill.ToolInfo {
	return skill.ToolInfo{Name: name, MCPTrustLevel: "local", ExecutionMode: "local_mcp"}
}

// TestToolExecutionPolicy_InspectsCanonicalToolkitArgumentNames covers the gap
// where the executor reads file_path/root/target_path/... while the policy only
// knew the legacy alias names, so the sandbox path check silently covered
// nothing for the common built-in call shape.
func TestToolExecutionPolicy_InspectsCanonicalToolkitArgumentNames(t *testing.T) {
	workspace := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")

	denied := []struct {
		tool string
		args map[string]interface{}
	}{
		{"view", map[string]interface{}{"file_path": outside}},
		{"write", map[string]interface{}{"file_path": outside, "content": "x"}},
		{"edit", map[string]interface{}{"filename": outside, "old_string": "a", "new_string": "b"}},
		{"download", map[string]interface{}{"url": "https://example.com/x", "target_path": outside}},
		{"grep", map[string]interface{}{"pattern": "todo", "root": outside}},
		{"glob", map[string]interface{}{"pattern": "*.go", "directory": outside}},
		{"ls", map[string]interface{}{"search_path": outside}},
		{"shell", map[string]interface{}{"command": "git status", "workdir": outside}},
	}
	for _, testCase := range denied {
		t.Run("denies_"+testCase.tool, func(t *testing.T) {
			err := sandboxedPolicyAllowing(workspace).AllowToolCall(localToolInfo(testCase.tool), testCase.args)
			if err == nil {
				t.Fatalf("expected %s %#v to be sandbox-checked", testCase.tool, testCase.args)
			}
			if !strings.Contains(err.Error(), "outside sandbox allowlist") {
				t.Fatalf("expected sandbox denial for %s, got %v", testCase.tool, err)
			}
		})
	}

	allowed := []struct {
		tool string
		args map[string]interface{}
	}{
		{"view", map[string]interface{}{"file_path": filepath.Join(workspace, "notes.md")}},
		{"write", map[string]interface{}{"file_path": filepath.Join(workspace, "notes.md"), "content": "x"}},
		{"grep", map[string]interface{}{"pattern": "todo", "root": workspace}},
		{"ls", map[string]interface{}{"directory": workspace}},
		{"shell", map[string]interface{}{"command": "git status", "workdir": workspace}},
		{"apply_patch", map[string]interface{}{"patch": strings.Join([]string{
			testPatchMarker + " Begin Patch",
			testPatchMarker + " Add File: " + filepath.Join(workspace, "notes.md"),
			"+hello",
			testPatchMarker + " End Patch",
		}, "\n")}},
	}
	for _, testCase := range allowed {
		t.Run("allows_"+testCase.tool, func(t *testing.T) {
			if err := sandboxedPolicyAllowing(workspace).AllowToolCall(localToolInfo(testCase.tool), testCase.args); err != nil {
				t.Fatalf("expected in-sandbox %s call to pass, got %v", testCase.tool, err)
			}
		})
	}
}

// TestToolExecutionPolicy_ResolvesRelativePathsAgainstSessionWorkspace pins the
// resolution contract: the policy must validate the file the executor touches,
// which anchors relative paths to the session workspace root instead of the
// server process working directory.
func TestToolExecutionPolicy_ResolvesRelativePathsAgainstSessionWorkspace(t *testing.T) {
	workspace := t.TempDir()
	policy := sandboxedPolicyAllowing(workspace)
	info := localToolInfo("write")
	args := map[string]interface{}{"file_path": "notes/todo.md", "content": "x"}

	// Without session context the legacy cwd-based resolution applies, which
	// falls outside this sandbox.
	if err := policy.AllowToolCall(info, args); err == nil {
		t.Fatal("expected cwd-based resolution to fall outside the sandbox allowlist")
	}

	ctx := toolctx.WithWorkspaceRoot(context.Background(), workspace)
	if err := policy.AllowToolCallWithContext(ctx, info, args); err != nil {
		t.Fatalf("expected relative path to resolve inside the session workspace, got %v", err)
	}

	// A workspace root anchors relative paths; it never widens the sandbox.
	absoluteOutside := map[string]interface{}{
		"file_path": filepath.Join(filepath.Dir(workspace), "escape.md"),
		"content":   "x",
	}
	if err := policy.AllowToolCallWithContext(ctx, info, absoluteOutside); err == nil {
		t.Fatal("expected absolute path outside the workspace to stay denied")
	}

	traversal := map[string]interface{}{"file_path": filepath.Join("..", "escape.md"), "content": "x"}
	if err := policy.AllowToolCallWithContext(ctx, info, traversal); err == nil {
		t.Fatal("expected traversal to be cleaned before the sandbox check")
	}
}

// TestToolExecutionPolicy_KeepsProviderDefinedArgumentNamesUntouched freezes the
// other half of the contract: widening built-in coverage must not reinterpret
// arguments of tools the runtime does not own.
func TestToolExecutionPolicy_KeepsProviderDefinedArgumentNamesUntouched(t *testing.T) {
	workspace := t.TempDir()
	args := map[string]interface{}{
		"root":      filepath.Join(t.TempDir(), "index"),
		"directory": "corpus",
		"script":    "echo hi",
	}
	if err := sandboxedPolicyAllowing(workspace).AllowToolCall(localToolInfo("mcp_search_docs"), args); err != nil {
		t.Fatalf("expected provider-defined arguments to stay untouched, got %v", err)
	}
}

// TestPolicyArgKeys_CoverEveryToolkitCanonicalArgument is the drift guard: when a
// built-in tool starts reading a new argument, the policy must either classify it
// or deliberately treat it as an uninspectable payload.
func TestPolicyArgKeys_CoverEveryToolkitCanonicalArgument(t *testing.T) {
	payloadCanonicalArgs := map[string]bool{
		"content":    true,
		"pattern":    true,
		"patterns":   true,
		"old_string": true,
		"new_string": true,
	}

	toolNames := toolargs.ToolkitToolNames()
	if len(toolNames) == 0 {
		t.Fatal("expected the shared toolkit alias table to list the built-in tools")
	}
	for _, toolName := range toolNames {
		aliases, ok := toolargs.ToolkitArgAliasesFor(toolName)
		if !ok {
			t.Fatalf("expected alias table entry for built-in tool %q", toolName)
		}
		keys := policyArgKeysForTool(toolName)
		pairs := append([]toolargs.ToolkitArgAliasPair{}, aliases.Args...)
		for _, field := range aliases.ListFields {
			pairs = append(pairs, field...)
		}
		if len(pairs) == 0 {
			t.Fatalf("expected %q to declare at least one argument", toolName)
		}
		for _, pair := range pairs {
			canonical := strings.ToLower(strings.TrimSpace(pair.Canonical))
			if payloadCanonicalArgs[canonical] {
				if keys.scalar[canonical] {
					t.Fatalf("%q of %q carries a payload but is classified as policy-relevant", canonical, toolName)
				}
				continue
			}
			if !keys.scalar[canonical] {
				t.Fatalf("canonical argument %q of built-in tool %q is not classified by the policy; add it to policyToolkitCanonicalArgClasses or to the payload allowlist", canonical, toolName)
			}
			for _, alias := range pair.Aliases {
				normalizedAlias := strings.ToLower(strings.TrimSpace(alias))
				if normalizedAlias == "" {
					continue
				}
				if !keys.scalar[normalizedAlias] {
					t.Fatalf("alias %q (of %q in %q) is promoted by the executor but not inspected by the policy", alias, canonical, toolName)
				}
			}
		}
	}
}

func TestResolvePolicyPath(t *testing.T) {
	workspace := t.TempDir()
	ctx := toolctx.WithWorkspaceRoot(context.Background(), workspace)
	policy := NewToolExecutionPolicy(nil, false)

	if got := policy.resolvePolicyPath(ctx, filepath.Join(workspace, "a.txt")); got != filepath.Join(workspace, "a.txt") {
		t.Fatalf("expected absolute path to be preserved, got %q", got)
	}
	if got := policy.resolvePolicyPath(ctx, filepath.Join("sub", "a.txt")); got != filepath.Join(workspace, "sub", "a.txt") {
		t.Fatalf("expected relative path to join the workspace root, got %q", got)
	}
	if got := policy.resolvePolicyPath(ctx, filepath.Join("..", "escape.txt")); got != filepath.Clean(filepath.Join(workspace, "..", "escape.txt")) {
		t.Fatalf("expected traversal to be cleaned, got %q", got)
	}
	if got := policy.resolvePolicyPath(context.Background(), filepath.Join("sub", "a.txt")); got != filepath.Join("sub", "a.txt") {
		t.Fatalf("expected path to stay untouched without a workspace root, got %q", got)
	}
	if got := policy.resolvePolicyPath(nil, "a.txt"); got != "a.txt" {
		t.Fatalf("expected nil context to keep the raw path, got %q", got)
	}
	if got := policy.resolvePolicyPath(ctx, "   "); got != "" {
		t.Fatalf("expected blank path to stay blank, got %q", got)
	}

	relativeRoot, err := filepath.Abs(filepath.Join("relative", "root"))
	if err != nil {
		t.Fatalf("resolve relative root: %v", err)
	}
	relativeCtx := toolctx.WithWorkspaceRoot(context.Background(), filepath.Join("relative", "root"))
	if got := policy.resolvePolicyPath(relativeCtx, "a.txt"); got != filepath.Join(relativeRoot, "a.txt") {
		t.Fatalf("expected non-absolute workspace root to be resolved, got %q", got)
	}
}

// The static policy must resolve relative path arguments against the same base
// path the toolkit executes against (SetBasePath) whenever the context carries no
// workspace root; otherwise it validates a different file than the tool touches.
func TestResolvePolicyPathFallsBackToAnchorRoot(t *testing.T) {
	anchor := t.TempDir()
	ctxRoot := t.TempDir()

	policy := NewToolExecutionPolicy(nil, false)
	policy.SetPathAnchorRoot(anchor)

	if got := policy.resolvePolicyPath(context.Background(), filepath.Join("sub", "a.txt")); got != filepath.Join(anchor, "sub", "a.txt") {
		t.Fatalf("expected relative path to join the anchor root, got %q", got)
	}
	if got := policy.resolvePolicyPath(nil, "a.txt"); got != filepath.Join(anchor, "a.txt") {
		t.Fatalf("expected nil context to use the anchor root, got %q", got)
	}
	if got := policy.resolvePolicyPath(context.Background(), filepath.Join("..", "escape.txt")); got != filepath.Clean(filepath.Join(anchor, "..", "escape.txt")) {
		t.Fatalf("expected traversal to be cleaned against the anchor root, got %q", got)
	}
	if got := policy.resolvePolicyPath(context.Background(), filepath.Join(anchor, "abs.txt")); got != filepath.Join(anchor, "abs.txt") {
		t.Fatalf("expected absolute path to be preserved, got %q", got)
	}

	// The session-bound root from ctx always wins over the fallback anchor.
	ctx := toolctx.WithWorkspaceRoot(context.Background(), ctxRoot)
	if got := policy.resolvePolicyPath(ctx, "a.txt"); got != filepath.Join(ctxRoot, "a.txt") {
		t.Fatalf("expected context root to win over the anchor, got %q", got)
	}

	// A blank anchor keeps the historical "leave it to the sandbox" behavior.
	blank := NewToolExecutionPolicy(nil, false)
	blank.SetPathAnchorRoot("   ")
	if got := blank.resolvePolicyPath(context.Background(), "a.txt"); got != "a.txt" {
		t.Fatalf("expected blank anchor to keep the raw path, got %q", got)
	}
}

// A clone must keep the anchor so derived child policies resolve paths the same
// way as the parent (DeriveChild clones before narrowing the allowlist).
func TestSetPathAnchorRootSurvivesCloneAndDeriveChild(t *testing.T) {
	anchor := t.TempDir()
	parent := NewToolExecutionPolicy([]string{"read_file"}, false).SetPathAnchorRoot(anchor)
	if parent.PathAnchorRoot != anchor {
		t.Fatalf("expected anchor %q on parent, got %q", anchor, parent.PathAnchorRoot)
	}
	clone := parent.Clone()
	if clone.PathAnchorRoot != anchor {
		t.Fatalf("expected clone to keep anchor %q, got %q", anchor, clone.PathAnchorRoot)
	}
	child := parent.DeriveChild([]string{"read_file"}, true)
	if child.PathAnchorRoot != anchor {
		t.Fatalf("expected derived child to keep anchor %q, got %q", anchor, child.PathAnchorRoot)
	}
}

// Without a context root the sandbox must still decide on the file the executor
// will touch. The process working directory differs from the anchored workspace
// here, so a cwd-anchored check would reach the opposite verdict for the first
// call and would silently validate the wrong file for the second.
func TestAllowToolCallAnchorsRelativePathToPolicyRoot(t *testing.T) {
	anchor := t.TempDir()
	policy := NewToolExecutionPolicy(nil, false).SetPathAnchorRoot(anchor)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:      true,
		AllowedPaths: []string{anchor},
	})
	info := skill.ToolInfo{Name: "view"}

	if err := policy.AllowToolCall(info, map[string]interface{}{"file_path": "inside.txt"}); err != nil {
		t.Fatalf("expected anchored relative path inside the workspace to be allowed, got %v", err)
	}
	if err := policy.AllowToolCall(info, map[string]interface{}{"file_path": filepath.Join("..", "escape.txt")}); err == nil {
		t.Fatal("expected anchored traversal out of the workspace to be denied")
	}
}

func TestHasMutationHints_DetectsThirdPartyMutationNames(t *testing.T) {
	mutations := []map[string]interface{}{
		{"write_paths": []interface{}{"a.go"}},
		{"files_written": []interface{}{"a.go"}},
		{"deleted_files": "a.go"},
		{"created_paths": []string{"a.go"}},
		{"mutated_uris": "https://example.com"},
		{"patched_uri": "https://example.com"},
		{"renamed_files": map[string]interface{}{"a.go": "b.go"}},
		{"writes": 2},
	}
	for _, args := range mutations {
		if !HasMutationHints(args) {
			t.Fatalf("expected %#v to be detected as a mutation hint", args)
		}
	}

	reads := []map[string]interface{}{
		{"path": "a.go"},
		{"pattern": "todo"},
		{"created_after": "2026-01-01"},
		{"updated_at": "2026-01-01"},
		{"updated_ids": []interface{}{1}},
		{"search_paths": []interface{}{"docs"}},
		{"write_enabled": true},
	}
	for _, args := range reads {
		if HasMutationHints(args) {
			t.Fatalf("expected %#v to stay a read hint", args)
		}
	}
}

// TestToolExecutionPolicy_AllowToolCall_RemoteFSOwnerSkipsLocalPathChecks 锁定
// P1-4：MCP 工具服务端/浏览器等非 runtime 归属的路径不参与本机 workspace 拼接
// 与沙箱校验（远端自行解析），runtime 归属的同名参数仍保持拦截。
func TestToolExecutionPolicy_AllowToolCall_RemoteFSOwnerSkipsLocalPathChecks(t *testing.T) {
	root := t.TempDir()
	policy := NewToolExecutionPolicy(nil, false)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:      true,
		AllowedPaths: []string{root},
	})
	outside := filepath.Join(root, "..", "outside.txt")

	// Baseline: runtime-owned (no fs_owner metadata) outside path stays blocked.
	err := policy.AllowToolCall(skill.ToolInfo{
		Name:          "read_file",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
	}, map[string]interface{}{"path": outside})
	if err == nil {
		t.Fatal("expected runtime-owned path outside the sandbox to be blocked")
	}

	// Same path name, remote-owned: the server resolves it, so no local check.
	err = policy.AllowToolCall(skill.ToolInfo{
		Name:          "browser_take_screenshot",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
		Metadata: map[string]interface{}{
			runtimetypes.ToolMetadataFSOwnerKey: runtimetypes.ToolFSOwnerToolServer,
		},
	}, map[string]interface{}{"path": outside})
	if err != nil {
		t.Fatalf("remote-owned path must not be sandbox-checked locally: %v", err)
	}
}

// TestToolExecutionPolicy_AllowToolCall_DeclaredOutputRoleUsesWriteChecks 锁定
// P1-4 的共享契约：声明为 output 的路径按写校验，未声明的同名参数保持原有
// 读校验，因此在只读子目录里读放行、写拦截。
func TestToolExecutionPolicy_AllowToolCall_DeclaredOutputRoleUsesWriteChecks(t *testing.T) {
	root := t.TempDir()
	docs := filepath.Join(root, "docs")
	policy := NewToolExecutionPolicy(nil, false)
	policy.Sandbox = executor.NewSandbox(&executor.SandboxConfig{
		Enabled:       true,
		AllowedPaths:  []string{root},
		ReadOnlyPaths: []string{docs},
	})

	if err := policy.AllowToolCall(skill.ToolInfo{
		Name:          "read_file",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
	}, map[string]interface{}{"path": filepath.Join(docs, "a.txt")}); err != nil {
		t.Fatalf("reading inside a read-only path must stay allowed: %v", err)
	}

	err := policy.AllowToolCall(skill.ToolInfo{
		Name:          "export_tool",
		MCPTrustLevel: "local",
		ExecutionMode: "local_mcp",
		Metadata: map[string]interface{}{
			runtimetypes.ToolMetadataPathRolesKey: map[string]interface{}{
				"path": runtimetypes.ToolPathRoleOutput,
			},
		},
	}, map[string]interface{}{"path": filepath.Join(docs, "out.csv")})
	if err == nil {
		t.Fatal("declared output role must be validated as a write")
	}
}

// 别名身份互通（2026-10-16）：read 是 view 的现役注册别名（同一工具身份），
// 名单无论写哪个拼写都指同一个工具。本组测试钉死三向语义：
//  1. allowlist 写 "read"（别名）⇒ 规范名 "view" 请求放行；
//  2. allowlist 写 "view"（规范名）⇒ 别名 "read" 请求放行；
//  3. deny 写任一拼写 ⇒ 同一工具的其它拼写同样被拒（别名 deny 不可被
//     规范名调用绕过——修复前的字面匹配会漏掉这个方向）。
func TestToolExecutionPolicy_AliasIdentitySharedAcrossAllowAndDeny(t *testing.T) {
	// allowlist 写别名 read：view 请求放行（同一身份）。
	byAlias := NewToolExecutionPolicy([]string{"read"}, false)
	if err := byAlias.AllowTool("read"); err != nil {
		t.Fatalf("allowlist 写别名 read 应放行 read: %v", err)
	}
	if err := byAlias.AllowTool("view"); err != nil {
		t.Fatalf("allowlist 写别名 read 应放行规范名 view（同一工具身份）: %v", err)
	}
	if err := byAlias.AllowTool("grep"); err == nil {
		t.Fatal("其它工具不受影响")
	}

	// allowlist 写规范名 view：别名 read 请求放行。
	byCanonical := NewToolExecutionPolicy([]string{"view"}, false)
	if err := byCanonical.AllowTool("view"); err != nil {
		t.Fatalf("allowlist 写 view 应放行 view: %v", err)
	}
	if err := byCanonical.AllowTool("read"); err != nil {
		t.Fatalf("allowlist 写 view 应放行别名 read（同一工具身份）: %v", err)
	}

	// deny 任一拼写 ⇒ 同一工具的其它拼写都被拒（deny 恒优先的身份口径）。
	denyAlias := NewToolExecutionPolicy([]string{"*"}, false)
	denyAlias.DeniedTools = map[string]bool{"read": true}
	if err := denyAlias.AllowTool("read"); err == nil {
		t.Fatal("deny read 应拦 read")
	}
	if err := denyAlias.AllowTool("view"); err == nil {
		t.Fatal("deny read 应同样拦住规范名 view（别名 deny 不可被规范名绕过）")
	}
	denyCanonical := NewToolExecutionPolicy([]string{"*"}, false)
	denyCanonical.DeniedTools = map[string]bool{"view": true}
	if err := denyCanonical.AllowTool("view"); err == nil {
		t.Fatal("deny view 应拦 view")
	}
	if err := denyCanonical.AllowTool("read"); err == nil {
		t.Fatal("deny view 应同样拦住别名 read")
	}

	// 退役拼写（LegacyReplacement）同样参与身份折叠：background_task → job_start。
	legacy := NewToolExecutionPolicy([]string{"background_task"}, false)
	if err := legacy.AllowTool("job_start"); err != nil {
		t.Fatalf("allowlist 写退役拼写 background_task 应放行 job_start: %v", err)
	}
	denyLegacy := NewToolExecutionPolicy([]string{"*"}, false)
	denyLegacy.DeniedTools = map[string]bool{"task_kill": true}
	if err := denyLegacy.AllowTool("job_cancel"); err == nil {
		t.Fatal("deny 退役拼写 task_kill 应拦住 job_cancel")
	}
}

// artifact_read is a runtime contract: a profile that lists its task tools but
// omits the reader still gets it, while an explicit deny always wins.
func TestToolExecutionPolicy_ContractualToolSurvivesNarrowAllowlist(t *testing.T) {
	policy := NewToolExecutionPolicy([]string{"view", "shell"}, false)
	if err := policy.AllowTool("artifact_read"); err != nil {
		t.Fatalf("contractual tool must survive a narrow allowlist, got %v", err)
	}
	if !policy.AllowsDefinition("artifact_read") {
		t.Fatal("artifact_read definition must be advertised")
	}

	policy.DeniedTools = map[string]bool{"artifact_read": true}
	if err := policy.AllowTool("artifact_read"); err == nil {
		t.Fatal("explicit deny must override the contract")
	}
	if policy.AllowsDefinition("artifact_read") {
		t.Fatal("explicit deny must hide the definition")
	}
}

// An explicitly empty allowlist (DisableTools) keeps its total-disable
// semantics: the contract fills an omitted entry, it does not re-enable a
// deliberately empty surface.
func TestToolExecutionPolicy_ContractualToolBlockedByEmptyAllowlist(t *testing.T) {
	policy := NewToolExecutionPolicy([]string{}, false)
	if err := policy.AllowTool("artifact_read"); err == nil {
		t.Fatal("empty allowlist must block the contractual tool")
	}
	if policy.AllowsDefinition("artifact_read") {
		t.Fatal("empty allowlist must hide the contractual definition")
	}
}

// Every registry entry declared Contractual must be granted by a narrow
// allowlist and honoring the same single source. This is the T11 contract test:
// a new contractual entry cannot be added without a working grant path.
func TestContractualEntriesAreGrantedByNarrowAllowlist(t *testing.T) {
	names := toolregistry.ContractualNames()
	if len(names) == 0 {
		t.Fatal("expected at least artifact_read to be declared Contractual")
	}
	for _, name := range names {
		policy := NewToolExecutionPolicy([]string{"view"}, false)
		if err := policy.AllowTool(name); err != nil {
			t.Fatalf("contractual entry %q must be granted by a narrow allowlist, got %v", name, err)
		}
		if !policy.AllowsDefinition(name) {
			t.Fatalf("contractual entry %q must be advertised", name)
		}
	}
}

// A host may construct ToolExecutionPolicy as a struct literal; the contract
// must still come from the registry instead of silently disappearing.
func TestToolExecutionPolicy_LiteralPolicyHonorsContract(t *testing.T) {
	policy := &ToolExecutionPolicy{
		AllowlistEnabled: true,
		AllowedTools:     map[string]bool{"view": true},
	}
	if err := policy.AllowTool("artifact_read"); err != nil {
		t.Fatalf("literal policy must honor the registry contract, got %v", err)
	}
}
