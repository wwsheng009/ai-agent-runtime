package toolbroker

import (
	"fmt"
	"strings"
)

// Argument kinds for the message tools that address an existing child session
// (subagent_send, subagent_followup, subagent_input).
//
// These tools read their keys with direct type assertions too. For subagent_input
// that is not harmless: `interrupt: "true"` (a string, as models often emit for
// boolean-looking flags) was dropped, so the call delivered a message that did
// not interrupt the child while the caller believed it had. A `target`/`id`
// given as a number was dropped as well, and the call then failed later with a
// less actionable "session" error instead of naming the offending argument.
//
// The message tools are not fail-closed on unknown keys, so this only checks the
// known keys and leaves other arguments alone.
var agentMessageToolStringKeys = map[string][]string{
	ToolSubagentSend:     {"id", "message", "session_id", "target"},
	ToolSubagentFollowup: {"id", "message", "session_id", "target"},
	ToolSubagentInput:    {"id", "message", "session_id", "target"},
}

func validateAgentMessageArgTypes(toolName string, args map[string]interface{}) error {
	for _, key := range agentMessageToolStringKeys[toolName] {
		value, exists := args[key]
		if !exists || value == nil {
			continue
		}
		if _, ok := value.(string); ok {
			continue
		}
		return fmt.Errorf("%s argument %q must be a %s, got %T (%v); omit it to use the runtime default",
			toolName, key, toolArgFieldString, value, value)
	}
	if toolName != ToolSubagentInput {
		return nil
	}
	if value, exists := args["interrupt"]; exists && value != nil {
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s argument %q must be a %s, got %T (%v); pass true to interrupt the child before delivering the prompt, or omit it",
				toolName, "interrupt", toolArgFieldBool, value, value)
		}
	}
	return nil
}

// resolveAgentMessageTargetArg picks one target reference from the documented
// aliases and rejects conflicting non-empty values instead of silently letting
// one field win. Repeating the same value across aliases stays accepted.
func resolveAgentMessageTargetArg(toolName string, args map[string]interface{}, allowTarget bool) (string, error) {
	keys := []string{"id", "session_id"}
	if allowTarget {
		keys = []string{"target", "id", "session_id"}
	}
	return resolveAgentTargetFields(toolName, args, keys)
}

// resolveAgentTargetFields is the shared alias resolver for tools that accept
// several spellings of one target. It rejects conflicting non-empty values
// instead of silently letting one field win; repeating the same value stays
// accepted. Keys are ordered from most specific to most generic so the error
// message names the exact conflicting pair.
func resolveAgentTargetFields(toolName string, args map[string]interface{}, keys []string) (string, error) {
	var (
		chosenKey   string
		chosenValue string
	)
	for _, key := range keys {
		raw, exists := args[key]
		if !exists || raw == nil {
			continue
		}
		value, ok := raw.(string)
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if chosenValue == "" {
			chosenKey, chosenValue = key, value
			continue
		}
		if value != chosenValue {
			return "", fmt.Errorf(
				"%s invalid arguments: conflicting target fields %q=%q and %q=%q; pass only one of %s",
				toolName, chosenKey, chosenValue, key, value, strings.Join(keys, ", "),
			)
		}
	}
	return chosenValue, nil
}
