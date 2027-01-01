package events

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// Event 描述 runtime 主链上的一个生命周期事件。
type Event struct {
	Type      string                 `json:"type"`
	TraceID   string                 `json:"trace_id,omitempty"`
	AgentName string                 `json:"agent_name,omitempty"`
	SessionID string                 `json:"session_id,omitempty"`
	ToolName  string                 `json:"tool_name,omitempty"`
	Payload   map[string]interface{} `json:"payload,omitempty"`
	Timestamp time.Time              `json:"timestamp"`
	// LocalUserEcho is an immutable, live-only display attachment. It must
	// never be retained, serialized, or forwarded to ordinary subscribers.
	LocalUserEcho []string `json:"-"`
}

// Handler 处理一条 runtime event。
type Handler func(Event)

// Unsubscribe removes a previously registered runtime event handler.
type Unsubscribe func()

// Publisher 是 runtime event 的最小发布接口。
type Publisher interface {
	Publish(event Event)
}

// QueryFilter 定义 runtime event 查询条件。
type QueryFilter struct {
	TraceID             string
	SessionID           string
	AgentName           string
	ToolName            string
	EventType           string
	TeamID              string
	ProfileResourceKind string
	Limit               int
}

// TraceFilter 定义 recent trace summary 的查询条件。
type TraceFilter struct {
	TraceIDPrefix       string
	SessionID           string
	AgentName           string
	ToolName            string
	EventType           string
	TeamID              string
	ProfileResourceKind string
	Limit               int
}

type ExecutionView struct {
	ToolRequested                 int            `json:"tool_requested"`
	ToolCompleted                 int            `json:"tool_completed"`
	ToolReduced                   int            `json:"tool_reduced"`
	ArtifactRefs                  int            `json:"artifact_refs"`
	Reducers                      map[string]int `json:"reducers"`
	SubagentBatches               int            `json:"subagent_batches"`
	SubagentBatchDone             int            `json:"subagent_batch_completed"`
	SubagentStarted               int            `json:"subagent_started"`
	SubagentCompleted             int            `json:"subagent_completed"`
	SubagentRoles                 map[string]int `json:"subagent_roles"`
	SubagentDifficulties          map[string]int `json:"subagent_difficulties,omitempty"`
	SubagentRouteSources          map[string]int `json:"subagent_route_sources,omitempty"`
	SubagentRouteProviders        map[string]int `json:"subagent_route_providers,omitempty"`
	SubagentRouteModels           map[string]int `json:"subagent_route_models,omitempty"`
	SubagentRouteReasoningEfforts map[string]int `json:"subagent_route_reasoning_efforts,omitempty"`
	SubagentRouteWarnings         map[string]int `json:"subagent_route_warnings,omitempty"`
	SubagentUsageTotalTokens      int            `json:"subagent_usage_total_tokens,omitempty"`
	SubagentUsageByDifficulty     map[string]int `json:"subagent_usage_by_difficulty,omitempty"`
	SubagentUsageByProvider       map[string]int `json:"subagent_usage_by_provider,omitempty"`
	SubagentUsageByModel          map[string]int `json:"subagent_usage_by_model,omitempty"`
	PatchApplied                  int            `json:"patch_applied"`
	AppliedBy                     map[string]int `json:"applied_by"`
}

func newExecutionView() ExecutionView {
	return ExecutionView{
		Reducers:                      make(map[string]int),
		SubagentRoles:                 make(map[string]int),
		SubagentDifficulties:          make(map[string]int),
		SubagentRouteSources:          make(map[string]int),
		SubagentRouteProviders:        make(map[string]int),
		SubagentRouteModels:           make(map[string]int),
		SubagentRouteReasoningEfforts: make(map[string]int),
		SubagentRouteWarnings:         make(map[string]int),
		SubagentUsageByDifficulty:     make(map[string]int),
		SubagentUsageByProvider:       make(map[string]int),
		SubagentUsageByModel:          make(map[string]int),
		AppliedBy:                     make(map[string]int),
	}
}

type ProvenanceView struct {
	ProfileContextInjected int            `json:"profile_context_injected"`
	RecallWithSourceRefs   int            `json:"recall_with_source_refs"`
	ProfileResourceRefs    []string       `json:"profile_resource_refs,omitempty"`
	ProfileResourceKinds   map[string]int `json:"profile_resource_kinds"`
	ProfileResourceCount   int            `json:"profile_resource_count"`
	ProfileMemoryCount     int            `json:"profile_memory_count"`
	ProfileNotesCount      int            `json:"profile_notes_count"`
	ProfileResourceLabels  []string       `json:"profile_resource_labels,omitempty"`
}

type PromptView struct {
	LayoutsObserved   int            `json:"layouts_observed"`
	InstructionChars  int            `json:"instruction_chars"`
	TotalChars        int            `json:"total_chars"`
	InstructionTokens int            `json:"instruction_tokens"`
	TotalTokens       int            `json:"total_tokens"`
	Layers            map[string]int `json:"layers"`
	Sources           []string       `json:"sources,omitempty"`
	SourceCount       int            `json:"source_count"`
}

// RecoveryView summarizes prompt preflight / fallback recovery signals.
type RecoveryView struct {
	PromptPreflightEvents       int            `json:"prompt_preflight_events"`
	PromptPreflightByEventType  map[string]int `json:"prompt_preflight_by_event_type"`
	PromptPreflightFailureCodes map[string]int `json:"prompt_preflight_failure_codes"`
	ReplacementHistoryAvailable int            `json:"replacement_history_available"`
	ReplacementHistoryApplied   int            `json:"replacement_history_applied"`
	SummaryFailureEvents        int            `json:"summary_failure_events"`
	SummaryFailureReasons       map[string]int `json:"summary_failure_reasons"`
	SummaryFallbacks            int            `json:"summary_fallbacks"`
	SummaryFallbackReasons      map[string]int `json:"summary_fallback_reasons"`
}

// TraceSummary 表示一个 trace 的聚合摘要。
type TraceSummary struct {
	TraceID              string         `json:"trace_id"`
	EventCount           int            `json:"event_count"`
	EventTypes           map[string]int `json:"event_types"`
	Agents               []string       `json:"agents,omitempty"`
	Sessions             []string       `json:"sessions,omitempty"`
	TeamIDs              []string       `json:"team_ids,omitempty"`
	TeamCount            int            `json:"team_count"`
	MCPNames             []string       `json:"mcp_names,omitempty"`
	TransportTypes       []string       `json:"transport_types,omitempty"`
	Tools                []string       `json:"tools,omitempty"`
	PatchApprovalTickets []string       `json:"patch_approval_tickets,omitempty"`
	Governance           GovernanceView `json:"governance"`
	Execution            ExecutionView  `json:"execution"`
	Provenance           ProvenanceView `json:"provenance"`
	Prompt               PromptView     `json:"prompt"`
	Recovery             RecoveryView   `json:"recovery"`
	StartedAt            time.Time      `json:"started_at"`
	EndedAt              time.Time      `json:"ended_at"`
}

