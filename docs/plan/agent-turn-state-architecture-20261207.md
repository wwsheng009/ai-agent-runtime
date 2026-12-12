# 父子 Agent 状态与恢复架构设计

- 状态：**替代** `supervised-turn-suspension-and-agent-task-control-plan-20260923.md` 与 `multi-agent-parked-turn-gap-and-simplification-20261206.md` 中关于唤醒/恢复的部分
- 日期：2026-12-07
- 实施修订：2026-12-12，见 §9；原文的单行/纯进程内调度是目标形态，不能作为当前代码已完全收敛的声明。冲突时以 §9 和 [当前协调契约](../architecture/agent-coordination-contract.md) 为准。
- 范围：父 turn 挂起、子 agent 终态、恢复投递、结果消费、崩溃恢复
- 非范围：子 agent 内部 ReAct 循环、provider 路由、UI 通知样式
- **后续统一补充**：完整子执行生命周期、ExecutionID 父子关联、scheduler unavailable、取消/失败/超时收敛见 [agent-execution-lifecycle-unification-20261209.md](agent-execution-lifecycle-unification-20261209.md)。原文中“子任务/子 agent 状态不收敛”仅适用于恢复状态第一阶段，不再视为最终架构。

---

## 1. 问题陈述

当前系统的核心缺陷不是表多，而是**同一个事实有多个写者和多个读者，且没有唯一的状态转移函数**。

一次「父 turn 可以继续了」被拆成四份持久状态：

| 事实 | 当前存放 |
|---|---|
| 父 turn 还挂着 | `turn_suspensions` |
| 恢复进行到哪 | `parked_turn_states` |
| 有一条投递要发生 | `supervision_wake_pending` |
| 投递发生过了 | `supervision_wake_delivered` |
| 谁拥有这次恢复 | `supervision_resume_claims`（已删）+ wake 租约 |

由此产生：

- 每次状态变化要写 2–4 处，任何两处之间都可能不一致；
- 每个读者都要写 fallback（投影没有就读旧表、wake 没有就看 notification）；
- 为保证「只恢复一次」，在每一层各做一套去重：notify key、dedup key、claim key、projection 状态；
- 崩溃恢复要扫描多张表并对账，恢复逻辑本身成为新的故障源。

**根因：把「投递尝试」当成了状态来持久化。** 投递是调度行为，不是领域状态；它不应拥有自己的队列表、账本和租约状态机。

---

## 2. 第一原则

1. **只持久化事实（facts）**：已经发生且不可变的事情。
2. **状态（status）是从事实推导的单行结论**，每个聚合一行，一次 CAS 转移。
3. **投递调度尽量在进程内**：崩溃后从事实重新推导；跨重启的投递去重与有限扫描公平性允许保存 receipt / 独立轮转序号，但不得把它们当成第二份子执行或完成事实。
4. **一个聚合一个写者**：同一 session 同一时刻只有一个进程写（单写者边界）。
   - 锁的粒度是 **session**，不是数据库、不是全局进程互斥；
   - 禁止 `BEGIN EXCLUSIVE`、`locking_mode=EXCLUSIVE`、或跨 turn 持有的全局写锁；
   - 具体形态见 §5.1「会话级租约」。
5. **读者只有一条路径**：不存在「A 表没有就读 B 表」的 fallback。
6. **一次领域转移一个原子边界**：同库的 receipt 与状态/计费应在同一事务；跨父历史与控制库的提交缺口必须显式暴露，不能靠多次无保护写入假装原子。

判断标准（替代「删了几张表」）：

> 一个领域事实是否有唯一权威、明确 CAS/事务边界和可验证的失败语义？不能以“只写一行”代替幂等回执与活性保证。

---

## 3. 领域模型

### 3.1 聚合：ParkedTurn

一行代表一个父 turn 的当前恢复状态。表沿用 `turn_suspensions`，语义重定义。

