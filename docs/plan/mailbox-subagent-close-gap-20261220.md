# Mailbox 子会话关闭缺口与修复方案：subagent_close 后父 turn 持续 waiting

> 日期：2026-12-20
> 状态：**部分实施，仍有集成与验证缺口**（当前工作区），不是“只剩发布验收”。§0.1 是最新主子 agent 边界；§1–§7 保留现场记录与当时源码分析，后文旧方案均受 §0.1 约束，不要求照搬其中的多层关闭状态管理。定向测试通过不等于 T1–T24 或发布验收全部通过。
> 范围：CLI / API 两个宿主中，已被父 turn 接受为 required 的 direct child（单次 `subagent_spawn`）如何在运行中、尚未运行或已停放时关闭，并把真实终态交给父模型。
> 关联文档：
> - [Agent 邮箱协作架构 v2](../architecture/agent-mailbox-coordination-v2.md)
> - [Agent 邮箱协作实施方案](agent-mailbox-coordination-implementation-20261213.md)
> - [多 Agent 托管 Turn：缺口清单与简化方案](../archive/plan/multi-agent-parked-turn-gap-and-simplification-20261206.md)

## 0. 结论（TL;DR）

**父 turn 等的是一份缺失的子任务结果，而不是子会话停止的通知。** 关闭会话、提交终态、交付消息和父模型消费是四件不同的事。

- **现场记录（CLI）**：`session_20261218193702_itIjnozO` 的 `turn_b593579f`、`turn_ea8130f0` 都在关闭运行中的 direct child 后进入 `waiting`。工具返回 `stopped/closed`，日志为 `actor_stop interrupted=false`；快照中未见两个 child 的 actor、lease、终态事件或对应 outbox / mailbox 结果。两条 required 记录仍在。
- **源码推导**：`RetirePendingInteraction` 先清 `CurrentTurnID`，`StopAsync` 再取消 run。按此顺序，finalization 的 ownership 校验会返回 `errSessionRunSuperseded` 并抑制 `session_end`；这条路径也没有发出 `session_interrupted`。该错误是推导出的分支，**不是现场日志中的异常**。API 有同类顺序，未据此断言 API 已现场复现。
- **阻塞机制**：没有终态事件，completion 订阅无法投影；close 又不直接结算。现场两轮分别只剩缺结果的 required task，Gate 判为 `pending_children`、`WakeSeq=0`，等待器没有可唤醒的结果，goal driver 持续 `defer mailbox_waiting`。若无外部介入，等待可无限持续。
- **修复方向**：父侧只投递关闭请求，由收件侧运行时取消并收尾，报告真实终态；崩溃与投递失败沿既有运行时恢复路径处理。不能靠父侧删除 required、缩短等待或伪造成功解卡，也不为此再造一套父侧关闭状态机。

### 0.1 最新边界：可查询、可发消息，不直接改 child 状态

主 agent 可以通过工具查询子 agent 的状态、事件和已有结果，也可以发送普通消息、任务或控制信号。**禁止的是父侧直接修改子 agent 状态或接管生命周期，不是查询本身。**

```text
只读查询：解析身份与权限 → 读取状态/事件投影 → 返回观察结果
发送请求：解析身份与权限 → durable mailbox → 唤醒收件侧 → 返回 accepted/queued
收件侧：  校验请求 → 自己处理运行/取消/关闭/恢复 → 回报真实结果
```

- 查询入口不能顺带 close、reconcile、revive、清理或回写 child 状态；正常只读查询继续保留。
- 父侧投递失败不回退为直接操作 child actor。唤醒失败与持久化失败分开处理，不伪造收件侧执行成功。
- `subagent_close/input/resume/approve/answer` 的模型工具回执仅表示请求受理；子侧负责运行权、交互校验及后续动作。
- 当前派发集合对应的真实 terminal 报告全部交付并消费后，父 turn 可以结束，不要求逐个查询或关闭 child。旧 turn 或旧执行代次的结果不能满足新任务。
- 父侧可维护自身派发集合与报告消费游标，但不维护 child 的镜像生命周期。人类/管理员的同步管理入口独立，不据此开放模型直接写状态。
- 后文 A/B/C 是旧方案的故障分析分解，不是要求父侧新增三套编排。确需恢复、重试或清理时由收件侧运行时及既有存储机制负责，复用同一真实结果来源。

## 1. 现场与证据

§1.1–§1.4 保留故障发生时采集的材料，“当前”均指当时的快照。本次修订未重新访问现场会话或数据库。§1.5 起的代码锚点按审查时工作区（HEAD `80adc26c`，含未提交变更）定位，以函数名为准。

### 1.1 现场会话

| 项目 | 值 |
|---|---|
| 宿主 | CLI 本地 host（pid 41652；`/debug/chat/status`：`runtime_core=session_actor`、`transport=in_process`） |
| 父会话 | `session_20261218193702_itIjnozO` |
| 当前 turn | `turn_ea8130f0-017b-4949-b708-7d18c3120ffe` |
| 当前状态 | `status=idle`、`turn_phase=waiting`、`current_turn_id=turn_ea8130f0-...`、`finalized_turn_id=turn_a179e44a-...` |
| 前一个 waiting turn | `turn_b593579f-39aa-421c-a06a-f64904e4f861` |
| 子会话 1 | `session_20261220105057_ZTTxhFgo`（spawn 引用 `session_ref_7536b286d63b`） |
| 子会话 2 | `session_20261220110500_pxjrDGWg`（spawn 引用 `session_ref_ee56bb90f7f6`） |

### 1.2 时间线

时间为 UTC，括号内为本地时间（CST，UTC+8）。

| 时间 | 事件 |
|---|---|
| 02:47:55.216Z（10:47:55） | 用户提交 prompt，`turn_b593579f` 开始（02:49:19 compact 后 `agent.turn.started`） |
| 02:50:57.909Z（10:50:57） | 父 turn `turn_b593579f` spawn `session_20261220105057_ZTTxhFgo`，登记 required task |
| 03:00:22.614Z（11:00:22） | 父 turn 调用 `subagent_close(id=session_ref_7536b286d63b)` |
| 03:00:23.338Z（11:00:23） | `ZTTxhFgo` 的 runtime state 变为 `status=stopped`、`current_turn_id=null`、`turn_phase=running` |
| 03:00:23.348Z（11:00:23） | `aicli.log`：`session run canceled ... cause=actor_stop interrupted=false` |
| 03:02:59.866Z（11:02:59） | `turn_b593579f` 的 `agent.turn.finished`（step 34） |
| 03:03:00.883Z（11:03:00） | 父会话发布 `parent.turn.waiting`（`final=false`） |
| 03:03:01.166Z（11:03:01） | `goal.driver.decision`：`action=defer`、`reason=mailbox_waiting` |
| 03:03:40.557Z（11:03:40） | 用户提交新 prompt（`prompt_length=30`），启动 `turn_ea8130f0` |
| 03:05:00.802Z（11:05:00） | 父 turn `turn_ea8130f0` spawn `session_20261220110500_pxjrDGWg`，登记 required task |
| 03:17:02.632Z（11:17:02） | 父 turn 调用 `subagent_close(id=session_ref_ee56bb90f7f6)` |
| 03:17:03.354Z（11:17:03） | `pxjrDGWg` 的 runtime state 变为 `status=stopped`、`current_turn_id=null`、`turn_phase=running` |
| 03:17:03.363Z（11:17:03） | `aicli.log`：`session run canceled ... cause=actor_stop interrupted=false` |
| 03:18:41.167Z（11:18:41） | `turn_ea8130f0` 的 `agent.turn.finished`（step 40） |
| 03:18:42.223Z（11:18:42） | 父会话再次发布 `parent.turn.waiting`（`final=false`） |
| 03:18:42.528Z（11:18:42） | `goal.driver.decision`：`action=defer`、`reason=mailbox_waiting` |
| 之后 | 无新事件；截至 03:31Z 仍为 waiting |

### 1.3 持久化状态与进程内观测

**mailbox 账本**（`agent_mailbox/default.sqlite`）：

| 项 | 值 |
|---|---|
| `agent_mailbox_high_water` | `42` |
| 父会话 cursor `acked_seq` | `42` |
| 最新消息 | `seq=42`，`task_id=session_20261220102735_Y1A3FshI`，02:31:26Z 完成（上一轮） |
| 两个最新 required task 的 terminal 消息 | 无 |
| 两个最新 required task 的 outbox 记录 | 无 |

`agent_mailbox_required_tasks` 中最新两条：

| turn_id | task_id | registered_at |
|---|---|---|
| `turn_b593579f-39aa-421c-a06a-f64904e4f861` | `session_20261220105057_ZTTxhFgo` | 02:50:57.909Z |
| `turn_ea8130f0-017b-4949-b708-7d18c3120ffe` | `session_20261220110500_pxjrDGWg` | 03:05:00.802Z |

**两个子会话的状态**（`session_runtime.sqlite` 与 `session_events`）：

| 子会话 | 最后事件 | runtime state | 终态事件 |
|---|---|---|---|
| `session_20261220105057_ZTTxhFgo` | `03:00:19.667Z` `tool_finished` | `status=stopped`、`current_turn_id=null`、`turn_phase=running`、`current_episode_id=episode_d42b89c5-...`、`updated_at=03:00:23.338Z` | 无 `session_end` / `session_interrupted` |
| `session_20261220110500_pxjrDGWg` | `03:08:06.997Z` `tool_finished` | `status=stopped`、`current_turn_id=null`、`turn_phase=running`、`current_episode_id=episode_5980ef2b-...`、`updated_at=03:17:03.354Z` | 无 `session_end` / `session_interrupted` |

**Web turn 快照**（`/web/api/turn`）：这是 EventBus 驱动的进程内记录环，最多 128 条，TTL 30 分钟；状态为 `running`、`waiting`、`completed`、`failed`、`interrupted`。它不是持久化账本，也不能证明两个父 turn 同时持有运行权。

