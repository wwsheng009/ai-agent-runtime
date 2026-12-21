package agentmailbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestDirectExecutionGenerationFencesSameTask(t *testing.T) {
	ctx := context.Background()
	stores := []Store{NewMemoryStore()}
	sqlite, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlite.Close()
	stores = append(stores, sqlite)

	for _, store := range stores {
		t.Run(testStoreName(store), func(t *testing.T) {
			bindings, ok := store.(DirectExecutionBindingStore)
			if !ok {
				t.Fatalf("store %T does not support direct bindings", store)
			}
			first := DirectExecutionKey{ParentSessionID: "parent", OriginTurnID: "turn", TaskID: "child", ExecutionGeneration: 1}
			second := first
			second.ExecutionGeneration = 2
			boundFirst, err := bindings.RegisterDirectRequiredTask(ctx, first)
			if err != nil {
				t.Fatalf("register generation 1: %v", err)
			}
			boundSecond, err := bindings.RegisterDirectRequiredTask(ctx, second)
			if err != nil {
				t.Fatalf("register generation 2: %v", err)
			}
			if boundFirst.ExecutionGeneration != 1 || boundSecond.ExecutionGeneration != 2 {
				t.Fatalf("unexpected bindings: %+v %+v", boundFirst, boundSecond)
			}
			if _, err := bindings.RegisterDirectRequiredTask(ctx, first); !errors.Is(err, ErrRequiredTaskConflict) {
				t.Fatalf("duplicate generation registration = %v, want conflict", err)
			}
			allocated, err := bindings.RegisterDirectRequiredTask(ctx, DirectExecutionKey{
				ParentSessionID: first.ParentSessionID,
				OriginTurnID:    first.OriginTurnID,
				TaskID:          first.TaskID,
			})
			if err != nil || allocated.ExecutionGeneration != 3 {
				t.Fatalf("zero generation allocation = %+v, want generation 3 (err=%v)", allocated, err)
			}
			if resolved, found, err := bindings.ResolveDirectRequiredTask(ctx, second); err != nil || !found || resolved.ExecutionGeneration != 2 {
				t.Fatalf("resolve generation 2 = (%+v, %t, %v)", resolved, found, err)
			}

			firstTerminal := Message{
				ParentSessionID:     first.ParentSessionID,
				OriginTurnID:        first.OriginTurnID,
				ExecutionGeneration: first.ExecutionGeneration,
				TaskID:              first.TaskID,
				ChildID:             first.TaskID,
				Kind:                KindTerminal,
				Status:              StatusCompleted,
				Summary:             "generation one",
			}
			secondTerminal := firstTerminal
			secondTerminal.ExecutionGeneration = second.ExecutionGeneration
			secondTerminal.Summary = "generation two"
			if err := CommitDirectTerminal(ctx, store, firstTerminal); err != nil {
				t.Fatalf("commit generation 1: %v", err)
			}
			if err := CommitDirectTerminal(ctx, store, secondTerminal); err != nil {
				t.Fatalf("commit generation 2: %v", err)
			}
			if first.messageID() == second.messageID() {
				t.Fatal("different execution generations must have different message ids")
			}
			if got, found, err := store.(DirectTerminalStore).ReadDirectTerminal(ctx, second); err != nil || !found || got.Summary != "generation two" {
				t.Fatalf("read generation 2 = (%+v, %t, %v)", got, found, err)
			}

			lateFirst := firstTerminal
			lateFirst.Status = StatusCanceled
			lateFirst.Summary = "late generation one cancellation"
			winner, inserted, err := store.(DirectTerminalStore).CommitDirectTerminal(ctx, lateFirst)
			if err != nil || inserted || winner.Summary != "generation one" {
				t.Fatalf("late generation 1 commit = (%+v, %t, %v)", winner, inserted, err)
			}
			if got, found, err := store.(DirectTerminalStore).ReadDirectTerminal(ctx, first); err != nil || !found || got.Summary != "generation one" {
				t.Fatalf("generation 1 was overwritten = (%+v, %t, %v)", got, found, err)
			}
		})
	}
}

