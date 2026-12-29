package memorystore

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Handoffs are a projection of existing, eligible records, never a second
// transcript or a new write path. A use, promotion or pin cannot renew the TTL.
const handoffTTL = 7 * 24 * time.Hour

// Keep the pre-LIMIT filter in sync with IsHandoff. Otherwise bursts of window
// summaries would still push durable records out of the recent/usage lanes.
const excludeHandoffSQL = `LOWER(TRIM(m.source_kind)) NOT IN ('turn_window','task_completion','handoff')
 AND LOWER(TRIM(m.retention_class)) <> 'ephemeral'
 AND LOWER(TRIM(m.kind)) NOT IN ('open_question','task','task_state','task_trace','task_outcome','episodic','handoff')`

func (r Record) IsHandoff() bool {
	switch strings.ToLower(strings.TrimSpace(r.SourceKind)) {
	case "turn_window", "task_completion", "handoff":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(r.Kind)) {
	case "open_question", "task", "task_state", "task_trace", "task_outcome", "episodic", "handoff":
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.RetentionClass), "ephemeral")
}

// Only a standalone continuation can use the last topic as a substitute for
// the goal. "Continue fixing X" still needs a match on X, not yesterday's Y.
var continueRequest = regexp.MustCompile(`(?i)^(?:(?:请|按建议|按计划|按上次建议)?(?:继续|接着|恢复)(?:上次|之前|刚才)?(?:的)?(?:任务|工作|进度|处理|实现|实施|开发|检查|修复|做|吧)?|(?:please )?(?:continue|resume|go on|carry on|pick up where we left off)(?: (?:the )?(?:previous |last )?(?:task|work|session|implementation))?)$`)

func recallTopic(opts InjectOptions) (string, bool) {
	goal := firstNonEmpty(opts.CurrentGoal, opts.Query)
	if !continueRequest.MatchString(strings.Trim(goal, " \t\r\n。！!？?.，,")) {
		return strings.TrimSpace(goal), false
	}
	// A previous user topic is useful on a short follow-up, but a list of
	// unrelated past goals would effectively undo the current-topic gate.
	for _, part := range strings.Split(opts.Query, "\n") {
		part = strings.Trim(part, " \t\r\n。！!？?.，,")
		if part != "" && !continueRequest.MatchString(part) {
			return part, true
		}
	}
	return "", true
}

// Only apply this to a standalone continuation already recognized above.
// "继续处理" alone does not identify a task from a different session.
var previousTask = regexp.MustCompile(`(?i)(?:继续|接着|恢复)(?:上次|之前)|\b(?:previous|last)\b|pick up where we left off`)

// Split boilerplate BEFORE making bigrams, otherwise phrases like 当前最新
// produce spurious matches on 前最 as well as on 当前 and 最新.
var handoffFiller = regexp.MustCompile(`继续|接着|上次|之前|任务|进度|项目|工作|恢复|实现|处理|修复|检查|如何|什么|建议|当前|最新|最近|运行|情况|已经|现在|程序|需要|观察|状态|版本|问题|优化|查看|进行|今天|的`)

type handoffTopic struct {
	words, pairs []string
}

func newHandoffTopic(query string) handoffTopic {
	var topic handoffTopic
	for _, token := range tokenize(handoffFiller.ReplaceAllString(query, " ")) {
		switch token {
		case "continue", "resume", "please", "with", "what", "about", "the", "and", "for", "how",
			"task", "work", "fix", "update", "implement", "check", "status", "project", "window", "summary",
			"latest", "current", "recent", "running", "run", "version", "program", "this", "that", "from":
			continue
		}
		// tokenize emits whole mixed fields, their components and unique
		// bigrams. Count each signal only once, not all three forms.
		rs := []rune(token)
		if strings.ContainsFunc(token, isHandoffHan) {
			if len(rs) == 2 && isHandoffHan(rs[0]) && isHandoffHan(rs[1]) {
				topic.pairs = append(topic.pairs, token)
			}
		} else if len(rs) >= 3 && strings.ContainsFunc(token, unicode.IsLetter) {
			topic.words = append(topic.words, token)
		}
	}
	return topic
}

func isHandoffHan(r rune) bool { return unicode.Is(unicode.Han, r) }