- `turn_ea8130f0-...`：`status=waiting`，开始 03:03:40Z，40 steps
- `turn_b593579f-...`：`status=waiting`，开始 02:47:55Z，34 steps
- `turn_76781a4b-...`（`pxjrDGWg`）：仍为 `status=running`
- `turn_ae67f736-...`（`ZTTxhFgo`）：仍为 `status=running`
- `current.busy=false`，无 pending approval / question / input

**goroutine 与租约**：

- goroutine dump 中只有父会话的 `SessionActor.run`（goroutine 891096）和 `SessionActor.watchWaitingMailbox`（goroutine 1122811）；没有两个子会话的 actor。
- `session_leases.sqlite` 的 `session_actor_leases` 中没有两个子会话的 lease（只有父会话与无关会话）。

### 1.4 日志与工具结果

`aicli.log`（pid 41652）：

```text
11:00:23.348 session run canceled: session=session_20261220105057_ZTTxhFgo
  turn=turn_ae67f736-b6ea-4d82-88e8-49487eb59400
  source=execution_context cause=actor_stop reason= interrupted=false exec_err=context canceled

11:17:03.363 session run canceled: session=session_20261220110500_pxjrDGWg
  turn=turn_76781a4b-2d38-4a35-b4ec-2443d3b05922
  source=execution_context cause=actor_stop reason= interrupted=false exec_err=context canceled
```

`subagent_close` 返回给父模型的结果（`tool_receipt_recorded`）：

```json
{
  "execution_id": "session_20261220105057_ZTTxhFgo",
  "status": "stopped",
  "execution_status": "stopped",
  "session_state": "closed",
  "closed_count": 1,
  "closed_session_ids": ["session_20261220105057_ZTTxhFgo"]
}
```

`session_20261220110500_pxjrDGWg` 的结果形态相同。

### 1.5 CLI direct close 代码调用链（源码还原）

```text
subagent_close(session_ref_...)
→ localActorRegistry.Close()                    [chat_actor_registry.go:3968]
→ stopLocalAgentForTerminalState()              [chat_actor_close_lifecycle.go:15]
  → actor.RetirePendingInteraction("agent_session_closed")
    → handleRetirePendingInteraction()          [actor.go:1986]
      → publishInterruptedPendingResolution()   [无 pending approval/question → 不发事件]
      → updateStateConvergent(stopRecoveredRuntimeState) [actor.go:5344]
          Status=stopped, CurrentTurnID="", CurrentRunMeta=nil
          TurnPhase 保持 running, CurrentEpisodeID 保留
  → SessionHub.StopAsync() → cancelActive()     [actor.go:6509]
      → cancelSessionRunCause(..., actor_stop)  [actor.go:6533]
  → disarmLocalChatSessionMonitorsForHost()
→ cleanupLocalSpawnIsolation（best effort）
→ runtimeSession.UpdateState(StateClosed) → SessionStore.Update（忽略返回错误）
→ 汇总 closedIDs / 构造结果 → CloseScopedAgentSessionIdentities
→ 工具返回 status=stopped, session_state=closed
```

## 2. 正常 mailbox 主链路（以 CLI 现有成功路径为例）

```text
父 turn spawn direct child
  ├─ RegisterRequiredTask(parent, turn, childSessionID)
  │    → agent_mailbox_required_tasks
  └─ subscribeLocalAgentCompletion(parent, child)
       → 监听 child 的 EventSessionEnd / EventSessionInterrupted
         （要求 IsFinalChildCompletionEvent=true）

子会话产生可识别的终态事件
  → finalization 发布 session_end，或 interrupt 处理器发布 session_interrupted
  → handleLocalChildTerminal()
      → appendLocalChildMailboxReport() → agentmailbox.EnqueueOrAppend()
          ├─ durable outbox → Relay → agent_mailbox_messages（首次追加分配 seq）
          └─ 不支持 outbox 的 store → 直接 Append
      → 入队/追加成功后执行 registry/control 与 subagent.completed 镜像（不等待 Relay）

父 turn 消费
  ├─ 仍在运行：当前 run 读入结果，无需另起一次 wake
  └─ 已 waiting：watchWaitingMailbox（250ms 轮询 + wake 通知）
       → ParentTurnDecision → Gate.decide → DecideTurn
       → 有未消费的 required 终态且无阻塞 attention → WakeSeq>0 → ContinueAsync
  → 结果进入模型上下文并按协议提交消费记录
  → 所有 required 结果均已消费，父 turn 才可正常 finalize
```

`IsFinalChildCompletionEvent` 接受 `session_interrupted`；对 `session_end` 优先取布尔 `final`，缺失此标记的旧事件按终态兼容。停放时的 `session_end(final=false)` 不是完成。事件被识别不代表 run 已退出，更不代表 mailbox 已落库。

父模型以 mailbox 为完成事实源。工具回执、显示镜像、入队、wake 和读取消息都不能代替模型消费。`DecideTurn` 区分 pending（未交付）、missing（已交付未消费）和 attention（待决策）；多个 required 中有 pending 时，仍可能因另一个结果未消费而有 `WakeSeq>0`。

## 3. 关闭链路与断点（按现场时序推导）

```text
subagent_close 关闭运行中的 direct child
  → RetirePendingInteraction 先把 CurrentTurnID 清空
  → StopAsync 以 actor_stop 取消 run
  → run finalization 检查：
       state.CurrentTurnID != turnID && !interruptedHere
       → errSessionRunSuperseded
       → publishTerminal=false
  → 不发布 session_end；actor_stop 也不走 handleInterrupt
  → subscribeLocalAgentCompletion 收不到终态事件
  → handleLocalChildTerminal 不执行
  → 不写 outbox / mailbox / required task 不满足
  → ParentTurnDecision 返回 pending_children / WakeSeq=0
  → parent.turn.waiting；无新输入时 watchWaitingMailbox 持续轮询
```

关键断点：

1. **事件源**：通用清理提前破坏了当前 run 的身份。ownership 校验本用于拦截迟到写入，不能靠删除校验修复。
2. **投影**：direct close 依赖事件订阅，没有检查该执行的 terminal 是否已持久化，也没有缺失时的结算路径。
3. **required**：已接受的任务仍然有效，缺的是结果，不是一次 `UnregisterRequiredTask`。
4. **等待与恢复**：等待器没有可消费的消息，事件重放也没有输入。单独增加轮询或重启不能生成缺失的结果。

## 4. 缺口清单

P0：可造成永久等待、错误终态或虚假成功，实施前必须有对应防护。P1：状态、恢复、兼容性或入口覆盖问题，纳入发布验收。下表同时列出已观察的缺口和实施时必须防止的风险，并非 20 项均在现场发生。

| ID | 优先级 | 缺口与依据 | 修复目标 | 验收 |
|---|---|---|---|---|
| G1 | P0 | active close 可能丢失 `session_end`，也未走 `handleInterrupt`（§6.3） | 保留 run 的收尾权，产生可恢复的终态 | T1、T2 |
| G2 | P0 | direct close 未确认 outbox / mailbox 投影，现场 `high_water=42` | 终态经统一出口持久化 | T1、T2、T16 |
| G3 | P0 | `RegisterRequiredTask` 后无对应结果，Gate 持续 pending | 保留登记，已确认取消交付 `terminal/canceled` | T1、T13、T22 |
| G4 | P0 | `watchWaitingMailbox` 在 `WakeSeq=0` 时继续轮询 | 独立宿主对账，不能自动收敛时升级 | T7、T20 |
| G5 | P0 | `handleRetirePendingInteraction` 抢先清 active run 身份（§6.1） | 即使有 pending 也不得破坏 ownership | T4、T5 |
| G6 | P1 | `stopped`、`running`、`closed` 与缺失结果并存（§1.3–§1.4） | 按 §5 分层收敛，支持部分失败重试 | T10、T15 |
| G7 | P1 | 现有 completion replay 依赖可读终态事件（§6.6） | 区分缺失与未知，能恢复未完成的关闭 | T6、T7、T17 |
| G8 | P1 | batch 有 coordinator 与 durable 回执，direct 缺少相应保证 | 保留 batch 生产者，不重复投影 | T8、T24 |
| G9 | P1 | CLI / API 两个 close helper 有相同顺序问题 | 共享协议与契约测试，宿主仅适配入口及存储 | T1、T2、T9 |
| G10 | P1 | 工具返回 `stopped/closed`，父 Gate 仍无结果 | 回执只宣称可验证的进度，提供下一步 | T12、T16 |
| G11 | P0 | interrupt 与 finalization 可分别发 `session_interrupted`、`session_end`，事件 ID 可能不同 | 同一执行的多事件只投影一个终态 | T11、T19 |
| G12 | P0 | interrupt 回复、释放 ownership、发布事件与持久化没有共同完成信号 | 分阶段确认，有限等待，self-stop 不自等 | T1、T2、T12 |
| G13 | P0 | required 登记早于 run，durable retire 也可能无事可做 | 无 live finalization 时必须走 B | T4、T13–T15 |
| G14 | P0 | `ON CONFLICT(message_id)` 不排斥不同结果的竞争写入 | 自然完成、close、fallback、replay、backfill 共用原子仲裁 | T3、T11、T17–T19 |
| G15 | P0 | EventStore、outbox 或会话更新失败，close 仍可能报告成功（§6.7） | 缺少持久化确认不报 closed，恢复只补未完成步骤 | T12、T16–T18 |
| G16 | P0 | 仅凭 stopped、无本地 actor 或事件尾部未命中补偿会误判 | 正面关闭证据与所有权隔离缺一不可 | T6、T7、T20 |
| G17 | P1 | child 可复用，当前绑定会刷新；旧消息可能缺 `OriginTurnID` | 执行身份贯穿登记、写入、读取、消费与重放 | T21 |
| G18 | P1 | Web 记录环可能遗漏 waiting 的 interrupt | 精确匹配 turn，独立验证持久态与展示 | T10、T23 |
| G19 | P1 | 历史 waiting 没有修复边界，Compact 不清 required 行 | 分范围 backfill、归档和回收，避免旧 turn 复活 | T6、T10、T21、T23 |
| G20 | P1 | close、delete、archive、Team、rollback 并不共用同一路径 | 明确各入口唯一生产者及删除前置条件 | T8、T9、T24 |

## 5. 状态一致性矩阵

