package contextmgr

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

// MemoryRefreshRequest describes one post-compact memory barrier. The compact
// result is already durable; an error here degrades observability, not the
// canonical transcript or the replacement history.
type MemoryRefreshRequest struct {
	// OperationID is a stable compaction boundary identity. It is persisted by
	// the host-side refresh queue so a process restart can resume the same
	// post-compact effects without creating a second refresh operation.
	OperationID          string
	ProjectKey           string
	SessionID            string
	SessionGeneration    int64
	Phase                string
	Reason               string
	ExtractionTimeout    time.Duration
	ConsolidationTimeout time.Duration
}

// MemoryRefreshResult is intentionally bounded and contains no raw provider
// diagnostics. Hosts may expose it through compact/debug metadata.
type MemoryRefreshResult struct {
	Attempted              bool   `json:"attempted"`
	Status                 string `json:"status,omitempty"`
	Reason                 string `json:"reason,omitempty"`
	SummaryID              string `json:"summary_id,omitempty"`
	Revision               int64  `json:"revision,omitempty"`
	ExtractionProcessed    int    `json:"extraction_processed,omitempty"`
	ExtractionFailed       int    `json:"extraction_failed,omitempty"`
	ExtractionRollupFailed int    `json:"extraction_rollup_failed,omitempty"`
	ConsolidationPromoted  int    `json:"consolidation_promoted,omitempty"`
	Degraded               bool   `json:"degraded,omitempty"`
	Error                  string `json:"error,omitempty"`
	// ErrorDetail carries the bounded, redacted cause behind Error. Error stays
	// a stable classification token for consumers that branch on failure kind.
	ErrorDetail string `json:"error_detail,omitempty"`
}

// MemoryRefresher is the host-owned bridge from compaction to the memory
// write path. It must be bounded by its implementation.
type MemoryRefresher interface {
	RefreshAfterCompact(context.Context, MemoryRefreshRequest) (MemoryRefreshResult, error)
}

// ProjectMemoryRevisionStore is the optional revision reader used to prevent
// stale compaction checkpoints from surviving a consolidated memory refresh.
type ProjectMemoryRevisionStore interface {
	ActiveSummaryRevision(context.Context) (int64, error)
}

// ProjectMemoryRevision distinguishes no injectable summary (0) from a failed
// read (-1). An active DB row alone is insufficient after a source expires.
func (m *Manager) ProjectMemoryRevision(ctx context.Context) int64 {
	if m == nil || m.ProjectMemory == nil {
		return 0
	}
	if store, ok := m.ProjectMemory.(*memorystore.Store); ok {
		if !store.V2InjectionEnabled() {
			return 0
		}
		summary, err := store.GatedActiveSummary(ctx, time.Now().UTC())
		if err != nil {
			return -1
		}
		if summary == nil {
			return 0
		}
		return summary.Revision
	}
	reader, ok := m.ProjectMemory.(ProjectMemoryRevisionStore)
	if !ok {
		return 0
	}
	revision, err := reader.ActiveSummaryRevision(ctx)
	if err != nil {
		return -1
	}
	return revision
}

// RefreshMemoryAfterCompaction invokes the optional barrier once and folds any
// error into a degraded result. Compaction itself never fails because memory
// refresh is unavailable.
func (m *Manager) RefreshMemoryAfterCompaction(ctx context.Context, request MemoryRefreshRequest) (MemoryRefreshResult, error) {
	if m == nil || m.MemoryRefresh == nil {
		return MemoryRefreshResult{Status: "disabled"}, nil
	}
	request.SessionID = strings.TrimSpace(request.SessionID)
	if request.SessionID == "" {
		return MemoryRefreshResult{Status: "skipped", Reason: "session_id_missing"}, nil
	}
	result, err := m.MemoryRefresh.RefreshAfterCompact(ctx, request)
	result.Attempted = true
	if result.Status == "" {
		result.Status = "refreshed"
	}
	if err != nil {
		result.Degraded = true
		if strings.TrimSpace(result.Error) == "" {
			result.Error = "memory_refresh_failed"
		}
		if result.Status == "refreshed" {
			result.Status = "degraded"
		}
	}
	payload := map[string]interface{}{
		"session_id":               request.SessionID,
		"phase":                    request.Phase,
		"reason":                   request.Reason,
		"status":                   result.Status,
		"degraded":                 result.Degraded,
		"summary_id":               result.SummaryID,
		"revision":                 result.Revision,
		"extraction_processed":     result.ExtractionProcessed,
		"extraction_failed":        result.ExtractionFailed,
		"extraction_rollup_failed": result.ExtractionRollupFailed,
		"consolidation_promoted":   result.ConsolidationPromoted,
	}
	if result.Error != "" {
		payload["error"] = fmt.Sprintf("%v", result.Error)
	}
	if detail := strings.TrimSpace(result.ErrorDetail); detail != "" {
		payload["error_detail"] = detail
	}
	m.emitEvent("context.project_memory.refresh", "", request.SessionID, payload)
	return result, err
}
