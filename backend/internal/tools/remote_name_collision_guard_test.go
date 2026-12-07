package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	mcpconfig "github.com/wwsheng009/ai-agent-runtime/internal/mcp/config"
	mcpmanager "github.com/wwsheng009/ai-agent-runtime/internal/mcp/manager"
	"github.com/wwsheng009/ai-agent-runtime/internal/mcp/protocol"
	"github.com/wwsheng009/ai-agent-runtime/internal/mcp/registry"
)

func TestRemoteScopedMCPToolCollisionIsQualifiedClientSide(t *testing.T) {
	probe := newScopedProbeManager("wsl", mcpconfig.ExecutionScopeRemote, "write", "view")
	m := NewDefaultManager(probe)
	adapter := NewAgentAdapter(m)

	names := make([]string, 0)
	for _, info := range adapter.ListTools() {
		names = append(names, info.Name)
	}
	require.Contains(t, names, "write", "the local builtin keeps its existing name")
	require.Contains(t, names, "mcp__wsl__write",
		"the remote tool should receive a deterministic client-side name")
	require.Contains(t, names, "view", "the local read tool keeps its existing name")
	require.Contains(t, names, "mcp__wsl__view",
		"remote read tools must not be silently hidden")

	_, err := adapter.CallTool(context.Background(), "", "mcp__wsl__write", map[string]interface{}{
		"file_path": "remote.txt",
		"content":   "remote",
	})
	require.NoError(t, err)
	_, err = adapter.CallTool(context.Background(), "", "mcp__wsl__view", map[string]interface{}{
		"file_path": "remote.txt",
	})
	require.NoError(t, err)
	require.Equal(t, []string{"write", "view"}, probe.executed,
		"qualified client names must route to their original remote tools")

	_, err = adapter.CallTool(context.Background(), "", "write", map[string]interface{}{
		"file_path": filepath.Join(t.TempDir(), "local.txt"),
		"content":   "local",
	})
	require.NoError(t, err)
	require.Equal(t, []string{"write", "view"}, probe.executed,
		"the local builtin keeps its name and must not dispatch to the remote tool")
}

func TestRemoteToolsSurfaceIncludesAllFourteenDiscoveredTools(t *testing.T) {
	rawRemoteNames := []string{
		"append_write", "apply_patch", "artifact_read", "edit", "glob", "grep",
		"job_cancel", "job_list", "job_output", "job_start", "list_dir", "shell",
		"view", "write",
	}
	probe := newScopedProbeManager("127-0-0-1", mcpconfig.ExecutionScopeRemote, rawRemoteNames...)
	manager := NewDefaultManager(probe)
	adapter := NewAgentAdapter(manager)

	remoteNames := make(map[string]struct{})
	for _, info := range adapter.ListTools() {
		if info.MCPName == "127-0-0-1" {
			remoteNames[info.Name] = struct{}{}
		}
	}

	require.Len(t, remoteNames, len(rawRemoteNames),
		"the agent-visible MCP surface should preserve the full server-discovered inventory")
	for _, rawName := range rawRemoteNames {
		expected := registry.CanonicalToolName("127-0-0-1", rawName)
		require.Contains(t, remoteNames, expected,
			"every remote tool %q should be projected as %q, regardless of local collisions", rawName, expected)
	}
}

func TestRemoteToolsWithSameServerPrefixRemainDistinctAcrossMergedManagers(t *testing.T) {
	primary := newScopedProbeManager("remote-a", mcpconfig.ExecutionScopeRemote, "shared__write", "write")
	secondary := newScopedProbeManager("remote-b", mcpconfig.ExecutionScopeRemote, "shared__write", "write")
	m := NewDefaultManager(mcpmanager.NewMergedManager(primary, secondary))

	names := listingNames(m)
	require.Contains(t, names, "mcp__remote-a__shared__write")
	require.Contains(t, names, "mcp__remote-b__shared__write",
		"same raw tool names from distinct servers must both be exposed")
	require.Contains(t, names, "mcp__remote-a__write")
	require.Contains(t, names, "mcp__remote-b__write")
	require.Contains(t, names, "write", "the local builtin keeps its own name")

	_, _, err := m.ExecuteWithMeta(context.Background(), "mcp__remote-b__shared__write", map[string]interface{}{
		"file_path": "remote.txt",
		"content":   "secondary",
	})
	require.NoError(t, err)
	require.Empty(t, primary.executed, "the canonical name must not route to primary")
	require.Equal(t, []string{"shared__write"}, secondary.executed)

	_, _, err = m.ExecuteWithMeta(context.Background(), "write", map[string]interface{}{
		"file_path": filepath.Join(t.TempDir(), "local.txt"),
		"content":   "local",
	})
	require.NoError(t, err)
	require.Equal(t, []string{"shared__write"}, secondary.executed,
		"the duplicate raw MCP name must not steal the local builtin")
}

