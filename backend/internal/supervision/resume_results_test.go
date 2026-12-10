package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

type cohortAgentSessionResolver struct {
	terminal bool
	found    bool
}

func (r cohortAgentSessionResolver) AgentSessionExecution(_ context.Context, sessionID string) (subagentbatch.ExecutionRecord, bool, error) {
	if !r.found {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	status := subagentbatch.ExecutionRunning
	if r.terminal {
		status = subagentbatch.ExecutionSucceeded
	}
	return subagentbatch.ExecutionRecord{
		ExecutionID: sessionID, Kind: subagentbatch.ExecutionKindAgentSession, Status: status,
	}, true, nil
}

func materializeFixture(t *testing.T) (context.Context, subagentbatch.BatchStore, *ResumeContext, subagentbatch.ObligationResolvers) {
	t.Helper()
	ctx := context.Background()
	batches := newAdmissionBatchStore(t, "materialize-results")
	record := &subagentbatch.TurnSuspension{
		TurnID:        "turn-mat",
		EpisodeID:     "ep-mat",
		SessionID:     "sess-mat",
		RootScopeID:   "sess-mat",
		ObligationIDs: []string{"agent_session:c1", "agent_session:c2"},
		ParkedAt:      time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
	}
	require.NoError(t, batches.ParkTurnSuspension(ctx, record))
	stored, found, err := batches.GetTurnSuspension(ctx, "sess-mat", "turn-mat")
	require.NoError(t, err)
	require.True(t, found)
	resume := &ResumeContext{
		TurnID:             "turn-mat",
		ParentSessionID:    "sess-mat",
		RootScopeID:        "sess-mat",
		EpisodeID:          "ep-mat",
		SettlementIdentity: stored.SettlementIdentity(),
		ParkedAt:           stored.ParkedAt,
		Epoch:              stored.Epoch,
		TotalCount:         2,
		Terminal:           true,
		Obligations: []ObligationRef{
			{ID: "agent_session:c1", Kind: "agent_session", Terminal: true},
			{ID: "agent_session:c2", Kind: "agent_session", Terminal: true},
		},
	}
	resolvers := subagentbatch.ObligationResolvers{
		AgentSessions: cohortAgentSessionResolver{terminal: true, found: true},
	}
	return ctx, batches, resume, resolvers
}

func TestMaterializeAgentSessionResumeResults(t *testing.T) {
	ctx, batches, resume, resolvers := materializeFixture(t)
	reader := func(context.Context, []string) ([]AgentSessionResumeResult, bool) {
		return []AgentSessionResumeResult{
			{SessionID: "c1", Status: "completed"},
			{SessionID: "c2", Status: "completed"},
		}, true
	}
	results, ok := MaterializeAgentSessionResumeResults(ctx, batches, resolvers, "sess-mat", resume, reader)
	require.True(t, ok)
	require.Len(t, results, 2)

	t.Run("episode mismatch", func(t *testing.T) {
		stale := *resume
		stale.EpisodeID = "ep-other"
		_, ok := MaterializeAgentSessionResumeResults(ctx, batches, resolvers, "sess-mat", &stale, reader)
		require.False(t, ok)
	})

	t.Run("non-terminal child", func(t *testing.T) {
		pending := subagentbatch.ObligationResolvers{
			AgentSessions: cohortAgentSessionResolver{terminal: false, found: true},
		}
		_, ok := MaterializeAgentSessionResumeResults(ctx, batches, pending, "sess-mat", resume, reader)
		require.False(t, ok)
	})

	t.Run("missing child result", func(t *testing.T) {
		partial := func(context.Context, []string) ([]AgentSessionResumeResult, bool) {
			return []AgentSessionResumeResult{{SessionID: "c1", Status: "completed"}}, true
		}
		_, ok := MaterializeAgentSessionResumeResults(ctx, batches, resolvers, "sess-mat", resume, partial)
		require.False(t, ok)
	})

	t.Run("unexpected child result", func(t *testing.T) {
		extra := func(context.Context, []string) ([]AgentSessionResumeResult, bool) {
			return []AgentSessionResumeResult{
				{SessionID: "c1", Status: "completed"},
				{SessionID: "c3", Status: "completed"},
			}, true
		}
		_, ok := MaterializeAgentSessionResumeResults(ctx, batches, resolvers, "sess-mat", resume, extra)
		require.False(t, ok)
	})
}
