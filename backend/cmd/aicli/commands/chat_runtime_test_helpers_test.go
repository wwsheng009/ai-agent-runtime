package commands

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
)

func waitForTestActorBusy(t *testing.T, actor *chat.SessionActor) {
	t.Helper()
	require.Eventually(t, func() bool {
		return actor != nil && localAgentActorBusy(actor.State())
	}, 5*time.Second, 10*time.Millisecond, "actor did not enter the running state")
}
