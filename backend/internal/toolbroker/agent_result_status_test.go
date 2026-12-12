package toolbroker

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAgentResultStatusKeepsTerminalWaitAndSynthesisConsistent(t *testing.T) {
	for _, tc := range []struct {
		name, task, execution, run, status, want, class string
		missing, approval, question                     bool
	}{
		{name: "ready_succeeded", task: "ready", execution: "succeeded", status: "idle", want: "succeeded", class: "completed"},
		{name: "ready_failed", task: "ready", execution: "failed", status: "stopped", want: "failed", class: "failed"},
		{name: "ready_canceled", task: "ready", execution: "canceled", status: "closed", want: "canceled", class: "canceled"},
		{name: "ready_timed_out", task: "ready", execution: "timed_out", want: "timed_out", class: "timed_out"},
		{name: "ready_orphaned", task: "ready", execution: "orphaned", run: "orphaned", want: "orphaned", class: "canceled"},
		{name: "execution_only", execution: "failed", status: "stopped", want: "failed", class: "failed"},
		{name: "run_only", run: "timed_out", status: "idle", want: "timed_out", class: "timed_out"},
		{name: "normalized_execution", task: " READY ", execution: " SUCCEEDED ", status: " idle ", want: "succeeded", class: "completed"},
		{name: "ready_without_canonical", task: "ready", status: "idle", want: "ready", class: "pending"},
		{name: "ready_with_run_only", task: "ready", run: "succeeded", status: "idle", want: "ready", class: "pending"},
		{name: "execution_running", task: "succeeded", execution: "running", status: "closed", want: "running", class: "pending"},
		{name: "execution_pending", task: "succeeded", execution: "pending", status: "idle", want: "pending", class: "pending"},
		{name: "run_restarted", task: "ready", execution: "failed", run: "running", status: "closed", want: "running", class: "pending"},
		{name: "session_restarted_after_run", task: "ready", execution: "succeeded", run: "succeeded", status: "running", want: "running", class: "pending"},
		{name: "run_queued", task: "succeeded", execution: "succeeded", run: "queued", want: "queued", class: "pending"},
		{name: "run_cancel_requested", task: "ready", execution: "canceled", run: "cancel_requested", want: "cancel_requested", class: "pending"},
		{name: "run_canceling", task: "ready", execution: "canceled", run: "canceling", want: "canceling", class: "pending"},
		{name: "session_running", task: "ready", execution: "failed", status: "running", want: "running", class: "pending"},
		{name: "session_approval", task: "succeeded", execution: "succeeded", status: "waiting_approval", want: "waiting_approval", class: "pending"},
		{name: "session_input", task: "succeeded", execution: "succeeded", status: "waiting_input", want: "waiting_input", class: "pending"},
		{name: "session_rewinding", task: "ready", execution: "failed", status: "rewinding", want: "rewinding", class: "pending"},
		{name: "approval_flag", task: "ready", execution: "failed", approval: true, want: "waiting_approval", class: "pending"},
		{name: "question_flag", task: "ready", execution: "failed", question: true, want: "waiting_input", class: "pending"},
		{name: "task_restarted", task: "running", execution: "succeeded", status: "idle", want: "running", class: "pending"},
		{name: "unknown_execution", task: "succeeded", execution: "mystery", status: "idle", want: "unknown", class: "pending"},
		{name: "unknown_run", task: "ready", execution: "succeeded", run: "unknown", want: "unknown", class: "pending"},
		{name: "unknown_session", task: "ready", execution: "succeeded", status: "unknown", want: "unknown", class: "pending"},
		{name: "unknown_task", task: "mystery", execution: "succeeded", want: "mystery", class: "pending"},
		{name: "empty_status", want: "", class: "pending"},
		{name: "missing", missing: true, task: "succeeded", execution: "succeeded", want: "missing", class: "pending"},
		{name: "legacy_idle", status: "idle", want: "idle", class: "completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := AgentStatusResult{
				ID: "child", SessionID: "child", Exists: !tc.missing,
				CurrentTaskID: "task", CurrentTaskStatus: tc.task, ExecutionStatus: tc.execution,
				RunStatus: tc.run, Status: tc.status, PendingApproval: tc.approval, PendingQuestion: tc.question,
				Output: "durable result",
			}
			packetResult := AttachSynthesisPacket(&AgentWaitResult{
				Agents: []AgentStatusResult{agent}, Obligations: receiptTestRows(),
			})
			require.Equal(t, tc.want, packetResult.Synthesis.Children[0].Status)
			requireAgentResultPacketClass(t, packetResult.Synthesis, tc.class)

			identity := receiptTestSettlement()
			ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
			reads := 0
			result, err := BuildTerminalAgentWaitResult(ctx, nil, receiptTestRows(), nil,
				func(context.Context, AgentWaitObligation) ([]AgentStatusResult, error) {
					reads++
					return []AgentStatusResult{agent}, nil
				})
			require.NoError(t, err)
			require.Equal(t, 1, reads, "materialization must remain a bounded read")
			require.Equal(t, agent, result.Agents[0], "status selection must not rewrite source evidence")
			require.Equal(t, packetResult.Synthesis.Children, result.Synthesis.Children)
			terminal := tc.class != "pending"
			require.Equal(t, terminal, packetResult.ChildrenSettled)
			require.Equal(t, terminal, result.ChildrenSettled)
			require.Equal(t, terminal, result.MaterializedReceipt() != nil)
			require.False(t, result.FinalizationRequired)
			if terminal {
				require.Equal(t, 1, result.ReadyCount)
				require.Zero(t, result.PendingCount)
				require.Equal(t, identity.ObligationIDs, result.MaterializedResultCohort())
			} else {
				require.Zero(t, result.ReadyCount)
				require.Equal(t, 1, result.PendingCount)
				require.Empty(t, result.MaterializedResultCohort())
				require.Contains(t, result.NextAction, "inspect")
			}
		})
	}
}

