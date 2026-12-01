package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// TeamRunEffectiveSettingsReader is an optional store capability used by
// legacy-compatible control paths (for example task retry and mailbox send)
// that need the frozen product settings without loading the full Run.
type TeamRunEffectiveSettingsReader interface {
	TeamRunEffectiveSettingsForLegacyTeam(ctx context.Context, legacyTeamID string) (*TeamRunEffectiveSettings, error)
}

func (s *SQLiteStore) TeamRunEffectiveSettingsForLegacyTeam(ctx context.Context, legacyTeamID string) (*TeamRunEffectiveSettings, error) {
	legacyTeamID = strings.TrimSpace(legacyTeamID)
	if legacyTeamID == "" {
		return nil, nil
	}
	if s == nil {
		return nil, fmt.Errorf("team store is not initialized")
	}
	if skip, err := s.ensureForRead(); err != nil {
		return nil, err
	} else if skip {
		return nil, nil
	}
	db, err := s.dbHandle()
	if err != nil {
		return nil, err
	}
	var (
		raw      string
		checksum string
	)
	err = db.QueryRowContext(ctx, `
		SELECT config_snapshot_json, snapshot_checksum
		FROM team_runs
		WHERE legacy_team_id = ?
		ORDER BY created_at ASC, id ASC
		LIMIT 1
	`, legacyTeamID).Scan(&raw, &checksum)
	if err != nil {
		if err == sql.ErrNoRows || strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return nil, nil
		}
		return nil, fmt.Errorf("load Team Run effective settings: %w", err)
	}
	if digestTeamResource([]byte(raw)) != strings.TrimSpace(checksum) {
		return nil, ErrTeamRunSnapshotCorrupt
	}
	var envelope teamRunSnapshotEnvelope
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		return nil, fmt.Errorf("%w: decode effective settings snapshot: %v", ErrTeamRunSnapshotCorrupt, err)
	}
	if !isSupportedTeamRunSnapshotSchema(envelope.SchemaVersion) {
		return nil, fmt.Errorf("%w: unsupported snapshot schema", ErrTeamRunSnapshotCorrupt)
	}
	if envelope.EffectiveSettings == nil {
		return nil, nil
	}
	return envelope.EffectiveSettings, nil
}

var _ TeamRunEffectiveSettingsReader = (*SQLiteStore)(nil)
