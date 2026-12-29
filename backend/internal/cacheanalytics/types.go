// Package cacheanalytics 提供 LLM 请求缓存信息的统一采集、聚合与查询能力。
//
// 设计文档：docs/plan/llm-cache-analytics-unified-plan.md（cache.analytics.v1）。
// 核心原则：采集与聚合只做一次（Collector/Projector 挂在 runtime EventBus 上），
// HTTP 契约只定义一次（httpapi.Mount），前端（micro web client / runtime server
// frontend / TUI /usage 命令）各自消费同一 Source 接口。
//
// 本包不 import cmd 层与 internal/api 层；依赖方向单向（cmd → cacheanalytics）。
package cacheanalytics

import (
	"encoding/json"
	"errors"
	"time"
)

// SchemaVersion 是缓存分析契约的版本号。新增字段向后兼容；破坏性变更升 v2。
const SchemaVersion = "cache.analytics.v1"

// RecordPayload 把 CacheRequestRecord 投影为事件载荷 map（§6.3 SSE 增量）。
// 经 JSON 编解码保证字段名与 HTTP 契约完全一致；SSE 单帧 < 2KB（§10）。
func RecordPayload(record CacheRequestRecord) map[string]interface{} {
	raw, err := json.Marshal(record)
	if err != nil {
		return map[string]interface{}{"llm_request_id": record.LLMRequestID}
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return map[string]interface{}{"llm_request_id": record.LLMRequestID}
	}
	return payload
}

// 请求终态与缓存状态枚举值。
const (
	// RequestStatusSuccess 请求成功（含 provider 返回业务错误但拿到 usage 的情况由调用方归类）。
	RequestStatusSuccess = "success"
	// RequestStatusError 请求失败（provider 调用返回错误）。
	RequestStatusError = "error"
	// RequestStatusInterrupted 进程/会话结束时仍未终态的 in-flight 请求（§16.1 边界 3）。
	RequestStatusInterrupted = "interrupted"

	// CacheStatusHit 命中缓存（cache_read > 0）。
	CacheStatusHit = "hit"
	// CacheStatusWrite 写入缓存（creation > 0 且 read == 0）。
	CacheStatusWrite = "write"
	// CacheStatusConfirmedMiss provider 显式计数的未命中：cache_read == 0 已上报
	// 且 provider 主动给出未命中 token 数（如 DeepSeek prompt_cache_miss_tokens）。
	// 与 reported_zero 的区别：后者只是"读字段上报为 0"，可能是缺省零值或缓存
	// 未启用；confirmed_miss 是 provider 自己确认并计数的 miss（§6.4）。
	CacheStatusConfirmedMiss = "confirmed_miss"
	// CacheStatusReportedZero provider 显式上报但命中为 0。
	CacheStatusReportedZero = "reported_zero"
	// CacheStatusNotReported provider 未上报缓存字段（不污染命中率）。
	CacheStatusNotReported = "not_reported"
	// CacheStatusError 请求失败，无缓存语义。
	CacheStatusError = "error"

	// CorrelationSourceHistory 标记 message_id 经会话历史推断回填（UI 显示"推断"徽标）。
	CorrelationSourceHistory = "history_inferred"

	// DataSourceLive 在线投影（内存 Projector）。
	DataSourceLive = "live"
	// DataSourceHistory 历史会话兜底推断。
	DataSourceHistory = "history"
	// DataSourceOffline 离线日志投影（Phase 3）。
	DataSourceOffline = "offline"
)

// 稳定错误码（HTTP envelope 使用，不回传原始 Go error）。
var (
	// ErrDisabled 缓存分析能力未启用（旧后端/未挂载）。
	ErrDisabled = errors.New("cache_analytics_disabled")
	// ErrInvalidRequest 请求参数非法。
	ErrInvalidRequest = errors.New("cache_invalid_request")
	// ErrSessionNotFound 会话不存在。
	ErrSessionNotFound = errors.New("cache_session_not_found")
	// ErrNotFound 请求或消息不存在。
	ErrNotFound = errors.New("cache_not_found")
	// ErrInternal 内部错误。
	ErrInternal = errors.New("cache_internal")
)

