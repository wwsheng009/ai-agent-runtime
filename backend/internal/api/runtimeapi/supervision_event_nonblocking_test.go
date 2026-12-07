package runtimeapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// TestAPISessionEndEventReturnsWhileWakeDeliveryIsBlocked pins the original
// deadlock boundary: EventBus subscribers run on the actor's terminal stack and
// may only enqueue. Even when the dispatcher's eventual delivery blocks on
// admission, publishing session_end must return immediately.
func TestAPISessionEndEventReturnsWhileWakeDeliveryIsBlocked(t *testing.T) {
	handler, store, scheduler := newAPIWakeTestHandler(t, "api-event-nonblocking")
	ctx := context.Background()
	sessionManager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
	t.Cleanup(sessionManager.Stop)
	handler.SetSessionManager(sessionManager)
	session, err := sessionManager.Create(ctx, "api-event-nonblocking-user")
	require.NoError(t, err)

	projectAPIWakeTestLifecycle(t, handler, store, scheduler, session.ID, session.ID, "event-nonblocking-child")

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	delivered := make(chan struct{}, 1)
	handler.supervisionWakeMu.Lock()
	handler.supervisionWake = &supervision.ResumeDispatcher{
		Wakes:    scheduler,
		Runnable: func(context.Context, string, string, string) bool { return true },
		Deliver: func(context.Context, string, string, *supervision.Digest, []string) error {
			entered <- struct{}{}
			<-release
			delivered <- struct{}{}
			return nil
		},
	}
	handler.supervisionWakeMu.Unlock()

	publishDone := make(chan struct{})
	go func() {
		defer close(publishDone)
		handler.getRuntimeEventBus().Publish(runtimeevents.Event{
			Type:      chat.EventSessionEnd,
			SessionID: session.ID,
			Payload:   map[string]interface{}{"success": true},
		})
	}()
	select {
	case <-publishDone:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("session_end publisher blocked on wake delivery instead of only enqueueing")
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("dispatcher never attempted the enqueued turn-end wake")
	}
	close(release)
	select {
	case <-delivered:
	case <-time.After(3 * time.Second):
		t.Fatal("dispatcher did not finish the released delivery")
	}
}
