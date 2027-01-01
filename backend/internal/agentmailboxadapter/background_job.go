package agentmailboxadapter

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// DeliverBackgroundJobReport shares the exact read and projection policy
// between live events and restart replay in both hosts. Never enqueue a
// synthetic empty result on a failed read: the outbox payload is immutable.
func DeliverBackgroundJobReport(ctx context.Context, store agentmailbox.Store, manager *background.Manager, job background.Job) error {
	if !background.IsTerminalStatus(job.Status) {
		return nil
	}
	tail, err := manager.ReadOutputTailWindowWithRetry(ctx, job.ID, agentmailbox.DefaultMaxResultBodyBytes, 3, 50*time.Millisecond)
	if err != nil {
		return fmt.Errorf("read terminal output: %w", err)
	}
	report, ok, err := BackgroundJobReport(job, tail.Text)
	if err != nil || !ok {
		return err
	}
	report.Partial = report.Partial || tail.Truncated
	return agentmailbox.EnqueueOrAppend(ctx, store, report)
}

func BackgroundJobReport(job background.Job, output string) (agentmailbox.Message, bool, error) {
	kind, status, ok := backgroundJobMessageStatus(job.Status)
	if !ok {
		return agentmailbox.Message{}, false, nil
	}
	jobID := strings.TrimSpace(job.ID)
	origin := background.JobOriginFromMetadata(job.Metadata)
	parentSessionID := strings.TrimSpace(origin.ParentSessionID)
	if parentSessionID == "" {
		parentSessionID = strings.TrimSpace(job.SessionID)
	}
	if parentSessionID == "" || jobID == "" {
		return agentmailbox.Message{}, false, fmt.Errorf("agentmailboxadapter: parent session and job id are required")
	}
	finishedAt := time.Time{}
	if job.FinishedAt != nil {
		finishedAt = job.FinishedAt.UTC()
	}
	if finishedAt.IsZero() {
		finishedAt = time.Now().UTC()
	}
	exit := ""
	if job.ExitCode != nil {
		exit = strconv.Itoa(*job.ExitCode)
	}
	resultVersion := strings.Join([]string{
		string(job.Status),
		exit,
		finishedAt.Format(time.RFC3339Nano),
		fmt.Sprintf("%d", job.StateVersion),
	}, ":")
	messageID := agentmailbox.StableMessageID(jobID, "", job.StateVersion, kind, status, resultVersion)

	summaryParts := make([]string, 0, 4)
	if command := strings.TrimSpace(job.Command); command != "" {
		summaryParts = append(summaryParts, "command: "+oneLine(command))
	}
	summaryParts = append(summaryParts, "status: "+string(job.Status))
	if exit != "" {
		summaryParts = append(summaryParts, "exit_code: "+exit)
	}
	if message := strings.TrimSpace(job.Message); message != "" {
		summaryParts = append(summaryParts, oneLine(message))
	}
	summary := clipMailboxSummary(strings.Join(summaryParts, "; "))
	body, partial := backgroundJobBody(job, output)
	errorClass := backgroundJobErrorClass(job)

	msg := agentmailbox.Message{
		MessageID:       messageID,
		ParentSessionID: parentSessionID,
		OriginTurnID:    strings.TrimSpace(origin.ParentTurnID),
		TaskID:          jobID,
		DisplayName:     truncateRunes(oneLine(job.Command), 80),
		Kind:            kind,
		Status:          status,
		Summary:         summary,
		ResultRef:       "background_job:" + jobID,
		ResultBody:      body,
		Partial:         partial,
		ErrorClass:      errorClass,
		CreatedAt:       finishedAt,
	}
	normalized, err := msg.Normalize()
	if err != nil {
		return agentmailbox.Message{}, false, err
	}
	return normalized, true, nil
}

// BindRequiredTasks wires both hosts to the same turn-scoped ledgers.
// Preserve job provenance in the original read, not another lookup per poll.
func BindRequiredTasks(c *agentcoord.ParentCoordinator, batches subagentbatch.BatchStore, manager func() *background.Manager) {
	c.Required = func(ctx context.Context, parent, turn string) ([]string, error) {
		ids, err := subagentbatch.ListRequiredTaskIDsForTurn(ctx, batches, parent, turn)
		if err != nil {
			return nil, err
		}
		if required, ok := c.Mailbox.(agentmailbox.RequiredTaskStore); ok {
			children, err := required.ListRequiredTasks(ctx, parent, turn)
			if err != nil {
				return nil, err
			}
			ids = append(ids, children...)
		}
		return ids, nil
	}
	c.RequiredJobs = func(ctx context.Context, parent, turn string) ([]agentcoord.RequiredJob, error) {
		if manager == nil {
			return nil, nil
		}
		return requiredJobs(ctx, manager(), parent, turn)
	}
}

