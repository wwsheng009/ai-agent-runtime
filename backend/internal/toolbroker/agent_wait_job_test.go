package toolbroker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/outputdrain"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// This reader never opens a store or launches a process. Its two independent
// snapshots let the tests exercise identity and exit-code races at the boundary.
type terminalJobTestReader struct {
	job         *background.Job
	jobErr      error
	output      background.TaskOutputResult
	outputErr   error
	getCalls    []string
	outputCalls []background.TaskOutputArgs
}

func (r *terminalJobTestReader) GetJob(_ context.Context, id string) (*background.Job, error) {
	r.getCalls = append(r.getCalls, id)
	return r.job, r.jobErr
}

func (r *terminalJobTestReader) ReadOutput(_ context.Context, args background.TaskOutputArgs) (background.TaskOutputResult, error) {
	r.outputCalls = append(r.outputCalls, args)
	return r.output, r.outputErr
}

func terminalJobTestExit(code int) *int { return &code }

func terminalJobTestRow() AgentWaitObligation {
	return AgentWaitObligation{
		ObligationID: subagentbatch.BackgroundJobObligationID("job-terminal"),
		SubjectID:    "job-terminal", SubjectKind: "background_job", Terminal: true,
	}
}

func newTerminalJobTestReader() *terminalJobTestReader {
	r := &terminalJobTestReader{
		job: &background.Job{
			ID: "job-terminal", SessionID: "parent", Status: background.StatusCompleted,
			Command: "test-command", Message: "job message", ExitCode: terminalJobTestExit(0),
		},
		output: background.TaskOutputResult{
			JobID: "job-terminal", Status: string(background.StatusCompleted),
			ExitCode: terminalJobTestExit(0), Message: "output message",
			OutputDrain: &outputdrain.Ledger{
				Version: 1, Phase: outputdrain.PhaseDrained, TerminalEpoch: "terminal-1",
				DrainedAt: "2026-12-12T00:00:00Z",
			},
		},
	}
	r.setOutput("complete job output\n")
	return r
}

func (r *terminalJobTestReader) setOutput(body string) {
	r.output.Output, r.output.NextOffset = body, int64(len(body))
	if drain := r.output.OutputDrain; drain != nil {
		drain.AbsorbedBytes, drain.DrainedBytes = int64(len(body)), int64(len(body))
	}
}

func (r *terminalJobTestReader) setStatus(status background.JobStatus, exit *int) {
	r.job.Status, r.output.Status = status, string(status)
	r.job.ExitCode, r.output.ExitCode = nil, nil
	if exit != nil {
		r.job.ExitCode, r.output.ExitCode = terminalJobTestExit(*exit), terminalJobTestExit(*exit)
	}
}

func terminalJobTestAgentReader(_ context.Context, row AgentWaitObligation) ([]AgentStatusResult, error) {
	return []AgentStatusResult{{
		ID: "child-" + row.SubjectID, SessionID: "child-" + row.SubjectID, Exists: true,
		CurrentTaskStatus: "succeeded", Output: "complete child output",
	}}, nil
}

// All job completeness evidence in these tests comes from the native reader,
// not a test assignment to AgentWaitJobResult.complete.
func buildTerminalJobTestWait(t *testing.T, reader *terminalJobTestReader, mixed bool) (*AgentWaitResult, AgentWaitSettlement) {
	t.Helper()
	rows := []AgentWaitObligation{terminalJobTestRow()}
	if mixed {
		rows = append(rows,
			AgentWaitObligation{ObligationID: "batch-a", SubjectID: "batch-a", SubjectKind: "batch", Terminal: true},
			AgentWaitObligation{ObligationID: "agent_session:direct", SubjectID: "direct", SubjectKind: "agent_session", Terminal: true})
	}
	identity := receiptTestSettlement()
	identity.ObligationIDs = nil
	for _, row := range rows {
		identity.ObligationIDs = append(identity.ObligationIDs, row.ObligationID)
	}
	ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
	result, err := BuildTerminalAgentWaitResult(ctx, nil, rows, nil, terminalJobTestAgentReader,
		func(ctx context.Context, row AgentWaitObligation) (*AgentWaitJobResult, error) {
			return ReadTerminalJobResult(ctx, reader, "parent", row)
		})
	require.NoError(t, err)
	require.NotNil(t, result)
	return result, identity
}

