# Mailbox 主子 Agent 协调核查

2026-12-26，基于当前工作区 `e870a22e` 及已有未提交改动，Windows amd64、Go 1.27.1、Node 24.14.0。下文 Go 文件路径相对 `backend/`。复现使用测试模型、临时 SQLite 和内存存储，没有读取个人会话数据库或调用在线模型。运行代码未改动。[复现脚本](./repro.ps1) 通过 Go overlay 加载用例，实验补丁只作用于临时副本。

**父会话确实可能一直等待。** 派发、终态投递和消费判定的职责清楚，正常路径能走通。主要缺口在等待期间由谁继续检查、异常如何离开等待态、各宿主如何识别同一逻辑轮次。三种场景能让 Actor 本身持续停在 `waiting`。另外，子会话告警、CLI Goal 和界面各有独立的停顿或显示问题。缺少具体故障会话的事件和账本，无法判断过去每次停顿属于哪种。

## 已验证的正常路径

| 环节 | 当前行为与代码 |
|---|---|
| 指令 | 父端登记本轮需要的任务，持久化指令后通知子会话。受理只表示写入成功。收件 Actor 消费触发消息和关闭、审批、中断等控制信号。见 `internal/toolbroker/agent_mailbox_dispatch.go`、`internal/chat/mailbox_event.go`、`trigger_turn_drain.go`、`actor_instructions.go`。 |
| 执行身份 | direct 以父会话、来源轮次、任务、代次匹配。CLI 的 `localMailboxRequiredTasks` 与 API 的 `buildAPIParentCoordinator` 分别合并 direct、Team、Batch 和 required Job。Team 成员通信有独立邮箱，父轮次跟踪 Run 汇总。 |
| 终态 | `internal/chat/child_completion.go:14` 要求会话结束或中断事件带 `final=true`。direct 终态和待投递快照由 `internal/agentmailbox/direct_terminal_sqlite.go:100` 一起写入。Batch 有自己的 outbox。Relay 幂等投递，再标记已发布。 |
| 消费 | `subagent_wait` 读取一条新消息，默认观察窗口 30 秒，默认上限 120 秒，宿主可配置。工具结果写入历史后确认。被动注入在模型响应成功后确认。预览不会推进游标。见 `internal/toolbroker/parent_mailbox_events.go:20`、`internal/agent/loop.go:6440`、`internal/agent/mailbox_context.go`。 |
| 收尾 | `TurnDecision` 核对 required、匹配的终态和父游标。有未消费终态且无告警时，`WakeSeq=cursor+1`。模型循环和 Actor 收尾时都要核对。父 Actor 等待期间靠通知和每 250 毫秒复查恢复同轮。见 `internal/agentcoord/gate.go:239`、`internal/agent/loop.go:1509`、`internal/chat/actor.go:4557`。 |

**主动等待超时只结束一次工具调用。** 父轮次没有固定等待期限，这是现有测试明确保留的行为。StepGate 有 any、all、quorum 和 deadline 的实现，但当前模型工具走 `ReadNew/WaitNew`，被动恢复走 `TurnDecision`。在这两条生产路径中均未见通过 StepGate 驱动指定任务集合的等待。设计草案里的能力不能直接视为已接入。

对照用例 `TestAuditSQLiteOutboxRoundTrip` 经真实的 direct 报告适配器和 SQLite outbox 投递失败、取消两个终态。省略即时通知，原 Actor 和手动重建的 Actor 均能轮询恢复，游标到 2，同轮 `finalized`。手动重建复用了内存运行状态，未验证进程重启后宿主是否会主动创建所有等待中的父 Actor。

[旧关闭事故](../../plan/mailbox-subagent-close-gap-20261220.md)记录了子会话已停止、终态与 outbox 同时缺失的现场。当前版本的 CLI 和 API 均通过了关闭运行中子会话只报告一次取消、关闭已完成子会话保留真实结果的测试。恢复测试也覆盖了仅凭确认过的取消证据补账。不能据旧现场断定现在仍是同一原因。

