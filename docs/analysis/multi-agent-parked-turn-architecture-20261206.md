# 多 Agent 架构与 "父 Agent 卡在 parked" 根因分析

- 日期：2026-12-06
- 范围：`backend/internal/{agent,chat,subagentbatch,supervision}`、`backend/cmd/aicli/commands`、`backend/internal/api/runtimeapi`
- 结论口径：§1–§8 保留 2026-12-06 调查快照，不代表后续工作树仍有全部缺陷；2026-12-12 实施修订见 §9。定位以函数名为准。

> 当前协调契约见 [agent-coordination-contract.md](../architecture/agent-coordination-contract.md)。特别是“retry exhausted 后永久 parked”及“hard cap 强制子任务 orphaned”不再作为当前设计：异常应返回父 agent 决策，但未知/读失败仍不得越过严格完成门禁。

---

## 1. 结论摘要

当前多 Agent 不是"一个 agent 调另一个 agent"的简单模型，而是一套 **托管 turn（§6.12 supervised turn suspension）** 控制面：

> 父 turn 派发 required 义务后**不阻塞**，而是把逻辑 turn 持久化为 `parked`；子任务终态产生 durable wake；wake 经准入、配额、认领、摘要、resume 上下文后，以**同一 turn_id** 续跑父 turn；账本全终态后由 run-end settlement 清除挂起记录。

"子 agent 全部完成但主 agent 仍 parked"不是单点 bug，而是**同一条恢复链上的 5 个断点**。按对现场症状的匹配度排序：

| # | 断点 | 触发条件 | 代码位置 |
|---|------|----------|----------|
| A | **API 宿主从不关闭 results-consumed 闸门** | `agent_session:` 子代理队列；模型续跑后没有调用 `subagent_wait` | `runtimeapi/supervision_batch_projector.go` `DeliverResume` 的 afterAccepted |
| B | **结算 wake 被"空摘要"直接释放** | 子代理完成行父代理已看过（delivered/seen） | `supervision/wake_consumer.go` → `digestDeliverable` |
| C | **终态缓存优先于活跃挂起记录** | 挂起记录晚于父 run 的 finalized 写入（dispatch-before-park） | `supervision/resume_admission.go`（WIP 正在修） |
| D | **notify-key 墓碑** | 结算 wake 一旦被 `NotifyOnly` 消费，同 epoch 永不再排 | `wake_scheduler.go` `ScheduleWake` / `markConsumed` |
| E | **第三层自愈被无关配置门控** | 未配置 agent-control durable store | `runtimeapi/agent_registry_reconcile.go` |

A/B/C 都能单独造成"子任务全完成、父 turn 永久 parked"；D 会把 C 的后果固化成不可恢复；E 让兜底扫描根本不运行。

---

## 2. 分层架构

```
┌──────────────────────────────────────────────────────────────────────┐
│ L4 宿主 (Host)                                                        │
│  CLI: cmd/aicli/commands  localChatRuntimeHost / localActorRegistry    │
│  API: internal/api/runtimeapi  Handler / sessionAgentController        │
│  ACP: internal/acp  parked 非终局响应 (_meta.ai-agent-runtime)         │
├──────────────────────────────────────────────────────────────────────┤
│ L3 监督/唤醒面 (Supervision & Wake)  internal/supervision              │
│  Notification inbox + Digest(预检)                                     │
│  WakeScheduler: durable wake 行 / 去重 / notify-key / 预算 / 认领      │
│  WakeConsumer: admission → claim → digest → resume 投递                │
│  ResumeAdmissionService: 决策矩阵                                     │
│  ResumeContext / ResumePrompt: 同 turn 续跑上下文                     │
│  self-check / wait-feedback / progress / 兜底扫描                     │
├──────────────────────────────────────────────────────────────────────┤
│ L2 义务账本 (Obligation Ledger)  internal/subagentbatch                │
│  SubagentBatch / Task (fan-out)                                       │
│  TurnSuspension (parked turn 记录)                                    │
│  obligation 命名空间: batch / agent_session:<sid> / team:<id> / job:<id>│
│  ObligationResolvers (宿主注入的只读判读器)                            │
│  settle 谓词 / settlement epoch / results-consumed / CAS              │
├──────────────────────────────────────────────────────────────────────┤
│ L1 执行面 (Execution)                                                 │
│  internal/agent  ReActLoop（工具循环、run-end settlement）             │
│  internal/chat   SessionActor（turn 生命周期、RuntimeState 缓存）      │
└──────────────────────────────────────────────────────────────────────┘
```

