package toolbroker

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
	"github.com/wwsheng009/ai-agent-runtime/internal/team"
)

const (
	AgentMailboxMessageKind         = agentcontrol.MailboxKindAgentMessage
	AgentMailboxFollowupKind        = agentcontrol.MailboxKindFollowupTask
	AgentMailboxMessageType         = agentcontrol.MessageTypeAgentMessage
	AgentMailboxFollowupMessageType = agentcontrol.MessageTypeFollowupTask
	AgentMailboxMessageAction       = agentcontrol.ActionAgentMessage
	AgentMailboxFollowupAction      = agentcontrol.ActionAgentFollowupTask
	AgentMailboxWorkflow            = agentcontrol.WorkflowSpawnAgent
	// AgentMailboxBatchWorkflow 是批量委派（subagent_spawn_batch）的持久化 workflow
	// 标签。它属于 workflow 标签族（{spawn_agent, spawn_team}，见
	// agentcontrol/envelope.go），不是工具身份：值会落库到
	// agent_control_mailbox.workflow 并被公开 API 的 workflow 过滤器匹配，历史行
	// 也带着它，因此不随工具改名迁移。
	AgentMailboxBatchWorkflow        = "spawn_subagents"
	AgentMailboxDeliverySessionStore = agentcontrol.DeliverySessionMailbox
	SubagentCompletionMailboxKind    = agentcontrol.MailboxKindSubagentCompleted
	SubagentCompletionMessageType    = agentcontrol.MessageTypeSubagentCompleted
	SubagentCompletionAction         = agentcontrol.ActionAgentCompleted
	SubagentCompletionMirrorSource   = "agent_control_mailbox"
	AgentMailboxSignalKind           = "agent_signal"
	AgentMailboxSignalClose          = "close"
	AgentMailboxSignalInterrupt      = "interrupt"
	AgentMailboxSignalResume         = "resume"
	AgentMailboxSignalApprove        = "approve"
	AgentMailboxSignalAnswer         = "answer"
)

// BuildAgentSignalMailboxMessage addresses a request to the receiving runtime.
// Delivery is not evidence that its run stopped, resumed, or completed. Only the
// receiver owns that transition and its eventual parent-mailbox report.
func BuildAgentSignalMailboxMessage(fromSessionID, targetSessionID, signal, message string) team.MailMessage {
	mail := BuildAgentMailboxMessage(fromSessionID, targetSessionID, message, false)
	mail.Kind = AgentMailboxSignalKind
	mail.Metadata = agentcontrol.ApplyEnvelope(mail.Metadata, agentcontrol.Envelope{
		MessageType: "agent_control.signal", ControlAction: "agent.signal",
		Workflow: AgentMailboxWorkflow, MailboxDelivery: AgentMailboxDeliverySessionStore,
		MailboxKind: AgentMailboxSignalKind,
	})
	mail.Metadata["signal"] = strings.TrimSpace(signal)
	return mail
}

// Decision signals carry an explicit attention identity. They are not new task
// dispatches, and their acceptance never means the decision has been applied.
func BuildAgentApprovalMailboxMessage(fromSessionID, targetSessionID, requestID string, allow bool, patchedArgs json.RawMessage) team.MailMessage {
	mail := BuildAgentSignalMailboxMessage(fromSessionID, targetSessionID, AgentMailboxSignalApprove, "")
	mail.Metadata["request_id"] = strings.TrimSpace(requestID)
	mail.Metadata["allow"] = allow
	if len(patchedArgs) > 0 {
		mail.Metadata["patched_args"] = append(json.RawMessage(nil), patchedArgs...)
	}
	return mail
}

func BuildAgentAnswerMailboxMessage(fromSessionID, targetSessionID, questionID, answer string) team.MailMessage {
	mail := BuildAgentSignalMailboxMessage(fromSessionID, targetSessionID, AgentMailboxSignalAnswer, answer)
	mail.Metadata["question_id"] = strings.TrimSpace(questionID)
	return mail
}

// AgentSignalReceipt deliberately contains no child runtime snapshot. It is an
// acceptance receipt, never a lifecycle result or a parent-completion barrier.
func AgentSignalReceipt(sessionID, signal string, duplicate bool) *AgentStatusResult {
	sessionID = strings.TrimSpace(sessionID)
	return &AgentStatusResult{
		ID: sessionID, SessionID: sessionID, ExecutionID: sessionID,
		Status: "signal_queued", Queued: true, Delivered: true, Duplicate: duplicate,
		Accepted: true, Signal: strings.TrimSpace(signal),
		NextAction: "signal accepted; consume subagent_wait mailbox reports for the child's actual status and result; do not infer completion from this receipt",
	}
}

