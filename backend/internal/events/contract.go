package events

import "strings"

// 运行时事件「交付契约」单一真源（方案 docs/plan/sse-live-event-channel-optimization-plan.md
// §4 Batch 2 的注册表雏形）。
//
// 背景：同一份运行时事实经四条路径抵达前端，每条路径原先各持一份手写白名单：
//
//	A 会话事件库落盘（api/skills 的 isPersistedRuntimeEventType）
//	B live-only SSE 旁路（api/skills 的 isSessionLiveOnlyRuntimeEvent）
//	C chat SSE 帧桥（api/skills 的 DeliveryChannelsFor 的 chat_bridge 分支）
//	D 回合末尾巴帧（api/skills 的 DeliveryChannelsFor 的 tail_only 分支）
//
// 四份清单漂移时，症状只是「前端没反应」，无法与「本来就没有事件」区分。本文件把
// 「类型 → 通道」收敛成一张声明式注册表，api/skills 侧四个判定全部改为从注册表派生；
// 契约漂移由 contract_test.go 的 AST 门禁挡住（新增 chat 事件常量未登记即失败）。
//
// 硬约束：本文件**不得 import 任何内部包**（尤其 internal/chat）。chat/actor.go 等已
// import internal/events，此处再反向 import 即构成 import cycle；因此类型名一律用
// 字符串字面量，并由门禁测试断言「字面量 ↔ 各包常量」双向一致（含本文件 import
// 清单必须为空这一结构性断言）。新增类型时改这里，不要改 api/skills 的白名单。

// ChannelSet 是「chat 侧交付通道」的位集合。多通道可叠加（例如 tool.requested 既
// 经 A 落盘、又经 C 实时下帧）。
type ChannelSet uint8

const (
	// ChannelSessionStore（A）：落盘到会话事件库 ⇒ 实时（长轮询/SSE 回放）与回放都能看到。
	ChannelSessionStore ChannelSet = 1 << iota
	// ChannelLiveOnly（B）：仅实时转发，不落盘（刷新即丢）。
	ChannelLiveOnly
	// ChannelChatBridge（C）：chat SSE 帧桥（工具生命周期在对话流里实时建行）。
	ChannelChatBridge
	// ChannelTailOnly（D）：仅回合末尾巴补发。
	ChannelTailOnly
)

// 通道的稳定字符串名（与 api/skills/runtime_event_delivery.go 的快照键、以及前端
// 生成物共用；改名等于改契约，须同步方案文档与前端生成物）。
const (
	ChannelNameSessionStore = "session_store"
	ChannelNameLiveOnly     = "live_only"
	ChannelNameChatBridge   = "chat_bridge"
	ChannelNameTailOnly     = "tail_only"
)

// ChatSSEEventPrefix 是 chat SSE 帧事件类型的前缀（"chat.sse."）。它不产生注册表条目
// （帧名 = 前缀 + kind，是前缀派生而非封闭枚举），但前后端都要用它识别帧事件：后端
// api/skills 用它下帧，前端用它把帧名映射成轨迹 kind。值必须与
// api/skills/trajectory_events.go 的 chatSSEStreamEventPrefix 一致——由 AST 门禁断言
// （本文件不得 import 内部包，故只留字面量 + 门禁，与类型名同策略）。
const ChatSSEEventPrefix = "chat.sse."

