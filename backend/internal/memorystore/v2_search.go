package memorystore

import (
	"context"
	"sort"
	"strings"
	"time"
)

// RecordSearchQuery is the unified, project-scoped search contract used by the
// HTTP, CLI and agent-tool surfaces. It intentionally maps onto the existing
// RecordFilter so every caller shares one retrieval path (FTS5 when available,
// bounded LIKE fallback otherwise) instead of maintaining separate SQL.
type RecordSearchQuery struct {
	Text                    string
	Status                  Status
	Statuses                []Status
	Kind                    string
	Kinds                   []string
	Tag                     string
	Tags                    []string
	SourceKind              string
	SourceSessionID         string
	SourceSessionGeneration *int64
	PinnedOnly              bool
	IncludeArchived         bool
	AsOf                    *time.Time
	Limit                   int
	Cursor                  string
}

// RecordSearchHit carries the record plus retrieval diagnostics.
type RecordSearchHit struct {
	Record      Record
	Score       float64
	MatchSource string
}

// RecordSearchPage is the bounded result of SearchRecords.
type RecordSearchPage struct {
	Items      []RecordSearchHit
	NextCursor string
	Count      int
	// Backend is one of "fts5", "like_fallback", "recent", "as_of",
	// "entity" or "hybrid".
	Backend string
}

// SearchRecords is the single store-level entry point for list/search. HTTP,
// CLI and tools must call this method rather than assembling RecordFilter or
// SearchOptions independently.
func (s *Store) SearchRecords(ctx context.Context, query RecordSearchQuery) (RecordSearchPage, error) {
	filter := RecordFilter{
		Status:                  query.Status,
		Statuses:                query.Statuses,
		Kind:                    query.Kind,
		Kinds:                   query.Kinds,
		Tag:                     query.Tag,
		Tags:                    query.Tags,
		Query:                   strings.TrimSpace(query.Text),
		SourceKind:              query.SourceKind,
		SourceSessionID:         query.SourceSessionID,
		SourceSessionGeneration: query.SourceSessionGeneration,
		PinnedOnly:              query.PinnedOnly,
		IncludeArchived:         query.IncludeArchived,
		AsOf:                    query.AsOf,
		Limit:                   query.Limit,
		Cursor:                  query.Cursor,
	}
	page, err := s.ListRecords(ctx, filter)
	if err != nil {
		return RecordSearchPage{}, err
	}
	backend := page.SearchBackend
	if backend == "" {
		backend = "recent"
		if query.AsOf != nil {
			backend = "as_of"
		} else if filter.Query != "" {
			backend = "like_fallback"
		}
	}
	queryLimit := query.Limit
	if queryLimit <= 0 {
		queryLimit = 50
	}
	if queryLimit > 200 {
		queryLimit = 200
	}
	lexicalHits := make([]RecordSearchHit, 0, len(page.Items))
	for _, record := range page.Items {
		lexicalHits = append(lexicalHits, RecordSearchHit{
			Record: record, MatchSource: backend,
		})
	}
	entityHits := make([]RecordSearchHit, 0)
	if filter.Query != "" && filter.AsOf == nil {
		entityIDs, entityErr := s.searchEntityLinkedRecordIDs(ctx, filter.Query, queryLimit)
		if entityErr == nil && len(entityIDs) > 0 {
			for _, id := range entityIDs {
				record, getErr := s.GetRecord(ctx, id)
				if getErr != nil || !recordMatchesSearchQuery(record, query, filter) {
					continue
				}
				entityHits = append(entityHits, RecordSearchHit{Record: record, MatchSource: "entity"})
			}
		}
	}
	items, backend := fuseRecordSearchHits(lexicalHits, entityHits, backend, queryLimit)
	return RecordSearchPage{
		Items:      items,
		NextCursor: page.NextCursor,
		Count:      len(items),
		Backend:    backend,
	}, nil
}

func reciprocalRankScore(rank int) float64 {
	if rank <= 0 {
		return 0
	}
	return 1 / (60 + float64(rank))
}

type fusedRecordSearchHit struct {
	hit         RecordSearchHit
	lexicalRank int
	entityRank  int
	score       float64
}