func TestAgentResultAbnormalEmptyRowsProduceConsumableNonSuccess(t *testing.T) {
	for _, tc := range []struct{ status, class string }{
		{"failed", "failed"}, {"failed_with_result", "failed"},
		{"canceled", "canceled"}, {"cancelled", "canceled"},
		{"timed_out", "timed_out"}, {"orphaned", "canceled"},
		{"skipped", "canceled"}, {"closed", "canceled"},
	} {
		for _, source := range []string{"task", "execution"} {
			if source == "execution" && (tc.status == "skipped" || tc.status == "closed" ||
				tc.status == "failed_with_result" || tc.status == "cancelled") {
				continue // These aliases are not canonical execution statuses.
			}
			t.Run(tc.status+"/"+source, func(t *testing.T) {
				agent := AgentStatusResult{
					ID: "child", SessionID: "child", Exists: true,
					CurrentTaskID: "task", CurrentTaskStatus: tc.status, Output: " \t\n", Error: "\n",
				}
				if source == "execution" {
					agent.ExecutionStatus, agent.CurrentTaskStatus = tc.status, "ready"
				}
				original := agent
				direct := BuildSynthesisPacketFromWaitResult(&AgentWaitResult{Agents: []AgentStatusResult{agent}})
				requireAgentResultPacketClass(t, direct, tc.class)
				require.Empty(t, direct.Children[0].Summary)
				require.Equal(t, tc.status+": no result produced", direct.Children[0].Error)

				identity := receiptTestSettlement()
				ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
				result, err := BuildTerminalAgentWaitResult(ctx, nil, receiptTestRows(), nil,
					func(context.Context, AgentWaitObligation) ([]AgentStatusResult, error) {
						return []AgentStatusResult{agent}, nil
					})
				require.NoError(t, err)
				require.Equal(t, original, agent, "the reader's row must not be modified")
				require.Equal(t, direct.Children, result.Synthesis.Children)
				require.Equal(t, direct.Children[0].Error, result.Agents[0].Error)
				require.Equal(t, direct.Children[0].Error, result.Agent.Error)
				requireAgentResultPacketClass(t, result.Synthesis, tc.class)
				require.Equal(t, 1, result.ReadyCount)
				require.Zero(t, result.PendingCount)
				require.True(t, result.ChildrenSettled)
				require.NotNil(t, result.MaterializedReceipt())
				require.Equal(t, identity, result.MaterializedReceipt().Settlement())
				require.Equal(t, ContinueParentWorkNextAction, result.NextAction)
				require.False(t, result.FinalizationRequired)
			})
		}
	}
}

