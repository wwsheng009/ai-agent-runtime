# 多 Agent 托管 Turn：缺口清单与简化方案

> **已冻结（2026-12-07）**：状态与恢复机制的后续设计以 [agent-turn-state-architecture-20261207.md](../../plan/agent-turn-state-architecture-20261207.md) 和 [agent-turn-state-implementation-20261207.md](../../plan/agent-turn-state-implementation-20261207.md) 为准。本文的 §12 迁移步骤不再执行；保留为缺口记录。

- 日期：2026-12-06
- 状态：已被新架构文档取代
- 关联：[多 Agent 架构与 parked 根因分析](../../analysis/multi-agent-parked-turn-architecture-20261206.md)

---

## 1. 背景

父 turn 派发 required 义务后进入 `parked`，子任务终态产生 durable wake，wake 经准入/预算/认领/摘要后以同一 `turn_id` 续跑，账本全终态后 run-end settlement 清除记录。

现场症状："子 agent 全部完成，主 agent 仍停在 parked"。根因不是单个 bug，而是恢复链上多个断点 + 同一不变量被多处重复实现。本文把"缺口"和"简化"合并成一份可执行清单。

---

## 2. 缺口清单

严重度：P0 = 直接导致永久 parked；P1 = 兜底缺失/难恢复；P2 = 可维护性。

| ID | 缺口 | 证据 | 影响 | 目标 |
|----|------|------|------|------|
| G1 | API 宿主从不关闭 results-consumed 闸门 | `runtimeapi/supervision_batch_projector.go` `DeliverResume` 的 afterAccepted 在 `HasAgentSessionObligations()` 时 return | `agent_session:` 队列续跑 3 次后 `retry_exhausted`，永久 parked | 投递即消费：结果包内联 + 接受即标记 |
| G2 | 结算 wake 以 digest 是否有条目决定可投递 | `wake_consumer.go` `digestDeliverable`；`digest.go` `repeatInjectionSuppressed` | 子行已 delivered/seen ⇒ 空摘要 ⇒ wake 被释放；sweep 永久空转 | 判据改为账本 `Join`（本轮已改） |
| G3 | 终态缓存优先于活跃挂起记录 | `resume_admission.go` finalized 早退 | dispatch-before-park 被误判 `NotifyOnly` | 账本优先；本轮补 legacy 无 turn 身份分支 |
| G4 | notify-key 墓碑 | `wake_scheduler.go` `IsWakeDelivered` + `markConsumed`；`sqlite_store.go` 插入谓词 | 一次 `NotifyOnly` 消费使该 park epoch 永久不可唤醒 | 删除墓碑，改由 claim 保证幂等（本轮已改） |
| G5 | 第三层自愈被无关配置门控 | `agent_registry_reconcile.go` 仅在有 agent store 时建 reconciler | 无 registry 时 10min sweep 不存在 | sweep 与 agent store 解耦（本轮已改：默认 5 分钟节拍） |
| G6 | 判据重复：strict/non-strict 两套 + 4 种 kind 各自循环 | `subagentbatch/obligation_resolver.go` 8 个内部调用点 | 语义漂移、改一处漏一处 | 单一 `JoinTurnObligations`（本轮已改） |
| G7 | 入口重复：11 条恢复触发路径 | 子/batch/team/job 终态、run-end、replay、wait-feedback、reconcile、self-check、progress、parked-batch | 每条各自判 Runnable/预算/容量，组合爆炸 | 全部收敛为 `Reconcile(session)` + ticker |
| G8 | 去重键重复：dedup/notify/settlement/claim/terminal-event | `wake_scheduler.go`、`settled_turn_wake.go`、`resume_admission.go` | 键之间包含关系无权威，墓碑与重放难推理 | 单主键 `session+turn+parked_at` |
| G9 | 宿主分叉：CLI/API 各一套 completion/projector/sweep/resume | `chat_actor_*` vs `runtimeapi/*` | 行为已漂移（G1 即实例） | `HostPort` 四方法 + 共享 Controller |
| G10 | 崩溃遗留 `agent_session:` 无终态行 | `session_agent_obligations.go` 只读 lifecycle 通知 | resolver 永久 `found=false` | registry 兜底 / 重启收敛 |
| G11 | 无 turn 级 TTL / hard cap | `DecisionWindowUntil` 只展示；无过期清理 | 零义务/消失 batch 的记录永久滞留 | 24h hard cap + 强制 orphaned |
| G12 | `Runnable` 残留 busy 状态死锁 | RuntimeState 残留 `running/waiting_input` 且无 live run | 所有 drain 返回 `ErrWakeParentBusy` | 启动/对账时用账本投影覆盖 |

