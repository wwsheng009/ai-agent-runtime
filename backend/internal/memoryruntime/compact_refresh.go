package memoryruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/contextmgr"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

// CompactRefreshJobKind is the durable outbox lane for post-compaction memory
// work. It is intentionally separate from turn extraction jobs: a compact
// boundary may be committed even when extraction or consolidation is retried.
const CompactRefreshJobKind = memorystore.CompactRefreshJobKind

const compactRefreshLease = 5 * time.Minute

// CompactionRefreshOperationID returns a stable operation identity when the
// caller did not carry one from compactruntime. The explicit ID remains the
// preferred form because it includes the exact source-window fingerprint.
func CompactionRefreshOperationID(request contextmgr.MemoryRefreshRequest) string {
	if value := strings.TrimSpace(request.OperationID); value != "" {
		return value
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		strings.TrimSpace(request.SessionID),
		strings.TrimSpace(request.Phase),
		strings.TrimSpace(request.Reason),
	}, "\x00")))
	return "compact_" + hex.EncodeToString(sum[:16])
}

// EnqueueCompactionRefresh records the post-commit memory barrier before any
// provider-backed work runs. EnsureJob makes retries and duplicate delivery
// idempotent across processes.
func (r *Runtime) EnqueueCompactionRefresh(ctx context.Context, request contextmgr.MemoryRefreshRequest) (memorystore.MemoryJob, error) {
	if r == nil || r.Store == nil {
		return memorystore.MemoryJob{}, errors.New("memoryruntime: compact refresh store is unavailable")
	}
	request.OperationID = CompactionRefreshOperationID(request)
	request.SessionID = strings.TrimSpace(request.SessionID)
	if request.SessionID == "" {
		return memorystore.MemoryJob{}, errors.New("memoryruntime: compact refresh session is missing")
	}
	if request.ProjectKey != "" && request.ProjectKey != r.Store.ProjectKey() {
		return memorystore.MemoryJob{}, errors.New("memoryruntime: compact refresh project mismatch")
	}
	if request.SessionGeneration == 0 {
		session, err := r.findSession(ctx, request.SessionID)
		if err != nil {
			return memorystore.MemoryJob{}, err
		}
		request.SessionGeneration = session.SessionGeneration
	}
	job, err := r.Store.EnsureJob(ctx, memorystore.MemoryJob{
		Kind:              CompactRefreshJobKind,
		JobKey:            request.OperationID,
		ProjectKey:        r.Store.ProjectKey(),
		SessionID:         request.SessionID,
		SessionGeneration: request.SessionGeneration,
		InputWatermark:    strings.TrimSpace(request.Reason),
		MaxAttempts:       5,
	})
	if err == nil && (job.SessionID != request.SessionID || job.SessionGeneration != request.SessionGeneration) {
		return memorystore.MemoryJob{}, errors.New("memoryruntime: compact refresh operation identity mismatch")
	}
	if err == nil && request.ProjectKey != "" {
		if outbox, user := r.compactRefreshOutbox(); outbox != nil {
			err = outbox.AckCompactRefreshIntent(ctx, user, request)
		}
	}
	return job, err
}

func (r *Runtime) compactRefreshOutbox() (chat.CompactRefreshOutbox, string) {
	source, ok := r.Source.(*ChatSessionSource)
	if !ok || source == nil || source.Manager == nil {
		return nil, ""
	}
	outbox, _ := source.Manager.GetStorage().(chat.CompactRefreshOutbox)
	return outbox, strings.TrimSpace(source.UserID)
}