下表针对**已启动的 child turn**。现场列来自 §1，其余列为收敛目标；`final` 指逻辑 turn 标记，不要求所有旧版事件都携带该字段。未启动的 child 没有 run 或 turn 可供补写，仍须按 §9.4 结算父任务。

| 状态面 | 现场 close | 正常完成 | 显式取消生效 | 待人工处理 |
|---|---|---|---|---|
| Runtime `Status` | `stopped` | `idle` | `stopped` | 依原因保留 |
| `TurnPhase` | `running` | `finalized` | `canceled` | `attention` |
| `CurrentTurnID` | 空 | 空 | 空 | 可保留 |
| `CurrentEpisodeID` | 残留旧 episode | 空 | 空 | 可保留 |
| `FinalizedTurnID` / `FinalizedEpisodeID` | 未推进到本次 turn | 当前 turn / episode | 保留原值，可为空 | 不推进 |
| 逻辑 `final` | 无终态事件 | `true` | `true` | `false` |
| 事件 / 恢复凭证 | 无 final 事件 | 真实完成事件 | 取消事件或可重放的显式结算记录 | 原因与待决项 |
| 父 mailbox 交付 | 无消息、无 outbox | `terminal/completed` | `terminal/canceled` | `attention/needs_attention` |
| 父 required | 缺结果 | 消费后满足 | 消费后满足 | 仍未结算 |
| Web 记录（若仍在环内） | `running` | `completed` | `interrupted` | 不伪造完成 |

- `actor.go:4362–4373、4409–4417` 只在进入 `finalized` 时推进 finalized 标识。取消不推进是正常行为；异常是 `stopped + CurrentTurnID 为空 + TurnPhase=running` 和残留 episode。真实失败、超时按原结果投影为 `terminal/failed`、`terminal/timed_out`，不能因随后关闭而改为取消。
- `SessionStore.State=closed` 描述会话生命周期，不代表执行结果为 canceled。已完成的 child 可以再关闭；已提交但投递失败的结果仍为原终态，投递 attention 不能把 child 改回未完成。表中“待人工处理”指执行本身待决；若仅对账证据不足，应在父侧或运维侧升级，不改未知的 child 状态。
- 现场父 turn 为 `waiting`、`final=false`，goal driver 为 `defer/mailbox_waiting`。恢复后，仍有效的父 turn 要么消费结果后正常收尾，要么明确进入待决状态；历史 turn 不因补账自动恢复。

## 6. 根因分解（代码级）

### 6.1 `RetirePendingInteraction` 对 active run 无条件清状态

`handleRetirePendingInteraction`（`backend/internal/chat/actor.go:1986`）在无 pending approval/question 时仍然执行：

```go
a.publishInterruptedPendingResolution(state) // 无 pending 时不发任何事件
if err := a.updateStateConvergent(ctx, func(runtimeState *RuntimeState) error {
    stopRecoveredRuntimeState(runtimeState)
    return nil
}); err != nil { ... }
```

`stopRecoveredRuntimeState`（`actor.go:5344`）：

```go
state.Status = SessionStopped
state.CurrentTurnID = ""
state.CurrentRunMeta = nil
resetFrozenTurnTools(state)
state.PendingTool = nil
state.PendingApproval = nil
state.PendingQuestion = nil
state.UpdatedAt = time.Now().UTC()
```

它没有修改 `TurnPhase`，也没有清 `CurrentEpisodeID`，且 `updateStateConvergent` 没有 active-run ownership 检查。因此对运行中的子会话调用 `RetirePendingInteraction` 会直接制造 `stopped + current_turn_id=null + turn_phase=running` 的矛盾状态。

### 6.2 close 路径先清状态、再硬停

`stopLocalAgentForTerminalState`（`backend/cmd/aicli/commands/chat_actor_close_lifecycle.go:15`）顺序：

1. `actor.RetirePendingInteraction(ctx, "agent_session_closed")`
2. `SessionHub.StopAsync(sessionID)` → `cancelActive()` → `cancelSessionRunCause(..., runCancelCauseActorStop)`
3. `disarmLocalChatSessionMonitorsForHost(r.Host, sessionID)`

API 侧 `stopSessionForTerminalState`（`backend/internal/api/runtimeapi/session_lifecycle_close.go:17`）有相同的 retire → StopAsync 顺序。`SessionHub.StopAsync` 先从 Hub 移除 actor，再异步停止；返回时 goroutine 未必退出。改成同步 `Stop` 也不安全：从自身 run 发起的关闭会等待自己返回。

两端未能 retire live actor 时会尝试 `RetireDurablePendingInteraction`。没有 pending 时可以直接返回；有 pending 时，approval/question resolution 也只投影为 `progress/running`（`pending_retire.go:20–43`、`attention_report.go:146–157`），不能结算 required。

### 6.3 run finalization 的 ownership 校验吞掉终态事件

`actor.go:4390-4398`：

```go
interruptedHere := interrupted && state.Status == SessionStopped && state.CurrentTurnID == ""
if !a.sessionRunOwned(run) || state.SessionID != a.id ||
    (state.CurrentTurnID != turnID && !interruptedHere) ||
    state.CurrentEpisodeID != runEpisodeID {
    return errSessionRunSuperseded
}
```

日志直接证实 `actor_stop interrupted=false`，快照显示 `CurrentTurnID` 已清空。若收尾时读到该状态，则 `interruptedHere=false`，`updateState` 会返回 `errSessionRunSuperseded`；随后 `publishTerminal=false`（`actor.go:4444–4445`），跳过 `session_end`（`:4646–4656`）。这是与现场一致的源码解释，不是对当时调用栈的直接观测。

### 6.4 close 路径不写 mailbox、不结算 required task

§1.5 的 direct 分支没有调用 `appendLocalChildMailboxReport` / `EnqueueOrAppend`。CLI `chat_actor_registry.go:763–825` 与 API `session_runtime_support.go:621–676` 都先登记 required，再建立 completion 订阅、创建 actor 并提交 prompt，因此存在“已登记但没有 run”的窗口。两处 spawn 失败回滚会 `UnregisterRequiredTask`，这不是已接受任务的关闭协议。

### 6.5 等待器只认 mailbox，且无 closed-child 对账

`watchWaitingMailbox`（`backend/internal/chat/actor_mailbox.go:137`）在 `ParentTurnPhaseWaiting` 且 idle 时调用 `ParentTurnDecision`：

- `decision.Attention` 非空 → attention；
- `decision.Finalize` → `mailbox_no_pending_tasks` attention；
- `decision.WakeSeq == 0` → 直接 `continue`，继续每 250ms 轮询。

在本例没有其他未消费结果、没有 attention 时，`DecideTurn`（`agentcoord/gate.go:144`）返回 `pending_children`、`WakeSeq=0`、`Finalize=false`。它不读取 child session 状态。直接移除最后一项 required 会让已停放的父 turn 命中上述 `mailbox_no_pending_tasks` 分支，并非正常完成。

### 6.6 恢复 / 重放只看终态事件

`localChildLastTerminalEvent`（`chat_actor_child_completion_recovery.go:256–270`）对读取出错、最近候选非 final、有限尾部未命中都返回 `false`。API 的 `apiChildLastTerminalEvent` 调用方区分读错，另有时间窗与状态时间戳检查（`agent_child_completion_recovery.go:152–185`）。两者都需要真实终态事件才能重放；未命中不能证明没有终态，更不能证明已取消。

### 6.7 事件发布与 close 成功之间没有持久化确认

- `InterruptTurnWithOutcome` 等的是命令回复；`handleInterrupt` 请求取消、发事件并安排 grace 到期处理。run 可能迟到或被 abandon。即使 `releaseSessionRun` 已执行（`actor.go:4557–4560`），终态派发仍可能尚未开始。
- `actor.go:7721–7753` 的 `AppendEvent` 失败后仍可向 EventBus 发布。普通订阅同步执行也不向发布者返回 outbox 写入结果。CLI 先释放订阅再投影，投影失败返回 `false` 未传回 close；API 同样可能先解除订阅再写入失败（见附录 A）。
- CLI 忽略 `SessionStore.Update` 错误，API 忽略 `sessionManager.Close` 错误，仍可把目标计入 `closedIDs`。`EnqueueOrAppend` 对 nil store 也可返回 nil。因此工具成功、回调返回或无错误均不能单独证明 terminal 已持久化。
- Relay 达到重试上限后可追加投递失败 attention，再 `MarkPublished`（`relay.go:79–110`）。`published_at != NULL` 不能单独证明原 terminal 已交付。

## 7. 影响范围与入口责任

现场触发的是 CLI 父 turn 关闭仍在运行的 required direct child。下表第二列为当前源码路径，第三列为**拟实施的责任划分**。不能假定只改两个 stop helper 就覆盖了所有入口。

| 入口 | 当前路径 | 终态生产者与预期行为 |
|---|---|---|
| CLI direct close | `localActorRegistry.Close` → `stopLocalAgentForTerminalState` | direct 协议 A/B；已终结则复用原结果 |
| API direct close | `sessionAgentController.Close` → `stopSessionForTerminalState` | 同 CLI，须检查 `sessionManager.Close` 结果 |
| CLI spawn 创建失败 | `rollbackSpawnFailure` → unregister + `SessionHub.Stop`（`chat_actor_registry.go:790–809`） | 仅回滚未接受的登记，无 terminal |
| API spawn 创建失败 | `rollbackSpawnFailure` → unregister + `hub.Stop`（`session_runtime_support.go:638–659`） | 同上；释放预约，防止重新物化 |
| CLI Team 生命周期 | 有 registry 时调用 `Close`，否则 `SessionHub.Stop` + store.Close（`chat_team_lifecycle.go:569–587`） | Team Run 结果由 Team 生产；清理 teammate 不再向发起者投影 direct 结果 |
| API Team 生命周期 | 有 controller 时调用 `Close`，否则 helper + manager.Close（`team_lifecycle.go:338–359`） | 同 CLI Team |
| API `CloseSession` | `changeSessionState(..., true)` → `stopSessionForTerminalState`（`handler.go:3982–3985、4047–4049`） | 目标有 direct 义务则先按 A/B 结算；普通会话不发 child 报告 |
| API `BatchDeleteSessions` | `batchSessionAction(..., true)` 逐项走 helper，再 Delete / purge（`:4010–4019、4095–4105`） | 逐项结算、逐项回执；未完成的目标禁止破坏性删除 |
| API `DeleteSession` | handler 直接 `sessionManager.Delete`，随后 purge（`:3686–3710`），未显式走 helper | 在删除前接入与批删相同的检查；保留上游父 mailbox 凭证 |
| API `ArchiveSession` / `BatchArchiveSessions` | 传 `false`，不走上述终止 helper（`:3938–3948、4021–4036`） | 可恢复的生命周期迁移，不取消、不补 terminal、不撤销 required |
| batch task / materialized worker | `RequestAgentBatchClose` → batch coordinator | 只用 batch task 的结果和 outbox；取消受理不等于已终结 |
| background job | required 由 job adapter 汇入 | 由 job 生产者结算，direct close 不接管 |

