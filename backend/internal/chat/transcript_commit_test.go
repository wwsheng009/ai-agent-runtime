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
	// The canonical transcript keeps the original row when an unacknowledged
	// reminder is dropped by compaction and re-injected with a fresh message
	// id. The durable identity of the delivered page is mailbox_seq + body, so
	// a re-issued message id still proves the commit.
	reissued := session.Clone()
	reissued.History[1].Metadata.Set(types.MetadataKeyMessageID, "reissued-id")
	verify, err = PrepareTranscriptCommit(ctx, store, reissued, reissued.GetMessages())
	require.NoError(t, err)
	require.NoError(t, verify(ctx))
	changedBody := reissued.Clone()
	changedBody.History[1].Content = "another report"
	verify, err = PrepareTranscriptCommit(ctx, store, changedBody, changedBody.GetMessages())
	require.NoError(t, err)
	require.ErrorContains(t, verify(ctx), "expected transcript tail")
	changedSeq := reissued.Clone()
	changedSeq.History[1].Metadata.Set("mailbox_seq", "3")
	verify, err = PrepareTranscriptCommit(ctx, store, changedSeq, changedSeq.GetMessages())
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

// TestMailboxTranscriptProofAcceptsReinjectedReminderAfterCompaction drops the
// unacknowledged mailbox reminder from the prompt projection (as compaction
// does when the reminder exceeds the recent-retention budget) and re-injects
// the same delivered page with a fresh message_id. The canonical transcript is
// append-only and keeps the original row, so the commit proof must match the
// page by mailbox_seq + substance; otherwise every later commit is rejected
// once the re-issued id enters the prompt projection.
func TestMailboxTranscriptProofAcceptsReinjectedReminderAfterCompaction(t *testing.T) {
	ctx := t.Context()
	store := newTestSQLiteSessionStorage(t, nil)

	session := NewSession("mailbox-reinject")
	session.AddMessage(*types.NewUserMessage("compaction setup"))
	session.AddMessage(*types.NewAssistantMessage("earlier answer"))
	reminder := *types.NewUserMessage("<system-reminder kind=\"child_mailbox\">\n[Child mailbox]\n- task=job-1 status=completed\n</system-reminder>")
	reminder.Metadata.Set("mailbox_seq", "1")
	reminder.Metadata.Set(types.MetadataKeyMessageID, "msg_canonical_reminder")
	session.AddMessage(reminder)
	require.NoError(t, store.Save(ctx, session))

	loaded, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	summary := *types.NewUserMessage("compacted context from earlier turns")
	summary.Metadata.Set(types.MetadataKeyContextStage, "compaction")
	summary.Metadata.Set(types.MetadataKeyMessageID, "msg_compaction_summary")
	reinjected := *types.NewUserMessage(reminder.Content)
	reinjected.Metadata.Set("mailbox_seq", "1")
	reinjected.Metadata.Set(types.MetadataKeyMessageID, "msg_reinjected_reminder")
	loaded.ReplaceHistory([]types.Message{summary, reinjected})

	original := loaded.GetMessages()
	verify, err := PrepareTranscriptCommit(ctx, store, loaded, original)
	require.NoError(t, err)
	require.NoError(t, store.Update(ctx, loaded))
	require.NoError(t, verify(ctx), "the canonical row for mailbox_seq 1 proves the re-injected page")

	// The projection now carries the re-issued id while canonical keeps the
	// original mailbox row (no duplicate append).
	tail, err := store.transcriptTail(ctx, session.ID, 16)
	require.NoError(t, err)
	var mailbox []types.Message
	for _, message := range tail {
		if message.Metadata.GetString("mailbox_seq", "") == "1" {
			mailbox = append(mailbox, message)
		}
	}
	require.Len(t, mailbox, 1)
	require.Equal(t, "msg_canonical_reminder", types.MessageID(mailbox[0]))

	// The next ordinary commit still carries the re-issued id in its prompt
	// projection. It must remain provable and append the new mailbox page.
	poisoned, err := store.Load(ctx, session.ID)
	require.NoError(t, err)
	poisoned.AddMessage(*types.NewUserMessage("next turn"))
	next := *types.NewUserMessage("<system-reminder kind=\"child_mailbox\">\n[Child mailbox]\n- task=job-2 status=completed\n</system-reminder>")
	next.Metadata.Set("mailbox_seq", "2")
	next.Metadata.Set(types.MetadataKeyMessageID, "msg_next_reminder")
	poisoned.AddMessage(next)

	original = poisoned.GetMessages()
	verify, err = PrepareTranscriptCommit(ctx, store, poisoned, original)
	require.NoError(t, err)
	require.NoError(t, store.Update(ctx, poisoned))
	require.NoError(t, verify(ctx))
	tail, err = store.transcriptTail(ctx, session.ID, 2)
	require.NoError(t, err)
	require.Equal(t, "2", tail[len(tail)-1].Metadata.GetString("mailbox_seq", ""))
	require.Equal(t, "msg_next_reminder", types.MessageID(tail[len(tail)-1]))
}