关键设计点：

- **账本与控制面分离**：子任务状态在 batch/team/job/registry 各自 store；`TurnSuspension` 只记"父 turn 欠谁"。判读通过 `ObligationResolvers` 注入，避免 supervision 反向依赖业务包。
- **两套持久面**：`turn_suspensions`（谁在等）+ `wake_pending`/`wake_delivered`（何时叫醒）。二者**不是同一事务**，所以代码里到处是"终态先于挂起""挂起先于终态"的补偿逻辑。
- **RuntimeState 只是缓存**：`SuspendedTurnID`/`TurnPhase` 在 run 收尾时写；挂起记录可能晚到，因此 admission/读路径必须能从账本恢复 parked（WIP 的 `AdoptSuspension` 就是干这个）。

---

## 3. 状态机

```
turn.running ──派发 required 义务──▶ turn.parked (awaiting_obligations)
      ▲                                   │
      │                                   │ 子任务终态事件
      │                                   ▼
      │                         durable wake 排队
      │                                   │
      │            ┌──────────────────────┼───────────────────────┐
      │            │ 准入/预算/容量/认领   │                       │
      │            ▼                      ▼                       ▼
      └── resume（同 turn_id）      NotifyOnly（消费）        容量/预算 defer
                                          │                       │
                                          ▼                       ▼
                                   notify-key 墓碑          保持 durable 等下一边沿
                                          │
                              账本全终态 ─┴─▶ run-end settlement
                                          ├─ cleared（记录删除）
                                          ├─ retry_bumped（结果未消费，epoch+1）
                                          └─ retry_exhausted（3 次后永久 parked，等人工）
```

不变量（设计文档 §4.2）：

- I1：存在非终态 required obligation ⇒ 父 turn 不得进入终态。
- I3：resume 复用同一 `turn_id`，不新开 turn。
- I10：每个 obligation 的终态必须有限时间可达（deadline + watchdog）。
- I9：无 durable store ⇒ 禁止挂起。

**I10 目前没有完全落地**：`DecisionWindowUntil` 只用于展示；没有 turn 级 TTL/hard cap；`RetryExhausted` 之后没有任何自动边沿。用户 ESC/中断是唯一逃生口。

---

## 4. 端到端链路（代码级）

### 4.1 挂起

1. `sessionAgentController.parkAgentChildObligation`（`runtimeapi/session_agent_obligations.go`）→ `AppendTurnSuspensionObligation`（`subagentbatch/turn_suspension_append.go`）。
2. 首次写入时 `ParkedAt=now`；新增义务 `SettlementEpoch++`、`ResultsConsumed=false`。
3. 写入后立刻 `reconcileParkedTurnSettlement`，修复"子任务先终态、挂起后落库"的窗口。

### 4.2 子任务终态 → 结算 wake

1. 子会话 `session_end`/`session_interrupted`：`subscribeAgentCompletion` → `projectAgentCompletion`（`runtimeapi/session_runtime_support.go`）。
2. `ProjectAgentCompletionWithIdentity`（`supervision/projection.go`）写生命周期通知；只有 critical+action_required 才排 lifecycle wake。
3. 否则调用 `ScheduleSettledTurnWakeWithResolvers`（`supervision/settled_turn_wake.go`）：
   - `ListTurnSuspensions(parent)`；
   - `TurnObligationsAllTerminalWithResolvers` 严格判读（缺行 = 未完成）；
   - `ScheduleWake(WakeReasonObligationSettled, TurnID, EpisodeID, SettlementID, NotifyKey)`。
4. `requestSupervisedWakeDrain` 入队到宿主串行 dispatcher（不在事件发布栈上做 actor 准入）。

### 4.3 唤醒 → 续跑

