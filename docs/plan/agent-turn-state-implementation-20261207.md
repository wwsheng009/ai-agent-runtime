# 父子 Agent 状态与恢复实施文档

配套设计：[agent-turn-state-architecture-20261207.md](agent-turn-state-architecture-20261207.md)

- 目标：把恢复状态收敛为 `turn_suspensions` 单行聚合，删除 wake 队列/账本/claim/投影四套机制
- 原则：单写者、一行一次写、读者唯一、无 fallback、无默认关闭的开关
- 验收：净删除 ≥ 3000 行、表数 −4、恢复路径不再引用 wake 表
- 前置决策：**单写者成立**（同一 session 同一时刻只有一个进程写）
- 实施完成记录（2026-12-07）：S0/S1/S2/S2.5/S3/S4/S5/S6 已落地；实际迁移为 subagentbatch **v12 加 status/lease 列**、**v13 重建 `turn_suspensions` 删旧列**，supervision **v15 删 wake 三表**；恢复入口收敛为 `TurnResumeService.Nudge/NudgeSession/Sweep/RecoverExpired/Complete`。
- **范围修正（2026-12-09）**：上述完成只代表父 turn 恢复状态机完成，不代表完整子执行生命周期已统一。scheduler unavailable、child failed/canceled、agent list 与当前 turn 关联、ExecutionID 唯一状态源等后续实施以 [agent-execution-lifecycle-unification-20261209.md](agent-execution-lifecycle-unification-20261209.md) 为准；在 U0–U4 完成前，不得宣称父子生命周期架构全部完成。

---

## 0. 前置条件（必须先成立）

> **实施记录（2026-12-07）**：S0 审计发现会话级租约**已经存在**：`session_actor_leases`（`session_id` 主键、TTL 续约、`LeaseConflictError`），CLI 用 `LeaseModeActorScoped` 持有，API 的 chat/backtrack/checkpoint/connector 路径也已获取。不需要再建文件锁或第二套表；本轮只修正了文档，未新增租约代码。

在动代码前完成并记录：

1. **写者边界（租约已有，缺的是所有写路径统一获取）**
   - 合法形态 A：TUI 以 `runtime.mode=server` 启动，runtime-server 拥有 session，CLI 只读 + 通过 HTTP 发送；
   - 合法形态 B：TUI 以 `runtime.mode=local` 启动（默认），CLI 拥有 session，runtime-server 只读列表/历史，不 activate、不 send；
   - 禁止：同一 session 同时被 CLI actor 与 server runtime 执行（两个写者）。
   - **现状**：`session_actor_leases` 已经是 session 级租约（`session_id` 主键、TTL 续约、`LeaseConflictError`）；CLI local chat 以 `LeaseModeActorScoped` 持有，API 的 chat/backtrack/checkpoint/connector 路径也已获取。不需要再建文件锁或第二套 leases 表。
   - **S0 工作**：
     - 核对 `POST /sessions/{id}/activate`、send/execute 是否统一走 `AcquireSessionLease`；未接的补上；
     - resume/wake 投递前确认持有租约，否则返回 `session_busy`；
     - `auto` 模式在 server 返回 `session_busy` 时不得回落 local；
     - 补端到端契约测试：两 owner 争同一 session、TTL 过期接管、不同 session 不互斥、release 重入；
     - 禁止 `BEGIN EXCLUSIVE`、`locking_mode=EXCLUSIVE`、全局写锁。
2. **同一 turn 注入能力**
   - CLI：actor 已支持同一 turn 的 resume episode；
   - API：必须有等价入口；没有就先补，不允许退回「新 turn」投递。
3. **基线快照**
   - 备份 `~/.aicli`（或配置的数据目录）SQLite 文件；
   - 记录迁移前 `parked_turn_states`、`wake_pending` 行数，用于对账。

不满足任一条，停止在 S0，不进入 S1。

---

## 1. 目标代码结构

```
internal/subagentbatch/
  turn_suspension.go        ParkedTurn 聚合（替代 TurnSuspension）
  turn_state_store.go       单行 CAS：Get/TryLease/Release/Complete/Append/MarkConsumed
  sqlite_turn_state.go      上述的 SQLite 实现
  obligation_resolver.go    事实读取 + JoinVerdict（纯函数）

internal/supervision/
  turn_resume.go            TurnResumeService：Nudge/RecoverExpired/Complete
  resume_context.go         ResumeContext DTO（保留）
  resume_prompt.go          保留
  projection.go             只写 UI 通知，不调度 wake

cmd/aicli/commands/
  chat_actor_host.go        Park/Complete 调 TurnResumeService
  chat_actor_child_*.go     子终态 → Nudge

internal/api/runtimeapi/
  supervision_batch_projector.go   子终态 → Nudge
  supervision_parked_state.go      turn 状态查询
```

