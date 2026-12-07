package supervision

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// BackgroundJobTerminalReasonLimit bounds the model-visible reason line of a
// background job notification.
const BackgroundJobTerminalReasonLimit = 320

// backgroundJobCommandLimit bounds the command excerpt inside the reason.
const backgroundJobCommandLimit = 160

// BackgroundJobTerminalDisposition maps a background manager terminal event
// type onto the supervision dimensions. The event-type spelling also drives the
// auto-wake budget class (WakeBudgetClassOf is substring based): the *_failed
// and *_timed_out names land in the failure class, completed/cancelled/
// orphaned in the bounded "other" class.
func BackgroundJobTerminalDisposition(status string) (string, Severity, SupervisionState) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed":
		return "background_job_completed", SeverityWarning, SupervisionTerminated
	case "failed":
		return "background_job_failed", SeverityCritical, SupervisionTerminated
	case "timed_out":
		return "background_job_timed_out", SeverityCritical, SupervisionTimedOut
	case "orphaned":
		return "background_job_orphaned", SeverityCritical, SupervisionOrphaned
	case "cancelled":
		return "background_job_cancelled", SeverityWarning, SupervisionTerminated
	case "interrupted":
		return "background_job_interrupted", SeverityCritical, SupervisionTerminated
	case "expired":
		return "background_job_expired", SeverityWarning, SupervisionTerminated
	case "abandoned":
		return "background_job_abandoned", SeverityWarning, SupervisionTerminated
	default:
		return "", "", ""
	}
}

// IsTerminalBackgroundJobStatus reports whether a job event type marks a
// terminal transition. Hosts must use it as a whitelist before projecting:
// the background manager calls its event handler on the high-frequency output
// path as well, and only a terminal transition may schedule a parent wake.
func IsTerminalBackgroundJobStatus(status string) bool {
	eventType, _, _ := BackgroundJobTerminalDisposition(status)
	return eventType != ""
}

// BackgroundJobEventFamily* 是宿主投影对 manager 事件的分类结果：终态、巡检
// 到点，或「与监督面无关」的高频 output 路径（必须被忽略）。
const (
	BackgroundJobFamilyNone     = ""
	BackgroundJobFamilyTerminal = "terminal"
	BackgroundJobFamilyMonitor  = "monitor"
)

// ClassifyBackgroundJobEvent 是全部宿主共用的唯一分类口径，避免 CLI 与 API
// 各自维护一份白名单而漂移。
func ClassifyBackgroundJobEvent(eventType string) string {
	if IsTerminalBackgroundJobStatus(eventType) {
		return BackgroundJobFamilyTerminal
	}
	if IsBackgroundJobMonitorCheck(eventType) {
		return BackgroundJobFamilyMonitor
	}
	return BackgroundJobFamilyNone
}

// BackgroundJobTerminalInput is the host-neutral input for a terminal
// background job projection. Hosts fill it from their background manager event
// and the job record; the projection below owns the durable shape so every host
// produces the same inbox item and wake identity.
type BackgroundJobTerminalInput struct {
	RootScopeID           string
	TargetParentSessionID string
	JobID                 string
	// Parent turn/episode identity captured when the job was submitted. A job
	// without it is a legacy/direct submission: it stays notification-only and
	// can never be upgraded to an automatic parent turn by an idle actor.
	ParentTurnID       string
	ParentEpisodeID    string
	SettlementID       string
	SettlementCohortID string
	// FinalizationPolicy is "required", "detached" or "explicit_followup".
	// Empty defaults to detached for background jobs.
	FinalizationPolicy string
	// Status is the terminal event type: completed|failed|timed_out|orphaned|
	// cancelled|interrupted|expired|abandoned.
	Status string
	// Command is an optional command excerpt for the digest reason.
	Command string
	// ExitCode is the formatted exit code ("0", "137"); empty when unknown.
	ExitCode     string
	ErrorCode    string
	Message      string
	CancelSource string
	// Observed marks a terminal transition the model already saw (or is about
	// to see) through a task_output wait. The durable inbox item is still
	// recorded, but no wake is scheduled: forcing a new turn would only replay
	// evidence the model already has, and it would spend wake budget that a
	// genuinely unnoticed transition needs.
	Observed bool
	// Epoch is the stable per-transition identity (normally the event
	// timestamp in unix nanos). Replays of the same transition must reuse it so
	// the notification row and the wake notify key stay idempotent; a rerun
	// gets a new epoch and may wake again.
	Epoch int64
}

