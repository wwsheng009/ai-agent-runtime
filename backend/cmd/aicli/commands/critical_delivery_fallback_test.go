package commands

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// Keep the real lease and delivery-receipt capabilities while failing only the
// read/bookkeeping edge under test. All persistence is confined to test stores.
type localCriticalDeliveryStore struct {
	subagentbatch.BatchStore
	subagentbatch.TurnStateStore
	subagentbatch.TurnResumeDeliveryStore
	listErr, getErr, recoverErr, sweepErr, markErr error
	batchErrors                                    map[string]error
	listedTurns                                    []*subagentbatch.TurnSuspension
}

func (s *localCriticalDeliveryStore) ListTurnSuspensions(ctx context.Context, sessionID string) ([]*subagentbatch.TurnSuspension, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	if s.listedTurns != nil {
		return s.listedTurns, nil
	}
	return s.BatchStore.ListTurnSuspensions(ctx, sessionID)
}

func (s *localCriticalDeliveryStore) GetTurnSuspension(ctx context.Context, sessionID, turnID string) (*subagentbatch.TurnSuspension, bool, error) {
	if s.getErr != nil {
		return nil, false, s.getErr
	}
	return s.BatchStore.GetTurnSuspension(ctx, sessionID, turnID)
}

func (s *localCriticalDeliveryStore) GetBatch(ctx context.Context, batchID string) (*subagentbatch.SubagentBatch, error) {
	if err := s.batchErrors[batchID]; err != nil {
		return nil, err
	}
	return s.BatchStore.GetBatch(ctx, batchID)
}

func (s *localCriticalDeliveryStore) ListExpiredLeases(ctx context.Context, now time.Time, limit int) ([]*subagentbatch.TurnSuspension, error) {
	if s.recoverErr != nil {
		return nil, s.recoverErr
	}
	return s.TurnStateStore.ListExpiredLeases(ctx, now, limit)
}

func (s *localCriticalDeliveryStore) ListParkedTurns(ctx context.Context, limit int) ([]*subagentbatch.TurnSuspension, error) {
	if s.sweepErr != nil {
		return nil, s.sweepErr
	}
	return s.TurnStateStore.ListParkedTurns(ctx, limit)
}

func (s *localCriticalDeliveryStore) MarkTurnRunning(ctx context.Context, sessionID, turnID, owner string, now time.Time) (bool, error) {
	if s.markErr != nil {
		return false, s.markErr
	}
	return s.TurnStateStore.MarkTurnRunning(ctx, sessionID, turnID, owner, now)
}

func newLocalCriticalDeliveryFixture(t *testing.T) (*localChatRuntimeHost, *localCriticalDeliveryStore, supervision.Notification) {
	t.Helper()
	host := newLocalSupervisionTestHost(t)
	batches := newDurableTestSubagentBatchStore(t)
	store := &localCriticalDeliveryStore{
		BatchStore:              batches,
		TurnStateStore:          batches.(subagentbatch.TurnStateStore),
		TurnResumeDeliveryStore: batches.(subagentbatch.TurnResumeDeliveryStore),
		batchErrors:             make(map[string]error),
	}
	host.SubagentBatches = store
	t.Cleanup(host.Close)
	notification, err := host.Supervision.Store.UpsertNotification(context.Background(), supervision.Notification{
		RootScopeID:           "critical-root",
		TargetParentSessionID: "critical-parent",
		SubjectKind:           supervision.SubjectAgentRun,
		SubjectID:             "critical-child",
		SubjectVersion:        1,
		EventType:             "agent_failed",
		Severity:              supervision.SeverityCritical,
		SupervisionState:      supervision.SupervisionBlocked,
		ResolutionState:       supervision.ResolutionUnresolved,
	})
	require.NoError(t, err)
	return host, store, notification
}

func parkLocalCriticalDeliveryTurn(t *testing.T, store *localCriticalDeliveryStore, sessionID, turnID string, partial bool) *subagentbatch.TurnSuspension {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	ids := []string{turnID + "-done"}
	statuses := []subagentbatch.BatchStatus{subagentbatch.BatchCompleted}
	if partial {
		ids = append(ids, turnID+"-running")
		statuses = append(statuses, subagentbatch.BatchRunning)
	}
	for i, id := range ids {
		_, err := store.CreateBatch(ctx, &subagentbatch.SubagentBatch{
			BatchID: id, RootScopeID: "critical-root", ParentSessionID: sessionID,
			Status: statuses[i], CreatedAt: now, UpdatedAt: now, Version: 1,
		}, nil)
		require.NoError(t, err)
	}
	require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: sessionID, TurnID: turnID, EpisodeID: turnID + "-episode",
		RootScopeID: "critical-root", ObligationIDs: ids, ParkedAt: now.Add(-time.Minute),
	}))
	record, found, err := store.GetTurnSuspension(ctx, sessionID, turnID)
	require.NoError(t, err)
	require.True(t, found)
	return record
}