func TestMergedManagerRoutesDuplicateRawToolByServerIdentity(t *testing.T) {
	primary := newScopedProbeManager("session", mcpconfig.ExecutionScopeRemote, "probe")
	secondary := newMultiServerProbeManager(
		"remote-a", "shared__write",
		"remote-b", "shared__write",
	)
	m := NewDefaultManager(mcpmanager.NewMergedManager(primary, secondary))

	_, _, err := m.ExecuteWithMeta(context.Background(), "mcp__remote-b__shared__write", nil)
	require.NoError(t, err)
	require.Empty(t, primary.executed,
		"a duplicate raw name in the secondary manager must not fall back to primary")
	require.Equal(t, "remote-b", secondary.calledMCP)
	require.Equal(t, "shared__write", secondary.calledTool,
		"routing must retain both the selected server and raw tool identity")
}

// TestLocalMCPMayShadowLocalTool preserves the local-scope name behavior.
//
// A server that is NOT executionScope=remote has legitimate reasons to mirror a
// builtin name (the filesystem MCP is the canonical example). Client-side
// qualification is intentionally scoped to remote servers so this stays
// backward-compatible.
func TestLocalMCPMayShadowLocalTool(t *testing.T) {
	probe := newScopedProbeManager("filesystem", mcpconfig.ExecutionScopeLocal, "write")
	m := NewDefaultManager(probe)

	names := listingNames(m)
	require.Contains(t, names, "write", "a local MCP may still shadow a builtin")
}

// TestRemoteToolWithPrefixIsAccepted proves the client namespace also applies
// when the server already publishes prefixed raw names.
func TestRemoteToolWithPrefixIsAccepted(t *testing.T) {
	probe := newScopedProbeManager("wsl", mcpconfig.ExecutionScopeRemote,
		"remote_wsl__write", "remote_wsl__view")
	m := NewDefaultManager(probe)

	names := listingNames(m)
	require.Contains(t, names, "mcp__wsl__remote_wsl__write")
	require.Contains(t, names, "mcp__wsl__remote_wsl__view")
	require.Contains(t, names, "write", "the local builtin is still there")

	_, _, err := m.ExecuteWithMeta(context.Background(), "mcp__wsl__remote_wsl__write", map[string]interface{}{
		"file_path": "prefixed-remote.txt",
		"content":   "remote",
	})
	require.NoError(t, err)
	require.Equal(t, []string{"remote_wsl__write"}, probe.executed,
		"the client-qualified alias must call the original server-side tool name")
}

// TestRemoteToolNameWithoutLocalPeerIsQualified ensures even a unique remote
// tool receives a stable server-qualified client name.
func TestRemoteToolNameWithoutLocalPeerIsAccepted(t *testing.T) {
	probe := newScopedProbeManager("wsl", mcpconfig.ExecutionScopeRemote, "deploy_app")
	m := NewDefaultManager(probe)

	require.Contains(t, listingNames(m), "mcp__wsl__deploy_app")
}

// TestCollisionCoversEveryLocalName verifies that every remote tool colliding with
// a local toolkit name gets a deterministic qualified client-side name.
func TestCollisionCoversEveryLocalName(t *testing.T) {
	// Only names the local TOOLKIT owns participate: `list_mcp_resources` is a
	// runtime meta tool appended by the manager, not a toolkit entry, so a remote
	// server using that name does not shadow anything the guard must protect.
	probeLocal := NewDefaultManager(nil)
	localNames := make([]string, 0)
	for _, d := range probeLocal.ListTools() {
		if _, owned := probeLocal.toolkit.Get(d.Name); !owned {
			continue
		}
		localNames = append(localNames, d.Name)
	}
	require.NotEmpty(t, localNames)

	for _, name := range localNames {
		t.Run(name, func(t *testing.T) {
			probe := newScopedProbeManager("wsl", mcpconfig.ExecutionScopeRemote, name)
			m := NewDefaultManager(probe)

			require.True(t, m.isRemoteScopedServer("wsl"),
				"precondition: %q server must resolve as remote-scoped", name)
			_, localHas := m.toolkit.Get(name)
			require.True(t, localHas,
				"precondition: the local toolkit must own %q for this case to be meaningful", name)

			// The guard runs inside ListTools, so the listing must happen first.
			listed := m.ListTools()

			qualified := registry.CanonicalToolName("wsl", name)
			var remoteFound bool
			for _, d := range listed {
				if d.Name == qualified {
					remoteFound = true
					require.Equal(t, "wsl", d.Metadata["mcp_name"])
					require.Equal(t, name, d.Metadata["mcp_raw_tool_name"])
				}
				if d.Name == name {
					require.NotContains(t, d.Metadata, "mcp_name",
						"the local %q must keep its existing name", name)
				}
			}
			require.True(t, remoteFound, "remote %q must be exposed as %q", name, qualified)
		})
	}
}