| 字段 | 类别 | 说明 |
|---|---|---|
| `turn_id`, `session_id`, `root_scope_id`, `episode_id` | 身份 | 聚合键 |
| `obligation_ids`, `obligation_policies` | 事实 | 派发时写入，只追加；终态由 obligation 自身记录 |
| `parked_at`, `epoch` | 事实 | 等待阶段与结果分段身份；消费重试或新义务推进分段，不能单独用 epoch 代表全部幂等 |
| `results_consumed` | 事实 | 完整结果包持久进入父历史后的精确确认，不是模型已完成处理 |
| `status` | 状态 | `parked / delivering / running / needs_attention / done` |
| `lease_owner`, `lease_until` | 调度 | 只在 `delivering` 有意义 |
| `attempt` | 计费事实 | 已接受的结果恢复次数，跨普通 repark 保留；拒绝、run end、attention 不收费 |
| `attention_generation` | 身份 | 新义务/重新派发推进，普通 repark 不推进 |
| `sweep_seq` | 调度 | 独立的 durable 扫描轮转序号，不是进度、version 或完成证据 |
| `resumed_at`, `completed_at` | 事实 | 审计与幂等 |
| `version` | 并发 | 所有 CAS 的比较值 |

**状态机：**

```
parked ──StrictJoin / TryLease──▶ delivering ──Accepted──▶ running
parked ◀──Owner-fenced LeaseExpired / Rejected────────── delivering
running ──RunEnd + strict terminal + exact consumption──▶ done
running ──RunEnd + terminal but unconsumed──────────────▶ parked (epoch + 1)
```

另有异常决策支路：`parked/needs_attention → delivering → needs_attention`。它归还控制权但不证明 required 义务终态，也不证明结果消费；事实修复后仍可走正常结算。

转移表：

| From | To | Guard | 写入 |
|---|---|---|---|
| parked / needs_attention | delivering | 结算：required 全终态；决策：异常需返回。两者均需 admission、lease 空闲与精确 CAS；消费不是投递前提 | claim CAS |
| delivering | running | host 接受 prompt | 1 行 |
| delivering | parked | 未接受的拒绝或 lease 过期；不收费 | owner fence |
| delivering | needs_attention | attention prompt 已被接受；固定 generation 回执 | 同库事务 |
| running / needs_attention | done | run end + required 严格全终态 + 精确结果消费，无新 obligation | 完成 CAS |
| running | parked | 全终态但未消费且预算未耗尽时重试；新义务由 park/append 入口形成新分段。健康在途义务不会仅因 run end 强制结算 | CAS / 原子 park |
| done | — | 终态；按保留策略删除 | — |

**不变量：**

- **I1**：同一 `(turn_id, epoch)` 至多一个 `delivering` 租约。
- **I2**：`status=delivering` 时 `lease_owner/lease_until` 必填；其他状态必须为空。
- **I3**：`done` 不可回退；重新挂起必须开新 epoch。
- **I4**：`obligation_ids` 只追加；追加必须通过 `version` CAS。
- **I5**：任何读者的 `ready` 结论都来自同一个 `DeriveReadiness` 函数。
- **I6**：未接受的投递失败不修改义务/消费/attempt；已接受后的 bookkeeping error 不允许立即重复提交。
- **I7**：unknown / read error 在完成判定中 fail closed，在决策恢复中可返回；不能让安全门禁变成永久静默等待。

### 3.2 事实：Obligation

子任务的终态**不在** turn 行里重复存储，而在子任务自己的持久记录里：

- 批次：`subagent_batches` / `subagent_tasks`
- 子 agent session：`agent_sessions`（或现有 session 状态）
- team：`supervision_team_edges`
- background job：job 行

turn 只保存 obligation id 列表。`DeriveReadiness` 读取这些行，得出：

```go
type JoinVerdict struct {
    Total, Terminal, Pending int
    Missing, Unresolved      bool
    Ready                    bool // 严格模式：required 全部终态且 results_consumed
}
```

`JoinVerdict` 是**纯函数**，不允许写库、不允许发通知、不允许看 wake 表。

### 3.3 通知

`supervision_lifecycle_notifications` 只用于 UI 与审计：

- 不参与恢复判定；
- 不作为投递队列；
- 不写 `delivery_state` 的唤醒语义；
- 未读数、已读、关闭是独立的用户态。

### 3.4 收敛边界（重要）

本设计收敛的是**父 turn 的恢复状态**，不是所有 agent 的运行状态。

