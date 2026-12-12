package supervision

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// These regressions encode the architecture-audit invariants (2026-12-12).
// They replaced the temporary overlay probes and must fail if progress or
// terminal/outbox protocols ever regress.

func TestProgressCASPreservesNewerProgress(t *testing.T) {
	ctx := context.Background()
	store := testExecutionRunStore(t, "protocol-progress-cas")
	run := sampleExecutionRun("protocol-progress-cas")
	_, err := store.CreateExecutionRun(ctx, run)
	require.NoError(t, err)
	stale, err := store.GetExecutionRun(ctx, run.RunID)
	require.NoError(t, err)
	progressAt := stale.LastProgressAt.Add(time.Minute)
	_, err = store.RecordExecutionProgress(ctx, RunProgressEvent{RunID: run.RunID, Seq: 9}, progressAt)
	require.NoError(t, err)
	stale.DecisionWindowUntil = &progressAt
	ok, err := store.UpdateExecutionRunCAS(ctx, *stale, stale.Version)
	require.NoError(t, err)
	require.True(t, ok)
	got, err := store.GetExecutionRun(ctx, run.RunID)
	require.NoError(t, err)
	require.Equal(t, int64(9), got.ProgressSeq, "stale full-row CAS must not rewind progress seq")
	require.True(t, got.LastProgressAt.Equal(progressAt), "stale CAS must not rewind progress time")
}

func TestReplayedProgressDoesNotRefreshClock(t *testing.T) {
	ctx := context.Background()
	store := testExecutionRunStore(t, "protocol-progress-replay")
	run := sampleExecutionRun("protocol-progress-replay")
	_, err := store.CreateExecutionRun(ctx, run)
	require.NoError(t, err)
	progressAt := run.LastProgressAt.Add(time.Minute)
	_, err = store.RecordExecutionProgress(ctx, RunProgressEvent{RunID: run.RunID, Seq: 9}, progressAt)
	require.NoError(t, err)
	_, err = store.RecordExecutionProgress(ctx, RunProgressEvent{RunID: run.RunID, Seq: 2}, progressAt.Add(time.Minute))
	require.NoError(t, err)
	got, err := store.GetExecutionRun(ctx, run.RunID)
	require.NoError(t, err)
	require.Equal(t, int64(9), got.ProgressSeq)
	require.True(t, got.LastProgressAt.Equal(progressAt), "a replayed lower seq must not refresh the progress clock")
}

func TestTerminalFailureLeavesNoMissingIntent(t *testing.T) {
	ctx := context.Background()
	store := testExecutionRunStore(t, "protocol-terminal-gap")
	run := sampleExecutionRun("protocol-terminal-gap")
	_, err := store.CreateExecutionRun(ctx, run)
	require.NoError(t, err)
	supervisor := &ExecutionSupervisor{Store: store}
	// Deterministic fault injection: payload cannot be marshaled. The failure
	// must happen before any durable write, so no terminal run without intent.
	err = supervisor.CompleteRun(ctx, run.RunID, RunStatusSucceeded, "", "", make(chan int))
	require.Error(t, err)
	got, err := store.GetExecutionRun(ctx, run.RunID)
	require.NoError(t, err)
	pending, err := store.ListUndeliveredOutbox(ctx, 10)
	require.NoError(t, err)
	require.False(t, got.Terminal(), "marshal failure must not commit the terminal transition")
	require.Empty(t, pending)
}

func TestCompletionUsesDurableWinner(t *testing.T) {
	ctx := context.Background()
	store := testExecutionRunStore(t, "protocol-terminal-winner")
	run := sampleExecutionRun("protocol-terminal-winner")
	_, err := store.CreateExecutionRun(ctx, run)
	require.NoError(t, err)
	_, err = store.MarkExecutionRunTerminal(ctx, run.RunID, RunStatusFailed, "old-failure", "", time.Now())
	require.NoError(t, err)
	supervisor := &ExecutionSupervisor{Store: store}
	err = supervisor.CompleteRun(ctx, run.RunID, RunStatusSucceeded, "", "", nil)
	require.NoError(t, err)
	got, err := store.GetExecutionRun(ctx, run.RunID)
	require.NoError(t, err)
	pending, err := store.ListUndeliveredOutbox(ctx, 10)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, got.Status, pending[0].Status, "outbox must advertise the durable winner")
	require.Equal(t, RunStatusFailed, got.Status)
}

