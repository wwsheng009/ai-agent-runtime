package llm

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/llm/adapter"
)

const (
	codexContinuationMaxBytes = 8 << 20
	codexHostSnapshotLimit    = 64 << 20
)

type CodexContinuationSnapshot struct {
	FullInput, ServerOutputItems, Properties []byte
	ResponseID                               string
	Route                                    RouteIdentity
	Epoch                                    int
	Generation                               uint64
	Bytes                                    int
	inputs, outputs                          int
}

func codexContinuationProperties(payload map[string]any) []byte {
	properties := make(map[string]any, len(payload))
	for key, value := range payload {
		switch key {
		case "input":
			continue
		case "client_metadata", "stream_options":
			fields, ok := value.(map[string]any)
			if !ok {
				return nil
			}
			for field := range fields {
				if key == "stream_options" {
					if field != "include_usage" && field != "include_obfuscation" {
						return nil
					}
					continue
				}
				switch field {
				case "thread_id", "session_id", "turn_id", "root_turn_id", "parent_turn_id", "originator", "x-codex-window-id", "x-codex-turn-metadata", "x-codex-parent-thread-id", "x-openai-subagent":
				default:
					return nil
				}
			}
		case "model", "instructions", "tools", "tool_choice", "parallel_tool_calls", "reasoning", "store", "stream", "include", "service_tier", "prompt_cache_key", "prompt_cache_options", "prompt_cache_retention", "text", "max_output_tokens", "access_programs", "request_country":
			properties[key] = value
		default:
			return nil
		}
	}
	encoded, _ := json.Marshal(properties)
	return encoded
}

