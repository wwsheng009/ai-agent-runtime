package policy

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/patchutil"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolargs"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolregistry"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// ToolExecutionPolicy constrains which runtime tools may execute.
type ToolExecutionPolicy struct {
	ReadOnly bool
	// ShellDisabled removes shell-like tools from the model-visible surface and
	// denies them at execution (subagent_spawn/subagent_spawn_batch shell=false).
	// It is independent of ReadOnly: a writable child can still have no shell.
	ShellDisabled bool
	// AllowedTools / DeniedTools 的名单元素支持通配模式
	// （toolregistry.MatchPattern："*" 匹配一切、"prefix_*" 前缀匹配、
	// 其余归一化精确匹配）。AllowedTools 只在 AllowlistEnabled 为真时生效，
	// 空 map = 全部拒绝（DisableTools 语义）。Deny 恒优先于 allow：通配 deny
	// 同样拦得住通配 allow 放进来的工具。
	AllowedTools     map[string]bool
	DeniedTools      map[string]bool
	AllowlistEnabled bool
	// ContractualTools is the runtime-contract set (currently artifact_read).
	// It is honored after deny and before the allowlist: a profile that omits
	// the tool from its allowlist still gets it, while an explicit deny wins.
	// The names come from toolregistry.ContractualNames (single source).
	ContractualTools map[string]bool
	// BlockDelegation is an inherited control-plane boundary.  It is kept
	// separate from ReadOnly because a read-only agent may still be allowed to
	// coordinate work, while an ordinary child must not create more agents
	// unless its parent explicitly opted into nested delegation.
	BlockDelegation        bool
	AllowedCapabilities    map[Capability]bool
	CapabilityScopeEnabled bool
	CapabilityResolver     CapabilityResolver
	BlockUntrustedMCP      bool
	Sandbox                *executor.Sandbox
	// SandboxConstraints preserves independently declared parent and child
	// boundaries. Every constraint must allow a call.
	SandboxConstraints []*executor.Sandbox
	// PlanModeActive marks that the session is in plan mode, and
	// PlanWriteAllowPaths / PlanWriteAllowPathsResolved carry the plan write
	// allowlist (raw relative / workspace-resolved absolute, see
	// SetPlanWriteExemption). While active, file-mutating tools may bypass the
	// tool allowlist gate when every call target is a plan file, so a narrow
	// --allow-tool list cannot brick plan mode's own write path. Explicit deny,
	// read-only, capability scope, and the sandbox boundary keep their
	// precedence.
	PlanModeActive              bool
	PlanWriteAllowPaths         []string
	PlanWriteAllowPathsResolved []string
	// PathAnchorRoot is the filesystem root this policy resolves relative path
	// arguments against when the caller's context carries no
	// toolctx.WorkspaceRoot. It must mirror the base path the toolkit tools were
	// registered with (tools.Manager SetBasePath, i.e.
	// runtimecfg.RuntimeConfig.Workspace.Root) so the static policy validates the
	// same file the executor touches. Without it a relative argument would be
	// resolved against the server process working directory while the executor
	// anchors it to the session workspace, which both false-denies legitimate
	// calls and lets a path pass the sandbox check against a different file.
	PathAnchorRoot string
}

// NewToolExecutionPolicy creates a new tool policy.
func NewToolExecutionPolicy(allowedTools []string, readOnly bool) *ToolExecutionPolicy {
	policy := &ToolExecutionPolicy{
		ReadOnly:          readOnly,
		BlockUntrustedMCP: true,
		ContractualTools:  buildContractualToolsMap(),
	}
	if allowedTools != nil {
		policy.AllowlistEnabled = true
		policy.AllowedTools = buildAllowedToolsMap(allowedTools)
	}
	return policy
}

// SetShellDisabled removes shell-like tools from the policy surface and, when a
// capability scope is active, drops exec_shell. It only ever narrows: a child
// cannot re-enable a shell its parent disabled.
func (p *ToolExecutionPolicy) SetShellDisabled(disabled bool) *ToolExecutionPolicy {
	if p == nil || !disabled {
		return p
	}
	p.ShellDisabled = true
	if p.CapabilityScopeEnabled {
		delete(p.AllowedCapabilities, CapExecShell)
	}
	return p
}

// SetPathAnchorRoot records the fallback root used to resolve relative path
// arguments when the execution context has no workspace root.
//
// Pass exactly the base path the toolkit tools were registered with
// (tools.Manager SetBasePath, i.e. runtimecfg.RuntimeConfig.Workspace.Root).
// The session-bound workspace is deliberately not an alternative here: it is
// carried per run in toolctx.WorkspaceRoot, and the executor only consults the
// registered base path when that context value is absent. Anchoring the policy
// to a session workspace the executor would not use re-creates the very
// mismatch this field exists to prevent - the sandbox would clear a path that
// resolves to a different file than the one the tool touches. See
// PathAnchorRoot.
func (p *ToolExecutionPolicy) SetPathAnchorRoot(root string) *ToolExecutionPolicy {
	if p == nil {
		return nil
	}
	p.PathAnchorRoot = strings.TrimSpace(root)
	return p
}

// SetPlanWriteExemption records the plan-mode write exemption for this policy:
// while plan mode is active, file-mutating tools (write/apply_patch and their
// aliases) bypass the tool allowlist gate for calls whose every target is
// covered by the plan write allowlist. Pass the raw allowlist (relative,
// display/fallback semantics) and, when known, its workspace-resolved absolute
// form; the resolved list wins during matching.
//
// The exemption does not weaken any other check: explicit denies, read-only
// delegation, capability scope, and the sandbox path boundary are still
// enforced, and the concrete target paths are verified per call.
func (p *ToolExecutionPolicy) SetPlanWriteExemption(active bool, raw []string, resolved []string) *ToolExecutionPolicy {
	if p == nil {
		return nil
	}
	p.PlanModeActive = active
	p.PlanWriteAllowPaths = cleanPlanAllowPaths(raw)
	p.PlanWriteAllowPathsResolved = cleanPlanAllowPaths(resolved)
	return p
}

