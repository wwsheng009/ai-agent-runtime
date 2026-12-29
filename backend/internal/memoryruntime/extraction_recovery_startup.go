package memoryruntime

import (
	"context"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

// RecoverPendingPhase1 retries pre-receipt phase1_extract jobs stranded by a
// process exit or lease loss. Receipt-backed sessions belong exclusively to
// the v2 capture worker and are skipped even if an old phase1 job remains.
// Recovery is intentionally independent of generation.trigger.
//
// Recovery is bounded by MaxSessionsPerRun. Active sessions still need to pass
// the idle eligibility gate; terminal sessions are retried immediately.
func (r *Runtime) RecoverPendingPhase1(ctx context.Context, trigger Trigger) (result RunResult, retErr error) {
	result.Trigger = trigger
	if r == nil || r.Store == nil || r.Source == nil || r.Extractor == nil ||
		!r.enabled() || r.Config.GenerationDisabled {
		return result, nil
	}
	// Filter by kind/status in SQL. Listing every job newest-first would let
	// newer v2/consolidation rows push older pending legacy jobs past the 500
	// row window, so those jobs would never be recovered or superseded.
	batch := r.recoveryBatch(legacyQueue, &r.legacyMisses)
	defer batch.finish(ctx, &retErr)
	jobs, err := r.Store.PendingLegacyExtractionJobs(ctx, batch.filter())
	if err != nil {
		return result, err
	}
	maxSessions := r.Config.MaxSessionsPerRun
	if maxSessions <= 0 {
		maxSessions = 2
	}
	// Store the lookup result for every session, including multi-page jobs.
	seen := make(map[string]string) // nonempty reason if the source was not local
	processed := 0
	for _, job := range jobs {
		if job.Kind != "phase1_extract" || job.Status != string(memorystore.JobStatusPending) {
			continue
		}
		sessionID := phase1JobSessionID(job.JobKey)
		if sessionID == "" {
			continue
		}
		if missing, ok := seen[sessionID]; ok {
			if missing != "" {
				batch.miss(job.ID, missing)
			}
			continue
		}
		seen[sessionID] = ""
		if processed >= maxSessions {
			break
		}
		session, reason, findErr := r.recoverySession(ctx, sessionID)
		if findErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, sessionID+": recover pending phase1: "+findErr.Error())
			continue
		}
		if reason != "" {
			seen[sessionID] = reason
			batch.miss(job.ID, reason)
			result.skipSource(reason)
			continue
		}
		captureBacked, captureErr := r.captureBackedSession(ctx, session)
		// A project digest alone does not establish that this session store
		// owns the receipt. Do not cancel legacy jobs on another store's behalf.
		if source, ok := r.Source.(SessionTurnCaptureReceiptGenerationSource); ok && captureBacked && captureErr == nil {
			var local bool
			local, captureErr = source.HasTurnCaptureReceiptsForSessionGeneration(ctx, sessionID, session.SessionGeneration)
			if captureErr == nil && !local {
				seen[sessionID] = "receipt_not_in_local_scope"
				batch.miss(job.ID, seen[sessionID])
				result.skipSource("receipt_not_in_local_scope")
				continue
			}
		}
		if captureErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, sessionID+": recover pending phase1: "+captureErr.Error())
			continue
		}
		if captureBacked {
			// Receipt-backed sessions are owned by the v2 capture worker. The
			// legacy pending job would otherwise stay pending forever because
			// every recovery pass skips it.
			if _, cancelErr := r.Store.CancelPendingLegacyExtractionJobs(ctx, session.ID, "superseded_by_turn_capture"); cancelErr != nil {
				result.Failed++
				result.Errors = append(result.Errors, sessionID+": cancel superseded phase1 jobs: "+safeMemoryErrorText(cancelErr))
			}
			result.Skipped++
			continue
		}
		eligibilityTrigger := TriggerIdle
		if isTerminalSessionState(session.State) {
			eligibilityTrigger = TriggerSessionEnd
		}
		if ok, reason := r.eligible(ctx, session, eligibilityTrigger); !ok {
			result.Skipped++
			if reason == "session_mode_error" {
				result.Errors = append(result.Errors, sessionID+": recover pending phase1: "+reason)
			}
			continue
		}
		run, runErr := r.RunSession(ctx, eligibilityTrigger, sessionID)
		mergeRunResult(&result, run)
		if runErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, sessionID+": recover pending phase1: "+safeMemoryErrorText(runErr))
			if extractionRouteBlocked(runErr) {
				result.ExtractionBlocked = true
				break
			}
			continue
		}
		if run.Completed && strings.TrimSpace(run.SourceHash) != "" {
			if _, cleanErr := r.Store.CancelStaleBaseExtractionJobs(ctx, sessionID, run.SourceHash, "superseded_by_transcript_hash"); cleanErr != nil {
				result.Errors = append(result.Errors, sessionID+": cancel stale base extraction job: "+cleanErr.Error())
			}
		}
		if run.Processed > 0 || run.Skipped > 0 {
			processed++
		}
	}
	return result, recoverPendingPhase1Error(result)
}

// phase1JobSessionID extracts the session id from the stable job-key prefixes
// used by the base, window, and byte-page extraction paths:
//
//	session:<session-id>:<hash>
//	session:<session-id>:window:<start>-<end>:<hash>
//	session:<session-id>:byte-pages-v1:<window>:<source-hash>:<page>:<page-hash>
func phase1JobSessionID(jobKey string) string {
	jobKey = strings.TrimSpace(jobKey)
	if !strings.HasPrefix(jobKey, "session:") {
		return ""
	}
	rest := strings.TrimPrefix(jobKey, "session:")
	if index := strings.IndexByte(rest, ':'); index > 0 {
		return strings.TrimSpace(rest[:index])
	}
	return ""
}

// recoverPendingPhase1Error reports a partial recovery failure while keeping
// the per-session errors available to callers.
func recoverPendingPhase1Error(result RunResult) error {
	if result.Failed == 0 {
		return nil
	}
	return fmt.Errorf("memoryruntime: pending phase1 recovery failed for %d session(s)", result.Failed)
}
