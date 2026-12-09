package runtimeapi

import (
	"testing"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
)

// TestAgentRuntimeStatusLiveWinsOverContainerClosed pins the reconcile rule that
// a stale container closed flag must not mark a live execution terminal.
func TestAgentRuntimeStatusLiveWinsOverContainerClosed(t *testing.T) {
	live := []chat.SessionStatus{
		chat.SessionRunning, chat.SessionRewinding,
		chat.SessionWaitingApproval, chat.SessionWaitingInput,
	}
	for _, status := range live {
		if !agentRuntimeStatusLive(status) {
			t.Fatalf("status %q must be treated as live execution", status)
		}
	}
	for _, status := range []chat.SessionStatus{chat.SessionIdle, chat.SessionStopped} {
		if agentRuntimeStatusLive(status) {
			t.Fatalf("status %q must not be treated as live execution", status)
		}
	}
}
