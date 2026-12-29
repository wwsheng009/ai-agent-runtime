package commands

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/wwsheng009/ai-agent-runtime/cmd/aicli/ui/render"
	"github.com/wwsheng009/ai-agent-runtime/internal/agent"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryredact"
	"github.com/wwsheng009/ai-agent-runtime/internal/memoryruntime"
	"github.com/wwsheng009/ai-agent-runtime/internal/memorystore"
	runtimetools "github.com/wwsheng009/ai-agent-runtime/internal/tools"
)

// This file owns the renderer-neutral documents for the structured /memory
// path. It never touches the terminal: owned interactive dispatch renders the
// documents through the interaction coordinator, while plain/JSON projections
// use their own renderer. Store open/append/list/search errors stay on the
// legacy path so the error message remains visible in every mode.

type chatMemoryRuntimeStatus struct {
	ToolLines  []string
	Backlog    memoryruntime.MemoryBacklogReport
	Ready      bool
	Trigger    string
	Generation bool
	TurnDigest bool
	Provider   string
	Model      string
	Digest     memoryruntime.DigestStats
}

func chatMemoryRuntimeStatusForSession(session *ChatSession) chatMemoryRuntimeStatus {
	host := localChatRuntimeHostOf(session)
	tools := chatMemoryToolStatusLines(session)
	if host == nil || host.MemoryRuntime == nil || host.RuntimeConfig == nil {
		return chatMemoryRuntimeStatus{ToolLines: tools}
	}
	generation := host.RuntimeConfig.Memory.Generation
	provider := strings.TrimSpace(host.MemoryRuntime.Config.ExtractionProvider)
	model := strings.TrimSpace(host.MemoryRuntime.Config.ExtractionModel)
	if provider == "" {
		provider = "auto"
	}
	if model == "" {
		model = "auto"
	}
	return chatMemoryRuntimeStatus{
		ToolLines:  tools,
		Ready:      true,
		Trigger:    generation.Trigger,
		Generation: generation.Enabled,
		TurnDigest: generation.TurnDigest.Enabled,
		Provider:   provider,
		Model:      model,
		Digest:     host.MemoryRuntime.DigestStats(),
	}
}

func chatMemoryToolStatusLines(session *ChatSession) []string {
	if session == nil {
		return nil
	}
	reason := runtimetools.MemoryToolRegistrationReason(loadRuntimeToolConfig(session.Config, session))
	var status agent.MemoryToolStatus
	if host := localChatRuntimeHostOf(session); host != nil {
		if actor, ok := host.SessionHub.Peek(currentRuntimeSessionID(session)); ok {
			status = actor.MemoryToolStatus()
		} else {
			status.Registered = agent.RegisteredMemoryTools(host.ToolSurface)
		}
	}
	return memoryToolStatusLines(reason, status)
}

func memoryToolStatusLines(reason string, status agent.MemoryToolStatus) []string {
	names := func(values []string) string {
		if values == nil {
			return "unknown"
		}
		if len(values) == 0 {
			return "none"
		}
		return strings.Join(values, ",")
	}
	lines := []string{
		"memory_tools: config=" + reason + "（unknown=未观测，none=已确认没有）",
		"  registered=" + names(status.Registered),
		"  policy_allowed=" + names(status.PolicyAllowed),
	}
	if reason == "enabled" && status.Registered != nil && len(status.Registered) == 0 {
		lines = append(lines, "  配置已启用，但当前实例未注册记忆工具。请检查实例是否已加载最新配置。")
	}
	// Group repeated allowlist denials instead of printing one line per tool.
	blocked := map[string][]string{}
	var reasons []string
	for name, why := range status.Blocked {
		why = strings.TrimSuffix(why, ": "+name)
		if blocked[why] == nil {
			reasons = append(reasons, why)
		}
		blocked[why] = append(blocked[why], name)
	}
	sort.Strings(reasons)
	for _, why := range reasons {
		sort.Strings(blocked[why])
		lines = append(lines, "  blocked="+names(blocked[why])+" ("+why+")")
	}
	last := status.LastRequest
	if last == nil {
		return append(lines, "  last_request=unknown（当前实例尚无本会话请求记录，发送消息后可再查看）")
	}
	lines = append(lines, fmt.Sprintf("  last_request=%s from_snapshot=%t disable_tools=%t",
		last.ID, last.FromSnapshot, last.DisableTools))
	if last.DisableTools {
		lines = append(lines, "  该请求禁用了工具选择和执行，仍可保留工具定义。")
	}
	if last.Projection != "" || len(last.Filtered) > 0 {
		lines = append(lines, "  projection="+valueOr(last.Projection, "none")+" filtered="+names(last.Filtered))
	}
	return append(lines, "  prepared="+names(last.Prepared), "  serialized="+names(last.Serialized))
}