`localMailboxRequiredTasks` 和 API 的 `coordinator.Required` 合并 batch、job 与 required 表；Team Run 也可登记到该表。**行存在不等于 direct child**。按任务来源和归属逐个解析根目标及后代；若后代另有独立 direct 义务，向其直接父 turn 结算，不把所有结果转发给最外层调用者。删除同时作为父会话的目标还须检查 §12 的 purge 前置条件。

## 8. 目标状态与修复原则

### 8.1 必须保持的不变量

| 编号 | 不变量 |
|---|---|
| I1 | 每次已接受的 direct required 执行必须有且只有一个真实、持久化的逻辑终态：`completed`、`failed`、`canceled` 或 `timed_out`。`stopped` 是 runtime 状态，不是第五种结果。 |
| I2 | 父 turn 正常 finalize 必须以本轮所有 required 的 terminal 已交付并被模型消费为前提。工具回执、attention、删除登记均不能替代消费。 |
| I3 | running 由当前 owner 取消并收尾；已进入 finalizing 的执行优先完成原收尾。不得为了关闭而抹掉 run 身份或覆盖已有结果。 |
| I4 | retire 只解决 pending 交互，不修改 active run 的 turn、episode、phase 或 ownership。迟到的审批、回复和 wake 不能恢复已关闭的执行。 |
| I5 | runtime、终态事件或等价凭证、会话状态、mailbox 按 §5 收敛。Web 只作进程内展示，不参与仲裁。 |
| I6 | durable close intent 先于取消；可重放的 terminal 持久化先于破坏性清理；部分成功可继续，不靠内存订阅维持正确性。 |
| I7 | 实时、显式结算、重放和历史修复共用执行身份、仲裁和投影；重复调用不新增结果、消费、清理副作用或用户 hook。 |
| I8 | 一个结果只满足对应父 turn 的对应执行；迟到 run 不得覆盖后继的 runtime、终态或绑定。 |
| I9 | 证据不明时保留义务并限次重试或升级 attention，绝不以超时、归档、读错或缺行推定取消。 |
| I10 | CLI / API 遵守同一回执和恢复协议；同一任务只有一个权威生产者（§7）。 |

### 8.2 required 结算规则

| 判定 | 动作 | 对父 turn 的影响 |
|---|---|---|
| 已接受，运行中或未启动，明确取消生效 | 保留 required，提交 `terminal/canceled` | 交付并消费后满足该项 |
| 已有真实终态或其待投递记录 | 复用原结果，修复缺失投影 | 不改结果、不重复消费 |
| 创建失败且确认从未接受，执行 spawn 回滚 | 仅此分支 `UnregisterRequiredTask`，记录回滚结果 | 不再构成 required 义务，不虚构任务结果 |
| 接受状态、归属或终态无法确认 | 保留登记，重试；超过预算转 `attention/needs_attention` | 待决，不计作 terminal 或成功验收 |

区分登记与接受：建议在登记时持久化 `reserved`，在允许任务出队运行或向调用者确认创建前转 `accepted`，与 `rolled_back` 互斥。close 与 spawn 并发时用同一版本条件决定谁可继续；已被接受的执行不能再走创建失败回滚。旧记录缺少该标记时按 §9.6 核验，不能因没有 run 就撤销登记。

## 9. 历史关闭与终态方案（A + B + C，受 §0.1 边界约束）

本节中的 owner、宿主恢复和清理职责均属于收件侧运行时或独立管理员路径，不由主 agent 的查询/消息工具同步编排。模型工具受理请求后即返回投递回执；不依照本节等待 `closed` 后才返回。

```text
解析范围和任务来源 ── 非 direct → 原生产者（§7）
  → 固定执行身份 → 持久化 close intent → 在 owner 内判定状态
       ├─ running / finalizing → A：取消或等原收尾
       ├─ 无可收尾的 run      → B：核验后显式结算
       └─ 已有终态            → 复用原结果
  → 统一仲裁并持久化 terminal + outbox
       ├─ 安全清理 → 关闭回执
       └─ Relay → 父 mailbox → 父模型消费 → Gate 允许正常 finalize
C：从任一未完成步骤恢复；重放和历史修复也必须经过同一仲裁。
```

以下操作名、状态和字段为建议契约，不是当前已有接口。`internal/chat` 管 run ownership 与收尾，mailbox 存储层管执行绑定、仲裁与投递，宿主负责作用域解析、跨存储协调、清理和回执。CLI/API 应复用同一协调逻辑，不能各自猜测终态。

### 9.1 先固定逻辑执行身份

```text
K = (parent_session_id, origin_turn_id, task_id, execution_generation)
direct: task_id = child_session_id（沿用现有映射）
```

- `origin_turn_id` 是发起任务的**父** turn；child turn、episode、owner token、路径用来校验归属，不用当前 UI turn、可变别名或事件时间推断 K。登记时持久化来源、K 和父子绑定；启动后补齐子 turn / episode。重启、续跑和同次请求重试复用 K，不因换宿主而换代。
- 同一 child 在同一父 turn 可有独立委派时，登记时分配并冻结 `execution_generation`；已能证明一对一时可用固定初代。followup/input 若创建新的独立义务，应先登记新绑定；仅恢复原执行则不换代。旧执行的事件必须按原绑定路由，不能读取后来刷新的 session context 代替。
- 当前 required 主键仅含 `(parent_session_id, turn_id, task_id)`；`Gate.decide` 兼容空 `OriginTurnID`，后续按 task 聚合。若启用同轮多代，必须让 required、消息索引、Gate 输入和消费凭证都可区分 K（或分配独立 task ID）；完成前拒绝有歧义的重复登记，不能只改写入端。

**结果不参与互斥身份**。同一 K 的 `completed` 和 `canceled` 必须竞争同一位置。`message_id` 是传输去重键；现有 CLI/API 生成它时还使用事件时间、状态和 TraceID，不能靠它排除不同事件或不同结果之间的冲突。

### 9.2 原子仲裁与持久化确认

建议在 mailbox 库增加以 K 唯一约束的执行记录，保存接受状态、关闭意图、owner 版本、终态及其不可变消息快照、投递与清理进度。新写入统一经过 `CommitTerminal(K, expectedVersion, candidate)`；自然完成也不能绕过此入口。

1. **选定候选**：验证生产者、执行绑定和写入权；优先复用已存在的真实结果。A 的 owner 负责最终结果，C 重放时沿用原结果。只有 B 显式补写取消时，才须先排除仍在收尾的 owner 和真实终态，再凭取消生效证据及接管版本提交。close intent 本身没有终态优先权。
2. **一个事务内裁决**：按 K 复核版本、已提交结果、匹配的 mailbox terminal 与 outbox（包括尚未 Relay 的行）。有结果则返回已有凭证；新结果用唯一约束及条件更新占位，将规范化 payload 与 outbox **同事务提交**。并发落败者重读胜者，不执行第二次投影。不能用“先查无消息，再独立插入”代替事务。
3. **确认接受**：事务提交成功，或读回同 K 的已提交结果及可重放 outbox / 已追加的 durable terminal，才算 `terminal_accepted`。提交结果不明时先按 K 回查。无持久化 store、仅内存 Append、单独 EventBus 回调或 `ON CONFLICT DO NOTHING` 均不能作凭证。
4. **传输幂等**：新消息由版本化 K 派生稳定 ID；重试复用胜者的原 ID、内容与创建时间。旧消息和 outbox 能唯一映射时认领原 ID，不重发新 ID；同 ID 不同内容、多个冲突终态或空归属无法消歧时保留证据、隔离并告警，不采用“最后一条胜出”。

SQLite 事务只覆盖同库写入。runtime、EventStore、SessionStore、registry 和文件系统各自的进度须可查询、可重试；不能假定跨库原子提交。升级时先部署兼容读取和绑定迁移，再切换**全部**写入者，未隔离旧写入者前禁用 B/C 自动补偿。

### 9.3 A：active run 的取消与完整收尾

宿主解析目标并校验调用域后，按 K 幂等写入 **durable close intent**：请求 ID、调用者与入口、原因 `agent_session_closed`、目标绑定和预期版本、时间、阶段、重试与错误信息。未写成功不主动停止或清理。受理后阻止该目标的新 prompt、resume、重新绑定及迟到交互；不阻断原 owner 的合法收尾。重复请求返回同一意图的最新进度。

由 actor 在生命周期同步区内复核 K、child turn / episode、owner token 与 lease，并让“进入 finalizing”和“接受取消”互斥。不得在宿主先读 `Status`，再对可能已换代的 actor 无目标地 interrupt。

| 复核结果 | 处理 |
|---|---|
| `running`，当前 owner 匹配 | 在保留 turn / episode 的前提下标记该 run 被中断，传递关闭原因并取消；不先 retire、清状态或 StopAsync。owner 按 §5 收尾并提交取消结果。 |
| `finalizing` 或已释放 run 但有未完成投影 | 等待原收尾及其持久化确认，不能追补一次 interrupt；若原收尾为 `waiting` 而非 final，再按 parked 分支处理。 |
| `parked`、已接受未启动、无可收尾 owner | 进入 B；若有其他宿主持有有效 lease，转交 owner 或等待，不在本地强结算。 |
| 已有真实 terminal | 复用胜者，未投递则继续投递；不能因 close 再改为 canceled。 |
| 身份变化、读错或所有权不明 | 停止本次变更，返回不匹配或待核验，转 C；不得取消后继 run。 |

