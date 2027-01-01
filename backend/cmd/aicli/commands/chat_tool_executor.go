package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/functions"
	runtimechatcore "github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	runtimeexecutor "github.com/wwsheng009/ai-agent-runtime/internal/executor"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolargs"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolmutation"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

type aicliToolExecutor struct {
	session       *ChatSession
	scopeProvider func() aicliLogScope
}

func (session *ChatSession) handoffWrite(ctx context.Context, _ string, call runtimetypes.ToolCall, _ []runtimetypes.Message) (map[string]any, error) {
	if session.DisableTools || chatSessionEffectiveReadOnly(session) || chatPlanModeActive(session) {
		return nil, fmt.Errorf("file handoff requires a writable workspace with tools enabled")
	}
	root := resolveLocalWorkspacePath(nil, session)
	if root == "" {
		return nil, fmt.Errorf("handoff requires a writable workspace")
	}
	ctx = toolctx.WithWorkspaceRoot(ctx, root)
	for _, tool := range stableSharedToolDefinitions(session) {
		if tool.Name != "write" || call.Name != tool.Name || !toolmutation.LocalSnapshot(tool) {
			continue
		}
		result := (&aicliToolExecutor{session: session}).ExecuteTool(toolmutation.BindLocal(ctx, call.Name), call)
		if result.Error != "" {
			return nil, fmt.Errorf("%s", result.Error)
		}
		return result.Metadata, nil
	}
	return nil, fmt.Errorf("handoff requires a local write tool")
}

func (e *aicliToolExecutor) ExecuteTool(ctx context.Context, call runtimetypes.ToolCall) runtimechatcore.ToolResult {
	result := runtimechatcore.ToolResult{}
	if e == nil || e.session == nil {
		result.Error = "chat session is not configured"
		result.Content = result.Error
		return result
	}
	session := e.session
	scope := aicliLogScope{}
	if e.scopeProvider != nil {
		scope = e.scopeProvider()
	}
	call.Args = toolargs.Normalize(call.Args)

	if truncatedErr := toolArgsTruncatedError(call.Args); truncatedErr != "" {
		result.Error = truncatedErr
		result.Content = fmt.Sprintf("执行失败: %s", truncatedErr)
		if session.Logger != nil {
			session.Logger.LogToolCall(scope, call.ID, call.Name, call.Args)
			session.Logger.LogToolResult(scope, call.ID, call.Name, toolExecutionLogPayload(result.Content, nil), fmt.Errorf("%s", truncatedErr))
		}
		writeSessionDebugInfo(session, formatToolExecutionStartDebug(toolCallFromRuntime(call)), true)
		writeSessionDebugInfo(session, formatToolExecutionResultDebug(toolCallFromRuntime(call), "", fmt.Errorf("%s", truncatedErr), nil), true)
		return result
	}

	if session.Logger != nil {
		session.Logger.LogToolCall(scope, call.ID, call.Name, call.Args)
	}
	writeSessionDebugInfo(session, formatToolExecutionStartDebug(toolCallFromRuntime(call)), true)

	ctx = generatedImageToolContext(ctx, session)
	ctx = toolctx.WithSearchRoute(ctx, session.ProviderName, session.Model)
	ctx = withLiveChatToolOutput(ctx, session, call.ID, call.Name)
	// 参数截断预检已经通过，工具即将真正执行（可能产生副作用）：先记账，turn 级
	// 自动重跑据此拒绝重放「本轮已执行过工具」的失败轮，避免重复副作用。
	recordChatTurnToolExecution(session)
	catalog := ensureFunctionCatalog(session)
	output, meta, err := catalog.ExecuteFunctionWithMeta(ctx, call.Name, call.Args)
	result.Dispatched = true
	if err != nil {
		result.Error = err.Error()
		result.Content = fmt.Sprintf("执行失败: %v", err)
		result.Metadata = cloneFunctionSchema(meta)
		if session.Logger != nil {
			session.Logger.LogToolResult(scope, call.ID, call.Name, toolExecutionLogPayload(result.Content, meta), err)
		}
		writeSessionDebugInfo(session, formatToolExecutionResultDebug(toolCallFromRuntime(call), "", err, meta), true)
		return result
	}

	result.Content = output
	result.Metadata = cloneFunctionSchema(meta)
	if session.Logger != nil {
		session.Logger.LogToolResult(scope, call.ID, call.Name, toolExecutionLogPayload(output, meta), nil)
	}
	writeSessionDebugInfo(session, formatToolExecutionResultDebug(toolCallFromRuntime(call), output, nil, meta), true)
	return result
}

// withLiveChatToolOutput attaches a scoped ActiveBand-only raw-output mirror.
// The final tool_result retains the sole durable transcript/Scene cell. A
// unified session must have a stable call ID for the raw mirror: without one,
// the bytes are suppressed rather than escaping through a second terminal
// writer or being attributed to a concurrent tool.
func withLiveChatToolOutput(ctx context.Context, session *ChatSession, toolCallID, toolName string) context.Context {
	if !shouldRenderInteractiveOutput(session) || !runtimepolicy.IsShellLikeToolName(toolName) {
		return ctx
	}
	interaction := session.Interaction
	if interaction != nil && strings.TrimSpace(toolCallID) != "" {
		// chatLiveToolOutputWriter never consumes its writer or surface when a
		// stable ActiveBand owner exists. Passing io.Discard/nil in unified mode
		// still makes the no-direct-write invariant explicit and testable.
		// 登记（A1-5）：non-unified 直写通道；unified 分支在下方切换为
		// io.Discard（不产生无身份 raw transcript 镜像）。
		writer := io.Writer(os.Stdout)
		var surface chatOutputSurface = session.Surface
		if interaction.UnifiedRendererEnabled() {
			writer = io.Discard
			surface = nil
		}
		return runtimeexecutor.WithOutputMirror(ctx, newLimitedChatToolOutputWriter(
			writer,
			surface,
			interaction,
			toolCallID,
			toolName,
			maxToolResultPreviewLines,
			maxToolResultPreviewBytes,
		))
	}
	if interaction != nil && interaction.UnifiedRendererEnabled() {
		// The retained tool result will still arrive through the typed runtime
		// event. Do not manufacture an identity-less raw transcript mirror.
		return ctx
	}
	// 登记（A1-5）：non-unified 直写兜底；unified 已在上面提前返回。
	beginDirectInteractiveOutput(session)
	return runtimeexecutor.WithOutputMirror(ctx, newLimitedChatSystemOutputWriterWithSurface(os.Stdout, session.Surface, maxToolResultPreviewLines, maxToolResultPreviewBytes))
}

func toolArgsTruncatedError(args map[string]interface{}) string {
	if len(args) == 0 {
		return ""
	}
	parseErrValue, exists := args["_parse_error"]
	if !exists {
		return ""
	}
	parseErr := strings.TrimSpace(fmt.Sprint(parseErrValue))
	if parseErr == "" || parseErr == "<nil>" {
		return ""
	}
	return fmt.Sprintf("工具调用参数不完整或已被截断，请拆分后重试: %s", parseErr)
}

func toolCallFromRuntime(call runtimetypes.ToolCall) functions.ToolCall {
	return functions.ToolCall{
		ID:       call.ID,
		Function: call.Name,
		Args:     call.Args,
	}
}
