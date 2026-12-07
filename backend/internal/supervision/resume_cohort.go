package supervision

import (
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// SettlementIdentityComplete reports whether this resume carries the exact
// durable park identity a results-consumption receipt must be fenced to. A
// missing field is never upgraded from the current parked row: that would let an
// old receipt consume a newer episode.
func (rc *ResumeContext) SettlementIdentityComplete(parentSessionID string) bool {
	if rc == nil {
		return false
	}
	return strings.TrimSpace(parentSessionID) != "" &&
		strings.TrimSpace(parentSessionID) == strings.TrimSpace(rc.ParentSessionID) &&
		strings.TrimSpace(rc.TurnID) != "" &&
		strings.TrimSpace(rc.EpisodeID) != "" &&
		strings.TrimSpace(rc.SettlementIdentity) != "" &&
		!rc.ParkedAt.IsZero() &&
		rc.SettlementEpoch >= 0
}

// PromptCohortRepresented reports whether every resume obligation row is
// terminal and belongs to a kind whose result payload this prompt can carry
// inline. Batch rollups are already in ResumeContext.Text; agent_session rows
// are attached as a result packet. Team/background-job payloads have their own
// readers and must not be silently acknowledged by a child-session packet.
func (rc *ResumeContext) PromptCohortRepresented() bool {
	if rc == nil || len(rc.Obligations) == 0 {
		return false
	}
	for _, obligation := range rc.Obligations {
		if !obligation.Terminal {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(obligation.Kind)) {
		case "batch", "agent_session":
		default:
			return false
		}
	}
	return true
}

// ValidateAgentSessionResumeCohort checks that the resume projection and the
// durable suspension describe the same full child-session cohort. It returns
// the record's child ids in record order. Any mismatch is stale or incomplete
// data and must not close the result-consumption gate.
func ValidateAgentSessionResumeCohort(record *subagentbatch.TurnSuspension, resume *ResumeContext) ([]string, bool) {
	if record == nil || resume == nil {
		return nil, false
	}
	recordChildren := record.ObligationAgentSessionIDs()
	if len(recordChildren) == 0 || len(recordChildren) > maxAgentSessionResumeResults {
		return nil, false
	}
	expected := make(map[string]struct{}, len(recordChildren))
	children := make([]string, 0, len(recordChildren))
	for _, childID := range recordChildren {
		childID = strings.TrimSpace(childID)
		if childID == "" {
			return nil, false
		}
		if _, duplicate := expected[childID]; duplicate {
			return nil, false
		}
		expected[childID] = struct{}{}
		children = append(children, childID)
	}
	for _, obligation := range resume.Obligations {
		if !strings.EqualFold(strings.TrimSpace(obligation.Kind), "agent_session") {
			continue
		}
		childID := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(obligation.ID), subagentbatch.AgentSessionObligationPrefix))
		if childID == "" || !obligation.Terminal {
			return nil, false
		}
		if _, found := expected[childID]; !found {
			return nil, false
		}
		delete(expected, childID)
	}
	if len(expected) != 0 {
		return nil, false
	}
	return children, true
}
