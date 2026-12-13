package supervision

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/subagentbatch"
)

// LifecycleProjection is the host-neutral input for a child lifecycle
// transition. Hosts call ProjectLifecycle after their normal spawn/completion
// bookkeeping succeeds; the projection is deliberately best-effort and never
// changes the outcome of the child operation.
type LifecycleProjection struct {
	RootScopeID           string
	TargetParentSessionID string
	TargetParentTeamID    string
	SubjectKind           SubjectKind
	SubjectID             string
	SubjectVersion        int64
	EventType             string
	Severity              Severity
	SupervisionState      SupervisionState
	Reason                string
	DiagnosticRef         string
	RecommendedAction     string
	AllowedActions        []string
	ResolutionState       ResolutionState
	// TurnID names the parent turn that must be resumed when this projection
	// schedules an auto-wake (plan C2-1 / I3: 通知携带 turn_id，恢复同一
	// turn). It is only a hint — delivery re-derives the authoritative turn id
	// from the obligation ledger — so an empty value keeps the legacy
	// "new turn" wake.
	TurnID string
	// EpisodeID is the logical parent episode that owns this lifecycle fact.
	// Empty lets the scheduler's EpisodeHint resolve it from a parked turn.
	EpisodeID string
	// FinalizationPolicy is optional. Terminal/completion projections that can
	// resume a parked turn should set required; approval/progress paths that
	// remain legacy in P0 leave it empty.
	FinalizationPolicy string
	SettlementID       string
	SettlementCohortID string
}

// ProjectLifecycle stores a durable parent/lead notification for an abnormal
// lifecycle transition. Healthy/running child starts are represented by the
// descendant provider and intentionally do not create inbox noise. Critical
// transitions also create a durable wake request, so a busy parent cannot
// lose the next-turn preflight.
// LifecycleCriticalDelivery optionally delivers a critical lifecycle resume
// directly. Returning delivered=true suppresses the durable wake row; a false
// result keeps the legacy schedule path as the fallback.
type LifecycleCriticalDelivery func(ctx context.Context, notification Notification, req WakeRequest) (bool, error)

func ProjectLifecycle(ctx context.Context, store Store, event LifecycleProjection) (Notification, error) {
	return ProjectLifecycleWithCriticalDelivery(ctx, store, event, nil)
}

