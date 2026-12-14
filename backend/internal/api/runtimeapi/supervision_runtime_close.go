package runtimeapi

import (
	"github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
)

// CloseSupervisionRuntime stops the supervision producers before the session
// hub and stores close. It only cancels work; durable rows stay for the next
// process. The method is idempotent.
func (h *Handler) CloseSupervisionRuntime() {
	if h == nil {
		return
	}
	h.supervisionRuntimeClosed.Store(true)
	h.supervisionRuntimeCloseOnce.Do(func() {
		logSupervisionShutdownError("agent reconciler", h.stopAgentControlReconciler)
		logSupervisionShutdownError("execution supervisor", h.stopExecutionSupervisor)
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
