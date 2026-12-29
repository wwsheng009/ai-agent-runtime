package memoryruntime

import (
	"context"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

type MemoryBacklogClass string

const (
	BacklogClassReady         MemoryBacklogClass = "ready"
	BacklogClassDeadline      MemoryBacklogClass = "deadline"
	BacklogClassInvalidJSON   MemoryBacklogClass = "invalid_json"
	BacklogClassTruncated     MemoryBacklogClass = "truncated"
	BacklogClassIncomplete    MemoryBacklogClass = "incomplete_window"
	BacklogClassAuth          MemoryBacklogClass = "auth"
	BacklogClassProviderRoute MemoryBacklogClass = "provider_route"
	BacklogClassSourceInvalid MemoryBacklogClass = "source_invalid"
	BacklogClassRunning       MemoryBacklogClass = "running"
	BacklogClassDeadLetter    MemoryBacklogClass = "dead_letter"
	BacklogClassUnknown       MemoryBacklogClass = "unknown"
)

// Valid keeps the CLI and HTTP recovery filters in sync. An omitted class
// selects only classes that can be safely processed in a general batch.
func (class MemoryBacklogClass) Valid() bool {
	switch class {
	case BacklogClassReady, BacklogClassDeadline, BacklogClassInvalidJSON, BacklogClassTruncated,
		BacklogClassIncomplete, BacklogClassAuth, BacklogClassProviderRoute, BacklogClassSourceInvalid,
		BacklogClassRunning, BacklogClassDeadLetter, BacklogClassUnknown:
		return true
	}
	return false
}

type MemoryBacklogItem struct {
	JobID           string             `json:"job_id"`
	Kind            string             `json:"kind"`
	Status          string             `json:"status"`
	Class           MemoryBacklogClass `json:"class"`
	Attempt         int                `json:"attempt"`
	MaxAttempts     int                `json:"max_attempts"`
	SuggestedAction string             `json:"suggested_action"`
	Retryable       bool               `json:"retryable"`
	DeadLetter      bool               `json:"dead_letter"`
}

// LocalRecoveryCooldown counts temporary negative lookups on this worker,
// NOT project backlog or confirmed orphans. Owners may already have finished.
type LocalRecoveryCooldown struct {
	CaptureJobs       int `json:"capture_jobs"`
	LegacyJobs        int `json:"legacy_jobs"`
	DigestSessions    int `json:"digest_sessions"`
	RollupSessions    int `json:"rollup_sessions"`
	ThresholdSessions int `json:"threshold_sessions"`
}

// MemoryBacklogReport is a bounded classification report. It deliberately
// omits job keys, session identities, raw error text, and provider diagnostics.
type MemoryBacklogReport struct {
	LocalCooldown   *LocalRecoveryCooldown       `json:"local_recovery_cooldown,omitempty"`
	LocalReviews    []memorystore.RecoveryReview `json:"local_recovery_reviews,omitempty"`
	ReviewAvailable bool                         `json:"local_recovery_review_available"`

	Receipts        *CaptureBacklog     `json:"receipts"`
	JobWindow       string              `json:"job_window"`
	JobsComplete    bool                `json:"jobs_complete"`
	JobsAvailable   bool                `json:"jobs_available"`
	ProjectWindow   string              `json:"project_window"`
	Promoted        *int                `json:"promoted"`
	SummaryRevision *int64              `json:"summary_revision"`
	Limit           int                 `json:"limit"`
	Scanned         int                 `json:"scanned"`
	ByClass         map[string]int      `json:"by_class"`
	ByStatus        map[string]int      `json:"by_status"`
	ByKind          map[string]int      `json:"by_kind"`
	Retryable       int                 `json:"retryable"`
	DeadLetters     int                 `json:"dead_letters"`
	Items           []MemoryBacklogItem `json:"items"`
}

type BacklogRecoveryMode string

const (
	BacklogRecoveryRetry      BacklogRecoveryMode = "retry"
	BacklogRecoveryDeadLetter BacklogRecoveryMode = "dead_letter"
	BacklogRecoveryRelease    BacklogRecoveryMode = "release_local"
)

type BacklogRecoveryOptions struct {
	ReviewID string
	Mode     BacklogRecoveryMode
	Class    MemoryBacklogClass
	Limit    int
	Apply    bool
	Reason   string
}

// ValidReviewTarget prevents a single-review operation from becoming a batch
// action (or vice versa) at any of the operator entry points.
func (o BacklogRecoveryOptions) ValidReviewTarget() bool {
	if o.Mode != BacklogRecoveryRelease {
		return o.ReviewID == ""
	}
	if len(o.ReviewID) != 32 || o.Class != "" || o.Reason != "" || (o.Limit != 0 && o.Limit != 1) {
		return false
	}
	_, err := hex.DecodeString(o.ReviewID)
	return err == nil && o.ReviewID == strings.ToLower(o.ReviewID)
}

type BacklogRecoveryResult struct {
	Review   *memorystore.RecoveryReview `json:"local_recovery_review,omitempty"`
	Mode     BacklogRecoveryMode         `json:"mode"`
	Class    MemoryBacklogClass          `json:"class,omitempty"`
	Limit    int                         `json:"limit"`
	Apply    bool                        `json:"apply"`
	Scanned  int                         `json:"scanned"`
	Eligible int                         `json:"eligible"`
	Applied  int                         `json:"applied"`
	Failed   int                         `json:"failed"`
	ByClass  map[string]int              `json:"by_class"`
	Items    []MemoryBacklogItem         `json:"items"`
}

// PreviewJobBacklog classifies the failed/pending/dead-letter queue without
// changing it. Recovery remains an explicit operator action.
func (r *Runtime) PreviewJobBacklog(ctx context.Context, limit int) (MemoryBacklogReport, error) {
	report := MemoryBacklogReport{
		Limit:    limit,
		ByClass:  map[string]int{},
		ByStatus: map[string]int{},
		ByKind:   map[string]int{},
		Items:    []MemoryBacklogItem{},
	}
	if r == nil || r.Store == nil {
		return report, nil
	}
	if r.Config.Workspace != "" && !r.captureStoreMatches() {
		return report, fmt.Errorf("memoryruntime: diagnostic workspace does not match project store")
	}
	if report.Limit <= 0 {
		report.Limit = 100
	}
	if report.Limit > 500 {
		report.Limit = 500
	}
	store, err := r.Store.DiagnosticView(ctx)
	if err != nil {
		return report, err
	}
	defer store.Close()
	report.JobWindow = "newest_per_status"
	report.ProjectWindow = "retained_project_events_and_current_summary"
	report.Receipts = r.captureBacklog(ctx, store, report.Limit)
	now := r.now()
	cooldown := LocalRecoveryCooldown{
		CaptureJobs:       len(r.captureMisses.excluded(now)),
		LegacyJobs:        len(r.legacyMisses.excluded(now)),
		DigestSessions:    len(r.digestMisses.excluded(now)),
		RollupSessions:    len(r.rollupMisses.excluded(now)),
		ThresholdSessions: len(r.thresholdMisses.excluded(now)),
	}
	// Old read-only databases may not have the review ledger yet. Do not
	// migrate them on preview or represent missing observations as zero.
	if source := r.recoverySourceKey(); source != "" {
		reviews, counts, readErr := store.ActiveRecoveryReviews(ctx, source, "", now, report.Limit)
		report.ReviewAvailable = readErr == nil
		report.LocalReviews = reviews
		cooldown.CaptureJobs += counts[captureQueue]
		cooldown.LegacyJobs += counts[legacyQueue]
		cooldown.DigestSessions += counts[digestQueue]
		cooldown.RollupSessions += counts[rollupQueue]
		cooldown.ThresholdSessions += counts[thresholdQueue]
	}
	if cooldown != (LocalRecoveryCooldown{}) {
		report.LocalCooldown = &cooldown
	}
	if revision, err := store.ActiveSummaryRevision(ctx); err == nil {
		report.SummaryRevision = &revision
	}
	if n, err := store.ProjectPromotionCount(ctx); err == nil {
		report.Promoted = &n
	}
	report.JobsComplete = true
	for _, status := range []memorystore.JobStatus{
		memorystore.JobStatusFailed,
		memorystore.JobStatusPending,
		memorystore.JobStatusDeadLetter,
	} {
		jobs, more, err := store.JobDiagnosticPage(ctx, memorystore.JobDiagnosticFilter{
			Status: string(status), Limit: report.Limit,
		})
		if err != nil {
			report.JobsComplete = false
			if report.SummaryRevision == nil && ctx.Err() == nil {
				return report, nil
			}
			return report, err
		}
		if more {
			report.JobsComplete = false
		}
		for _, job := range jobs {
			if !backlogKind(job.Kind) {
				continue
			}
			item := classifyBacklogJob(job)
			report.Scanned++
			report.ByClass[string(item.Class)]++
			report.ByStatus[item.Status]++
			report.ByKind[item.Kind]++
			if item.Retryable {
				report.Retryable++
			}
			if item.DeadLetter {
				report.DeadLetters++
			}
			if len(report.Items) < 200 {
				report.Items = append(report.Items, item)
			}
		}
	}
	report.JobsAvailable = true
	sort.SliceStable(report.Items, func(i, j int) bool {
		if report.Items[i].DeadLetter != report.Items[j].DeadLetter {
			return report.Items[i].DeadLetter
		}
		if report.Items[i].Retryable != report.Items[j].Retryable {
			return report.Items[i].Retryable
		}
		if report.Items[i].Kind != report.Items[j].Kind {
			return report.Items[i].Kind < report.Items[j].Kind
		}
		return report.Items[i].JobID < report.Items[j].JobID
	})
	return report, nil
}

// RecoverJobBacklog applies a bounded, class-filtered recovery action. It never
// returns raw provider/database errors; callers receive only eligible items and
// applied/failed counts. Apply=false is the required dry-run.
func (r *Runtime) RecoverJobBacklog(ctx context.Context, options BacklogRecoveryOptions) (BacklogRecoveryResult, error) {
	result := BacklogRecoveryResult{
		Mode:    options.Mode,
		Class:   options.Class,
		Limit:   options.Limit,
		Apply:   options.Apply,
		ByClass: map[string]int{},
		Items:   []MemoryBacklogItem{},
	}
	if r == nil || r.Store == nil {
		return result, nil
	}
	if !options.ValidReviewTarget() {
		return result, fmt.Errorf("memoryruntime: invalid local review target")
	}
	if result.Mode == BacklogRecoveryRelease {
		source := r.recoverySourceKey()
		if source == "" {
			return result, fmt.Errorf("memoryruntime: release requires a scoped local review")
		}
		result.Limit = 1
		store, err := r.Store.DiagnosticView(ctx)
		if err != nil {
			return result, err
		}
		defer store.Close()
		reviews, _, err := store.ActiveRecoveryReviews(ctx, source, options.ReviewID, r.now(), 1)
		if err != nil || len(reviews) == 0 {
			return result, err
		}
		result.Review, result.Scanned, result.Eligible = &reviews[0], 1, 1
		if !result.Apply {
			return result, nil
		}
		applied, err := r.Store.ReleaseRecoveryReview(ctx, source, options.ReviewID, r.now())
		if applied {
			result.Applied = 1
		}
		return result, err
	}
	if result.Mode != BacklogRecoveryRetry && result.Mode != BacklogRecoveryDeadLetter {
		return result, fmt.Errorf("memoryruntime: invalid backlog recovery mode %q", result.Mode)
	}
	if result.Class != "" && !result.Class.Valid() {
		return result, fmt.Errorf("memoryruntime: invalid backlog recovery class")
	}
	if result.Limit <= 0 {
		result.Limit = 100
	}
	if result.Limit > 500 {
		result.Limit = 500
	}
	reason := strings.TrimSpace(options.Reason)
	if reason == "" {
		reason = "operator backlog recovery"
	}
	for _, status := range []memorystore.JobStatus{
		memorystore.JobStatusFailed,
		memorystore.JobStatusPending,
		memorystore.JobStatusDeadLetter,
	} {
		jobs, err := r.Store.ListJobDiagnostics(ctx, memorystore.JobDiagnosticFilter{
			Status: string(status), Limit: 500,
		})
		if err != nil {
			return result, err
		}
		for _, job := range jobs {
			if !backlogKind(job.Kind) {
				continue
			}
			item := classifyBacklogJob(job)
			result.Scanned++
			if result.Class != "" && item.Class != result.Class {
				continue
			}
			if !backlogRecoveryEligible(item, result.Mode, result.Class) {
				continue
			}
			result.Eligible++
			result.ByClass[string(item.Class)]++
			if len(result.Items) >= result.Limit {
				continue
			}
			result.Items = append(result.Items, item)
		}
	}
	if !result.Apply {
		return result, nil
	}
	for _, item := range result.Items {
		var err error
		switch result.Mode {
		case BacklogRecoveryRetry:
			err = r.Store.RequeueJob(ctx, item.JobID, reason)
		case BacklogRecoveryDeadLetter:
			err = r.Store.DeadLetterJob(ctx, item.JobID, reason)
		}
		if err != nil {
			result.Failed++
			continue
		}
		result.Applied++
	}
	return result, nil
}

func backlogRecoveryEligible(item MemoryBacklogItem, mode BacklogRecoveryMode, class MemoryBacklogClass) bool {
	if item.Status == string(memorystore.JobStatusDeadLetter) {
		return false
	}
	// A route change may cause a large number of historical provider calls.
	// Require the operator to target this class explicitly after verification.
	if item.Class == BacklogClassProviderRoute {
		return class == item.Class && mode == BacklogRecoveryRetry && item.Status == string(memorystore.JobStatusFailed)
	}
	switch mode {
	case BacklogRecoveryRetry:
		return item.Retryable
	case BacklogRecoveryDeadLetter:
		return item.DeadLetter
	default:
		return false
	}
}

func backlogKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "phase1_extract", "phase1_extract/v2", "phase1_rollup", "phase2_consolidate", "summary_rebuild":
		return true
	default:
		return false
	}
}