// GovernanceView 是 trace 级别的治理摘要。
type GovernanceView struct {
	DeniedEvents             int            `json:"denied_events"`
	ToolDenied               int            `json:"tool_denied"`
	SubagentDenied           int            `json:"subagent_denied"`
	PatchDecisions           int            `json:"patch_decisions"`
	PatchBlocked             int            `json:"patch_blocked"`
	PatchApproved            int            `json:"patch_approved"`
	PatchApprovedOverride    int            `json:"patch_approved_override"`
	PatchApprovalsWithTicket int            `json:"patch_approvals_with_ticket"`
	Policies                 map[string]int `json:"policies"`
	Reasons                  map[string]int `json:"reasons"`
	PatchPolicies            map[string]int `json:"patch_policies"`
}

// TraceStats 是 recent trace / event 的聚合统计。
type TraceStats struct {
	TraceCount     int            `json:"trace_count"`
	EventCount     int            `json:"event_count"`
	EventTypes     map[string]int `json:"event_types"`
	Agents         map[string]int `json:"agents"`
	Sessions       map[string]int `json:"sessions"`
	TeamIDs        map[string]int `json:"team_ids"`
	TeamCount      int            `json:"team_count"`
	MCPNames       map[string]int `json:"mcp_names"`
	TransportTypes map[string]int `json:"transport_types"`
	Tools          map[string]int `json:"tools"`
	Governance     GovernanceView `json:"governance"`
	Execution      ExecutionView  `json:"execution"`
	Provenance     ProvenanceView `json:"provenance"`
	Prompt         PromptView     `json:"prompt"`
	Recovery       RecoveryView   `json:"recovery"`
	LatestTraceIDs []string       `json:"latest_trace_ids,omitempty"`
	StartedAt      time.Time      `json:"started_at"`
	EndedAt        time.Time      `json:"ended_at"`
}

// GovernanceStats 是 recent denied events 的专门治理统计。
type GovernanceStats struct {
	TraceCount               int            `json:"trace_count"`
	DeniedEvents             int            `json:"denied_events"`
	ToolDenied               int            `json:"tool_denied"`
	SubagentDenied           int            `json:"subagent_denied"`
	PatchDecisions           int            `json:"patch_decisions"`
	PatchBlocked             int            `json:"patch_blocked"`
	PatchApproved            int            `json:"patch_approved"`
	PatchApprovedOverride    int            `json:"patch_approved_override"`
	PatchApprovalsWithTicket int            `json:"patch_approvals_with_ticket"`
	Policies                 map[string]int `json:"policies"`
	Reasons                  map[string]int `json:"reasons"`
	PatchPolicies            map[string]int `json:"patch_policies"`
	Agents                   map[string]int `json:"agents"`
	Sessions                 map[string]int `json:"sessions"`
	TeamIDs                  map[string]int `json:"team_ids"`
	TeamCount                int            `json:"team_count"`
	Tools                    map[string]int `json:"tools"`
	MCPNames                 map[string]int `json:"mcp_names"`
	Execution                ExecutionView  `json:"execution"`
	Provenance               ProvenanceView `json:"provenance"`
	LatestTraceIDs           []string       `json:"latest_trace_ids,omitempty"`
	StartedAt                time.Time      `json:"started_at"`
	EndedAt                  time.Time      `json:"ended_at"`
}

// Bus 是最小的 runtime 事件总线。
type Bus struct {
	mu          sync.RWMutex
	subscribers map[string][]subscription
	all         []subscription
	nextID      int64
	retention   int
	events      []Event
	eventSizes  []int64
	eventStart  int
	eventCount  int
	eventBytes  int64
	byteLimit   int64
}

type subscription struct {
	id             int64
	dispatch       func(Event)
	displaySession func() string
}

// NewBus 创建一个新的 runtime event bus。
func NewBus() *Bus {
	return NewBusWithRetention(512)
}

const defaultBusRetentionBytes int64 = 8 << 20

// NewBusWithRetention 创建带有界事件留存的 runtime event bus。
func NewBusWithRetention(retention int) *Bus {
	return NewBusWithLimits(retention, defaultBusRetentionBytes)
}

// NewBusWithLimits creates an event bus bounded by both count and bytes.
func NewBusWithLimits(retention int, byteLimit int64) *Bus {
	if retention < 0 {
		retention = 0
	}
	if byteLimit < 0 {
		byteLimit = 0
	}
	return &Bus{
		subscribers: make(map[string][]subscription),
		all:         make([]subscription, 0),
		retention:   retention,
		byteLimit:   byteLimit,
	}
}

// Subscribe 订阅指定 event type；eventType 为空时订阅全部事件。
func (b *Bus) Subscribe(eventType string, handler Handler) {
	_ = b.SubscribeCancelable(eventType, handler)
}

// SubscribeCancelable subscribes to runtime events and returns an unsubscribe function.
func (b *Bus) SubscribeCancelable(eventType string, handler Handler) Unsubscribe {
	if b == nil || handler == nil {
		return func() {}
	}
	_, unsubscribe := b.subscribeDispatch(eventType, handler)
	return unsubscribe
}

// SubscribeLocalDisplay keeps display attachments ordered with the events
// they belong to. Only the current session's UI may receive the extra text.
func (b *Bus) SubscribeLocalDisplay(sessionID func() string, handler Handler) Unsubscribe {
	if b == nil || handler == nil || sessionID == nil {
		return func() {}
	}
	_, unsubscribe := b.addSubscription("", subscription{dispatch: handler, displaySession: sessionID})
	return unsubscribe
}

// subscribeDispatch registers a raw dispatch function and returns its id and
// unsubscribe handle. SubscribeAsync uses it to install a queueing dispatcher;
// SubscribeCancelable wraps a plain Handler.
func (b *Bus) subscribeDispatch(eventType string, dispatch func(Event)) (int64, Unsubscribe) {
	return b.addSubscription(eventType, subscription{dispatch: dispatch})
}

func (b *Bus) addSubscription(eventType string, item subscription) (int64, Unsubscribe) {
	b.mu.Lock()
	b.nextID++
	id := b.nextID
	item.id = id
	if eventType == "" {
		b.all = appendSubscription(b.all, item)
	} else {
		b.subscribers[eventType] = appendSubscription(b.subscribers[eventType], item)
	}
	b.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if eventType == "" {
				b.all = removeSubscriptionByID(b.all, id)
				return
			}
			items := removeSubscriptionByID(b.subscribers[eventType], id)
			if len(items) == 0 {
				delete(b.subscribers, eventType)
				return
			}
			b.subscribers[eventType] = items
		})
	}
	return id, unsubscribe
}