// AllowTool checks whether a tool is allowed by name.
//
// 判定顺序：deny（恒优先，支持通配）→ ContractualTools（运行时契约）→
// BlockDelegation → allowlist 闸门（支持通配）→ capability scope → read-only。
// runtime essential
// 自 2026-10-16 起不再绕过 allowlist：profile 必须能完全控制工具面，
// 需要控制面的 profile 用通配（如 ["*"]、["subagent_*"]）或显式名单放行。
func (p *ToolExecutionPolicy) AllowTool(toolName string) error {
	if p == nil {
		return nil
	}
	normalizedToolName := normalizeToolName(toolName)
	if p.DeniesTool(toolName) {
		return fmt.Errorf("tool denied by execution policy: %s", toolName)
	}
	if p.BlockDelegation && IsDelegationToolName(normalizedToolName) {
		return fmt.Errorf("nested delegation is disabled by execution policy: %s", toolName)
	}
	if p.ShellDisabled && IsShellLikeToolName(toolName) {
		return fmt.Errorf("shell is disabled for this child (shell=false): %s", toolName)
	}
	// The allowlist is a hard gate: a tool not matched by the list (exact
	// name or wildcard pattern, see toolregistry.MatchPattern) is denied,
	// runtime-owned essentials included. Profiles that need the agent control
	// plane opt in explicitly, e.g. allowlist: ["*"] or ["view", "subagent_*"].
	// The plan-mode write exemption stays the only relaxation; capability
	// scope and read-only still apply below.
	if p.AllowlistEnabled && !p.AllowsTool(toolName) && !p.contractualToolAllowed(normalizedToolName) && !p.planWriteAllowlistExempt(normalizedToolName) {
		return fmt.Errorf("tool not allowed by execution policy: %s", toolName)
	}
	if err := p.AllowCapabilities(p.resolveCapabilities(EvalRequest{ToolName: toolName})); err != nil {
		return fmt.Errorf("tool %s: %w", toolName, err)
	}
	if p.ReadOnly {
		if normalizedToolName == "job_start" || normalizedToolName == "job_cancel" || normalizedToolName == "job_monitor" || normalizedToolName == "job_control" || normalizedToolName == "job_input" {
			return fmt.Errorf("read-only policy blocks background command execution: %s", toolName)
		}
		if IsWriteLikeToolName(toolName) {
			return fmt.Errorf("read-only policy blocks write-like tool: %s", toolName)
		}
		// Shell-like tools are NOT blocked by name under read-only: a shell tool
		// can run read-only commands (git status, rg, ls). Whether a specific
		// invocation is allowed is decided per-command in AllowToolCall, which
		// hard-denies any command outside the read-only allow table.
	}
	return nil
}

// contractualToolAllowed reports whether a contractual tool survives the
// allowlist gate. An explicitly empty allowlist (DisableTools) still means
// "no tools": the contract fills an omitted entry, it does not re-enable a
// totally disabled surface. Deny was already evaluated by the caller.
func (p *ToolExecutionPolicy) contractualToolAllowed(normalizedName string) bool {
	if p == nil || !p.AllowlistEnabled || len(p.AllowedTools) == 0 {
		return false
	}
	if len(p.ContractualTools) == 0 {
		// Legacy/literal policies still honor the registry single source.
		return toolregistry.IsContractual(normalizedName)
	}
	return p.ContractualTools[normalizedName]
}

