package policy

import (
	"fmt"
	"sort"
	"strings"
)

// NewCapabilityScopedToolExecutionPolicy creates a policy that exposes tools
// only when every capability required by the tool is declared.
func NewCapabilityScopedToolExecutionPolicy(allowedTools []string, capabilities []Capability) *ToolExecutionPolicy {
	policy := NewToolExecutionPolicy(allowedTools, false)
	policy.SetCapabilityScope(capabilities)
	return policy
}

// ReadOnlyChildCapabilities is the minimum capability surface for read-only
// child agents. Shell execution follows the session's permission mode.
func ReadOnlyChildCapabilities() []Capability {
	return []Capability{
		CapReadOnly,
		CapExecShell,
		CapNetwork,
		CapAskUser,
		CapAgentManagement,
	}
}

// ReadOnlyChildOptionDescription is the single source of truth for the
// read_only spawn option text shown to models. subagent_spawn and
// subagent_spawn_batch must serve this same text so the description cannot drift
// from the effective boundary or from each other.
const ReadOnlyChildOptionDescription = "Disable write-like tools (write, edit, apply_patch, append_write, multiedit, download) and job_start even under bypass_permissions. Use read_only for inspection and verification, leave it unset for implementer/writer tasks. Shell follows permission_mode independently and can modify files. Set shell=false to disable shell execution too."

const ChildShellOptionDescription = "Omit or set true to inherit the parent's shell access. Shell commands follow permission_mode independently of read_only. Set false to hide and deny shell tools."

// SubagentWriterPolicyDescription is the model-visible contract for writer
// governance on subagent_spawn_batch. It is the single source of truth for the
// dispatch guidance: a batch may carry several writers (they serialize), the
// process-wide fence serializes writers across batches, and declared disjoint
// write_paths are how independent writers keep running in parallel.
const SubagentWriterPolicyDescription = "Writer governance: writers are executed one at a time inside a batch, and a process-wide single-writer fence serializes writers across every batch of this process. Declare write_paths (the files or directories a task may modify) to keep independent work parallel: writers whose write_paths are disjoint run concurrently, while overlapping or undeclared writers wait for the fence. Prefer read_only=true for tasks that do not modify files; a batch with several undeclared writers serializes and reports a dispatch warning."

func (p *ToolExecutionPolicy) SetCapabilityScope(capabilities []Capability) {
	if p == nil {
		return
	}
	p.CapabilityScopeEnabled = true
	p.AllowedCapabilities = make(map[Capability]bool, len(capabilities))
	for _, capability := range dedupeCapabilities(capabilities) {
		if capability != "" {
			p.AllowedCapabilities[capability] = true
		}
	}
}

func (p *ToolExecutionPolicy) AllowCapabilities(capabilities []Capability) error {
	if p == nil || !p.CapabilityScopeEnabled {
		return nil
	}
	for _, capability := range dedupeCapabilities(capabilities) {
		if !p.AllowedCapabilities[capability] {
			return fmt.Errorf("capability not allowed by execution policy: %s", capability)
		}
	}
	return nil
}

// IntersectAllowedCapabilities returns the capabilities from requested that the
// policy's existing scope already allows. When no capability scope is enabled
// the requested list is returned unchanged (there is nothing to intersect
// with). Hosts use it to seat a derived child boundary (for example the
// read-only child surface) without ever widening an inherited parent scope:
// a read-only child under a parent that never had network/agent-management
// must not gain those capabilities just because the derived boundary lists them.
func (p *ToolExecutionPolicy) IntersectAllowedCapabilities(requested []Capability) []Capability {
	requested = dedupeCapabilities(requested)
	if p == nil || !p.CapabilityScopeEnabled {
		return requested
	}
	filtered := make([]Capability, 0, len(requested))
	for _, capability := range requested {
		if p.AllowedCapabilities[capability] {
			filtered = append(filtered, capability)
		}
	}
	return filtered
}

func (p *ToolExecutionPolicy) AllowedCapabilityNames() []string {
	if p == nil || !p.CapabilityScopeEnabled {
		return nil
	}
	names := make([]string, 0, len(p.AllowedCapabilities))
	for capability, allowed := range p.AllowedCapabilities {
		if allowed {
			names = append(names, string(capability))
		}
	}
	sort.Strings(names)
	return names
}

func (p *ToolExecutionPolicy) resolveCapabilities(req EvalRequest) []Capability {
	if p == nil || !p.CapabilityScopeEnabled {
		return nil
	}
	resolver := p.CapabilityResolver
	if resolver == nil {
		resolver = DefaultCapabilityResolver{}
	}
	return resolver.Resolve(req)
}

