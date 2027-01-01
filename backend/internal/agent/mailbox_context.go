package agent

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcoord"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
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
	rows, err := coordinator.UnreadDeliveries(ctx, sessionID, max(afterSeq, seq), loop.mailboxJobView(ctx, builder.history, prompt.history))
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

// Both builders just appended the same normalized calls and one result per
// call, followed by optional attachments. Share identities, not content:
// only the prompt may have trailing advisories. Compaction must start at
// the assistant, even if the requested read is the last parallel result.
func jobRecoveryBatchID(recovery agentcoord.JobOutputRecovery, durable, prompt []types.Message) string {
	batch := durable[:1+len(durable[0].ToolCalls)]
	for _, result := range batch[1:] {
		if !recovery.Awaiting(result.Metadata.GetString("job_output_id", "")) {
			continue
		}
		for i, row := range batch {
			prompt[i].Metadata.Set(types.MetadataKeyMessageID, types.MessageID(row))
			prompt[i].Metadata.Set(types.MetadataKeyTurnID, types.TurnID(row))
		}
		return types.MessageID(batch[0])
	}
	return ""
}

// Check the final request against the prompt builder (not the durable copy
// without advisories). A projection can drop a call and its result together
// and still be pairable. Allow optional memory and appended context, but not
// a rewritten or truncated recovery.
func validateJobRecoveryTail(id string, prompt, sent []types.Message) error {
	if id == "" {
		return nil
	}
	i, err := historyguard.PendingTailStart(prompt, id)
	if err != nil {
		return fmt.Errorf("pending job recovery in prompt: %w", err)
	}
	j, err := historyguard.PendingTailStart(sent, id)
	if err != nil {
		return fmt.Errorf("pending job recovery in request: %w", err)
	}
	want, got := types.WithoutProjectMemory(prompt[i:]), types.WithoutProjectMemory(sent[j:])
	if promptHistoryPrefixChanged(want, got) {
		return fmt.Errorf("pending job recovery changed during request projection")
	}
	for k, row := range want {
		if types.MessageID(row) != types.MessageID(got[k]) {
			return fmt.Errorf("pending job recovery identity changed during request projection")
		}
	}
	return nil
}

// Hard stops (tokens, tool calls, steps, etc.) can return a failed result
// without a Go error. Like failed requests they can leave unsent pages in
// both builders, so consult only the committed cursor on these exits.
func (loop *ReActLoop) guardFailedJobOutput(ctx context.Context, sessionID string, result *Result, runErr error) error {
	if !loop.config.PassiveMailbox || loop.turnID == "" || ctx.Err() != nil ||
		result == nil || result.Success || result.WaitingForMailbox || errors.Is(runErr, agentcoord.ErrRequiredJobOutputUnread) {
		return runErr
	}
	decision, err := loop.agent.ParentTurnDecision(ctx, sessionID, loop.turnID)
	if err == nil && decision.Finalize {
		reason := "turn stopped"
		if result.LimitReason == "step_limit" {
			reason = "step limit reached"
		} else if result.LimitReason != "" {
			reason += ": " + result.LimitReason
		} else if runErr != nil {
			reason = "model request failed"
		}
		err = decision.CheckRequiredOutput(loop.mailboxJobView(ctx, nil, nil), reason)
	}
	if err == nil {
		return runErr
	}
	if runErr == nil {
		runErr = fmt.Errorf("%s; turn gate blocked finalization: %w", result.Error, err)
	} else if errors.Is(err, agentcoord.ErrRequiredJobOutputUnread) {
		runErr = errors.Join(runErr, err)
	}
	result.Error = runErr.Error()
	return runErr
}

func (loop *ReActLoop) mailboxJobView(ctx context.Context, history, prompt []types.Message) func(agentmailbox.Message) agentcoord.JobView {
	return func(report agentmailbox.Message) agentcoord.JobView {
		var receipt historyguard.JobOutputReceipt
		progress := loop.requestProgress
		if progress.SessionID == report.ParentSessionID && loop.turnID != "" && progress.JobOutputs.TurnID == loop.turnID &&
			(report.OriginTurnID == "" || report.OriginTurnID == loop.turnID) {
			receipt = progress.JobOutputs.Jobs[report.TaskID]
		}
		view := jobViewFromReceipt(report, receipt, history, prompt)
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
