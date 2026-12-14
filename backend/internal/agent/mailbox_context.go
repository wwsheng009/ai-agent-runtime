package agent

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/types"
)

func (loop *ReActLoop) injectMailbox(ctx context.Context, sessionID string, identity *BuilderIdentity, builder, prompt *MessageBuilder, persist func([]types.Message) error) (int64, error) {
	coordinator := loop.agent.ParentCoordinator()
	if !loop.config.PassiveMailbox || coordinator == nil || loop.turnID == "" {
		return 0, nil
	}
	// A wait page returned by subagent_wait is already in the parent transcript
	// (as the tool result) but its deferred ack may not be committed yet. Do
	// not inject that same page again while it is waiting for the durable
	// transcript proof.
	body, seq, err := coordinator.UnreadPromptAfter(ctx, sessionID, loop.pendingMailboxAckSeq(sessionID))
	if err != nil || seq == 0 {
		return 0, err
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
