package chat

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestSQLiteSessionStorageListsTurnCaptureReceiptsForUser(t *testing.T) {
	ctx := context.Background()
	store := newTestSQLiteSessionStorage(t, nil)

	commitReceipt := func(userID, turnID string) *Session {
		t.Helper()
		session := NewSession(userID)
		require.NoError(t, store.Save(ctx, session))

		message := types.NewUserMessage("capture for " + turnID)
		message.Metadata.Set(types.MetadataKeyTurnID, turnID)
		session.History = append(session.History, *message)
		_, err := store.UpdateWithTurnCapture(ctx, session, TurnCaptureReceipt{
			SessionID: session.ID, TurnID: turnID,
		})
		require.NoError(t, err)
		return session
	}

	userA := commitReceipt("user-a", "turn-a")
	commitReceipt("user-b", "turn-b")

	receipts, err := store.ListTurnCaptureReceiptsForUser(ctx, "user-a", 10)
	require.NoError(t, err)
	require.Len(t, receipts, 1)
	require.Equal(t, userA.ID, receipts[0].SessionID)
	require.Equal(t, "turn-a", receipts[0].TurnID)

	all, err := store.ListTurnCaptureReceipts(ctx, 10)
	require.NoError(t, err)
	require.Len(t, all, 2)
}

func TestTurnCaptureKeepsUserContextSnapshotInsideActiveTurn(t *testing.T) {
	ctx := context.Background()
	store := newTestSQLiteSessionStorage(t, nil)
	session := NewSession("turn-context-capture")
	session.AddMessage(*types.NewUserMessage("inspect"))
	turnID := types.TurnID(session.History[0])
	require.NotEmpty(t, turnID)
	session.AddMessage(*types.NewAssistantMessage("checking"))

	snapshot := types.NewUserMessage("<recall>project context</recall>")
	snapshot.Metadata.Set(types.MetadataKeyContextStage, "recall")
	snapshot.Metadata.Set(types.MetadataKeyContextSnapshot, true)
	session.AddMessage(*snapshot)

	final := types.NewAssistantMessage("done")
	final.Metadata.Set(types.MetadataKeyTurnID, turnID)
	session.AddMessage(*final)
	require.NoError(t, store.Save(ctx, session))

	_, err := store.UpdateWithTurnCapture(ctx, session, TurnCaptureReceipt{
		SessionID: session.ID,
		TurnID:    turnID,
		Outcome:   "success",
	})
	require.NoError(t, err, "request-scoped user context must not split the active turn range")
}

func TestTurnCaptureRangeIncludesNonTurnRows(t *testing.T) {
	ctx := context.Background()
	store := newTestSQLiteSessionStorage(t, nil)
	session := NewSession("turn-context-range")
	session.AddMessage(*types.NewUserMessage("inspect"))
	turnID := types.TurnID(session.History[0])
	session.AddMessage(*types.NewAssistantMessage("checking"))
	snapshot := types.NewUserMessage("<recall>context</recall>")
	snapshot.Metadata.Set(types.MetadataKeyContextStage, "recall")
	snapshot.Metadata.Set(types.MetadataKeyContextSnapshot, true)
	session.AddMessage(*snapshot)
	final := types.NewAssistantMessage("done")
	final.Metadata.Set(types.MetadataKeyTurnID, turnID)
	session.AddMessage(*final)
	require.NoError(t, store.Save(ctx, session))

	// Simulate legacy/request-scoped rows that intentionally do not carry the
	// conversational turn id. The range must still be validated by global seq,
	// not by a turn_id-filtered row list.
	_, err := store.db.ExecContext(ctx, `
UPDATE session_messages SET turn_id = ''
WHERE session_id = ? AND seq = 3
`, session.ID)
	require.NoError(t, err)

	_, err = store.UpdateWithTurnCapture(ctx, session, TurnCaptureReceipt{
		SessionID: session.ID,
		TurnID:    turnID,
		Outcome:   "success",
	})
	require.NoError(t, err, "non-turn context rows inside a turn range must not be reported as gaps")
}

func TestCanonicalTurnRangeDetectsTrueGap(t *testing.T) {
	ctx := context.Background()
	store := newTestSQLiteSessionStorage(t, nil)
	session := NewSession("turn-true-gap")
	session.AddMessage(*types.NewUserMessage("inspect"))
	turnID := types.TurnID(session.History[0])
	session.AddMessage(*types.NewAssistantMessage("checking"))
	final := types.NewAssistantMessage("done")
	final.Metadata.Set(types.MetadataKeyTurnID, turnID)
	session.AddMessage(*final)
	require.NoError(t, store.Save(ctx, session))
	_, err := store.db.ExecContext(ctx, `
DELETE FROM session_messages WHERE session_id = ? AND seq = 2
`, session.ID)
	require.NoError(t, err)

	tx, err := store.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	_, _, _, err = store.loadCanonicalTurnRangeTx(ctx, tx, session.ID, turnID)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrCanonicalSequenceGap), "actual missing seq must stay a hard error: %v", err)
}
