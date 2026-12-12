package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// leaseInterleaveStore simulates the audit's repark-between-join-and-lease
// interleaving without adding a hook to production code: the mutation runs
// immediately before the real TryLeaseTurn CAS.
type leaseInterleaveStore struct {
	subagentbatch.BatchStore
	beforeLease func()
}

func (s *leaseInterleaveStore) stateStore() subagentbatch.TurnStateStore {
	store, ok := s.BatchStore.(subagentbatch.TurnStateStore)
	if !ok {
		panic("test store must provide TurnStateStore")
	}
	return store
}

func (s *leaseInterleaveStore) GetTurn(ctx context.Context, sessionID, turnID string) (*subagentbatch.TurnSuspension, bool, error) {
	return s.stateStore().GetTurn(ctx, sessionID, turnID)
}

func (s *leaseInterleaveStore) ListParkedTurns(ctx context.Context, limit int) ([]*subagentbatch.TurnSuspension, error) {
	return s.stateStore().ListParkedTurns(ctx, limit)
}

func (s *leaseInterleaveStore) ListExpiredLeases(ctx context.Context, now time.Time, limit int) ([]*subagentbatch.TurnSuspension, error) {
	return s.stateStore().ListExpiredLeases(ctx, now, limit)
}

func (s *leaseInterleaveStore) TryLeaseTurn(
	ctx context.Context,
	sessionID, turnID, owner string,
	expectedVersion int64,
	now, until time.Time,
) (*subagentbatch.TurnSuspension, bool, error) {
	if s.beforeLease != nil {
		s.beforeLease()
	}
	return s.stateStore().TryLeaseTurn(ctx, sessionID, turnID, owner, expectedVersion, now, until)
}

func (s *leaseInterleaveStore) MarkTurnRunning(ctx context.Context, sessionID, turnID, owner string, now time.Time) (bool, error) {
	return s.stateStore().MarkTurnRunning(ctx, sessionID, turnID, owner, now)
}

func (s *leaseInterleaveStore) ReleaseTurnLease(ctx context.Context, sessionID, turnID, owner string, now time.Time) (bool, error) {
	return s.stateStore().ReleaseTurnLease(ctx, sessionID, turnID, owner, now)
}

func (s *leaseInterleaveStore) CompleteTurn(ctx context.Context, sessionID, turnID string, expectedEpoch int64, done bool, now time.Time) (subagentbatch.TurnCompletion, error) {
	return s.stateStore().CompleteTurn(ctx, sessionID, turnID, expectedEpoch, done, now)
}

func (s *leaseInterleaveStore) AppendObligation(ctx context.Context, sessionID, turnID, obligationID string, policy subagentbatch.FinalizationPolicy, expectedVersion int64) (bool, error) {
	return s.stateStore().AppendObligation(ctx, sessionID, turnID, obligationID, policy, expectedVersion)
}

func (s *leaseInterleaveStore) MarkResultsConsumed(ctx context.Context, sessionID, turnID string, expectedEpoch int64, now time.Time) (bool, error) {
	return s.stateStore().MarkResultsConsumed(ctx, sessionID, turnID, expectedEpoch, now)
}

func (s *leaseInterleaveStore) MarkPartialReportDelivered(ctx context.Context, sessionID, turnID string, expectedVersion int64, deltaIDs []string, now time.Time) (bool, error) {
	return s.stateStore().MarkPartialReportDelivered(ctx, sessionID, turnID, expectedVersion, deltaIDs, now)
}

func (s *leaseInterleaveStore) ListTurns(ctx context.Context, limit int) ([]subagentbatch.TurnStateView, error) {
	return s.stateStore().ListTurns(ctx, limit)
}

func (s *leaseInterleaveStore) GetTurnClaim(ctx context.Context, claimKey string) (*subagentbatch.TurnStateView, bool, error) {
	return s.stateStore().GetTurnClaim(ctx, claimKey)
}

func (s *leaseInterleaveStore) RenewTurnLease(ctx context.Context, sessionID, turnID, owner string, until time.Time) (bool, error) {
	return s.stateStore().RenewTurnLease(ctx, sessionID, turnID, owner, until)
}

func TestNudgeRejectsLeaseAfterReparkInterleave(t *testing.T) {
	ctx := context.Background()
	base, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		DSN: "file:lease-interleave?mode=memory&cache=shared",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = base.Close() })

	const sessionID = "sess-lease-interleave"
	const turnID = "turn-lease-interleave"
	const batchID = "batch-lease-interleave"
	now := time.Now().UTC().Truncate(time.Millisecond)
	created, err := base.CreateBatch(ctx, &subagentbatch.SubagentBatch{
		BatchID:         batchID,
		RootScopeID:     sessionID,
		ParentSessionID: sessionID,
		ParentTurnID:    turnID,
		ExecutionMode:   subagentbatch.ExecutionModeBackground,
		Status:          subagentbatch.BatchCompleted,
		TaskCount:       1,
		CreatedAt:       now,
		UpdatedAt:       now,
	}, nil)
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, base.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID:     sessionID,
		TurnID:        turnID,
		EpisodeID:     "ep-lease-interleave",
		RootScopeID:   sessionID,
		ObligationIDs: []string{batchID},
		ParkedAt:      now,
	}))

	parked, found, err := base.GetTurnSuspension(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)

	var mutationErr error
	store := &leaseInterleaveStore{BatchStore: base}
	stateStore := store.stateStore()
	store.beforeLease = func() {
		_, mutationErr = stateStore.CompleteTurn(ctx, sessionID, turnID, int64(parked.Epoch), false, now.Add(time.Second))
	}
	var deliveries []ResumeDelivery
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		InjectResume: func(_ context.Context, delivery ResumeDelivery) error {
			deliveries = append(deliveries, delivery)
			return nil
		},
	}}

	result, err := service.Nudge(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.NoError(t, mutationErr)
	require.False(t, result.Injected, "a lease lost to a repark must not deliver stale views")
	require.Empty(t, deliveries)

	current, found, err := base.GetTurnSuspension(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, parked.Epoch+1, current.Epoch)
}
