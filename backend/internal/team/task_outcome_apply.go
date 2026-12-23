package team

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

// TaskOutcomeApplyServices groups shared collaborators used to apply task outcomes.
type TaskOutcomeApplyServices struct {
	Store   Store
	Claims  *PathClaimManager
	Mailbox *MailboxService
	Planner *LeadPlanner
	Events  *TeamEventBus
}

// BlockedTaskOutcomeRequest describes a blocked or handoff task outcome application.
type BlockedTaskOutcomeRequest struct {
	Run             RunRecord
	Task            Task
	ReporterID      string
	FencingToken    string
	Outcome         TaskOutcomeContract
	Route           *TaskExecutionRoute
	NotifyRecipient *bool
	AutoReplan      *bool
	SkipStateUpdate bool
	RequestID       string
}

// BlockedTaskOutcomeResult captures the side effects produced by a blocked or handoff outcome.
type BlockedTaskOutcomeResult struct {
	Task                Task
	Outcome             TaskOutcomeContract
	Summary             string
	HandoffTo           string
	Message             *MailMessage
	AutoReplan          bool
	PlanResult          *PlanResult
	ReplanError         string
	ReplanTraceID       string
	ReplanErrorType     string
	ReplanErrorMetadata map[string]interface{}
}

// Replanned reports whether follow-up work was created.
func (r *BlockedTaskOutcomeResult) Replanned() bool {
	if r == nil || r.PlanResult == nil {
		return false
	}
	return len(r.PlanResult.Tasks) > 0
}

// TerminalTaskOutcomeRequest describes a done or failed task outcome application.
type TerminalTaskOutcomeRequest struct {
	Task            Task
	ReporterID      string
	FencingToken    string
	Outcome         TaskOutcomeContract
	ResultRef       *string
	Route           *TaskExecutionRoute
	DefaultStatus   TaskOutcomeStatus
	SkipStateUpdate bool
	TraceID         string
	Error           string
	ErrorType       string
	ErrorMetadata   map[string]interface{}
	RequestID       string
}

// TerminalTaskOutcomeResult captures side effects produced by a done or failed outcome.
type TerminalTaskOutcomeResult struct {
	Task      Task
	Outcome   TaskOutcomeContract
	Status    TaskStatus
	Summary   string
	ResultRef *string
}