| 状态域 | 当前权威 | 本设计是否收敛 |
|---|---|---|
| 父 turn 挂起/恢复 | `turn_suspensions` | **是**（单行状态机） |
| 批次/任务 | `subagent_batches` / `subagent_tasks` | 否，作为事实保留 |
| 轻量子 agent | 子 agent session 行 | 否 |
| team | `supervision_team_edges` | 否 |
| background job | job 行 | 否 |
| 执行租约/心跳 | `supervision_execution_runs` | 否，只提供 liveness |
| UI 通知 | `supervision_lifecycle_notifications` | 否，只读投影 |

原则：**收敛读边界，不强行合并写模型。** 子任务存储的差异是领域差异，不应为了“一张表”把它们揉在一起；但父 turn 只能看到一种状态视图。

#### ObligationView（唯一读契约）

每个 resolver 把自己的行映射成：

```go
type ObligationState string

const (
    ObligationPending   ObligationState = "pending"
    ObligationRunning   ObligationState = "running"
    ObligationSucceeded ObligationState = "succeeded"
    ObligationFailed    ObligationState = "failed"
    ObligationCanceled  ObligationState = "canceled"
    ObligationTimedOut  ObligationState = "timed_out"
    ObligationOrphaned  ObligationState = "orphaned"
    ObligationUnknown   ObligationState = "unknown"
)

type ObligationView struct {
    ID, Kind                       string
    State                          ObligationState
    Terminal                       bool
    ErrorClass, ErrorCode, Summary string
    ResultRef                      string
    UpdatedAt, LastProgressAt      time.Time
}
```

- `JoinTurnObligations` 只消费 `[]ObligationView`；
- 终态集合统一为 `succeeded/failed/canceled/timed_out/orphaned`；
- `pending/running` 为非终态；`unknown` 在严格读中阻塞；
- 各 kind 的原始状态到 `ObligationState` 的映射必须在 resolver 内完成，**不允许调用方比较字符串**。

#### execution_runs 的优先级

`supervision_execution_runs` 是 **liveness 账本**（owner lease、heartbeat、progress deadline），不是 ownership 账本：

- obligation 的终态以 batch/task/session/team/job 行为准；
- execution run 只用于判断“还活着/已失联”；
- 只有 ownership 行缺失而 run 行存在时，才由 run 推导 `orphaned`；
- 禁止两处都写终态：run 标记 orphaned 后，必须由 ownership 层收敛出终态。

#### 取消与终态归属

- 父/用户 cancel 写 ownership 行（batch/task/session/team/job），不直接写 turn；
- ownership 行终态后触发 `Nudge`；
- turn 不复制子任务的错误字段，只保留 `ObligationView` 引用；
- 所有 kind 的终态必须幂等，重复写不改变结果。

#### 仍然存在的多存储

这不是遗留，而是边界：子任务有各自的领域状态。代价是 resolver 必须保持同一套终态映射；收益是父 turn 只有一个恢复状态机。若未来继续合并，先合并重叠最大的 `agent_session` 与 `execution_runs`，不要先动 batch。

---

## 4. 父子 Agent 同步沟通机制

### 4.1 设计原则

父子之间**没有直接 RPC**。所有沟通通过两类东西：

1. **持久事实**：子任务状态、输入、结果；
2. **一条恢复边**：父 turn 的 lease 与 resume 注入。

这样父 turn 可以在任意时刻崩溃/重启，恢复只依赖事实。

### 4.2 完整时序

```
父 turn
  │ 1. subagent_spawn（异步）
  │    写 child run/task + 返回 batch handle
  │
  │ 2. 父 turn 结束前 Park
  │    turn_suspensions: status=parked, obligations=[...], epoch++
  │
  ▼
子 agent（同进程 goroutine）
  │ 3. 执行，写自己的终态（batch/task/session 行）
  │ 4. 调用 TurnResumeService.Nudge(turn)
  ▼
TurnResumeService（进程内，单写者）
  │ 5. 读聚合 + DeriveReadiness（纯函数）
  │ 6. CAS parked→delivering（version + lease）
  │ 7. 从事实构建 ResumeContext（终态 rollup）
  │ 8. host.InjectResume(same turn, epoch)
  │ 9. 接受→running（精确 receipt 至多计费一次）；未接受→parked（不收费）
  ▼
父 turn 继续（同一 turn_id / episode_id）
  │ 10. 消费子结果（subagent_wait 或 resume prompt 自带 rollup）
  │ 11. 完整结果包持久进入父历史后，按捕获的精确 identity 标记 results_consumed
  │ 12. turn 结束：CompleteTurn
  │     required 全终态且精确结果已消费 → done
  │     条件未满足 → 保留等待 / 重挂起 / needs_attention，不得伪完成
```

