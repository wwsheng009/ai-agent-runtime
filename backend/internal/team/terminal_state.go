package team

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/agentcontrol"
)

// TerminalTeamServices groups collaborators used to reconcile team terminal state.
type TerminalTeamServices struct {
	Store               Store
	Planner             *LeadPlanner
	Mailbox             *MailboxService
	Events              *TeamEventBus
	IgnoreBusyTeammates bool
	// OnTerminal is notified once the outcome and its summary (or explicit
	// cancellation) are persisted. It runs outside the summary lock. The callback is
	// required to be idempotent: a later reconciliation of an already
	// terminal Team reports the same outcome again, and the host dedupes by
	// its own stable message id instead of relying on this hook firing once.
	OnTerminal TerminalTeamReportFunc
}

// TerminalTeamReportFunc receives the durable terminal outcome of one Team.
// It carries the Team-level result only: internal tasks, leases and node state
// stay inside the Team.
type TerminalTeamReportFunc func(ctx context.Context, teamID string, result TerminalTeamResult)

// TerminalTeamResult captures the outcome of a terminal-state reconciliation.
type TerminalTeamResult struct {
	Terminal              bool
	Transition            bool
	Status                TeamStatus
	Summary               string
	SummarySource         string
	SummaryUsedFallback   bool
	SummaryFallbackReason string
	SummaryTraceID        string
	SummaryErrorType      string
	SummaryErrorMetadata  map[string]interface{}
}

var terminalSummaryLocks sync.Map

// ReconcileTerminalTeamState updates a team to a terminal state once no active tasks remain.
func ReconcileTerminalTeamState(ctx context.Context, services TerminalTeamServices, teamID string) (*TerminalTeamResult, error) {
	if services.Store == nil {
		return nil, fmt.Errorf("team store is not configured")
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return nil, fmt.Errorf("team id is required")
	}
	dependencyFailures, err := ReconcileFailedTaskDependencies(ctx, services.Store, teamID)
	if err != nil {
		return nil, err
	}
	publishDependencyFailureEvents(services.Events, teamID, dependencyFailures)
	if sqliteStore, ok := services.Store.(*SQLiteStore); ok {
		return reconcileTerminalTeamStateSQLite(ctx, sqliteStore, services, teamID)
	}

	current, err := services.Store.GetTeam(ctx, teamID)
	if err != nil {
		return nil, err
	}
	if IsTerminalTeamStatus(currentTeamStatus(current)) {
		return finalizeTerminalTeamState(ctx, services, teamID, &TerminalTeamResult{
			Terminal:   true,
			Transition: false,
			Status:     current.Status,
		}, nil)
	}
	if currentTeamStatus(current) == TeamStatusPaused {
		return &TerminalTeamResult{
			Terminal:   false,
			Transition: false,
			Status:     TeamStatusPaused,
		}, nil
	}

	active, err := services.Store.ListTasks(ctx, TaskFilter{
		TeamID: teamID,
		Status: []TaskStatus{TaskStatusPending, TaskStatusReady, TaskStatusRunning, TaskStatusBlocked, TaskStatusReclaimPending},
	})
	if err != nil {
		return nil, err
	}
	if len(active) > 0 {
		return &TerminalTeamResult{Terminal: false}, nil
	}
	if !services.IgnoreBusyTeammates {
		if busy, err := hasBusyTeammates(ctx, services.Store, teamID); err != nil {
			return nil, err
		} else if busy {
			return &TerminalTeamResult{Terminal: false}, nil
		}
	}

	allTasks, err := services.Store.ListTasks(ctx, TaskFilter{TeamID: teamID})
	if err != nil {
		return nil, err
	}
	if len(allTasks) == 0 {
		return &TerminalTeamResult{Terminal: false}, nil
	}

	status := terminalStatusForTasks(allTasks)

	if current != nil && current.Status == status {
		return &TerminalTeamResult{
			Terminal:   true,
			Transition: false,
			Status:     status,
		}, nil
	}

	if err := services.Store.UpdateTeamStatus(ctx, teamID, status); err != nil {
		return nil, err
	}
	completed := terminalCompletionEvent(teamID, status)
	if _, err := services.Store.AppendTeamEvent(ctx, completed); err != nil {
		return nil, fmt.Errorf("persist team.completed: %w", err)
	}
	services.Events.Publish(completed)

	result := &TerminalTeamResult{
		Terminal:   true,
		Transition: true,
		Status:     status,
	}
	return finalizeTerminalTeamState(ctx, services, teamID, result, allTasks)
}