---

## 3. 复杂度来源

同一事实有 6 个持久/缓存副本：

```
turn_suspensions | wake_pending | wake_delivered | notifications
RuntimeState 缓存 | resume_claims
```

每两个副本之间都要对账，于是产生 N² 条补偿路径；补偿丢边沿，再加定时兜底；兜底各有门控。**每条补丁局部正确，但没有一个地方对完整状态机负责。**

规模基线（含测试，按 ~38 字节/行估算）：

| 区域 | 文件 | 行数 |
|------|------|------|
| `internal/supervision` | 116 | ~39.4k |
| `internal/subagentbatch` | 33 | ~7.8k |
| runtimeapi parked/wake 相关 | 71 | ~17.8k |
| CLI `chat_actor_*` | 80 | ~32.3k |
| `internal/agent` loop/settlement | 21 | ~21.7k |

`wake_consumer.go` 单文件 1058 行；admission 有 33 种 reason 字符串。

---

## 4. 目标形态

```
ParkStore（1 张表：turn_suspensions）
   ▲ CAS
Controller.Reconcile(session)      ← 唯一状态机执行点
   │ JoinTurnObligations(record)   ← 唯一判据
   │ BuildResume(record)           ← 唯一投递物（含子代理结果）
   ▼
HostPort.Submit(...)               ← 宿主只做 I/O
```

触发只剩三种，且都只做一件事：

- 子任务终态 → `Reconcile(session)`（Kick）
- 父 run 结束 → `Reconcile(session)`
- ticker → 扫 `next_attempt_at <= now` → `Reconcile(session)`

`wake_pending` / `wake_delivered` / `resume_claims` / notify-key / settlement-epoch / retry-exhausted / dispatcher / self-check / 多层兜底 最终全部消失；重试 = 行上的 `next_attempt_at`，幂等 = claim + version CAS。

---

## 5. 分阶段计划

| 阶段 | 内容 | 风险 | 状态 |
|------|------|------|------|
| S1 | 行为快照矩阵测试（obligation kind × terminal/nil/error × 宿主） | 低 | **本轮完成** |
| S2 | 单一 `JoinTurnObligations`；settle/strict/progress 全部委托 | 低 | **本轮完成** |
| S3 | 结算 wake 可投递性改由账本决定（digest 为空仍可续跑） | 中 | **本轮完成** |
| S4 | admission 账本优先 + legacy 无 turn 身份分支 + 红测试修复 | 中 | 已在工作树（非本轮；红测试已转绿） |
| S5 | API 结果消费闭环（对齐 CLI 结果包） | 中 | **本轮完成** |
| S6 | 墓碑移除：settlement wake 改为 level-triggered，claim 保证幂等 | 高 | **本轮完成** |
| S6b | 结算扫描从 10 分钟对账环解耦到默认维护节拍（5 分钟） | 低 | **本轮完成** |
| S7 | 入口收敛：所有触发只调 `Reconcile`，删除 self-check/wait-feedback/progress 调度 | 高 | 部分完成（S7a–S7c） |
| S7a | 结算扫描循环收敛到 `supervision.SweepSettledParkedTurns` | 低 | **本轮完成** |
| S7b | 单记录对账收敛到 `supervision.ReconcileParkedTurn` | 低 | **本轮完成** |
| S7c | 6 处终态投影入口收敛到 `supervision.ReconcileParkedSession` | 中 | **本轮完成** |
| S7d | 删除第二套会话级调度入口，只留 `ReconcileParkedSession` | 低 | **本轮完成** |
| S8 | 存储收敛：wake_pending/delivered/claims 合并进 turn_suspensions | 高 | 待做 |
| S9 | 宿主收敛：`HostPort` + 共享 Controller | 中 | 待做 |
| S9a | 结果包物化收敛到 `supervision`，宿主只保留 broker 读取 | 中 | **本轮完成** |

