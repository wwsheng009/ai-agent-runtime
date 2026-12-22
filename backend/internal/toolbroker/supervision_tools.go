package toolbroker

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// AgentResultReader is the host-side result read capability behind
// subagent_inspect_task. The mailbox and batch ledger are the only sources;
// the old supervision notification/lifecycle store is not part of this
// contract.
type AgentResultReader interface {
	// ReadAgentResult returns the bounded durable result of one child session
	// or batch task inside the caller's own scope. A missing durable record is
	// reported as source=none + no_result_recorded with an actionable
	// next_action, not as a hard tool error.
	ReadAgentResult(ctx context.Context, parentSessionID string, args ReadAgentResultArgs) (supervision.ReadResultPayload, error)
}

// ReadAgentResultArgs is the parsed input of subagent_inspect_task.
type ReadAgentResultArgs struct {
	// SessionID is the child session id, agent path, or a batch task id.
	// It may be empty when TaskID is set; the result reader resolves the
	// task-scoped read without exposing batch internals to the parent.
	SessionID string
	// TaskID optionally narrows the read to one durable batch task.
	TaskID string
	// Sections selects summary | findings | changes | artifacts | errors |
	// usage; empty means all sections. Comma-separated strings are accepted.
	Sections []string
	// Offset is the rune offset used to page a long summary; zero starts at the
	// beginning. Only meaningful together with Limit.
	Offset int
	// Limit caps the summary runes returned by this read; zero uses the
	// max_chars budget.
	Limit int
	// MaxChars bounds the serialized output; zero uses the default 4000.
	MaxChars int
}

// SubagentInspectTaskArgs is the parsed input of subagent_inspect_task.
type SubagentInspectTaskArgs struct {
	ReadAgentResultArgs
}

// supervisionToolDefinitions returns the mailbox-native result inspection
// tool. Lifecycle ledger, digest, acknowledge and descendant-control tools are
// intentionally absent: those are legacy control-plane surfaces.
func supervisionToolDefinitions() []types.ToolDefinition {
	return []types.ToolDefinition{{
		Name: ToolSubagentInspectTask,
		Description: "Inspect one subagent or durable task inside this session's own scope (read-only): returns the bounded durable result (source/status/findings/changes/artifacts/errors/usage/truncated) from the batch task capsule or the mailbox-v2 terminal report. " +
			"Do not pass a batch_id (batch_*): it identifies a group, not one task; pass target (child_session_id, agent path, or task id) or task_id instead. Either target or task_id is required. " +
			"Output is byte-bounded by max_chars (default 4000, clamped to 256..20000); the summary defaults to that same budget and pages with offset/limit, and truncated=true plus next_offset/next_action reports exactly how to read on instead of losing the tail. " +
			"A subject outside your scope, or a missing durable record, is reported as an observation (source=none + error_code=no_result_recorded + next_action), never as a tool failure; follow that next_action (subagent_wait) instead of retrying the same read.",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"target": map[string]interface{}{
					"type":        "string",
					"description": "Child session id, agent path, or batch task id. Do not pass a batch_id (batch_*): it identifies a group, not one task. Either target or task_id is required.",
				},
				"task_id": map[string]interface{}{
					"type":        "string",
					"description": "Batch task id from subagent_spawn_batch tasks[].task_id (not batch_id); narrows the read to that durable task record. task_id alone is accepted because the parent-facing identity is the task id.",
				},
				"sections": map[string]interface{}{
					"description": "Optional subset of summary | findings | changes | artifacts | errors | usage (default: all). Pass an array or a comma-separated string; an unknown section is rejected instead of widening the read.",
					"oneOf": []map[string]interface{}{
						{"type": "string"},
						{"type": "array", "items": map[string]interface{}{"type": "string"}},
					},
				},
				"offset": map[string]interface{}{
					"type":        "integer",
					"description": "Rune offset into the summary; use the previous next_offset to continue instead of re-reading the head.",
				},
				"limit": map[string]interface{}{
					"type":        "integer",
					"description": "Cap the summary runes returned by this read; zero uses the max_chars budget.",
				},
				"max_chars": map[string]interface{}{
					"type":        "integer",
					"description": "Output budget in characters (default 4000, clamped to 256..20000).",
				},
			},
			"anyOf": []map[string]interface{}{
				{"required": []string{"target"}},
				{"required": []string{"task_id"}},
			},
		},
	}}
}

func parseSubagentInspectTaskArgs(args map[string]interface{}) (SubagentInspectTaskArgs, error) {
	parsed := SubagentInspectTaskArgs{}
	readArgs := args
	target, err := resolveAgentTargetFields(ToolSubagentInspectTask, args, []string{"target", "id", "session_id", "child_session_id", "agent"})
	if err != nil {
		return parsed, err
	}
	if target != "" && supervisionArgValue(args, "id") != target {
		readArgs = make(map[string]interface{}, len(args)+1)
		for existingKey, existingValue := range args {
			readArgs[existingKey] = existingValue
		}
		readArgs["id"] = target
	}
	read, err := parseReadAgentResultArgs(readArgs)
	if err != nil {
		return parsed, err
	}
	parsed.ReadAgentResultArgs = read
	return parsed, nil
}