// Publish 同步发布事件。
//
// P0-2（docs/plan/aicli-stream-pipeline-performance-audit-and-optimization-plan-20261011.md）：
// 留存条目（递归尺寸估算 + payload 深拷贝）在独占锁外预构建，锁内只剩环形
// 缓冲簿记与订阅快照；可重建的正文流式 delta（IsPersistStreamDeltaEventType）
// 默认免留存——留存环只服务 Recent()/Query() 诊断，delta 全文在发布锁内
// 每 chunk 深拷贝的成本远高于其诊断价值（此类事件另有 SQLite 落盘承载）。
func (b *Bus) Publish(event Event) {
	if b == nil {
		return
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}

	echo := event.LocalUserEcho
	event.LocalUserEcho = nil
	// retention/byteLimit 仅构造期写入，锁外读取安全。
	var slot retainedSlot
	if b.retention > 0 && !IsPersistStreamDeltaEventType(event.Type) {
		slot = newRetainedSlot(event, b.byteLimit)
	}

	b.mu.Lock()
	if slot.retained {
		b.appendRetainedSlot(slot)
	}
	// P0-2 收口：订阅列表由 Subscribe/Unsubscribe 以 copy-on-write 维护，
	// 已发布切片不可变，这里直接引用、锁外迭代——稳态发布零分配。
	typed := b.subscribers[event.Type]
	all := b.all
	b.mu.Unlock()

	for _, sub := range all {
		if len(echo) > 0 && sub.displaySession != nil && event.SessionID != "" && sub.displaySession() == event.SessionID {
			display := event
			display.LocalUserEcho = echo
			sub.dispatch(display)
			continue
		}
		sub.dispatch(event)
	}
	for _, sub := range typed {
		sub.dispatch(event)
	}
}

// retainedSlot 是锁外预构建的留存条目：深拷贝与 ApproximateEventBytes 都不在
// Publish 的独占锁临界区内执行。
type retainedSlot struct {
	event    Event
	size     int64
	retained bool
}

func newRetainedSlot(event Event, byteLimit int64) retainedSlot {
	size := ApproximateEventBytes(event)
	if byteLimit > 0 && size > byteLimit {
		return retainedSlot{}
	}
	return retainedSlot{event: cloneEvent(event), size: size, retained: true}
}

func (b *Bus) appendRetainedSlot(slot retainedSlot) {
	for b.eventCount >= b.retention || (b.byteLimit > 0 && b.eventBytes+slot.size > b.byteLimit) {
		b.evictOldestEvent()
	}
	b.ensureEventCapacity()
	physical := (b.eventStart + b.eventCount) % len(b.events)
	b.events[physical] = slot.event
	b.eventSizes[physical] = slot.size
	b.eventCount++
	b.eventBytes += slot.size
}

func (b *Bus) ensureEventCapacity() {
	if b.eventCount < len(b.events) {
		return
	}
	capacity := len(b.events) * 2
	if capacity < 1 {
		capacity = 1
	}
	if capacity > b.retention {
		capacity = b.retention
	}
	events := make([]Event, capacity)
	sizes := make([]int64, capacity)
	for index := 0; index < b.eventCount; index++ {
		physical := (b.eventStart + index) % len(b.events)
		events[index] = b.events[physical]
		sizes[index] = b.eventSizes[physical]
	}
	b.events = events
	b.eventSizes = sizes
	b.eventStart = 0
}

func (b *Bus) evictOldestEvent() {
	if b.eventCount == 0 {
		return
	}
	b.events[b.eventStart] = Event{}
	b.eventBytes -= b.eventSizes[b.eventStart]
	b.eventSizes[b.eventStart] = 0
	b.eventStart = (b.eventStart + 1) % len(b.events)
	b.eventCount--
	if b.eventCount == 0 {
		b.eventStart = 0
		b.eventBytes = 0
	}
}

func (b *Bus) retainedEventsLocked() []Event {
	if b.eventCount == 0 {
		return nil
	}
	events := make([]Event, 0, b.eventCount)
	for index := 0; index < b.eventCount; index++ {
		physical := (b.eventStart + index) % len(b.events)
		events = append(events, cloneEvent(b.events[physical]))
	}
	return events
}

// appendSubscription 以 copy-on-write 方式追加订阅：返回全新切片，绝不复用
// 旧切片的底层数组——Publish 在锁外直接迭代已发布切片，依赖其不可变性
// （P0-2 收口）。订阅是低频操作，O(n) 复制可忽略。
func appendSubscription(items []subscription, item subscription) []subscription {
	updated := make([]subscription, len(items)+1)
	copy(updated, items)
	updated[len(items)] = item
	return updated
}

