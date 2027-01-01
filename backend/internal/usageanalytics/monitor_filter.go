package usageanalytics

import (
	"context"
	"encoding/json"
)

// One immutable, scoped selection for count, page, summary and dimensions.
// A JSON parameter avoids a variable-length SQL statement and SQLite's bind limit.
type monitorSelection struct {
	ids       string
	summaries map[string]*SessionBudgetSummary
}

func (q Query) MonitorFiltered() bool { return q.monitor != nil }

func (b *SessionBudgetSummary) matches(filter string) bool {
	if b == nil {
		return filter == "partial"
	}
	switch filter {
	case "missing_pairs":
		return b.MissingPairs
	case "near_limit":
		return b.Calls != nil && b.Calls.UntilHandoff == 0 || b.Turns != nil && b.Turns.UntilHandoff == 0
	case "unmet":
		return b.Requirements == "unmet"
	case "partial":
		return b.Partial
	}
	return false
}

// FilterMonitors projects only IDs from the already narrowed analytics query.
// The reader applies the same visibility check as session detail. An unavailable
// snapshot is indistinguishable from a missing one and never implies a failure.
func (s *Service) FilterMonitors(ctx context.Context, q *Query, filter string, read func([]SessionRollup) error) error {
	store := s.Query()
	selection := &monitorSelection{ids: "[]", summaries: make(map[string]*SessionBudgetSummary)}
	if store == nil {
		q.monitor = selection
		return nil
	}
	source := store.sessionQuerySource()
	where := buildWhere(*q, source.startExpr, store.childSessionFilterExpr())
	rows, err := store.readDB().QueryContext(ctx, "SELECT session_id FROM ("+source.selectSQL+where.sql+")", where.args...)
	if err != nil {
		if isMissingTableError(err) {
			q.monitor = selection
			return nil
		}
		return err
	}
	defer rows.Close()
	ids := make([]string, 0)
	batch := make([]SessionRollup, 0, 400)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := read(batch); err != nil {
			return err
		}
		for i := range batch {
			row := &batch[i]
			if row.Budget.matches(filter) {
				ids = append(ids, row.SessionID)
				if row.Budget != nil {
					selection.summaries[row.SessionID] = row.Budget
				}
			}
		}
		batch = batch[:0]
		return ctx.Err()
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		batch = append(batch, SessionRollup{SessionID: id})
		if len(batch) == cap(batch) {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	selection.ids = string(encoded)
	q.monitor = selection
	return nil
}