// CacheUsage 归一化后的 token 用量（字段与 internal/types/token.go 对齐）。
type CacheUsage struct {
	UsageSource         string `json:"usage_source,omitempty"`
	PromptTokens        int64  `json:"prompt_tokens"`
	CompletionTokens    int64  `json:"completion_tokens"`
	TotalTokens         int64  `json:"total_tokens"`
	CachedTokens        int64  `json:"cached_tokens"`
	CacheReadTokens     int64  `json:"cache_read_tokens"`
	CacheCreationTokens int64  `json:"cache_creation_tokens"`
	// UncachedInputTokens 未命中缓存的输入 token（= 输入总量 - 包含式缓存命中；
	// Anthropic 的 input 口径本身不含缓存；DeepSeek 直接上报 miss）。0 表示未观测。
	UncachedInputTokens int64 `json:"uncached_input_tokens,omitempty"`
	// InputTotalTokens 完整输入总量（含缓存命中/写入），比率分母。包含式口径
	// 等于 prompt_tokens；不含式口径（Anthropic）等于 prompt+cache_read+
	// cache_creation。0 表示旧记录，读取方退化为 PromptTokens（见 InputTotal）。
	InputTotalTokens      int64 `json:"input_total_tokens,omitempty"`
	CacheReadReported     bool  `json:"cache_read_reported"`
	CacheCreationReported bool  `json:"cache_creation_reported"`
	// CacheMissTokens / CacheMissReported 是 provider 显式上报的未命中计数与
	// "是否显式给出该字段"（见 types.TokenUsage 同名注释）。用于 confirmed_miss
	// 分层；缺省零值不算确认未命中。
	CacheMissTokens   int64 `json:"cache_miss_tokens,omitempty"`
	CacheMissReported bool  `json:"cache_miss_reported,omitempty"`
	ReasoningTokens   int64 `json:"reasoning_tokens"`
}

// InputTotal 返回输入总量（含缓存读写的完整口径），用于命中率等比率分母。
// 旧记录无 InputTotalTokens 时用 uncached + cache_read 推导（包含式口径下
// 恰好等于 PromptTokens；不含式口径下输入本身即未缓存，可得到正确的输入总量；
// 唯一低估场景是旧的不含式记录同时有 cache_creation，仅影响历史数据）。
func (u *CacheUsage) InputTotal() int64 {
	if u == nil {
		return 0
	}
	if u.InputTotalTokens > 0 {
		return u.InputTotalTokens
	}
	if derived := u.UncachedInputTokens + u.CacheReadTokens; derived > u.PromptTokens {
		return derived
	}
	return u.PromptTokens
}

