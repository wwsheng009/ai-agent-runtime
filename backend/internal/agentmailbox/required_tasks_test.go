package agentmailbox

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTeamRequiredTaskDoesNotImplyDirectBinding(t *testing.T) {
	ctx := context.Background()
	db, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "required.sqlite"))
	require.NoError(t, err)
	defer db.Close()
	for _, store := range []RequiredTaskStore{NewMemoryStore(), db} {
		key := DirectExecutionKey{ParentSessionID: "p", OriginTurnID: "turn", TaskID: "team:run"}
		require.NoError(t, store.RegisterRequiredTask(ctx, "p", "turn", key.TaskID))
		require.NoError(t, store.RegisterRequiredTask(ctx, "p", "turn", "legacy-child"))
		bindings := store.(DirectExecutionBindingStore)
		_, found, err := bindings.ResolveDirectRequiredTask(ctx, key)
		require.NoError(t, err)
		require.False(t, found)
		all, err := bindings.ListDirectRequiredExecutions(ctx, "p", "turn")
		require.NoError(t, err)
		require.Equal(t, []DirectExecutionKey{{ParentSessionID: "p", OriginTurnID: "turn", TaskID: "legacy-child", ExecutionGeneration: 1}}, all)
		child, err := store.(DirectChildExecutionReader).ListDirectChildExecutions(ctx, "p", key.TaskID, 2)
		require.NoError(t, err)
		require.Empty(t, child)
	}
}

func TestRequiredTaskStoreMemoryAndSQLite(t *testing.T) {
	ctx := context.Background()
	memory := NewMemoryStore()
	assertRequiredTaskStore(t, ctx, memory)

	path := filepath.Join(t.TempDir(), "mailbox.sqlite")
	store, err := OpenSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	assertRequiredTaskStore(t, ctx, store)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	tasks, err := reopened.ListRequiredTasks(ctx, "parent-1", "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 || tasks[0] != "child-1" || tasks[1] != "child-2" {
		t.Fatalf("required tasks after reopen = %#v", tasks)
	}
}

func assertRequiredTaskStore(t *testing.T, ctx context.Context, store RequiredTaskStore) {
	t.Helper()
	for _, taskID := range []string{"child-2", "child-1", "child-1"} {
		if err := store.RegisterRequiredTask(ctx, "parent-1", "turn-1", taskID); err != nil {
			t.Fatal(err)
		}
	}
	tasks, err := store.ListRequiredTasks(ctx, "parent-1", "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 || tasks[0] != "child-1" || tasks[1] != "child-2" {
		t.Fatalf("required tasks = %#v", tasks)
	}
	other, err := store.ListRequiredTasks(ctx, "parent-1", "turn-2")
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 0 {
		t.Fatalf("required tasks for another turn = %#v", other)
	}
}

func TestRequiredTaskStoreUnregisterRollsBackSpawnFailure(t *testing.T) {
	ctx := context.Background()
	memory := NewMemoryStore()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, candidate := range []RequiredTaskStore{memory, store} {
		if err := candidate.RegisterRequiredTask(ctx, "parent-1", "turn-1", "child-1"); err != nil {
			t.Fatal(err)
		}
		if err := candidate.UnregisterRequiredTask(ctx, "parent-1", "turn-1", "child-1"); err != nil {
			t.Fatal(err)
		}
		tasks, err := candidate.ListRequiredTasks(ctx, "parent-1", "turn-1")
		if err != nil {
			t.Fatal(err)
		}
		if len(tasks) != 0 {
			t.Fatalf("required tasks after unregister = %#v", tasks)
		}
	}
}
