package memorystore

import (
	"context"
	"sort"
	"strings"
	"unicode"
)

// searchRecallCandidates keeps CJK recall useful on SQLite FTS5 builds whose
// trigram tokenizer does not match short CJK substrings. It searches bounded
// query terms, merges their ranked hits, and uses a small recent fallback only
// when a CJK query has no lexical hit at all.
func (s *Store) searchRecallCandidates(ctx context.Context, query string, limit int) ([]Record, map[string]float64, error) {
	if limit <= 0 {
		limit = maxInjectableRecallCandidates
	}
	if limit > maxInjectableRecallCandidates {
		limit = maxInjectableRecallCandidates
	}
	terms := recallQueryTerms(query)
	seen := make(map[string]struct{})
	scores := make(map[string]float64)
	records := make([]Record, 0, limit)
	for index, term := range terms {
		page, err := s.SearchRecords(ctx, RecordSearchQuery{
			Text: term, Status: StatusActive, Limit: limit,
		})
		if err != nil {
			return nil, nil, err
		}
		termWeight := float64(len(terms)-index) / float64(len(terms)+1)
		for _, hit := range page.Items {
			if hit.Record.Status != StatusActive {
				continue
			}
			if _, ok := seen[hit.Record.ID]; !ok {
				if len(records) >= limit {
					continue
				}
				seen[hit.Record.ID] = struct{}{}
				records = append(records, hit.Record)
			}
			scores[hit.Record.ID] += termWeight + hit.Score
		}
		if index == 0 && len(page.Items) > 0 {
			// The full query already produced ranked hits; extra n-gram scans
			// would only add cost for a normal English/exact-phrase query.
			break
		}
	}
	if len(records) == 0 && containsCJK(query) {
		// FTS trigram generally requires three Unicode characters. A recent
		// bounded fallback keeps a short CJK query from producing an empty
		// recall when the term tokenizer cannot match it.
		fallback, err := s.ListRecords(ctx, RecordFilter{Status: StatusActive, Limit: 12})
		if err != nil {
			return nil, nil, err
		}
		// Recent rows are candidates, not hits. A positive retrieval score
		// would bypass the lexical gate even on a completely unrelated query.
		records = append(records, fallback.Items...)
	}
	sort.SliceStable(records, func(i, j int) bool {
		if scores[records[i].ID] != scores[records[j].ID] {
			return scores[records[i].ID] > scores[records[j].ID]
		}
		if !records[i].UpdatedAt.Equal(records[j].UpdatedAt) {
			return records[i].UpdatedAt.After(records[j].UpdatedAt)
		}
		return records[i].ID < records[j].ID
	})
	if len(records) > limit {
		records = records[:limit]
	}
	return records, scores, nil
}

func recallQueryTerms(query string) []string {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	seen := make(map[string]struct{})
	terms := make([]string, 0, 12)
	add := func(term string) {
		term = strings.TrimSpace(term)
		if len([]rune(term)) < 2 || len(terms) >= 12 {
			return
		}
		if _, ok := seen[term]; ok {
			return
		}
		seen[term] = struct{}{}
		terms = append(terms, term)
	}
	add(query)
	tokens := strings.FieldsFunc(query, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
	})
	// First protect each user segment, then spend the remaining budget on
	// CJK n-grams. This prevents a long first segment from starving later
	// segments such as 保存/召回/写入.
	for _, token := range tokens {
		add(token)
	}
	for _, token := range tokens {
		if !containsCJK(token) {
			continue
		}
		runes := []rune(token)
		for index := 0; index+1 < len(runes); index++ {
			add(string(runes[index : index+2]))
		}
		// Keep a three-character term when the trigram index can use it.
		for index := 0; index+2 < len(runes); index++ {
			add(string(runes[index : index+3]))
		}
	}
	return terms
}

func containsCJK(value string) bool {
	for _, r := range value {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			return true
		}
	}
	return false
}