---

## 6. 本轮改动（S2–S4）

### S2 单一判据

`backend/internal/subagentbatch/obligation_resolver.go`

- 新增 `TurnJoinVerdict` + `JoinTurnObligations`：一次遍历四种 obligation kind，产出 `Total/Known/Terminal/Pending/MissingBatch/Unresolved`。
- `TurnObligationsSettledWithResolvers`（settle/sweep，缺失 batch 跳过）与 `TurnObligationsAllTerminalWithResolvers`（resume 门，缺失即阻塞）改为同一 verdict 的两种 `AllTerminal(strict)` 读法。
- `CountObligationProgressWithResolvers` 复用同一 verdict。
- 语义不变：缺失 batch 仅阻塞 strict；缺失 `agent_session/team/job` 或 resolver 未接线对两者都阻塞；零义务一律 false。

### S3 结算 wake 由账本驱动

`backend/internal/supervision/wake_consumer.go`

- 在 digest 门之前构建 `ResumeContext`；新增 `settlementResumeDeliverable`：wake reason 为 `obligation_settled` 且账本 `Terminal && TotalCount>0` 时，即使 `digest.Items` 为空也允许续跑。
- 新增 `WakeScheduler.NoteDeliveredTurn`：空摘要投递补记预算，保持"起了 turn 就花预算"的记账不变量。

### S4 准入时序（工作树已有，本轮只验证）

`backend/internal/supervision/resume_admission.go`

- 早期 finalized 检查保留，由宿主适配器先 `AdoptSuspension` 把账本投影成 `Phase=Parked`；解析挂起记录后再做一次带 `SuspendedTurnID` 匹配的兜底。
- `TestResumeAdmissionMatrix` 与 `TestSelfCheck_FinalizedParentConsumesNotifyOnlyWithoutTurn` 已恢复绿色；本轮未再修改该文件。

### S5 API 结果消费闭环

`backend/internal/api/runtimeapi/supervision_resume_results.go`（新增）、`supervision_batch_projector.go`（接线）、`backend/internal/supervision/resume_cohort.go`（新增共享校验）、`backend/cmd/aicli/commands/chat_actor_resume_results.go`（改为复用共享校验）

- API `DeliverResume` 先经 `apiSupervisionResumePrompt`：终态 agent_session cohort 通过身份/cohort/严格终态校验后，用 `BuildTerminalAgentWaitResult` 读取结果并 `AttachAgentSessionResults`；`resultsReady` 时 afterAccepted 才 `markTurnResultsConsumed`。
- 共享校验收敛到 `supervision`：`SettlementIdentityComplete`、`PromptCohortRepresented`、`ValidateAgentSessionResumeCohort`；CLI 删除两份本地副本。
- 结果：API 与 CLI 走同一套"结果包 + 消费回执"语义，API 不再出现"续跑成功但闸门永不关闭 → retry_exhausted → 永久 parked"。

### S6 墓碑移除（settlement wake level-triggered）

`backend/internal/supervision/wake_scheduler.go`、`sqlite_store.go`、`wake_delivery.go`