1. `WakeConsumer.MaybeWakeParent`（`supervision/wake_consumer.go`）。
2. `DrainRunnableWithAdmission`（`wake_scheduler.go`）：
   - `Runnable` 门：父 actor 存在且 `AcceptsResume()`；
   - admission：`ResumeSameParkedTurn` / `NotifyOnly` / `RejectStale` / `RetryAdmission`；
   - 预算：approval 无限，failure/other 有窗限；
   - 认领 + 构建 `Digest`（`IncludeResolvedSince=true`）。
3. `digestDeliverable` 门：`digest.Items` 非空（或 progress wake）。
4. 认领 settlement（`ResumeClaim`），`buildResume` → `ResumeContext`（账本 rollup + 终局判据 + 失败清单 + 子代理结果包）。
5. `DeliverResume` → `SubmitPromptAsyncWithReceipt` 提交父 actor。
6. 接受后：`MarkWakeDeliveryAccepted` + `CommitWakeConsumptionOwned`；CLI 还会 `markLocalTurnResultsConsumed`（仅完整 cohort）。

### 4.4 收尾

1. 父 run 结束 → `settleParkedTurnOnRunEnd`（`agent/loop.go`）。
2. `TurnObligationsSettledWithResolvers` 非严格判读（batch 消失跳过）。
3. `SettleTurnSuspension`（`subagentbatch/sqlite_turn_suspension.go`）：
   - 有子结果且 `ResultsConsumed=false` → `retry_bumped`（epoch+1，最多 3 次）；
   - 达到上限 → `retry_exhausted`（记录保留，无 wake）；
   - 否则 CAS 删除记录。
4. 清记录后 `turn.finished` 才投影 finalized；UI 结束 "Waiting for subagents"。

---

## 5. 为什么会卡在 parked（逐条 + 实测）

### A. API 宿主从不关闭 results-consumed 闸门（最匹配现场）

- API 的 `DeliverResume` 在 afterAccepted 中显式跳过：
  ```go
  if resume == nil || !resume.Terminal || resume.PendingCount != 0 ||
      resume.TotalCount <= 0 || resume.HasAgentSessionObligations() {
      return nil
  }
  ```
  （`runtimeapi/supervision_batch_projector.go`，`markTurnResultsConsumed` 调用点）
- 而 `agent_session:` 队列 `HasChildResults()==true`。于是每次 run 结束：
  `ResultsConsumed=false` → `retry_bumped` → 重新 resume → 模型仍不调用 `subagent_wait` → 3 次后 `retry_exhausted`，记录永久保留、**不再有任何 wake**。
- CLI 在提交 `cdf89faf` 后已修复（`chat_actor_resume_results.go`：把子代理结果内联进 resume prompt，并只在完整 cohort 校验通过后关闭闸门）；**API 没有对等实现**。
- 这不是"事件没到"，而是"事件到了、父代理也续跑了，但结果消费回执永远不成立"。

### B. 结算 wake 被空摘要释放（实测确认）

`digestDeliverable` 只认 `digest.Items` 或 progress：

```go
func digestDeliverable(claimed []WakePending, digest *Digest) bool {
    if digest == nil { return false }
    if len(digest.Items) > 0 { return true }
    if len(digest.Progress) == 0 { return false }
    ...
}
```

`BuildDigest` 对已 `delivered/seen` 且只剩 inspect/acknowledge/defer 的非 critical 行执行 `repeatInjectionSuppressed`（`digest.go`），直接跳过。于是：

- 子代理完成行在父代理自己的 preflight 里已经展示过（delivery=delivered）；
- 结算 wake 到来时 digest.Items 为空；
- `WakeConsumer` 走 `releasePending`，**wake 被删除、不投递、不写 delivered ledger**；
- 10 分钟后的 sweep 重新排同一个 key → 同样空摘要 → 再释放，形成**永久空转**；
- 挂起记录始终全终态，所以 `sweepSettledParkedTurns` 每次都认为"该排 wake"，但永远起不了 turn。

我用临时探针复现并断言了这条链路（`DrainRunnable` 返回 1 条 claimed + 0 条 items，`digestDeliverable=false`，consumer 投递次数 0，pending 清空，记录仍全终态）。探针已删除，未留改动。

