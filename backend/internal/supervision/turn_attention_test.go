package supervision

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

type attentionAgentResolver struct {
	status   subagentbatch.ExecutionStatus
	progress time.Time
	err      error
}

func (r attentionAgentResolver) AgentSessionExecution(_ context.Context, id string) (subagentbatch.ExecutionRecord, bool, error) {
	return subagentbatch.ExecutionRecord{ExecutionID: id, Status: r.status, LastProgressAt: r.progress}, r.err == nil, r.err
}

func newAttentionFixture(t *testing.T, name string) (subagentbatch.BatchStore, *subagentbatch.TurnSuspension) {
	t.Helper()
	store := newAdmissionBatchStore(t, name)
	record := &subagentbatch.TurnSuspension{
		SessionID: "attention-parent", TurnID: "attention-turn", EpisodeID: "attention-episode",
		ObligationIDs: []string{"agent_session:child-1", "agent_session:child-2"}, ParkedAt: time.Now().UTC(),
	}
	require.NoError(t, store.ParkTurnSuspension(context.Background(), record))
	loaded, found, err := store.GetTurnSuspension(context.Background(), record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	return store, loaded
}

func TestTurnAttentionReadFailureReturnsWholeCohortAndDeduplicates(t *testing.T) {
	ctx := context.Background()
	store, record := newAttentionFixture(t, "attention-read-fault")
	var prompts int
	service := TurnResumeService{Host: TurnResumeHost{
		Batches:   store,
		Resolvers: subagentbatch.ObligationResolvers{AgentSessions: attentionAgentResolver{err: errors.New("resolver offline")}},
		InjectResume: func(ctx context.Context, delivery ResumeDelivery) error {
			prompts++
			require.Equal(t, TurnAttentionReadError, delivery.Attention)
			require.Len(t, delivery.Views, 2)
			resume := NewTurnResumeDeliveryContext(ctx, store, delivery)
			require.False(t, resume.Terminal)
			prompt, ready := BuildAgentSessionResumePrompt(ctx, record.SessionID, resume, nil)
			require.False(t, ready)
			require.False(t, ResumeRequiresResultsReceipt(resume, true))
			require.Contains(t, prompt, "不要继续被动等待")
			require.Contains(t, prompt, "resolver offline")
			return nil
		},
	}}
	result, err := service.Nudge(ctx, record.SessionID, record.TurnID)
	require.ErrorContains(t, err, "resolver offline")
	require.True(t, result.Injected, "read failures must not suppress the decision resume")
	require.False(t, result.AttemptRecorded)
	for i := 0; i < 3; i++ {
		_, err = service.Sweep(ctx, 20)
		require.ErrorContains(t, err, "resolver offline", "source failure remains observable after delivery")
	}
	require.Equal(t, 1, prompts)
	loaded, found, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusNeedsAttention, loaded.Status)
	require.False(t, loaded.ResultsConsumed)
	require.Zero(t, loaded.Attempt)
	require.True(t, loaded.CompletedAt.IsZero())
}

func TestTurnAttentionConcurrentClaimsDeliverOnce(t *testing.T) {
	ctx := context.Background()
	store, record := newAttentionFixture(t, "attention-concurrent")
	var prompts atomic.Int32
	service := TurnResumeService{Host: TurnResumeHost{Batches: store,
		InjectResume: func(context.Context, ResumeDelivery) error { prompts.Add(1); return nil },
	}}
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = service.NudgeRecord(ctx, record.Clone())
		}()
	}
	wg.Wait()
	require.Equal(t, int32(1), prompts.Load())
}

