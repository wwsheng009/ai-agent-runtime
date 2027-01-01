// Package usageanalytics 统一 /usage（用量分析）与 /usage/cache（缓存分析）的
// 数据源：运行时 EventBus 事件实时写入单一 SQLite 分析库
// （~/.aicli/sessions/runtime/usage_analytics.sqlite），查询全部走 SQL
// （LIMIT/OFFSET/GROUP BY/DISTINCT），不再扫描 chat-logs 磁盘目录。
//
// 分层：
//   - store.go    SQLite 打开/迁移（WAL、busy_timeout，路径可注入）
//   - ingest.go   EventBus 订阅与幂等写入（usage_requests / usage_sessions）
//   - query.go    SQL 分页与聚合（ListSessions/Summarize/Dimensions/SessionUsage）
//   - cachesource.go  cacheanalytics.Source 的数据库实现（缓存端点同库读取）
//   - service.go  Attach/Close 生命周期与路径解析
package usageanalytics

import (
	"time"

	"github.com/wwsheng009/ai-agent-runtime/internal/historyguard"
)

// SchemaVersion 分析契约版本（与旧 chataloganalytics 保持一致，前端无需感知换库）。
const SchemaVersion = "runtime.analytics.v1"

// Query filters analytics queries against the runtime usage database.
type Query struct {
	// From/To filter by request start time (inclusive/exclusive).
	From time.Time
	To   time.Time

	Provider  string
	Model     string
	Directory string // 会话工作目录/项目路径前缀
	Project   string // 归一化工程根
	Status    string
	Query     string // free-text match against session_id/title/provider/model/directory/project

	// GroupBy controls summary breakdown: day | provider | model | directory | project | status
	GroupBy string

	Limit  int
	Offset int

	// MaxScan 仅为兼容旧查询参数保留：数据库查询无扫描上限。
	MaxScan int

	// IncludeChildSessions 在会话列表/汇总中同时返回子代理子会话行
	// （schema v9）。默认 false：子会话请求已 rollup 到根会话行，列表只读
	// 根行以避免全局统计重复计数；置 true 用于诊断/审计视图。
	IncludeChildSessions bool
	// Request-scoped: never shared via the aggregate cache.
	monitor *monitorSelection
}

// SessionBudgetSummary is scoped to the row itself even when its cost
// rollup includes children. It is not filtered by the analytics time range.
type SessionBudgetSummary struct {
	Revision     int64                   `json:"revision"`
	Generation   int                     `json:"generation"`
	Calls        *historyguard.Allowance `json:"calls,omitempty"`
	Turns        *historyguard.Allowance `json:"turns,omitempty"`
	Requirements string                  `json:"requirements"`
	Partial      bool                    `json:"partial"`
	// MissingPairs means the last input fell short of the configured minimum,
	// not that a particular execution result was lost.
	MissingPairs bool `json:"missing_pairs,omitempty"`
	PendingPairs *int `json:"pending_pairs,omitempty"`
}

func (r *SessionRollup) AttachMonitor(m *historyguard.SessionMonitor) {
	r.Budget = nil
	if m == nil {
		return
	}
	c := m.Current
	r.Budget = &SessionBudgetSummary{Revision: m.Revision, Generation: c.Generation, Calls: c.Calls, Turns: c.Turns, PendingPairs: c.PendingPairs,
		Requirements: c.Requirements.Status, Partial: c.Unknown || c.Uncertain > 0 || c.Pending > 0 || c.Requirements.Status == "unknown" || c.Requirements.Status == ""}
	if c.Unknown {
		r.Budget.Calls, r.Budget.Turns = nil, nil
		if r.Budget.Requirements == "met" {
			r.Budget.Requirements = "unknown"
		}
	}
	for _, check := range c.Requirements.Checks {
		if check.Status == "unknown" {
			r.Budget.Partial = true
		}
		if check.Name == "paired_tool_calls" && check.Status == "unmet" {
			r.Budget.MissingPairs = true
		}
	}
}