func TestAgentResultEmptyRowsDoNotInventResultEvidence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		agent AgentStatusResult
	}{
		{name: "empty_success", agent: AgentStatusResult{Exists: true, ExecutionStatus: "succeeded", CurrentTaskStatus: "ready"}},
		{name: "unknown", agent: AgentStatusResult{Exists: true, Status: "unknown"}},
		{name: "empty_state", agent: AgentStatusResult{Exists: true}},
		{name: "missing_terminal", agent: AgentStatusResult{CurrentTaskStatus: "failed", ExecutionStatus: "failed"}},
		{name: "live_execution", agent: AgentStatusResult{Exists: true, CurrentTaskStatus: "failed", ExecutionStatus: "running"}},
		{name: "live_run", agent: AgentStatusResult{Exists: true, CurrentTaskStatus: "ready", ExecutionStatus: "failed", RunStatus: "running"}},
		{name: "live_session", agent: AgentStatusResult{Exists: true, CurrentTaskStatus: "ready", ExecutionStatus: "failed", Status: "running"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := tc.agent
			agent.ID, agent.SessionID = "child", "child"
			identity := receiptTestSettlement()
			ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
			result, err := BuildTerminalAgentWaitResult(ctx, nil, receiptTestRows(), nil,
				func(context.Context, AgentWaitObligation) ([]AgentStatusResult, error) {
					return []AgentStatusResult{agent}, nil
				})
			require.NoError(t, err)
			require.Empty(t, result.Agents[0].Error)
			require.Empty(t, result.Agents[0].Output)
			require.Empty(t, result.Synthesis.Children[0].Error)
			require.Empty(t, result.MaterializedResultCohort())
			require.Nil(t, result.MaterializedReceipt())
			if tc.name != "empty_success" {
				require.False(t, result.ChildrenSettled)
				require.Equal(t, 1, result.PendingCount)
				requireAgentResultPacketClass(t, result.Synthesis, "pending")
			}
		})
	}
}

func TestAgentResultAbnormalFallbackStillRequiresCompleteCohort(t *testing.T) {
	for _, mode := range []string{"empty", "missing", "unknown", "read_error"} {
		t.Run(mode, func(t *testing.T) {
			identity := receiptTestSettlement()
			identity.ObligationIDs = append(identity.ObligationIDs, "batch-b")
			rows := append(receiptTestRows(), AgentWaitObligation{
				ObligationID: "batch-b", SubjectID: "batch-b", SubjectKind: "batch", Terminal: true,
			})
			ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
			readErr := errors.New("result persistence unavailable")
			reads := 0
			result, err := BuildTerminalAgentWaitResult(ctx, nil, rows, nil,
				func(_ context.Context, row AgentWaitObligation) ([]AgentStatusResult, error) {
					reads++
					if row.SubjectID == "batch-a" {
						return []AgentStatusResult{{ID: "a", Exists: true, CurrentTaskStatus: "failed"}}, nil
					}
					switch mode {
					case "empty":
						return nil, nil
					case "read_error":
						return []AgentStatusResult{{ID: "b", Exists: true, CurrentTaskStatus: "failed"}}, readErr
					case "missing":
						return []AgentStatusResult{{ID: "b", Exists: false, CurrentTaskStatus: "succeeded", Output: "stale"}}, nil
					default:
						return []AgentStatusResult{{ID: "b", Exists: true, Status: "unknown", Output: "stale"}}, nil
					}
				})
			require.Equal(t, 2, reads)
			if mode == "read_error" {
				require.ErrorIs(t, err, readErr)
				require.Nil(t, result, "an abnormal row cannot mask a durable read failure")
				return
			}
			require.NoError(t, err)
			require.Contains(t, result.Agents[0].Error, "no result produced")
			require.Zero(t, result.Synthesis.CompletedCount)
			require.Empty(t, result.MaterializedResultCohort())
			require.Nil(t, result.MaterializedReceipt())
		})
	}
}

func TestAgentResultAbnormalFallbackPreservesExistingBodiesAndReceiptBinding(t *testing.T) {
	for _, tc := range []struct{ output, err string }{
		{output: "partial result"}, {err: "actual child failure"}, {},
	} {
		identity := receiptTestSettlement()
		ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
		result, err := BuildTerminalAgentWaitResult(ctx, nil, receiptTestRows(), nil,
			func(context.Context, AgentWaitObligation) ([]AgentStatusResult, error) {
				return []AgentStatusResult{{ID: "child", Exists: true, CurrentTaskStatus: "failed", Output: tc.output, Error: tc.err}}, nil
			})
		require.NoError(t, err)
		require.NotNil(t, result.MaterializedReceipt())
		require.Equal(t, tc.output, result.Agents[0].Output)
		if tc.output != "" || tc.err != "" {
			require.Equal(t, tc.err, result.Agents[0].Error)
		} else {
			require.Equal(t, "failed: no result produced", result.Agents[0].Error)
		}
		result.Agents[0].Error = "replaced"
		require.Nil(t, result.MaterializedReceipt(), "abnormal fallback bodies remain covered by the receipt digest")
	}
}

func requireAgentResultPacketClass(t *testing.T, packet *SynthesisPacket, class string) {
	t.Helper()
	expected := map[string]int{class: 1}
	require.Equal(t, expected["completed"], packet.CompletedCount)
	require.Equal(t, expected["failed"], packet.FailedCount)
	require.Equal(t, expected["canceled"], packet.CanceledCount)
	require.Equal(t, expected["timed_out"], packet.TimedOutCount)
}
