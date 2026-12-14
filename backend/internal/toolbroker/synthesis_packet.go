package toolbroker

import "strings"

const (
	// ContinueParentWorkNextAction releases a child wait without deciding
	// whether the parent's own task is complete.
	ContinueParentWorkNextAction = "continue_parent_work"
	synthesisSummaryLimit        = 1200
	// SynthesisChildLimit bounds the compact packet; full outputs remain in the
	// wait result / task capsule.
	SynthesisChildLimit = 16
)

// SynthesisChildResult is the bounded per-child projection used by the parent
// synthesis phase. Full child output stays in the wait result; this packet is
// deliberately small enough to be injected into a resume mailbox.
type SynthesisChildResult struct {
	TaskID            string   `json:"task_id,omitempty"`
	SessionID         string   `json:"session_id,omitempty"`
	Status            string   `json:"status,omitempty"`
	DurationMs        int64    `json:"duration_ms,omitempty"`
	Summary           string   `json:"summary,omitempty"`
	ResultDisposition string   `json:"result_disposition,omitempty"`
	Error             string   `json:"error,omitempty"`
	ArtifactRef       string   `json:"artifact_ref,omitempty"`
	RouteWarnings     []string `json:"route_warnings,omitempty"`
}

// SynthesisJobResult keeps process exit semantics separate from child sessions.
type SynthesisJobResult struct {
	JobID    string `json:"job_id"`
	Status   string `json:"status"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Error    string `json:"error,omitempty"`
}

// SynthesisPacket is the shared resume/synthesis contract for subagent_wait and
// batch completion mailboxes. It tells the parent what completed and in what
// order. Receiving child results never decides the parent's lifecycle.
type SynthesisPacket struct {
	BatchID         string                 `json:"batch_id,omitempty"`
	Status          string                 `json:"status,omitempty"`
	TaskCount       int                    `json:"task_count,omitempty"`
	CompletedCount  int                    `json:"completed_count,omitempty"`
	FailedCount     int                    `json:"failed_count,omitempty"`
	CanceledCount   int                    `json:"canceled_count,omitempty"`
	TimedOutCount   int                    `json:"timed_out_count,omitempty"`
	ElapsedMs       int64                  `json:"elapsed_ms,omitempty"`
	CompletionOrder []string               `json:"completion_order,omitempty"`
	Children        []SynthesisChildResult `json:"children,omitempty"`
	Jobs            []SynthesisJobResult   `json:"jobs,omitempty"`
	NextAction      string                 `json:"next_action,omitempty"`
	Truncated       bool                   `json:"truncated,omitempty"`
}

func isLegacyChildFinalizationAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "finalize", "synthesize_and_finalize":
		return true
	default:
		return false
	}
}

// synthesisStatusClass maps a child status onto the packet's coarse buckets
// through the shared execution vocabulary, so the wait/synthesis packet cannot
// classify a status differently from the parent join or the UI projection.
//
// One deliberate exception stays visible here: "skipped" means the child never
// ran (dependency failed), which this packet has always reported under canceled.
func synthesisStatusClass(status string) string {
	lower := strings.ToLower(strings.TrimSpace(status))
	// Legacy spellings that predate the shared vocabulary stay explicit before
	// the lookup. They are task/session-only words, not execution states:
	//   - "idle" is a child session that finished and went back to idle — it is
	//     a COMPLETED child in a synthesis packet (a subagent_wait that saw
	//     "idle" must count the child as ready, not pending). Mapping it through
	//     the runtime vocabulary would turn it into ExecutionPending and leave
	//     the parent turn waiting forever.
	//   - "complete"/"success" are normal-completion aliases.
	//   - "failure"/"error"/"failed_with_result" are failure aliases.
	//   - "skipped" is work that never ran (dependency failed).
	switch lower {
	case "idle", "complete", "success":
		return "completed"
	case "failure", "error", "failed_with_result":
		return "failed"
	case "skipped", "cancelled":
		return "canceled"
	}
	switch lower {
	case "succeeded", "completed", "completed_with_failures":
		return "completed"
	case "failed", "rejected", "abandoned":
		return "failed"
	case "canceled", "cancelled", "orphaned", "superseded":
		return "canceled"
	case "timed_out":
		return "timed_out"
	default:
		return "pending"
	}
}

func truncateSynthesisSummary(value string) string {
	value = strings.TrimSpace(value)
	runes := []rune(value)
	if len(runes) <= synthesisSummaryLimit {
		return value
	}
	return string(runes[:synthesisSummaryLimit]) + "…"
}

func firstNonEmptySynthesisValue(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
