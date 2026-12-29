package memoryassembly

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

// CompactMemoryRefresher is the host bridge that makes a successful compact a
// bounded memory-refresh boundary. Extraction and consolidation are attempted
// independently: extraction failure must not suppress consolidation of
// already-persisted candidates, and a failed refresh must not invalidate the
// compacted prompt projection.
type CompactMemoryRefresher struct {
	Runtime              *memoryruntime.Runtime
	ExtractionTimeout    time.Duration
	ConsolidationTimeout time.Duration
}

// CompactRefreshProject identifies the durable destination at prepare time.
// Disabled memory must not leave work for a later, differently configured run.
func (r CompactMemoryRefresher) CompactRefreshProject() (string, bool) {
	if r.Runtime == nil || r.Runtime.Store == nil {
		return "", false
	}
	mode := strings.ToLower(strings.TrimSpace(r.Runtime.Config.Mode))
	return r.Runtime.Store.ProjectKey(), mode == "on" || mode == "shadow"
}

func (r CompactMemoryRefresher) RefreshAfterCompact(ctx context.Context, request contextmgr.MemoryRefreshRequest) (contextmgr.MemoryRefreshResult, error) {
	result := contextmgr.MemoryRefreshResult{Attempted: true, Status: "skipped"}
	if r.Runtime == nil || r.Runtime.Store == nil {
		result.Status = "disabled"
		result.Reason = "runtime_unavailable"
		return result, nil
	}
	mode := strings.ToLower(strings.TrimSpace(r.Runtime.Config.Mode))
	if mode != "on" && mode != "shadow" {
		result.Status = "disabled"
		result.Reason = "memory_mode_" + mode
		return result, nil
	}

	request.ExtractionTimeout = r.ExtractionTimeout
	request.ConsolidationTimeout = r.ConsolidationTimeout
	job, err := r.Runtime.EnqueueCompactionRefresh(ctx, request)
	if err != nil {
		result.Status = "degraded"
		result.Degraded = true
		result.Error = "memory_refresh_enqueue_failed"
		result.ErrorDetail = memoryruntime.SafeErrorDetail(err)
		return result, err
	}
	if job.Status == memorystore.JobStatusSucceeded {
		result.Status = "already_refreshed"
		return result, nil
	}
	request.OperationID = job.JobKey
	return r.Runtime.ClaimAndRunCompactionRefresh(ctx, request)
}
