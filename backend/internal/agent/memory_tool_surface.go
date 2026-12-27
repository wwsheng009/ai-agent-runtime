package agent

import (
	"context"
	"slices"
	"sort"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
)

// MemoryToolStatus separates current registration and policy from historical
// request evidence. nil means unobserved; an empty list is a measured zero.
type MemoryToolStatus struct {
	Registered    []string           `json:"registered"`
	PolicyAllowed []string           `json:"policy_allowed"`
	Blocked       map[string]string  `json:"blocked,omitempty"`
	LastRequest   *MemoryToolRequest `json:"last_request"`
}

// MemoryToolRequest holds no schemas, prompts, arguments or memory content.
type MemoryToolRequest struct {
	sessionID    string
	ID           string   `json:"llm_request_id"`
	FromSnapshot bool     `json:"from_snapshot"`
	DisableTools bool     `json:"disable_tools"`
	Projection   string   `json:"projection,omitempty"`
	Filtered     []string `json:"filtered,omitempty"`
	Prepared     []string `json:"prepared"`
	Serialized   []string `json:"serialized"`
}

// RegisteredMemoryTools is the unfiltered, live host view before an actor exists.
func RegisteredMemoryTools(manager skill.MCPManager) []string {
	if manager == nil {
		return nil
	}
	names := []string{}
	for name := range liveMemoryTools(manager) {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (a *Agent) MemoryToolStatus(sessionID string) MemoryToolStatus {
	if a == nil {
		return MemoryToolStatus{}
	}
	policy := a.GetToolExecutionPolicy()
	manager := a.GetMCPManager()
	var status MemoryToolStatus
	if manager != nil {
		status.Registered = []string{}
		status.PolicyAllowed = []string{}
		status.Blocked = map[string]string{}
	}
	for name, info := range liveMemoryTools(manager) {
		status.Registered = append(status.Registered, name)
		if err := policy.AllowToolInfo(info); err != nil {
			status.Blocked[name] = err.Error()
		} else {
			status.PolicyAllowed = append(status.PolicyAllowed, name)
		}
	}
	sort.Strings(status.Registered)
	sort.Strings(status.PolicyAllowed)
	a.mu.RLock()
	defer a.mu.RUnlock()
	if last := a.lastMemoryToolRequest; last != nil && last.sessionID == sessionID {
		copy := *last
		copy.Prepared = slices.Clone(last.Prepared)
		copy.Filtered = slices.Clone(last.Filtered)
		copy.Serialized = slices.Clone(last.Serialized)
		status.LastRequest = &copy
	}
	return status
}

func memoryToolNames(names []string) []string {
	out := []string{}
	for _, name := range names {
		if toolregistry.IsMemoryTool(name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func (a *Agent) observeMemoryToolRequest(ctx context.Context, req *llm.LLMRequest, fromSnapshot bool) context.Context {
	last := &MemoryToolRequest{
		sessionID:    stringValue(req.Metadata["session_id"]),
		ID:           stringValue(req.Metadata["llm_request_id"]),
		FromSnapshot: fromSnapshot,
		DisableTools: boolValue(req.Metadata[llm.MetadataKeyDisableTools]),
		Projection:   stringValue(req.Metadata["tool_surface_projected"]),
		Filtered:     memoryToolNames(metadataStringSlice(req.Metadata, "surface_filtered_tools")),
		Prepared:     []string{},
	}
	for _, tool := range req.Tools {
		if toolregistry.IsMemoryTool(tool.Name) {
			last.Prepared = append(last.Prepared, tool.Name)
		}
	}
	sort.Strings(last.Prepared)
	a.mu.Lock()
	a.lastMemoryToolRequest = last
	a.mu.Unlock()
	return llm.WithSerializedToolObserver(ctx, func(names []string) {
		var serialized []string
		if names != nil {
			serialized = memoryToolNames(names)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.lastMemoryToolRequest == last {
			last.Serialized = serialized
		}
	})
}