func buildCodexPrewarmBody(body []byte, fullIdentity, lite bool) ([]byte, bool) {
	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if decoder.Decode(&payload) != nil || payload == nil {
		return nil, false
	}
	if codexContinuationProperties(payload) == nil {
		return nil, false
	}
	prewarm := make(map[string]any, len(payload))
	for key, value := range payload {
		switch key {
		case "input", "client_metadata", "stream_options", "instructions", "tools", "tool_choice", "text", "access_programs":
			// Never send workspace data, tool schemas or authorizations early.
			// Derive the warm snapshot from this filtered frame, so a different
			// business request can reuse the socket but not the warm response ID.
			continue
		case "model", "parallel_tool_calls", "reasoning", "store", "stream", "include", "service_tier", "prompt_cache_key", "prompt_cache_options", "prompt_cache_retention", "max_output_tokens", "request_country":
			prewarm[key] = value
		default:
			return nil, false
		}
	}
	prewarm["input"] = []any{}
	prewarm["generate"] = false
	if lite {
		// Keep only safe scalar controls. A named choice or a structured
		// output schema must not leak into the speculative frame.
		if payload["tool_choice"] == "auto" {
			prewarm["tool_choice"] = "auto"
		}
		text, _ := payload["text"].(map[string]any)
		switch text["verbosity"] {
		case "low", "medium", "high":
			prewarm["text"] = map[string]any{"verbosity": text["verbosity"]}
		}
	}
	// Legacy and headers modes need only the marker, never identity fields
	// supplied by the request. Full identity can carry stable session data.
	metadata := map[string]any{"request_kind": "prewarm"}
	if fullIdentity {
		source, _ := payload["client_metadata"].(map[string]any)
		for _, key := range []string{"thread_id", "session_id", "originator", "x-codex-window-id", "x-openai-subagent"} {
			if value, ok := source[key].(string); ok {
				metadata[key] = value
			}
		}
	}
	prewarm["client_metadata"] = metadata
	encoded, err := json.Marshal(prewarm)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func buildCodexPrewarmSnapshot(body []byte, route codexWebSocketRoute, shared *codexSharedConnection) *CodexContinuationSnapshot {
	if route.lease == nil || shared == nil || shared.host == nil || !route.config.IncrementalEnabled() {
		return nil
	}
	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if decoder.Decode(&payload) != nil || payload == nil {
		return nil
	}
	delete(payload, "generate")
	delete(payload, "type")
	if metadata, ok := payload["client_metadata"].(map[string]any); ok {
		delete(metadata, "request_kind")
	}
	properties := codexContinuationProperties(payload)
	if properties == nil {
		return nil
	}
	return &CodexContinuationSnapshot{
		FullInput:  []byte("[]"),
		Properties: properties,
		Route:      route.lease.key,
		Epoch:      route.epoch,
		Generation: shared.generation,
		Bytes:      len(properties) + 2,
		inputs:     0,
	}
}

func (route *codexWebSocketRoute) prepareContinuation(shared *codexSharedConnection, payload map[string]any) *CodexContinuationSnapshot {
	route.continuationReason = "disabled"
	if !route.reuse || route.lease == nil || !route.config.IncrementalEnabled() {
		return nil
	}
	route.continuationReason = "unsupported_input"
	input, ok := payload["input"].([]any)
	if !ok {
		return nil
	}
	comparable := make([]map[string]any, len(input))
	for i, item := range input {
		record, ok := item.(map[string]any)
		if !ok {
			return nil
		}
		comparable[i] = adapter.CodexContinuationItem(record)
	}
	properties := codexContinuationProperties(payload)
	if properties == nil {
		route.continuationReason = "unsupported_properties"
		return nil
	}
	full, err := json.Marshal(comparable)
	if err != nil || len(full)+len(properties) > codexContinuationMaxBytes {
		route.continuationReason = "snapshot_limit"
		return nil
	}
	next := &CodexContinuationSnapshot{FullInput: full, Properties: properties, inputs: len(input), Epoch: route.epoch, Route: route.lease.key, Generation: shared.generation, Bytes: len(properties) + len(full)}
	shared.host.mu.Lock()
	base := shared.snapshot
	shared.host.mu.Unlock()
	switch {
	case base == nil || base.ResponseID == "" || base.FullInput == nil || base.ServerOutputItems == nil:
		route.continuationReason = "no_baseline"
		return next
	case base.Route != next.Route || base.Generation != next.Generation || base.Epoch != next.Epoch:
		route.continuationReason = "window_changed"
		return next
	case !bytes.Equal(properties, base.Properties):
		route.continuationReason = "properties_changed"
		return next
	}
	end := base.inputs + base.outputs
	if base.inputs < 0 || base.outputs < 0 || end < base.inputs || end > len(input) {
		route.continuationReason = "input_shortened"
		return next
	}
	// All three arrays contain canonical JSON objects. Compare their encoded
	// contents directly instead of serializing a long history a second time.
	rest, ok := cutContinuationItems(full[1:], base.FullInput)
	if !ok {
		route.continuationReason = "input_changed"
		return next
	}
	if _, ok := cutContinuationItems(rest, base.ServerOutputItems); !ok {
		route.continuationReason = "output_changed"
		return next
	}
	route.continuationReason = "incremental"
	payload["previous_response_id"] = base.ResponseID
	payload["input"] = input[end:]
	return next
}

func cutContinuationItems(rest, array []byte) ([]byte, bool) {
	if len(array) < 2 || array[0] != '[' || array[len(array)-1] != ']' {
		return nil, false
	}
	if len(array) == 2 {
		return rest, true
	}
	tail, ok := bytes.CutPrefix(rest, array[1:len(array)-1])
	if !ok || len(tail) == 0 {
		return nil, false
	}
	if tail[0] == ',' {
		return tail[1:], true
	}
	return tail, tail[0] == ']'
}

func (shared *codexSharedConnection) replaceSnapshotLocked(next *CodexContinuationSnapshot) {
	if shared.snapshot != nil {
		shared.host.snapshotBytes -= shared.snapshot.Bytes
		shared.snapshot = nil
	}
	if next != nil && next.Bytes <= codexContinuationMaxBytes && shared.host.snapshotBytes+next.Bytes <= codexHostSnapshotLimit {
		shared.snapshot = next
		shared.host.snapshotBytes += next.Bytes
	}
}

func (stream *codexWebSocketStream) commitContinuation() {
	shared, lease := stream.shared, stream.lease
	if lease == nil || stream.explicit && !stream.prewarm {
		return
	}
	next := stream.candidate
	if stream.prewarm && next != nil && next.outputs != 0 {
		next = nil
	}
	if next != nil && next.ServerOutputItems != nil && strings.TrimSpace(stream.responseID) != "" && stream.err == nil && !stream.drained {
		next.ResponseID = stream.responseID
		next.Bytes += len(next.ServerOutputItems) + len(next.ResponseID)
	} else {
		next = nil
	}
	lease.host.mu.Lock()
	defer lease.host.mu.Unlock()
	thread := lease.thread
	if shared.closed() || !lease.currentLocked() || thread.conn != shared || thread.generation != shared.generation || stream.ctx.Err() != nil {
		next = nil
	}
	shared.replaceSnapshotLocked(next)
}