- 新增 `IsSettlementWakeReason`：settlement wake 的可投递性由 durable 记录 + settlement claim 决定，不再由 delivered-notify-key 账本决定。
- `ScheduleWake` 的 Go 侧 delivered 检查与 `InsertWakePending` 的 SQL 谓词同时豁免 `obligation_settled`；`FilterDeliveredWakes` 也保留 settlement wake。
- 幂等边界从"键"移到"claim"：首次投递写入 `submitted` claim，重排的 wake 在准入时得到 `settlement_already_submitted` → `NotifyOnly`，不会起第二个 turn。
- 权衡：崩溃窗口（已投递、claim 未写）由 `recoverStaleSubmittingWakes` 的准入判定兜底；这比"永久墓碑"更可恢复。

### S6b 结算扫描解耦

`backend/internal/api/runtimeapi/supervision_wait_feedback_sweep.go`、`backend/cmd/aicli/commands/chat_actor_wake_fallback.go`

- 两个宿主默认开启的 60s 维护环每 5 分钟调用一次 `sweepSettledParkedTurns`，不再只依赖 10 分钟且被 agent store 门控的 reconciler。
- CLI 在 pending-wake 探测之前运行 sweep，同一 tick 即可 drain 新排出的 wake。
- 最坏恢复窗口从 10 分钟降到 5 分钟，且无 registry 的部署也具备该自愈层。

### S9a 结果包物化收敛

`backend/internal/supervision/resume_results.go`（新增），CLI/API 两侧改为委托

- `MaterializeAgentSessionResumeResults` 统一执行：身份完整性 → durable record 匹配 → cohort 校验 → 严格终态 → reader 结果条数/ID 校验。
- 宿主只剩一个 `AgentSessionResumeResultReader` 闭包（构造 wait obligation + `BuildTerminalAgentWaitResult` + 转换）。
- `BuildAgentSessionResumePrompt` 进一步把 prompt 组装与 `resultsReady` 判定收敛；CLI/API 各剩一行委托。
- CLI 该文件 212 → 72 行，API 112 → 80 行；G1 类"两套宿主漂移"的土壤被移除。

### S1 行为矩阵

`backend/internal/subagentbatch/obligation_resolver_matrix_test.go`（新增）、`supervision` 侧投递/提示门矩阵

- 19 个用例覆盖 batch/agent_session/team/job × terminal/running/missing/unwired/nil-store，同时断言 `Join` verdict、settle 读法、strict 读法、progress 投影四者一致。
- `TestSettlementResumeDeliverable` 固定"只有 settlement + 账本全终态才允许空摘要投递"。
- `resume_prompt_test.go` 增加 batch+child 混合 cohort 用例。
- 这层测试是 S7/S8 收敛的安全网：语义一旦漂移会先在这里失败。

### S7a 结算扫描收敛

`backend/internal/supervision/settled_sweep.go`（新增）

- 单一 `SweepSettledParkedTurns` 承担：10s 超时、全量扫描、settle 判定、排 wake、retain、drain 请求。
- 宿主只提供 `Batches/Resolvers/Scheduler/Drain/Observe` 五个钩子；API 用 `Observe` 修 parked 缓存，CLI 不提供。
- 两份 ~65 行的循环合并为一份 ~80 行实现，策略只有一处。

### S7b 单记录对账收敛

`backend/internal/supervision/parked_reconcile.go`（新增）

- `ReconcileParkedTurn` 统一：可选 `Observe` → 终态判定/排 wake → 仅在真的排出 wake 时请求 drain。
- sweep 与 CLI/API 的 `reconcileParkedTurnSettlement`（dispatch-before-park 修复）都调用它；两份宿主实现从 ~35 行降到 ~12 行。
- 行为修正：非终态记录不再触发 drain；CLI 与 API 在排 wake 失败时都不 drain（此前 CLI 会 drain）。

### S7c 会话级入口收敛

`backend/internal/supervision/parked_reconcile.go` 新增 `ReconcileParkedSession`

- 扫描某父会话的全部 durable 挂起记录，逐条走 `ReconcileParkedTurn`；`RootScopeID` 覆盖保证嵌套 lead 的 supervision scope 不被记录自带值改写。
- 6 处终态投影入口（CLI host ×2、CLI registry、API batch projector、API runtime-support、API team-obligations）统一改调它；各入口原有 drain 时机不变（`Drain` 钩子留空）。
- `ScheduleSettledTurnWakeWithResolvers` 不再是生产入口，只作为测试/兼容包装保留。
- 删除无任何调用者的 batch-only `ScheduleSettledTurnWake`（-15 行）。

