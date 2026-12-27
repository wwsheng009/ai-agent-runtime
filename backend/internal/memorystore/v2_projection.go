package memorystore

import (
	"context"
	"slices"
	"time"
)

// ProjectionSources is the bounded dependency set for one rendered block.
// Summary and Core have their own source gates; neither is an ordinary row.
type ProjectionSources struct {
	Records         []ProjectionRecord `json:"records,omitempty"`
	SummaryID       string             `json:"summary_id,omitempty"`
	SummaryRevision int64              `json:"summary_revision,omitempty"`
	SummarySources  []string           `json:"summary_sources,omitempty"`
	CoreID          string             `json:"core_id,omitempty"`
	CoreVersion     int64              `json:"core_version,omitempty"`
}

type ProjectionRecord struct {
	ID        string    `json:"id"`
	Revision  int64     `json:"revision"`
	Freshness Freshness `json:"freshness"`
}

// ProjectionCurrent rechecks only selected keys, never repeats ranking or
// writes a recall trace on a continuation. Any uncertain result fails closed.
func (s *Store) ProjectionCurrent(ctx context.Context, src ProjectionSources) bool {
	if !s.V2InjectionEnabled() {
		return false
	}
	now := time.Now().UTC()
	if _, err := s.resolveScopeContext(ctx); err != nil {
		return false
	}
	if src.CoreID != "" {
		core, err := s.getActiveCoreAt(ctx, ScopeProject, "", now)
		if err != nil || core.ID != src.CoreID || core.Version != src.CoreVersion {
			return false
		}
	}
	if src.SummaryID != "" {
		summary, err := s.GatedActiveSummary(ctx, now)
		if err != nil || summary == nil || summary.ID != src.SummaryID ||
			summary.Revision != src.SummaryRevision || !slices.Equal(summary.RecordIDs, src.SummarySources) {
			return false
		}
	}
	ids := make([]string, 0, len(src.Records))
	for _, ref := range src.Records {
		ids = append(ids, ref.ID)
	}
	rows := s.currentProjectionRecords(ctx, ids, now)
	for _, ref := range src.Records {
		row, ok := rows[ref.ID]
		if !ok || ref.Revision <= 0 || row.Revision != ref.Revision || row.Freshness != ref.Freshness {
			return false
		}
	}
	return len(ids) > 0 || src.CoreID != "" || src.SummaryID != ""
}

// CurrentReadIDs excludes revoked/deleted records even if a read succeeded
// before the provider started generating the answer.
func (s *Store) CurrentReadIDs(ctx context.Context, ids []string) []string {
	rows := s.currentProjectionRecords(ctx, ids, time.Now().UTC())
	var current []string
	for _, id := range ids {
		if _, ok := rows[id]; ok {
			current = append(current, id)
		}
	}
	return current
}

func (s *Store) currentProjectionRecords(ctx context.Context, ids []string, now time.Time) map[string]Record {
	if len(ids) == 0 {
		return nil
	}
	db, err := s.ensureV2()
	if err != nil {
		return nil
	}
	rows, err := s.visibleRecordsByID(ctx, db, ids, now)
	if err != nil {
		return nil
	}
	records := make([]Record, 0, len(rows))
	for _, row := range rows {
		records = append(records, row)
	}
	eligible, _, err := s.classifyInjectableRecords(ctx, db, records, now)
	if err != nil {
		return nil
	}
	clear(rows)
	for i, record := range eligible {
		if record.IsHandoff() {
			times, err := s.handoffSourceTimes(ctx, db, eligible, []int{i}, nil, now)
			at := times[record.ID]
			if err != nil || at.After(now) || !at.Add(handoffTTL).After(now) ||
				record.CreatedAt.After(now) || !record.CreatedAt.Add(handoffTTL).After(now) {
				continue
			}
		}
		rows[record.ID] = record
	}
	return rows
}
