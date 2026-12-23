package chat

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

type failSignalReceiptOnce struct {
	EventStore
	failed atomic.Bool
}

func (s *failSignalReceiptOnce) AppendEvent(ctx context.Context, event runtimeevents.Event) (int64, error) {
	if event.Type == EventAgentSignalConsumed && s.failed.CompareAndSwap(false, true) {
		return 0, fmt.Errorf("temporary receipt write failure")
	}
	return s.EventStore.AppendEvent(ctx, event)
}

func TestMailboxInstructionsRetryFailedCloseWithoutAnotherNotification(t *testing.T) {
	h := newTriggerDrainHarness(t)
	failed := &failSignalReceiptOnce{EventStore: h.store}
	h.actor.eventStore = failed
	mail := toolbroker.BuildAgentSignalMailboxMessage("parent", h.session.ID, toolbroker.AgentMailboxSignalClose, "")
	_, _, err := h.store.AppendAgentControlMailbox(context.Background(), h.session.ID, mail)
	require.NoError(t, err)
	h.actor.Start()
	require.Eventually(t, h.actor.IsStopped, 4*time.Second, 10*time.Millisecond)
	require.True(t, failed.failed.Load())
	require.Equal(t, 1, countEventType(h.events(t), EventAgentSignalConsumed))
	session, err := h.storage.Load(context.Background(), h.session.ID)
	require.NoError(t, err)
	require.Equal(t, StateClosed, session.State)
}
