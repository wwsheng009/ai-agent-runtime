package commands

import (
	"encoding/json"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentconfig"
)

type policyPatch[T any] struct {
	present bool
	value   *T
}

func (p *policyPatch[T]) UnmarshalJSON(b []byte) error {
	p.present = true
	return json.Unmarshal(b, &p.value)
}
func (p policyPatch[T]) set(dst **T) {
	if p.present {
		*dst = p.value
	}
}

type webRequirementsUpdate struct {
	Users   policyPatch[int]  `json:"min_user_interactions,omitzero"`
	History policyPatch[int]  `json:"min_history_assistant_messages,omitzero"`
	System  policyPatch[bool] `json:"require_system_instruction,omitzero"`
	Tools   policyPatch[bool] `json:"require_valid_tool_definition,omitzero"`
	Pairs   policyPatch[int]  `json:"min_paired_tool_calls,omitzero"`
}
type webSessionPolicyUpdate struct {
	Messages     policyPatch[int]                   `json:"auto_compact_message_limit,omitzero"`
	Turns        policyPatch[int]                   `json:"auto_compact_assistant_turn_limit,omitzero"`
	TurnReserve  policyPatch[int]                   `json:"auto_compact_assistant_turn_reserve,omitzero"`
	Calls        policyPatch[int]                   `json:"auto_compact_call_limit,omitzero"`
	CallReserve  policyPatch[int]                   `json:"auto_compact_call_reserve,omitzero"`
	Requirements policyPatch[webRequirementsUpdate] `json:"session_requirements,omitzero"`
}

func (u webSessionPolicyUpdate) apply(s *agentconfig.SessionPolicy) {
	u.Messages.set(&s.AutoCompactMessageLimit)
	u.Turns.set(&s.AutoCompactAssistantTurnLimit)
	u.TurnReserve.set(&s.AutoCompactAssistantTurnReserve)
	u.Calls.set(&s.AutoCompactCallLimit)
	u.CallReserve.set(&s.AutoCompactCallReserve)
	if !u.Requirements.present {
		return
	}
	r := u.Requirements.value
	if r == nil {
		s.SessionRequirements = nil
		return
	}
	var v agentconfig.SessionRequirements
	if s.SessionRequirements != nil {
		v = *s.SessionRequirements
	}
	r.Users.set(&v.MinUserInteractions)
	r.History.set(&v.MinHistoryAssistantMessages)
	r.System.set(&v.RequireSystemInstruction)
	r.Tools.set(&v.RequireValidToolDefinition)
	r.Pairs.set(&v.MinPairedToolCalls)
	s.SessionRequirements = &v
	*s = s.Clone()
}
