# 父子 Agent 状态与恢复实施文档

配套设计：[agent-turn-state-architecture-20261207.md](agent-turn-state-architecture-20261207.md)

- 目标：把恢复状态收敛为 `turn_suspensions` 单行聚合，删除 wake 队列/账本/claim/投影四套机制
- 原则：单写者、一行一次写、读者唯一、无 fallback、无默认关闭的开关
- 验收：净删除 ≥ 3000 行、表数 −4、恢复路径不再引用 wake 表
- 前置决策：**单写者成立**（同一 session 同一时刻只有一个进程写）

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

### S0：冻结与契约测试（不改生产代码）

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

**验收**：测试在旧实现上失败，作为迁移目标。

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
### S1.5：ObligationView 适配层（收敛读边界）

**目标**：不合并四种子任务存储，但让父 turn 只看到一种状态视图。

**新增**

- `internal/subagentbatch/obligation_view.go`：
  - `ObligationState`（pending/running/succeeded/failed/canceled/timed_out/orphaned/unknown）；
  - `ObligationView`；
  - `NormalizeObligationState(kind, raw)` 的唯一映射入口。
- 四个 resolver 实现 `ToView`：
  - batch：`BatchStatus` → `ObligationState`（queued/running/parked/partial → pending/running；completed/failed/canceled/timed_out/orphaned → 对应终态）；
  - agent session：session 运行态 → 同上；
  - team：team run 状态 → 同上；
  - background job：job 状态 → 同上。

**更新**

- `JoinTurnObligations` 改为只消费 `[]ObligationView`，不再在函数内比较各 kind 的原始字符串；
- `TurnObligationsSettledWithResolvers` / `TurnObligationsAllTerminalWithResolvers` / `ObligationProgress` 统一走 view；
- `execution_runs` 只提供 `LastProgressAt` / orphan 证据，不再直接被当成 obligation 终态；
- `resume_context` 的 `Failures[]` 直接由 view 的 `ErrorClass/ErrorCode/Summary/ResultRef` 生成。

**删除**

- 调用方里散落的 `status == "completed" || status == "failed" ...` 判断；
- `obligation_source.go` 中按 kind 重复的终态分支；
- `parked_reconcile.go` 中“batch 缺失按非严格跳过”的隐式规则，统一由 view 的 `unknown` 表达。

**测试**

| 测试 | 断言 |
|---|---|
| `TestObligationViewTerminalMapping` | 四类 kind 的所有原始状态映射正确 |
| `TestObligationViewUnknownBlocksStrict` | unknown 在 resume 严格读阻塞，settle 非严格读按规则处理 |
| `TestObligationViewOrphanPrecedence` | ownership 行缺失 + run orphaned → 终态 |
| `TestObligationViewCancelIdempotent` | 重复 cancel 不改变终态 |
| `TestJoinUsesViewsOnly` | join 不再读取 kind 字符串 |

**验收**

- `rg "BatchStatus|RunStatus|SessionStatus" internal/subagentbatch/obligation_resolver.go` 无命中；
- 父 turn 的 ready/failure/progress 全部来自同一 view 列表；
- 子任务存储仍各自独立，文档边界与代码一致。

---

### S2：写路径切换（park / consume / complete）

**更新**

- `agent/loop.go` park 分支：一次写 `status=parked, obligations, epoch++`；
- `agent/loop.go` 结果消费：`MarkResultsConsumed`；
- turn 结束：`TurnResumeService.Complete`；
- `chat/actor_resume_episode.go`：resume 启动后 `MarkRunning`，结束 `Complete`。

**删除**

- `turn_suspension_append.go` 中的 `ResumeQueue` 维护；
- `turn_suspension_settle.go` 中基于 `settlement_epoch` 的分支；
- `agent/loop.go` 中「dirty projection / pending wake」判断。

**验收**

- e2e：spawn → park → child terminal → resume → done；
- `results_consumed=false` 时 turn 保持 `parked`；
- 无 wake 行产生（`ListWakePending` 恒空）。

---

### S2.5：部分完成汇报（增量驱动）

**目标**：parked 期间部分子任务终态时，让模型看到结果并决策，不等到全部终态。

**新增**

