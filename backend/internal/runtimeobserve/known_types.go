package runtimeobserve

import "strings"

// knownEventTypes 是"产品内已知 runtime 事件类型"的封闭目录。
//
// 语义（docs/plan/ui-event-bridge-drop-hardening.md §6.3 落点 B）：
//   - 命中目录且不在 v1 白名单（projector.go:33 eventAllowlist）→ 计入
//     runtime.filtered_by_type：事件类型有明确产品语义，只因白名单裁剪而丢失；
//   - 未命中目录 → 计入 runtime.unknown_events_dropped，保持异常语义。
//
// 目录是封闭集合，因此 filtered_by_type 的键数天然有上界（即 top-N 语义），
// 快照侧不再二次截断：sum(filtered_by_type) 即"已知被过滤"的总数。
//
// 目录来源（逐条核对代码，禁止凭猜测扩充）：
//  1. 本包 v1 白名单常量（model.go:33-54）。白名单收窄时它们仍按"已知"计数；
//  2. runtime chat 会话事件常量（internal/chat/events.go:5-40）；
//  3. EventBus→SSE 映射表中比来源 1/2 多出的条目
//     （cmd/aicli/commands/web_schema.go:73-111）：
//     llm.request.started（:78）、llm.request.finished（:85）与来源 1 重复，
//     aicli.chat.dynamic_status（web_schema.go:39/:107）、
//     aicli.chat.user_submitted（web_schema.go:55/:108）、
//     aicli.chat.model_selection_changed（web_schema.go:47/:109）、
//     cache_request_finished（internal/cacheanalytics/collector.go:27 → web_schema.go:110）；
//  4. 总线上的真实别名（无具名常量，但有生产 emit 或等价分支证据）：
//     tool.completed（internal/agent/loop.go:2136 等；cmd/aicli/commands/agent_stdio_bridge.go:224
//     与 tool_finished 等价）、tool.requested（internal/agent/loop.go emitRuntimeEvent）、
//     tool.reduced（internal/events/bus.go:1088 统计；agent emitRuntimeEvent）、
//     tool.denied（internal/agent/loop.go:2828）、
//     tool.malformed_arguments.guardrail_hit / tool.malformed_arguments.recovered
//     （internal/agent/loop.go:1285/:1354）、
//     assistant.delta（internal/chat/events.go:8 的点分隔等价形；
//     cmd/aicli/commands/agent_stdio_bridge.go:245 与 encoder.go:2466 均按等价分支处理）。
//  5. 宿主侧持久化事件（internal/chat/actor.go 的中途落库上报）：
//     session.checkpoint_persist_error（actor.go publishSessionCheckpointFailure）。
//  6. live-only 总线类型（不落盘、只走实时旁路，但有真实消费者）：
//     tool.progress（internal/toolprotocol/progress.go:25 EventTypeProgress）、
//     subagent.progress（internal/supervision/subagent_progress.go:21
//     EventTypeSubagentProgress）、subagent.batch.progress
//     （internal/agent/subagent_batch_coordinator.go，M1 的写回失败/降级事件；由
//     internal/events/contract.go 登记为 live-only）。它们不在来源 1-5 的任何
//     清单里，但都是产品事件；复用本目录做交付通道分类时（批次 20 / P0-2）必须
//     先补进来，否则「已知但被通道白名单裁掉」会被误记成「完全未知」，三分法失效。
//  7. 交付契约注册表登记的 chat 侧产品事件（internal/events/contract.go，Batch 2）：
//     context.profile.injected（internal/contextmgr/manager.go:579）、
//     recall.performed（internal/contextmgr/manager.go:735）、
//     agent.reclaimed（internal/agentcontrol/reclaim_events.go:17）、
//     subagent.batch.started（internal/agent/subagent_batch_coordinator.go:1044、
//     internal/agent/loop.go:2567）、subagent.batch.completed
//     （internal/agent/subagent_batch_coordinator.go:1771、loop.go:2604）、
//     subagent.started（internal/agent/scheduler.go:417）、subagent.completed
//     （internal/agent/scheduler.go:454/:507）、subagent.task.started /
//     subagent.task.completed（internal/agent/subagent_batch_coordinator.go，
//     登记为 tail-only）。这些类型此前只出现在交付侧白名单里、不在本目录内，
//     导致「已知但被通道裁掉」与「完全未知」三分法对它们失效（由
//     internal/events/contract_test.go 的注册表 ↔ 目录双向一致门禁暴露）。
//  8. 主 Agent 动态 route 治理事件与在途健康门禁信号（internal/events/
//     main_agent_routing.go 的常量；方案 main-agent-dynamic-provider-model-switching-
//     plan-20260921.md §6.2）：main_agent.route_applied / _prediction_invalid /
//     _prediction_unresolvable / _disabled_for_turn / _cost_guard_tripped /
//     _cleared（发射点 internal/agent/loop.go 的 emitRuntimeEvent），以及
//     llm.provider.health_opened（loop.go:2186）、llm.prompt_cache.breaker_tripped
//     （loop.go:2202）。后两者此前是**裸字面量 + 未登记**：事件在总线上真实存在，
//     却不在任何清单里，导致三分法把它们当成「完全未知」——这正是「在途特性唯一
//     对外信号完全不可见」的成因，故在此显式收编。
//  9. 子代理路由审计与批次失败态终态，以及 SA-G2 扫描门禁收编的历史裸字面量
//     （方案 task-difficulty-routing-audit-hardening-plan-20260921.md §6.1）：
//     subagent.route.resolved 与 4 个批次失败态终态（常量定义在
//     internal/events/subagent_audit_events.go，发射点 internal/agent/
//     subagent_route_audit.go 与 subagent_batch_coordinator.go），以及 20 个由
//     internal/agent 以 emitRuntimeEvent("<literal>") 真实发射、此前既不在交付
//     注册表也不在本目录的类型。后者在注册表里登记为 0 通道（= 书面表态「当前
//     无 chat 侧交付通道」，不改变任何投递行为），否则三分法无法把「已知但无
//     通道」与「完全未知」区分开。收编范围由 internal/events/contract_test.go
//     的扫描门禁锁定：新增未登记的裸字面量发射点即测试失败。
//  10. 会话级路由管理事件（internal/events/session_routing_events.go）。
//  11. 托管 turn 生命周期里程碑（internal/events/turn_events.go；方案 §6.8 / 审计
//     缺口 G3）：turn.suspended / turn.resumed。发射点分别是 internal/agent/loop.go
//     的 parkBackgroundTurn（durable 首次挂起）与 internal/supervision 的
//     ResumeDispatcher.Announce（宿主投递 resume 成功后转发到事件总线）。
//
// 匹配规则与 Projector 保持一致：TrimSpace 后精确匹配；仅大小写不同按未知处理，
// 以保留异常语义（见 normalizeEventType）。
var knownEventTypes = buildKnownEventTypes()