---

## 2. 数据模型与迁移

### 2.1 目标表

沿用 `turn_suspensions`，新增列：

```sql
ALTER TABLE turn_suspensions ADD COLUMN status TEXT NOT NULL DEFAULT 'parked';
ALTER TABLE turn_suspensions ADD COLUMN epoch INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turn_suspensions ADD COLUMN lease_owner TEXT NOT NULL DEFAULT '';
ALTER TABLE turn_suspensions ADD COLUMN lease_until TEXT;
ALTER TABLE turn_suspensions ADD COLUMN attempt INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turn_suspensions ADD COLUMN resumed_at TEXT;
ALTER TABLE turn_suspensions ADD COLUMN completed_at TEXT;
ALTER TABLE turn_suspensions ADD COLUMN report_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE turn_suspensions ADD COLUMN last_report_at TEXT;
ALTER TABLE turn_suspensions ADD COLUMN reported_obligation_ids TEXT NOT NULL DEFAULT '[]';
ALTER TABLE turn_suspensions ADD COLUMN version INTEGER NOT NULL DEFAULT 1;
CREATE INDEX idx_turn_suspensions_parked
  ON turn_suspensions(status, lease_until);
```

删除列（旧语义）：

- `resume_queue`：wake 概念，删除；
- `settlement_epoch`：由 `epoch` 取代；
- `results_retry_count`：由 `attempt` 取代，语义不同（见下）。

`epoch` 与 `attempt` 的区别：

| 字段 | 何时 +1 | 作用 |
|---|---|---|
| `epoch` | 重新挂起（新一批 obligation） | 投递幂等键；旧 epoch 的 resume 失效 |
| `attempt` | 同一 epoch 投递失败 | 退避与上限 |

### 2.2 旧状态映射（一次性 backfill）

| 旧 `parked_turn_states.state` | 新 `status` |
|---|---|
| `parked`, `wake_ready`, `claimed` | `parked` |
| `submitted` | `running` |
| `consumed` | `parked` + `results_consumed=1` |
| `settled` | `done` |

`epoch` 取 `parked_at` 的纳秒值（或单调递增列），`attempt` 取旧 `results_retry_count`。

### 2.3 迁移脚本

- v15：加列 + backfill + 索引；
- v16：`DROP TABLE parked_turn_states;`
- v17：`DROP TABLE supervision_wake_pending;`
- v18：`DROP TABLE supervision_wake_delivered;`
- v19：`DROP TABLE supervision_wake_claims;`

**规则：v16–v19 必须与代码删除同一次发布**；不允许「表还在、代码不用」的中间态进入正式版本。

---

## 3. 核心 API

### 3.1 Store

```go
type TurnStateStore interface {
    GetTurn(ctx context.Context, sessionID, turnID string) (*ParkedTurn, bool, error)
    ListParkedTurns(ctx context.Context, limit int) ([]*ParkedTurn, error)
    ListExpiredLeases(ctx context.Context, now time.Time, limit int) ([]*ParkedTurn, error)

    // 一次 CAS：parked → delivering
    TryLeaseTurn(ctx context.Context, sessionID, turnID, owner string,
        expectedVersion int64, now, until time.Time) (*ParkedTurn, bool, error)

    // delivering → running
    MarkTurnRunning(ctx context.Context, sessionID, turnID, owner string,
        now time.Time) (bool, error)

    // delivering → parked（失败/过期）
    ReleaseTurnLease(ctx context.Context, sessionID, turnID, owner string,
        now time.Time) (bool, error)

    // running → done / parked；一次写
    CompleteTurn(ctx context.Context, sessionID, turnID string,
        expectedEpoch int64, now time.Time) (TurnCompletion, error)

    AppendObligation(ctx context.Context, sessionID, turnID string,
        obligationID string, policy FinalizationPolicy, expectedVersion int64) (bool, error)

    MarkResultsConsumed(ctx context.Context, sessionID, turnID string,
        expectedEpoch int64, now time.Time) (bool, error)

    // 部分汇报：一次 CAS 记录本次 delta 与汇报序号。
    MarkPartialReportDelivered(ctx context.Context, sessionID, turnID string,
        expectedVersion int64, deltaIDs []string, now time.Time) (bool, error)
}
```

