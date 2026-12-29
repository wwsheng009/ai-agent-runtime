package aiclitools

import (
	"context"
	"fmt"
	"strings"

	runtimeskill "github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
)

type CapabilityMCPManager struct {
	Registry       *Registry
	Next           runtimeskill.MCPManager
	ContextFactory SessionContextFactory
	Path           ExposurePath
	// MCPName is set only for an actual server. Local capabilities share
	// the manager interface without acquiring a synthetic MCP identity.
	MCPName string
	Enabled func() bool
}

func (m *CapabilityMCPManager) ListTools() []runtimeskill.ToolInfo {
	var tools []runtimeskill.ToolInfo
	if m != nil && m.Next != nil {
		tools = append(tools, m.Next.ListTools()...)
	}
	if m == nil || m.Registry == nil || !m.enabled() {
		return tools
	}
	for _, cap := range m.Registry.ListForPath(m.exposurePath()) {
		if containsToolInfo(tools, cap.Name) {
			continue
		}
		tools = append(tools, m.toolInfo(cap))
	}
	return tools
}

func (m *CapabilityMCPManager) FindTool(toolName string) (runtimeskill.ToolInfo, error) {
	toolName = strings.TrimSpace(toolName)
	if m != nil && m.Registry != nil && m.enabled() {
		if cap, ok := m.Registry.Get(toolName); ok && cap.SupportsPath(m.exposurePath()) {
			return m.toolInfo(cap), nil
		}
	}
	if m != nil && m.Next != nil {
		return m.Next.FindTool(toolName)
	}
	return runtimeskill.ToolInfo{}, fmt.Errorf("tool '%s' not found", toolName)
}

func (m *CapabilityMCPManager) CallTool(ctx interface{}, mcpName, toolName string, args map[string]interface{}) (interface{}, error) {
	output, _, err := m.CallToolWithMeta(ctx, mcpName, toolName, args)
	return output, err
}

// CallToolWithMeta preserves execution metadata from both local capabilities
// and the wrapped runtime tool surface.
func (m *CapabilityMCPManager) CallToolWithMeta(ctx interface{}, mcpName, toolName string, args map[string]interface{}) (interface{}, map[string]interface{}, error) {
	toolName = strings.TrimSpace(toolName)
	// An explicitly addressed server must never invoke a same-named local
	// capability. Normal local calls have an empty MCP name.
	server := strings.TrimSpace(mcpName)
	if m != nil && m.Registry != nil && (server == "" || server == strings.TrimSpace(m.MCPName)) && m.enabled() {
		if cap, ok := m.Registry.Get(toolName); ok && cap.SupportsPath(m.exposurePath()) {
			if cap.Execute == nil {
				return nil, nil, fmt.Errorf("capability %q is not executable", toolName)
			}
			callCtx, ok := ctx.(context.Context)
			if !ok || callCtx == nil {
				callCtx = context.Background()
			}
			var session ToolSessionContext
			if m.ContextFactory != nil {
				session = m.ContextFactory(callCtx)
			}
			result, err := cap.Execute(callCtx, session, args)
			if strings.TrimSpace(m.MCPName) == "" {
				return result.Output, toolresult.WithSource(result.Metadata, toolresult.SourceToolkit), err
			}
			return result.Output, cloneMap(result.Metadata), err
		}
	}
	if m != nil && m.Next != nil {
		if next, ok := m.Next.(interface {
			CallToolWithMeta(ctx interface{}, mcpName, toolName string, args map[string]interface{}) (interface{}, map[string]interface{}, error)
		}); ok {
			return next.CallToolWithMeta(ctx, mcpName, toolName, args)
		}
		output, err := m.Next.CallTool(ctx, mcpName, toolName, args)
		return output, nil, err
	}
	return nil, nil, fmt.Errorf("tool '%s' not found", toolName)
}

// ResolveToolSource delegates source classification to the wrapped surface.
func (m *CapabilityMCPManager) ResolveToolSource(toolName string) string {
	toolName = strings.TrimSpace(toolName)
	if toolName == "" || m == nil {
		return ""
	}
	if m.Registry != nil && m.enabled() {
		if cap, ok := m.Registry.Get(toolName); ok && cap.SupportsPath(m.exposurePath()) {
			if strings.TrimSpace(m.MCPName) == "" {
				return toolresult.SourceToolkit
			}
			return toolresult.SourceMCP
		}
	}
	if next, ok := m.Next.(interface{ ResolveToolSource(string) string }); ok {
		return next.ResolveToolSource(toolName)
	}
	return ""
}

func (m *CapabilityMCPManager) toolInfo(cap Capability) runtimeskill.ToolInfo {
	return runtimeskill.ToolInfo{
		Name:        cap.Name,
		Description: cap.Description,
		InputSchema: cloneMap(cap.Parameters),
		Metadata:    cloneMap(cap.Metadata),
		MCPName:     strings.TrimSpace(m.MCPName),
		Enabled:     true,
	}
}

func (m *CapabilityMCPManager) exposurePath() ExposurePath {
	if m == nil || m.Path == "" {
		return ExposureActor
	}
	return m.Path
}

func (m *CapabilityMCPManager) enabled() bool {
	return m == nil || m.Enabled == nil || m.Enabled()
}

func containsToolInfo(tools []runtimeskill.ToolInfo, name string) bool {
	for _, tool := range tools {
		if strings.TrimSpace(tool.Name) == name {
			return true
		}
	}
	return false
}

var _ runtimeskill.MCPManager = (*CapabilityMCPManager)(nil)