### 4.3 同步等待（subagent_wait）

`subagent_wait` 是**观察**，不是调度：

1. 直接读子任务事实；
2. 未终态则按 timeout 阻塞/轮询；
3. 返回终态结果不自动确认整组消费。只有无截断、无来源错误且覆盖该分段全部 required 结果的结果包，在父历史持久化成功后，才按捕获的精确 identity 写消费回执。
4. 子集、进度或空结果不能 ACK 整组。`Nudge` 可在严格全终态后投递结果恢复，也可在异常时归还决策权；前者不要求事先消费，最终 `Complete` 才检查消费门禁。

不引入 wait 专用队列表。

### 4.4 恢复注入

host 必须实现同一 turn 的 resume：

```go
type ResumeInjector interface {
    InjectResume(ctx context.Context, turnID, episodeID string, epoch int64, rc *ResumeContext) error
}
```

- 接受 = 宿主已持久接受 prompt，而非仅进入内存队列；直接 settlement 投递通过精确 delivery receipt 至多计费一次；
- 拒绝 = 明确未接受，释放本次 lease 回退 `parked`，不改变 `attempt`；
- 已接受但 marker/receipt 出错 = 保留接受语义并返回错误，不允许立即走 fallback 再提交一次；
- 超时/崩溃 = owner fence 与 lease 过期后重试（at-least-once）；接受与跨库回执之间的缺口见 §9。

### 4.5 崩溃恢复

启动或周期扫描：

```sql
SELECT * FROM turn_suspensions
WHERE status='delivering' AND lease_until < now
```

逐行通过 owner fence 释放 `delivering → parked`，不修改 `attempt`，再重新判断 `Nudge`；恢复旧 lease 不是一次新交付。

- 不扫描 wake 表；
- 不把旧 wake delivered 账本当成完成证据；
- 当前实现仍使用聚合 lease、delivery accounting 与 attention receipt，不能声称纯进程内调度已全部落地；
- epoch 只是精确分段身份的一部分；attention 还按 generation 与异常键去重，不能声称 epoch 能吸收所有崩溃重复。

### 4.6 部分完成汇报（增量驱动）

目标：父 turn parked 期间，**部分**子任务终态时也让模型看到结果并决策，而不是等全部终态。

采用**双路径**：边缘触发负责及时，周期巡检负责兜底。

**主路径（边缘触发，默认延迟 ≤2s）**

- 任一 obligation 终态写入后立即调用 `ReportPartial`：
  - `failed / timed_out / orphaned / canceled`：**0 延迟**，立即汇报；
  - `completed`：2 秒 debounce，合并同一瞬间的多个完成；
- 若距离上次部分汇报 < 30 秒，成功类 delta 合并到下一次；失败类不受此限；
- 全部 required 终态时，partial 让位，立即走 settlement resume。

**兜底路径（周期巡检，默认 5 分钟）**

- 重算 `TerminalDelta = 终态集合 − reported_obligation_ids`；
- 非空 → 说明边缘丢了（投影失败、进程重启、事件丢失），补发一次部分汇报；
- 全部终态 → 补发结算 resume；
- 同时检查 lease 过期、长时间无 delta、重试预算。

不触发：

- 没有新增终态（同一批结果不重复汇报，边缘和巡检共用 watermark）；
- 全部 required 已终态（partial 让位）；
- 父正在运行/等待窗口内。

状态与幂等：

- `turn_suspensions` 增加 `report_seq`、`last_report_at`、`reported_obligation_ids`；
- 汇报投递成功后一次 CAS：`report_seq++`、`last_report_at=now`、并入 delta；
- **不改 `status`、不改 `epoch`、不清记录、不置 `results_consumed`**；
- 父 turn 结束仍按原记录 re-park（同 epoch，不重置重试预算）；
- 通知键 = `(turn_id, epoch, report_seq, delta_hash)`，接受后推进 watermark；接受与 watermark 写入之间存在崩溃缺口，不能承诺任意故障下都不重放。

`ResumeContext` 语义：