`TerminalDelta(record *ParkedTurn, verdict TurnJoinVerdict) []string` 是纯函数：
终态 obligation 集合减去 `reported_obligation_ids`。

`TryLeaseTurn` SQL 形态：

```sql
UPDATE turn_suspensions
SET status='delivering', lease_owner=?, lease_until=?, attempt=attempt+1,
    version=version+1, updated_at=?
WHERE session_id=? AND turn_id=? AND version=?
  AND status='parked'
  AND (lease_until IS NULL OR lease_until < ?)
```

### 3.2 Service

```go
type TurnResumeService struct {
    store    TurnStateStore
    resolver ObligationResolver
    injector ResumeInjector
    now      func() time.Time
    mu       sync.Mutex // 进程内串行；跨进程由单写者边界保证
}

func (s *TurnResumeService) Nudge(ctx context.Context, sessionID, turnID string) error
func (s *TurnResumeService) RecoverExpired(ctx context.Context, limit int) (int, error)
func (s *TurnResumeService) Complete(ctx context.Context, sessionID, turnID string) error
```

`Nudge` 逻辑（**唯一恢复入口**）：

```
1. t := GetTurn；不存在或 status != parked → return
2. v := resolver.Join(t.ObligationIDs, t.Policies)
3. if !v.Ready → return
4. leased := TryLease(t, v.Version, owner, lease=30s)
   if !leased → return（别的投递者赢了）
5. rc := BuildResumeContext(t, v)
6. err := injector.InjectResume(t.TurnID, t.EpisodeID, t.Epoch, rc)
7. if err != nil → ReleaseLease（attempt 已 +1）；return
8. MarkRunning(t)
```

`RecoverExpired`：

```
rows := ListExpiredLeases(now)
for row := range rows:
    ReleaseLease(row)            // delivering → parked
    Nudge(row.SessionID, row.TurnID)
```

`Complete`：

```
t := GetTurn
if t.Epoch != expectedEpoch → return（旧 episode 不可完成新 epoch）
if Join(t).Ready && t.ResultsConsumed → status=done, completed_at=now
else → status=parked, epoch=epoch+1, lease 清空
```

---

## 4. 分阶段实施

### S0：冻结与契约测试（已完成 2026-12-07）

**更新**

- 新设计文档与实施文档入库；
- 旧文档加「已冻结」标记；
- 新增 `internal/subagentbatch/turn_state_invariants_test.go`，用当前表结构跑：
  - 并发 10 个 `TryLease` 只有一个成功；
  - `results_consumed=false` 不 `done`；
  - 同 epoch 重复 `Nudge` 只注入一次；
  - repark 后旧 epoch 注入失败。

**删除**

- 无（本阶段只加测试）。

**完成记录（2026-12-07）**

- `internal/subagentbatch/turn_state_invariants_test.go` 已入库并汇总并发租约、未消费不 done、repark 旧 epoch 三个 store 不变量；同 epoch 单次注入由 supervision 的 `TestTurnResumeConcurrentNudge` 覆盖；
- 迁移版本以实际落地为准：subagentbatch **v12 增加 status/epoch/lease 列**、**v13 重建表删除旧列**；supervision **v15 删除 wake 三表**；
- 验收：
  - [x] 并发 10 个 `TryLease` 只有一个成功；
  - [x] `results_consumed=false` 不 `done`；
  - [x] 同 epoch 重复 `Nudge` 只注入一次；
  - [x] repark 后旧 epoch 注入失败。

---

### S1：聚合与单行 CAS（已完成 2026-12-07）

**落地方式**：不新建第二张状态表，也不做双写。直接把状态列并入 `turn_suspensions`，把原投影方法改成读写这一行（投影视图化），调用方零改动，权威立即唯一。

**已完成**

- migration v9：给 `turn_suspensions` 加 `state / attempt / next_attempt_at / claimed_by / claimed_at / submitted_at / consumed_at`，并从 `parked_turn_states` 一次性 backfill；
- migration v10：`DROP TABLE parked_turn_states`；
- `parked_turn_state.go` 全部 SQL 指向 `turn_suspensions`；`upsertParkedTurnState` 改为 UPDATE（park 已先写入该行）；
- 删掉 `advanceParkedTurnSettlementState` 里重复的 `settlement_epoch++`（同一行后由 Bump 负责）；
- 新增 `TestTurnSuspensionStateMigrationMovesProjectionOntoRow`：v8 旧库 backfill、状态/attempt/owner 保留、表被删除；
- `internal/subagentbatch`、`internal/supervision`、CLI/API 相关套件、`go vet` 全绿。

