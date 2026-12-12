package commands

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

// TestLocalRegistryReconcileTuningPrecedence locks the P2-9 configuration path:
// environment > runtime config > shared default (10m / observe).
func TestLocalRegistryReconcileTuningPrecedence(t *testing.T) {
	host := newLocalSupervisionTestHost(t)
	host.ActorRegistry = newLocalActorRegistry(host)

	mode, interval := host.localRegistryReconcileTuning()
	require.Equal(t, agentcontrol.ReconcileModeObserve, mode)
	require.Equal(t, agentcontrol.DefaultReconcileInterval, interval)

	host.RuntimeConfig = &runtimecfg.RuntimeConfig{
		Agents: runtimecfg.AgentsConfig{
			RegistryReconcileMode:     "enforce",
			RegistryReconcileInterval: 30 * time.Minute,
		},
	}
	mode, interval = host.localRegistryReconcileTuning()
	require.Equal(t, agentcontrol.ReconcileModeEnforce, mode)
	require.Equal(t, 30*time.Minute, interval)

	t.Setenv(localRegistryReconcileModeEnv, "observe")
	t.Setenv(localRegistryReconcileIntervalEnv, "45m")
	mode, interval = host.localRegistryReconcileTuning()
	require.Equal(t, agentcontrol.ReconcileModeObserve, mode, "environment overrides config")
	require.Equal(t, 45*time.Minute, interval)

	// A malformed override must not silently disable the sweep.
	t.Setenv(localRegistryReconcileIntervalEnv, "not-a-duration")
	mode, interval = host.localRegistryReconcileTuning()
	require.Equal(t, agentcontrol.ReconcileModeObserve, mode)
	require.Equal(t, 30*time.Minute, interval)
}