// CapabilitiesForTask derives a conservative minimum from task role, tool
// names, mutability, and declared write paths.
func CapabilitiesForTask(role string, readOnly bool, toolNames, writePaths []string) []Capability {
	capabilities := []Capability{CapReadOnly}
	role = strings.ToLower(strings.TrimSpace(role))
	if !readOnly || len(writePaths) > 0 || role == "writer" || role == "implementer" {
		capabilities = append(capabilities, CapWriteFS)
	}
	if role == "lead" || role == "planner" || role == "coordinator" {
		capabilities = append(capabilities, CapAgentManagement)
	}
	resolver := DefaultCapabilityResolver{}
	for _, toolName := range toolNames {
		capabilities = append(capabilities, resolver.Resolve(EvalRequest{ToolName: toolName})...)
	}
	// A task without an explicit tool list inherits the parent's surface, so the
	// capability floor has to follow the role family instead: the vocabulary
	// models actually use (subagent_spawn agent_type explore/general/plan,
	// subagent_spawn_batch task_type config/explore/generate/implement/...) is wider
	// than the legacy role names, and an unrecognized role used to fall through
	// to "no defaults" - which silently dropped CapExecShell/CapNetwork from the
	// derived child scope while the child still inherited the parent's tools.
	if len(toolNames) == 0 {
		switch RoleFamilyForTask(role) {
		case RoleFamilyResearch:
			capabilities = append(capabilities, CapExecShell, CapNetwork)
		case RoleFamilyTest, RoleFamilyWrite:
			capabilities = append(capabilities, CapExecShell)
		}
	}
	if readOnly {
		capabilities = filterReadOnlyCapabilities(capabilities)
	}
	return dedupeCapabilities(capabilities)
}

// filterReadOnlyCapabilities drops the capabilities a read-only child must
// never hold. Shell is controlled separately. Used both by the role/tool-derived floor
// (CapabilitiesForTask) and by the inherited-parent-scope path
// (DeriveChildForTask) so the two cannot drift apart.
func filterReadOnlyCapabilities(capabilities []Capability) []Capability {
	filtered := make([]Capability, 0, len(capabilities))
	for _, capability := range capabilities {
		if capability != CapWriteFS && capability != CapExternalSideEffect {
			filtered = append(filtered, capability)
		}
	}
	return filtered
}

// filterShellCapability drops CapExecShell for shell=false children. The
// allowlist/ShellDisabled gate still hides and denies shell tools; removing the
// capability keeps the derived scope honest for diagnostics and for hosts that
// evaluate capabilities before tool names.
func filterShellCapability(capabilities []Capability) []Capability {
	filtered := make([]Capability, 0, len(capabilities))
	for _, capability := range capabilities {
		if capability != CapExecShell {
			filtered = append(filtered, capability)
		}
	}
	return filtered
}

// RoleFamily classifies a subagent role (or task_type) onto the role families
// the runtime ships defaults for. It is the single alias table shared by
// agent.DefaultToolsForRole and CapabilitiesForTask so the tool list and the
// capability floor cannot drift apart.
type RoleFamily string

const (
	RoleFamilyResearch RoleFamily = "research"
	RoleFamilyTest     RoleFamily = "test"
	RoleFamilyWrite    RoleFamily = "write"
)

// RoleFamilyForTask maps a role/task_type string onto its family. Unknown or
// empty roles return "" (no defaults, no capability widening).
func RoleFamilyForTask(role string) RoleFamily {
	normalized := strings.ToLower(strings.TrimSpace(role))
	normalized = strings.ReplaceAll(normalized, "_", "-")
	switch normalized {
	case "researcher", "web-researcher", "explorer", "scout",
		"explore", "understand", "research", "investigate",
		"plan", "planner":
		return RoleFamilyResearch
	case "tester", "test", "verifier", "verification", "verify", "validate":
		return RoleFamilyTest
	case "writer", "implementer", "coder", "developer",
		"implement", "generate", "modify", "refactor", "migrate",
		"integration", "config", "security",
		"general", "worker", "default":
		return RoleFamilyWrite
	default:
		return ""
	}
}

func cloneCapabilityMap(source map[Capability]bool) map[Capability]bool {
	if len(source) == 0 {
		return nil
	}
	clone := make(map[Capability]bool, len(source))
	for capability, allowed := range source {
		clone[capability] = allowed
	}
	return clone
}

func intersectCapabilities(parent map[Capability]bool, requested []Capability) []Capability {
	result := make([]Capability, 0, len(requested))
	for _, capability := range requested {
		if parent[capability] {
			result = append(result, capability)
		}
	}
	return dedupeCapabilities(result)
}