func buildContractualToolsMap() map[string]bool {
	names := toolregistry.ContractualNames()
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

// GrantConditionalContractualTools 把"条件性契约"工具并入 ContractualTools。
//
// 这是结果契约依赖（toolregistry.Entry.Dependencies 的 AutoExpose）唯一的授权
// 落地面：调用方（local policy 派生 / remote-tools 装配）解析出需要补入的消费者
// 后，必须经由本方法并入契约集合，而**不是**直接写 AllowedTools。
//
// 为什么必须走这里：并入契约集合后，授权自动沿用 AllowTool 的既有判定顺序
// （deny → contractual → BlockDelegation → allowlist → capability → read-only），
// 于是三条既有不变量无需重写就成立：
//   - deny 恒优先：显式拒绝的 companion 不会被契约救回来；
//   - 空 allowlist 不重启：contractualToolAllowed 对空面直接返回 false；
//   - 子代理继承：Clone 与本集合一起派生，appendContractualToolNames 读同一集合。
//
// 与 toolregistry.Contractual 的关系见 Entry.Contractual 的注释：那是无条件
// 契约，本方法是条件性契约；两者共用这一条授权路径，不新增判定分支。
func (p *ToolExecutionPolicy) GrantConditionalContractualTools(names ...string) {
	if p == nil || len(names) == 0 {
		return
	}
	additions := make([]string, 0, len(names))
	for _, name := range names {
		normalized := toolregistry.Normalize(name)
		if normalized == "" {
			continue
		}
		if p.ContractualTools != nil && p.ContractualTools[normalized] {
			continue
		}
		// deny 恒优先：显式拒绝的名字不进契约集合，避免出现"in deny set yet
		// granted"的自相矛盾状态（AllowTool 也会先拦，但状态本身不该出现）。
		if p.DeniesTool(normalized) {
			continue
		}
		additions = append(additions, normalized)
	}
	if len(additions) == 0 {
		return
	}
	if p.ContractualTools == nil {
		p.ContractualTools = make(map[string]bool, len(additions))
	}
	for _, name := range additions {
		p.ContractualTools[name] = true
	}
}

// DeniesTool reports whether the deny list rejects the tool: exact entries
// (raw or normalized spelling) or wildcard patterns. Exported for callers
// that need list membership semantics rather than a full AllowTool
// evaluation (capability scope and read-only are not consulted here).
func (p *ToolExecutionPolicy) DeniesTool(toolName string) bool {
	if p == nil {
		return false
	}
	return deniedToolsReject(p.DeniedTools, toolName)
}

// AllowsTool reports whether the allow list admits the tool: exact entries
// (raw or normalized spelling) or wildcard patterns. An empty list admits
// nothing: that is the DisableTools surface. Exported for callers that need
// list membership semantics rather than a full AllowTool evaluation.
func (p *ToolExecutionPolicy) AllowsTool(toolName string) bool {
	if p == nil {
		return false
	}
	return allowedToolsAdmit(p.AllowedTools, toolName)
}

// AdmitsAnyShellLikeTool reports whether the allowlist can still admit any
// shell-like tool, wildcard patterns included. Used by surface diagnostics
// that must not flag a wildcard-enabled policy as shell-less.
func (p *ToolExecutionPolicy) AdmitsAnyShellLikeTool() bool {
	if p == nil {
		return false
	}
	for _, entry := range toolregistry.Entries() {
		if toolregistry.IsShellLike(entry.Name) && allowedToolsAdmit(p.AllowedTools, entry.Name) {
			return true
		}
	}
	// Retired spellings can still be granted through aliases/normalization.
	for _, name := range []string{"bash", "execute_shell_command", "run_command"} {
		if allowedToolsAdmit(p.AllowedTools, name) {
			return true
		}
	}
	return false
}

// deniedToolsReject is the deny-list membership test (see DeniesTool).
// Identity-aware: a deny on any spelling of a tool ("read", "view",
// "bash", "background_task", "task_kill", ...) blocks every other spelling of
// the same canonical tool, so an alias deny cannot be bypassed by calling the
// canonical name (or vice versa).
func deniedToolsReject(list map[string]bool, toolName string) bool {
	if listNameMatches(list, toolName) {
		return true
	}
	for pattern := range list {
		if toolregistry.MatchPattern(pattern, toolName) {
			return true
		}
	}
	return false
}

// allowedToolsAdmit is the allow-list membership test (see AllowsTool).
// Identity-aware in the same way as deniedToolsReject: naming the tool by any
// registered alias or retired spelling ("read" for view, "background_task"
// for job_start) admits the tool, so a profile may use whichever spelling it
// prefers and the model may call whichever spelling the surface exposes.
func allowedToolsAdmit(list map[string]bool, toolName string) bool {
	if listNameMatches(list, toolName) {
		return true
	}
	for pattern := range list {
		if toolregistry.MatchPattern(pattern, toolName) {
			return true
		}
	}
	return false
}

// listNameMatches reports whether the list names the same tool identity as
// toolName: exact entry, spelling-normalized entry, the request folded to its
// canonical name, or a list entry that folds to the same canonical identity
// (Entry.Aliases and retired spellings included — Canonical resolves them all).
// Wildcard patterns are handled by the callers via MatchPattern, not here.
func listNameMatches(list map[string]bool, toolName string) bool {
	if list[toolName] {
		return true
	}
	normalized := normalizeToolName(toolName)
	if normalized != "" && normalized != toolName && list[normalized] {
		return true
	}
	canonical := toolregistry.Canonical(toolName)
	if canonical != "" && list[canonical] {
		return true
	}
	if canonical == "" {
		return false
	}
	for entry := range list {
		if toolregistry.Canonical(entry) == canonical {
			return true
		}
	}
	return false
}

// planWriteAllowlistExempt reports whether the plan-mode write exemption lets a
// tool name past the allowlist gate.
//
// The exemption is claimable only while plan mode is active, only for
// file-mutating tools, and only with a configured plan allowlist. It relaxes
// the allowlist gate alone: the concrete targets are still verified per call in
// allowToolCall, and explicit deny, read-only, capability scope, and the
// sandbox boundary are checked either before or after this gate.
func (p *ToolExecutionPolicy) planWriteAllowlistExempt(normalizedToolName string) bool {
	if p == nil || !p.PlanModeActive {
		return false
	}
	if !isPlanWriteToolName(normalizedToolName) {
		return false
	}
	return hasPlanAllowEntries(p.PlanWriteAllowPaths) || hasPlanAllowEntries(p.PlanWriteAllowPathsResolved)
}

// planWriteExemptionClaimed reports whether this exact tool name took the
// plan-mode write exemption (i.e. the allowlist gate was relaxed for it). The
// condition mirrors AllowTool's gate so the per-call target verification in
// allowToolCall runs exactly for the calls the exemption let through.
func (p *ToolExecutionPolicy) planWriteExemptionClaimed(toolName string) bool {
	if p == nil || !p.AllowlistEnabled || p.AllowsTool(toolName) {
		return false
	}
	return p.planWriteAllowlistExempt(toolName)
}

// planTargetWorkspaceRoot resolves plan exemption targets the same way the
// sandbox check resolves path arguments: the session-bound workspace root from
// ctx first, then the tool-registered PathAnchorRoot.
func (p *ToolExecutionPolicy) planTargetWorkspaceRoot(ctx context.Context) string {
	if root := planWorkspaceRoot(ctx); root != "" {
		return root
	}
	if p == nil {
		return ""
	}
	return strings.TrimSpace(p.PathAnchorRoot)
}

// AllowToolInfo validates a tool's governance metadata.
func (p *ToolExecutionPolicy) AllowToolInfo(tool skill.ToolInfo) error {
	if err := p.AllowTool(tool.Name); err != nil {
		return err
	}
	if p == nil {
		return nil
	}
	if err := p.AllowCapabilities(p.resolveCapabilities(EvalRequest{ToolName: tool.Name, ToolInfo: &tool})); err != nil {
		return fmt.Errorf("tool %s: %w", tool.Name, err)
	}
	if p.BlockUntrustedMCP && tool.MCPTrustLevel == "untrusted_remote" && IsWriteLikeToolName(tool.Name) {
		return fmt.Errorf("untrusted remote MCP cannot execute write-like tool: %s", tool.Name)
	}
	return nil
}

// AllowToolCall validates a tool call including nested args.
//
// Without a context there is no session workspace root, so relative path
// arguments are resolved against the policy's PathAnchorRoot and, only when
// that is unset too, against the process working directory. Callers that have a
// session context should prefer AllowToolCallWithContext so the checks cover the
// same file the tool touches.
func (p *ToolExecutionPolicy) AllowToolCall(tool skill.ToolInfo, args map[string]interface{}) error {
	return p.AllowToolCallWithContext(context.Background(), tool, args)
}

// AllowToolCallWithContext validates a tool call like AllowToolCall, but resolves
// relative path arguments the way the executor will: against the session-bound
// workspace root carried in ctx (toolctx.WorkspaceRoot), falling back to the
// policy's PathAnchorRoot (the toolkit base path) and only then to the process
// working directory.
//
// The policy must inspect the same target the tool will mutate. Toolkit tools and
// the execution preflight both anchor relative paths to the session workspace
// root, so a policy that used the process working directory would validate a
// different file whenever the two differ (the normal case for directory-bound
// sessions).
func (p *ToolExecutionPolicy) AllowToolCallWithContext(ctx context.Context, tool skill.ToolInfo, args map[string]interface{}) error {
	if err := p.AllowToolInfo(tool); err != nil {
		return err
	}
	if p == nil {
		return nil
	}
	return p.allowToolCall(ctx, tool, args)
}

func (p *ToolExecutionPolicy) allowToolCall(ctx context.Context, tool skill.ToolInfo, args map[string]interface{}) error {
	// Inspect the same argument shape the executor will receive: provider
	// fallbacks such as {"_raw": "{...}"} must not hide a path or a command
	// from the policy below.
	args = toolargs.Normalize(args)
	argKeys := policyArgKeysForTool(tool.Name)

	// Plan-mode write exemption: AllowTool waved this file-mutating tool past
	// the allowlist gate, so every concrete target of this call must be verified
	// against the plan write allowlist here. Explicit deny, read-only, and
	// capability scope were already enforced (AllowTool), and the sandbox
	// boundary below still runs, so the exemption never widens an execution
	// beyond the plan files it was granted for. Calls the allowlist already
	// covers keep their previous treatment (the engine's plan gate still applies
	// to them), so the exemption never narrows an explicitly granted tool.
	if p.planWriteExemptionClaimed(tool.Name) {
		targets := planWriteTargets(tool.Name, args)
		if len(targets) == 0 {
			return fmt.Errorf("plan mode cannot verify %s targets against the plan write allowlist", tool.Name)
		}
		if !planWriteTargetsAllowed(
			tool.Name,
			args,
			p.PlanWriteAllowPathsResolved,
			p.PlanWriteAllowPaths,
			p.planTargetWorkspaceRoot(ctx),
		) {
			return fmt.Errorf("plan mode allows %s only for plan files, got: %s", tool.Name, strings.Join(targets, ", "))
		}
	}

	// A non-string path/url/command cannot be inspected, and silently skipping
	// it would turn a sandbox or read-only rule into a no-op. Refuse the call
	// instead of running it with unverifiable arguments.
	sandboxes := p.SandboxPolicies()
	if p.ReadOnly || len(sandboxes) > 0 {
		if issues := policyArgKindIssues(args, argKeys); len(issues) > 0 {
			return fmt.Errorf("policy cannot verify tool arguments before execution: %s", strings.Join(issues, "; "))
		}
	}

	commands := collectStringArgs(args, argKeys.command)
	if p.ReadOnly {
		// Shell-like tools stay visible under read-only; each concrete command
		// must match the read-only allow table (git status, rg, ls, ...).
		if IsShellLikeToolName(tool.Name) {
			if len(commands) == 0 {
				return fmt.Errorf("read-only policy requires an explicit read-only shell command for %s", tool.Name)
			}
			for _, command := range commands {
				assessment := AssessShellReadOnlyCommand(command)
				if assessment.Allowed {
					continue
				}
				if assessment.Reason == ShellReadOnlyReasonCompound {
					return fmt.Errorf("read-only policy blocks compound shell command%s; submit one command per shell.commands entry: %s", shellReadOnlySegmentHint(assessment), command)
				}
				if assessment.Reason == ShellReadOnlyReasonDynamicSyntax {
					return fmt.Errorf("read-only policy blocks shell redirection or dynamic command syntax%s: %s", shellReadOnlySegmentHint(assessment), command)
				}
				if assessment.Reason == ShellReadOnlyReasonSensitiveArg {
					return fmt.Errorf("read-only policy blocks shell access to sensitive paths%s: %s", shellReadOnlySegmentHint(assessment), command)
				}
				if assessment.Reason == ShellReadOnlyReasonUnparsable {
					return fmt.Errorf("read-only policy blocks a shell command that could not be parsed%s: %s", shellReadOnlySegmentHint(assessment), command)
				}
				if !assessment.Allowed {
					return fmt.Errorf("read-only policy blocks non-readonly shell command%s: %s", shellReadOnlySegmentHint(assessment), command)
				}
			}
		} else {
			// Non-shell tools may still smuggle nested shell interpreters via
			// command-like args; keep the interpreter block for those paths.
			for _, command := range commands {
				if isShellLikeCommand(command) {
					return fmt.Errorf("read-only policy blocks shell-like command: %s", command)
				}
			}
		}
	}
	if len(args) == 0 {
		return nil
	}

	if len(sandboxes) == 0 {
		return nil
	}

	for _, command := range commands {
		for _, sandbox := range sandboxes {
			if err := sandbox.ValidateCommand(command); err != nil {
				return err
			}
		}
	}

	op := executor.OpRead
	if IsWriteLikeToolName(tool.Name) {
		op = executor.OpWrite
	}
	for _, rawURL := range collectStringArgs(args, argKeys.url) {
		for _, sandbox := range sandboxes {
			if err := sandbox.CheckURL(rawURL); err != nil {
				return err
			}
		}
	}
	// P1-4: paths owned by a remote filesystem (MCP tool server, browser,
	// opaque backend) are resolved on that side. Joining them to our workspace
	// and checking them against our sandbox would validate a path this process
	// never touches, so only runtime-owned tools take the local path checks.
	if runtimetypes.FSOwnerFromMetadata(tool.Metadata) != runtimetypes.ToolFSOwnerRuntime {
		return nil
	}
	// Declared path roles pin the per-argument operation (P1-4 shared contract):
	// inputs are reads, outputs/workdirs are writes. Undeclared keys keep the
	// historical tool-name classification below.
	for key := range args {
		role, declared := runtimetypes.PathRoleFromMetadata(tool.Metadata, key)
		if !declared {
			continue
		}
		roleOp := executor.OpRead
		if role != runtimetypes.ToolPathRoleInput {
			roleOp = executor.OpWrite
		}
		for _, path := range collectStringArgs(args, map[string]bool{key: true}) {
			for _, sandbox := range sandboxes {
				if err := sandbox.CheckPermission(roleOp, p.resolvePolicyPath(ctx, path)); err != nil {
					return err
				}
			}
		}
	}
	for _, path := range collectPathArgs(args, argKeys) {
		// Resolve exactly like the executor: a relative path means "inside the
		// session workspace", not "inside the server process directory".
		for _, sandbox := range sandboxes {
			if err := sandbox.CheckPermission(op, p.resolvePolicyPath(ctx, path)); err != nil {
				return err
			}
		}
	}

	return nil
}

// SandboxPolicies returns the active independent sandbox layers in evaluation
// order. The returned slice is detached from the policy.
func (p *ToolExecutionPolicy) SandboxPolicies() []*executor.Sandbox {
	if p == nil {
		return nil
	}
	out := make([]*executor.Sandbox, 0, 1+len(p.SandboxConstraints))
	if p.Sandbox != nil {
		out = append(out, p.Sandbox)
	}
	for _, sandbox := range p.SandboxConstraints {
		if sandbox != nil {
			out = append(out, sandbox)
		}
	}
	return out
}

// shellReadOnlySegmentHint 渲染只读拒绝里失败段的位置与内容（P1-5）：
// 让模型直接看到是哪一段超出了白名单，而不是对整条命令盲目重试。
// 段文本只做有界回显（≤120 字符），不参与判定。
func shellReadOnlySegmentHint(assessment ShellReadOnlyAssessment) string {
	segment := strings.TrimSpace(assessment.Segment)
	if segment == "" {
		return ""
	}
	const maxSegmentHintRunes = 120
	runes := []rune(segment)
	if len(runes) > maxSegmentHintRunes {
		segment = string(runes[:maxSegmentHintRunes]) + "…"
	}
	if assessment.SegmentIndex > 0 {
		return fmt.Sprintf(" (segment %d: %q)", assessment.SegmentIndex, segment)
	}
	return fmt.Sprintf(" (%q)", segment)
}

// resolvePolicyPath anchors a relative path argument to the session-bound
// workspace root carried in ctx, falling back to the policy's PathAnchorRoot
// (the toolkit base path), mirroring toolkit effectiveBasePath /
// resolvePathWithContext and the execution preflight. Absolute paths are
// returned unchanged, and when neither root is known the value is left untouched
// so the sandbox keeps resolving it against the process working directory (the
// historical behavior).
func (p *ToolExecutionPolicy) resolvePolicyPath(ctx context.Context, targetPath string) string {
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" || filepath.IsAbs(trimmed) {
		return trimmed
	}
	root := ""
	if ctx != nil {
		root = strings.TrimSpace(toolctx.WorkspaceRoot(ctx))
	}
	if root == "" && p != nil {
		root = strings.TrimSpace(p.PathAnchorRoot)
	}
	if root == "" {
		return trimmed
	}
	if !filepath.IsAbs(root) {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			return trimmed
		}
		root = absRoot
	}
	return filepath.Clean(filepath.Join(root, trimmed))
}