// TestLocalRegistryReconcileEnforcesAndStops covers the host wiring: the loop
// starts with the host, converges ACTIVE_AGENT_SESSION_MISSING drift left by a
// dead session, exposes the cached report for `/debug`, and stops on Close.
func TestLocalRegistryReconcileEnforcesAndStops(t *testing.T) {
	ctx := context.Background()
	host := newLocalSupervisionTestHost(t)
	host.ActorRegistry = newLocalActorRegistry(host)
	host.lifecycleCtx, host.lifecycleCancel = context.WithCancel(context.Background())

	store, err := agentcontrol.NewSQLiteGlobalAgentRegistryStore(&agentcontrol.GlobalAgentStoreConfig{
		Path: filepath.Join(t.TempDir(), "agent-registry.db"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	host.AgentRegistryStore = store

	_, err = store.UpsertAgentControlAgent(ctx, agentcontrol.AgentRecord{
		AgentID:       "agent-a",
		RootSessionID: "root-1",
		AgentPath:     "/root/worker-a",
		SessionID:     "sess-a",
		AgentType:     agentcontrol.AgentTypeChild,
		Status:        agentcontrol.AgentStatusActive,
	})
	require.NoError(t, err)

	t.Setenv(localRegistryReconcileModeEnv, "enforce")
	// Isolate the worktree half of the pass: the sweep resolves the workspace
	// root from the runtime config, and a nil config falls back to the git root
	// of the test's working directory — an enforce pass would then reclaim
	// directories in the developer's real checkout.
	host.RuntimeConfig = &runtimecfg.RuntimeConfig{
		Workspace: runtimecfg.WorkspaceConfig{Root: t.TempDir()},
	}
	reconciler := host.startLocalRegistryReconcile()
	require.NotNil(t, reconciler)
	require.Same(t, reconciler, host.startLocalRegistryReconcile(), "reconciler is built once")
	require.Equal(t, agentcontrol.ReconcileModeEnforce, reconciler.Mode)

	// The startup pass runs immediately, so the dead binding converges without
	// waiting a full interval (the session store is empty, so it is missing).
	// The cached report is published only when the whole pass returns (the
	// worktree sweep runs last), so wait on the summary: the store row
	// converges mid-pass, and reading the summary at that instant would race
	// the report cache and see "not_run".
	require.Eventually(t, func() bool {
		return strings.Contains(host.localRegistryReconcileSummary(), "reconcile=enforce")
	}, 10*time.Second, 20*time.Millisecond, "startup pass must publish the enforce report")

	records, err := store.ListAgentControlAgents(ctx, agentcontrol.AgentFilter{
		RootSessionID: "root-1",
		IncludeClosed: true,
	})
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.True(t, records[0].Closed(), "startup pass must converge the missing session")

	summary := host.localRegistryReconcileSummary()
	require.Contains(t, summary, "reconcile=enforce")
	require.Contains(t, summary, "converged=1")
	require.Contains(t, summary, "last_reconcile=")
	// H3 的唤醒治理必须搭同一趟 pass 跑（retention.go 的接线点），否则
	// closed 行只能等身份行的 30 天窗口，active 行的存量也无人收敛。
	require.Contains(t, summary, "wake_prune_mode=enforce")

	host.Close()
	require.ErrorIs(t, host.lifecycleCtx.Err(), context.Canceled)
	// A second pass after convergence is idempotent: nothing left to write.
	report, err := reconciler.RunOnce(ctx)
	require.NoError(t, err)
	require.Zero(t, report.IssueCount)
}

// TestLocalRegistryReconcileWithoutStoreStaysInactive keeps the previous spawn
// behavior when no durable registry is configured.
func TestLocalRegistryReconcileWithoutStoreStaysInactive(t *testing.T) {
	host := newLocalSupervisionTestHost(t)
	host.ActorRegistry = newLocalActorRegistry(host)

	require.Nil(t, host.startLocalRegistryReconcile())
	require.Nil(t, host.localRegistryReconcile())
	require.Equal(t, "reconcile=not_run", host.localRegistryReconcileSummary())

	require.Nil(t, (&localChatRuntimeHost{}).startLocalRegistryReconcile())
	require.Equal(t, "reconcile=not_run", (*localChatRuntimeHost)(nil).localRegistryReconcileSummary())
}

type localTurnSweepStartupStore struct {
	subagentbatch.BatchStore
	subagentbatch.TurnStateStore
	subagentbatch.TurnAttentionStore
	subagentbatch.TurnSweepStore
	calls atomic.Int32
}

func (s *localTurnSweepStartupStore) TakeTurnSweep(ctx context.Context, limit int) ([]*subagentbatch.TurnSuspension, error) {
	s.calls.Add(1)
	return s.TurnSweepStore.TakeTurnSweep(ctx, limit)
}

func TestLocalTurnResumeSweepStartsWithoutRegistryAndStops(t *testing.T) {
	for _, actorRegistry := range []bool{false, true} {
		name := "no actor registry"
		if actorRegistry {
			name = "no durable registry store"
		}
		t.Run(name, func(t *testing.T) {
			batches := newDurableTestSubagentBatchStore(t)
			store := &localTurnSweepStartupStore{
				BatchStore:         batches,
				TurnStateStore:     batches.(subagentbatch.TurnStateStore),
				TurnAttentionStore: batches.(subagentbatch.TurnAttentionStore),
				TurnSweepStore:     batches.(subagentbatch.TurnSweepStore),
			}
			ctx := context.Background()
			require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
				SessionID: "startup-parent", TurnID: "startup-turn", EpisodeID: "startup-episode",
				ObligationIDs: []string{"agent_session:missing-child"}, ParkedAt: time.Now().UTC(),
			}))
			host := &localChatRuntimeHost{SubagentBatches: store}
			host.lifecycleCtx, host.lifecycleCancel = context.WithCancel(ctx)
			t.Cleanup(host.Close)
			if actorRegistry {
				host.ActorRegistry = newLocalActorRegistry(host)
			}
			deliveries := make(chan *supervision.ResumeContext, 1)
			host.supervisionWake = &supervision.ResumeDispatcher{
				DeliverResume: func(_ context.Context, _, _ string, _ *supervision.Digest, _ []string, resume *supervision.ResumeContext) error {
					deliveries <- resume
					return nil
				},
			}
			require.Nil(t, host.startLocalRegistryReconcile(), "registry remains optional")
			var starters sync.WaitGroup
			for i := 0; i < 10; i++ {
				starters.Add(1)
				go func() { defer starters.Done(); host.startLocalTurnResumeSweep() }()
			}
			starters.Wait()
			select {
			case resume := <-deliveries:
				require.False(t, resume.Terminal, "unknown child is a decision, not completion")
				require.Equal(t, string(subagentbatch.TurnStatusNeedsAttention), resume.Status)
			case <-time.After(5 * time.Second):
				t.Fatal("startup must resume a decision without waiting for a registry or 5-minute tick")
			}
			host.Close()
			host.startLocalTurnResumeSweep()
			require.Equal(t, int32(1), store.calls.Load(), "one startup pass; Close forbids new workers")
			record, found, err := store.GetTurnSuspension(ctx, "startup-parent", "startup-turn")
			require.NoError(t, err)
			require.True(t, found)
			require.False(t, record.ResultsConsumed)
			require.Zero(t, record.Attempt)
		})
	}
}

