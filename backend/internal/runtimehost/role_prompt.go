package runtimehost

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// RolePromptForSnapshot returns the role prompt captured at admission. It
// uses the same Definition/Binding projection as ordinary Agent Definitions.
func RolePromptForSnapshot(snapshot *agentdef.RoleSnapshot) string {
	if snapshot == nil {
		return ""
	}
	binding, err := snapshot.Binding()
	if err != nil || binding == nil {
		return strings.TrimSpace(snapshot.Spec.RolePrompt)
	}
	prompt := strings.TrimSpace(binding.PromptText)
	if prompt == "" {
		prompt = strings.TrimSpace(binding.Definition.Body)
	}
	if prompt == "" {
		prompt = strings.TrimSpace(binding.Definition.Description)
	}
	return prompt
}

// ComposeRolePrompt appends a captured role prompt to an existing system
// instruction without duplicating it. The role text is treated as user-visible
// role guidance; Runtime/session policy remains authoritative.
func ComposeRolePrompt(base, rolePrompt string) string {
	base = strings.TrimSpace(base)
	rolePrompt = strings.TrimSpace(rolePrompt)
	if rolePrompt == "" {
		return base
	}
	if base == "" {
		return rolePrompt
	}
	if strings.Contains(base, rolePrompt) {
		return base
	}
	return base + "\n\n" + rolePrompt
}

// MergeRolePromptIntoMessages appends the role prompt to the first system or
// developer instruction message, preserving existing role guidance and
// message ordering. A new system message is prepended when none exists.
func MergeRolePromptIntoMessages(messages []types.Message, rolePrompt string) []types.Message {
	rolePrompt = strings.TrimSpace(rolePrompt)
	if rolePrompt == "" {
		return messages
	}
	out := make([]types.Message, 0, len(messages)+1)
	merged := false
	for _, message := range messages {
		cloned := *message.Clone()
		if !merged && (strings.EqualFold(strings.TrimSpace(cloned.Role), "system") ||
			strings.EqualFold(strings.TrimSpace(cloned.Role), "developer")) {
			cloned.Content = ComposeRolePrompt(cloned.Content, rolePrompt)
			merged = true
		}
		out = append(out, cloned)
	}
	if merged {
		return out
	}
	return append([]types.Message{*types.NewSystemMessage(rolePrompt)}, out...)
}