// BuildAgentMailboxMessage creates the mailbox envelope used by subagent_send
// and subagent_followup when a child agent cannot or should not be interrupted.
func BuildAgentMailboxMessage(fromSessionID, targetSessionID, message string, trigger bool) team.MailMessage {
	kind := AgentMailboxMessageKind
	messageType := AgentMailboxMessageType
	controlAction := AgentMailboxMessageAction
	if trigger {
		kind = AgentMailboxFollowupKind
		messageType = AgentMailboxFollowupMessageType
		controlAction = AgentMailboxFollowupAction
	}
	targetSessionID = strings.TrimSpace(targetSessionID)
	metadata := agentcontrol.Envelope{
		MessageType:     messageType,
		ControlAction:   controlAction,
		Workflow:        AgentMailboxWorkflow,
		MailboxDelivery: AgentMailboxDeliverySessionStore,
		MailboxKind:     kind,
	}.Metadata()
	metadata["from_session_id"] = strings.TrimSpace(fromSessionID)
	metadata["target_session_id"] = targetSessionID
	metadata["trigger_turn"] = trigger
	return team.MailMessage{
		FromAgent: strings.TrimSpace(fromSessionID),
		ToAgent:   targetSessionID,
		Kind:      kind,
		Body:      strings.TrimSpace(message),
		CreatedAt: time.Now().UTC(),
		Metadata:  metadata,
	}
}

// BuildSpawnAgentMailboxMessage uses the same recipient inbox as follow-ups.
// The sender already registered this execution; do not bind it a second time.
// Initial work is explicit dispatch, not an optional automatic follow-up turn.
func BuildSpawnAgentMailboxMessage(fromSessionID, targetSessionID, prompt string, session agentcontrol.ContextGetter) team.MailMessage {
	mail := BuildAgentMailboxMessage(fromSessionID, targetSessionID, prompt, true)
	turn := agentcontrol.ContextString(session, AgentSessionContextParentTurnID)
	generation := agentcontrol.ContextInt64(session, AgentSessionContextExecutionGeneration)
	mail.ID = fmt.Sprintf("spawn:%s:%s:%d", targetSessionID, turn, generation)
	mail.Metadata["initial_dispatch"] = true
	if turn != "" {
		mail.Metadata["origin_turn_id"] = turn
	}
	if episode := agentcontrol.ContextString(session, AgentSessionContextParentEpisodeID); episode != "" {
		mail.Metadata["origin_episode_id"] = episode
	}
	if generation > 0 {
		mail.Metadata["execution_generation"] = generation
	}
	return mail
}

// BuildSubagentCompletionMailboxMessage creates the display/debug envelope for
// a child terminal event. The AgentControl mailbox is no longer its durable
// model-facing delivery path; parent execution uses agentmailbox.
func BuildSubagentCompletionMailboxMessage(parentSessionID, childSessionID, childPath, childType, sourceEventType string, payload map[string]interface{}) team.MailMessage {
	parentSessionID = strings.TrimSpace(parentSessionID)
	childSessionID = strings.TrimSpace(childSessionID)
	metadata := agentcontrol.Envelope{
		MessageType:     SubagentCompletionMessageType,
		ControlAction:   SubagentCompletionAction,
		Workflow:        AgentMailboxWorkflow,
		MailboxDelivery: AgentMailboxDeliverySessionStore,
		MailboxKind:     SubagentCompletionMailboxKind,
	}.Metadata()
	for key, value := range map[string]interface{}{
		"session_id":        childSessionID,
		"parent_session_id": parentSessionID,
		"path":              strings.TrimSpace(childPath),
		"source_event_type": strings.TrimSpace(sourceEventType),
	} {
		metadata[key] = value
	}
	if childType = strings.TrimSpace(childType); childType != "" {
		metadata["agent_type"] = childType
	}
	if payload != nil {
		if status, ok := payload["status"]; ok {
			metadata["status"] = status
		}
		if success, ok := payload["success"]; ok {
			metadata["success"] = success
		}
		if errText, ok := payload["error"]; ok {
			metadata["error"] = errText
		}
		if seq, ok := payload["source_event_seq"]; ok {
			metadata["event_seq"] = seq
		} else if seq, ok := payload["seq"]; ok {
			metadata["event_seq"] = seq
		}
		for _, key := range []string{
			"requested_provider",
			"effective_provider",
			"requested_model",
			"effective_model",
			"requested_reasoning_effort",
			"effective_reasoning_effort",
			"requested_permission_mode",
			"effective_permission_mode",
			"difficulty",
			"difficulty_source",
			"difficulty_rationale",
			"task_type",
			"task_subject",
			"route_provider",
			"route_model",
			"route_reasoning_effort",
			"route_source",
			"route_warnings",
			"fallback_used",
			"fallback_reason",
			"usage_prompt_tokens",
			"usage_completion_tokens",
			"usage_total_tokens",
			"usage_cached_tokens",
			"usage_cache_read_tokens",
			"usage_cache_creation_tokens",
			"usage_uncached_input_tokens",
			"usage_input_total_tokens",
			"usage_cache_read_reported",
			"usage_cache_miss_tokens",
			"usage_cache_miss_reported",
			"usage_cache_status",
			"usage_reasoning_tokens",
			// §2.4-1 kill/cancel salvage: the chat actor attaches the bounded
			// partial product (and the isolated worktree location) to the
			// interrupted/stalled terminal payload. Without these keys the
			// durable mailbox row would drop them, so read_agent_result could
			// never show what a killed child had produced.
			"partial_summary",
			"partial_source",
			"partial_steps",
			"isolation",
			"worktree_path",
			"worktree_branch",
		} {
			if value, ok := payload[key]; ok {
				metadata[key] = value
			}
		}
	}
	deliveryKey := subagentCompletionDeliveryKey(parentSessionID, childSessionID, sourceEventType, payload)
	metadata["delivery_key"] = deliveryKey
	status := "completed"
	if value, ok := metadata["status"].(string); ok && strings.TrimSpace(value) != "" {
		status = strings.TrimSpace(value)
	}
	return team.MailMessage{
		ID:        deliveryKey,
		FromAgent: childSessionID,
		ToAgent:   "parent",
		Kind:      SubagentCompletionMailboxKind,
		Body:      fmt.Sprintf("Subagent %s completed with status %s.", childSessionID, status),
		Metadata:  metadata,
		CreatedAt: time.Now().UTC(),
	}
}