func TestLocalTurnResumeSweepCloseCancelsActivePass(t *testing.T) {
	host := &localChatRuntimeHost{SubagentBatches: newDurableTestSubagentBatchStore(t)}
	host.lifecycleCtx, host.lifecycleCancel = context.WithCancel(context.Background())
	t.Cleanup(host.Close)
	require.NoError(t, host.SubagentBatches.ParkTurnSuspension(context.Background(), &subagentbatch.TurnSuspension{
		SessionID: "cancel-parent", TurnID: "cancel-turn", EpisodeID: "cancel-episode",
		ObligationIDs: []string{"agent_session:missing-child"}, ParkedAt: time.Now().UTC(),
	}))
	entered, exited := make(chan struct{}), make(chan struct{})
	host.supervisionWake = &supervision.ResumeDispatcher{
		DeliverResume: func(ctx context.Context, _, _ string, _ *supervision.Digest, _ []string, _ *supervision.ResumeContext) error {
			close(entered)
			<-ctx.Done()
			close(exited)
			return ctx.Err()
		},
	}
	host.startLocalTurnResumeSweep()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("startup pass did not reach the injector")
	}
	host.Close()
	select {
	case <-exited:
	default:
		t.Fatal("Close must cancel and join the active recovery pass")
	}
}

// TestLocalRegistryTerminalRetentionPrecedence locks the retention path with the
// same precedence as the sweep settings: environment > runtime config > shared
// default. AICLI_REGISTRY_RETENTION=off (or a negative config value) normalizes
// to 0, which is the documented "keep terminal rows forever" opt-out.
func TestLocalRegistryTerminalRetentionPrecedence(t *testing.T) {
	host := newLocalSupervisionTestHost(t)
	host.ActorRegistry = newLocalActorRegistry(host)

	require.Equal(t, agentcontrol.DefaultTerminalRetention, host.localRegistryTerminalRetention())

	host.RuntimeConfig = &runtimecfg.RuntimeConfig{
		Agents: runtimecfg.AgentsConfig{RegistryTerminalRetention: 72 * time.Hour},
	}
	require.Equal(t, 72*time.Hour, host.localRegistryTerminalRetention())

	t.Setenv(localRegistryRetentionEnv, "12h")
	require.Equal(t, 12*time.Hour, host.localRegistryTerminalRetention(), "environment overrides config")

	t.Setenv(localRegistryRetentionEnv, "off")
	require.Zero(t, host.localRegistryTerminalRetention(), "off disables the purge")

	// A malformed override must not silently disable the purge.
	t.Setenv(localRegistryRetentionEnv, "not-a-duration")
	require.Equal(t, 72*time.Hour, host.localRegistryTerminalRetention())

	// A negative config value is the same opt-out as "off".
	host.RuntimeConfig = &runtimecfg.RuntimeConfig{
		Agents: runtimecfg.AgentsConfig{RegistryTerminalRetention: -time.Hour},
	}
	t.Setenv(localRegistryRetentionEnv, "")
	require.Zero(t, host.localRegistryTerminalRetention())
}
