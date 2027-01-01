package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func jobTranscriptView(report agentmailbox.Message, history, prompt []types.Message) agentcoord.JobView {
	return jobViewFromReceipt(report, historyguard.JobOutputReceipt{}, history, prompt)
}

func TestJobReceiptsUseSameIdentityForHistoryAndLiveEvents(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		meta         map[string]any
	}{
		{"shell", "running", map[string]any{"job_status": "running", "promoted": true}},
		{"job_start", "pending", map[string]any{"status": "pending"}},
		{"job_input", "completed", map[string]any{"status": "completed", "job_exit_code": 2}},
		{"job_output", "completed", map[string]any{"status": "completed", "job_exit_code": 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.meta["job_id"], tc.meta["job_alias"] = "job_real", "job_ref_1"
			result := toolExecutionResult{
				Call: types.ToolCall{ID: "call", Name: tc.name}, Metadata: tc.meta,
				Envelope: &output.Envelope{ToolName: tc.name}, Output: "receipt",
			}
			payload := toolCompletedEventPayload(result, 1, "", nil)
			history := toolResultsToPayloads([]toolExecutionResult{result}, "")[0].Metadata
			require.Equal(t, "job_real", history["job_id"])
			require.Equal(t, history["job_id"], payload["job_id"])
			require.Equal(t, tc.status, payload["job_status"])
			for _, key := range []string{"promoted", "job_exit_code"} {
				require.Equal(t, tc.meta[key], history[key])
				require.Equal(t, tc.meta[key], payload[key])
			}
		})
	}
}

func TestMailboxJobOutputEvictionInsideRune(t *testing.T) {
	report := agentmailbox.Message{
		TaskID: "job_1", Kind: agentmailbox.KindTerminal, Status: agentmailbox.StatusCompleted,
		ResultRef: "background_job:job_1",
	}
	// A memory-only job retained the last two bytes of 中 followed by "ok".
	// The bytes before "ok" cannot be recovered by retrying offset zero.
	exit := 0
	page := background.TaskOutputResult{
		JobID: report.TaskID, Status: "completed", ExitCode: &exit,
		Output: "中ok"[1:], OutputBaseOffset: 1, NextOffset: 5, TotalOutputBytes: 5,
	}
	body, err := page.FitOutputPage(0, 1024)
	require.NoError(t, err)
	require.Equal(t, "ok", page.Output)
	msg := types.Message{Role: "tool", ToolCallID: "read", Content: string(body),
		Metadata: types.Metadata{"job_output_id": report.TaskID, "job_output_start": 0}}
	history := []types.Message{msg}
	require.True(t, jobTranscriptView(report, history, history).Delivered)
	msg.Metadata["job_output_start"] = 4
	require.False(t, jobTranscriptView(report, history, history).Delivered)
}