func requireLocalCriticalDeliveryPending(t *testing.T, host *localChatRuntimeHost, pending bool) {
	t.Helper()
	rows, err := host.Supervision.Store.(supervision.CriticalNotificationStore).ListUndeliveredCriticalNotifications(context.Background(), 10)
	require.NoError(t, err)
	if pending {
		require.Len(t, rows, 1, "unaccepted attention must remain retryable")
	} else {
		require.Empty(t, rows, "accepted attention must be marked notified")
	}
}

func TestLocalCriticalDeliveryFallsBackAfterNudgeError(t *testing.T) {
	for _, targeted := range []bool{false, true} {
		for _, failure := range []string{"read", "resolver"} {
			name := "parent/" + failure
			if targeted {
				name = "turn/" + failure
			}
			t.Run(name, func(t *testing.T) {
				host, store, notification := newLocalCriticalDeliveryFixture(t)
				record := parkLocalCriticalDeliveryTurn(t, store, notification.TargetParentSessionID, "critical-turn", false)
				nudgeErr := errors.New("parked-turn " + failure + " unavailable")
				if failure == "resolver" {
					store.batchErrors[record.ObligationIDs[0]] = nudgeErr
				} else if targeted {
					store.getErr = nudgeErr
				} else {
					store.listErr = nudgeErr
				}
				deliveries := 0
				host.supervisionWake = &supervision.ResumeDispatcher{
					Runnable: func(context.Context, string, string, string) bool { return true },
					Deliver: func(_ context.Context, parent, root string, digest *supervision.Digest, keys []string) error {
						require.Equal(t, notification.TargetParentSessionID, parent)
						require.Equal(t, notification.RootScopeID, root)
						require.Nil(t, digest)
						require.Empty(t, keys)
						deliveries++
						return nil
					},
				}
				req := supervision.WakeRequest{}
				if targeted {
					req.TurnID = record.TurnID
				}
				delivered, err := host.deliverCriticalLifecycle(context.Background(), notification, req)
				require.NoError(t, err, "accepted fallback supersedes the nudge error")
				require.True(t, delivered)
				require.Equal(t, 1, deliveries)
				requireLocalCriticalDeliveryPending(t, host, false)
				loaded, found, err := store.BatchStore.GetTurnSuspension(context.Background(), record.SessionID, record.TurnID)
				require.NoError(t, err)
				require.True(t, found)
				require.Equal(t, subagentbatch.TurnStatusParked, loaded.Status)
				require.Zero(t, loaded.Attempt, "generic attention is not a settlement delivery")
				require.False(t, loaded.ResultsConsumed)
			})
		}
	}
}

func TestLocalCriticalDeliveryMarksOnlyAcceptedFallback(t *testing.T) {
	for _, mode := range []string{"busy", "missing sink", "rejected", "accepted marker error"} {
		t.Run(mode, func(t *testing.T) {
			host, store, notification := newLocalCriticalDeliveryFixture(t)
			nudgeErr := errors.New("parked-turn read failed")
			store.listErr = nudgeErr
			deliveryErr := errors.New("attention delivery failed")
			deliveries := 0
			dispatcher := &supervision.ResumeDispatcher{
				Runnable: func(context.Context, string, string, string) bool { return mode != "busy" },
				Deliver: func(context.Context, string, string, *supervision.Digest, []string) error {
					deliveries++
					if mode == "accepted marker error" {
						return supervision.NewAcceptedDeliveryError(deliveryErr, true)
					}
					return deliveryErr
				},
			}
			if mode == "missing sink" {
				dispatcher.Deliver = nil
			}
			host.supervisionWake = dispatcher
			delivered, err := host.deliverCriticalLifecycle(context.Background(), notification, supervision.WakeRequest{})
			accepted := mode == "accepted marker error"
			require.Equal(t, accepted, delivered)
			if accepted {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, nudgeErr)
				if mode == "rejected" {
					require.ErrorIs(t, err, deliveryErr)
				}
			}
			if mode == "busy" || mode == "missing sink" {
				require.Zero(t, deliveries)
			} else {
				require.Equal(t, 1, deliveries)
			}
			requireLocalCriticalDeliveryPending(t, host, !accepted)

			// A later retry can accept; once notified, another scan cannot duplicate it.
			dispatcher.Runnable = func(context.Context, string, string, string) bool { return true }
			dispatcher.Deliver = func(context.Context, string, string, *supervision.Digest, []string) error {
				deliveries++
				return nil
			}
			for i := 0; i < 2; i++ {
				_, err = host.sweepTurnResumes(context.Background(), time.Now())
				require.NoError(t, err)
			}
			wantDeliveries := 1
			if mode == "rejected" {
				wantDeliveries++
			}
			require.Equal(t, wantDeliveries, deliveries)
			requireLocalCriticalDeliveryPending(t, host, false)
		})
	}
}