**收尾信号**：在释放可重用的执行槽位前，持久化该 K 的收尾阶段与可重放结果，或保留禁止接管的收尾权直到结果提交。`session_interrupted` 若先发只作取消通知，不能绕过本次 close 的收尾检查。`session_end`、已核实的 interrupt 结果和 live/replay 订阅均提交到 §9.2；不依赖 `run.terminalEventPublished`、解除订阅或事件到达顺序去重。保留其他普通 interrupt 的兼容语义。

**等待与超时**：在锁外按调用 deadline 与配置的关闭等待上限取较小值；调用者取消不撤销已持久化意图。自身 run 发起关闭时仅登记并交给宿主异步处理，不阻塞 actor 命令环。超时先返回 `closing`，不等同于取消成功。若超过 grace 仍无响应，仅在原子确认未进入 finalizing 后，才能撤销旧 owner、排空已获准的写入并持久化新版本（fencing），再转 B。旧 token 的历史写、runtime 更新、事件投影与 cleanup 必须被拒绝；无法证明隔离完成则转 C。

### 9.4 B：没有可收尾 run 时显式结算

**B 是必需路径，而非“未找到 actor 就补取消”。** 先按 §9.6 第 1–4 步核验归属、已有结果和原收尾。若关闭意图已受理但取消尚未生效，取得排他处理权后执行下表动作，持久化取消生效凭证。再按第 5 步复核：没有原结果、旧 owner 已退出或被可靠隔离，且该执行不可能再启动，才由持有接管版本的宿主提交 `terminal/canceled`。

| 场景 | 必要处理 |
|---|---|
| 已接受但未启动 / 已排队 | 在同一执行版本下撤销队列资格，阻止并发 dequeue，确认没有 run 获得启动权；不伪造 child turn 或运行事件 |
| parked approval / question | 固定原请求 ID，清 pending 并发出交互 resolution，拒绝迟到决定；另行提交任务 terminal |
| child 自身 mailbox waiting | 停止该 turn 的 watcher / continuation，按 §5 取消；后代按 §7 逐项移交或结算，不让后代结果复活 child |
| 重启后无 live actor / A 完成安全接管 | 取得排他写入权，核验持久态与事件，按原执行版本修复矛盾状态，不覆盖新一轮 |

**父模型可见字段**：按 K 写 `parent_session_id`、`origin_turn_id`、`task_id`、`child_id`；父主动关闭时建议 `summary="父会话已关闭子任务（agent_session_closed）"`、`error_class="canceled"`。其他入口按实际触发者描述。`CopyChildCompletionFields` 当前不转发 `cancel_reason` / `cancel_cause`，需在 CLI/API 的共享映射中显式生成上述字段。部分产物按预算裁剪并标 `partial`，不是成功结果。

### 9.5 何时可以返回 `closed`

以下为收件侧完成报告或独立管理员管理接口的证据要求，不是父模型 `subagent_close` 的同步回执契约。父模型工具返回 accepted / queued，随后通过只读查询观察状态、通过 mailbox 消费真实终态。

```text
close intent → 原执行收尾或安全接管 → terminal_accepted
                                      ├─ 安全退出、状态收敛、清理完成 → closed
                                      └─ Relay / 核验已有消息 → delivered → 父模型 consumed
```

**关闭不等父模型消费。** 父模型可能正在等 `subagent_close` 返回。`closed` 只承诺该目标的结果已持久化、旧执行不能再写入且关闭动作已完成；不承诺消息已交付或父 turn 已收尾。`delivered` 以父 mailbox 中匹配 K 和原消息的 terminal 为准；`consumed` 以该父 turn 的模型消费凭证为准。

按目标返回请求 ID、K、关闭阶段、终态及消息 ID（如已知）、投递进度、错误与 `next_action`。意图未受理返回错误；已受理但超时、提交结果未知或清理未完成返回 `closing`，可按请求 ID 查询或幂等重试。证据冲突时明确提示人工核验。只有完成的目标计入 `closed_session_ids` / `closed_count`；父子多目标部分失败不得整体报成功。

| 故障窗口 | 恢复动作 |
|---|---|
| 意图写入失败或结果未知 | 不主动取消、停止或清理。按请求 ID 查明是否受理；已落库的意图由宿主继续执行 |
| 取消已受理，进程在收尾前退出 | 恢复关闭限制，核验 owner 与原收尾进度；可继续的交回 A，否则按 C 取证，不能仅凭意图改判取消 |
| EventStore 写失败、订阅丢失或回调报错 | 有独立的持久化终态快照则按原结果恢复，记录事件缺口；只有内存通知则保留未完成状态，不凭通知报成功 |
| 终态 / outbox 事务失败或应答丢失 | 以 K 回查 §9.2 凭证；未提交则由合法 owner 重试原候选，未知则暂停破坏性清理 |
| 已入 outbox，尚未 Relay | 继续投递原消息，不再生成候选；无需等待父 wake 才完成关闭 |
| mailbox 已追加，`MarkPublished` 失败 | 以原 ID 重试并核验内容和 seq，补发布标记，不新增结果或推进第二次 high water |
| 仅追加了 `delivery_failed` attention，outbox 已标 published | 按 `result_ref` 关联原消息，从快照重新调度原 ID 的投递；核实 terminal 后解除对应告警，不另补取消 |
| actor 退出、runtime 更新、worktree、SessionStore 或 registry 清理部分失败 | 逐步记录进度，复核目标版本和实际副作用，只补未完成步骤；不得删除后继使用的资源或重复触发 hook |

清理前须确认 actor 已安全退出或被隔离；仍有执行者可访问资源时不得回收。对不能与进度同事务提交的副作用，使用按 K 和步骤生成的幂等键或读回实际状态。既不可去重又无法核实的步骤转人工，不盲重试。关闭期间保留恢复所需的执行绑定、凭证和查询入口。

### 9.6 C：宿主对账与恢复

**按以下顺序取证，读失败不是查无记录。** 每次处理固定 K 和版本；并发变更后从头复核，所有补写仍经过 §9.2。

1. **确认义务**：按 §7 确认生产者，核实父子关系、原父 turn、执行代次和接受状态。旧数据可用原始 spawn 成功回执、持久绑定及对应执行记录交叉验证；不能仅凭 required 行或路径认领。
2. **先查已提交结果**：核对执行记录、父 mailbox 的 terminal、消费凭证及归档记录。已有结果只恢复缺失步骤；消费过的结果不得再次注入模型。
3. **再查投递**：检查 pending 和已标 published 的 outbox、`delivery_failed` 及原消息 ID。已接受未交付的结果走 §9.5；证据冲突则隔离，不再选择新结果。
4. **查原收尾**：已启动的执行按 child turn / episode 读取覆盖本次执行的事件和收尾记录，核实 `final` 与事件来源。可归属的真实终态优先重放。`session_end(final=false)`、仅通知取消的 interrupt 都不是收尾凭证。尾部未命中应扩大到该执行区间；截断、过期或读错而无法排除原终态时，停止自动判定。确认从未启动须有登记与启动权记录，不能用缺失的事件代替。
5. **核实取消生效**：原 owner 仍在运行或收尾时，有关闭意图则继续 A，无关闭意图则等待正常完成。无可收尾 run 且有关闭意图时，按 B 继续未完成的取消动作。仅在确认取消生效、旧写入权已失效、无待提交的真实结果且不会再启动后，才允许补写。没有 intent 的旧记录须能把成功的关闭操作、目标 K、实际停止原因及执行结束证据关联起来。`closed`、`archived`、`stopped`、无本地 actor / lease 或等待超时均不能单独证明取消。
6. **处理未知**：可恢复错误退避重试；超过预算或证据冲突则记录具体原因、缺失凭证和下一步。可确定归属时向对应父 turn 提交去重的 `attention/needs_attention`，否则仅告警运维。保留 required，不能把 attention 当作 terminal 或假定它会触发 `ContinueAsync`。

**调度与唤醒**：启动恢复、投影 / 清理失败和定期维护触发独立对账，优先处理未完成意图及当前 waiting 的缺口，历史扫描按 §12 执行。按 K 合并请求，限制每批条数、并发和单次耗时，使用有上限的退避和告警限频。Gate 只做判断，不能在 `watchWaitingMailbox` 每 250ms 的循环中跨库扫描。投递后重算 Gate；仅当父 turn 仍是当前有效的 waiting、版本匹配且允许 wake 时才恢复。已取消或被替换的旧 turn 不自动续跑。

**已升级的父 turn**：当前等待器遇到 attention 会切换 phase 并退出（`actor_mailbox.go:183–186、237–260`）。此后即使补投成功，也不能只清告警就认定已恢复。提供显式恢复入口：核实原父 turn 仍有效、阻塞项已解除且用户确认继续后，按版本转回 waiting、重新挂载等待器并重算 Gate；否则保留待决或按 §12 处置。

**可观测性**：按请求 ID、K、生产者、owner 版本、阶段、证据来源、消息 ID / seq、尝试次数、最后错误和下次重试时间记录审计。监控未结算时长、已接受未交付数量、清理积压、冲突与升级数；高基数字段留在日志，不作指标标签。

### 9.7 Web 展示与持久态分开处理

父 turn 在 waiting 期间收到用户中断时，先固定会话、turn、episode 与版本。即使没有 active run，也要在核实写入权后按原身份取消等待、禁止迟到 continuation，持久化 `TurnPhase=canceled` 并清除当前 turn / episode。不能只置 `stopped`，也不能由此推断后代全部取消。

将已确认的取消连同原 `session_id + turn_id` 传给 Web，精确更新仍在记录环内的 `running` / `waiting` 为 `interrupted`。不以“最后一个 running”替代，不改写后继 turn 或已完成记录。缺失、过期、重启后不要求重建 Web 历史；Web 更新失败不能回滚真实终态或作为补写依据。

## 10. 测试与验收矩阵

### 10.1 必测场景