// Only a simple executable name may enter the durable wait event, never
// command arguments, assignments, scripts, paths or terminal control codes.
var simpleJobCommand = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.+-]{0,47}([ \t]|$)`)

func requiredJobs(ctx context.Context, manager *background.Manager, parentSessionID, turnID string) ([]agentcoord.RequiredJob, error) {
	parentSessionID = strings.TrimSpace(parentSessionID)
	turnID = strings.TrimSpace(turnID)
	if manager == nil || parentSessionID == "" || turnID == "" {
		return nil, nil
	}
	jobs, err := manager.ListJobs(ctx, background.JobFilter{
		SessionID:      parentSessionID,
		RequiredTurnID: turnID,
	})
	if err != nil {
		return nil, err
	}
	out := make([]agentcoord.RequiredJob, 0, len(jobs))
	seen := make(map[string]bool)
	for _, job := range jobs {
		jobID := strings.TrimSpace(job.ID)
		if jobID == "" || seen[jobID] {
			continue
		}
		origin := background.JobOriginFromMetadata(job.Metadata)
		if !strings.EqualFold(origin.FinalizationPolicy, string(background.JobPolicyRequired)) {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(origin.ParentTurnID), turnID) {
			continue
		}
		seen[jobID] = true
		item := agentcoord.RequiredJob{
			ID: jobID, Status: string(job.Status), StartedAt: job.CreatedAt,
			CommandName: strings.TrimSpace(simpleJobCommand.FindString(strings.TrimSpace(job.Command))),
		}
		if job.StartedAt != nil {
			item.StartedAt = *job.StartedAt
		}
		if !background.IsTerminalStatus(job.Status) {
			raw, _ := job.Metadata[background.JobMetadataShellWaitUntil].(string)
			item.WaitUntil, _ = time.Parse(time.RFC3339Nano, raw)
		}
		out = append(out, item)
	}
	return out, nil
}

// JobOutputAtEnd can be checked before the terminal report arrives. A
// legacy page without byte counts needs the actual body for comparison
// and cannot be reduced to a durable cursor.
func JobOutputAtEnd(output background.TaskOutputResult) bool {
	_, _, ok := jobOutputTerminal(output)
	return ok && output.NextOffset == output.TotalOutputBytes &&
		(output.TotalOutputBytes > 0 || output.TotalOutputBytes == 0 && output.Output == "")
}

func jobOutputTerminal(output background.TaskOutputResult) (agentmailbox.Kind, agentmailbox.Status, bool) {
	kind, status, terminal := backgroundJobMessageStatus(background.JobStatus(output.Status))
	return kind, status, terminal && output.JobID != "" &&
		(status != agentmailbox.StatusCompleted || output.ExitCode != nil)
}

func JobOutputCoversReport(output background.TaskOutputResult, report agentmailbox.Message) bool {
	kind, status, terminal := jobOutputTerminal(output)
	if !terminal || report.Kind != kind || report.Status != status || report.ResultRef != "background_job:"+report.TaskID {
		return false
	}
	if output.TotalOutputBytes > 0 {
		return output.NextOffset == output.TotalOutputBytes
	}
	return report.ResultBody == "" || strings.HasSuffix(strings.TrimSpace(output.Output), report.ResultBody)
}

func backgroundJobMessageStatus(status background.JobStatus) (agentmailbox.Kind, agentmailbox.Status, bool) {
	switch status {
	case background.StatusCompleted:
		return agentmailbox.KindTerminal, agentmailbox.StatusCompleted, true
	case background.StatusFailed, background.StatusOrphaned, background.StatusExpired:
		return agentmailbox.KindTerminal, agentmailbox.StatusFailed, true
	case background.StatusTimedOut:
		return agentmailbox.KindTerminal, agentmailbox.StatusTimedOut, true
	case background.StatusCancelled, background.StatusInterrupted, background.StatusAbandoned:
		return agentmailbox.KindTerminal, agentmailbox.StatusCanceled, true
	default:
		return "", "", false
	}
}

func backgroundJobErrorClass(job background.Job) string {
	switch job.Status {
	case background.StatusCompleted:
		if job.ExitCode != nil && *job.ExitCode != 0 {
			// A non-zero process exit is deliberately still a completed
			// background job, but it is not a successful command result. Keep
			// the lifecycle status stable for TurnGate and expose the outcome
			// explicitly to the model.
			return "non_zero_exit"
		}
		return ""
	case background.StatusFailed:
		return "background_job_failed"
	case background.StatusTimedOut:
		return "timeout"
	case background.StatusCancelled, background.StatusInterrupted, background.StatusAbandoned:
		return "canceled"
	case background.StatusOrphaned:
		return "orphaned"
	case background.StatusExpired:
		return "expired"
	default:
		return "background_job_error"
	}
}

func backgroundJobBody(job background.Job, output string) (string, bool) {
	// ReadOutputTail strips CR/LF. Compare the raw count to the raw budget,
	// not to display length. Exactly filling the window is not truncation.
	const limit = agentmailbox.DefaultMaxResultBodyBytes
	ledger, _ := job.OutputDrain()
	partial := ledger.AbsorbedBytes > limit
	if len(output) > limit {
		output = output[len(output)-limit:]
		for len(output) > 0 && !utf8.RuneStart(output[0]) {
			output = output[1:]
		}
		partial = true
	}
	// Conversion to display text can expand invalid bytes. Apply the final
	// budget to valid UTF-8 and always keep the verdict at the end.
	body := strings.TrimSpace(strings.ToValidUTF8(output, "�"))
	for len(body) > limit {
		_, size := utf8.DecodeRuneInString(body)
		body = body[size:]
		partial = true
	}
	return body, partial
}

func oneLine(value string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
}
