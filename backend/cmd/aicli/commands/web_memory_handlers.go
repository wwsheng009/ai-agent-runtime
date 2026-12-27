package commands

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	runtimecfg "github.com/wwsheng009/ai-agent-runtime/internal/config"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryconfig"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
)

const chatWebMemoryStatusTimeout = 10 * time.Second

// HandleChatWebAPIMemory is the local, token-protected memory observation
// surface. It is read-only and never creates a v2 store when memory.mode=off.
//
//	GET /web/api/memory[/status]
//	GET /web/api/memory/backlog
//	GET /web/api/memory/recall
//	GET /web/api/memory/records
func HandleChatWebAPIMemory(w http.ResponseWriter, r *http.Request) {
	if r == nil || r.Method != http.MethodGet {
		writeWebAPIJSON(w, http.StatusMethodNotAllowed, chatWebMemoryError(
			"memory_method_not_allowed", "method not allowed"))
		return
	}
	subPath := strings.Trim(strings.TrimPrefix(r.URL.Path, ChatWebAPIMemoryPath), "/")
	switch subPath {
	case "", "status", "backlog", "recall", "records":
	default:
		writeWebAPIJSON(w, http.StatusNotFound, chatWebMemoryError(
			"memory_not_found", "unknown memory subpath"))
		return
	}

	session := chatWebSession()
	sessionID := chatWebCurrentSessionID()
	runtimeConfig := runtimecfg.DefaultRuntimeConfig()
	if session != nil {
		// Pass session.Config so runtime.yaml discovery uses the same .aicli
		// user/project layer stack as the config page. Passing nil here silently
		// skips global discovery and makes the memory page report mode=off.
		runtimeConfig = loadRuntimeToolConfig(session.Config, session)
	}
	host := localChatRuntimeHostOf(session)
	workspacePath := ""
	if session != nil {
		workspacePath = resolveChatProjectMemoryRoot(session)
	}
	configSettings := memoryconfig.SettingsFromRuntime(runtimeConfig)
	memoryConfigPath := ""
	if session != nil {
		if target, err := chatWebMemoryWriteTarget(session, runtimeConfig); err == nil {
			memoryConfigPath = target
		}
	}
	mode := "off"
	trigger := ""
	consolidationEnabled := false
	if host != nil && host.MemoryRuntime != nil {
		mode = strings.ToLower(strings.TrimSpace(host.MemoryRuntime.Config.Mode))
		consolidationEnabled = !host.MemoryRuntime.Config.ConsolidationDisabled
		if host.RuntimeConfig != nil {
			trigger = strings.ToLower(strings.TrimSpace(host.RuntimeConfig.Memory.Generation.Trigger))
		}
	} else if runtimeConfig != nil {
		mode = strings.ToLower(strings.TrimSpace(runtimeConfig.Memory.Mode))
		trigger = strings.ToLower(strings.TrimSpace(runtimeConfig.Memory.Generation.Trigger))
		consolidationEnabled = runtimeConfig.Memory.Consolidation.Enabled
	}
	if mode == "" {
		mode = "off"
	}
	if mode != "on" && mode != "shadow" {
		payload := map[string]interface{}{
			"available": false, "mode": mode, "scope": "project",
			"reason": "mode_off", "trigger": trigger,
			"consolidation":      map[string]interface{}{"enabled": consolidationEnabled},
			"config":             configSettings,
			"config_mode":        configSettings.Mode,
			"memory_config_path": memoryConfigPath,
			"workspace_path":     workspacePath,
			"session_id":         sessionID,
			"records":            []chatWebMemoryRecordView{},
			"items":              []chatWebMemoryRecordView{},
			"recall_traces":      []map[string]interface{}{},
		}
		writeWebAPIJSON(w, http.StatusOK, payload)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), chatWebMemoryStatusTimeout)
	defer cancel()

	var (
		store    *memorystore.Store
		runtime  *memoryruntime.Runtime
		storeErr error
	)
	if host != nil && host.MemoryRuntime != nil && host.MemoryRuntime.Store != nil {
		runtime = host.MemoryRuntime
		store, storeErr = runtime.Store.DiagnosticView(ctx)
	} else {
		store, storeErr = chatMemoryStore(session, true)
		runtime = &memoryruntime.Runtime{Store: store}
	}
	if storeErr != nil {
		writeWebAPIJSON(w, http.StatusServiceUnavailable, chatWebMemoryError(
			"memory_store_unavailable", "memory store unavailable"))
		return
	}
	defer store.Close()
	projectKey := store.ProjectKey()

	if subPath == "records" {
		recordQuery, queryErr := chatWebMemoryRecordQuery(r)
		if queryErr != nil {
			writeWebAPIJSON(w, http.StatusBadRequest, chatWebMemoryError(
				"memory_invalid_filter", queryErr.Error()))
			return
		}
		page, err := store.SearchRecords(ctx, recordQuery)
		if err != nil {
			writeWebAPIJSON(w, http.StatusServiceUnavailable, chatWebMemoryError(
				"memory_records_unavailable", "memory records unavailable"))
			return
		}
		items := chatWebMemoryRecordViews(page.Items)
		writeWebAPIJSON(w, http.StatusOK, map[string]interface{}{
			"available": true, "mode": mode, "scope": "project",
			"workspace_path": workspacePath, "project_key": projectKey,
			"session_id": sessionID, "items": items, "count": len(items),
			"next_cursor": page.NextCursor, "search_backend": page.Backend,
			"limit": recordQuery.Limit,
		})
		return
	}

	if subPath == "backlog" {
		report, err := runtime.PreviewJobBacklog(ctx, 100)
		if err != nil {
			writeWebAPIJSON(w, http.StatusServiceUnavailable, chatWebMemoryError(
				"memory_backlog_unavailable", "memory backlog unavailable"))
			return
		}
		writeWebAPIJSON(w, http.StatusOK, map[string]interface{}{
			"available": true, "mode": mode, "scope": "project",
			"backlog": report,
		})
		return
	}

	recall, recallErr := memoryRecallView(ctx, store, sessionID)
	if recallErr != nil && subPath == "recall" {
		writeWebAPIJSON(w, http.StatusServiceUnavailable, chatWebMemoryError(
			"memory_recall_unavailable", "memory recall traces unavailable"))
		return
	}
	if subPath == "recall" {
		writeWebAPIJSON(w, http.StatusOK, map[string]interface{}{
			"available": true, "mode": mode, "scope": "project",
			"session_id": sessionID, "recall_traces": recall,
		})
		return
	}

	report, err := store.Status(ctx)
	if recallErr != nil && !report.Fallback {
		writeWebAPIJSON(w, http.StatusServiceUnavailable, chatWebMemoryError(
			"memory_recall_unavailable", "memory recall traces unavailable"))
		return
	}
	if err != nil && !report.Fallback {
		writeWebAPIJSON(w, http.StatusServiceUnavailable, chatWebMemoryError(
			"memory_status_unavailable", "memory status unavailable"))
		return
	}
	jobs, _ := store.SummarizeJobs(ctx)
	backlog, err := runtime.PreviewJobBacklog(ctx, 100)
	if err != nil {
		writeWebAPIJSON(w, http.StatusServiceUnavailable, chatWebMemoryError(
			"memory_backlog_unavailable", "memory backlog unavailable"))
		return
	}
	summary, _ := store.ActiveSummary(ctx)

	summaryView := map[string]interface{}{}
	if summary != nil {
		summaryView = map[string]interface{}{
			"revision":        summary.Revision,
			"status":          summary.Status,
			"freshness":       summary.Freshness,
			"project_key":     summary.ProjectKey,
			"source_count":    summary.SourceCount,
			"token_estimate":  summary.TokenEstimate,
			"generated_at":    summary.GeneratedAt,
			"input_watermark": summary.InputWatermark,
			"text":            summary.Text,
			"model":           summary.Model,
		}
	}
	statusView := map[string]interface{}{
		"schema_version":                    report.SchemaVersion,
		"total":                             report.Total,
		"manual_count":                      report.ManualCount,
		"by_status":                         report.ByStatus,
		"by_freshness":                      report.ByFreshness,
		"pinned_count":                      report.PinnedCount,
		"injection_mode":                    report.InjectionMode,
		"jobs":                              report.Jobs,
		"jobs_by_kind":                      report.JobsByKind,
		"turn_digests":                      report.TurnDigests,
		"turn_windows":                      report.TurnWindows,
		"rollup_pending_digests":            report.RollupPendingDigests,
		"pending_digest_sessions":           report.PendingDigestSessions,
		"oldest_pending_digest_age_seconds": report.OldestPendingDigestAgeSeconds,
		"pending_digest_backlog_batches":    report.PendingDigestBacklogBatches,
		"extraction": map[string]interface{}{
			"pending_jobs":               report.PendingExtractionJobs,
			"pending_sessions":           report.PendingExtractionSessions,
			"oldest_pending_age_seconds": report.OldestPendingJobAgeSeconds,
			"dead_letter_jobs":           report.DeadLetterJobs,
			"total_jobs":                 report.ExtractionJobsTotal,
			"by_status":                  report.ExtractionJobCounts,
			"last_extraction_at":         report.LastExtractionAt,
		},
		"summary":         summaryView,
		"search_backend":  report.SearchBackend,
		"fallback":        report.Fallback,
		"fallback_reason": report.FallbackReason,
	}
	recordQuery, queryErr := chatWebMemoryRecordQuery(r)
	if queryErr != nil {
		writeWebAPIJSON(w, http.StatusBadRequest, chatWebMemoryError(
			"memory_invalid_filter", queryErr.Error()))
		return
	}
	recordPage, recordErr := store.SearchRecords(ctx, recordQuery)
	records := []chatWebMemoryRecordView{}
	if recordErr == nil {
		records = chatWebMemoryRecordViews(recordPage.Items)
	}
	payload := map[string]interface{}{
		"available":          true,
		"mode":               mode,
		"scope":              "project",
		"trigger":            trigger,
		"consolidation":      map[string]interface{}{"enabled": consolidationEnabled},
		"config":             configSettings,
		"config_mode":        configSettings.Mode,
		"memory_config_path": memoryConfigPath,
		"workspace_path":     workspacePath,
		"project_key":        projectKey,
		"status":             statusView,
		"jobs":               jobs,
		"backlog":            backlog,
		"session_id":         sessionID,
		"records":            records,
		"records_page": map[string]interface{}{
			"count":          len(records),
			"next_cursor":    recordPage.NextCursor,
			"search_backend": recordPage.Backend,
			"limit":          recordQuery.Limit,
		},
		"recall_traces": recall,
	}
	if recordErr != nil {
		payload["records_error"] = "memory_records_unavailable"
	}
	if strings.TrimSpace(report.DBPath) != "" {
		// Keep the path out of the default web payload; it is available through
		// the local CLI for operators who explicitly need it.
		payload["db_redacted"] = true
	}
	writeWebAPIJSON(w, http.StatusOK, payload)
}