func TestTerminalJobReadLifecycleAndCompleteOutput(t *testing.T) {
	for _, tc := range []struct {
		name       string
		change     func(*terminalJobTestReader)
		wantStatus string
		wantLive   bool
	}{
		{name: "complete_exit_zero", wantStatus: "succeeded"},
		{name: "empty_exit_zero", change: func(r *terminalJobTestReader) { r.setOutput("") }, wantStatus: "succeeded"},
		{name: "exactly_16KB", change: func(r *terminalJobTestReader) {
			r.setOutput(strings.Repeat("x", TerminalJobOutputLimit))
		}, wantStatus: "succeeded"},
		{name: "UTF8_byte_offsets", change: func(r *terminalJobTestReader) { r.setOutput("结果🙂\n") }, wantStatus: "succeeded"},
		{name: "nonzero_exit_is_failure", change: func(r *terminalJobTestReader) {
			r.setStatus(background.StatusCompleted, terminalJobTestExit(7))
		}, wantStatus: "failed"},
		{name: "failed_without_exit", change: func(r *terminalJobTestReader) {
			r.setStatus(background.StatusFailed, nil)
			r.output.ErrorCode = "launch_failed"
		}, wantStatus: "failed"},
		{name: "cancelled_without_exit", change: func(r *terminalJobTestReader) {
			r.setStatus(background.StatusCancelled, nil)
		}, wantStatus: "canceled"},
		{name: "timed_out", change: func(r *terminalJobTestReader) {
			r.setStatus(background.StatusTimedOut, terminalJobTestExit(-1))
		}, wantStatus: "timed_out"},
		{name: "no_drain_metadata", change: func(r *terminalJobTestReader) { r.output.OutputDrain = nil }, wantStatus: "succeeded"},
		{name: "legacy_flat_drain_without_byte_accounting", change: func(r *terminalJobTestReader) {
			r.output.OutputDrain = &outputdrain.Ledger{Version: 1, Phase: outputdrain.PhaseDrained, DrainedAt: "legacy"}
		}, wantStatus: "succeeded"},
		{name: "late_output_discarded", change: func(r *terminalJobTestReader) {
			r.output.OutputDrain.Phase = outputdrain.PhaseLateDiscarded
			r.output.OutputDrain.LateBytes, r.output.OutputDrain.LateDiscarded = 12, true
		}, wantStatus: "succeeded"},
		{name: "pending", change: func(r *terminalJobTestReader) { r.setStatus(background.StatusPending, nil) }, wantStatus: "pending", wantLive: true},
		{name: "running", change: func(r *terminalJobTestReader) { r.setStatus(background.StatusRunning, nil) }, wantStatus: "running", wantLive: true},
		{name: "paused", change: func(r *terminalJobTestReader) { r.setStatus(background.StatusPaused, nil) }, wantStatus: "running", wantLive: true},
		{name: "unknown_status", change: func(r *terminalJobTestReader) { r.setStatus(background.JobStatus("unknown"), nil) }, wantLive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := newTerminalJobTestReader()
			if tc.change != nil {
				tc.change(reader)
			}
			result, err := ReadTerminalJobResult(context.Background(), reader, "parent", terminalJobTestRow())
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, []string{reader.job.ID}, reader.getCalls)
			require.Equal(t, reader.job.ID, result.JobID)
			require.Equal(t, string(reader.job.Status), result.Status)
			require.Equal(t, reader.job.Command, result.Command)
			require.Equal(t, reader.job.ExitCode, result.ExitCode)
			require.Equal(t, tc.wantStatus, jobResultStatus(*result))
			require.Equal(t, !tc.wantLive, result.complete)
			require.False(t, result.Truncated)
			if tc.wantLive {
				require.Equal(t, "job is still live", result.IncompleteReason)
				require.Empty(t, reader.outputCalls, "live jobs cannot attest a settled output read")
				require.Empty(t, result.Output)
				require.Zero(t, result.NextOffset)
				require.Equal(t, reader.job.Message, result.Message)
				return
			}
			require.Equal(t, []background.TaskOutputArgs{{JobID: reader.job.ID, Offset: 0, Limit: TerminalJobOutputLimit + 1}}, reader.outputCalls)
			require.Empty(t, result.IncompleteReason)
			require.Equal(t, reader.output.Output, result.Output)
			require.Equal(t, reader.output.NextOffset, result.NextOffset)
			require.Equal(t, reader.output.Message, result.Message)
			require.Equal(t, reader.output.ErrorCode, result.ErrorCode)
			if result.ExitCode != nil {
				require.NotSame(t, reader.output.ExitCode, result.ExitCode, "terminal reads must copy exit-code evidence")
			}
		})
	}
}

