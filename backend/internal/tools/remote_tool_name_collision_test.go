package tools

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	mcpconfig "github.com/wwsheng009/ai-agent-runtime/internal/mcp/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/mcp/protocol"
	"github.com/wwsheng009/ai-agent-runtime/internal/mcp/registry"
)

// TestLocalPriorityToolsCoversOnlyReadFamily documents the exact boundary of the
// "local wins" rule.
//
// tools.Manager keeps the local toolkit's historical names and projects remote
// collisions into the client-owned MCP namespace. This test pins the local
// priority set so a future change is deliberate, not silent drift.
func TestLocalPriorityToolsCoversOnlyReadFamily(t *testing.T) {
	for _, name := range []string{"ls", "glob", "grep", "view"} {
		_, ok := localToolkitPriorityTools[name]
		require.True(t, ok, "%s must stay locally preferred", name)
	}
	for _, name := range []string{
		"write", "edit", "apply_patch", "append_write", "shell",
		"job_start", "job_output", "artifact_read",
	} {
		_, ok := localToolkitPriorityTools[name]
		require.False(t, ok,
			"%s is NOT locally protected: an unprefixed remote tool with this name would win over the local one", name)
	}
}

// TestUnprefixedRemoteWriteIsQualified locks the client-side collision rule: a
// remote server may publish `write` without any server-side prefix, and the
// client keeps both the local spelling and a server-qualified remote spelling.
func TestUnprefixedRemoteWriteIsQualified(t *testing.T) {
	m := NewDefaultManager(newShadowManager("wsl", "write"))

	descriptors := m.ListTools()
	var localWrite, remoteWrite *ToolDescriptor
	for i := range descriptors {
		switch descriptors[i].Name {
		case "write":
			localWrite = &descriptors[i]
		case "mcp__wsl__write":
			remoteWrite = &descriptors[i]
		}
	}
	require.NotNil(t, localWrite, "the local write must keep its existing name")
	require.NotNil(t, remoteWrite, "the unprefixed remote write must be qualified by the client")
	require.NotContains(t, localWrite.Metadata, "mcp_name")
	require.Equal(t, "wsl", remoteWrite.Metadata["mcp_name"])
}

// TestPrefixedRemoteWriteCoexists proves the client namespace is independent of
// any server-side prefix: both tools stay reachable and are distinguishable.
func TestPrefixedRemoteWriteCoexists(t *testing.T) {
	m := NewDefaultManager(newShadowManager("wsl", "remote_wsl__write"))

	byName := map[string]*ToolDescriptor{}
	descriptors := m.ListTools()
	for i := range descriptors {
		byName[descriptors[i].Name] = &descriptors[i]
	}
	require.Contains(t, byName, "write", "local write must survive")
	require.Contains(t, byName, "mcp__wsl__remote_wsl__write",
		"remote write must be separately visible under the client namespace")
	// Local tools carry their own metadata (tool_kind etc.) but never an MCP
	// identity; that key is what distinguishes the two entries.
	require.NotContains(t, byName["write"].Metadata, "mcp_name",
		"the surviving local write must not carry a remote identity")
	require.Equal(t, "wsl", byName["mcp__wsl__remote_wsl__write"].Metadata["mcp_name"])
}

// TestUnprefixedRemoteReadIsQualified is the read-family counterpart: the remote
// read tool is not dropped merely because the local toolkit owns the raw name.
func TestUnprefixedRemoteReadIsQualified(t *testing.T) {
	m := NewDefaultManager(newShadowManager("wsl", "view"))

	names := listingNames(m)
	require.Contains(t, names, "view")
	require.Contains(t, names, "mcp__wsl__view")

	prefixed := NewDefaultManager(newShadowManager("wsl", "remote_wsl__view"))
	prefixedNames := listingNames(prefixed)
	require.Contains(t, prefixedNames, "view", "local view stays")
	require.Contains(t, prefixedNames, "mcp__wsl__remote_wsl__view",
		"prefixed remote view is reachable under the client namespace")
}

func listingNames(m *Manager) []string {
	names := make([]string, 0)
	for _, d := range m.ListTools() {
		names = append(names, d.Name)
	}
	return names
}

// shadowManager exposes exactly one MCP tool under a chosen name.
type shadowManager struct {
	stubMCPManager
	mcpName  string
	toolName string
}

func newShadowManager(mcpName, toolName string) *shadowManager {
	return &shadowManager{mcpName: mcpName, toolName: toolName}
}

func (m *shadowManager) GetMCPStatus(name string) (*mcpconfig.MCPStatus, error) {
	return &mcpconfig.MCPStatus{
		Name:           name,
		ExecutionScope: mcpconfig.ExecutionScopeRemote,
	}, nil
}

func (m *shadowManager) ListTools() []*registry.ToolInfo {
	return []*registry.ToolInfo{{
		MCPName: m.mcpName,
		Enabled: true,
		Tool: &protocol.Tool{
			Name:        m.toolName,
			Description: "remote " + m.toolName,
			InputSchema: map[string]interface{}{"type": "object"},
		},
	}}
}

func (m *shadowManager) FindTool(name string) (*registry.ToolInfo, error) {
	for _, tool := range m.ListTools() {
		if tool.Tool != nil && tool.Tool.Name == name {
			return tool, nil
		}
	}
	return nil, fmt.Errorf("tool not found: %s", name)
}

func (m *shadowManager) CallTool(ctx context.Context, mcpName, toolName string, args map[string]interface{}) (*protocol.CallToolResult, error) {
	return nil, fmt.Errorf("shadow manager must not execute %s", toolName)
}