- `supervision/partial_report.go`：
  - `BuildPartialReportContext(record, verdict, delta)`；
  - `PartialReportGate`：parked + idle + delta 非空 + 无高优先级 wake + 间隔/次数；
  - 默认参数 `PartialReportDebounce=2s`、`PartialReportMinGap=30s`、`PartialReportMaxPerEpoch=5`、`PartialReportFallbackInterval=5m`；
  - 失败类终态绕过 debounce 与 min gap。
- `TurnResumeService.ReportPartial(ctx, sessionID, turnID)`：
  ```
  t := GetTurn（status=parked）
  v := Derive(t)
  if v.AllTerminal → 交给 Nudge（结算），return
  delta := TerminalDelta(t, v); if empty → return
  if !gate(t, delta) → return
  ctx := BuildPartialReportContext(t, v, delta)   // Terminal=false, Partial=true
  if injector.InjectResume(...) == nil:
      MarkPartialReportDelivered(t.version, delta, now)  // 一次 CAS
  ```
- 触发点：
  - 子任务终态投影（CLI/API）：失败/超时/孤儿/取消立即 `ReportPartial`；成功终态走 debounce 合并；
  - 5 分钟 settle 扫描：补一次 delta 检查（防投影丢失）；
  - 启动恢复：不补发旧 delta（`reported_obligation_ids` 已持久化）。

**语义**

- 不改 `status/epoch`，不清记录，不置 `results_consumed`；
- 父 turn 结束仍 re-park 同 epoch；
- 全部终态后 partial 让位，只发结算 resume；
- 无新 delta 不发；同一 delta 不重复发。

**更新**

- `resume_context.go` 增加 `Partial bool`、`NewlyTerminal []ObligationRef`；
- `resume_prompt.go` 部分汇报模板：明确「不是最终完成」，列出可行动作（继续等、cancel/close、用部分结果继续）；
- `chat_parked_status.go`：状态行加 `reported 2m ago`，让人看到汇报节拍；
- `agent/loop.go`：partial 投递不改 `ResultsRetryCount`，不触发 settlement。

**删除/替代**

- `wait_feedback` 的「still waiting」在有 delta 时不再发；只保留「长时间无 delta」的一次性提示；
- 不再需要为部分完成单独建表或 wake 类型：复用同一 wake 通道，reason=`partial_report`。

**测试**

| 测试 | 断言 |
|---|---|
| `TestPartialReportDeltaGate` | 无新 delta 不发；同一 delta 不重复 |
| `TestPartialReportEdgeLatency` | 首个成功终态 2 秒内汇报 |
| `TestPartialReportCoalesce` | 30 秒内的多个成功终态合并为一次 |
| `TestPartialReportFailureImmediate` | 失败终态绕过 debounce 与 min gap |
| `TestPartialReportFallbackRepairsLostEdge` | 删除边缘投影后，5 分钟巡检补发同一 delta |
| `TestPartialReportEdgeAndSweepDedup` | 边缘已汇报的 delta，巡检不重复 |
| `TestPartialReportSuppressedBySettlement` | 全部终态时只发结算 |
| `TestPartialReportReparkSameEpoch` | 汇报后父结束，epoch 不变，不重置预算 |
| `TestPartialReportWatermarkSurvivesRestart` | 重启后同一 delta 不重复 |
| `TestPartialReportPromptNotFinal` | `Terminal=false`、`Partial=true`、prompt 含「不是最终完成」 |

**验收**

- 3 个子任务：第 1 个完成 → 2 秒内一次部分汇报；第 2 个完成（与第 1 个间隔 <30 秒）→ 合并；第 3 个完成 → 只发结算 resume；
- 第 1 个失败 → 0 延迟汇报，父可 cancel 其余；
- 边缘事件被丢弃时 → 5 分钟巡检按 watermark 补发，且不重复已汇报项；
- 模型在部分汇报后结束 turn → 仍 parked 同 epoch，下个 delta 再汇报。

---

### S3：恢复路径切换（CLI）

**更新**

- 新增 `supervision/turn_resume.go`；
- `chat_actor_host.go`：子终态、park、启动恢复全部调 `Nudge` / `RecoverExpired`；
- `actor_resume_episode.go` 实现 `ResumeInjector`（同 turn + epoch）。

**删除**

- `parked_reconcile.go`
- `settled_sweep.go`
- `settled_turn_wake.go`
- `parked_turn_shadow.go`
- CLI 侧 `chat_actor_reconcile.go` 的 sweep/reconcile 逻辑
- `chat_actor_wake_dispatch.go` 的 wake 队列（保留一个直接 `Nudge` 的薄入口）

