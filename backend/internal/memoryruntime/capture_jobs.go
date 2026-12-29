package memoryruntime

import (
	"context"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

const (
	captureJobQueueLimit       = 500
	captureJobStageReserve     = 45 * time.Second
	captureJobMinEffectiveTime = time.Second
)

// RunDueCaptureJobsBounded drains due phase1_extract/v2 jobs newest-first.
//
// The receipt page walk used by session-end/startup recovery is deliberately
// old-first and is a poor fit for periodic maintenance: a large historical
// backlog can occupy every page and starve the current session. This queue
// worker selects jobs directly, so the newest durable capture gets attention
// first. Each job receives an independent timeout below the maintenance stage
// deadline; an in-flight provider call therefore becomes a durable
// failure/retry transition instead of a stage-wide context deadline.
func (r *Runtime) RunDueCaptureJobsBounded(ctx context.Context, trigger Trigger, maxWork int) (result RunResult, retErr error) {
	result.Trigger = trigger
	if r == nil || r.Store == nil || !r.enabled() || r.Config.GenerationDisabled ||
		!r.Config.TurnDigestEnabled || r.Source == nil || r.Extractor == nil {
		return result, nil
	}
	if trigger == TriggerStartup && !r.Config.TurnDigestRecoveryOnStartup {
		return result, nil
	}
	receiptSource, ok := r.Source.(TurnCaptureReceiptSource)
	if !ok {
		return result, nil
	}
	windowSource, ok := r.Source.(TranscriptWindowSource)
	if !ok {
		return result, nil
	}
	if maxWork <= 0 {
		maxWork = r.Config.TurnDigestMaxDigestsPerRun
	}
	if maxWork <= 0 {
		maxWork = 200
	}

	batch := r.recoveryBatch(captureQueue, &r.captureMisses)
	defer batch.finish(ctx, &retErr)
	now := batch.now
	jobs, err := r.Store.ListDueCaptureExtractionJobsExcluding(ctx, now, captureJobQueueLimit, batch.filter())
	if err != nil {
		return result, err
	}
	work := 0
	for _, job := range jobs {
		if work >= maxWork || ctx.Err() != nil {
			break
		}
		if !r.dueCaptureJob(job, now) {
			continue
		}
		jobTimeout := r.captureJobTimeoutForStage(ctx)
		if jobTimeout < captureJobMinEffectiveTime {
			break
		}
		receipt, receiptErr := receiptSource.GetTurnCaptureReceipt(ctx, job.CaptureReceiptID)
		if sourceLookupMiss(receiptErr) {
			batch.miss(job.ID, "receipt_not_in_local_scope")
			result.skipSource("receipt_not_in_local_scope")
			continue
		}
		if receiptErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, job.ID+": "+safeMemoryErrorText(safeMemoryError(receiptErr)))
			continue
		}
		if receipt.State != "materialized" {
			result.skipSource("receipt_not_materialized")
			continue
		}
		capture := turnCaptureFromCanonicalReceipt(receipt, r.Store.ProjectKey())
		if receipt.ID != job.CaptureReceiptID || receipt.SessionID != job.SessionID ||
			receipt.SessionGeneration != job.SessionGeneration || job.JobKey != memorystore.TurnCaptureJobKey(capture) ||
			job.SourceHash != receipt.RangeHash || job.SourceRevision != receipt.CanonicalRevision ||
			job.SourceStartSeq != receipt.MessageSeqStart || job.SourceEndSeq != receipt.MessageSeqEnd {
			result.skipSource("receipt_identity_mismatch")
			continue
		}
		digest, digestErr := r.Store.GetTurnDigestByCaptureReceipt(ctx, receipt.ID)
		if digestErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, receipt.ID+": "+safeMemoryErrorText(safeMemoryError(digestErr)))
			continue
		}
		if digest.Status != memorystore.TurnDigestPending && digest.Status != memorystore.TurnDigestInvalidated {
			continue
		}
		if !sameTurnCaptureIdentity(digest, capture) {
			result.Failed++
			result.Errors = append(result.Errors, job.ID+": capture digest identity mismatch")
			continue
		}
		if digest.Status == memorystore.TurnDigestInvalidated {
			if _, err := r.Store.CancelInvalidatedCaptureJob(ctx, job.ID); err != nil {
				return result, err
			}
			result.Skipped++
			continue
		}
		session, sessionErr := r.findSession(ctx, receipt.SessionID)
		if sourceLookupMiss(sessionErr) {
			batch.miss(job.ID, "session_not_in_local_scope")
			result.skipSource("session_not_in_local_scope")
			continue
		}
		if sessionErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, receipt.ID+": "+safeMemoryErrorText(safeMemoryError(sessionErr)))
			continue
		}
		if !r.ownsCapture(session, receipt) {
			batch.miss(job.ID, "session_not_in_local_scope")
			result.skipSource("session_not_in_local_scope")
			continue
		}
		if ok, reason := r.eligible(ctx, session, trigger); !ok {
			result.Skipped++
			result.Errors = append(result.Errors, receipt.ID+": ineligible_"+reason)
			continue
		}
		if err := receiptSource.ValidateTurnCaptureReceipt(ctx, receipt); err != nil {
			result.Failed++
			result.Errors = append(result.Errors, receipt.ID+": "+safeMemoryErrorText(safeMemoryError(err)))
			continue
		}
		jobCtx, cancel := context.WithTimeout(ctx, jobTimeout)
		part, runErr := r.runMaterializedTurnCapture(
			jobCtx, trigger, session, receipt, digest, windowSource, job.JobKey,
		)
		cancel()
		mergeRunResult(&result, part)
		copyCompletedCoverage(&result, part)
		if part.Processed > 0 || part.Completed || runErr != nil {
			work++
		}
		if runErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, receipt.ID+": "+safeMemoryErrorText(safeMemoryError(runErr)))
			// Keep the rest of this batch unclaimed until the next run.
			result.ExtractionBlocked = extractionRouteBlocked(runErr)
			if ctx.Err() != nil || result.ExtractionBlocked {
				break
			}
			continue
		}
	}
	return result, nil
}

func (r *Runtime) dueCaptureJob(job memorystore.MemoryJob, now time.Time) bool {
	if job.Kind != "phase1_extract/v2" || job.RepairOnly ||
		strings.TrimSpace(job.CaptureReceiptID) == "" || strings.TrimSpace(job.SessionID) == "" {
		return false
	}
	switch job.Status {
	case memorystore.JobStatusPending:
	case memorystore.JobStatusRunning:
		if job.LeaseUntil.After(now) {
			return false
		}
	default:
		return false
	}
	if !job.AvailableAt.IsZero() && job.AvailableAt.After(now) {
		return false
	}
	if !job.RetryAt.IsZero() && job.RetryAt.After(now) {
		return false
	}
	if !job.DeferredUntil.IsZero() && job.DeferredUntil.After(now) {
		return false
	}
	return true
}

// captureJobTimeoutForStage keeps one provider-backed job from consuming the
// whole maintenance stage. The reserve covers durable failure bookkeeping and
// the post-extraction commit context.
func (r *Runtime) captureJobTimeoutForStage(ctx context.Context) time.Duration {
	timeout := r.Config.CaptureJobTimeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline) - captureJobStageReserve
		if remaining <= 0 {
			return 0
		}
		if timeout > remaining {
			timeout = remaining
		}
	}
	return timeout
}