- `Terminal=false`、`Partial=true`、`PendingCount>0`；
- `NewlyTerminal[]`：本次新增终态项及结果摘要；
- `Failures[]`：累计失败项；
- prompt 明确写「这是进度汇报，不是最终完成」，并给出可行动作：
  - 继续等待（结束本轮即可，turn 仍 parked）；
  - `subagent_cancel` / `subagent_close` 收敛某个子任务；
  - 基于部分结果继续（不结束整个 turn）。

失败优先：

- `failed / timed_out / orphaned / canceled` 终态属于高信号，**跳过 debounce 立即汇报**；
- 其余成功终态按合并窗口汇报。

与现有机制的关系：

- 取代通用的 `wait_feedback`「still waiting」：有 delta 时发增量汇报，无 delta 时才在长静默后发一次无进展提示；
- `progress_check`（opt-in）保留，用于「有活跃 batch 但还没有任何终态」的场景；
- 结算路径不变：全部终态后才允许 `done`。

### 4.7 幂等边界

- settlement / 消费回执绑定 session、turn、episode、parked-at、epoch 及对应 obligation cohort；不能用 episode-only 或旧回执确认新分段；
- attention claim 使用精确快照，接受回执按 generation / 异常键持久去重，普通 repark 不开启新的异常投递预算；
- partial 继续使用独立 delta / watermark，attention 不替代部分结果汇报；
- 接受与跨库存储确认之间的故障可能造成 at-least-once 重放，不承诺模型执行或业务副作用 exactly-once；重复输入本身也不是副作用幂等证明。

---

## 5. 写者 / 读者矩阵

| 数据 | 写者 | 读者 |
|---|---|---|
| `turn_suspensions` 状态/租约 | `TurnResumeService`（Nudge/Complete/RecoverExpired/Sweep/Release） | 服务、host、sweep |
| `turn_suspensions` 行创建 / 显式 abandon | host/loop 的 park 入口与 `actor_abandon` | 同上 |
| `obligation_ids` | host park/append 的原子 helper（`AppendTurnSuspensionObligation`，版本 CAS） | `DeriveReadiness` |
| 子任务终态 | 子任务自身 | `DeriveReadiness`、`subagent_wait` |
| `results_consumed` | 完整结果包持久化后的精确 receipt（不是普通 run end） | `Complete` 消费门禁 |
| `turn_attention_receipts` | attention 接受回执事务 | attention claim / 去重，不参与终态证明 |
| `sweep_seq` | `TakeTurnSweep` 的短事务 | 有限恢复工作集选择，不参与业务完成 |
| notifications | projection（事件） | UI、审计 |

单写者约束的粒度是**恢复状态转移**：服务通过 store 的 CAS / receipt 事务更新 `parked/delivering/running/needs_attention/done`、lease、epoch 与 attempt；host/loop 的创建、追加、重挂起与显式 abandon 是生命周期输入，同样必须遵守 session lease、版本和身份边界。park payload 与状态/lease 重置不能拆成两个无保护写入。

**完成事实没有第二份权威**，不等于恢复不允许读其他表。当前 delivery accounting / attention receipt 用于幂等和预算，`sweep_seq` 用于公平调度；它们不能把 unknown 子任务或未消费结果变成已完成。

### 5.1 会话级租约（已存在）

**粒度**：`session_id`。不同 session 的写者互不阻塞；没有数据库级或进程级全局锁。

**现状（代码已有，不需要新建）**

- 表：`session_actor_leases`，`session_id` 主键，含 `owner_id / owner_kind / pid / hostname / acquired_at / expires_at / heartbeat_at`；
- 入口：`chat.AcquireSessionLease` + `LeaseModeActorScoped`；
- CLI local chat 在 actor 生命周期内持有（stalled/stop 才释放）；
- API 的 mutating 路径（chat / backtrack / checkpoint / connector undo）同样获取；
- 冲突返回 `LeaseConflictError`，TTL 过期可被接管；
- 这是会话级行锁，不是 `BEGIN EXCLUSIVE`，也不是文件锁。

**仍需补齐（S0 的工作，不是重建租约）**

- server 的 `POST /sessions/{id}/activate` 与 send/execute 必须走同一个 `AcquireSessionLease`；只读 `list/get/search` 不获取；
- 管理命令（supervision action、resume 投递）在写之前确认自己持有 lease，否则返回 `session_busy`；
- `auto` 模式在 server 返回 `session_busy` 时不得回落 local；
- 补契约测试：两个 owner 争同一 session 只有一个成功、TTL 过期可接管、不同 session 不互斥、release 后可重入。