func TestTerminalJobReadRejectsScopeIdentityAndReadErrors(t *testing.T) {
	readErr := errors.New("terminal job storage unavailable")
	for _, tc := range []struct {
		name      string
		change    func(*terminalJobTestReader, *AgentWaitObligation, *string)
		nilReader bool
		wantGet   bool
		wantRead  bool
		errText   string
		cause     error
	}{
		{name: "nil_reader", nilReader: true, errText: "invalid required-job"},
		{name: "empty_owner", change: func(_ *terminalJobTestReader, _ *AgentWaitObligation, owner *string) {
			*owner = ""
		}, errText: "invalid required-job"},
		{name: "blank_owner", change: func(_ *terminalJobTestReader, _ *AgentWaitObligation, owner *string) {
			*owner = " \t "
		}, errText: "invalid required-job"},
		{name: "wrong_subject_kind", change: func(_ *terminalJobTestReader, row *AgentWaitObligation, _ *string) {
			row.SubjectKind = "batch"
		}, errText: "invalid required-job"},
		{name: "empty_subject_id", change: func(_ *terminalJobTestReader, row *AgentWaitObligation, _ *string) {
			row.SubjectID = ""
		}, errText: "invalid required-job"},
		{name: "bare_job_obligation", change: func(_ *terminalJobTestReader, row *AgentWaitObligation, _ *string) {
			row.ObligationID = row.SubjectID
		}, errText: "invalid required-job"},
		{name: "different_job_obligation", change: func(_ *terminalJobTestReader, row *AgentWaitObligation, _ *string) {
			row.ObligationID = subagentbatch.BackgroundJobObligationID("other")
		}, errText: "invalid required-job"},
		{name: "wrong_trusted_owner", change: func(_ *terminalJobTestReader, _ *AgentWaitObligation, owner *string) {
			*owner = "different-parent"
		}, wantGet: true, errText: "parent scope"},
		{name: "wrong_job_owner", change: func(r *terminalJobTestReader, _ *AgentWaitObligation, _ *string) {
			r.job.SessionID = "different-parent"
		}, wantGet: true, errText: "parent scope"},
		{name: "missing_job", change: func(r *terminalJobTestReader, _ *AgentWaitObligation, _ *string) {
			r.job = nil
		}, wantGet: true, errText: "parent scope"},
		{name: "wrong_job_id", change: func(r *terminalJobTestReader, _ *AgentWaitObligation, _ *string) {
			r.job.ID = "other"
		}, wantGet: true, errText: "parent scope"},
		{name: "get_error", change: func(r *terminalJobTestReader, _ *AgentWaitObligation, _ *string) {
			r.jobErr = readErr
		}, wantGet: true, cause: readErr},
		{name: "output_error", change: func(r *terminalJobTestReader, _ *AgentWaitObligation, _ *string) {
			r.outputErr = readErr
		}, wantGet: true, wantRead: true, cause: readErr},
		{name: "output_missing", change: func(r *terminalJobTestReader, _ *AgentWaitObligation, _ *string) {
			r.output = background.TaskOutputResult{}
		}, wantGet: true, wantRead: true, errText: "identity/status changed"},
		{name: "output_wrong_id", change: func(r *terminalJobTestReader, _ *AgentWaitObligation, _ *string) {
			r.output.JobID = "other"
		}, wantGet: true, wantRead: true, errText: "identity/status changed"},
		{name: "output_wrong_status", change: func(r *terminalJobTestReader, _ *AgentWaitObligation, _ *string) {
			r.output.Status = string(background.StatusFailed)
		}, wantGet: true, wantRead: true, errText: "identity/status changed"},
		{name: "output_wrong_exit", change: func(r *terminalJobTestReader, _ *AgentWaitObligation, _ *string) {
			r.output.ExitCode = terminalJobTestExit(9)
		}, wantGet: true, wantRead: true, errText: "identity/status changed"},
		{name: "output_missing_exit", change: func(r *terminalJobTestReader, _ *AgentWaitObligation, _ *string) {
			r.output.ExitCode = nil
		}, wantGet: true, wantRead: true, errText: "identity/status changed"},
		{name: "job_missing_exit", change: func(r *terminalJobTestReader, _ *AgentWaitObligation, _ *string) {
			r.job.ExitCode = nil
		}, wantGet: true, wantRead: true, errText: "identity/status changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader, row, owner := newTerminalJobTestReader(), terminalJobTestRow(), "parent"
			if tc.change != nil {
				tc.change(reader, &row, &owner)
			}
			var source TerminalJobReader = reader
			if tc.nilReader {
				source = nil
			}
			result, err := ReadTerminalJobResult(context.Background(), source, owner, row)
			require.Error(t, err)
			require.Nil(t, result)
			if tc.cause != nil {
				require.ErrorIs(t, err, tc.cause)
			} else {
				require.ErrorContains(t, err, tc.errText)
			}
			if tc.wantGet {
				require.Equal(t, []string{row.SubjectID}, reader.getCalls)
			} else {
				require.Empty(t, reader.getCalls, "invalid input must not reach the reader")
			}
			if tc.wantRead {
				require.Equal(t, []background.TaskOutputArgs{{JobID: reader.job.ID, Limit: TerminalJobOutputLimit + 1}}, reader.outputCalls)
			} else {
				require.Empty(t, reader.outputCalls, "failed scope checks must not read job output")
			}
		})
	}
}