// ApplyTerminalTaskOutcome applies done or failed task outcomes using shared side effects.
func ApplyTerminalTaskOutcome(ctx context.Context, services TaskOutcomeApplyServices, req TerminalTaskOutcomeRequest) (*TerminalTaskOutcomeResult, error) {
	if services.Store == nil {
		return nil, fmt.Errorf("team store is not configured")
	}
	taskID := strings.TrimSpace(req.Task.ID)
	if taskID == "" {
		return nil, fmt.Errorf("task id is required")
	}
	current, err := services.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, fmt.Errorf("task not found: %s", taskID)
	}
	if suppliedTeamID := strings.TrimSpace(req.Task.TeamID); suppliedTeamID != "" &&
		!strings.EqualFold(strings.TrimSpace(current.TeamID), suppliedTeamID) {
		return nil, fmt.Errorf("task does not belong to run: %s", taskID)
	}
	reportedTask := req.Task
	// The supplied Task is a snapshot, and ReporterID is caller input. Use the
	// persisted owner for state changes; reporter identity is audit metadata.
	req.Task = *current

	defaultStatus := req.DefaultStatus
	if defaultStatus == "" {
		defaultStatus = TaskOutcomeDone
	}
	normalized, structured, err := NormalizeTaskOutcomeContract(defaultStatus, req.Outcome)
	if err != nil {
		if auditErr := RecordRejectedTaskOutcome(ctx, services, *current, reportedTask, req.Outcome, req.ReporterID, req.RequestID, "invalid_contract"); auditErr != nil {
			return nil, auditErr
		}
		return nil, err
	}
	isReviewTask := strings.EqualFold(strings.TrimSpace(current.TaskType), "review_gate")
	hasReviewFields := normalized.ReviewVerdict != "" || len(normalized.ReviewFindings) > 0 || len(normalized.ReviewEvidence) > 0
	if isReviewTask {
		switch {
		case normalized.Status == TaskOutcomeFailed && hasReviewFields:
			if auditErr := RecordRejectedTaskOutcome(ctx, services, *current, reportedTask, req.Outcome, req.ReporterID, req.RequestID, "review_verdict_not_allowed_on_failure"); auditErr != nil {
				return nil, auditErr
			}
			return nil, fmt.Errorf("review_gate task failure cannot include review fields")
		case normalized.Status != TaskOutcomeFailed && normalized.ReviewVerdict == "":
			if auditErr := RecordRejectedTaskOutcome(ctx, services, *current, reportedTask, req.Outcome, req.ReporterID, req.RequestID, "missing_review_verdict"); auditErr != nil {
				return nil, auditErr
			}
			return nil, fmt.Errorf("review_gate task outcome requires review_verdict")
		}
	}
	if !isReviewTask && hasReviewFields {
		if auditErr := RecordRejectedTaskOutcome(ctx, services, *current, reportedTask, req.Outcome, req.ReporterID, req.RequestID, "review_fields_not_allowed"); auditErr != nil {
			return nil, auditErr
		}
		return nil, fmt.Errorf("review fields are only allowed for review_gate tasks")
	}
	if structured {
		if err := ValidateAllowedTaskOutcomeStatus(normalized, defaultStatus); err != nil {
			if auditErr := RecordRejectedTaskOutcome(ctx, services, *current, reportedTask, normalized, req.ReporterID, req.RequestID, "status_not_allowed"); auditErr != nil {
				return nil, auditErr
			}
			return nil, err
		}
	}

	status := TaskStatusDone
	if normalized.Status == TaskOutcomeFailed {
		status = TaskStatusFailed
	}
	summary := strings.TrimSpace(firstNonEmptyString(normalized.Summary, normalized.Blocker))
	resultRef := normalizeOptionalTaskResultRef(req.ResultRef)
	workerID := taskAssigneeID(req.Task)
	if workerID == "" {
		// With no persisted owner there is no worker state to mutate. Keep
		// the caller identity only as non-authoritative event attribution for
		// unassigned task reports.
		workerID = strings.TrimSpace(req.ReporterID)
	}

	taskWriter := NewAgentControlTaskRegistry(services.Store).WithClaims(services.Claims)
	if _, err := taskWriter.UpdateAgentControlTaskTerminal(ctx, agentcontrol.TaskTerminalUpdateRequest{
		ID:              taskID,
		Workflow:        agentcontrol.WorkflowSpawnTeam,
		RunID:           current.TeamID,
		Status:          string(status),
		Summary:         summary,
		ResultRef:       resultRef,
		SkipStateUpdate: req.SkipStateUpdate,
		// The task snapshot is caller-supplied read data, not proof of
		// ownership. Only an explicit token (or a trusted run-context token
		// resolved by the caller) may authorize a claimed attempt.
		FencingToken: strings.TrimSpace(req.FencingToken),
	}); err != nil {
		if reasonCode := taskOutcomeRejectionCode(err, *current, status); reasonCode != "" {
			if auditErr := RecordRejectedTaskOutcome(ctx, services, *current, reportedTask, normalized, req.ReporterID, req.RequestID, reasonCode); auditErr != nil {
				return nil, auditErr
			}
		}
		return nil, err
	}

	result := &TerminalTaskOutcomeResult{
		Outcome:   normalized,
		Status:    status,
		Summary:   summary,
		ResultRef: resultRef,
	}
	current, err = services.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if current != nil {
		result.Task = *current
	} else {
		updatedTask := req.Task
		updatedTask.Status = status
		updatedTask.Summary = summary
		updatedTask.ResultRef = resultRef
		updatedTask.Assignee = nil
		updatedTask.LeaseUntil = nil
		result.Task = updatedTask
	}
	if resultRef != nil && strings.TrimSpace(*resultRef) != "" {
		if binder, ok := services.Store.(TeamRunArtifactResultBinder); ok && binder != nil {
			// Binding is additive lineage metadata. A malformed or opaque result_ref
			// must not change an otherwise valid terminal task outcome.
			_, _ = binder.BindTeamRunArtifactResult(ctx, result.Task.TeamID, taskID, *resultRef)
		}
	}
	emitTerminalTaskOutcomeEvent(ctx, services, result, workerID, req)
	if isReviewTask {
		if normalized.ReviewVerdict != "" {
			if applier, ok := services.Store.(TeamReviewGateApplier); ok && applier != nil {
				if err := applier.ApplyReviewGateOutcome(ctx, result.Task.TeamID, result.Task.ID, normalized); err != nil {
					emitGateApplyFailureEvent(ctx, services, result.Task, err)
				}
			}
		} else if normalized.Status == TaskOutcomeFailed {
			if failer, ok := services.Store.(TeamReviewGateFailureApplier); ok && failer != nil {
				reason := firstNonEmptyString(strings.TrimSpace(normalized.Summary), strings.TrimSpace(normalized.Blocker), strings.TrimSpace(req.Error))
				if err := failer.FailReviewGate(ctx, result.Task.TeamID, result.Task.ID, reason); err != nil {
					emitGateApplyFailureEvent(ctx, services, result.Task, err)
				}
			}
		}
	}
	return result, nil
}

