package agent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/llm"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

// The live smoke test exposed this ordering: a lightweight child finishes
// before the next batch is dispatched. Its unread result must survive the new
// park epoch, while the epoch still advances to keep the next wake deliverable.
func TestParkBackgroundTurnPreservesUnreadTerminalChild(t *testing.T) {
	for _, consumed := range []bool{false, true} {
		name := "unread"
		if consumed {
			name = "consumed"
		}
		t.Run(name, func(t *testing.T) {
			ctx, store, loop := newParkMergeHarness(t)
			loop.config.AgentSessionObligations = resolverProbeAgentSessions{}
			previous := &subagentbatch.TurnSuspension{
				SessionID: "sess-1", TurnID: loop.turnID,
				ObligationIDs:   []string{subagentbatch.AgentSessionObligationID("direct")},
				ParkedAt:        time.Now().UTC().Add(-time.Minute),
				ResultsConsumed: consumed,
			}
			require.NoError(t, store.ParkTurnSuspension(ctx, previous))
			batch := seedParkBatch(t, store, "sess-1", "batch-next", "task-next", subagentbatch.BatchRunning)
			loop.parkBackgroundTurn(ctx, batch, "sess-1")
			current, found, err := store.GetTurnSuspension(ctx, "sess-1", loop.turnID)
			require.NoError(t, err)
			require.True(t, found)
			require.True(t, current.ParkedAt.After(previous.ParkedAt))
			require.False(t, current.ResultsConsumed, "the new batch has not delivered results yet")
			want := []string{"batch-next"}
			if !consumed {
				want = append([]string{subagentbatch.AgentSessionObligationID("direct")}, want...)
			}
			require.Equal(t, want, current.ObligationIDs)
			rows, err := subagentbatch.BuildWaitLedgerWithResolvers(ctx, store, current, loop.obligationResolvers())
			require.NoError(t, err)
			if consumed {
				require.Len(t, rows, 1)
			} else {
				require.Len(t, rows, 2)
				require.Equal(t, "direct", rows[1].SubjectID)
				require.True(t, rows[1].Terminal)
			}
		})
	}
}

// TestParkBackgroundTurnProjectsOnlyAfterDurableWrite guards the
// terminal-before-park repair hook. The callback must observe the suspension
// row already persisted; otherwise a terminal batch can still race the park
// and leave the parent without a wake target.
func TestParkBackgroundTurnProjectsOnlyAfterDurableWrite(t *testing.T) {
	ctx, store, loop := newParkMergeHarness(t)
	batch := seedParkBatch(t, store, "sess-1", "batch-terminal-before-park", "task-terminal-before-park", subagentbatch.BatchCompleted)

	var calls int
	loop.agent.SetTurnSuspensionProjector(func(_ context.Context, record *subagentbatch.TurnSuspension) error {
		calls++
		persisted, found, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, record.ObligationIDs, persisted.ObligationIDs)
		return nil
	})

	loop.parkBackgroundTurn(ctx, batch, "sess-1")
	require.Equal(t, 1, calls, "a successful durable park must invoke the repair hook once")
}

