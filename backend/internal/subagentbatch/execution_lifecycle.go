package subagentbatch

import "strings"

// ExecutionStatus is the single lifecycle vocabulary exposed to parent joins,
// supervision projections, and UI adapters. BatchStatus and other domain
// statuses remain storage details; callers must map through this contract.
type ExecutionStatus string

const (
	ExecutionPending   ExecutionStatus = "pending"
	ExecutionRunning   ExecutionStatus = "running"
	ExecutionSucceeded ExecutionStatus = "succeeded"
	ExecutionFailed    ExecutionStatus = "failed"
	ExecutionCanceled  ExecutionStatus = "canceled"
	ExecutionTimedOut  ExecutionStatus = "timed_out"
	ExecutionOrphaned  ExecutionStatus = "orphaned"
)

// ExecutionIDFromBatch is the canonical identity adapter. It aliases BatchID;
// it never allocates or persists a second execution row.
func ExecutionIDFromBatch(batch *SubagentBatch) string {
	if batch == nil {
		return ""
	}
	return strings.TrimSpace(batch.BatchID)
}

func ExecutionStatusFromBatch(status BatchStatus) ExecutionStatus {
	switch status {
	case BatchQueued, BatchParked:
		return ExecutionPending
	case BatchRunning, BatchPartiallyCompleted:
		return ExecutionRunning
	case BatchCompleted:
		return ExecutionSucceeded
	case BatchFailed:
		return ExecutionFailed
	case BatchCanceled:
		return ExecutionCanceled
	case BatchTimedOut:
		return ExecutionTimedOut
	case BatchOrphaned:
		return ExecutionOrphaned
	default:
		return ExecutionPending
	}
}

// ExecutionTerminal reports whether a normalized execution status is final.
func ExecutionTerminal(status ExecutionStatus) bool {
	switch status {
	case ExecutionSucceeded, ExecutionFailed, ExecutionCanceled, ExecutionTimedOut, ExecutionOrphaned:
		return true
	default:
		return false
	}
}

// ExecutionKind identifies which domain owns the persisted record behind an
// ExecutionID. It documents the one-to-one identity aliasing so no second
// lifecycle row is created for any kind.
type ExecutionKind string

const (
	ExecutionKindBatch         ExecutionKind = "batch"
	ExecutionKindAgentSession  ExecutionKind = "agent_session"
	ExecutionKindTeam          ExecutionKind = "team"
	ExecutionKindBackgroundJob ExecutionKind = "job"
)

// ExecutionIdentity is the explicit identity contract for one execution.
// DomainRecordID is always the domain record's own primary key (BatchID for a
// batch, child SessionID for a lightweight agent, TeamID for a team, JobID for
// a background job). Kind names the owner so readers never have to guess from
// string prefixes and never allocate a second lifecycle row.
type ExecutionIdentity struct {
	Kind            ExecutionKind `json:"kind"`
	DomainRecordID  string        `json:"domain_record_id"`
	RootScopeID     string        `json:"root_scope_id,omitempty"`
	ParentSessionID string        `json:"parent_session_id,omitempty"`
	ParentTurnID    string        `json:"parent_turn_id,omitempty"`
}

// ExecutionIdentityFromObligation maps a turn obligation id to its execution
// identity without consulting any store. The returned Identity is the single
// documented correspondence between obligation ids and execution owners.
func ExecutionIdentityFromObligation(obligationID string) (ExecutionIdentity, bool) {
	trimmed := strings.TrimSpace(obligationID)
	if trimmed == "" {
		return ExecutionIdentity{}, false
	}
	switch {
	case IsAgentSessionObligation(trimmed):
		return ExecutionIdentity{Kind: ExecutionKindAgentSession, DomainRecordID: AgentSessionIDFromObligation(trimmed)}, true
	case IsTeamObligation(trimmed):
		return ExecutionIdentity{Kind: ExecutionKindTeam, DomainRecordID: TeamIDFromObligation(trimmed)}, true
	case IsBackgroundJobObligation(trimmed):
		return ExecutionIdentity{Kind: ExecutionKindBackgroundJob, DomainRecordID: BackgroundJobIDFromObligation(trimmed)}, true
	default:
		return ExecutionIdentity{Kind: ExecutionKindBatch, DomainRecordID: trimmed}, true
	}
}
