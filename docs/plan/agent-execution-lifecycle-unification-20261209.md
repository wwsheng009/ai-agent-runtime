# 父子 Agent 执行生命周期统一架构与实施补充

- 日期：2026-12-09
- 状态：实施中
- 关联设计：[agent-turn-state-architecture-20261207.md](agent-turn-state-architecture-20261207.md)
- 关联实施：[agent-turn-state-implementation-20261207.md](agent-turn-state-implementation-20261207.md)

## 1. 本次补充解决的问题

原简化方案已经把**父 turn 的恢复状态**收敛到 `turn_suspensions`，但没有收敛完整的**子执行生命周期**。因此同一用户动作可能同时出现在：

- `turn_suspensions`：父 turn 是否等待 obligation；
- `subagent_batches/subagent_tasks`：批次和任务事实；
- agent session / agent-control：子会话的运行记录；
- `supervision_lifecycle_notifications`：终态通知和用户操作状态；
- broker/background job：外部执行句柄；
- UI agent list / dynamic status：多个投影缓存。

这些对象有不同的状态词（`closed/stopped/done/terminated/failed`），且 UI 曾把“terminal 总数”显示成“done”。这不是单纯的渲染问题：父 turn 可能已经 parked，而子任务后来才终态；或者子调度器未初始化，批次先 queued 后失败。

本补充的目标不是再增加同步表，而是删除状态重叠：

> 一次执行只有一个 `ExecutionRecord` 权威状态；父 turn 只保存一个 `obligation_id` 引用；其它列表、通知、动态状态全部是只读投影。

## 2. 唯一领域对象

### 2.1 ExecutionRecord

`ExecutionRecord` 是所有异步父子执行的唯一生命周期事实。它可以由 batch、轻量 agent、team 或 background job 创建，但生命周期字段统一：

```go
type ExecutionRecord struct {
    ExecutionID       string
    RootScopeID       string
    ParentSessionID   string
    ParentTurnID      string
    ParentEpisodeID   string
    ParentToolCallID  string
    Kind              ExecutionKind // batch/task/agent_session/team/job
    Status            ExecutionStatus
    ResultDisposition ResultDisposition
    ErrorClass        string
    Summary           string
    ResultRef         string
    CreatedAt         time.Time
    StartedAt         *time.Time
    FinishedAt        *time.Time
    Version           int64
}
```

规范状态只有：

```text
pending -> running -> succeeded
                    -> failed
                    -> canceled
                    -> timed_out
                    -> orphaned
```

`closed`、`stopped`、`done`、`terminated` 不再作为领域状态；它们只能在旧导入/显示层被转换，不能写入新状态机。

### 2.2 两层关系，不再双写

- `ExecutionRecord`：唯一写入执行状态的对象；子执行器只能 CAS 更新它。
- `turn_suspensions`：只保存父 turn 的 `obligation_ids`、恢复状态、结果消费状态；不得复制子执行状态、错误、成功计数。
- batch/task/session/team/job 原领域表：保留领域特有字段（任务 spec、会话上下文、team plan、job command），但不得再独立写第二套生命周期终态；它们只能通过 `ExecutionID` 关联并作为领域详情读取。
- notification、agent list、dynamic status：只读 `ExecutionRecord` 投影，不能反向驱动状态。

### 2.3 普通 `subagent_spawn` 的异步语义

普通 `subagent_spawn` 与 `subagent_spawn_batch` 都是异步执行。父工具调用返回 handle 后，子 actor 可以先进入 terminal；这不代表父 turn 已结束，也不代表父 turn 必须立即新开一个 turn。父 turn 是否继续只由自己的 `turn_suspensions` 和当前 tool/turn 状态决定。

因此 UI 必须同时展示两个维度：

```text
parent turn: running | parked | done
child execution: pending | running | succeeded | failed | ...
```

`child succeeded` 与 `parent turn running` 同时出现是合法的异步中间态；不合法的是 child 仍 running 却被 AgentControl 的 stale `closed` 覆盖，或 child failed 被显示成 done。

### 2.4 唯一写者

每个 `ExecutionID` 只有 `ExecutionStore.Transition` 能改变 `Status/ResultDisposition/Error/Summary/FinishedAt`：

```go
Transition(ctx, executionID, expectedVersion, TransitionRequest) (ExecutionRecord, error)
```

创建、启动、终态、取消、超时、孤儿化都走同一 CAS API。禁止：