func ProjectLifecycleWithCriticalDelivery(ctx context.Context, store Store, event LifecycleProjection, deliver LifecycleCriticalDelivery) (Notification, error) {
	if store == nil {
		return Notification{}, fmt.Errorf("supervision store is required")
	}
	event.RootScopeID = strings.TrimSpace(event.RootScopeID)
	event.TargetParentSessionID = strings.TrimSpace(event.TargetParentSessionID)
	event.TargetParentTeamID = strings.TrimSpace(event.TargetParentTeamID)
	event.SubjectID = strings.TrimSpace(event.SubjectID)
	event.EventType = strings.TrimSpace(event.EventType)
	if event.RootScopeID == "" {
		return Notification{}, fmt.Errorf("supervision: root scope id is required")
	}
	if event.SubjectKind == "" || event.SubjectID == "" || event.EventType == "" {
		return Notification{}, fmt.Errorf("supervision: subject kind, subject id and event type are required")
	}
	if event.SubjectVersion <= 0 {
		event.SubjectVersion = 1
	}
	if event.Severity == "" {
		event.Severity = SeverityWarning
	}
	if event.SupervisionState == "" {
		event.SupervisionState = SupervisionBlocked
	}
	if event.ResolutionState == "" {
		event.ResolutionState = ResolutionUnresolved
	}
	notification, err := store.UpsertNotification(ctx, Notification{
		RootScopeID:           event.RootScopeID,
		TargetParentSessionID: event.TargetParentSessionID,
		TargetParentTeamID:    event.TargetParentTeamID,
		SubjectKind:           event.SubjectKind,
		SubjectID:             event.SubjectID,
		SubjectVersion:        event.SubjectVersion,
		// The store allocates a root-scope monotonic sequence for projections
		// that arrive without their own source-event cursor.
		EventSeq:          0,
		EventType:         event.EventType,
		Severity:          event.Severity,
		SupervisionState:  event.SupervisionState,
		Reason:            strings.TrimSpace(event.Reason),
		DiagnosticRef:     strings.TrimSpace(event.DiagnosticRef),
		RecommendedAction: strings.TrimSpace(event.RecommendedAction),
		AllowedActions:    append([]string(nil), event.AllowedActions...),
		// Leave decision state empty here. The store initializes new rows as
		// unacknowledged, while an idempotent replay must preserve an existing
		// acknowledgement/action instead of reopening the parent decision.
		DecisionState:   "",
		ResolutionState: event.ResolutionState,
	})
	if err != nil {
		return Notification{}, fmt.Errorf("supervision: persist lifecycle projection: %w", err)
	}
	// Only a critical transition that still needs a parent decision may
	// schedule an auto turn. Idempotent terminal replay preserves an existing
	// acknowledgement/action in UpsertNotification; scheduling solely from
	// severity+resolution would otherwise wake the parent again on every
	// restart even though the durable decision is already complete.
	if deliver != nil && LifecycleWakeScheduled(notification) && !notificationDelivered(notification) {
		req := WakeRequest{
			RootScopeID:           notification.RootScopeID,
			TargetParentSessionID: notification.TargetParentSessionID,
			TargetParentTeamID:    notification.TargetParentTeamID,
			WakeReason:            notification.EventType,
			NotificationSeq:       notification.EventSeq,
			TurnID:                strings.TrimSpace(event.TurnID),
			ParentEpisodeID:       strings.TrimSpace(event.EpisodeID),
			FinalizationPolicy:    strings.TrimSpace(event.FinalizationPolicy),
			SettlementID:          strings.TrimSpace(event.SettlementID),
			SettlementCohortID:    strings.TrimSpace(event.SettlementCohortID),
			// C2-4 (#15) / B4: the notification identity feeds the notify key.
			// notification.EventSeq is the store-allocated cursor of this
			// subject+version+event-type, so an idempotent replay of the same
			// projection keeps the same key and is delivered only once
			// (AC-P1-4a), while a genuinely new event for the same subject
			// advances the seq and wakes again.
			ObligationID: notification.SubjectID,
			EventKind:    lifecycleWakeEventKind(notification.SupervisionState),
			EventSeq:     notification.EventSeq,
		}
		if deliver != nil {
			delivered, deliverErr := deliver(ctx, notification, req)
			if deliverErr != nil {
				return notification, deliverErr
			}
			if delivered {
				return notification, nil
			}
			// The host retries through the durable notification scan; a delivery
			// that is not ready yet must not persist a wake row.
			return notification, nil
		}
	}
	return notification, nil
}

// notificationDelivered reports whether the current event_seq already has a
// durable direct-delivery marker. Re-projecting the same lifecycle state must
// not re-run the resume/nudge path: the marker was written only after a host
// accepted the delivery, and the periodic critical sweep owns retries for
// events that never reached an accepting host.
func notificationDelivered(n Notification) bool {
	return n.EventSeq > 0 && n.NotifiedSeq >= n.EventSeq
}

// lifecycleWakeEventKind maps a projected supervision state to the notify-key
// family (plan C2-4 #15 / B4, doc 6.6). A terminal state dedups by
// terminal_epoch — its notification seq, which the store only advances on a
// new event — while everything else stays in the coalescing lifecycle family.
func lifecycleWakeEventKind(state SupervisionState) string {
	switch state {
	case SupervisionTimedOut, SupervisionOrphaned:
		return WakeEventTerminal
	default:
		return WakeEventLifecycle
	}
}