func TestMailboxPromotedShellAndOutputPagesCoverOneContiguousResult(t *testing.T) {
	report := agentmailbox.Message{
		TaskID: "job_1", Kind: agentmailbox.KindTerminal, Status: agentmailbox.StatusCompleted,
		ResultRef: "background_job:job_1", ResultBody: "first\nsecond\nlast",
	}
	start := types.Message{
		Role: "tool", ToolCallID: "shell", Content: "first\n",
		Metadata: types.Metadata{"job_id": report.TaskID, "next_offset": 6, "promoted": true},
	}
	page := func(id string, offset int, text string) types.Message {
		call := types.ToolCall{ID: id, Name: "job_output", Args: map[string]any{"offset": offset}}
		exit := 0
		outputPage := background.TaskOutputResult{
			JobID: "job_ref_1", Status: "completed", Output: text, ExitCode: &exit,
			NextOffset: int64(offset + len(text)), TotalOutputBytes: int64(len(report.ResultBody)),
		}
		payload := toolResultsToPayloads([]toolExecutionResult{{
			Call: call, Output: outputPage, Metadata: map[string]any{"job_id": report.TaskID},
			Envelope: &output.Envelope{ToolName: call.Name},
		}}, "")[0]
		return types.Message{Role: "tool", ToolCallID: id, Content: payload.Content, Metadata: payload.Metadata}
	}
	middle, end := page("middle", 6, "second\n"), page("end", 13, "last")
	history := []types.Message{start, middle, end}
	gap := jobTranscriptView(report, history, []types.Message{start, end})
	require.False(t, gap.Delivered)
	require.Equal(t, int64(6), gap.Offset)
	partial := jobTranscriptView(report, history, history[:2])
	require.False(t, partial.Delivered)
	require.Equal(t, int64(13), partial.Offset)
	complete := jobTranscriptView(report, history, history)
	require.Equal(t, "job_ref_1", complete.Handle)
	require.True(t, complete.Delivered)
	final := []types.Message{start, page("tail", 6, "second\nlast")}
	require.True(t, jobTranscriptView(report, final, final).Delivered)
	all := []types.Message{page("all", 0, report.ResultBody)}
	require.True(t, jobTranscriptView(report, all, all).Delivered)
	empty := []types.Message{start, middle, page("eof", len(report.ResultBody), "")}
	require.False(t, jobTranscriptView(report, empty, empty).Delivered)

	// An interactive exchange can supply all bytes, but only job_output
	// confirms the settled exit. A hidden exchange alone proves nothing.
	call := types.ToolCall{ID: "input", Name: "job_input"}
	payload := toolResultsToPayloads([]toolExecutionResult{{
		Call: call, Envelope: &output.Envelope{ToolName: call.Name},
		Metadata: map[string]any{"job_id": report.TaskID, "status": "completed"},
		Output: map[string]any{
			"job_id": "job_ref_1", "status": "completed", "exit_code": 0,
			"output": report.ResultBody, "next_offset": len(report.ResultBody), "total_output_bytes": len(report.ResultBody),
		},
	}}, "")[0]
	input := types.Message{Role: "tool", ToolCallID: call.ID, Content: payload.Content, Metadata: payload.Metadata}
	interactive := []types.Message{input, empty[2]}
	exchange := jobTranscriptView(report, interactive[:1], interactive[:1])
	require.EqualValues(t, len(report.ResultBody), exchange.Offset)
	require.False(t, exchange.Delivered)
	require.False(t, jobTranscriptView(report, interactive, interactive[1:]).Delivered)
	require.True(t, jobTranscriptView(report, interactive, interactive).Delivered)

	t.Run("confirmed_exchange_then_empty_eof_across_compactions", func(t *testing.T) {
		loop := &ReActLoop{turnID: "turn-1", requestProgress: historyguard.RequestProgress{SessionID: "parent"}}
		commitAndCompact := func(msg types.Message) historyguard.JobOutputReceipt {
			msg.Metadata.Set(types.MetadataKeyTurnID, loop.turnID)
			sent := []types.Message{msg}
			binding := loop.requestProgress.BindRequest("p", "m", sent)
			binding.JobOutputs = loop.bindJobOutputs(sent, sent)
			loop.requestProgress = loop.requestProgress.CommitRequest(binding).Compacted(nil)
			return loop.requestProgress.JobOutputs.Jobs[report.TaskID]
		}
		prefix := commitAndCompact(input)
		require.EqualValues(t, len(report.ResultBody), prefix.Offset)
		require.Empty(t, prefix.TerminalStatus)
		require.Nil(t, prefix.ExitCode)
		require.False(t, jobViewFromReceipt(report, prefix, nil, nil).Delivered)

		// EOF adds no bytes, but its zero exit must upgrade the saved cursor.
		terminal := commitAndCompact(interactive[1])
		require.Equal(t, prefix.Offset, terminal.Offset)
		require.Equal(t, new(0), terminal.ExitCode)
		require.True(t, jobViewFromReceipt(report, terminal, nil, nil).Delivered)
	})
}

