package agentcoord

import (
	"context"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

// RequiredJob is the host's turn-scoped projection, never a raw command.
// WaitUntil is zero for explicit jobs and jobs already awaiting terminal delivery.
type RequiredJob struct {
	ID          string
	CommandName string
	Status      string
	StartedAt   time.Time
	WaitUntil   time.Time
}

type jobWaits struct {
	pending []RequiredJob
	notices []agentmailbox.Message
	unread  bool
}

// A promoted command outliving its wait budget must still be reported to
// the model before the turn can finish. A real terminal always wins, and a
// generic progress update can never substitute for the budget notice.
func (w *jobWaits) evaluate(parent, turn string, required []string, jobs []RequiredJob, latest map[string]agentmailbox.Message, consumed int64, now time.Time) []string {
	var released map[string]bool
	for _, job := range jobs {
		report := latest[job.ID]
		if report.Kind == agentmailbox.KindTerminal {
			continue
		}
		if !job.WaitUntil.IsZero() && !now.Before(job.WaitUntil) && report.Kind != agentmailbox.KindAttention {
			notice := job.waitNotice(parent, turn)
			switch {
			case report.Kind != agentmailbox.KindProgress || report.OriginTurnID != turn || report.MessageID != notice.MessageID:
				w.notices = append(w.notices, notice)
			case report.Seq > consumed:
				w.unread = true
			default:
				if released == nil {
					released = make(map[string]bool)
				}
				released[job.ID] = true
				continue
			}
		}
		w.pending = append(w.pending, job)
	}
	if len(released) == 0 {
		return required
	}
	remaining := required[:0]
	for _, id := range required {
		if !released[id] {
			remaining = append(remaining, id)
		}
	}
	return remaining
}

func (w jobWaits) annotate(d *Decision, consumed int64) {
	d.PendingJobs = w.pending
	d.shellNotices = w.notices
	if len(d.Attention) != 0 || len(w.pending) == 0 {
		return
	}
	if len(w.pending) == len(d.Pending) {
		d.Reason = "background_job_pending"
	} else {
		d.Reason = "pending_tasks"
	}
	if w.unread {
		d.WakeSeq = consumed + 1
	}
}

func (j RequiredJob) waitNotice(parent, turn string) agentmailbox.Message {
	const kind, status = agentmailbox.KindProgress, agentmailbox.StatusRunning
	version := "shell_wait_until:" + turn + ":" + j.WaitUntil.UTC().Format(time.RFC3339Nano)
	return agentmailbox.Message{
		MessageID:       agentmailbox.StableMessageID(j.ID, "", 0, kind, status, version),
		ParentSessionID: parent,
		OriginTurnID:    turn,
		TaskID:          j.ID,
		Kind:            kind,
		Status:          status,
		CreatedAt:       j.WaitUntil,
		ResultRef:       "background_job:" + j.ID,
		Summary:         "Automatic shell wait budget reached. No terminal result yet. The command was not canceled. You may finish the turn with a progress update; do not claim success or restart the command. Use job_output if the result is essential.",
	}
}

func (d Decision) HasShellWaitNotices() bool {
	return len(d.shellNotices) != 0
}

// PublishShellWaitNotices runs only on the parked actor, not during read-only
// gate checks. A retry uses the same ID and timestamp, even after restart.
func (d Decision) PublishShellWaitNotices(ctx context.Context, store agentmailbox.Store) error {
	for _, notice := range d.shellNotices {
		if _, _, err := store.Append(ctx, notice); err != nil {
			return err
		}
	}
	return nil
}