// Contract 声明一个 runtime 事件类型在 chat 侧交付链路上的归属。
//
// Channels == 0 表示「已登记、但当前没有任何 chat 侧交付通道」：这是显式声明而非
// 遗漏——正是 P0-2 要求「未命中必须可观测」的那一类，也是门禁要求新增类型必须
// 表态的落点（想不出通道就写 0，而不是不登记）。
type Contract struct {
	// Type 是总线上的精确类型名（TrimSpace 后精确匹配；不折叠大小写）。
	Type string
	// Channels 是交付通道位集合。
	Channels ChannelSet
	// ProvenanceBearing 表示该类型可能承载 provenance 信号（类型维度）。
	// 载荷维度（source_refs / profile_source_refs）由 api/skills 侧补充判定。
	ProvenanceBearing bool
	// PersistCritical（P1.5/D3）表示该类型是关键事件：批量落盘桥接命中时必须
	// 立即触发 flush（绕过 25ms 间隔等待），把崩溃窗口压到「当前批内更早的
	// 事件」而非「≤batchSize 条任意事件」。仅对 ChannelSessionStore 类型有意义。
	PersistCritical bool
	// PersistStreamDelta 表示该类型是可重建的正文流式增量：批量落盘队列溢出时
	// 允许丢弃（drop）而不产生同步落盘背压——终态 assistant_message 已承载
	// 完整正文，delta 行只影响 resume 重放的打字机细粒度。仅对
	// ChannelSessionStore 类型有意义。
	PersistStreamDelta bool
}

