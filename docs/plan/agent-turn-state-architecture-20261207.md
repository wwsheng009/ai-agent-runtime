# 父子 Agent 状态与恢复架构设计

- 状态：**替代** `supervised-turn-suspension-and-agent-task-control-plan-20260923.md` 与 `multi-agent-parked-turn-gap-and-simplification-20261206.md` 中关于唤醒/恢复的部分
- 日期：2026-12-07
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
3. **调度（scheduling）是进程内的**：谁现在去投递、什么时候重试，不落库；崩溃后从事实重新推导。
4. **一个聚合一个写者**：同一 session 同一时刻只有一个进程写（单写者边界）。
   - 锁的粒度是 **session**，不是数据库、不是全局进程互斥；
   - 禁止 `BEGIN EXCLUSIVE`、`locking_mode=EXCLUSIVE`、或跨 turn 持有的全局写锁；
   - 具体形态见 §5.1「会话级租约」。
5. **读者只有一条路径**：不存在「A 表没有就读 B 表」的 fallback。
6. **一次转移一次写**：需要两次以上写的转移视为设计缺陷。

判断标准（替代「删了几张表」）：

> 一个状态转移写了几行？大于 1 就是缺陷。

---

## 3. 领域模型

### 3.1 聚合：ParkedTurn

一行代表一个父 turn 的当前恢复状态。表沿用 `turn_suspensions`，语义重定义。

| 字段 | 类别 | 说明 |
|---|---|---|
| `turn_id`, `session_id`, `root_scope_id`, `episode_id` | 身份 | 聚合键 |
| `obligation_ids`, `obligation_policies` | 事实 | 派发时写入，只追加；终态由 obligation 自身记录 |
| `parked_at`, `epoch` | 事实 | 每次重新挂起递增 `epoch`，作为幂等键 |
| `results_consumed` | 事实 | 父已拿到子结果 |
| `status` | 状态 | `parked / delivering / running / done` |
| `lease_owner`, `lease_until` | 调度 | 只在 `delivering` 有意义 |
| `attempt` | 调度 | 同一 epoch 的投递次数 |
| `resumed_at`, `completed_at` | 事实 | 审计与幂等 |
| `version` | 并发 | 所有 CAS 的比较值 |

**状态机：**

```
parked ──TryLease──▶ delivering ──Accepted──▶ running ──TurnEnd──▶ done
   ▲                     │                                    │
   │                     └──LeaseExpired / Rejected───────────┘
   └────────────────── Repark(new epoch) ◀────────────────────┘
```

转移表：

| From | To | Guard | 写入 |
|---|---|---|---|
| parked | delivering | 必填 obligation 全部终态、`results_consumed`、lease 空闲、`version` 匹配 | 1 行 |
| delivering | running | host 接受 prompt | 1 行 |
| delivering | parked | 投递失败或 lease 过期 | 1 行（attempt+1） |
| running | done | turn 正常结束且无新 obligation | 1 行 |
| running | parked | turn 结束但仍有未终态 obligation，或产生新 obligation（epoch+1） | 1 行 |
| done | — | 终态；按保留策略删除 | — |

**不变量：**

- **I1**：同一 `(turn_id, epoch)` 至多一个 `delivering` 租约。
- **I2**：`status=delivering` 时 `lease_owner/lease_until` 必填；其他状态必须为空。
- **I3**：`done` 不可回退；重新挂起必须开新 epoch。
- **I4**：`obligation_ids` 只追加；追加必须通过 `version` CAS。
- **I5**：任何读者的 `ready` 结论都来自同一个 `DeriveReadiness` 函数。
- **I6**：投递失败不修改事实，只回退状态与 `attempt`。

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
  │ 9. 成功→running；失败→parked(attempt+1)
  ▼
父 turn 继续（同一 turn_id / episode_id）
  │ 10. 消费子结果（subagent_wait 或 resume prompt 自带 rollup）
  │ 11. 标记 results_consumed（单行写）
  │ 12. turn 结束：CompleteTurn
  │     无新 obligation → done
  │     有新 obligation → parked(epoch+1)
