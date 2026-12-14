package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type surfaceIsolationMCPManager struct{}

func (m *surfaceIsolationMCPManager) FindTool(toolName string) (skill.ToolInfo, error) {
	return skill.ToolInfo{Name: toolName, Enabled: true}, nil
}

func (m *surfaceIsolationMCPManager) CallTool(ctx interface{}, mcpName, toolName string, args map[string]interface{}) (interface{}, error) {
	return "ok", nil
}

func (m *surfaceIsolationMCPManager) ListTools() []skill.ToolInfo {
	return []skill.ToolInfo{
		{Name: "artifact_read", Description: "Read an artifact", Enabled: true},
		{Name: "fetch", Description: "Fetch a URL", Enabled: true},
		{Name: "grep", Description: "Search file contents", Enabled: true},
		{Name: "shell", Description: "Run a shell command", Enabled: true},
		{Name: "view", Description: "Read a file", Enabled: true},
		{Name: "write", Description: "Write a file", Enabled: true},
	}
}

func TestSubagentExplicitWhitelistOverridesInheritedFrozenSurface(t *testing.T) {
	runtime := llm.NewLLMRuntime(nil)
	provider := &SequenceLLMProvider{
		name: "test-provider",
		responses: []*llm.LLMResponse{
			{Content: "Ran the command.", Model: "test-model"},
		},
	}
	require.NoError(t, runtime.RegisterProvider("test-provider", provider))

	parent := NewAgentWithLLM(&Config{
		Name:         "parent",
		Provider:     "test-provider",
		Model:        "test-model",
		MaxSteps:     3,
		SystemPrompt: "Parent system prompt.",
	}, &surfaceIsolationMCPManager{}, runtime)
	parent.SetSubagentScheduler(NewSubagentScheduler(parent, SubagentSchedulerConfig{
		MaxConcurrent: 1,
		MaxDepth:      1,
	}))

	// Simulate the parent turn's frozen surface. The child inherits this
	// context; without a child-local snapshot it would receive this broad
	// schema instead of its explicit tools_whitelist.
	parentSnapshot := &inMemoryTurnToolSurfaceSnapshot{}
	parentCtx := WithTurnToolSurfaceSnapshot(context.Background(), parentSnapshot)
	require.NoError(t, parentSnapshot.SaveTurnToolSurface(parentCtx, []types.ToolDefinition{
		{Name: "artifact_read"},
		{Name: "fetch"},
		{Name: "grep"},
		{Name: "shell"},
		{Name: "view"},
		{Name: "write"},
	}))

	results, err := parent.GetSubagentScheduler().RunChildren(parentCtx, SubagentRunOptions{
		TraceID:         "trace_surface_isolation",
		ParentSessionID: "parent-session",
		Depth:           1,
	}, []SubagentTask{
		{
			ID:             "git-status-1",
			Role:           "verifier",
			Goal:           "Run git status and return the raw output.",
			ReadOnly:       true,
			ToolsWhitelist: []string{"shell"},
			BudgetTokens:   8192,
		},
	})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].Success, results[0].Error)

	req := firstNonCompactLLMRequest(provider.requests)
	require.NotNil(t, req, "expected a child LLM request")
	names := toolDefinitionNames(req.Tools)
	require.Equal(t, []string{"artifact_read", "shell"}, names)
	require.NotContains(t, names, "grep")
	require.NotContains(t, names, "write")

	effective, ok := req.Metadata["effective_tool_surface"].(map[string]interface{})
	require.True(t, ok, "expected effective_tool_surface metadata")
	require.Equal(t, 2, effective["count"])
}

func TestSubagentOmittedWhitelistInheritsParentFrozenSurface(t *testing.T) {
	runtime := llm.NewLLMRuntime(nil)
	provider := &SequenceLLMProvider{
		name: "test-provider",
		responses: []*llm.LLMResponse{
			{Content: "Inspected the repository.", Model: "test-model"},
		},
	}
	require.NoError(t, runtime.RegisterProvider("test-provider", provider))

	parent := NewAgentWithLLM(&Config{
		Name:         "parent",
		Provider:     "test-provider",
		Model:        "test-model",
		MaxSteps:     3,
		SystemPrompt: "Parent system prompt.",
	}, &surfaceIsolationMCPManager{}, runtime)
	parent.SetToolExecutionPolicy(NewToolExecutionPolicy([]string{
		"artifact_read", "fetch", "grep", "shell", "view", "write",
	}, false))
	parent.SetSubagentScheduler(NewSubagentScheduler(parent, SubagentSchedulerConfig{
		MaxConcurrent: 1,
		MaxDepth:      1,
	}))

	parentSnapshot := &inMemoryTurnToolSurfaceSnapshot{}
	parentCtx := WithTurnToolSurfaceSnapshot(context.Background(), parentSnapshot)
	require.NoError(t, parentSnapshot.SaveTurnToolSurface(parentCtx, []types.ToolDefinition{
		{Name: "artifact_read"},
		{Name: "fetch"},
		{Name: "grep"},
		{Name: "shell"},
		{Name: "view"},
		{Name: "write"},
	}))

	results, err := parent.GetSubagentScheduler().RunChildren(parentCtx, SubagentRunOptions{
		TraceID:         "trace_surface_inherit",
		ParentSessionID: "parent-session",
		Depth:           1,
	}, []SubagentTask{
		{
			ID:           "inherit-parent-surface",
			Role:         "verifier",
			Goal:         "Inspect the repository and report findings.",
			ReadOnly:     true,
			BudgetTokens: 8192,
		},
	})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.True(t, results[0].Success, results[0].Error)

	req := firstNonCompactLLMRequest(provider.requests)
	require.NotNil(t, req, "expected a child LLM request")
	names := toolDefinitionNames(req.Tools)
	require.Equal(t, []string{"artifact_read", "fetch", "grep", "shell", "view"}, names)
	require.NotContains(t, names, "write", "read-only inheritance must still remove write tools")
}
