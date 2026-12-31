package agentmailbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSQLiteStoreOpenRetriesTransientLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mailbox.sqlite")
	first, err := OpenSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := first.db.Exec("BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, err := first.db.Exec("ROLLBACK")
		released <- err
	}()

	// Hold the lock longer than a single SQLite busy timeout.
	second, err := OpenSQLiteStore("file:" + filepath.ToSlash(path) + "?_pragma=busy_timeout(20)")
	if releaseErr := <-released; releaseErr != nil {
		t.Fatal(releaseErr)
	}
	if err != nil {
		t.Fatalf("reopen after transient lock: %v", err)
	}
	defer second.Close()
	if _, _, err := second.Append(context.Background(), testMessage("m", "s", "t", KindTerminal, StatusCompleted)); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteStoreConcurrentBootstrapAndReadOnlyReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mailbox.sqlite")
	const clients = 6
	start := make(chan struct{})
	results := make(chan error, clients)
	for i := 0; i < clients; i++ {
		go func() {
			<-start
			store, err := OpenSQLiteStore(path)
			if err == nil {
				err = store.Close()
			}
			results <- err
		}()
	}
	close(start)
	for i := 0; i < clients; i++ {
		if err := <-results; err != nil {
			t.Errorf("concurrent open: %v", err)
		}
	}

	// A current mailbox must not need a writer lock just to open.
	store, err := OpenSQLiteStore("file:" + filepath.ToSlash(path) + "?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var version int
	if err := store.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != sqliteMailboxSchemaVersion {
		t.Fatalf("schema version=%d, err=%v", version, err)
	}
	if _, err := store.ListPendingRequiredTasks(context.Background(), time.Now(), 10); err != nil {
		t.Fatalf("watch columns not ready: %v", err)
	}
}

func TestSQLiteStoreFailedMigrationRollsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mailbox.sqlite")
	db, err := sql.Open("sqlite3", sqliteMailboxDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Incompatible legacy table makes index creation fail after some DDL.
	if _, err := db.Exec(`CREATE TABLE agent_mailbox_outbox (message_id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if store, err := OpenSQLiteStore(path); err == nil {
		store.Close()
		t.Fatal("accepted incompatible schema")
	}
	var version, created int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='agent_mailbox_messages'`).Scan(&created); err != nil {
		t.Fatal(err)
	}
	if version != 0 || created != 0 {
		t.Fatalf("partial migration persisted: version=%d messages table=%d", version, created)
	}
}

func TestSQLiteStoreCreatesMissingParentDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions", "runtime", "agent_mailbox", "default.sqlite")

	store, err := OpenSQLiteStore(path)
	if err != nil {
		t.Fatalf("open store in missing parent directory: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		t.Fatalf("mailbox parent directory was not created: %v", err)
	}
}

func TestSQLiteStoreDurableIdempotencyAndCursor(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "mailbox.sqlite")

	store, err := OpenSQLiteStore(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	first := testMessage("m1", "s1", "t1", KindTerminal, StatusCompleted)
	stored, inserted, err := store.Append(ctx, first)
	if err != nil || !inserted || stored.Seq != 1 {
		t.Fatalf("append first = (%+v, %v, %v)", stored, inserted, err)
	}
	duplicate, inserted, err := store.Append(ctx, first)
	if err != nil || inserted || duplicate.Seq != 1 {
		t.Fatalf("duplicate append = (%+v, %v, %v)", duplicate, inserted, err)
	}
	conflict := first
	conflict.Summary = "different"
	if _, _, err := store.Append(ctx, conflict); !errors.Is(err, ErrMessageConflict) {
		t.Fatalf("conflict error = %v, want %v", err, ErrMessageConflict)
	}
	second := testMessage("m2", "s1", "t2", KindTerminal, StatusFailed)
	if _, _, err := store.Append(ctx, second); err != nil {
		t.Fatalf("append second: %v", err)
	}
	if err := store.Ack(ctx, "s1", ConsumerParent, 1); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened, err := OpenSQLiteStore(path)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer reopened.Close()
	page, err := reopened.ReadAfter(ctx, "s1", ConsumerParent, 1, 10)
	if err != nil || len(page) != 1 || page[0].MessageID != "m2" {
		t.Fatalf("reopened page = (%+v, %v)", page, err)
	}
	cursor, err := reopened.Cursor(ctx, "s1", ConsumerParent)
	if err != nil || cursor != 1 {
		t.Fatalf("reopened cursor = (%d, %v), want 1", cursor, err)
	}
	high, err := reopened.HighWater(ctx, "s1")
	if err != nil || high != 2 {
		t.Fatalf("reopened high water = (%d, %v), want 2", high, err)
	}
	if err := reopened.Ack(ctx, "s1", ConsumerParent, 99); !errors.Is(err, ErrAckBeyondHighMark) {
		t.Fatalf("ack beyond high water = %v, want %v", err, ErrAckBeyondHighMark)
	}
}