func emitGateApplyFailureEvent(ctx context.Context, services TaskOutcomeApplyServices, task Task, applyErr error) {
	if services.Store == nil || strings.TrimSpace(task.TeamID) == "" {
		return
	}
	event := TeamEvent{
		Type:   "team.gate.apply_failed",
		TeamID: task.TeamID,
		Payload: map[string]interface{}{
			"task_id": strings.TrimSpace(task.ID),
			"error":   truncateLine(applyErr.Error(), 240),
		},
		Timestamp: time.Now().UTC(),
	}
	if _, err := services.Store.AppendTeamEvent(ctx, event); err != nil {
		return
	}
	if services.Events != nil {
		services.Events.Publish(event)
	}
}

func emitTerminalTaskOutcomeEvent(ctx context.Context, services TaskOutcomeApplyServices, result *TerminalTaskOutcomeResult, workerID string, req TerminalTaskOutcomeRequest) {
	if result == nil || services.Store == nil {
		return
	}
	teamID := strings.TrimSpace(result.Task.TeamID)
	if teamID == "" {
		teamID = strings.TrimSpace(req.Task.TeamID)
	}
	taskID := strings.TrimSpace(result.Task.ID)
	if taskID == "" {
		taskID = strings.TrimSpace(req.Task.ID)
	}
	if teamID == "" || taskID == "" {
		return
	}
	eventType := "task.completed"
	if result.Status == TaskStatusFailed {
		eventType = "task.failed"
	}
	payload := map[string]interface{}{
		"task_id": taskID,
	}
	if assignee := strings.TrimSpace(workerID); assignee != "" {
		payload["assignee"] = assignee
	}
	if summary := strings.TrimSpace(result.Summary); summary != "" {
		payload["summary"] = summary
	}
	if result.ResultRef != nil && strings.TrimSpace(*result.ResultRef) != "" {
		payload["result_ref"] = strings.TrimSpace(*result.ResultRef)
	}
	appendTaskDispatchRoutePayload(payload, req.Route)
	if traceID := strings.TrimSpace(req.TraceID); traceID != "" {
		payload["trace_id"] = traceID
	}
	if errorText := strings.TrimSpace(req.Error); errorText != "" {
		payload["error"] = truncateLine(errorText, 240)
	}
	if errorType := strings.TrimSpace(req.ErrorType); errorType != "" {
		payload["error_type"] = errorType
	}
	for key, value := range req.ErrorMetadata {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, exists := payload[key]; exists {
			continue
		}
		payload[key] = value
	}
	event := TeamEvent{
		Type:      eventType,
		TeamID:    teamID,
		Payload:   payload,
		Timestamp: time.Now().UTC(),
	}
	emitDedupedTerminalTaskEvent(ctx, services.Store, services.Events, event)
}

