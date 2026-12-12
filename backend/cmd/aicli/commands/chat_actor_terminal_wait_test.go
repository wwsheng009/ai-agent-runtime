package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	runtimechat "github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// A drained ledger must return the results, not just "finalize": the loop can
// only clear ResultsConsumed after receiving a synthesis packet.
func TestLocalTerminalWaitDeliversResults(t *testing.T) {
	for _, mode := range []string{"target", "mailbox", "peek", "settles_during_wait"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			host, batchID := newLocalWaitLedgerHost(t, subagentbatch.BatchRunning, "turn-results",
				subagentbatch.SubagentTaskRecord{TaskID: "first", ChildSessionID: "child-first",
					Status: subagentbatch.TaskRunning},
				subagentbatch.SubagentTaskRecord{TaskID: "second", ChildSessionID: "child-second",
					Status: subagentbatch.TaskRunning, OrderIndex: 1},
			)
			for _, id := range []string{"first", "second"} {
				require.NoError(t, host.SubagentBatches.RecordTaskResult(ctx, batchID, id, -1, subagentbatch.TaskSucceeded,
					&subagentbatch.TaskResult{Success: true, Summary: id + " result"}))
			}
			if mode != "settles_during_wait" {
				_, err := host.SubagentBatches.UpdateBatch(ctx, batchID, -1, func(batch *subagentbatch.SubagentBatch) {
					batch.Status = subagentbatch.BatchCompleted
				})
				require.NoError(t, err)
			}
			// Match the field failure: a batch plus a completed lightweight
			// child. SQLite metadata snapshots deliberately omit its history.
			storageConfig := runtimechat.DefaultPersistentSessionStorageConfig(t.TempDir())
			storageConfig.ImportLegacyJSON = false
			storage, err := runtimechat.NewSQLiteSessionStorage(storageConfig)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, storage.CloseStorage()) })
			host.SessionStore = storage
			child := runtimechat.NewSession("test")
			child.ID = "direct-child"
			child.AddMessage(types.Message{Role: "assistant", Content: "direct child result"})
			require.NoError(t, storage.Save(ctx, child))
			require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
				SessionID: child.ID, Status: runtimechat.SessionIdle,
			}))
			_, err = supervision.ProjectAgentCompletion(ctx, host.Supervision.Store,
				localWaitLedgerTestSession, localWaitLedgerTestSession, child.ID, "idle", "session_end")
			require.NoError(t, err)
			// The turn owes the dispatched batch and the lightweight child; a
			// park that omits them would make the parent forget work it owns
			// (ParkTurnSuspension merges, so earlier obligations survive).
			require.NoError(t, host.SubagentBatches.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
				SessionID: localWaitLedgerTestSession, TurnID: "turn-results",
				ObligationIDs: []string{batchID, subagentbatch.AgentSessionObligationID(child.ID)},
			}))
			if mode == "settles_during_wait" {
				store := host.SubagentBatches
				// First ledger read sees pending. Commit terminal state after
				// that snapshot, before observation/refresh, without sleeps.
				host.SubagentBatches = &localTerminalWaitTransitionStore{BatchStore: store, watchID: batchID, afterRead: func() {
					_, err := store.UpdateBatch(ctx, batchID, -1, func(batch *subagentbatch.SubagentBatch) {
						batch.Status = subagentbatch.BatchCompleted
					})
					require.NoError(t, err)
				}}
			}

			// Even a wait on just the last child must deliver the whole parked
			// cohort before the single per-turn consumption gate can be closed.
			result, err := newLocalActorRegistry(host).Wait(ctx, toolbroker.WaitAgentArgs{
				ID: "child-second", MailboxOnly: mode == "mailbox", Peek: mode == "peek", TimeoutMs: 30000,
			})
			require.NoError(t, err)
			require.Contains(t, result.MaterializedResultCohort(), batchID)
			require.Len(t, result.Agents, 3)
			require.Equal(t, 3, result.ReadyCount)
			require.Equal(t, 0, result.PendingCount)
			require.False(t, result.TimedOut)
			if mode == "settles_during_wait" {
				require.Equal(t, 30000, result.WaitTimeoutMs, "preserve the observed wait window")
				require.Contains(t, result.TerminalDelta, batchID)
			} else {
				require.Zero(t, result.WaitTimeoutMs, "terminal reads must not open a wait window")
			}
			require.True(t, result.ChildrenSettled)
			require.False(t, result.FinalizationRequired, "receiving results must not stop the parent's own work")
			require.Equal(t, mode == "peek", result.Peek)
			require.NotNil(t, result.Synthesis)
			require.Contains(t, result.Synthesis.Children[0].Summary, "first result")
			require.Contains(t, result.Synthesis.Children[1].Summary, "second result")
			require.Equal(t, "direct child result", result.Synthesis.Children[2].Summary)
		})
	}
}

