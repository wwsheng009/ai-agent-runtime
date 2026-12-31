package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolsurface"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// disableToolsRequested is a run-level restriction independent of the Profile.
func (a *Agent) disableToolsRequested() bool {
	return a != nil && a.config != nil && boolValue(optionValue(a.config.Options, llm.MetadataKeyDisableTools))
}

func (a *Agent) OmitToolSurface() bool {
	return a.disableToolsRequested() && boolValue(optionValue(a.config.Options, llm.MetadataKeyOmitTools))
}

const disabledToolReason = "tool blocked by execution policy (disable_tools): "

// RevalidateToolSurface projects snapshots and turn pins without mutating their
// owner. A cached definition is not a grant. Memory registration can also be
// revoked independently of the Profile, including while tools are disabled.
func (a *Agent) RevalidateToolSurface(tools []types.ToolDefinition, whitelist []string) ([]types.ToolDefinition, []string) {
	if len(tools) == 0 || a == nil {
		return tools, nil
	}
	policy := a.GetToolExecutionPolicy()
	if a.disableToolsRequested() {
		// Retain the prefix; act enforces disable_tools before tool dispatch.
		policy = nil
	}
	var live map[string]skill.ToolInfo
	var mutations map[string]skill.ToolInfo
	kept := make([]types.ToolDefinition, 0, len(tools))
	var removed []string
	for _, def := range tools {
		name := strings.TrimSpace(def.Name)
		allowed := whitelistAdmits(whitelist, name) && policy.AllowsDefinition(name)
		if toolmutation.LocalSnapshot(def) && !a.disableToolsRequested() {
			if mutations == nil {
				mutations = make(map[string]skill.ToolInfo)
				if manager := a.GetMCPManager(); manager != nil {
					for _, info := range manager.ListTools() {
						if localMutation(info) && whitelistAdmits(whitelist, info.Name) && policy.AllowToolInfo(info) == nil {
							mutations[info.Name] = info
						}
					}
				}
			}
			main, hasMain := mutations[name]
			allowed = allowed && hasMain
			if toolmutation.Merged(def) {
				other := toolmutation.Companion(name)
				peer, hasPeer := mutations[other]
				switch {
				case !allowed && hasPeer:
					// A run may request just the folded spelling. It remains an
					// independently registered operation, including on a resume.
					kept = append(kept, mutationDefinition(peer))
				case allowed && (!hasPeer || !toolmutation.SameHost(main.Metadata, peer.Metadata)):
					def = mutationDefinition(main)
					removed = append(removed, other)
				}
			}
		}
		if allowed && toolregistry.IsMemoryTool(name) {
			if live == nil {
				live = liveMemoryTools(a.GetMCPManager())
			}
			info, ok := live[name]
			allowed = ok && policy.AllowToolInfo(info) == nil
		}
		if !allowed {
			removed = append(removed, name)
			continue
		}
		kept = append(kept, toolsurface.NormalizeGoalSource(def))
	}
	return kept, removed
}

func mutationDefinition(info skill.ToolInfo) types.ToolDefinition {
	return types.ToolDefinition{Name: info.Name, Description: info.Description,
		Parameters: normalizeToolParameters(info.InputSchema), Metadata: cloneInterfaceMap(info.Metadata)}
}

func liveMemoryTools(manager skill.MCPManager) map[string]skill.ToolInfo {
	live := make(map[string]skill.ToolInfo)
	if manager != nil {
		for _, info := range manager.ListTools() {
			if toolregistry.IsMemoryTool(info.Name) {
				live[info.Name] = info
			}
		}
	}
	return live
}

