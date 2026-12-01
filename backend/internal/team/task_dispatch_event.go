package team

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

const (
	// TaskDispatchRequestedEvent records that a team task is being submitted to
	// a teammate session through the agent-control trigger surface.
	TaskDispatchRequestedEvent = "task.dispatch.requested"
	// TaskDispatchStartedEvent records that the teammate assignment has been
	// delivered and the teammate run is about to start with the resolved route.
	TaskDispatchStartedEvent = "task.dispatch.started"
	// TaskDispatchCompletedEvent records the submit result for a teammate task.
	TaskDispatchCompletedEvent             = "task.dispatch.completed"
	TaskRouteResolvedEvent                 = "task.route.resolved"
	TaskDependencyCreatedEvent             = "task.dependency.created"
	TaskAssignmentMailboxKind              = agentcontrol.MailboxKindTeamTaskAssignment
	TaskAssignmentControlMessageType       = agentcontrol.MessageTypeTeamTaskAssignment
	TaskAssignmentControlAction            = agentcontrol.ActionTaskAssign
	TaskAssignmentWorkflow                 = agentcontrol.WorkflowSpawnTeam
	TaskLifecycleMailboxKind               = agentcontrol.MailboxKindTeamTaskLifecycle
	TaskLifecycleControlMessageType        = agentcontrol.MessageTypeTeamTaskLifecycle
	TaskLifecycleControlAction             = agentcontrol.ActionTaskLifecycle
	TeamLifecycleMailboxKind               = agentcontrol.MailboxKindTeamLifecycle
	TeamLifecycleControlMessageType        = agentcontrol.MessageTypeTeamLifecycle
	taskDispatchViaAgentControl            = agentcontrol.ViaTriggerTask
	taskDispatchMailboxDeliveryAgentSubstr = agentcontrol.DeliverySessionMailbox
)

// AppendTaskDispatchRequested persists an audit event for a teammate task
// dispatch request. Missing stores or team IDs are treated as no-op so task
// execution is not coupled to observability persistence.
func AppendTaskDispatchRequested(ctx context.Context, store Store, request TaskTriggerRequest) (int64, error) {
	return appendTaskDispatchEvent(ctx, store, TaskDispatchRequestedEvent, request, nil, nil)
}

// AppendTaskDispatchStarted persists an audit event for a teammate task after
// the assignment mailbox has been delivered and immediately before the actor
// run is submitted.
func AppendTaskDispatchStarted(ctx context.Context, store Store, request TaskTriggerRequest) (int64, error) {
	return appendTaskDispatchEvent(ctx, store, TaskDispatchStartedEvent, request, nil, nil)
}

// AppendTaskDispatchCompleted persists an audit event for a teammate task
// dispatch result. Missing stores or team IDs are treated as no-op so task
// execution is not coupled to observability persistence.
func AppendTaskDispatchCompleted(ctx context.Context, store Store, request TaskTriggerRequest, result *SessionResult, dispatchErr error) (int64, error) {
	return appendTaskDispatchEvent(ctx, store, TaskDispatchCompletedEvent, request, result, dispatchErr)
}

// AppendTaskRouteResolved persists the route decision chosen for a teammate
// task execution attempt. Missing stores or team IDs are treated as no-op so
// routing observability cannot block execution.
func AppendTaskRouteResolved(ctx context.Context, store Store, audit TaskRouteAudit) (int64, error) {
	if store == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	event := TaskRouteResolvedEventFromAudit(audit)
	if strings.TrimSpace(event.TeamID) == "" {
		return 0, nil
	}
	return store.AppendTeamEvent(ctx, event)
}

// TaskRouteResolvedEventFromAudit builds the event payload for a teammate route
// decision without persisting it.
func TaskRouteResolvedEventFromAudit(audit TaskRouteAudit) TeamEvent {
	teamID := strings.TrimSpace(audit.TeamID)
	payload := map[string]interface{}{
		"team_id":    teamID,
		"agent_id":   strings.TrimSpace(audit.AgentID),
		"assignee":   strings.TrimSpace(audit.AgentID),
		"task_id":    strings.TrimSpace(audit.TaskID),
		"session_id": strings.TrimSpace(audit.SessionID),
		"strict":     audit.Strict,
		"disabled":   audit.Disabled,
		"via":        taskDispatchViaAgentControl,
	}
	appendTaskDispatchRoutePayload(payload, audit.Route)
	if audit.Disabled && payload["route_source"] == nil {
		payload["route_source"] = "disabled"
	}
	if errText := strings.TrimSpace(audit.Error); errText != "" {
		payload["route_error"] = truncateLine(sanitizeRouteAuditText(errText), 240)
	}
	if !audit.RecordedAt.IsZero() {
		payload["recorded_at"] = audit.RecordedAt.UTC().Format(time.RFC3339Nano)
	}
	return TeamEvent{
		Type:      TaskRouteResolvedEvent,
		TeamID:    teamID,
		Payload:   payload,
		Timestamp: time.Now().UTC(),
	}
}