// fuseRecordSearchHits implements reciprocal rank fusion across the lexical
// and entity channels. Entity-only results are no longer appended after a full
// lexical page: both channel rankings contribute 1/(60+rank) and the fused top
// K is selected deterministically.
func fuseRecordSearchHits(
	lexical, entity []RecordSearchHit, lexicalBackend string, limit int,
) ([]RecordSearchHit, string) {
	fused := make(map[string]*fusedRecordSearchHit, len(lexical)+len(entity))
	lexicalIDs := make(map[string]struct{}, len(lexical))
	entityAddsNew := false
	for index, hit := range lexical {
		id := strings.TrimSpace(hit.Record.ID)
		if id == "" {
			continue
		}
		if _, exists := fused[id]; exists {
			continue
		}
		rank := index + 1
		lexicalIDs[id] = struct{}{}
		fused[id] = &fusedRecordSearchHit{
			hit: RecordSearchHit{Record: hit.Record}, lexicalRank: rank,
			score: reciprocalRankScore(rank),
		}
	}
	for index, hit := range entity {
		id := strings.TrimSpace(hit.Record.ID)
		if id == "" {
			continue
		}
		rank := index + 1
		entry, exists := fused[id]
		if !exists {
			entry = &fusedRecordSearchHit{hit: RecordSearchHit{Record: hit.Record}}
			fused[id] = entry
		}
		if entry.entityRank != 0 {
			continue
		}
		entry.entityRank = rank
		entry.score += reciprocalRankScore(rank)
		if _, lexical := lexicalIDs[id]; !lexical {
			entityAddsNew = true
		}
	}
	if len(fused) == 0 {
		return []RecordSearchHit{}, lexicalBackend
	}
	backend := lexicalBackend
	if len(lexical) == 0 && len(entity) > 0 {
		backend = "entity"
	} else if entityAddsNew {
		backend = "hybrid"
	}
	ordered := make([]*fusedRecordSearchHit, 0, len(fused))
	for _, entry := range fused {
		switch {
		case entry.lexicalRank != 0 && backend == "hybrid":
			entry.hit.MatchSource = "hybrid"
		case entry.lexicalRank != 0:
			entry.hit.MatchSource = lexicalBackend
		case entry.entityRank != 0:
			entry.hit.MatchSource = "entity"
		default:
			entry.hit.MatchSource = lexicalBackend
		}
		entry.hit.Score = entry.score
		ordered = append(ordered, entry)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].score != ordered[j].score {
			return ordered[i].score > ordered[j].score
		}
		leftRank := ordered[i].lexicalRank
		rightRank := ordered[j].lexicalRank
		if leftRank == 0 {
			leftRank = int(^uint(0) >> 1)
		}
		if rightRank == 0 {
			rightRank = int(^uint(0) >> 1)
		}
		if leftRank != rightRank {
			return leftRank < rightRank
		}
		leftEntityRank := ordered[i].entityRank
		rightEntityRank := ordered[j].entityRank
		if leftEntityRank == 0 {
			leftEntityRank = int(^uint(0) >> 1)
		}
		if rightEntityRank == 0 {
			rightEntityRank = int(^uint(0) >> 1)
		}
		if leftEntityRank != rightEntityRank {
			return leftEntityRank < rightEntityRank
		}
		return ordered[i].hit.Record.ID < ordered[j].hit.Record.ID
	})
	if limit > 0 && len(ordered) > limit {
		ordered = ordered[:limit]
	}
	items := make([]RecordSearchHit, 0, len(ordered))
	for _, entry := range ordered {
		items = append(items, entry.hit)
	}
	return items, backend
}

func recordMatchesSearchQuery(record Record, query RecordSearchQuery, filter RecordFilter) bool {
	if !query.IncludeArchived && record.Archived {
		return false
	}
	statuses := query.Statuses
	if len(statuses) == 0 {
		status := query.Status
		if status == "" {
			status = StatusActive
		}
		statuses = []Status{status}
	}
	statusMatched := false
	for _, status := range statuses {
		if record.Status == status {
			statusMatched = true
			break
		}
	}
	if !statusMatched {
		return false
	}
	if !record.ValidUntil.IsZero() && !record.ValidUntil.After(time.Now().UTC()) {
		return false
	}
	if query.Kind != "" && record.Kind != query.Kind {
		return false
	}
	if len(query.Kinds) > 0 {
		kindMatched := false
		for _, kind := range query.Kinds {
			if record.Kind == kind {
				kindMatched = true
				break
			}
		}
		if !kindMatched {
			return false
		}
	}
	if query.SourceKind != "" && !strings.EqualFold(record.SourceKind, query.SourceKind) {
		return false
	}
	if query.SourceSessionID != "" && record.SourceSessionID != query.SourceSessionID {
		return false
	}
	if query.SourceSessionGeneration != nil && record.SourceSessionGeneration != *query.SourceSessionGeneration {
		return false
	}
	if query.PinnedOnly && !record.Pinned {
		return false
	}
	if strings.TrimSpace(filter.Tag) != "" {
		found := false
		for _, tag := range record.Tags {
			if strings.EqualFold(strings.TrimSpace(tag), strings.TrimSpace(filter.Tag)) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if len(query.Tags) > 0 {
		for _, required := range query.Tags {
			found := false
			for _, tag := range record.Tags {
				if strings.EqualFold(strings.TrimSpace(tag), strings.TrimSpace(required)) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	return true
}
