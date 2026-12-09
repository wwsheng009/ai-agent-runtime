package subagentbatch

import (
	"strings"
)

// IsTerminalIdentityStatus reports whether a raw identity/container status is
// terminal. Callers use it only to decide whether a canonical execution read is
// needed; it never substitutes for that read.
func IsTerminalIdentityStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "closed", "stopped", "done", "terminated", "canceled", "cancelled",
		"failed", "timed_out", "timeout", "orphaned", "abandoned", "expired", "stale":
		return true
	default:
		return false
	}
}

// IsLiveExecutionStatus reports whether a raw status still means "executing".
// A live status always wins over a terminal identity/container row.
func IsLiveExecutionStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "rewinding", "waiting_approval", "waiting_input", "active", "queued", "pending":
		return true
	default:
		return false
	}
}

// TerminalOwner names the one record that owns a normalized execution's
// terminal state, so readers and tests assert the single-writer rule instead of
// re-deriving it from status strings.
type TerminalOwner string

const (
	TerminalOwnerBatch         TerminalOwner = "subagent_batches"
	TerminalOwnerAgentSession  TerminalOwner = "session_runtime_state"
	TerminalOwnerTeam          TerminalOwner = "team_runs"
	TerminalOwnerBackgroundJob TerminalOwner = "background_jobs"
)

// ExecutionStatusForAgentSessionEvent maps one agent-session lifecycle event
// type to the normalized execution status. It is the single mapping shared by
// host resolvers so a completed child cannot be reported as running on one host
// and succeeded on another.
func ExecutionStatusForAgentSessionEvent(eventType string) ExecutionStatus {
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case "agent_completed":
		return ExecutionSucceeded
	case "agent_failed":
		return ExecutionFailed
	case "agent_interrupted":
		return ExecutionCanceled
	case "agent_running":
		return ExecutionRunning
	default:
		return ""
	}
}

// ObligationErrorClassForExecution is the single error-class mapping used when a
// resolver projects a non-succeeded terminal execution.
func ObligationErrorClassForExecution(status ExecutionStatus, kind ExecutionKind) string {
	switch status {
	case ExecutionFailed:
		if kind == ExecutionKindAgentSession {
			return "agent_failed"
		}
		return "failed"
	case ExecutionCanceled:
		if kind == ExecutionKindAgentSession {
			return "agent_interrupted"
		}
		return "canceled"
	}
	return ""
}

// ExecutionStatusForTeamStatus is the single mapping from a team-run status to
// the normalized execution vocabulary. Both hosts resolve team obligations
// through it so a done team cannot read as running on one host.
func ExecutionStatusForTeamStatus(status string) ExecutionStatus {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "active", "paused":
		return ExecutionRunning
	case "done", "partially_completed":
		return ExecutionSucceeded
	case "failed":
		return ExecutionFailed
	case "canceled", "cancelled":
		return ExecutionCanceled
	default:
		return ""
	}
}

// ExecutionStatusForBackgroundJobStatus is the single mapping from a background
// job status to the normalized execution vocabulary, so a completed/failed/
// cancelled job reads the same through every host and through the parent join.
func ExecutionStatusForBackgroundJobStatus(status string) ExecutionStatus {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "pending":
		return ExecutionPending
	case "running", "paused":
		return ExecutionRunning
	case "completed":
		return ExecutionSucceeded
	case "failed":
		return ExecutionFailed
	case "timed_out", "expired":
		return ExecutionTimedOut
	case "cancelled", "canceled", "abandoned", "interrupted":
		return ExecutionCanceled
	case "orphaned":
		return ExecutionOrphaned
	default:
		return ""
	}
}

// ExecutionStatusFromTask maps the task store vocabulary onto the normalized
// execution vocabulary. UI/tool adapters must derive from this rather than
// independently deciding which task states count as success/failure/cancel.
func ExecutionStatusFromTask(status TaskStatus) ExecutionStatus {
	switch status {
	case TaskPending, TaskReady:
		return ExecutionPending
	case TaskRunning, TaskParked:
		return ExecutionRunning
	case TaskSucceeded:
		return ExecutionSucceeded
	case TaskFailed, TaskFailedWithResult:
		return ExecutionFailed
	case TaskCanceled, TaskSkipped:
		return ExecutionCanceled
	case TaskTimedOut:
		return ExecutionTimedOut
	default:
		return ""
	}
}