func TestTurnAttentionFailedInjectionAndBusyParentStayRetryable(t *testing.T) {
	ctx := context.Background()
	store, record := newAttentionFixture(t, "attention-retry")
	prompts, deferred := 0, 0
	service := TurnResumeService{Host: TurnResumeHost{Batches: store,
		Runnable:        func(context.Context, string, string, string) bool { return false },
		DeferSettlement: func(context.Context, *subagentbatch.TurnSuspension) { deferred++ },
		InjectResume:    func(context.Context, ResumeDelivery) error { prompts++; return errors.New("not accepted") },
	}}
	result, err := service.Nudge(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.True(t, result.Deferred)
	require.Equal(t, 1, deferred)
	require.Zero(t, prompts)
	service.Host.Runnable = nil
	_, err = service.Nudge(ctx, record.SessionID, record.TurnID)
	require.ErrorContains(t, err, "not accepted")
	loaded, _, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TurnStatusParked, loaded.Status)
	require.Empty(t, loaded.ReportedObligationIDs)
	service.Host.InjectResume = func(context.Context, ResumeDelivery) error { prompts++; return nil }
	result, err = service.Nudge(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.True(t, result.Injected)
	require.Equal(t, 2, prompts)
}

func TestTurnAttentionReparkIsNotNewFaultAndRecoveryCanSettle(t *testing.T) {
	ctx := context.Background()
	store, record := newAttentionFixture(t, "attention-health-recovery")
	prompts := 0
	service := TurnResumeService{Host: TurnResumeHost{Batches: store,
		InjectResume: func(context.Context, ResumeDelivery) error { prompts++; return nil },
	}}
	_, err := service.Nudge(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	loaded, _, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	loaded.Epoch++
	require.NoError(t, store.ParkTurnSuspension(ctx, loaded))
	_, err = service.Sweep(ctx, 16)
	require.NoError(t, err)
	require.Equal(t, 1, prompts, "reparking without progress must not restart attention")
	loaded, _, err = store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TurnStatusNeedsAttention, loaded.Status)

	service.Host.Resolvers.AgentSessions = attentionAgentResolver{status: subagentbatch.ExecutionFailed}
	result, err := service.Nudge(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.True(t, result.Settled, "all failed is a valid join, not a successful task")
	require.False(t, result.Attention)
	require.Equal(t, 2, prompts)
	loaded, _, err = store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	completion, err := service.Complete(ctx, record.SessionID, record.TurnID, loaded.Epoch)
	require.NoError(t, err)
	require.NotEqual(t, subagentbatch.TurnStatusDone, completion.Status, "unread failed results still block completion")
	_, err = store.(subagentbatch.TurnStateStore).MarkResultsConsumed(ctx, record.SessionID, record.TurnID, int64(completion.Epoch), time.Now().UTC())
	require.NoError(t, err)
	completion, err = service.Complete(ctx, record.SessionID, record.TurnID, completion.Epoch)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TurnStatusDone, completion.Status)
}

func TestTurnAttentionExpiredDecisionWindowAndRunEnd(t *testing.T) {
	ctx := context.Background()
	store, record := newAttentionFixture(t, "attention-decision-window")
	record.DecisionWindowUntil = time.Now().Add(-time.Second)
	require.NoError(t, store.ParkTurnSuspension(ctx, record))
	service := TurnResumeService{Host: TurnResumeHost{Batches: store,
		Resolvers: subagentbatch.ObligationResolvers{AgentSessions: attentionAgentResolver{status: subagentbatch.ExecutionRunning}},
		InjectResume: func(_ context.Context, delivery ResumeDelivery) error {
			require.Equal(t, TurnAttentionDecisionWindow, delivery.Attention)
			return nil
		},
	}}
	completion, err := service.Complete(ctx, record.SessionID, record.TurnID, record.Epoch)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TurnStatusNeedsAttention, completion.Status)
	require.False(t, completion.ResultsConsumed)
	result, err := service.Nudge(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.True(t, result.Injected)
	require.False(t, result.Settled)
}

func TestTurnAttentionRunningWithoutDeadlineReturnsControl(t *testing.T) {
	ctx := context.Background()
	store, record := newAttentionFixture(t, "attention-stale-running")
	record.ParkedAt = time.Now().UTC().Add(-2 * TurnAttentionProgressWindow)
	require.NoError(t, store.ParkTurnSuspension(ctx, record))
	prompts := 0
	service := TurnResumeService{Host: TurnResumeHost{Batches: store,
		Resolvers: subagentbatch.ObligationResolvers{AgentSessions: attentionAgentResolver{status: subagentbatch.ExecutionRunning}},
		InjectResume: func(_ context.Context, delivery ResumeDelivery) error {
			prompts++
			require.Equal(t, TurnAttentionStalled, delivery.Attention)
			require.False(t, delivery.Verdict.AllTerminal(true))
			return nil
		},
	}}
	result, err := service.Nudge(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.True(t, result.Injected)
	require.False(t, result.Settled)
	for i := 0; i < 3; i++ {
		_, err = service.Sweep(ctx, 10)
		require.NoError(t, err)
	}
	require.Equal(t, 1, prompts)
	loaded, _, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.False(t, loaded.ResultsConsumed)
	require.Zero(t, loaded.Attempt)
	completion, err := service.Complete(ctx, record.SessionID, record.TurnID, loaded.Epoch)
	require.NoError(t, err)
	require.Equal(t, subagentbatch.TurnStatusNeedsAttention, completion.Status)
}

func TestTurnAttentionProgressWindowAndClockSkew(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name           string
		park, progress time.Time
		terminal       bool
		want           string
	}{
		{"fresh without progress", now, time.Time{}, false, ""},
		{"fresh observed progress", now.Add(-time.Hour), now.Add(-time.Minute), false, ""},
		{"window boundary", now, now.Add(-TurnAttentionProgressWindow), false, TurnAttentionStalled},
		{"missing progress", now.Add(-time.Hour), time.Time{}, false, TurnAttentionStalled},
		{"future source fresh park", now, now.Add(time.Hour), false, ""},
		{"future source stale park", now.Add(-time.Hour), now.Add(time.Hour), false, TurnAttentionStalled},
		{"all timestamps invalid", time.Time{}, time.Time{}, false, TurnAttentionStalled},
		{"terminal never stalls", now.Add(-time.Hour), time.Time{}, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := &subagentbatch.TurnSuspension{ParkedAt: tc.park}
			views := []subagentbatch.ObligationView{{State: subagentbatch.ObligationRunning, Terminal: tc.terminal, LastProgressAt: tc.progress}}
			require.Equal(t, tc.want, turnAttentionReason(record, views, now))
		})
	}
}