func subagentCompletionDeliveryKey(parentSessionID, childSessionID, sourceEventType string, payload map[string]interface{}) string {
	terminalIdentity := ""
	for _, key := range []string{"source_event_seq", "seq", "source_event_trace_id", "source_event_timestamp"} {
		if payload == nil {
			break
		}
		if value, ok := payload[key]; ok && strings.TrimSpace(fmt.Sprint(value)) != "" {
			terminalIdentity = key + ":" + strings.TrimSpace(fmt.Sprint(value))
			break
		}
	}
	if terminalIdentity == "" && payload != nil {
		terminalIdentity = "status:" + strings.TrimSpace(fmt.Sprint(payload["status"]))
	}
	raw := strings.Join([]string{
		strings.TrimSpace(parentSessionID),
		strings.TrimSpace(childSessionID),
		strings.TrimSpace(sourceEventType),
		terminalIdentity,
	}, "\x00")
	sum := sha256.Sum256([]byte(raw))
	return fmt.Sprintf("subagent_completion_%x", sum[:16])
}

// AnnotateSubagentCompletionDisplayMirror marks the legacy subagent.completed
// session event as a display-only mirror. The durable child result lives in
// agentmailbox; the AgentControl envelope is retained only for debug/UI field
// compatibility.
func AnnotateSubagentCompletionDisplayMirror(payload map[string]interface{}, message team.MailMessage, deliveryErr error) map[string]interface{} {
	if payload == nil {
		payload = map[string]interface{}{}
	}
	payload["display_mirror"] = true
	payload["mirror_source"] = SubagentCompletionMirrorSource
	payload["mailbox_delivery_status"] = "delivered"
	if deliveryErr != nil {
		payload["mailbox_delivery_status"] = "failed"
		payload["mailbox_delivery_error"] = deliveryErr.Error()
	}
	if id := strings.TrimSpace(message.ID); id != "" {
		payload["mailbox_message_id"] = id
	}
	if kind := strings.TrimSpace(message.Kind); kind != "" {
		payload["mailbox_kind"] = kind
	}
	if value := agentcontrol.MetadataString(message.Metadata, "message_type"); value != "" {
		payload["message_type"] = value
	}
	if value := agentcontrol.MetadataString(message.Metadata, "control_action"); value != "" {
		payload["control_action"] = value
	}
	if value := agentcontrol.MetadataString(message.Metadata, "workflow"); value != "" {
		payload["workflow"] = value
	}
	if value := agentcontrol.MetadataString(message.Metadata, "mailbox_delivery"); value != "" {
		payload["mailbox_delivery"] = value
	}
	if value := agentcontrol.MetadataString(message.Metadata, "mailbox_kind"); value != "" {
		payload["mailbox_kind"] = value
	}
	return payload
}