- batch 自己写终态 + notification 再写终态；
- agent session 自己写 `closed`，supervision 再推导 `terminated`；
- UI/notification ack 修改执行状态；
- parent turn 复制失败/成功字段。

## 3. 父 turn 关系与恢复

父 turn 只保存：

```text
obligation_ids = [execution_id, ...]
```

`ObligationViewResolver` 只读 `ExecutionStore`：

```text
pending/running -> parent remains parked
succeeded/failed/canceled/timed_out/orphaned
    -> parent is eligible for resume
result_disposition=available/unavailable
    -> describes captured result evidence; does not change terminality
```

失败也是可恢复终态。失败不等于成功，但必须允许父 agent 被唤醒，让它选择重试、降级或结束。`result_disposition` 独立描述结果证据：有摘要、错误说明或结果引用时为 available，终态无结果证据时为 unavailable；后者不得阻塞父 turn 恢复。执行状态本身 unknown/缺失才按 unresolved 处理，不能借结果不可用推断执行仍在运行。

恢复唯一时序：

```text
create ExecutionRecord
  -> return execution_id
  -> parent parks with execution_id
  -> child CAS transitions ExecutionRecord to terminal
  -> ExecutionStore emits in-process terminal callback (no durable wake queue)
  -> TurnResumeService.Nudge(parent turn)
  -> parent receives normalized ObligationView
  -> parent marks results_consumed
  -> TurnResumeService.Complete
```

若父 turn 被取消：

```text
parent cancel
  -> CAS transition all owned nonterminal ExecutionRecord to canceled
  -> mark parent suspension done/abandoned in one TurnResumeService transition
```

不得只取消父 turn 而留下孤儿 child execution。

## 4. UI 规则

### 4.1 Agent 列表

只显示当前 `root_scope_id` 下、当前 parent turn/episode 关联的 ExecutionRecord。历史 closed/stopped 记录必须标记为 historical，不得混入当前 Waiting 列表。

### 4.2 动态状态

只显示规范状态：

```text
1 running · 1 succeeded · 2 failed
```

禁止把 `failed/canceled/timed_out/orphaned` 累加到 `done`。

### 4.3 显示状态不是控制状态

UI 不得通过“列表空了/显示 closed”触发 parent resume；只有 ExecutionStore terminal callback + TurnResumeService 才能触发恢复。

## 5. 强制准入与错误闭环

异步执行入口必须在持久化前验证执行内核：

```text
scheduler/executor/worker unavailable
  -> return scheduler_unavailable
  -> no ExecutionRecord
  -> no batch/task row
  -> no parent park
```

禁止 `queued -> immediate failed` 作为“执行能力检查”路径。

## 6. 删除目标

本补充实施完成后，以下不再是生命周期状态源：

- agent-control 的 `closed` 字段（保留领域关闭原因，但由 ExecutionRecord 映射）；
- supervision notification 的 `SupervisionState` 终态（保留通知内容，不再拥有执行状态）；
- batch/task 自己的独立 terminal 判断；
- broker job 的 `stopped/done` 到父 turn 的隐式映射；
- UI agent list 的历史状态计数。

保留这些表作为领域详情或审计数据，但只能通过 `ExecutionID` 读取，不能双写为第二生命周期。

## 7. 分阶段实施

### U0：冻结边界

- [x] 明确 `turn_suspensions` 只负责父 turn 恢复；
- [x] 异步 batch 在 scheduler 缺失时不创建 queued 记录；
- [x] UI failed 与 done 分开计数；
- [x] batch 的 `BatchID` 明确作为 canonical `ExecutionID`，不新增第二行/第二写者；
- [x] 普通 `subagent_spawn` 的 `AgentRecord.SessionID` 明确作为 canonical `ExecutionID`（CLI/API 输出），不新增生命周期行；
- [x] 新增 `ExecutionIdentityFromObligation`：batch/agent_session/team/job 四类 obligation 到 `(Kind, DomainRecordID)` 的唯一映射，不查库、不分配新行。

### U1：统一执行状态契约

