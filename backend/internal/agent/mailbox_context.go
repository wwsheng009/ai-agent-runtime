package agent

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailboxadapter"
	"github.com/wwsheng009/ai-agent-runtime/internal/background"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func (loop *ReActLoop) injectMailbox(ctx context.Context, sessionID string, identity *BuilderIdentity, builder, prompt *MessageBuilder, persist func([]types.Message) error) (int64, error) {
	coordinator := loop.agent.ParentCoordinator()
	if !loop.config.PassiveMailbox || coordinator == nil || loop.turnID == "" {
		return 0, nil
	}
	// The durable cursor is the authoritative acknowledgement boundary. A
	// pending deferred ack may be ahead of it (subagent_wait delivered a page
	// whose transcript commit has not landed yet), so only ever skip the
	// maximum of the two. Using pendingMailboxAckSeq alone restarted at zero
	// on the next turn and re-injected already acknowledged reports.
	afterSeq, err := coordinator.Cursor(ctx, sessionID)
	if err != nil {
		return 0, err
	}
	if pending := loop.pendingMailboxAckSeq(sessionID); pending > afterSeq {
		afterSeq = pending
	}
	// A request may fail after checkpointing a page, and more reports may
	// arrive before retry. Resume after the visible checkpoint, not the end
	// of the new page. Still require a commit and a successful model reply.
	var seq int64
	for i := len(prompt.history) - 1; i >= 0; i-- {
		m := prompt.history[i]
		if types.InstructionSourceOf(m) != types.InstructionSourceBackgroundJob && m.Metadata.GetString(MetaSystemReminderKind, "") != "child_mailbox" {
			continue
		}
		checkpoint := int64FromMetadata(m.Metadata["mailbox_seq"])
		if checkpoint == 0 {
			continue
		}
		if checkpoint > afterSeq {
			seq = checkpoint
		}
		break
	}
	rows, err := coordinator.UnreadDeliveries(ctx, sessionID, max(afterSeq, seq), loop.mailboxJobView(ctx, builder, prompt))
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		seq = row.Seq
		if row.Body == "" {
			continue
		}
		var message *types.Message
		if job := row.Job; job != nil {
			message = newJobInstruction(row.Body)
			message.Metadata.Set("job_id", job.TaskID)
			message.Metadata.Set("job_status", string(job.Status))
			if job.ErrorClass != "" {
				message.Metadata.Set("error_class", job.ErrorClass)
			}
		} else {
			message = NewSystemReminderMessage(SystemReminder{Kind: "child_mailbox", Body: row.Body, Durable: true})
			message.Metadata.Set(types.MetaMailboxAppendOnly, true)
		}
		message.Metadata.Set("mailbox_seq", strconv.FormatInt(seq, 10))
		identity.GrantMessage(message)
		builder.Add(*message)
		prompt.Add(*message)
	}
	if seq == 0 {
		return 0, nil
	}
	if committed, err := loop.persistHistoryForMailboxAck(ctx, builder, persist); err != nil || !committed {
		return 0, err
	}
	return seq, nil
}

func newJobInstruction(body string) *types.Message {
	message := types.NewDeveloperMessage(body)
	message.Metadata.Set(types.MetaInstructionScope, types.InstructionScopeTurn)
	message.Metadata.Set(types.MetaInstructionSource, types.InstructionSourceBackgroundJob)
	return message
}

func (loop *ReActLoop) mailboxJobView(ctx context.Context, builder, prompt *MessageBuilder) func(agentmailbox.Message) agentcoord.JobView {
	return func(report agentmailbox.Message) agentcoord.JobView {
		view := jobTranscriptView(report, builder.history, prompt.history)
		view.Unavailable = loop.disableToolsRequested() || (toolSurfaceKnown(ctx) && !toolAdvertisedInTurn(ctx, toolbroker.ToolJobOutput))
		return view
	}
}

