package runtimeapi

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	runtimeevents "github.com/wwsheng009/ai-agent-runtime/internal/events"
)

func TestAPIChildCompletionReplacementKeepsCopiedEvent(t *testing.T) {
	h := &Handler{}
	t.Cleanup(h.CloseSupervisionRuntime)
	bus := runtimeevents.NewBus()
	copied, release, published := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	bus.SubscribeCancelable("", func(runtimeevents.Event) {
		close(copied)
		<-release
	})
	var oldCalls, newCalls atomic.Int32
	h.replaceAgentChildCompletionSubscription(bus, "child", func(runtimeevents.Event) { oldCalls.Add(1) })
	go func() {
		defer close(published)
		bus.Publish(runtimeevents.Event{SessionID: "child"})
	}()
	<-copied // Publish has already copied the original bus callback.
	h.replaceAgentChildCompletionSubscription(bus, "child", func(runtimeevents.Event) { newCalls.Add(1) })
	once.Do(func() { close(release) })
	<-published
	require.Zero(t, oldCalls.Load())
	require.EqualValues(t, 1, newCalls.Load(), "in-flight copied event must not disappear during replacement")
}

func TestAPIChildCompletionShutdownFencesCopiedCallbacks(t *testing.T) {
	h := &Handler{}
	bus := runtimeevents.NewBus()
	copied, release, published := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	unsubscribe := bus.SubscribeCancelable("", func(runtimeevents.Event) {
		close(copied)
		<-release
	})
	var calls atomic.Int32
	h.replaceAgentChildCompletionSubscription(bus, "child", func(runtimeevents.Event) { calls.Add(1) })
	go func() {
		defer close(published)
		bus.Publish(runtimeevents.Event{SessionID: "child"})
	}()
	<-copied
	h.CloseSupervisionRuntime()
	require.Empty(t, h.childCompletionSubscriptions)
	h.replaceAgentChildCompletionSubscription(bus, "child", func(runtimeevents.Event) { calls.Add(1) })
	require.Empty(t, h.childCompletionSubscriptions, "closed host must reject new subscriptions")
	once.Do(func() { close(release) })
	<-published
	unsubscribe()
	bus.Publish(runtimeevents.Event{SessionID: "child"})
	require.Zero(t, calls.Load(), "a copied callback must not touch stores after shutdown")
	h.CloseSupervisionRuntime() // Idempotent.
}

func TestAPIChildCompletionShutdownWaitsForAdmittedHandler(t *testing.T) {
	h := &Handler{}
	bus := runtimeevents.NewBus()
	entered, release, published, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	h.replaceAgentChildCompletionSubscription(bus, "child", func(runtimeevents.Event) {
		close(entered)
		<-release
	})
	go func() {
		defer close(published)
		bus.Publish(runtimeevents.Event{SessionID: "child"})
	}()
	<-entered
	go func() {
		defer close(stopped)
		h.CloseSupervisionRuntime()
	}()
	require.Eventually(t, h.supervisionRuntimeClosed.Load, time.Second, time.Millisecond)
	select {
	case <-stopped:
		t.Fatal("shutdown returned before the admitted completion handler finished")
	default:
	}
	once.Do(func() { close(release) })
	<-published
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not drain completion handlers")
	}
}
