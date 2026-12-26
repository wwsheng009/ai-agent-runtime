package agentmailbox

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRequiredWatchdogResumesAfterApproval(t *testing.T) {
	ctx := context.Background()
	for _, s := range requiredWatchdogTestStores(t) {
		t.Run(testStoreName(s), func(t *testing.T) {
			key := requiredWatchdogTestKey("child")
			key.ExecutionGeneration = 2
			_, err := s.(DirectExecutionBindingStore).RegisterDirectRequiredTask(ctx, key)
			require.NoError(t, err)
			msg := Message{MessageID: "ask", ParentSessionID: key.ParentSessionID, TaskID: key.TaskID, OriginTurnID: key.OriginTurnID,
				ExecutionGeneration: 2, Kind: KindAttention, Status: StatusNeedsAttention, ErrorClass: "approval_required"}
			_, _, err = s.Append(ctx, msg)
			require.NoError(t, err)
			probes := 0
			options := RequiredTaskWatchOptions{Now: time.Now().UTC(), Probe: func(context.Context, RequiredTaskWatchState) (RequiredTaskLiveness, string, error) {
				probes++
				return RequiredTaskLivenessAlive, "", nil
			}}
			_, err = ReconcileRequiredTasks(ctx, s, options)
			require.NoError(t, err)
			require.Zero(t, probes)
			msg.Kind, msg.Status, msg.ErrorClass = KindProgress, StatusRunning, ""
			for _, id := range []string{"resolved", "stale"} {
				msg.MessageID = id
				if id == "stale" {
					msg.ExecutionGeneration = 1
				}
				_, _, err = s.Append(ctx, msg)
				require.NoError(t, err)
			}
			options.Now = options.Now.Add(time.Minute)
			_, err = ReconcileRequiredTasks(ctx, s, options)
			require.NoError(t, err)
			require.Equal(t, 1, probes)
		})
	}
}

func TestRequiredWatchdogIsolatesTurns(t *testing.T) {
	ctx := context.Background()
	for _, store := range requiredWatchdogTestStores(t) {
		t.Run(testStoreName(store), func(t *testing.T) {
			bindings := store.(DirectExecutionBindingStore)
			key := requiredWatchdogTestKey("same-child")
			now := time.Now().UTC()
			for _, turn := range []string{"first", "second"} {
				key.OriginTurnID = turn
				_, err := bindings.RegisterDirectRequiredTask(ctx, key)
				require.NoError(t, err)
				options := RequiredTaskWatchOptions{Now: now, MaxAttempts: 1, Probe: func(context.Context, RequiredTaskWatchState) (RequiredTaskLiveness, string, error) {
					return RequiredTaskLivenessMissing, "missing", nil
				}}
				_, err = ReconcileRequiredTasks(ctx, store, options)
				require.NoError(t, err)
				options.Now = now.Add(time.Minute)
				result, err := ReconcileRequiredTasks(ctx, store, options)
				require.NoError(t, err)
				require.Equal(t, 1, result.Attention)
			}
			if outbox := NewStoreOutbox(store); outbox != nil {
				relay := Relay{Mailbox: store, Outbox: outbox, Now: func() time.Time { return now.Add(time.Hour) }}
				_, err := relay.RunOnce(ctx)
				require.NoError(t, err)
			}
			reports, err := store.ReadAfter(ctx, key.ParentSessionID, ConsumerParent, 0, 10)
			require.NoError(t, err)
			require.Len(t, reports, 2)
			require.NotEqual(t, reports[0].MessageID, reports[1].MessageID)
			require.NotEqual(t, reports[0].OriginTurnID, reports[1].OriginTurnID)
		})
	}
}

