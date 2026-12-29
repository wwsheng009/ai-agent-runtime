package usageanalytics

import (
	"encoding/json"
	"fmt"
	"strings"

	cacheanalytics "github.com/wwsheng009/ai-agent-runtime/internal/cacheanalytics"
)

type ModelRequestCount struct {
	Provider string
	Model    string
	Count    int
}

// RecentModelRequestCounts reconstructs legacy progress without decoding
// full request payloads. Only the session's own successful agent steps count;
// unlike cost reports, this must never roll descendant sessions into a parent.
func (s *Store) RecentModelRequestCounts(sessionID string, limit int) ([]ModelRequestCount, error) {
	if s == nil || strings.TrimSpace(sessionID) == "" || limit <= 0 {
		return nil, nil
	}
	rows, ok, err := s.query(`
		SELECT provider, model, COUNT(*) FROM (
			SELECT provider, model FROM usage_requests
			WHERE session_id = ? AND success = 1 AND step > 0
			ORDER BY started_at_unix_nano DESC, llm_request_id DESC LIMIT ?
		) GROUP BY provider, model
	`, sessionID, limit)
	if err != nil || !ok {
		return nil, err
	}
	defer rows.Close()
	var result []ModelRequestCount
	for rows.Next() {
		var entry ModelRequestCount
		if err := rows.Scan(&entry.Provider, &entry.Model, &entry.Count); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

// LoadSessionRequests replays terminal request rows from usage_requests for
// cache analytics. cache_requests is a mirror of this table; the local cache
// service can therefore read the canonical analytics store instead of keeping a
// second copy of every request. Rows that are not valid CacheRequestRecord JSON
// are skipped, matching the old mirror's per-row degradation.
func (s *Store) LoadSessionRequests(sessionID string) ([]cacheanalytics.CacheRequestRecord, error) {
	if s == nil {
		return nil, fmt.Errorf("usage analytics store is not initialized")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return []cacheanalytics.CacheRequestRecord{}, nil
	}
	rows, ok, err := s.query(`
		SELECT record_json FROM usage_requests
		WHERE session_id = ? OR root_session_id = ?
		ORDER BY started_at_unix_nano ASC, llm_request_id ASC
	`, sessionID, sessionID)
	if err != nil {
		return nil, fmt.Errorf("load usage requests for session %s: %w", sessionID, err)
	}
	if !ok {
		return []cacheanalytics.CacheRequestRecord{}, nil
	}
	defer rows.Close()

	records := []cacheanalytics.CacheRequestRecord{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("scan usage request: %w", err)
		}
		if len(raw) == 0 {
			continue
		}
		var record cacheanalytics.CacheRequestRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			continue
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate usage requests: %w", err)
	}
	return records, nil
}
