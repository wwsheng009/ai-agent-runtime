package agentmailbox

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestReconcilePendingDirectCloseRetainsRequiredAndEscalates(t *testing.T) {
	ctx := context.Background()
	stores := []Store{NewMemoryStore()}
	sqlite, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "recovery.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlite.Close()
	stores = append(stores, sqlite)

	for _, store := range stores {
		t.Run(testStoreName(store), func(t *testing.T) {
			key := DirectExecutionKey{
				ParentSessionID:     "parent-recovery",
				OriginTurnID:        "turn-recovery",
				TaskID:              "child-recovery",
				ExecutionGeneration: 1,
			}
			bindings := store.(DirectExecutionBindingStore)
			if _, err := bindings.RegisterDirectRequiredTask(ctx, key); err != nil {
				t.Fatal(err)
			}
			if intent, err := PrepareRequiredDirectClose(ctx, store, key, "agent_session_closed"); err != nil || intent == nil {
				t.Fatalf("prepare close = (%+v, %v)", intent, err)
			}

			result, err := ReconcilePendingDirectCloseIntents(ctx, store, DirectCloseReconcileOptions{
				Now:         time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
				MaxAttempts: 1,
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Scanned != 1 || result.Attention != 1 {
				t.Fatalf("unexpected recovery result: %+v", result)
			}
			if closing, err := store.(DurableDirectCloseStore).HasDirectClose(ctx, key); err != nil || !closing {
				t.Fatalf("required close must remain after attention: closing=%t err=%v", closing, err)
			}
			if _, required, verifyErr := VerifyRequiredDirectTerminal(ctx, store, key); !required || !errors.Is(verifyErr, ErrDirectTerminalMissing) {
				t.Fatalf("required task must remain without terminal: required=%t err=%v", required, verifyErr)
			}
			intent, found, err := store.(DirectCloseRecoveryStore).ReadDirectCloseIntent(ctx, key)
			if err != nil || !found {
				t.Fatalf("read attention intent = (%+v, %t, %v)", intent, found, err)
			}
			if intent.Phase != DirectClosePhaseAttention || intent.Attempts != 1 {
				t.Fatalf("unexpected attention intent: %+v", intent)
			}
			if outbox, ok := store.(MessageOutboxStore); ok {
				pending, err := outbox.ListPendingMessages(ctx, time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), 10)
				if err != nil {
					t.Fatal(err)
				}
				if len(pending) != 1 || pending[0].Message.Kind != KindAttention || pending[0].Message.ExecutionGeneration != key.ExecutionGeneration {
					t.Fatalf("unexpected attention outbox: %+v", pending)
				}
			} else {
				messages, err := store.ReadAfter(ctx, key.ParentSessionID, ConsumerParent, 0, 10)
				if err != nil {
					t.Fatal(err)
				}
				if len(messages) != 1 || messages[0].Kind != KindAttention || messages[0].ExecutionGeneration != key.ExecutionGeneration {
					t.Fatalf("unexpected attention messages: %+v", messages)
				}
			}

			repeated, err := ReconcilePendingDirectCloseIntents(ctx, store, DirectCloseReconcileOptions{
				Now:         time.Date(2026, 12, 20, 12, 1, 0, 0, time.UTC),
				MaxAttempts: 1,
			})
			if err != nil {
				t.Fatal(err)
			}
			if repeated.Scanned != 0 || repeated.Attention != 0 {
				t.Fatalf("needs_attention must not busy-loop: %+v", repeated)
			}
		})
	}
}

func TestReconcilePendingDirectCloseUsesOnlyConfirmedCancellationEvidence(t *testing.T) {
	ctx := context.Background()
	stores := []Store{NewMemoryStore()}
	sqlite, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "confirmed.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer sqlite.Close()
	stores = append(stores, sqlite)

	for _, store := range stores {
		t.Run(testStoreName(store), func(t *testing.T) {
			key := DirectExecutionKey{
				ParentSessionID:     "parent-confirmed",
				OriginTurnID:        "turn-confirmed",
				TaskID:              "child-confirmed",
				ExecutionGeneration: 1,
			}
			bindings := store.(DirectExecutionBindingStore)
			if _, err := bindings.RegisterDirectRequiredTask(ctx, key); err != nil {
				t.Fatal(err)
			}
			if _, err := PrepareRequiredDirectClose(ctx, store, key, "agent_session_closed"); err != nil {
				t.Fatal(err)
			}
			if err := ConfirmRequiredDirectCloseCancellation(ctx, store, key); err != nil {
				t.Fatal(err)
			}

			result, err := ReconcilePendingDirectCloseIntents(ctx, store, DirectCloseReconcileOptions{
				Now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Completed != 1 || result.Canceled != 1 {
				t.Fatalf("confirmed cancellation was not recovered: %+v", result)
			}
			message, required, err := VerifyRequiredDirectTerminal(ctx, store, key)
			if err != nil || !required || message.Status != StatusCanceled {
				t.Fatalf("recovered canceled terminal = (%+v, %t, %v)", message, required, err)
			}
			if closing, err := store.(DurableDirectCloseStore).HasDirectClose(ctx, key); err != nil || closing {
				t.Fatalf("completed close intent remains: closing=%t err=%v", closing, err)
			}

			repeated, err := ReconcilePendingDirectCloseIntents(ctx, store, DirectCloseReconcileOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if repeated.Scanned != 0 || repeated.Completed != 0 {
				t.Fatalf("recovery must be idempotent: %+v", repeated)
			}
			if terminalStore, ok := store.(DirectTerminalStore); ok {
				message, found, err := terminalStore.ReadDirectTerminal(ctx, key)
				if err != nil || !found || message.Status != StatusCanceled {
					t.Fatalf("unexpected recovered terminal: (%+v, %t, %v)", message, found, err)
				}
			}
		})
	}
}