func TestRequiredWatchdogIgnoresStaleWrites(t *testing.T) {
	ctx := context.Background()
	for _, store := range requiredWatchdogTestStores(t) {
		t.Run(testStoreName(store), func(t *testing.T) {
			bindings := store.(DirectExecutionBindingStore)
			watch := store.(RequiredTaskWatchStore)
			key := requiredWatchdogTestKey("same-child")
			_, err := bindings.RegisterDirectRequiredTask(ctx, key)
			require.NoError(t, err)
			old, err := watch.ListPendingRequiredTasks(ctx, time.Now(), 10)
			require.NoError(t, err)
			require.Len(t, old, 1)
			key.ExecutionGeneration++
			_, err = bindings.RegisterDirectRequiredTask(ctx, key)
			require.NoError(t, err)
			_, err = watch.RecordRequiredTaskWatch(ctx, old[0], RequiredTaskWatchUpdate{Attempts: 2})
			require.ErrorIs(t, err, ErrRequiredTaskWatchMissing)
			require.ErrorIs(t, watch.MarkRequiredTaskAttention(ctx, old[0], "old"), ErrRequiredTaskWatchMissing)
			require.ErrorIs(t, watch.SettleRequiredTaskWatch(ctx, old[0], "old"), ErrRequiredTaskWatchMissing)
			current, err := watch.ListPendingRequiredTasks(ctx, time.Now(), 10)
			require.NoError(t, err)
			require.Len(t, current, 1)
			require.Equal(t, key.ExecutionGeneration, current[0].ExecutionGeneration)
			require.Zero(t, current[0].Attempts)
		})
	}
}

func requiredWatchdogTestStores(t *testing.T) []Store {
	t.Helper()
	stores := []Store{NewMemoryStore()}
	sqlite, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "watchdog.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlite.Close() })
	return append(stores, sqlite)
}

func requiredWatchdogTestKey(taskID string) DirectExecutionKey {
	return DirectExecutionKey{
		ParentSessionID:     "parent-watch",
		OriginTurnID:        "turn-watch",
		TaskID:              taskID,
		ExecutionGeneration: 1,
	}
}

func TestReconcileRequiredTasksWakesBoundedThenAttention(t *testing.T) {
	ctx := context.Background()
	for _, store := range requiredWatchdogTestStores(t) {
		t.Run(testStoreName(store), func(t *testing.T) {
			key := requiredWatchdogTestKey("child-stalled")
			if _, err := store.(DirectExecutionBindingStore).RegisterDirectRequiredTask(ctx, key); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
			wakes := 0
			options := RequiredTaskWatchOptions{
				Now:          now,
				MaxAttempts:  2,
				BaseBackoff:  time.Second,
				MaxBackoff:   time.Minute,
				PollInterval: time.Second,
				InitialGrace: time.Second,
				Probe: func(context.Context, RequiredTaskWatchState) (RequiredTaskLiveness, string, error) {
					return RequiredTaskLivenessIdle, "child has no active execution", nil
				},
				Wake: func(context.Context, RequiredTaskWatchState) error {
					wakes++
					return nil
				},
			}

			first, err := ReconcileRequiredTasks(ctx, store, options)
			if err != nil {
				t.Fatal(err)
			}
			if first.Scanned != 1 || first.Observed != 1 || first.Woken != 0 || wakes != 0 {
				t.Fatalf("first observation must only open grace window: result=%+v wakes=%d", first, wakes)
			}

			early, err := ReconcileRequiredTasks(ctx, store, options)
			if err != nil {
				t.Fatal(err)
			}
			if early.Scanned != 0 {
				t.Fatalf("grace window must defer the next watch: %+v", early)
			}

			options.Now = now.Add(time.Second)
			second, err := ReconcileRequiredTasks(ctx, store, options)
			if err != nil {
				t.Fatal(err)
			}
			if second.Scanned != 1 || second.Woken != 1 || second.Attention != 0 || wakes != 1 {
				t.Fatalf("first stalled attempt must wake once: result=%+v wakes=%d", second, wakes)
			}

			options.Now = now.Add(2 * time.Second)
			final, err := ReconcileRequiredTasks(ctx, store, options)
			if err != nil {
				t.Fatal(err)
			}
			if final.Scanned != 1 || final.Attention != 1 || wakes != 2 {
				t.Fatalf("exhausted attempts must escalate attention: result=%+v wakes=%d", final, wakes)
			}

			var message Message
			if outbox, ok := store.(MessageOutboxStore); ok {
				pending, err := outbox.ListPendingMessages(ctx, options.Now.Add(time.Minute), 10)
				if err != nil {
					t.Fatal(err)
				}
				if len(pending) != 1 {
					t.Fatalf("attention outbox = %+v", pending)
				}
				message = pending[0].Message
			} else {
				messages, err := store.ReadAfter(ctx, key.ParentSessionID, ConsumerParent, 0, 10)
				if err != nil {
					t.Fatal(err)
				}
				if len(messages) != 1 {
					t.Fatalf("attention messages = %+v", messages)
				}
				message = messages[0]
			}
			if message.Kind != KindAttention || message.Status != StatusNeedsAttention ||
				message.TaskID != key.TaskID || message.ChildID != key.TaskID ||
				message.OriginTurnID != key.OriginTurnID ||
				message.ExecutionGeneration != key.ExecutionGeneration ||
				message.ErrorClass != "required_task_stalled" {
				t.Fatalf("unexpected attention message: %+v", message)
			}

			options.Now = now.Add(time.Minute)
			repeated, err := ReconcileRequiredTasks(ctx, store, options)
			if err != nil {
				t.Fatal(err)
			}
			if repeated.Scanned != 0 || repeated.Attention != 0 || wakes != 2 {
				t.Fatalf("attention phase must not busy-loop or keep waking: result=%+v wakes=%d", repeated, wakes)
			}
		})
	}
}

