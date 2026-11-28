package runtimeapi

import (
	"context"

	"github.com/wwsheng009/ai-agent-runtime/internal/memoryassembly"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	logpkg "github.com/wwsheng009/ai-agent-runtime/internal/pkg/logger"
)

// lazyMemoryMaintenanceHost owns consolidation for one lazily registered
// workspace. The primary runtime-server maintenance loop still runs scheduled
// consolidation across all registered workspaces, so this host intentionally
// skips consolidation to avoid duplicate scheduled work.
type lazyMemoryMaintenanceHost struct{}

func (lazyMemoryMaintenanceHost) RunConsolidation(context.Context) error {
	return nil
}

func (h *Handler) startLazyMemoryRuntimeMaintenance(runtime *memoryruntime.Runtime) {
	if h == nil || runtime == nil || runtime.Store == nil || h.runtimeConfig == nil {
		return
	}
	key := memoryWorkspaceKey(runtime.Config.Workspace)
	configuredKey := memoryWorkspaceKey(h.configuredMemoryWorkspace())
	if key == "" || key == configuredKey {
		return
	}
	h.memoryRuntimeMu.RLock()
	lifecycleCtx := h.memorySessionEndCtx
	closing := h.memorySessionEndClosing
	defaultRuntime := h.memoryRuntime
	h.memoryRuntimeMu.RUnlock()
	if runtime == defaultRuntime || lifecycleCtx == nil || closing || lifecycleCtx.Err() != nil {
		return
	}
	opts := memoryassembly.MaintenanceOptions{
		Runtime: runtime,
		Config:  h.runtimeConfig,
		Host:    lazyMemoryMaintenanceHost{},
		OnError: func(stage string, err error) {
			logpkg.Warnf("memory maintenance failed for workspace %s: stage=%s: %v",
				runtime.Config.Workspace, stage, err)
		},
	}
	if !memoryassembly.MaintenanceEnabled(opts) {
		return
	}
	h.memoryMaintenanceMu.Lock()
	if h.memoryMaintenanceStops == nil {
		h.memoryMaintenanceStops = make(map[*memoryruntime.Runtime]func())
	}
	if _, exists := h.memoryMaintenanceStops[runtime]; exists {
		h.memoryMaintenanceMu.Unlock()
		return
	}
	starter := h.memoryMaintenanceStarter
	if starter == nil {
		starter = memoryassembly.StartMaintenance
	}
	stop := starter(lifecycleCtx, opts)
	h.memoryMaintenanceStops[runtime] = stop
	h.memoryMaintenanceMu.Unlock()
}

func (h *Handler) stopLazyMemoryRuntimeMaintenance() {
	if h == nil {
		return
	}
	h.memoryMaintenanceMu.Lock()
	stops := h.memoryMaintenanceStops
	h.memoryMaintenanceStops = nil
	h.memoryMaintenanceMu.Unlock()
	for _, stop := range stops {
		if stop != nil {
			stop()
		}
	}
}

func (h *Handler) startAllLazyMemoryRuntimeMaintenance() {
	if h == nil {
		return
	}
	for _, runtime := range h.memoryRuntimeSnapshot() {
		h.startLazyMemoryRuntimeMaintenance(runtime)
	}
}