func (t handoffTopic) score(record Record) int {
	total := 2*len(t.words) + len(t.pairs)
	if total == 0 {
		return 0
	}
	text := strings.ToLower(record.Text + " " + strings.Join(record.Tags, " "))
	score := 0
	if len(t.words) > 0 {
		words := strings.FieldsFunc(text, func(r rune) bool {
			return isHandoffHan(r) || (!unicode.IsLetter(r) && !unicode.IsDigit(r))
		})
		for _, word := range t.words {
			for _, candidate := range words {
				if candidate == word {
					score += 2
					break
				}
			}
		}
		if score == 0 {
			return 0 // a named topic cannot be satisfied by incidental bigrams
		}
	}
	for _, pair := range t.pairs {
		if strings.Contains(text, pair) {
			score++
		}
	}
	// Require half of the topic and never accept a single incidental pair.
	// A standalone two-character topic (e.g. 火山) can still match directly.
	if score*2 < total || score < min(2, total) {
		return 0
	}
	return score
}

// Add bounded lanes for non-lexical continuation and exact task resumption.
// Scope is still enforced by the store, not inferred from the ranking hints.
func (s *Store) resumeCandidates(ctx context.Context, db *sql.DB, opts InjectOptions, resume bool, now time.Time) ([]Record, error) {
	if !resume && opts.TaskID == "" {
		return nil, nil
	}
	where, base, err := s.memoryScopeVisibility(ctx, "m", ScopePermissionRead, now)
	if err != nil {
		return nil, err
	}
	// A new session is usually a miss. Ordering it by updated_at would let
	// SQLite walk the entire project's recency index to prove that miss.
	var lanes []string
	var args []any
	lane := func(index, predicate, order string, extra ...any) {
		lanes = append(lanes, `SELECT id FROM (SELECT m.id FROM memory_entries m INDEXED BY idx_memory_entries_`+index+`
WHERE `+where+` AND m.scope_kind='project' AND m.scope_key=? AND status='active' AND `+predicate+`
ORDER BY `+order+` LIMIT 16)`)
		args = append(args, base...)
		args = append(args, s.cfg.ProjectKey)
		args = append(args, extra...)
	}
	if resume {
		if opts.SessionID != "" {
			lane("tenant_session", "source_session_id=?", "m.rowid DESC", opts.SessionID)
		}
		if opts.Query != "" || previousTask.MatchString(opts.CurrentGoal) {
			lane("scope_source_kind", "LOWER(source_kind)='turn_window'", "updated_at DESC,id DESC")
			lane("scope_recent", "1", "updated_at DESC,id DESC")
		}
	}
	if opts.TaskID != "" {
		lane("tenant_task", "task_id=?", "m.rowid DESC", opts.TaskID)
	}
	if len(lanes) == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT `+recordVersionSelectColumns+` FROM memory_entries
WHERE id IN (`+strings.Join(lanes, " UNION ")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []Record
	for rows.Next() {
		record, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		if record.IsHandoff() {
			records = append(records, record)
		}
	}
	return records, rows.Err()
}

// At most one progress item competes with ordinary recall. This is not an
// extra slot: it goes through the same limit, category and total token caps.
func (s *Store) selectHandoff(ctx context.Context, db *sql.DB, opts InjectOptions, resume bool, records []Record, evidence []string, now time.Time) (int, error) {
	topic := newHandoffTopic(opts.Query)
	explicit := resume && opts.Query == "" && previousTask.MatchString(opts.CurrentGoal)
	scores := make([]int, len(records))
	var choices []int
	priority := func(r Record) int {
		if opts.TaskID != "" && opts.TaskID == r.TaskID {
			return 2
		}
		if opts.SessionID == r.SourceSessionID {
			return 1
		}
		return 0
	}
	for i, r := range records {
		if !r.IsHandoff() || r.Freshness != FreshnessFresh || r.SourceSessionID == "" ||
			r.CreatedAt.After(now) || !r.CreatedAt.Add(handoffTTL).After(now) {
			continue
		}
		scores[i] = topic.score(r)
		if priority(r) == 2 || explicit || (resume && opts.Query == "" && priority(r) == 1) || scores[i] > 0 {
			choices = append(choices, i)
		}
	}
	if len(choices) == 0 {
		return -1, nil
	}
	sort.Slice(choices, func(i, j int) bool {
		a, b := records[choices[i]], records[choices[j]]
		if priority(a) != priority(b) {
			return priority(a) > priority(b)
		}
		if scores[choices[i]] != scores[choices[j]] {
			return scores[choices[i]] > scores[choices[j]]
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.After(b.CreatedAt)
		}
		return a.ID < b.ID
	})
	// A late rollup can be the newest entry but not the newest progress.
	// Check a bounded shortlist together and rank by the original event time.
	choices = choices[:min(8, len(choices))]
	times, err := s.handoffSourceTimes(ctx, db, records, choices, evidence, now)
	if err != nil {
		return -1, err
	}
	best := -1
	var latest time.Time
	for _, i := range choices {
		if best >= 0 && (priority(records[i]) < priority(records[best]) || scores[i] < scores[best]) {
			break
		}
		at := times[records[i].ID]
		if at.After(latest) && !at.After(now) && at.Add(handoffTTL).After(now) {
			best, latest = i, at
		}
	}
	return best, nil
}

// Validate the project record against its actual evidence. Never surface a raw
// window/episode just because the derived entry was removed or failed review.
func (s *Store) handoffSourceTimes(ctx context.Context, db *sql.DB, records []Record, choices []int, evidence []string, now time.Time) (map[string]time.Time, error) {
	type source struct {
		ID       string
		Revision int64
		Window   string
	}
	sources := make([]source, 0, len(choices))
	for _, i := range choices {
		r := records[i]
		window, _ := r.Metadata["window_id"].(string)
		sources = append(sources, source{r.ID, r.Revision, window})
	}
	sourcesJSON, _ := json.Marshal(sources)
	stableJSON, _ := json.Marshal(evidence)
	where, args := s.projectSummarySource(now)
	args = append([]any{string(sourcesJSON)}, args...)
	rows, err := db.QueryContext(ctx, `
SELECT m.id, COALESCE(NULLIF(e.ended_at,''), src.source_updated_at, m.created_at)
FROM json_each(?) item
CROSS JOIN memory_entries m ON m.id=json_extract(item.value,'$.ID') AND m.revision=json_extract(item.value,'$.Revision')
JOIN memory_sources src ON src.memory_id=m.id AND src.session_id=m.source_session_id
 AND src.source_session_generation=m.source_session_generation AND src.source_kind=m.source_kind
LEFT JOIN memory_episodes e ON e.memory_id=m.id AND e.tenant_id=m.tenant_id AND e.project_key=m.project_key
 AND e.session_id=m.source_session_id AND e.task_id=m.task_id
WHERE `+where+` AND m.status='active' AND m.freshness_status='fresh'
 AND (LOWER(TRIM(m.source_kind))<>'turn_window' OR EXISTS (
   SELECT 1 FROM memory_turn_windows w WHERE w.id=json_extract(item.value,'$.Window') AND w.tenant_id=m.tenant_id AND w.project_key=m.project_key
    AND w.session_id=m.source_session_id AND w.session_generation=m.source_session_generation
    AND w.status='done' AND w.source_hash=src.source_hash AND w.source_revision=src.source_revision
    AND w.summary_text=m.text))
 AND (LOWER(TRIM(m.source_kind))<>'task_completion' OR e.outcome IN ('blocked','partial','failed'))
 AND NOT EXISTS (
   SELECT 1 FROM memory_episodes t WHERE t.tenant_id=m.tenant_id AND t.project_key=m.project_key
    AND t.session_id=m.source_session_id AND (COALESCE(m.task_id,'')='' OR t.task_id=m.task_id)
    AND t.outcome IN ('success','cancelled') AND COALESCE(NULLIF(t.ended_at,''), t.created_at) >=
        COALESCE(NULLIF(e.ended_at,''), src.source_updated_at, m.created_at))
`+handoffEvidenceGate, append(args, string(stableJSON))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	times := make(map[string]time.Time, len(choices))
	for rows.Next() {
		var id, origin string
		if err := rows.Scan(&id, &origin); err != nil {
			return nil, err
		}
		times[id] = parseTime(origin)
	}
	return times, rows.Err()
}

// A coarse window can restate a finer-grained fact even though their record
// IDs and content hashes differ. Deduplicate using the original turn/messages
// in this session incarnation. A deleted or superseded claim takes precedence
// even when its derived window is still marked fresh.
const handoffEvidenceGate = `
 AND NOT EXISTS (
   SELECT 1 FROM memory_sources other INDEXED BY idx_memory_sources_session_generation
   JOIN memory_entries linked ON linked.id=other.memory_id
   WHERE other.session_id=src.session_id AND other.source_session_generation=src.source_session_generation
     AND linked.tenant_id=m.tenant_id AND linked.project_key=m.project_key AND linked.id<>m.id
     AND (linked.status IN ('deleted','superseded') OR linked.id IN (SELECT value FROM json_each(?)))
     AND ((other.turn_id<>'' AND other.turn_id=src.turn_id) OR EXISTS (
       SELECT 1 FROM json_each(other.message_ids_json) a JOIN json_each(src.message_ids_json) b ON a.value=b.value
       WHERE a.value<>'')))`
