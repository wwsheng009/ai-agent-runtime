package commands

import (
	"fmt"
	"os"
	"strings"

	runtimellm "github.com/wwsheng009/ai-agent-runtime/internal/llm"
)

const aicliRuntimeHTTPDebugBodyLimit = 32768
const httpDebugFlagHelp = "记录 HTTP 诊断；进程启动后 15 分钟内可采集脱敏 JSON（最多 32 KiB，仍可能含对话内容）"

// Freeze the destinations before the input loop can rotate the session.
// The startup goroutine must never read the live session or log a prompt.
func newCodexStartupReporter(session *ChatSession) runtimellm.HTTPDebugReporter {
	capture := session.runtimeHTTPCapture
	dir, log := currentRuntimeHTTPArtifactDir(session), currentDebugLogFile(session)
	if capture == nil || dir == "" {
		return nil
	}
	return func(event runtimellm.HTTPDebugEvent) {
		if event.Phase != "transport" || !event.TransportPrewarm {
			return
		}
		path, err := writeRuntimeHTTPArtifactInDir(capture, dir, event, false)
		if err != nil {
			aicliDiagf("[runtime HTTP artifact 写入失败] %v\n", err)
		}
		if path != "" && log != "" {
			if err := appendChatDebugInfo(log, formatRuntimeHTTPDebugEvent(event)); err != nil {
				aicliDiagf("[调试日志写入失败] %v\n", err)
			}
		}
	}
}

func newRuntimeHTTPDebugReporter(session *ChatSession) runtimellm.HTTPDebugReporter {
	if session == nil {
		return nil
	}
	return func(event runtimellm.HTTPDebugEvent) {
		transport := event.Phase == "transport"
		if transport {
			// A rejected upgrade is not the final request error: the HTTP
			// fallback can still succeed. Keep it out of the response snapshot.
			event.Provider = firstNonEmptyChatValue(event.Provider, session.EffectiveProvider, session.ProviderName)
		} else {
			event.RequestMetadata = withRuntimeHTTPRouteMetadata(event.RequestMetadata, session)
			if session.runtimeHTTPCapture != nil {
				session.runtimeHTTPCapture.SetArtifactDir(currentRuntimeHTTPArtifactDir(session))
				session.runtimeHTTPCapture.Record(event)
			}
		}
		if _, err := writeRuntimeHTTPArtifact(session, event); err != nil {
			fmt.Fprintf(os.Stderr, "[runtime HTTP artifact 写入失败] %v\n", err)
		}
		if (transport || session.HTTPDebug) && session.Logger != nil && session.Logger.logDir != "" {
			if err := session.Logger.WriteDebugInfo(session.Logger.logDir, formatRuntimeHTTPDebugEvent(event)); err != nil {
				fmt.Fprintf(os.Stderr, "[调试日志写入失败] %v\n", err)
			}
		}
	}
}

