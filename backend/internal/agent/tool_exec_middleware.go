package agent

import (
	"context"
	"fmt"
	"strings"

	runtimeexecutor "github.com/wwsheng009/ai-agent-runtime/internal/executor"
	"github.com/wwsheng009/ai-agent-runtime/internal/knowledge"
	"github.com/wwsheng009/ai-agent-runtime/internal/shelljob"
	runtimeskill "github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolargs"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolexec"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolresult"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// shellRuntimeForAgent returns the workspace/session shell runtime attached to
// agent options by the host (runtime-server). Nil keeps the process-wide
// compatibility behavior used by aicli.
func shellRuntimeForAgent(agent *Agent) *runtimeexecutor.ShellRuntime {
	if agent == nil || agent.config == nil || len(agent.config.Options) == 0 {
		return nil
	}
	runtime, _ := agent.config.Options["shell_runtime"].(*runtimeexecutor.ShellRuntime)
	return runtime
}

// shellJobRuntimeForAgent adapts the session's shared background manager for
// shell tools. This context-level binding covers per-workspace/profile MCP
// managers whose tool instances are not the process-wide manager receiving
// SetShellJobRuntime.
func shellJobRuntimeForAgent(agent *Agent) shelljob.Runtime {
	if agent == nil {
		return nil
	}
	broker := agent.GetToolBroker()
	if broker == nil || broker.Background == nil {
		return nil
	}
	return shelljob.NewManagerRuntime(broker.Background)
}

// bindFreeformToolCall resolves a custom tool's raw input against its schema
// before hooks, permission checks, sandbox validation, and preflight run.
func (loop *ReActLoop) bindFreeformToolCall(ctx context.Context, call types.ToolCall) types.ToolCall {
	if !strings.EqualFold(strings.TrimSpace(call.Type), "custom_tool_call") {
		return call
	}
	info := loop.lookupToolInfoForPreflight(ctx, call.Name, nil)
	if info == nil {
		return call
	}
	call.Args = toolargs.NormalizeToolkitArgs(call.Name, toolargs.BindFreeform(call.Args, info.InputSchema))
	return call
}

func (loop *ReActLoop) ensureToolExecMemory() *toolexec.Memory {
	if loop == nil {
		return nil
	}
	if loop.toolExecMemory == nil {
		loop.toolExecMemory = toolexec.NewMemory(toolexec.DefaultTerminalFailureThreshold)
	}
	return loop.toolExecMemory
}

// prepareToolExecution runs tool-agnostic preflight (schema required args,
// terminal failure circuit, optional read-path existence, empty soft negative
// cache) and attaches digest metadata.
func (loop *ReActLoop) prepareToolExecution(ctx context.Context, metadata map[string]interface{}, toolName, toolCallID string, args map[string]interface{}, toolInfo *runtimeskill.ToolInfo) toolexec.PreflightDecision {
	// Legacy argument spellings must be promoted before the schema's required
	// fields are checked. Otherwise a supported alias (for example apply_patch's
	// old `patch`) is rejected as "missing required argument(s)" by preflight
	// even though the executor would have normalized it.
	args = toolargs.NormalizeToolkitArgs(toolName, args)
	var schema map[string]interface{}
	var toolMeta map[string]interface{}
	if toolInfo != nil {
		schema = toolInfo.InputSchema
		toolMeta = toolInfo.Metadata
	}
	decision := toolexec.ApplyPreflight(loop.ensureToolExecMemory(), toolexec.PreflightRequest{
		ToolName:             toolName,
		ToolCallID:           toolCallID,
		Args:                 args,
		InputSchema:          schema,
		Metadata:             toolMeta,
		WorkspaceRoot:        loop.preflightWorkspaceRoot(),
		PathRewriteValidator: loop.pathRewriteValidator(ctx, toolInfo),
	})
	toolexec.AttachPreflightMetadata(metadata, decision)
	return decision
}

// pathRewriteValidator re-runs the policy/sandbox check on auto-healed
// arguments so a silent path rewrite can never bypass the validation the
// original call went through (P1-4 item 5). Returns nil when there is no tool
// info or policy to validate with, which leaves the historical behavior.
func (loop *ReActLoop) pathRewriteValidator(ctx context.Context, toolInfo *runtimeskill.ToolInfo) func(map[string]interface{}) error {
	if loop == nil || loop.agent == nil || toolInfo == nil {
		return nil
	}
	policy := loop.agent.GetToolExecutionPolicy()
	if policy == nil {
		return nil
	}
	info := *toolInfo
	return func(args map[string]interface{}) error {
		return policy.AllowToolCallWithContext(ctx, info, args)
	}
}

// Preflight must use the executor's root: a CWD-anchored miss can otherwise
// cause read-path auto-heal to rewrite the argument into the wrong tree.
func (loop *ReActLoop) preflightWorkspaceRoot() string {
	if loop == nil {
		return ""
	}
	return loop.agent.EffectiveToolWorkspaceRoot()
}

func (a *Agent) HandoffWrite(ctx context.Context, sessionID string, call types.ToolCall, history []types.Message) (map[string]any, error) {
	if a == nil || a.mcpManager == nil || a.disableToolsRequested() || call.Name != "write" || !whitelistAdmits(ToolWhitelistFromContext(ctx), call.Name) {
		return nil, fmt.Errorf("local write tool unavailable for handoff")
	}
	if policy := a.GetToolExecutionPolicy(); policy != nil && (policy.ReadOnly || policy.PlanModeActive) {
		return nil, fmt.Errorf("file handoff is unavailable in read-only or plan mode")
	}
	if a.EffectiveToolWorkspaceRoot() == "" {
		return nil, fmt.Errorf("handoff requires a writable workspace")
	}
	info, err := a.mcpManager.FindTool(call.Name)
	if err != nil || info.Name != call.Name || !localMutation(info) {
		return nil, fmt.Errorf("handoff requires a registered local write tool")
	}
	ctx = WithToolWhitelist(toolmutation.BindLocal(ctx, call.Name), []string{call.Name})
	message, err := a.ExecuteToolCall(ctx, sessionID, call, history, nil)
	if err != nil {
		return nil, err
	}
	if failure := message.Metadata.GetString("tool_error", ""); failure != "" {
		return nil, fmt.Errorf("%s", failure)
	}
	metadata, _ := message.Metadata["tool_metadata"].(map[string]any)
	return metadata, nil
}

// EffectiveToolWorkspaceRoot resolves the project for tool preflight and
// remembered approvals. The session binding wins over the shared toolkit
// base (SetBasePath); only an unbound agent may use the latter.
func (a *Agent) EffectiveToolWorkspaceRoot() string {
	if a == nil {
		return ""
	}
	if root := toolWorkspaceRootForAgent(a); root != "" {
		return root
	}
	if policy := a.GetToolExecutionPolicy(); policy != nil {
		return strings.TrimSpace(policy.PathAnchorRoot)
	}
	return ""
}

// toolWorkspaceRootForAgent returns only the session binding. tool_base_path
// remains available when workspace context injection is disabled; older
// sessions may only have workspace_path.
func toolWorkspaceRootForAgent(agent *Agent) string {
	if agent == nil || agent.config == nil {
		return ""
	}
	if root := optionString(agent.config.Options, "tool_base_path"); root != "" {
		return root
	}
	if root := optionString(agent.config.Options, "workspace_path"); root != "" {
		return root
	}
	return ""
}

// knowledgeLayerForAgent returns the session knowledge layer handle stored under
// `context_knowledge_layer` (nil when the option is unset or holds another type).
// Used for Phase 5 change source 2: the turn-boundary external-change correction.
func knowledgeLayerForAgent(agent *Agent) *knowledge.Layer {
	if agent == nil || agent.config == nil {
		return nil
	}
	layer, _ := agent.config.Options["context_knowledge_layer"].(*knowledge.Layer)
	return layer
}

// knowledgeChangeNotifierForAgent returns the session knowledge layer's change
// sink (Phase 5 change source 1: the edit hook) so edit-class tools can report
// written files while the tool-call context is built.
//
// The assembly stores the handle under `context_knowledge_layer` (recommended
// value: `*knowledge.Layer`, which satisfies both knowledge.Planner and
// knowledge.ChangeNotifier). An unset option, a non-session agent, or a value
// that only implements Planner yields nil: tools then report nothing, which is
// exactly the mode=off baseline (zero side effects).
func knowledgeChangeNotifierForAgent(agent *Agent) knowledge.ChangeNotifier {
	if agent == nil || agent.config == nil {
		return nil
	}
	notifier, _ := agent.config.Options["context_knowledge_layer"].(knowledge.ChangeNotifier)
	return notifier
}

// toolAllowedRootsForAgent returns the session's admitted external roots
// (`/add-dir` / additionalDirectories, §4.5) stored on the agent options so
// every tool-call context carries them next to the workspace root.
func toolAllowedRootsForAgent(agent *Agent) []string {
	if agent == nil || agent.config == nil {
		return nil
	}
	return optionStringList(agent.config.Options, "allowed_roots", "additional_directories", "additionalDirectories")
}

// toolReadOnlyRootsForAgent returns the run's read-only exempt roots (F5):
// paths outside the workspace whose reads skip the external-directory gate
// (writes under them still ask). A worktree-isolated child names the main repo
// here so reading it is not an approval hotspot.
func toolReadOnlyRootsForAgent(agent *Agent) []string {
	if agent == nil || agent.config == nil {
		return nil
	}
	return optionStringList(agent.config.Options, "read_only_roots")
}

func (loop *ReActLoop) finishToolExecutionOutcome(metadata map[string]interface{}, toolName, digest, toolErr string) {
	if loop == nil {
		return
	}
	_ = toolexec.RecordOutcome(loop.ensureToolExecMemory(), toolName, digest, toolErr, metadata)
}

// applySoftEmptyPreflightResult stamps a successful empty disposition when
// preflight short-circuits an identical empty-success digest. Callers must
// skip tool execution and still run gateway reduction so the model sees
// outcome=empty + next_action without a hard error.
func applySoftEmptyPreflightResult(result *toolExecutionResult, metadata map[string]interface{}, decision toolexec.PreflightDecision) {
	if result == nil {
		return
	}
	result.Error = ""
	if strings.TrimSpace(decision.NextAction) != "" {
		result.Output = decision.NextAction
	} else {
		result.Output = "Identical tool call previously returned a successful empty result. Treat that as valid evidence; broaden/change inputs or proceed instead of retrying unchanged."
	}
	if metadata == nil {
		return
	}
	metadata[toolexec.MetadataEmptyReplayKey] = true
	metadata[toolresult.MetadataEmptyResultKey] = true
	metadata[toolresult.MetadataOutcomeKey] = toolresult.OutcomeEmpty
	metadata[toolresult.MetadataRetryableKey] = false
	if decision.NextAction != "" {
		metadata[toolresult.MetadataNextActionKey] = decision.NextAction
	}
	if compact := toolresult.CompactAttemptedArgs(decision.Args); len(compact) > 0 {
		if _, exists := metadata[toolresult.MetadataAttemptedArgsKey]; !exists {
			metadata[toolresult.MetadataAttemptedArgsKey] = compact
		}
	}
	// Ensure Diagnose/gateway keep empty success even if body text is non-empty.
	toolresult.MarkEmptySuccess(metadata)
}

// lookupToolInfoForPreflight resolves schema/metadata for preflight without
// hardcoding tool names. Prefer the provided ToolInfo; otherwise use MCP catalog
// or broker definitions (Parameters as InputSchema, Metadata as tool metadata).
func (loop *ReActLoop) lookupToolInfoForPreflight(ctx context.Context, toolName string, known *runtimeskill.ToolInfo) *runtimeskill.ToolInfo {
	if known != nil {
		return known
	}
	toolName = strings.TrimSpace(toolName)
	if toolName == "" || loop == nil || loop.agent == nil {
		return nil
	}
	if loop.agent.mcpManager != nil {
		if info, err := loop.agent.mcpManager.FindTool(toolName); err == nil && strings.TrimSpace(info.Name) != "" {
			cloned := info
			return &cloned
		}
	}
	broker := loop.agent.GetToolBroker()
	if broker == nil || !broker.IsBrokerTool(toolName) {
		return nil
	}
	var definitions []types.ToolDefinition
	if ctx != nil {
		definitions = broker.DefinitionsForContext(ctx)
	} else {
		definitions = broker.Definitions()
	}
	for _, def := range definitions {
		if strings.EqualFold(strings.TrimSpace(def.Name), toolName) {
			return &runtimeskill.ToolInfo{
				Name:        def.Name,
				Description: def.Description,
				InputSchema: def.Parameters,
				Metadata:    def.Metadata,
			}
		}
	}
	return nil
}