func emitDedupedTerminalTaskEvent(ctx context.Context, store Store, events *TeamEventBus, event TeamEvent) {
	if store == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	event.Type = strings.TrimSpace(event.Type)
	event.TeamID = strings.TrimSpace(event.TeamID)
	if event.Type == "" || event.TeamID == "" {
		return
	}
	taskID := teamEventPayloadString(event.Payload["task_id"])
	if taskID == "" {
		return
	}
	if appender, ok := store.(terminalTaskEventOnceAppender); ok {
		_, appended, err := appender.AppendTerminalTaskEventOnce(ctx, event)
		if err != nil || !appended {
			return
		}
		if events != nil {
			events.Publish(event)
		}
		return
	}
	terminalTaskEventFallbackMu.Lock()
	defer terminalTaskEventFallbackMu.Unlock()
	if existing, err := store.ListTeamEvents(ctx, TeamEventFilter{
		TeamID:    event.TeamID,
		EventType: event.Type,
	}); err == nil {
		for _, record := range existing {
			if teamEventPayloadString(record.Payload["task_id"]) == taskID {
				return
			}
		}
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	if _, err := store.AppendTeamEvent(ctx, event); err != nil {
		return
	}
	if events != nil {
		events.Publish(event)
	}
}

type terminalTaskEventOnceAppender interface {
	AppendTerminalTaskEventOnce(ctx context.Context, event TeamEvent) (seq int64, appended bool, err error)
}

var terminalTaskEventFallbackMu sync.Mutex

func teamEventPayloadString(value interface{}) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case fmt.Stringer:
		return strings.TrimSpace(typed.String())
	default:
		return strings.TrimSpace(fmt.Sprint(value))
	}
}

// ApplyBlockedTaskOutcome applies blocked or handoff teammate outcomes using shared side effects.
func ApplyBlockedTaskOutcome(ctx context.Context, services TaskOutcomeApplyServices, req BlockedTaskOutcomeRequest) (*BlockedTaskOutcomeResult, error) {
	if services.Store == nil {
		return nil, fmt.Errorf("team store is not configured")
	}
	taskID := strings.TrimSpace(req.Task.ID)
	if taskID == "" {
		return nil, fmt.Errorf("task id is required")
	}
	current, err := services.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, fmt.Errorf("task not found: %s", taskID)
	}
	if suppliedTeamID := strings.TrimSpace(req.Task.TeamID); suppliedTeamID != "" &&
		!strings.EqualFold(strings.TrimSpace(current.TeamID), suppliedTeamID) {
		return nil, fmt.Errorf("task does not belong to run: %s", taskID)
	}
	reportedTask := req.Task
	// Do not let caller-provided task or worker identities leak into mailbox
	// attribution, replanning, or the task transition.
	req.Task = *current

	outcome := req.Outcome
	if outcome.Status == "" && strings.TrimSpace(outcome.HandoffTo) != "" {
		outcome.Status = TaskOutcomeHandoff
		if strings.TrimSpace(outcome.Blocker) == "" {
			outcome.Blocker = outcome.Summary
		}
	}
	normalized, structured, err := NormalizeTaskOutcomeContract(TaskOutcomeBlocked, outcome)
	if err != nil {
		if auditErr := RecordRejectedTaskOutcome(ctx, services, *current, reportedTask, outcome, req.ReporterID, req.RequestID, "invalid_contract"); auditErr != nil {
			return nil, auditErr
		}
		return nil, err
	}
	if structured {
		if err := ValidateAllowedTaskOutcomeStatus(normalized, TaskOutcomeBlocked, TaskOutcomeHandoff); err != nil {
			if auditErr := RecordRejectedTaskOutcome(ctx, services, *current, reportedTask, normalized, req.ReporterID, req.RequestID, "status_not_allowed"); auditErr != nil {
				return nil, auditErr
			}
			return nil, err
		}
	}

	summary := strings.TrimSpace(firstNonEmptyString(normalized.Summary, normalized.Blocker))
	if summary == "" {
		summary = "task blocked"
	}

	runRecord := req.Run
	if strings.TrimSpace(runRecord.ID) == "" {
		runRecord.ID = strings.TrimSpace(req.Task.TeamID)
	} else if !strings.EqualFold(strings.TrimSpace(runRecord.ID), strings.TrimSpace(req.Task.TeamID)) {
		return nil, fmt.Errorf("task does not belong to run: %s", taskID)
	}
	workerID := taskAssigneeID(req.Task)
	if workerID == "" {
		// This is used for mailbox/event attribution only; the lifecycle
		// writer never treats it as ownership when the task is unassigned.
		workerID = strings.TrimSpace(req.ReporterID)
	}
	handoffTo := strings.TrimSpace(normalized.HandoffTo)

	taskWriter := NewAgentControlTaskRegistry(services.Store).WithClaims(services.Claims)
	if _, err := taskWriter.BlockAgentControlTask(ctx, agentcontrol.TaskBlockRequest{
		ID:              taskID,
		Workflow:        agentcontrol.WorkflowSpawnTeam,
		RunID:           runRecord.ID,
		Summary:         summary,
		SkipStateUpdate: req.SkipStateUpdate,
		// Do not derive authorization from req.Task.FencingToken: a caller can
		// read that snapshot without owning the active attempt.
		FencingToken: strings.TrimSpace(req.FencingToken),
	}); err != nil {
		if reasonCode := taskOutcomeRejectionCode(err, *current, TaskStatusBlocked); reasonCode != "" {
			if auditErr := RecordRejectedTaskOutcome(ctx, services, *current, reportedTask, normalized, req.ReporterID, req.RequestID, reasonCode); auditErr != nil {
				return nil, auditErr
			}
		}
		return nil, err
	}

	result := &BlockedTaskOutcomeResult{
		Outcome:   normalized,
		Summary:   summary,
		HandoffTo: handoffTo,
	}

	notifyRecipient := true
	if req.NotifyRecipient != nil {
		notifyRecipient = *req.NotifyRecipient
	}
	if notifyRecipient && services.Mailbox != nil {
		recipient := firstNonEmptyString(handoffTo, "lead")
		message := buildBlockedTaskOutcomeMailboxMessage(runRecord.ID, taskID, workerID, recipient, summary, normalized, req.Route)
		messageID, err := services.Mailbox.Send(ctx, message)
		if err != nil {
			return nil, err
		}
		message.ID = messageID
		result.Message = &message
	}

	autoReplan := true
	if req.AutoReplan != nil {
		autoReplan = *req.AutoReplan
	}
	if handoffTo != "" && !strings.EqualFold(handoffTo, "lead") {
		autoReplan = false
	}
	if _, productRun := teamRunProjectionRunID(runRecord.ID); productRun && autoReplan {
		// A product Run's executable task graph is frozen at start. Replanning
		// inside that Run would persist tasks the snapshot-based worker prompt
		// cannot authorize. Product recovery creates a new Run attempt instead.
		autoReplan = false
		result.ReplanError = ErrTeamRunPlanFrozen.Error()
	}
	result.AutoReplan = autoReplan

	if autoReplan && services.Planner != nil {
		blockedTask, err := services.Store.GetTask(ctx, taskID)
		if err != nil {
			return nil, err
		}
		if blockedTask == nil {
			return nil, fmt.Errorf("task not found after block: %s", taskID)
		}

		planner := *services.Planner
		planner.AutoPersist = true
		planResult, err := planner.ReplanOnFailureWithVersion(
			ctx,
			runRecord,
			*blockedTask,
			blockedTask.Version,
		)
		if err != nil {
			result.ReplanError = err.Error()
			if sessionErr, ok := AsSessionExecutionError(err); ok && sessionErr != nil {
				result.ReplanTraceID = strings.TrimSpace(sessionErr.TraceID)
				result.ReplanErrorType = strings.TrimSpace(sessionErr.ErrorType)
				result.ReplanErrorMetadata = sessionErr.CloneMetadata()
			}
		} else {
			result.PlanResult = planResult
		}
	}

	updated, err := services.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if updated != nil {
		result.Task = *updated
	} else {
		fallback := req.Task
		fallback.Status = TaskStatusBlocked
		fallback.Summary = summary
		result.Task = fallback
	}
	return result, nil
}

