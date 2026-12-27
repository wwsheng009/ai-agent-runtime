package agentmailboxadapter

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
)

// BackgroundJobReport builds the single model-facing terminal report for a
// required background job. Background jobs no longer produce supervision
// notifications: the mailbox is their only parent-facing completion channel.
//
// output is the already-bounded tail read by the host; an empty output is valid
// (a silent command) and must not turn a successful job into a failed one.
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
	body := clipMailboxBody(output)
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
		Partial:         backgroundJobOutputPartial(job, output),
		ErrorClass:      errorClass,
		CreatedAt:       finishedAt,
	}
	normalized, err := msg.Normalize()
	if err != nil {
		return agentmailbox.Message{}, false, err
	}
	return normalized, true, nil
}

// RequiredJobIDs returns the required background job ids recorded for one
// parent turn. The mailbox TaskID is the job id, so the TurnGate can evaluate
// job and child reports through the same immutable-message contract.
func RequiredJobIDs(ctx context.Context, manager *background.Manager, parentSessionID, turnID string) ([]string, error) {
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
	out := make([]string, 0)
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
		out = append(out, jobID)
	}
	return out, nil
}

func JobOutputCoversReport(output background.TaskOutputResult, report agentmailbox.Message) bool {
	kind, status, terminal := backgroundJobMessageStatus(background.JobStatus(output.Status))
	if !terminal || report.Kind != kind || report.Status != status || report.ResultRef != "background_job:"+report.TaskID {
		return false
	}
	if output.JobID == "" || (status == agentmailbox.StatusCompleted && output.ExitCode == nil) {
		return false
	}
	return report.ResultBody == "" || strings.Contains(output.Output, report.ResultBody) || clipMailboxBody(output.Output) == report.ResultBody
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

// backgroundJobOutputPartial marks a result body as partial when the mailbox
// contains only the bounded output tail. ReadOutputTail intentionally returns
// the tail without a second metadata channel, so the durable output-drain
// ledger is the authoritative way to distinguish a short command from a
// clipped one. The size threshold is a conservative fallback for legacy rows
// that predate output_drain.
func backgroundJobOutputPartial(job background.Job, output string) bool {
	absorbed, ok := backgroundOutputDrainAbsorbedBytes(job.Metadata)
	if ok && absorbed > int64(len(output)) {
		return true
	}
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return ok && absorbed > 0
	}
	return len(trimmed) >= agentmailbox.DefaultMaxResultBodyBytes ||
		len([]rune(trimmed)) >= agentmailbox.DefaultMaxResultBodyRunes
}

func backgroundOutputDrainAbsorbedBytes(metadata map[string]interface{}) (int64, bool) {
	if len(metadata) == 0 {
		return 0, false
	}
	drain, ok := metadata["output_drain"].(map[string]interface{})
	if !ok || drain == nil {
		return 0, false
	}
	value, ok := drain["absorbed_bytes"]
	if !ok {
		return 0, false
	}
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case int64:
		return typed, true
	case float64:
		return int64(typed), true
	case float32:
		return int64(typed), true
	case json.Number:
		parsed, err := typed.Int64()
		return parsed, err == nil
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func oneLine(value string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
}
