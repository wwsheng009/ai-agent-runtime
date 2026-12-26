package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSubagentWaitMailboxAckIsDeferredUntilCommit(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	_, _, err := store.Append(ctx, agentmailbox.Message{
		MessageID:       "msg-ack-1",
		ParentSessionID: "parent-1",
		TaskID:          "child-1",
		ChildID:         "child-1",
		Kind:            agentmailbox.KindTerminal,
		Status:          agentmailbox.StatusCompleted,
		Summary:         "done",
		CreatedAt:       time.Now().UTC(),
	})
	require.NoError(t, err)

	loop := &ReActLoop{agent: &Agent{parentCoordinator: agentcoord.NewParentCoordinator(store)}}
	loop.noteMailboxAckResults([]toolExecutionResult{{
		Call: types.ToolCall{Name: "subagent_wait"},
		Metadata: map[string]interface{}{
			"mailbox_ack_seq":        int64(1),
			"mailbox_ack_session_id": "parent-1",
		},
	}})

	cursor, err := store.Cursor(ctx, "parent-1", agentmailbox.ConsumerParent)
	require.NoError(t, err)
	require.Zero(t, cursor, "wait must not advance the cursor before the result is committed")

	require.NoError(t, loop.commitPendingMailboxAcks(ctx, "parent-1"))
	cursor, err = store.Cursor(ctx, "parent-1", agentmailbox.ConsumerParent)
	require.NoError(t, err)
	require.Equal(t, int64(1), cursor)
}

func TestPendingMailboxAckSeqUsesOnlyMatchingSession(t *testing.T) {
	loop := &ReActLoop{pendingMailboxAcks: []mailboxAck{
		{sessionID: "parent-1", seq: 4},
		{sessionID: "parent-2", seq: 9},
		{sessionID: "", seq: 6},
	}}
	require.Equal(t, int64(6), loop.pendingMailboxAckSeq("parent-1"))
	require.Equal(t, int64(9), loop.pendingMailboxAckSeq("parent-2"))
}

func TestFlushPendingMailboxAcksRequiresDurableTranscriptCommit(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	_, _, err := store.Append(ctx, agentmailbox.Message{
		MessageID:       "msg-ack-durable",
		ParentSessionID: "parent-1",
		TaskID:          "child-1",
		ChildID:         "child-1",
		Kind:            agentmailbox.KindTerminal,
		Status:          agentmailbox.StatusCompleted,
		Summary:         "done",
		CreatedAt:       time.Now().UTC(),
	})
	require.NoError(t, err)

	commitErr := errors.New("transcript write failed")
	attempts := 0
	loop := &ReActLoop{
		agent: &Agent{parentCoordinator: agentcoord.NewParentCoordinator(store)},
		config: &LoopReActConfig{CommitDurableTranscript: func(context.Context, []types.Message) error {
			attempts++
			if attempts == 1 {
				return commitErr
			}
			return nil
		}},
		pendingMailboxAcks: []mailboxAck{{
			sessionID: "parent-1",
			seq:       1,
		}},
	}
	builder := NewMessageBuilder(nil)
	builder.Add(*types.NewUserMessage("parent history"))

	require.ErrorIs(t, loop.flushPendingMailboxAcks(ctx, builder, nil, "parent-1"), commitErr)
	cursor, err := store.Cursor(ctx, "parent-1", agentmailbox.ConsumerParent)
	require.NoError(t, err)
	require.Zero(t, cursor)
	require.Len(t, loop.pendingMailboxAcks, 1)

	require.NoError(t, loop.flushPendingMailboxAcks(ctx, builder, nil, "parent-1"))
	require.Equal(t, 2, attempts)
	cursor, err = store.Cursor(ctx, "parent-1", agentmailbox.ConsumerParent)
	require.NoError(t, err)
	require.Equal(t, int64(1), cursor)
	require.Empty(t, loop.pendingMailboxAcks)
}