type nonAtomicCompletionStore struct {
	ExecutionRunStore
}

func TestCompleteRunFailsClosedWithoutAtomicIntent(t *testing.T) {
	supervisor := &ExecutionSupervisor{Store: nonAtomicCompletionStore{}}
	err := supervisor.CompleteRun(context.Background(), "run-no-intent", RunStatusSucceeded, "", "", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "atomic completion intent")
}

func TestScanOnceRepairsMissingCompletionIntent(t *testing.T) {
	ctx := context.Background()
	store := testExecutionRunStore(t, "protocol-intent-repair")
	run := sampleExecutionRun("protocol-intent-repair")
	_, err := store.CreateExecutionRun(ctx, run)
	require.NoError(t, err)
	_, err = store.MarkExecutionRunTerminal(ctx, run.RunID, RunStatusFailed, "legacy-failure", "", time.Now())
	require.NoError(t, err)

	pending, err := store.ListUndeliveredOutbox(ctx, 10)
	require.NoError(t, err)
	require.Empty(t, pending)

	supervisor := &ExecutionSupervisor{Store: store, StoreFull: store}
	_, err = supervisor.ScanOnce(ctx)
	require.NoError(t, err)

	pending, err = store.ListUndeliveredOutbox(ctx, 10)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, RunStatusFailed, pending[0].Status)

	repaired, err := store.RepairMissingCompletionIntent(ctx, run.RunID, time.Now())
	require.NoError(t, err)
	require.False(t, repaired, "repair must be idempotent once the intent exists")
}

func TestOldSessionProjectionDoesNotCloseNewRun(t *testing.T) {
	ctx := context.Background()
	store := testExecutionRunStore(t, "protocol-session-generation")
	oldRun := sampleExecutionRun("protocol-old-run")
	_, err := store.CreateExecutionRun(ctx, oldRun)
	require.NoError(t, err)
	_, err = store.MarkExecutionRunTerminal(ctx, oldRun.RunID, RunStatusSucceeded, "", "", time.Now())
	require.NoError(t, err)

	newRun := sampleExecutionRun("protocol-new-run")
	newRun.Attempt = 2
	newRun.FencingToken = 2
	_, err = store.CreateExecutionRun(ctx, newRun)
	require.NoError(t, err)

	_, err = ProjectAgentCompletionWithIdentity(ctx, store, "root-session", "parent-session", oldRun.SessionID,
		"completed", "session_end", AgentCompletionIdentity{TerminalEventID: "old-terminal-event"})
	require.NoError(t, err)
	got, err := store.GetExecutionRun(ctx, newRun.RunID)
	require.NoError(t, err)
	require.False(t, got.Terminal(), "a session-scoped old event must not terminalize a newer generation")
}

func TestSessionProjectionWithGenerationTerminalizesOnlyMatchingRun(t *testing.T) {
	ctx := context.Background()
	store := testExecutionRunStore(t, "protocol-session-match")
	run := sampleExecutionRun("protocol-match-run")
	_, err := store.CreateExecutionRun(ctx, run)
	require.NoError(t, err)
	_, err = ProjectAgentCompletionWithIdentity(ctx, store, "root-session", "parent-session", run.SessionID,
		"completed", "session_end", AgentCompletionIdentity{
			TerminalEventID:       "terminal-match",
			ExecutionRunID:        run.RunID,
			ExecutionAttempt:      run.Attempt,
			ExecutionFencingToken: run.FencingToken,
		})
	require.NoError(t, err)
	got, err := store.GetExecutionRun(ctx, run.RunID)
	require.NoError(t, err)
	require.True(t, got.Terminal(), "an identity-bound event must terminalize its matched run")
}