- [x] batch 的 `BatchID` 明确作为 canonical `ExecutionID`，新增规范 `ExecutionStatus` 映射，不新增第二持久化行；
- [x] AgentControl 终态不再覆盖 canonical runtime snapshot（CLI/API）；缺少 runtime 状态才允许 identity fallback；
- [x] agent 列表与注册表对账：runtime 状态为 running/waiting_* 时，容器 `closed` 不得判定为执行终止（CLI 快照与 API SessionBindingLookup 同口径）。
- [ ] 新增完整 `ExecutionStore` 与规范状态/结果 disposition；（当前阶段只完成 batch alias 与读投影边界，未宣称完成）
- [x] 新增只读派生 `ExecutionRecord` 契约：`ExecutionRecordFromBatch` / `ExecutionRecordFromView` + `ResultDisposition`；由领域行投影得出、不新增持久化表、无双写；`ExecutionStatusFromObligationState` 与 `ObligationStateFromExecution` 互为逆映射；回归测试 `TestExecutionRecordFromBatchIsDerivedNotDuplicated`、`TestExecutionStatusRoundTripsThroughObligationState`、`TestDispositionRequiresResultEvidence`；结果可用性不参与 join 终态判定。
- [x] `normalizeObligationView` 与 `terminalObligationView` 的 `Terminal` 改为由 `ExecutionTerminal(ExecutionStatusFromObligationState(state))` 推导，detail resolver 无法返回 State/Terminal 矛盾的视图；回归测试 `TestNormalizeObligationViewDerivesTerminalFromState`。
- [x] 新增 `ExecutionRecordReader` 读契约（`LoadExecution` / `ListExecutionsForParent`）与 `BatchExecutionReader` 适配器、`ExecutionRecordsFromViews` 桥接；仍只读领域行、无第二张表。修复 view 适配器误用带前缀 obligation ID 的问题，统一经 `ExecutionIdentityFromObligation` 取得领域主键和 kind；回归测试 `TestBatchExecutionReaderExposesOneRecordPerBatch`、`TestExecutionRecordsFromViewsPreservesParentLink` 同时验证执行身份与父关联。view 仅有 `UpdatedAt` 观察时间，不再据此伪造 `CreatedAt/FinishedAt`；真实生命周期时间只能由领域 owner 提供，缺少证据时保持零值/nil。
- [x] `/agents` picker 行（`chatAgentPickerStatusFromRecord`）补齐 `ExecutionID`，与其余子代理视图口径一致；回归测试 `TestChatAgentPickerStatusCarriesExecutionID`、`TestChatAgentBatchItemExecutionIdMatchesChild`。
- [x] 修复 `agentStatusNeedsIdentityFallback` 错误的终态回退：只有 `missing/unknown/空` 允许回退身份行；已有 runtime 状态（包括 failed/timed_out/stopped/idle）不得被身份 closed 覆盖。此前“closed 前置不影响终态”的说明错误，closed 恰是发生覆盖的触发条件。回归测试 `TestAgentStatusTerminalExecutionIsNotIdentityFallback`、真实 registry 读取路径 `TestClosedIdentityPreservesRuntimeOutcomeInRegistryProjection`。
- [x] `agentcontrol.AuditAgentSessionConsistency` 的终态判定收敛为 `agentSessionTerminalSnapshot`：live runtime 状态优先于容器 closed；`closed/stopped/...` 由共享词表判定；无状态时才用容器标志。回归测试 `TestAgentSessionTerminalSnapshot`、`TestAuditSkipsTerminalIssueForLiveRuntime`。
- [x] 新增 `ExecutionStatusFromRuntimeStatus`，`agentstatus.ApplyRuntimeState` 在投影时同时写入 `AgentStatusResult.ExecutionStatus`（规范状态），读者无需再从 `status` 字符串自行解析；回归测试 `TestExecutionStatusFromRuntimeStatusIsSingleMapping`、`TestApplyRuntimeStateCarriesExecutionStatus`。
- [x] `toolbroker.synthesisStatusClass`（subagent_wait/合成包）改为经共享执行词表分类；task/session-only 的遗留拼写（`idle/complete/success`→completed、`failure/error/failed_with_result`→failed、`skipped/cancelled`→canceled）在查表前显式保留。回归测试 `TestSynthesisStatusClassUsesSharedVocabulary`、`TestSynthesisPacketNeverCountsFailureAsCompleted`。
- [x] 修复 6931b2fe 引入的回归：`idle`（子会话完成后回到空闲）曾被误映射为 pending，导致 `TestAPITerminalWaitDeliversDirectResult` 的 ReadyCount=0、子代理永远等不到；显式保留 `idle`→completed 后恢复。该回归由 API 端到端测试发现，映射单元测试同步修正期望。
- [x] obligation join 已改为先经 `ExecutionIdentityFromObligation` 解析 kind，再分派到 batch/agent_session/team/job 读取，调用方不再用字符串前缀自行判断 kind；
- [x] 新增 `ExecutionStatusFromTask`，CLI `localBatchTaskStatusResult` 与 API `apiBatchTaskStatusResult` 均不再直接枚举 TaskSucceeded/TaskFailed/...；task→ExecutionStatus→wire status/ExecutionStatus 走同一映射。补齐遗漏的 `TaskParked→ExecutionRunning`：子 turn 暂停等待义务仍是非终态，不得返回空状态。回归测试 `TestExecutionStatusFromTaskIsSingleMapping`、`TestChatAgentBatchItemExecutionIdMatchesChild`、`TestAPIBatchTaskStatusResultUsesExecutionVocabulary`、`TestParkedBatchTaskRemainsRunningInLocalSnapshot`。
- [x] 新增 `TurnSuspension.ExecutionIDsByKind/ExecutionIDsOfKind`；`ObligationBatchIDs` 也改为经同一映射分派，四类 accessor 与 join 共用一套 kind 判定；回归测试 `TestExecutionIDsByKindPartitionsThroughIdentity`。
- [ ] batch/task、agent session、team、job resolver 全部输出统一 `ExecutionRecord`；
- [ ] 删除调用方对 `closed/stopped/done/terminated` 的直接判断。（部分：`supervision.ProjectAgentCompletion`、`childRunTerminalStatus`、API `completeSupervisedRun`、CLI/API `isStoppedSessionStatusText`、CLI ACP `acpSubagentEventSucceeded` 已收敛到 `subagentbatch.ClassifyChildCompletion`；后者再委托 `ExecutionStatusFromRuntimeStatus`，只保留 task-only aliases；其余多为无关领域的同名状态，未强行改动。）