**修复方向**：结算 wake 的内容是 `ResumeContext`（来自账本），不是 digest。应先 `buildResume`，对 `WakeReasonObligationSettled` 以 `resume != nil && resume.TotalCount > 0` 作为可投递判据；digest 为空不应否决账本续跑。

### C. 终态缓存优先于活跃挂起记录（WIP 正在修）

旧 admission 在匹配 suspension 之前就：

```go
if phase == ParentTurnFinalized || phase == ParentTurnCanceled {
    result.Reason = "parent_turn_" + phase
    return result, nil   // NotifyOnly
}
```

dispatch-before-park 时序下，父 run 已写 `finalized` 缓存，挂起记录随后落库；wake 到来时被误判 NotifyOnly，消费掉并写下 notify-key。WIP 已把 finalized 判断后移，并加 `AdoptSuspension` 从账本恢复 parked（CLI/API 读路径均已接线）。

**但 WIP 还有两个问题**：

1. 两个既有测试变红：
   - `TestResumeAdmissionMatrix/finalized_parent_is_notification_only`
   - `TestSelfCheck_FinalizedParentConsumesNotifyOnlyWithoutTurn`
   它们断言"finalized 缓存优先"；新语义下 `Phase=Finalized` 但 `SuspendedTurnID` 与 wake turn 相同 → 返回 `ResumeSameParkedTurn`。
2. 新判断要求 `in.ParentTurnID` 非空才比较；**没有 turn 身份的 legacy wake** 会跳过 finalized 分支，落到 `suspensions==nil → RetryAdmission`，wake 永远 pending。这正是第二个红测试的成因。
   建议条件改为：`phase finalized/canceled && (in.ParentTurnID == "" || snapshot.SuspendedTurnID != in.ParentTurnID)`。

### D. notify-key 墓碑

- `ScheduleWake` 在插入前查 `IsWakeDelivered(notifyKey)`，命中即返回 `Suppressed` 且不插行（`wake_scheduler.go`）。
- `markConsumed(NotifyOnly)` 会把 notify key 写进 delivered ledger。
- 结算 wake 的 key = `turn + parkEpoch (+ -e{epoch})`；`SettlementEpoch` 只在"新增义务/重engage/结果未消费 retry bump"时推进。
- 因此：**任何一次 NotifyOnly 消费都会让该 park epoch 永久不可再唤醒**；记录本身却按设计保留。唯一缓解是 30 天 ledger 清理或新义务。

探针 2 已确认：NotifyOnly 消费后 `ScheduleSettledTurnWakeForRecord` 返回 `false`，记录仍在。

**修复方向**：结算 wake 被 `NotifyOnly` 消费且账本仍全终态时，推进 `SettlementEpoch`（或写一个"reopen"标记），让下一次 sweep 用新 key 重排；只对 `WakeReasonObligationSettled` 生效，且必须在记录仍存在、required 义务全终态时，避免 detached/策略类无限循环。

### E. 第三层自愈被无关配置门控

`sweepSettledParkedTurns` 挂在 agent-control `Reconciler` 上；而 reconciler 只在 `getAgentControlAgentStore() != nil` 时创建（`runtimeapi/agent_registry_reconcile.go`），CLI 同样要求 `localAgentRegistryStore()`。

- 纯 batch/agent_session 部署、未启用 agent registry 时，**10 分钟一次的兜底扫描根本不存在**；
- 60s 的 wait-feedback / progress 扫描只枚举"有活跃 batch 的父会话"，已全终态的 parked 父会话不在其中；
- 结果：A/B/C/D 任一路径丢边沿后，没有任何周期性补偿。

### F. 其它次级断点

| 断点 | 说明 |
|------|------|
| 崩溃遗留 `agent_session:` | 子进程被杀不会写 `session_end`；API resolver 只读 lifecycle 通知（无 registry 兜底）→ `found=false` 永久 |
| 二次运行子会话 | 完成订阅在首次终态即退订；replay 在有新终态时不重建订阅，且每进程只领一次 |
| `Runnable` 死锁 | RuntimeState 残留 `running/waiting_input` 且无 live run → 所有 drain 返回 `ErrWakeParentBusy`，无 supervision 侧修复 |
| 无 TTL | 零义务/未知前缀/消失 batch 的记录永不 settle；`DecisionWindowUntil` 不执行；只有用户中断能 abandon |
| detached 混排 | settle/run-end 不看 policy，detached 长任务会阻塞 required 清账；admission 又拒绝 resume → 记录泄漏 |