// ToolDefinitionsFingerprint returns a stable content hash for a tool schema
// surface. Order is significant so prompt-cache / HTTP tool order changes are
// visible in debug metadata.
func ToolDefinitionsFingerprint(tools []types.ToolDefinition) string {
	if len(tools) == 0 {
		return ""
	}
	type fingerprintTool struct {
		Name        string                 `json:"name,omitempty"`
		Description string                 `json:"description,omitempty"`
		Parameters  map[string]interface{} `json:"parameters,omitempty"`
		Metadata    map[string]interface{} `json:"metadata,omitempty"`
	}
	payload := make([]fingerprintTool, 0, len(tools))
	for _, tool := range tools {
		name := strings.TrimSpace(tool.Name)
		if name == "" {
			continue
		}
		payload = append(payload, fingerprintTool{
			Name:        name,
			Description: tool.Description,
			Parameters:  tool.Parameters,
			Metadata:    tool.Metadata,
		})
	}
	if len(payload) == 0 {
		return ""
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return fmt.Sprintf("%x", sum[:])
}

// PromptMessageFingerprint exposes the message fingerprint used by prompt-cache
// prefix validation and context-ledger anchor identity. Hosts (e.g. the chat
// actor pre-turn compaction) must use the same function so anchors written by
// the loop validate across layers.
func PromptMessageFingerprint(messages []types.Message) string {
	return promptMessageFingerprint(messages)
}

// BuildToolSurfaceEligibilityKey captures diagnostics for the inputs that
// selected a durable session-stable tool surface. A changed key does not mutate
// an existing cache lane: permission/policy changes are enforced at execution
// time, while provider/tool capability changes require an explicit new session
// or cache generation before a new surface can be selected.
//
// Goal-specific projection is intentionally excluded because it is only an
// input to the first generation's selection.
func BuildToolSurfaceEligibilityKey(permissionMode string, policy *ToolExecutionPolicy, catalog []types.ToolDefinition) string {
	type keyPayload struct {
		PermissionMode string                 `json:"permission_mode,omitempty"`
		Policy         map[string]interface{} `json:"policy,omitempty"`
		Catalog        string                 `json:"catalog,omitempty"`
	}
	payload := keyPayload{
		PermissionMode: strings.TrimSpace(permissionMode),
		Catalog:        ToolDefinitionsFingerprint(sortToolDefinitionsCopy(catalog)),
	}
	if policy != nil {
		policyMap := map[string]interface{}{
			"read_only":            policy.ReadOnly,
			"allowlist_enabled":    policy.AllowlistEnabled,
			"block_untrusted_mcp":  policy.BlockUntrustedMCP,
			"capability_scope_on":  policy.CapabilityScopeEnabled,
			"allowed_tools":        policy.AllowedToolNames(),
			"denied_tools":         sortedPolicyToolNames(policy.DeniedTools),
			"allowed_capabilities": sortedCapabilityNames(policy),
		}
		payload.Policy = policyMap
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return fmt.Sprintf("%x", sum[:])
}

// CollectToolCatalogDefinitions returns the pre-freeze tool catalog that feeds
// eligibility binding. It intentionally skips goal projection and annotation
// compaction so only policy / MCP / broker changes affect the key.
func (a *Agent) CollectToolCatalogDefinitions(ctx context.Context) []types.ToolDefinition {
	if a == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tools := make([]types.ToolDefinition, 0, 8)
	seen := make(map[string]bool)

	if a.mcpManager != nil {
		for _, mt := range a.mcpManager.ListTools() {
			if policy := a.GetToolExecutionPolicy(); policy != nil && policy.AllowToolInfo(mt) != nil {
				continue
			}
			if seen[mt.Name] {
				continue
			}
			seen[mt.Name] = true
			definition := types.ToolDefinition{
				Name:        mt.Name,
				Description: mt.Description,
				Parameters:  normalizeToolParameters(mt.InputSchema),
				Metadata:    cloneInterfaceMap(mt.Metadata),
			}
			if strings.TrimSpace(mt.MCPName) != "" {
				if definition.Metadata == nil {
					definition.Metadata = map[string]interface{}{}
				}
				definition.Metadata["mcp_name"] = mt.MCPName
			}
			tools = append(tools, definition)
		}
	}

	if a.GetSubagentScheduler() != nil {
		if shouldExposeSpawnSubagents(a, nil) {
			definition := spawnSubagentsToolDefinition(a.AgentDefinitionsSummary(), DefaultCapabilities())
			if !seen[definition.Name] {
				seen[definition.Name] = true
				tools = append(tools, definition)
			}
		}
	}

	if broker := a.GetToolBroker(); broker != nil {
		for _, def := range broker.DefinitionsForContext(ctx) {
			if policy := a.GetToolExecutionPolicy(); policy != nil && !policy.AllowsDefinition(def.Name) {
				continue
			}
			if seen[def.Name] {
				continue
			}
			seen[def.Name] = true
			tools = append(tools, def)
		}
	}

	// Drop anything the execution policy would deny before the request is built,
	// including an injected subagent_spawn_batch the policy blocks via delegation.
	tools, _ = filterPolicyBlockedToolDefinitions(tools, a.GetToolExecutionPolicy())

	listCtx := listToolsContextForAgent(ctx, a, len(tools))
	tools = filterToolDefinitionsByShouldList(tools, listCtx)
	tools = optimizeModelToolSurface(tools)
	// Eligibility catalog stays pre-search-projection so binding keys track the
	// full authorized surface; turn listing applies search projection separately.
	sortToolDefinitionsByName(tools)
	return tools
}

// EligibilityKeyForAgent builds the session-stable binding for the agent's
// current policy and live tool catalog.
func (a *Agent) EligibilityKeyForAgent(ctx context.Context, permissionMode string) string {
	return BuildToolSurfaceEligibilityKey(permissionMode, a.GetToolExecutionPolicy(), a.CollectToolCatalogDefinitions(ctx))
}

func sortToolDefinitionsCopy(tools []types.ToolDefinition) []types.ToolDefinition {
	if len(tools) == 0 {
		return nil
	}
	cloned := cloneToolDefinitions(tools)
	sortToolDefinitionsByName(cloned)
	return cloned
}

func sortedPolicyToolNames(values map[string]bool) []string {
	if len(values) == 0 {
		return nil
	}
	names := make([]string, 0, len(values))
	for name, enabled := range values {
		if !enabled {
			continue
		}
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			names = append(names, trimmed)
		}
	}
	sort.Strings(names)
	return names
}

func sortedCapabilityNames(policy *ToolExecutionPolicy) []string {
	if policy == nil || !policy.CapabilityScopeEnabled || len(policy.AllowedCapabilities) == 0 {
		return nil
	}
	names := make([]string, 0, len(policy.AllowedCapabilities))
	for capability, allowed := range policy.AllowedCapabilities {
		if !allowed {
			continue
		}
		if text := strings.TrimSpace(string(capability)); text != "" {
			names = append(names, text)
		}
	}
	sort.Strings(names)
	return names
}
