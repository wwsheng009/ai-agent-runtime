package chat

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestMailboxTranscriptProofRejectsMissingOrChangedReminder(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)
	session := NewSession("mailbox-proof")
	session.AddMessage(*types.NewUserMessage("review"))
	require.NoError(t, store.Save(ctx, session))
	reminder := types.NewUserMessage("child completed")
	reminder.Metadata.Set("mailbox_seq", "2")
	session.AddMessage(*reminder)
	original := session.GetMessages()
	verify, err := PrepareTranscriptCommit(ctx, store, session, original)
	require.NoError(t, err)
	require.ErrorContains(t, verify(ctx), "expected transcript tail")
	for _, change := range []string{"drop", "body", "id", "seq"} {
		t.Run(change, func(t *testing.T) {
			prepared := session.Clone()
			switch change {
			case "drop":
				prepared.History = prepared.History[:1]
			case "body":
				prepared.History[1].Content = "another report"
			case "id":
				prepared.History[1].Metadata.Set(types.MetadataKeyMessageID, "other")
			case "seq":
				prepared.History[1].Metadata.Set("mailbox_seq", "3")
			}
			_, err := PrepareTranscriptCommit(ctx, store, prepared, original)
			require.ErrorContains(t, err, "mailbox reminder changed")
		})
	}
	require.NoError(t, store.Update(ctx, session))
	require.NoError(t, verify(ctx))
	duplicate := session.Clone()
	duplicate.History[1].Metadata.Set(types.MetadataKeyMessageID, "different-id")
	verify, err = PrepareTranscriptCommit(ctx, store, duplicate, duplicate.GetMessages())
	require.NoError(t, err)
	require.ErrorContains(t, verify(ctx), "expected transcript tail")
}

// TestPrepareTranscriptCommitVerifiesOnlyTheNewCanonicalSuffix reproduces the
// live mailbox failure where the parent session held a bounded window that
// omitted messages in the middle of the canonical transcript and then appended
// a new mailbox reminder. The old tail calculation included the stale window's
// tool result and compared it against unrelated canonical rows, failing even
// though the reminder itself was committed.
func TestPrepareTranscriptCommitVerifiesOnlyTheNewCanonicalSuffix(t *testing.T) {
	ctx := context.Background()
	store := newTestSQLiteSessionStorage(t, nil)

	session := NewSession("transcript-commit-user")
	require.NoError(t, store.Save(ctx, session))

	full := []types.Message{
		*types.NewUserMessage("u1"),
		*types.NewAssistantMessage("a1"),
		*types.NewToolMessage("call-1", "tool-1"),
		*types.NewAssistantMessage("a3"),
		*types.NewAssistantMessage("a4"),
		*types.NewUserMessage("u2"),
	}
	session.ReplaceHistory(full)
	require.NoError(t, store.Update(ctx, session))

	loaded, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, loaded.History, len(full))

	// Simulate a bounded/stale session window: keep the tool result and u2 but
	// drop the assistant rows between them. The window is still internally
	// valid and ends with a new message, so a "last message is new" heuristic
	// would wrongly treat it as a complete canonical view.
	stale := &Session{
		ID:                    session.ID,
		UserID:                session.UserID,
		State:                 StateActive,
		CanonicalMessageCount: loaded.CanonicalMessageCount,
		HistoryLoaded:         true,
	}
	stale.ReplaceHistory([]types.Message{
		loaded.History[0], // u1
		loaded.History[1], // a1
		loaded.History[2], // tool-1
		loaded.History[5], // u2
	})
	reminder := types.NewUserMessage("mailbox reminder")
	reminder.Metadata.Set(types.MetadataKeyMessageID, "msg-mailbox-reminder")
	reminder.Metadata.Set("mailbox_seq", "2")
	stale.AddMessage(*reminder)

	original := stale.GetMessages()
	verify, err := PrepareTranscriptCommit(ctx, store, stale, original)
	require.NoError(t, err)
	require.NoError(t, store.Update(ctx, stale))
	require.NoError(t, verify(ctx), "the new tail is durable even though the caller's window is stale")

	got, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	require.Len(t, got.History, len(full)+1,
		"a stale window must not drop canonical rows from the prompt projection")
	require.Equal(t, "a3", got.History[3].Content)
	require.Equal(t, "a4", got.History[4].Content)
	require.Equal(t, "u2", got.History[5].Content)
	require.Equal(t, "mailbox reminder", got.History[6].Content)
}

func TestMailboxTranscriptProofAcceptsReminderAfterCanonicalTailAdvances(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)

	canonical := NewSession("mailbox-proof-tail-advanced")
	canonical.AddMessage(*types.NewSystemMessage("system prompt"))
	canonical.AddMessage(*types.NewUserMessage("review"))
	canonical.AddMessage(*types.NewAssistantMessage("working"))
	canonical.AddMessage(*types.NewToolMessage("call-1", "tool result"))
	reminder := types.NewUserMessage("<system-reminder kind=\"child_mailbox\">done</system-reminder>")
	reminder.Metadata.Set("mailbox_seq", "2")
	canonical.AddMessage(*reminder)
	// A later, unrelated append moves the canonical tail past the reminder.
	// The mailbox reminder itself is still durable and must be acknowledged.
	canonical.AddMessage(*types.NewUserMessage("a later user prompt"))
	require.NoError(t, store.Save(ctx, canonical))

	prepared := canonical.Clone()
	prepared.ReplaceHistory(canonical.GetMessages()[:len(canonical.GetMessages())-1])
	original := prepared.GetMessages()
	verify, err := PrepareTranscriptCommit(ctx, store, prepared, original)
	require.NoError(t, err)
	require.NoError(t, verify(ctx))
}
