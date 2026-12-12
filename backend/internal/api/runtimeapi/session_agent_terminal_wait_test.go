package runtimeapi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/chat"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func TestAPITerminalWaitDeliversResults(t *testing.T) {
	for _, mode := range []string{"target", "mailbox", "peek", "settles_during_wait"} {
		t.Run(mode, func(t *testing.T) {
			controller, batchID := newAPIWaitLedgerFixture(t, subagentbatch.BatchRunning, "turn-results",
				subagentbatch.SubagentTaskRecord{TaskID: "first", ChildSessionID: "child-first",
					Status: subagentbatch.TaskRunning},
				subagentbatch.SubagentTaskRecord{TaskID: "second", ChildSessionID: "child-second",
					Status: subagentbatch.TaskRunning, OrderIndex: 1},
			)
			ctx := toolctx.WithSessionID(context.Background(), apiWaitLedgerTestSession)
			store := controller.handler.getSubagentBatchStore()
			for _, id := range []string{"first", "second"} {
				require.NoError(t, store.RecordTaskResult(ctx, batchID, id, -1, subagentbatch.TaskSucceeded,
					&subagentbatch.TaskResult{Success: true, Summary: id + " result"}))
			}
			if mode != "settles_during_wait" {
				_, err := store.UpdateBatch(ctx, batchID, -1, func(batch *subagentbatch.SubagentBatch) {
					batch.Status = subagentbatch.BatchCompleted
				})
				require.NoError(t, err)
			}
			// The turn owes the dispatched batch; a park that omits it would
			// leave the parent with no record of the work it still owns.
			require.NoError(t, store.ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
				SessionID: apiWaitLedgerTestSession, TurnID: "turn-results",
				ObligationIDs: []string{batchID},
			}))
			if mode == "settles_during_wait" {
				controller.handler.SetSubagentBatchStore(&apiTerminalWaitTransitionStore{BatchStore: store, watchID: batchID, afterRead: func() {
					_, err := store.UpdateBatch(ctx, batchID, -1, func(batch *subagentbatch.SubagentBatch) {
						batch.Status = subagentbatch.BatchCompleted
					})
					require.NoError(t, err)
				}})
			}

			result, err := controller.Wait(ctx, toolbroker.WaitAgentArgs{
				ID: "child-second", MailboxOnly: mode == "mailbox", Peek: mode == "peek", TimeoutMs: 30000,
			})
			require.NoError(t, err)
			require.Equal(t, []string{batchID}, result.MaterializedResultCohort())
			require.Len(t, result.Agents, 2)
			require.Equal(t, 2, result.ReadyCount)
			require.Equal(t, 0, result.PendingCount)
			require.False(t, result.TimedOut)
			if mode == "settles_during_wait" {
				require.Equal(t, 30000, result.WaitTimeoutMs, "preserve the observed wait window")
				require.Contains(t, result.TerminalDelta, batchID)
			} else {
				require.Zero(t, result.WaitTimeoutMs)
			}
			require.True(t, result.ChildrenSettled)
			require.False(t, result.FinalizationRequired)
			require.Equal(t, mode == "peek", result.Peek)
			require.NotNil(t, result.Synthesis)
			require.Contains(t, result.Synthesis.Children[0].Summary, "first result")
			require.Contains(t, result.Synthesis.Children[1].Summary, "second result")
		})
	}
}

func TestAPITerminalWaitDeliversDirectResult(t *testing.T) {
	controller, manager := newAPIAgentObligationFixture(t)
	ctx := context.Background()
	parent, err := manager.Create(ctx, "terminal-wait-parent")
	require.NoError(t, err)
	child, err := manager.Create(ctx, "terminal-wait-child")
	require.NoError(t, err)
	child.AddMessage(types.Message{Role: "assistant", Content: "direct child result"})
	require.NoError(t, manager.Update(ctx, child))
	require.NoError(t, controller.handler.getSessionRuntimeStore().SaveState(ctx, &chat.RuntimeState{
		SessionID: child.ID, Status: chat.SessionIdle,
	}))
	_, err = supervision.ProjectAgentCompletion(ctx, controller.handler.getSupervisionStore(),
		parent.ID, parent.ID, child.ID, "idle", "session_end")
	require.NoError(t, err)
	require.NoError(t, controller.handler.getSubagentBatchStore().ParkTurnSuspension(ctx, &subagentbatch.TurnSuspension{
		SessionID: parent.ID, TurnID: "turn-direct",
		ObligationIDs: []string{subagentbatch.AgentSessionObligationID(child.ID)},
	}))
	require.NoError(t, controller.handler.getSessionRuntimeStore().SaveState(ctx, &chat.RuntimeState{
		SessionID: parent.ID, Status: chat.SessionIdle, SuspendedTurnID: "turn-direct",
	}))
	result, err := controller.Wait(toolctx.WithSessionID(ctx, parent.ID), toolbroker.WaitAgentArgs{
		ID: child.ID, TimeoutMs: 30000,
	})
	require.NoError(t, err)
	require.Equal(t, 1, result.ReadyCount)
	require.True(t, result.ChildrenSettled)
	require.False(t, result.FinalizationRequired)
	require.NotNil(t, result.Synthesis)
	require.Len(t, result.Synthesis.Children, 1)
	require.Equal(t, "direct child result", result.Synthesis.Children[0].Summary)
}