func taskOutcomeRejectionCode(err error, current Task, desired TaskStatus) string {
	switch {
	case errors.Is(err, agentcontrol.ErrTaskFencingMismatch):
		return "fencing_token_mismatch"
	case errors.Is(err, agentcontrol.ErrTaskVersionConflict):
		return "task_version_conflict"
	case IsTerminalTaskStatus(current.Status) && current.Status != desired:
		return "task_already_terminal"
	default:
		return ""
	}
}

// RecordRejectedTaskOutcome persists an audit event for an outcome report that
// was received but could not be applied. Rejection events are deliberately
// separate from task lifecycle events: a rejected worker report must not make
// the task look terminal or overwrite the last accepted outcome.
func RecordRejectedTaskOutcome(
	ctx context.Context,
	services TaskOutcomeApplyServices,
	current Task,
	reported Task,
	outcome TaskOutcomeContract,
	reportedByClaim string,
	requestID string,
	reasonCode string,
) error {
	if services.Store == nil || strings.TrimSpace(current.ID) == "" || strings.TrimSpace(current.TeamID) == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now().UTC()
	payload := map[string]interface{}{
		"schema_version":        TaskOutcomeRejectedEventSchemaVersion,
		"task_id":               strings.TrimSpace(current.ID),
		"apply_result":          "rejected",
		"rejection_reason_code": strings.TrimSpace(reasonCode),
		"outcome_status":        strings.TrimSpace(string(outcome.Status)),
		"current_task_version":  current.Version,
		"current_attempt":       current.Attempt,
		"reported_at":           now,
	}
	if reported.Version > 0 {
		payload["reported_task_version"] = reported.Version
		payload["reported_attempt"] = reported.Attempt
	}
	if assignee := taskAssigneeID(current); assignee != "" {
		payload["assignee"] = assignee
	}
	if reportedByClaim = strings.TrimSpace(reportedByClaim); reportedByClaim != "" {
		// The outcome request may contain caller-controlled worker_id. Keep
		// it as a claim, not as an authenticated actor attribution.
		payload["reported_by_claim"] = reportedByClaim
	}
	if requestID = strings.TrimSpace(requestID); requestID != "" {
		payload["request_id"] = requestID
	}
	event := TeamEvent{
		Type:      TaskOutcomeRejectedEvent,
		TeamID:    strings.TrimSpace(current.TeamID),
		Payload:   payload,
		Timestamp: now,
	}
	if _, err := services.Store.AppendTeamEvent(ctx, event); err != nil {
		return fmt.Errorf("persist rejected task outcome audit: %w", err)
	}
	if services.Events != nil {
		services.Events.Publish(event)
	}
	return nil
}