### S7d 删除第二套结算调度入口

- 删除 `ScheduleSettledTurnWakeWithTeams` / `ScheduleSettledTurnWakeWithResolvers`（会话级扫描的另一套实现）。
- 10 处测试调用迁移到 `ReconcileParkedSession`；生产代码此前已全部改用该入口。
- 结果：会话级只剩 `ReconcileParkedSession`，记录级只剩 `ScheduleSettledTurnWakeForRecord`，不再存在“两条扫描语义”（first-episode vs all-records）。

### 新增回归测试

- `backend/internal/subagentbatch/obligation_resolver_join_test.go`：单一 `Join` 的 strict / settle 两种读法、缺失 batch 跳过 vs 阻塞、缺失 child 双阻塞、零义务、pending batch、progress 复用。
- `backend/internal/subagentbatch/obligation_resolver_matrix_test.go`：19 例 kind × 状态矩阵，四路读法一致。
- `backend/internal/supervision/settled_sweep_test.go`：只对全终态记录排 wake，非终态不打扰，drain/observe 钩子各调用一次。
- `backend/internal/supervision/parked_reconcile_test.go`：单记录对账的观察/排 wake/drain 条件与幂等；会话级扫描只唤醒本会话的终态记录，root scope 覆盖生效。 
- `backend/internal/supervision/settled_turn_wake_delivery_test.go`：子行已 delivered、digest 为空时，结算 wake 仍以账本 `ResumeContext` 投递一次续跑，并在接受后消费 durable wake 行；`TestSettlementWakeIsLevelTriggered` 固定"consumed settlement 可重排、event wake 仍抑制"。
- `backend/internal/supervision/resume_cohort_test.go`：身份完整性、cohort 表示、缺失/多余/非终态子行全部拒绝。
- `backend/internal/supervision/resume_results_test.go`：物化器的身份/终态/条数/ID 全链路拒绝路径。
- `backend/internal/supervision/resume_prompt_test.go`：batch-only 不调用读取器、child cohort 未物化不关闭闸门、身份缺失拒绝。
- `backend/internal/api/runtimeapi/supervision_resume_results_test.go`：API 结果回执门要求完整 park 身份与全终态 cohort。
- 同步修正 `TestAPIResumeMarkerFailureSchedulesMarkerOnlyRetry` 的 resume fixture：补齐 `Obligations`（新契约要求完整 cohort 才允许关闭闸门）。

---

## 7. 验收

- `go test ./internal/subagentbatch/... ./internal/supervision/...` 全绿。
- 新增用例：
  - 子行已 delivered/seen、digest 为空时，结算 wake 仍投递一次续跑；
  - finalized 缓存（无 `SuspendedTurnID`）+ 匹配挂起记录 → 宿主 `AdoptSuspension` 投影为 `Parked` → 同一 turn 续跑；
  - finalized 缓存 + 无匹配挂起 / 无 turn 身份 → `NotifyOnly`。
- 现场复现：3 个子代理全部成功且父代理已 finalize 缓存 → 10s 内同 turn 续跑。

---

## 7.1 本轮验证记录

环境：Windows，Go 1.27.1；因 C: 空间不足，测试使用 `GOCACHE=F:\go-cache`、`GOTMPDIR=F:\go-tmp`。

| 命令 | 结果 |
|------|------|
| `go test ./internal/subagentbatch/... ./internal/supervision/... -count=1` | 全绿（subagentbatch ~1.1s，supervision ~10s） |
| `go test ./internal/api/runtimeapi/ -run 'Supervision\|Parked\|Wake\|Obligation\|BatchProjector\|Resume\|Subagent' -count=1` | 通过（约 50–85s，随 -run 集合） |
| `go test ./cmd/aicli/commands/ -run 'Supervision\|Parked\|Wake\|Obligation\|Resume\|Batch\|Subagent' -count=1` | 通过（约 18–25s） |
| `go vet ./internal/subagentbatch/... ./internal/supervision/... ./internal/api/runtimeapi/ ./cmd/aicli/commands/` | 通过 |

