package historyguard

import "maps"

// JobOutputProgress belongs to RequestProgress.SessionID and one actor turn.
// Keys are manager job IDs, never the model's session-local display aliases.
type JobOutputProgress struct {
	TurnID string                      `json:"turn_id"`
	Jobs   map[string]JobOutputReceipt `json:"jobs,omitempty"`
}

// Offset is a contiguous prefix delivered on successful requests. Only a
// job_output page at the exact EOF can supply terminal evidence for that
// offset. Keep neither the command nor any of the output in session context.
type JobOutputReceipt struct {
	Offset         int64  `json:"offset"`
	TerminalStatus string `json:"terminal_status,omitempty"`
	ExitCode       *int   `json:"exit_code,omitempty"`
}

// ForTurn fences old receipts before a request or pre-turn checkpoint. Keep
// the new scope even if empty so a stale save cannot refill it.
func (p RequestProgress) ForTurn(turnID string) RequestProgress {
	if p.JobOutputs.TurnID != "" && p.JobOutputs.TurnID != turnID {
		p.JobOutputs = JobOutputProgress{TurnID: turnID}
	}
	return p
}

// Merge whole receipts, never pair a later cursor with an earlier exit.
// The caller has already selected the authoritative revision and window.
func (p JobOutputProgress) merge(other JobOutputProgress) JobOutputProgress {
	if p.TurnID == "" {
		return other
	}
	if p.TurnID != other.TurnID || len(other.Jobs) == 0 {
		return p
	}
	if len(p.Jobs) == 0 {
		return other
	}
	var merged map[string]JobOutputReceipt
	for id, receipt := range other.Jobs {
		old, ok := p.Jobs[id]
		if ok && (old.Offset > receipt.Offset || old.Offset == receipt.Offset &&
			(old.TerminalStatus != "" || receipt.TerminalStatus == "")) {
			continue
		}
		if merged == nil {
			merged = maps.Clone(p.Jobs)
		}
		merged[id] = receipt
	}
	if merged != nil {
		p.Jobs = merged
	}
	return p
}