func TestTerminalJobIncompleteOutputCannotSealReceipt(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(*terminalJobTestReader)
		reason    string
		truncated bool
	}{
		{name: "one_byte_over_16KB", change: func(r *terminalJobTestReader) {
			r.setOutput(strings.Repeat("x", TerminalJobOutputLimit+1))
		}, reason: "output exceeds inline result limit", truncated: true},
		{name: "reader_ignores_limit", change: func(r *terminalJobTestReader) {
			r.setOutput(strings.Repeat("x", TerminalJobOutputLimit*2))
		}, reason: "output exceeds inline result limit", truncated: true},
		{name: "lost_prefix", change: func(r *terminalJobTestReader) { r.output.NextOffset += 100 },
			reason: "output prefix is unavailable"},
		{name: "backward_cursor", change: func(r *terminalJobTestReader) { r.output.NextOffset-- },
			reason: "output prefix is unavailable"},
		{name: "invalid_UTF8", change: func(r *terminalJobTestReader) { r.setOutput(string([]byte{'a', 0xff, 'b'})) },
			reason: "output cannot be represented losslessly as UTF-8"},
		{name: "completed_without_exit", change: func(r *terminalJobTestReader) { r.setStatus(background.StatusCompleted, nil) },
			reason: "completed process has no exit code"},
		{name: "drain_missing_timestamp", change: func(r *terminalJobTestReader) { r.output.OutputDrain.DrainedAt = "" },
			reason: "terminal output drain is not settled"},
		{name: "drain_absorbing", change: func(r *terminalJobTestReader) { r.output.OutputDrain.Phase = outputdrain.PhaseAbsorbing },
			reason: "terminal output drain is not settled"},
		{name: "drain_draining", change: func(r *terminalJobTestReader) { r.output.OutputDrain.Phase = outputdrain.PhaseDraining },
			reason: "terminal output drain is not settled"},
		{name: "drain_unknown_phase", change: func(r *terminalJobTestReader) { r.output.OutputDrain.Phase = outputdrain.Phase("unknown") },
			reason: "terminal output drain is not settled"},
		{name: "fewer_output_bytes_than_drained", change: func(r *terminalJobTestReader) {
			r.output.OutputDrain.DrainedBytes++
			r.output.OutputDrain.AbsorbedBytes++
		}, reason: "output does not match the terminal drain byte boundary"},
		{name: "more_output_bytes_than_drained", change: func(r *terminalJobTestReader) {
			r.output.OutputDrain.DrainedBytes--
			r.output.OutputDrain.AbsorbedBytes--
		}, reason: "output does not match the terminal drain byte boundary"},
		{name: "absorbed_bytes_not_drained", change: func(r *terminalJobTestReader) { r.output.OutputDrain.AbsorbedBytes++ },
			reason: "output does not match the terminal drain byte boundary"},
		{name: "absorbed_bytes_below_drained", change: func(r *terminalJobTestReader) { r.output.OutputDrain.AbsorbedBytes-- },
			reason: "output does not match the terminal drain byte boundary"},
		{name: "epoch_with_zero_accounting_is_not_legacy", change: func(r *terminalJobTestReader) {
			r.output.OutputDrain.DrainedBytes, r.output.OutputDrain.AbsorbedBytes = 0, 0
		}, reason: "output does not match the terminal drain byte boundary"},
		{name: "empty_read_before_drain_boundary", change: func(r *terminalJobTestReader) {
			r.setOutput("")
			r.output.OutputDrain.DrainedBytes, r.output.OutputDrain.AbsorbedBytes = 1, 1
		}, reason: "output does not match the terminal drain byte boundary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := newTerminalJobTestReader()
			tc.change(reader)
			job, err := ReadTerminalJobResult(context.Background(), reader, "parent", terminalJobTestRow())
			require.NoError(t, err)
			require.NotNil(t, job)
			require.False(t, job.complete)
			require.Equal(t, tc.reason, job.IncompleteReason)
			require.Equal(t, tc.truncated, job.Truncated)
			require.Equal(t, reader.output.NextOffset, job.NextOffset, "retain the absolute byte cursor even when inline output is capped")
			wantOutput := reader.output.Output
			if tc.truncated {
				wantOutput = wantOutput[:TerminalJobOutputLimit]
			}
			require.Equal(t, wantOutput, job.Output)
			if tc.name == "completed_without_exit" {
				require.Equal(t, "unknown", jobResultStatus(*job))
			}
			for _, mixed := range []bool{false, true} {
				result, _ := buildTerminalJobTestWait(t, reader, mixed)
				require.Len(t, result.JobResults, 1)
				require.Equal(t, tc.reason, result.JobResults[0].IncompleteReason)
				require.Equal(t, 1, result.PendingCount)
				require.Equal(t, []string{terminalJobTestRow().ObligationID}, result.PendingIDs)
				require.False(t, result.ChildrenSettled)
				require.False(t, result.FinalizationRequired)
				require.Nil(t, result.MaterializedReceipt())
				require.Empty(t, result.MaterializedResultCohort())
				require.Contains(t, result.NextAction, "inspect")
			}
		})
	}
}