**测试**

- 删除 CLI wake/sweep 测试（约 6 个文件）；
- 新增：崩溃 lease 恢复、并发 Nudge、repark epoch。

**验收**

- CLI 恢复路径不引用 `WakeConsumer/WakeScheduler/ReconcileParkedSession`；
- 同一 turn 只注入一次（并发测试）；
- 进程重启后过期 lease 能恢复。

---

### S4：恢复路径切换（API）

**更新**

- `supervision_batch_projector.go`：子终态 → `Nudge`；
- `supervision_batch_recovery.go`：启动扫描 → `RecoverExpired`；
- `supervision_parked_state.go`：读聚合；
- `supervision_admission.go` 删除，能力并入 `TurnResumeService`。

**删除**

- `supervision_wake_drain.go`
- `supervision_batch_recovery.go` 中的 sweep 分支
- API 侧 `SettledSweepHost` 相关代码

**验收**

- API 与 CLI 共用同一个 `TurnResumeService` 接口；
- API e2e：spawn → park → terminal → resume → done。

---

### S5：删除旧机制与表

**删除文件**

| 文件 | 原因 |
|---|---|
| `internal/supervision/wake_consumer.go` | 投递核心，被 `Nudge` 取代 |
| `internal/supervision/wake_scheduler.go` | 队列/预算/租约，整体删除 |
| `internal/supervision/wake_delivery.go` | delivery 状态 |
| `internal/supervision/wake_claim_renewal.go` | wake 租约续期 |
| `internal/supervision/wake_budget.go` | 预算表逻辑 |
| `internal/supervision/wake_root_digest.go` | root digest 聚合，不再需要 |
| `internal/supervision/resume_admission.go` | claim/recovery 入口 |
| `internal/supervision/sqlite_resume_metrics.go` | 消费指标 |
| `internal/supervision/resume_cohort.go` | 评估：若只服务 admission，删除 |

**删除类型/接口**

- `WakePending`、`WakeRequest`、`WakeResult`、`WakeFilter`
- `WakeDelivered`、`WakeClaim*`
- `ResumeClaim`、`ResumeClaimState`、`ResumeAdmissionService`
- `ParkedTurnState`、`ParkedTurnStateRecord`、`ParkedTurnStateStore`

**删除表**

- `parked_turn_states`
- `supervision_wake_pending`
- `supervision_wake_delivered`
- `supervision_wake_claims`

**测试删除**

- `wake_*_test.go`、`resume_admission_test.go`、`settled_*_test.go`、`parked_turn_*_test.go`
- CLI/API 中只验证 wake 行/预算/claim 的测试

**验收**

- `rg -n "wake_pending|wake_delivered|ParkedTurnState|ResumeClaim|WakeConsumer|WakeScheduler" backend` 只命中迁移 SQL 与文档；
- 四张表不存在；
- 全量测试绿。

---

### S6：通知与指标收尾

**更新**

- `projection.go`：只写 notification，不再 `ScheduleWake`；
- `supervision_lifecycle_notifications`：删除 `delivery_state` 的唤醒语义（保留 UI 已读/关闭）；
- 指标改为从 `turn_suspensions` 聚合：parked 数、running 数、平均 attempt、过期租约数。

**删除**

- notification 与 wake 的绑定字段（若有）；
- `PruneWakeDelivery`、`Consume` 指标。

**验收**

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

- [ ] 恢复路径只有一个入口 `TurnResumeService.Nudge`
- [ ] `turn_suspensions` 单行表达状态；一次转移一条 UPDATE
- [ ] `parked_turn_states` / `wake_pending` / `wake_delivered` / `wake_claims` 已删除
- [ ] 不存在 fallback 读取（grep 旧表名无命中）
- [ ] 崩溃恢复只依赖 `status=delivering + lease_until`
- [ ] CLI/API e2e 均通过
- [ ] 并发、epoch、results_consumed 不变量测试通过
- [ ] 部分完成汇报：边缘即时（失败 0s、成功 2s）、30 秒合并、5 分钟巡检兜底、全部终态让位，且不改 epoch/不清记录
- [ ] 父 turn 只消费 `ObligationView`；四类 kind 的终态/错误映射集中在 resolver
- [ ] 文档中的读者/写者矩阵与代码一致
