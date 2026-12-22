package toolbroker

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

func TestBindAgentMailboxDispatchOnlyRegistersNewTasks(t *testing.T) {
	for _, tc := range []struct {
		name string
		mail team.MailMessage
		want bool
	}{
		{"send", BuildAgentMailboxMessage("parent", "child", "message", false), false},
		{"followup", BuildAgentMailboxMessage("parent", "child", "task", true), true},
		{"interrupt_prompt", BuildAgentSignalMailboxMessage("parent", "child", AgentMailboxSignalInterrupt, "task"), true},
		{"interrupt_only", BuildAgentSignalMailboxMessage("parent", "child", AgentMailboxSignalInterrupt, ""), false},
		{"close", BuildAgentSignalMailboxMessage("parent", "child", AgentMailboxSignalClose, ""), false},
		{"resume", BuildAgentSignalMailboxMessage("parent", "child", AgentMailboxSignalResume, ""), false},
		{"approve", BuildAgentApprovalMailboxMessage("parent", "child", "approval", true, nil), false},
		{"answer", BuildAgentAnswerMailboxMessage("parent", "child", "question", "answer"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := agentmailbox.NewMemoryStore()
			tc.mail.Metadata["origin_turn_id"] = "turn"
			require.Equal(t, tc.want, AgentMailboxDispatchesTask(tc.mail))
			undo, err := BindAgentMailboxDispatch(ctx, store, &tc.mail)
			require.NoError(t, err)
			keys, err := store.ListDirectRequiredExecutions(ctx, "parent", "turn")
			require.NoError(t, err)
			if tc.want {
				require.Equal(t, []agentmailbox.DirectExecutionKey{{ParentSessionID: "parent", OriginTurnID: "turn", TaskID: "child", ExecutionGeneration: 1}}, keys)
				require.EqualValues(t, 1, tc.mail.Metadata["execution_generation"])
			} else {
				require.Empty(t, keys)
				require.NotContains(t, tc.mail.Metadata, "execution_generation")
			}
			undo()
			required, err := store.ListRequiredTasks(ctx, "parent", "turn")
			require.NoError(t, err)
			require.Empty(t, required)
		})
	}
}

func TestBindAgentMailboxDispatchFencesRepeatedTasksAndUndo(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	first := BuildAgentMailboxMessage("parent", "child", "first", true)
	first.Metadata["origin_turn_id"] = "turn"
	_, err := BindAgentMailboxDispatch(ctx, store, &first)
	require.NoError(t, err)
	second := BuildAgentMailboxMessage("parent", "child", "second", true)
	second.Metadata["origin_turn_id"] = "turn"
	undo, err := BindAgentMailboxDispatch(ctx, store, &second)
	require.NoError(t, err)
	require.EqualValues(t, 2, second.Metadata["execution_generation"])
	undo()
	keys, err := store.ListDirectRequiredExecutions(ctx, "parent", "turn")
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.EqualValues(t, 1, keys[0].ExecutionGeneration)
	required, err := store.ListRequiredTasks(ctx, "parent", "turn")
	require.NoError(t, err)
	require.Equal(t, []string{"child"}, required)
}

func TestBindAgentMailboxDispatchSkipsBatchAndUnboundOrigins(t *testing.T) {
	for _, batch := range []bool{false, true} {
		ctx := context.Background()
		store := agentmailbox.NewMemoryStore()
		mail := BuildAgentMailboxMessage("parent", "child", "task", true)
		if batch {
			mail.Metadata["origin_turn_id"] = "turn"
			mail.Metadata["batch_id"] = "batch"
		}
		_, err := BindAgentMailboxDispatch(ctx, store, &mail)
		require.NoError(t, err)
		require.NotContains(t, mail.Metadata, "execution_generation")
		required, err := store.ListRequiredTasks(ctx, "parent", "turn")
		require.NoError(t, err)
		require.Empty(t, required)
	}
}