func (result toolExecutionResult) withJobOutputReceipt(metadata types.Metadata) types.Metadata {
	if result.Error != "" {
		return metadata
	}
	switch result.Call.Name {
	case toolbroker.ToolJobInput:
		if result.Metadata["status"] == nil {
			return metadata // e.g. NOT_INTERACTIVE, not a read receipt
		}
	case toolbroker.ToolJobStart, toolbroker.ToolJobOutput, "shell", "bash":
	default:
		return metadata
	}
	jobID, _ := result.Metadata["job_id"].(string)
	if jobID == "" {
		return metadata
	}
	if metadata == nil {
		metadata = types.NewMetadata()
	}
	metadata["job_id"] = jobID
	for _, key := range []string{"job_alias", "job_status", "job_exit_code", "promoted", "job_output_offset", "next_offset", "status"} {
		if value, ok := result.Metadata[key]; ok {
			metadata[key] = value
		}
	}
	if result.Call.Name == toolbroker.ToolJobOutput {
		metadata["job_output_id"] = jobID
		metadata["job_output_start"] = int64FromMetadata(result.Call.Args["offset"])
	} else if result.Call.Name == toolbroker.ToolJobInput {
		metadata["job_input_id"] = jobID
		metadata["job_output_start"] = int64FromMetadata(result.Metadata["job_output_start"])
	}
	return metadata
}

// Job IDs are session scoped. A completion may race a page read or arrive
// after a turn boundary. Only count receipts still visible in the prompt.
func jobTranscriptView(report agentmailbox.Message, history, prompt []types.Message) agentcoord.JobView {
	var view agentcoord.JobView
	for _, message := range history {
		md := message.Metadata
		if message.Role != "tool" || message.ToolCallID == "" ||
			md.GetString("job_output_id", md.GetString("job_id", "")) != report.TaskID {
			continue
		}
		if alias := md.GetString("job_alias", ""); alias != "" {
			view.Handle = alias
		}
		if !visibleJobReceipt(message, prompt) {
			continue
		}
		if md.GetBool("promoted", false) {
			cursor := md["job_output_offset"]
			if cursor == nil {
				cursor = md["next_offset"]
			}
			view.Offset = max(view.Offset, int64FromMetadata(cursor))
			continue
		}
		isOutput := md.GetString("job_output_id", "") != ""
		if !isOutput && md.GetString("job_input_id", "") != report.TaskID {
			continue
		}
		var output background.TaskOutputResult
		if json.Unmarshal([]byte(message.Content), &output) != nil || output.JobID == "" {
			continue
		}
		view.Handle = output.JobID
		// A random seek must not acknowledge a gap. The retained base,
		// unlike the requested offset, can advance past evicted bytes.
		start := output.NextOffset - int64(len(output.Output))
		if start > max(view.Offset, output.OutputBaseOffset) || int64FromMetadata(md["job_output_start"]) > max(view.Offset, output.OutputBaseOffset) {
			continue
		}
		view.Offset = max(view.Offset, output.NextOffset)
		// An exchange covers bytes, not the terminal drain. Only a final
		// job_output snapshot can confirm both the exit and the last byte.
		if isOutput && agentmailboxadapter.JobOutputCoversReport(output, report) {
			view.Delivered = true
			break
		}
	}
	return view
}

func visibleJobReceipt(message types.Message, prompt []types.Message) bool {
	for _, visible := range prompt {
		if visible.Role == "tool" && visible.ToolCallID == message.ToolCallID && strings.HasPrefix(visible.Content, message.Content) {
			return true
		}
	}
	return false
}

// pendingMailboxAckSeq is the highest mailbox sequence already delivered to
// the parent through a deferred-ack tool result. It is not an acknowledgement;
// it only prevents a second prompt injection of the same page.
func (loop *ReActLoop) pendingMailboxAckSeq(sessionID string) int64 {
	if loop == nil {
		return 0
	}
	sessionID = strings.TrimSpace(sessionID)
	var highest int64
	for _, ack := range loop.pendingMailboxAcks {
		ackSessionID := strings.TrimSpace(ack.sessionID)
		if ackSessionID != "" && !strings.EqualFold(ackSessionID, sessionID) {
			continue
		}
		if ack.seq > highest {
			highest = ack.seq
		}
	}
	return highest
}