// SessionRollup is a coarse per-session usage record for list/global views.
type SessionRollup struct {
	Budget               *SessionBudgetSummary `json:"budget,omitempty"`
	SessionID            string                `json:"session_id"`
	RuntimeSessionID     string                `json:"runtime_session_id,omitempty"`
	Title                string                `json:"title,omitempty"`
	TitleSource          string                `json:"title_source,omitempty"`
	Directory            string                `json:"directory"`
	Project              string                `json:"project,omitempty"`
	RelPath              string                `json:"-"`
	StartTime            time.Time             `json:"start_time"`
	EndTime              time.Time             `json:"end_time,omitempty"`
	LastObservedAt       time.Time             `json:"last_observed_at,omitempty"`
	Status               string                `json:"status,omitempty"`
	Provider             string                `json:"provider,omitempty"`
	Protocol             string                `json:"protocol,omitempty"`
	Model                string                `json:"model,omitempty"`
	BaseURL              string                `json:"-"`
	Stream               bool                  `json:"stream,omitempty"`
	TotalRequests        int                   `json:"total_requests"`
	TotalResponses       int                   `json:"total_responses"`
	TotalToolCalls       int                   `json:"total_tool_calls"`
	TotalTokens          int                   `json:"total_tokens"`
	PromptTokens         int                   `json:"prompt_tokens,omitempty"`
	CompletionTokens     int                   `json:"completion_tokens,omitempty"`
	CachedTokens         int                   `json:"cached_tokens,omitempty"`
	ReasoningTokens      int                   `json:"reasoning_tokens,omitempty"`
	LLMRequests          int                   `json:"llm_requests,omitempty"`
	LLMRequestsWithUsage int                   `json:"llm_requests_with_usage,omitempty"`
	LLMSuccesses         int                   `json:"llm_successes,omitempty"`
	LLMErrors            int                   `json:"llm_errors,omitempty"`
	TurnCount            int                   `json:"turn_count"`
	FailedTurns          int                   `json:"failed_turns"`
	RecoveredTurns       int                   `json:"recovered_turns"`
	ToolResultsObserved  int                   `json:"tool_results_observed"`
	ToolErrors           int                   `json:"tool_errors"`
	// schema v2（方案 §4 批次 1.3）：工具/子代理维度增量字段，仅增不改。
	ToolCallsObserved   int     `json:"tool_calls_observed,omitempty"`
	ToolFailures        int     `json:"tool_failures,omitempty"`
	ToolFailureRate     float64 `json:"tool_failure_rate,omitempty"`
	SubagentRuns        int     `json:"subagent_runs,omitempty"`
	SubagentFailures    int     `json:"subagent_failures,omitempty"`
	SubagentFailureRate float64 `json:"subagent_failure_rate,omitempty"`
	SubagentTimeouts    int     `json:"subagent_timeouts,omitempty"`
	// SubagentBudgetExceeded 是声明了任务预算且实际用量超预算的子代理数
	// （§4.2 超支告警：6.14M tokens 类事故在账本与诊断面板直接可见）。
	SubagentBudgetExceeded int `json:"subagent_budget_exceeded,omitempty"`
	RetryRecoveredTurns    int `json:"retry_recovered_turns,omitempty"`
	// MaxToolFailureStreak 是会话内各回合"最长连续工具失败"的最大值（§3.1
	// 归因链）：诊断面板据此一眼看到陷得最深的连续失败。
	MaxToolFailureStreak  int   `json:"max_tool_failure_streak,omitempty"`
	AverageResponseTimeMs int64 `json:"average_response_time_ms,omitempty"`
	TotalDurationMs       int64 `json:"total_duration_ms,omitempty"`
	// AverageFirstTokenMs 会话内已观测请求的首字时间均值（样本加权）。
	AverageFirstTokenMs  int64    `json:"average_first_token_ms,omitempty"`
	FirstTokenSamples    int      `json:"first_token_samples,omitempty"`
	HasDebugUsage        bool     `json:"has_debug_usage,omitempty"`
	Source               string   `json:"source,omitempty"` // live（数据库实时写入）
	UsageQuality         string   `json:"usage_quality"`
	UsageComplete        bool     `json:"usage_complete"`
	UsageCoverage        float64  `json:"usage_coverage"`
	Partial              bool     `json:"partial"`
	PartialReasons       []string `json:"partial_reasons"`
	DroppedMessages      int      `json:"dropped_messages"`
	ReconciliationStatus string   `json:"reconciliation_status"`
	ReconciliationDelta  int      `json:"reconciliation_delta"`
	// schema v9 父链维度：子代理子会话的父会话与子代理任务 id；根会话为空。
	// 列表默认只返回根会话行（请求已 rollup），字段主要用于子会话详情/审计视图。
	ParentSessionID string `json:"parent_session_id,omitempty"`
	SubagentID      string `json:"subagent_id,omitempty"`
}