type localTerminalWaitTransitionStore struct {
	subagentbatch.BatchStore
	watchID   string
	afterRead func()
}

func (s *localTerminalWaitTransitionStore) GetBatch(ctx context.Context, id string) (*subagentbatch.SubagentBatch, error) {
	batch, err := s.BatchStore.GetBatch(ctx, id)
	if err == nil && s.afterRead != nil && (s.watchID == "" || id == s.watchID) {
		afterRead := s.afterRead
		s.afterRead = nil
		afterRead()
	}
	return batch, err
}

func TestLocalTerminalWaitCompletionWithoutReport(t *testing.T) {
	for _, mode := range []string{"empty", "reused", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			host, _ := newLocalWaitLedgerHost(t, subagentbatch.BatchCompleted, "turn-empty")
			cfg := runtimechat.DefaultPersistentSessionStorageConfig(t.TempDir())
			cfg.ImportLegacyJSON = false
			storage, err := runtimechat.NewSQLiteSessionStorage(cfg)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, storage.CloseStorage()) })
			host.SessionStore = storage
			child := runtimechat.NewSession("test")
			child.ID = "child-empty"
			if mode == "reused" {
				child.AddMessage(types.Message{Role: "assistant", Content: "old assistant report"})
			}
			child.AddMessage(types.Message{Role: "user", Content: "current run"})
			require.NoError(t, storage.Save(ctx, child))
			require.NoError(t, host.RuntimeStore.SaveState(ctx, &runtimechat.RuntimeState{
				SessionID: child.ID, Status: runtimechat.SessionIdle,
			}))
			latest := toolbroker.BuildSubagentCompletionMailboxMessage(localWaitLedgerTestSession, child.ID,
				"/root/child-empty", "general", "session_end",
				map[string]interface{}{"status": "idle", "partial_summary": "latest partial evidence"})
			_, err = runtimechat.DeliverMailboxEventFirstDurable(ctx, host.EventStore, nil, localWaitLedgerTestSession, latest)
			require.NoError(t, err)
			ref := latest.ID
			if mode == "legacy" {
				ref = ""
			}
			_, err = supervision.ProjectAgentCompletionWithIdentity(ctx, host.Supervision.Store,
				localWaitLedgerTestSession, localWaitLedgerTestSession, child.ID, "idle", "session_end",
				supervision.AgentCompletionIdentity{TerminalEventID: "current-run", CompletionRef: ref})
			require.NoError(t, err)
			results, err := newLocalActorRegistry(host).localTerminalWaitResults(ctx, toolbroker.AgentWaitObligation{
				ObligationID: subagentbatch.AgentSessionObligationID(child.ID),
				SubjectID:    child.ID, SubjectKind: "agent_session", Terminal: true,
			})
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.NotContains(t, results[0].Output, "old assistant report")
			require.Equal(t, "succeeded", results[0].ExecutionStatus)
			if mode == "legacy" {
				require.Empty(t, results[0].Output, "a generic lifecycle summary is not a full result")
			} else {
				require.Contains(t, results[0].Output, latest.ID)
				require.Contains(t, results[0].Output, "latest partial evidence")
				require.Contains(t, results[0].Output, "not proof of task success")
				require.Equal(t, "unavailable", results[0].ResultDisposition)
			}
			require.Nil(t, host.SessionHub, "result reads must not materialize an actor")
		})
	}
}

