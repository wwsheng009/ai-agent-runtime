package subagentbatch

import (
	"strings"
	"time"
)

// ResultDisposition tells a parent whether a terminal execution produced a
// result it is allowed to consume. It is deliberately separate from Status so
// "failed with a readable report" and "failed with nothing" stay distinguishable.
type ResultDisposition string

const (
	// ResultDispositionPending: execution not terminal yet.
	ResultDispositionPending ResultDisposition = "pending"
	// ResultDispositionAvailable: a result/error record the parent may consume.
	ResultDispositionAvailable ResultDisposition = "available"
	// ResultDispositionUnavailable: terminal with nothing to consume (e.g. row
	// vanished, or a failure with no captured reason); the parent join must treat
	// it explicitly rather than assume success.
	ResultDispositionUnavailable ResultDisposition = "unavailable"
)

// ExecutionRecord is the unified read projection of one execution. It is derived
// from the owning domain row by an ExecutionRecordFrom* adapter: it is NOT a
// second persisted table, so there is no dual write. Every consumer that needs a
// cross-kind view (agent list, notification, dynamic status) reads this shape
// instead of re-deriving fields per domain.
type ExecutionRecord struct {
	ExecutionID     string
	RootScopeID     string
	ParentSessionID string
	ParentTurnID    string
	ParentEpisodeID string
	ParentToolCall  string
	Kind            ExecutionKind
	Status          ExecutionStatus
	Disposition     ResultDisposition
	ErrorClass      string
	Summary         string
	ResultRef       string
	CreatedAt       time.Time
	StartedAt       *time.Time
	FinishedAt      *time.Time
	// LastProgressAt is the last observed sign of progress. It is not a
	// lifecycle boundary, so it stays separate from StartedAt/FinishedAt; the
	// resume context consumes it to explain why a turn was woken.
	LastProgressAt time.Time
	Version        int64
}

// DispositionForStatus derives the result disposition from a normalized status
// and whether the owner could supply any result/reason text.
func DispositionForStatus(status ExecutionStatus, hasResult bool) ResultDisposition {
	switch status {
	case ExecutionPending, ExecutionRunning:
		return ResultDispositionPending
	case "", ExecutionStatus("unknown"):
		return ResultDispositionUnavailable
	}
	if ExecutionTerminal(status) && hasResult {
		return ResultDispositionAvailable
	}
	// Result availability is not a resume gate. A terminal execution without
	// captured result evidence still releases the parent to decide what to do.
	return ResultDispositionUnavailable
}

// ExecutionRecordFromBatch derives the unified record from a batch row. BatchID
// is the canonical ExecutionID; nothing is copied into a second table.
func ExecutionRecordFromBatch(batch *SubagentBatch) (ExecutionRecord, bool) {
	if batch == nil {
		return ExecutionRecord{}, false
	}
	status := ExecutionStatusFromBatch(batch.Status)
	summary := firstNonEmptyString(batch.ErrorDetail, batch.CancelReason)
	hasResult := summary != "" || batch.ResultSummaryRef != "" || len(batch.ResultSummary) > 0
	return ExecutionRecord{
		ExecutionID:     ExecutionIDFromBatch(batch),
		RootScopeID:     batch.RootScopeID,
		ParentSessionID: batch.ParentSessionID,
		ParentTurnID:    batch.ParentTurnID,
		ParentEpisodeID: batch.ParentEpisodeID,
		ParentToolCall:  batch.ParentToolCallID,
		Kind:            ExecutionKindBatch,
		Status:          status,
		Disposition:     DispositionForStatus(status, hasResult),
		ErrorClass:      batch.ErrorClass,
		Summary:         summary,
		ResultRef:       batch.ResultSummaryRef,
		CreatedAt:       batch.CreatedAt,
		StartedAt:       batch.StartedAt,
		FinishedAt:      batch.FinishedAt,
		Version:         batch.Version,
	}, true
}