// TokenTotals aggregates token counters.
type TokenTotals struct {
	TotalTokens      int `json:"total_tokens"`
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	CachedTokens     int `json:"cached_tokens"`
	ReasoningTokens  int `json:"reasoning_tokens"`
}

// GlobalTotals is the overall rollup across matched sessions.
type GlobalTotals struct {
	Sessions              int   `json:"sessions"`
	TotalRequests         int   `json:"total_requests"`
	TotalResponses        int   `json:"total_responses"`
	TotalToolCalls        int   `json:"total_tool_calls"`
	LLMRequests           int   `json:"llm_requests"`
	LLMSuccesses          int   `json:"llm_successes"`
	LLMErrors             int   `json:"llm_errors"`
	Turns                 int   `json:"turns"`
	FailedTurns           int   `json:"failed_turns"`
	RecoveredTurns        int   `json:"recovered_turns"`
	ToolResultsObserved   int   `json:"tool_results_observed"`
	ToolErrors            int   `json:"tool_errors"`
	TotalDurationMs       int64 `json:"total_duration_ms"`
	AverageResponseTimeMs int64 `json:"average_response_time_ms,omitempty"`
	AverageFirstTokenMs   int64 `json:"average_first_token_ms,omitempty"`
	FirstTokenSamples     int   `json:"first_token_samples,omitempty"`
	TokenTotals
}

// GroupBucket is one multi-dimension summary row.
type GroupBucket struct {
	Key                   string `json:"key"`
	Sessions              int    `json:"sessions"`
	TotalRequests         int    `json:"total_requests"`
	TotalResponses        int    `json:"total_responses"`
	TotalToolCalls        int    `json:"total_tool_calls"`
	LLMRequests           int    `json:"llm_requests"`
	LLMSuccesses          int    `json:"llm_successes"`
	LLMErrors             int    `json:"llm_errors"`
	Turns                 int    `json:"turns"`
	FailedTurns           int    `json:"failed_turns"`
	RecoveredTurns        int    `json:"recovered_turns"`
	ToolResultsObserved   int    `json:"tool_results_observed"`
	ToolErrors            int    `json:"tool_errors"`
	TotalDurationMs       int64  `json:"total_duration_ms"`
	AverageResponseTimeMs int64  `json:"average_response_time_ms,omitempty"`
	AverageFirstTokenMs   int64  `json:"average_first_token_ms,omitempty"`
	FirstTokenSamples     int    `json:"first_token_samples,omitempty"`
	TokenTotals
}

// Coverage reports whether the aggregate can be interpreted as a complete
// lifetime total or only as the currently retained diagnostic window.
type Coverage struct {
	Sessions             int     `json:"sessions"`
	SessionsWithUsage    int     `json:"sessions_with_usage"`
	UsageSessionRate     float64 `json:"usage_session_rate"`
	LLMRequests          int     `json:"llm_requests"`
	LLMRequestsWithUsage int     `json:"llm_requests_with_usage"`
	UsageRequestRate     float64 `json:"usage_request_rate"`
	ToolResultsObserved  int     `json:"tool_results_observed"`
	DroppedMessages      int     `json:"dropped_messages"`
}