**反模式（明确禁止）**

- `BEGIN EXCLUSIVE` / `PRAGMA locking_mode=EXCLUSIVE`；
- 全局 mutex 包住所有 session 的写；
- 再建第二套文件锁/leases 表（避免双权威）。
---

## 6. 旧架构 → 目标架构（不是当前全部删除清单）

| 旧 | 新 |
|---|---|
| `parked_turn_states` 投影 + `turn_suspensions` 双写 | 单行聚合，无投影 |
| `wake_pending` 队列 | 进程内 `Nudge` + lease |
| `wake_delivered` 重放账本 | 精确分段 receipt；attention 独立 generation / 异常键 |
| `wake_claims` 预算表 | `attempt` + `lease_until` |
| `resume_claims` 表 | 聚合行 CAS（已删） |
| `ResumeAdmissionService` 多级恢复 | `TurnResumeService` 一个入口 |
| `WakeConsumer` / `WakeScheduler` | 删除 |
| `ReconcileParkedSession` + `Drain` | `TryResume` |
| notified/delivered 指标 | 聚合计数 + 事件日志 |

---

## 7. 非目标

- 不恢复跨进程 exactly-once；
- 不为多写者设计租约竞争；单写者由宿主保证；
- 不保留 wake 作为通用消息总线；
- 不把 UI 通知纳入状态机。

---

## 8. 验收（架构目标，当前实施见 §9）

1. 完成判定只认聚合身份、obligation 真实终态与精确消费，不依赖 UI 通知；旧 wake 兼容分支是否删除应另行验收，不能由本轮修复推断。
2. 每个领域转移有可验证的 CAS / 原子事务边界；receipt 与同库计数/状态不能无保护地拆写。跨库提交缺口应明确披露。
3. 并发 `TryResume` 只有一个赢家（CAS 测试）。
4. 崩溃后 lease 过期能恢复（至少一次）。
5. 旧分段回执不能确认新义务；普通 repark 保留 attention generation，不能制造无限异常唤醒。
6. `results_consumed=false` 时不得 `done`。
7. 完整删除旧调度器是后续架构收敛目标；当前仍有受限兼容分支，其能力边界必须写明并测试。

---

## 9. 2026-12-12 实施修订：异常必须能归还决策权

### 9.1 本轮修复边界

本轮不是把 §6 的所有旧路径一次性删除，而是修复一个独立的活性缺陷：**完成门禁严格，不意味着异常时父 agent 只能永久 parked**。恢复分为三种输入，不能混为一谈：

| 输入 | 准入条件与作用 | 不允许推断 |
|---|---|---|
| settlement | required 严格全终态，投递结果供父处理 | 子任务结束不等于父任务完成 |
| partial | 新终态 delta，经 debounce / watermark 控制 | 不 ACK 整组、不替代最终消费 |
| attention | 状态缺失/未知、读失败、消费预算耗尽、决策窗过期或某个未终态义务 5 分钟无进展 | 不补预算、不取消子任务、不造终态、不自动 abandon |

attention payload 固定 `Terminal=false`、`Status=needs_attention`，保留可读 sibling 和不可读项的错误类别。`Complete` 仍要求真实 required 终态与精确结果消费；失败、取消等真实终态可解除等待，但不代表父工作成功。`needs_attention` 属于 open work，仍参与后续恢复扫描，事实修复后可以正常结算。

### 9.2 持久化与幂等

- migration v17 增加 `attention_generation` 与 `turn_attention_receipts`；claim 绑定 session / turn / episode / parked-at / epoch / version / generation，接受回执绑定捕获的 generation 与异常键。
- 普通 repark 保留 generation；新义务或重新派发推进 generation。迟到接受只记旧回执，不能覆盖新 cohort。异常键不因错误文案、健康 sibling 心跳或扫描时间变化；stall 键只加入已停滞义务的进度锚点。
- 接受回执与同库 attention 状态投影同事务写入；park payload 与状态/lease 重置也在一次原子写入中完成，不能用第二次 reset 擦掉并发新 lease。
- 未接受的投递和过期 lease 恢复不收费。接受后的 bookkeeping error 仍应公告已恢复、保留错误，但不能立即再走通用 critical fallback 重投。
- 结果查询不能用旧结果的终态覆盖 canonical live/unknown execution；已有真实异常终态但没有产出时，应如实返回无结果错误，不能补造成功正文。

