package supervision

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResumeRequiresResultsReceipt(t *testing.T) {
	valid := func() *ResumeContext {
		return promptTestResume([]ObligationRef{{ID: "batch-1", Kind: "batch", Terminal: true, State: ObligationStateCompleted}})
	}
	tests := []struct {
		name   string
		mutate func(*ResumeContext)
		ready  bool
		want   bool
	}{
		{name: "complete materialized settlement", ready: true, want: true},
		{name: "terminal rollup without results", ready: false},
		{name: "missing identity", ready: true, mutate: func(rc *ResumeContext) { rc.SettlementIdentity = "" }},
		{name: "nonterminal", ready: true, mutate: func(rc *ResumeContext) { rc.Terminal = false }},
		{name: "partial progress", ready: true, mutate: func(rc *ResumeContext) { rc.Partial = true }},
		{name: "pending obligations", ready: true, mutate: func(rc *ResumeContext) { rc.PendingCount = 1 }},
		{name: "incomplete cohort", ready: true, mutate: func(rc *ResumeContext) { rc.TotalCount++ }},
		{name: "truncated ledger", ready: true, mutate: func(rc *ResumeContext) { rc.Truncated = true }},
		{name: "source error", ready: true, mutate: func(rc *ResumeContext) { rc.SourceError = "read failed" }},
		{name: "missing child payload", ready: true, mutate: func(rc *ResumeContext) {
			rc.Obligations[0] = ObligationRef{ID: "agent_session:c1", Kind: "agent_session", Terminal: true}
		}},
	}
	require.False(t, ResumeRequiresResultsReceipt(nil, true))
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rc := valid()
			if tc.mutate != nil {
				tc.mutate(rc)
			}
			require.Equal(t, tc.want, ResumeRequiresResultsReceipt(rc, tc.ready))
		})
	}
}

func TestCaptureResumeResultsReceiptImmutable(t *testing.T) {
	rc := promptTestResume([]ObligationRef{{ID: "agent_session:c1", Kind: "agent_session", Terminal: true, State: ObligationStateCompleted}})
	_, ready := BuildAgentSessionResumePrompt(context.Background(), "sess-prompt", rc,
		func(context.Context, string, *ResumeContext) ([]AgentSessionResumeResult, bool) {
			return []AgentSessionResumeResult{{SessionID: "c1", Status: "completed", Summary: "verified result"}}, true
		})
	require.True(t, ready)
	require.Nil(t, CaptureResumeResultsReceipt("other-parent", rc, ready))
	require.Nil(t, CaptureResumeResultsReceipt("sess-prompt", rc, false))
	receipt := CaptureResumeResultsReceipt("sess-prompt", rc, ready)
	require.NotNil(t, receipt)
	rc.TurnID, rc.EpisodeID, rc.SettlementIdentity = "new-turn", "new-episode", "new-identity"
	sessionID, turnID, episodeID, settlementID := receipt.Identity()
	require.Equal(t, "sess-prompt", sessionID)
	require.Equal(t, "turn-prompt", turnID)
	require.Equal(t, "ep-prompt", episodeID)
	require.Equal(t, "turn-prompt:ep-prompt:1", settlementID)
}