// DataWindow is the observed time window of the matched data.
type DataWindow struct {
	From time.Time `json:"from,omitempty"`
	To   time.Time `json:"to,omitempty"`
}

// SummaryResult is returned by global multi-dimension aggregation.
type SummaryResult struct {
	SchemaVersion  string        `json:"schema_version"`
	GeneratedAt    time.Time     `json:"generated_at"`
	GroupBy        string        `json:"group_by"`
	Totals         GlobalTotals  `json:"totals"`
	Groups         []GroupBucket `json:"groups"`
	Scanned        int           `json:"scanned"`
	Matched        int           `json:"matched"`
	DataWindow     DataWindow    `json:"data_window"`
	Coverage       Coverage      `json:"coverage"`
	Partial        bool          `json:"partial"`
	PartialReasons []string      `json:"partial_reasons"`
}

// ListResult is returned by session list analytics.
type ListResult struct {
	SchemaVersion  string          `json:"schema_version"`
	GeneratedAt    time.Time       `json:"generated_at"`
	Sessions       []SessionRollup `json:"sessions"`
	Count          int             `json:"count"`
	Total          int             `json:"total"`
	Limit          int             `json:"limit"`
	Offset         int             `json:"offset"`
	Scanned        int             `json:"scanned"`
	Totals         GlobalTotals    `json:"totals"`
	DataWindow     DataWindow      `json:"data_window"`
	Coverage       Coverage        `json:"coverage"`
	Partial        bool            `json:"partial"`
	PartialReasons []string        `json:"partial_reasons"`
}

// DimensionsResult contains the finite values used by analytics filter controls.
type DimensionsResult struct {
	SchemaVersion string    `json:"schema_version"`
	GeneratedAt   time.Time `json:"generated_at"`
	Providers     []string  `json:"providers"`
	Models        []string  `json:"models"`
	Directories   []string  `json:"directories"`
	Projects      []string  `json:"projects"`
	Statuses      []string  `json:"statuses"`
}

