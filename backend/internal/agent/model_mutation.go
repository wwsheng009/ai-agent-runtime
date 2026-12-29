package agent

import (
	"context"
	"fmt"
	"strings"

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

func (a *Agent) evaluateRegisteredCall(ctx context.Context, engine *PermissionEngine, req policy.EvalRequest, whitelist []string) (policy.Decision, error) {
	if !localMutation(*req.ToolInfo) || toolmutation.Companion(req.ToolName) == "" {
		return engine.Evaluate(ctx, req)
	}
	return engine.EvaluateWithDependency(ctx, req, func(args map[string]any) (*skill.ToolInfo, map[string]any, error) {
		d, err := a.resolveMutation(*req.ToolInfo, args, whitelist)
		if err != nil || d.info.Name == req.ToolName {
			return nil, nil, err
		}
		return &d.info, d.args, nil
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
	if d.info.Name != info.Name {
		if err := a.GetToolExecutionPolicy().AllowToolCallWithContext(ctx, d.info, d.args); err != nil {
			return ctx, d, err
		}
		if engine := a.GetPermissionEngine(); engine != nil && replay {
			decision, err := engine.ValidateHardConstraints(ctx, policy.EvalRequest{
				SessionID: sessionID, TraceID: traceID, ToolCallID: call.ID, ToolName: d.info.Name,
				ToolInfo: &d.info, Args: d.args, Mode: permissionModeFromContext(ctx),
			})
			if err != nil {
				return ctx, d, err
			}
			if decision.Type != policy.DecisionAllow || len(decision.PatchedArgs) > 0 {
				return ctx, d, fmt.Errorf("cannot execute %s: %s", d.info.Name, decision.Reason)
			}
		}
	}
	return toolmutation.BindLocal(ctx, d.info.Name), d, nil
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