---

## 6. 调查时的工作树状态（2026-12-06）

- 未提交改动已覆盖：`AdoptSuspension`（CLI/API admission + 读路径）、`recoverStaleSubmittingWakes`（submitting 围栏修复）、`Reopen/AcceptStaleSubmittingWakePending` 存储原语。
- `go test ./internal/subagentbatch/... ./internal/supervision/...`：subagentbatch 全绿；supervision **2 个用例红**（上述 C 的两个），均为语义变更后未同步的旧断言。
- 其余宿主包未跑全量（工作树改动面较大）。

---

## 7. 修复优先级

### P0（直接消除"全完成仍 parked"）

1. **API 结果消费闭环**
   - 把 CLI 的 `localSupervisionResumePrompt` / `chat_actor_resume_results.go` 逻辑下沉到 `supervision` 或抽成共享 helper；
   - API `DeliverResume` 在"完整终态 cohort + 结果包已内联"时调用 `markTurnResultsConsumed`；
   - 若暂不内联结果，至少不能对 `HasAgentSessionObligations` 无条件跳过——否则必须保证 `subagent_wait` 一定被调用（当前只靠 prompt 文案）。
2. **结算 wake 不以 digest 为空否决**
   - `MaybeWakeParent` 对 `WakeReasonObligationSettled` 先 `buildResume`；
   - 可投递判据改为 `resume != nil && resume.TotalCount > 0`（可再加 `resume.Terminal`）；
   - 同步修改 `drainRunnable` 的预算记账判据，避免"起了 turn 却没记预算"。
3. **admission 语义收口**
   - 保留 WIP 的"账本优先"；
   - 修 legacy 无 turn 身份的空洞（条件加 `in.ParentTurnID == ""`）；
   - 更新两个红测试，并新增回归：`Phase=Finalized + 匹配 SuspendedTurnID` ⇒ `ResumeSameParkedTurn`；`Phase=Finalized + 无匹配` ⇒ `NotifyOnly`。
4. **墓碑逃生**
   - `NotifyOnly` 消费结算 wake 且记录仍全终态时推进 epoch（新存储原语，CAS 到 `episode+parked_at+version`）；
   - 或在 `ScheduleWake` 对结算类 wake 使用 `record.Version` 参与 key，保证"记录被重新观察"就能重排。

### P1（兜底与可恢复性）

5. sweep 与 agent-control store 解耦：只要 batch store durable，宿主级 ticker 就运行 `sweepSettledParkedTurns`。
6. API 子会话终态证据补 registry 兜底（对齐 CLI），并在宿主重启时为"有挂起记录但无终态行"的子会话补一条收敛行。
7. 落地 I10：`ParkedAt + hard cap`（建议 24h）→ 强制 `orphaned` + critical 通知 + 允许 abandon；`DecisionWindowUntil` 到期升级。
8. 修 `Runnable` 死锁：启动/对账时若"状态 busy 但无 live run 且有挂起记录"，用账本投影覆盖状态（或直接允许 resume）。

### P2（收敛与可观测）

9. 统一 CLI/API 的 resume 结果包与消费回执实现，消除双实现漂移。
10. 增加"挂起恢复矩阵"测试：obligation kind × {terminal, running, nil resolver, missing row, read error} × {CLI, API}，断言"要么 resume，要么显式升级"，不允许静默 parked。
11. 指标：parked 时长、wake 排队→投递延迟、suppression reason 分布、retry_exhausted 计数、sweep 空转次数。

---

## 8. 验收判据（建议）

- 构造 3 个子代理全部成功、父代理在子代理完成前已 finalize 缓存：
  - 10s 内父 turn 以同一 `turn_id` 续跑；
  - 续跑 prompt 含子代理结果或明确 `subagent_wait` 指令；
  - run 结束后 `turn_suspensions` 记录被删除，`turn.finished` 投影 finalized。