func TestTurnAttentionStallKeyIgnoresHealthySiblingHeartbeats(t *testing.T) {
	now := time.Now().UTC()
	record := &subagentbatch.TurnSuspension{EpisodeID: "ep", ParkedAt: now.Add(-time.Hour)}
	views := []subagentbatch.ObligationView{
		{ID: "stalled", State: subagentbatch.ObligationRunning, LastProgressAt: now.Add(-time.Hour)},
		{ID: "healthy", State: subagentbatch.ObligationRunning, LastProgressAt: now.Add(-time.Second)},
	}
	key := turnAttentionKey(record, views, TurnAttentionStalled, now)
	views[1].LastProgressAt = now
	require.Equal(t, key, turnAttentionKey(record, views, TurnAttentionStalled, now), "a healthy sibling must not rearm an unchanged fault")
	views[0].LastProgressAt = now.Add(-TurnAttentionProgressWindow)
	require.NotEqual(t, key, turnAttentionKey(record, views, TurnAttentionStalled, now), "new progress followed by another stall is a new decision")
}

func TestTurnAttentionAcceptedMarkerErrorDoesNotRedeliver(t *testing.T) {
	ctx := context.Background()
	store, record := newAttentionFixture(t, "attention-accepted-marker")
	markerErr := errors.New("post-acceptance bookkeeping failed")
	prompts := 0
	service := TurnResumeService{Host: TurnResumeHost{
		Batches: store,
		InjectResume: func(context.Context, ResumeDelivery) error {
			prompts++
			return NewAcceptedDeliveryError(markerErr, false)
		},
	}}
	result, err := service.Nudge(ctx, record.SessionID, record.TurnID)
	require.ErrorIs(t, err, markerErr)
	require.True(t, result.Injected)
	require.True(t, result.Attention)
	require.False(t, result.AttemptRecorded)
	loaded, found, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, subagentbatch.TurnStatusNeedsAttention, loaded.Status)
	require.False(t, loaded.ResultsConsumed)
	require.Empty(t, loaded.LeaseOwner)
	_, err = service.Sweep(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, 1, prompts, "an accepted attention must keep its receipt despite a host marker error")
}

func TestTurnSweepUnchangedAttentionAndBusyParentsDoNotStarveLaterTurns(t *testing.T) {
	for _, readFailure := range []bool{false, true} {
		t.Run(fmt.Sprintf("resolver_failure_%t", readFailure), func(t *testing.T) {
			ctx := context.Background()
			store := newAdmissionBatchStore(t, "attention-fair-sweep")
			delivered := map[string]int{}
			observedBusy := false
			service := TurnResumeService{Host: TurnResumeHost{
				Batches: store,
				Runnable: func(_ context.Context, _, session, _ string) bool {
					observedBusy = observedBusy || session == "busy"
					return session != "busy"
				},
				InjectResume: func(_ context.Context, delivery ResumeDelivery) error {
					delivered[delivery.Record.SessionID]++
					return nil
				},
			}}
			if readFailure {
				service.Host.Resolvers.AgentSessions = attentionAgentResolver{err: errors.New("resolver unavailable")}
			}
			checkErr := func(err error) {
				t.Helper()
				if readFailure {
					require.ErrorContains(t, err, "resolver unavailable")
				} else {
					require.NoError(t, err)
				}
			}
			for _, session := range []string{"old-1", "old-2", "busy", "later"} {
				require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
					SessionID: session, TurnID: "turn", EpisodeID: "episode",
					ParkedAt: time.Now().UTC(), ObligationIDs: []string{"agent_session:child"},
				}))
				if session == "old-1" || session == "old-2" {
					_, err := service.Nudge(ctx, session, "turn")
					checkErr(err)
				}
			}
			for i := 0; i < 4; i++ {
				outcome, err := service.Sweep(ctx, 2)
				checkErr(err)
				require.Equal(t, 2, outcome.Scanned)
			}
			require.True(t, observedBusy)
			require.Equal(t, map[string]int{"old-1": 1, "old-2": 1, "later": 1}, delivered)
		})
	}
}