**保留到 S2/S3**

- `ParkedTurnStateStore` 接口与文件暂时保留，作为状态机表面；S3 切换 `TurnResumeService` 后改名 `TurnStateStore` 并删除旧接口；
- `TurnSuspension` 结构体尚未吸收 `status/epoch` 字段，读路径仍经状态机方法，S2 补。

**验收**

- `parked_turn_states` 表不存在，生产代码无引用（仅历史 migration SQL 保留）；
- 一次转移一条 `UPDATE turn_suspensions`。

---
### S1.5：ObligationView 适配层（已完成 2026-12-07）

**落地**

- 新增 `internal/subagentbatch/obligation_view.go`：
  - `ObligationState`（pending/running/succeeded/failed/canceled/timed_out/orphaned/unknown）；
  - `ObligationView`（ID/Kind/State/Terminal/Error/Result 字段）；
  - `BatchStatusObligationState`：batch 状态的唯一映射；
  - `JoinObligationViews`：四类 kind 各读一次，缺失行显式 `unknown`；
  - `VerdictFromObligationViews`：view → `TurnJoinVerdict` 的唯一转换；
  - `ValidateObligationView`：terminal 标志与 state 不一致时 fail closed。
- `JoinTurnObligations` 现在只做两件事：`JoinObligationViews` + `VerdictFromObligationViews`，函数内不再有 per-kind 状态循环。
- view ID 使用规范 obligation id（`agent_session:` / `team:` / `job:`）；resolver 仍接收去前缀 id，调用方不需要感知编码。
- 单测：9 种 batch 状态映射、四类 kind 一次 join、严格/宽松 verdict、terminal 标志不一致拒绝。

**保留**

- agent/team/job resolver 目前只返回 `(terminal, found)`，view 只能区分 `succeeded / running / unknown`，没有错误分类；S2.5 的部分汇报需要错误摘要时，再把 failure 信息接进 resolver 或 view。
- `BatchStatusObligationState` 只管 obligation 语义；store 内部写入校验继续直接使用 `BatchStatus.Terminal()`，两者不混用。

**验收**

- `JoinTurnObligations` 内 grep 不到 `BatchStatus` / `TaskStatus`；
- 四类 kind 的终态/未知语义由 view 层统一表达；
- 现有 join/矩阵/并发测试全部保持绿。

---
### S2：写路径切换（已完成 2026-12-07）

**已完成**

- `TurnSuspension` 吸收 `State / Attempt / NextAttemptAt / ClaimedBy / ClaimedAt / SubmittedAt / ConsumedAt`；
  `GetTurnSuspension`、`ListTurnSuspensions`、`ListAllTurnSuspensions` 直接读出这些列，读路径不再依赖第二套投影记录。
- 删除 `GetParkedTurnState`（接口 + 实现）；`parked_reconcile`、`resume_admission`、CLI/API 测试改用聚合 getter。
- 删除 `parked_turn_shadow.go` 与其测试：不再做“旧调度 vs 投影”的双读比较，权威只有一行。
- 新增 `TestTurnSuspensionCarriesStateMachineFields`：park → wake_ready → claimed → submitted 的状态、claim key、时间戳全部经聚合记录 round-trip。
- 四包 `go vet` 绿，单元/CLI/API 相关套件绿。

**收尾（已完成 2026-12-07）**

- `ParkedTurnStateStore` 已改名 `TurnStateStore`，旧状态机方法已删除；
- park / consume / complete 调用点收敛到文档接口 `GetTurn/ListParkedTurns/TryLeaseTurn/MarkTurnRunning/ReleaseTurnLease/CompleteTurn/MarkResultsConsumed/MarkPartialReportDelivered`；
- `TurnSuspension` 已删除 `ResumeQueue / SettlementEpoch / ResultsRetryCount`；物理旧列由 migration v13 重建表删除。

**验收（最终）**

- 一次状态转移一条 `UPDATE turn_suspensions`；
- 生产代码不存在 `GetParkedTurnState` / `ParkedTurnStateRecord`；
- [x] `turn_suspensions` 一行表达 parked/delivering/running/done。