### U2：统一父子关联

- [x] 已核实：batch 行持久化 `RootScopeID/ParentSessionID/ParentTurnID/ParentToolCallID`；轻量子 agent 由 supervision 通知携带 `ParentTurnID/ParentEpisodeID`；team/job 投影输入同样带 turn/episode。
- [x] batch 行新增 `parent_episode_id`（migration v14），派发时由 `loop.episodeID` 写入，`BatchTerminalLifecycle` 透传；回归测试 `TestBatchPersistsParentEpisode`。
- [x] parent cancel 统一取消 owned execution：新增 `SubagentBatchCoordinator.CancelOwnedForParent`，按 `parentSessionID + parentTurnID` 先取消本进程 worker，再把该 turn 所有非终态 batch 经唯一终态写者 `convergeBatchTerminal` 收敛；`AbandonSuspendedTurn`（ESC/interrupt 显式放弃）已接入；回归测试 `TestCancelOwnedForParentConvergesOnlyThatTurn`。
- [ ] terminal callback 只从 `ExecutionStore` 发出。

### U3：统一投影

- [x] dynamic status 只读当前 parent turn obligations（failed/skipped 不计入 done，已加回归测试）；
- [x] notification/agent 读投影不再把容器 `closed` 或身份 `closed` 覆盖成执行终态（CLI `localAgentStatusFromRecord`、CLI 快照、API `snapshot`、API `SessionBindingLookup` 四处在场）；
- [x] 新增 `TerminalOwnerForKind` 单一 owner 映射与 `IsLiveExecutionStatus` / `IsTerminalIdentityStatus` 共享分类；CLI 与 API 均已改为调用同一分类器，不再各自维护状态词表；
- [x] 新增 `ObligationStateFromExecution` / `ObligationStateFromRawStatus` 作为唯一的状态→父 join 词表转换；`BatchStatusObligationState` 改为其薄别名，batch 与非 batch 状态不再各自映射；回归测试 `TestObligationStateFromExecutionCoversEveryState`、`TestObligationStateFromRawStatusIsTheOnlyRawClassifier`。
- [x] `JoinObligationViews` 的 batch 分支 `Terminal` 改为 `ExecutionTerminal(ExecutionStatusFromBatch(...))`，不再直接调用 `BatchStatus.Terminal()`；State 与 Terminal 来自同一映射，回归测试 `TestBatchObligationViewTerminalAgreesWithExecutionMapping`。
- [x] 新增 `ExecutionStatusForAgentSessionEvent` / `ObligationErrorClassForExecution`；CLI 与 API 的 agent_session resolver 均改为 event→execution→obligation 单链映射，删除各自手写 switch；回归测试 `TestExecutionStatusForAgentSessionEventIsSingleMapping`、`TestObligationErrorClassForExecution`。
- [x] 新增 `ExecutionStatusForTeamStatus`；CLI 与 API 的 `teamObligationState` 均删除手写 switch，改为 team status→execution→obligation 单链映射；回归测试 `TestExecutionStatusForTeamStatusIsSingleMapping`、`TestTeamStatusMapsToObligationStateEndToEnd`。
- [x] 新增 `ExecutionStatusForBackgroundJobStatus`；background 包的 `backgroundJobObligationState` 改为委派共享映射。至此四类 obligation（batch/agent_session/team/job）状态推导全部同源；回归测试 `TestExecutionStatusForBackgroundJobStatusIsSingleMapping`、`TestAllExecutionKindsShareOneTerminalVerdict`。
- [x] `JoinObligationViews` 的 batch 分支只取一次 `ExecutionStatus`，`State`/`Terminal` 均由该值推导，消除二次映射；回归测试 `TestJoinObligationViewsUsesOneExecutionValuePerBatch`。
- [ ] agent list 只读 ExecutionStore；
- [ ] notification 只读投影，不拥有终态。