func TestInjectMailboxJobOutputDelivery(t *testing.T) {
	for _, scenario := range []string{"full", "partial", "repeated_prefix", "other_job", "running", "compacted", "mixed", "commit_error"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			store := agentmailbox.NewMemoryStore()
			coordinator := agentcoord.NewParentCoordinator(store)
			exit := 0
			finished := time.Now().UTC()
			report, ok, err := agentmailboxadapter.BackgroundJobReport(background.Job{
				ID: "job_1", SessionID: "parent", Status: background.StatusCompleted, FinishedAt: &finished, ExitCode: &exit,
				Metadata: map[string]interface{}{background.JobMetadataParentTurnID: "turn-1"},
			}, "full output")
			require.NoError(t, err)
			require.True(t, ok)
			if scenario == "mixed" {
				_, _, err = store.Append(ctx, agentmailbox.Message{
					MessageID: "child-report", ParentSessionID: "parent", TaskID: "child-1", Kind: agentmailbox.KindTerminal,
					Status: agentmailbox.StatusCompleted, Summary: "other report", CreatedAt: finished,
				})
				require.NoError(t, err)
			}
			stored, _, err := store.Append(ctx, report)
			require.NoError(t, err)
			call := types.ToolCall{ID: "call-1", Name: "job_output"}
			result := background.TaskOutputResult{JobID: "job_ref_1", Status: "completed", Output: "full output\n", ExitCode: &exit}
			jobID := "job_1"
			switch scenario {
			case "partial":
				result.Output = "full"
			case "repeated_prefix":
				result.NextOffset = int64(len(result.Output))
				result.TotalOutputBytes = 2 * result.NextOffset
			case "other_job":
				jobID = "job_2"
			case "running":
				result.Status = "running"
			}
			payloads := toolResultsToPayloads([]toolExecutionResult{{
				Call: call, Output: result, Metadata: map[string]interface{}{"job_id": jobID}, Envelope: &output.Envelope{ToolName: call.Name},
			}}, "")
			builder := NewMessageBuilder(nil)
			builder.AppendToolResults([]types.ToolCall{call}, payloads)
			prompt := NewMessageBuilder(builder.Messages())
			if scenario == "compacted" {
				prompt = NewMessageBuilder(nil)
			}
			commits := 0
			loop := &ReActLoop{agent: &Agent{parentCoordinator: coordinator}, turnID: "turn-1",
				config: &LoopReActConfig{PassiveMailbox: true, CommitDurableTranscript: func(context.Context, []types.Message) error {
					commits++
					if scenario == "commit_error" {
						return errors.New("commit failed")
					}
					return nil
				}},
			}
			seq, err := loop.injectMailbox(ctx, "parent", nil, builder, prompt, nil)
			require.Equal(t, 1, commits)
			cursor, cursorErr := coordinator.Cursor(ctx, "parent")
			require.NoError(t, cursorErr)
			require.Zero(t, cursor)
			if scenario == "commit_error" {
				require.ErrorContains(t, err, "commit failed")
				require.Zero(t, seq)
				return
			}
			require.NoError(t, err)
			require.Equal(t, stored.Seq, seq)
			switch scenario {
			case "full":
				require.Len(t, builder.Messages(), 1)
			case "mixed":
				require.Len(t, builder.history, 2)
				require.Contains(t, builder.history[1].Content, "other report")
				require.NotContains(t, builder.history[1].Content, "full output")
			default:
				state := builder.history[1]
				require.Equal(t, "developer", state.Role)
				require.Empty(t, types.ConversationRole(state))
				require.Equal(t, types.InstructionSourceBackgroundJob, types.InstructionSourceOf(state))
				require.NotContains(t, state.Content, "full output")
				require.NotContains(t, state.Content, "[Child mailbox]")
				require.Contains(t, state.Content, "status=completed")
				switch scenario {
				case "repeated_prefix":
					require.Contains(t, state.Content, "job_output job_id=job_ref_1 offset=12")
				case "other_job", "compacted":
					require.Contains(t, state.Content, "job_output job_id=job_1 offset=0")
				default:
					require.Contains(t, state.Content, "job_output job_id=job_ref_1 offset=0")
				}
			}
		})
	}
}

func TestMailboxJobBindOnlyVisibleContiguousReceipts(t *testing.T) {
	loop := &ReActLoop{turnID: "turn", requestProgress: historyguard.RequestProgress{SessionID: "parent"}}
	report := agentmailbox.Message{ParentSessionID: "parent", OriginTurnID: "turn", TaskID: "job_real",
		Kind: agentmailbox.KindTerminal, Status: agentmailbox.StatusCompleted, ResultRef: "background_job:job_real"}
	page := func(start int, text, status string, exit *int) types.Message {
		body, err := json.Marshal(background.TaskOutputResult{JobID: "job_ref_1", Status: status, Output: text,
			ExitCode: exit, NextOffset: int64(start + len(text)), TotalOutputBytes: 6})
		require.NoError(t, err)
		return types.Message{Role: "tool", ToolCallID: "read", Content: string(body), Metadata: types.Metadata{
			types.MetadataKeyTurnID: "turn", "job_output_id": report.TaskID, "job_output_start": start,
		}}
	}
	bind := func(msg, visible types.Message) historyguard.JobOutputReceipt {
		delta := loop.bindJobOutputs([]types.Message{msg}, []types.Message{visible})
		require.NotContains(t, delta.Jobs, "job_ref_1")
		return delta.Jobs[report.TaskID]
	}
	full := page(0, "abcdef", "completed", new(7))
	other := full
	other.ToolCallID = "other"
	require.Empty(t, bind(full, other))
	truncated := full
	truncated.Content = full.Content[:len(full.Content)-1]
	require.Empty(t, bind(full, truncated))
	gap := page(3, "def", "completed", new(7))
	require.Empty(t, bind(gap, gap))
	for _, msg := range []types.Message{page(0, "abcdef", "completed", nil), page(0, "abcdef", "running", new(0))} {
		receipt := bind(msg, msg)
		require.EqualValues(t, 6, receipt.Offset)
		require.False(t, jobViewFromReceipt(report, receipt, nil, nil).Delivered)
	}
	first := page(0, "abc", "completed", new(7))
	receipt := bind(first, first)
	require.Empty(t, receipt.TerminalStatus)
	require.True(t, jobViewFromReceipt(report, receipt, []types.Message{gap}, []types.Message{gap}).Delivered)
	withAdvisory := full
	withAdvisory.Content += "\n\nadvisory"
	confirmed := bind(full, withAdvisory)
	require.True(t, jobViewFromReceipt(report, confirmed, nil, nil).Delivered)
	report.Status = agentmailbox.StatusFailed
	require.False(t, jobViewFromReceipt(report, confirmed, nil, nil).Delivered)
}
