package agent

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
)

func TestTurnGateReminderNamesUnconsumedResults(t *testing.T) {
	message := newTurnGateReminderMessage(agentcoord.Decision{
		Reason:         "unconsumed_results",
		MissingResults: []string{"task-1", "task-2"},
	})
	require.NotNil(t, message)
	require.Contains(t, message.Content, ReminderKindTurnGate)
	require.Contains(t, message.Content, "unconsumed_result_task_ids=task-1,task-2")
	require.Contains(t, message.Content, "subagent_wait")
	require.True(t, truthyMetadata(message.Metadata[MetaSystemReminder]))
}