type apiTerminalWaitTransitionStore struct {
	subagentbatch.BatchStore
	watchID   string
	afterRead func()
}

func (s *apiTerminalWaitTransitionStore) GetBatch(ctx context.Context, id string) (*subagentbatch.SubagentBatch, error) {
	batch, err := s.BatchStore.GetBatch(ctx, id)
	if err == nil && s.afterRead != nil && (s.watchID == "" || id == s.watchID) {
		afterRead := s.afterRead
		s.afterRead = nil
		afterRead()
	}
	return batch, err
}

func TestAPITerminalWaitCompletionWithoutReport(t *testing.T) {
	for _, mode := range []string{"empty", "reused", "legacy", "runtime_mailbox"} {
		t.Run(mode, func(t *testing.T) {
			controller, manager := newAPIAgentObligationFixture(t)
			ctx := context.Background()
			parent, err := manager.Create(ctx, "parent")
			require.NoError(t, err)
			child, err := manager.Create(ctx, "child")
			require.NoError(t, err)
			if mode == "reused" {
				child.AddMessage(types.Message{Role: "assistant", Content: "old assistant report"})
			}
			child.AddMessage(types.Message{Role: "user", Content: "current run"})
			require.NoError(t, manager.Update(ctx, child))
			store := chat.NewInMemoryRuntimeStore(16)
			controller.handler.sessionRuntimeStore = store
			controller.handler.sessionEventStore = nil
			var events chat.EventStore = store
			if mode != "runtime_mailbox" {
				events = chat.NewInMemoryRuntimeStore(16)
				controller.handler.sessionEventStore = events
			}
			require.NoError(t, store.SaveState(ctx, &chat.RuntimeState{SessionID: child.ID, Status: chat.SessionIdle}))
			latest := toolbroker.BuildSubagentCompletionMailboxMessage(parent.ID, child.ID,
				"/root/child", "general", "session_end",
				map[string]interface{}{"status": "idle", "partial_summary": "latest partial evidence"})
			_, err = chat.DeliverMailboxEventFirstDurable(ctx, events, nil, parent.ID, latest)
			require.NoError(t, err)
			ref := latest.ID
			if mode == "legacy" {
				ref = ""
			}
			_, err = supervision.ProjectAgentCompletionWithIdentity(ctx, controller.handler.getSupervisionStore(),
				parent.ID, parent.ID, child.ID, "idle", "session_end",
				supervision.AgentCompletionIdentity{TerminalEventID: "current-run", CompletionRef: ref})
			require.NoError(t, err)
			hubBefore := controller.handler.sessionHub
			supervisorBefore := controller.handler.executionSupervisor
			results, err := controller.terminalWaitResults(toolctx.WithSessionID(ctx, parent.ID), toolbroker.AgentWaitObligation{
				ObligationID: subagentbatch.AgentSessionObligationID(child.ID),
				SubjectID:    child.ID, SubjectKind: "agent_session", Terminal: true,
			})
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.NotContains(t, results[0].Output, "old assistant report")
			require.Equal(t, "succeeded", results[0].ExecutionStatus)
			if mode == "legacy" {
				require.Empty(t, results[0].Output)
			} else {
				require.Contains(t, results[0].Output, latest.ID)
				require.Contains(t, results[0].Output, "latest partial evidence")
				require.Contains(t, results[0].Output, "not proof of task success")
				require.Equal(t, "unavailable", results[0].ResultDisposition)
			}
			require.Equal(t, hubBefore, controller.handler.sessionHub, "result read must not replace the fixture's hub")
			require.Equal(t, supervisorBefore, controller.handler.executionSupervisor)
		})
	}
}