func TestInjectMailboxSkipsPageReturnedByPendingWait(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	_, _, err := store.Append(ctx, agentmailbox.Message{
		MessageID:       "msg-already-waited",
		ParentSessionID: "parent-1",
		TaskID:          "child-1",
		ChildID:         "child-1",
		Kind:            agentmailbox.KindTerminal,
		Status:          agentmailbox.StatusCompleted,
		Summary:         "already in the wait tool result",
		CreatedAt:       time.Now().UTC(),
	})
	require.NoError(t, err)

	loop := &ReActLoop{
		agent:  &Agent{parentCoordinator: agentcoord.NewParentCoordinator(store)},
		config: &LoopReActConfig{PassiveMailbox: true},
		turnID: "turn-1",
		pendingMailboxAcks: []mailboxAck{{
			sessionID: "parent-1",
			seq:       1,
		}},
	}
	builder := NewMessageBuilder(nil)
	prompt := NewMessageBuilder(nil)
	seq, err := loop.injectMailbox(ctx, "parent-1", nil, builder, prompt, nil)
	require.NoError(t, err)
	require.Zero(t, seq)
	require.Empty(t, prompt.Messages(), "the wait page must not be injected twice")
}

func TestInjectMailboxStartsAfterDurableCursor(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	for _, taskID := range []string{"child-1", "child-2"} {
		_, _, err := store.Append(ctx, agentmailbox.Message{
			MessageID:       "msg-" + taskID,
			ParentSessionID: "parent-1",
			TaskID:          taskID,
			ChildID:         taskID,
			Kind:            agentmailbox.KindTerminal,
			Status:          agentmailbox.StatusCompleted,
			Summary:         "done " + taskID,
			CreatedAt:       time.Now().UTC(),
		})
		require.NoError(t, err)
	}
	require.NoError(t, store.Ack(ctx, "parent-1", agentmailbox.ConsumerParent, 2))

	loop := &ReActLoop{
		agent:  &Agent{parentCoordinator: agentcoord.NewParentCoordinator(store)},
		config: &LoopReActConfig{PassiveMailbox: true},
		turnID: "turn-2",
	}
	builder := NewMessageBuilder(nil)
	prompt := NewMessageBuilder(nil)
	seq, err := loop.injectMailbox(ctx, "parent-1", nil, builder, prompt, nil)
	require.NoError(t, err)
	require.Zero(t, seq)
	require.Empty(t, builder.Messages(), "acknowledged reports must not be re-injected")
	require.Empty(t, prompt.Messages())
}

func TestInjectMailboxStartsAfterDurableCursorButIncludesNewPage(t *testing.T) {
	ctx := context.Background()
	store := agentmailbox.NewMemoryStore()
	for _, taskID := range []string{"child-1", "child-2", "child-3"} {
		_, _, err := store.Append(ctx, agentmailbox.Message{
			MessageID:       "msg-" + taskID,
			ParentSessionID: "parent-1",
			TaskID:          taskID,
			ChildID:         taskID,
			Kind:            agentmailbox.KindTerminal,
			Status:          agentmailbox.StatusCompleted,
			Summary:         "done " + taskID,
			CreatedAt:       time.Now().UTC(),
		})
		require.NoError(t, err)
	}
	require.NoError(t, store.Ack(ctx, "parent-1", agentmailbox.ConsumerParent, 2))

	committed := 0
	loop := &ReActLoop{
		agent: &Agent{parentCoordinator: agentcoord.NewParentCoordinator(store)},
		config: &LoopReActConfig{PassiveMailbox: true, CommitDurableTranscript: func(context.Context, []types.Message) error {
			committed++
			return nil
		}},
		turnID: "turn-2",
	}
	builder := NewMessageBuilder(nil)
	prompt := NewMessageBuilder(nil)
	seq, err := loop.injectMailbox(ctx, "parent-1", nil, builder, prompt, nil)
	require.NoError(t, err)
	require.Equal(t, int64(3), seq)
	require.Equal(t, 1, committed)
	require.Len(t, prompt.Messages(), 1)
	require.Equal(t, "3", prompt.Messages()[0].Metadata.GetString("mailbox_seq", ""))
	require.Contains(t, prompt.Messages()[0].Content, "child-3")
	require.NotContains(t, prompt.Messages()[0].Content, "child-1")
}