// AgentCompletionIdentity binds one child terminal event to the logical parent
// turn/episode that delegated the work. TerminalEventID distinguishes successive
// terminal runs of the same reusable child session; without it the notification
// idempotency key would collapse a later completion into a replay of the first.
// All fields are optional so legacy hosts keep the previous behavior.
type AgentCompletionIdentity struct {
	ParentTurnID    string
	ParentEpisodeID string
	TerminalEventID string
	// CompletionRef names the already persisted result mailbox row. It is
	// optional for legacy producers; notification acknowledgment is not a read
	// of this row and must never stand in for result consumption.
	CompletionRef string
	// ExecutionRunID/ExecutionAttempt/ExecutionFencingToken bind the terminal
	// event to one durable execution generation. A reused child session is not
	// an immutable generation: only an event that names the generation may
	// terminalize a run. Attempt/FencingToken are optional (zero = not stated)
	// validation hints; ExecutionRunID is the required key.
	ExecutionRunID        string
	ExecutionAttempt      int
	ExecutionFencingToken int64
}

// Aware reports whether the caller supplied a completion identity at all.
// Legacy hosts that pass an entirely empty identity keep the historical
// session-level finalization; an identity-bearing event must name the exact
// execution generation and otherwise fails closed for run writes.
func (i AgentCompletionIdentity) Aware() bool {
	return strings.TrimSpace(i.ParentTurnID) != "" ||
		strings.TrimSpace(i.ParentEpisodeID) != "" ||
		strings.TrimSpace(i.TerminalEventID) != "" ||
		strings.TrimSpace(i.CompletionRef) != "" ||
		strings.TrimSpace(i.ExecutionRunID) != ""
}

// ProjectAgentCompletion translates a child terminal runtime event into the
// durable parent lifecycle inbox. Successful completions are retained as
// resolved lifecycle records so snapshot/digest cursors remain complete but
// they never demand a supervision decision.
func ProjectAgentCompletion(ctx context.Context, store Store, rootScopeID, parentSessionID, childSessionID, status, sourceEventType string) (Notification, error) {
	return ProjectAgentCompletionWithIdentity(ctx, store, rootScopeID, parentSessionID, childSessionID, status, sourceEventType, AgentCompletionIdentity{})
}

// ProjectAgentCompletionWithIdentity is the identity-aware form used by hosts
// that persist the parent turn/episode on the child session and can name the
// terminal event that produced this completion. A non-empty TerminalEventID
// makes repeated child-session runs distinct; ParentTurnID/ParentEpisodeID let
// admission route the wake directly instead of scanning all suspensions by
// child id.
func ProjectAgentCompletionWithIdentity(ctx context.Context, store Store, rootScopeID, parentSessionID, childSessionID, status, sourceEventType string, identity AgentCompletionIdentity) (Notification, error) {
	return ProjectAgentCompletionWithIdentityAndDelivery(ctx, store, rootScopeID, parentSessionID, childSessionID, status, sourceEventType, identity, nil)
}

