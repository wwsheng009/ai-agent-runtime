package runtimeapi

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

func newAPIResultsReceiptFixture(t *testing.T) (*Handler, subagentbatch.BatchStore, *subagentbatch.TurnSuspension) {
	t.Helper()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{Path: filepath.Join(t.TempDir(), "receipts.sqlite")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	handler := NewHandler(nil, nil, nil)
	handler.SetSubagentBatchStore(store)
	ctx := context.Background()
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: "receipt-parent", TurnID: "receipt-turn", EpisodeID: "receipt-episode",
		RootScopeID: "receipt-parent", ObligationIDs: []string{"batch-a"}, ParkedAt: time.Now().UTC(),
	}))
	record, found, err := store.GetTurnSuspension(ctx, "receipt-parent", "receipt-turn")
	require.NoError(t, err)
	require.True(t, found)
	return handler, store, record
}

func TestAPIResultsReceiptRefusesNewSegmentInSameEpisode(t *testing.T) {
	handler, store, old := newAPIResultsReceiptFixture(t)
	ctx := context.Background()
	expanded := *old
	require.True(t, expanded.AppendObligation("batch-b"))
	require.NoError(t, store.ParkTurnSuspension(ctx, &expanded))
	matched, err := handler.markTurnResultsConsumed(ctx, old.SessionID, old.TurnID, old.EpisodeID, old.SettlementIdentity())
	require.NoError(t, err)
	require.False(t, matched)
	current, found, err := store.GetTurnSuspension(ctx, old.SessionID, old.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, old.EpisodeID, current.EpisodeID)
	require.False(t, current.ResultsConsumed)
	matched, err = handler.markTurnResultsConsumed(ctx, current.SessionID, current.TurnID, current.EpisodeID, current.SettlementIdentity())
	require.NoError(t, err)
	require.True(t, matched)
}

func TestAPIAcceptedResumeWithoutMaterializedResultsDoesNotConsume(t *testing.T) {
	handler, store, record := newAPIResultsReceiptFixture(t)
	ctx := context.Background()
	child := *record
	child.ObligationIDs = []string{subagentbatch.AgentSessionObligationID("missing-child")}
	require.NoError(t, store.ParkTurnSuspension(ctx, &child))
	current, found, err := store.GetTurnSuspension(ctx, child.SessionID, child.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	accepted := 0
	handler.supervisionWakeSubmit = func(context.Context, string, string) (bool, error) { accepted++; return true, nil }
	rc := &supervision.ResumeContext{
		ParentSessionID: current.SessionID, TurnID: current.TurnID, EpisodeID: current.EpisodeID,
		SettlementIdentity: current.SettlementIdentity(), ParkedAt: current.ParkedAt, Epoch: current.Epoch,
		Terminal: true, TotalCount: 1,
		Obligations: []supervision.ObligationRef{{ID: child.ObligationIDs[0], Kind: "agent_session", Terminal: true}},
	}
	err = handler.supervisionResumeDispatcher().DeliverResume(ctx, current.SessionID, current.RootScopeID, nil, nil, rc)
	require.NoError(t, err)
	require.Equal(t, 1, accepted, "a degraded resume can be accepted without claiming its missing results")
	after, found, err := store.GetTurnSuspension(ctx, current.SessionID, current.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, after.ResultsConsumed)
}