## 8. 防复发规则

1. 一个不变量只能有一个执行点；新增补偿必须先删一个旧补偿。
2. 读路径禁止写状态（`AdoptSuspension` 类"读时修"是症状，不是方案）。
3. 宿主只做 I/O，不做判定。
4. 每个 gate 必须回答"谁负责最终投递"；答不上来就是丢边沿点。
5. 状态迁移只允许 CAS；状态枚举不允许"缓存说 A、账本说 B"的合法组合。

---

## 10. 架构简化账本（结构 vs 补丁）

### 10.1 已完成的结构性收敛

| 收敛 | 之前 | 现在 | 证据 |
|---|---|---|---|
| 义务判据 | settle / strict / progress 三套循环 | 一个 `JoinTurnObligations` | `obligation_resolver.go` |
| 结算扫描 | CLI/API 两份循环 | 一个 `SweepSettledParkedTurns` | `settled_sweep.go` |
| park 后对账 | CLI/API 两份实现 | 一个 `ReconcileParkedTurn` | `parked_reconcile.go` |
| 终态投影入口 | 6 处各自排 wake | 一个 `ReconcileParkedSession` | 6 个宿主文件已改调 |
| 结算调度入口 | 3 个会话级函数（含 first-episode 语义） | 1 个 `ReconcileParkedSession` + 1 个记录级原语 | `settled_turn_wake.go` |
| 自检层 | `wake_self_check`（~900 行含测试，默认关） | 已整层删除 | `wake_root_digest.go` 保留通用读 |
| 结果包 + prompt | CLI 212 行 / API 112 行 | 72 / 80 行，共享物化器与 prompt 构造 | `resume_results.go`、`resume_prompt.go` |
| 死代码 | batch-only `ScheduleSettledTurnWake` | 已删除 | `settled_turn_wake.go` |

生产入口收敛为：

```
终态投影(6) ─┐
post-park   ─┼─> ReconcileParkedSession / ReconcileParkedTurn ─> ScheduleSettledTurnWakeForRecord
周期 sweep  ─┘
```

### 10.2 属于修复、不是简化

- **S3** 结算 wake 由账本驱动：解决空摘要丢投递。
- **S5** API 结果消费闭环：解决 `retry_exhausted` 永久 parked。
- **S6** 墓碑豁免：解决一次 `NotifyOnly` 后同 epoch 不可唤醒。
- **S6b** 5 分钟维护节拍：解决 10 分钟/被 agent store 门控的及时性。

这些让 parked 不再发生，但没有减少状态副本，不能算结构简化。

### 10.3 结构性剩余与代价

| 目标 | 收益 | 代价/风险 | 前置 |
|---|---|---|---|
| **S9 单聚合/Store 门面** | 调用方只依赖一个读写边界；后续 S8 变成机械替换 | 需迁移所有读写点；短期 LOC 不降反升 | 无 |
| **S8 物理合表**（pending / delivered / claims） | 少 3 张表、少 3 套去重键 | schema 迁移、双写回滚、历史数据、TTL/GC | 建议先 S9 |
| **删除可选层**（self-check 默认关、retry epoch、legacy wrappers） | 少整层触发与配置，概念最少 | 影响 opt-in 行为，需产品确认 | 无 |

### 10.4 判断

- 控制面（谁在什么时机做什么）已经收敛为一条路径，**这部分是真简化**。
- 数据面（状态存在哪、有几份）完全没有动，**这部分仍是复杂度的根**。
- 继续在控制面加 helper 已属于打补丁；下一步必须先选 10.3 的一个目标，否则只是换地方堆代码。

---

## 11. 净删除：移除 turn-end self-check 层（2026-12-06）

