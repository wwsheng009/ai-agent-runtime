package supervision

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// A partial-report sink can itself resume the parent. It must not become a
// fallback around a failed Runnable check: the caller may be a tool executing
// under the very parent turn gate that a resume would synchronously wait for.
func TestNudgeBusyParentDefersEveryPartialDeliveryMode(t *testing.T) {
	for _, direct := range []bool{true, false} {
		name := "legacy-sink"
		if direct {
			name = "injector-with-fallback"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store, park := newPartialReportFixture(t, "busy-partial-"+name)
			runnable := false
			injections, reports := 0, 0
			service := TurnResumeService{Host: TurnResumeHost{
				Batches: store,
				Runnable: func(_ context.Context, root, parent, team string) bool {
					require.Equal(t, park.RootScopeID, root)
					require.Equal(t, park.SessionID, parent)
					return runnable
				},
				PartialReport: func(context.Context, PartialReport) error {
					reports++
					return nil
				},
			}}
			if direct {
				service.Host.InjectResume = func(_ context.Context, delivery ResumeDelivery) error {
					injections++
					require.True(t, delivery.Partial)
					require.Equal(t, "batch-done", delivery.Delta[0].ID)
					return nil
				}
			}

			result, err := service.Nudge(ctx, park.SessionID, park.TurnID)
			require.NoError(t, err)
			require.True(t, result.Found)
			require.False(t, result.Partial)
			require.False(t, result.Injected)
			require.Zero(t, injections)
			require.Zero(t, reports, "busy parent must not fall back to a resume sink")
			loaded, found, err := store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, subagentbatch.TurnStatusParked, loaded.Status)
			require.Zero(t, loaded.ReportSeq)
			require.Empty(t, loaded.ReportedObligationIDs)

			// Nothing was consumed while busy. A later runnable edge must still
			// deliver the delta once, using the preferred delivery mode.
			runnable = true
			result, err = service.Nudge(ctx, park.SessionID, park.TurnID)
			require.NoError(t, err)
			require.True(t, result.Partial)
			require.Equal(t, direct, result.Injected)
			if direct {
				require.Equal(t, 1, injections)
				require.Zero(t, reports)
			} else {
				require.Zero(t, injections)
				require.Equal(t, 1, reports)
			}
			loaded, found, err = store.GetTurnSuspension(ctx, park.SessionID, park.TurnID)
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, 1, loaded.ReportSeq)
			require.Equal(t, []string{"batch-done"}, loaded.ReportedObligationIDs)

			result, err = service.Nudge(ctx, park.SessionID, park.TurnID)
			require.NoError(t, err)
			require.False(t, result.Partial)
			require.Equal(t, 1, injections+reports)
		})
	}
}