type localTerminalReadStore struct {
	runtimechat.RuntimeStateStore
	runtimechat.SessionLeaseStore
	state      *runtimechat.RuntimeState
	err        error
	saves      int
	leaseReads int
}

func (s *localTerminalReadStore) LoadState(context.Context, string) (*runtimechat.RuntimeState, error) {
	return s.state, s.err
}

func (s *localTerminalReadStore) SaveState(context.Context, *runtimechat.RuntimeState) error {
	s.saves++
	return errors.New("terminal read attempted a state write")
}

func (s *localTerminalReadStore) GetLease(context.Context, string) (*runtimechat.SessionLease, error) {
	s.leaseReads++
	return &runtimechat.SessionLease{ExpiresAt: time.Now().Add(-time.Hour)}, nil
}

func TestLocalTerminalWaitSnapshotDoesNotReconcile(t *testing.T) {
	for _, mode := range []string{"running", "expired_approval", "read_error"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			session := runtimechat.NewSession("test")
			storage := runtimechat.NewInMemoryStorage()
			require.NoError(t, storage.Save(ctx, session))
			store := &localTerminalReadStore{state: &runtimechat.RuntimeState{
				SessionID: session.ID, Status: runtimechat.SessionRunning,
			}}
			if mode == "expired_approval" {
				store.state.Status = runtimechat.SessionWaitingApproval
				store.state.PendingApproval = &runtimechat.ApprovalRequest{
					ID: "approval", ExpiresAt: time.Now().Add(-time.Hour),
				}
			} else if mode == "read_error" {
				store.err = errors.New("runtime read failed")
			}
			host := &localChatRuntimeHost{SessionStore: storage, RuntimeStore: store}
			result, err := newLocalActorRegistry(host).localTerminalWaitSessionSnapshot(ctx, session.ID)
			if mode == "read_error" {
				require.ErrorIs(t, err, store.err)
			} else {
				require.NoError(t, err)
				require.Equal(t, string(store.state.Status), result.Status)
				require.Equal(t, mode == "expired_approval", result.PendingApproval)
			}
			require.Zero(t, store.saves)
			require.Zero(t, store.leaseReads, "no stale-lease reconciliation during result read")
			require.Nil(t, host.SessionHub)
		})
	}
}

func TestLocalTerminalWaitRequiredJobAdapter(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "output.log")
	require.NoError(t, os.WriteFile(logPath, []byte("test command failed\n"), 0600))
	path := filepath.Join(dir, "jobs.sqlite")
	seed, err := background.NewSQLiteStore(&background.StoreConfig{Path: path})
	require.NoError(t, err)
	exit := 2
	require.NoError(t, seed.SaveJob(ctx, background.Job{
		ID: "terminal-job", SessionID: localWaitLedgerTestSession, Kind: "shell",
		Command: "not executed", Status: background.StatusCompleted, ExitCode: &exit,
		LogPath: logPath, CreatedAt: time.Now().UTC(),
	}))
	require.NoError(t, seed.Close())
	manager := background.NewManager(background.Config{StorePath: path})
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	host := &localChatRuntimeHost{Background: manager,
		BaseSession: &ChatSession{RuntimeSession: &runtimechat.Session{ID: localWaitLedgerTestSession}}}
	registry := newLocalActorRegistry(host)
	row := toolbroker.AgentWaitObligation{SubjectKind: "background_job", SubjectID: "terminal-job",
		ObligationID: subagentbatch.BackgroundJobObligationID("terminal-job"), Terminal: true}
	result, err := registry.localTerminalWaitJob(ctx, row)
	require.NoError(t, err)
	require.Equal(t, "test command failed\n", result.Output)
	require.Equal(t, 2, *result.ExitCode, "completed process is not a successful command")
	require.Empty(t, result.IncompleteReason)
	host.BaseSession.RuntimeSession.ID = "another-parent"
	_, err = registry.localTerminalWaitJob(ctx, row)
	require.Error(t, err)
	host.Background = nil
	_, err = registry.localTerminalWaitJob(ctx, row)
	require.Error(t, err)
}