- 删除 `wake_self_check.go`（502 行）、`wake_self_check_test.go`（322 行）、API `wake_self_check_test.go`（74 行）；通用 `RootDigest` 保留到 `wake_root_digest.go`。
- 删除 `WakeSchedulerConfig.SelfCheckPerWindow`、`Config.WakeSelfCheckPerWindow`、`selfChecks`/`maxSelfCheck`、CLI/API `selfCheckSupervisedParent` 与 dispatch 旁路、相关配置测试。
- 理由：默认 0（关闭）；它是预算耗尽时的显式旁路，已被默认 5 分钟维护 sweep + 下一预算窗口取代。删除后触发从 4 类降为 3 类：终态投影 / run-end / 周期 sweep。
- 净删除约 900 行（含测试）+ 1 个配置项 + 1 个预算旁路。

---

## 12. 下一步：单表状态机（S8，未开始）

目标：一行 `parked_turns` 取代 4 份状态，删除 `wake_pending` / `wake_delivered` / `resume_claims`、dispatcher 队列、retry epoch、多套 key。

```
parked -> wake_ready -> claimed -> submitted -> consumed -> settled
```

迁移步骤（每步可回滚）：

1. **已完成（2026-12-06）** 新表 `parked_turn_states` + 六态枚举 + `next_attempt_at`，与旧表双写；旧路径仍权威、行为不变。
   - `parked_turn_state.go`：`ParkedTurnState`（parked / wake_ready / claimed / submitted / consumed / settled）、`ParkedTurnStateStore` 投影接口、`GetParkedTurnState` / `ListDueParkedTurns` / `UpdateParkedTurnState`。
   - 迁移 v8 创建表并从 `turn_suspensions` 回填，升级前已存在的挂起记录立即可见。
   - 同步点：`ParkTurnSuspension`、`ParkTurnSuspensionIfMatch`、`ClearTurnSuspension`、`ClearTurnSuspensionIfMatch`、`SettleTurnSuspension`、`BumpUnconsumedSettlementRetry`、`MarkTurnResultsConsumedIfMatch`。
   - `ReconcileParkedTurn` 在真的排出 settlement wake 时把 `parked -> wake_ready`（CAS：已 consumed/submitted 的记录不会被 sweep 重新拉回可运行态）。
   - 测试：投影随 park/clear、重 park 重置、settlement retry 推进 epoch/attempt、due 查询只取到期行、wake_ready 的 CAS 守卫。
2. **已完成（2026-12-06）** 影子读：同一事件分别用旧/新投影，只记录差异，不改变行为。
   - `parked_turn_shadow.go`：`ReconcileParkedTurn` 把 legacy 的 `scheduled` 决定与投影状态分类比对，计数并按 reason/state 限流告警。
   - 分类：`scheduled_but_parked`、`armed_but_not_scheduled`、`missing_projection`。
   - `ResumeAdmissionService` 的 claim / mark-submitted / release 同步投影 `claimed` / `submitted` / `wake_ready`；投影侧 CAS 保证 submitted 不回退、consumed 不被 sweep 重新拉起。
   - 观测入口：`ParkedTurnShadowStats()` 返回 comparisons / mismatches。
   - 切读门槛：现场运行至少一个完整窗口，mismatch 为 0（或全部可解释）后才进入步骤 3。
3. **部分完成（2026-12-06）** 读切换（工作集索引）：
   - `SweepSettledParkedTurns` 改为通过 `ListParkedTurns` 取工作集（除 settled 外的全部状态），再按 identity 载入挂起记录。
   - 工作集与旧全量扫描保持一致（含 consumed/submitted 的孤儿记录）；`MarkParkedTurnWakeReady` 的 CAS 保证已消费记录不会被重新拉起。
   - 没有投影接口的 store 仍回退 `ListAllTurnSuspensions`，行为不变。
   - 测试证明工作集来自投影且与旧扫描一致，consumed 记录不会被 re-arm。
   - **已加第二道栅栏**：admission 在 `Claim` 前读投影的 `submitted_at` / `consumed`，命中即拒绝；投影开始承担 exactly-once 语义（旧 claim 行仍双写，用于 stale recovery 和回滚）。
   - **尚未切换**：wake 投递、delivered、retry 仍走旧表；删除 `resume_claims` 前必须把 stale recovery 迁到投影并删除旧 claim 写入。