// BuildTaskAssignmentMailboxMessage creates a durable mailbox envelope for the
// teammate session receiving a team task assignment.
func BuildTaskAssignmentMailboxMessage(request TaskTriggerRequest) MailMessage {
	teamID := taskDispatchTeamID(request)
	agentID := taskDispatchAgentID(request)
	taskID := taskDispatchTaskID(request)
	toAgent := firstNonEmptyString(agentID, strings.TrimSpace(request.SessionID))
	body := "Team task assigned."
	if taskID != "" {
		body = "Team task " + taskID + " assigned."
	}
	metadata := agentcontrol.ApplyEnvelope(taskDispatchPayload(request), agentcontrol.Envelope{
		MessageType:     TaskAssignmentControlMessageType,
		ControlAction:   TaskAssignmentControlAction,
		Workflow:        TaskAssignmentWorkflow,
		MailboxDelivery: taskDispatchMailboxDeliveryAgentSubstr,
		MailboxKind:     TaskAssignmentMailboxKind,
	})
	metadata["target_session_id"] = strings.TrimSpace(request.SessionID)
	if prompt := truncateLine(request.Prompt, 240); prompt != "" {
		metadata["prompt_preview"] = prompt
	}
	var taskIDPtr *string
	if taskID != "" {
		taskIDValue := taskID
		taskIDPtr = &taskIDValue
	}
	return MailMessage{
		TeamID:    teamID,
		FromAgent: "team-orchestrator",
		ToAgent:   toAgent,
		TaskID:    taskIDPtr,
		Kind:      TaskAssignmentMailboxKind,
		Body:      body,
		Metadata:  metadata,
		CreatedAt: time.Now().UTC(),
	}
}

// BuildTaskLifecycleMailboxMessage creates a durable mailbox envelope for the
// teammate session that owns a task lifecycle transition.
func BuildTaskLifecycleMailboxMessage(event TeamEvent) MailMessage {
	eventType := strings.TrimSpace(event.Type)
	teamID := strings.TrimSpace(event.TeamID)
	taskID := teamEventPayloadString(event.Payload["task_id"])
	assignee := teamEventPayloadString(event.Payload["assignee"])
	metadata := agentcontrol.Envelope{
		MessageType:     TaskLifecycleControlMessageType,
		ControlAction:   TaskLifecycleControlAction,
		Workflow:        TaskAssignmentWorkflow,
		MailboxDelivery: taskDispatchMailboxDeliveryAgentSubstr,
		MailboxKind:     TaskLifecycleMailboxKind,
	}.Metadata()
	for key, value := range map[string]interface{}{
		"event_type": eventType,
		"team_id":    teamID,
		"task_id":    taskID,
		"assignee":   assignee,
	} {
		if strings.TrimSpace(fmt.Sprint(value)) != "" {
			metadata[key] = value
		}
	}
	for key, value := range event.Payload {
		if _, exists := metadata[key]; !exists {
			metadata[key] = value
		}
	}
	body := "Team task lifecycle event."
	if taskID != "" {
		body = "Team task " + taskID + " " + taskLifecycleEventVerb(eventType) + "."
	}
	if summary := teamEventPayloadString(event.Payload["summary"]); summary != "" {
		body = truncateLine(summary, 240)
	}
	var taskIDPtr *string
	if taskID != "" {
		taskIDValue := taskID
		taskIDPtr = &taskIDValue
	}
	createdAt := event.Timestamp
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	return MailMessage{
		TeamID:    teamID,
		FromAgent: "team-orchestrator",
		ToAgent:   firstNonEmptyString(assignee, "teammate"),
		TaskID:    taskIDPtr,
		Kind:      TaskLifecycleMailboxKind,
		Body:      body,
		Metadata:  metadata,
		CreatedAt: createdAt,
	}
}