### 9.3 扫描活性与宿主生命周期

- migration v18 增加 `sweep_seq` 与索引。SQLite 的 `TakeTurnSweep` 在 resolver/injector 前以短事务轮转有限工作集；顺序为 `sweep_seq / updated_at / session_id / turn_id`，重启后保留顺序。
- 调度轮转不改 version、updated_at、义务进度、lease 或消费事实。已报告异常、忙父 agent 与读失败不能一直占据最早的扫描位置；`ListParkedTurns` 继续只读。其他 store 未实现 `TurnSweepStore` 时保留兼容读接口，但没有此公平性保证。
- CLI 在 admission 与事件持久化装配完毕后独立启动一次即时恢复，此后每 5 分钟扫描；不依赖 ActorRegistry、durable registry 或 reconcile 模式。启动 once，单 pass 使用 15 秒 context，Close 取消并 join，关闭后不重启。
- API 沿用已注入 durable batch store 的恢复/周期扫描入口。两宿主的 maintenance error 不得提前退出并吞掉独立 critical 通知重试。
- `needs_attention_count` 独立计数，不混入 running / done 或纯 parked。

### 9.4 验证与尚存限制

回归覆盖 unknown/read error 保留整组、非终态 attention、并发 claim、普通 repark 去重、新 generation 隔离、接受后 marker 错误、过期 claim 与重启恢复；扫描覆盖重开库后的轮转、事务失败回滚、旧 attention/忙父/读错不饿死后排；CLI 覆盖无 registry 启动、并发 once、Close 取消活动 pass 并 join。

前一阶段记录了核心四包与 CLI 全量、CLI/API 定向恢复测试通过；这不是后续新增混合义务改动的通过证明，本次复验单独记录。此前 API 全量运行存在超时/SQLite 清理失败，不能据定向通过宣称全仓或 API 全量通过。

以下不属于已解决保证：

1. 父历史接受与控制库 receipt 不是跨库原子提交。接受后崩溃或 receipt 不可写，仍可能在过期恢复后重放；不承诺 exactly-once 模型执行或业务副作用。
2. attention receipts 当前无自动 TTL/prune，不能为减表而删除仍需去重的证据；长期保留治理另行设计。
3. 5 分钟是无进展检查窗口，不是投递 SLA，更不是强制取消截止时间；宿主停机、store 故障、积压或长期 admission 冲突仍会延迟恢复。
4. 本轮仅修改代码、测试与文档；不操作现场数据库，不重启目标进程，不修复原 parked 会话。

## 10. 同日续查：混合终态 cohort 的消费闭环

现场出现“父 agent 声明已处理重复通知 → `agent.turn.finished` → 再次 `parent.turn.parked`”时，不能再用“子任务全结束”验收。只读证据显示同一 parked 分段多次接受恢复但 `results_consumed=0`；required job 正文遗漏与 child idle/pending/ready 投影冲突，是该次闭环未完成的直接缺口。

### 10.1 已补齐的实现

| 边界 | 当前实现与验收要求 |
|---|---|
| 整组读取 | CLI/API 通过共享 broker 一次读取 required batch、轻量 child 与 job，模型只指定最后一个 child 也不能遗漏其余义务 |
| job 正文 | typed result 校验 owner/身份/终态/退出码、完整 offset/drain 和 UTF-8；16 KiB 上限加一字节探测，超限或缺前缀不签 receipt；非零退出仍是失败结果 |
| child 投影 | 前后稳定的 versioned lifecycle 与 latest run 围栏，只修正无新执行/交互证据时的 idle/pending/ready，不把 idle 普遍改成成功 |
| 无最终报告 | 仅用精确 completion 引用读取完整 mailbox 记录，标明 `unavailable` 与无已验证最终报告；不是有用委派结果，也不重写取消/失败 |
| 只读终态路径 | 不 reconcile、不触发审批过期、不创建 actor、不懒初始化运行库或 job manager；读失败直接暴露 |
| 消费权限 | 原生私有 receipt 绑定精确 settlement/cohort 及正文摘要；完整渲染正文成功写入父历史后才确认消费，再由 run end 严格汇合 |
| 空数据 | 终态空批次立即 inspect，无空等、无空结果 receipt；旧测试已改为真实 task capsule 与空数据两类独立断言 |