## 优先处理的三种持续等待

以下均在 [SessionActor 复现用例](./testdata/chat/coordination_audit_test.go) 中验证。复现观察跨越至少四次正常轮询周期，持续性判断还依据监听器是否已退出、拒绝条件能否自行改变。这里没有发现 Go 互斥锁死锁的证据。

### 1. 旧轮次退出时，新轮次失去监听器

`TestAuditOldWatchExitsOverNewWait` 用通道暂缓 A 轮监听器读取 required，在 A 收到告警后让 B 轮提交并进入等待，再放开 A 的读取。B 的终态到达后仍为 `waiting`，游标 1，`MissingResults=[2]`，`WakeSeq=2`，`watching=false`。

[actor_mailbox.go 第 137 行](../../../backend/internal/chat/actor_mailbox.go#L137) 用会话级布尔值去重。B 在旧监听器还在时申请启动，被去重。旧监听器依据 A 的结果尝试变更状态，轮次校验正确拒绝了它，但它随后直接退出。通知只能写入通道，已无接收者。建议释放监听权之后复查当前轮次，若仍等待且持有运行权就重新启动，保留一次只能有一个监听器的约束。

### 2. 告警状态落盘失败后无人重试

`TestAuditAttentionWriteRecovery` 只让前三次写入 `attention_required` 失败，此后存储可用。结果为 `TurnDecision=attention_required`，Actor 仍是 `waiting`，`watching=false`。

[updateState](../../../backend/internal/chat/actor.go#L5666) 对一次状态更新写三次，写入失败会保留原状态。[mailboxAttentionWithReason](../../../backend/internal/chat/actor_mailbox.go#L237) 未向调用方返回错误，[监听器](../../../backend/internal/chat/actor_mailbox.go#L183) 发起更新后直接退出。建议持久化成功或确认轮次已被替代后再结束本轮监听。存储持续异常时增加退避、错误计数和可见告警，避免丢失处理机会。

### 3. 同轮第 33 次被动唤醒持续遭拒

`TestAuditWakeLimit` 逐份写入 33 个任务的终态，每次等到前一份已消费并重新停放才投递下一份。最后 `cursor=32`、`Pending=[]`、`MissingResults=[33]`、`WakeSeq=33`，`watching=true`。限制针对恢复次数，一次交付 33 份报告未必触发。

[唤醒预算](../../../backend/internal/chat/actor_mailbox.go#L22) 对同轮最多放行 32 次。拒绝时和旧唤醒共用 `errSessionRunSuperseded`，等待循环忽略该错误。仅靠轮询不会重置预算。建议独立区分预算耗尽、游标无进展和过期唤醒。前两项应有可操作的告警与恢复入口，后者继续忽略。不能直接推进游标或把任务标为完成。

## 其他会表现为“卡住”的场景

| 观察 | 证据、影响和建议 |
|---|---|
| 审批已解除，原父轮次未恢复 | `TestAuditResolvedApproval` 用正式适配器构造审批与解除消息，再投递同代终态。Actor 仍为 `attention_required`，游标 0，Gate 已有 `WakeSeq=1`。进入告警态时监听器退出。若约定必须人工恢复，需提供明确恢复入口。若审批解除应自动续跑，仅对同轮同代、全部可解除告警已消失、无其他交互且租约有效的父会话恢复。不能一律自动越过人工处置。 |
| 等待中追问会开新轮 | `TestAuditNewInputWhileWaiting` 直接调用 Actor 的 `SubmitPrompt`，新轮正常结束，旧轮没有完成、取消或中断事件，迟到的旧结果仍留在邮箱。见 `internal/chat/actor.go:1716` 和 `actor_turn_identity.go:10`。新输入是否替代旧任务属于产品语义。需区分追问、改向和另起任务，明确旧轮次的归宿。这项用例不代表所有 UI 都会放行同样的输入。 |
| 嵌套任务被误报停滞 | CLI 和 API 的 `TestAudit*ParkedChild` 都构造了有效租约、`idle + waiting` 和下游 required，预置已尝试两次，下一轮探测都报 `idle` 并产生 `required_task_stalled`。见 `cmd/aicli/commands/chat_actor_required_watchdog.go:49`、`internal/api/runtimeapi/agent_required_watchdog.go:65`。两边都用 `Busy()` 判断活性，只看 status。建议共享判定，结合当前轮次、租约、下游等待依据和实际进展。不宜全局改变 `Busy()`，否则可能阻止合法恢复。 |
| CLI Goal 在父轮次完成后仍被挡住 | `TestAuditGoalAfterMailboxResume` 以激活的 Goal 和真实事件桥模拟前台返回等待，消费首次驱动请求，再送入同轮不同 episode 的恢复、完成事件。完成后仍为 `mailbox_waiting`，未再次请求续跑。`chat_actor_executor.go:338` 保存前台等待标记，`chat_goal_auto_continue.go:663` 读取它。`chat_goal_driver.go:83,210` 还按 turn ID 去重，非最终的 `session_end` 提前占用键。建议按主会话和轮次核对权威状态，等待事件不消耗最终事件的去重机会，并防止旧轮迟到事件清掉新轮标记。 |
| 显示层无法正确区分等待和待处理 | CLI Web 的 `TestAuditWebTurnAfterAttention` 在等待之后发布 `parent.turn.attention_required`，记录器仍显示 `waiting`。见 `web_turn_handlers.go:154`。另用 [前端探针](./frontend.mjs) 直接调用 `frontend/src/lib/parked-turn/events.ts:297`，新协议的等待事件无法建立挂起条，已有旧挂起条也不会被新协议的恢复和完成事件清除。验证范围为记录器与归约函数，未做整页浏览器测试。建议统一映射等待、恢复、待处理、取消和完成，按轮次隔离迟到事件。 |

宿主用例见 [CLI](./testdata/commands/coordination_audit_test.go) 和 [API](./testdata/runtimeapi/coordination_audit_test.go)。以上场景中，告警态、被新输入替代、Goal 不续跑和界面显示过期要分别诊断。

## 还有哪些恢复边界

- `internal/agentmailbox/required_watchdog.go:574` 只扫描显式绑定的 direct 任务。无活性时默认首次观察留 5 秒宽限，最多尝试 3 次唤醒。持续的探测错误不耗次数，持续报告活跃也不会触发这一告警。Batch、Job、Team 和无绑定旧记录没有这道统一保障，需要独立验证各自的执行超时、重放与失败升级。此处未证明这些来源全部会无限等待。
- `internal/chat/actor_mailbox.go:170-204` 读取 TurnGate 或获取宿主运行权持续出错时循环重试，缺少连续失败的告警阈值。一个正常长任务与一个持续报错的等待会表现得很像。可记录最近成功检查时间、错误类别、连续次数及上次游标变化。正常长任务应继续等待。
- `internal/agentmailbox/relay.go:81` 达到默认 8 次重试后尝试向同一邮箱投递告警，原报告继续重试。若整个邮箱不可写，告警也可能无法入箱，需有独立的宿主日志或健康监控。
- `internal/chat/actor.go:521` 会在构造处于等待态的 Actor 时启动监听。仅恢复报告库并不能证明宿主已重新构造父 Actor。重启排查时要核实实例、协调器和有效租约。

## 现场排查顺序

1. 确认宿主、父会话、当前轮次、episode。比对 Actor 的 `status`、`turn_phase`、`current_turn_id`、`finalized_turn_id` 和 `last_run_terminal_reason`。同一轮可能出现多次 `session_end`，只有 `final=true` 才表示最终结束。前端或 Web 的单个状态值不足以定位。
2. 对照 `agent_mailbox_required_tasks`、`agent_mailbox_direct_execution_bindings` 和 Batch、Job 账本。核对是否有同轮新代次、后续用户输入或删除任务的行为。
3. 若 `Pending` 非空，查子端指令消费、审批、最终事件、`agent_mailbox_direct_close_intents`、`agent_mailbox_direct_terminals`、通用和 Batch outbox。区分未执行、已执行未结算、已结算未入箱。若为嵌套等待，继续检查下一层。
4. 若 `MissingResults` 非空，比较 `agent_mailbox_messages.seq` 和 `agent_mailbox_cursors.acked_seq`，消费者取 `parent`。若 `WakeSeq>0` 却无同轮 `session_start(mailbox_resume=true)`，先查父 Actor 是否仍在监听、预算、运行权和状态写入。监听标记和唤醒次数目前是进程内字段，探针可读，数据库无法直接给出。
5. 若父轮次已完成，检查 Goal 的 `mailbox_waiting`、Web 记录器和 UI 事件映射。不要手工跳游标、删除 required 或伪造成功终态。

架构图、宿主数据库位置和更多调用入口可参照工作区中的 [Mailbox 运行时架构](../../architecture/agent-mailbox-runtime.md)。

## 复现与验收

在仓库根目录使用 PowerShell。前两行运行原始逻辑和前端归约探针。后两行只在临时目录对 `actor_mailbox.go` 应用 [实验补丁](./watcher.patch)，通过 Go overlay 编译。探针依赖当前项目的测试夹具，脚本不会更改运行源码、提交补丁或连接真实模型。

```powershell
$kit = 'docs/analysis/mailbox-coordination-20261226'
& "$kit/repro.ps1" -Count 3
node "$kit/frontend.mjs"
& "$kit/repro.ps1" -Experiment -Count 3
& "$kit/repro.ps1" -Experiment -Race -Pattern '^TestAudit(WakeLimit|OldWatch|AttentionWrite|SQLite)|^TestMailbox(Passive|Waiting)'
```

- **原始工作区**。10 个顶层探针各跑 3 次。SQLite 正常对照 3 次通过，另 9 个对预期恢复或状态一致性的断言各失败 3 次，退出码 1 可预期。含 CLI 和 API 对同一嵌套问题的两次独立验证。追问与审批用例表达希望验证的恢复行为，最终产品策略仍需明确。
- **隔离实验**共 39 个顶层测试，各运行 3 次，117 次全部通过。另有 9 个定向测试通过 `-race`。监听器退出时释放监听权，再检查当前是否仍在等待。对仍属于当前轮次、但预算拒绝的唤醒，给出 `mailbox_wake_blocked`。实验中跨轮次用例完成并确认到 2，临时写入失败用例进入 `child_attention_required`，第 33 次唤醒进入待处理且游标保持 32。后者仍需人工处置，第 33 条未确认。此补丁只验证上述三个问题的处理方向，未实现告警解除续跑、跨轮策略、探测修正、Goal 或 UI 修复。
- **运行条件**。并行重复编译曾触发 Windows `VirtualAlloc ... errno=1455`。随后串行执行，当前脚本使用 `-p 1`。内存紧张时可在运行脚本的 PowerShell 进程中设置 `$env:GOMAXPROCS='2'` 和 `$env:GOMEMLIMIT='1050MiB'`。

原项目回归按顶层测试计数，6 个包全量 319 项，另外 6 个包定向 288 项，共 607 项通过。未运行全仓测试。以下命令在 `backend/` 下执行，实际统计时加了 `-json`，按不含子用例路径的 `pass` 事件计数。

```powershell
go test -count=1 -timeout=5m -p 2 ./internal/agentmailbox ./internal/agentmailboxadapter ./internal/agentcoord ./internal/agentcontrol ./internal/subagentbatch ./internal/runtimehost
$filter = 'Mailbox|DirectChild|RequiredTask|DirectClose|ChildReport|ParentCoordinator|TurnGate|SubagentBatch|SubagentWait|AgentWait|ChildCompletion|GoalDriver|WebTurnRecorder|TriggerTurn|ResolveWaitTimeout|EndRunTail|ParkedTurn'
go test -count=1 -timeout=5m -p 2 -run $filter ./internal/chat ./internal/agent ./internal/toolbroker ./internal/api/runtimeapi ./cmd/aicli/commands ./internal/team
```