// BuildBlockedTaskOutcomeMailboxMessage creates a mailbox notification for
// blocked/handoff task outcomes while carrying the AgentControl task lifecycle
// envelope needed by session mailbox mirrors and future control substrates.
func BuildBlockedTaskOutcomeMailboxMessage(teamID, taskID, workerID, recipient, summary string, outcome TaskOutcomeContract) MailMessage {
	return buildBlockedTaskOutcomeMailboxMessage(teamID, taskID, workerID, recipient, summary, outcome, nil)
}

func buildBlockedTaskOutcomeMailboxMessage(teamID, taskID, workerID, recipient, summary string, outcome TaskOutcomeContract, route *TaskExecutionRoute) MailMessage {
	teamID = strings.TrimSpace(teamID)
	taskID = strings.TrimSpace(taskID)
	workerID = strings.TrimSpace(workerID)
	recipient = firstNonEmptyString(strings.TrimSpace(recipient), "lead")
	summary = strings.TrimSpace(summary)
	handoffTo := strings.TrimSpace(outcome.HandoffTo)
	kind := "warning"
	eventType := "task.blocked"
	if handoffTo != "" && !strings.EqualFold(recipient, "lead") {
		kind = "handoff"
		eventType = "task.handoff"
	}
	metadata := agentcontrol.ApplyEnvelope(map[string]interface{}{
		"event_type":  eventType,
		"team_id":     teamID,
		"task_id":     taskID,
		"assignee":    workerID,
		"blocked_by":  workerID,
		"task_status": string(TaskStatusBlocked),
		"outcome":     string(outcome.Status),
	}, agentcontrol.Envelope{
		MessageType:     TaskLifecycleControlMessageType,
		ControlAction:   TaskLifecycleControlAction,
		Workflow:        TaskAssignmentWorkflow,
		MailboxDelivery: taskDispatchMailboxDeliveryAgentSubstr,
		MailboxKind:     TaskLifecycleMailboxKind,
	})
	if handoffTo != "" {
		metadata["handoff_to"] = handoffTo
	}
	if blocker := strings.TrimSpace(outcome.Blocker); blocker != "" {
		metadata["blocker"] = blocker
	}
	if outcomeSummary := strings.TrimSpace(outcome.Summary); outcomeSummary != "" {
		metadata["summary"] = outcomeSummary
	}
	appendTaskDispatchRoutePayload(metadata, route)
	var taskIDPtr *string
	if taskID != "" {
		taskIDValue := taskID
		taskIDPtr = &taskIDValue
	}
	return MailMessage{
		TeamID:    teamID,
		FromAgent: firstNonEmptyString(workerID, "teammate"),
		ToAgent:   recipient,
		TaskID:    taskIDPtr,
		Kind:      kind,
		Body:      summary,
		Metadata:  metadata,
		CreatedAt: time.Now().UTC(),
	}
}

func normalizeOptionalTaskResultRef(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}