// buildChatMemoryStatusDocument renders the /memory status view. It returns
// ready=false for store read errors (legacy error path); "项目记忆: 未配置"
// only applies to a nil store, which the structured branch never reaches.
func buildChatMemoryStatusDocument(store *memorystore.Store, runtimeStatus chatMemoryRuntimeStatus) (render.Document, bool) {
	if store == nil {
		return render.SingleLineDoc(render.TextSpan("项目记忆: 未配置")), true
	}
	notes, err := store.List(5)
	if err != nil {
		return render.Document{}, false
	}
	all, _ := store.List(0)
	lines := []string{"项目记忆 root=" + store.Root()}
	if store.Mode() == "off" {
		lines = append(lines, "notes="+store.Path()+" total="+strconv.Itoa(len(all)))
	} else {
		lines = append(lines, fmt.Sprintf(
			"storage=v2 db=%s mode=%s active_notes=%d",
			store.DBPath(), store.Mode(), len(all),
		))
		if runtimeStatus.Ready {
			lines = append(lines, fmt.Sprintf(
				"runtime=ready trigger=%s generation=%t digest=%t extraction_provider=%s extraction_model=%s",
				runtimeStatus.Trigger, runtimeStatus.Generation, runtimeStatus.TurnDigest,
				valueOr(runtimeStatus.Provider, "auto"), valueOr(runtimeStatus.Model, "auto"),
			))
			stats := runtimeStatus.Digest
			line := fmt.Sprintf(
				"digest_runtime: written=%d skipped=%d failed=%d window=process",
				stats.Written, stats.Skipped, stats.Failed,
			)
			if stats.LastSkipReason != "" {
				line += " last_skip=" + stats.LastSkipReason
			}
			if stats.LastError != "" {
				line += " last_error=present"
				if detail := memoryStatusErrorSummary(stats.LastError); detail != "" {
					line += " " + detail
				}
			}
			if !stats.LastWrittenAt.IsZero() {
				line += " last_write=" + stats.LastWrittenAt.Format(time.RFC3339)
			}
			lines = append(lines, line)
			if stats.LastMaintenanceStage != "" {
				outcome := "failed"
				if stats.LastMaintenanceResult == "" || stats.LastMaintenanceResult == "ok" {
					outcome = "ok"
				}
				lines = append(lines, fmt.Sprintf(
					"last_maintenance: at=%s stage=%s result=%s",
					stats.LastMaintenanceAt.Format(time.RFC3339), stats.LastMaintenanceStage, outcome,
				))
			}
		} else {
			lines = append(lines, "runtime=not_initialized (自动抽取未挂载)")
		}
		lines = append(lines, memoryCaptureLines(runtimeStatus.Backlog)...)
	}
	lines = append(lines, runtimeStatus.ToolLines...)
	if report, statusErr := store.Status(context.Background()); statusErr == nil {
		lines = append(lines, memoryStoreStatusLines(report)...)
	}
	if len(notes) == 0 {
		lines = append(lines,
			"最近笔记: （空）",
			"提示: /memory add <text> 写入跨会话笔记",
		)
		return textLinesDocument(lines), true
	}
	lines = append(lines, "最近笔记:")
	for i, note := range notes {
		lines = append(lines, fmt.Sprintf("  %d. %s — %s", i+1, note.ID, summarizeMemoryNote(note.Text, 120)))
	}
	return textLinesDocument(lines), true
}

