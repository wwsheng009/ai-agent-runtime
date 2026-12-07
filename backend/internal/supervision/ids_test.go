package supervision

import (
	"github.com/stretchr/testify/require"
	"testing"
)

// TestWakeIDsStayUniqueWithinOneClockTick reproduces the coarse-clock
// regression: when the host clock does not advance between two calls, wake ids
// built from time.Now().UnixNano() collide, and the conflicting INSERT drops
// the second wake. Dropping a wake silently starves the parent session of the
// notification it must answer (including blocking approvals), which is exactly
// what the tiered wake budget is meant to prevent.
// TestMemoryStoreDSNsAreUnique guards the same clock assumption for the
// default in-memory store. Two stores created inside one clock tick used to
// resolve to the same cache=shared database and could observe each other's
// sessions.
func TestMemoryStoreDSNsAreUnique(t *testing.T) {
	first, _, err := resolveSupervisionDSN(&StoreConfig{})
	require.NoError(t, err)
	second, _, err := resolveSupervisionDSN(&StoreConfig{})
	require.NoError(t, err)
	require.NotEqual(t, first, second)
}