// ExecutionStatusFromRuntimeStatus maps a chat session runtime status onto the
// normalized execution vocabulary. This is the only place a runtime-status
// string becomes an execution status, so live/terminal classification is shared
// with the audit, resolvers and UI projections.
func ExecutionStatusFromRuntimeStatus(status string) ExecutionStatus {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "idle":
		return ExecutionPending
	case "running", "rewinding", "waiting_approval", "waiting_input":
		return ExecutionRunning
	case "stopped", "closed", "canceled", "cancelled", "interrupted":
		return ExecutionCanceled
	case "failed":
		return ExecutionFailed
	case "completed", "succeeded", "done":
		return ExecutionSucceeded
	case "timed_out", "timeout":
		return ExecutionTimedOut
	case "orphaned":
		return ExecutionOrphaned
	default:
		return ""
	}
}

// ChildCompletionClass is the coarse three-way outcome of a finished child
// session. Every host classifies a terminal child into exactly one of these;
// keeping the word list here prevents ProjectAgentCompletion and the
// execution-run finalizer from drifting apart.
type ChildCompletionClass string

const (
	ChildCompletionSucceeded ChildCompletionClass = "succeeded"
	ChildCompletionFailed    ChildCompletionClass = "failed"
	ChildCompletionCanceled  ChildCompletionClass = "canceled"
)

// ClassifyChildCompletion is the single child-completion classifier. It accepts
// every spelling seen at a child terminal boundary (session status, completion
// reason, agent result) and folds them into one of three outcomes. Callers map
// the class to their own severity/event vocabulary; they must not re-list the
// status words.
func ClassifyChildCompletion(status string) ChildCompletionClass {
	lower := strings.ToLower(strings.TrimSpace(status))
	// Task-only aliases are not runtime status values. Keep just these explicit;
	// all runtime spellings flow through ExecutionStatusFromRuntimeStatus below.
	switch lower {
	case "error", "failure", "failed_with_result":
		return ChildCompletionFailed
	case "abandoned", "rejected":
		return ChildCompletionCanceled
	}
	switch ExecutionStatusFromRuntimeStatus(lower) {
	case ExecutionFailed:
		return ChildCompletionFailed
	case ExecutionCanceled:
		return ChildCompletionCanceled
	default:
		// completed/succeeded/done/idle and any other terminal-but-successful
		// spelling all land here, matching the prior "default: success" rule.
		return ChildCompletionSucceeded
	}
}

// TerminalOwnerForKind is the single mapping from execution kind to terminal
// owner. A new kind must be added here rather than special-cased by readers.
func TerminalOwnerForKind(kind ExecutionKind) TerminalOwner {
	switch kind {
	case ExecutionKindAgentSession:
		return TerminalOwnerAgentSession
	case ExecutionKindTeam:
		return TerminalOwnerTeam
	case ExecutionKindBackgroundJob:
		return TerminalOwnerBackgroundJob
	default:
		return TerminalOwnerBatch
	}
}

// ObligationStateFromExecution maps the normalized execution vocabulary onto
// the parent-join vocabulary. This is the only place the two spellings meet, so
// a batch status, a runtime session status and a job status all converge to one
// parent-facing state without any caller re-deriving it.
func ObligationStateFromExecution(status ExecutionStatus) ObligationState {
	switch status {
	case ExecutionPending:
		return ObligationPending
	case ExecutionRunning:
		return ObligationRunning
	case ExecutionSucceeded:
		return ObligationSucceeded
	case ExecutionFailed:
		return ObligationFailed
	case ExecutionCanceled:
		return ObligationCanceled
	case ExecutionTimedOut:
		return ObligationTimedOut
	case ExecutionOrphaned:
		return ObligationOrphaned
	default:
		return ObligationUnknown
	}
}

// ObligationStateFromLiveOrTerminal classifies a raw domain status that may be
// live, terminal, or unknown. It is used by resolvers that only have a raw
// status string (runtime session, team, job) so they never hand the parent a
// hand-rolled guess.
func ObligationStateFromRawStatus(status string, terminalIsSucceeded bool) ObligationState {
	lower := strings.ToLower(strings.TrimSpace(status))
	if IsLiveExecutionStatus(lower) {
		return ObligationRunning
	}
	// Terminal words are checked before the generic terminal guard so a
	// success word ("completed"/"done") maps to succeeded even when the caller
	// did not set terminalIsSucceeded.
	switch lower {
	case "failed", "failed_with_result", "failure", "error":
		return ObligationFailed
	case "canceled", "cancelled", "abandoned":
		return ObligationCanceled
	case "stopped", "closed", "skipped":
		if terminalIsSucceeded {
			return ObligationSucceeded
		}
		return ObligationCanceled
	case "timed_out", "timeout":
		return ObligationTimedOut
	case "orphaned", "stale", "expired", "interrupted":
		return ObligationOrphaned
	case "completed", "complete", "succeeded", "success", "done":
		return ObligationSucceeded
	}
	if !IsTerminalIdentityStatus(lower) {
		return ObligationUnknown
	}
	if terminalIsSucceeded {
		return ObligationSucceeded
	}
	return ObligationUnknown
}