---
### S2.5：部分完成汇报（已完成 2026-12-07）

**已完成**

- migration v11：`turn_suspensions` 增加 `report_seq / last_report_at / reported_obligation_ids_json`；
- `TurnSuspension` 与三个读取入口（Get/List/ListAll）round-trip 这三个字段；
- `subagentbatch/partial_report.go`：
  - `NewlyTerminalObligations`：终态集合减去已汇报 watermark；
  - `PartialReportDue`：无 delta 不发、失败立即、成功 30s 合并、每 epoch 上限 5 次；
  - `PartialReportDeltaHash`：稳定 delta 指纹；
  - `MarkTurnReportDelivered`：单行 version-CAS 推进 watermark；
- `supervision/partial_report.go`：
  - `ReportParkedTurn`：重读聚合行 → join view → 全部终态让位结算 → delta/gate → sink → 推进 watermark；
  - 投递失败不推进 watermark，5 分钟巡检可重试同一 delta；
- 测试：watermark 去重、失败即时、成功合并、全终态让位、stale 记录不重放、CAS 失败不推进。
- prompt 语义：`Partial` / `WakeReasonPartialReport` 触发“进度汇报，不是最终完成”，禁止输出最终报告；`BuildAgentSessionResumePrompt` 对 Partial 永不关闭 results 消费门。

**接线（已完成 2026-12-07）**

- 历史接线（PR-C 已收敛）：`SettledSweepHost` 增加 `PartialReport` + `PartialReportConfig`；
- 边缘：`ReconcileParkedTurn` 在非全终态时调用 `reportPartial`；现由 `TurnResumeService.NudgeRecord` 承担；
- 兜底：`SweepSettledParkedTurns` 对每个非终态记录调用同一入口；现由 `TurnResumeService.Sweep` 承担；
- CLI sink：`deliverPartialReport` 构造 `Partial=true / Terminal=false` 的 `ResumeContext`，走现有 `DeliverResume`，不排结算 wake、不消费结果；
- API sink：`Handler.deliverPartialReport` 同一语义；
- 测试：边缘只报一次、sweep 尊重 watermark、失败绕过 min-gap、watermark 推进。

**收尾（已完成 2026-12-07）**

- settlement 与 partial 两条触发已统一到 `TurnResumeService.Nudge/NudgeRecord`；
- 5 分钟兜底由 `TurnResumeService.Sweep` 承担，先 `RecoverExpired` 再逐条 `NudgeRecord`；
- `SweepSettledParkedTurns` / `ReconcileParkedTurn` / `SettledSweepHost` 已删除；
- TUI 的历史 `reported 2m ago` 展示保持既有行为，不在本轮改动范围。

---
### S3：恢复路径切换（已完成 2026-12-07）

**已完成**

- 新增 `supervision/turn_resume_service.go`：
  - `TurnResumeService.Nudge(session, turn)` / `NudgeRecord(record)`；
  - 全部终态 → `TryLeaseTurn`（30s lease）→ `InjectResume` → `MarkTurnRunning`；注入失败 `ReleaseTurnLease`；
  - 仍有运行 → `ReportParkedTurn` 部分汇报；
  - 行不存在 → no-op；
  - 返回 `NudgeResult{Found, Settled, Partial, Armed}`。
- `parked_reconcile.go` 的 `ReconcileParkedTurn` 改为 `NudgeRecord` 薄适配器；
- `NudgeSession` 提供 session 级入口；`NudgeParkedSession` 取代 `ReconcileParkedSession`，返回实际 Nudge 数量；
- `RecoverExpired` 把过期 claim 收敛回 `wake_ready` 并立即 Nudge；
- `ResumeInjector`：`Nudge` 可直接同 turn 注入（settlement 成功标记 submitted，partial 成功推进 watermark），注入失败保持 parked 且不回落 drain；宿主未接线时仍走 arm+drain；
- CLI/API 宿主在 `DeliverResume` 可用时提供 `InjectResume`，结算/部分汇报优先走直接注入；测试/无 wake 宿主保持 nil，继续旧路径；
- 生产宿主已移除 `WakeConsumer.Projection` 绑定：结算不再依赖 drain 时合并 transient settlement wake；
- wait-feedback 调度器与 tracker 已整体删除（`internal/supervision/wait_feedback.go`、两侧调用与测试，净减约 680 行），仅保留历史常量 `WakeReasonWaitFeedback` 供旧行分类；
- CLI/API 的 wait-feedback 调度已停用：进度只由 edge partial report 与 5 分钟 sweep 承担，不再产生 progress wake 行；
- transient settlement wake 已整体删除：`BuildProjectionSettlementWakes`、`filterDeliveredSettlements`、`claimTransientDelivery`、`mergeTransientWakes` 与三个专属测试文件移除；结算统一走 `Nudge`（忙时只 arm，runnable 迁移直接注入，claim 去重，投递成功补发 turn.resumed）；
- `settled_sweep.go` 循环改为逐条 `NudgeRecord`，删除“先判 settled 再分叉 partial”的重复逻辑；
- 测试：settled 只 arm+drain 一次、partial 只报一次、missing no-op；supervision/CLI/API 套件绿。