4. **已完成（2026-12-06，仅 `resume_claims`）** 删除第一张状态表：
   - 迁移 v13 `DROP TABLE supervision_resume_claims`。
   - `Claim` / `MarkSubmitted` / `Release` / `RenewClaim` / `LookupClaim` / `RecoverStaleClaims` 全部走 `parked_turn_states`：`claimed_by` 是 fence token，`attempt` 是重试计数，`claimed_at` 是租约。
   - stale recovery：`ListStaleParkedTurnClaims` + parent 证据，已开始 → `submitted`，未开始 → `wake_ready`。
   - 删除 `sqlite_resume_claim.go`、Store 的 9 个 claim 方法、证据感知恢复层、claim 指标查询及对应测试。
   - 投递与 settle/re-park 竞态：目标行已删除、claim 已清空或仍是同一 holder 时，submit/release 按幂等成功处理；只有竞争 holder 才报 fence lost。
   - 这是本次迁移第一次净删除：约 −900 行（含 419 行 claim store 实现）、−1 张表。
   - 仍未删除：`wake_pending` / `wake_delivered` 仍承载事件 wake 与结算投递；删除它们需要投递路径迁移。

5. **已完成（2026-12-07）** 结算投递迁移为投影唯一路径：
   - `ReconcileParkedTurn` 只置 `wake_ready`/复用 `consumed`，不再插入结算 `wake_pending` 行；没有投影的存储直接跳过结算（不再回退到 wake 行）。
   - consumer 每次 drain 直接合并 `BuildProjectionSettlementWakes` 的 transient wake；`claimTransientDelivery` 用投影 CAS 串行化，`MarkParkedTurnDelivered` 关闭通知型投递。
   - 删除：`ScheduleSettledTurnWakeForRecord` / `scheduleSettledTurnWakeRecord`、`SettledSweepHost.Scheduler`、`settled_turn_wake_delivery_test.go`、未被调用的 admission 交付方法。
   - 测试改为断言投影状态与投递次数；CLI/API 结算断言不再依赖 wake 行。
   - 未完成：事件 wake 仍走 `wake_pending`/`wake_delivered`，两表尚未删除；下一步迁移事件 wake 后才能删表。

6. **待做：事件 wake 交付账本迁移**。`supervision_wake_delivered` 不是可直删的死表，它同时承担：
   - 事件 replay 栅栏（`FilterDeliveredWakes`、`InsertWakePending` 的 delivered 检查）；
   - 投递消费指标（`sqlite_resume_metrics` 按 `consumption` 聚合）；
   - 保留期清理（`PruneWakeDelivery`）。
   删除前提：把这三件事迁到 notification 行（`wake_notify_key` + `wake_delivered_at` + consumption/reason），并让每个 wake 生产者绑定 notification id；无通知的 wake（后台任务等）必须先有归属，否则会静默丢幂等或指标。完成后再 drop 表，并把 `wake_pending` 的事件族一起迁走。

验收：

- 同一 turn 只允许一行；重复终态事件不产生第二行。
- 崩溃恢复只依赖 `state + attempt + next_attempt_at`。
- 现有 S1 矩阵与宿主测试全绿，且新增“旧/新投影一致”测试。

---

## 9. 本轮未做（明确遗留）

- G5 的 reconciler 门控本身仍在（无 agent store 时不建 reconciler）；默认 5 分钟节拍已提供兜底，彻底删除该层属 S7。
- G7/G8/G9 属结构性收敛（入口/存储/宿主），建议在 S1 矩阵测试之后按阶段推进。
- G10/G11/G12 需要跨宿主/存储改动，单独立项。
