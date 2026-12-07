package supervision

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNudgeParentParkedReportsDelivered(t *testing.T) {
	ctx := context.Background()
	store, park := newPartialReportFixture(t, "nudge-parent-parked")
	host := TurnResumeHost{
		Batches: store,
		InjectResume: func(context.Context, ResumeDelivery) error {
			return nil
		},
	}
	delivered, err := NudgeParentParked(ctx, host, park.SessionID)
	require.NoError(t, err)
	require.True(t, delivered, "a partial report counts as delivered")

	delivered, err = NudgeParentParked(ctx, TurnResumeHost{Batches: store}, park.SessionID)
	require.NoError(t, err)
	require.False(t, delivered, "without a sink nothing is delivered")
}