// StepUsage is one LLM request step (derived from usage_requests).
type StepUsage struct {
	StartedAt         time.Time `json:"started_at,omitempty"`
	Timestamp         time.Time `json:"timestamp,omitempty"`
	TraceID           string    `json:"trace_id,omitempty"`
	Step              int       `json:"step,omitempty"`
	Success           bool      `json:"success"`
	PromptTokens      int       `json:"prompt_tokens,omitempty"`
	CompletionTokens  int       `json:"completion_tokens,omitempty"`
	TotalTokens       int       `json:"total_tokens,omitempty"`
	CachedTokens      int       `json:"cached_tokens,omitempty"`
	CacheReadTokens   int       `json:"cache_read_tokens,omitempty"`
	CacheReadReported bool      `json:"cache_read_reported,omitempty"`
	CacheHitRatio     float64   `json:"cache_hit_ratio,omitempty"`
	CacheStatus       string    `json:"cache_status,omitempty"`
	ReasoningTokens   int       `json:"reasoning_tokens,omitempty"`
	UsageSource       string    `json:"usage_source,omitempty"`
	UsageAvailable    bool      `json:"usage_available"`
	ErrorCategory     string    `json:"error_category,omitempty"`
	DurationMs        int64     `json:"duration_ms,omitempty"`
	// FirstTokenMs 首字时间（TTFT，毫秒）。0 表示未采集（非流式请求、历史记录
	// 或首个增量前就失败），UI 必须显示"未采集"而不是 0ms。
	FirstTokenMs        int64   `json:"first_token_ms,omitempty"`
	ContextPromptTokens int     `json:"context_prompt_tokens,omitempty"`
	ContextWindowTokens int     `json:"context_window_tokens,omitempty"`
	PromptBudget        int     `json:"prompt_budget,omitempty"`
	ContextUtilization  float64 `json:"context_utilization,omitempty"`
	// schema v9 父链维度（父会话视图展开后代时用于明细行标注）：
	// SessionID 是产出该请求的实际会话（子会话非空时与父视图不同），
	// ParentSessionID 是其直接父会话，SubagentID 是子代理任务 id。
	SessionID       string `json:"session_id,omitempty"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
	SubagentID      string `json:"subagent_id,omitempty"`
}

// TurnUsage is a turn-level fact derived by grouping usage_requests on
// (session_id, trace_id, turn_id) — no separate turns table exists.
type TurnUsage struct {
	TurnID  string `json:"turn_id"`
	TraceID string `json:"trace_id"`
	// SessionID/SubagentID：该 turn 归属的实际会话（父视图聚合后代时标注子会话）。
	SessionID  string    `json:"session_id,omitempty"`
	SubagentID string    `json:"subagent_id,omitempty"`
	Ordinal    int       `json:"ordinal"`
	StartedAt  time.Time `json:"started_at,omitempty"`
	EndedAt    time.Time `json:"ended_at,omitempty"`
	DurationMs int64     `json:"duration_ms"`
	// FirstTokenMs 该 turn 内已观测请求的首字时间均值；FirstTokenSamples 是
	// 参与平均的请求数（0 表示该 turn 没有首字观测）。
	FirstTokenMs          int64  `json:"first_token_ms,omitempty"`
	FirstTokenSamples     int    `json:"first_token_samples,omitempty"`
	Outcome               string `json:"outcome"`
	ErrorCategory         string `json:"error_category,omitempty"`
	LLMRequests           int    `json:"llm_requests"`
	LLMSuccesses          int    `json:"llm_successes"`
	LLMErrors             int    `json:"llm_errors"`
	ToolResultsObserved   int    `json:"tool_results_observed"`
	ToolErrors            int    `json:"tool_errors"`
	RecoveredToolErrors   int    `json:"recovered_tool_errors,omitempty"`
	UnrecoveredToolErrors int    `json:"unrecovered_tool_errors,omitempty"`
	// ToolFailureStreak 是该回合内最长连续工具失败次数（§3.1 归因链：连续
	// 次数说明"陷得多深"，与 recovered/unrecovered 的"是否恢复"互补）。
	ToolFailureStreak int `json:"tool_failure_streak,omitempty"`
	// LastToolSuccess 是该回合最后一次成功工具调用的名字（空 = 本回合无成功），
	// 与 ToolFailureStreak 一起回答"最后一次成功 → 连续失败几次"。
	LastToolSuccess       string      `json:"last_tool_success,omitempty"`
	Usage                 TokenTotals `json:"usage"`
	UsageQuality          string      `json:"usage_quality"`
	UsageCoverage         float64     `json:"usage_coverage"`
	MaxContextUtilization float64     `json:"max_context_utilization"`
}

// Diagnostic is one derived health signal for a session.
type Diagnostic struct {
	Code          string  `json:"code"`
	Severity      string  `json:"severity"`
	Count         int     `json:"count"`
	Rate          float64 `json:"rate,omitempty"`
	TurnID        string  `json:"turn_id,omitempty"`
	ErrorCategory string  `json:"error_category,omitempty"`
}

// SessionUsageDetail is the per-session analytics payload.
type SessionUsageDetail struct {
	SessionMetrics  *historyguard.SessionMonitor `json:"session_metrics,omitempty"`
	SchemaVersion   string                       `json:"schema_version"`
	GeneratedAt     time.Time                    `json:"generated_at"`
	Session         SessionRollup                `json:"session"`
	Steps           []StepUsage                  `json:"steps"`
	StepCount       int                          `json:"step_count"`
	Turns           []TurnUsage                  `json:"turns"`
	Diagnostics     []Diagnostic                 `json:"diagnostics"`
	ErrorCategories map[string]int               `json:"error_categories"`
	// schema v2：工具/子代理明细与失败模式 Top-N（增量字段）。
	Tools          []ToolStat     `json:"tools"`
	Subagents      []SubagentStat `json:"subagents"`
	ErrorPatterns  []ErrorPattern `json:"error_patterns"`
	Coverage       Coverage       `json:"coverage"`
	Partial        bool           `json:"partial"`
	PartialReasons []string       `json:"partial_reasons"`
}
