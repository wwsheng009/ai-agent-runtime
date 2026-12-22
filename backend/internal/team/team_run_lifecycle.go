package team

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// IsTeamRunTerminalProjectionEvent identifies durable events that can advance
// the product Run, including summaries which arrive after the Team stopped.
func IsTeamRunTerminalProjectionEvent(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "team.completed", "team.summary", "team.summary.failed":
		return true
	default:
		return false
	}
}

// SyncTeamRunTerminalState advances the same Team Run row's terminal lifecycle
// fields from its durable terminal event and summary state. It is safe to
// replay for every terminal lifecycle event.
func (s *SQLiteStore) SyncTeamRunTerminalState(ctx context.Context, runID string) error {
	if s == nil {
		return fmt.Errorf("team store is not initialized")
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return fmt.Errorf("run id is required")
	}
	if err := s.ensure(); err != nil {
		return err
	}

	return s.WithImmediateTx(ctx, func(tx *sql.Tx) error {
		var (
			currentRunID    string
			status          string
			currentPhase    string
			currentSummary  string
			currentEventSeq int64
			currentTerminal sql.NullString
			updatedRaw      string
		)
		err := tx.QueryRowContext(ctx, `
			SELECT id, status, phase, summary_state, event_seq, terminal_at, updated_at
			`+terminalRunByTeamSQL, runID).Scan(
			&currentRunID,
			&status,
			&currentPhase,
			&currentSummary,
			&currentEventSeq,
			&currentTerminal,
			&updatedRaw,
		)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return fmt.Errorf("load Team Run for terminal projection: %w", err)
		}
		if !IsTerminalTeamStatus(TeamStatus(status)) {
			return nil
		}
		var eventSeq int64
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(MAX(seq), 0) FROM team_run_events WHERE run_id = ?
		`, runID).Scan(&eventSeq); err != nil {
			return fmt.Errorf("load terminal Team event sequence: %w", err)
		}
		ref := TeamRunTerminalRef{RunID: currentRunID, TeamID: runID}
		summaryState, err := ref.summaryStateTx(ctx, tx, TeamStatus(status))
		if err != nil {
			return err
		}
		if currentPhase == TeamRunPhaseTerminal &&
			currentSummary == summaryState &&
			currentEventSeq >= eventSeq &&
			currentTerminal.Valid &&
			strings.TrimSpace(currentTerminal.String) != "" {
			return nil
		}

		terminalAt := strings.TrimSpace(updatedRaw)
		if terminalAt == "" {
			terminalAt = formatTime(time.Now().UTC())
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE team_runs
			SET phase = ?, event_seq = CASE WHEN event_seq < ? THEN ? ELSE event_seq END,
				summary_state = ?, version = version + 1, terminal_at = COALESCE(terminal_at, ?),
				updated_at = ?
			WHERE id = ?
		`, TeamRunPhaseTerminal, eventSeq, eventSeq, summaryState, terminalAt, terminalAt, runID); err != nil {
			return fmt.Errorf("project terminal Team state into Team Run: %w", err)
		}
		return nil
	})
}

// Stay inside the projection transaction: a store-level lookup could block
// on this writer or observe a different high-water mark.
func (ref TeamRunTerminalRef) summaryStateTx(ctx context.Context, tx *sql.Tx, status TeamStatus) (string, error) {
	if status == TeamStatusCanceled {
		event, err := scanTeamEventRecord(ref.TeamID, tx.QueryRowContext(ctx, `
			SELECT seq, type, payload_json, created_at FROM team_run_events
			WHERE run_id = ? AND type = 'team.run.canceled'
			ORDER BY seq ASC LIMIT 1
		`, ref.TeamID))
		if err != nil {
			return "", err
		}
		if event != nil {
			_, err := ref.validateCancellationEvent(event)
			return TeamRunSummaryNotApplicable, err
		}
	}
	event, err := latestTeamSummaryEvent(ctx, tx, ref.TeamID)
	if err != nil {
		return "", err
	}
	return summarySnapshot(status, event).State, nil
}

var _ TeamRunLifecycleSynchronizer = (*SQLiteStore)(nil)