type apiTerminalReadStore struct {
	chat.RuntimeStateStore
	state *chat.RuntimeState
	err   error
	saves int
}

func (s *apiTerminalReadStore) LoadState(context.Context, string) (*chat.RuntimeState, error) {
	return s.state, s.err
}

func (s *apiTerminalReadStore) SaveState(context.Context, *chat.RuntimeState) error {
	s.saves++
	return errors.New("terminal read attempted a state write")
}

func TestAPITerminalWaitSnapshotDoesNotInitializeOrExpire(t *testing.T) {
	for _, mode := range []string{"running", "expired_approval", "read_error", "no_store"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			manager := chat.NewSessionManager(chat.NewInMemoryStorage(), nil)
			t.Cleanup(manager.Stop)
			child, err := manager.Create(ctx, "child")
			require.NoError(t, err)
			store := &apiTerminalReadStore{state: &chat.RuntimeState{
				SessionID: child.ID, Status: chat.SessionRunning,
			}}
			if mode == "expired_approval" {
				store.state.Status = chat.SessionWaitingApproval
				store.state.PendingApproval = &chat.ApprovalRequest{
					ID: "approval", ExpiresAt: time.Now().Add(-time.Hour),
				}
			} else if mode == "read_error" {
				store.err = errors.New("runtime read failed")
			}
			handler := &Handler{sessionManager: manager, sessionRuntimeStore: store}
			if mode == "no_store" {
				handler.sessionRuntimeStore = nil
			}
			controller := &sessionAgentController{handler: handler}
			result, err := controller.snapshotWithTerminalRead(ctx, child.ID, true)
			if mode == "read_error" {
				require.ErrorIs(t, err, store.err)
			} else {
				require.NoError(t, err)
				require.Equal(t, mode == "expired_approval", result.PendingApproval)
				if mode != "no_store" {
					require.Equal(t, string(store.state.Status), result.Status)
				}
			}
			require.Zero(t, store.saves)
			if mode == "no_store" {
				require.Nil(t, handler.sessionRuntimeStore)
				require.Nil(t, controller.terminalWaitCompletionReader())
			}
			require.Nil(t, handler.sessionEventStore)
			require.Nil(t, handler.sessionLeaseStore)
			require.Nil(t, handler.sessionHub)
			require.Nil(t, handler.executionSupervisor)
			require.Nil(t, handler.backgroundManager)
		})
	}
}

func TestAPITerminalWaitRequiredJobAdapter(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "output.log")
	require.NoError(t, os.WriteFile(logPath, []byte("test command failed\n"), 0600))
	path := filepath.Join(dir, "jobs.sqlite")
	seed, err := background.NewSQLiteStore(&background.StoreConfig{Path: path})
	require.NoError(t, err)
	exit := 2
	require.NoError(t, seed.SaveJob(ctx, background.Job{
		ID: "terminal-job", SessionID: "job-parent", Kind: "shell", Command: "not executed",
		Status: background.StatusCompleted, ExitCode: &exit, LogPath: logPath, CreatedAt: time.Now().UTC(),
	}))
	require.NoError(t, seed.Close())
	manager := background.NewManager(background.Config{StorePath: path})
	t.Cleanup(func() { require.NoError(t, manager.Close()) })
	handler := &Handler{backgroundManager: manager}
	controller := &sessionAgentController{handler: handler}
	row := toolbroker.AgentWaitObligation{SubjectKind: "background_job", SubjectID: "terminal-job",
		ObligationID: subagentbatch.BackgroundJobObligationID("terminal-job"), Terminal: true}
	result, err := controller.terminalWaitJob(toolctx.WithSessionID(ctx, "job-parent"), row)
	require.NoError(t, err)
	require.Equal(t, "test command failed\n", result.Output)
	require.Equal(t, 2, *result.ExitCode)
	require.Empty(t, result.IncompleteReason)
	_, err = controller.terminalWaitJob(toolctx.WithSessionID(ctx, "another-parent"), row)
	require.Error(t, err)
	handler.backgroundManager = nil
	_, err = controller.terminalWaitJob(toolctx.WithSessionID(ctx, "job-parent"), row)
	require.Error(t, err)
	require.Nil(t, handler.backgroundManager, "result reads must not create a replacement manager")
	require.Nil(t, handler.sessionHub)
}