func memoryRecallView(ctx context.Context, store *memorystore.Store, sessionID string) ([]map[string]interface{}, error) {
	if store == nil || strings.TrimSpace(sessionID) == "" {
		return []map[string]interface{}{}, nil
	}
	traces, err := store.ListRecallTraces(ctx, sessionID, 20)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]interface{}, 0, len(traces))
	for _, trace := range traces {
		out = append(out, map[string]interface{}{
			"id":               trace.ID,
			"turn_id":          trace.TurnID,
			"summary_revision": trace.SummaryRevision,
			"candidate_count":  trace.CandidateCount,
			"filtered_count":   trace.FilteredCount,
			"selected_ids":     trace.SelectedIDs,
			"token_estimate":   trace.TokenEstimate,
			"token_budget":     trace.TokenBudget,
			"injected":         trace.Injected,
			"created_at":       trace.CreatedAt,
		})
	}
	return out, nil
}

// chatWebMemoryRecordQuery maps the read-only records surface onto the same
// bounded search contract used by the CLI, tools and runtime-server API.
func chatWebMemoryRecordQuery(r *http.Request) (memorystore.RecordSearchQuery, error) {
	query := memorystore.RecordSearchQuery{}
	if r == nil || r.URL == nil {
		return query, nil
	}
	values := r.URL.Query()
	query.Text = chatWebFirstNonEmpty(values.Get("q"), values.Get("query"))
	query.Kinds = chatWebMemoryQueryValues(values["kind"])
	query.Tags = chatWebMemoryQueryValues(values["tag"])
	query.SourceKind = strings.TrimSpace(values.Get("source_kind"))
	query.SourceSessionID = strings.TrimSpace(values.Get("session_id"))
	query.PinnedOnly = chatWebMemoryBoolValue(values.Get("pinned"))
	query.IncludeArchived = chatWebMemoryBoolValue(values.Get("include_archived"))
	statuses, err := chatWebMemoryStatusValues(values["status"])
	if err != nil {
		return query, err
	}
	query.Statuses = statuses

	limit := 50
	if raw := strings.TrimSpace(values.Get("limit")); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed <= 0 {
			return query, fmt.Errorf("limit must be a positive integer")
		}
		limit = parsed
	}
	if limit > 200 {
		limit = 200
	}
	query.Limit = limit

	cursor := strings.TrimSpace(values.Get("cursor"))
	if cursor != "" {
		offset, cursorErr := strconv.Atoi(cursor)
		if cursorErr != nil || offset < 0 {
			return query, fmt.Errorf("cursor must be a non-negative integer")
		}
	}
	query.Cursor = cursor
	return query, nil
}