func TestTerminalJobNativeReceiptJobOnlyAndMixed(t *testing.T) {
	for _, cohort := range []struct {
		name       string
		mixed      bool
		agentCount int
	}{
		{name: "job_only"},
		{name: "mixed_batch_session_job", mixed: true, agentCount: 2},
	} {
		t.Run(cohort.name, func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				change     func(*terminalJobTestReader)
				wantStatus string
				live       bool
			}{
				{name: "exit_zero", wantStatus: "succeeded"},
				{name: "empty_exit_zero", change: func(r *terminalJobTestReader) { r.setOutput("") }, wantStatus: "succeeded"},
				{name: "nonzero_exit", change: func(r *terminalJobTestReader) {
					r.setStatus(background.StatusCompleted, terminalJobTestExit(7))
				}, wantStatus: "failed"},
				{name: "failed", change: func(r *terminalJobTestReader) { r.setStatus(background.StatusFailed, nil) }, wantStatus: "failed"},
				{name: "cancelled", change: func(r *terminalJobTestReader) { r.setStatus(background.StatusCancelled, nil) }, wantStatus: "canceled"},
				{name: "live", change: func(r *terminalJobTestReader) { r.setStatus(background.StatusRunning, nil) }, wantStatus: "running", live: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					reader := newTerminalJobTestReader()
					if tc.change != nil {
						tc.change(reader)
					}
					result, identity := buildTerminalJobTestWait(t, reader, cohort.mixed)
					require.Len(t, result.JobResults, 1)
					require.Len(t, result.Agents, cohort.agentCount, "jobs must not be disguised as child sessions")
					require.Equal(t, cohort.agentCount > 0, result.Agent != nil)
					require.NotNil(t, result.Synthesis)
					require.Len(t, result.Synthesis.Children, cohort.agentCount)
					require.Len(t, result.Synthesis.Jobs, 1)
					require.Equal(t, tc.wantStatus, result.Synthesis.Jobs[0].Status)
					require.Equal(t, reader.job.ID, result.Synthesis.Jobs[0].JobID)
					require.Equal(t, reader.job.ExitCode, result.Synthesis.Jobs[0].ExitCode)
					require.Equal(t, cohort.agentCount+1, result.Synthesis.TaskCount)
					require.Equal(t, !tc.live, result.ChildrenSettled)
					require.False(t, result.FinalizationRequired, "consumption is not parent-task success")
					if tc.live {
						require.Equal(t, cohort.agentCount, result.ReadyCount)
						require.Equal(t, 1, result.PendingCount)
						require.Nil(t, result.MaterializedReceipt())
						require.Empty(t, result.MaterializedResultCohort())
						require.Contains(t, result.NextAction, "inspect")
						return
					}
					require.Equal(t, cohort.agentCount+1, result.ReadyCount)
					require.Zero(t, result.PendingCount)
					require.Empty(t, result.PendingIDs)
					require.Contains(t, result.ReadyIDs, terminalJobTestRow().ObligationID)
					require.Equal(t, ContinueParentWorkNextAction, result.NextAction)
					receipt := result.MaterializedReceipt()
					require.NotNil(t, receipt, "a complete failure/cancellation is still a consumed result")
					require.Equal(t, identity, receipt.Settlement())
					require.ElementsMatch(t, identity.ObligationIDs, result.MaterializedResultCohort())
					completed := cohort.agentCount
					if tc.wantStatus == "succeeded" {
						completed++
					}
					require.Equal(t, completed, result.Synthesis.CompletedCount)
					require.Equal(t, tc.wantStatus == "failed", result.Synthesis.FailedCount == 1)
					require.Equal(t, tc.wantStatus == "canceled", result.Synthesis.CanceledCount == 1)
					if tc.name == "nonzero_exit" {
						require.Contains(t, result.Synthesis.Jobs[0].Error, "process exit code 7")
					}
				})
			}
		})
	}
}

