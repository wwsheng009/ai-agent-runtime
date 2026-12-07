package runtimeapi

import (
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
)

// CloseSupervisionRuntime stops every background producer that can enqueue or
// perform a supervision wake, then stops the lifecycle-owned dispatcher.
//
// Shutdown ordering is architectural, not cosmetic:
//  1. producers first (agent reconcile/parked sweep, execution supervisor,
//     progress check, wait feedback, batch recovery) so no new edge can be
//     enqueued after the dispatcher is declared stopped;
//  2. dispatcher next, so every drain either finishes or is canceled while the
//     supervision/batch/session stores are still open;
//  3. session hub/store closure happens in the caller after this method.
//
// The method is idempotent: CloseSessionHub, host shutdown and tests may all
// call it. It only cancels work; it does not delete durable wake rows. Any
// canceled/ambiguous delivery remains recoverable by the next process.
func (h *Handler) CloseSupervisionRuntime() {
	if h == nil {
		return
	}
	h.supervisionRuntimeClosed.Store(true)
	h.supervisionRuntimeCloseOnce.Do(func() {
		// The agent reconciler also runs the parked-turn settlement sweep, which
		// can schedule and enqueue wakes.
		logSupervisionShutdownError("agent reconciler", h.stopAgentControlReconciler)
		logSupervisionShutdownError("execution supervisor", h.stopExecutionSupervisor)
		logSupervisionShutdownError("progress check", h.StopSupervisionProgressCheck)
		logSupervisionShutdownError("wait feedback sweep", h.StopSupervisionWaitFeedbackSweep)
		logSupervisionShutdownError("batch recovery", h.StopSubagentBatchRecovery)
		logSupervisionShutdownError("parked state repair", h.stopParkedStateRepairWorker)
		logSupervisionShutdownError("wake dispatcher", h.CloseSupervisionWakeDispatcher)
	})
}

func (h *Handler) stopExecutionSupervisor() {
	if h == nil {
		return
	}
	h.executionSupervisorMu.Lock()
	cancel := h.executionSupervisorStop
	h.executionSupervisorStop = nil
	h.executionSupervisorMu.Unlock()
	if cancel != nil {
		cancel()
	}
	h.executionSupervisorWG.Wait()
}

// logSupervisionShutdownError keeps shutdown best-effort: one stuck subsystem
// must not prevent the remaining lifecycle stops from running.
func logSupervisionShutdownError(stage string, fn func()) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Warnf("supervision shutdown: %s panicked: %v", stage, recovered)
		}
	}()
	fn()
}
