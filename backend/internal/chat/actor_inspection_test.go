package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type inspectionRuntimeGuard struct {
	*InMemoryRuntimeStore
	writes int
}

func (s *inspectionRuntimeGuard) SaveState(context.Context, *RuntimeState) error {
	s.writes++
	return errors.New("inspection must not save runtime state")
}

func (s *inspectionRuntimeGuard) DeleteState(context.Context, string) error {
	s.writes++
	return errors.New("inspection must not delete runtime state")
}

func TestLoadRuntimeStateForInspectionDoesNotRecoverOrWrite(t *testing.T) {
	for _, status := range []SessionStatus{
		SessionRunning, SessionRewinding, SessionWaitingApproval, SessionWaitingInput,
	} {
		t.Run(string(status), func(t *testing.T) {
			ctx := context.Background()
			base := NewInMemoryRuntimeStore(32)
			before := &RuntimeState{
				SessionID: "inspection-child", Status: status,
				CurrentTurnID: "child-owned-turn", CurrentEpisodeID: "child-owned-episode",
				UpdatedAt: time.Now().UTC().Add(-time.Hour),
			}
			require.NoError(t, base.SaveState(ctx, before))
			lease, err := base.AcquireLease(ctx, LeaseRequest{
				SessionID: before.SessionID, OwnerID: "old-owner",
				TTL: time.Minute, Now: time.Now().UTC().Add(-time.Hour),
			})
			require.NoError(t, err)
			require.True(t, lease.ExpiresAt.Before(time.Now()))
			store := &inspectionRuntimeGuard{InMemoryRuntimeStore: base}

			observed, err := LoadRuntimeStateForInspection(ctx, store, " inspection-child ")
			require.NoError(t, err)
			require.Equal(t, before, observed, "return the owner's evidence, not a query-inferred terminal")
			require.Zero(t, store.writes)
			after, err := base.LoadState(ctx, before.SessionID)
			require.NoError(t, err)
			require.Equal(t, before, after)
			afterLease, err := base.GetLease(ctx, before.SessionID)
			require.NoError(t, err)
			require.Equal(t, lease, afterLease)
		})
	}
}

func TestLoadRuntimeStateForInspectionKeepsExpiredAttention(t *testing.T) {
	ctx := context.Background()
	base := NewInMemoryRuntimeStore(32)
	before := &RuntimeState{
		SessionID: "inspection-approval", Status: SessionWaitingApproval,
		CurrentTurnID: "pending-turn",
		UpdatedAt:     time.Now().UTC().Add(-time.Hour),
		PendingApproval: &ApprovalRequest{
			ID: "pending-approval", ExpiresAt: time.Now().UTC().Add(-time.Hour),
		},
	}
	require.NoError(t, base.SaveState(ctx, before))
	store := &inspectionRuntimeGuard{InMemoryRuntimeStore: base}
	observed, err := LoadRuntimeStateForInspection(ctx, store, before.SessionID)
	require.NoError(t, err)
	require.Equal(t, before, observed)
	require.Zero(t, store.writes)
}