func TestSQLiteStoreProgressCoalescesWithMonotonicHighWater(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	first := testMessage("p1", "s1", "t1", KindProgress, StatusRunning)
	second := testMessage("p2", "s1", "t1", KindProgress, StatusRunning)
	first.Summary = "step 1"
	second.Summary = "step 2"
	if stored, _, err := store.Append(ctx, first); err != nil || stored.Seq != 1 {
		t.Fatalf("append first progress = (%+v, %v)", stored, err)
	}
	if stored, _, err := store.Append(ctx, second); err != nil || stored.Seq != 2 {
		t.Fatalf("append second progress = (%+v, %v)", stored, err)
	}
	messages, err := store.ReadAfter(ctx, "s1", ConsumerParent, 0, 10)
	if err != nil || len(messages) != 1 || messages[0].MessageID != "p2" || messages[0].Seq != 2 {
		t.Fatalf("coalesced progress = (%+v, %v)", messages, err)
	}
	terminal := testMessage("done", "s1", "t1", KindTerminal, StatusCompleted)
	if stored, _, err := store.Append(ctx, terminal); err != nil || stored.Seq != 3 {
		t.Fatalf("terminal after coalesce = (%+v, %v)", stored, err)
	}
	high, err := store.HighWater(ctx, "s1")
	if err != nil || high != 3 {
		t.Fatalf("high water = (%d, %v), want 3", high, err)
	}
}

func TestSQLiteStoreRepairsStaleHighWaterFromMessageLedger(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	for index := 1; index <= 4; index++ {
		msg := testMessage(fmt.Sprintf("m%d", index), "s1", fmt.Sprintf("t%d", index), KindTerminal, StatusCompleted)
		if stored, _, err := store.Append(ctx, msg); err != nil || stored.Seq != int64(index) {
			t.Fatalf("append %d = (%+v, %v)", index, stored, err)
		}
	}
	// Reproduce the live shape: rows through seq 4 are durable, but the
	// high-water row regressed to 2.
	if _, err := store.db.ExecContext(ctx, `
UPDATE agent_mailbox_high_water SET high_water = 2 WHERE parent_session_id = 's1'
`); err != nil {
		t.Fatalf("regress high water: %v", err)
	}
	high, err := store.HighWater(ctx, "s1")
	if err != nil || high != 4 {
		t.Fatalf("high water after regression = (%d, %v), want 4", high, err)
	}
	if err := store.Ack(ctx, "s1", ConsumerParent, 4); err != nil {
		t.Fatalf("ack durable seq 4: %v", err)
	}
	next := testMessage("m5", "s1", "t5", KindTerminal, StatusCompleted)
	stored, _, err := store.Append(ctx, next)
	if err != nil || stored.Seq != 5 {
		t.Fatalf("append after stale high water = (%+v, %v), want seq 5", stored, err)
	}
	high, err = store.HighWater(ctx, "s1")
	if err != nil || high != 5 {
		t.Fatalf("high water after append = (%d, %v), want 5", high, err)
	}
}

func TestSQLiteStoreGenericOutboxPublishesIdempotently(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	outbox := NewStoreOutbox(store)
	if outbox == nil {
		t.Fatal("sqlite store must expose a generic outbox")
	}
	msg := testMessage("m1", "s1", "t1", KindTerminal, StatusCompleted)
	if err := EnqueueOrAppend(ctx, store, msg); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if err := EnqueueOrAppend(ctx, store, msg); err != nil {
		t.Fatalf("enqueue duplicate: %v", err)
	}
	relay := &Relay{Outbox: outbox, Mailbox: store}
	result, err := relay.RunOnce(ctx)
	if err != nil || result.Published != 1 {
		t.Fatalf("relay result = (%+v, %v)", result, err)
	}
	messages, err := store.ReadAfter(ctx, "s1", ConsumerParent, 0, 10)
	if err != nil || len(messages) != 1 || messages[0].MessageID != "m1" {
		t.Fatalf("published messages = (%+v, %v)", messages, err)
	}
	result, err = relay.RunOnce(ctx)
	if err != nil || result.Published != 0 {
		t.Fatalf("second relay result = (%+v, %v)", result, err)
	}
}

