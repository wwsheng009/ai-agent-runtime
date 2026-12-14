package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/wwsheng009/ai-agent-runtime/internal/acp"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimechatcore "github.com/wwsheng009/ai-agent-runtime/internal/chatcore"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	runtimepolicy "github.com/wwsheng009/ai-agent-runtime/internal/policy"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolprotocol"
	runtimetypes "github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// acpEventBridge maps chat/runtime events onto ACP session/update notifications
// and bridges tool approvals to session/request_permission.
type acpEventBridge struct {
	mu sync.Mutex

	sessionID string
	emit      acp.Emitter
	perm      acp.PermissionRequester

	// toolCallIDs maps internal keys -> stable toolCallId for updates.
	toolCallIDs map[string]string
	// openToolCalls tracks tool calls that have started but not finished, so
	// cancellation can emit proper failed terminal updates for them.
	openToolCalls map[string]bool
	// emittedAssistant is true once any agent_message_chunk was sent.
	emittedAssistant bool
	// messageID groups the chunks of the current prompt turn so clients can tell
	// a new assistant turn apart from a continuation of the previous one.
	// Thought chunks reuse it with a "_thought" suffix.
	messageID string
	// subagentToolCalls maps a child-subagent identity (agent_id/session_id) to
	// the synthetic toolCallId of its conversation row. ACP has no native
	// subagent concept, so each child renders as its own tool_call_update row;
	// concurrent children must never collapse onto one row. Reset per prompt,
	// like toolCallIDs (children are spawned inside the turn that called
	// subagent_spawn).
	subagentToolCalls map[string]string
	// lastPlanFingerprint is the most recent plan payload sent on this session.
	// Identical repeats are suppressed because clients replace the whole plan on
	// every update; the fingerprint is session-scoped, not per-prompt.
	lastPlanFingerprint string
	// promptCtx is the in-flight prompt context; permission requests bind to
	// it so a session cancel also aborts a pending request_permission RPC.
	promptCtx context.Context
	// question is the client-bound requester for the session/request_question
	// extension; nil means the host has no question panel.
	question acp.QuestionRequester
	// elicitation is the client-bound requester for the standard ACP v1
	// elicitation/create method; when set it is preferred over question.
	elicitation acp.ElicitationRequester
}

func newACPEventBridge(sessionID string) *acpEventBridge {
	return &acpEventBridge{
		sessionID:   strings.TrimSpace(sessionID),
		toolCallIDs: make(map[string]string),
	}
}

func (b *acpEventBridge) SetPermissionRequester(req acp.PermissionRequester) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.perm = req
}

func (b *acpEventBridge) BeginPrompt(sessionID string, emit acp.Emitter) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if id := strings.TrimSpace(sessionID); id != "" {
		b.sessionID = id
	}
	b.emit = emit
	b.emittedAssistant = false
	b.messageID = "msg_" + generateItemID()
	b.toolCallIDs = make(map[string]string)
	b.openToolCalls = make(map[string]bool)
	b.subagentToolCalls = make(map[string]string)
}

// BeginPromptCtx binds the in-flight prompt context for approval cancellation.
func (b *acpEventBridge) BeginPromptCtx(ctx context.Context) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.promptCtx = ctx
}

func (b *acpEventBridge) EndPrompt() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.emit = nil
	b.promptCtx = nil
}

func (b *acpEventBridge) HasEmittedAssistant() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.emittedAssistant
}

