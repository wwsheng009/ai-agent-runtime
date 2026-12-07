package commands

import (
	"context"
	"net/http"
	"strings"
	"time"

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
func HandleChatWebAPIMemory(w http.ResponseWriter, r *http.Request) {
	if r == nil || r.Method != http.MethodGet {
		writeWebAPIJSON(w, http.StatusMethodNotAllowed, chatWebMemoryError(
			"memory_method_not_allowed", "method not allowed"))
		return
	}
	subPath := strings.Trim(strings.TrimPrefix(r.URL.Path, ChatWebAPIMemoryPath), "/")
	switch subPath {
	case "", "status", "backlog", "recall":
	default:
		writeWebAPIJSON(w, http.StatusNotFound, chatWebMemoryError(
			"memory_not_found", "unknown memory subpath"))
		return
	}

	session := chatWebSession()
	sessionID := chatWebCurrentSessionID()
	runtimeConfig := loadRuntimeToolConfig(nil, session)
	host := localChatRuntimeHostOf(session)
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
			"session_id": sessionID,
		}
		writeWebAPIJSON(w, http.StatusOK, payload)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), chatWebMemoryStatusTimeout)
	defer cancel()

	var (
		store    *memorystore.Store
		runtime  *memoryruntime.Runtime
		closeFn  func()
		storeErr error
	)
	if host != nil && host.MemoryRuntime != nil && host.MemoryRuntime.Store != nil {
		runtime = host.MemoryRuntime
		store = runtime.Store
	} else {
		store, storeErr = openChatProjectMemoryStore(session)
		if storeErr != nil {
			writeWebAPIJSON(w, http.StatusServiceUnavailable, chatWebMemoryError(
				"memory_store_unavailable", "memory store unavailable"))
			return
		}
		closeFn = func() { _ = store.Close() }
		runtime = &memoryruntime.Runtime{Store: store}
	}
	if closeFn != nil {
		defer closeFn()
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

	recall, err := memoryRecallView(ctx, store, sessionID)
	if err != nil {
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
	if err != nil {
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
			"freshness":       summary.Freshness,
			"source_count":    summary.SourceCount,
			"token_estimate":  summary.TokenEstimate,
			"generated_at":    summary.GeneratedAt,
			"input_watermark": summary.InputWatermark,
		}
	}
	statusView := map[string]interface{}{
		"schema_version":         report.SchemaVersion,
		"total":                  report.Total,
		"manual_count":           report.ManualCount,
		"by_status":              report.ByStatus,
		"by_freshness":           report.ByFreshness,
		"pinned_count":           report.PinnedCount,
		"injection_mode":         report.InjectionMode,
		"jobs":                   report.Jobs,
		"jobs_by_kind":           report.JobsByKind,
		"turn_digests":           report.TurnDigests,
		"turn_windows":           report.TurnWindows,
		"rollup_pending_digests": report.RollupPendingDigests,
		"extraction": map[string]interface{}{
			"pending_jobs":     report.PendingExtractionJobs,
			"pending_sessions": report.PendingExtractionSessions,
			"dead_letter_jobs": report.DeadLetterJobs,
			"total_jobs":       report.ExtractionJobsTotal,
			"by_status":        report.ExtractionJobCounts,
		},
		"summary": summaryView,
	}
	payload := map[string]interface{}{
		"available":     true,
		"mode":          mode,
		"scope":         "project",
		"trigger":       trigger,
		"consolidation": map[string]interface{}{"enabled": consolidationEnabled},
		"status":        statusView,
		"jobs":          jobs,
		"backlog":       backlog,
		"session_id":    sessionID,
		"recall_traces": recall,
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

func chatWebMemoryError(code, message string) map[string]interface{} {
	return map[string]interface{}{
		"error": map[string]interface{}{"code": code, "message": message},
	}
}