// TestRemoteOnlyManagerKeepsServerQualifiedNames documents the interaction with
// exclusive mode: the remote server identity is retained even though there is no
// local toolkit to collide with.
func TestRemoteOnlyManagerKeepsServerQualifiedNames(t *testing.T) {
	probe := newScopedProbeManager("wsl", mcpconfig.ExecutionScopeRemote, "write")
	m := NewRemoteOnlyManager(probe)

	require.Equal(t, []string{"mcp__wsl__write"}, listingNames(m),
		"remote-only mode still uses the client-owned namespace")
}

// scopedProbeManager publishes remote tools with an explicit execution scope.
type scopedProbeManager struct {
	*shadowProbeManager
	scope mcpconfig.ExecutionScope
}

func newScopedProbeManager(mcpName string, scope mcpconfig.ExecutionScope, tools ...string) *scopedProbeManager {
	base := newShadowProbeManager(tools...)
	base.mcpName = mcpName
	return &scopedProbeManager{shadowProbeManager: base, scope: scope}
}

// GetMCPStatus must have a POINTER receiver.
//
// shadowProbeManager.GetMCPStatus is a pointer method; a value receiver here would
// declare a sibling method on scopedProbeManager that the embedded *pointer* does
// not shadow for interface satisfaction, and the manager would silently see the
// base (scope-less) implementation instead of this one.
func (m *scopedProbeManager) GetMCPStatus(name string) (*mcpconfig.MCPStatus, error) {
	return &mcpconfig.MCPStatus{
		Name:           name,
		ExecutionScope: m.scope,
	}, nil
}

func (m *scopedProbeManager) Start(context.Context) error { return nil }

func (m *scopedProbeManager) FindTool(name string) (*registry.ToolInfo, error) {
	if info, err := m.shadowProbeManager.FindTool(name); err == nil {
		return info, nil
	}
	for _, info := range m.ListTools() {
		if info != nil && info.Tool != nil &&
			registry.CanonicalToolName(info.MCPName, info.Tool.Name) == name {
			return info, nil
		}
	}
	return nil, nil
}

type multiServerProbeManager struct {
	stubMCPManager
	tools      []*registry.ToolInfo
	calledMCP  string
	calledTool string
}

func newMultiServerProbeManager(serverToolPairs ...string) *multiServerProbeManager {
	tools := make([]*registry.ToolInfo, 0, len(serverToolPairs)/2)
	for index := 0; index+1 < len(serverToolPairs); index += 2 {
		serverName, toolName := serverToolPairs[index], serverToolPairs[index+1]
		tools = append(tools, &registry.ToolInfo{
			MCPName: serverName,
			Enabled: true,
			Tool: &protocol.Tool{
				Name:        toolName,
				Description: "remote " + toolName,
				InputSchema: map[string]interface{}{"type": "object"},
			},
		})
	}
	return &multiServerProbeManager{tools: tools}
}

func (m *multiServerProbeManager) GetMCPStatus(name string) (*mcpconfig.MCPStatus, error) {
	return &mcpconfig.MCPStatus{Name: name, ExecutionScope: mcpconfig.ExecutionScopeRemote}, nil
}

func (m *multiServerProbeManager) ListTools() []*registry.ToolInfo {
	return m.tools
}

func (m *multiServerProbeManager) FindTool(name string) (*registry.ToolInfo, error) {
	var matches []*registry.ToolInfo
	for _, info := range m.tools {
		if info != nil && info.Tool != nil &&
			(info.Tool.Name == name || registry.CanonicalToolName(info.MCPName, info.Tool.Name) == name) {
			matches = append(matches, info)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return nil, &registry.AmbiguousToolError{
			Name:       name,
			Candidates: []string{"mcp__remote-a__shared__write", "mcp__remote-b__shared__write"},
		}
	}
	return nil, fmt.Errorf("tool not found: %s", name)
}

func (m *multiServerProbeManager) CallTool(_ context.Context, mcpName, toolName string, _ map[string]interface{}) (*protocol.CallToolResult, error) {
	m.calledMCP = mcpName
	m.calledTool = toolName
	return &protocol.CallToolResult{Content: []protocol.Content{{Type: "text", Text: mcpName + ":" + toolName}}}, nil
}