func (b *acpEventBridge) EmitAssistant(text string) error {
	if b == nil {
		return nil
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	return b.sessionUpdate(acp.AgentMessageChunk(text))
}

// AskApproval implements the chatRuntimeEventBridge.askApproval hook.
func (b *acpEventBridge) AskApproval(approval *runtimechat.ApprovalRequest, contextLines []string) (chatApprovalAnswer, error) {
	if b == nil {
		return chatApprovalAnswer{}, fmt.Errorf("acp event bridge is nil")
	}
	b.mu.Lock()
	perm := b.perm
	sessionID := b.sessionID
	ctx := b.promptCtx
	b.mu.Unlock()
	if perm == nil {
		return chatApprovalAnswer{}, fmt.Errorf("acp permission requester not configured")
	}

	toolName := "tool"
	toolCallID := ""
	var rawInput interface{}
	if approval != nil {
		if name := strings.TrimSpace(approval.ToolName); name != "" {
			toolName = name
		}
		toolCallID = strings.TrimSpace(approval.ToolCallID)
		if toolCallID == "" {
			toolCallID = strings.TrimSpace(approval.ID)
		}
		if len(approval.ArgsJSON) > 0 {
			var parsed interface{}
			if err := json.Unmarshal(approval.ArgsJSON, &parsed); err == nil {
				rawInput = parsed
			} else {
				rawInput = string(approval.ArgsJSON)
			}
		}
	}
	if toolCallID == "" {
		toolCallID = "approval_" + generateItemID()
	}

	kind := acpToolKindForName(toolName)
	title := toolName
	if approval != nil && strings.TrimSpace(approval.Reason) != "" {
		title = toolName + ": " + truncateForACP(approval.Reason, 80)
	}
	if len(contextLines) > 0 {
		// Keep title short; context is available in rawInput if needed.
		_ = contextLines
	}

	params := acp.RequestPermissionParams{
		SessionID: sessionID,
		ToolCall: acp.ToolCallPermission{
			ToolCallID: toolCallID,
			Title:      title,
			Kind:       kind,
			Status:     acp.ToolCallStatusPending,
			RawInput:   rawInput,
		},
		Options: acp.DefaultPermissionOptions(),
	}

	if ctx == nil {
		ctx = context.Background()
	}
	result, err := perm.RequestPermission(ctx, params)
	if ctx.Err() != nil {
		// Prompt cancelled while the permission was pending.
		return chatApprovalAnswer{}, ctx.Err()
	}
	if err != nil {
		return chatApprovalAnswer{}, err
	}
	if strings.EqualFold(result.Outcome.Outcome, acp.PermissionOutcomeCancelled) {
		return chatApprovalAnswer{Allowed: false}, nil
	}
	optionID := strings.TrimSpace(result.Outcome.OptionID)
	allowed := acp.IsAllowOption(optionID)
	rememberScope := ""
	// §4.8：ACP 只有 allow-always 一档「记住」。映射为 session 作用域（进程内记忆，
	// 不写 .aicli/grants.json）；是否真的可记以服务端派生的 RememberPattern 为准——
	// 危险工具/硬询问/敏感写/外部目录时它为空，此时不发记忆请求（引擎还会再查一次
	// IsDangerousTool），宿主不自行放宽。durable project 授权仍只从用户显式入口产生。
	if allowed && acp.IsRememberOption(optionID) && approval != nil && strings.TrimSpace(approval.RememberPattern) != "" {
		rememberScope = runtimepolicy.RememberScopeSession
	}
	return chatApprovalAnswer{
		Allowed:       allowed,
		Reuse:         acp.IsRememberOption(optionID),
		RememberScope: rememberScope,
	}, nil
}

func (b *acpEventBridge) HandleChatCoreEvent(event runtimechatcore.ChatEvent) {
	if b == nil {
		return
	}
	switch event.Type {
	case runtimechatcore.EventTool:
		b.handleChatCoreToolEvent(event)
	case runtimechatcore.EventResult:
		// Prefer streaming assistant deltas from the runtime event path.
		// Only emit result content if nothing streamed yet.
		if b.HasEmittedAssistant() {
			return
		}
		if text := strings.TrimSpace(event.Content); text != "" {
			_ = b.sessionUpdate(acp.AgentMessageChunk(text))
		}
	}
}

func (b *acpEventBridge) HandleRuntimeEvent(event runtimeevents.Event) {
	if b == nil {
		return
	}
	switch event.Type {
	case runtimechat.EventToolStarted, "tool.requested":
		toolName := runtimeEventToolName(event)
		toolCallID := firstNonEmptyChatValue(
			payloadStringValue(event.Payload["tool_call_id"]),
			event.TraceID,
			toolName,
		)
		id := b.stableToolCallID("runtime_tool:"+toolCallID, toolCallID)
		rawInput := cloneRuntimeEventLogPayload(event.Payload)
		kind := acpToolKindForName(toolName)
		_ = b.sessionUpdate(acp.ToolCallStarted(id, toolName, toolName, kind, rawInput))
		_ = b.sessionUpdate(acp.ToolCallProgress(id, acp.ToolCallStatusInProgress))
		b.markToolOpen(id, true)

	case toolprotocol.EventTypeProgress:
		toolName := runtimeEventToolName(event)
		toolCallID := firstNonEmptyChatValue(
			payloadStringValue(event.Payload["tool_call_id"]),
			event.TraceID,
			toolName,
		)
		id := b.stableToolCallID("runtime_tool:"+toolCallID, toolCallID)
		text := firstNonEmptyChatValue(
			payloadStringValue(event.Payload["partial"]),
			payloadStringValue(event.Payload["message"]),
		)
		text = truncateForACP(text, 4000)
		if text == "" {
			_ = b.sessionUpdate(acp.ToolCallProgress(id, acp.ToolCallStatusInProgress))
			return
		}
		_ = b.sessionUpdate(acp.ToolCallProgressContent(id, acp.ToolCallStatusInProgress, []acp.ToolCallContent{
			acp.TextToolContent(text),
		}))

	case runtimechat.EventToolFinished, "tool.completed":
		toolName := runtimeEventToolName(event)
		toolCallID := firstNonEmptyChatValue(
			payloadStringValue(event.Payload["tool_call_id"]),
			event.TraceID,
			toolName,
		)
		id := b.stableToolCallID("runtime_tool:"+toolCallID, toolCallID)
		status := acp.ToolCallStatusCompleted
		if runtimeEventError(event.Payload) != nil {
			status = acp.ToolCallStatusFailed
		}
		rawOutput := cloneRuntimeEventLogPayload(event.Payload)
		var content []acp.ToolCallContent
		if out := payloadStringValue(event.Payload["output"]); out != "" {
			content = append(content, acp.TextToolContent(out))
		} else if errMsg := payloadStringValue(event.Payload["error"]); errMsg != "" {
			content = append(content, acp.TextToolContent(errMsg))
		}
		_ = b.sessionUpdate(acp.ToolCallFinished(id, toolName, status, rawOutput, content))
		b.markToolOpen(id, false)
		// The todos tool result carries the session task list; mirror it as a
		// plan update so ACP clients render the same todo panel as the web UI.
		if entries, ok := acpPlanEntriesFromRuntimeEvent(event); ok {
			_ = b.emitPlanUpdate(acp.PlanUpdate(entries))
		}

	case runtimechat.EventLLMRequestFinished, "llm.request.finished":
		// ACP clients do not consistently render the JSON-RPC error returned by
		// session/prompt inside the conversation. Mirror the same structured
		// model failure shown by the TUI/Web renderer as an agent message before
		// the prompt RPC terminates, while leaving the RPC error intact.
		success, hasSuccess := event.Payload["success"].(bool)
		if !hasSuccess || success {
			return
		}
		if message := acpModelFailureMessage(event.Payload); message != "" {
			_ = b.sessionUpdate(acp.AgentMessageChunk(message))
		}

	case runtimechat.EventAssistantDelta, "assistant.delta":
		delta := acpUntrimmedString(event.Payload["delta"])
		if delta == "" {
			delta = acpUntrimmedString(event.Payload["content"])
		}
		if delta != "" {
			_ = b.sessionUpdate(acp.AgentMessageChunk(delta))
		}

	case runtimechat.EventAssistantReasoningDelta, runtimechat.EventAssistantReasoning:
		// Model reasoning streams on its own event family. Map it to
		// agent_thought_chunk so ACP clients render a collapsible thinking
		// section instead of mixing reasoning into the final answer text.
		if text := acpReasoningDeltaText(event.Payload); text != "" {
			_ = b.sessionUpdate(acp.AgentThoughtChunk(text))
		}

	case "subagent.progress":
		// 子代理进度镜像（live-only，SessionID 已归父会话）：映射为一条合成的
		// tool_call_update 行，ACP 客户端因此能看到每个并发子代理各自的进展，
		// 而不是把它们混进父回合正文。
		b.handleSubagentProgressRuntimeEvent(event)

	case "subagent.completed":
		// 终态摘要（生产者已落父库，总线帧供 live 消费）：收束对应的合成行。
		b.handleSubagentCompletedRuntimeEvent(event)

	case runtimechat.EventAssistantMessage, "assistant.message":
		// Prefer streaming deltas; only emit full content if nothing streamed yet.
		b.mu.Lock()
		already := b.emittedAssistant
		b.mu.Unlock()
		if already {
			return
		}
		content := strings.TrimSpace(payloadStringValue(event.Payload["content"]))
		if content != "" {
			_ = b.sessionUpdate(acp.AgentMessageChunk(content))
		}
	}
}

// handleSubagentProgressRuntimeEvent renders one parent-stream
// subagent.progress mirror as a synthetic tool_call_update row (P2)：ACP 没有
// 原生子代理概念，用「每个子代理一行」把并发进展可视化，且避免与父回合
// 的正文/工具行争用同一个 toolCallId。
func (b *acpEventBridge) handleSubagentProgressRuntimeEvent(event runtimeevents.Event) {
	if b == nil {
		return
	}
	agentKey := acpSubagentEventIdentity(event)
	if agentKey == "" {
		return
	}
	b.mu.Lock()
	if b.subagentToolCalls == nil {
		b.subagentToolCalls = make(map[string]string)
	}
	id := b.subagentToolCalls[agentKey]
	b.mu.Unlock()
	if id == "" {
		id = b.stableToolCallID("runtime_subagent:"+agentKey, "subagent_"+agentKey)
		b.mu.Lock()
		b.subagentToolCalls[agentKey] = id
		b.mu.Unlock()
		_ = b.sessionUpdate(acp.ToolCallStarted(id, "subagent", acpSubagentEventTitle(event, agentKey), acp.ToolKindOther, nil))
	}
	if text := acpSubagentProgressText(event); text != "" {
		_ = b.sessionUpdate(acp.ToolCallProgressContent(id, acp.ToolCallStatusInProgress, []acp.ToolCallContent{
			acp.TextToolContent(text),
		}))
		return
	}
	_ = b.sessionUpdate(acp.ToolCallProgress(id, acp.ToolCallStatusInProgress))
}

// handleSubagentCompletedRuntimeEvent closes the synthetic row opened by a
// progress mirror (or opens+closes it when progress was throttled away).
func (b *acpEventBridge) handleSubagentCompletedRuntimeEvent(event runtimeevents.Event) {
	if b == nil {
		return
	}
	agentKey := acpSubagentEventIdentity(event)
	if agentKey == "" {
		return
	}
	b.mu.Lock()
	id := ""
	if b.subagentToolCalls != nil {
		id = b.subagentToolCalls[agentKey]
		delete(b.subagentToolCalls, agentKey)
	}
	b.mu.Unlock()
	if id == "" {
		id = b.stableToolCallID("runtime_subagent:"+agentKey, "subagent_"+agentKey)
		_ = b.sessionUpdate(acp.ToolCallStarted(id, "subagent", acpSubagentEventTitle(event, agentKey), acp.ToolKindOther, nil))
	}
	status := acp.ToolCallStatusCompleted
	if !acpSubagentEventSucceeded(event) {
		status = acp.ToolCallStatusFailed
	}
	_ = b.sessionUpdate(acp.ToolCallFinished(id, "subagent", status, acpSubagentRawSummary(event), nil))
}

// acpSubagentRawSummary keeps the lifecycle subset an ACP client may render in
// the row details (identity, routing, terminal status).
func acpSubagentRawSummary(event runtimeevents.Event) map[string]interface{} {
	keys := []string{
		"agent_id", "subagent_id", "session_id", "path", "role", "agent_type",
		"status", "success", "summary", "error", "duration_ms", "parent_tool_call_id",
	}
	out := make(map[string]interface{}, len(keys))
	for _, key := range keys {
		if value, ok := event.Payload[key]; ok && value != nil {
			out[key] = value
		}
	}
	return out
}

func acpSubagentEventIdentity(event runtimeevents.Event) string {
	return firstNonEmptyChatValue(
		payloadStringValue(event.Payload["agent_id"]),
		payloadStringValue(event.Payload["subagent_id"]),
		payloadStringValue(event.Payload["session_id"]),
	)
}

func acpSubagentEventTitle(event runtimeevents.Event, fallback string) string {
	role := firstNonEmptyChatValue(payloadStringValue(event.Payload["role"]), payloadStringValue(event.Payload["agent_type"]))
	path := payloadStringValue(event.Payload["path"])
	switch {
	case path != "" && role != "":
		return truncateForACP(path+" · "+role, 120)
	case path != "":
		return truncateForACP(path, 120)
	case role != "":
		return truncateForACP(role, 120)
	default:
		return truncateForACP(fallback, 120)
	}
}

func acpSubagentProgressText(event runtimeevents.Event) string {
	parts := make([]string, 0, 3)
	if state := payloadStringValue(event.Payload["state"]); state != "" {
		parts = append(parts, state)
	}
	if tool := payloadStringValue(event.Payload["tool_name"]); tool != "" {
		parts = append(parts, tool)
	}
	if message := firstNonEmptyChatValue(payloadStringValue(event.Payload["message"]), payloadStringValue(event.Payload["partial"])); message != "" {
		parts = append(parts, message)
	}
	if len(parts) == 0 {
		return ""
	}
	return truncateForACP(strings.Join(parts, " · "), 400)
}

func acpSubagentEventSucceeded(event runtimeevents.Event) bool {
	if success, ok := event.Payload["success"].(bool); ok {
		return success
	}
	switch strings.ToLower(strings.TrimSpace(runtimechat.ChildCompletionStatus(event))) {
	case "failed", "error", "stopped", "interrupted", "canceled", "cancelled":
		return false
	default:
		return true
	}
}

// acpReasoningDeltaText extracts the streamable reasoning text of a runtime
// event. Publishers use a nested ReasoningBlock ("reasoning" -> summary) and a
// few legacy spellings, so all of them are normalized here.
func acpReasoningDeltaText(payload map[string]interface{}) string {
	if payload == nil {
		return ""
	}
	if raw, ok := payload["reasoning"]; ok {
		if text, ok := chatWebReasoningText(raw); ok {
			return text
		}
	}
	// The queue coalescer (chatRuntimeEventBridge.mergeStreamEvents) folds
	// adjacent reasoning deltas into one frame, moves the bytes to a top-level
	// "text" key and deletes the nested ReasoningBlock. Without accepting that
	// spelling the folded frames never reach the client as agent_thought_chunk
	// (session_20260919232102_sh3nFUdz: the ls/grep/grep/view turn lost its
	// thinking panel while the provider kept streaming reasoning_content).
	for _, key := range []string{"text", "delta", "content", "summary"} {
		if text := acpUntrimmedString(payload[key]); text != "" {
			return text
		}
	}
	return ""
}

// acpUntrimmedString keeps streamed text byte-exact: whitespace at chunk
// boundaries is meaningful once the client concatenates deltas.
func acpUntrimmedString(value interface{}) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		return fmt.Sprintf("%v", typed)
	}
}

