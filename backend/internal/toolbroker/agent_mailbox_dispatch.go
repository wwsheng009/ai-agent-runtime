package toolbroker

import (
	"context"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/agentmailbox"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

// AgentMailboxDispatchesTask excludes plain messages and attention/lifecycle
// decisions. An interrupt carrying a new prompt dispatches work as well: the
// recipient converts that instruction to a follow-up after its owner returns.
func AgentMailboxDispatchesTask(mail team.MailMessage) bool {
	if strings.TrimSpace(mail.Body) == "" {
		return false
	}
	if mail.Kind == AgentMailboxSignalKind {
		return agentcontrol.MetadataString(mail.Metadata, "signal") == AgentMailboxSignalInterrupt
	}
	if mail.Kind != AgentMailboxFollowupKind {
		return false
	}
	switch value := mail.Metadata["trigger_turn"].(type) {
	case bool:
		return value
	case string:
		return strings.EqualFold(strings.TrimSpace(value), "true")
	default:
		return false
	}
}

// BindAgentMailboxDispatch records the sender's own required-result obligation,
// never the recipient's state. The generation travels with the instruction and
// must be echoed by the receiving run. Call undo only if durable delivery fails.
// Batch tasks already have their own required-task identity and outbox.
func BindAgentMailboxDispatch(ctx context.Context, store agentmailbox.Store, mail *team.MailMessage) (undo func(), err error) {
	undo = func() {}
	if mail == nil || store == nil || !AgentMailboxDispatchesTask(*mail) {
		return undo, nil
	}
	turnID := agentcontrol.MetadataString(mail.Metadata, "origin_turn_id")
	parentID := strings.TrimSpace(mail.FromAgent)
	if turnID == "" || parentID == "" || agentcontrol.MetadataString(mail.Metadata, "batch_id") != "" {
		return undo, nil
	}
	bindings, ok := store.(agentmailbox.DirectExecutionBindingStore)
	if !ok {
		return undo, nil
	}
	key, err := bindings.RegisterDirectRequiredTask(ctx, agentmailbox.DirectExecutionKey{
		ParentSessionID: parentID, OriginTurnID: turnID, TaskID: strings.TrimSpace(mail.ToAgent),
	})
	if err != nil {
		return undo, err
	}
	mail.Metadata["execution_generation"] = key.ExecutionGeneration
	return func() {
		_ = bindings.UnregisterDirectRequiredTask(context.Background(), key)
	}, nil
}