// ProjectBackgroundJobTerminal persists a durable supervision notification for
// a terminal background job and schedules exactly one wake for the owning
// session, so an idle session resumes and reads the job outcome instead of
// polling. It is best-effort at the call sites: failures never change the job
// outcome.
//
// Idempotency stack (shared with the lifecycle projections):
//   - the host only calls this on the first terminal transition;
//   - UpsertNotification identity is root_scope+subject+subject_version+
//     event_type, so a replayed event updates the same row and keeps its seq;
//   - ObligationID+EventKind+EventSeq feed DeriveNotifyKey, making a replayed
//     wake a no-op via the delivery ledger.
func ProjectBackgroundJobTerminal(ctx context.Context, store Store, wakes *WakeScheduler, in BackgroundJobTerminalInput) (Notification, error) {
	return ProjectBackgroundJobTerminalWithDelivery(ctx, store, wakes, in, nil)
}

func ProjectBackgroundJobTerminalWithDelivery(ctx context.Context, store Store, wakes *WakeScheduler, in BackgroundJobTerminalInput, deliver LifecycleCriticalDelivery) (Notification, error) {
	in.RootScopeID = strings.TrimSpace(in.RootScopeID)
	in.TargetParentSessionID = strings.TrimSpace(in.TargetParentSessionID)
	in.JobID = strings.TrimSpace(in.JobID)
	in.Status = strings.TrimSpace(in.Status)
	eventType, severity, state := BackgroundJobTerminalDisposition(in.Status)
	if eventType == "" {
		return Notification{}, fmt.Errorf("supervision: background job status %q is not terminal", in.Status)
	}
	if in.RootScopeID == "" || in.TargetParentSessionID == "" || in.JobID == "" {
		return Notification{}, fmt.Errorf("supervision: background job projection requires root scope, target session and job id")
	}
	if store == nil {
		return Notification{}, fmt.Errorf("supervision store is required")
	}
	if in.Epoch <= 0 {
		in.Epoch = time.Now().UTC().UnixNano()
	}
	policy := normalizeBackgroundJobPolicy(in.FinalizationPolicy)
	if strings.TrimSpace(in.SettlementID) == "" {
		in.SettlementID = fmt.Sprintf("job:%s:%d", in.JobID, in.Epoch)
	}
	if strings.TrimSpace(in.SettlementCohortID) == "" {
		in.SettlementCohortID = in.SettlementID
	}
	notification, err := store.UpsertNotification(ctx, Notification{
		RootScopeID:           in.RootScopeID,
		TargetParentSessionID: in.TargetParentSessionID,
		SubjectKind:           SubjectJob,
		SubjectID:             in.JobID,
		SubjectVersion:        in.Epoch,
		EventType:             eventType,
		Severity:              severity,
		SupervisionState:      state,
		Reason:                FormatBackgroundJobTerminalReason(in),
		RecommendedAction:     string(ActionInspect),
		AllowedActions:        []string{string(ActionInspect)},
		// Completed/cancelled stay unresolved on purpose: the parent turn that
		// wakes up must still see the item in its digest, then acknowledge it.
		ResolutionState: ResolutionUnresolved,
	})
	if err != nil {
		return Notification{}, fmt.Errorf("supervision: persist background job projection: %w", err)
	}
	if wakes == nil || strings.TrimSpace(notification.NotificationID) == "" {
		return notification, nil
	}
	if in.Observed {
		// The model already consumed this terminal state through an active
		// task_output wait. Record the settlement as consumed for replay
		// suppression, but never delete the durable notification above.
		turnID := strings.TrimSpace(in.ParentTurnID)
		notifyKey := DeriveNotifyKey(turnID, notification.SubjectID, WakeEventTerminal, notification.EventSeq)
		if notifyKey != "" && wakes.store != nil {
			_ = wakes.store.MarkWakeDelivered(ctx, WakeDelivered{
				NotifyKey:             notifyKey,
				RootScopeID:           notification.RootScopeID,
				TargetParentSessionID: notification.TargetParentSessionID,
				TurnID:                turnID,
				EventKind:             WakeEventTerminal,
				ObligationID:          notification.SubjectID,
				EventSeq:              notification.EventSeq,
				DeliveredAt:           time.Now().UTC(),
				DeliveredBy:           "task_output_observed",
				Consumption:           "observed",
				Reason:                "task_output_wait_seen",
			})
		}
		return notification, nil
	}
	// Schedule regardless of severity: a completed job is exactly the async
	// evidence the model asked for, so it must not be dropped as inbox noise.
	req := WakeRequest{
		RootScopeID:           notification.RootScopeID,
		TargetParentSessionID: notification.TargetParentSessionID,
		TurnID:                strings.TrimSpace(in.ParentTurnID),
		ParentEpisodeID:       strings.TrimSpace(in.ParentEpisodeID),
		FinalizationPolicy:    policy,
		SettlementID:          strings.TrimSpace(in.SettlementID),
		SettlementCohortID:    strings.TrimSpace(in.SettlementCohortID),
		WakeReason:            notification.EventType,
		NotificationSeq:       notification.EventSeq,
		ObligationID:          notification.SubjectID,
		EventKind:             WakeEventTerminal,
		EventSeq:              notification.EventSeq,
	}
	if deliver != nil {
		delivered, deliverErr := deliver(ctx, notification, req)
		if deliverErr != nil {
			return notification, deliverErr
		}
		if delivered {
			return notification, nil
		}
		// A busy parent keeps the durable notification; the periodic scan
		// retries it instead of creating a wake row.
		return notification, nil
	}
	if _, err := wakes.ScheduleWake(ctx, req); err != nil {
		return notification, fmt.Errorf("supervision: schedule background job wake: %w", err)
	}
	return notification, nil
}

