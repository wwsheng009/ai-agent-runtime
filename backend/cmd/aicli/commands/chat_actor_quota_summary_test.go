package commands

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
)

func TestLocalDebugQuotaSummaryShowsEffectiveConfigAndOccupancySplit(t *testing.T) {
	host, rootSession, _ := newLocalQuotaHarness(t, 1, 0)
	session := chatAgentCleanupHarnessSession(host, rootSession)
	lines := strings.Join(chatAgentControlConsistencyLines(session), "\n")
	require.Contains(t, lines, "quota max_threads=1 reclaim_idle_ms=0 execution_occupants=1 active_identities=1 execution_released=0")

	require.NoError(t, host.RuntimeStore.SaveState(context.Background(), &runtimechat.RuntimeState{
		SessionID: "held-child-session",
		Status:    runtimechat.SessionIdle,
		TurnPhase: runtimechat.ParentTurnPhaseFinalized,
		UpdatedAt: time.Now().UTC(),
	}))
	require.NoError(t, host.ActorRegistry.materializeLocalAgentRegistry(context.Background()))
	lines = strings.Join(chatAgentControlConsistencyLines(session), "\n")
	require.Contains(t, lines, "quota max_threads=1 reclaim_idle_ms=0 execution_occupants=0 active_identities=1 execution_released=1")
}

func TestLocalDebugQuotaSummaryShowsUnlimited(t *testing.T) {
	host, rootSession, _ := newLocalQuotaHarness(t, -1, 0)
	session := chatAgentCleanupHarnessSession(host, rootSession)
	lines := strings.Join(chatAgentControlConsistencyLines(session), "\n")
	require.Contains(t, lines, "quota max_threads=unlimited reclaim_idle_ms=0")
}