// CacheRequestRecord 每条 LLM 请求一行（§4.1）。
// 记录终态后不可变（assistant/user message id 回填除外，且回填不改 usage/聚合）。
type CacheRequestRecord struct {
	SchemaVersion string `json:"schema_version"`
	LLMRequestID  string `json:"llm_request_id"`
	SessionID     string `json:"session_id"`
	// ParentSessionID / RootSessionID / SubagentID 是子代理请求的父链归属
	// （additive 字段）：顶层请求 ParentSessionID/SubagentID 为空、RootSessionID
	// 等于 SessionID；子代理请求的 RootSessionID 指向根会话，父会话视图据此
	// 展开全部后代。旧记录缺省为空，读取方按
	// COALESCE(NULLIF(root_session_id,''), session_id) 降级为旧口径。
	ParentSessionID string `json:"parent_session_id,omitempty"`
	RootSessionID   string `json:"root_session_id,omitempty"`
	SubagentID      string `json:"subagent_id,omitempty"`
	TraceID         string `json:"trace_id,omitempty"`
	TurnID          string `json:"turn_id,omitempty"`
	Step            int    `json:"step,omitempty"`
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	// RequestedReasoningEffort 是本次请求下发到 loop 的配置值（downgrade 前）；
	// ReasoningEffort 是实际构造进 LLMRequest 的 effort。二者分开记录，便于在
	// 缓存页直接看出"配置了 effort 但子请求未带上"这类链路丢失。
	RequestedReasoningEffort string     `json:"requested_reasoning_effort,omitempty"`
	ReasoningEffort          string     `json:"reasoning_effort,omitempty"`
	Stream                   bool       `json:"stream,omitempty"`
	Status                   string     `json:"status"`
	Attempt                  int        `json:"attempt,omitempty"`
	StartedAt                time.Time  `json:"started_at"`
	FinishedAt               *time.Time `json:"finished_at,omitempty"`
	DurationMS               int64      `json:"duration_ms,omitempty"`
	// FirstTokenMS 首字时间（TTFT）：从本次尝试发起（llm.request.started）到
	// 第一个流式增量（文本/思考/图片进度）到达的毫秒数。仅流式请求可观测；
	// 0 表示未采集（非流式、历史记录或首个增量前就失败），前端必须显示
	// "未采集"而不是把 DurationMS 当成首字。
	FirstTokenMS int64 `json:"first_token_ms,omitempty"`
	// ContextPromptTokens/ContextWindowTokens/PromptBudget 是出站上下文的运行时事实
	// （来自 llm.request.finished 载荷）：出站消息总 token / 模型上下文窗口 /
	// 本次请求的 prompt 预算。0 表示未观测（历史记录或 provider 未提供能力信息），
	// 前端据此显示"未知"而不是编造数值。
	ContextPromptTokens int         `json:"context_prompt_tokens,omitempty"`
	ContextWindowTokens int         `json:"context_window_tokens,omitempty"`
	PromptBudget        int         `json:"prompt_budget,omitempty"`
	Usage               *CacheUsage `json:"usage,omitempty"`
	CacheHitRatio       *float64    `json:"cache_hit_ratio,omitempty"`
	CacheWriteRatio     *float64    `json:"cache_write_ratio,omitempty"`
	CacheStatus         string      `json:"cache_status"`
	CacheEpoch          int         `json:"cache_epoch,omitempty"`
	PromptCacheKey      string      `json:"prompt_cache_key,omitempty"`
	PromptFingerprint   string      `json:"prompt_fingerprint,omitempty"`
	// Local comparison of complete serialized inputs against the previous
	// successful request. Zero is a measurement; nil means not observed.
	// These fields never participate in cache status or usage classification.
	PrefixReason            string `json:"prefix_reason,omitempty"`
	PrefixPreviousRequestID string `json:"prefix_previous_request_id,omitempty"`
	PrefixItems             *int   `json:"prefix_items,omitempty"`
	PreviousItems           *int   `json:"previous_items,omitempty"`
	PrefixFirstChangedIndex *int   `json:"prefix_first_changed_index,omitempty"`
	PrefixFirstChangedPart  *int   `json:"prefix_first_changed_part,omitempty"`
	// ForkPrefixPreserved / ForkSnapshotMessages / ForkSnapshotTokens /
	// ForkPrefixKeptMessages：fork 子级首请求的继承前缀审计（P2-1' G3，
	// additive 字段）。ForkPrefixPreserved 为 nil = 非 fork 首请求（未观测）；
	// true = 继承快照在最终装配前缀中仍连续完整；false = 被装配改写
	// （kept 给出缩水后的连续保持长度）。
	ForkPrefixPreserved    *bool `json:"fork_prefix_preserved,omitempty"`
	ForkSnapshotMessages   int   `json:"fork_snapshot_messages,omitempty"`
	ForkSnapshotTokens     int   `json:"fork_snapshot_tokens,omitempty"`
	ForkPrefixKeptMessages int   `json:"fork_prefix_kept_messages,omitempty"`
	// ContextMode / ForkSnapshotHash（§6.4/§6.5，additive 字段）：子代理请求的
	// 上下文模式（fresh/fork）与 fork 快照稳定指纹；空串 = 主 Agent 请求或历史
	// 记录未观测。
	ContextMode      string `json:"context_mode,omitempty"`
	ForkSnapshotHash string `json:"fork_snapshot_hash,omitempty"`
	// CacheLineageMode（§8.4 窄读法，additive 字段）：resume = 本次运行续接的是
	// 持久化会话（chat/exec resume、subagent_resume）；空串 = 未观测。
	// fresh/fork 的 spawn 语义由 ContextMode 承载，两字段互补。
	CacheLineageMode string `json:"cache_lineage_mode,omitempty"`
	// ParentPromptCacheKey（§6.4，additive）：spawn 时刻父会话的 prompt-cache
	// key，供父/子 key 对账；空串 = 未携带（历史记录 / 未知父 epoch）。
	ParentPromptCacheKey string `json:"parent_prompt_cache_key,omitempty"`
	// TaskAttempt（§8.2，additive）：调度 attempt 序号，request↔attempt 对账列；
	// 0 = 未观测（主 Agent 请求或单次运行）。
	TaskAttempt        int    `json:"task_attempt,omitempty"`
	UserMessageID      string `json:"user_message_id,omitempty"`
	AssistantMessageID string `json:"assistant_message_id,omitempty"`
	ProviderRequestID  string `json:"provider_request_id,omitempty"`
	ErrorCategory      string `json:"error_category,omitempty"`
	CorrelationSource  string `json:"correlation_source,omitempty"`
	// TerminalSeen 标记本次请求是否观测到上游终结信号（finish_reason / 完成事件 /
	// [DONE]）。与「是否被截断」分开记录（P0-2）：没有终结信号又拿到半截参数 =
	// 传输中断；有终结信号但参数非法 = 模型退化，两者恢复路径不同。
	TerminalSeen bool `json:"terminal_seen"`
	// ArgErrorClass 是参数解析失败的结构化分类（bare_literal / unterminated_string /
	// unterminated_container / not_object / invalid_escape / syntax_error / other），
	// 无参数错误时为空。离线无需 HTTP 工件即可区分退化形态（P0-2 验收）。
	ArgErrorClass string `json:"arg_error_class,omitempty"`
	// CancelSource/CancelCause/CancelReason 记录请求被取消的来源与原因。进行中的
	// 请求在中断兜底路径写入；会话结束由 chat actor 补齐（P0-2）。
	CancelSource string `json:"cancel_source,omitempty"`
	CancelCause  string `json:"cancel_cause,omitempty"`
	CancelReason string `json:"cancel_reason,omitempty"`
	// UsageUnavailableReason（§8.2，additive）：请求没有 usage 时说明为什么——
	//   request_error      请求失败（error/interrupted），usage 不可用；
	//   usage_not_reported 请求成功但 provider 未上报 usage 明细。
	// 空串 = 有完整 usage 或历史记录未观测；读取侧不得把缺省零值当成真实零消耗。
	UsageUnavailableReason string `json:"usage_unavailable_reason,omitempty"`
}