func normalizeBackgroundJobPolicy(policy string) string {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "required":
		return "required"
	case "explicit_followup", "explicit-followup":
		return "explicit_followup"
	default:
		// Background work is detached unless the submitter explicitly asked the
		// current answer to wait for it.
		return "detached"
	}
}

// FormatBackgroundJobTerminalReason renders the one-line, model-visible digest
// reason: status, the (truncated) command, exit code and error details when the
// host could supply them.
func FormatBackgroundJobTerminalReason(in BackgroundJobTerminalInput) string {
	status := strings.ToLower(strings.TrimSpace(in.Status))
	parts := []string{fmt.Sprintf("background job %s %s", strings.TrimSpace(in.JobID), status)}
	if command := strings.Join(strings.Fields(in.Command), " "); command != "" {
		parts = append(parts, "command: "+truncateBackgroundJobField(redactCommandSecrets(command), backgroundJobCommandLimit))
	}
	if exitCode := strings.TrimSpace(in.ExitCode); exitCode != "" {
		parts = append(parts, "exit_code="+exitCode)
	}
	if code := strings.TrimSpace(in.ErrorCode); code != "" {
		parts = append(parts, "error_code="+code)
	}
	if message := strings.Join(strings.Fields(in.Message), " "); message != "" {
		parts = append(parts, "message: "+truncateBackgroundJobField(message, backgroundJobCommandLimit))
	}
	if source := strings.TrimSpace(in.CancelSource); source != "" {
		parts = append(parts, "cancel_source="+source)
	}
	return truncateBackgroundJobField(strings.Join(parts, "; "), BackgroundJobTerminalReasonLimit)
}

// redactCommandSecrets removes credential values from a command line before it
// reaches the model. Observed case: a background job launched through a remote
// shell wrapper carried `AICLI_REMOTE_TOKEN=...` in its command, and the
// preflight digest printed the token verbatim into the parent prompt.
//
// Matching is deliberately conservative (env assignments, --flag=value pairs and
// bearer headers); anything unrecognized is left alone so the command stays
// diagnosable.
func redactCommandSecrets(command string) string {
	command = strings.TrimSpace(command)
	if command == "" {
		return ""
	}
	fields := strings.Fields(command)
	for i, field := range fields {
		if redacted, ok := redactSecretField(field); ok {
			fields[i] = redacted
		}
	}
	return strings.Join(fields, " ")
}

var secretKeyFragments = []string{
	"token", "secret", "password", "passwd", "api_key", "apikey",
	"access_key", "private_key", "credential", "auth", "cookie",
}

func redactSecretField(field string) (string, bool) {
	key, value, found := strings.Cut(field, "=")
	if !found || strings.TrimSpace(value) == "" {
		return field, false
	}
	normalized := strings.ToLower(strings.TrimLeft(strings.TrimSpace(key), "-"))
	if isBearerValue(normalized, value) {
		return key + "=***", true
	}
	for _, fragment := range secretKeyFragments {
		if strings.Contains(normalized, fragment) {
			return key + "=***", true
		}
	}
	return field, false
}

// isBearerValue catches `Authorization: Bearer <token>` shapes once the field
// split has already separated the header name.
func isBearerValue(normalizedKey, value string) bool {
	return normalizedKey == "authorization" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), "bearer ")
}

func truncateBackgroundJobField(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return strings.TrimSpace(string(runes[:limit])) + "…"
}
