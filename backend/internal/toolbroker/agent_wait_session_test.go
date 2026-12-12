package toolbroker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
	"github.com/wwsheng009/ai-agent-runtime/internal/supervision"
)

type terminalSessionResolver func(context.Context, string) (subagentbatch.ExecutionRecord, bool, error)

func (f terminalSessionResolver) AgentSessionExecution(ctx context.Context, id string) (subagentbatch.ExecutionRecord, bool, error) {
	return f(ctx, id)
}

type terminalSessionRuns struct {
	supervision.ExecutionRunStore
	rows []supervision.ExecutionRun
	err  error
}

func (r terminalSessionRuns) ListExecutionRunsBySession(context.Context, string, int) ([]supervision.ExecutionRun, error) {
	return r.rows, r.err
}

func TestTerminalSessionFencesIdleAndReady(t *testing.T) {
	for _, mode := range []string{"stable", "ready", "failed", "no_version", "wrong_kind", "wrong_execution", "no_lifecycle", "disappears", "new_version", "new_time", "new_ref", "running_marker", "run_newer", "run_active", "run_unknown", "task_active", "task_unknown", "runtime_active", "execution_unknown", "approval", "question", "pending_tool", "tool_id", "tool_name", "queued", "current_turn", "empty_legacy_queued"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Unix(200, 0).UTC()
			record := subagentbatch.ExecutionRecord{ExecutionID: "child", Kind: subagentbatch.ExecutionKindAgentSession,
				Status: subagentbatch.ExecutionSucceeded, Version: 9, LastProgressAt: now}
			snapshot := AgentStatusResult{ID: "child", SessionID: "child", Exists: true, Status: "idle", ExecutionStatus: "pending", Output: "actual child report"}
			runs := terminalSessionRuns{}
			switch mode {
			case "ready":
				snapshot.CurrentTaskStatus = "ready"
			case "failed":
				record.Status = subagentbatch.ExecutionFailed
			case "no_version":
				record.Version = 0
				snapshot.ExecutionStatus = ""
			case "wrong_kind":
				record.Kind = subagentbatch.ExecutionKindBatch
			case "wrong_execution":
				record.ExecutionID = "another-child"
			case "running_marker":
				record.Status = subagentbatch.ExecutionRunning
			case "run_newer", "run_active", "run_unknown":
				run := supervision.ExecutionRun{RunID: "new-run", Status: "succeeded", StartedAt: now.Add(-time.Second)}
				if mode == "run_newer" {
					run.StartedAt = now.Add(time.Second)
				}
				if mode == "run_active" {
					run.Status = "running"
				}
				if mode == "run_unknown" {
					run.Status = "unknown"
				}
				runs.rows = []supervision.ExecutionRun{run}
			case "task_active":
				snapshot.CurrentTaskStatus = "running"
			case "task_unknown":
				snapshot.CurrentTaskStatus = "mystery"
			case "runtime_active":
				snapshot.Status = "running"
			case "execution_unknown":
				snapshot.ExecutionStatus = "unknown"
			case "approval":
				snapshot.PendingApproval = true
			case "question":
				snapshot.PendingQuestion = true
			case "pending_tool":
				snapshot.PendingTool = true
			case "tool_id":
				snapshot.PendingToolCallID = "call"
			case "tool_name":
				snapshot.PendingToolName = "shell"
			case "queued":
				snapshot.Queued = true
			case "current_turn":
				snapshot.CurrentTurnID = "another-turn"
			case "empty_legacy_queued":
				snapshot.ExecutionStatus = ""
				snapshot.Queued = true
			}
			reads := 0
			resolver := terminalSessionResolver(func(context.Context, string) (subagentbatch.ExecutionRecord, bool, error) {
				reads++
				after := record
				if reads > 1 {
					switch mode {
					case "disappears":
						return after, false, nil
					case "new_version":
						after.Version++
					case "new_time":
						after.LastProgressAt = now.Add(time.Second)
					case "new_ref":
						after.ResultRef = "another-completion"
					}
				}
				return after, mode != "no_lifecycle", nil
			})
			result, err := LoadTerminalAgentSessionResult(context.Background(), "child", resolver, runs,
				func(context.Context, string) (*AgentStatusResult, error) { copy := snapshot; return &copy, nil })
			require.NoError(t, err)
			require.Equal(t, snapshot.Output, result.Output, "projection must not manufacture a report")
			terminal := mode == "stable" || mode == "ready" || mode == "failed"
			require.Equal(t, terminal, synthesisStatusClass(agentResultStatus(*result)) != "pending")
			if terminal {
				require.Equal(t, string(record.Status), result.ExecutionStatus)
			}
			identity := receiptTestSettlement()
			identity.ObligationIDs = []string{"agent_session:child"}
			ctx := WithAgentWaitSettlementSource(context.Background(), func(context.Context) *AgentWaitSettlement { return &identity })
			wait, err := BuildTerminalAgentWaitResult(ctx, nil, []AgentWaitObligation{{ObligationID: identity.ObligationIDs[0], SubjectID: "child", SubjectKind: "agent_session", Terminal: true}}, nil,
				func(context.Context, AgentWaitObligation) ([]AgentStatusResult, error) {
					return []AgentStatusResult{*result}, nil
				})
			require.NoError(t, err)
			require.Equal(t, terminal, wait.MaterializedReceipt() != nil)
		})
	}
}

func TestTerminalSessionReadFailuresCannotRetireChild(t *testing.T) {
	for _, mode := range []string{"before", "body", "run", "after", "completion", "wrong_body_id"} {
		t.Run(mode, func(t *testing.T) {
			failure := errors.New("read failed")
			reads := 0
			resolver := terminalSessionResolver(func(context.Context, string) (subagentbatch.ExecutionRecord, bool, error) {
				reads++
				if (reads == 1 && mode == "before") || (reads == 2 && mode == "after") {
					return subagentbatch.ExecutionRecord{}, false, failure
				}
				return subagentbatch.ExecutionRecord{ExecutionID: "child", Kind: subagentbatch.ExecutionKindAgentSession, Status: subagentbatch.ExecutionSucceeded, Version: 2}, true, nil
			})
			runs := terminalSessionRuns{}
			if mode == "run" {
				runs.err = failure
			}
			_, err := LoadTerminalAgentSessionResult(context.Background(), "child", resolver, runs,
				func(context.Context, string) (*AgentStatusResult, error) {
					if mode == "body" {
						return nil, failure
					}
					id := "child"
					if mode == "wrong_body_id" {
						id = "different"
					}
					return &AgentStatusResult{ID: id, SessionID: id, Exists: true, Status: "idle", ExecutionStatus: "pending"}, nil
				}, func(context.Context, subagentbatch.ExecutionRecord) (string, error) {
					if mode == "completion" {
						return "", failure
					}
					return "", nil
				})
			require.Error(t, err)
		})
	}
}