// AllowsDefinition is used before tool definitions are exposed.
func (p *ToolExecutionPolicy) AllowsDefinition(toolName string) bool {
	return p == nil || p.AllowTool(toolName) == nil
}

// Clone returns a defensive copy.
func (p *ToolExecutionPolicy) Clone() *ToolExecutionPolicy {
	if p == nil {
		return nil
	}
	cloned := &ToolExecutionPolicy{
		ReadOnly:               p.ReadOnly,
		ShellDisabled:          p.ShellDisabled,
		AllowedTools:           cloneAllowedToolsMap(p.AllowedTools),
		DeniedTools:            cloneAllowedToolsMap(p.DeniedTools),
		AllowlistEnabled:       p.AllowlistEnabled,
		ContractualTools:       cloneAllowedToolsMap(p.ContractualTools),
		BlockDelegation:        p.BlockDelegation,
		AllowedCapabilities:    cloneCapabilityMap(p.AllowedCapabilities),
		CapabilityScopeEnabled: p.CapabilityScopeEnabled,
		CapabilityResolver:     p.CapabilityResolver,
		BlockUntrustedMCP:      p.BlockUntrustedMCP,
		SandboxConstraints:     make([]*executor.Sandbox, 0, len(p.SandboxConstraints)),
		PathAnchorRoot:         p.PathAnchorRoot,
	}
	cloned.PlanModeActive = p.PlanModeActive
	cloned.PlanWriteAllowPaths = append([]string(nil), p.PlanWriteAllowPaths...)
	cloned.PlanWriteAllowPathsResolved = append([]string(nil), p.PlanWriteAllowPathsResolved...)
	if p.Sandbox != nil {
		cfg := p.Sandbox.Config()
		cloned.Sandbox = executor.NewSandbox(&cfg)
	}
	for _, sandbox := range p.SandboxConstraints {
		if sandbox == nil {
			continue
		}
		cfg := sandbox.Config()
		cloned.SandboxConstraints = append(cloned.SandboxConstraints, executor.NewSandbox(&cfg))
	}
	return cloned
}