// ProjectAgentCompletionWithIdentityAndDelivery is the direct-delivery form of
// ProjectAgentCompletionWithIdentity.
func ProjectAgentCompletionWithIdentityAndDelivery(ctx context.Context, store Store, rootScopeID, parentSessionID, childSessionID, status, sourceEventType string, identity AgentCompletionIdentity, deliver LifecycleCriticalDelivery) (Notification, error) {
	status = strings.ToLower(strings.TrimSpace(status))
	sourceEventType = strings.TrimSpace(sourceEventType)
	if sourceEventType == "" {
		sourceEventType = "session_completed"
	}
	state := SupervisionTerminated
	severity := SeverityInfo
	recommended := string(ActionInspect)
	reason := "child session completed with status " + status
	eventType := "agent_" + sourceEventType
	resolution := ResolutionClosed
	// Classify the child through the one shared completion classifier so this
	// projection and childRunTerminalStatus can never disagree on what "failed"
	// or "canceled" means.
	switch subagentbatch.ClassifyChildCompletion(status) {
	case subagentbatch.ChildCompletionFailed:
		severity = SeverityCritical
		recommended = string(ActionCancel)
		reason = "child session failed"
		eventType = "agent_failed"
		resolution = ResolutionUnresolved
	case subagentbatch.ChildCompletionCanceled:
		severity = SeverityWarning
		reason = "child session interrupted"
		eventType = "agent_interrupted"
	default:
		eventType = "agent_completed"
	}
	// A terminal child must also terminalize its execution-run registration,
	// but the child session is a reusable container, not an immutable
	// generation. Legacy (identity-free) events keep the historical session
	// sweep so hosts without identity still converge. Identity-aware events
	// must name the exact execution generation: an event that only knows the
	// session must not terminalize a newer active run on that same session.
	var finalizeErr error
	if identity.Aware() {
		if runID := strings.TrimSpace(identity.ExecutionRunID); runID != "" {
			finalizeErr = finalizeChildExecutionRunGeneration(ctx, store, childSessionID, runID,
				identity.ExecutionAttempt, identity.ExecutionFencingToken, status, time.Now().UTC())
		}
		// Without an explicit run id, identity-aware events only write the
		// observation/notification model; they never mutate execution facts.
	} else {
		finalizeErr = finalizeChildExecutionRuns(ctx, store, childSessionID, status, time.Now().UTC())
	}
	terminalVersion := lifecycleVersion(status)
	if terminalID := strings.TrimSpace(identity.TerminalEventID); terminalID != "" {
		terminalVersion = lifecycleVersion(status + "|" + terminalID)
	}
	notification, err := ProjectLifecycleWithCriticalDelivery(ctx, store, LifecycleProjection{
		RootScopeID:           rootScopeID,
		TargetParentSessionID: parentSessionID,
		SubjectKind:           SubjectAgentSession,
		SubjectID:             childSessionID,
		SubjectVersion:        terminalVersion,
		EventType:             eventType,
		Severity:              severity,
		SupervisionState:      state,
		Reason:                reason,
		DiagnosticRef:         strings.TrimSpace(identity.CompletionRef),
		RecommendedAction:     recommended,
		ResolutionState:       resolution,
		FinalizationPolicy:    "required",
		TurnID:                strings.TrimSpace(identity.ParentTurnID),
		EpisodeID:             strings.TrimSpace(identity.ParentEpisodeID),
	}, deliver)
	if err != nil {
		return notification, err
	}
	if finalizeErr != nil {
		return notification, finalizeErr
	}
	return notification, nil
}

// ProjectAgentSessionRunning records a non-terminal lifecycle marker before a
// triggered follow-up/input starts a new run on a reused child session. The
// child-session obligation resolver reads the latest lifecycle row, so this
// marker prevents the previous terminal row from settling the parent while the
// new run is still pending. The marker is informational and never wakes a
// parent on its own.
func ProjectAgentSessionRunning(
	ctx context.Context,
	store Store,
	rootScopeID, parentSessionID, childSessionID string,
	identity AgentCompletionIdentity,
) (Notification, error) {
	if store == nil {
		return Notification{}, fmt.Errorf("supervision store is required")
	}
	eventID := strings.TrimSpace(identity.TerminalEventID)
	if eventID == "" {
		eventID = uniqueSupervisionID("run-")
	}
	versionSeed := strings.Join([]string{
		"running",
		strings.TrimSpace(identity.ParentTurnID),
		strings.TrimSpace(identity.ParentEpisodeID),
		eventID,
	}, "|")
	return ProjectLifecycle(ctx, store, LifecycleProjection{
		RootScopeID:           rootScopeID,
		TargetParentSessionID: parentSessionID,
		SubjectKind:           SubjectAgentSession,
		SubjectID:             childSessionID,
		SubjectVersion:        lifecycleVersion(versionSeed),
		EventType:             "agent_running",
		Severity:              SeverityInfo,
		SupervisionState:      SupervisionRunning,
		Reason:                "child session run started",
		ResolutionState:       ResolutionClosed,
		TurnID:                strings.TrimSpace(identity.ParentTurnID),
		EpisodeID:             strings.TrimSpace(identity.ParentEpisodeID),
	})
}