// BuildTeamLifecycleMailboxMessage creates a durable mailbox envelope for a
// terminal team lifecycle event delivered to a parent/lead session.
func BuildTeamLifecycleMailboxMessage(event TeamEvent) MailMessage {
	eventType := strings.TrimSpace(event.Type)
	teamID := strings.TrimSpace(event.TeamID)
	metadata := agentcontrol.Envelope{
		MessageType:     TeamLifecycleControlMessageType,
		ControlAction:   agentcontrol.ActionTeamLifecycle,
		Workflow:        TaskAssignmentWorkflow,
		MailboxDelivery: taskDispatchMailboxDeliveryAgentSubstr,
		MailboxKind:     TeamLifecycleMailboxKind,
	}.Metadata()
	for key, value := range map[string]interface{}{
		"event_type": eventType,
		"team_id":    teamID,
	} {
		metadata[key] = value
	}
	for key, value := range event.Payload {
		if _, exists := metadata[key]; !exists {
			metadata[key] = value
		}
	}
	body := "Team lifecycle event."
	switch eventType {
	case "team.completed":
		body = "Team completed."
		if status, _ := metadata["status"].(string); strings.TrimSpace(status) != "" {
			body = "Team completed with status " + strings.TrimSpace(status) + "."
		}
	case "team.summary":
		body = "Team summary available."
		if summary, _ := metadata["summary"].(string); strings.TrimSpace(summary) != "" {
			body = truncateLine(strings.TrimSpace(summary), 240)
		}
	}
	createdAt := event.Timestamp
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	return MailMessage{
		TeamID:    teamID,
		FromAgent: "team-orchestrator",
		ToAgent:   "parent",
		Kind:      TeamLifecycleMailboxKind,
		Body:      body,
		Metadata:  metadata,
		CreatedAt: createdAt,
	}
}

func taskLifecycleEventVerb(eventType string) string {
	switch strings.TrimSpace(eventType) {
	case "task.completed":
		return "completed"
	case "task.failed":
		return "failed"
	case "task.cancelled":
		return "cancelled"
	default:
		return "updated"
	}
}

func appendTaskDispatchEvent(ctx context.Context, store Store, eventType string, request TaskTriggerRequest, result *SessionResult, dispatchErr error) (int64, error) {
	if store == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	teamID := taskDispatchTeamID(request)
	if teamID == "" {
		return 0, nil
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		return 0, nil
	}
	payload := taskDispatchPayload(request)
	if eventType == TaskDispatchCompletedEvent {
		appendTaskDispatchResultPayload(payload, result, dispatchErr)
	}
	return store.AppendTeamEvent(ctx, TeamEvent{
		Type:      eventType,
		TeamID:    teamID,
		Payload:   payload,
		Timestamp: time.Now().UTC(),
	})
}

func taskDispatchPayload(request TaskTriggerRequest) map[string]interface{} {
	teamID := taskDispatchTeamID(request)
	agentID := taskDispatchAgentID(request)
	taskID := taskDispatchTaskID(request)
	payload := map[string]interface{}{
		"team_id":      teamID,
		"agent_id":     agentID,
		"assignee":     agentID,
		"task_id":      taskID,
		"session_id":   strings.TrimSpace(request.SessionID),
		"prompt_chars": utf8.RuneCountInString(request.Prompt),
		"via":          taskDispatchViaAgentControl,
	}
	if difficulty := strings.TrimSpace(request.Difficulty); difficulty != "" {
		payload["difficulty"] = difficulty
	}
	if rationale := strings.TrimSpace(request.DifficultyRationale); rationale != "" {
		payload["difficulty_rationale"] = rationale
	}
	if taskType := strings.TrimSpace(request.TaskType); taskType != "" {
		payload["task_type"] = taskType
	}
	if taskSubject := strings.TrimSpace(request.TaskSubject); taskSubject != "" {
		payload["task_subject"] = taskSubject
	}
	appendTaskDispatchRoutePayload(payload, request.Route)
	if request.RunMeta != nil {
		if permissionMode := strings.TrimSpace(request.RunMeta.PermissionMode); permissionMode != "" {
			payload["permission_mode"] = permissionMode
		}
	}
	return payload
}