// DeriveChild narrows the parent policy for child execution.
func (p *ToolExecutionPolicy) DeriveChild(allowedTools []string, readOnly bool) *ToolExecutionPolicy {
	return p.DeriveChildForTask(allowedTools, readOnly, "", nil)
}

// DeriveChildForTask creates the minimum capability surface implied by role,
// requested tools, and declared write paths, while never widening the parent.
func (p *ToolExecutionPolicy) DeriveChildForTask(allowedTools []string, readOnly bool, role string, writePaths []string) *ToolExecutionPolicy {
	return p.DeriveChildForTaskWithShellDisabled(allowedTools, readOnly, role, writePaths, false)
}

// DeriveChildForTaskWithShellDisabled is DeriveChildForTask plus the explicit
// shell-disabled flag. The flag only narrows the inherited boundary.
func (p *ToolExecutionPolicy) DeriveChildForTaskWithShellDisabled(allowedTools []string, readOnly bool, role string, writePaths []string, shellDisabled bool) *ToolExecutionPolicy {
	if p == nil {
		child := NewToolExecutionPolicy(allowedTools, readOnly)
		child.SetCapabilityScope(CapabilitiesForTask(role, readOnly, allowedTools, writePaths))
		child.SetShellDisabled(shellDisabled)
		if child.ShellDisabled {
			caps := make([]Capability, 0, len(child.AllowedCapabilities))
			for capability, allowed := range child.AllowedCapabilities {
				if allowed {
					caps = append(caps, capability)
				}
			}
			child.SetCapabilityScope(filterShellCapability(caps))
		}
		return child
	}
	child := p.Clone()
	child.ReadOnly = child.ReadOnly || readOnly
	child.SetShellDisabled(shellDisabled)
	child.AllowlistEnabled, child.AllowedTools = intersectAllowedTools(p.AllowlistEnabled, p.AllowedTools, allowedTools)
	if allowedTools == nil {
		// nil means "inherit the parent tool surface verbatim". Deriving a
		// capability floor from an unrecognized/empty role would then deny
		// tools the child actually inherited - the real-machine failure was
		// "capability not allowed by execution policy: exec_shell" on a child
		// that still held the shell tool. Inherit the parent capability
		// boundary instead: equal to the parent, never wider.
		if !p.CapabilityScopeEnabled {
			// The parent has no capability gate; inventing one for the child
			// would silently narrow the surface it just inherited.
			child.CapabilityScopeEnabled = false
			child.AllowedCapabilities = nil
			return child
		}
		inherited := make([]Capability, 0, len(p.AllowedCapabilities))
		for capability, allowed := range p.AllowedCapabilities {
			if allowed {
				inherited = append(inherited, capability)
			}
		}
		if child.ReadOnly {
			inherited = filterReadOnlyCapabilities(inherited)
		}
		if child.ShellDisabled {
			inherited = filterShellCapability(inherited)
		}
		child.SetCapabilityScope(inherited)
		return child
	}
	requested := CapabilitiesForTask(role, child.ReadOnly, allowedTools, writePaths)
	if p.CapabilityScopeEnabled {
		requested = intersectCapabilities(p.AllowedCapabilities, requested)
	}
	if child.ShellDisabled {
		requested = filterShellCapability(requested)
	}
	child.SetCapabilityScope(requested)
	return child
}