// runtimeEventContracts 是封闭注册表：新增 runtime 事件类型必须在此表态。
// 顺序按家族分组（A 落盘 / B live-only / C 帧桥 / D 尾巴 / 无通道），
// 对外导出（RegisteredEventTypes）按字典序排序，保证代码生成物稳定。
var runtimeEventContracts = []Contract{
	// ---- A 通道：落盘（原 isPersistedRuntimeEventType 清单）----
	{Type: "tool.requested", Channels: ChannelSessionStore | ChannelChatBridge},
	{Type: "tool.completed", Channels: ChannelSessionStore | ChannelChatBridge, PersistCritical: true},
	{Type: "context.profile.injected", Channels: ChannelSessionStore, ProvenanceBearing: true},
	{Type: "recall.performed", Channels: ChannelSessionStore, ProvenanceBearing: true},
	{Type: "checkpoint_created", Channels: ChannelSessionStore, PersistCritical: true},
	{Type: "approval_requested", Channels: ChannelSessionStore, PersistCritical: true},
	{Type: "approval_resolved", Channels: ChannelSessionStore, PersistCritical: true},
	{Type: "agent.reclaimed", Channels: ChannelSessionStore},
	{Type: "session_compact_started", Channels: ChannelSessionStore},
	{Type: "session_compact_completed", Channels: ChannelSessionStore},
	{Type: "session_compact_skipped", Channels: ChannelSessionStore},
	{Type: "session_compact_failed", Channels: ChannelSessionStore},
	{Type: "session_start", Channels: ChannelSessionStore, PersistCritical: true},
	{Type: "session_end", Channels: ChannelSessionStore, PersistCritical: true},
	{Type: "session_interrupted", Channels: ChannelSessionStore, PersistCritical: true},
	{Type: "context_reconciled", Channels: ChannelSessionStore},
	// Goal driver evaluation audit: one row per decision, data-minimal
	// (goal handle/state + action/reason, never objective or prompt text).
	{Type: "goal.driver.decision", Channels: ChannelSessionStore},
	// 方案B：增量打字机事件落盘，供 runtime/stream 长轮询实时消费。
	// 三者均为 PersistStreamDelta：正文可由终态 assistant_message 重建，
	// 落盘队列溢出时允许丢弃（见 IsPersistStreamDeltaEventType）。
	{Type: "assistant_delta", Channels: ChannelSessionStore, PersistStreamDelta: true},
	{Type: "assistant_reasoning", Channels: ChannelSessionStore, PersistStreamDelta: true},
	{Type: "assistant.reasoning", Channels: ChannelSessionStore, PersistStreamDelta: true},
	{Type: "assistant.image_progress", Channels: ChannelSessionStore},
	// 重试 attempt 边界：必须落盘，否则事件回放会把被撤销的上一轮正文
	// 重新拼进最终回答。低频（每次重试一条），立即 flush 以保证回放顺序。
	{Type: EventAssistantStreamReset, Channels: ChannelSessionStore, PersistCritical: true},

	// ---- A 通道：主 Agent 动态 route 治理事件（方案 §6.2；MG3 的修复）----
	// 全部走 A 通道：成本归因、失败/降级路径与「还原到基线」的证据都必须在事后
	// 查得到，否则「主 Agent 路由可审计」这一治理价值不成立。代价是每 turn 多出
	// 1–3 行事件（相对 assistant_delta 量级可忽略，记入方案 §10 风险 R2）。
	{Type: EventMainAgentRouteApplied, Channels: ChannelSessionStore},
	{Type: EventMainAgentRoutePredictionInvalid, Channels: ChannelSessionStore},
	{Type: EventMainAgentRoutePredictionUnresolvable, Channels: ChannelSessionStore},
	{Type: EventMainAgentRouteDisabledForTurn, Channels: ChannelSessionStore},
	{Type: EventMainAgentRouteCostGuardTripped, Channels: ChannelSessionStore, PersistCritical: true},
	{Type: EventMainAgentRouteCleared, Channels: ChannelSessionStore},

	// ---- A 通道：会话级路由管理（方案 §7.1）----
	// 会话级覆盖的写入/清除是治理动作：三层（session/workspace/config）落点与
	// revision 必须在会话事件流里可反查，否则「为什么这个会话换了模型」在事后
	// 无从追责。事件本身只是失效信号 + 摘要，权威投影仍是 GET /routing（防漂移）。
	{Type: EventSessionRoutingChanged, Channels: ChannelSessionStore},

	// ---- A 通道：在途健康门禁已泄漏的信号（方案 §6.2 第 4 步补登记）----
	// 两者此前以裸字面量发射且未登记 ⇒ ChannelsFor 返回 0 ⇒ 不落盘、不下帧、
	// 不进尾巴帧，「唯一对外信号完全不可见」。登记后它们是主 Agent 健康维度
	// 切换与 prompt cache 熔断的证据链。两者都是边沿触发（只在状态真正翻转时
	// 发一次），落盘量有天然上界。
	{Type: EventLLMProviderHealthOpened, Channels: ChannelSessionStore},
	{Type: EventLLMPromptCacheBreakerTripped, Channels: ChannelSessionStore},

	// ---- B 通道：live-only（不落盘，刷新即丢）----
	{Type: "tool.progress", Channels: ChannelLiveOnly},
	{Type: "subagent.progress", Channels: ChannelLiveOnly},
	{Type: "subagent.batch.progress", Channels: ChannelLiveOnly},
	// 自动化任务（Schedule，P5）："schedule.changed" 是无载荷失效信号——任务
	// 变更（创建/更新/删除/投递推进）提交后发布一次，前端刷新目录；权威状态
	// 仍是 GET /api/runtime/schedule/catalog（重连后重拉）。live-only：无载荷、
	// 高频（每次投递推进一发），落盘无价值。
	{Type: "schedule.changed", Channels: ChannelLiveOnly},
	// LSP 观测：请求事件挂 A 通道（§3 预留的"长窗口复算再挂 session_store"
	// 在 M4 兑现）——每文件一次编辑即一行标量，是 §4.3 覆盖率/命中率/降级率/
	// 等待 P50/P95 的唯一可复算事实源；池生命周期与诊断发布保持 live-only
	// 以约束体积。方案见 docs/plan/lsp-observability-and-analysis-plan-20260929.md
	// §3/§4.2。
	{Type: EventLSPRequestFinished, Channels: ChannelSessionStore},
	{Type: EventLSPServerState, Channels: ChannelLiveOnly},
	{Type: EventLSPDiagnosticsUpdated, Channels: ChannelLiveOnly},

	// ---- D 通道：仅回合末尾巴补发（实时通道与事件库都没有它们）----
	{Type: "subagent.batch.started", Channels: ChannelTailOnly},
	{Type: "subagent.batch.completed", Channels: ChannelTailOnly},
	{Type: EventSubagentBatchParked, Channels: ChannelTailOnly},
	{Type: "subagent.task.started", Channels: ChannelTailOnly},
	{Type: "subagent.task.completed", Channels: ChannelTailOnly},
	{Type: EventSubagentTaskParked, Channels: ChannelTailOnly},
	{Type: "subagent.started", Channels: ChannelTailOnly},
	// subagent.completed 是**摘要落盘**：agent-controller 在子会话终态时把
	// 生命周期摘要（agent_id/path/status/usage，无子正文）直接 AppendEvent 写进
	// 父会话库（session_runtime_support.go），同时经总线发布供尾巴帧消费。
	// 因此它既是 D 通道（尾巴）也是 A 通道（事件库）——落盘由生产者完成，
	// A 通道桥靠 ProducerPersistedEvent 跳过，避免同一摘要写两遍。
	{Type: "subagent.completed", Channels: ChannelSessionStore | ChannelTailOnly},

	// ---- A 通道：子代理路由审计与批次失败态终态（SA-G1/SA-G2 的修复）----
	// 新增类型（常量见 subagent_audit_events.go，发射点只引用常量）：
	//   subagent.route.resolved：开工时刻的路由决策，归属**父会话**落盘，让取消/
	//   超时/孤儿/崩溃的子代理也能反查「当时被路由到哪个模型」；
	//   4 个批次失败态此前未登记 ⇒ ChannelsFor 返回 0 ⇒ 不下帧、不落盘、不进尾巴帧，
	//   被取消或超时的批次在 chat 侧完全没有终态信号（§3.5 实测 15 个 timed_out 批次）。
	// 失败态比成功态更重（成功态有 subagent.completed 与批次账本兜底），故走 A+D；
	// 与 batch.started/completed 的纯 D 不一致是**已记录的取舍**（方案 §9 R3）。
	{Type: EventSubagentRouteResolved, Channels: ChannelSessionStore | ChannelTailOnly},
	{Type: EventSubagentBatchFailed, Channels: ChannelSessionStore | ChannelTailOnly},
	{Type: EventSubagentBatchCanceled, Channels: ChannelSessionStore | ChannelTailOnly},
	{Type: EventSubagentBatchTimedOut, Channels: ChannelSessionStore | ChannelTailOnly},
	{Type: EventSubagentBatchOrphaned, Channels: ChannelSessionStore | ChannelTailOnly},

	// §6.1-4（行动文档 P0）：任务级 attempt 成对生命周期（常量见
	// subagent_audit_events.go）。与 route.resolved 同档 A+D：attempt 级成本/
	// 取消/重试轨迹必须能按父会话事件流事后重建（request/attempt/task 三层对账）；
	// 落盘量有天然上界（每任务 ≤ max_attempts×2 条，封顶 10 条）。
	{Type: EventSubagentAttemptStarted, Channels: ChannelSessionStore | ChannelTailOnly},
	{Type: EventSubagentAttemptFinished, Channels: ChannelSessionStore | ChannelTailOnly},

	// 挂起不可用的降级告警（方案 §6.13 / I9；常量见 subagent_audit_events.go）。
	// 走 A+D 与批次失败态同理：它是"能力降级"的边沿信号，既要落盘供事后解释
	// "这个会话为什么不再挂起"，也要在回合末尾巴帧里让用户看到——降级本身是
	// 安全动作，但**静默降级**会让"没有挂起事件"与"挂起功能坏了"无法区分。
	// 每次 (session, reason) 只发一次，落盘量有上界。
	{Type: EventSubagentSuspensionUnavailable, Channels: ChannelSessionStore | ChannelTailOnly},

	// ---- A+D 通道：托管 turn 生命周期里程碑（方案 §6.8 / 审计 G3；常量见 turn_events.go）----
	// 两个事件都是**边沿触发**的状态跃迁（挂起一次、恢复一次），落盘量有天然上界：
	//   turn.suspended：durable 宿主首次为某 turn 写挂起记录（降级宿主永不发射，
	//   AC-C0-1d），是"父回合没结束、只是挂起等 obligation"的唯一正面信号；
	//   turn.resumed：wake 投递成 resume episode 成功之后，携带触发类型与 digest
	//   摘要，让"挂起等待 → 恢复"在 UI/分析面闭环。
	// 走 A+D 与批次失败态同理：既要事后可追责（"这个 turn 为什么停在这里"），
	// 也要在回合末尾巴帧里让晚挂载的 UI 看到状态跃迁。PersistCritical 使落盘桥
	// 立即 flush：这两个事件是状态机坐标，晚一拍落盘会与 agent.turn.finished 的
	// 顺序在崩溃窗口里错乱。
	{Type: EventTurnSuspended, Channels: ChannelSessionStore | ChannelTailOnly, PersistCritical: true},
	{Type: EventTurnResumed, Channels: ChannelSessionStore | ChannelTailOnly, PersistCritical: true},
	// Results-consumption retry exhaustion is another durable state-machine
	// coordinate: it explains why an obligation-terminal turn is intentionally
	// no longer auto-resuming and must be visible after reload.
	{Type: EventTurnResultsUnconsumed, Channels: ChannelSessionStore | ChannelTailOnly, PersistCritical: true},
	// A receipt that missed its settlement identity is a zero-channel diagnostic:
	// it fires on a stale/duplicated delivery, carries no state transition, and
	// must stay cheap to emit. Registering it keeps it out of the "unknown type"
	// branch while explicitly declaring there is no chat delivery channel.
	{Type: EventTurnResultsReceiptMissed},
	// parent.finalization.stable_sequence_retry is durable audit evidence for the
	// finalization tail gate. The actor persists it directly; A+D keeps replay
	// and late-mounted consumers on the same contract as the turn milestones.
	{Type: "parent.finalization.stable_sequence_retry", Channels: ChannelSessionStore | ChannelTailOnly},

	// ---- 已登记、当前无 chat 侧通道 ----
	// chat/events.go 常量（其中 tool_started/tool_finished 是 tool.requested/
	// tool.completed 落库时的映射结果，作为「入站类型」没有自己的通道）。
	{Type: "assistant_message"},
	{Type: "llm_request_started"},
	{Type: "llm_request_finished"},
	{Type: "tool_started"},
	{Type: "tool_finished"},
	{Type: "tool_receipt_recorded"},
	{Type: "tool_receipt_replayed"},
	{Type: "question_asked"},
	{Type: "question_answered"},
	// 计划模式事件常量（chat/events.go:30-42）。当前**没有 emit 点**（常量先落地、
	// 宿主接线在 plan-mode 方案里推进），因此按 0 通道登记 = 显式表态"当前无 chat
	// 侧交付通道"，不改变任何投递行为；通道归属由该方案单独评审后在此补位。
	{Type: "plan_mode_changed"},
	{Type: "plan_archive_failed"},
	{Type: "plan_review_available"},
	{Type: "plan_review_requested"},
	{Type: "rewind_started"},
	{Type: "rewind_finished"},
	{Type: "backtrack_started"},
	{Type: "backtrack_finished"},
	{Type: "job_started"},
	{Type: "job_output"},
	{Type: "job_cancelled"},
	{Type: "job_finished"},
	// Interactive terminal session events (2026-10-11).
	{Type: "job_terminal_opened"},
	{Type: "job_terminal_closed"},
	{Type: "job_terminal_resized"},
	{Type: "job_interactive_not_recoverable"},
	{Type: "mailbox_received"},
	// 总线真实别名 / 宿主侧事件（runtimeobserve 已知目录的来源 4/5）。
	{Type: "assistant.delta"},
	{Type: "tool.reduced"},
	{Type: "tool.denied"},
	// 子代理 surface-mismatch 熔断升级的一次性诊断事件：当前只在 agent loop
	// 内消费，尚无 chat 侧消费者；登记为 0 通道，避免它被当成未知类型。
	{Type: "tool.surface_mismatch"},
	{Type: "tool.malformed_arguments.guardrail_hit"},
	{Type: "tool.malformed_arguments.recovered"},
	{Type: "session.checkpoint_persist_error"},

	// ---- 已登记、当前无 chat 侧通道：SA-G2 扫描门禁收编的历史裸字面量 ----
	// 这些类型由 internal/agent 的 emitRuntimeEvent("<literal>") 真实发射，此前
	// 既不在注册表也不在 runtimeobserve 目录 ⇒ 与「完全未知类型」不可区分（三分法
	// 失效）。登记为 0 通道 = 显式表态「当前无 chat 侧交付通道」，**不改变任何投递
	// 行为**；是否给某条通道需单独评审（方案 §6.1 第 6 条的说明）。
	{Type: "agent.turn.started"},                               // loop.go
	{Type: "agent.turn.finished"},                              // loop.go
	{Type: "completion.requirement_recovery"},                  // loop.go
	{Type: "context.preflight.started"},                        // loop.go
	{Type: "context.preflight.compacted"},                      // loop.go
	{Type: "context.preflight.failed"},                         // loop.go
	{Type: "context.tool_schema.compacted"},                    // loop.go
	{Type: "context.tool_schema.frozen"},                       // loop.go
	{Type: "context.usage_over_budget"},                        // loop.go
	{Type: "hooks.stop_blocked"},                               // loop.go
	{Type: "hooks.status", Channels: ChannelLiveOnly},          // agent.go
	{Type: "hooks.async_completed", Channels: ChannelLiveOnly}, // agent.go
	{Type: "llm.request.started"},                              // loop.go（点分隔形；下划线形见上）
	{Type: "llm.request.finished"},                             // loop.go（点分隔形；下划线形见上）
	{Type: "llm.retry"},                                        // loop.go
	{Type: "llm.retry.aggregated"},                             // loop.go
	{Type: "llm.max_output_tokens.escalated"},                  // loop.go
	{Type: "llm.prompt_cache.backoff_applied"},                 // loop.go
	{Type: "llm.reasoning_only.guardrail_hit"},                 // loop.go
	{Type: "llm.reasoning_only.recovered"},                     // loop.go
	{Type: "patch.decision"},                                   // orchestrator.go
	{Type: "patch.applied"},                                    // scheduler.go
	{Type: "subagent.batch.created"},                           // loop.go（批次创建里程碑）
	{Type: "subagent.batch.circuit_open"},                      // scheduler.go（熔断治理信号）
	{Type: "subagent.denied"},                                  // scheduler.go
	{Type: "subagent.requires_write"},                          // loop.go
	{Type: "tool_loop.child_results_received"},                 // loop.go（synthesis 子结果已进入父上下文）
	{Type: "tool_loop.child_results_consumption_failed"},       // loop.go（synthesis 结果消费标记失败；当前无 chat 通道）
	{Type: "tool_loop.exploration_stall_observed"},             // loop.go
	{Type: "tool_loop.repeated_prompt_observed"},               // loop.go
}

