package runtimeapi

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

const parkedStateRepairQueueLimit = 128

// enqueueParkedStateRepair schedules a cache convergence attempt without
// blocking the caller. The durable suspension row remains the source of truth,
// so a full queue can drop this hint safely: the periodic parked sweep and the
// /runtime read projection still converge.
func (h *Handler) enqueueParkedStateRepair(record *subagentbatch.TurnSuspension) {
	if h == nil || record == nil {
		return
	}
	h.parkedStateRepairMu.Lock()
	if h.parkedStateRepairStopped || h.supervisionRuntimeClosed.Load() {
		h.parkedStateRepairMu.Unlock()
		return
	}
	started := h.parkedStateRepairCh != nil
	h.parkedStateRepairMu.Unlock()
	if !started {
		h.startParkedStateRepairWorker()
	}
	h.parkedStateRepairMu.Lock()
	ch := h.parkedStateRepairCh
	stopped := h.parkedStateRepairStopped
	h.parkedStateRepairMu.Unlock()
	if ch == nil || stopped {
		return
	}
	select {
	case ch <- record:
	default:
	}
}

func (h *Handler) startParkedStateRepairWorker() {
	if h == nil {
		return
	}
	h.parkedStateRepairOnce.Do(func() {
		h.parkedStateRepairMu.Lock()
		if h.parkedStateRepairStopped {
			h.parkedStateRepairMu.Unlock()
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		ch := make(chan *subagentbatch.TurnSuspension, parkedStateRepairQueueLimit)
		h.parkedStateRepairCh = ch
		h.parkedStateRepairCancel = cancel
		h.parkedStateRepairWG.Add(1)
		h.parkedStateRepairMu.Unlock()

		go func() {
			defer h.parkedStateRepairWG.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case record := <-ch:
					if record == nil {
						continue
					}
					h.reconcileParkedRuntimeCache(ctx, record)
				}
			}
		}()
	})
}

func (h *Handler) stopParkedStateRepairWorker() {
	if h == nil {
		return
	}
	h.parkedStateRepairMu.Lock()
	if h.parkedStateRepairStopped {
		h.parkedStateRepairMu.Unlock()
		h.parkedStateRepairWG.Wait()
		return
	}
	h.parkedStateRepairStopped = true
	cancel := h.parkedStateRepairCancel
	h.parkedStateRepairCancel = nil
	h.parkedStateRepairCh = nil
	h.parkedStateRepairMu.Unlock()
	if cancel != nil {
		cancel()
	}
	h.parkedStateRepairWG.Wait()
}