func acpModelFailureMessage(payload map[string]interface{}) string {
	errText := strings.TrimSpace(payloadStringValue(payload["error"]))
	if errText == "" {
		return ""
	}

	attributes := make([]string, 0, 2)
	if code := strings.TrimSpace(payloadStringValue(payload["error_code"])); code != "" {
		attributes = append(attributes, code)
	}
	if retryable, ok := payload["retryable"].(bool); ok {
		attributes = append(attributes, fmt.Sprintf("retryable=%t", retryable))
	}

	var message strings.Builder
	message.WriteString("model error")
	if len(attributes) > 0 {
		message.WriteString(" [")
		message.WriteString(strings.Join(attributes, ", "))
		message.WriteString("]")
	}
	message.WriteString(" ")
	message.WriteString(errText)
	if action := strings.TrimSpace(payloadStringValue(payload["next_action"])); action != "" {
		message.WriteString("\n[action] ")
		message.WriteString(action)
	}
	return truncateForACP(message.String(), 12000)
}

func (b *acpEventBridge) handleChatCoreToolEvent(event runtimechatcore.ChatEvent) {
	key := "chatcore_tool:" + firstNonEmptyChatValue(event.ToolCallID, event.ToolName)
	id := b.stableToolCallID(key, firstNonEmptyChatValue(event.ToolCallID, event.ToolName))
	kind := acpToolKindForName(event.ToolName)
	switch event.Stage {
	case "tool_requested":
		_ = b.sessionUpdate(acp.ToolCallStarted(id, event.ToolName, event.ToolName, kind, event.Arguments))
		_ = b.sessionUpdate(acp.ToolCallProgress(id, acp.ToolCallStatusInProgress))
		b.markToolOpen(id, true)
	case "tool_result":
		status := acp.ToolCallStatusCompleted
		if !event.Success || strings.TrimSpace(event.Error) != "" {
			status = acp.ToolCallStatusFailed
		}
		rawOutput := map[string]interface{}{
			"output":   event.Output,
			"error":    event.Error,
			"metadata": event.Metadata,
		}
		var content []acp.ToolCallContent
		if strings.TrimSpace(event.Output) != "" {
			content = append(content, acp.TextToolContent(event.Output))
		} else if strings.TrimSpace(event.Error) != "" {
			content = append(content, acp.TextToolContent(event.Error))
		}
		_ = b.sessionUpdate(acp.ToolCallFinished(id, event.ToolName, status, rawOutput, content))
		b.markToolOpen(id, false)
	}
}