func terminalCompletionEvent(teamID string, status TeamStatus) TeamEvent {
	return TeamEvent{
		Type:      "team.completed",
		TeamID:    teamID,
		Timestamp: time.Now().UTC(),
		Payload:   map[string]interface{}{"status": string(status)},
	}
}

func reconcileTerminalTeamStateSQLite(ctx context.Context, store *SQLiteStore, services TerminalTeamServices, teamID string) (*TerminalTeamResult, error) {
	var (
		result    *TerminalTeamResult
		completed TeamEvent
		wake      agentcontrol.WakeEvent
	)
	err := retryTerminalWrite(ctx, func() error {
		result = &TerminalTeamResult{}
		return store.WithImmediateTx(ctx, func(tx *sql.Tx) error {
			currentStatus, err := loadTeamStatusTx(ctx, tx, teamID)
			if err != nil {
				return err
			}
			if IsTerminalTeamStatus(currentStatus) {
				result.Terminal = true
				result.Transition = false
				result.Status = currentStatus
				return nil
			}
			if currentStatus == TeamStatusPaused {
				result.Terminal = false
				result.Transition = false
				result.Status = currentStatus
				return nil
			}

			activeCount, err := countTasksByStatusTx(ctx, tx, teamID, TaskStatusPending, TaskStatusReady, TaskStatusRunning, TaskStatusBlocked, TaskStatusReclaimPending)
			if err != nil {
				return err
			}
			if activeCount > 0 {
				result.Terminal = false
				return nil
			}
			if !services.IgnoreBusyTeammates {
				busyCount, err := countTeammatesByStateTx(ctx, tx, teamID, TeammateStateBusy)
				if err != nil {
					return err
				}
				if busyCount > 0 {
					result.Terminal = false
					return nil
				}
			}

			taskCount, err := countTeamTasksTx(ctx, tx, teamID)
			if err != nil {
				return err
			}
			if taskCount == 0 {
				result.Terminal = false
				return nil
			}

			failedCount, err := countTasksByStatusTx(ctx, tx, teamID, TaskStatusFailed)
			if err != nil {
				return err
			}
			doneCount, err := countTasksByStatusTx(ctx, tx, teamID, TaskStatusDone)
			if err != nil {
				return err
			}
			canceledCount, err := countTasksByStatusTx(ctx, tx, teamID, TaskStatusCancelled)
			if err != nil {
				return err
			}

			status := terminalStatusFromCounts(doneCount, failedCount, canceledCount, taskCount)
			failedGates, err := countFailedTeamRunGatesTx(ctx, tx, teamID)
			if err != nil {
				return err
			}
			if failedGates > 0 {
				if doneCount > 0 {
					status = TeamStatusPartiallyCompleted
				} else {
					status = TeamStatusFailed
				}
			}

			if currentStatus == status {
				result.Terminal = true
				result.Transition = false
				result.Status = status
				return nil
			}

			if _, err := tx.ExecContext(ctx, `
				UPDATE team_runs SET status = ?, updated_at = ? WHERE id = ?
			`, string(status), formatTime(time.Now().UTC()), teamID); err != nil {
				return fmt.Errorf("update Team Run runtime status: %w", err)
			}
			result.Terminal = true
			result.Transition = true
			result.Status = status
			// A failed event insert must leave the Team schedulable. Never
			// publish a transition that cannot be replayed from the store.
			completed = terminalCompletionEvent(teamID, status)
			_, wake, err = appendTeamRunEventTx(ctx, tx, completed)
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	if result.Transition {
		store.notifyAgentControlWakeWatchers(wake)
		services.Events.Publish(completed)
	}
	return finalizeTerminalTeamState(ctx, services, teamID, result, nil)
}

// Retry only short SQLite writes. In particular, never resubmit a lead
// prompt in response to contention while committing its generated summary.
func retryTerminalWrite(ctx context.Context, write func() error) error {
	for attempt := 1; ; attempt++ {
		err := write()
		if err == nil || !IsSQLiteLockError(err) || attempt >= 8 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * 10 * time.Millisecond):
		}
	}
}

func hasBusyTeammates(ctx context.Context, store Store, teamID string) (bool, error) {
	teammates, err := store.ListTeammates(ctx, teamID)
	if err != nil {
		return false, err
	}
	for _, teammate := range teammates {
		if teammate.State == TeammateStateBusy {
			return true, nil
		}
	}
	return false, nil
}

func countTasksByStatusTx(ctx context.Context, tx *sql.Tx, teamID string, statuses ...TaskStatus) (int, error) {
	if len(statuses) == 0 {
		return 0, nil
	}
	placeholders := make([]string, 0, len(statuses))
	args := make([]interface{}, 0, len(statuses)+2)
	args = append(args, agentcontrol.WorkflowSpawnTeam, teamID)
	for _, status := range statuses {
		placeholders = append(placeholders, "?")
		args = append(args, string(status))
	}
	row := tx.QueryRowContext(ctx, `
		SELECT COUNT(1)
		FROM agent_control_task_records
		WHERE workflow = ? AND team_id = ? AND status IN (`+strings.Join(placeholders, ",")+`)
	`, args...)
	var count int
	if err := row.Scan(&count); err != nil {
		return 0, fmt.Errorf("count team tasks: %w", err)
	}
	return count, nil
}

func countTeamTasksTx(ctx context.Context, tx *sql.Tx, teamID string) (int, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT COUNT(1)
		FROM agent_control_task_records
		WHERE workflow = ? AND team_id = ?
	`, agentcontrol.WorkflowSpawnTeam, teamID)
	var count int
	if err := row.Scan(&count); err != nil {
		return 0, fmt.Errorf("count team tasks: %w", err)
	}
	return count, nil
}

func countTeammatesByStateTx(ctx context.Context, tx *sql.Tx, teamID string, states ...TeammateState) (int, error) {
	if len(states) == 0 {
		return 0, nil
	}
	placeholders := make([]string, 0, len(states))
	args := make([]interface{}, 0, len(states)+1)
	args = append(args, teamID)
	for _, state := range states {
		placeholders = append(placeholders, "?")
		args = append(args, string(state))
	}
	row := tx.QueryRowContext(ctx, `
		SELECT COUNT(1)
		FROM team_run_workers
		WHERE run_id = ? AND state IN (`+strings.Join(placeholders, ",")+`)
	`, args...)
	var count int
	if err := row.Scan(&count); err != nil {
		return 0, fmt.Errorf("count teammates: %w", err)
	}
	return count, nil
}

func loadTeamStatusTx(ctx context.Context, tx *sql.Tx, teamID string) (TeamStatus, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT status
		FROM team_runs
		WHERE id = ? AND started_at IS NOT NULL
	`, teamID)
	var status string
	if err := row.Scan(&status); err != nil {
		if err == sql.ErrNoRows {
			return "", nil
		}
		return "", fmt.Errorf("load team status: %w", err)
	}
	return TeamStatus(status), nil
}

func currentTeamStatus(record *Team) TeamStatus {
	if record == nil {
		return ""
	}
	return record.Status
}

func finalizeTerminalTeamState(ctx context.Context, services TerminalTeamServices, teamID string, result *TerminalTeamResult, tasks []Task) (_ *TerminalTeamResult, err error) {
	if result == nil || !result.Terminal {
		return result, nil
	}
	// The reporter is registered before the summary lock so it runs after the
	// lock is released, and it is skipped when reconciliation failed: a
	// half-resolved summary must never reach the parent as a terminal report.
	var explicitCancel bool
	defer func() {
		if err == nil && (explicitCancel || result.Summary != "") {
			notifyTerminalTeamReport(ctx, services, teamID, result)
		}
	}()
	unlock := lockTerminalTeamSummary(teamID)
	defer unlock()
	summary, err := ReadTeamSummary(ctx, services.Store, teamID, result.Status)
	if err != nil {
		return nil, err
	}
	explicitCancel = summary.ExplicitCancellation()
	if explicitCancel {
		// Re-deliver the control event without starting a lead turn.
		return result, nil
	}
	if !adoptTerminalSummary(result, summary) {
		if tasks == nil {
			var err error
			tasks, err = services.Store.ListTasks(ctx, TaskFilter{TeamID: teamID})
			if err != nil {
				return nil, err
			}
		}

		budgetExhausted := false
		if reader, ok := services.Store.(TeamRunBudgetReader); ok {
			if budget, budgetErr := reader.GetTeamRunBudgetForRun(ctx, teamID); budgetErr == nil && budget != nil {
				budgetExhausted = budget.Exhausted
			}
		}
		var summaryResult *FinalSummaryResult
		var failure map[string]interface{}
		if budgetExhausted {
			summaryResult = terminalFallbackSummary(teamID, tasks, FinalSummaryFallbackBudgetExhausted)
		} else if services.Planner != nil {
			generated, err := services.Planner.FinalSummaryDetailed(ctx, teamID)
			if err != nil {
				summaryResult = terminalFallbackSummary(teamID, tasks, FinalSummaryFallbackLeadSessionError)
				applyFinalSummarySessionError(summaryResult, err)
			} else {
				summaryResult = generated
			}
		} else {
			summaryResult = terminalFallbackSummary(teamID, tasks, FinalSummaryFallbackPlannerNotConfigured)
		}
		if summaryResult == nil || strings.TrimSpace(summaryResult.Summary) == "" {
			summaryResult = terminalFallbackSummary(teamID, tasks, FinalSummaryFallbackLeadOutputEmpty)
		}
		if summaryResult.HasSessionError() {
			// Providers need not classify errors. The fallback must not erase
			// the failure just because its event is committed last.
			if strings.TrimSpace(summaryResult.ErrorType) == "" {
				summaryResult.ErrorType = FinalSummaryFallbackLeadSessionError
			}
			failure = BuildFinalSummaryFailurePayload(summaryResult, summaryResult.SessionError)
		}

		payload := BuildFinalSummaryEventPayload(summaryResult)
		appendTerminalOutcomePayload(payload, result.Status, tasks)
		written, err := persistTerminalSummary(ctx, services, teamID, result, failure, payload)
		if err != nil {
			return nil, err
		}
		if !written {
			// A concurrent writer won. Its outcome is now in result.
			return result, nil
		}
		applyTerminalTeamSummaryResult(result, summaryResult)
		if services.Mailbox != nil {
			_, _ = services.Mailbox.Send(ctx, MailMessage{
				TeamID:    teamID,
				FromAgent: "lead",
				ToAgent:   "*",
				Kind:      "done",
				Body:      result.Summary,
				Metadata:  payload,
			})
		}
	}
	return result, nil
}

func notifyTerminalTeamReport(ctx context.Context, services TerminalTeamServices, teamID string, result *TerminalTeamResult) {
	if services.OnTerminal == nil || result == nil || !result.Terminal {
		return
	}
	services.OnTerminal(ctx, strings.TrimSpace(teamID), *result)
}

func lockTerminalTeamSummary(teamID string) func() {
	key := strings.TrimSpace(teamID)
	value, _ := terminalSummaryLocks.LoadOrStore(key, &sync.Mutex{})
	mutex := value.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock
}

func terminalFallbackSummary(teamID string, tasks []Task, reason string) *FinalSummaryResult {
	return &FinalSummaryResult{
		Summary:        buildSummaryFallback(teamID, tasks),
		SummarySource:  FinalSummarySourceFallback,
		UsedFallback:   true,
		FallbackReason: strings.TrimSpace(reason),
	}
}

// A failure settles generation even without usable text. Never promote the
// diagnostic's payload to a final summary or retry it merely by observing it.
func adoptTerminalSummary(result *TerminalTeamResult, summary TeamSummarySnapshot) bool {
	if summary.Event == nil || (summary.Text == "" && summary.State != TeamRunSummaryFailed) {
		return false
	}
	payload := summary.Event.Payload
	result.Summary = summary.Text
	result.SummarySource, _ = payload["summary_source"].(string)
	result.SummaryUsedFallback, _ = payload["used_fallback"].(bool)
	result.SummaryFallbackReason, _ = payload["fallback_reason"].(string)
	result.SummaryTraceID, _ = payload["trace_id"].(string)
	result.SummaryErrorType, _ = payload["error_type"].(string)
	return true
}

// persistTerminalSummary commits a generated summary (and its optional failure
// diagnostic) before publishing either event. Only the winning writer sends
// done mail. The host can stop the loop as soon as it observes team.completed,
// so give the final write its own bounded lifetime.
func persistTerminalSummary(ctx context.Context, services TerminalTeamServices, teamID string, result *TerminalTeamResult, failure, payload map[string]interface{}) (bool, error) {
	ctx, cancel := context.WithTimeout(DetachedTaskExecutionContext(ctx), 5*time.Second)
	defer cancel()
	now := time.Now().UTC()
	var events []TeamEvent
	if failure != nil {
		events = append(events, TeamEvent{Type: "team.summary.failed", TeamID: teamID, Payload: failure, Timestamp: now})
	}
	events = append(events, TeamEvent{Type: "team.summary", TeamID: teamID, Payload: payload, Timestamp: now})

	if store, ok := services.Store.(*SQLiteStore); ok {
		var wakes []agentcontrol.WakeEvent
		err := retryTerminalWrite(ctx, func() error {
			wakes = wakes[:0]
			return store.WithImmediateTx(ctx, func(tx *sql.Tx) error {
				// The in-process lock cannot protect us from another host
				// committing a summary while the lead prompt was in flight.
				latest, err := latestTeamSummaryEvent(ctx, tx, teamID)
				if err != nil {
					return fmt.Errorf("check committed terminal summary: %w", err)
				}
				if adoptTerminalSummary(result, summarySnapshot(result.Status, latest)) {
					return nil
				}
				for _, event := range events {
					_, wake, err := appendTeamRunEventTx(ctx, tx, event)
					if err != nil {
						return fmt.Errorf("persist %s: %w", event.Type, err)
					}
					wakes = append(wakes, wake)
				}
				return nil
			})
		})
		if err != nil || len(wakes) == 0 {
			return false, err
		}
		for _, wake := range wakes {
			store.notifyAgentControlWakeWatchers(wake)
		}
	} else {
		for _, event := range events {
			if _, err := services.Store.AppendTeamEvent(ctx, event); err != nil {
				return false, fmt.Errorf("persist %s: %w", event.Type, err)
			}
		}
	}
	for _, event := range events {
		services.Events.Publish(event)
	}
	return true, nil
}

func applyTerminalTeamSummaryResult(target *TerminalTeamResult, summaryResult *FinalSummaryResult) {
	if target == nil || summaryResult == nil {
		return
	}
	target.Summary = strings.TrimSpace(summaryResult.Summary)
	target.SummarySource = strings.TrimSpace(summaryResult.SummarySource)
	target.SummaryUsedFallback = summaryResult.UsedFallback
	target.SummaryFallbackReason = strings.TrimSpace(summaryResult.FallbackReason)
	target.SummaryTraceID = strings.TrimSpace(summaryResult.TraceID)
	target.SummaryErrorType = strings.TrimSpace(summaryResult.ErrorType)
	target.SummaryErrorMetadata = summaryResult.CloneErrorMetadata()
}

// IsSQLiteLockError reports whether err represents a transient SQLite lock failure.
func IsSQLiteLockError(err error) bool {
	message := strings.ToLower(strings.TrimSpace(errorString(err)))
	return strings.Contains(message, "database is locked") ||
		strings.Contains(message, "database table is locked")
}