func TestLocalCriticalDeliveryAcceptedNudgeNeverFallsBack(t *testing.T) {
	for _, targeted := range []bool{false, true} {
		for _, failure := range []string{"accepted settlement error", "running marker error", "accepted partial error", "later resolver error"} {
			if targeted && failure == "later resolver error" {
				continue
			}
			name := "parent/" + failure
			if targeted {
				name = "turn/" + failure
			}
			t.Run(name, func(t *testing.T) {
				host, store, notification := newLocalCriticalDeliveryFixture(t)
				partial := failure == "accepted partial error"
				record := parkLocalCriticalDeliveryTurn(t, store, notification.TargetParentSessionID, "accepted-turn", partial)
				markerErr := errors.New(failure)
				if failure == "running marker error" {
					store.markErr = markerErr
				}
				if failure == "later resolver error" {
					other := parkLocalCriticalDeliveryTurn(t, store, record.SessionID, "unreadable-turn", false)
					store.listedTurns = []*subagentbatch.TurnSuspension{record, other}
					store.batchErrors[other.ObligationIDs[0]] = markerErr
				}
				resumes, generic := 0, 0
				host.supervisionWake = &supervision.ResumeDispatcher{
					Runnable: func(context.Context, string, string, string) bool { return true },
					DeliverResume: func(_ context.Context, parent, root string, _ *supervision.Digest, _ []string, resume *supervision.ResumeContext) error {
						resumes++
						require.Equal(t, record.SessionID, parent)
						require.Equal(t, notification.RootScopeID, root)
						require.Equal(t, !partial, resume.Terminal)
						if failure == "running marker error" || failure == "later resolver error" {
							return nil
						}
						return supervision.NewAcceptedDeliveryError(markerErr, true)
					},
					Deliver: func(context.Context, string, string, *supervision.Digest, []string) error {
						generic++
						return nil
					},
				}
				req := supervision.WakeRequest{}
				if targeted {
					req.TurnID = record.TurnID
				}
				delivered, err := host.deliverCriticalLifecycle(context.Background(), notification, req)
				require.NoError(t, err, "bookkeeping failure cannot undo durable acceptance")
				require.True(t, delivered)
				require.Equal(t, 1, resumes)
				require.Zero(t, generic, "never duplicate an accepted nudge with generic attention")
				requireLocalCriticalDeliveryPending(t, host, false)
				loaded, found, err := store.GetTurnSuspension(context.Background(), record.SessionID, record.TurnID)
				require.NoError(t, err)
				require.True(t, found)
				require.False(t, loaded.ResultsConsumed, "acceptance is not result consumption")
				switch failure {
				case "accepted partial error":
					require.Equal(t, subagentbatch.TurnStatusParked, loaded.Status)
					require.Equal(t, 1, loaded.ReportSeq)
					require.Zero(t, loaded.Attempt)
				case "running marker error":
					require.Equal(t, subagentbatch.TurnStatusDelivering, loaded.Status)
					require.NotEmpty(t, loaded.LeaseOwner, "accepted delivery must keep its lease")
					require.Equal(t, 1, loaded.Attempt)
				default:
					require.Equal(t, subagentbatch.TurnStatusRunning, loaded.Status)
					require.Equal(t, 1, loaded.Attempt)
				}
				retried, err := supervision.SweepCriticalNotifications(context.Background(), host.Supervision.Store, nil,
					func(ctx context.Context, n supervision.Notification) (bool, error) {
						t.Error("an accepted nudge must not be retried by the critical scan")
						return host.deliverCriticalLifecycle(ctx, n, supervision.WakeRequest{})
					}, 10)
				require.NoError(t, err)
				require.Zero(t, retried)
			})
		}
	}
}

func TestLocalCriticalDeliverySweepRetriesDespiteTurnError(t *testing.T) {
	for _, failure := range []string{"recovery", "sweep read", "unrelated resolver"} {
		t.Run(failure, func(t *testing.T) {
			host, store, notification := newLocalCriticalDeliveryFixture(t)
			turnErr := errors.New(failure + " failed")
			switch failure {
			case "recovery":
				store.recoverErr = turnErr
			case "sweep read":
				store.sweepErr = turnErr
			case "unrelated resolver":
				record := parkLocalCriticalDeliveryTurn(t, store, "unrelated-parent", "unrelated-turn", false)
				store.batchErrors[record.ObligationIDs[0]] = turnErr
			}
			deliveries := 0
			host.supervisionWake = &supervision.ResumeDispatcher{
				Runnable: func(context.Context, string, string, string) bool { return true },
				Deliver: func(_ context.Context, parent, root string, _ *supervision.Digest, _ []string) error {
					require.Equal(t, notification.TargetParentSessionID, parent)
					deliveries++
					return nil
				},
			}
			for i := 0; i < 2; i++ {
				_, err := host.sweepTurnResumes(context.Background(), time.Now())
				require.ErrorIs(t, err, turnErr, "the maintenance error must remain observable")
				require.Equal(t, 1, deliveries, "critical retry is independent and accepted only once")
				requireLocalCriticalDeliveryPending(t, host, false)
			}
		})
	}
}