`TestTerminalWaitMixedResultsReleaseTurn` 将取消批次、idle/ready child、三个 required jobs 接入实际结果持久化路径（注入写入回调）与 run-end settlement。完整读取并写入成功才解除挂起；缺失/截断 job、正文篡改、旧 epoch、历史写失败均保持门禁关闭。另有原生/JSON receipt 隔离、alias 深拷贝、复用 child 历史边界以及 CLI/API 无副作用读取回归。

### 10.2 尚未扩大的保证

- job 超过上限时没有分页聚合消费协议；legacy completion 无精确引用、超出有界 mailbox 扫描或 timeout/orphaned 状态不一致仍拒绝补证。
- child 最新 user 边界不是严格 run-body 关联；job-only run-end 保留原兼容行为，本次混合 receipt 不代表全面重写。
- prompt 接受、父历史写入与控制库 receipt 并非跨库原子事务；不承诺 exactly-once。
- 现场仍运行 `2026-12-12T03:27:14Z` 启动的旧二进制；源码与测试不构成部署或原会话恢复证明，不进行现场 DB 清账或进程重启。

### 10.3 最终复验记录（2026-12-12）

最终作业 `job_ref_4941d53af24f` 退出码 0，各阶段独立收集退出码，结果 `repeat=0 core=0 cli=0 api=0`。为避免 Windows 并行链接内存不足，按阶段串行执行，统一 `GOMAXPROCS=2`、`go test -p 1`、`-count=1`（重复组为 `-count=10`）：

| 范围 | 结果 / Go 报告耗时 |
|---|---|
| 交互退出发布、PowerShell 长脚本和 `TestTerminalOutput`，10 次 | PASS，59.125s |
| `internal/background` 全包 | PASS，88.923s |
| `internal/toolbroker` 全包 | PASS，83.404s |
| `internal/agent` 全包 | PASS，33.259s |
| `internal/subagentbatch` 全包 | PASS，7.427s |
| `internal/supervision` 全包 | PASS，5.245s |
| `internal/agentstatus` 全包 | PASS，0.226s |
| `cmd/aicli/commands` 全包，超时预算 600s | PASS，279.413s |
| `internal/api/runtimeapi` 定向恢复组，超时预算 120s | PASS，6.895s |

API 定向组为 `TestAPITerminalWait|TestSessionAgentControllerWait|TestAPICriticalDelivery|TestAPITurnResume|TestPublishTurnResumed|Test.*PartialReport`，不是 API 全包。另有 CLI/API 终态与等待账本定向组通过（2.752s / 18.424s）。没有据此声称全仓测试通过，也未复验此前 API 全包的超时/SQLite 清理故障。

验证过程中遇到的失败没有从记录中抹去：

- 早期并行链接出现 Windows `VirtualAlloc errno=1455`；改为低并发串行复验后 supervision 正常构建并通过。
- 早期 CLI 180s 全包预算耗尽，且两个旧测试将空终态批次当作完整结果；保留生产完整性门禁，拆分空数据 inspect 与真实结果正例，最终全包在 600s 预算内通过。早期 `&&` 后的 API 没有运行，不能作为通过证据。
- 原生 HTTP header timeout 的 `DeadlineExceeded` alias 归因先由确定性测试复现，修正后 guard/取消来源组重复 10 次通过；真实 task/batch/provider deadline 仍保持原归因。
- `background` 全包及独立 10 次组曾重现 PowerShell 关闭后快照仍为 `running`。新增 `TestInteractiveExitPublishedAfterJobTerminal` 在修复前确定性暴露三类终态的发布顺序错误；pipe/PTY 改为先执行原终态转移，再发布退出。修复后确定性测试重复 10 次通过（1.577s），最终长脚本/输出重复组和 background 全包均通过，未放松关闭断言。

以上是当前源码验证，不是部署、真实宿主历史落盘或原 parked 会话恢复证明。未执行原会话数据库清账、人工恢复或目标进程重启；工作区原有未提交内容保留，`install.cmd` 未修改。
