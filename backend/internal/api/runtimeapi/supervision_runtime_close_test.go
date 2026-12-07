package runtimeapi

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestCloseSupervisionRuntimeStopsProducersBeforeDispatcher pins the shutdown
// ordering contract: the scan loop must be fully stopped before the dispatcher
// (and, in the host, the stores) go away. Closing twice must remain a no-op.
func TestCloseSupervisionRuntimeStopsProducersBeforeDispatcher(t *testing.T) {
	handler, _, _ := newAPIWakeTestHandler(t, "api-supervision-runtime-close")
	supervisor := handler.getExecutionSupervisor()
	require.NotNil(t, supervisor)
	require.Eventually(t, func() bool {
		return supervisor.Stats().LoopRunning
	}, 5*time.Second, 10*time.Millisecond, "execution supervisor must be running before shutdown")

	handler.CloseSupervisionRuntime()
	require.False(t, supervisor.Stats().LoopRunning, "the scan loop must stop before the dispatcher/store teardown")

	handler.supervisionWakeDispatchMu.Lock()
	stopped := handler.supervisionWakeDispatchStopped
	handler.supervisionWakeDispatchMu.Unlock()
	require.True(t, stopped, "the lifecycle-owned dispatcher must be stopped")

	// Idempotent: no panic, no second wait on a reused WaitGroup.
	handler.CloseSupervisionRuntime()
}

// TestExecutionSupervisorRechecksClosedAfterLock prevents a lazy supervisor
// caller that passed the fast pre-lock check from starting after shutdown has
// already completed its Wait. The test holds the creation lock so the caller
// must observe the closed flag on its post-lock recheck.
func TestExecutionSupervisorRechecksClosedAfterLock(t *testing.T) {
	handler, _, _ := newAPIWakeTestHandler(t, "api-execution-supervisor-close-race")

	handler.executionSupervisorMu.Lock()
	result := make(chan interface{}, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		result <- handler.getExecutionSupervisor()
	}()
	<-started
	// Let the goroutine pass the pre-lock check and block on the lock.
	time.Sleep(20 * time.Millisecond)
	handler.supervisionRuntimeClosed.Store(true)
	handler.executionSupervisorMu.Unlock()

	select {
	case got := <-result:
		require.Nil(t, got, "supervisor must not start after shutdown closed")
	case <-time.After(2 * time.Second):
		t.Fatal("getExecutionSupervisor did not return after lock release")
	}
}
