package agentmailbox

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestPurgeRequiresEveryBoundExecutionTerminal(t *testing.T) {
	for _, otherTurn := range []bool{false, true} {
		sqlite, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sqlite.Close() })
		for index, store := range []Store{NewMemoryStore(), sqlite} {
			name := "memory"
			if index == 1 {
				name = "sqlite"
			}
			t.Run(name+map[bool]string{false: "/same_turn_new_generation", true: "/new_turn"}[otherTurn], func(t *testing.T) {
				ctx := context.Background()
				bindings := store.(DirectExecutionBindingStore)
				first, err := bindings.RegisterDirectRequiredTask(ctx, DirectExecutionKey{
					ParentSessionID: "parent", OriginTurnID: "turn", TaskID: "reused-child",
				})
				if err != nil {
					t.Fatal(err)
				}
				second := first
				second.ExecutionGeneration = 0
				if otherTurn {
					second.OriginTurnID = "next-turn"
				}
				second, err = bindings.RegisterDirectRequiredTask(ctx, second)
				if err != nil {
					t.Fatal(err)
				}
				commit := func(key DirectExecutionKey) {
					t.Helper()
					if err := CommitDirectTerminal(ctx, store, Message{
						ParentSessionID: key.ParentSessionID, OriginTurnID: key.OriginTurnID,
						TaskID: key.TaskID, ChildID: key.TaskID, ExecutionGeneration: key.ExecutionGeneration,
						Kind: KindTerminal, Status: StatusCompleted, Summary: "real terminal",
					}); err != nil {
						t.Fatal(err)
					}
					if outbox := NewStoreOutbox(store); outbox != nil {
						if _, err := (&Relay{Outbox: outbox, Mailbox: store}).RunOnce(ctx); err != nil {
							t.Fatal(err)
						}
					}
				}
				commit(first)
				if err := store.(MaintenanceStore).PurgeSession(ctx, "parent"); !errors.Is(err, ErrPurgeBlocked) {
					t.Fatalf("old result discharged a different execution: %v", err)
				}
				commit(second)
				if err := store.(MaintenanceStore).PurgeSession(ctx, "parent"); err != nil {
					t.Fatalf("purge after all executions completed: %v", err)
				}
			})
		}
	}
}
