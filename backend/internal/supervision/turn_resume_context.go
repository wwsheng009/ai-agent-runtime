package supervision

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// taskCountProbeCap bounds how many task rows one batch may contribute to a
// resume payload. The counts are the point (they explain "3 done"); the failure
// list is bounded separately by the resume budget.
const taskCountProbeCap = 200

// NewTurnResumeDeliveryContext keeps host adapters identical for both settlement
// and decision-only resumes. Attention must never prove result consumption.
func NewTurnResumeDeliveryContext(ctx context.Context, store subagentbatch.BatchStore, delivery ResumeDelivery) *ResumeContext {
	rc := NewTurnResumeContext(ctx, store, delivery.Record, delivery.Views, delivery.Verdict, delivery.Partial, delivery.Delta)
	if delivery.Attention != "" {
		rc.Attention = delivery.Attention
		rc.Terminal = false
		rc.Status = string(subagentbatch.TurnStatusNeedsAttention)
		rc.WakeReasons = nil
		rc.Text = formatResumeText(rc, rc.budget)
	}
	return rc
}

// NewTurnResumeContext assembles the same-turn resume payload from the exact
// obligation views the settle decision was made on.
//
// This is the production builder. It exists because the resume payload used to
// be assembled from the *session-wide* ledger (or not at all when no
// ResumeBuilder was wired): the delivered prompt then carried no obligation
// rows, so BuildAgentSessionResumePrompt could never declare the
// results-consumption receipt ready, the parked turn was re-parked at every
// run end, and the session rendered "Waiting for subagents" until the bounded
// resume budget ran out.
//
// The views passed here are already scoped to one parked turn and come from
// the same join that decided terminality, so TotalCount/PendingCount and the
// per-obligation rows can never describe a different segment of work.
func NewTurnResumeContext(
	ctx context.Context,
	store subagentbatch.BatchStore,
	record *subagentbatch.TurnSuspension,
	views []subagentbatch.ObligationView,
	verdict subagentbatch.TurnJoinVerdict,
	partial bool,
	delta []subagentbatch.ObligationView,
) *ResumeContext {
	rc := &ResumeContext{
		WakeReasons: []string{WakeReasonObligationSettled},
		Partial:     partial,
		budget:      ResumeBudget{},
	}
	if partial {
		rc.WakeReasons = append(rc.WakeReasons, WakeReasonPartialReport)
	}
	if record != nil {
		rc.TurnID = strings.TrimSpace(record.TurnID)
		rc.ParentSessionID = strings.TrimSpace(record.SessionID)
		rc.RootScopeID = strings.TrimSpace(record.RootScopeID)
		rc.EpisodeID = strings.TrimSpace(record.EpisodeID)
		rc.SettlementIdentity = record.SettlementIdentity()
		rc.ParkedAt = record.ParkedAt
		rc.Epoch = record.Epoch
	}
	refs, failures, artifacts, truncated, droppedRefs := resumeRefsFromViews(ctx, store, record, views, rc.budget.withDefaults().MaxItems)
	rc.Obligations = refs
	rc.Failures = failures
	rc.ArtifactRefs = artifacts
	rc.TotalCount = len(views)
	rc.PendingCount = rc.TotalCount - verdict.Terminal
	if rc.PendingCount < 0 {
		rc.PendingCount = 0
	}
	// Terminal is the strict verdict: every listed obligation must be readable
	// and terminal. A vanished batch or an unwired reader is not completion.
	rc.Terminal = !partial && verdict.AllTerminal(true)
	rc.Status = aggregateObligationStatus(rc.Obligations, rc.Terminal)
	if partial {
		for _, view := range delta {
			rc.NewlyTerminal = append(rc.NewlyTerminal, ObligationRef{
				ID:       view.ID,
				Kind:     view.Kind,
				State:    string(view.State),
				Terminal: view.Terminal,
			})
		}
	}
	// Only a dropped obligation row makes the ledger incomplete. Bounded
	// failure/artifact lists are a display concern and must never keep the
	// results-consumption gate closed.
	rc.Truncated = droppedRefs
	rc.detailTruncated = truncated
	rc.Text = formatResumeText(rc, rc.budget)
	return rc
}

