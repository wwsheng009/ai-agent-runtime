package memorystore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/wwsheng009/ai-agent-runtime/internal/memoryredact"
	"github.com/wwsheng009/ai-agent-runtime/internal/sqliteutil"
)

func nowText() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func nullableString(value string) interface{} {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return strings.TrimSpace(value)
}

func nullableTime(value time.Time) interface{} {
	if value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func nullableInt64(value int64) interface{} {
	if value == 0 {
		return nil
	}
	return value
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func parseTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

func isUniqueConstraint(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "unique constraint") || strings.Contains(text, "constraint failed")
}

func normalizeMemoryText(text string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
}

func normalizeSensitivity(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "private":
		return "private"
	default:
		return "internal"
	}
}

func memoryContentHash(scope, projectKey, kind, text string) string {
	sum := sha256.Sum256([]byte(scope + "\x00" + projectKey + "\x00" + kind + "\x00" + normalizeMemoryText(text)))
	return hex.EncodeToString(sum[:])
}

// scoreRecordForRecall is the v2 selector's deterministic ranking function.
// Query match is a hard gate for non-empty queries; recency, usage, confidence,
// and semantic-kind boosts only reorder records that actually matched.
func scoreRecordForRecall(record Record, tokens []string, rawQuery string, now time.Time) float64 {
	return scoreRecordForRecallWithRetrieval(record, tokens, rawQuery, now, 0)
}

// scoreRecordForRecallWithRetrieval lets the unified search path contribute a
// bounded retrieval signal (for example an entity-only match) without letting
// an unrelated record bypass the query gate. A positive retrieval score only
// establishes the minimum match; recency, usage and quality still rank it.
func scoreRecordForRecallWithRetrieval(
	record Record, tokens []string, rawQuery string, now time.Time, retrievalScore float64,
) float64 {
	text := strings.ToLower(strings.TrimSpace(record.NormalizedText))
	if text == "" {
		text = strings.ToLower(record.Text)
	}
	tagBlob := strings.ToLower(strings.Join(record.Tags, " "))
	kind := strings.ToLower(strings.TrimSpace(record.Kind))
	sourceKind := strings.ToLower(strings.TrimSpace(record.SourceKind))
	raw := strings.ToLower(strings.TrimSpace(rawQuery))

	match := 0.0
	if raw == "" {
		match = 1
	} else {
		if strings.Contains(text, raw) {
			match += 5
		}
		for _, token := range tokens {
			if strings.Contains(text, token) {
				match += 2
			}
			if strings.Contains(tagBlob, token) {
				match += 3
			}
			if kind == token {
				match += 0.75
			}
			if sourceKind == token {
				match += 0.5
			}
		}
		if match <= 0 && retrievalScore <= 0 {
			return 0
		}
		if match <= 0 {
			match = 1
		}
	}

	score := match
	if retrievalScore > 0 {
		score += math.Min(0.5, retrievalScore*10)
	}
	if kind == "correction" {
		score += 1.0
	} else if kind == "decision" || kind == "preference" {
		score += 0.35
	}
	score += 0.4 * clampUnit(record.Confidence)

	lastActivity := record.UpdatedAt
	if lastActivity.IsZero() {
		lastActivity = record.CreatedAt
	}
	if !lastActivity.IsZero() {
		ageDays := now.Sub(lastActivity).Hours() / 24
		score += 0.8 * math.Exp(-math.Max(0, ageDays)/45)
	}
	if record.UseCount > 0 {
		usedAt := record.LastUsedAt
		if usedAt.IsZero() {
			usedAt = lastActivity
		}
		usageAgeDays := 0.0
		if !usedAt.IsZero() {
			usageAgeDays = math.Max(0, now.Sub(usedAt).Hours()/24)
		}
		score += 0.65 * math.Log1p(float64(record.UseCount)) * math.Exp(-usageAgeDays/30)
	}
	if record.FeedbackScore != 0 {
		score += 0.25 * math.Max(-4, math.Min(4, record.FeedbackScore))
	}
	if record.TrustLevel == TrustUntrustedExternal {
		score *= 0.75
	}
	return score
}

func clampUnit(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

func recallDedupKey(record Record) string {
	kind := strings.ToLower(strings.TrimSpace(record.Kind))
	text := strings.ToLower(record.Text)
	var cleaned strings.Builder
	cleaned.Grow(len(kind) + 1 + len(text))
	cleaned.WriteString(kind)
	cleaned.WriteByte(0)
	wroteContent := false
	pendingSpace := false
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if pendingSpace && wroteContent {
				cleaned.WriteByte(' ')
			}
			cleaned.WriteRune(r)
			wroteContent = true
			pendingSpace = false
			continue
		}
		if wroteContent {
			pendingSpace = true
		}
	}
	if !wroteContent {
		return ""
	}
	return cleaned.String()
}

type recallCandidate struct {
	recordIndex int
	score       float64
}

// diversifyRecallOrder prevents one kind from filling the first recall slots
// when several kinds matched. It only reorders candidates; it never drops a
// record or bypasses the token-budget loop.
func diversifyRecallOrder(
	candidates []recallCandidate,
	records []Record,
	limit int,
) []recallCandidate {
	if limit <= 1 || len(candidates) < 2 {
		return candidates
	}
	perKindCap := limit / 2
	if perKindCap < 1 {
		perKindCap = 1
	}
	counts := make(map[string]int)
	ordered := make([]recallCandidate, 0, len(candidates))
	deferred := make([]recallCandidate, 0, len(candidates))
	for _, hit := range candidates {
		if hit.recordIndex < 0 || hit.recordIndex >= len(records) {
			deferred = append(deferred, hit)
			continue
		}
		record := records[hit.recordIndex]
		kind := strings.ToLower(strings.TrimSpace(record.Kind))
		if kind == "" {
			kind = "memory"
		}
		if counts[kind] < perKindCap {
			ordered = append(ordered, hit)
			counts[kind]++
			continue
		}
		deferred = append(deferred, hit)
	}
	return append(ordered, deferred...)
}

const memoryRecordTokenOverhead = 16

// fitRecordToBudget truncates a single oversized record while preserving its
// id, kind, tags, and source metadata. The formatted prompt line adds kind/id
// decoration, so reserve a conservative fixed overhead instead of counting
// only the body text.
func fitRecordToBudget(record Record, maxTokens int) (Record, bool) {
	if maxTokens <= memoryRecordTokenOverhead {
		return Record{}, false
	}
	if EstimateTokens(record.Text)+memoryRecordTokenOverhead <= maxTokens {
		return record, true
	}
	body := truncateTextToTokenBudget(record.Text, maxTokens-memoryRecordTokenOverhead)
	if strings.TrimSpace(body) == "" {
		return Record{}, false
	}
	record.Text = body
	return record, true
}

// fitSummaryToBudget preserves the stable summary when the current injection
// cap is smaller than the persisted summary. It is the read-path fallback
// required by the design: an oversized summary is truncated (or later
// recompiled), never converted into a silent zero-memory turn.
func fitSummaryToBudget(summary Summary, maxTokens int) (Summary, bool) {
	if maxTokens <= 0 {
		return Summary{}, false
	}
	if EstimateTokens(summary.Text) <= maxTokens {
		return summary, true
	}
	body := truncateTextToTokenBudget(summary.Text, maxTokens)
	if strings.TrimSpace(body) == "" {
		return Summary{}, false
	}
	summary.Text = body
	summary.TokenEstimate = EstimateTokens(body)
	return summary, true
}

func truncateTextToTokenBudget(text string, maxTokens int) string {
	text = strings.TrimSpace(text)
	if text == "" || maxTokens <= 0 {
		return ""
	}
	if EstimateTokens(text) <= maxTokens {
		return text
	}
	runes := []rune(text)
	low, high := 0, len(runes)
	for low < high {
		mid := (low + high + 1) / 2
		candidate := strings.TrimSpace(string(runes[:mid])) + "…"
		if EstimateTokens(candidate) <= maxTokens {
			low = mid
		} else {
			high = mid - 1
		}
	}
	if low == 0 {
		return ""
	}
	return strings.TrimSpace(string(runes[:low])) + "…"
}

func scanRecord(rows *sql.Rows) (Record, error) {
	return scanRecordColumns(rows)
}

type summaryItemState struct {
	ID        string
	Revision  int64
	Hash      string
	Status    string
	Freshness string
}

func summaryInputWatermark(items []summaryItemState) string {
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	payload := make([]map[string]interface{}, 0, len(items))
	for _, item := range items {
		payload = append(payload, map[string]interface{}{
			"id": item.ID, "revision": item.Revision, "content_hash": item.Hash,
			"status": item.Status, "freshness_status": item.Freshness,
		})
	}
	body, _ := json.Marshal(payload)
	sum := sha256.Sum256(body)
	return "v1:" + hex.EncodeToString(sum[:])
}

