package subagentbatch

import (
	"context"
	"testing"
)

// TestJoinObligationViewsUsesOneExecutionValuePerBatch pins that a single batch
// reader derives State and Terminal from the same ExecutionStatus value, so a
// view can never report a terminal state with Terminal=false.
func TestJoinObligationViewsUsesOneExecutionValuePerBatch(t *testing.T) {
	ctx := context.Background()
	store := newJoinTestStore(t, "views-one-exec")
	seedJoinBatch(t, store, "batch-done", "sess-one-exec", BatchCompleted)
	seedJoinBatch(t, store, "batch-running", "sess-one-exec", BatchRunning)
	seedJoinBatch(t, store, "batch-unknown", "sess-one-exec", BatchStatus("weird"))

	record := &TurnSuspension{
		SessionID:     "sess-one-exec",
		ObligationIDs: []string{"batch-done", "batch-running", "batch-unknown"},
	}
	views, err := JoinObligationViews(ctx, store, record, ObligationResolvers{})
	if err != nil {
		t.Fatalf("JoinObligationViews: %v", err)
	}
	if len(views) != 3 {
		t.Fatalf("views = %d, want 3", len(views))
	}
	for _, view := range views {
		if err := ValidateObligationView(view); err != nil {
			t.Fatalf("view %s: %v", view.ID, err)
		}
		switch view.ID {
		case "batch-done":
			if view.State != ObligationSucceeded || !view.Terminal {
				t.Fatalf("batch-done = %s terminal=%v", view.State, view.Terminal)
			}
		case "batch-running":
			if view.State != ObligationRunning || view.Terminal {
				t.Fatalf("batch-running = %s terminal=%v", view.State, view.Terminal)
			}
		case "batch-unknown":
			if view.State != ObligationUnknown || view.Terminal {
				t.Fatalf("batch-unknown = %s terminal=%v", view.State, view.Terminal)
			}
		}
	}
}