以下是待实现的回归用例，**不是已通过的测试记录**。T1、T2 必须从真实 direct spawn 和 close 入口走到父模型消费，可使用可控的模型响应和临时 SQLite 库。用屏障固定两种时序：① 关闭结果在父 run 内被消费；② 暂停 Relay，父 turn 先进入 waiting，再放行投递。不能用手工 Append 的 Gate 测试替代整条链路。

| 用例 | 场景 | 关键断言 |
|---|---|---|
| T1 | CLI：父 turn 关闭正在运行的 direct child | 取消先于 finalizing 生效，run 完整收尾；保留 required，交付一条可归因于 `agent_session_closed` 的 `terminal/canceled`；两种时序均消费后正常收尾 |
| T2 | API：与 T1 相同 | 两种时序、回执、可见字段和重启后结果与 CLI 一致 |
| T3 | 已完成再 close，含已经消费的结果 | 复用原状态、ID、内容及 seq；只关闭会话，不重新投影或消费 |
| T4 | parked approval / question 后 close | 清 pending，交互 resolution 与任务 `terminal/canceled` 分别生效；迟到审批或回答不能复活 child |
| T5 | active run 有 / 无 pending 时调用 retire | 不清 turn / episode，不改 phase 或 ownership；原 run 仍可收尾 |
| T6 | 重启恢复与旧数据 backfill | 有真实终态优先重放；缺事件但有完整取消证据才补 canceled；读失败或归属不明保留待决，重跑幂等 |
| T7 | 当前父 turn waiting，required 无消息 | 宿主对账恢复后触发正常 wake；证据不足按预算升级，保留 required，不反复告警或在每次轮询扫描 |
| T8 | batch 整批、单 task、已物化 worker 关闭 | coordinator 受理与最终报告分开；原 outbox 生效，direct 不重复投影 |
| T9 | §7 的关闭、单删、批删、归档、Team 清理和 spawn 回滚 | 删除前逐项检查，失败不 purge；归档不取消；Team 自行报告；仅未接受的创建失败可撤销登记 |
| T10 | 关闭、父等待与消费、重启、Compact 和归档前后 | 逐项核对 §5 的 phase、turn、episode 与 Web；游标不跳过未消费结果，重启不重复消费，未满足回收条件的记录仍可恢复 |
| T11 | 自然完成与 close 并发，分别控制进入 finalizing 的先后 | 接受取消在先则取消；原收尾在先则保留其真实结果，包括 completed / failed；不同事件、不同候选不能各占一条 |
| T12 | 并发 / 重复 close、self-stop、超时、迟到 run、多目标部分清理失败 | 不自等、不虚报 `closed`；同一意图可继续，隔离旧写入；只有清理完成的目标计数，hook 与清理不重复 |
| T13 | 已接受未启动，close 与 dequeue 竞争 | 撤销启动资格成功则 B 提交取消，不伪造 run；启动获胜则转 A，不能回滚 required |
| T14 | 无本地 actor 的 durable close | 有效接管后才走 B，结算并修复本次执行残留；无接管权不强停 |
| T15 | child 自身在等后代 mailbox 时被关闭 | 取消其等待和 continuation，后代各按来源处理；向直接父 turn 交付一次取消，迟到 wake 无效 |
| T16 | 注入 intent、EventStore、outbox、SessionStore 写失败及提交应答丢失 | 按 §9.5 回查与恢复；无 intent 不主动停止，无终态凭证或未完成清理不报成功；有独立快照不丢原结果 |
| T17 | 终态与 outbox 已提交、Relay 前重启 | 使用原 ID 和快照续投，不补第二条、不重做已完成的清理 |
| T18 | Append 后 `MarkPublished` 失败；另测投递耗尽只发布 attention | 前者重试复用 seq；后者即使已标 published 也不算交付。父已转 attention 时，补投原 terminal 后按 §9.6 显式恢复并验证消费 |
| T19 | live、interrupt、`session_end`、重放与对账并发 | 即使 trace / 时间不同也只有一个逻辑终态；冲突可审计，`final=false` 不参与仲裁 |
| T20 | 仅 archived、恢复态 stopped、其他宿主持有 lease、事件截断或读错 | 均不擅自补取消、回滚或抢占；可恢复错误重试，无法确认则按 §9.6 升级 |
| T21 | 同一 child 跨父 turn / 同轮多代复用，旧消息缺 `OriginTurnID` | 旧投影和消费不满足新 K，迟到写入不覆盖后继；旧数据能唯一归属才认领，否则隔离；不支持多代时拒绝重复登记 |
| T22 | 多个 required 分别 completed、failed、canceled，乱序交付 | 有新结果可先唤醒消费，仍 pending 时不能正常 finalize；全部消费后才放行 |
| T23 | 父 waiting 后 interrupt，再发新 prompt，旧结果迟到 | 核验持久态取消、episode 清理与新 turn 可用；Web 仅更新仍在环内的目标，过期或重启不误改；旧 turn 不复活 |
| T24 | direct、batch、Team、job 混合 required | 各由唯一生产者结算，不因类型或 ID 相似被 direct 对账接管；Gate 等待全部对应结果 |

### 10.2 验收标准

1. **复现与修复对照**：修复前用可控屏障稳定重现 §3 的缺口，记录 required、事件、outbox、消息和 Gate 决策；修复后相同调度在测试期限内收敛。不以任意 sleep 或进程自然退出作为断言。
2. **按 K 验证唯一性**：验收的是一个不可变逻辑终态，而不是只发一次事件。成功路径有一条匹配的 durable terminal，首次追加分配 seq 并推进 high water；重复投递不再推进。`published_at`、attention、关闭回执均不能替代该消息。
3. **验证父模型实际消费**：捕获模型输入及对应游标 / 消息 ID 的提交。父 run 内消费不必 wake；waiting 时校验 `WakeSeq`、`ContinueAsync` 与原 turn 恢复。全部 required 满足后 Gate 放行，goal driver 不再因该缺口持续 `defer mailbox_waiting`。负例验收的是保留待决并可追踪，不是成功结算。
4. **跨存储与并发回归**：重启后复查 §5、§9.5 与 §12；对各故障窗口注入失败，使用同步屏障交错执行并做定向 `-race` 回归。至少覆盖 `backend/` 下的 `cmd/aicli/commands`、`internal/chat`、`internal/api/runtimeapi`、`internal/agentmailbox` 和 `internal/agentcoord`，记录用例、命令、环境与结果。

## 11. 现场遗留与临时处置

### 11.1 现场遗留（仅指 §1 的快照）

父会话 `session_20261218193702_itIjnozO` 的旧 `turn_b593579f` 和当时的当前 `turn_ea8130f0` 均显示 `waiting`。两轮分别登记了 `session_20261220105057_ZTTxhFgo` 和 `session_20261220110500_pxjrDGWg`，后者是当时当前轮的阻塞项。两个 child 均为 runtime `stopped`、session `closed`，快照未见其 actor / lease；两条 required 仍在，均无对应 mailbox terminal，Web 仍显示 child `running`。

### 11.2 临时退出当前等待

**仅在用户决定放弃当前轮时考虑 interrupt。它不是修复旧 mailbox 的操作。** 以下说明针对现场的本地 CLI 宿主，不表示已执行。

1. **核对目标和影响范围**：重新确认当前实例、会话、当前 turn、排队输入、Team 和后代任务。若已换轮或需要保留活动任务，停止操作。不要根据旧快照的端口、PID 或历史 `turn_id` 发中断。
2. **发起中断**：通过当前 CLI 的 Esc 或对应 Web 的停止操作发起。Web 的 `POST /web/api/input`（`{"type":"interrupt"}`）不支持按历史 turn 定向；默认保留排队输入。清理可能级联到 Team 及后代。HTTP 返回 `interrupted` 和 `started` / `already_stopping` 只表示异步清理已发起或在途。
3. **核验实际效果**：live actor 的 `handleInterrupt` 可把 `waiting` 改为 `canceled`；若没有 actor，`markRuntimeSessionStopped` 虽会置 `stopped`、清 `CurrentTurnID` 等字段，却不保证同步修正 phase 和 episode。检查持久态、残留活动任务、清理错误与排队输入；另查 Web 展示。若状态矛盾，保留诊断信息，不反复中断。
4. **确认可以继续**：核实旧等待不再占用当前会话，确认新 prompt 能进入独立 turn。旧 required 按原父 turn 核对；能继续输入不代表旧结果已交付或消费。

### 11.3 数据保护

不要直接修改在线 `session_runtime.sqlite` 或 `agent_mailbox/default.sqlite`，也不要删除 required、移动消费游标或伪造成功消息。确需离线处置时，先停用所有相关写入者并做可恢复的一致性备份，再按 §12 试算、复核并执行经验证的修复流程。

## 12. 历史修复、保留与删除边界

### 12.1 按父 turn 区分处置

| 父 turn 状态 | 允许的处理 | 不允许的处理 |
|---|---|---|
| 当前有效 waiting | 优先按 §9.6 恢复，交付后由 Gate 决定是否唤醒 | 跳过消费或直接改为 finalized |
| 历史 waiting，已被后继取代 | 核实原 K，补可证明的结果并记录历史处置；归属不明转人工 | 恢复旧 continuation，向新 turn 注入旧结果 |
| 已取消 | 结清原 child 义务，记录父已取消及未消费原因 | 把父取消等同于 child 取消，伪造模型消费 |
| 已正常终结 | 核验原结果与消费凭证；发现缺口时保留异常记录，按证据修复 | 再次触发模型、hook 或父收尾 |

历史 backfill 默认只读试算（dry-run）。指定父会话、turn 或时间窗，限制批量与并发，输出每个 K 的证据、拟执行动作、跳过原因和风险。复核后按批次与检查点执行，写前重新核对版本和归属；记录变更前后状态、处理者和结果。中断可续跑，重复执行不新增消息。§1 的两轮也必须分别取证，不把快照直接当作补写指令。

除恢复 mailbox 外，对确属原执行的 runtime 矛盾按 §5 条件修正。若已经换代，保留历史审计，不写当前状态。历史消息只对原 K 可见；读取端尚不能隔离时，先保留修复记录，不向共享收件箱盲投。保留原消费游标与消息 ID，不通过跳号排除旧消息。