func buildKnownEventTypes() map[string]bool {
	out := make(map[string]bool, 64)
	add := func(types ...string) {
		for _, eventType := range types {
			out[eventType] = true
		}
	}

	// 来源 1：v1 白名单常量（model.go:33-54）。
	add(
		EventRuntimeStarted,
		EventRuntimeReady,
		EventRuntimeShutdown,
		EventSessionStarted,
		EventSessionState,
		EventSessionFinished,
		EventAgentTurnStarted,
		EventAgentTurnDone,
		EventLLMRequestStart,
		EventLLMRequestDone,
		EventLLMAttemptStart,
		EventLLMAttemptDone,
		EventLLMRetry,
		EventLLMStreamSummary,
		EventUsageUpdated,
		EventToolStarted,
		EventToolFinished,
		EventToolFailed,
		EventToolProgress,
		EventSkillInvoked,
		EventRendererChanged,
		EventObservationGap,
		EventResyncRequired,
		EventLSPRequestFinished,
		EventLSPServerState,
		EventLSPDiagnosticsUpdated,
	)

	// 来源 2：internal/chat/events.go 的会话事件常量（行号见注释）。
	add(
		"session_start",             // events.go:5
		"session_end",               // :6
		"session_interrupted",       // :7
		"assistant_delta",           // :8
		"assistant_reasoning",       // :9
		"assistant.reasoning",       // :13（canonical 别名）
		"assistant.image_progress",  // :14
		"assistant_stream_reset",    // events.EventAssistantStreamReset（重试 attempt 边界）
		"assistant_message",         // :15
		"llm_request_started",       // :16
		"llm_request_finished",      // :17
		"tool_started",              // :18
		"tool_finished",             // :19
		"tool_receipt_recorded",     // :20
		"tool_receipt_replayed",     // :21
		"approval_requested",        // :22
		"approval_resolved",         // :23
		"question_asked",            // :24
		"question_answered",         // :25
		"checkpoint_created",        // :26
		"plan_mode_changed",         // :30（计划模式状态变更；宿主接线在 plan 方案里推进）
		"plan_archive_failed",       // :33
		"plan_review_available",     // :38（run 结束时的复核入口兜底信号）
		"plan_review_requested",     // :42
		"session_compact_started",   // :27
		"session_compact_completed", // :28
		"session_compact_skipped",   // :29
		"session_compact_failed",    // :30
		"context_reconciled",        // :31
		"rewind_started",            // :32
		"rewind_finished",           // :33
		"backtrack_started",         // :34
		"backtrack_finished",        // :35
		"job_started",               // :36
		"job_output",                // :37
		"job_cancelled",             // :38
		"job_finished",              // :39
		// 交互会话事件（2026-10-11）。
		"job_terminal_opened",
		"job_terminal_closed",
		"job_terminal_resized",
		"job_interactive_not_recoverable",
		// P3 控制面 / 队列终态：handler.go 的 job 事件映射默认分支产出
		// job_<type>，这些名字不进目录就会被计成 unknown_events_dropped。
		"job_paused",       // paused
		"job_resumed",      // resumed
		"job_requeued",     // requeued
		"job_abandoned",    // abandoned
		"job_expired",      // expired
		"job_interrupted",  // interrupted
		"job_adopted",      // adopted
		"mailbox_received", // :40
	)

	// 来源 3：web_schema.go 映射表中额外的总线事件名。
	add(
		"aicli.chat.dynamic_status",          // web_schema.go:39 / :107
		"aicli.chat.user_submitted",          // web_schema.go:55 / :108
		"aicli.chat.model_selection_changed", // web_schema.go:47 / :109
		"cache_request_finished",             // cacheanalytics/collector.go:27 → web_schema.go:110
	)

	// 来源 4：总线真实别名（见文件头说明）。
	add(
		"tool.completed",                         // internal/agent/loop.go:2136 等；agent_stdio_bridge.go:224 ≡ tool_finished
		"tool.requested",                         // internal/agent/loop.go emitRuntimeEvent
		"tool.reduced",                           // internal/events/bus.go:1088；agent emitRuntimeEvent
		"tool.denied",                            // internal/agent/loop.go:2828
		"tool.surface_mismatch",                  // internal/agent/loop.go：surface-mismatch 熔断升级诊断
		"tool.malformed_arguments.guardrail_hit", // internal/agent/loop.go:1285
		"tool.malformed_arguments.recovered",     // internal/agent/loop.go:1354
		"assistant.delta",                        // assistant_delta 的点分隔等价形（总线上两种都在用）
	)

	// 来源 5：宿主侧持久化事件（见文件头说明）。
	add(
		"session.checkpoint_persist_error", // internal/chat/actor.go publishSessionCheckpointFailure
	)

	// 来源 6：live-only 总线类型（见文件头说明）。这两类不落盘，只经
	// sessionLiveOnlyRuntimeEventTypes 走实时旁路，刷新即丢；它们是产品事件，
	// 但此前不在任何清单里。
	add(
		"tool.progress",           // toolprotocol/progress.go:25：工具中途进度
		"subagent.progress",       // supervision/subagent_progress.go:21：子代理进度（父流镜像）
		"subagent.batch.progress", // agent/subagent_batch_coordinator.go：批次进度写回失败/降级（events/contract.go 登记为 live-only）
		"schedule.changed",        // internal/schedule/service.go emitChanged：自动化任务变更失效信号（events/contract.go 登记为 live-only；无载荷）
	)

	// 来源 7：交付契约注册表登记的 chat 侧产品事件（见文件头说明）。它们经 A 通道
	// 落盘或经 D 通道尾巴补发，但此前不在本目录内。
	add(
		"context.profile.injected", // contextmgr/manager.go:579
		"recall.performed",         // contextmgr/manager.go:735
		"agent.reclaimed",          // agentcontrol/reclaim_events.go:17
		"subagent.batch.started",   // agent/subagent_batch_coordinator.go:1044
		"subagent.batch.completed", // agent/subagent_batch_coordinator.go:1771
		"subagent.batch.parked",    // agent/subagent_batch_coordinator.go（child logical turn parked）
		"subagent.started",         // agent/scheduler.go:417
		"subagent.completed",       // agent/scheduler.go:454
		"subagent.task.started",    // agent/subagent_batch_coordinator.go:1184（events/contract.go 登记为 tail-only）
		"subagent.task.completed",  // agent/subagent_batch_coordinator.go:1399（events/contract.go 登记为 tail-only）
		"subagent.task.parked",     // agent/scheduler.go（child logical turn parked）
	)

	// 来源 8：主 Agent 动态 route 治理事件 + 在途健康门禁信号（见文件头说明）。
	// 常量定义在 internal/events/main_agent_routing.go；此处按同一份字面量收编，
	// 由 internal/events/contract_test.go 的三方一致门禁断言「常量 ↔ 注册表 ↔ 目录」
	// 不会漂移。
	add(
		"main_agent.route_applied",                 // events.EventMainAgentRouteApplied
		"main_agent.route_prediction_invalid",      // events.EventMainAgentRoutePredictionInvalid
		"main_agent.route_prediction_unresolvable", // events.EventMainAgentRoutePredictionUnresolvable
		"main_agent.route_disabled_for_turn",       // events.EventMainAgentRouteDisabledForTurn
		"main_agent.route_cost_guard_tripped",      // events.EventMainAgentRouteCostGuardTripped
		"main_agent.route_cleared",                 // events.EventMainAgentRouteCleared
		"llm.provider.health_opened",               // events.EventLLMProviderHealthOpened（agent/loop.go:2186）
		"llm.prompt_cache.breaker_tripped",         // events.EventLLMPromptCacheBreakerTripped（agent/loop.go:2202）
	)

	// 来源 9：子代理路由审计、attempt 成对生命周期与批次失败态终态，以及扫描门禁
	// 收编的历史裸字面量（见文件头说明）。具名常量定义在
	// internal/events/subagent_audit_events.go；其余类型是 internal/agent 里以裸
	// 字面量发射、经 SA-G2 门禁强制登记的类型。
	add(
		"subagent.route.resolved",                    // events.EventSubagentRouteResolved（agent/subagent_route_audit.go）
		"subagent.batch.failed",                      // events.EventSubagentBatchFailed（agent/subagent_batch_coordinator.go）
		"subagent.batch.canceled",                    // events.EventSubagentBatchCanceled
		"subagent.batch.timed_out",                   // events.EventSubagentBatchTimedOut
		"subagent.batch.orphaned",                    // events.EventSubagentBatchOrphaned
		"subagent.suspension.unavailable",            // events.EventSubagentSuspensionUnavailable（agent/suspension_gate.go，I9 降级告警）
		"subagent.attempt.started",                   // events.EventSubagentAttemptStarted（agent/subagent_retry.go，§6.1-4）
		"subagent.attempt.finished",                  // events.EventSubagentAttemptFinished（agent/subagent_retry.go，§6.1-4）
		"completion.requirement_recovery",            // agent/loop.go
		"context.preflight.started",                  // agent/loop.go
		"context.preflight.compacted",                // agent/loop.go
		"context.preflight.failed",                   // agent/loop.go
		"context.tool_schema.compacted",              // agent/loop.go
		"context.tool_schema.frozen",                 // agent/loop.go
		"context.usage_over_budget",                  // agent/loop.go
		"hooks.stop_blocked",                         // agent/loop.go
		"hooks.status",                               // agent/agent.go
		"hooks.async_completed",                      // agent/agent.go
		"llm.max_output_tokens.escalated",            // agent/loop.go
		"llm.prompt_cache.backoff_applied",           // agent/loop.go
		"llm.reasoning_only.guardrail_hit",           // agent/loop.go
		"llm.reasoning_only.recovered",               // agent/loop.go
		"llm.retry.aggregated",                       // agent/loop.go
		"patch.applied",                              // agent/scheduler.go
		"patch.decision",                             // agent/orchestrator.go
		"subagent.batch.created",                     // agent/loop.go（批次创建里程碑）
		"subagent.batch.circuit_open",                // agent/scheduler.go（熔断治理信号）
		"subagent.denied",                            // agent/scheduler.go
		"subagent.requires_write",                    // agent/loop.go
		"tool_loop.child_results_received",           // agent/loop.go（synthesis 子结果已进入父上下文）
		"tool_loop.child_results_consumption_failed", // agent/loop.go（synthesis 结果消费标记失败）
		"tool_loop.exploration_stall_observed",       // agent/loop.go
		"tool_loop.repeated_prompt_observed",         // agent/loop.go
	)

	// 来源 10：会话级路由管理事件（见文件头说明）。常量定义在
	// internal/events/session_routing_events.go；发射点是
	// internal/api/runtimeapi/session_routing_handlers.go（写入/清除覆盖后发布），
	// 由 internal/events/contract_test.go 的三方一致门禁断言不漂移。
	add(
		"session.routing_changed", // events.EventSessionRoutingChanged
	)

	// 来源 12：Goal driver 决策审计（events/contract.go 登记为 session-store）。
	add(
		"goal.driver.decision", // goal/driver.EventTypeDecision
	)

	// 来源 11：托管 turn 生命周期里程碑（见文件头说明）。常量定义在
	// internal/events/turn_events.go；turn.suspended 由 agent/loop.go 的
	// parkBackgroundTurn 在 durable 挂起记录写入后发射；turn.resumed 由
	// supervision.ResumeDispatcher 在宿主投递回调成功后经 Announce 转发。
	add(
		"turn.suspended",                            // events.EventTurnSuspended（agent/loop.go parkBackgroundTurn）
		"turn.resumed",                              // events.EventTurnResumed（supervision/wake_consumer.go → 宿主总线）
		"turn.results_unconsumed",                   // events.EventTurnResultsUnconsumed（agent/loop.go run-end retry ceiling）
		"turn.results_receipt_missed",               // events.EventTurnResultsReceiptMissed（宿主结果消费回执失配诊断）
		"parent.finalization.stable_sequence_retry", // chat.EventParentTurnFinalizationSequenceRetry
	)

	return out
}