func (b *acpEventBridge) markToolOpen(toolCallID string, open bool) {
	if b == nil || toolCallID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.openToolCalls == nil {
		b.openToolCalls = make(map[string]bool)
	}
	if open {
		b.openToolCalls[toolCallID] = true
	} else {
		delete(b.openToolCalls, toolCallID)
	}
}

// EmitCancelledToolTerminals closes any tool calls still open when a prompt is
// cancelled. ACP has no "cancelled" tool status, so the spec-compliant terminal
// state is "failed" with a cancellation notice in the content.
func (b *acpEventBridge) EmitCancelledToolTerminals() {
	if b == nil {
		return
	}
	b.mu.Lock()
	ids := make([]string, 0, len(b.openToolCalls))
	for id := range b.openToolCalls {
		ids = append(ids, id)
	}
	b.openToolCalls = make(map[string]bool)
	emit := b.emit
	sessionID := b.sessionID
	b.mu.Unlock()
	if emit == nil || sessionID == "" {
		return
	}
	for _, id := range ids {
		_ = emit.SessionUpdate(sessionID, acp.ToolCallFinished(
			id,
			"",
			acp.ToolCallStatusFailed,
			"cancelled by user",
			[]acp.ToolCallContent{acp.TextToolContent("cancelled by user")},
		))
	}
}