// The debug text and failure snapshot are never a second body sink, even
// during an explicit JSON capture window.
func httpDiagnosticEvent(event runtimellm.HTTPDebugEvent) runtimellm.HTTPDebugEvent {
	event.RequestBodyBytes = firstNonZero(event.RequestBodyBytes, len(event.RequestBodyRaw), len(event.RequestBody))
	event.ResponseBodyBytes = firstNonZero(event.ResponseBodyBytes, len(event.ResponseBodyRaw), len(event.ResponseBodyPreview))
	event.RequestBody, event.ResponseBodyPreview, event.URL = "", "", ""
	event.RequestBodyRaw, event.ResponseBodyRaw, event.RequestMetadata = nil, nil, nil
	event.Source = httpDiagnosticToken(event.Source)
	event.Phase = httpDiagnosticToken(event.Phase)
	event.Transport = httpDiagnosticToken(event.Transport)
	event.TransportEvent = httpDiagnosticToken(event.TransportEvent)
	event.TransportFrameType = httpDiagnosticToken(event.TransportFrameType)
	event.TransportReason = httpDiagnosticToken(event.TransportReason)
	event.TransportEventName = httpDiagnosticToken(event.TransportEventName)
	if event.TransportQueue != nil {
		queue := *event.TransportQueue
		queue.Limit = httpDiagnosticToken(queue.Limit)
		event.TransportQueue = &queue
	}
	event.Method = httpDiagnosticToken(event.Method)
	event.Model = httpDiagnosticLabel(event.Model)
	event.Protocol = httpDiagnosticToken(event.Protocol)
	event.Provider = httpDiagnosticLabel(event.Provider)
	event.ProviderRequestID = httpDiagnosticLabel(event.ProviderRequestID)
	event.LogicalTurnID = httpDiagnosticLabel(event.LogicalTurnID)
	event.LLMRequestID = httpDiagnosticLabel(event.LLMRequestID)
	event.RetryAttemptID = httpDiagnosticLabel(event.RetryAttemptID)
	event.StreamID = httpDiagnosticLabel(event.StreamID)
	event.RetryReason = httpDiagnosticToken(event.RetryReason)
	event.ErrorCode = httpDiagnosticToken(event.ErrorCode)
	event.FailureStage = httpDiagnosticFailureStage(event.FailureStage)
	event.ProxyRoute = event.ProxyRoute.Safe()
	if event.Error != "" {
		event.Error = firstNonEmptyChatValue(event.ErrorCode, "request_failed")
	}
	return event
}

// withRuntimeHTTPRouteMetadata decorates each low-level attempt artifact with
// the route actually configured for this chat session. It deliberately keeps
// the data transport-neutral: adapters own provider request construction.
func withRuntimeHTTPRouteMetadata(metadata map[string]interface{}, session *ChatSession) map[string]interface{} {
	if session == nil {
		return metadata
	}
	cloned := make(map[string]interface{}, len(metadata)+1)
	for key, value := range metadata {
		cloned[key] = value
	}
	ctx := snapshotChatRuntimeContext(session)
	route := map[string]interface{}{
		"requested_provider":         strings.TrimSpace(firstNonEmptyChatValue(session.RequestedProvider, session.ProviderName)),
		"effective_provider":         strings.TrimSpace(firstNonEmptyChatValue(session.EffectiveProvider, session.ProviderName)),
		"requested_model":            strings.TrimSpace(firstNonEmptyChatValue(session.RequestedModel, session.Model)),
		"effective_model":            strings.TrimSpace(firstNonEmptyChatValue(session.EffectiveModel, session.Model)),
		"requested_reasoning_effort": strings.TrimSpace(firstNonEmptyChatValue(session.RequestedReasoningEffort, session.ReasoningEffort)),
		"effective_reasoning_effort": strings.TrimSpace(firstNonEmptyChatValue(session.EffectiveReasoningEffort, session.ReasoningEffort)),
		"requested_permission_mode":  strings.TrimSpace(firstNonEmptyChatValue(ctx.RequestedPermissionMode, string(ctx.PermissionMode))),
		"effective_permission_mode":  strings.TrimSpace(firstNonEmptyChatValue(ctx.EffectivePermissionMode, string(ctx.PermissionMode))),
		"fallback_used":              session.FallbackUsed,
		"fallback_reason":            strings.TrimSpace(session.FallbackReason),
	}
	if len(session.RouteWarnings) > 0 {
		route["route_warnings"] = append([]string(nil), session.RouteWarnings...)
	}
	cloned["route"] = route
	return cloned
}