### U4：删除重叠状态
- [x] 新增 `TestLegacyLifecycleTablesNeverRecreated`：新库迁移后 `parked_turn_states`/`supervision_wake_*` 四张退役表必须不存在，防止以兼容镜像名义把旧表加回来。
- [x] 端到端验证失败/取消终态释放父 turn：`TestTurnResumeFailureOutcomeReleasesParent`（failed 子批次 → Nudge 注入 → parent running + 携带 `ObligationFailed` 视图）、`TestTurnResumeCanceledOutcomeReleasesParent`（canceled 同理）；证明失败不再停留 parked。
- [x] 跨重启恢复端到端：`TestTurnResumeSurvivesRestartMidDelivery` —— 模拟进程在 lease+注入后、MarkTurnRunning 前死亡（关闭 store 再重开），新 `TurnResumeService` 的 `RecoverExpired` 必须回收过期 lease、收敛到 running、且只注入一次。
- [x] 终态矩阵补齐超时：`TestTurnResumeTimedOutOutcomeReleasesParent` —— timed_out 子批次同样释放父 turn，携带 `ObligationTimedOut` 视图，无结果证据时 `ExecutionRecordFromBatch` 的 `Disposition=unavailable`，但仍成功注入恢复。至此 succeeded/failed/canceled/timed_out 四种终态释放路径全部有测试。
- [x] `supervision` 运行态枚举与共享执行词表对齐：新增 `TestRunStatusAgreesWithExecutionVocabulary`（live 运行态不得映射为终态、全部终态运行态必须映射为终态或属于明确允许的 supervision-only 拼写）；该测试发现并修正 `ExecutionStatusFromRuntimeStatus` 缺少 `canceled` 的缺口。
- [x] batch 终态投影（API `supervision_batch_projector.go` 与 CLI `localSubagentBatchLifecycleProjector`）的 disposition switch 改为按 `ExecutionStatusFromBatch(terminal.Status)` 分派，不再按 `BatchStatus` 字面比较；回归测试 `TestBatchTerminalDispositionFollowsExecutionVocabulary`。
- [x] `supervision.JoinTerminalStatuses` 改为由 `runTerminalStatuses` 表推导（排序输出），消除“表与枚举各写一遍”的漂移面；回归测试 `TestJoinTerminalStatusesDerivedFromTable`、`TestLiveRunStatusesAreNotTerminal`。