// CacheStatusDistribution 缓存状态分布（overview 直接画饼）。
type CacheStatusDistribution struct {
	Hit           int `json:"hit"`
	Write         int `json:"write"`
	ConfirmedMiss int `json:"confirmed_miss"`
	ReportedZero  int `json:"reported_zero"`
	NotReported   int `json:"not_reported"`
	Error         int `json:"error"`
}

// CoverageInfo 数据覆盖情况（自报观测洞，UI 必须可见）。
type CoverageInfo struct {
	UsageRequestRate *float64 `json:"usage_request_rate,omitempty"`
	CacheReportRate  *float64 `json:"cache_report_rate,omitempty"`
	Partial          bool     `json:"partial"`
	PartialReasons   []string `json:"partial_reasons,omitempty"`
}

// CacheOverview 会话级总览（§4.2）。
type CacheOverview struct {
	SchemaVersion         string     `json:"schema_version"`
	SessionID             string     `json:"session_id"`
	GeneratedAt           time.Time  `json:"generated_at"`
	WindowFrom            *time.Time `json:"window_from,omitempty"`
	WindowTo              *time.Time `json:"window_to,omitempty"`
	RequestsTotal         int        `json:"requests_total"`
	RequestsWithUsage     int        `json:"requests_with_usage"`
	RequestsCacheReported int        `json:"requests_cache_reported"`
	// ChildSessionCount / ChildRequestsTotal 是父会话视图中包含的子会话事实
	// （additive）：请求来源中的子会话数与子会话请求数。0 表示无子代理请求
	// 或旧数据源未提供（前端显示"-"而不是伪造 0 语义）。
	ChildSessionCount  int `json:"child_session_count,omitempty"`
	ChildRequestsTotal int `json:"child_requests_total,omitempty"`
	// Providers/Models 是当前会话视图内出现过的 provider/model 去重列表，
	// 供筛选下拉框使用；空列表表示当前没有可选维度。
	Providers               []string                `json:"providers"`
	Models                  []string                `json:"models"`
	Tokens                  CacheOverviewTokens     `json:"tokens"`
	CacheHitRatio           *float64                `json:"cache_hit_ratio,omitempty"`
	CacheWriteRatio         *float64                `json:"cache_write_ratio,omitempty"`
	CacheStatusDistribution CacheStatusDistribution `json:"cache_status_distribution"`
	Coverage                CoverageInfo            `json:"coverage"`
	// 延迟事实（schema 增量字段）：总耗时与首字时间的会话级均值。
	// 样本数为 0 时均值为 0，UI 必须显示"未采集"而不是 0ms。
	DurationSamples     int   `json:"duration_samples"`
	AverageDurationMS   int64 `json:"average_duration_ms,omitempty"`
	FirstTokenSamples   int   `json:"first_token_samples"`
	AverageFirstTokenMS int64 `json:"average_first_token_ms,omitempty"`
}