func TestDirectCloseIntentSeparatesGenerations(t *testing.T) {
	ctx := context.Background()
	stores := []Store{NewMemoryStore()}
	sqlite, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlite.Close()
	stores = append(stores, sqlite)

	for _, store := range stores {
		t.Run(testStoreName(store), func(t *testing.T) {
			bindings := store.(DirectExecutionBindingStore)
			first := DirectExecutionKey{ParentSessionID: "parent", OriginTurnID: "turn", TaskID: "child", ExecutionGeneration: 1}
			second := first
			second.ExecutionGeneration = 2
			if _, err := bindings.RegisterDirectRequiredTask(ctx, first); err != nil {
				t.Fatal(err)
			}
			if _, err := bindings.RegisterDirectRequiredTask(ctx, second); err != nil {
				t.Fatal(err)
			}
			if intent, err := PrepareRequiredDirectClose(ctx, store, first, "agent_session_closed"); err != nil || intent == nil {
				t.Fatalf("prepare generation 1 = (%+v, %v)", intent, err)
			}
			if intent, err := PrepareRequiredDirectClose(ctx, store, second, "agent_session_closed"); err != nil || intent == nil {
				t.Fatalf("prepare generation 2 = (%+v, %v)", intent, err)
			}
			if err := CommitDirectTerminal(ctx, store, Message{
				ParentSessionID: first.ParentSessionID, OriginTurnID: first.OriginTurnID,
				ExecutionGeneration: first.ExecutionGeneration, TaskID: first.TaskID, ChildID: first.TaskID,
				Kind: KindTerminal, Status: StatusCanceled, Summary: "closed one",
			}); err != nil {
				t.Fatal(err)
			}
			if err := CompleteRequiredDirectClose(ctx, store, first); err != nil {
				t.Fatalf("complete generation 1: %v", err)
			}
			if closing, err := store.(DurableDirectCloseStore).HasDirectClose(ctx, first); err != nil || closing {
				t.Fatalf("generation 1 admission after close = (%t, %v)", closing, err)
			}
			if closing, err := store.(DurableDirectCloseStore).HasDirectClose(ctx, second); err != nil || !closing {
				t.Fatalf("generation 2 close intent was cleared = (%t, %v)", closing, err)
			}
		})
	}
}

func TestSQLiteStoreMigratesLegacyGenerationTables(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy-mailbox.sqlite")
	db, err := sql.Open("sqlite3", sqliteMailboxDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, `
CREATE TABLE agent_mailbox_direct_close_intents (
	parent_session_id TEXT NOT NULL,
	origin_turn_id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	request_id TEXT NOT NULL,
	reason TEXT NOT NULL,
	phase TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (parent_session_id, origin_turn_id, task_id)
);
CREATE TABLE agent_mailbox_direct_terminals (
	parent_session_id TEXT NOT NULL,
	origin_turn_id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	execution_generation INTEGER NOT NULL CHECK (execution_generation = 1),
	message_id TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	PRIMARY KEY (parent_session_id, origin_turn_id, task_id, execution_generation)
);
CREATE TABLE agent_mailbox_direct_execution_bindings (
	parent_session_id TEXT NOT NULL,
	origin_turn_id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	execution_generation INTEGER NOT NULL DEFAULT 1,
	registered_at TEXT NOT NULL,
	PRIMARY KEY (parent_session_id, origin_turn_id, task_id)
);`)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := OpenSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bindings := DirectExecutionBindingStore(store)
	first := DirectExecutionKey{ParentSessionID: "parent", OriginTurnID: "turn", TaskID: "child", ExecutionGeneration: 1}
	second := first
	second.ExecutionGeneration = 2
	if _, err := bindings.RegisterDirectRequiredTask(ctx, first); err != nil {
		t.Fatalf("register migrated generation 1: %v", err)
	}
	if _, err := bindings.RegisterDirectRequiredTask(ctx, second); err != nil {
		t.Fatalf("register migrated generation 2: %v", err)
	}
	if err := CommitDirectTerminal(ctx, store, Message{
		ParentSessionID: second.ParentSessionID, OriginTurnID: second.OriginTurnID,
		ExecutionGeneration: second.ExecutionGeneration, TaskID: second.TaskID, ChildID: second.TaskID,
		Kind: KindTerminal, Status: StatusCompleted, Summary: "migrated generation two",
	}); err != nil {
		t.Fatalf("commit migrated generation 2: %v", err)
	}
	if _, found, err := store.ReadDirectTerminal(ctx, second); err != nil || !found {
		t.Fatalf("read migrated generation 2 = (found=%t, err=%v)", found, err)
	}
}