var runtimeEventContractByType = buildRuntimeEventContractIndex()

func buildRuntimeEventContractIndex() map[string]Contract {
	index := make(map[string]Contract, len(runtimeEventContracts))
	for _, contract := range runtimeEventContracts {
		index[contract.Type] = contract
	}
	return index
}

// normalizeContractType 只做 TrimSpace，与 runtimeobserve 的归一化口径一致
// （不折叠大小写，保留「仅大小写不同 ⇒ 未知类型」的异常语义）。
func normalizeContractType(eventType string) string {
	return strings.TrimSpace(eventType)
}

// ContractFor 返回类型的契约声明；ok=false 表示该类型未登记。
func ContractFor(eventType string) (Contract, bool) {
	contract, ok := runtimeEventContractByType[normalizeContractType(eventType)]
	return contract, ok
}

// IsRegisteredEventType 判断类型是否已在注册表登记（不代表它有交付通道）。
func IsRegisteredEventType(eventType string) bool {
	_, ok := ContractFor(eventType)
	return ok
}

// ChannelsFor 返回类型的 chat 侧交付通道集合；未登记类型返回 0。
func ChannelsFor(eventType string) ChannelSet {
	contract, ok := ContractFor(eventType)
	if !ok {
		return 0
	}
	return contract.Channels
}

