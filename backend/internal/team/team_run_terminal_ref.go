package team

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// TeamRunTerminalRef is the minimal Team Run identity a host needs to deliver
// one terminal Team report to a parent mailbox. It is intentionally narrow:
// the Team task graph, leases and node state never travel with the report.
type TeamRunTerminalRef struct {
	RunID           string
	TeamID          string
	SourceSessionID string
	Status          string
	Goal            string
	Version         int64
	EventSeq        int64
	TerminalAt      *time.Time
}

// TeamRunTerminalRefReader resolves the Team Run for a runtime execution ID.
// Stores without product Runs simply do not implement it.
type TeamRunTerminalRefReader interface {
	GetTeamRunTerminalRef(ctx context.Context, teamID string) (*TeamRunTerminalRef, error)
}

var _ TeamRunTerminalRefReader = (*SQLiteStore)(nil)

// CancellationEvent distinguishes a committed product cancel from a Team
// canceled by task outcomes. Only the former is final without a summary.
func (ref *TeamRunTerminalRef) CancellationEvent(ctx context.Context, store Store) (*TeamEventRecord, error) {
	if ref == nil || ref.RunID == "" || store == nil {
		return nil, nil
	}
	events, err := store.ListTeamEvents(ctx, TeamEventFilter{
		TeamID: ref.TeamID, EventType: "team.run.canceled", Limit: 1,
	})
	if err != nil || len(events) == 0 {
		return nil, err
	}
	return ref.validateCancellationEvent(&events[0])
}

func (ref *TeamRunTerminalRef) validateCancellationEvent(event *TeamEventRecord) (*TeamEventRecord, error) {
	if event == nil {
		return nil, nil
	}
	if event.Seq <= 0 || event.TeamID != ref.TeamID || event.Type != "team.run.canceled" || event.Payload["run_id"] != ref.RunID {
		// Conflicting legacy bindings must not authorize a report to either
		// parent or trigger a new lead turn for an ambiguous cancellation.
		return nil, fmt.Errorf("invalid cancellation event for Team Run %q", ref.RunID)
	}
	return event, nil
}

// IsExplicitTeamRunCancellation checks durable evidence independently of a
// caller's current event page. Legacy Teams have no product cancellation.
func IsExplicitTeamRunCancellation(ctx context.Context, store Store, teamID string) (bool, error) {
	reader, ok := store.(TeamRunTerminalRefReader)
	if !ok {
		return false, nil
	}
	ref, err := reader.GetTeamRunTerminalRef(ctx, teamID)
	if err != nil {
		return false, err
	}
	event, err := ref.CancellationEvent(ctx, store)
	return event != nil, err
}

// The Run ID is also the runtime execution ID, so terminal reads address the
// durable Run row directly.
const terminalRunByTeamSQL = `
	FROM team_runs
	WHERE id = ?
	LIMIT 1`

// GetTeamRunTerminalRef returns the Run selected by SyncTeamRunTerminalState.
func (s *SQLiteStore) GetTeamRunTerminalRef(ctx context.Context, teamID string) (*TeamRunTerminalRef, error) {
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	var (
		ref        TeamRunTerminalRef
		sessionID  sql.NullString
		terminalAt sql.NullString
	)
	err = db.QueryRowContext(ctx, `
		SELECT id, source_session_id, status, goal, version, event_seq, terminal_at
		`+terminalRunByTeamSQL, teamID).Scan(
		&ref.RunID,
		&sessionID,
		&ref.Status,
		&ref.Goal,
		&ref.Version,
		&ref.EventSeq,
		&terminalAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return nil, nil
		}
		return nil, fmt.Errorf("load Team Run terminal ref: %w", err)
	}
	ref.TeamID = ref.RunID
	ref.SourceSessionID = strings.TrimSpace(sessionID.String)
	if terminalAt.Valid && strings.TrimSpace(terminalAt.String) != "" {
		parsed := parseTime(terminalAt.String)
		if !parsed.IsZero() {
			ref.TerminalAt = &parsed
		}
	}
	return &ref, nil
}

// ReadTeamRunTerminalRef resolves a Team Run reference from the durable Run.
// Stores without Team Run resources return no reference.
func ReadTeamRunTerminalRef(ctx context.Context, store Store, teamID string) (*TeamRunTerminalRef, error) {
	teamID = strings.TrimSpace(teamID)
	if store == nil || teamID == "" {
		return nil, nil
	}
	reader, ok := store.(TeamRunTerminalRefReader)
	if !ok {
		return nil, nil
	}
	return reader.GetTeamRunTerminalRef(ctx, teamID)
}