func formatRuntimeHTTPDebugEvent(event runtimellm.HTTPDebugEvent) string {
	debug := runtimellm.HTTPDebugRequestDiagnostics(event.RequestMetadata)
	event = httpDiagnosticEvent(event)
	var lines []string

	meta := []string{}
	if value := strings.TrimSpace(event.Source); value != "" {
		meta = append(meta, "source="+value)
	}
	if value := strings.TrimSpace(event.Phase); value != "" {
		meta = append(meta, "phase="+value)
	}
	if value := strings.TrimSpace(event.Transport); value != "" {
		meta = append(meta, "transport="+value)
	}
	if value := strings.TrimSpace(event.TransportEvent); value != "" {
		meta = append(meta, "transport_event="+value)
	}
	if value := strings.TrimSpace(event.TransportEventName); value != "" {
		meta = append(meta, "transport_event_name="+value)
	}
	if value := strings.TrimSpace(event.Provider); value != "" {
		meta = append(meta, "provider="+value)
	}
	if value := strings.TrimSpace(event.Protocol); value != "" {
		meta = append(meta, "protocol="+value)
	}
	if value := strings.TrimSpace(event.Model); value != "" {
		meta = append(meta, "model="+value)
	}
	if attempt := formatRuntimeHTTPAttemptLabel(event); attempt != "" {
		meta = append(meta, "attempt="+attempt)
	}
	if event.FailureStage != "" {
		meta = append(meta, "failure_stage="+event.FailureStage)
	}
	if event.ProxyRoute != "" {
		meta = append(meta, "proxy_route="+string(event.ProxyRoute))
	}
	if event.Phase == "transport" {
		if event.TransportReason != "" {
			meta = append(meta, "transport_reason="+event.TransportReason)
		}
		if event.TransportEvent == "write_succeeded" {
			meta = append(meta, fmt.Sprintf("has_previous_id=%t", event.HasPreviousID))
		}
		if event.TransportPrewarm {
			meta = append(meta, "transport_prewarm=true")
		}
		// One searchable line per milestone even without --debug-http.
		// Never include request metadata or body previews in this path.
		if id := firstNonEmptyChatValue(event.ProviderRequestID, event.LLMRequestID, event.StreamID); id != "" {
			meta = append(meta, "request_id="+id)
		}
		if event.Method != "" {
			meta = append(meta, "method="+event.Method)
		}
		if event.ResponseStatusCode > 0 {
			meta = append(meta, fmt.Sprintf("response_status=%d", event.ResponseStatusCode))
		}
		if event.TransportFrameType != "" {
			meta = append(meta, "transport_frame_type="+event.TransportFrameType, fmt.Sprintf("transport_frame_bytes=%d", event.TransportFrameBytes))
		}
		if event.TransportFrameCount > 0 {
			meta = append(meta, fmt.Sprintf("transport_frame_count=%d transport_read_bytes=%d", event.TransportFrameCount, event.TransportReadBytes))
		}
		if q := event.TransportQueue; q != nil {
			meta = append(meta, fmt.Sprintf("queue_limit=%s queue_depth=%d queue_bytes=%d queue_pending_bytes=%d queue_wait_ms=%d",
				q.Limit, q.Depth, q.Bytes, q.PendingBytes, q.WaitMS))
		}
		if event.Error != "" {
			meta = append(meta, fmt.Sprintf("error=%q", event.Error))
		}
		meta = append(meta, fmt.Sprintf("transport_verified=%t", event.TransportVerified))
		return "[http-debug/runtime] " + strings.Join(meta, " ")
	}
	if len(meta) > 0 {
		lines = append(lines, "[http-debug/runtime] "+strings.Join(meta, " "))
	}

	if method := strings.TrimSpace(event.Method); method != "" {
		lines = append(lines, "[http-debug/runtime] method="+method)
	}

	if event.RequestBodyBytes > 0 {
		lines = append(lines, fmt.Sprintf("[http-debug/runtime] request_body_bytes=%d", event.RequestBodyBytes))
	}
	if len(debug) > 0 {
		if line := formatRuntimeHTTPFingerprintLine(debug); line != "" {
			lines = append(lines, "[http-debug/runtime] "+line)
		}
		if line := formatRuntimeHTTPShapeLine(debug); line != "" {
			lines = append(lines, "[http-debug/runtime] "+line)
		}
		if event.Phase == "request" && runtimeHTTPDebugString(debug, "prefix_reason") != "" {
			lines = append(lines, "[http-debug/runtime] "+formatRuntimeHTTPPrefixLine(event, debug))
		}
	}

	if event.ResponseStatusCode > 0 || event.ResponseBodyBytes > 0 || strings.TrimSpace(event.Error) != "" {
		line := fmt.Sprintf("[http-debug/runtime] response_status=%d response_body_bytes=%d", event.ResponseStatusCode, event.ResponseBodyBytes)
		if errText := strings.TrimSpace(event.Error); errText != "" {
			line += fmt.Sprintf(" error=%q", errText)
		}
		lines = append(lines, line)
	}
	if reason := strings.TrimSpace(event.RetryReason); reason != "" || event.RetryDelayMS > 0 {
		line := "[http-debug/runtime] retry"
		if reason != "" {
			line += " retry_reason=" + reason
		}
		if event.RetryDelayMS > 0 {
			line += fmt.Sprintf(" next_retry_delay_ms=%d", event.RetryDelayMS)
		}
		lines = append(lines, line)
	}

	if len(lines) == 0 {
		return "[http-debug/runtime] no details"
	}
	return strings.Join(lines, "\n")
}