// CacheOverviewTokens 总览 token 聚合。
type CacheOverviewTokens struct {
	PromptTokens        int64 `json:"prompt_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	TotalTokens         int64 `json:"total_tokens"`
	CacheReadTokens     int64 `json:"cache_read_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_tokens"`
	UncachedInputTokens int64 `json:"uncached_input_tokens"`
	ReasoningTokens     int64 `json:"reasoning_tokens"`
}

// ProducedBy 消息由哪个请求产出（§4.3）。
type ProducedBy struct {
	LLMRequestID  string      `json:"llm_request_id"`
	Usage         *CacheUsage `json:"usage,omitempty"`
	CacheHitRatio *float64    `json:"cache_hit_ratio,omitempty"`
	CacheStatus   string      `json:"cache_status,omitempty"`
	TraceID       string      `json:"trace_id,omitempty"`
	TurnID        string      `json:"turn_id,omitempty"`
	StartedAt     *time.Time  `json:"started_at,omitempty"`
}

// ConsumedBy 消息被哪些后续请求消费（§4.3）。
type ConsumedBy struct {
	LLMRequestID  string     `json:"llm_request_id"`
	Step          int        `json:"step,omitempty"`
	TurnID        string     `json:"turn_id,omitempty"`
	CacheHitRatio *float64   `json:"cache_hit_ratio,omitempty"`
	CacheStatus   string     `json:"cache_status,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
}

// MessageNeighbors 相邻消息浅引用（供 UI 定位上下文）。
type MessageNeighbors struct {
	PrevMessageID string `json:"prev_message_id,omitempty"`
	NextMessageID string `json:"next_message_id,omitempty"`
}

// MessageTrace 按消息 id 追溯（§4.3）。
type MessageTrace struct {
	SchemaVersion     string           `json:"schema_version"`
	SessionID         string           `json:"session_id"`
	MessageID         string           `json:"message_id"`
	MessageRole       string           `json:"message_role,omitempty"`
	TurnID            string           `json:"turn_id,omitempty"`
	ProducedBy        *ProducedBy      `json:"produced_by,omitempty"`
	ConsumedBy        []ConsumedBy     `json:"consumed_by,omitempty"`
	Neighbors         MessageNeighbors `json:"neighbors"`
	HistoryAvailable  bool             `json:"history_available"`
	CorrelationSource string           `json:"correlation_source,omitempty"`
}

