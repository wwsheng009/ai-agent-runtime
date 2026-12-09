package subagentbatch

import "time"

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
	Version         int64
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
	if hasResult {
		return ResultDispositionAvailable
	}
	// Failed/canceled/timed_out/orphaned are still consumable: the parent must be
	// woken to decide retry/degrade/finish. Only a row that vanished entirely (no
	// status at all) is unavailable.
	return ResultDispositionAvailable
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
// into a batch struct here). Kind maps 1:1 to the obligation kind.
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
		CreatedAt:       view.UpdatedAt,
		FinishedAt:      finishedAtIfTerminal(view.Terminal, view.UpdatedAt),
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

func finishedAtIfTerminal(terminal bool, at time.Time) *time.Time {
	if !terminal || at.IsZero() {
		return nil
	}
	finished := at
	return &finished
}