// finalizeChildExecutionRuns closes the execution-run registrations a host
// opened for a child session (workflow spawn_agent). The store is optional for
// hosts that only use the notification plane, mirroring the alerts/snapshot
// degrading pattern.
func finalizeChildExecutionRuns(ctx context.Context, store Store, childSessionID, childStatus string, now time.Time) error {
	runStore, ok := store.(ExecutionRunStore)
	if !ok {
		return nil
	}
	childSessionID = strings.TrimSpace(childSessionID)
	if childSessionID == "" {
		return nil
	}
	runs, err := runStore.ListExecutionRunsBySession(ctx, childSessionID, childRunFinalizeLimit)
	if err != nil {
		return fmt.Errorf("supervision: list child execution runs: %w", err)
	}
	status := childRunTerminalStatus(childStatus)
	for _, run := range runs {
		if run.Active() {
			if _, err := runStore.MarkExecutionRunTerminal(ctx, run.RunID, status, "", "", now); err != nil {
				return fmt.Errorf("supervision: finalize child execution run %s: %w", run.RunID, err)
			}
		}
		// The child session is terminal, so the live-condition alerts this run
		// projected (progress_stalled and friends) are stale (plan §4.3).
		// Converging already-terminal runs too repairs rows that were written
		// before this path existed; a resolution recorded earlier is never
		// rewritten because ConvergeRunAlerts only touches unresolved rows.
		if _, err := ConvergeRunAlerts(ctx, store, run.RootSessionID, run.RunID, status, now); err != nil {
			return fmt.Errorf("supervision: converge child run alerts %s: %w", run.RunID, err)
		}
	}
	return nil
}

// finalizeChildExecutionRunGeneration terminalizes exactly one named run and
// only when the captured identity still matches the durable generation. A
// reused session with a newer attempt/fence fails closed, so a stale terminal
// event cannot close the run that replaced it. Alert convergence is kept for
// the matched run only.
func finalizeChildExecutionRunGeneration(
	ctx context.Context, store Store, childSessionID, runID string,
	expectedAttempt int, expectedFencingToken int64, childStatus string, now time.Time,
) error {
	runStore, ok := store.(ExecutionRunStore)
	if !ok {
		return nil
	}
	childSessionID = strings.TrimSpace(childSessionID)
	runID = strings.TrimSpace(runID)
	if childSessionID == "" || runID == "" {
		return nil
	}
	run, err := runStore.GetExecutionRun(ctx, runID)
	if errors.Is(err, ErrRunNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("supervision: load completion run %s: %w", runID, err)
	}
	if strings.TrimSpace(run.SessionID) != childSessionID {
		return nil
	}
	if expectedAttempt > 0 && run.Attempt != expectedAttempt {
		return nil
	}
	if expectedFencingToken > 0 && run.FencingToken != expectedFencingToken {
		return nil
	}
	status := childRunTerminalStatus(childStatus)
	if run.Active() {
		if _, err := runStore.MarkExecutionRunTerminal(ctx, run.RunID, status, "", "", now); err != nil {
			return fmt.Errorf("supervision: finalize completion run %s: %w", run.RunID, err)
		}
	}
	if _, err := ConvergeRunAlerts(ctx, store, run.RootSessionID, run.RunID, status, now); err != nil {
		return fmt.Errorf("supervision: converge completion run alerts %s: %w", run.RunID, err)
	}
	return nil
}

// childRunFinalizeLimit bounds the per-child run lookup; a child session
// normally owns exactly one registration run plus retries.
const childRunFinalizeLimit = 16

// childRunTerminalStatus maps a terminal child session status onto the
// execution-run status vocabulary (doc 5.3). The child-status word list lives
// in one place (ClassifyChildCompletion); this only maps class -> run status.
func childRunTerminalStatus(childStatus string) string {
	switch subagentbatch.ClassifyChildCompletion(childStatus) {
	case subagentbatch.ChildCompletionFailed:
		return RunStatusFailed
	case subagentbatch.ChildCompletionCanceled:
		return RunStatusCanceled
	default:
		return RunStatusSucceeded
	}
}

func lifecycleVersion(status string) int64 {
	var version int64 = 1
	for _, r := range status {
		version = version*31 + int64(r)
	}
	if version < 0 {
		return -version
	}
	if version == 0 {
		return 1
	}
	return version
}
