package supervision

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// stubTeamObligationResolver maps team id -> terminal; an absent id models "no
// durable team row" (strict: never evidence of completion).
type stubTeamObligationResolver map[string]bool

func (s stubTeamObligationResolver) TeamTerminal(_ context.Context, teamID string) (bool, bool, error) {
	terminal, found := s[teamID]
	return terminal, found, nil
}

// TestReconcileParkedSessionWithTeams pins the team half of the settlement
// wake: a turn parked on a team: obligation may only schedule its resume once
// the team control plane reports terminal; a running or missing team keeps the
// turn parked, and an unwired team resolver never settles on a guess.
func TestBuildProjectionSettlementWakes(t *testing.T) {
	ctx := context.Background()
	batches := newAdmissionBatchStore(t, "projection-settlement-wakes")
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID: "turn-proj", EpisodeID: "ep-proj", SessionID: "sess-proj",
		RootScopeID: "sess-proj", ObligationIDs: []string{"batch-proj"}, ParkedAt: now,
	}))
	projection, ok := batches.(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok)

	wakes, err := BuildProjectionSettlementWakes(ctx, batches, "sess-proj")
	require.NoError(t, err)
	require.Empty(t, wakes, "a parked row is not wake-ready yet")

	applied, err := projection.MarkParkedTurnWakeReady(ctx, "sess-proj", "turn-proj")
	require.NoError(t, err)
	require.True(t, applied)
	wakes, err = BuildProjectionSettlementWakes(ctx, batches, "sess-proj")
	require.NoError(t, err)
	require.Len(t, wakes, 1)
	require.True(t, wakes[0].Transient)
	require.Equal(t, "turn-proj", wakes[0].ParentTurnID)
	require.Equal(t, WakeReasonObligationSettled, wakes[0].WakeReason)
	require.NotEmpty(t, wakes[0].NotifyKey)
	require.NotEmpty(t, wakes[0].SettlementID)

	won, err := projection.ClaimParkedTurnResume(ctx, "sess-proj", "turn-proj", "claim-proj", now)
	require.NoError(t, err)
	require.True(t, won)
	applied, err = projection.MarkParkedTurnSubmitted(ctx, "sess-proj", "turn-proj", "claim-proj")
	require.NoError(t, err)
	require.True(t, applied)
	wakes, err = BuildProjectionSettlementWakes(ctx, batches, "sess-proj")
	require.NoError(t, err)
	require.Empty(t, wakes, "a submitted row must not be re-queued")
}

func TestReconcileParkedSessionWithTeams(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t, "settled-turn-wake-teams")
	scheduler := NewWakeScheduler(store, WakeSchedulerConfig{})

	batches, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "batches.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = batches.Close() })

	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-team",
		SessionID:     "parent-1",
		RootScopeID:   "parent-1",
		ObligationIDs: []string{subagentbatch.TeamObligationID("team-1")},
	}))

	teams := stubTeamObligationResolver{
		"team-1": true,
		"team-2": false,
	}

	pendingWakes := func() int {
		wakes, err := store.ListWakePending(ctx, WakeFilter{
			RootScopeID:           "parent-1",
			TargetParentSessionID: "parent-1",
			UnclaimedOnly:         true,
			Limit:                 16,
		})
		require.NoError(t, err)
		return len(wakes)
	}

	// A running team keeps the parked turn: no wake may be scheduled.
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-team",
		SessionID:     "parent-1",
		RootScopeID:   "parent-1",
		ObligationIDs: []string{subagentbatch.TeamObligationID("team-2")},
	}))
	scheduled, err := ReconcileParkedSession(ctx, SettledSweepHost{Batches: batches, Resolvers: subagentbatch.ObligationResolvers{Teams: teams}, Scheduler: scheduler}, "parent-1", "parent-1")
	require.NoError(t, err)
	require.False(t, scheduled, "a running team must not settle the parked turn")
	require.Zero(t, pendingWakes())

	// A missing team row is not evidence of completion.
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-team",
		SessionID:     "parent-1",
		RootScopeID:   "parent-1",
		ObligationIDs: []string{subagentbatch.TeamObligationID("team-missing")},
	}))
	scheduled, err = ReconcileParkedSession(ctx, SettledSweepHost{Batches: batches, Resolvers: subagentbatch.ObligationResolvers{Teams: teams}, Scheduler: scheduler}, "parent-1", "parent-1")
	require.NoError(t, err)
	require.False(t, scheduled, "a missing team row must not settle the parked turn")
	require.Zero(t, pendingWakes())

	// An unwired team resolver keeps the conservative behavior.
	require.NoError(t, batches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID:        "turn-team",
		SessionID:     "parent-1",
		RootScopeID:   "parent-1",
		ObligationIDs: []string{subagentbatch.TeamObligationID("team-1")},
	}))
	scheduled, err = ReconcileParkedSession(ctx, SettledSweepHost{Batches: batches, Resolvers: subagentbatch.ObligationResolvers{}, Scheduler: scheduler}, "parent-1", "parent-1")
	require.NoError(t, err)
	require.False(t, scheduled, "nil team resolver must never clear a team obligation")
	require.Zero(t, pendingWakes())

	// Terminal team ⇒ exactly one durable settlement wake for the parked turn.
	scheduled, err = ReconcileParkedSession(ctx, SettledSweepHost{Batches: batches, Resolvers: subagentbatch.ObligationResolvers{Teams: teams}, Scheduler: scheduler}, "parent-1", "parent-1")
	require.NoError(t, err)
	require.True(t, scheduled, "a terminal team must arm the resume")
	require.Zero(t, pendingWakes(), "settlement is projection-queued")
	projection, ok := batches.(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok)
	state, found, err := projection.GetParkedTurnState(ctx, "parent-1", "turn-team")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateWakeReady, state.State)
}