func (s *Store) loadGatedActiveSummary(ctx context.Context, db *sql.DB, now time.Time) (*Summary, error) {
	var (
		summary                                               Summary
		summaryID, scope, projectKey, kind, status, freshness sql.NullString
		text, watermark, generatedAt, model, contentHash      sql.NullString
		recordIDsJSON, metadataJSON                           sql.NullString
		revision, tokens, sourceCount                         int64
	)
	err := db.QueryRowContext(ctx, `
SELECT id, scope, project_key, summary_kind, revision, status, freshness_status,
       summary, summary_tokens, source_count, input_watermark, generated_at,
       model, content_hash, record_ids_json, metadata_json
FROM memory_summaries
WHERE tenant_id = ? AND scope = ? AND project_key = ? AND scope_kind = 'project' AND scope_key = ?
  AND summary_kind = 'long_term'
  AND status = 'active' AND freshness_status = 'fresh'
ORDER BY revision DESC LIMIT 1
`, s.tenantID(), string(ScopeProject), s.cfg.ProjectKey, s.cfg.ProjectKey).Scan(
		&summaryID, &scope, &projectKey, &kind, &revision, &status, &freshness,
		&text, &tokens, &sourceCount, &watermark, &generatedAt, &model,
		&contentHash, &recordIDsJSON, &metadataJSON,
	)
	if errorsIsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	summary = Summary{
		ID: summaryID.String, Scope: Scope(scope.String), ProjectKey: projectKey.String,
		SummaryKind: kind.String, Revision: revision, Status: status.String,
		Freshness: Freshness(freshness.String), Text: text.String,
		TokenEstimate: int(tokens), SourceCount: int(sourceCount),
		InputWatermark: watermark.String, GeneratedAt: parseTime(generatedAt.String),
		Model: model.String, ContentHash: contentHash.String,
	}
	_ = json.Unmarshal([]byte(recordIDsJSON.String), &summary.RecordIDs)
	if strings.TrimSpace(metadataJSON.String) != "" {
		_ = json.Unmarshal([]byte(metadataJSON.String), &summary.Metadata)
	}
	if valid, err := s.validateSummaryGate(ctx, db, summary, now); err != nil {
		return nil, err
	} else if !valid {
		return nil, nil
	}
	return &summary, nil
}

func (s *Store) validateSummaryGate(ctx context.Context, db *sql.DB, summary Summary, now time.Time) (bool, error) {
	if rule := memoryredact.DetectSecret(summary.Text); rule != "" {
		_ = s.invalidateSummary(ctx, db, summary, "summary_secret:"+rule)
		return false, nil
	}
	rows, err := db.QueryContext(ctx, `
SELECT memory_id FROM memory_summary_items WHERE summary_id = ? ORDER BY memory_id
`, summary.ID)
	if err != nil {
		return false, err
	}
	itemIDs := make([]string, 0, len(summary.RecordIDs))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return false, err
		}
		itemIDs = append(itemIDs, id)
	}
	_ = rows.Close()
	if len(itemIDs) != len(summary.RecordIDs) {
		_ = s.invalidateSummary(ctx, db, summary, "items_missing")
		return false, nil
	}
	expected := append([]string(nil), summary.RecordIDs...)
	sort.Strings(expected)
	sort.Strings(itemIDs)
	for i := range expected {
		if expected[i] != itemIDs[i] {
			_ = s.invalidateSummary(ctx, db, summary, "items_mismatch")
			return false, nil
		}
	}
	if len(itemIDs) == 0 {
		return false, nil
	}
	// This is also the request path. Probe only the linked IDs, not the
	// background candidate lanes, and prepare the indexed lookup once. Legacy
	// mixed briefs cannot safely be split by parsing their generated prose.
	where, args := s.projectSummarySource(now)
	source, err := db.PrepareContext(ctx, `
SELECT status, freshness_status, content_hash, revision, COALESCE(valid_until, ''),
       COALESCE(deleted_at, ''), pinned, source_kind, sensitivity, COALESCE(revalidate_after, ''),
       COALESCE(valid_from, '')
FROM memory_entries m WHERE `+where+` AND `+excludeHandoffSQL+` AND m.id=?`)
	if err != nil {
		return false, err
	}
	defer source.Close()
	states := make([]summaryItemState, 0, len(itemIDs))
	for _, id := range itemIDs {
		var (
			status, freshness, contentHash, validUntil, deletedAt string
			sourceKind, sensitivity, revalidateAfter, validFrom   string
			revision                                              int64
			pinned                                                int
		)
		err := source.QueryRowContext(ctx, append(args, id)...).Scan(&status, &freshness, &contentHash, &revision,
			&validUntil, &deletedAt, &pinned, &sourceKind, &sensitivity, &revalidateAfter, &validFrom)
		if errorsIsNoRows(err) {
			_ = s.invalidateSummary(ctx, db, summary, "item_missing_or_excluded")
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if status != string(StatusActive) || freshness != string(FreshnessFresh) || deletedAt != "" {
			_ = s.invalidateSummary(ctx, db, summary, "item_not_active_fresh")
			return false, nil
		}
		// Keep a time-based read gate side-effect free. The sweep owns the
		// persisted transition and its audit event, even for warn-mode reads.
		if parseTime(validFrom).After(now) || s.RevalidationDue(parseTime(revalidateAfter), now) {
			return false, nil
		}
		// Pinned/manual records have their own stable budget and rendering. A
		// summary that also contains them would duplicate the same claim in the
		// prompt, so fail the gate and let the rebuild path exclude them.
		if pinned != 0 || strings.EqualFold(sourceKind, "manual") {
			_ = s.invalidateSummary(ctx, db, summary, "item_stable")
			return false, nil
		}
		if normalizeSensitivity(sensitivity) == "private" {
			_ = s.invalidateSummary(ctx, db, summary, "item_private")
			return false, nil
		}
		if validUntil != "" {
			if until := parseTime(validUntil); !until.IsZero() && !until.After(now) {
				_ = s.invalidateSummary(ctx, db, summary, "item_expired")
				return false, nil
			}
		}
		states = append(states, summaryItemState{ID: id, Revision: revision, Hash: contentHash, Status: status, Freshness: freshness})
	}
	if summary.InputWatermark != "" && summary.InputWatermark != summaryInputWatermark(states) {
		_ = s.invalidateSummary(ctx, db, summary, "watermark_mismatch")
		return false, nil
	}
	return true, nil
}

