package agentcoord

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

// JobView is derived from current and previously delivered tool receipts,
// never from a mutable manager snapshot. Offset covers a contiguous prefix.
type JobView struct {
	Handle      string
	Offset      int64
	Delivered   bool
	Unavailable bool
}

type PromptDelivery struct {
	Seq  int64
	Body string
	Job  *agentmailbox.Message // nil for a contiguous group of child reports
}

func isJobReport(m agentmailbox.Message) bool {
	return m.ChildID == "" && m.TaskID != "" && m.ResultRef == "background_job:"+m.TaskID &&
		(m.Kind == agentmailbox.KindTerminal || m.Kind == agentmailbox.KindProgress)
}

// Never promote a command, summary or stdout to developer instructions.
// job_output owns the actual exit code and the byte-addressable output.
func (v JobView) handle(m agentmailbox.Message) string {
	if v.Handle != "" {
		return v.Handle
	}
	return m.TaskID
}

func (v JobView) readAction(m agentmailbox.Message) string {
	return fmt.Sprintf("job_output job_id=%s offset=%d", v.handle(m), v.Offset)
}

func (v JobView) render(m agentmailbox.Message) string {
	if v.Delivered {
		return ""
	}
	state := fmt.Sprintf("[Background job] job_id=%s status=%s", v.handle(m), m.Status)
	if m.ErrorClass != "" {
		state += " error_class=" + m.ErrorClass
	}
	if m.Kind == agentmailbox.KindProgress {
		state += ". Automatic shell wait budget reached; not canceled. You may report progress. Do not restart or claim success."
	}
	if v.Unavailable {
		return state + " Output reader unavailable; do not infer the command result."
	}
	return state + " Read with " + v.readAction(m) + "; check exit_code and follow next_offset."
}

// ErrRequiredJobOutputUnread vetoes finalization even when the terminal
// notification itself has already been acknowledged.
var ErrRequiredJobOutputUnread = errors.New("required background job output was not consumed")

// JobOutputRecovery tracks what was missing at the last reminder. Compare
// real IDs and byte positions, not aliases, report order or prompt clipping.
type JobOutputRecovery struct {
	unread map[string]int64
}

// Awaiting matches the manager ID in a tool receipt, not its display alias.
func (r JobOutputRecovery) Awaiting(jobID string) bool {
	_, ok := r.unread[jobID]
	return ok
}

// RequiredOutputPrompt allows another reminder only if an outstanding job
// was delivered or its contiguous prefix advanced since the last reminder.
func (d Decision) RequiredOutputPrompt(view func(agentmailbox.Message) JobView, recovery *JobOutputRecovery, canRetry bool) (string, error) {
	if !canRetry {
		return "", d.CheckRequiredOutput(view, "step limit reached")
	}
	return d.requiredOutputPrompt(view, recovery, "")
}

// CheckRequiredOutput applies the same gate on exits where the model cannot
// receive another reminder. Do not arm a recovery attempt on this path.
func (d Decision) CheckRequiredOutput(view func(agentmailbox.Message) JobView, reason string) error {
	_, err := d.requiredOutputPrompt(view, &JobOutputRecovery{}, reason)
	return err
}

func (d Decision) requiredOutputPrompt(view func(agentmailbox.Message) JobView, recovery *JobOutputRecovery, stopReason string) (string, error) {
	var actions strings.Builder
	var first string
	advanced := len(recovery.unread) == 0
	unread := make(map[string]int64)
	for _, report := range d.jobReports {
		state := view(report)
		id := report.TaskID
		if offset, asked := recovery.unread[id]; asked && (state.Delivered || state.Offset > offset) {
			advanced = true
		}
		if state.Delivered {
			continue
		}
		if state.Unavailable {
			return "", fmt.Errorf("%w: job_output unavailable job_id=%s offset=%d", ErrRequiredJobOutputUnread, id, state.Offset)
		}
		if first == "" {
			first = id
		}
		unread[id] = state.Offset
		if stopReason == "" && actions.Len() < maxParentMailboxPromptBytes {
			actions.WriteString("\n" + state.readAction(report))
		}
	}
	if len(unread) == 0 {
		recovery.unread = nil
		return "", nil
	}
	if stopReason == "" && !advanced {
		stopReason = "no read progress"
	}
	if stopReason != "" {
		return "", fmt.Errorf("%w: %s; job_id=%s offset=%d (%d unread)", ErrRequiredJobOutputUnread, stopReason, first, unread[first], len(unread))
	}
	recovery.unread = unread
	return "Required background results are unread. Before finalizing, check exit_code and follow next_offset to the end. Do not restart the commands:" + actions.String(), nil
}

// UnreadDeliveries splits the single ordered cursor into typed prompt rows.
// Empty bodies are receipts, not permission to skip the durable commit.
func (c *ParentCoordinator) UnreadDeliveries(ctx context.Context, sessionID string, afterSeq int64, view func(agentmailbox.Message) JobView) ([]PromptDelivery, error) {
	page, err := c.unreadAfter(ctx, sessionID, afterSeq)
	if err != nil {
		return nil, err
	}
	var rows []PromptDelivery
	budget := maxParentMailboxPromptBytes
	for len(page) > 0 && budget > 0 {
		var row PromptDelivery
		if isJobReport(page[0]) {
			job := &page[0]
			var state JobView
			if view != nil {
				state = view(*job)
			}
			row = PromptDelivery{Seq: job.Seq, Body: state.render(*job), Job: job}
			page = page[1:]
		} else {
			n := 1
			for n < len(page) && !isJobReport(page[n]) {
				n++
			}
			row.Body, row.Seq = (ParentSnapshot{Unread: page[:n]}).renderWindow(budget)
			if row.Seq != page[n-1].Seq {
				return append(rows, row), nil // never step over a truncated child group
			}
			page = page[n:]
		}
		rows = append(rows, row)
		budget -= len(row.Body)
	}
	return rows, nil
}