**收尾（已完成 2026-12-07）**

- CLI/API 宿主已直接调用 `TurnResumeService.Nudge` / `NudgeSession`，不再经过 `ReconcileParkedSession` / `SweepSettledParkedTurns`；
- 两个分叉入口及 `SettledSweepHost` 类型已删除；周期兜底改由 `TurnResumeService.Sweep` 承担；
- `RecoverExpired` 已在 CLI/API 启动路径调用一次，并在 5 分钟周期先于 `Sweep` 运行；
- 崩溃窗口由 `TestTurnResumeCrashWindow` 覆盖：过期 lease → Release → Nudge 再注入 → 恰好一次 running；
- 只测试旧 sweep/reconcile 入口的测试已删除或改写，无 skip。

**验收（最终，已达）**

- [x] 恢复路径不引用 `WakeConsumer / WakeScheduler / ReconcileParkedSession / SweepSettledParkedTurns`；
- [x] 同一 turn 并发只注入一次；
- [x] 进程重启后过期 lease 能恢复。

---
### S4：恢复路径切换（API，已完成 2026-12-07）

**更新**

- `supervision_batch_projector.go`：子终态 → `Nudge`；
- `supervision_batch_recovery.go`：启动扫描 → `RecoverExpired`；
- `supervision_parked_state.go`：读聚合；
- `supervision_admission.go` 删除，能力并入 `TurnResumeService`。

**删除（已完成 2026-12-07）**

- `supervision_wake_drain.go`；
- `supervision_batch_recovery.go` 中直接调用旧 sweep 的分支（现统一 `TurnResumeService.Sweep`）；
- API 侧 `SettledSweepHost` / `ReconcileParkedTurn` / `NudgeParkedSession` 引用。

**验收（已达）**

- [x] API 与 CLI 共用同一个 `TurnResumeService` 接口；
- [x] API e2e：spawn → park → terminal → resume → done（`TestTurnResumeE2E`）。

---

### S5：删除 wake 核心（已完成 2026-12-07，`9b1162ba` + `ba01f85c`）

**已完成**

- CLI/API 结算、部分汇报、critical 完成、batch 终态、approval、background job、execution supervisor 全部直接 Nudge/注入；
- 删除 `WakeConsumer`/`ResumeDispatcher` 的 drain、claim、budget、announce、marker retry 逻辑；`MaybeWakeParent` 只保留宿主 `NudgeParent` 回调；
- 删除 `WakeScheduler`、`NewWakeScheduler`、`WakeSchedulerConfig`、`SupervisionControlPlane.Wakes`、`ExecutionSupervisor.Wakes`、`ResumeDispatcher.Wakes` 与全部 `ScheduleWake` 分支；
- 删除 `supervision_wake_pending / supervision_wake_claims / supervision_wake_delivered` 的 Store 接口、SQLite 实现、drain/audit 端点与 CLI drain 调度；
- supervision schema v15 `drop_wake_tables` DROP 三张表；新增回归测试 `TestSchemaHasNoWakeTables` 验证最终 schema 不含旧表；
- 删除只覆盖 wake 排水、claim、budget、drain 的测试。

**验收（已达）**

- 生产代码 `grep WakeScheduler|NewWakeScheduler|SetSupervisionWakeScheduler|Supervision.Wakes|AllowAutoWake|ScheduleWake` 0 命中；
- 三张 wake 表在迁移后不存在；
- `internal/subagentbatch`、`internal/supervision`、CLI/API 重点套件与四包 vet 绿。

---

### S6：通知与指标收尾（已完成 2026-12-07）

**已完成**