- 子代理完成行已被父代理看过（delivery=delivered）时重复上述场景，仍能续跑。
- 人为让第一次 wake 被 `NotifyOnly` 消费后，下一次 sweep 能重新投递（不再墓碑）。
- 杀掉宿主后重启：有挂起记录、无终态行的子会话在重启收敛后能 settle 或显式升级，不静默 parked。
- `go test ./internal/subagentbatch/... ./internal/supervision/...` 全绿。

---

## 9. 2026-12-12 实施修订：异常必须可返回，完成仍须有证据

### 9.1 新确认的阻塞结构

终态恢复与“父任务能否完成”曾共用过强的 ready 条件，导致缺行、读失败、无进展及消费预算耗尽只能静默等待。此时把未知状态强制改为终态虽然可以解除等待，却会丢失义务与结果消费约束；两者都不可取。

本轮另外确认两个活性缺口：

1. **CLI 扫描启动依赖 registry**：`startLocalRegistryReconcile` 在无 ActorRegistry / durable registry 时提前返回，原来的 turn sweep 因此也不启动。现在改在 host admission、事件持久化接线完成后独立启动，立即执行有界 pass，再每 5 分钟扫描，Close 负责取消与 join。
2. **有限扫描窗口饥饿**：只按 `updated_at ASC LIMIT N` 读取，旧的去重 attention、忙父 agent 或反复读错行可长期占据前 N。现在由 SQLite v18 的 `sweep_seq` 事务轮转工作集，先让出位置再调用 resolver；重启不丢位置，不伪造进度或修改 turn version。

### 9.2 当前协议

```text
已确认全终态 + 完整结果消费 --严格 Complete--> 正常完成门禁
unknown / read error / 耗尽 / 决策窗过期 / 无进展
    --准入 + 精确 claim--> 非终态 attention resume --> needs_attention
```

- attention 使用同一逻辑 turn，把可读 sibling、异常原因及决策入口交还父 agent；不改子执行终态、不自动取消、不置 `ResultsConsumed`，也不清空/重置 retry attempt。
- 缺失 resolver、缺行或读失败保留 `unknown` / `obligation_read_failed`；批次、轻量 child、Team、background job 都不能因控制工具被调用或读错误而假装终态。
- 每个未终态义务 5 分钟无进展会产生决策检查；这不是子执行 hard cap，不再沿用 §7 的“24h 强制 orphaned”建议。正常长任务可以继续，健康 sibling 心跳不能掩盖停滞项。
- attention 回执按捕获的 episode / parked-at / generation 与异常键去重。普通 repark 不续发同一异常；新工作、新事实或新停滞锚点才允许新决策。claim 过期可恢复，迟到接受不能覆盖新 cohort。
- park payload 与 lease reset 原子写入，避免并发恢复 lease 被第二次 reset 擦除；accepted bookkeeping error 仍发布已恢复事件，不向父 actor 再提交通用 fallback。

部分结果汇报仍沿用 delta/watermark、失败优先与成功 debounce；attention 是独立的异常决策路径，并不把所有 partial 改成终态或绕过结果消费。

### 9.3 证据与未承诺范围

回归覆盖 unknown/read error 保留 sibling、预算耗尽、决策窗口、无进展、并发 claim、迟到接受、新义务 generation、SQLite 重开、过期 claim、扫描轮转/回滚/饥饿、CLI 无 registry 启动/并发 once/Close 取消，以及 CLI/API 的 accepted/rejected 公告和 critical fallback。

这不是现场恢复或上线证明：测试使用临时 store，未改现场数据库、未重启目标进程。跨库的 prompt 接受与 receipt 不是原子提交，接受后崩溃仍可能重放；attention receipts 暂无 TTL 清理。5 分钟扫描也不是 5 分钟送达 SLA；runtime 停机、store 故障、actor 不可准入仍会延迟恢复。完整 API 包的历史长跑曾超时，不能以定向回归代替全仓通过声明。

## 10. 2026-12-12 现场续查：重复结束声明不能关闭消费门禁

### 10.1 现场证据与根因

只读检查 `session_20261212112716_gxaYlUvC` 的 HTTP、日志与 SQLite 后确认：同一逻辑 turn `turn_0030985c-1fb1-4c57-be9b-84d3bafe6b6a`、episode `ep_37e68442-5676-4fb4-9749-f7f763631d7e` 在 epoch 7 / 8 / 9 接受恢复；`ParkedAt=2026-12-12T06:30:35.3373776Z` 保持不变，`results_consumed=0`。父 agent 说“已处理重复通知”后再次 parked 是未完成结算的可观察症状，不是可以忽略的通知噪声。

