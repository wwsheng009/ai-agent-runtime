package agentmailbox

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveDirectCompletionKeyUsesEventIdentity(t *testing.T) {
	for _, durable := range []bool{false, true} {
		name := "memory"
		if durable {
			name = "sqlite"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var store Store = NewMemoryStore()
			if durable {
				sqlite, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "completion.sqlite"))
				require.NoError(t, err)
				t.Cleanup(func() { _ = sqlite.Close() })
				store = sqlite
			}
			bindings := store.(DirectExecutionBindingStore)
			first, err := bindings.RegisterDirectRequiredTask(ctx, DirectExecutionKey{
				ParentSessionID: "parent", OriginTurnID: "turn-one", TaskID: "child",
			})
			require.NoError(t, err)
			second, err := bindings.RegisterDirectRequiredTask(ctx, DirectExecutionKey{
				ParentSessionID: "parent", OriginTurnID: "turn-two", TaskID: "child", ExecutionGeneration: 2,
			})
			require.NoError(t, err)
			for _, pair := range [][2]DirectExecutionKey{{first, second}, {second, first}} {
				eventKey, snapshot := pair[0], pair[1]
				got, err := ResolveDirectCompletionKey(ctx, store, snapshot, map[string]interface{}{
					"origin_turn_id": eventKey.OriginTurnID, "execution_generation": eventKey.ExecutionGeneration,
				})
				require.NoError(t, err)
				require.Equal(t, eventKey, got)
			}
			// A turn-only event can recover that turn's unique binding. It must
			// not borrow generation two from a newer session snapshot.
			got, err := ResolveDirectCompletionKey(ctx, store, second, map[string]interface{}{"origin_turn_id": first.OriginTurnID})
			require.NoError(t, err)
			require.Equal(t, first, got)
			for _, payload := range []map[string]interface{}{
				nil,
				{"execution_generation": 2},
				{"origin_turn_id": "unbound-turn"},
				{"origin_turn_id": "turn-one", "execution_generation": "1"},
				{"origin_turn_id": "turn-one", "execution_generation": 1.5},
				{"origin_turn_id": "turn-one", "execution_generation": 0},
				{"origin_turn_id": "turn-one", "execution_generation": nil},
			} {
				_, err := ResolveDirectCompletionKey(ctx, store, second, payload)
				require.ErrorIs(t, err, ErrDirectExecutionMismatch)
			}
			_, err = bindings.RegisterDirectRequiredTask(ctx, DirectExecutionKey{
				ParentSessionID: "parent", OriginTurnID: "turn-two", TaskID: "child",
			})
			require.NoError(t, err)
			_, err = ResolveDirectCompletionKey(ctx, store, second, map[string]interface{}{"origin_turn_id": "turn-two"})
			require.ErrorIs(t, err, ErrDirectExecutionMismatch)
			got, err = ResolveDirectCompletionKey(ctx, store, first, map[string]interface{}{
				"origin_turn_id": "turn-two", "execution_generation": json.Number("2"),
			})
			require.NoError(t, err)
			require.Equal(t, second, got)
			// Partial identity cannot invent a generation even when the child
			// has no execution history at all.
			unbound := DirectExecutionKey{
				ParentSessionID: "parent", OriginTurnID: "unbound-turn", TaskID: "unbound-child",
			}
			_, err = ResolveDirectCompletionKey(ctx, store, unbound, map[string]interface{}{"origin_turn_id": "unbound-turn"})
			require.ErrorIs(t, err, ErrDirectExecutionMismatch)
			highWater, err := store.HighWater(ctx, "parent")
			require.NoError(t, err)
			require.Zero(t, highWater, "identity inspection must not create a result")
		})
	}
}

func TestResolveDirectCompletionKeyLegacyUniqueBinding(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	key, err := store.RegisterDirectRequiredTask(ctx, DirectExecutionKey{
		ParentSessionID: "parent", OriginTurnID: "turn", TaskID: "child", ExecutionGeneration: 7,
	})
	require.NoError(t, err)
	got, err := ResolveDirectCompletionKey(ctx, store, key, nil)
	require.NoError(t, err)
	require.Equal(t, key, got)
	stale := key
	stale.OriginTurnID = "other-turn"
	_, err = ResolveDirectCompletionKey(ctx, store, stale, nil)
	require.ErrorIs(t, err, ErrDirectExecutionMismatch)
	require.NoError(t, store.RegisterRequiredTask(ctx, "parent", "legacy-turn", "child"))
	_, err = ResolveDirectCompletionKey(ctx, store, key, nil)
	require.ErrorIs(t, err, ErrDirectExecutionMismatch, "legacy required rows also make cross-turn ownership ambiguous")
}
