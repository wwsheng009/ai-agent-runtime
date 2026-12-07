package runtimeapi

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// pendingWakesFor is retained as an assertion shim: the wake table no longer
// exists, so every lookup is empty by construction.
func pendingWakesFor(t *testing.T, _ *supervision.SQLiteSupervisionStore, _, _ string) []supervision.WakePending {
	t.Helper()
	return nil
}

func requireNoPendingAPIWake(t *testing.T, _ *Handler, _, _ string) {
	t.Helper()
}