// RequestQuery 明细列表查询/过滤条件（§4.4）。
type RequestQuery struct {
	TraceID     string
	TurnID      string
	MessageID   string
	Status      string
	CacheStatus string
	// Provider/Model 是大小写不敏感的精确过滤条件，供下拉框选择。
	Provider string
	Model    string
	// CacheHitRatioMin/Max 是缓存命中率的闭区间过滤条件（0–1）。
	// nil 表示不限；未知命中率的记录不匹配任一区间条件。
	CacheHitRatioMin *float64
	CacheHitRatioMax *float64
	// DurationMSMin/Max 是请求总耗时的闭区间过滤条件（毫秒）。
	// 设置任一边界时，耗时为 0（未采集）的记录不匹配。
	DurationMSMin *int64
	DurationMSMax *int64
	From          *time.Time
	To            *time.Time
	Limit         int
	Offset        int
}

// RequestListResponse 明细分页响应（按 started_at 倒序）。
type RequestListResponse struct {
	SchemaVersion string               `json:"schema_version"`
	SessionID     string               `json:"session_id"`
	Total         int                  `json:"total"`
	Limit         int                  `json:"limit"`
	Offset        int                  `json:"offset"`
	Requests      []CacheRequestRecord `json:"requests"`
}

// Capabilities 能力发现（§4.4 / §7.1：前端启动探测，不支持时优雅降级）。
type Capabilities struct {
	SchemaVersion         string `json:"schema_version"`
	DataSource            string `json:"data_source"`
	MaxRequestsPerSession int    `json:"max_requests_per_session"`
	SupportsSSE           bool   `json:"supports_sse"`
	// Persisted 表示已挂载持久化镜像表（Phase 3）：记录可跨进程回放，
	// MaxRequestsPerSession 不再是硬上限（纯内存模式下仍生效）。
	Persisted       bool     `json:"persisted"`
	SupportedEvents []string `json:"supported_events,omitempty"`
}

// MessageContext 会话历史中消息的定位信息（HistoryLookup 返回）。
type MessageContext struct {
	MessageID     string
	Role          string
	TurnID        string
	PrevMessageID string
	NextMessageID string
}

// HistoryLookup 会话历史兜底查询接口（§5.2 兜底路径）。
// aicli/runtime server 挂载时用 SessionStorage 实现注入；为 nil 时
// message id 关联仅依赖事件流（assistant_message 载荷），trace 仍可用。
type HistoryLookup interface {
	// MessageContext 返回消息在历史中的角色/turn/相邻消息。
	MessageContext(sessionID, messageID string) (MessageContext, bool)
	// AssistantMessageIDByTurn 返回该 turn 最后一条 assistant 消息的 message_id。
	AssistantMessageIDByTurn(sessionID, turnID string) (string, bool)
	// UserMessageIDByTurn 返回触发该 turn 的 user 消息 message_id。
	UserMessageIDByTurn(sessionID, turnID string) (string, bool)
	// SessionExists 会话是否存在于历史存储。
	SessionExists(sessionID string) bool
}

// Source 缓存分析统一查询接口——"同一后端，不同前端"的落点。
// HTTP 层（httpapi.Mount）与 TUI（/usage 命令）都只依赖此接口。
type Source interface {
	// Capabilities 报告数据源能力。
	Capabilities() Capabilities
	// Overview 返回指定会话的总览。
	Overview(sessionID string) (CacheOverview, error)
	// Requests 返回明细分页（含过滤，按 started_at 倒序）。
	Requests(sessionID string, q RequestQuery) (RequestListResponse, error)
	// Request 返回单请求详情。
	Request(sessionID, llmRequestID string) (CacheRequestRecord, error)
	// MessageTrace 返回消息追溯。
	MessageTrace(sessionID, messageID string) (MessageTrace, error)
}
