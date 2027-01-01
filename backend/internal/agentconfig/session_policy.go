package agentconfig

import "fmt"

// SessionPolicy is local policy, not a remotely discoverable capability. Nil
// inherits; explicit zero and false survive model refreshes and YAML saves.
type SessionPolicy struct {
	AutoCompactMessageLimit         *int                 `yaml:"auto_compact_message_limit,omitempty" mapstructure:"auto_compact_message_limit" json:"auto_compact_message_limit,omitempty"`
	AutoCompactAssistantTurnLimit   *int                 `yaml:"auto_compact_assistant_turn_limit,omitempty" mapstructure:"auto_compact_assistant_turn_limit" json:"auto_compact_assistant_turn_limit,omitempty"`
	AutoCompactAssistantTurnReserve *int                 `yaml:"auto_compact_assistant_turn_reserve,omitempty" mapstructure:"auto_compact_assistant_turn_reserve" json:"auto_compact_assistant_turn_reserve,omitempty"`
	AutoCompactCallLimit            *int                 `yaml:"auto_compact_call_limit,omitempty" mapstructure:"auto_compact_call_limit" json:"auto_compact_call_limit,omitempty"`
	AutoCompactCallReserve          *int                 `yaml:"auto_compact_call_reserve,omitempty" mapstructure:"auto_compact_call_reserve" json:"auto_compact_call_reserve,omitempty"`
	SessionRequirements             *SessionRequirements `yaml:"session_requirements,omitempty" mapstructure:"session_requirements" json:"session_requirements,omitempty"`
}

type SessionRequirements struct {
	MinUserInteractions         *int  `yaml:"min_user_interactions,omitempty" mapstructure:"min_user_interactions" json:"min_user_interactions,omitempty"`
	MinHistoryAssistantMessages *int  `yaml:"min_history_assistant_messages,omitempty" mapstructure:"min_history_assistant_messages" json:"min_history_assistant_messages,omitempty"`
	RequireSystemInstruction    *bool `yaml:"require_system_instruction,omitempty" mapstructure:"require_system_instruction" json:"require_system_instruction,omitempty"`
	RequireValidToolDefinition  *bool `yaml:"require_valid_tool_definition,omitempty" mapstructure:"require_valid_tool_definition" json:"require_valid_tool_definition,omitempty"`
	MinPairedToolCalls          *int  `yaml:"min_paired_tool_calls,omitempty" mapstructure:"min_paired_tool_calls" json:"min_paired_tool_calls,omitempty"`
}

func policyValue[T any](a, b *T) *T {
	if a == nil {
		a = b
	}
	if a == nil {
		return nil
	}
	return new(*a)
}
func (s SessionPolicy) WithDefaults(d SessionPolicy) SessionPolicy {
	s.AutoCompactMessageLimit = policyValue(s.AutoCompactMessageLimit, d.AutoCompactMessageLimit)
	s.AutoCompactAssistantTurnLimit = policyValue(s.AutoCompactAssistantTurnLimit, d.AutoCompactAssistantTurnLimit)
	s.AutoCompactAssistantTurnReserve = policyValue(s.AutoCompactAssistantTurnReserve, d.AutoCompactAssistantTurnReserve)
	s.AutoCompactCallLimit = policyValue(s.AutoCompactCallLimit, d.AutoCompactCallLimit)
	s.AutoCompactCallReserve = policyValue(s.AutoCompactCallReserve, d.AutoCompactCallReserve)
	var a, b SessionRequirements
	if s.SessionRequirements != nil {
		a = *s.SessionRequirements
	}
	if d.SessionRequirements != nil {
		b = *d.SessionRequirements
	}
	a.MinUserInteractions = policyValue(a.MinUserInteractions, b.MinUserInteractions)
	a.MinHistoryAssistantMessages = policyValue(a.MinHistoryAssistantMessages, b.MinHistoryAssistantMessages)
	a.MinPairedToolCalls = policyValue(a.MinPairedToolCalls, b.MinPairedToolCalls)
	a.RequireSystemInstruction = policyValue(a.RequireSystemInstruction, b.RequireSystemInstruction)
	a.RequireValidToolDefinition = policyValue(a.RequireValidToolDefinition, b.RequireValidToolDefinition)
	if a != (SessionRequirements{}) {
		s.SessionRequirements = &a
	} else {
		s.SessionRequirements = nil
	}
	return s
}
func (s SessionPolicy) Clone() SessionPolicy { return s.WithDefaults(SessionPolicy{}) }
func PolicyInt(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}
func (s SessionPolicy) HasHardLimit() bool {
	return PolicyInt(s.AutoCompactAssistantTurnLimit) > 0 || PolicyInt(s.AutoCompactCallLimit) > 0
}

func (s SessionPolicy) Validate(strategy string) error {
	if PolicyInt(s.AutoCompactMessageLimit) < 0 {
		return fmt.Errorf("auto_compact_message_limit: expected nonnegative integer")
	}
	var history int
	if r := s.SessionRequirements; r != nil {
		history = PolicyInt(r.MinHistoryAssistantMessages)
		for key, v := range map[string]*int{"min_user_interactions": r.MinUserInteractions, "min_history_assistant_messages": r.MinHistoryAssistantMessages, "min_paired_tool_calls": r.MinPairedToolCalls} {
			if PolicyInt(v) < 0 {
				return fmt.Errorf("session_requirements.%s: expected nonnegative integer", key)
			}
		}
		if PolicyInt(r.MinPairedToolCalls) > 0 && history == 0 {
			history = 1
		}
	}
	for _, dim := range []struct {
		name           string
		limit, reserve int
	}{
		{"assistant_turn", PolicyInt(s.AutoCompactAssistantTurnLimit), PolicyInt(s.AutoCompactAssistantTurnReserve)},
		{"call", PolicyInt(s.AutoCompactCallLimit), PolicyInt(s.AutoCompactCallReserve)},
	} {
		if dim.limit < 0 {
			return fmt.Errorf("auto_compact_%s_limit: expected nonnegative integer", dim.name)
		}
		if dim.reserve < 0 || (dim.limit > 0 && dim.reserve >= dim.limit) {
			return fmt.Errorf("auto_compact_%s_reserve: expected 0 <= reserve < %d", dim.name, dim.limit)
		}
		// The last generation must itself enter a subsequent business request.
		if dim.limit > 0 && history >= dim.limit-dim.reserve {
			return fmt.Errorf("session_requirements: history or pairing requires another request before auto_compact_%s_limit minus reserve", dim.name)
		}
	}
	if s.HasHardLimit() && strategy != CompactSessionNew {
		return fmt.Errorf("compact_session_strategy: upstream limits require new_session")
	}
	return nil
}
