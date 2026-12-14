package agentmailboxadapter

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
)

func TestBackgroundJobReportCreatesTerminalMailboxMessage(t *testing.T) {
	finished := time.Now().UTC()
	exit := 0
	job := background.Job{
		ID:           "job-1",
		SessionID:    "session-1",
		Command:      "go test ./...",
		Status:       background.StatusCompleted,
		ExitCode:     &exit,
		FinishedAt:   &finished,
		StateVersion: 3,
		Metadata: map[string]interface{}{
			background.JobMetadataParentSessionID:    "session-1",
			background.JobMetadataParentTurnID:       "turn-1",
			background.JobMetadataFinalizationPolicy: string(background.JobPolicyRequired),
		},
	}

	message, ok, err := BackgroundJobReport(job, "ok\n")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, agentmailbox.KindTerminal, message.Kind)
	require.Equal(t, agentmailbox.StatusCompleted, message.Status)
	require.Equal(t, "job-1", message.TaskID)
	require.Equal(t, "session-1", message.ParentSessionID)
	require.Equal(t, "turn-1", message.OriginTurnID)
	require.Contains(t, message.Summary, "go test ./...")
	require.Contains(t, message.Summary, "exit_code: 0")
	require.Equal(t, "ok", message.ResultBody)
	require.Equal(t, "background_job:job-1", message.ResultRef)
}

func TestBackgroundJobReportSkipsNonTerminalJob(t *testing.T) {
	_, ok, err := BackgroundJobReport(background.Job{ID: "job-1", Status: background.StatusRunning}, "")
	require.NoError(t, err)
	require.False(t, ok)
}