- [ ] 删除或降级旧终态字段的写者；
- [x] 删除 `JoinObligationViews` 的 required 集合为空时回退全部 obligation 的分支；未声明策略已由 `RequiredObligationIDs` 默认 required，显式 detached/explicit_followup 不得被重新纳入阻塞集合。回归测试覆盖全非阻塞、required+detached 混合、无策略仍阻塞。此项仅证明 join 选择正确，不代表无 required 的父 turn 已完成恢复。
- [x] 修复 park 覆盖丢失义务：`ParkTurnSuspension` 原为整行 upsert，任何一次部分挂起都会用空列表覆盖 `obligation_ids_json`，父 turn 随即忘记自己还欠什么（诊断实测修复前 `obligations=[]`、账本 `n=0`）。现改为同一事务内读旧值并与新值求并集，policies 按“已有优先、传入覆盖”合并；移除只能走显式 `ClearTurnSuspension`。回归测试 `TestParkTurnSuspensionMergesObligations`、端到端 `TestTurnResumeAfterReparkDeliversFullCohortOnce`（二次挂起后仍一次性交付完整义务集，且不重复恢复）。
- [x] 修复等待窗口刷新用错账本：target 模式下窗口结束用“挂起 turn 账本”刷新，丢弃了产生该 cohort 的 `TargetLedger`，目标结果永不物化。现按来源刷新（`refreshCohort`），两类来源互不替代；同时保留窗口前 baseline，否则 `terminal_delta` 恒为空。
- [ ] 删除其余 parent/child fallback 读取；
- [x] 删除 obligation resolver 的双契约：此前每一类义务都有 terminal-only 与 detailed-view 两套接口与 join 内 type-assert 回退，现只保留 view 契约（`AgentSessionObligationViewResolver` 等），`JoinObligationViews`/`BuildWaitLedgerWithResolvers`/`BatchObligationSource` 均单一路径；五处 host 实现与测试假实现同步收敛，行为不变（subagentbatch/supervision/agent 全绿）。
- [ ] 删除兼容分支和双写路径；
- [x] 端到端测试：跨重启 `TestTurnResumeSurvivesRestartMidDelivery`、取消 `TestTurnResumeCanceledOutcomeReleasesParent`、失败 `TestTurnResumeFailureOutcomeReleasesParent`、超时 `TestTurnResumeTimedOutOutcomeReleasesParent`、scheduler unavailable `TestStartBackgroundRejectsMissingSchedulerBeforePersist` / `TestStartBackgroundWithoutExecutor`。

### 测试health说明（2026-12-10 更新）

- `TestProjectBackgroundJobTerminal_AttemptsOneShotDelivery` 已修复。实测 `runnable("sess-delivery")=false`：同周期投递受“本进程持有会话租约”门槛约束（要求 `lease.PID == os.Getpid()`），而 fixture 既没取得租约、也没登记该 turn 的义务。门槛是**有意**的安全约束（resume 只能变更本进程持有的会话），因此修的是 fixture：代当前进程取得租约。该用例在 pre-goal baseline `782676e1` 上同样失败（独立 worktree 验证）。
- `TestAPITerminalWaitDeliversResults` / `TestLocalTerminalWaitDeliversResults` 已修复。两个 fixture 都只 park 了 helper 自带批次，从未把被测批次与直接子会话登记为义务；且 `settles_during_wait` 的完成钩子挂在 `GetBatch` 上却不限定批次，读 helper 批次时就把目标批次提前置为完成，使首个账本快照直接全终态、等待窗口打不开。配合 `ParkTurnSuspension` 合并修复后，CLI、API 两侧全绿。
- `TestAPITerminalWaitDeliversDirectResult` 曾由 6931b2fe 的 synthesis `idle→pending` 映射引入回归，已在 f1abfe86 修复。
- 已知非代码失败：`internal/api/runtimeapi` 全量运行时偶发 `TempDir RemoveAll cleanup: The directory is not empty`（后台 goroutine 与临时目录清理竞态，隔离运行通过）；`cmd/aicli/commands` 的 `TestRunMCP*` 在把 `GOTMPDIR` 指向非系统临时目录时会因 MCP 写盘守卫整体失败——环境假阳性，去掉 `GOTMPDIR` 后该包全量通过（265s）。
- 当前实测：`cmd/aicli/commands` 与 `internal/{subagentbatch,supervision,toolbroker,agent}` 全量通过；`internal/api/runtimeapi` 除上述清理竞态外通过。

## 8. 验收标准

1. scheduler unavailable 时不存在 queued execution，也不存在 parked parent。
2. child failed 时父 turn 收到 `failed + result_disposition=available`，可以恢复；不会永久 parked。
3. child canceled/timed_out/orphaned 与 succeeded 在 UI 中分别显示。
4. agent list、notification、dynamic status 对同一个 `ExecutionID` 显示同一个规范状态。
5. parent cancel 后不存在该 parent episode 的 nonterminal owned execution。
6. 重启后只从 `ExecutionStore + turn_suspensions` 恢复，不读取 UI/notification 推断状态。
7. 代码中不存在第二个 execution terminal writer，不增加兼容双写。