func memoryStoreStatusLines(report memorystore.StatusReport) []string {
	lines := []string{
		fmt.Sprintf("scope=%s schema=%d", report.Scope, report.SchemaVersion),
		fmt.Sprintf("memory: total=%d manual=%d active=%d candidate=%d superseded=%d stale=%d",
			report.Total, report.ManualCount, report.ByStatus["active"], report.ByStatus["candidate"],
			report.ByStatus["superseded"], report.ByFreshness["stale"]),
		fmt.Sprintf("search_backend=%s fallback=%t", valueOr(report.SearchBackend, "unknown"), report.Fallback),
		fmt.Sprintf("turn_digests: pending=%d processing=%d done=%d deferred=%d failed=%d skipped=%d invalidated=%d pending_sessions=%d backlog_batches=%d oldest_age_seconds=%d",
			report.TurnDigests["pending"], report.TurnDigests["processing"], report.TurnDigests["done"],
			report.TurnDigests["deferred"], report.TurnDigests["failed"], report.TurnDigests["skipped"],
			report.TurnDigests["invalidated"], report.PendingDigestSessions,
			report.PendingDigestBacklogBatches, report.OldestPendingDigestAgeSeconds),
		fmt.Sprintf("turn_digest_rollup: pending=%d", report.RollupPendingDigests),
		fmt.Sprintf("turn_windows: pending=%d processing=%d done=%d failed=%d invalidated=%d",
			report.TurnWindows["pending"], report.TurnWindows["processing"], report.TurnWindows["done"],
			report.TurnWindows["failed"], report.TurnWindows["invalidated"]),
		fmt.Sprintf("extraction_backlog: pending_jobs=%d pending_sessions=%d oldest_age_seconds=%d dead_letter=%d last_extraction_at=%s",
			report.PendingExtractionJobs, report.PendingExtractionSessions,
			report.OldestPendingJobAgeSeconds, report.DeadLetterJobs,
			valueOr(report.LastExtractionAt, "never")),
	}
	if report.FallbackReason != "" {
		lines = append(lines, "fallback_reason=present")
	}
	kinds := make([]string, 0, len(report.JobsByKind))
	for kind := range report.JobsByKind {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		counts := report.JobsByKind[kind]
		lines = append(lines, fmt.Sprintf(
			"jobs_by_kind: kind=%s pending=%d running=%d succeeded=%d failed=%d dead_letter=%d cancelled=%d",
			kind, counts["pending"], counts["running"], counts["succeeded"], counts["failed"],
			counts["dead_letter"], counts["cancelled"],
		))
	}
	if len(report.ExtractionJobs) > 0 || report.ExtractionJobsTotal > 0 {
		lines = append(lines, fmt.Sprintf(
			"extraction_jobs: shown=%d total=%d", len(report.ExtractionJobs), report.ExtractionJobsTotal,
		))
	}
	for _, job := range report.ExtractionJobs {
		line := fmt.Sprintf("extraction_job: kind=%s id=%s status=%s attempt=%d priority=%d",
			job.Kind, job.ID, job.Status, job.Attempt, job.Priority)
		if job.JobKey != "" {
			line += " job_key=" + job.JobKey
		}
		if job.SessionID != "" {
			line += " session_id=" + job.SessionID
		}
		if job.AvailableAt != "" {
			line += " available_at=" + job.AvailableAt
		}
		if job.LeaseUntil != "" {
			line += " lease_until=" + job.LeaseUntil
		}
		if job.TimeoutAt != "" {
			line += " deadline_at=" + job.TimeoutAt
		}
		if job.DeadLetterAt != "" {
			line += " dead_letter_at=" + job.DeadLetterAt
		}
		if job.DeadLetterReason != "" {
			line += " dead_letter_reason=present"
		}
		if job.LastError != "" {
			line += " last_error=present"
			if detail := memoryStatusErrorSummary(job.LastError); detail != "" {
				line += " " + detail
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func valueOr(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// memoryStatusErrorSummary keeps /memory status actionable for the local
// operator. Structured class/status tokens are printed when safe; otherwise
// the error gets a bounded, redacted preview.
func memoryStatusErrorSummary(lastError string) string {
	text := strings.TrimSpace(lastError)
	if text == "" {
		return ""
	}
	class := memoryStatusErrorField(text, "error_class")
	httpStatus := memoryStatusErrorField(text, "http_status")
	if !memoryStatusErrorClassSafe(class) {
		class = ""
	}
	if parsed, err := strconv.Atoi(httpStatus); err != nil || parsed < 100 || parsed > 599 {
		httpStatus = ""
	}
	parts := make([]string, 0, 2)
	if class != "" {
		parts = append(parts, "last_error_class="+class)
	}
	if httpStatus != "" {
		parts = append(parts, "last_error_http_status="+httpStatus)
	}
	if len(parts) == 0 {
		if detail := memoryruntime.SafeErrorDetail(errors.New(text)); detail != "" {
			parts = append(parts, "last_error_detail="+detail)
		}
	}
	return strings.Join(parts, " ")
}

func memoryStatusErrorField(text, key string) string {
	prefix := key + "="
	for _, field := range strings.Fields(text) {
		if strings.HasPrefix(field, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(field, prefix))
		}
	}
	return ""
}

func memoryStatusErrorClassSafe(class string) bool {
	switch class {
	case "authentication", "rate_or_timeout", "upstream", "request", "http", "provider_failure", "provider_route":
		return true
	default:
		return false
	}
}

// buildChatMemoryAddDocument renders the /memory add confirmation, mirroring
// the legacy "提示: 已写入项目记忆 id=..." two-line output.
func buildChatMemoryAddDocument(note memorystore.Note) render.Document {
	return textLinesDocument([]string{
		fmt.Sprintf("提示: 已写入项目记忆 id=%s", note.ID),
		summarizeMemoryNote(note.Text, 160),
	})
}

func chatMemoryNotesFromSearchHits(hits []memorystore.RecordSearchHit) []memorystore.Note {
	notes := make([]memorystore.Note, 0, len(hits))
	for _, hit := range hits {
		record := hit.Record
		notes = append(notes, memorystore.Note{
			ID: record.ID, Text: record.Text, Title: record.Title, Summary: record.Summary,
			Tags: append([]string(nil), record.Tags...), Source: record.SourceKind,
			SessionID: record.SourceSessionID, CreatedAt: record.CreatedAt,
		})
	}
	return notes
}

// buildChatMemoryListDocument renders /memory list output. An empty store
// renders the legacy hint line as the successful result of the operation.
// filterLabel is optional so callers that need a uniform selected-filter line
// can make it explicit without duplicating renderer logic.
func buildChatMemoryListDocument(notes []memorystore.Note, limit int, root string, filterLabels ...string) render.Document {
	if len(notes) == 0 {
		return render.SingleLineDoc(render.TextSpan("项目记忆为空。使用 /memory add <text> 写入。"))
	}
	title := fmt.Sprintf("最近 %d 条项目记忆（root=%s）:", len(notes), root)
	if len(filterLabels) > 0 && strings.TrimSpace(filterLabels[0]) != "" {
		title = fmt.Sprintf("最近 %d 条项目记忆（%s root=%s）:",
			len(notes), filterLabels[0], root)
	}
	lines := []string{title}
	for i, note := range notes {
		tags := ""
		if len(note.Tags) > 0 {
			tags = " [" + strings.Join(note.Tags, ", ") + "]"
		}
		if sourceKind := safeMemorySourceKindLabel(note.Source); sourceKind != "" && !strings.EqualFold(sourceKind, "manual") {
			tags = " [source=" + sourceKind + "]" + tags
		}
		lines = append(lines,
			fmt.Sprintf("%d. %s%s", i+1, note.ID, tags),
			"   "+summarizeMemoryNote(note.Text, 200),
		)
	}
	return textLinesDocument(lines)
}

// buildChatMemorySearchDocument renders /memory search output. A zero-hit
// search renders the legacy "未找到" line as the successful result.
func buildChatMemorySearchDocument(hits []memorystore.RecordSearchHit, query string, filterLabels ...string) render.Document {
	if len(hits) == 0 {
		return render.SingleLineDoc(render.TextSpan(fmt.Sprintf("未找到与 %q 匹配的项目记忆。", query)))
	}
	title := fmt.Sprintf("项目记忆搜索 %q → %d 条:", query, len(hits))
	if len(filterLabels) > 0 && strings.TrimSpace(filterLabels[0]) != "" {
		title = fmt.Sprintf("项目记忆搜索 %q（%s）→ %d 条:",
			query, filterLabels[0], len(hits))
	}
	lines := []string{title}
	for i, hit := range hits {
		record := hit.Record
		sourceKind := safeMemorySourceKindLabel(record.SourceKind)
		sourceLabel := ""
		if sourceKind != "" && !strings.EqualFold(sourceKind, "manual") {
			sourceLabel = " source=" + sourceKind
		}
		lines = append(lines,
			fmt.Sprintf("%d. id=%s%s match=%s", i+1, record.ID, sourceLabel,
				safeMemorySourceKindLabel(hit.MatchSource)),
			"   "+summarizeMemoryNote(record.Text, 200),
		)
	}
	return textLinesDocument(lines)
}

func safeMemorySourceKindLabel(value string) string {
	value, _ = memoryredact.Redact(strings.TrimSpace(value))
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	if runes := []rune(value); len(runes) > 64 {
		value = string(runes[:63]) + "…"
	}
	return value
}

func buildChatMemoryRecordDocument(record memorystore.Record) render.Document {
	lines := []string{
		fmt.Sprintf("%s kind=%s status=%s freshness=%s pinned=%t revision=%d use=%d",
			record.ID, record.Kind, record.Status, record.Freshness, record.Pinned, record.Revision, record.UseCount),
		fmt.Sprintf("source=%s session=%s created=%s updated=%s",
			record.SourceKind, record.SourceSessionID, record.CreatedAt.Format(time.RFC3339), record.UpdatedAt.Format(time.RFC3339)),
	}
	if !record.LastVerifiedAt.IsZero() {
		line := "last_verified=" + record.LastVerifiedAt.Format(time.RFC3339)
		if strings.TrimSpace(record.StaleReason) != "" {
			line += " stale_reason=" + record.StaleReason
		}
		lines = append(lines, line)
	}
	lines = append(lines, summarizeMemoryNote(record.Text, 400))
	return textLinesDocument(lines)
}

func buildChatMemoryHistoryDocument(id string, versions []memorystore.RecordVersion, truncated ...bool) render.Document {
	id = safeMemoryHistoryField(id, 120)
	if len(versions) == 0 {
		return textLinesDocument([]string{fmt.Sprintf("memory history id=%s: （无版本）", id)})
	}
	lines := []string{fmt.Sprintf("memory history id=%s versions=%d", id, len(versions))}
	if len(truncated) > 0 && truncated[0] {
		lines[0] += " (showing latest revisions; more history available)"
	}
	for _, version := range versions {
		lines = append(lines, fmt.Sprintf(
			"v=%d type=%s status=%s revision=%d by=%s reason=%s valid=%s",
			version.Version,
			safeMemoryHistoryField(version.ChangeType, 40),
			safeMemoryHistoryField(string(version.Record.Status), 40),
			version.Record.Revision,
			safeMemoryHistoryField(version.ChangedBy, 80),
			safeMemoryHistoryField(version.ChangeReason, 160),
			memoryHistoryIntervalLabel(version.Record.ValidFrom, version.Record.ValidUntil),
		))
		if title := safeMemoryHistoryField(version.Record.Title, 120); title != "" {
			lines = append(lines, "  title: "+title)
		}
		text := safeMemoryHistoryField(version.Record.Text, 320)
		if text != "" {
			lines = append(lines, "  text: "+text)
		}
	}
	return textLinesDocument(lines)
}

func buildChatMemoryRollbackDocument(record memorystore.Record) render.Document {
	lines := []string{
		fmt.Sprintf("提示: 已回滚 id=%s revision=%d status=%s",
			safeMemoryHistoryField(record.ID, 120), record.Revision,
			safeMemoryHistoryField(string(record.Status), 40)),
		"valid=" + memoryHistoryIntervalLabel(record.ValidFrom, record.ValidUntil),
	}
	if title := safeMemoryHistoryField(record.Title, 120); title != "" {
		lines = append(lines, "title: "+title)
	}
	if text := safeMemoryHistoryField(record.Text, 400); text != "" {
		lines = append(lines, text)
	}
	return textLinesDocument(lines)
}

func safeMemoryHistoryField(value string, maxRunes int) string {
	value, _ = memoryredact.Redact(strings.TrimSpace(value))
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	if maxRunes > 0 {
		runes := []rune(value)
		if len(runes) > maxRunes {
			value = string(runes[:maxRunes-1]) + "…"
		}
	}
	return value
}

func buildChatMemoryWhyDocument(record memorystore.Record, usage []memorystore.UsageRecord) render.Document {
	lines := []string{
		fmt.Sprintf("%s source=%s session=%s pinned=%t revision=%d use=%d",
			record.ID, record.SourceKind, record.SourceSessionID, record.Pinned, record.Revision, record.UseCount),
		summarizeMemoryNote(record.Text, 400),
	}
	if len(usage) == 0 {
		lines = append(lines, "usage: （无）")
	} else {
		lines = append(lines, "usage:")
		for _, item := range usage {
			lines = append(lines, fmt.Sprintf("  %s session=%s turn=%s at=%s",
				item.UseKind, item.SessionID, item.TurnID, item.UsedAt.Format(time.RFC3339)))
		}
	}
	return textLinesDocument(lines)
}

func buildChatMemoryWhyNotDocument(query string, selection memorystore.Selection) render.Document {
	preview, _ := memoryredact.Redact(strings.TrimSpace(query))
	preview = safeMemoryHistoryField(preview, 160)
	lines := []string{fmt.Sprintf("why-not %q: selected=%d recall=%d tokens=%d",
		preview, len(selection.IDs), len(selection.Recall), selection.TokenEstimate)}
	appendMemoryCategoryBudgetLines(&lines, selection.CategoryBudget, selection.CategoryUsed)
	if len(selection.Dropped) == 0 {
		lines = append(lines, "dropped: （无）")
	} else {
		for _, dropped := range selection.Dropped {
			line := fmt.Sprintf("  dropped id=%s reason=%s",
				safeMemoryHistoryField(dropped.ID, 120),
				safeMemoryHistoryField(dropped.Reason, 64))
			if strings.TrimSpace(dropped.Category) != "" {
				line += " category=" + safeMemoryHistoryField(dropped.Category, 32)
			}
			lines = append(lines, line)
		}
	}
	return textLinesDocument(lines)
}

func appendMemoryCategoryBudgetLines(lines *[]string, budgets, used map[string]int) {
	if lines == nil || len(budgets) == 0 {
		return
	}
	keys := make(map[string]struct{}, len(budgets)+len(used))
	for key := range budgets {
		keys[key] = struct{}{}
	}
	for key := range used {
		keys[key] = struct{}{}
	}
	ordered := make([]string, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	sort.Strings(ordered)
	parts := make([]string, 0, len(ordered))
	for _, key := range ordered {
		parts = append(parts, fmt.Sprintf("%s=%d/%d",
			safeMemoryHistoryField(key, 32), used[key], budgets[key]))
	}
	if len(parts) > 0 {
		*lines = append(*lines, "category_budget_used: "+strings.Join(parts, " "))
	}
}

func buildChatMemoryCorrectionDocument(record memorystore.Record) render.Document {
	return textLinesDocument([]string{
		fmt.Sprintf("提示: 已创建 correction id=%s supersedes=%s", record.ID, record.SupersedesID),
		summarizeMemoryNote(record.Text, 200),
	})
}

func buildChatMemoryStaleDocument(records []memorystore.Record) render.Document {
	if len(records) == 0 {
		return render.SingleLineDoc(render.TextSpan("stale/unverified: （无）"))
	}
	lines := make([]string, 0, len(records))
	for _, record := range records {
		lines = append(lines, fmt.Sprintf("%s freshness=%s reason=%s %s",
			record.ID, record.Freshness, record.StaleReason, summarizeMemoryNote(record.Text, 120)))
	}
	return textLinesDocument(lines)
}

func buildChatMemoryJobsDocument(jobs []memorystore.MemoryJob) render.Document {
	if len(jobs) == 0 {
		return render.SingleLineDoc(render.TextSpan("memory jobs: （无）"))
	}
	lines := make([]string, 0, len(jobs))
	for _, job := range jobs {
		lines = append(lines, buildChatMemoryJobLine(job))
	}
	return textLinesDocument(lines)
}

func buildChatMemoryJobLine(job memorystore.MemoryJob) string {
	line := fmt.Sprintf("%s kind=%s status=%s attempt=%d/%d",
		job.ID, job.Kind, job.Status, job.Attempt, job.MaxAttempts)
	if !job.CreatedAt.IsZero() {
		line += " created=" + job.CreatedAt.Local().Format(time.RFC3339)
	}
	if !job.UpdatedAt.IsZero() {
		line += " updated=" + job.UpdatedAt.Local().Format(time.RFC3339)
	}
	if strings.TrimSpace(job.LastError) != "" {
		line += " err=present"
	}
	return line
}

func buildChatMemoryJobsSummaryDocument(jobs []memorystore.MemoryJob, summary *memorystore.JobOperatorSummary) render.Document {
	lines := []string{}
	if summary == nil {
		lines = append(lines, "memory job summary: unavailable")
	} else {
		lines = append(lines, fmt.Sprintf(
			"memory job summary: total=%d pending_due=%d pending_deferred=%d leased=%d retryable=%d blocked=%d dead_letter=%d oldest_pending_age_seconds=%d",
			summary.TotalJobs, summary.PendingDueJobs, summary.PendingDeferredJobs,
			summary.LeasedJobs, summary.RetryableJobs, summary.BlockedJobs,
			summary.DeadLetterJobs, summary.OldestPendingAgeSeconds,
		))
		appendJobCountGroupLines(&lines, "kind", summary.ByKind)
		appendJobCountGroupLines(&lines, "status", summary.ByStatus)
		appendJobCountGroupLines(&lines, "priority", summary.ByPriority)
	}
	if len(jobs) == 0 {
		lines = append(lines, "memory jobs: （无）")
		return textLinesDocument(lines)
	}
	lines = append(lines, "recent memory jobs:")
	for _, job := range jobs {
		lines = append(lines, buildChatMemoryJobLine(job))
	}
	return textLinesDocument(lines)
}

func chatMemoryDiagnosticRuntime(session *ChatSession, store *memorystore.Store) *memoryruntime.Runtime {
	if host := localChatRuntimeHostOf(session); host != nil && host.MemoryRuntime != nil {
		rt := host.MemoryRuntime
		if rt.Store != nil && rt.Store.ProjectKey() == store.ProjectKey() && rt.Store.DBPath() == store.DBPath() {
			return rt
		}
	}
	return &memoryruntime.Runtime{Store: store}
}

func memoryCaptureLines(report memoryruntime.MemoryBacklogReport) []string {
	lines := []string{}
	if b := report.Receipts; b != nil {
		lines = append(lines, fmt.Sprintf("回执（最老待处理优先，再取最新已物化）: scanned=%d limit=%d complete=%t states=%v", b.Scanned, b.Limit, b.Complete, b.ByState))
		if b.OutcomesAvailable {
			lines = append(lines,
				fmt.Sprintf("物化前: due=%d not_due=%d oldest=%ds no_job=%d deferred_no_job=%d ack_pending=%d excluded=%d review=%d", b.Due, b.Waiting, b.OldestSeconds, b.NoJob, b.DeferredNoJob, b.AckPending, b.Excluded, b.Review),
				fmt.Sprintf("同窗口抽取: failed=%d zero_candidates=%d with_candidates=%d missing_output=%d", b.Failed, b.ZeroCandidates, b.WithCandidates, b.MissingOutput))
		} else {
			lines = append(lines, "回执与项目任务关联不可用")
		}
		if len(b.DeferredReasons) > 0 {
			lines = append(lines, fmt.Sprintf("回执延期原因: %v", b.DeferredReasons))
		}
		if b.LatencyP95MS != nil {
			lines = append(lines, fmt.Sprintf("物化延迟 p95=%dms", *b.LatencyP95MS))
		}
	} else {
		lines = append(lines, "回执数据不可用（需绑定本工作区会话库）")
	}
	if report.Promoted != nil {
		lines = append(lines, fmt.Sprintf("项目留存晋升记录=%d", *report.Promoted))
	}
	if report.SummaryRevision != nil {
		lines = append(lines, fmt.Sprintf("当前摘要 revision=%d", *report.SummaryRevision))
	}
	if c := report.LocalCooldown; c != nil {
		lines = append(lines, fmt.Sprintf("本地来源冷却（不计入项目积压）: capture=%d legacy=%d digest=%d rollup=%d threshold=%d",
			c.CaptureJobs, c.LegacyJobs, c.DigestSessions, c.RollupSessions, c.ThresholdSessions))
	}
	if !report.ReviewAvailable {
		lines = append(lines, "本地持久化审核不可用")
	} else if len(report.LocalReviews) == 0 {
		lines = append(lines, "本地持久化审核：无生效中的冷却")
	}
	if !report.JobsAvailable {
		return append(lines, "Job 数据不可用")
	}
	return append(lines, fmt.Sprintf("Job（按状态取最新，不与回执相加）: %s complete=%t", report.SummaryLine(), report.JobsComplete))
}

func memoryLocalReviewLine(item memorystore.RecoveryReview) string {
	return fmt.Sprintf("review_id=%s queue=%s reason=%s misses=%d until=%s",
		item.ID, item.Queue, item.Reason, item.Misses, time.UnixMilli(item.UntilMS).Format(time.RFC3339))
}

func buildChatMemoryBacklogDocument(report memoryruntime.MemoryBacklogReport) render.Document {
	lines := memoryCaptureLines(report)
	if len(report.LocalReviews) > 0 {
		lines = append(lines, fmt.Sprintf("本地审核（最多 %d 条，未确认来源已删除）：", report.Limit))
		for _, item := range report.LocalReviews {
			lines = append(lines, memoryLocalReviewLine(item))
		}
		lines = append(lines, "预览解除：/memory jobs backlog --release-local <review_id>")
	}
	if !report.JobsAvailable {
		return textLinesDocument(lines)
	}
	appendBacklogCounts := func(label string, counts map[string]int) {
		keys := make([]string, 0, len(counts))
		for key := range counts {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			lines = append(lines, fmt.Sprintf("%s=%s count=%d", label, key, counts[key]))
		}
	}
	appendBacklogCounts("class", report.ByClass)
	appendBacklogCounts("status", report.ByStatus)
	appendBacklogCounts("kind", report.ByKind)
	if len(report.Items) == 0 {
		lines = append(lines, "backlog items: （无）")
		return textLinesDocument(lines)
	}
	lines = append(lines, "backlog items (bounded):")
	for _, item := range report.Items {
		lines = append(lines, fmt.Sprintf(
			"%s kind=%s status=%s class=%s action=%s attempt=%d/%d retryable=%t dead_letter=%t",
			item.JobID, item.Kind, item.Status, item.Class, item.SuggestedAction,
			item.Attempt, item.MaxAttempts, item.Retryable, item.DeadLetter,
		))
	}
	return textLinesDocument(lines)
}

func buildChatMemoryBacklogRecoveryDocument(result memoryruntime.BacklogRecoveryResult) render.Document {
	mode := "dry-run"
	if result.Apply {
		mode = "apply"
	}
	if result.Mode == memoryruntime.BacklogRecoveryRelease {
		lines := []string{fmt.Sprintf("本地冷却解除 (%s): eligible=%d applied=%d；不改变共享任务状态", mode, result.Eligible, result.Applied)}
		if result.Review == nil || (result.Apply && result.Applied == 0) {
			return textLinesDocument(append(lines, "该审核已失效或不属于本地来源，请刷新 /memory jobs backlog"))
		}
		lines = append(lines, memoryLocalReviewLine(*result.Review))
		if !result.Apply {
			lines = append(lines, "确认解除：/memory jobs backlog --release-local "+result.Review.ID+" --apply --yes")
		} else {
			lines = append(lines, "已解除本地冷却。下次扫描仍会核对来源。")
		}
		return textLinesDocument(lines)
	}
	classLabel := string(result.Class)
	if classLabel == "" {
		classLabel = "all"
	}
	lines := []string{fmt.Sprintf(
		"memory backlog recovery (%s): mode=%s class=%s limit=%d scanned=%d eligible=%d applied=%d failed=%d",
		mode, result.Mode, classLabel, result.Limit,
		result.Scanned, result.Eligible, result.Applied, result.Failed,
	)}
	classKeys := make([]string, 0, len(result.ByClass))
	for class := range result.ByClass {
		classKeys = append(classKeys, class)
	}
	sort.Strings(classKeys)
	for _, class := range classKeys {
		lines = append(lines, fmt.Sprintf("class=%s count=%d", class, result.ByClass[class]))
	}
	if !result.Apply {
		lines = append(lines, "dry-run: no jobs changed; re-run with --apply --yes after review")
	}
	for _, item := range result.Items {
		lines = append(lines, fmt.Sprintf(
			"%s kind=%s status=%s class=%s action=%s attempt=%d/%d",
			item.JobID, item.Kind, item.Status, item.Class, item.SuggestedAction,
			item.Attempt, item.MaxAttempts,
		))
	}
	return textLinesDocument(lines)
}

func buildChatMemoryBackfillDocument(result memoryruntime.LegacyBackfillResult) render.Document {
	mode := "dry-run"
	if result.Apply {
		mode = "apply"
	}
	lines := []string{fmt.Sprintf(
		"legacy session backfill (%s): limit=%d examined=%d eligible=%d capture_backed=%d skipped=%d processed=%d candidates=%d failed=%d",
		mode, result.Limit, result.Examined, result.Eligible, result.CaptureBacked,
		result.Skipped, result.Processed, result.Candidates, result.Failed,
	)}
	if !result.Apply {
		lines = append(lines, "dry-run: no historical session was extracted; re-run with --apply --yes")
	}
	for _, errText := range result.Errors {
		lines = append(lines, "error: "+errText)
	}
	return textLinesDocument(lines)
}

func appendJobCountGroupLines(lines *[]string, dimension string, groups memorystore.JobCountGroups) {
	keys := make([]string, 0, len(groups.Counts))
	for key := range groups.Counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) == 0 && groups.OmittedGroups == 0 {
		return
	}
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", key, groups.Counts[key]))
	}
	line := "jobs_by_" + dimension + ":"
	if len(parts) > 0 {
		line += " " + strings.Join(parts, " ")
	}
	if groups.OmittedGroups > 0 || groups.OmittedJobs > 0 {
		line += fmt.Sprintf(" omitted_groups=%d omitted_jobs=%d", groups.OmittedGroups, groups.OmittedJobs)
	}
	*lines = append(*lines, line)
}

func buildChatMemoryDigestReplayDocument(report memoryruntime.DigestReplayReport) render.Document {
	lines := []string{
		fmt.Sprintf("digest recovery preview (dry-run): count=%d limit=%d", report.Count, report.Limit),
	}
	classes := make([]string, 0, len(report.ByClass))
	for class := range report.ByClass {
		classes = append(classes, string(class))
	}
	sort.Strings(classes)
	for _, class := range classes {
		lines = append(lines, fmt.Sprintf("  %s=%d", class, report.ByClass[memorystore.DigestReplayClassification(class)]))
	}
	if len(report.Items) == 0 {
		lines = append(lines, "items: （无）")
		return textLinesDocument(lines)
	}
	lines = append(lines, "items (oldest first):")
	for _, item := range report.Items {
		line := fmt.Sprintf("  digest=%s class=%s", item.DigestID, item.Classification)
		if item.Reason != "" {
			line += " reason=" + item.Reason
		}
		if item.JobID != "" {
			line += " job=" + item.JobID
		}
		lines = append(lines, line)
	}
	return textLinesDocument(lines)
}

func buildChatMemoryDigestReplayResultDocument(result memorystore.DigestReplayResult) render.Document {
	lines := []string{
		fmt.Sprintf("digest replay: digest=%s classification=%s", result.DigestID, result.Classification),
	}
	if result.JobID != "" {
		lines = append(lines, "job="+result.JobID)
	}
	if result.Reason != "" {
		lines = append(lines, "reason="+result.Reason)
	}
	return textLinesDocument(lines)
}

func buildChatMemoryJobDeadlineRepairDocument(result memorystore.JobDeadlineRepairResult) render.Document {
	mode := "applied"
	if result.DryRun {
		mode = "dry-run"
	}
	lines := []string{
		fmt.Sprintf("memory job deadline repair (%s): scanned=%d eligible=%d updated=%d skipped=%d",
			mode, result.Scanned, result.Eligible, result.Updated, result.Skipped),
	}
	for _, item := range result.Items {
		outcome := "planned"
		if item.Applied {
			outcome = "updated"
		} else if item.Skipped {
			outcome = "skipped"
		}
		line := fmt.Sprintf("  %s kind=%s status=%s deadline=%s outcome=%s",
			item.ID, item.Kind, item.Status, item.DeadlineAt.UTC().Format(time.RFC3339), outcome)
		if item.Reason != "" {
			line += " reason=" + item.Reason
		}
		lines = append(lines, line)
	}
	return textLinesDocument(lines)
}

func buildChatMemoryJobDeadlineRequeueDocument(
	jobs []memorystore.JobDiagnostic, applied bool, requeued, failed int,
) render.Document {
	mode := "dry-run"
	if applied {
		mode = "applied"
	}
	lines := []string{
		fmt.Sprintf("memory job deadline requeue (%s): eligible=%d requeued=%d failed=%d",
			mode, len(jobs), requeued, failed),
	}
	for _, job := range jobs {
		outcome := "planned"
		if applied {
			outcome = "requeued"
		}
		lines = append(lines, fmt.Sprintf(
			"  id=%s kind=%s attempt=%d outcome=%s last_error=present",
			job.ID, job.Kind, job.Attempt, outcome,
		))
	}
	if !applied && len(jobs) > 0 {
		lines = append(lines, "dry-run: no jobs changed; re-run with --apply --yes to requeue")
	}
	return textLinesDocument(lines)
}

func buildChatMemoryConsolidateDocument(result memoryruntime.ConsolidationResult) render.Document {
	model := strings.TrimSpace(result.SummaryModel)
	if model == "" {
		model = "-"
	}
	return textLinesDocument([]string{
		fmt.Sprintf(
			"consolidation: promoted=%d superseded=%d rebuilt=%d revision=%d tokens=%d",
			result.Promoted, result.Superseded, result.Rebuilt, result.Revision, result.TokenCount,
		),
		"summary_model=" + model,
	})
}