func TestTerminalJobJSONCannotForgeNativeEvidence(t *testing.T) {
	result, identity := buildTerminalJobTestWait(t, newTerminalJobTestReader(), true)
	require.NotNil(t, result.MaterializedReceipt())
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), `"complete"`)
	require.NotContains(t, string(encoded), `"receipt"`)
	var wire map[string]interface{}
	require.NoError(t, json.Unmarshal(encoded, &wire))
	wire["receipt"], wire["materialized_cohort"] = identity, identity.ObligationIDs
	wire["job_results"].([]interface{})[0].(map[string]interface{})["complete"] = true
	forged, err := json.Marshal(wire)
	require.NoError(t, err)
	var decoded AgentWaitResult
	require.NoError(t, json.Unmarshal(forged, &decoded))
	require.True(t, decoded.ChildrenSettled, "wire lifecycle flags alone are not native evidence")
	require.Nil(t, decoded.MaterializedReceipt())
	require.Empty(t, decoded.MaterializedResultCohort())
	require.False(t, decoded.JobResults[0].complete)
	ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
	rebuilt, err := BuildTerminalAgentWaitResult(ctx, &decoded, decoded.Obligations, nil, terminalJobTestAgentReader,
		func(context.Context, AgentWaitObligation) (*AgentWaitJobResult, error) {
			return &decoded.JobResults[0], nil
		})
	require.NoError(t, err)
	require.False(t, rebuilt.ChildrenSettled)
	require.Equal(t, 1, rebuilt.PendingCount)
	require.Nil(t, rebuilt.MaterializedReceipt(), "even a trusted identity cannot upgrade decoded job bodies")
}