func classifyBacklogJob(job memorystore.JobDiagnostic) MemoryBacklogItem {
	item := MemoryBacklogItem{
		JobID:       job.ID,
		Kind:        job.Kind,
		Status:      job.Status,
		Attempt:     job.Attempt,
		MaxAttempts: job.MaxAttempts,
	}
	if job.Status == string(memorystore.JobStatusDeadLetter) {
		item.Class = BacklogClassDeadLetter
		item.SuggestedAction = "inspect"
		item.DeadLetter = true
		return item
	}
	errorText := strings.ToLower(strings.TrimSpace(job.LastError))
	fields := strings.Fields(errorText)
	switch {
	case errorText == "" && job.Status == string(memorystore.JobStatusPending):
		item.Class = BacklogClassReady
		item.SuggestedAction = "run"
	case errorText == "" && job.Status == string(memorystore.JobStatusRunning):
		item.Class = BacklogClassRunning
		item.SuggestedAction = "wait"
	case (job.Kind == "phase1_extract/v2" || job.Kind == "phase1_extract") &&
		slices.Contains(fields, "stage=extraction") &&
		(slices.Contains(fields, "http_status=404") || slices.Contains(fields, "error_class=provider_route")):
		// Includes older rows persisted as error_class=request http_status=404.
		item.Class = BacklogClassProviderRoute
		item.SuggestedAction = "verify_route_then_retry"
	case strings.Contains(errorText, "job deadline exceeded"),
		strings.Contains(errorText, "deadline exceeded"),
		strings.Contains(errorText, "context deadline"):
		item.Class = BacklogClassDeadline
		item.SuggestedAction = "retry"
		item.Retryable = true
	case strings.Contains(errorText, "invalid extraction json"),
		strings.Contains(errorText, "invalid_json"),
		strings.Contains(errorText, "unexpected end of json"):
		item.Class = BacklogClassInvalidJSON
		item.SuggestedAction = "retry"
		item.Retryable = true
	case strings.Contains(errorText, "truncated"):
		item.Class = BacklogClassTruncated
		item.SuggestedAction = "retry"
		item.Retryable = true
	case strings.Contains(errorText, "incomplete window"),
		strings.Contains(errorText, "incomplete transcript"):
		item.Class = BacklogClassIncomplete
		item.SuggestedAction = "retry"
		item.Retryable = true
	case strings.Contains(errorText, "unauthorized"),
		strings.Contains(errorText, "forbidden"),
		strings.Contains(errorText, "authentication"),
		strings.Contains(errorText, "401"),
		strings.Contains(errorText, "403"):
		item.Class = BacklogClassAuth
		item.SuggestedAction = "dead_letter"
		item.DeadLetter = true
	case strings.Contains(errorText, "source changed"),
		strings.Contains(errorText, "generation mismatch"),
		strings.Contains(errorText, "session purge"),
		strings.Contains(errorText, "source missing"),
		strings.Contains(errorText, "no such session"):
		item.Class = BacklogClassSourceInvalid
		item.SuggestedAction = "dead_letter"
		item.DeadLetter = true
	default:
		item.Class = BacklogClassUnknown
		item.SuggestedAction = "inspect"
	}
	return item
}

func (report MemoryBacklogReport) SummaryLine() string {
	return fmt.Sprintf(
		"memory backlog: scanned=%d retryable=%d dead_letters=%d limit=%d",
		report.Scanned, report.Retryable, report.DeadLetters, report.Limit,
	)
}