func TestReconcileRequiredTasksAliveDoesNotWakeAndResetsAttempts(t *testing.T) {
	ctx := context.Background()
	for _, store := range requiredWatchdogTestStores(t) {
		t.Run(testStoreName(store), func(t *testing.T) {
			key := requiredWatchdogTestKey("child-alive")
			if _, err := store.(DirectExecutionBindingStore).RegisterDirectRequiredTask(ctx, key); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
			wakes := 0
			options := RequiredTaskWatchOptions{
				Now:          now,
				PollInterval: time.Second,
				BaseBackoff:  time.Second,
				InitialGrace: time.Second,
				Probe: func(context.Context, RequiredTaskWatchState) (RequiredTaskLiveness, string, error) {
					return RequiredTaskLivenessAlive, "", nil
				},
				Wake: func(context.Context, RequiredTaskWatchState) error {
					wakes++
					return nil
				},
			}
			result, err := ReconcileRequiredTasks(ctx, store, options)
			if err != nil {
				t.Fatal(err)
			}
			if result.Scanned != 1 || result.Alive != 1 || wakes != 0 {
				t.Fatalf("alive child must not be woken: result=%+v wakes=%d", result, wakes)
			}
			options.Now = now.Add(500 * time.Millisecond)
			early, err := ReconcileRequiredTasks(ctx, store, options)
			if err != nil {
				t.Fatal(err)
			}
			if early.Scanned != 0 {
				t.Fatalf("alive poll interval must defer the next check: %+v", early)
			}
			options.Now = now.Add(time.Second)
			again, err := ReconcileRequiredTasks(ctx, store, options)
			if err != nil {
				t.Fatal(err)
			}
			if again.Alive != 1 || wakes != 0 {
				t.Fatalf("alive child stays pending: result=%+v wakes=%d", again, wakes)
			}
		})
	}
}