现场 cohort 同时包含取消批次、轻量 child 与三个 required jobs。两条缺口叠加：

1. 终态 wait 只交付 child/task 结果，漏掉 job 正文。rollup 或单独 `job_output` 不能为整组原生消费 receipt 补证。
2. child 的 runtime/identity 快照仍为 `idle / pending / ready`，压过已有 versioned terminal lifecycle；终态账本与结果读取因此不一致。泛化为“idle 就成功”会错误结算仍有新执行或交互的 child，不能作为修法。

### 10.2 源码闭环

- broker 共享物化整个 required cohort，加入 typed job results；job 读取验证 owner、身份、终态、退出码、输出 offset/drain 与 UTF-8。当前 16 KiB 上限，额外读取一字节探测截断；日志前缀被裁剪、读错、超限或未 drain 均不能确认完整消费。
- child 读取以 lifecycle 前后两次版本/状态/引用/进度检查及 latest run 检查围栏保护，只窄化修正稳定终态下的 idle/pending/ready。live/unknown execution、新 run、待审批/问题/tool 或运行中 task 不被旧完成覆盖。
- 没有最终报告时，读取该 lifecycle 精确引用的 completion mailbox 行，验证父子、类型、时间和状态，返回完整记录及明确无最终报告说明；`ResultDisposition=unavailable`，不把通用 idle 通知算作有用审计产物。legacy 无引用仍未证明。
- CLI/API 终态读取共用 broker 契约，避免 reconcile、审批过期、actor 创建和 store/manager 懒初始化。终态空批次立即 inspect，不空等，也不签发空结果凭据。
- 原生私有 receipt 加入 job 正文校验并固定 settlement identity。完整渲染结果真正进入父历史后，才按精确 session / turn / episode / parked-at / epoch / cohort 确认消费；run end 再严格汇合。取消、失败及非零退出码仍保持原分类。

`TestTerminalWaitMixedResultsReleaseTurn` 将取消批次、idle/ready child 与三个 required jobs 接入实际结果持久化代码路径（注入写入回调）及 run-end settlement：只有完整原生读取且回调成功才解除挂起；缺 job、截断、篡改、旧代际及写失败均保持门禁。该测试不是宿主历史真实落盘的证明。CLI/API 另测整组返回、无报告 completion、复用 child 的新 user 边界、无懒初始化及读失败。

### 10.3 验证发现与残余边界

验证中另发现 HTTP 原生 header timeout 与 provider guard 使用相同计时窗口时的归因竞争：Go transport 的 header timeout 可通过 `errors.Is` 等同 `DeadlineExceeded`，但 task context 仍活着。修复只排除该 header 签名的错误取消归因，保留真实 task/batch/provider deadline；先用确定性 alias 复现，再做 guard 重复回归，没有放松原断言。

全包复验还重现了交互进程退出信号先于 job 终态更新的竞争：`CloseTerminal` 被 `doneCh` 释放后，偶尔读到 `running`。用退出发布点的同步观察探针，确定性复现 completed/canceled/timed-out 三类旧状态；pipe/PTY 均改为先执行原终态转移再发布退出，不放松 PowerShell 关闭断言。这是验证中新发现的独立顺序缺陷，不是现场重复续跑的根因。最终测试范围与历史失败见计划文档 §10.3。

以下限制仍在：job 超限没有分页聚合消费协议；child 的 latest-user 历史边界不是严格 run-body 关联；旧 completion 引用缺失、超出有界 mailbox 扫描或 timeout/orphaned 分类不一致仍拒绝补证；job-only run-end 保留既有兼容分支，本轮混合 receipt 不构成其全面重设计。历史与控制库的写入不是跨库原子提交，也不承诺 exactly-once。

现场进程启动于 `2026-12-12T03:27:14Z`，仍是旧二进制。源码/测试通过不证明该进程已加载修复，更不证明原 parked 会话已恢复；本轮没有修改其数据库、重启或执行人工清账。
