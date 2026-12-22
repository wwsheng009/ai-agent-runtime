package agentmailboxadapter

import (
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
)

// TeamTaskIDPrefix namespaces Team Run task ids in the parent mailbox. Batch
// task ids and Team Run ids live in different ledgers, so a prefix keeps the
// two namespaces from ever colliding in one parent turn.
const TeamTaskIDPrefix = "team:"

// TeamTaskID builds the stable mailbox task id for one Team Run.
func TeamTaskID(runID string) string {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return ""
	}
	if strings.HasPrefix(runID, TeamTaskIDPrefix) {
		return runID
	}
	return TeamTaskIDPrefix + runID
}

// IsTeamTaskID reports whether a mailbox task id names a Team Run.
func IsTeamTaskID(taskID string) bool {
	return strings.HasPrefix(strings.TrimSpace(taskID), TeamTaskIDPrefix)
}

// TeamReportInput is the Team-level terminal evidence a host already holds.
// It deliberately carries no task graph, lease or node state: a Team reports
// one aggregate outcome and nothing about how the Team reached it.
type TeamReportInput struct {
	// TaskID is the parent-turn task identity. Leave it empty to derive it
	// from RunID (preferred), so Team reports stay joinable with the required
	// task the host registered when the Run started.
	TaskID string
	// ParentSessionID is the session that started the Run.
	ParentSessionID string
	// OriginTurnID is the parent turn that started the Run, when known.
	OriginTurnID string
	// TeamID is the legacy Team projection id; RunID is the product Run id.
	TeamID string
	RunID  string
	// Status is the Team status vocabulary (done, failed,
	// partially_completed, canceled). Non-terminal values return ok=false.
	Status string
	// Summary, SummarySource and Goal feed the model-facing summary.
	Summary       string
	SummarySource string
	Goal          string
	// OutcomeSeq is the immutable summary or explicit cancellation event,
	// not the Run CAS version or the high-water mark of the event log.
	OutcomeSeq int64
	// Version is retained for callers without a durable event identity.
	Version int64
	// TerminalAt is the durable terminal timestamp of the Run.
	TerminalAt time.Time
}

// TeamReport converts one terminal Team outcome into the stable model-facing
// mailbox message. Non-terminal Teams return ok=false and are not an error.
func TeamReport(in TeamReportInput) (agentmailbox.Message, bool, error) {
	status, partial, errorClass, ok := teamMessageStatus(in.Status)
	if !ok {
		return agentmailbox.Message{}, false, nil
	}
	runID := strings.TrimSpace(in.RunID)
	teamID := strings.TrimSpace(in.TeamID)
	taskID := strings.TrimSpace(in.TaskID)
	if taskID == "" {
		taskID = TeamTaskID(firstNonEmptyText(runID, teamID))
	}
	parentSessionID := strings.TrimSpace(in.ParentSessionID)
	if parentSessionID == "" || taskID == "" {
		return agentmailbox.Message{}, false, fmt.Errorf("agentmailboxadapter: parent session and team task id are required")
	}
	version := in.Version
	versionKey := fmt.Sprintf("%d", version)
	if in.OutcomeSeq > 0 {
		version = in.OutcomeSeq
		// Event sequences and old projection versions can coincide.
		versionKey = fmt.Sprintf("event:%d", version)
	}
	resultVersion := strings.Join([]string{
		strings.ToLower(strings.TrimSpace(in.Status)),
		versionKey,
		strings.TrimSpace(in.SummarySource),
	}, ":")
	messageID := agentmailbox.StableMessageID(taskID, teamID, version, agentmailbox.KindTerminal, status, resultVersion)
	summary := teamSummaryText(in, status, errorClass)
	displayName := truncateRunes(oneLine(firstNonEmptyText(in.Goal, teamID, runID)), 80)
	createdAt := in.TerminalAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	resultRef := ""
	if runID != "" {
		resultRef = "team_run:" + runID
	} else if teamID != "" {
		resultRef = "team:" + teamID
	}
	msg := agentmailbox.Message{
		MessageID:       messageID,
		ParentSessionID: parentSessionID,
		OriginTurnID:    strings.TrimSpace(in.OriginTurnID),
		TaskID:          taskID,
		ChildID:         teamID,
		DisplayName:     displayName,
		Kind:            agentmailbox.KindTerminal,
		Status:          status,
		Summary:         clipMailboxSummary(summary),
		ResultRef:       resultRef,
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

func teamSummaryText(in TeamReportInput, status agentmailbox.Status, errorClass string) string {
	parts := make([]string, 0, 3)
	if goal := oneLine(in.Goal); goal != "" {
		parts = append(parts, "goal: "+goal)
	}
	parts = append(parts, "team_status: "+strings.TrimSpace(in.Status))
	if strings.EqualFold(strings.TrimSpace(in.SummarySource), "fallback") {
		parts = append(parts, "summary_source: fallback")
	}
	if summary := oneLine(in.Summary); summary != "" {
		parts = append(parts, trimTrailingPunctuation(summary))
	}
	if len(parts) == 2 {
		switch status {
		case agentmailbox.StatusCompleted:
			parts = append(parts, "completed")
		default:
			if errorClass != "" {
				parts = append(parts, errorClass)
			}
		}
	}
	return strings.Join(parts, "; ")
}

// teamMessageStatus maps the Team status vocabulary onto the mailbox contract.
// A partially completed Team is a failed terminal with partial results: the
// parent must see that some work is usable but the Team did not fully succeed.
func teamMessageStatus(status string) (agentmailbox.Status, bool, string, bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "done", "completed":
		return agentmailbox.StatusCompleted, false, "", true
	case "partially_completed":
		return agentmailbox.StatusFailed, true, "team_partially_completed", true
	case "failed":
		return agentmailbox.StatusFailed, false, "team_failed", true
	case "canceled", "cancelled":
		return agentmailbox.StatusCanceled, false, "canceled", true
	default:
		return "", false, "", false
	}
}

func trimTrailingPunctuation(value string) string {
	return strings.TrimRight(strings.TrimSpace(value), ".。;；")
}

func firstNonEmptyText(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