func TestReconcileRequiredTasksSettlesOnExistingTerminal(t *testing.T) {
	ctx := context.Background()
	for _, store := range requiredWatchdogTestStores(t) {
		t.Run(testStoreName(store), func(t *testing.T) {
			key := requiredWatchdogTestKey("child-done")
			if _, err := store.(DirectExecutionBindingStore).RegisterDirectRequiredTask(ctx, key); err != nil {
				t.Fatal(err)
			}
			terminal, err := (Message{
				MessageID:           StableMessageID(key.TaskID, key.ParentSessionID, key.ExecutionGeneration, KindTerminal, StatusCompleted, "unit"),
				ParentSessionID:     key.ParentSessionID,
				OriginTurnID:        key.OriginTurnID,
				ExecutionGeneration: key.ExecutionGeneration,
				TaskID:              key.TaskID,
				ChildID:             key.TaskID,
				Kind:                KindTerminal,
				Status:              StatusCompleted,
				Summary:             "done",
			}).Normalize()
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := store.Append(ctx, terminal); err != nil {
				t.Fatal(err)
			}
			wakes := 0
			result, err := ReconcileRequiredTasks(ctx, store, RequiredTaskWatchOptions{
				Now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
				Probe: func(context.Context, RequiredTaskWatchState) (RequiredTaskLiveness, string, error) {
					return RequiredTaskLivenessIdle, "already terminal", nil
				},
				Wake: func(context.Context, RequiredTaskWatchState) error {
					wakes++
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Scanned != 1 || result.Settled != 1 || result.Attention != 0 || wakes != 0 {
				t.Fatalf("existing terminal must settle without waking: result=%+v wakes=%d", result, wakes)
			}
			repeated, err := ReconcileRequiredTasks(ctx, store, RequiredTaskWatchOptions{
				Now: time.Date(2026, 12, 20, 12, 1, 0, 0, time.UTC),
				Probe: func(context.Context, RequiredTaskWatchState) (RequiredTaskLiveness, string, error) {
					return RequiredTaskLivenessIdle, "already terminal", nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if repeated.Scanned != 0 {
				t.Fatalf("settled task must not be rescanned: %+v", repeated)
			}
		})
	}
}

func TestReconcileRequiredTasksProbeErrorDoesNotConsumeWakeBudget(t *testing.T) {
	ctx := context.Background()
	for _, store := range requiredWatchdogTestStores(t) {
		t.Run(testStoreName(store), func(t *testing.T) {
			key := requiredWatchdogTestKey("child-probe-error")
			if _, err := store.(DirectExecutionBindingStore).RegisterDirectRequiredTask(ctx, key); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
			wakes := 0
			probeErr := errors.New("runtime state read failed")
			options := RequiredTaskWatchOptions{
				Now:          now,
				MaxAttempts:  1,
				BaseBackoff:  time.Second,
				InitialGrace: time.Second,
				Probe: func(context.Context, RequiredTaskWatchState) (RequiredTaskLiveness, string, error) {
					return "", "", probeErr
				},
				Wake: func(context.Context, RequiredTaskWatchState) error {
					wakes++
					return nil
				},
			}
			result, err := ReconcileRequiredTasks(ctx, store, options)
			if err != nil {
				t.Fatal(err)
			}
			if result.ProbeErrors != 1 || result.Woken != 0 || result.Attention != 0 || wakes != 0 {
				t.Fatalf("probe error must not wake or escalate: result=%+v wakes=%d", result, wakes)
			}
			// Fresh grace still applies once the probe recovers.
			options.Now = now.Add(time.Second)
			options.Probe = func(context.Context, RequiredTaskWatchState) (RequiredTaskLiveness, string, error) {
				return RequiredTaskLivenessMissing, "child session is missing", nil
			}
			observed, err := ReconcileRequiredTasks(ctx, store, options)
			if err != nil {
				t.Fatal(err)
			}
			if observed.Observed != 1 || observed.Woken != 0 || wakes != 0 {
				t.Fatalf("recovered probe must observe before waking: result=%+v wakes=%d", observed, wakes)
			}
		})
	}
}

func TestReconcileRequiredTasksNoLeaseAndMissingEscalate(t *testing.T) {
	ctx := context.Background()
	for _, store := range requiredWatchdogTestStores(t) {
		t.Run(testStoreName(store), func(t *testing.T) {
			for _, liveness := range []RequiredTaskLiveness{
				RequiredTaskLivenessClosed,
				RequiredTaskLivenessMissing,
				RequiredTaskLivenessNoLease,
			} {
				key := requiredWatchdogTestKey("child-" + string(liveness))
				if _, err := store.(DirectExecutionBindingStore).RegisterDirectRequiredTask(ctx, key); err != nil {
					t.Fatal(err)
				}
				now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
				current := liveness
				options := RequiredTaskWatchOptions{
					Now:          now,
					MaxAttempts:  1,
					BaseBackoff:  time.Second,
					InitialGrace: time.Second,
					Probe: func(context.Context, RequiredTaskWatchState) (RequiredTaskLiveness, string, error) {
						return current, "child is " + string(current), nil
					},
					Wake: func(context.Context, RequiredTaskWatchState) error {
						return errors.New("cannot revive")
					},
				}
				if _, err := ReconcileRequiredTasks(ctx, store, options); err != nil {
					t.Fatal(err)
				}
				options.Now = now.Add(time.Second)
				result, err := ReconcileRequiredTasks(ctx, store, options)
				if err != nil {
					t.Fatal(err)
				}
				if result.Attention != 1 {
					t.Fatalf("liveness %s must escalate attention: %+v", liveness, result)
				}
			}
		})
	}
}