// Reproduce terminal batch + direct-child obligations, an already delivered
// settlement wake, and results_consumed=0. A result-bearing wait must let the
// next normal run-end settle without another child event or manual DB repair.
func TestTerminalWaitResultsReleaseTurn(t *testing.T) {
	for _, status := range []string{"succeeded", "failed_with_result", "skipped"} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			store, err := subagentbatch.NewSQLiteBatchStore(&subagentbatch.StoreConfig{
				Path: filepath.Join(t.TempDir(), "batches.sqlite"),
			})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, store.Close()) })
			seedAgentSettleBatch(t, store, "batch-done", subagentbatch.BatchCompleted)
			record := &subagentbatch.TurnSuspension{
				SessionID: "sess-1", TurnID: "turn-parked", EpisodeID: "episode",
				ObligationIDs: []string{"batch-done", subagentbatch.AgentSessionObligationID("direct")},
			}
			require.NoError(t, store.ParkTurnSuspension(ctx, record))
			ag := NewAgentWithLLM(&Config{Name: "settle"}, nil, llm.NewLLMRuntime(nil))
			ag.SetSubagentBatchCoordinator(NewSubagentBatchCoordinator(SubagentBatchCoordinatorConfig{Store: store}))
			loop := &ReActLoop{agent: ag, turnID: record.TurnID, episodeID: record.EpisodeID,
				config: &LoopReActConfig{AgentSessionObligations: resolverProbeAgentSessions{}}}

			loop.settleParkedTurnOnRunEnd(ctx, record.SessionID, record.TurnID)
			require.True(t, loop.turnStillParked(ctx, record.SessionID, record.TurnID),
				"terminal status alone must not discard unread results")

			obligations := []toolbroker.AgentWaitObligation{
				{ObligationID: "batch-done", SubjectID: "batch-done", SubjectKind: "batch", Terminal: true},
				{ObligationID: "agent_session:direct", SubjectID: "direct", SubjectKind: "agent_session", Terminal: true},
			}
			result := nativeChildWaitResult(t, loop, record.SessionID, obligations, status)
			persistChildWaitResult(t, loop, record.SessionID, result)
			persisted, found, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
			require.NoError(t, err)
			require.True(t, found)
			require.True(t, persisted.ResultsConsumed)
			loop.settleParkedTurnOnRunEnd(ctx, record.SessionID, record.TurnID)
			require.False(t, loop.turnStillParked(ctx, record.SessionID, record.TurnID))
		})
	}
}

type mixedTerminalSessionResolver struct{ record subagentbatch.ExecutionRecord }

func (r mixedTerminalSessionResolver) AgentSessionExecution(context.Context, string) (subagentbatch.ExecutionRecord, bool, error) {
	return r.record, true, nil
}

type mixedTerminalJobReader struct{ oversized bool }

func (r mixedTerminalJobReader) GetJob(_ context.Context, id string) (*background.Job, error) {
	exit := 0
	return &background.Job{ID: id, SessionID: "sess-1", Status: background.StatusCompleted,
		Command: "test " + id, ExitCode: &exit}, nil
}

func (r mixedTerminalJobReader) ReadOutput(_ context.Context, args background.TaskOutputArgs) (background.TaskOutputResult, error) {
	body := "passed " + args.JobID
	if r.oversized && args.JobID == "job-2" {
		body = strings.Repeat("x", toolbroker.TerminalJobOutputLimit+1)
	}
	exit := 0
	return background.TaskOutputResult{JobID: args.JobID, Status: "completed",
		Output: body, NextOffset: int64(len(body)), ExitCode: &exit}, nil
}