// IsPersistedEventType 判断类型是否经 A 通道落盘（原 api/skills 白名单语义）。
func IsPersistedEventType(eventType string) bool {
	return ChannelsFor(eventType)&ChannelSessionStore != 0
}

// IsPersistCriticalEventType 判断类型是否关键事件（P1.5/D3）：批量落盘桥接
// 命中时立即触发 flush。未登记类型返回 false（批量缓冲对未登记类型不启用
// 关键路径——落盘判定 IsPersistedEventType 已先把它们挡在外面）。
func IsPersistCriticalEventType(eventType string) bool {
	contract, ok := ContractFor(eventType)
	if !ok {
		return false
	}
	return contract.PersistCritical && contract.Channels&ChannelSessionStore != 0
}

// IsPersistStreamDeltaEventType 判断类型是否可重建的正文流式增量（P0-1，
// docs/plan/aicli-stream-pipeline-performance-audit-and-optimization-plan-20261011.md）：
// 批量落盘队列溢出时允许按 drop 处理而非同步落盘，保证「LLM 回调链绝不等待
// 磁盘」不变式。未登记类型返回 false（保守：非 delta 事件溢出仍走 block 背压）。
func IsPersistStreamDeltaEventType(eventType string) bool {
	contract, ok := ContractFor(eventType)
	if !ok {
		return false
	}
	return contract.PersistStreamDelta && contract.Channels&ChannelSessionStore != 0
}