func parseReadAgentResultArgs(args map[string]interface{}) (ReadAgentResultArgs, error) {
	parsed := ReadAgentResultArgs{
		SessionID: supervisionArgValue(args, "id"),
		TaskID:    supervisionArgValue(args, "task_id"),
	}
	if parsed.SessionID == "" && parsed.TaskID == "" {
		return parsed, fmt.Errorf("id or task_id is required")
	}
	sections, err := readResultSectionsArg(args)
	if err != nil {
		return parsed, err
	}
	parsed.Sections = sections
	if value, ok, err := brokerToolArgInt(ToolSubagentInspectTask, args, "offset"); err != nil {
		return parsed, err
	} else if ok && value > 0 {
		parsed.Offset = value
	}
	if value, ok, err := brokerToolArgInt(ToolSubagentInspectTask, args, "limit"); err != nil {
		return parsed, err
	} else if ok && value > 0 {
		parsed.Limit = value
	}
	if value, ok, err := brokerToolArgInt(ToolSubagentInspectTask, args, "max_chars"); err != nil {
		return parsed, err
	} else if ok && value > 0 {
		parsed.MaxChars = value
	}
	return parsed, nil
}

func readResultSectionsArg(args map[string]interface{}) ([]string, error) {
	raw, ok := args["sections"]
	if !ok || raw == nil {
		return nil, nil
	}
	values := make([]string, 0, 6)
	switch typed := raw.(type) {
	case string:
		values = appendReadResultSectionValues(values, typed)
	case []string:
		for _, item := range typed {
			values = appendReadResultSectionValues(values, item)
		}
	case []interface{}:
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("sections must be a list of strings")
			}
			values = appendReadResultSectionValues(values, text)
		}
	default:
		return nil, fmt.Errorf("sections must be a list of strings")
	}
	return supervision.NormalizeReadResultSections(values)
}

// appendReadResultSectionValues accepts both the natural array form and the
// comma-separated string form models commonly emit. Splitting here keeps the
// section vocabulary validation in NormalizeReadResultSections.
func appendReadResultSectionValues(values []string, raw string) []string {
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			values = append(values, part)
		}
	}
	return values
}

// executeSupervisionTool handles the only remaining supervision-adjacent
// model tool: a mailbox/batch result read. No lifecycle digest, notification
// decision or descendant mutation is reachable from this dispatcher.
func (b *Broker) executeSupervisionTool(ctx context.Context, toolName, sessionID string, args map[string]interface{}) (interface{}, map[string]interface{}, error) {
	if b == nil || b.Supervision == nil {
		return nil, nil, fmt.Errorf("subagent result reader is not configured")
	}
	switch normalizeToolName(toolName) {
	case ToolSubagentInspectTask:
		request, err := parseSubagentInspectTaskArgs(args)
		if err != nil {
			return nil, nil, err
		}
		read, err := b.Supervision.ReadAgentResult(ctx, sessionID, request.ReadAgentResultArgs)
		if err != nil {
			return nil, nil, err
		}
		payload := subagentInspectTaskPayload(read)
		return payload, attachCacheSafeSummary(payload, subagentInspectTaskSummary(read)), nil
	default:
		return nil, nil, fmt.Errorf("unsupported supervision tool %q", toolName)
	}
}

func subagentInspectTaskPayload(payload supervision.ReadResultPayload) map[string]interface{} {
	out := map[string]interface{}{
		"result": payload,
	}
	if action := strings.TrimSpace(payload.NextAction); action != "" {
		out["next_action"] = action
	}
	return out
}

func subagentInspectTaskSummary(read supervision.ReadResultPayload) string {
	return "inspect task: " + readAgentResultSummary(read)
}

func readAgentResultSummary(payload supervision.ReadResultPayload) string {
	if payload.Source == supervision.ResultSourceNone {
		summary := "no durable result recorded"
		if payload.ErrorCode != "" {
			summary += " (" + payload.ErrorCode + ")"
		}
		if payload.NextAction != "" {
			summary += "; " + payload.NextAction
		}
		return summary
	}
	parts := []string{fmt.Sprintf("result source=%s", payload.Source)}
	if payload.Status != "" {
		parts = append(parts, "status="+payload.Status)
	}
	counts := make([]string, 0, 4)
	for _, entry := range []struct {
		label string
		count int
	}{
		{"findings", len(payload.Findings)},
		{"changes", len(payload.Changes)},
		{"artifacts", len(payload.Artifacts)},
		{"errors", len(payload.Errors)},
	} {
		if entry.count > 0 {
			counts = append(counts, fmt.Sprintf("%s=%d", entry.label, entry.count))
		}
	}
	if len(counts) > 0 {
		parts = append(parts, strings.Join(counts, " "))
	}
	if payload.Truncated {
		parts = append(parts, "truncated=true")
	}
	return strings.Join(parts, "; ")
}

func supervisionArgValue(args map[string]interface{}, key string) string {
	if args == nil {
		return ""
	}
	if value, ok := args[key].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}
