package chat

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	runtimeerrors "github.com/wwsheng009/ai-agent-runtime/internal/errors"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
	"github.com/wwsheng009/ai-agent-runtime/internal/toolbroker"
)

// A rejected decision is permanent input/attention validation, not a storage or
// actor failure. Keep its existing user-facing text while letting the inbox
// advance past stale decisions without swallowing retryable failures.
type attentionDecisionRejectedError struct{ reason string }

func (e *attentionDecisionRejectedError) Error() string { return e.reason }

func rejectAttentionDecision(reason string) error {
	return &attentionDecisionRejectedError{reason: reason}
}

func (a *SessionActor) consumeMailboxDecision(ctx context.Context, message team.MailMessage, signal string) error {
	var err error
	switch signal {
	case toolbroker.AgentMailboxSignalApprove:
		requestID := agentcontrol.MetadataString(message.Metadata, "request_id")
		allow, valid := message.Metadata["allow"].(bool)
		if requestID == "" || !valid {
			err = rejectAttentionDecision("approval signal requires request_id and boolean allow")
			break
		}
		var patchedArgs json.RawMessage
		if value, present := message.Metadata["patched_args"]; present {
			patchedArgs, err = mailboxDecisionPatchedArgs(value)
			if err != nil {
				break
			}
		}
		// The inbox watcher is not the actor loop. Apply through the recipient's
		// existing command path so request identity and terminal guards arbitrate.
		err = a.ApproveToolWithArgs(ctx, requestID, allow, patchedArgs)
	case toolbroker.AgentMailboxSignalAnswer:
		questionID := agentcontrol.MetadataString(message.Metadata, "question_id")
		if questionID == "" {
			err = rejectAttentionDecision("answer signal requires question_id")
			break
		}
		err = a.AnswerQuestion(ctx, questionID, message.Body)
	}
	if err != nil {
		var rejected *attentionDecisionRejectedError
		if !errors.As(err, &rejected) && !runtimeerrors.Is(err, runtimeerrors.ErrApprovalExpired) {
			return err
		}
		return a.recordSignalConsumed(ctx, message, signal, err.Error())
	}
	return a.recordSignalConsumed(ctx, message, signal, "")
}

func mailboxDecisionPatchedArgs(value interface{}) (json.RawMessage, error) {
	var raw []byte
	var err error
	switch value := value.(type) {
	case json.RawMessage:
		raw = value
	case []byte:
		raw = value
	case string:
		raw = []byte(value)
	default:
		raw, err = json.Marshal(value)
	}
	var object map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &object) != nil || object == nil {
		return nil, rejectAttentionDecision("approval signal patched_args must be a JSON object")
	}
	return append(json.RawMessage(nil), raw...), nil
}