func TestPurgeSessionRemovesDirectGenerationState(t *testing.T) {
	ctx := context.Background()
	stores := []Store{NewMemoryStore()}
	sqlite, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlite.Close()
	stores = append(stores, sqlite)

	for _, store := range stores {
		t.Run(testStoreName(store), func(t *testing.T) {
			bindings := store.(DirectExecutionBindingStore)
			key := DirectExecutionKey{
				ParentSessionID: "purge-parent", OriginTurnID: "turn", TaskID: "child",
				ExecutionGeneration: 2,
			}
			if _, err := bindings.RegisterDirectRequiredTask(ctx, key); err != nil {
				t.Fatal(err)
			}
			if _, err := PrepareRequiredDirectClose(ctx, store, key, "agent_session_closed"); err != nil {
				t.Fatal(err)
			}
			if err := CommitDirectTerminal(ctx, store, Message{
				ParentSessionID: key.ParentSessionID, OriginTurnID: key.OriginTurnID,
				ExecutionGeneration: key.ExecutionGeneration, TaskID: key.TaskID, ChildID: key.TaskID,
				Kind: KindTerminal, Status: StatusCanceled, Summary: "purge me",
			}); err != nil {
				t.Fatal(err)
			}
			terminal, found, err := store.(DirectTerminalStore).ReadDirectTerminal(ctx, key)
			if err != nil || !found {
				t.Fatalf("read terminal after commit: found=%t err=%v", found, err)
			}
			maintenance := store.(MaintenanceStore)
			if err := maintenance.PurgeSession(ctx, key.ParentSessionID); !errors.Is(err, ErrPurgeBlocked) {
				t.Fatalf("purge with open close intent = %v, want %v", err, ErrPurgeBlocked)
			}
			if err := CompleteRequiredDirectClose(ctx, store, key); err != nil {
				t.Fatal(err)
			}
			if outbox, ok := store.(MessageOutboxStore); ok {
				if err := outbox.MarkMessagePublished(ctx, terminal.MessageID, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			}
			if err := maintenance.PurgeSession(ctx, key.ParentSessionID); err != nil {
				t.Fatal(err)
			}
			if _, found, err := bindings.ResolveDirectRequiredTask(ctx, key); err != nil || found {
				t.Fatalf("binding remained after purge: found=%t err=%v", found, err)
			}
			if _, found, err := store.(DirectTerminalStore).ReadDirectTerminal(ctx, key); err != nil || found {
				t.Fatalf("terminal remained after purge: found=%t err=%v", found, err)
			}
			if closing, err := store.(DurableDirectCloseStore).HasDirectClose(ctx, key); err != nil || closing {
				t.Fatalf("close intent remained after purge: closing=%t err=%v", closing, err)
			}
		})
	}
}

func TestZeroGenerationCompletionRecoversSingleDurableBinding(t *testing.T) {
	ctx := context.Background()
	stores := []Store{NewMemoryStore()}
	sqlite, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlite.Close()
	stores = append(stores, sqlite)

	for _, store := range stores {
		t.Run(testStoreName(store), func(t *testing.T) {
			bindings := store.(DirectExecutionBindingStore)
			key := DirectExecutionKey{
				ParentSessionID: "recover-parent", OriginTurnID: "turn", TaskID: "child",
				ExecutionGeneration: 2,
			}
			if _, err := bindings.RegisterDirectRequiredTask(ctx, key); err != nil {
				t.Fatal(err)
			}
			if err := CommitDirectTerminal(ctx, store, Message{
				ParentSessionID: key.ParentSessionID, OriginTurnID: key.OriginTurnID,
				TaskID: key.TaskID, ChildID: key.TaskID, Kind: KindTerminal,
				Status: StatusCompleted, Summary: "recovered generation",
			}); err != nil {
				t.Fatalf("zero-generation completion: %v", err)
			}
			stored, found, err := store.(DirectTerminalStore).ReadDirectTerminal(ctx, key)
			if err != nil || !found || stored.ExecutionGeneration != key.ExecutionGeneration {
				t.Fatalf("recovered terminal = (%+v, %t, %v)", stored, found, err)
			}
		})
	}
}

func TestZeroGenerationCompletionFailsClosedWhenBindingsAreAmbiguous(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	bindings := DirectExecutionBindingStore(store)
	first := DirectExecutionKey{
		ParentSessionID: "ambiguous-parent", OriginTurnID: "turn", TaskID: "child",
		ExecutionGeneration: 1,
	}
	second := first
	second.ExecutionGeneration = 2
	if _, err := bindings.RegisterDirectRequiredTask(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := bindings.RegisterDirectRequiredTask(ctx, second); err != nil {
		t.Fatal(err)
	}
	err := CommitDirectTerminal(ctx, store, Message{
		ParentSessionID: first.ParentSessionID, OriginTurnID: first.OriginTurnID,
		TaskID: first.TaskID, ChildID: first.TaskID, Kind: KindTerminal,
		Status: StatusCompleted, Summary: "must not guess",
	})
	if !errors.Is(err, ErrDirectExecutionMismatch) {
		t.Fatalf("ambiguous zero-generation completion error = %v, want mismatch", err)
	}
}

func testStoreName(store Store) string {
	return fmt.Sprintf("%T", store)
}