func chatWebMemoryStatusValues(values []string) ([]memorystore.Status, error) {
	parts := chatWebMemoryQueryValues(values)
	out := make([]memorystore.Status, 0, len(parts))
	for _, part := range parts {
		status := memorystore.Status(strings.ToLower(part))
		switch status {
		case memorystore.StatusCandidate, memorystore.StatusActive,
			memorystore.StatusSuperseded, memorystore.StatusDeleted,
			memorystore.StatusExpired:
			out = append(out, status)
		default:
			return nil, fmt.Errorf("invalid memory status %q", part)
		}
	}
	return out, nil
}

// chatWebMemoryQueryValues accepts repeated query parameters and
// comma-separated values, matching the runtime observation API.
func chatWebMemoryQueryValues(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			key := strings.ToLower(part)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, part)
		}
	}
	return out
}

func chatWebMemoryBoolValue(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func chatWebFirstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

type chatWebMemoryRecordView struct {
	ID              string   `json:"id"`
	Scope           string   `json:"scope"`
	ScopeKind       string   `json:"scope_kind,omitempty"`
	ScopeKey        string   `json:"scope_key,omitempty"`
	ProjectKey      string   `json:"project_key,omitempty"`
	Kind            string   `json:"kind"`
	Status          string   `json:"status"`
	Text            string   `json:"text"`
	Title           string   `json:"title,omitempty"`
	Summary         string   `json:"summary,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	Pinned          bool     `json:"pinned"`
	Confidence      float64  `json:"confidence,omitempty"`
	Sensitivity     string   `json:"sensitivity,omitempty"`
	RetentionClass  string   `json:"retention_class,omitempty"`
	SourceKind      string   `json:"source_kind,omitempty"`
	SourceSessionID string   `json:"source_session_id,omitempty"`
	SourceTurnID    string   `json:"source_turn_id,omitempty"`
	SourceRefs      []string `json:"source_refs,omitempty"`
	TrustLevel      string   `json:"trust_level,omitempty"`
	TrustReason     string   `json:"trust_reason,omitempty"`
	FeedbackScore   float64  `json:"feedback_score,omitempty"`
	Freshness       string   `json:"freshness_status,omitempty"`
	Revision        int64    `json:"revision"`
	CreatedAt       string   `json:"created_at,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
	LastUsedAt      string   `json:"last_used_at,omitempty"`
	UseCount        int      `json:"use_count,omitempty"`
	ValidFrom       string   `json:"valid_from,omitempty"`
	ValidUntil      string   `json:"valid_until,omitempty"`
	StaleReason     string   `json:"stale_reason,omitempty"`
	Archived        bool     `json:"archived"`
	Score           float64  `json:"score,omitempty"`
	MatchSource     string   `json:"match_source,omitempty"`
}

func chatWebMemoryRecordViews(hits []memorystore.RecordSearchHit) []chatWebMemoryRecordView {
	out := make([]chatWebMemoryRecordView, 0, len(hits))
	for _, hit := range hits {
		record := hit.Record
		out = append(out, chatWebMemoryRecordView{
			ID:              record.ID,
			Scope:           string(record.Scope),
			ScopeKind:       string(record.ScopeKind),
			ScopeKey:        record.ScopeKey,
			ProjectKey:      record.ProjectKey,
			Kind:            record.Kind,
			Status:          string(record.Status),
			Text:            record.Text,
			Title:           record.Title,
			Summary:         record.Summary,
			Tags:            append([]string(nil), record.Tags...),
			Pinned:          record.Pinned,
			Confidence:      record.Confidence,
			Sensitivity:     record.Sensitivity,
			RetentionClass:  record.RetentionClass,
			SourceKind:      record.SourceKind,
			SourceSessionID: record.SourceSessionID,
			SourceTurnID:    record.SourceTurnID,
			SourceRefs:      append([]string(nil), record.SourceRefs...),
			TrustLevel:      string(record.TrustLevel),
			TrustReason:     record.TrustReason,
			FeedbackScore:   record.FeedbackScore,
			Freshness:       string(record.Freshness),
			Revision:        record.Revision,
			CreatedAt:       chatWebMemoryTime(record.CreatedAt),
			UpdatedAt:       chatWebMemoryTime(record.UpdatedAt),
			LastUsedAt:      chatWebMemoryTime(record.LastUsedAt),
			UseCount:        record.UseCount,
			ValidFrom:       chatWebMemoryTime(record.ValidFrom),
			ValidUntil:      chatWebMemoryTime(record.ValidUntil),
			StaleReason:     record.StaleReason,
			Archived:        record.Archived,
			Score:           hit.Score,
			MatchSource:     hit.MatchSource,
		})
	}
	return out
}

func chatWebMemoryTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

func chatWebMemoryError(code, message string) map[string]interface{} {
	return map[string]interface{}{
		"error": map[string]interface{}{"code": code, "message": message},
	}
}
