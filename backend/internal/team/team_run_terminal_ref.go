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
	TerminalAt      *time.Time
}

// TeamRunTerminalRefReader resolves the Team Run behind a legacy Team id.
// Stores that cannot project Runs simply do not implement it.
type TeamRunTerminalRefReader interface {
	GetTeamRunTerminalRef(ctx context.Context, teamID string) (*TeamRunTerminalRef, error)
}

var _ TeamRunTerminalRefReader = (*SQLiteStore)(nil)

// GetTeamRunTerminalRef returns the newest Run bound to one legacy Team id.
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
		SELECT id, legacy_team_id, source_session_id, status, goal, version, terminal_at
		FROM team_runs
		WHERE legacy_team_id = ?
		ORDER BY created_at DESC, id DESC
		LIMIT 1
	`, teamID).Scan(
		&ref.RunID,
		&ref.TeamID,
		&sessionID,
		&ref.Status,
		&ref.Goal,
		&ref.Version,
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
	ref.SourceSessionID = strings.TrimSpace(sessionID.String)
	if terminalAt.Valid && strings.TrimSpace(terminalAt.String) != "" {
		parsed := parseTime(terminalAt.String)
		if !parsed.IsZero() {
			ref.TerminalAt = &parsed
		}
	}
	return &ref, nil
}

// ReadTeamRunTerminalRef resolves a Team Run reference through any Store. It
// prefers the Run projection and falls back to the legacy Team record, whose
// lead session is the closest durable parent identity available.
func ReadTeamRunTerminalRef(ctx context.Context, store Store, teamID string) (*TeamRunTerminalRef, error) {
	teamID = strings.TrimSpace(teamID)
	if store == nil || teamID == "" {
		return nil, nil
	}
	if reader, ok := store.(TeamRunTerminalRefReader); ok {
		ref, err := reader.GetTeamRunTerminalRef(ctx, teamID)
		if err != nil || ref != nil {
			return ref, err
		}
	}
	record, err := store.GetTeam(ctx, teamID)
	if err != nil || record == nil {
		return nil, err
	}
	return &TeamRunTerminalRef{
		TeamID:          strings.TrimSpace(record.ID),
		SourceSessionID: strings.TrimSpace(record.LeadSessionID),
		Status:          string(record.Status),
	}, nil
}