func TestSQLiteStoreDirectTerminalUsesOneWinnerAndDurableOutbox(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "mailbox.sqlite")
	store, err := OpenSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	key := DirectExecutionKey{ParentSessionID: "parent", OriginTurnID: "parent-turn", TaskID: "child"}
	completed := Message{ParentSessionID: key.ParentSessionID, OriginTurnID: key.OriginTurnID, TaskID: key.TaskID, ChildID: key.TaskID, Kind: KindTerminal, Status: StatusCompleted, Summary: "completed"}
	winner, inserted, err := store.CommitDirectTerminal(ctx, completed)
	if err != nil || !inserted || winner.Status != StatusCompleted {
		t.Fatalf("commit completed = (%+v, %v, %v)", winner, inserted, err)
	}
	canceled := completed
	canceled.Status, canceled.Summary, canceled.ErrorClass = StatusCanceled, "close", "canceled"
	winner, inserted, err = store.CommitDirectTerminal(ctx, canceled)
	if err != nil || inserted || winner.Status != StatusCompleted || winner.MessageID != key.messageID() {
		t.Fatalf("losing candidate = (%+v, %v, %v)", winner, inserted, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	stored, found, err := store.ReadDirectTerminal(ctx, key)
	if err != nil || !found || stored.Status != StatusCompleted || stored.MessageID != winner.MessageID {
		t.Fatalf("durable terminal = (%+v, %v, %v)", stored, found, err)
	}
	pending, err := store.ListPendingMessages(ctx, stored.CreatedAt, 10)
	if err != nil || len(pending) != 1 || pending[0].Message.MessageID != winner.MessageID {
		t.Fatalf("durable outbox = (%+v, %v)", pending, err)
	}
}

func TestSQLiteStoreDirectTerminalAdoptsOriginalBoundMessage(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	original := testMessage("legacy-original-id", "parent", "child", KindTerminal, StatusFailed)
	original.OriginTurnID = "parent-turn"
	if _, _, err := store.Append(ctx, original); err != nil {
		t.Fatal(err)
	}
	candidate := original
	candidate.MessageID, candidate.Status, candidate.Summary = "", StatusCanceled, "replacement must not win"
	winner, inserted, err := store.CommitDirectTerminal(ctx, candidate)
	if err != nil || inserted || winner.MessageID != original.MessageID || winner.Status != StatusFailed {
		t.Fatalf("adopt original = (%+v, %v, %v)", winner, inserted, err)
	}
}

func TestVerifyRequiredDirectTerminalNeverInventsResult(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	key := DirectExecutionKey{ParentSessionID: "parent", OriginTurnID: "turn", TaskID: "child"}
	if err := store.RegisterRequiredTask(ctx, key.ParentSessionID, key.OriginTurnID, key.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, required, err := VerifyRequiredDirectTerminal(ctx, store, key); !required || !errors.Is(err, ErrDirectTerminalMissing) {
		t.Fatalf("missing terminal = (required=%t, err=%v)", required, err)
	}
	if tasks, err := store.ListRequiredTasks(ctx, key.ParentSessionID, key.OriginTurnID); err != nil || len(tasks) != 1 || tasks[0] != key.TaskID {
		t.Fatalf("required task was altered: (%v, %v)", tasks, err)
	}
	terminal := Message{ParentSessionID: key.ParentSessionID, OriginTurnID: key.OriginTurnID, TaskID: key.TaskID, ChildID: key.TaskID, Kind: KindTerminal, Status: StatusCanceled, Summary: "explicitly canceled"}
	if _, _, err := store.CommitDirectTerminal(ctx, terminal); err != nil {
		t.Fatal(err)
	}
	if message, required, err := VerifyRequiredDirectTerminal(ctx, store, key); err != nil || !required || message.Status != StatusCanceled {
		t.Fatalf("verified terminal = (%+v, required=%t, err=%v)", message, required, err)
	}
}

func TestDirectCloseIntentScopesAdmissionAndRequiresTerminal(t *testing.T) {
	ctx := context.Background()
	stores := []Store{NewMemoryStore()}
	sqlite, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlite.Close()
	stores = append(stores, sqlite)

	for _, store := range stores {
		t.Run(fmt.Sprintf("%T", store), func(t *testing.T) {
			key := DirectExecutionKey{ParentSessionID: "parent", OriginTurnID: "turn-1", TaskID: "child"}
			otherTurn := DirectExecutionKey{ParentSessionID: key.ParentSessionID, OriginTurnID: "turn-2", TaskID: key.TaskID}
			registrar, ok := store.(RequiredTaskStore)
			if !ok {
				t.Fatalf("store %T does not implement required-task storage", store)
			}
			for _, candidate := range []DirectExecutionKey{key, otherTurn} {
				if err := registrar.RegisterRequiredTask(ctx, candidate.ParentSessionID, candidate.OriginTurnID, candidate.TaskID); err != nil {
					t.Fatal(err)
				}
			}
			intent, err := PrepareRequiredDirectClose(ctx, store, key, "agent_session_closed")
			if err != nil || intent == nil || intent.Phase != "requested" {
				t.Fatalf("prepare close intent = (%+v, %v)", intent, err)
			}
			if otherIntent, err := PrepareRequiredDirectClose(ctx, store, otherTurn, "agent_session_closed"); err != nil || otherIntent == nil {
				t.Fatalf("prepare other-turn close intent = (%+v, %v)", otherIntent, err)
			}
			if closing, err := store.(DurableDirectCloseStore).HasDirectClose(ctx, key); err != nil || !closing {
				t.Fatalf("close admission before terminal = (%t, %v)", closing, err)
			}
			if err := CheckDirectCloseAdmission(ctx, store, key); err == nil {
				t.Fatal("unfinished close intent must reject admission")
			}
			if err := CompleteRequiredDirectClose(ctx, store, key); err == nil {
				t.Fatal("close intent must not complete before terminal acceptance")
			}

			terminal := Message{
				ParentSessionID: key.ParentSessionID,
				OriginTurnID:    key.OriginTurnID,
				TaskID:          key.TaskID,
				ChildID:         key.TaskID,
				Kind:            KindTerminal,
				Status:          StatusCanceled,
				Summary:         "closed",
			}
			if err := CommitDirectTerminal(ctx, store, terminal); err != nil {
				t.Fatal(err)
			}
			if err := CompleteRequiredDirectClose(ctx, store, key); err != nil {
				t.Fatal(err)
			}
			if closing, err := store.(DurableDirectCloseStore).HasDirectClose(ctx, key); err != nil || closing {
				t.Fatalf("close admission after completion = (%t, %v)", closing, err)
			}
			if err := CheckDirectCloseAdmission(ctx, store, key); err != nil {
				t.Fatalf("completed close intent must allow idempotent retry: %v", err)
			}
			if closing, err := store.(DurableDirectCloseStore).HasDirectClose(ctx, otherTurn); err != nil || !closing {
				t.Fatalf("different turn must retain its own intent state = (%t, %v)", closing, err)
			}
		})
	}
}

func TestSQLiteStoreTaskScopedReadIgnoresUnrelatedHistory(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	for index := 0; index < 5; index++ {
		msg := testMessage("other-"+itoaTest(index), "s1", "other-"+itoaTest(index), KindTerminal, StatusCompleted)
		if _, _, err := store.Append(ctx, msg); err != nil {
			t.Fatalf("append unrelated: %v", err)
		}
	}
	target := testMessage("target", "s1", "task-a", KindTerminal, StatusCompleted)
	stored, _, err := store.Append(ctx, target)
	if err != nil {
		t.Fatalf("append target: %v", err)
	}
	messages, err := store.ReadTaskMessages(ctx, "s1", []string{"task-a"}, 10)
	if err != nil || len(messages) != 1 || messages[0].MessageID != stored.MessageID {
		t.Fatalf("task scoped read = (%+v, %v)", messages, err)
	}
}

func TestSQLiteStoreGenericOutboxRejectsSameIDDifferentPayload(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	first := testMessage("outbox-message", "parent", "task-a", KindAttention, StatusNeedsAttention)
	first.OriginTurnID = "turn-a"
	if err := store.EnqueueMessage(ctx, first); err != nil {
		t.Fatalf("enqueue first: %v", err)
	}
	duplicate := first
	duplicate.CreatedAt = first.CreatedAt.Add(time.Minute)
	if err := store.EnqueueMessage(ctx, duplicate); err != nil {
		t.Fatalf("enqueue duplicate: %v", err)
	}
	conflict := first
	conflict.TaskID = "task-b"
	conflict.Summary = "different payload"
	if err := store.EnqueueMessage(ctx, conflict); !errors.Is(err, ErrMessageConflict) {
		t.Fatalf("enqueue conflict = %v, want %v", err, ErrMessageConflict)
	}
	pending, err := store.ListPendingMessages(ctx, time.Now().UTC(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Message.TaskID != "task-a" {
		t.Fatalf("outbox row was overwritten: %+v", pending)
	}
}

func TestSQLiteStoreDirectTerminalRejectsConflictingOutboxPayload(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	key := DirectExecutionKey{ParentSessionID: "parent", OriginTurnID: "turn", TaskID: "task"}
	conflict := Message{
		MessageID:       key.messageID(),
		ParentSessionID: key.ParentSessionID,
		OriginTurnID:    "other-turn",
		TaskID:          "other-task",
		ChildID:         "other-task",
		Kind:            KindTerminal,
		Status:          StatusFailed,
		Summary:         "already persisted failure",
	}
	if err := store.EnqueueMessage(ctx, conflict); err != nil {
		t.Fatalf("enqueue conflicting terminal: %v", err)
	}
	candidate := conflict
	candidate.OriginTurnID = key.OriginTurnID
	candidate.TaskID = key.TaskID
	candidate.ChildID = key.TaskID
	candidate.Status = StatusCanceled
	candidate.Summary = "must not replace failure"
	candidate.MessageID = ""
	if _, _, err := store.CommitDirectTerminal(ctx, candidate); !errors.Is(err, ErrMessageConflict) {
		t.Fatalf("commit conflict = %v, want %v", err, ErrMessageConflict)
	}
	pending, err := store.ListPendingMessages(ctx, time.Now().UTC(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Message.Status != StatusFailed {
		t.Fatalf("conflicting outbox row changed: %+v", pending)
	}
}

func TestSQLiteStoreDirectTerminalReplayDoesNotUnpublishExistingOutbox(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "mailbox.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	key := DirectExecutionKey{ParentSessionID: "parent", OriginTurnID: "turn", TaskID: "task"}
	candidate := Message{
		ParentSessionID: key.ParentSessionID,
		OriginTurnID:    key.OriginTurnID,
		TaskID:          key.TaskID,
		ChildID:         key.TaskID,
		Kind:            KindTerminal,
		Status:          StatusCompleted,
		Summary:         "completed",
	}
	if _, _, err := store.CommitDirectTerminal(ctx, candidate); err != nil {
		t.Fatal(err)
	}
	relay := &Relay{Outbox: NewStoreOutbox(store), Mailbox: store}
	if result, err := relay.RunOnce(ctx); err != nil || result.Published != 1 {
		t.Fatalf("publish original terminal = (%+v, %v)", result, err)
	}
	// Simulate a compacted mailbox message while retaining the durable direct
	// terminal and its already-published outbox row. Replaying the winner must
	// not reset published_at and create a second parent delivery.
	if _, err := store.db.ExecContext(ctx, `
DELETE FROM agent_mailbox_messages
WHERE parent_session_id = ? AND task_id = ?`,
		key.ParentSessionID, key.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CommitDirectTerminal(ctx, candidate); err != nil {
		t.Fatal(err)
	}
	pending, err := store.ListPendingMessages(ctx, time.Now().UTC().Add(time.Second), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("replaying a published terminal requeued it: %+v", pending)
	}
}

func itoaTest(value int) string {
	if value == 0 {
		return "0"
	}
	digits := make([]byte, 0, 8)
	for value > 0 {
		digits = append(digits, byte('0'+value%10))
		value /= 10
	}
	for left, right := 0, len(digits)-1; left < right; left, right = left+1, right-1 {
		digits[left], digits[right] = digits[right], digits[left]
	}
	return string(digits)
}
