package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/output"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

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
				require.Contains(t, builder.history[1].Content, "other report")
				require.NotContains(t, builder.history[1].Content, "full output")
			default:
				require.Contains(t, builder.history[1].Content, "full output")
			}
		})
	}
}