func (s *Store) invalidateSummary(ctx context.Context, db *sql.DB, summary Summary, reason string) error {
	if summary.ID == "" {
		return nil
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := validateMaintenanceLeaseTx(ctx, tx, summary.ProjectKey); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE memory_summaries SET freshness_status = 'stale' WHERE id = ? AND status = 'active'`, summary.ID); err != nil {
		return err
	}
	jobKey := summary.ID + ":" + summary.InputWatermark
	if _, err := enqueueSummaryRebuild(ctx, tx, s.tenantID(), jobKey, string(summary.Scope), summary.ProjectKey, summary.InputWatermark); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.clearSummaryArtifactsIfNoFreshActiveSummary(ctx, summary.ProjectKey)
}

func errorsIsNoRows(err error) bool {
	return err == sql.ErrNoRows
}

func (s *Store) createSummary(ctx context.Context, summary Summary, itemIDs []string) error {
	db, err := s.ensureV2()
	if err != nil {
		return err
	}
	states := make([]summaryItemState, 0, len(itemIDs))
	for _, id := range itemIDs {
		var (
			status, freshness, contentHash string
			revision                       int64
		)
		if err := db.QueryRowContext(ctx, `
SELECT status, freshness_status, content_hash, revision FROM memory_entries WHERE id = ?
`, id).Scan(&status, &freshness, &contentHash, &revision); err != nil {
			return err
		}
		states = append(states, summaryItemState{ID: id, Revision: revision, Hash: contentHash, Status: status, Freshness: freshness})
	}
	summary.InputWatermark = summaryInputWatermark(states)
	if summary.ID == "" {
		summary.ID = "sum_" + uuid.NewString()
	}
	if summary.Scope == "" {
		summary.Scope = ScopeProject
	}
	if summary.ProjectKey == "" {
		summary.ProjectKey = s.cfg.ProjectKey
	}
	if summary.SummaryKind == "" {
		summary.SummaryKind = "long_term"
	}
	if summary.Status == "" {
		summary.Status = "active"
	}
	if summary.Freshness == "" {
		summary.Freshness = FreshnessFresh
	}
	if summary.GeneratedAt.IsZero() {
		summary.GeneratedAt = time.Now().UTC()
	}
	contentHash := sha256.Sum256([]byte(summary.Text))
	if summary.ContentHash == "" {
		summary.ContentHash = hex.EncodeToString(contentHash[:])
	}
	recordIDs, _ := json.Marshal(append([]string(nil), itemIDs...))
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
UPDATE memory_summaries SET status = 'superseded'
WHERE tenant_id = ? AND scope = ? AND project_key = ? AND scope_kind = 'project' AND scope_key = ?
  AND summary_kind = ? AND status = 'active'
`, s.tenantID(), string(summary.Scope), summary.ProjectKey, summary.ProjectKey, summary.SummaryKind); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO memory_summaries (
    id, scope, project_key, summary_kind, revision, status, freshness_status,
    summary, summary_tokens, source_count, input_watermark, generated_at,
    model, content_hash, record_ids_json, metadata_json,
    tenant_id, scope_kind, scope_key
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '{}', ?, 'project', ?)
`, summary.ID, string(summary.Scope), summary.ProjectKey, summary.SummaryKind,
		summary.Revision, summary.Status, string(summary.Freshness), summary.Text,
		summary.TokenEstimate, len(itemIDs), summary.InputWatermark,
		summary.GeneratedAt.UTC().Format(time.RFC3339Nano), summary.Model,
		summary.ContentHash, string(recordIDs), s.tenantID(), summary.ProjectKey); err != nil {
		return err
	}
	for rank, id := range itemIDs {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO memory_summary_items (summary_id, memory_id, rank, token_estimate, included_reason)
VALUES (?, ?, ?, ?, 'test_seed')
`, summary.ID, id, rank, 0); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) markSummariesStaleForRecordTx(ctx context.Context, tx *sql.Tx, recordID, reason string) error {
	rows, err := tx.QueryContext(ctx, `
SELECT s.id, s.input_watermark, s.scope, s.project_key
FROM memory_summaries s
JOIN memory_summary_items i ON i.summary_id = s.id
WHERE i.memory_id = ? AND s.tenant_id = ? AND s.project_key = ? AND s.status = 'active'
`, recordID, s.tenantID(), s.cfg.ProjectKey)
	if err != nil {
		return err
	}
	type pending struct {
		id, watermark, scope, projectKey string
	}
	var summaries []pending
	for rows.Next() {
		var item pending
		if err := rows.Scan(&item.id, &item.watermark, &item.scope, &item.projectKey); err != nil {
			_ = rows.Close()
			return err
		}
		summaries = append(summaries, item)
	}
	_ = rows.Close()
	for _, summary := range summaries {
		if _, err := tx.ExecContext(ctx,
			`UPDATE memory_summaries SET freshness_status = 'stale' WHERE id = ? AND tenant_id = ? AND project_key = ?`,
			summary.id, s.tenantID(), s.cfg.ProjectKey); err != nil {
			return err
		}
		if _, err := enqueueSummaryRebuild(ctx, tx, s.tenantID(), summary.id+":"+summary.watermark,
			summary.scope, summary.projectKey, summary.watermark); err != nil {
			return err
		}
	}
	return nil
}

type sqlExecer interface {
	ExecContext(context.Context, string, ...interface{}) (sql.Result, error)
}

func enqueueSummaryRebuild(ctx context.Context, execer sqlExecer, tenantID, jobKey, scope, projectKey, watermark string) (int, error) {
	now := nowText()
	result, err := execer.ExecContext(ctx, `
INSERT INTO memory_jobs (
    id, kind, job_key, scope, project_key, status, priority, attempt,
    max_attempts, input_watermark, created_at, updated_at, deadline_at,
    tenant_id, scope_kind, scope_key
 ) VALUES (?, 'summary_rebuild', ?, ?, ?, 'pending', ?, 0, 3, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(kind, scope, project_key, job_key) DO UPDATE SET
    status = 'pending',
    worker_id = NULL,
    lease_until = NULL,
    retry_at = NULL,
    finished_at = NULL,
    last_error = NULL,
    input_watermark = excluded.input_watermark,
    updated_at = excluded.updated_at
WHERE memory_jobs.status IN ('failed', 'succeeded', 'cancelled')
	`, "job_"+uuid.NewString(), jobKey, scope, projectKey, JobPrioritySummaryRebuild, watermark, now, now,
		parseTime(now).Add(DefaultMemoryJobTimeout).Format(time.RFC3339Nano),
		tenantID, string(ScopeProject), projectKey)
	if err != nil {
		return 0, err
	}
	affected, _ := result.RowsAffected()
	return int(affected), nil
}

func (s *Store) SelectForInjectV2(opts InjectOptions) (Selection, error) {
	return s.selectForInjectV2(opts)
}

func (s *Store) ListRecords(ctx context.Context, filter RecordFilter) (RecordPage, error) {
	if filter.AsOf != nil {
		page, err := s.ListRecordsAsOf(ctx, filter, *filter.AsOf)
		if err == nil {
			page.SearchBackend = "as_of"
		}
		return page, err
	}
	if !s.v2Configured() {
		page, err := s.listRecordsLegacy(filter)
		if err == nil {
			page.SearchBackend = "legacy_jsonl"
		}
		return page, err
	}
	db, err := s.ensureV2()
	if err != nil {
		return RecordPage{}, err
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := 0
	if strings.TrimSpace(filter.Cursor) != "" {
		offset, _ = strconv.Atoi(strings.TrimSpace(filter.Cursor))
		if offset < 0 {
			offset = 0
		}
	}
	if query := strings.TrimSpace(filter.Query); query != "" && s.ftsEnabled {
		page, ftsErr := s.listRecordsFTS(ctx, db, filter, limit, offset)
		if ftsErr == nil && page.Count > 0 {
			page.SearchBackend = "fts5"
			return page, nil
		}
		// No match, a short trigram query, or an FTS failure falls through to
		// the bounded LIKE path below. The fallback keeps recall for short
		// CJK tokens and non-FTS builds.
	}
	now := time.Now().UTC()
	scopePredicate, scopeArgs, err := s.memoryScopeVisibility(ctx, "", ScopePermissionRead, now)
	if err != nil {
		return RecordPage{}, err
	}
	args := append([]interface{}(nil), scopeArgs...)
	where := []string{scopePredicate}
	if !filter.IncludeArchived {
		where = append(where, "archived = 0")
	}
	statuses := make([]Status, 0, len(filter.Statuses)+1)
	for _, status := range filter.Statuses {
		if status = Status(strings.TrimSpace(string(status))); status != "" {
			statuses = append(statuses, status)
		}
	}
	if len(statuses) == 0 && filter.Status != "" {
		statuses = append(statuses, filter.Status)
	}
	includesActive := len(statuses) == 0
	if len(statuses) > 0 {
		placeholders := make([]string, 0, len(statuses))
		for _, status := range statuses {
			if status == StatusActive {
				includesActive = true
			}
			placeholders = append(placeholders, "?")
			args = append(args, string(status))
		}
		where = append(where, "status IN ("+strings.Join(placeholders, ", ")+")")
	} else {
		where = append(where, "status = 'active'")
		includesActive = true
	}
	if includesActive {
		where = append(where, "(valid_until IS NULL OR valid_until = '' OR valid_until > ?)")
		args = append(args, now.Format(time.RFC3339Nano))
	}
	kinds := make([]string, 0, len(filter.Kinds)+1)
	for _, kind := range filter.Kinds {
		if kind = strings.TrimSpace(kind); kind != "" {
			kinds = append(kinds, kind)
		}
	}
	if len(kinds) == 0 && strings.TrimSpace(filter.Kind) != "" {
		kinds = append(kinds, strings.TrimSpace(filter.Kind))
	}
	if len(kinds) > 0 {
		placeholders := make([]string, 0, len(kinds))
		for _, kind := range kinds {
			placeholders = append(placeholders, "?")
			args = append(args, kind)
		}
		where = append(where, "kind IN ("+strings.Join(placeholders, ", ")+")")
	}
	if sourceKind := strings.ToLower(strings.TrimSpace(filter.SourceKind)); sourceKind != "" {
		where = append(where, "LOWER(source_kind) = ?")
		args = append(args, sourceKind)
	}
	if tags := normalizeTags(append(append([]string(nil), filter.Tags...), filter.Tag)); len(tags) > 0 {
		for _, tag := range tags {
			where = append(where, `EXISTS (
  SELECT 1 FROM json_each(memory_entries.tags_json)
  WHERE LOWER(CAST(value AS TEXT)) = ?
)`)
			args = append(args, tag)
		}
	}
	if strings.TrimSpace(filter.Query) != "" {
		where = append(where, "(LOWER(text) LIKE ? OR LOWER(tags_json) LIKE ?)")
		like := "%" + strings.ToLower(strings.TrimSpace(filter.Query)) + "%"
		args = append(args, like, like)
	}
	if strings.TrimSpace(filter.SourceSessionID) != "" {
		where = append(where, "source_session_id = ?")
		args = append(args, strings.TrimSpace(filter.SourceSessionID))
	}
	if filter.SourceSessionGeneration != nil {
		where = append(where, "source_session_generation = ?")
		args = append(args, *filter.SourceSessionGeneration)
	}
	if filter.PinnedOnly {
		where = append(where, "pinned = 1")
	}
	query := `
SELECT id, scope, project_key, kind, status, text, normalized_text, tags_json,
       confidence, sensitivity, pinned, retention_class, source_kind, source_session_id,
       source_session_generation,
       source_turn_id, source_refs_json, content_hash, supersedes_id, revision,
       created_at, updated_at, last_used_at, use_count, valid_from, valid_until,
       freshness_status, last_verified_at, revalidate_after, stale_reason,
       deleted_at, metadata_json, title, summary, canonical_id, superseded_by, archived,
       tenant_id, owner_id, agent_id, task_id, scope_kind, scope_key,
       trust_level, trust_reason, trusted_at, feedback_score
 FROM memory_entries WHERE ` + strings.Join(where, " AND ") + `
ORDER BY updated_at DESC, id DESC LIMIT ? OFFSET ?`
	args = append(args, limit+1, offset)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return RecordPage{}, err
	}
	defer rows.Close()
	items := make([]Record, 0, limit)
	for rows.Next() {
		record, err := scanRecord(rows)
		if err != nil {
			return RecordPage{}, err
		}
		items = append(items, record)
	}
	if err := rows.Err(); err != nil {
		return RecordPage{}, err
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		next = strconv.Itoa(offset + limit)
	}
	backend := "recent"
	if strings.TrimSpace(filter.Query) != "" {
		backend = "like_fallback"
	}
	return RecordPage{Items: items, NextCursor: next, Count: len(items), SearchBackend: backend}, nil
}

