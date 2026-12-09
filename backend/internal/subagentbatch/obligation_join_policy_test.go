package subagentbatch

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestJoinObligationViewsNeverRestoresNonblockingObligations(t *testing.T) {
	ctx := context.Background()
	store := newJoinTestStore(t, "join-policy")
	seedJoinBatch(t, store, "batch-running", "parent", BatchRunning)
	seedJoinBatch(t, store, "batch-done", "parent", BatchCompleted)

	for _, policy := range []FinalizationPolicy{FinalizationPolicyDetached, FinalizationPolicyExplicitFollowup} {
		t.Run(string(policy), func(t *testing.T) {
			// A running execution and an unavailable execution must both stay outside
			// the join when explicitly declared nonblocking. The empty required set
			// must not trigger a fallback to the original ID list.
			record := &TurnSuspension{ObligationIDs: []string{"batch-running", "batch-missing"},
				ObligationPolicies: map[string]FinalizationPolicy{"batch-running": policy, "batch-missing": policy}}
			views, err := JoinObligationViews(ctx, store, record, ObligationResolvers{})
			require.NoError(t, err)
			require.Empty(t, views)

			// A mixed record must include only the required execution.
			record.ObligationIDs = append(record.ObligationIDs, "batch-done")
			views, err = JoinObligationViews(ctx, store, record, ObligationResolvers{})
			require.NoError(t, err)
			require.Len(t, views, 1)
			require.Equal(t, "batch-done", views[0].ID)
			require.True(t, VerdictFromObligationViews(views).AllTerminal(true))
		})
	}

	// No policy declaration still means required; missing execution evidence
	// remains blocking rather than being silently discarded.
	views, err := JoinObligationViews(ctx, store, &TurnSuspension{
		ObligationIDs: []string{"batch-running", "batch-missing"},
	}, ObligationResolvers{})
	require.NoError(t, err)
	require.Len(t, views, 2)
	require.False(t, VerdictFromObligationViews(views).AllTerminal(true))
}