// normalizeEventType 与 Projector 的归一化保持一致（只做 TrimSpace，不折叠大小写）。
func normalizeEventType(eventType string) string {
	return strings.TrimSpace(eventType)
}

// isKnownEventType 判断事件类型是否在产品已知目录内（不代表在白名单内）。
func isKnownEventType(eventType string) bool {
	normalized := normalizeEventType(eventType)
	if normalized == "" {
		return false
	}
	return knownEventTypes[normalized]
}

// IsKnownEventType 暴露「产品内已知 runtime 事件类型」判定，供其它交付通道
// （chat 会话事件库白名单等）复用同一份三分法目录：命中目录但被通道白名单裁掉
// 与「完全未知类型」必须在指标里可区分，否则新事件类型被静默丢弃时无从发现
// （批次 20 / P0-2）。语义与 Projector 内的判定完全一致（只 TrimSpace、不折叠
// 大小写）。
func IsKnownEventType(eventType string) bool {
	return isKnownEventType(eventType)
}

// maxFilteredByTypeEntries 是 filtered_by_type 的内部计数上界（top-N 兜底）。
// 目录是封闭集合（来源见文件头），正常永远触发不到；此上限只作为
// "目录被误扩成通配/前缀匹配"时的内存与快照体积保险，超出部分记入溢出桶。
// 不变量由 TestKnownEventTypeCatalogInvariants 断言。
//
// 2026-09-29：LSP 观测域（lsp.request.finished / lsp.server.state /
// lsp.diagnostics.updated，见 internal/events/lsp_events.go）加入目录后规模
// 131 进入阈值内，上界从 128 提到 160 给封闭目录留出后续家族扩展余量。
const maxFilteredByTypeEntries = 160

// filteredOverflowKey 承载超出 maxFilteredByTypeEntries 的计数（防御性兜底）。
const filteredOverflowKey = "_other"

// recordFilteredByTypeLocked 在 stateMu 保护下累计"已知但被白名单过滤"的类型计数。
// 调用方必须持有 c.stateMu。
func (c *Collector) recordFilteredByTypeLocked(eventType string) {
	key := normalizeEventType(eventType)
	if key == "" {
		key = filteredOverflowKey
	}
	counters := c.state.Runtime.FilteredByType
	if counters == nil {
		counters = make(map[string]uint64, 8)
		c.state.Runtime.FilteredByType = counters
	}
	if _, exists := counters[key]; !exists && len(counters) >= maxFilteredByTypeEntries {
		key = filteredOverflowKey
	}
	counters[key]++
}
