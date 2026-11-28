package chat

import (
	"context"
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
