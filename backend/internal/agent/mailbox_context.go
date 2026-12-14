package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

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
	// A wait page returned by subagent_wait is already in the parent transcript
	// (as the tool result) but its deferred ack may not be committed yet. Do
	// not inject that same page again while it is waiting for the durable
	// transcript proof.
	delivered := func(report agentmailbox.Message) bool {
		if report.OriginTurnID != loop.turnID || report.Kind != agentmailbox.KindTerminal || report.ResultRef != "background_job:"+report.TaskID {
			return false
		}
		return jobOutputInTranscript(report, builder.history, prompt.history)
	}
	body, seq, err := coordinator.UnreadPromptForDelivery(ctx, sessionID, afterSeq, delivered)
	if err != nil || seq == 0 {
		return 0, err
	}
	if body == "" {
		committed, err := loop.persistHistoryForMailboxAck(ctx, builder, persist)
		if err != nil || !committed {
			return 0, err
		}
		return seq, nil
	}
	seqText := strconv.FormatInt(seq, 10)
	for _, existing := range prompt.Messages() {
		if existing.Metadata.GetString("mailbox_seq", "") == seqText {
			return seq, nil
		}
	}
	message := NewSystemReminderMessage(SystemReminder{Kind: "child_mailbox", Body: body, Durable: true})
	message.Metadata.Set("mailbox_seq", seqText)
	identity.GrantMessage(message)
	builder.Add(*message)
	prompt.Add(*message)
	if commit := loop.durableTranscriptCommit(); commit != nil {
		if err := commit(ctx, stripSystemMessages(DurableMessagesForPersist(builder.Messages()))); err != nil {
			return 0, fmt.Errorf("commit parent mailbox: %w", err)
		}
	} else if err := persistBuilderHistory(builder, persist); err != nil {
		return 0, err
	}
	return seq, nil
}

func (result toolExecutionResult) withJobOutputReceipt(metadata types.Metadata) types.Metadata {
	if result.Call.Name != toolbroker.ToolJobOutput || result.Error != "" {
		return metadata
	}
	jobID, _ := result.Metadata["job_id"].(string)
	if jobID == "" {
		return metadata
	}
	if metadata == nil {
		metadata = types.NewMetadata()
	}
	metadata["job_output_id"] = jobID
	return metadata
}

func jobOutputInTranscript(report agentmailbox.Message, history, prompt []types.Message) bool {
	for index := len(history) - 1; index >= 0; index-- {
		message := history[index]
		if message.Role != "tool" || message.ToolCallID == "" || message.Metadata.GetString("job_output_id", "") != report.TaskID {
			continue
		}
		var output background.TaskOutputResult
		if json.Unmarshal([]byte(message.Content), &output) != nil || !agentmailboxadapter.JobOutputCoversReport(output, report) {
			continue
		}
		for _, visible := range prompt {
			if visible.Role == "tool" && visible.ToolCallID == message.ToolCallID && strings.HasPrefix(visible.Content, message.Content) {
				return true
			}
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
