package adapter

import "strings"

// CodexRecovery records evidence from the same parser that emits text to the
// caller. The transport alone can't tell whether a failed snapshot contained
// a tool call, even if there were no deltas.
type CodexRecovery struct {
	// Inputs from the sampling owner, not provider-supplied replay state.
	Prefix string
	prior  map[string]codexRecordedCall
	// Outputs are reset at the beginning of each parse.
	Eligible    bool
	Partial     string
	FailedEvent string
	observed    map[string]codexRecordedCall
	active      map[int]string
}

// Reset starts another attempt without losing accepted text or execution evidence.
func (r *CodexRecovery) Reset() {
	*r = CodexRecovery{Prefix: r.Prefix, Partial: r.Prefix, prior: r.prior}
}

// Keep tool evidence until the sampling owner can compare it to the
// authorized history. A tool delta without a matching item blocks recovery.
func (r *CodexRecovery) acceptEvent(kind string, event map[string]any) bool {
	switch kind {
	case "response.created", "response.queued", "response.in_progress", "response.failed", "response.completed":
		response, ok := event["response"].(map[string]any)
		if !ok || event["output"] != nil || event["error"] != nil || hasMixedCodexOutput(response) {
			return false
		}
		if kind == "response.failed" {
			if !codexResampleFailure(event, response) {
				return false
			}
		} else if response["error"] != nil {
			return false
		}
		if raw := response["output"]; raw != nil {
			items, ok := raw.([]any)
			if !ok {
				return false
			}
			for _, item := range items {
				if !r.acceptItem(decodeMap(item), kind, -1) {
					return false
				}
			}
		}
		return true
	case "response.output_text.delta":
		_, ok := event["delta"].(string)
		return ok
	case "response.output_text.done":
		_, ok := event["text"].(string)
		return ok
	case "response.metadata", "codex.response.metadata", "codex.rate_limits", "response.usage.updated",
		"response.reasoning_summary_part.added", "response.reasoning_summary_part.done",
		"response.reasoning_summary_text.delta", "response.reasoning_summary_text.done",
		"response.reasoning_text.delta", "response.reasoning_text.done":
		return true
	case "response.content_part.added", "response.content_part.done":
		return decodeMap(event["part"])["type"] == "output_text"
	case "response.output_item.added", "response.output_item.done":
		return r.acceptItem(decodeMap(event["item"]), kind, getIntIndex(event))
	case "response.function_call_arguments.delta", "response.function_call_arguments.done",
		"response.custom_tool_call_input.delta", "response.custom_tool_call_input.done":
		id := r.active[getIntIndex(event)]
		return id != "" && (event["call_id"] == nil || event["call_id"] == id)
	default:
		return false
	}
}

func codexResampleFailure(event, response map[string]any) bool {
	failure := decodeMap(response["error"])
	if failure["code"] != "server_error" || (failure["type"] != nil && failure["type"] != "server_error") {
		return false
	}
	if status := response["status"]; status != nil && status != "failed" {
		return false
	}
	// The ordinary error decoder takes the first status for diagnostics.
	// Retrying requires agreement; an outer 5xx must not hide an inner 4xx.
	status := codexErrorStatus(event)
	for _, envelope := range []map[string]any{event, response, failure} {
		for _, field := range []string{"status_code", "http_status", "status", "code"} {
			if code := codexHTTPStatusValue(envelope[field]); code != 0 && code != status {
				return false
			}
		}
	}
	return true
}

// Some gateways mix Chat Completions fields into Responses snapshots.
// Ignoring a field during parsing does not make it safe to resample.
func hasMixedCodexOutput(item map[string]any) bool {
	return item["tool_calls"] != nil || item["function_call"] != nil || item["refusal"] != nil
}

func (r *CodexRecovery) acceptItem(item map[string]any, event string, index int) bool {
	if hasMixedCodexOutput(item) {
		return false
	}
	switch item["type"] {
	case "function_call", "custom_tool_call":
		return r.observeCall(item, event, index)
	case "reasoning":
		return true
	case "message":
		if role := item["role"]; role != nil && role != "assistant" {
			return false
		}
		parts, ok := item["content"].([]any)
		if !ok && item["content"] != nil {
			return false
		}
		for _, raw := range parts {
			part, ok := raw.(map[string]any)
			if !ok || part["type"] != "output_text" {
				return false
			}
		}
		return true
	}
	return false
}

func (r *CodexRecovery) capture(state *CodexStreamState) {
	if len(state.ToolCalls) != len(r.observed) || state.Refusal.Len() != 0 || len(state.SafetyItems) != 0 {
		return
	}
	for _, call := range state.ToolCalls {
		if recorded, ok := r.observed[call.CallID]; !ok || !recorded.done || recorded.name != call.Name {
			return
		}
	}
	text := r.Prefix + strings.TrimPrefix(state.Content.String(), r.Prefix)
	if strings.Contains(strings.ToLower(text), "<tool_call") {
		return
	}
	r.Eligible, r.Partial = true, text
}

// Suppress one exact echo at the beginning of the new answer, even across
// delta boundaries. A mismatch releases the held bytes unchanged. Do not
// guess at suffix overlaps: repeated words and indentation can be intentional.
func (r *CodexRecovery) filterText(callbacks *StreamCallbacks) func() {
	prefix, emit := r.Prefix, callbacks.OnText
	matched := 0
	flush := func() {
		if matched > 0 && matched < len(prefix) {
			emit(prefix[:matched])
		}
		matched = len(prefix)
	}
	callbacks.OnText = func(delta string) {
		rest := prefix[matched:]
		if strings.HasPrefix(rest, delta) {
			matched += len(delta)
			return
		}
		if strings.HasPrefix(delta, rest) {
			delta = delta[len(rest):]
			matched = len(prefix)
		} else {
			flush()
		}
		emit(delta)
	}
	return flush
}

func (r *CodexRecovery) finish(result map[string]any) error {
	calls, _ := result["tool_calls"].([]map[string]any)
	if r.prior != nil && r.repeatedCall(calls) {
		return &codexResponseError{kind: "codex response invalid", code: "duplicate_tool_call", message: "resampled response repeated a tool call"}
	}
	text, _ := result["content"].(string)
	if r.Prefix == "" || strings.HasPrefix(text, r.Prefix) || (strings.TrimSpace(text) == "" && len(calls) == 0) {
		return nil // An empty attempt must still fail normal validation.
	}
	result["content"] = r.Prefix + text
	// The next turn replays output items in preference to content. Keep the
	// successful items (including opaque tool/reasoning pairs) intact and
	// prepend only plain text, never a failed item's ID or encrypted fields.
	items, _ := result[codexResponseOutputItemsKey].([]map[string]any)
	if len(items) != 0 {
		prior := buildCodexAssistantMessageItem(r.Prefix)
		result[codexResponseOutputItemsKey] = append([]map[string]any{prior}, items...)
	}
	return nil
}
