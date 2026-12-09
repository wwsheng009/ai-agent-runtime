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
