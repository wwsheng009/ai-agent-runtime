package agentmailboxadapter

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

const (
	maxSummaryRunes = agentmailbox.DefaultMaxSummaryRunes
	maxBodyRunes    = agentmailbox.DefaultMaxResultBodyRunes
)

// TaskReport converts one terminal task row and its optional result capsule
// into the stable model-facing mailbox message. Non-terminal tasks return
// ok=false and are not an error.
func TaskReport(batch subagentbatch.SubagentBatch, task subagentbatch.SubagentTaskRecord, result *subagentbatch.TaskResult) (agentmailbox.Message, bool, error) {
	kind, status, ok := taskMessageKind(task.Status)
	if !ok {
		return agentmailbox.Message{}, false, nil
	}
	parentSessionID := strings.TrimSpace(batch.ParentSessionID)
	taskID := strings.TrimSpace(task.TaskID)
	if parentSessionID == "" || taskID == "" {
		return agentmailbox.Message{}, false, fmt.Errorf("agentmailboxadapter: parent session and task id are required")
	}
	childID := strings.TrimSpace(task.ChildSessionID)
	resultVersion := strconv.FormatInt(task.Version, 10)
	if result != nil && strings.TrimSpace(result.ArtifactRef) != "" {
		resultVersion += ":" + strings.TrimSpace(result.ArtifactRef)
	}
	messageID := agentmailbox.StableMessageID(taskID, childID, int64(task.Attempt), kind, status, resultVersion)
	summary, body, resultRef, errorClass, partial := taskResultFields(task, result)
	if summary == "" && body == "" && resultRef == "" {
		summary = "completed"
	}
	createdAt := task.UpdatedAt
	if task.FinishedAt != nil && !task.FinishedAt.IsZero() {
		createdAt = *task.FinishedAt
	}
	if createdAt.IsZero() {
		createdAt = batch.UpdatedAt
	}
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	displayName := strings.TrimSpace(task.TaskSubject)
	if displayName == "" {
		displayName = strings.TrimSpace(task.Role)
	}
	if displayName == "" {
		displayName = taskID
	}
	msg := agentmailbox.Message{
		MessageID:       messageID,
		ParentSessionID: parentSessionID,
		OriginTurnID:    strings.TrimSpace(batch.ParentTurnID),
		TaskID:          taskID,
		ChildID:         childID,
		DisplayName:     displayName,
		Kind:            kind,
		Status:          status,
		Summary:         summary,
		ResultRef:       resultRef,
		ResultBody:      body,
		Partial:         partial,
		ErrorClass:      errorClass,
		CreatedAt:       createdAt,
	}
	normalized, err := msg.Normalize()
	if err != nil {
		return agentmailbox.Message{}, false, err
	}
	return normalized, true, nil
}

func taskMessageKind(status subagentbatch.TaskStatus) (agentmailbox.Kind, agentmailbox.Status, bool) {
	switch status {
	case subagentbatch.TaskSucceeded:
		return agentmailbox.KindTerminal, agentmailbox.StatusCompleted, true
	case subagentbatch.TaskFailed, subagentbatch.TaskFailedWithResult:
		return agentmailbox.KindTerminal, agentmailbox.StatusFailed, true
	case subagentbatch.TaskCanceled, subagentbatch.TaskSkipped:
		return agentmailbox.KindTerminal, agentmailbox.StatusCanceled, true
	case subagentbatch.TaskTimedOut:
		return agentmailbox.KindTerminal, agentmailbox.StatusTimedOut, true
	default:
		return "", "", false
	}
}

func taskResultFields(task subagentbatch.SubagentTaskRecord, result *subagentbatch.TaskResult) (summary, body, resultRef, errorClass string, partial bool) {
	partial = task.Status == subagentbatch.TaskFailedWithResult
	errorClass = strings.TrimSpace(task.ErrorClass)
	resultRef = strings.TrimSpace(task.ArtifactRef)
	if result == nil {
		if errorClass == "" {
			errorClass = defaultErrorClass(task.Status)
		}
		return clipMailboxSummary(errorClass), "", resultRef, errorClass, partial
	}
	if ref := strings.TrimSpace(result.ArtifactRef); ref != "" {
		resultRef = ref
	}
	summary = strings.TrimSpace(result.Summary)
	if summary == "" {
		summary = strings.TrimSpace(result.Error)
	}
	if summary == "" {
		summary = errorClass
	}
	if summary == "" {
		summary = defaultErrorClass(task.Status)
	}
	errorClass = strings.TrimSpace(task.ErrorClass)
	if errorClass == "" && strings.TrimSpace(result.Error) != "" {
		errorClass = "task_error"
	}
	if errorClass == "" {
		errorClass = defaultErrorClass(task.Status)
	}
	parts := make([]string, 0, 2+len(result.Findings)+len(result.Patches))
	if text := strings.TrimSpace(result.Summary); text != "" {
		parts = append(parts, text)
	}
	for _, finding := range result.Findings {
		if finding = strings.TrimSpace(finding); finding != "" {
			parts = append(parts, "- "+finding)
		}
	}
	for _, patch := range result.Patches {
		line := strings.TrimSpace(patch.Path)
		if text := strings.TrimSpace(patch.Summary); text != "" {
			if line != "" {
				line += " "
			}
			line += text
		}
		if line != "" {
			parts = append(parts, "patch "+line)
		}
	}
	if text := strings.TrimSpace(result.Error); text != "" {
		parts = append(parts, "error "+text)
	}
	body = clipMailboxBody(strings.Join(parts, "\n"))
	return clipMailboxSummary(summary), body, resultRef, errorClass, partial
}

func defaultErrorClass(status subagentbatch.TaskStatus) string {
	switch status {
	case subagentbatch.TaskFailed, subagentbatch.TaskFailedWithResult:
		return "task_failed"
	case subagentbatch.TaskCanceled:
		return "canceled"
	case subagentbatch.TaskSkipped:
		return "skipped"
	case subagentbatch.TaskTimedOut:
		return "timed_out"
	default:
		return ""
	}
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(strings.TrimSpace(value))
	if len(runes) <= limit {
		return string(runes)
	}
	if limit <= 3 {
		return string(runes[:limit])
	}
	return string(runes[:limit-3]) + "..."
}

func clipMailboxSummary(value string) string {
	return agentmailbox.ClipTextBytes(truncateRunes(value, maxSummaryRunes), agentmailbox.DefaultMaxSummaryBytes)
}

func clipMailboxBody(value string) string {
	return agentmailbox.ClipTextBytes(truncateRunes(value, maxBodyRunes), agentmailbox.DefaultMaxResultBodyBytes)
}
