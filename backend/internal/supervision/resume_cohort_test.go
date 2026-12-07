package supervision

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func cohortTestResume() *ResumeContext {
	parkedAt := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	return &ResumeContext{
		TurnID:             "turn-cohort",
		ParentSessionID:    "sess-cohort",
		RootScopeID:        "sess-cohort",
		EpisodeID:          "ep-cohort",
		SettlementIdentity: "sess-cohort|turn-cohort|ep-cohort|1",
		ParkedAt:           parkedAt,
		Epoch:              0,
		TotalCount:         2,
		Terminal:           true,
		Obligations: []ObligationRef{
			{ID: "agent_session:child-a", Kind: "agent_session", Terminal: true, State: ObligationStateCompleted},
			{ID: "agent_session:child-b", Kind: "agent_session", Terminal: true, State: ObligationStateCompleted},
		},
	}
}

func cohortTestRecord() *subagentbatch.TurnSuspension {
	return &subagentbatch.TurnSuspension{
		TurnID:        "turn-cohort",
		EpisodeID:     "ep-cohort",
		SessionID:     "sess-cohort",
		RootScopeID:   "sess-cohort",
		ParkedAt:      time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC),
		ObligationIDs: []string{"agent_session:child-a", "agent_session:child-b"},
	}
}

func TestResumeSettlementIdentityComplete(t *testing.T) {
	resume := cohortTestResume()
	require.True(t, resume.SettlementIdentityComplete("sess-cohort"))
	require.False(t, resume.SettlementIdentityComplete("sess-other"))
	require.False(t, resume.SettlementIdentityComplete(""))

	resume.SettlementIdentity = ""
	require.False(t, resume.SettlementIdentityComplete("sess-cohort"))
}

func TestResumePromptCohortRepresented(t *testing.T) {
	resume := cohortTestResume()
	require.True(t, resume.PromptCohortRepresented())

	resume.Obligations[0].Terminal = false
	require.False(t, resume.PromptCohortRepresented(), "a pending row must not be acknowledged by a result packet")

	resume = cohortTestResume()
	resume.Obligations = append(resume.Obligations, ObligationRef{ID: "team:t1", Kind: "team", Terminal: true})
	require.False(t, resume.PromptCohortRepresented(), "team payloads have their own reader")
}

func TestValidateAgentSessionResumeCohort(t *testing.T) {
	record := cohortTestRecord()
	resume := cohortTestResume()

	children, ok := ValidateAgentSessionResumeCohort(record, resume)
	require.True(t, ok)
	require.Equal(t, []string{"child-a", "child-b"}, children)

	t.Run("missing resume row", func(t *testing.T) {
		partial := cohortTestResume()
		partial.Obligations = partial.Obligations[:1]
		_, ok := ValidateAgentSessionResumeCohort(record, partial)
		require.False(t, ok)
	})

	t.Run("extra resume row", func(t *testing.T) {
		extra := cohortTestResume()
		extra.Obligations = append(extra.Obligations, ObligationRef{
			ID: "agent_session:child-c", Kind: "agent_session", Terminal: true,
		})
		_, ok := ValidateAgentSessionResumeCohort(record, extra)
		require.False(t, ok)
	})

	t.Run("non-terminal resume row", func(t *testing.T) {
		pending := cohortTestResume()
		pending.Obligations[1].Terminal = false
		_, ok := ValidateAgentSessionResumeCohort(record, pending)
		require.False(t, ok)
	})

	t.Run("no record children", func(t *testing.T) {
		empty := &subagentbatch.TurnSuspension{TurnID: "turn-cohort"}
		_, ok := ValidateAgentSessionResumeCohort(empty, resume)
		require.False(t, ok)
	})
}