func TestTerminalJobReceiptRejectsTamperedJobBodies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*AgentWaitResult)
	}{
		{name: "output", change: func(r *AgentWaitResult) { r.JobResults[0].Output = "replacement" }},
		{name: "status", change: func(r *AgentWaitResult) { r.JobResults[0].Status = "failed" }},
		{name: "exit_value", change: func(r *AgentWaitResult) { *r.JobResults[0].ExitCode = 7 }},
		{name: "exit_pointer", change: func(r *AgentWaitResult) { r.JobResults[0].ExitCode = terminalJobTestExit(7) }},
		{name: "missing_exit", change: func(r *AgentWaitResult) { r.JobResults[0].ExitCode = nil }},
		{name: "job_id", change: func(r *AgentWaitResult) { r.JobResults[0].JobID = "other" }},
		{name: "cursor", change: func(r *AgentWaitResult) { r.JobResults[0].NextOffset++ }},
		{name: "truncated", change: func(r *AgentWaitResult) { r.JobResults[0].Truncated = true }},
		{name: "incomplete", change: func(r *AgentWaitResult) { r.JobResults[0].IncompleteReason = "missing bytes" }},
		{name: "removed", change: func(r *AgentWaitResult) { r.JobResults = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, _ := buildTerminalJobTestWait(t, newTerminalJobTestReader(), true)
			require.NotNil(t, result.MaterializedReceipt())
			tc.change(result)
			require.Nil(t, result.MaterializedReceipt())
			require.Nil(t, AttachSynthesisPacket(result).MaterializedReceipt(), "reporting-only synthesis cannot reseal a changed body")
			aliased := aliasAgentWaitResult(result, loadHandleAliasRegistry(nil))
			require.Nil(t, aliased.MaterializedReceipt(), "trusted handle projection must not launder tampered jobs")
		})
	}
}

func TestTerminalJobAliasDeepClonesJobExitEvidence(t *testing.T) {
	for _, projection := range []string{"nil_aliases", "mapped_aliases"} {
		t.Run(projection, func(t *testing.T) {
			for _, direction := range []string{"change_source", "change_alias"} {
				t.Run(direction, func(t *testing.T) {
					result, identity := buildTerminalJobTestWait(t, newTerminalJobTestReader(), true)
					var aliases *handleAliasRegistry
					if projection == "mapped_aliases" {
						aliases = loadHandleAliasRegistry(nil)
						for _, agent := range result.Agents {
							alias := "session_ref_" + agent.SessionID
							aliases.Sessions.ActualToAlias[agent.SessionID] = alias
							aliases.Sessions.AliasToActual[alias] = agent.SessionID
						}
					}
					aliased := aliasAgentWaitResult(result, aliases)
					require.NotSame(t, result, aliased)
					require.NotSame(t, &result.JobResults[0], &aliased.JobResults[0])
					require.NotSame(t, result.JobResults[0].ExitCode, aliased.JobResults[0].ExitCode)
					require.NotSame(t, result.JobResults[0].ExitCode, aliased.Synthesis.Jobs[0].ExitCode)
					require.Equal(t, result.JobResults, aliased.JobResults)
					require.NotNil(t, aliased.MaterializedReceipt())
					require.Equal(t, identity, aliased.MaterializedReceipt().Settlement())
					require.NotNil(t, result.MaterializedReceipt())
					if aliases != nil {
						require.NotEqual(t, result.Agent.SessionID, aliased.Agent.SessionID)
						require.Equal(t, result.Agent.Output, aliased.Agent.Output)
					}
					changed, unchanged := aliased, result
					if direction == "change_source" {
						changed, unchanged = result, aliased
					}
					changed.JobResults[0].Output = "changed"
					*changed.JobResults[0].ExitCode = 9
					require.Equal(t, "complete job output\n", unchanged.JobResults[0].Output)
					require.Zero(t, *unchanged.JobResults[0].ExitCode)
					require.Zero(t, *unchanged.Synthesis.Jobs[0].ExitCode)
					require.NotNil(t, unchanged.MaterializedReceipt(), "mutating one projection must not invalidate the other")
					require.Nil(t, changed.MaterializedReceipt())
					settlement := unchanged.MaterializedReceipt().Settlement()
					settlement.ObligationIDs[0] = "changed"
					require.Equal(t, identity, unchanged.MaterializedReceipt().Settlement())
				})
			}
		})
	}
}