// resumeRefsFromViews converts the join views into the resume projection rows,
// enriching batch rows with their task counts so the resumed parent sees
// "3 tasks, 3 completed" instead of only a batch id.
func resumeRefsFromViews(
	ctx context.Context,
	store subagentbatch.BatchStore,
	record *subagentbatch.TurnSuspension,
	views []subagentbatch.ObligationView,
	maxItems int,
) ([]ObligationRef, []FailureItem, []string, bool, bool) {
	if len(views) == 0 {
		return nil, nil, nil, false, false
	}
	if maxItems <= 0 {
		maxItems = DefaultConfig().DigestMaxItems
	}
	parentTurnID := ""
	if record != nil {
		parentTurnID = strings.TrimSpace(record.TurnID)
	}
	refs := make([]ObligationRef, 0, len(views))
	failures := make([]FailureItem, 0, 4)
	artifacts := make([]string, 0, 4)
	truncated := false
	droppedRefs := false
	for _, view := range views {
		if len(refs) >= maxItems {
			droppedRefs = true
			break
		}
		summary, _ := truncateAgentSessionResumeSummary(view.Summary, 240)
		ref := ObligationRef{
			ID:             view.ID,
			Kind:           view.Kind,
			ParentTurnID:   parentTurnID,
			State:          string(view.State),
			Terminal:       view.Terminal,
			ResultSummary:  summary,
			LastProgressAt: view.LastProgressAt,
		}
		if view.ResultRef != "" {
			ref.ArtifactRefs = append(ref.ArtifactRefs, view.ResultRef)
			artifacts = appendUniqueString(artifacts, view.ResultRef)
		}
		if strings.EqualFold(view.Kind, subagentbatch.ObligationKindBatch) && store != nil {
			counts, taskFailures, taskRefs, taskTruncated := batchResumeCounts(ctx, store, view.ID)
			ref.Total = counts.total
			ref.Completed = counts.completed
			ref.Failed = counts.failed
			ref.Skipped = counts.skipped
			ref.Failures = taskFailures
			ref.ArtifactRefs = append(ref.ArtifactRefs, taskRefs...)
			truncated = truncated || taskTruncated
			for _, taskRef := range taskRefs {
				artifacts = appendUniqueString(artifacts, taskRef)
			}
		}
		refs = append(refs, ref)
		if view.Terminal && view.State != subagentbatch.ObligationSucceeded {
			failures = append(failures, FailureItem{
				ObligationID: view.ID,
				BatchID:      view.ID,
				State:        string(view.State),
				ErrorClass:   view.ErrorClass,
				ErrorCode:    view.ErrorCode,
				Retryable:    view.State == subagentbatch.ObligationFailed || view.State == subagentbatch.ObligationTimedOut,
				ResultRef:    view.ResultRef,
				Summary:      summary,
			})
		}
		for _, item := range ref.Failures {
			failures = append(failures, item)
		}
	}
	if len(artifacts) > maxItems {
		artifacts = artifacts[:maxItems]
		truncated = true
	}
	if len(failures) > maxItems {
		failures = failures[:maxItems]
		truncated = true
	}
	return refs, failures, artifacts, truncated, droppedRefs
}

type batchResumeCountsResult struct {
	total     int
	completed int
	failed    int
	skipped   int
}

// batchResumeCounts reads one batch's task rows for the resume projection. Read
// errors degrade to "no counts" instead of failing the wake: the batch-level
// view already proves terminality.
func batchResumeCounts(
	ctx context.Context,
	store subagentbatch.BatchStore,
	batchID string,
) (batchResumeCountsResult, []FailureItem, []string, bool) {
	var counts batchResumeCountsResult
	if store == nil {
		return counts, nil, nil, false
	}
	tasks, err := store.ListTasks(ctx, strings.TrimSpace(batchID))
	if err != nil {
		return counts, nil, nil, false
	}
	truncated := false
	if len(tasks) > taskCountProbeCap {
		tasks = tasks[:taskCountProbeCap]
		truncated = true
	}
	failures := make([]FailureItem, 0, 2)
	artifacts := make([]string, 0, 2)
	for _, task := range tasks {
		counts.total++
		if task.ArtifactRef != "" {
			artifacts = appendUniqueString(artifacts, task.ArtifactRef)
		}
		switch task.Status {
		case subagentbatch.TaskSucceeded:
			counts.completed++
		case subagentbatch.TaskSkipped:
			counts.skipped++
		case subagentbatch.TaskFailed, subagentbatch.TaskFailedWithResult,
			subagentbatch.TaskTimedOut, subagentbatch.TaskCanceled:
			counts.failed++
			failures = append(failures, FailureItem{
				ObligationID: strings.TrimSpace(batchID),
				BatchID:      strings.TrimSpace(batchID),
				TaskID:       strings.TrimSpace(task.TaskID),
				State:        string(task.Status),
				ErrorClass:   strings.TrimSpace(task.ErrorClass),
				ErrorCode:    strings.TrimSpace(task.ErrorCode),
				Retryable:    task.Status == subagentbatch.TaskFailed || task.Status == subagentbatch.TaskTimedOut,
				ResultRef:    strings.TrimSpace(task.ArtifactRef),
				Summary:      firstNonEmptyString(strings.TrimSpace(task.ErrorCode), strings.TrimSpace(task.ErrorClass)),
			})
		}
	}
	return counts, failures, artifacts, truncated
}