- 投影只写 notification，不再触发恢复；
- `ResumeAdmissionMetrics` 的 resume-admission 计数改由 `turn_suspensions` 聚合（parked / in-flight / 平均 attempt / 过期租约），不再读取已删 wake 表；
- 删除 `PruneWakeDelivery` 相关计数与常量、audit/snapshot 的 `pending_wakes` / `wake_budget` / `wake_pending_overdue` 字段、wait-feedback sweep 与 session-close wake 清理；
- 保留通知 UI 的已读/关闭语义，不保留唤醒语义。

**验收（已达）**

- 通知写入不再触发恢复；
- 指标不依赖已删表。

---

## 5. 测试计划

### 新增

| 测试 | 断言 |
|---|---|
| `TestTurnStateTryLeaseSingleWinner` | 并发 10 个，1 个成功 |
| `TestTurnStateLeaseExpiryRecovers` | delivering 过期 → parked → Nudge 再投递 |
| `TestTurnStateReparkEpoch` | 旧 epoch 注入失败，新 epoch 成功 |
| `TestTurnStateResultsNotConsumed` | 不进入 done |
| `TestTurnResumeConcurrentNudge` | 只注入一次 |
| `TestTurnResumeE2E`（CLI/API） | spawn→park→terminal→resume→done |
| `TestTurnResumeCrashWindow` | 注入后崩溃，重启按 lease 恢复 |

### 删除

- 所有只验证 wake 行存在/预算/claim 的测试；
- 投影 shadow 对账测试；
- `wake_delivered` 重放测试（语义被 epoch 取代）。

### 门禁

- `go test ./internal/subagentbatch/... ./internal/supervision/...`
- CLI/API 重点套件
- `go vet` 四包
- grep 门禁（S5 验收命令）

---

## 6. 风险与回滚

| 风险 | 处理 |
|---|---|
| 单写者不成立 | S0 停止；先做 session 锁/独占 |
| API 无法同 turn 注入 | S0 停止；先补注入入口，不允许新 turn 降级 |
| 数据迁移映射错误 | 迁移前备份；v15 后用 SQL 对账 parked/running/done 计数 |
| 崩溃窗口重复注入 | 接受 at-least-once；resume prompt 带 epoch，host 按 epoch 去重 |
| 预算/公平性丢失 | `attempt` + `lease_until` 提供上限；若需精确预算，另开需求，不恢复 claim 表 |
| 回滚 | v16–v19 前可回滚代码；drop 后只能恢复备份 |

---

## 7. PR 切分

| PR | 范围 | 删除量（目标） |
|---|---|---|
| PR1 | S0 契约测试 + 文档 | 0 |
| PR2 | S1 聚合与 store + S1.5 ObligationView | −800（投影/双写 + 散落状态判断） |
| PR3 | S2 写路径 + S2.5 部分汇报 | −300 |
| PR4 | S3 CLI 恢复 | −1200（reconcile/sweep/wake dispatch） |
| PR5 | S4 API 恢复 | −800 |
| PR6 | S5 删除 wake 核心与表 | −2000 |
| PR7 | S6 通知/指标收尾 | −200 |

合计目标：**≥ −5000 行、−4 表、恢复路径单入口**。

---

## 8. Definition of Done

- [x] 恢复路径只有一个入口 `TurnResumeService.Nudge`（宿主仅保留薄适配，admission 分叉已删）
- [x] `turn_suspensions` 单行表达状态；一次转移一条 UPDATE
- [x] `parked_turn_states` / `wake_pending` / `wake_delivered` / `wake_claims` 已删除
- [x] 不存在 fallback 读取（生产代码无旧表读取；历史迁移定义保留）
- [x] 崩溃恢复只依赖 `status=delivering + lease_until`
- [x] CLI/API e2e 均通过（`TestTurnResumeE2E` 两侧）
- [x] 并发、epoch、results_consumed 不变量测试通过
- [x] 部分完成汇报：边缘即时（失败 0s、成功 2s）、30 秒合并、5 分钟巡检兜底、全部终态让位，且不改 epoch/不清记录
- [x] 父 turn 只消费 `ObligationView`；四类 kind 的终态/错误/摘要映射已集中（batch error class+detail、agent event class+reason、team status、job status+message）
- [x] 文档中的读者/写者矩阵与代码一致（§5 矩阵已按最终实现复核：状态转移归 TurnResumeService，行创建/显式 abandon 归 host/loop）