// IsDelegationToolName reports tools that can create another execution node.
// Keep this list independent of the tool broker package so policy can enforce
// the boundary on both built-in and broker-provided control-plane tools
// without introducing an import cycle.
//
// 名单真源已迁至 internal/toolregistry（Entry.Delegation）；本函数只做转发。
// toolregistry 是不依赖 policy 的叶子包，故"独立于 tool broker"这一性质不变。
func IsDelegationToolName(toolName string) bool {
	return toolregistry.IsDelegation(toolName)
}

// AllowedToolNames returns sorted allowed tool names.
func (p *ToolExecutionPolicy) AllowedToolNames() []string {
	if p == nil || !p.AllowlistEnabled {
		return nil
	}
	names := make([]string, 0, len(p.AllowedTools))
	for name, allowed := range p.AllowedTools {
		if !allowed || strings.TrimSpace(name) == "" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// IsWriteLikeToolName reports whether a tool name implies mutation.
//
// 已登记工具走注册表事实（Entry.WriteLike），未登记名字（MCP / 第三方）回退到
// 原有子串启发式；两条路径都在 toolregistry 内，判定结果与迁移前逐字节一致。
func IsWriteLikeToolName(toolName string) bool {
	return toolregistry.IsWriteLike(toolName)
}

// IsShellLikeToolName reports whether a tool name likely executes shell commands.
//
// 同 IsWriteLikeToolName：注册表优先，未登记回退子串启发式（含 TrimSpace
// 与空串短路）。
func IsShellLikeToolName(toolName string) bool {
	return toolregistry.IsShellLike(toolName)
}

// policyMutationHintArgKeys lists argument names that unambiguously announce an
// already-applied mutation, including the names third-party/MCP tools use to
// report the paths they wrote.
var policyMutationHintArgKeys = []string{
	"mutated_paths", "mutated_files", "changed_paths", "changed_files",
	"write_paths", "writes", "files_written", "written_files",
	"created_paths", "created_files", "deleted_paths", "deleted_files",
	"removed_paths", "removed_files", "moved_paths", "renamed_paths",
	"modified_paths", "modified_files", "updated_paths", "updated_files",
}

// policyMutationVerbSegments holds the leading segment of a mutation-ish argument
// name (write_paths, deleted_files, patched_uri, ...).
var policyMutationVerbSegments = map[string]bool{
	"write": true, "writes": true, "written": true, "writing": true,
	"create": true, "creates": true, "created": true, "creating": true,
	"delete": true, "deletes": true, "deleted": true, "deleting": true,
	"remove": true, "removes": true, "removed": true, "removing": true,
	"move": true, "moves": true, "moved": true, "moving": true,
	"rename": true, "renames": true, "renamed": true, "renaming": true,
	"modify": true, "modifies": true, "modified": true, "modifying": true,
	"update": true, "updates": true, "updated": true, "updating": true,
	"mutate": true, "mutates": true, "mutated": true, "mutating": true,
	"change": true, "changes": true, "changed": true, "changing": true,
	"edit": true, "edits": true, "edited": true, "editing": true,
	"patch": true, "patches": true, "patched": true, "patching": true,
	"apply": true, "applies": true, "applied": true, "applying": true,
	"commit": true, "commits": true, "committed": true, "committing": true,
}

// policyMutationNameSuffixes are the object kinds a mutation verb can announce.
var policyMutationNameSuffixes = []string{"path", "paths", "file", "files", "url", "urls", "uri", "uris"}

// HasMutationHints reports whether args carry explicit mutation hints.
func HasMutationHints(args map[string]interface{}) bool {
	if len(args) == 0 {
		return false
	}
	for _, key := range policyMutationHintArgKeys {
		if hasMutationValue(args[key]) {
			return true
		}
	}
	for _, key := range policyPatchArgKeyList {
		if hasMutationValue(args[key]) {
			return true
		}
	}
	// Third-party tools are free to name their mutation arguments, so also treat
	// a mutation verb paired with a path/file/URL object as a hint. Names that
	// merely share a verb stem (created_after, updated_at) are deliberately not
	// matched: over-detecting here would serialize otherwise parallel reads.
	for key, value := range args {
		if hasMutationValue(value) && keyLooksLikeMutationName(normalizePolicyArgKey(key)) {
			return true
		}
	}
	return false
}

func keyLooksLikeMutationName(key string) bool {
	verb, rest, found := strings.Cut(key, "_")
	if !found || !policyMutationVerbSegments[verb] {
		return false
	}
	for _, suffix := range policyMutationNameSuffixes {
		if rest == suffix || strings.HasSuffix(rest, "_"+suffix) {
			return true
		}
	}
	return false
}

// hasMutationValue is deliberately conservative: any non-empty value counts as
// a mutation hint. Under-detecting a mutation would skip checkpointing or
// parallel-scheduling safeguards, while over-detecting only costs one extra
// checkpoint, so unrecognized shapes resolve to true.
func hasMutationValue(value interface{}) bool {
	switch items := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(items) != ""
	case []string:
		return len(items) > 0
	case []interface{}:
		return len(items) > 0
	case []map[string]interface{}:
		return len(items) > 0
	case map[string]interface{}:
		return len(items) > 0
	default:
		return true
	}
}

func isShellLikeCommand(command string) bool {
	name := strings.ToLower(filepath.Base(strings.TrimSpace(command)))
	if name == "" {
		return false
	}
	for _, shell := range []string{"sh", "bash", "zsh", "fish", "cmd", "powershell", "pwsh", "python", "python3", "node"} {
		if name == shell {
			return true
		}
	}
	return false
}

// policyCommandArgKeys, policyPathArgKeys, policyURLArgKeys and
// policyPatchArgKeys name every argument the runtime policy inspects before a
// tool call executes. They are shared with policyArgKindIssues so the
// fail-closed kind check can never drift away from what is actually enforced.
var (
	policyCommandArgKeys = map[string]bool{
		"cmd":        true,
		"command":    true,
		"executable": true,
		"program":    true,
		"commands":   true,
	}

	policyPathArgKeys = map[string]bool{
		"path":           true,
		"file":           true,
		"source":         true,
		"destination":    true,
		"target":         true,
		"workspace_path": true,
		"cwd":            true,
		"workdir":        true,
		"working_dir":    true,
		"paths":          true,
		"files":          true,
	}

	policyURLArgKeys = map[string]bool{
		"url":       true,
		"urls":      true,
		"uri":       true,
		"uris":      true,
		"endpoint":  true,
		"endpoints": true,
		"base_url":  true,
		"host":      true,
	}

	// Patch text is the only shape the policy can mine for mutated paths; the
	// list is ordered so extracted-path diagnostics stay deterministic.
	policyPatchArgKeyList = []string{"input", "patch", "diff", "patch_text", "patchtext"}
	policyPatchArgKeys    = buildPolicyArgKeySet(policyPatchArgKeyList)

	// policyScalarArgKeys is the union of every argument the policy reads as a
	// plain string. It is the default inspection set; built-in toolkit tools
	// extend it through policyArgKeysForTool.
	policyScalarArgKeys = buildPolicyScalarArgKeys()
)

// policyArgClass tells which policy check must inspect an argument name.
type policyArgClass int

const (
	// policyArgClassPayload marks canonical arguments that carry a payload
	// rather than something the sandbox can verify (file content, a search
	// pattern, an old/new string). Their aliases must never be checked as a
	// path or command.
	policyArgClassPayload policyArgClass = iota
	policyArgClassCommand
	policyArgClassPath
	policyArgClassURL
	policyArgClassPatch
)

// policyToolkitCanonicalArgClasses maps the canonical argument names read by the
// built-in toolkit tools (see toolargs.ToolkitArgAliases) to the check that must
// inspect them. A canonical name missing here is treated as payload, so adding a
// new built-in argument can never silently widen the sandbox surface; the drift
// guard test lists every canonical name that is expected to stay payload.
var policyToolkitCanonicalArgClasses = map[string]policyArgClass{
	"command":   policyArgClassCommand,
	"file_path": policyArgClassPath,
	"workdir":   policyArgClassPath,
	"path":      policyArgClassPath,
	"url":       policyArgClassURL,
	"input":     policyArgClassPatch,
	"patch":     policyArgClassPatch,
}

// policyToolArgKeys is the argument-name set inspected for one concrete tool
// call, split by the check that consumes the value.
type policyToolArgKeys struct {
	command   map[string]bool
	path      map[string]bool
	url       map[string]bool
	patch     map[string]bool
	patchList []string
	scalar    map[string]bool
}

var policyDefaultToolArgKeys = policyToolArgKeys{
	command:   policyCommandArgKeys,
	path:      policyPathArgKeys,
	url:       policyURLArgKeys,
	patch:     policyPatchArgKeys,
	patchList: policyPatchArgKeyList,
	scalar:    policyScalarArgKeys,
}

// policyArgKeysForTool returns the inspection set for a tool call.
//
// Built-in toolkit tools add their canonical argument names plus every alias the
// executor promotes before execution, so a call that uses the canonical name
// (file_path) is inspected exactly like a call that uses a legacy alias (path).
// Unknown tools keep the default set: provider-defined MCP arguments are never
// re-interpreted as runtime paths or commands.
func policyArgKeysForTool(toolName string) policyToolArgKeys {
	aliases, ok := toolargs.ToolkitArgAliasesFor(toolName)
	if !ok {
		return policyDefaultToolArgKeys
	}
	keys := policyToolArgKeys{
		command:   clonePolicyArgKeySet(policyCommandArgKeys),
		path:      clonePolicyArgKeySet(policyPathArgKeys),
		url:       clonePolicyArgKeySet(policyURLArgKeys),
		patch:     clonePolicyArgKeySet(policyPatchArgKeys),
		patchList: policyPatchArgKeyList,
	}
	for _, pair := range policyToolkitArgPairs(aliases) {
		class := policyToolkitCanonicalArgClasses[normalizePolicyArgKey(pair.Canonical)]
		if class == policyArgClassPayload {
			continue
		}
		names := make([]string, 0, len(pair.Aliases)+1)
		names = append(names, pair.Canonical)
		names = append(names, pair.Aliases...)
		for _, name := range names {
			key := normalizePolicyArgKey(name)
			if key == "" {
				continue
			}
			switch class {
			case policyArgClassCommand:
				keys.command[key] = true
			case policyArgClassPath:
				keys.path[key] = true
			case policyArgClassURL:
				keys.url[key] = true
			case policyArgClassPatch:
				if keys.patch[key] {
					continue
				}
				keys.patch[key] = true
				keys.patchList = append(keys.patchList, key)
			}
		}
	}
	keys.scalar = buildPolicyScalarArgKeysFrom(keys.command, keys.path, keys.url, keys.patch)
	return keys
}

// policyToolkitArgPairs flattens the top-level and array-item argument pairs of a
// built-in tool in a deterministic order.
func policyToolkitArgPairs(aliases toolargs.ToolkitArgAliases) []toolargs.ToolkitArgAliasPair {
	pairs := make([]toolargs.ToolkitArgAliasPair, 0, len(aliases.Args)+len(aliases.ListFields))
	pairs = append(pairs, aliases.Args...)
	if len(aliases.ListFields) == 0 {
		return pairs
	}
	fields := make([]string, 0, len(aliases.ListFields))
	for field := range aliases.ListFields {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	for _, field := range fields {
		pairs = append(pairs, aliases.ListFields[field]...)
	}
	return pairs
}

func buildPolicyArgKeySet(keys []string) map[string]bool {
	if len(keys) == 0 {
		return map[string]bool{}
	}
	set := make(map[string]bool, len(keys))
	for _, key := range keys {
		set[normalizePolicyArgKey(key)] = true
	}
	return set
}

func buildPolicyScalarArgKeys() map[string]bool {
	return buildPolicyScalarArgKeysFrom(policyCommandArgKeys, policyPathArgKeys, policyURLArgKeys, policyPatchArgKeys)
}

func buildPolicyScalarArgKeysFrom(sources ...map[string]bool) map[string]bool {
	total := 0
	for _, source := range sources {
		total += len(source)
	}
	keys := make(map[string]bool, total)
	for _, source := range sources {
		for key := range source {
			keys[key] = true
		}
	}
	return keys
}

func clonePolicyArgKeySet(source map[string]bool) map[string]bool {
	cloned := make(map[string]bool, len(source))
	for key := range source {
		cloned[key] = true
	}
	return cloned
}

func normalizePolicyArgKey(key string) string {
	return strings.ToLower(strings.TrimSpace(key))
}

// policyArgKindIssues lists policy-relevant arguments whose runtime kind the
// policy cannot inspect. Reporting them keeps sandbox and read-only rules
// fail-closed instead of silently skipping a value the executor still uses.
func policyArgKindIssues(args map[string]interface{}, keys policyToolArgKeys) []string {
	if len(args) == 0 {
		return nil
	}
	const maxReportedIssues = 4
	issues := make([]string, 0, maxReportedIssues)
	report := func(key, detail string) {
		if len(issues) >= maxReportedIssues {
			return
		}
		issues = append(issues, fmt.Sprintf("%q %s", key, detail))
	}

	var walk func(value interface{}, key string)
	walk = func(value interface{}, key string) {
		switch typed := value.(type) {
		case nil, string:
			return
		case map[string]interface{}:
			if keys.patch[key] {
				report(key, fmt.Sprintf("must be a patch/diff string, got %s", policyArgKindName(value)))
				return
			}
			for childKey, child := range typed {
				walk(child, normalizePolicyArgKey(childKey))
			}
		case []interface{}:
			if keys.patch[key] {
				report(key, fmt.Sprintf("must be a patch/diff string, got %s", policyArgKindName(value)))
				return
			}
			for _, item := range typed {
				walk(item, key)
			}
		case []map[string]interface{}:
			if keys.patch[key] {
				report(key, fmt.Sprintf("must be a patch/diff string, got %s", policyArgKindName(value)))
				return
			}
			for _, item := range typed {
				walk(item, key)
			}
		case []string:
			if keys.patch[key] {
				report(key, fmt.Sprintf("must be a patch/diff string, got %s", policyArgKindName(value)))
			}
		default:
			if keys.scalar[key] {
				report(key, fmt.Sprintf("must be a string, got %s", policyArgKindName(typed)))
			}
		}
	}

	// Deterministic diagnostics: the model sees the first issue listed.
	argNames := make([]string, 0, len(args))
	for key := range args {
		argNames = append(argNames, key)
	}
	sort.Strings(argNames)
	for _, key := range argNames {
		walk(args[key], normalizePolicyArgKey(key))
	}
	return issues
}

func policyArgKindName(value interface{}) string {
	switch value.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "bool"
	case float32, float64, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return "number"
	case []interface{}, []string, []map[string]interface{}:
		return "array"
	case map[string]interface{}:
		return "object"
	default:
		return fmt.Sprintf("%T", value)
	}
}

// collectPathArgs gathers every path the policy must check: explicit path
// arguments plus the paths mined out of patch/diff text. The patch key order is
// the tool's inspection order, so diagnostics stay deterministic.
func collectPathArgs(args map[string]interface{}, keys policyToolArgKeys) []string {
	paths := collectStringArgs(args, keys.path)
	for _, key := range keys.patchList {
		if raw, ok := args[key].(string); ok {
			paths = append(paths, patchutil.ExtractPaths(raw)...)
		}
	}
	return dedupeValues(paths)
}

func collectStringArgs(args map[string]interface{}, keys map[string]bool) []string {
	if len(args) == 0 || len(keys) == 0 {
		return nil
	}
	collected := make([]string, 0, len(keys))
	seen := make(map[string]bool)
	var walk func(value interface{}, parentKey string)
	walk = func(value interface{}, parentKey string) {
		switch typed := value.(type) {
		case string:
			if !keys[parentKey] {
				return
			}
			trimmed := strings.TrimSpace(typed)
			if trimmed == "" || seen[trimmed] {
				return
			}
			seen[trimmed] = true
			collected = append(collected, trimmed)
		case []string:
			for _, item := range typed {
				walk(item, parentKey)
			}
		case []interface{}:
			for _, item := range typed {
				walk(item, parentKey)
			}
		case map[string]interface{}:
			for key, item := range typed {
				walk(item, strings.ToLower(strings.TrimSpace(key)))
			}
		}
	}
	for key, value := range args {
		walk(value, strings.ToLower(strings.TrimSpace(key)))
	}
	return collected
}

func dedupeValues(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func buildAllowedToolsMap(allowedTools []string) map[string]bool {
	if len(allowedTools) == 0 {
		return map[string]bool{}
	}
	result := make(map[string]bool, len(allowedTools))
	for _, tool := range allowedTools {
		if name := strings.TrimSpace(tool); name != "" {
			result[name] = true
		}
	}
	return result
}

func cloneAllowedToolsMap(source map[string]bool) map[string]bool {
	if len(source) == 0 {
		return nil
	}
	cloned := make(map[string]bool, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}

func intersectAllowedTools(parentEnabled bool, parent map[string]bool, requested []string) (bool, map[string]bool) {
	switch {
	case !parentEnabled && requested == nil:
		return false, nil
	case parentEnabled && requested == nil:
		return true, cloneAllowedToolsMap(parent)
	case !parentEnabled && requested != nil:
		return true, buildAllowedToolsMap(requested)
	default:
		requestedSet := buildAllowedToolsMap(requested)
		// Wildcard-aware intersection: the child never gets wider than the
		// parent. A parent wildcard ("*" or "prefix_*") keeps matching child
		// entries that a literal map lookup would drop (the pre-wildcard
		// behavior would silently strip such children to zero — the exact
		// blackout validateChildToolAllowlist guards against); a child
		// wildcard entry never widens a narrower parent list because only
		// requested names are re-tested against the parent list.
		result := make(map[string]bool, len(requestedSet))
		for name := range requestedSet {
			if allowedToolsAdmit(parent, name) {
				result[name] = true
			}
		}
		return true, result
	}
}
