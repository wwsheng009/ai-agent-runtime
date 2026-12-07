package supervision

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestResumeClaimProjectsTurnState(t *testing.T) {
	ctx := context.Background()
	raw, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "parked-projection.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })

	now := time.Now().UTC().Truncate(time.Millisecond)
	park := func(sessionID, turnID, episodeID, batchID string) {
		require.NoError(t, raw.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
			SessionID: sessionID, TurnID: turnID, EpisodeID: episodeID,
			RootScopeID: sessionID, ObligationIDs: []string{batchID}, ParkedAt: now,
		}))
	}
	park("sess-proj", "turn-proj", "ep-proj", "batch-proj")
	park("sess-proj-release", "turn-proj-release", "ep-proj-release", "batch-proj-release")

	service := NewResumeAdmissionService(ResumeAdmissionConfig{Suspensions: raw})
	claimFor := func(sessionID, turnID, episodeID string) ResumeClaim {
		claim, won, err := service.Claim(ctx, ResumeAdmissionResult{
			Decision: ResumeSameParkedTurn,
			Input: ResumeAdmissionInput{
				RootScopeID: sessionID, ParentSessionID: sessionID,
				ParentTurnID: turnID, ParentEpisodeID: episodeID,
			},
		})
		require.NoError(t, err)
		require.True(t, won)
		return claim
	}

	claim := claimFor("sess-proj", "turn-proj", "ep-proj")
	state, found, err := raw.GetTurnSuspension(ctx, "sess-proj", "turn-proj")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusDelivering, state.Status)
	require.Equal(t, claim.ClaimKey, state.LeaseOwner)
	require.False(t, state.LeaseUntil.IsZero())

	require.NoError(t, service.MarkSubmitted(ctx, claim, "model-turn-proj"))
	state, found, err = raw.GetTurnSuspension(ctx, "sess-proj", "turn-proj")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusRunning, state.Status)
	require.False(t, state.ResumedAt.IsZero())

	_, rewon, err := service.Claim(ctx, ResumeAdmissionResult{
		Decision: ResumeSameParkedTurn,
		Input: ResumeAdmissionInput{
			RootScopeID: "sess-proj", ParentSessionID: "sess-proj",
			ParentTurnID: "turn-proj", ParentEpisodeID: "ep-proj",
		},
	})
	require.NoError(t, err)
	require.False(t, rewon, "the projection must fence a replayed settlement after submit")

	released := claimFor("sess-proj-release", "turn-proj-release", "ep-proj-release")
	require.NoError(t, service.Release(ctx, released))
	state, found, err = raw.GetTurnSuspension(ctx, "sess-proj-release", "turn-proj-release")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusParked, state.Status)
	require.Empty(t, state.LeaseOwner)
	require.True(t, state.LeaseUntil.IsZero())
}