### 12.2 retention 与 purge

**现状**：SQLite `Compact` 对 terminal 同时检查年龄、父消费游标以及是否仍有同一父会话和 task 的 required 引用；不清理 required 行。它还可按 `published_at` 清理过期 outbox，即使当时只投递了失败 attention。`PurgeSession` 按父会话批量删除消息、游标、required、high water 和 outbox（`retention.go:161–257`）。不能假定常规压缩会解决本例，或所有已发布记录都可以安全丢弃。

**拟实施的回收顺序**：

1. 父 turn 已收尾或有明确的历史处置记录，且该 K 已有真实终态。须有模型消费凭证；仅当父已取消或被取代时，才允许用明确的不再消费记录替代消费凭证。无未完成的投递、关闭、交互、争议或修复请求。证据不全时不回收。
2. 满足保留期与审计要求后，按 K 锁定归档版本，与新写入、重放及 backfill 互斥。先保存可核验的终态摘要、原 ID、消费或历史处置凭证和防重放标记，再解除对应 required 引用。此步骤属于历史归档，不是 close 时的 unregister。
3. 确认无其他引用后再回收消息和 outbox；`delivery_failed` 仍待恢复时必须保留可重放原文。超过全部可重放窗口且无在途读写后才可回收去重凭证。不能因清理一轮而重置同会话后继的游标或 high water。

**删除前置条件**：单删、批删均须先阻止新登记，排空在途写入，再按锁定的版本双向核验。目标作为 child 时，先完成对上游的终态提交并保证投递所需数据独立留存；作为 parent 时，必须确认本会话所有义务及待投递记录均符合上述回收条件。核验通过后才可删除和 purge；无法确认则延后或拒绝该项。被删除会话的清理不得影响其他父会话的凭证。

### 12.3 非目标与待定参数

不重写 Team task graph、batch coordinator 或 job 结果协议，不用 Web 重建历史，不为解除等待而伪造成功或缩短合法任务的执行期限。关闭等待上限、接管 grace、重试预算、每批扫描上限与保留期由实施时的故障注入和容量测试确定；调参不能改变 §8 的不变量。

## 13. 实施顺序与完成判据（分阶段验收）

下表保留原方案的验收范围，**不是已完成清单**。当前工作区已实施的边界和实际回归见 §14；定向测试只证明其覆盖的入口，不能据此把阶段 0–7、T1–T24 或发布检查标为完成。涉及父侧生命周期编排的旧设计，以 §0.1 的收件侧所有权边界为准。

| 阶段 | 工作 | 完成判据 |
|---|---|---|
| 0 | CLI / API 最小复现 | T1、T2 在旧实现稳定暴露缺口，能区分事件、投影、交付与消费失败 |
| 1 | 执行绑定、登记生命周期、原子仲裁与分阶段回执 | K 贯穿读写与消费，旧数据可识别或隔离；并发候选只保留一个，提交结果未知可回查 |
| 2 | actor 取消、retire、finalizing 与写入权隔离 | T4、T5、T11、T12 的 actor 断言通过；禁止自等与迟到写入，不削弱 ownership 校验 |
| 3 | 两宿主接入 A、B 及 §7 各入口 | 旧写入者已隔离；T1–T3、T8、T9、T13–T15 通过，部分失败不虚报成功 |
| 4 | C 对账、重启恢复、告警与投递修复 | T6、T7、T16–T20 的在线恢复断言通过；能恢复原消息，不确定时不误补 |
| 5 | 父子状态收敛与 Web 投影 | T10、T23 的运行态与展示断言分别通过；interrupt 后旧轮不会覆盖新轮 |
| 6 | 历史试算、迁移与安全回收 | T6、T10、T21、T23 覆盖跨代、重入与并发回收；试算和实际变更可逐项核对 |
| 7 | 两宿主综合回归与发布检查 | T1–T24 及定向 `-race` 通过；逐项复核 G1–G20 和 I1–I10，附复现、故障注入、恢复与回收证据 |

## 14. 当前工作区实施记录

### 14.1 已实施的职责边界

- **只读观察**：CLI / API 的模型查询使用 inspection / peek 路径，不能因读取而恢复 actor、清理 pending attention、修正 stale runtime state，或物化 batch / registry 生命周期。`LoadRuntimeStateForInspection` 不调用正常运行所需的过期与恢复逻辑。
- **投递与执行分离**：消息、followup、interrupt、close、resume、approve、answer 先 durable 入箱，再尝试唤醒。追加失败直接失败，不退回同步操作 child；唤醒失败不撤销已持久化请求。审批与回答的待处理身份由 recipient 校验，回执不是“已批准 / 已回答 / 已恢复”。
- **派发集合属于父 turn**：只有会产生执行的 direct 派发登记 required。普通 send 和控制决策不增加新执行；materialized batch worker 仍由 batch task / outbox 负责，不重复建立 direct generation 或 required。
- **执行与可复用会话分离**：一轮执行 terminal 不自动关闭 child 或其后代。父 turn 收尾依赖真实报告及消费，不以逐个查询或 close 为前置条件。
- **Team 内部清理也走请求协议**：从 durable terminal Team 的成员名单解析收件人，不复用普通 subagent 的模型 ancestry resolver；只排队 close，由接收 actor 完成真实关闭。缺少 durable inbox 时不直接关闭兜底。

以上不改变人类 / 管理员入口的独立管理语义，也不授权父模型修改 child 的运行权或状态。

### 14.2 多轮 completion 的执行归属

`agentmailbox.ResolveDirectCompletionKey` 为 CLI / API 提供只读身份解析：优先使用真实 terminal 上的 origin turn 与内部 generation；legacy 事件只有在跨 turn 执行归属唯一且一致时才兼容。不能把最新 child 快照的 generation 填给旧事件。结果槽按执行键仲裁，而不是按状态或正文另开槽。

收件 actor 将派发身份、有界 summary 和输出证据写入真实终态。历史投影优先使用事件产出；缺少明确证据时不借用 fork 历史或后续轮次的 assistant 输出。

完成订阅跨轮保留，由宿主启动 / 恢复接线、替换和退出释放，查询不补接线。恢复扫描有界尾部中的所有真实 terminal，不能只取最后一个，也不能被较新的 `final=false` 或 runtime snapshot 吞掉旧结果。显示镜像不是 mailbox 的完成凭据。

当前多轮测试针对同一 parent / sender。任意跨 sender 路由、任意长度历史全量修复、跨存储 admission 与消费标记的 exactly-once，均不在本轮完成声明内。

### 14.3 验证记录与未闭环项

以下记录对应本次工作区快照，不代表 §13 的 T1–T24 或发布验收全部通过。

- batch 工具依赖的接口已收窄为 `RequestCancel` / `RequestTaskCancel`，只持久化请求。管理员 / owner 的 `Cancel` / `CancelTask` 仍保留独立管理语义；模型路径不能借用它们同步 claim、cancel owner 或结算 task。queued / parked / running 的请求隔离测试通过；跨 coordinator 的 active worker 测试验证了请求读取、取消与等待真实 unwind。
- Team 清理测试曾因宿主与 recipient actor 使用不同 inbox / event store 而超时，现已修正共享 fixture。terminal mailbox、异步成员清理、重放与 caller clean completion 的组合回归通过，未降低零生命周期写入断言。
- shared resolver 与 API completion 定向回归通过：turn-only partial 事件必须有唯一 durable binding，不能为未绑定事件补 generation 1；48 小时年龄限制只用于未绑定 legacy，明确执行身份的事件不因年龄直接丢弃。
- 最新定向 `-race` 通过：`internal/agentmailbox`、`internal/agentcoord`、`internal/chat`、`internal/toolbroker`、`internal/api/runtimeapi`，覆盖 completion / generation、mailbox instructions、trigger admission、查询、派发绑定、审批决策与 materialized batch worker。
- CLI 的 completion、mailbox、只读查询、Team terminal 清理与 caller clean completion 组合 `-race` 通过（`cmd/aicli/commands`，51.429 秒）。
- batch 请求隔离及跨 coordinator 取消组合 `-race` 通过（`internal/agent`，8.971 秒；`BatchCancelRequests|CancelTaskAcrossCoordinators|CancelAcrossCoordinators`）。此结果只覆盖已有 owner 的消费和请求零越界，不覆盖下述 idle 消费缺口。
- 相邻的 `internal/agentcontrol`、`internal/supervision`、`internal/subagentbatch` 三包完整回归通过（`go test -mod=readonly -p 1 ... -count=1 -timeout=5m`），分别为 5.544、3.901、0.971 秒。
- 结果查询补充验证通过：`internal/runtimeserver` 的 result source / mailbox partial 定向 `-race`（5.362 秒）；API inspection 定向 `-race`（3.787 秒）同时覆盖读取上一轮结果不改变当前 running / waiting_approval 状态，以及未接线宿主不因结果查询初始化 runtime / batch store。
- 核心五包 `internal/agent`、`internal/agentmailbox`、`internal/agentcoord`、`internal/chat`、`internal/toolbroker` 的 `go vet -mod=readonly -p 1` 通过。
- 本轮新增定向回归通过（Windows，`GOMAXPROCS=1`、`go test -p 1`）：`internal/chat` 的 explicit initial dispatch / consumed-ledger probe / mailbox retry / parked interrupt identity；`internal/agent` 的 idle cancellation claim、保留 sibling、queued stale recovery 及 RelayRunner pass 集成；`internal/agentmailbox` 的既有 RelayRunner pass / maintenance callback；API 的 child completion recovery、initial dispatch wake 和 spawn 回滚；CLI 的 pending initial dispatch wake、completion maintenance replay、direct close 与 Web identity。`internal/agent`、`internal/agentmailbox`、`internal/chat` 包级回归通过；API 包级回归在一次完整运行中通过（197.634 秒）。CLI 完整包未重跑，定向用例通过。
- durable initial spawn dispatch 的恢复继续由 recipient actor 执行：CLI 在 SessionHub 就绪后启动既有 RelayRunner，其 maintenance pass 只探测尚未消费的 initial dispatch 并调用 `WakeMailbox`；API 复用已有 agent-registry completion recovery 入口。探测只读 mailbox 与 recipient consumed ledger，不消费、不运行、不改 child 状态；普通 follow-up 仍遵守自动 drain 开关。
- idle batch cancellation 接入既有宿主恢复节奏：CLI 复用 RelayRunner pass，API 复用 mailbox close-intent recovery loop。请求入口仍只写意图；协调器通过 queued / parked idle claim 与 fencing 检查后才结算整批或所有未终结 task 都有 durable cancel intent 的 cohort；发现 running task、owner 或 CAS 竞争时不伪造结果。
- CLI direct completion 投影在有限 live retry 耗尽后，可由现有 RelayRunner maintenance 再读有界 terminal tail 并重试；没有新增队列或独立恢复 goroutine。CLI registry candidate 改为按 durable seq 分页，避免固定首 200 条永久饿死后续 child。
- 首次七包完整回归中，`internal/agent`、`internal/agentmailbox`、`internal/agentcoord`、`internal/chat`、`internal/toolbroker`、`cmd/aicli/commands` 通过，`internal/api/runtimeapi` 的 10 项 controller 测试失败。现已逐项迁移：close 验 durable 请求而非同步关闭；Team 显式宿主物化移至 arrange；消息补齐 trusted caller / origin，V1 / V2 均不在父侧判断 busy / approval / closed；真实 recipient 使用共享 inbox 并验证 closed rejection terminal。保留 scope、segment-safe、零生命周期写入及 durable 失败不 fallback，未删除或跳过覆盖。
- API controller 迁移后的定向回归通过（`TestSessionAgentController(_|V1|V2)`，6.878 秒），补跑 mailbox / inspection 组合通过（0.877 秒）；随后完整 `internal/api/runtimeapi` 回归通过（197.634 秒）。本轮新增 API recovery 顺序调整后的 completion / initial-dispatch / spawn 定向回归也通过。该轮未重新运行迁移后 `-race`，不据此声明 race 验证全绿。