// The field cohort was a canceled batch, an idle/ready direct child and three
// required jobs. Terminality must not consume it; a complete native wait must.
func TestTerminalWaitMixedResultsReleaseTurn(t *testing.T) {
	for _, mode := range []string{"complete", "missing_job", "truncated_job", "tampered", "stale_epoch", "history_error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, store, loop := newParkMergeHarness(t)
			seedParkBatch(t, store, "sess-1", "batch-canceled", "task-canceled", subagentbatch.BatchCanceled)
			resolver := mixedTerminalSessionResolver{record: subagentbatch.ExecutionRecord{
				ExecutionID: "direct", Kind: subagentbatch.ExecutionKindAgentSession,
				Status: subagentbatch.ExecutionSucceeded, Version: 7, LastProgressAt: time.Now().UTC(),
			}}
			loop.config.AgentSessionObligations = resolver
			loop.config.BackgroundJobObligations = parkJobsResolver{durable: true,
				terminal: map[string]bool{"job-1": true, "job-2": true, "job-3": true}}
			record := &subagentbatch.TurnSuspension{
				SessionID: "sess-1", TurnID: loop.turnID, EpisodeID: loop.episodeID,
				ObligationIDs: []string{"batch-canceled", "agent_session:direct", "job:job-1", "job:job-2", "job:job-3"},
			}
			require.NoError(t, store.ParkTurnSuspension(ctx, record))
			loop.settleParkedTurnOnRunEnd(ctx, record.SessionID, record.TurnID)
			require.True(t, loop.turnStillParked(ctx, record.SessionID, record.TurnID))
			rows := []toolbroker.AgentWaitObligation{
				{ObligationID: "batch-canceled", SubjectID: "batch-canceled", SubjectKind: "batch", Terminal: true},
				{ObligationID: "agent_session:direct", SubjectID: "direct", SubjectKind: "agent_session", Terminal: true},
			}
			for _, id := range []string{"job-1", "job-2", "job-3"} {
				rows = append(rows, toolbroker.AgentWaitObligation{ObligationID: "job:" + id,
					SubjectID: id, SubjectKind: "background_job", Terminal: true})
			}
			readCtx := loop.withChildResultsReceiptSource(ctx, record.SessionID, toolbroker.ToolSubagentWait)
			wait, err := toolbroker.BuildTerminalAgentWaitResult(readCtx, nil, rows, nil,
				func(ctx context.Context, row toolbroker.AgentWaitObligation) ([]toolbroker.AgentStatusResult, error) {
					if row.SubjectKind == "batch" {
						return []toolbroker.AgentStatusResult{{ID: "task-canceled", Exists: true,
							CurrentTaskStatus: "canceled", Error: "subagent_close"}}, nil
					}
					item, err := toolbroker.LoadTerminalAgentSessionResult(ctx, row.SubjectID, resolver, nil,
						func(context.Context, string) (*toolbroker.AgentStatusResult, error) {
							return &toolbroker.AgentStatusResult{ID: "direct", SessionID: "direct", Exists: true,
								Status: "idle", ExecutionStatus: "pending", CurrentTaskStatus: "ready", Output: "direct report"}, nil
						})
					if err != nil {
						return nil, err
					}
					return []toolbroker.AgentStatusResult{*item}, nil
				}, func(ctx context.Context, row toolbroker.AgentWaitObligation) (*toolbroker.AgentWaitJobResult, error) {
					if mode == "missing_job" && row.SubjectID == "job-2" {
						return nil, nil
					}
					return toolbroker.ReadTerminalJobResult(ctx, mixedTerminalJobReader{oversized: mode == "truncated_job"}, record.SessionID, row)
				})
			require.NoError(t, err)
			if mode == "tampered" {
				wait.JobResults[0].Output = "summary instead of original bytes"
			}
			result := toolExecutionResult{Call: types.ToolCall{ID: "mixed-wait", Name: toolbroker.ToolSubagentWait},
				Output: wait, Envelope: &output.Envelope{ToolName: toolbroker.ToolSubagentWait, OK: true}}
			result.childResultsReceipt = bindChildResultsReceipt(result)
			require.Equal(t, mode != "missing_job" && mode != "truncated_job" && mode != "tampered", result.childResultsReceipt != nil)
			if mode == "stale_epoch" {
				current, found, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
				require.NoError(t, err)
				require.True(t, found)
				current.ParkedAt = current.ParkedAt.Add(time.Second)
				require.NoError(t, store.ParkTurnSuspension(ctx, current))
			}
			results := []toolExecutionResult{result}
			payloads := toolResultsToPayloads(results, "")
			builder := NewMessageBuilder(nil)
			builder.AppendToolResults([]types.ToolCall{result.Call}, DurableToolResultPayloads(payloads))
			err = loop.persistToolResultsWithReceipts(ctx, "mixed-trace", record.SessionID, builder, 0,
				func(messages []types.Message) error {
					current, _, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
					require.NoError(t, err)
					require.False(t, current.ResultsConsumed)
					require.NotEmpty(t, messages)
					if mode == "history_error" {
						return errors.New("history write failed")
					}
					return nil
				}, results, payloads)
			if mode == "history_error" {
				require.ErrorContains(t, err, "history write failed")
			} else {
				require.NoError(t, err)
			}
			current, _, err := store.GetTurnSuspension(ctx, record.SessionID, record.TurnID)
			require.NoError(t, err)
			require.Equal(t, mode == "complete", current.ResultsConsumed)
			loop.settleParkedTurnOnRunEnd(ctx, record.SessionID, record.TurnID)
			require.Equal(t, mode != "complete", loop.turnStillParked(ctx, record.SessionID, record.TurnID))
			batch, err := store.GetBatch(ctx, "batch-canceled")
			require.NoError(t, err)
			require.Equal(t, subagentbatch.BatchCanceled, batch.Status, "consumed is not task success")
		})
	}
}