// ProducerPersistedEvent 判断事件是否**已由生产者写入会话事件库**：生产者
// AppendEvent 成功后会回填 payload["seq"]，随后才把同一事件发布到总线。
//
// A 通道（总线 → 事件库）据此跳过，避免「生产者已写 + 桥再写」的双份行。
// 当前唯一生产者是 agent-controller 的 subagent.completed 摘要行
// （api/skills/session_runtime_support.go）；CLI 本地 A 通道桥自始就有同样的
// 判据（cmd/aicli/commands/chat_actor_host.go），本函数把它收敛成单一实现。
// 判定刻意保持宽松（键存在即可，不校验数值）：与 CLI 侧既有行为一致，且 seq
// 只可能由 AppendEvent 回填路径写入。
func ProducerPersistedEvent(event Event) bool {
	if event.Payload == nil {
		return false
	}
	if _, persisted := event.Payload["seq"]; persisted {
		return true
	}
	return false
}

// IsLiveOnlyEventType 判断类型是否走 B 通道（仅实时、不落盘）。
func IsLiveOnlyEventType(eventType string) bool {
	return ChannelsFor(eventType)&ChannelLiveOnly != 0
}

// IsProvenanceBearingEventType 判断类型是否可能承载 provenance 信号（类型维度）。
func IsProvenanceBearingEventType(eventType string) bool {
	contract, ok := ContractFor(eventType)
	return ok && contract.ProvenanceBearing
}

// RegisteredEventTypes 返回全部已登记类型（字典序，供代码生成与门禁使用）。
func RegisteredEventTypes() []string {
	return TypesWithChannel(0)
}

// TypesWithChannel 返回命中任一给定通道位（channelSet == 0 表示「全部已登记」）的
// 类型列表，字典序排序。
func TypesWithChannel(channelSet ChannelSet) []string {
	types := make([]string, 0, len(runtimeEventContracts))
	for _, contract := range runtimeEventContracts {
		if channelSet != 0 && contract.Channels&channelSet == 0 {
			continue
		}
		types = append(types, contract.Type)
	}
	sortStrings(types)
	return types
}

// LiveOnlyEventTypes 返回 B 通道类型（live 订阅用，字典序稳定）。
func LiveOnlyEventTypes() []string {
	return TypesWithChannel(ChannelLiveOnly)
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