func appendTaskDispatchRoutePayload(payload map[string]interface{}, route *TaskExecutionRoute) {
	if payload == nil || route == nil {
		return
	}
	if difficulty := strings.TrimSpace(route.Difficulty); difficulty != "" {
		payload["difficulty"] = difficulty
	}
	if source := strings.TrimSpace(route.DifficultySource); source != "" {
		payload["difficulty_source"] = source
	}
	if rationale := strings.TrimSpace(route.DifficultyRationale); rationale != "" {
		payload["difficulty_rationale"] = rationale
	}
	if taskType := strings.TrimSpace(route.TaskType); taskType != "" {
		payload["task_type"] = taskType
	}
	if taskSubject := strings.TrimSpace(route.TaskSubject); taskSubject != "" {
		payload["task_subject"] = taskSubject
	}
	if provider := strings.TrimSpace(route.Provider); provider != "" {
		payload["route_provider"] = provider
	}
	if model := strings.TrimSpace(route.Model); model != "" {
		payload["route_model"] = model
	}
	if effort := strings.TrimSpace(route.ReasoningEffort); effort != "" {
		payload["route_reasoning_effort"] = effort
	}
	if source := strings.TrimSpace(route.Source); source != "" {
		payload["route_source"] = source
	}
	if len(route.Warnings) > 0 {
		payload["route_warnings"] = append([]string(nil), route.Warnings...)
	}
	payload["fallback"] = route.FallbackUsed
	payload["fallback_used"] = route.FallbackUsed
	if reason := strings.TrimSpace(route.FallbackReason); reason != "" {
		payload["fallback_reason"] = reason
	}
	if !route.ResolvedAt.IsZero() {
		payload["route_resolved_at"] = route.ResolvedAt.UTC().Format(time.RFC3339Nano)
	}
	if route.Attempt > 0 {
		payload["route_attempt"] = route.Attempt
	}
	if routeError := strings.TrimSpace(route.Error); routeError != "" {
		payload["route_error"] = truncateLine(sanitizeRouteAuditText(routeError), 240)
	}
}

func appendTaskDispatchResultPayload(payload map[string]interface{}, result *SessionResult, dispatchErr error) {
	success := false
	if result != nil {
		success = result.Success
		if traceID := strings.TrimSpace(result.TraceID); traceID != "" {
			payload["trace_id"] = traceID
		}
		if result.Steps > 0 {
			payload["steps"] = result.Steps
		}
		if result.ToolCalls > 0 {
			payload["tool_calls"] = result.ToolCalls
		}
		if result.Duration > 0 {
			payload["elapsed_ms"] = result.Duration.Milliseconds()
		}
		if result.Usage != nil {
			payload["token_usage"] = result.Usage
			payload["total_tokens"] = result.Usage.TotalTokens
		}
		if result.Output != "" {
			payload["output_chars"] = utf8.RuneCountInString(result.Output)
		}
		if sessionError := strings.TrimSpace(result.Error); sessionError != "" {
			payload["session_error"] = truncateLine(sessionError, 240)
		}
		if errorType := strings.TrimSpace(result.ErrorType); errorType != "" {
			payload["error_type"] = errorType
		}
		for key, value := range result.ErrorMetadata {
			key = strings.TrimSpace(key)
			if key == "" {
				continue
			}
			if _, exists := payload[key]; exists {
				continue
			}
			payload[key] = value
		}
	}
	if dispatchErr != nil {
		success = false
		payload["error"] = truncateLine(dispatchErr.Error(), 240)
		if sessionErr, ok := AsSessionExecutionError(dispatchErr); ok && sessionErr != nil {
			if traceID := strings.TrimSpace(sessionErr.TraceID); traceID != "" {
				payload["trace_id"] = traceID
			}
			if errorType := strings.TrimSpace(sessionErr.ErrorType); errorType != "" {
				payload["error_type"] = errorType
			}
			for key, value := range sessionErr.CloneMetadata() {
				key = strings.TrimSpace(key)
				if key == "" {
					continue
				}
				if _, exists := payload[key]; exists {
					continue
				}
				payload[key] = value
			}
		}
	}
	payload["success"] = success
}

func taskDispatchTeamID(request TaskTriggerRequest) string {
	if teamID := strings.TrimSpace(request.TeamID); teamID != "" {
		return teamID
	}
	if request.RunMeta != nil && request.RunMeta.Team != nil {
		return strings.TrimSpace(request.RunMeta.Team.TeamID)
	}
	return ""
}

func taskDispatchAgentID(request TaskTriggerRequest) string {
	if agentID := strings.TrimSpace(request.AgentID); agentID != "" {
		return agentID
	}
	if request.RunMeta != nil && request.RunMeta.Team != nil {
		return strings.TrimSpace(request.RunMeta.Team.AgentID)
	}
	return ""
}

func taskDispatchTaskID(request TaskTriggerRequest) string {
	if taskID := strings.TrimSpace(request.TaskID); taskID != "" {
		return taskID
	}
	if request.RunMeta != nil && request.RunMeta.Team != nil {
		return strings.TrimSpace(request.RunMeta.Team.CurrentTaskID)
	}
	return ""
}
