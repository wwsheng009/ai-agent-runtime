package supervision

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

func TestResumeClaimProjectsParkedTurnState(t *testing.T) {
	ctx := context.Background()
	raw, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "parked-projection.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	projection, ok := raw.(subagentbatch.ParkedTurnStateStore)
	require.True(t, ok)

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
	state, found, err := projection.GetParkedTurnState(ctx, "sess-proj", "turn-proj")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateClaimed, state.State)
	require.Equal(t, claim.ClaimKey, state.ClaimedBy)
	require.False(t, state.ClaimedAt.IsZero())

	require.NoError(t, service.MarkSubmitted(ctx, claim, "model-turn-proj"))
	state, found, err = projection.GetParkedTurnState(ctx, "sess-proj", "turn-proj")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateSubmitted, state.State)
	require.False(t, state.SubmittedAt.IsZero())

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
	state, found, err = projection.GetParkedTurnState(ctx, "sess-proj-release", "turn-proj-release")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.ParkedTurnStateWakeReady, state.State)
	require.Empty(t, state.ClaimedBy)
	require.True(t, state.ClaimedAt.IsZero())
}
