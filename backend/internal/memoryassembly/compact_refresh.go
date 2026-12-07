package memoryassembly

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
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

	extractionTimeout := r.ExtractionTimeout
	if extractionTimeout <= 0 {
		extractionTimeout = 60 * time.Second
	}
	extractionCtx, extractionCancel := context.WithTimeout(ctx, extractionTimeout)
	extraction, extractionErr := r.Runtime.RunSessionEnd(extractionCtx, request.SessionID)
	extractionCancel()
	result.ExtractionProcessed = extraction.Processed
	result.ExtractionFailed = extraction.Failed
	result.ExtractionRollupFailed = extraction.RollupFailed
	if extraction.Failed > 0 || extraction.RollupFailed > 0 {
		result.Degraded = true
	}

	var consolidationErr error
	if !r.Runtime.Config.ConsolidationDisabled {
		consolidationTimeout := r.ConsolidationTimeout
		if consolidationTimeout <= 0 {
			consolidationTimeout = 60 * time.Second
		}
		consolidationCtx, consolidationCancel := context.WithTimeout(ctx, consolidationTimeout)
		consolidated, err := memoryruntime.NewConsolidator(r.Runtime.Store, r.Runtime.Config).RunForcedForSession(
			consolidationCtx, request.Reason, request.SessionID,
		)
		consolidationCancel()
		result.SummaryID = consolidated.SummaryID
		result.Revision = consolidated.Revision
		result.ConsolidationPromoted = consolidated.Promoted
		result.Reason = consolidated.SkippedReason
		consolidationErr = err
	}

	switch {
	case extractionErr != nil || consolidationErr != nil:
		result.Status = "degraded"
		result.Degraded = true
	case result.SummaryID != "" || result.ConsolidationPromoted > 0 || extraction.Processed > 0:
		result.Status = "refreshed"
	case result.Degraded:
		result.Status = "degraded"
	default:
		result.Status = "noop"
	}
	result.ErrorDetail = memoryRefreshFailureDetail(extractionErr, consolidationErr, extraction)
	err := errors.Join(extractionErr, consolidationErr)
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			result.Error = "memory_refresh_deadline"
		case errors.Is(err, context.Canceled):
			result.Error = "memory_refresh_canceled"
		default:
			result.Error = "memory_refresh_failed"
		}
	}
	return result, err
}

// memoryRefreshFailureDetail keeps the event/result useful when extraction
// fails for a provider or durable-work reason. Error remains the stable
// classification token; ErrorDetail is the bounded, redacted cause shown by
// the event renderer.
func memoryRefreshFailureDetail(
	extractionErr, consolidationErr error,
	extraction memoryruntime.RunResult,
) string {
	parts := make([]string, 0, 2)
	if extractionErr != nil {
		if detail := strings.TrimSpace(memoryruntime.SafeErrorDetail(extractionErr)); detail != "" {
			parts = append(parts, "extraction: "+detail)
		}
	} else if extraction.Failed > 0 || extraction.RollupFailed > 0 {
		parts = append(parts, fmt.Sprintf(
			"extraction: failed=%d rollup_failed=%d",
			extraction.Failed, extraction.RollupFailed,
		))
	}
	if consolidationErr != nil {
		if detail := strings.TrimSpace(memoryruntime.SafeErrorDetail(consolidationErr)); detail != "" {
			parts = append(parts, "consolidation: "+detail)
		}
	}
	return strings.Join(parts, "; ")
}