func formatRuntimeHTTPAttemptLabel(event runtimellm.HTTPDebugEvent) string {
	if event.Attempt <= 0 {
		return ""
	}
	if event.MaxAttempts > 0 {
		return fmt.Sprintf("%d/%d", event.Attempt, event.MaxAttempts)
	}
	return fmt.Sprintf("%d", event.Attempt)
}

func formatRuntimeHTTPFingerprintLine(debug map[string]interface{}) string {
	parts := make([]string, 0, 7)
	for _, key := range []string{"request_sha256", "cache_surface_sha256", "input_sha256", "contents_sha256",
		"systemInstruction_sha256", "tools_sha256", "prompt_layout_sha256"} {
		if value := httpDiagnosticToken(runtimeHTTPDebugString(debug, key)); value != "" {
			parts = append(parts, key+"="+value)
		}
	}
	return strings.Join(parts, " ")
}

func formatRuntimeHTTPShapeLine(debug map[string]interface{}) string {
	parts := make([]string, 0, 5)
	for _, key := range []string{"message_count", "input_count", "contents_count", "tool_count", "instructions_length", "prompt_layout_length"} {
		if value := runtimeHTTPDebugInt(debug, key); value > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", key, value))
		}
	}
	return strings.Join(parts, " ")
}

// Keep the comparison searchable even when the metadata preview is truncated.
// Unlike shape counts, a zero match or a change at index zero is significant.
func formatRuntimeHTTPPrefixLine(event runtimellm.HTTPDebugEvent, debug map[string]any) string {
	parts := make([]string, 0, 7)
	if id := httpDiagnosticToken(event.LLMRequestID); id != "" {
		parts = append(parts, "llm_request_id="+id)
	}
	for _, key := range []string{"prefix_previous_request_id", "prefix_reason", "prefix_items", "previous_items",
		"prefix_first_changed_index", "prefix_first_changed_part"} {
		if value := httpDiagnosticToken(runtimeHTTPDebugString(debug, key)); value != "" {
			parts = append(parts, key+"="+value)
		}
	}
	return strings.Join(parts, " ")
}

func runtimeHTTPDebugString(values map[string]interface{}, key string) string {
	if len(values) == 0 {
		return ""
	}
	value, ok := values[key]
	if !ok || value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	default:
		return fmt.Sprint(typed)
	}
}

func runtimeHTTPDebugInt(values map[string]interface{}, key string) int {
	if len(values) == 0 {
		return 0
	}
	value, ok := values[key]
	if !ok || value == nil {
		return 0
	}
	switch typed := value.(type) {
	case int:
		return typed
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	default:
		return 0
	}
}