func (b *acpEventBridge) sessionUpdate(update acp.SessionUpdate) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	emit := b.emit
	sessionID := b.sessionID
	if update.SessionUpdate == acp.SessionUpdateAgentMessageChunk {
		b.emittedAssistant = true
	}
	// Chunks emitted inside one prompt turn share a message id; thoughts get a
	// distinct id so clients can collapse them separately from the answer.
	switch update.SessionUpdate {
	case acp.SessionUpdateAgentMessageChunk:
		update = acp.WithMessageID(update, b.messageID)
	case acp.SessionUpdateAgentThoughtChunk:
		update = acp.WithMessageID(update, b.messageID+"_thought")
	}
	b.mu.Unlock()
	if emit == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	return emit.SessionUpdate(sessionID, update)
}

func (b *acpEventBridge) stableToolCallID(key, preferred string) string {
	key = strings.TrimSpace(key)
	preferred = strings.TrimSpace(preferred)
	if b == nil {
		if preferred != "" {
			return preferred
		}
		return generateItemID()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.toolCallIDs == nil {
		b.toolCallIDs = make(map[string]string)
	}
	if key != "" {
		if id := b.toolCallIDs[key]; id != "" {
			return id
		}
	}
	id := preferred
	if id == "" {
		id = "tool_" + generateItemID()
	}
	if key != "" {
		b.toolCallIDs[key] = id
	}
	return id
}

func acpToolKindForName(toolName string) string {
	toolName = strings.TrimSpace(toolName)
	if tax, ok := runtimepolicy.LookupToolTaxonomy(toolName); ok {
		return acp.MapToolKind(tax.Kind)
	}
	return acp.MapToolKind("")
}

func truncateForACP(text string, max int) string {
	text = strings.TrimSpace(text)
	if max <= 0 || len(text) <= max {
		return text
	}
	if max <= 3 {
		return text[:max]
	}
	return text[:max-3] + "..."
}

// silenceChatRuntimeBridgeWriters prevents human console output during ACP turns.
// Stdout is reserved for NDJSON protocol messages.
func silenceChatRuntimeBridgeWriters(bridge *chatRuntimeEventBridge) {
	if bridge == nil {
		return
	}
	bridge.writeLine = func(string) {}
	bridge.writeDocument = nil
	bridge.writeDelta = func(string) {}
	bridge.finalizeDelta = func() {}
	bridge.completeDelta = func(string) bool { return false }
	bridge.writeReasoningDelta = func(*runtimetypes.ReasoningBlock) {}
	bridge.finalizeReasoning = func() {}
	bridge.completeReasoning = func(*runtimetypes.ReasoningBlock) bool { return false }
	bridge.renderResponse = func(string) {}
	bridge.writePrompt = func() {}
}