// RefreshAfterCompaction executes the non-queued portion of the memory
// barrier. Callers should normally enqueue and claim a job first.
func (r *Runtime) RefreshAfterCompaction(ctx context.Context, request contextmgr.MemoryRefreshRequest) (contextmgr.MemoryRefreshResult, error) {
	result := contextmgr.MemoryRefreshResult{Attempted: true, Status: "skipped"}
	if r == nil || r.Store == nil {
		result.Status = "disabled"
		result.Reason = "runtime_unavailable"
		return result, nil
	}
	mode := strings.ToLower(strings.TrimSpace(r.Config.Mode))
	if mode != "on" && mode != "shadow" {
		result.Status = "disabled"
		result.Reason = "memory_mode_" + mode
		return result, nil
	}
	if request.SessionGeneration > 0 {
		session, err := r.findSession(ctx, request.SessionID)
		if err != nil {
			result.Degraded, result.Status, result.Error = true, "degraded", "memory_refresh_identity_failed"
			result.ErrorDetail = SafeErrorDetail(err)
			return result, err
		}
		if session.SessionGeneration != request.SessionGeneration {
			result.Reason = "session_generation_changed"
			return result, nil
		}
	}

	extractionTimeout := request.ExtractionTimeout
	if extractionTimeout <= 0 {
		extractionTimeout = 60 * time.Second
	}
	extractionCtx, extractionCancel := context.WithTimeout(ctx, extractionTimeout)
	extraction, extractionErr := r.RunSessionEnd(extractionCtx, request.SessionID)
	extractionCancel()
	result.ExtractionProcessed = extraction.Processed
	result.ExtractionFailed = extraction.Failed
	result.ExtractionRollupFailed = extraction.RollupFailed

	var consolidationErr error
	if !r.Config.ConsolidationDisabled {
		consolidationTimeout := request.ConsolidationTimeout
		if consolidationTimeout <= 0 {
			consolidationTimeout = 60 * time.Second
		}
		consolidationCtx, consolidationCancel := context.WithTimeout(ctx, consolidationTimeout)
		consolidated, err := NewConsolidator(r.Store, r.Config).RunForcedForSession(
			consolidationCtx, firstNonEmpty(request.Reason, "compact"), request.SessionID,
		)
		consolidationCancel()
		result.SummaryID = consolidated.SummaryID
		result.Revision = consolidated.Revision
		result.ConsolidationPromoted = consolidated.Promoted
		result.Reason = consolidated.SkippedReason
		consolidationErr = err
	}

	result.ErrorDetail = memoryRefreshFailureDetail(extractionErr, consolidationErr, extraction)
	if extractionErr == nil && (extraction.Failed > 0 || extraction.RollupFailed > 0) {
		extractionErr = fmt.Errorf("memoryruntime: extraction failed=%d rollup_failed=%d", extraction.Failed, extraction.RollupFailed)
	}
	switch {
	case extractionErr != nil || consolidationErr != nil:
		result.Status = "degraded"
		result.Degraded = true
	case result.SummaryID != "" || result.ConsolidationPromoted > 0 || extraction.Processed > 0:
		result.Status = "refreshed"
	default:
		result.Status = "noop"
	}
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

func memoryRefreshFailureDetail(extractionErr, consolidationErr error, extraction RunResult) string {
	var parts []string
	if extractionErr != nil {
		parts = append(parts, "extraction: "+SafeErrorDetail(extractionErr))
	} else if extraction.Failed > 0 || extraction.RollupFailed > 0 {
		parts = append(parts, fmt.Sprintf("extraction: failed=%d rollup_failed=%d", extraction.Failed, extraction.RollupFailed))
	}
	if consolidationErr != nil {
		parts = append(parts, "consolidation: "+SafeErrorDetail(consolidationErr))
	}
	return strings.Join(parts, "; ")
}

// RunPendingCompactionRefreshJobs reclaims refresh work left behind by a
// crashed process. It is safe to call from startup and maintenance loops.
func (r *Runtime) RunPendingCompactionRefreshJobs(ctx context.Context, maxWork int) (RunResult, error) {
	result := RunResult{Trigger: TriggerStartup}
	if r == nil || r.Store == nil || !r.enabled() {
		return result, nil
	}
	if maxWork <= 0 {
		maxWork = 8
	}
	if outbox, user := r.compactRefreshOutbox(); outbox != nil {
		intents, err := outbox.ListCompactRefreshIntents(ctx, user, r.Store.ProjectKey(), maxWork)
		if err != nil {
			return result, err
		}
		for _, intent := range intents {
			// A crash after EnsureJob but before acknowledgement just redelivers
			// the same operation. Never delete a row on failed enqueue.
			if _, err := r.EnqueueCompactionRefresh(ctx, intent); err != nil {
				result.Failed++
				result.Errors = append(result.Errors, SafeErrorDetail(err))
			}
		}
	}
	// Claim one at a time: a slow extraction must not burn subsequent leases.
	for result.Processed < maxWork {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		refresh, err := r.ClaimAndRunCompactionRefresh(ctx, contextmgr.MemoryRefreshRequest{})
		if !refresh.Attempted {
			return result, err
		}
		result.Processed++
		if err != nil {
			result.Failed++
			result.Errors = append(result.Errors, SafeErrorDetail(err))
		}
	}
	return result, nil
}

// ClaimAndRunCompactionRefresh shares the lease and receipt path between the
// synchronous publisher (specific operation) and maintenance (next due job).
func (r *Runtime) ClaimAndRunCompactionRefresh(ctx context.Context, request contextmgr.MemoryRefreshRequest) (contextmgr.MemoryRefreshResult, error) {
	workerID := strings.TrimSpace(r.WorkerID)
	if workerID == "" {
		workerID = "memory-compact-refresh"
	}
	jobs, err := r.Store.ClaimJobs(ctx, memorystore.ClaimJobOptions{
		WorkerID: workerID, Kind: CompactRefreshJobKind, ProjectKey: r.Store.ProjectKey(),
		JobKey: request.OperationID, Limit: 1, Lease: compactRefreshLease, Now: r.now(),
	})
	if err != nil {
		return contextmgr.MemoryRefreshResult{Status: "degraded", Degraded: true,
			Error: "memory_refresh_claim_failed", ErrorDetail: SafeErrorDetail(err)}, err
	}
	if len(jobs) == 0 {
		return contextmgr.MemoryRefreshResult{Status: "deferred", Reason: "refresh_not_due_or_owned"}, nil
	}
	job := jobs[0]
	request.OperationID, request.SessionID, request.SessionGeneration = job.JobKey, job.SessionID, job.SessionGeneration
	request.Reason = firstNonEmpty(job.InputWatermark, "compact")
	work, stop := context.WithTimeout(ctx, compactRefreshLease-10*time.Second)
	refresh, runErr := r.RefreshAfterCompaction(work, request)
	stop()
	receipt, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if runErr != nil {
		err = r.Store.FailJobForWorkerAttempt(receipt, job.ID, workerID, job.Attempt,
			refresh.Error, r.now().Add(time.Minute))
	} else {
		err = r.Store.CompleteJobForWorkerAttempt(receipt, job.ID, workerID, job.Attempt,
			firstNonEmpty(refresh.SummaryID, refresh.Status))
	}
	if err != nil {
		refresh.Degraded, refresh.Status, refresh.Error = true, "degraded", "memory_refresh_receipt_failed"
		refresh.ErrorDetail = SafeErrorDetail(err)
	}
	return refresh, errors.Join(runErr, err)
}