```

### 4.3 同步等待（subagent_wait）

`subagent_wait` 是**观察**，不是调度：

1. 直接读子任务事实；
2. 未终态则按 timeout 阻塞/轮询；
3. 终态则返回结果，并在 turn 聚合上写 `results_consumed=true`（一次 CAS）。
4. 如果此时 turn 已 `parked` 且 `JoinVerdict.Ready`，调用 `Nudge` 触发恢复。

不引入 wait 专用队列表。

### 4.4 恢复注入

host 必须实现同一 turn 的 resume：

```go
type ResumeInjector interface {
    InjectResume(ctx context.Context, turnID, episodeID string, epoch int64, rc *ResumeContext) error
}
```

- 接受 = prompt 已进入该 turn 的输入队列；
- 拒绝 = 明确错误，服务回退 `parked` 并 `attempt++`；
- 超时/崩溃 = lease 过期后重试（at-least-once）。

### 4.5 崩溃恢复

启动或周期扫描：

```sql
SELECT * FROM turn_suspensions
WHERE status='delivering' AND lease_until < now
```

逐行 `delivering → parked`，`attempt++`，再跑一次 `Nudge`。

- 不扫描 wake 表；
- 不读 delivered 账本；
- 不依赖 claim 表；
- 重复投递由 epoch 幂等吸收。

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
- 通知键 = `(turn_id, epoch, report_seq, delta_hash)`，崩溃重放不会重复汇报同一批 delta。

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

- `(turn_id, epoch)` 是恢复的幂等键，写进 resume prompt；
- host 在 turn 输入队列按 epoch 去重；
- 模型可能被同一 epoch 唤醒两次（at-least-once），但第二次输入只包含事实 rollup，不重复副作用；
- 跨进程 exactly-once 明确放弃。

---

## 5. 写者 / 读者矩阵

| 数据 | 写者 | 读者 |
|---|---|---|
| `turn_suspensions` 状态/租约 | `TurnResumeService`（Nudge/Complete/RecoverExpired/Sweep/Release） | 服务、host、sweep |
| `turn_suspensions` 行创建 / 显式 abandon | host/loop 的 park 入口与 `actor_abandon` | 同上 |
| `obligation_ids` | host park/append 的原子 helper（`AppendTurnSuspensionObligation`，版本 CAS） | `DeriveReadiness` |
| 子任务终态 | 子任务自身 | `DeriveReadiness`、`subagent_wait` |
| `results_consumed` | `subagent_wait` / resume 完成 | `DeriveReadiness` |
| notifications | projection（事件） | UI、审计 |

单写者约束的粒度是**恢复状态转移**：`parked/delivering/running/done`、lease、epoch、attempt 只能由 `TurnResumeService` 的 CAS 方法修改；行创建（首次 park）与显式 abandon 是生命周期输入，不属于恢复状态机，由 host/loop 在持有 session lease 时写入。

**没有第二张表参与恢复决策。**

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

## 6. 旧架构 → 新架构

| 旧 | 新 |
|---|---|
| `parked_turn_states` 投影 + `turn_suspensions` 双写 | 单行聚合，无投影 |
| `wake_pending` 队列 | 进程内 `Nudge` + lease |
| `wake_delivered` 重放账本 | epoch 幂等 |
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

## 8. 验收（架构级）

1. 恢复路径只读 `turn_suspensions` + obligation 事实，代码中不存在对 wake 表的读。
2. 任一状态转移只有一条 `UPDATE turn_suspensions`。
3. 并发 `TryResume` 只有一个赢家（CAS 测试）。
4. 崩溃后 lease 过期能恢复（至少一次）。
5. 重新挂起开新 epoch，旧 epoch 的投递不能复活。
6. `results_consumed=false` 时不得 `done`。
7. 删除清单中的文件与表全部移除，测试无 fallback 分支。