// removeSubscriptionByID 以 copy-on-write 方式移除订阅：原实现 items[:0]
// 原地过滤会改写已发布切片的底层数组，与锁外迭代冲突。
func removeSubscriptionByID(items []subscription, id int64) []subscription {
	if len(items) == 0 {
		return nil
	}
	filtered := make([]subscription, 0, len(items))
	for _, item := range items {
		if item.id != id {
			filtered = append(filtered, item)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}

// Recent 返回最近留存的事件。
func (b *Bus) Recent(limit int) []Event {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return limitEvents(b.retainedEventsLocked(), limit)
}

// Trace 返回指定 trace 的最近事件。
func (b *Bus) Trace(traceID string, limit int) []Event {
	return b.Query(QueryFilter{
		TraceID: traceID,
		Limit:   limit,
	})
}

// Query 根据过滤条件检索最近留存的事件。
func (b *Bus) Query(filter QueryFilter) []Event {
	if b == nil {
		return nil
	}

	b.mu.RLock()
	events := b.retainedEventsLocked()
	b.mu.RUnlock()

	if len(events) == 0 {
		return nil
	}

	return filterEvents(events, filter)
}

// RecentTraces 返回最近 trace 的聚合摘要。
func (b *Bus) RecentTraces(filter TraceFilter) []TraceSummary {
	if b == nil {
		return nil
	}

	b.mu.RLock()
	events := b.retainedEventsLocked()
	b.mu.RUnlock()

	if len(events) == 0 {
		return nil
	}

	candidates := filterEvents(events, QueryFilter{
		SessionID:           filter.SessionID,
		AgentName:           filter.AgentName,
		ToolName:            filter.ToolName,
		EventType:           filter.EventType,
		TeamID:              filter.TeamID,
		ProfileResourceKind: filter.ProfileResourceKind,
	})
	if len(candidates) == 0 {
		return nil
	}

	selectedTraceIDs := make(map[string]bool)
	for _, event := range candidates {
		if event.TraceID == "" {
			continue
		}
		if filter.TraceIDPrefix != "" && !strings.HasPrefix(event.TraceID, filter.TraceIDPrefix) {
			continue
		}
		selectedTraceIDs[event.TraceID] = true
	}
	if len(selectedTraceIDs) == 0 {
		return nil
	}

	type groupedSummary struct {
		summary      TraceSummary
		agentSet     map[string]bool
		sessionSet   map[string]bool
		teamSet      map[string]bool
		mcpSet       map[string]bool
		transportSet map[string]bool
		toolSet      map[string]bool
		ticketSet    map[string]bool
	}

	grouped := make(map[string]*groupedSummary)
	order := make([]string, 0)
	for index := len(events) - 1; index >= 0; index-- {
		event := events[index]
		if event.TraceID == "" || !selectedTraceIDs[event.TraceID] {
			continue
		}

		item, ok := grouped[event.TraceID]
		if !ok {
			item = &groupedSummary{
				summary: TraceSummary{
					TraceID:    event.TraceID,
					EventTypes: make(map[string]int),
					Governance: GovernanceView{
						Policies:      make(map[string]int),
						Reasons:       make(map[string]int),
						PatchPolicies: make(map[string]int),
					},
					Execution: newExecutionView(),
					Provenance: ProvenanceView{
						ProfileResourceKinds: make(map[string]int),
					},
					Prompt: PromptView{
						Layers: make(map[string]int),
					},
					Recovery: RecoveryView{
						PromptPreflightByEventType:  make(map[string]int),
						PromptPreflightFailureCodes: make(map[string]int),
						SummaryFailureReasons:       make(map[string]int),
						SummaryFallbackReasons:      make(map[string]int),
					},
					StartedAt: event.Timestamp,
					EndedAt:   event.Timestamp,
				},
				agentSet:     make(map[string]bool),
				sessionSet:   make(map[string]bool),
				teamSet:      make(map[string]bool),
				mcpSet:       make(map[string]bool),
				transportSet: make(map[string]bool),
				toolSet:      make(map[string]bool),
				ticketSet:    make(map[string]bool),
			}
			grouped[event.TraceID] = item
			order = append(order, event.TraceID)
		}

		item.summary.EventCount++
		item.summary.EventTypes[event.Type]++
		if !event.Timestamp.IsZero() {
			if item.summary.StartedAt.IsZero() || event.Timestamp.Before(item.summary.StartedAt) {
				item.summary.StartedAt = event.Timestamp
			}
			if item.summary.EndedAt.IsZero() || event.Timestamp.After(item.summary.EndedAt) {
				item.summary.EndedAt = event.Timestamp
			}
		}
		if event.AgentName != "" {
			item.agentSet[event.AgentName] = true
		}
		if event.SessionID != "" {
			item.sessionSet[event.SessionID] = true
		}
		if teamID := eventTeamID(event); teamID != "" {
			item.teamSet[teamID] = true
		}
		if event.ToolName != "" {
			item.toolSet[event.ToolName] = true
		}
		applyGovernanceEvent(&item.summary.Governance, event)
		applyExecutionEvent(&item.summary.Execution, event)
		applyProvenanceEvent(&item.summary.Provenance, event)
		applyPromptEvent(&item.summary.Prompt, event)
		applyRecoveryEvent(&item.summary.Recovery, event)
		if mcpName, ok := event.Payload["mcp_name"].(string); ok && strings.TrimSpace(mcpName) != "" {
			item.mcpSet[strings.TrimSpace(mcpName)] = true
		}
		if transportType, ok := event.Payload["transport_type"].(string); ok && strings.TrimSpace(transportType) != "" {
			item.transportSet[strings.TrimSpace(transportType)] = true
		}
		if approval, ok := event.Payload["patch_approval"].(map[string]interface{}); ok {
			if ticketID, ok := approval["ticket_id"].(string); ok && strings.TrimSpace(ticketID) != "" {
				item.ticketSet[strings.TrimSpace(ticketID)] = true
			}
		}
	}

	if len(order) == 0 {
		return nil
	}
	if filter.Limit > 0 && len(order) > filter.Limit {
		order = order[:filter.Limit]
	}

	summaries := make([]TraceSummary, 0, len(order))
	for _, traceID := range order {
		item := grouped[traceID]
		if item == nil {
			continue
		}
		item.summary.Agents = sortedKeys(item.agentSet)
		item.summary.Sessions = sortedKeys(item.sessionSet)
		item.summary.TeamIDs = sortedKeys(item.teamSet)
		item.summary.TeamCount = len(item.summary.TeamIDs)
		item.summary.MCPNames = sortedKeys(item.mcpSet)
		item.summary.TransportTypes = sortedKeys(item.transportSet)
		item.summary.Tools = sortedKeys(item.toolSet)
		item.summary.PatchApprovalTickets = sortedKeys(item.ticketSet)
		summaries = append(summaries, item.summary)
	}

	return summaries
}

// TraceStats 返回最近事件/trace 的聚合统计。
func (b *Bus) TraceStats(filter TraceFilter) TraceStats {
	stats := TraceStats{
		EventTypes:     make(map[string]int),
		Agents:         make(map[string]int),
		Sessions:       make(map[string]int),
		TeamIDs:        make(map[string]int),
		MCPNames:       make(map[string]int),
		TransportTypes: make(map[string]int),
		Tools:          make(map[string]int),
		Governance: GovernanceView{
			Policies:      make(map[string]int),
			Reasons:       make(map[string]int),
			PatchPolicies: make(map[string]int),
		},
		Execution: newExecutionView(),
		Provenance: ProvenanceView{
			ProfileResourceKinds: make(map[string]int),
		},
		Prompt: PromptView{
			Layers: make(map[string]int),
		},
		Recovery: RecoveryView{
			PromptPreflightByEventType:  make(map[string]int),
			PromptPreflightFailureCodes: make(map[string]int),
			SummaryFailureReasons:       make(map[string]int),
			SummaryFallbackReasons:      make(map[string]int),
		},
		LatestTraceIDs: []string{},
	}
	if b == nil {
		return stats
	}

	traces := b.RecentTraces(filter)
	if len(traces) == 0 {
		return stats
	}

	stats.TraceCount = len(traces)
	stats.StartedAt = traces[0].StartedAt
	stats.EndedAt = traces[0].EndedAt

	for _, trace := range traces {
		stats.EventCount += trace.EventCount
		stats.LatestTraceIDs = append(stats.LatestTraceIDs, trace.TraceID)

		if stats.StartedAt.IsZero() || (!trace.StartedAt.IsZero() && trace.StartedAt.Before(stats.StartedAt)) {
			stats.StartedAt = trace.StartedAt
		}
		if stats.EndedAt.IsZero() || trace.EndedAt.After(stats.EndedAt) {
			stats.EndedAt = trace.EndedAt
		}

		for eventType, count := range trace.EventTypes {
			stats.EventTypes[eventType] += count
		}
		for _, agent := range trace.Agents {
			stats.Agents[agent]++
		}
		for _, session := range trace.Sessions {
			stats.Sessions[session]++
		}
		for _, teamID := range trace.TeamIDs {
			stats.TeamIDs[teamID]++
		}
		stats.TeamCount = len(stats.TeamIDs)
		for _, mcpName := range trace.MCPNames {
			stats.MCPNames[mcpName]++
		}
		for _, transportType := range trace.TransportTypes {
			stats.TransportTypes[transportType]++
		}
		for _, tool := range trace.Tools {
			stats.Tools[tool]++
		}
		stats.Governance.DeniedEvents += trace.Governance.DeniedEvents
		stats.Governance.ToolDenied += trace.Governance.ToolDenied
		stats.Governance.SubagentDenied += trace.Governance.SubagentDenied
		stats.Governance.PatchDecisions += trace.Governance.PatchDecisions
		stats.Governance.PatchBlocked += trace.Governance.PatchBlocked
		stats.Governance.PatchApproved += trace.Governance.PatchApproved
		stats.Governance.PatchApprovedOverride += trace.Governance.PatchApprovedOverride
		stats.Governance.PatchApprovalsWithTicket += trace.Governance.PatchApprovalsWithTicket
		for policy, count := range trace.Governance.Policies {
			stats.Governance.Policies[policy] += count
		}
		for reason, count := range trace.Governance.Reasons {
			stats.Governance.Reasons[reason] += count
		}
		for policy, count := range trace.Governance.PatchPolicies {
			stats.Governance.PatchPolicies[policy] += count
		}
		stats.Execution.ToolRequested += trace.Execution.ToolRequested
		stats.Execution.ToolCompleted += trace.Execution.ToolCompleted
		stats.Execution.ToolReduced += trace.Execution.ToolReduced
		stats.Execution.ArtifactRefs += trace.Execution.ArtifactRefs
		stats.Execution.SubagentBatches += trace.Execution.SubagentBatches
		stats.Execution.SubagentBatchDone += trace.Execution.SubagentBatchDone
		stats.Execution.SubagentStarted += trace.Execution.SubagentStarted
		stats.Execution.SubagentCompleted += trace.Execution.SubagentCompleted
		stats.Execution.PatchApplied += trace.Execution.PatchApplied
		for reducer, count := range trace.Execution.Reducers {
			stats.Execution.Reducers[reducer] += count
		}
		for role, count := range trace.Execution.SubagentRoles {
			stats.Execution.SubagentRoles[role] += count
		}
		for difficulty, count := range trace.Execution.SubagentDifficulties {
			stats.Execution.SubagentDifficulties[difficulty] += count
		}
		for source, count := range trace.Execution.SubagentRouteSources {
			stats.Execution.SubagentRouteSources[source] += count
		}
		for provider, count := range trace.Execution.SubagentRouteProviders {
			stats.Execution.SubagentRouteProviders[provider] += count
		}
		for model, count := range trace.Execution.SubagentRouteModels {
			stats.Execution.SubagentRouteModels[model] += count
		}
		for effort, count := range trace.Execution.SubagentRouteReasoningEfforts {
			stats.Execution.SubagentRouteReasoningEfforts[effort] += count
		}
		for warning, count := range trace.Execution.SubagentRouteWarnings {
			stats.Execution.SubagentRouteWarnings[warning] += count
		}
		stats.Execution.SubagentUsageTotalTokens += trace.Execution.SubagentUsageTotalTokens
		for difficulty, tokens := range trace.Execution.SubagentUsageByDifficulty {
			stats.Execution.SubagentUsageByDifficulty[difficulty] += tokens
		}
		for provider, tokens := range trace.Execution.SubagentUsageByProvider {
			stats.Execution.SubagentUsageByProvider[provider] += tokens
		}
		for model, tokens := range trace.Execution.SubagentUsageByModel {
			stats.Execution.SubagentUsageByModel[model] += tokens
		}
		for actor, count := range trace.Execution.AppliedBy {
			stats.Execution.AppliedBy[actor] += count
		}
		stats.Provenance.ProfileContextInjected += trace.Provenance.ProfileContextInjected
		stats.Provenance.RecallWithSourceRefs += trace.Provenance.RecallWithSourceRefs
		stats.Provenance.ProfileResourceRefs = mergeSortedStrings(stats.Provenance.ProfileResourceRefs, trace.Provenance.ProfileResourceRefs)
		for kind, count := range trace.Provenance.ProfileResourceKinds {
			stats.Provenance.ProfileResourceKinds[kind] += count
		}
		updateProvenanceDisplay(&stats.Provenance)
		stats.Prompt.LayoutsObserved += trace.Prompt.LayoutsObserved
		if trace.Prompt.InstructionChars > stats.Prompt.InstructionChars {
			stats.Prompt.InstructionChars = trace.Prompt.InstructionChars
		}
		if trace.Prompt.TotalChars > stats.Prompt.TotalChars {
			stats.Prompt.TotalChars = trace.Prompt.TotalChars
		}
		if trace.Prompt.InstructionTokens > stats.Prompt.InstructionTokens {
			stats.Prompt.InstructionTokens = trace.Prompt.InstructionTokens
		}
		if trace.Prompt.TotalTokens > stats.Prompt.TotalTokens {
			stats.Prompt.TotalTokens = trace.Prompt.TotalTokens
		}
		stats.Prompt.Sources = mergeSortedStrings(stats.Prompt.Sources, trace.Prompt.Sources)
		for layer, count := range trace.Prompt.Layers {
			stats.Prompt.Layers[layer] += count
		}
		updatePromptDisplay(&stats.Prompt)
		stats.Recovery.PromptPreflightEvents += trace.Recovery.PromptPreflightEvents
		stats.Recovery.ReplacementHistoryAvailable += trace.Recovery.ReplacementHistoryAvailable
		stats.Recovery.ReplacementHistoryApplied += trace.Recovery.ReplacementHistoryApplied
		stats.Recovery.SummaryFailureEvents += trace.Recovery.SummaryFailureEvents
		stats.Recovery.SummaryFallbacks += trace.Recovery.SummaryFallbacks
		for eventType, count := range trace.Recovery.PromptPreflightByEventType {
			stats.Recovery.PromptPreflightByEventType[eventType] += count
		}
		for code, count := range trace.Recovery.PromptPreflightFailureCodes {
			stats.Recovery.PromptPreflightFailureCodes[code] += count
		}
		for reason, count := range trace.Recovery.SummaryFailureReasons {
			stats.Recovery.SummaryFailureReasons[reason] += count
		}
		for reason, count := range trace.Recovery.SummaryFallbackReasons {
			stats.Recovery.SummaryFallbackReasons[reason] += count
		}
	}

	return stats
}

// GovernanceStats 返回最近 denied events 的专门治理统计。
func (b *Bus) GovernanceStats(filter TraceFilter) GovernanceStats {
	stats := GovernanceStats{
		Policies:      make(map[string]int),
		Reasons:       make(map[string]int),
		PatchPolicies: make(map[string]int),
		Agents:        make(map[string]int),
		Sessions:      make(map[string]int),
		TeamIDs:       make(map[string]int),
		Tools:         make(map[string]int),
		MCPNames:      make(map[string]int),
		Execution:     newExecutionView(),
		Provenance: ProvenanceView{
			ProfileResourceKinds: make(map[string]int),
		},
		LatestTraceIDs: []string{},
	}
	if b == nil {
		return stats
	}

	traces := b.RecentTraces(filter)
	if len(traces) == 0 {
		return stats
	}

	selectedTraceIDs := make(map[string]bool, len(traces))
	for _, trace := range traces {
		if trace.Governance.DeniedEvents == 0 && trace.Governance.PatchDecisions == 0 {
			continue
		}
		selectedTraceIDs[trace.TraceID] = true
		stats.TraceCount++
		stats.LatestTraceIDs = append(stats.LatestTraceIDs, trace.TraceID)
		if stats.StartedAt.IsZero() || (!trace.StartedAt.IsZero() && trace.StartedAt.Before(stats.StartedAt)) {
			stats.StartedAt = trace.StartedAt
		}
		if stats.EndedAt.IsZero() || trace.EndedAt.After(stats.EndedAt) {
			stats.EndedAt = trace.EndedAt
		}
	}
	if len(selectedTraceIDs) == 0 {
		return stats
	}

	b.mu.RLock()
	events := b.retainedEventsLocked()
	b.mu.RUnlock()

	seenAgentByTrace := make(map[string]map[string]bool)
	seenSessionByTrace := make(map[string]map[string]bool)
	seenTeamByTrace := make(map[string]map[string]bool)
	seenToolByTrace := make(map[string]map[string]bool)
	seenMCPByTrace := make(map[string]map[string]bool)

	for _, event := range events {
		if !selectedTraceIDs[event.TraceID] {
			continue
		}
		switch event.Type {
		case "tool.denied":
			stats.DeniedEvents++
			stats.ToolDenied++
		case "subagent.denied":
			stats.DeniedEvents++
			stats.SubagentDenied++
		case "patch.decision":
			stats.PatchDecisions++
			if decision, ok := stringPayloadValue(event.Payload, "patch_decision"); ok {
				switch decision {
				case "blocked":
					stats.PatchBlocked++
				case "approved":
					stats.PatchApproved++
				case "approved_override":
					stats.PatchApproved++
					stats.PatchApprovedOverride++
				}
			}
			if approval, ok := event.Payload["patch_approval"].(map[string]interface{}); ok {
				if ticketID, ok := approval["ticket_id"].(string); ok && strings.TrimSpace(ticketID) != "" {
					stats.PatchApprovalsWithTicket++
				}
			}
		}

		if policy, ok := stringPayloadValue(event.Payload, "policy"); ok {
			stats.Policies[policy]++
		}
		if reason, ok := stringPayloadValue(event.Payload, "reason"); ok {
			stats.Reasons[reason]++
		}
		if patchPolicy, ok := stringPayloadValue(event.Payload, "patch_decision_policy"); ok {
			stats.PatchPolicies[patchPolicy]++
		}
		if event.AgentName != "" {
			if markSeen(seenAgentByTrace, event.TraceID, event.AgentName) {
				stats.Agents[event.AgentName]++
			}
		}
		if event.SessionID != "" {
			if markSeen(seenSessionByTrace, event.TraceID, event.SessionID) {
				stats.Sessions[event.SessionID]++
			}
		}
		if teamID := eventTeamID(event); teamID != "" {
			if markSeen(seenTeamByTrace, event.TraceID, teamID) {
				stats.TeamIDs[teamID]++
			}
		}
		stats.TeamCount = len(stats.TeamIDs)
		if event.ToolName != "" {
			if markSeen(seenToolByTrace, event.TraceID, event.ToolName) {
				stats.Tools[event.ToolName]++
			}
		}
		if mcpName, ok := stringPayloadValue(event.Payload, "mcp_name"); ok {
			if markSeen(seenMCPByTrace, event.TraceID, mcpName) {
				stats.MCPNames[mcpName]++
			}
		}
		applyExecutionEvent(&stats.Execution, event)
		applyProvenanceEvent(&stats.Provenance, event)
	}

	return stats
}

func limitEvents(events []Event, limit int) []Event {
	if limit <= 0 || len(events) <= limit {
		return events
	}
	return append([]Event(nil), events[len(events)-limit:]...)
}

func filterEvents(events []Event, filter QueryFilter) []Event {
	matches := make([]Event, 0, len(events))
	for _, event := range events {
		if filter.TraceID != "" && event.TraceID != filter.TraceID {
			continue
		}
		if filter.SessionID != "" && event.SessionID != filter.SessionID {
			continue
		}
		if filter.AgentName != "" && event.AgentName != filter.AgentName {
			continue
		}
		if filter.ToolName != "" && event.ToolName != filter.ToolName {
			continue
		}
		if filter.TeamID != "" && eventTeamID(event) != filter.TeamID {
			continue
		}
		if filter.ProfileResourceKind != "" && !eventHasProfileResourceKind(event, filter.ProfileResourceKind) {
			continue
		}
		if filter.EventType != "" && !strings.HasPrefix(event.Type, filter.EventType) {
			continue
		}
		matches = append(matches, event)
	}

	return limitEvents(matches, filter.Limit)
}

func sortedKeys(values map[string]bool) []string {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func applyGovernanceEvent(summary *GovernanceView, event Event) {
	if summary == nil {
		return
	}
	if summary.Policies == nil {
		summary.Policies = make(map[string]int)
	}
	if summary.Reasons == nil {
		summary.Reasons = make(map[string]int)
	}
	if summary.PatchPolicies == nil {
		summary.PatchPolicies = make(map[string]int)
	}
	switch event.Type {
	case "tool.denied", "subagent.denied":
		summary.DeniedEvents++
		if event.Type == "tool.denied" {
			summary.ToolDenied++
		}
		if event.Type == "subagent.denied" {
			summary.SubagentDenied++
		}
		if policy, ok := event.Payload["policy"].(string); ok && strings.TrimSpace(policy) != "" {
			summary.Policies[strings.TrimSpace(policy)]++
		}
		if reason, ok := event.Payload["reason"].(string); ok && strings.TrimSpace(reason) != "" {
			summary.Reasons[strings.TrimSpace(reason)]++
		}
	case "patch.decision":
		summary.PatchDecisions++
		if policy, ok := event.Payload["patch_decision_policy"].(string); ok && strings.TrimSpace(policy) != "" {
			summary.PatchPolicies[strings.TrimSpace(policy)]++
		}
		if decision, ok := event.Payload["patch_decision"].(string); ok {
			switch strings.TrimSpace(decision) {
			case "blocked":
				summary.PatchBlocked++
			case "approved":
				summary.PatchApproved++
			case "approved_override":
				summary.PatchApproved++
				summary.PatchApprovedOverride++
			}
		}
		if approval, ok := event.Payload["patch_approval"].(map[string]interface{}); ok {
			if ticketID, ok := approval["ticket_id"].(string); ok && strings.TrimSpace(ticketID) != "" {
				summary.PatchApprovalsWithTicket++
			}
		}
	}
}

func applyExecutionEvent(summary *ExecutionView, event Event) {
	if summary == nil {
		return
	}
	if summary.Reducers == nil {
		summary.Reducers = make(map[string]int)
	}
	if summary.SubagentRoles == nil {
		summary.SubagentRoles = make(map[string]int)
	}
	if summary.SubagentDifficulties == nil {
		summary.SubagentDifficulties = make(map[string]int)
	}
	if summary.SubagentRouteSources == nil {
		summary.SubagentRouteSources = make(map[string]int)
	}
	if summary.SubagentRouteProviders == nil {
		summary.SubagentRouteProviders = make(map[string]int)
	}
	if summary.SubagentRouteModels == nil {
		summary.SubagentRouteModels = make(map[string]int)
	}
	if summary.SubagentRouteReasoningEfforts == nil {
		summary.SubagentRouteReasoningEfforts = make(map[string]int)
	}
	if summary.SubagentRouteWarnings == nil {
		summary.SubagentRouteWarnings = make(map[string]int)
	}
	if summary.SubagentUsageByDifficulty == nil {
		summary.SubagentUsageByDifficulty = make(map[string]int)
	}
	if summary.SubagentUsageByProvider == nil {
		summary.SubagentUsageByProvider = make(map[string]int)
	}
	if summary.SubagentUsageByModel == nil {
		summary.SubagentUsageByModel = make(map[string]int)
	}
	if summary.AppliedBy == nil {
		summary.AppliedBy = make(map[string]int)
	}

	switch event.Type {
	case "tool.requested":
		summary.ToolRequested++
	case "tool.completed":
		summary.ToolCompleted++
	case "tool.reduced":
		summary.ToolReduced++
		if reducer, ok := stringPayloadValue(event.Payload, "reducer"); ok {
			summary.Reducers[reducer]++
		}
		summary.ArtifactRefs += intPayloadValue(event.Payload, "artifact_ref_count")
	case "subagent.batch.started":
		summary.SubagentBatches++
	case "subagent.batch.completed":
		summary.SubagentBatchDone++
	case "subagent.started":
		summary.SubagentStarted++
		if role, ok := stringPayloadValue(event.Payload, "role"); ok {
			summary.SubagentRoles[role]++
		}
		applySubagentRouteExecutionEvent(summary, event)
	case "subagent.completed":
		summary.SubagentCompleted++
		applySubagentRouteUsageEvent(summary, event)
	case "patch.applied":
		summary.PatchApplied++
		summary.ArtifactRefs += intPayloadValue(event.Payload, "artifact_ref_count")
		for _, actor := range stringSlicePayloadValue(event.Payload, "applied_by") {
			summary.AppliedBy[actor]++
		}
	}
}

func applySubagentRouteExecutionEvent(summary *ExecutionView, event Event) {
	if summary == nil {
		return
	}
	if difficulty, ok := stringPayloadValue(event.Payload, "difficulty"); ok {
		summary.SubagentDifficulties[difficulty]++
	}
	if source, ok := stringPayloadValue(event.Payload, "route_source"); ok {
		summary.SubagentRouteSources[source]++
	}
	if provider, ok := stringPayloadValue(event.Payload, "route_provider"); ok {
		summary.SubagentRouteProviders[provider]++
	}
	if model, ok := stringPayloadValue(event.Payload, "route_model"); ok {
		summary.SubagentRouteModels[model]++
	}
	if effort, ok := stringPayloadValue(event.Payload, "route_reasoning_effort"); ok {
		summary.SubagentRouteReasoningEfforts[effort]++
	}
	for _, warning := range stringSlicePayloadValue(event.Payload, "route_warnings") {
		summary.SubagentRouteWarnings[warning]++
	}
}

func applySubagentRouteUsageEvent(summary *ExecutionView, event Event) {
	if summary == nil {
		return
	}
	usage := intPayloadValue(event.Payload, "usage_total_tokens")
	if usage <= 0 {
		return
	}
	summary.SubagentUsageTotalTokens += usage
	if difficulty, ok := stringPayloadValue(event.Payload, "difficulty"); ok {
		summary.SubagentUsageByDifficulty[difficulty] += usage
	}
	if provider, ok := stringPayloadValue(event.Payload, "route_provider"); ok {
		summary.SubagentUsageByProvider[provider] += usage
	}
	if model, ok := stringPayloadValue(event.Payload, "route_model"); ok {
		summary.SubagentUsageByModel[model] += usage
	}
}

func applyProvenanceEvent(summary *ProvenanceView, event Event) {
	if summary == nil {
		return
	}
	if summary.ProfileResourceKinds == nil {
		summary.ProfileResourceKinds = make(map[string]int)
	}

	refs := eventSourceRefs(event.Payload)
	switch event.Type {
	case "context.profile.injected":
		summary.ProfileContextInjected++
	case "recall.performed":
		if len(refs) > 0 {
			summary.RecallWithSourceRefs++
		}
	}

	if len(refs) == 0 {
		return
	}
	summary.ProfileResourceRefs = mergeSortedStrings(summary.ProfileResourceRefs, refs)
	for _, ref := range refs {
		if kind := profileResourceKind(ref); kind != "" {
			summary.ProfileResourceKinds[kind]++
		}
	}
	updateProvenanceDisplay(summary)
}

// ApplyProvenanceEventForAPI exposes provenance aggregation for API-side event list summaries.
func ApplyProvenanceEventForAPI(summary *ProvenanceView, event Event) {
	applyProvenanceEvent(summary, event)
}

func applyPromptEvent(summary *PromptView, event Event) {
	if summary == nil {
		return
	}
	if summary.Layers == nil {
		summary.Layers = make(map[string]int)
	}

	layers := stringSlicePayloadValue(event.Payload, "prompt_layers")
	sources := stringSlicePayloadValue(event.Payload, "prompt_sources")
	instructionChars := intPayloadValue(event.Payload, "prompt_layout_length")
	totalChars := intPayloadValue(event.Payload, "total_message_chars")
	instructionTokens := intPayloadValue(event.Payload, "instruction_tokens")
	totalTokens := intPayloadValue(event.Payload, "total_tokens")
	_, hasSummary := stringPayloadValue(event.Payload, "prompt_layout_summary")
	_, hasLayout := stringPayloadValue(event.Payload, "prompt_layout")
	if instructionChars <= 0 && totalChars <= 0 && instructionTokens <= 0 && totalTokens <= 0 && len(layers) == 0 && len(sources) == 0 && !hasSummary && !hasLayout {
		return
	}

	summary.LayoutsObserved++
	if instructionChars > 0 {
		summary.InstructionChars = instructionChars
	}
	if totalChars > 0 {
		summary.TotalChars = totalChars
	}
	if instructionTokens > 0 {
		summary.InstructionTokens = instructionTokens
	}
	if totalTokens > 0 {
		summary.TotalTokens = totalTokens
	}
	for _, layer := range layers {
		summary.Layers[layer]++
	}
	summary.Sources = mergeSortedStrings(summary.Sources, sources)
	updatePromptDisplay(summary)
}

// ApplyPromptEventForAPI exposes prompt aggregation for API-side event list summaries.
func ApplyPromptEventForAPI(summary *PromptView, event Event) {
	applyPromptEvent(summary, event)
}

func applyRecoveryEvent(summary *RecoveryView, event Event) {
	if summary == nil {
		return
	}
	if summary.PromptPreflightByEventType == nil {
		summary.PromptPreflightByEventType = make(map[string]int)
	}
	if summary.PromptPreflightFailureCodes == nil {
		summary.PromptPreflightFailureCodes = make(map[string]int)
	}
	if summary.SummaryFailureReasons == nil {
		summary.SummaryFailureReasons = make(map[string]int)
	}
	if summary.SummaryFallbackReasons == nil {
		summary.SummaryFallbackReasons = make(map[string]int)
	}

	if isPromptPreflightPayload(event.Payload, "") {
		summary.PromptPreflightEvents++
		summary.PromptPreflightByEventType[event.Type]++
		if code, ok := stringPayloadValue(event.Payload, "failure_reason_code"); ok {
			summary.PromptPreflightFailureCodes[code]++
		}
		if boolPayloadValue(event.Payload, "replacement_history_available") {
			summary.ReplacementHistoryAvailable++
		}
		if boolPayloadValue(event.Payload, "replacement_history_applied") {
			summary.ReplacementHistoryApplied++
		}
	}
	if isPromptPreflightPayload(event.Payload, "replan_") {
		summary.PromptPreflightEvents++
		summary.PromptPreflightByEventType[event.Type+"/replan"]++
		if code, ok := stringPayloadValue(event.Payload, "replan_failure_reason_code"); ok {
			summary.PromptPreflightFailureCodes[code]++
		}
		if boolPayloadValue(event.Payload, "replan_replacement_history_available") {
			summary.ReplacementHistoryAvailable++
		}
		if boolPayloadValue(event.Payload, "replan_replacement_history_applied") {
			summary.ReplacementHistoryApplied++
		}
	}

	if event.Type == "team.summary.failed" {
		summary.SummaryFailureEvents++
		if reason, ok := stringPayloadValue(event.Payload, "fallback_reason"); ok {
			summary.SummaryFailureReasons[reason]++
		}
	}
	if source, ok := stringPayloadValue(event.Payload, "summary_source"); ok &&
		(event.Type == "team.summary" || event.Type == "team.summary.generated") &&
		strings.EqualFold(source, "fallback") {
		summary.SummaryFallbacks++
		if reason, ok := stringPayloadValue(event.Payload, "fallback_reason"); ok {
			summary.SummaryFallbackReasons[reason]++
		}
	}
}

// ApplyRecoveryEventForAPI exposes recovery aggregation for API-side event list summaries.
func ApplyRecoveryEventForAPI(summary *RecoveryView, event Event) {
	applyRecoveryEvent(summary, event)
}

func stringPayloadValue(payload map[string]interface{}, key string) (string, bool) {
	if len(payload) == 0 {
		return "", false
	}
	value, ok := payload[key].(string)
	if !ok {
		return "", false
	}
	value = strings.TrimSpace(value)
	return value, value != ""
}

func boolPayloadValue(payload map[string]interface{}, key string) bool {
	if len(payload) == 0 {
		return false
	}
	value, ok := payload[key].(bool)
	return ok && value
}

func intPayloadValue(payload map[string]interface{}, key string) int {
	if len(payload) == 0 {
		return 0
	}
	switch value := payload[key].(type) {
	case int:
		return value
	case int32:
		return int(value)
	case int64:
		return int(value)
	case float32:
		return int(value)
	case float64:
		return int(value)
	default:
		return 0
	}
}

func isPromptPreflightPayload(payload map[string]interface{}, prefix string) bool {
	value, ok := stringPayloadValue(payload, prefix+"error_type")
	return ok && strings.EqualFold(value, "prompt_preflight")
}

func stringSlicePayloadValue(payload map[string]interface{}, key string) []string {
	if len(payload) == 0 {
		return nil
	}
	switch value := payload[key].(type) {
	case []string:
		return append([]string(nil), value...)
	case []interface{}:
		out := make([]string, 0, len(value))
		for _, item := range value {
			text, ok := item.(string)
			if !ok {
				continue
			}
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			out = append(out, text)
		}
		return out
	default:
		return nil
	}
}

func markSeen(sets map[string]map[string]bool, traceID, value string) bool {
	if traceID == "" || value == "" {
		return false
	}
	if sets[traceID] == nil {
		sets[traceID] = make(map[string]bool)
	}
	if sets[traceID][value] {
		return false
	}
	sets[traceID][value] = true
	return true
}

func eventSourceRefs(payload map[string]interface{}) []string {
	if len(payload) == 0 {
		return nil
	}
	for _, key := range []string{"source_refs", "profile_source_refs"} {
		value, ok := payload[key]
		if !ok {
			continue
		}
		switch typed := value.(type) {
		case []string:
			return mergeSortedStrings(nil, typed)
		case []interface{}:
			out := make([]string, 0, len(typed))
			for _, item := range typed {
				if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
					out = append(out, strings.TrimSpace(text))
				}
			}
			return mergeSortedStrings(nil, out)
		}
	}
	return nil
}

func profileResourceKind(ref string) string {
	switch {
	case strings.HasPrefix(ref, "profile-resource:memory:"):
		return "memory"
	case strings.HasPrefix(ref, "profile-resource:notes:"):
		return "notes"
	default:
		return ""
	}
}

func mergeSortedStrings(base []string, extra []string) []string {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(base)+len(extra))
	result := make([]string, 0, len(base)+len(extra))
	for _, value := range append(append([]string(nil), base...), extra...) {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func eventHasProfileResourceKind(event Event, kind string) bool {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		return true
	}
	for _, ref := range eventSourceRefs(event.Payload) {
		switch {
		case kind == "memory" && strings.HasPrefix(ref, "profile-resource:memory:"):
			return true
		case kind == "notes" && strings.HasPrefix(ref, "profile-resource:notes:"):
			return true
		}
	}
	return false
}

func updateProvenanceDisplay(summary *ProvenanceView) {
	if summary == nil {
		return
	}
	summary.ProfileResourceCount = len(summary.ProfileResourceRefs)
	memoryCount, notesCount, labels := profileResourceDisplay(summary.ProfileResourceRefs)
	summary.ProfileMemoryCount = memoryCount
	summary.ProfileNotesCount = notesCount
	summary.ProfileResourceLabels = labels
}

func updatePromptDisplay(summary *PromptView) {
	if summary == nil {
		return
	}
	summary.SourceCount = len(summary.Sources)
}

func profileResourceDisplay(refs []string) (int, int, []string) {
	if len(refs) == 0 {
		return 0, 0, nil
	}
	labels := make([]string, 0, len(refs))
	memoryCount := 0
	notesCount := 0
	for _, ref := range refs {
		kind, label := profileResourceLabel(ref)
		switch kind {
		case "memory":
			memoryCount++
		case "notes":
			notesCount++
		}
		if label != "" {
			labels = append(labels, label)
		}
	}
	return memoryCount, notesCount, mergeSortedStrings(nil, labels)
}

func profileResourceLabel(ref string) (string, string) {
	switch {
	case strings.HasPrefix(ref, "profile-resource:memory:"):
		return "memory", "memory:" + shortProfileResourceName(strings.TrimPrefix(ref, "profile-resource:memory:"))
	case strings.HasPrefix(ref, "profile-resource:notes:"):
		return "notes", "notes:" + shortProfileResourceName(strings.TrimPrefix(ref, "profile-resource:notes:"))
	default:
		return "", ""
	}
}

func shortProfileResourceName(value string) string {
	value = strings.TrimSpace(strings.ReplaceAll(value, "\\", "/"))
	if value == "" {
		return ""
	}
	if index := strings.LastIndex(value, "/"); index >= 0 && index+1 < len(value) {
		return value[index+1:]
	}
	return value
}

func cloneEvent(event Event) Event {
	return CloneEvent(event)
}

// CloneEvent returns an owned copy of an event and its JSON-like payload.
func CloneEvent(event Event) Event {
	cloned := event
	if len(event.Payload) > 0 {
		cloned.Payload = make(map[string]interface{}, len(event.Payload))
		for key, value := range event.Payload {
			cloned.Payload[key] = clonePayloadValue(value, 0)
		}
	}
	return cloned
}

func eventTeamID(event Event) string {
	if value, ok := stringPayloadValue(event.Payload, "team_id"); ok {
		return value
	}
	if value, ok := stringPayloadValue(event.Payload, "teamID"); ok {
		return value
	}
	return ""
}