func recordHasAllTags(record Record, required []string) bool {
	if len(required) == 0 {
		return true
	}
	have := make(map[string]struct{}, len(record.Tags))
	for _, tag := range record.Tags {
		tag = strings.ToLower(strings.TrimSpace(tag))
		if tag != "" {
			have[tag] = struct{}{}
		}
	}
	for _, tag := range required {
		if _, ok := have[tag]; !ok {
			return false
		}
	}
	return true
}

func (s *Store) GetRecord(ctx context.Context, id string) (Record, error) {
	if !s.v2Configured() {
		notes, err := s.loadAll()
		if err != nil {
			return Record{}, err
		}
		for _, note := range notes {
			if note.ID == strings.TrimSpace(id) {
				return legacyNoteToRecord(note, s.cfg.ProjectKey), nil
			}
		}
		return Record{}, sql.ErrNoRows
	}
	db, err := s.ensureV2()
	if err != nil {
		return Record{}, err
	}
	scopePredicate, scopeArgs, err := s.memoryScopeVisibility(ctx, "", ScopePermissionRead, time.Now().UTC())
	if err != nil {
		return Record{}, err
	}
	args := append([]interface{}{strings.TrimSpace(id)}, scopeArgs...)
	row := db.QueryRowContext(ctx, `
SELECT id, scope, project_key, kind, status, text, normalized_text, tags_json,
       confidence, sensitivity, pinned, retention_class, source_kind, source_session_id,
       source_session_generation,
       source_turn_id, source_refs_json, content_hash, supersedes_id, revision,
       created_at, updated_at, last_used_at, use_count, valid_from, valid_until,
       freshness_status, last_verified_at, revalidate_after, stale_reason,
       deleted_at, metadata_json, title, summary, canonical_id, superseded_by, archived,
       tenant_id, owner_id, agent_id, task_id, scope_kind, scope_key,
       trust_level, trust_reason, trusted_at, feedback_score
 FROM memory_entries WHERE id = ? AND `+scopePredicate+`
 `, args...)
	record, err := scanRecordColumns(row)
	if err != nil {
		return Record{}, err
	}
	return record, nil
}