// ExecutionRecordFromView derives the unified record from an already-resolved
// ObligationView (used by non-batch resolvers whose domain rows are not loaded
// into a batch struct here). Lifecycle timestamps stay unknown: the view's
// UpdatedAt is an observation time, not evidence of execution creation or finish.
func ExecutionRecordFromView(view ObligationView, parentSessionID, parentTurnID, parentEpisodeID string) ExecutionRecord {
	// Views use obligation IDs (for example agent_session:<session>), whereas
	// ExecutionRecord must use the owner's primary key. Use the same identity
	// decoder as the join instead of creating another prefixed execution ID.
	identity, _ := ExecutionIdentityFromObligation(view.ID)
	status := ExecutionStatusFromObligationState(view.State)
	hasResult := view.Summary != "" || view.ResultRef != "" || view.ErrorClass != ""
	return ExecutionRecord{
		ExecutionID:     identity.DomainRecordID,
		ParentSessionID: parentSessionID,
		ParentTurnID:    parentTurnID,
		ParentEpisodeID: parentEpisodeID,
		Kind:            identity.Kind,
		Status:          status,
		Disposition:     DispositionForStatus(status, hasResult),
		ErrorClass:      view.ErrorClass,
		Summary:         view.Summary,
		ResultRef:       view.ResultRef,
		LastProgressAt:  view.LastProgressAt,
	}
}

// ObligationViewFromExecutionRecord is the single inverse adapter: the join keeps
// reporting ObligationView, but every value in it is derived from the unified
// record instead of being decided by each host resolver.
func ObligationViewFromExecutionRecord(record ExecutionRecord) ObligationView {
	view := ObligationView{
		ID:             ExecutionObligationID(record.Kind, record.ExecutionID),
		Kind:           ObligationKindForExecution(record.Kind),
		State:          ObligationStateFromExecution(record.Status),
		Terminal:       ExecutionTerminal(record.Status),
		ErrorClass:     record.ErrorClass,
		Summary:        record.Summary,
		ResultRef:      record.ResultRef,
		LastProgressAt: record.LastProgressAt,
	}
	if record.Status == "" {
		view.State = ObligationUnknown
		view.Terminal = false
	}
	return view
}

// ExecutionObligationID is the documented inverse of ExecutionIdentityFromObligation:
// it turns a domain execution key back into the obligation id the turn records.
func ExecutionObligationID(kind ExecutionKind, executionID string) string {
	executionID = strings.TrimSpace(executionID)
	switch kind {
	case ExecutionKindAgentSession:
		return AgentSessionObligationID(executionID)
	case ExecutionKindTeam:
		return TeamObligationID(executionID)
	case ExecutionKindBackgroundJob:
		return BackgroundJobObligationID(executionID)
	default:
		return executionID
	}
}

// ObligationKindForExecution maps an execution kind onto its obligation kind.
func ObligationKindForExecution(kind ExecutionKind) string {
	switch kind {
	case ExecutionKindAgentSession:
		return ObligationKindAgentSession
	case ExecutionKindTeam:
		return ObligationKindTeam
	case ExecutionKindBackgroundJob:
		return ObligationKindBackgroundJob
	default:
		return ObligationKindBatch
	}
}

// ExecutionStatusFromObligationState is the inverse of ObligationStateFromExecution
// so the two vocabularies round-trip through one mapping.
func ExecutionStatusFromObligationState(state ObligationState) ExecutionStatus {
	switch state {
	case ObligationPending:
		return ExecutionPending
	case ObligationRunning:
		return ExecutionRunning
	case ObligationSucceeded:
		return ExecutionSucceeded
	case ObligationFailed:
		return ExecutionFailed
	case ObligationCanceled:
		return ExecutionCanceled
	case ObligationTimedOut:
		return ExecutionTimedOut
	case ObligationOrphaned:
		return ExecutionOrphaned
	default:
		return ""
	}
}
