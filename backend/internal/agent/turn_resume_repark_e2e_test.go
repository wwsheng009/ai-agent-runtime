package agent

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// A turn acquires obligations over its lifetime: a batch at dispatch, a
// lightweight child later. The second park used to overwrite the row and drop
// the first obligation, after which the parent could never settle on the whole
// cohort. This pins that both obligations survive a re-park and are delivered
// together, exactly once.
func TestTurnResumeAfterReparkDeliversFullCohortOnce(t *testing.T) {
	ctx := context.Background()
	store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
		Path: filepath.Join(t.TempDir(), "turn-repark.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	seedAgentSettleBatch(t, store, "batch-repark", subagentbatch.BatchCompleted)
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID: "turn-repark", EpisodeID: "ep-repark", SessionID: "sess-repark",
		RootScopeID: "sess-repark", ObligationIDs: []string{"batch-repark"},
	}))
	// Late child joins the same parked turn with a partial record.
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		TurnID: "turn-repark", SessionID: "sess-repark",
		ObligationIDs: []string{subagentbatch.AgentSessionObligationID("child-repark")},
	}))

	record, ok, err := store.GetTurnSuspension(ctx, "sess-repark", "turn-repark")
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, record.ObligationIDs, 2, "re-park must not drop the earlier obligation")

	// The child session resolver reports the late child as terminal so the
	// cohort is fully settled.
	resolver := terminalAgentSessionViewResolver{id: subagentbatch.AgentSessionObligationID("child-repark")}
	var delivered []supervision.ResumeDelivery
	service := supervision.TurnResumeService{Host: supervision.TurnResumeHost{
		Batches:   store,
		Resolvers: subagentbatch.ObligationResolvers{AgentSessions: resolver},
		InjectResume: func(_ context.Context, delivery supervision.ResumeDelivery) error {
			delivered = append(delivered, delivery)
			return nil
		},
	}}
	result, err := service.Nudge(ctx, "sess-repark", "turn-repark")
	require.NoError(t, err)
	require.True(t, result.Injected, "the re-parked turn must still release the parent")

	require.Len(t, delivered, 1)
	seen := map[string]bool{}
	for _, view := range delivered[0].Views {
		if view.Terminal {
			seen[view.ID] = true
		}
	}
	require.True(t, seen["batch-repark"], "the pre-re-park obligation must be delivered")
	require.True(t, seen[subagentbatch.AgentSessionObligationID("child-repark")],
		"the obligation added by the re-park must be delivered")

	// The single per-turn consumption gate must not open a second delivery.
	second, err := service.Nudge(ctx, "sess-repark", "turn-repark")
	require.NoError(t, err)
	require.False(t, second.Injected, "a consumed turn must not be resumed twice")
	require.Len(t, delivered, 1)
}

// terminalAgentSessionResolver reports exactly one obligation id as a terminal
// agent session; every other id is unknown to it.
type terminalAgentSessionViewResolver struct {
	id string
}

func (r terminalAgentSessionViewResolver) AgentSessionExecution(_ context.Context, sessionID string) (subagentbatch.ExecutionRecord, bool, error) {
	if subagentbatch.AgentSessionObligationID(sessionID) != r.id {
		return subagentbatch.ExecutionRecord{}, false, nil
	}
	return subagentbatch.ExecutionRecord{
		ExecutionID: sessionID,
		Kind:        subagentbatch.ExecutionKindAgentSession,
		Status:      subagentbatch.ExecutionSucceeded,
		Summary:     "child result",
	}, true, nil
}