仍有以下实施 / 验证缺口：

1. **task-only idle batch 的部分取消仍未闭环**：whole-batch cancel，以及 parked / queued cohort 中每个未终结 task 都有 durable task-cancel intent 的情形，现由既有宿主恢复 pass 安全结算。若只有部分兄弟收到 task-only 请求且没有 worker，恢复会保留请求与 sibling，不抢 fence、不把兄弟取消；但本轮没有新增 queued/parked batch resumer，因此该 intent 仍要等既有 owner/admission 才能终结。
2. **supervised run 原子提交**：API completion 已校验 run / attempt / fence 身份，但 `CompleteRun` 的检查至提交仍非原子 CAS；并发替换窗口尚未消除。
3. **有界恢复与重放**：direct completion 仍仅扫描 child event tail 400；不承诺窗口外全历史恢复、任意跨 sender 路由，或取消订阅后所有已复制 display / hook 回调的严格 exactly-once。API registry recovery 及 CLI registry candidate 现分页，事件 tail 仍有界。
4. **跨存储 admission**：派发执行与消费标记不在一个跨存储事务中，标记落库前崩溃仍可能重放。durable 消息去重不等于端到端 exactly-once。

## 附录 A：关键代码锚点

以下为现场分析时的历史锚点，行号及部分分支已随实施变化；定位当前实现应使用函数名及 §14 的职责边界，不能把本附录视作当前源码逐行说明。

### CLI host（本次现场）

| 位置（相对 `backend/cmd/aicli/commands/`） | 作用 |
|---|---|
| `chat_actor_registry.go:3968–4046` | `localActorRegistry.Close`：目标分流、停止、隔离清理、会话更新与回执 |
| `chat_actor_close_lifecycle.go:15–37` | `stopLocalAgentForTerminalState`：retire、StopAsync 和解除监控 |
| `chat_actor_registry.go:763–825、2977–3011` | spawn 登记与 `rollbackSpawnFailure`；`bindLocalChildParentTurn` 刷新父 turn / episode |
| `chat_actor_registry.go:1314、1379–1391、1429、1508–1528` | `subscribeLocalAgentCompletion` 的终态筛选、解除订阅；`handleLocalChildTerminal` 写入失败返回 false |
| `chat_actor_child_mailbox.go:16–97` | `appendLocalChildMailboxReport`：消息 ID、部分结果、状态映射与入队 |
| `chat_actor_child_completion_recovery.go:177、210–270` | `replayLocalChildCompletions`、`localChildLastTerminalEvent` |
| `chat_actor_host.go:1948–1959、3138–3156` | Team required 登记与 `localMailboxRequiredTasks` 多来源合并 |
| `chat_team_lifecycle.go:569–587` | `closeLocalRuntimeSession` 的 registry 与直接停止分支 |

### API host（同类路径）

| 位置（相对 `backend/internal/api/runtimeapi/`） | 作用 |
|---|---|
| `session_runtime_support.go:2973–3045` | `sessionAgentController.Close`：停止、manager 更新、解除监控与回执 |
| `session_lifecycle_close.go:17–50` | `stopSessionForTerminalState` 的 live 与 durable 分支 |
| `session_runtime_support.go:621–676、1107、1152–1160、1222–1242` | spawn 登记与回滚；`subscribeAgentCompletion` 的解除订阅和投影失败处理 |
| `agent_child_mailbox.go:15–96` | `appendAPIChildMailboxReport` 与状态映射 |
| `agent_child_completion_recovery.go:52、152–185、255` | `recoverAgentChildCompletions`、`apiChildLastTerminalEvent` 与读取错误处理 |
| `agent_mailbox.go:70–87`、`team_lifecycle.go:338–359` | required 来源合并、Team 后代清理 |
| `handler.go:3686–3710、3938–3948、3982–3985、4010–4050、4095–4106` | 单删、归档、关闭、批量操作和终止 helper 的调用条件 |

### 共享 actor 与事件

| 位置（相对 `backend/internal/`） | 作用 |
|---|---|
| `chat/actor.go:1986–2007、5303–5353、5532` | `handleRetirePendingInteraction`、`stopRecoveredRuntimeState` 与 `updateStateConvergent` |
| `chat/pending_retire.go:20–43`、`agentmailboxadapter/attention_report.go:97–101、146–157` | durable retire 的生效条件与交互 resolution 投影 |
| `chat/hub.go:334–377`、`chat/actor.go:535、6509–6534` | `StopAsync`、移出 Hub、`cancelActive` 与 `actor_stop` |
| `chat/actor.go:1067–1085、2111–2184、6152–6175、6410–6454` | interrupt 回复、事件、grace 到期与 `abandonSessionRun` 的写入隔离 |
| `chat/actor.go:4237–4255、4362–4446、4523` | finalizing、phase、`errSessionRunSuperseded`、抑制派发与取消日志 |
| `chat/actor.go:4557–4561、4646–4656`、`chat/actor_finalization_state.go:68–76` | 先释放 ownership 再派发；`session_end` 与逻辑 `final` |
| `chat/actor.go:7721–7753`、`events/bus.go:316–352` | EventStore 追加与 EventBus 通知的不同确认边界 |
| `chat/child_completion.go:12–76` | `IsFinalChildCompletionEvent`、`ChildCompletionStatus` 与 `CopyChildCompletionFields` |

### Mailbox、Gate 与其他生产者

| 位置（相对 `backend/internal/`） | 作用 |
|---|---|
| `chat/actor_mailbox.go:137–230、237–260` | `watchWaitingMailbox`：attention、空等待、`WakeSeq` 与 `ContinueAsync`；`mailboxAttentionWithReason` 更新 phase |
| `agentcoord/parent.go:104`、`agentcoord/gate.go:112–203、261–283` | `TurnDecision`、turn 过滤、按 task 聚合与 `DecideTurn` |
| `agentmailbox/required_tasks.go:91–158` | SQLite 登记、按父 turn 读取与撤销 required |
| `agentmailbox/outbox_store.go:58–70、161–181` | `EnqueueOrAppend` 分支及 SQLite 按 `message_id` 去重 |
| `agentmailbox/relay.go:38、79–148` | `Relay.RunOnce`：追加、重试、投递失败 attention 与发布标记 |
| `agentmailbox/retention.go:161–257` | `Compact` 的引用保护、outbox 过期与 `PurgeSession` 范围 |
| `toolbroker/agent_close.go:265` | `RequestAgentBatchClose`：batch 取消入口 |

### CLI Web 与用户中断

| 位置（相对 `backend/cmd/aicli/commands/`） | 作用 |
|---|---|
| `web_turn_handlers.go:16–42、221–222、240–272、373–389` | 记录环容量与 TTL、`finish` 与 `latestRunningLocked` 的匹配限制 |
| `web_handlers.go:905–919、973–988` | 请求字段、保留排队输入与异步受理回执 |
| `chat.go:723–765`、`chat_interrupt.go:37–70、244–286、303–323` | 异步清理、Team / 后代范围、actor 停止与 runtime 兜底 |

### 现场涉及的表 / 文件

| 存储 | 用途 |
|---|---|
| `C:\Users\vince\.aicli\sessions\runtime\agent_mailbox\default.sqlite` | `agent_mailbox_messages`、`agent_mailbox_required_tasks`、`agent_mailbox_cursors`、`agent_mailbox_high_water`、`agent_mailbox_outbox` |
| `C:\Users\vince\.aicli\sessions\runtime\session_runtime.sqlite` | `session_runtime_state`、`session_events` |
| `C:\Users\vince\.aicli\sessions\runtime\session_leases.sqlite` | `session_actor_leases`（活跃租约） |
| `C:\Users\vince\.aicli\sessions\session_history.sqlite` | 会话元数据 / session state（`closed` 等） |
| `C:\Users\vince\.aicli\chat-logs\2026\12\18\session_20261218193702_itIjnozO\events\runtime-events.jsonl` | 父会话渲染层事件（`parent.turn.waiting`、`goal.driver.decision`、`tool.requested/completed`） |
| `C:\Users\vince\.aicli\logs\aicli.log` | 进程日志（`session run canceled ... cause=actor_stop`） |
