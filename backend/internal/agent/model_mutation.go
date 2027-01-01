package agent

import (
	"context"
	"fmt"
	"strings"

	runtimecheckpoint "github.com/wwsheng009/ai-agent-runtime/internal/checkpoint"
	"github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/skill"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func localMutation(info skill.ToolInfo) bool {
	return info.Enabled && info.MCPName == "" && !strings.EqualFold(info.ExecutionScope, "remote") && toolmutation.Local(info.Name, info.Metadata)
}

// Keep the original call for history/approval and use the implementation's
// actual schema, path roles and arguments for preflight and execution.
type toolDispatch struct {
	name string
	info skill.ToolInfo
	args map[string]any
}

// A resolved local batch knows exactly which files were written, even for
// relative paths, wrapped arguments and partial failures. Keep the public call
// intact for history and use the same capture path on approved replay.
func (d toolDispatch) beginCheckpoint(ctx context.Context, mgr *CheckpointManager, sessionID string, call types.ToolCall) (context.Context, *runtimecheckpoint.PendingCheckpoint) {
	if call.Name == "edit" && d.name == "multiedit" && d.args["files"] != nil && toolmutation.BoundEditFiles(ctx) {
		pending, record := mgr.BeginFileEdits(sessionID, call.Name, call.ID)
		return toolmutation.WithEditRecorder(ctx, record), pending
	}
	pending, _ := mgr.BeforeMutation(ctx, sessionID, call.Name, call.ID, call.Args)
	return ctx, pending
}

func (a *Agent) resolveMutation(info skill.ToolInfo, args map[string]any, whitelist []string) (toolDispatch, error) {
	dispatch := toolDispatch{info.Name, info, args}
	if !localMutation(info) || toolmutation.Companion(info.Name) == "" {
		return dispatch, nil
	}
	name, params, err := toolmutation.Resolve(info.Name, args)
	if err != nil {
		return dispatch, err
	}
	dispatch.args = params
	if name == info.Name {
		return dispatch, nil
	}
	if !whitelistAdmits(whitelist, name) {
		return dispatch, fmt.Errorf("tool not allowed for this agent: %s", name)
	}
	other, err := a.mcpManager.FindTool(name)
	if err != nil || other.Name != name || !localMutation(other) || !toolmutation.SameHost(info.Metadata, other.Metadata) {
		return dispatch, fmt.Errorf("%s requires local %s on the same host", info.Name, name)
	}
	dispatch.name, dispatch.info = name, other
	return dispatch, nil
}

// Assess the same single-file operations on initial dispatch and on approved
// replay. A rule or hook looking at file_path must see even the last target.
func (d toolDispatch) dependencies(public *skill.ToolInfo) []policy.ToolDependency {
	if d.info.Name == public.Name {
		return nil
	}
	if files, ok := d.args["files"].([]any); ok && d.name == "multiedit" {
		deps := make([]policy.ToolDependency, 0, 2*len(files))
		for _, item := range files {
			file := item.(map[string]any) // validated by toolmutation.Resolve
			deps = append(deps, policy.ToolDependency{Info: public, Args: file},
				policy.ToolDependency{Info: &d.info, Args: file})
		}
		return deps
	}
	return []policy.ToolDependency{{Info: &d.info, Args: d.args}}
}

func (a *Agent) evaluateRegisteredCall(ctx context.Context, engine *PermissionEngine, req policy.EvalRequest, whitelist []string) (policy.Decision, error) {
	if !localMutation(*req.ToolInfo) || toolmutation.Companion(req.ToolName) == "" {
		return engine.Evaluate(ctx, req)
	}
	return engine.EvaluateWithDependencies(ctx, req, func(args map[string]any) ([]policy.ToolDependency, error) {
		d, err := a.resolveMutation(*req.ToolInfo, args, whitelist)
		if err != nil {
			return nil, err
		}
		return d.dependencies(req.ToolInfo), nil
	})
}

// Re-resolve after approval: the approver may have changed the operation,
// a tool may have disappeared, or the profile may have been narrowed.
func (a *Agent) registeredDispatch(ctx context.Context, sessionID, traceID string, call types.ToolCall, info skill.ToolInfo, whitelist []string, replay bool) (context.Context, toolDispatch, error) {
	d := toolDispatch{call.Name, info, call.Args}
	if !localMutation(info) {
		if toolmutation.BoundLocal(ctx, call.Name) || frozenLocalMutation(ctx, call.Name) {
			return ctx, d, fmt.Errorf("local tool %s no longer available", call.Name)
		}
		return ctx, d, nil
	}
	d, err := a.resolveMutation(info, call.Args, whitelist)
	if err != nil {
		return ctx, d, err
	}
	if err := a.GetToolExecutionPolicy().AllowToolCallWithContext(ctx, info, call.Args); err != nil {
		return ctx, d, err
	}
	for _, dep := range d.dependencies(&info) {
		if err := a.GetToolExecutionPolicy().AllowToolCallWithContext(ctx, *dep.Info, dep.Args); err != nil {
			return ctx, d, err
		}
		if engine := a.GetPermissionEngine(); engine != nil && replay {
			decision, err := engine.ValidateHardConstraints(ctx, policy.EvalRequest{
				SessionID: sessionID, TraceID: traceID, ToolCallID: call.ID, ToolName: dep.Info.Name,
				ToolInfo: dep.Info, Args: dep.Args, Mode: permissionModeFromContext(ctx),
			})
			if err != nil {
				return ctx, d, err
			}
			if decision.Type != policy.DecisionAllow || len(decision.PatchedArgs) > 0 {
				return ctx, d, fmt.Errorf("cannot execute %s: %s", dep.Info.Name, decision.Reason)
			}
		}
	}
	if info.Name == "edit" && d.name == "multiedit" && d.args["files"] != nil {
		d.info.InputSchema = toolmutation.EditFilesParameters()
	}
	return toolmutation.BindDispatch(ctx, info.Name, d.info.Name), d, nil
}

// A raw MCP name can start shadowing a local implementation after listing.
// Never send a previously local file payload across that change of ownership.
func frozenLocalMutation(ctx context.Context, name string) bool {
	switch name {
	case "write", "edit", "append_write", "multiedit":
		for _, def := range frozenTurnToolSurface(ctx) {
			if def.Name == name {
				return toolmutation.LocalSnapshot(def)
			}
		}
	}
	return false
}