func (s *Store) listRecordsLegacy(filter RecordFilter) (RecordPage, error) {
	notes, err := s.loadAll()
	if err != nil {
		return RecordPage{}, err
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := 0
	if filter.Cursor != "" {
		offset, _ = strconv.Atoi(filter.Cursor)
	}
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	tag := strings.ToLower(strings.TrimSpace(filter.Tag))
	statuses := make(map[Status]struct{}, len(filter.Statuses)+1)
	for _, status := range filter.Statuses {
		if status = Status(strings.TrimSpace(string(status))); status != "" {
			statuses[status] = struct{}{}
		}
	}
	if len(statuses) == 0 && filter.Status != "" {
		statuses[filter.Status] = struct{}{}
	}
	kinds := make(map[string]struct{}, len(filter.Kinds)+1)
	for _, kind := range filter.Kinds {
		if kind = strings.TrimSpace(kind); kind != "" {
			kinds[kind] = struct{}{}
		}
	}
	if len(kinds) == 0 && strings.TrimSpace(filter.Kind) != "" {
		kinds[strings.TrimSpace(filter.Kind)] = struct{}{}
	}
	requiredTags := normalizeTags(append(append([]string(nil), filter.Tags...), tag))
	items := make([]Record, 0, len(notes))
	for _, note := range notes {
		record := legacyNoteToRecord(note, s.cfg.ProjectKey)
		if record.Archived && !filter.IncludeArchived {
			continue
		}
		if len(statuses) > 0 {
			if _, ok := statuses[record.Status]; !ok {
				continue
			}
		}
		if len(kinds) > 0 {
			if _, ok := kinds[record.Kind]; !ok {
				continue
			}
		}
		if len(requiredTags) > 0 && !recordHasAllTags(record, requiredTags) {
			continue
		}
		if sourceKind := strings.ToLower(strings.TrimSpace(filter.SourceKind)); sourceKind != "" &&
			strings.ToLower(strings.TrimSpace(record.SourceKind)) != sourceKind {
			continue
		}
		if filter.PinnedOnly && !record.Pinned {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(record.Text+" "+strings.Join(record.Tags, " ")), query) {
			continue
		}
		items = append(items, record)
	}
	if offset > len(items) {
		offset = len(items)
	}
	items = items[offset:]
	next := ""
	if len(items) > limit {
		items = items[:limit]
		next = strconv.Itoa(offset + limit)
	}
	return RecordPage{Items: items, NextCursor: next, Count: len(items)}, nil
}

func legacyNoteToRecord(note Note, projectKey string) Record {
	canonicalID := strings.TrimSpace(note.CanonicalID)
	if canonicalID == "" {
		canonicalID = note.ID
	}
	return Record{
		ID: note.ID, Scope: ScopeProject, ProjectKey: projectKey,
		Kind: "reference", Status: StatusActive, Text: note.Text,
		Title: note.Title, Summary: note.Summary, CanonicalID: canonicalID, Archived: note.Archived,
		NormalizedText: normalizeMemoryText(note.Text), Tags: append([]string(nil), note.Tags...),
		Sensitivity: "internal", Pinned: true, RetentionClass: "permanent", SourceKind: "manual",
		SourceSessionID: note.SessionID, Revision: 1,
		CreatedAt: note.CreatedAt, UpdatedAt: note.CreatedAt,
		Freshness: FreshnessFresh,
	}
}

type rowScanner interface {
	Scan(dest ...interface{}) error
}

func scanRecordColumns(row rowScanner) (Record, error) {
	var (
		record                                      Record
		id, scope, projectKey, kind, status         sql.NullString
		text, normalizedText, tagsJSON              sql.NullString
		retentionClass, sourceKind                  sql.NullString
		sourceSessionID, sourceTurnID               sql.NullString
		sourceRefsJSON, contentHash                 sql.NullString
		supersedesID, freshness                     sql.NullString
		staleReason, createdAt, updatedAt           sql.NullString
		lastUsedAt, validFrom, validUntil           sql.NullString
		lastVerifiedAt, revalidateAfter             sql.NullString
		deletedAt, metadataJSON                     sql.NullString
		title, summary, canonicalID, supersededBy   sql.NullString
		tenantID, ownerID, agentID, taskID          sql.NullString
		scopeKind, scopeKey                         sql.NullString
		trustLevel, trustReason, trustedAt          sql.NullString
		confidence                                  float64
		feedbackScore                               float64
		sensitivity                                 sql.NullString
		pinned                                      int
		revision, useCount, sourceSessionGeneration int64
		archived                                    int
	)
	if err := row.Scan(
		&id, &scope, &projectKey, &kind, &status, &text, &normalizedText, &tagsJSON,
		&confidence, &sensitivity, &pinned, &retentionClass, &sourceKind, &sourceSessionID,
		&sourceSessionGeneration, &sourceTurnID, &sourceRefsJSON, &contentHash, &supersedesID, &revision,
		&createdAt, &updatedAt, &lastUsedAt, &useCount, &validFrom, &validUntil,
		&freshness, &lastVerifiedAt, &revalidateAfter, &staleReason, &deletedAt,
		&metadataJSON, &title, &summary, &canonicalID, &supersededBy, &archived,
		&tenantID, &ownerID, &agentID, &taskID, &scopeKind, &scopeKey,
		&trustLevel, &trustReason, &trustedAt, &feedbackScore,
	); err != nil {
		return Record{}, err
	}
	record = Record{
		ID: id.String, Scope: Scope(scope.String), ScopeKind: Scope(scopeKind.String),
		ScopeKey: scopeKey.String, TenantID: tenantID.String, OwnerID: ownerID.String,
		AgentID: agentID.String, TaskID: taskID.String, ProjectKey: projectKey.String,
		TrustLevel: TrustLevel(trustLevel.String), TrustReason: trustReason.String,
		TrustedAt: parseTime(trustedAt.String), FeedbackScore: feedbackScore,
		Kind: kind.String, Status: Status(status.String), Text: text.String,
		Title: title.String, Summary: summary.String, CanonicalID: canonicalID.String,
		SupersededBy: supersededBy.String, Archived: archived != 0,
		NormalizedText: normalizedText.String, Confidence: confidence, Sensitivity: sensitivity.String,
		Pinned: pinned != 0, RetentionClass: retentionClass.String,
		SourceKind: sourceKind.String, SourceSessionID: sourceSessionID.String,
		SourceSessionGeneration: sourceSessionGeneration,
		SourceTurnID:            sourceTurnID.String, ContentHash: contentHash.String,
		SupersedesID: supersedesID.String, Revision: revision,
		CreatedAt: parseTime(createdAt.String), UpdatedAt: parseTime(updatedAt.String),
		LastUsedAt: parseTime(lastUsedAt.String), UseCount: int(useCount),
		ValidFrom: parseTime(validFrom.String), ValidUntil: parseTime(validUntil.String),
		Freshness: Freshness(freshness.String), LastVerifiedAt: parseTime(lastVerifiedAt.String),
		RevalidateAfter: parseTime(revalidateAfter.String), StaleReason: staleReason.String,
		DeletedAt: parseTime(deletedAt.String),
	}
	_ = json.Unmarshal([]byte(tagsJSON.String), &record.Tags)
	_ = json.Unmarshal([]byte(sourceRefsJSON.String), &record.SourceRefs)
	if strings.TrimSpace(metadataJSON.String) != "" {
		_ = json.Unmarshal([]byte(metadataJSON.String), &record.Metadata)
	}
	return record, nil
}

func (s *Store) UpdateRecord(ctx context.Context, id string, patch RecordPatch) (Record, error) {
	db, err := s.ensureV2()
	if err != nil {
		return Record{}, err
	}
	record, err := s.GetRecord(ctx, id)
	if err != nil {
		return Record{}, err
	}
	expectedRevision := record.Revision
	expectedStatus := record.Status
	semanticChange := false
	if patch.Text != nil {
		text := strings.TrimSpace(*patch.Text)
		if text == "" {
			return Record{}, fmt.Errorf("memorystore: record text is required")
		}
		if rule := memoryredact.DetectSecret(text); rule != "" {
			return Record{}, fmt.Errorf("memorystore: refusing to store secret-shaped content (%s)", rule)
		}
		semanticChange = semanticChange || text != record.Text
		record.Text = text
		record.NormalizedText = normalizeMemoryText(text)
		record.ContentHash = memoryRecordContentHash(record)
	}
	if patch.Title != nil {
		title := strings.TrimSpace(*patch.Title)
		semanticChange = semanticChange || title != record.Title
		record.Title = title
	}
	if patch.Summary != nil {
		summary := strings.TrimSpace(*patch.Summary)
		semanticChange = semanticChange || summary != record.Summary
		record.Summary = summary
	}
	if patch.CanonicalID != nil {
		canonicalID := strings.TrimSpace(*patch.CanonicalID)
		semanticChange = semanticChange || canonicalID != record.CanonicalID
		record.CanonicalID = canonicalID
	}
	if patch.SupersededBy != nil {
		record.SupersededBy = strings.TrimSpace(*patch.SupersededBy)
	}
	if patch.Archived != nil {
		record.Archived = *patch.Archived
	}
	if patch.Tags != nil {
		record.Tags = normalizeTags(*patch.Tags)
	}
	if patch.Pinned != nil {
		record.Pinned = *patch.Pinned
	}
	if patch.Status != nil {
		next := *patch.Status
		switch next {
		case StatusCandidate, StatusActive, StatusSuperseded, StatusExpired:
		case StatusDeleted:
			return Record{}, fmt.Errorf("memorystore: use DeleteRecord for tombstone deletion")
		default:
			return Record{}, fmt.Errorf("memorystore: invalid status %q", next)
		}
		if record.Status == StatusDeleted {
			return Record{}, fmt.Errorf("memorystore: deleted records must be restored through RestoreRecord")
		}
		if next == StatusActive && record.Status != StatusActive && record.Status != StatusCandidate {
			return Record{}, fmt.Errorf("memorystore: only candidate/active records can be activated")
		}
		if next == StatusCandidate && record.Status == StatusSuperseded {
			return Record{}, fmt.Errorf("memorystore: superseded records cannot return to candidate")
		}
		record.Status = next
	}
	now := time.Now().UTC()
	switch {
	case expectedStatus == StatusActive && record.Status != StatusActive:
		record.ValidUntil = now
	case record.Status == StatusExpired || record.Status == StatusSuperseded:
		if record.ValidUntil.IsZero() {
			record.ValidUntil = now
		}
	case expectedStatus != StatusActive && record.Status == StatusActive:
		record.ValidFrom = now
		record.ValidUntil = time.Time{}
	case semanticChange && record.Status == StatusActive:
		record.ValidFrom = now
		record.ValidUntil = time.Time{}
	}
	if err := validateRecordMetadata(&record); err != nil {
		return Record{}, err
	}
	record.Revision++
	record.UpdatedAt = now
	tagsJSON, _ := json.Marshal(record.Tags)
	metadataJSON, _ := json.Marshal(record.Metadata)
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := validateMaintenanceLeaseTx(ctx, tx, record.ProjectKey); err != nil {
		return Record{}, err
	}
	if err := checkRecordSessionPurgeFenceTx(ctx, tx, record); err != nil {
		return Record{}, err
	}
	scopePredicate, scopeArgs, err := s.memoryScopeVisibility(ctx, "", ScopePermissionWrite, now)
	if err != nil {
		return Record{}, err
	}
	writeArgs := make([]interface{}, 0, 3+len(scopeArgs))
	writeArgs = append(writeArgs, record.ID)
	writeArgs = append(writeArgs, scopeArgs...)
	writeArgs = append(writeArgs, expectedRevision, string(expectedStatus))
	execArgs := []interface{}{
		record.Text, record.NormalizedText, string(tagsJSON), boolInt(record.Pinned),
		string(record.Status), record.ContentHash, record.Revision,
		record.UpdatedAt.UTC().Format(time.RFC3339Nano), string(metadataJSON),
		record.Title, record.Summary, record.CanonicalID, nullableString(record.SupersededBy), boolInt(record.Archived),
		nullableTime(record.ValidFrom), nullableTime(record.ValidUntil),
	}
	execArgs = append(execArgs, writeArgs...)
	res, err := tx.ExecContext(ctx, `
UPDATE memory_entries
SET text = ?, normalized_text = ?, tags_json = ?, pinned = ?, status = ?,
    content_hash = ?, revision = ?, updated_at = ?, metadata_json = ?,
    title = ?, summary = ?, canonical_id = ?, superseded_by = ?, archived = ?,
    valid_from = ?, valid_until = ?
WHERE id = ? AND `+scopePredicate+` AND revision = ? AND status = ?
`, execArgs...)
	if err != nil {
		return Record{}, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return Record{}, fmt.Errorf("memorystore: record %s changed concurrently", record.ID)
	}
	eventID, err := insertEventIDTx(ctx, tx, record.ProjectKey, record.ID, "updated", "user", record.SourceSessionID, record.Revision, map[string]interface{}{"reason": "manual_patch"})
	if err != nil {
		return Record{}, err
	}
	if err := s.appendCurrentRecordVersionTx(ctx, tx, record.ID, record.ProjectKey,
		"user", "manual patch", "update", eventID); err != nil {
		return Record{}, err
	}
	if err := s.markSummariesStaleForRecordTx(ctx, tx, record.ID, "record_updated"); err != nil {
		return Record{}, err
	}
	if err := tx.Commit(); err != nil {
		return Record{}, err
	}
	return record, nil
}

// MarkConflictOpenQuestion is the compatibility entry point for recording
// non-destructive conflict diagnostics. New callers should provide exact
// preferred/competing pairs through MarkConflictReview.
func (s *Store) MarkConflictOpenQuestion(ctx context.Context, ids []string, reason string) error {
	if len(ids) == 0 {
		return nil
	}
	pairs := make([]ConflictReviewPair, 0, len(ids))
	for _, id := range uniqueStrings(ids) {
		pairs = append(pairs, ConflictReviewPair{PreferredID: id})
	}
	return s.markConflictReview(ctx, pairs, reason, "open_question")
}

// MarkConflictReview stores a durable, non-destructive memory_conflict event
// for each participant. Both records remain active until an explicit
// correction or user action resolves the conflict.
func (s *Store) MarkConflictReview(ctx context.Context, pairs []ConflictReviewPair, reason string) error {
	return s.markConflictReview(ctx, pairs, reason, "memory_conflict")
}

func (s *Store) markConflictReview(
	ctx context.Context,
	pairs []ConflictReviewPair,
	reason, eventType string,
) error {
	if len(pairs) == 0 {
		return nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "conflict_requires_review"
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		eventType = "memory_conflict"
	}
	db, err := s.ensureV2()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := validateMaintenanceLeaseTx(ctx, tx, s.cfg.ProjectKey); err != nil {
		return err
	}

	seenPairs := make(map[string]struct{}, len(pairs))
	for _, pair := range pairs {
		pair.PreferredID = strings.TrimSpace(pair.PreferredID)
		pair.CompetingID = strings.TrimSpace(pair.CompetingID)
		if pair.PreferredID == "" && pair.CompetingID == "" {
			return fmt.Errorf("memorystore: conflict review requires at least one record id")
		}
		if pair.PreferredID == "" {
			pair.PreferredID, pair.CompetingID = pair.CompetingID, ""
		}
		if pair.PreferredID == pair.CompetingID {
			pair.CompetingID = ""
		}
		key := pair.PreferredID + "\x00" + pair.CompetingID
		if _, duplicate := seenPairs[key]; duplicate {
			continue
		}
		seenPairs[key] = struct{}{}

		preferred, err := loadRecordTx(ctx, tx, pair.PreferredID, s.tenantID(), s.cfg.ProjectKey)
		if err != nil {
			return err
		}
		if preferred.Status != StatusActive {
			return fmt.Errorf("memorystore: conflict review requires active record %s", preferred.ID)
		}
		var competing *Record
		if pair.CompetingID != "" {
			record, err := loadRecordTx(ctx, tx, pair.CompetingID, s.tenantID(), s.cfg.ProjectKey)
			if err != nil {
				return err
			}
			if record.Status != StatusActive {
				return fmt.Errorf("memorystore: conflict review requires active record %s", record.ID)
			}
			competing = &record
		}

		payload := map[string]interface{}{
			"reason":    reason,
			"preferred": conflictAuditParticipant(preferred, preferred.Revision),
		}
		if competing != nil {
			payload["competing"] = conflictAuditParticipant(*competing, competing.Revision)
		}
		if err := insertEventTx(ctx, tx, preferred.ProjectKey, preferred.ID, eventType,
			"consolidation", preferred.SourceSessionID, preferred.Revision, payload); err != nil {
			return err
		}
		if competing != nil {
			if err := insertEventTx(ctx, tx, competing.ProjectKey, competing.ID, eventType,
				"consolidation", competing.SourceSessionID, competing.Revision, payload); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func conflictAuditParticipant(record Record, version int64) map[string]interface{} {
	sourceIDs := append([]string(nil), record.SourceRefs...)
	if len(sourceIDs) == 0 && len(record.SourceMessageIDs) > 0 {
		sourceIDs = append(sourceIDs, record.SourceMessageIDs...)
	}
	return map[string]interface{}{
		"memory_id":  record.ID,
		"version":    version,
		"confidence": record.Confidence,
		"source_ids": sourceIDs,
	}
}

func (s *Store) DeleteRecord(ctx context.Context, id string) error {
	db, err := s.ensureV2()
	if err != nil {
		return err
	}
	record, err := s.GetRecord(ctx, id)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	tx, err := db.BeginTx(ctx, sqliteutil.WriteTxOptions)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := validateMaintenanceLeaseTx(ctx, tx, record.ProjectKey); err != nil {
		return err
	}
	if err := checkRecordSessionPurgeFenceTx(ctx, tx, record); err != nil {
		return err
	}
	scopePredicate, scopeArgs, err := s.memoryScopeVisibility(ctx, "", ScopePermissionWrite, now)
	if err != nil {
		return err
	}
	deleteArgs := []interface{}{
		now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano),
		record.ID,
	}
	deleteArgs = append(deleteArgs, scopeArgs...)
	deleteArgs = append(deleteArgs, record.Revision, string(record.Status))
	res, err := tx.ExecContext(ctx, `
UPDATE memory_entries
SET status = 'deleted', deleted_at = ?, valid_until = ?,
    revision = revision + 1, updated_at = ?
WHERE id = ? AND `+scopePredicate+` AND revision = ? AND status = ?
`, deleteArgs...)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return fmt.Errorf("memorystore: record %s changed concurrently", record.ID)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO memory_suppressions (
    id, scope, project_key, content_hash, reason, source_memory_id, created_at, metadata_json,
    tenant_id, owner_id, agent_id, task_id, scope_kind, scope_key
) VALUES (?, ?, ?, ?, 'deleted', ?, ?, '{}', ?, ?, ?, ?, ?, ?)
`, "sup_"+uuid.NewString(), string(record.Scope), record.ProjectKey, record.ContentHash, record.ID, nowText(),
		record.TenantID, record.OwnerID, record.AgentID, record.TaskID, string(record.ScopeKind), record.ScopeKey); err != nil {
		return err
	}
	eventID, err := insertEventIDTx(ctx, tx, record.ProjectKey, record.ID, "deleted", "user", record.SourceSessionID, record.Revision+1, map[string]interface{}{"reason": "manual_delete"})
	if err != nil {
		return err
	}
	if err := s.appendCurrentRecordVersionTx(ctx, tx, record.ID, record.ProjectKey,
		"user", "manual delete", "delete", eventID); err != nil {
		return err
	}
	if err := s.markSummariesStaleForRecordTx(ctx, tx, record.ID, "record_deleted"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SetSessionMode(ctx context.Context, sessionID string, mode SessionMode, projectKey string) error {
	db, err := s.ensureV2()
	if err != nil {
		return err
	}
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("memorystore: session id is required")
	}
	switch mode {
	case SessionModeEnabled, SessionModeDisabled, SessionModePolluted:
	default:
		return fmt.Errorf("memorystore: invalid session mode")
	}
	if strings.TrimSpace(projectKey) == "" {
		projectKey = s.cfg.ProjectKey
	}
	_, err = db.ExecContext(ctx, `
INSERT INTO memory_session_modes (session_id, scope, project_key, mode, updated_at, metadata_json)
VALUES (?, 'project', ?, ?, ?, '{}')
ON CONFLICT(project_key, session_id) DO UPDATE SET mode = excluded.mode, scope = excluded.scope,
    updated_at = excluded.updated_at
`, strings.TrimSpace(sessionID), projectKey, string(mode), nowText())
	return err
}

func (s *Store) GetSessionMode(ctx context.Context, sessionID string) (SessionMode, error) {
	db, err := s.ensureV2()
	if err != nil {
		return "", err
	}
	var mode string
	err = db.QueryRowContext(ctx, `
SELECT mode FROM memory_session_modes WHERE session_id = ? AND project_key = ?
`, strings.TrimSpace(sessionID), s.cfg.ProjectKey).Scan(&mode)
	if errorsIsNoRows(err) {
		return SessionModeEnabled, nil
	}
	if err != nil {
		return "", err
	}
	return SessionMode(mode), nil
}

func (s *Store) Status(ctx context.Context) (StatusReport, error) {
	report := StatusReport{
		Mode:                s.cfg.Mode,
		Scope:               "project",
		DBPath:              s.v2Path,
		ByStatus:            map[string]int{},
		ByFreshness:         map[string]int{},
		Jobs:                map[string]int{},
		JobsByKind:          map[string]map[string]int{},
		TurnDigests:         map[string]int{},
		TurnWindows:         map[string]int{},
		ExtractionJobCounts: map[string]int{},
	}
	if !s.v2Configured() {
		notes, err := s.loadAll()
		if err != nil {
			return report, err
		}
		report.Total = len(notes)
		report.ByStatus["active"] = len(notes)
		report.ByFreshness["fresh"] = len(notes)
		for _, note := range notes {
			if strings.EqualFold(strings.TrimSpace(note.Source), "manual") {
				report.ManualCount++
			}
		}
		report.Fallback = true
		report.FallbackReason = "mode_off"
		report.SearchBackend = "legacy_jsonl"
		return report, nil
	}
	db, err := s.ensureV2()
	if err != nil {
		report.Fallback = true
		report.FallbackReason = err.Error()
		report.SearchBackend = "unavailable"
		return report, err
	}
	report.SearchBackend = "like_fallback"
	if s.ftsEnabled {
		report.SearchBackend = "fts5"
	}
	var version int
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version)
	report.SchemaVersion = version
	rows, err := db.QueryContext(ctx, `
SELECT status, COUNT(1) FROM memory_entries
WHERE tenant_id = ? AND project_key = ?
GROUP BY status
`, s.tenantID(), s.cfg.ProjectKey)
	if err == nil {
		for rows.Next() {
			var status string
			var count int
			if scanErr := rows.Scan(&status, &count); scanErr == nil {
				report.ByStatus[status] = count
				report.Total += count
			}
		}
		_ = rows.Close()
	}
	_ = db.QueryRowContext(ctx, `
SELECT COUNT(1) FROM memory_entries
WHERE tenant_id = ? AND project_key = ? AND source_kind = 'manual'
`, s.tenantID(), s.cfg.ProjectKey).Scan(&report.ManualCount)
	rows, err = db.QueryContext(ctx, `
SELECT freshness_status, COUNT(1) FROM memory_entries
WHERE tenant_id = ? AND project_key = ?
GROUP BY freshness_status
`, s.tenantID(), s.cfg.ProjectKey)
	if err == nil {
		for rows.Next() {
			var freshness string
			var count int
			if scanErr := rows.Scan(&freshness, &count); scanErr == nil {
				report.ByFreshness[freshness] = count
			}
		}
		_ = rows.Close()
	}
	var summaryRevision int64
	var summaryStatus, summaryFreshness string
	err = db.QueryRowContext(ctx, `
SELECT revision, status, freshness_status FROM memory_summaries
WHERE tenant_id = ? AND project_key = ? AND scope_kind = 'project' AND scope_key = ?
  AND status = 'active' ORDER BY revision DESC LIMIT 1
`, s.tenantID(), s.cfg.ProjectKey, s.cfg.ProjectKey).Scan(&summaryRevision, &summaryStatus, &summaryFreshness)
	if err == nil {
		report.SummaryRevision = summaryRevision
		report.SummaryStatus = summaryStatus
		report.SummaryFreshness = summaryFreshness
	}
	_ = db.QueryRowContext(ctx, `
SELECT COUNT(1) FROM memory_entries
WHERE tenant_id = ? AND project_key = ? AND status = 'active' AND pinned = 1
`, s.tenantID(), s.cfg.ProjectKey).Scan(&report.PinnedCount)
	report.InjectionMode = s.cfg.InjectionMode
	rows, err = db.QueryContext(ctx, `SELECT kind, status, COUNT(1) FROM memory_jobs WHERE tenant_id = ? AND project_key = ? GROUP BY kind, status`, s.tenantID(), s.cfg.ProjectKey)
	if err == nil {
		for rows.Next() {
			var kind, status string
			var count int
			if scanErr := rows.Scan(&kind, &status, &count); scanErr == nil {
				report.Jobs[status] += count
				if report.JobsByKind[kind] == nil {
					report.JobsByKind[kind] = map[string]int{}
				}
				report.JobsByKind[kind][status] = count
			}
		}
		_ = rows.Close()
	}
	for _, kind := range []string{"phase1_extract", "phase1_extract/v2"} {
		for _, count := range report.JobsByKind[kind] {
			report.ExtractionJobsTotal += count
		}
	}
	_ = db.QueryRowContext(ctx, `
SELECT COUNT(1) FROM memory_jobs
WHERE tenant_id = ? AND project_key = ?
  AND COALESCE(deadline_at, '') = ''
  AND status NOT IN ('succeeded', 'cancelled', 'dead_letter')
`, s.tenantID(), s.cfg.ProjectKey).Scan(&report.MissingDeadlineJobs)
	rows, err = db.QueryContext(ctx, `SELECT status, COUNT(1) FROM memory_turn_digests WHERE tenant_id = ? AND project_key = ? GROUP BY status`, s.tenantID(), s.cfg.ProjectKey)
	if err == nil {
		for rows.Next() {
			var status string
			var count int
			if scanErr := rows.Scan(&status, &count); scanErr == nil {
				report.TurnDigests[status] = count
			}
		}
		_ = rows.Close()
	}
	rows, err = db.QueryContext(ctx, `SELECT status, COUNT(1) FROM memory_turn_windows WHERE tenant_id = ? AND project_key = ? GROUP BY status`, s.tenantID(), s.cfg.ProjectKey)
	if err == nil {
		for rows.Next() {
			var status string
			var count int
			if scanErr := rows.Scan(&status, &count); scanErr == nil {
				report.TurnWindows[status] = count
			}
		}
		_ = rows.Close()
	}
	var pendingDigests, pendingDigestSessions int
	var oldestPending string
	_ = db.QueryRowContext(ctx, `
SELECT
  COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0),
  COUNT(DISTINCT CASE WHEN status = ? THEN session_id END),
  COALESCE(MIN(CASE WHEN status = ? THEN NULLIF(created_at, '') END), ''),
  COALESCE(SUM(CASE WHEN status = ? AND rollup_status = ? THEN 1 ELSE 0 END), 0)
FROM memory_turn_digests
WHERE tenant_id = ? AND project_key = ?
	`, string(TurnDigestPending), string(TurnDigestPending), string(TurnDigestPending),
		string(TurnDigestDone), string(TurnDigestRollupPending),
		s.tenantID(), s.cfg.ProjectKey).Scan(
		&pendingDigests, &pendingDigestSessions, &oldestPending, &report.RollupPendingDigests)
	report.PendingDigestSessions = pendingDigestSessions
	batchSize := s.cfg.TurnDigestBatchSize
	if batchSize <= 0 {
		batchSize = 20
	}
	if pendingDigests > 0 {
		report.PendingDigestBacklogBatches = (pendingDigests + batchSize - 1) / batchSize
	}
	if oldestPending != "" {
		if age := time.Since(parseTime(oldestPending)); age > 0 {
			report.OldestPendingDigestAgeSeconds = int64(age.Seconds())
		}
	}
	metricRows, metricErr := db.QueryContext(ctx, `
SELECT metric, value FROM memory_runtime_metrics
WHERE project_key = ? AND metric IN (?, ?)
	`, s.cfg.ProjectKey, MetricRecoveredDigestSessions, MetricReadUsageWriteFailures)
	if metricErr == nil {
		for metricRows.Next() {
			var metric string
			var value int64
			if scanErr := metricRows.Scan(&metric, &value); scanErr == nil {
				switch metric {
				case MetricRecoveredDigestSessions:
					report.RecoveredDigestSessions = value
				case MetricReadUsageWriteFailures:
					report.ReadUsageWriteFailures = value
				}
			}
		}
		_ = metricRows.Close()
	}
	// Keep the extraction backlog separate from the generic job map.  The
	// latter is intentionally retained for compatibility, while these
	// counters answer the operational questions "pending, leased, retry or
	// dead-letter?" without requiring callers to re-scan the whole job table.
	now := time.Now().UTC()
	var pendingExtractionSessions map[string]struct{}
	rows, err = db.QueryContext(ctx, `
SELECT status, COALESCE(session_id, ''), COALESCE(job_key, ''), COALESCE(created_at, ''),
       COALESCE(retry_at, ''), COALESCE(dead_letter_at, ''),
       COALESCE(finished_at, '')
FROM memory_jobs
WHERE tenant_id = ? AND project_key = ? AND (kind = 'phase1_extract' OR kind = 'phase1_extract/v2')
`, s.tenantID(), s.cfg.ProjectKey)
	if err == nil {
		for rows.Next() {
			var status, sessionID, jobKey, createdAt, retryAt, deadLetterAt, finishedAt string
			if scanErr := rows.Scan(&status, &sessionID, &jobKey, &createdAt, &retryAt,
				&deadLetterAt, &finishedAt); scanErr != nil {
				continue
			}
			status = strings.TrimSpace(status)
			isDeadLetter := status == string(JobStatusDeadLetter) || strings.TrimSpace(deadLetterAt) != ""
			if isDeadLetter {
				report.DeadLetterJobs++
				report.ExtractionJobCounts["dead_letter"]++
			} else if status == string(JobStatusPending) {
				report.PendingExtractionJobs++
				report.ExtractionJobCounts["pending"]++
				if retryAt != "" && !parseTime(retryAt).IsZero() && parseTime(retryAt).After(now) {
					report.ExtractionJobCounts["retry"]++
				}
				if sessionID = extractionJobSessionID(sessionID, jobKey); sessionID != "" {
					// A map is unnecessary for the common case, but using a
					// temporary set prevents a session with multiple pending
					// ranges from inflating the session count.
					if pendingExtractionSessions == nil {
						pendingExtractionSessions = make(map[string]struct{})
					}
					pendingExtractionSessions[sessionID] = struct{}{}
				}
				if created := parseTime(createdAt); !created.IsZero() {
					age := now.Sub(created)
					if age > 0 && (report.OldestPendingJobAgeSeconds == 0 || age > time.Duration(report.OldestPendingJobAgeSeconds)*time.Second) {
						report.OldestPendingJobAgeSeconds = int64(age.Seconds())
					}
				}
			} else if status == string(JobStatusRunning) {
				report.ExtractionJobCounts["leased"]++
			} else {
				report.ExtractionJobCounts[status]++
			}
			if status == string(JobStatusSucceeded) {
				if finished := parseTime(finishedAt); !finished.IsZero() &&
					(report.LastExtractionAt == "" || finished.After(parseTime(report.LastExtractionAt))) {
					report.LastExtractionAt = finished.UTC().Format(time.RFC3339Nano)
				}
			}
		}
		_ = rows.Err()
		_ = rows.Close()
		report.PendingExtractionSessions = len(pendingExtractionSessions)
	}
	rows, err = db.QueryContext(ctx, `
SELECT kind, id, job_key, COALESCE(session_id, ''), status, priority, attempt,
       COALESCE(created_at, ''), COALESCE(available_at, ''),
       COALESCE(lease_until, ''), COALESCE(deadline_at, ''),
       COALESCE(dead_letter_at, ''), COALESCE(dead_letter_reason, ''),
       COALESCE(last_error, '')
FROM memory_jobs
WHERE tenant_id = ? AND project_key = ? AND (kind = 'phase1_extract' OR kind = 'phase1_extract/v2')
ORDER BY CASE
           WHEN status = 'pending' THEN 0
           WHEN status = 'running' THEN 1
           WHEN status = 'failed' THEN 2
           WHEN status = 'dead_letter' THEN 3
           ELSE 4
         END,
         CASE WHEN status IN ('pending', 'running') THEN created_at END ASC,
         created_at DESC
LIMIT 20
`, s.tenantID(), s.cfg.ProjectKey)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var job JobDiagnostic
			if scanErr := rows.Scan(&job.Kind, &job.ID, &job.JobKey, &job.SessionID,
				&job.Status, &job.Priority, &job.Attempt, &job.CreatedAt,
				&job.AvailableAt, &job.LeaseUntil, &job.TimeoutAt,
				&job.DeadLetterAt, &job.DeadLetterReason, &job.LastError); scanErr == nil {
				job.SessionID = extractionJobSessionID(job.SessionID, job.JobKey)
				report.ExtractionJobs = append(report.ExtractionJobs, job)
			}
		}
	}
	return report, nil
}

func (s *Store) ListRecallTraces(ctx context.Context, sessionID string, limit int) ([]RecallTrace, error) {
	db, err := s.ensureV2()
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	args := []interface{}{s.tenantID(), s.cfg.ProjectKey}
	where := []string{"tenant_id = ?", "project_key = ?"}
	if strings.TrimSpace(sessionID) != "" {
		where = append(where, "session_id = ?")
		args = append(args, strings.TrimSpace(sessionID))
	}
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, `
SELECT id, session_id, COALESCE(turn_id, ''), project_key, query_hash,
       COALESCE(query_preview, ''), COALESCE(summary_revision, 0),
       candidate_count, filtered_count, selected_ids_json, dropped_json,
       token_estimate, token_budget, COALESCE(budget_source, ''), injected,
       created_at
FROM memory_recall_traces
WHERE `+strings.Join(where, " AND ")+`
ORDER BY created_at DESC LIMIT ?
`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	traces := make([]RecallTrace, 0, limit)
	for rows.Next() {
		var (
			trace                                 RecallTrace
			id, session, turn, project, queryHash sql.NullString
			preview, selectedJSON, droppedJSON    sql.NullString
			budgetSource, createdAt               sql.NullString
			summaryRevision, candidate, filtered  sql.NullInt64
			tokens, budget, injected              sql.NullInt64
		)
		if err := rows.Scan(&id, &session, &turn, &project, &queryHash, &preview,
			&summaryRevision, &candidate, &filtered, &selectedJSON, &droppedJSON,
			&tokens, &budget, &budgetSource, &injected, &createdAt); err != nil {
			return nil, err
		}
		trace = RecallTrace{
			ID: id.String, SessionID: session.String, TurnID: turn.String,
			ProjectKey: project.String, QueryHash: queryHash.String,
			QueryPreview: preview.String, SummaryRevision: summaryRevision.Int64,
			CandidateCount: int(candidate.Int64), FilteredCount: int(filtered.Int64),
			TokenEstimate: int(tokens.Int64), TokenBudget: int(budget.Int64),
			BudgetSource: budgetSource.String, Injected: injected.Int64 != 0,
			CreatedAt: parseTime(createdAt.String),
		}
		_ = json.Unmarshal([]byte(selectedJSON.String), &trace.SelectedIDs)
		_ = json.Unmarshal([]byte(droppedJSON.String), &trace.Dropped)
		traces = append(traces, trace)
	}
	return traces, rows.Err()
}

func (s *Store) recordRecallTrace(opts InjectOptions, selection Selection) error {
	if strings.TrimSpace(opts.SessionID) == "" {
		return nil
	}
	if s == nil || !s.cfg.RecallTraceEnabled {
		return nil
	}
	rate := s.cfg.RecallTraceSampleRate
	if rate <= 0 {
		return nil
	}
	if rate < 1 && rand.Float64() >= rate {
		return nil
	}
	db, err := s.ensureV2()
	if err != nil {
		return err
	}
	budget := opts.TokenBudget
	if budget <= 0 {
		budget = DefaultTokenBudget
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(opts.Query)))
	selected, _ := json.Marshal(selection.IDs)
	dropped, _ := json.Marshal(selection.Dropped)
	preview := strings.TrimSpace(opts.Query)
	preview, _ = memoryredact.Redact(preview)
	if runes := []rune(preview); len(runes) > 160 {
		preview = string(runes[:160]) + "…"
	}
	traceScope, err := normalizeScopeContext(opts.Scope, s.defaultScopeContext())
	if err != nil {
		return err
	}
	traceKind := normalizeScopeKind(traceScope.Scope)
	if traceKind == "" {
		traceKind = ScopeProject
	}
	traceKey := traceScope.ProjectKey
	switch traceKind {
	case ScopeUser, ScopeProfile:
		traceKey = firstNonEmpty(traceScope.OwnerID, traceScope.ProjectKey)
	case ScopeAgent:
		traceKey = firstNonEmpty(traceScope.AgentID, traceScope.ProjectKey)
	case ScopeSession:
		traceKey = firstNonEmpty(traceScope.SessionID, traceScope.ProjectKey)
	case ScopeTask:
		traceKey = firstNonEmpty(traceScope.TaskID, traceScope.ProjectKey)
	}
	_, err = db.ExecContext(context.Background(), `
INSERT INTO memory_recall_traces (
    id, session_id, turn_id, project_key, query_hash, query_preview,
    summary_revision, candidate_count, filtered_count, selected_ids_json,
    dropped_json, token_estimate, token_budget, budget_source, injected, created_at,
    tenant_id, owner_id, agent_id, task_id, scope_kind, scope_key
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'contextmgr', ?, ?,
	          ?, ?, ?, ?, ?, ?)
`, "trace_"+uuid.NewString(), strings.TrimSpace(opts.SessionID), nullableString(opts.TurnID),
		s.cfg.ProjectKey, hex.EncodeToString(sum[:]), preview, selection.Revision,
		selection.CandidateCount, selection.FilteredCount, string(selected),
		string(dropped), selection.TokenEstimate, budget, boolInt(len(selection.IDs) > 0), nowText(),
		traceScope.TenantID, traceScope.OwnerID, traceScope.AgentID, traceScope.TaskID,
		string(traceKind), traceKey)
	return err
}

// extractionJobSessionID resolves the session identity for legacy rows that
// predate the explicit session_id column. New rows should always carry
// session_id; job_key remains a compatibility fallback for historical work.
func extractionJobSessionID(sessionID, jobKey string) string {
	if id := strings.TrimSpace(sessionID); id != "" {
		return id
	}
	key := strings.TrimSpace(jobKey)
	if strings.HasPrefix(key, "session:") {
		rest := strings.TrimPrefix(key, "session:")
		if index := strings.IndexByte(rest, ':'); index > 0 {
			return strings.TrimSpace(rest[:index])
		}
	}
	const marker = ":session:"
	if index := strings.Index(key, marker); index >= 0 {
		rest := key[index+len(marker):]
		if end := strings.IndexByte(rest, ':'); end > 0 {
			return strings.TrimSpace(rest[:end])
		}
	}
	return ""
}
