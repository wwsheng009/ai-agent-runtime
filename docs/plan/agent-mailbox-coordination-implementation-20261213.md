# Agent 邮箱协作实施方案

> 状态：实施方案草案，2026-12-13。目标架构见 [Agent 邮箱协作架构 v2](../architecture/agent-mailbox-coordination-v2.md)。本方案采用单路径切换，不做影子双写。默认关闭，开启时新路径是唯一权威路径，旧路径只保留只读兼容。现场历史 parked 记录不自动接管。

## 1. 目标

把父 agent 与子 agent 的协作从“父模型读取内部状态机”改为“父模型消费邮箱消息”。

必须同时满足四个结果。

1. 主流程不会因为子 agent 未完成、失败、崩溃或迟到而整体卡死。
2. 父 agent 能收到每个子任务的状态和结果，成功和失败都有明确消息。
3. 步骤执行可以部分推进，turn 收尾仍然严格。
4. 模型可见面只包含邮箱消息，不包含 lease、epoch、attempt、obligation 和 batch 内部状态。

## 2. 非目标

- 不重写 Team 内部 task graph。
- 不取消 durable lease 和 CAS。
- 不删除现场历史记录。
- 不承诺跨 SQLite exactly-once。
- 不在第一阶段删除旧表或旧接口。
- 不让新 worker 自动接管身份不明的历史 parked 记录。

## 3. 迁移策略

采用六段式切换。

```text
Phase 0  合同与骨架
Phase 1  新路径完整实现，生产不激活
Phase 2  单路径切换，邮箱成为唯一消费路径
Phase 3  步骤就绪与非阻塞执行
Phase 4  模型可见面切换
Phase 5  UI 投影与旧路径删除
Phase 6  清理兼容层和默认启用
```

feature gate 建议使用运行时配置，环境变量只作为测试和运维覆盖。

```text
agents.coordinationMode = legacy | mailbox
```

默认值为 `legacy`。切到 `mailbox` 后，旧 obligation prompt、旧 wait 账本和旧父 turn settlement 入口不再运行。不得存在两个消费者同时推进同一个 turn。

## 4. Phase 0 合同与骨架

### 4.1 新增包

```text
backend/internal/agentmailbox/
  message.go
  status.go
  store.go
  cursor.go
  memory_store.go
  sqlite_store.go
  sqlite_schema.go
  message_test.go
  sqlite_store_test.go
```

```text
backend/internal/agentcoord/
  wait.go
  step_gate.go
  turn_gate.go
  coordinator.go
  memory_store.go
  sqlite_store.go
  wait_test.go
  step_gate_test.go
  turn_gate_test.go
```

### 4.2 核心类型

- `agentmailbox.Message`
- `agentmailbox.Status`
- `agentmailbox.Store`
- `agentcoord.WaitCondition`
- `agentcoord.WaitResult`
- `agentcoord.StepGate`
- `agentcoord.TurnGate`

Phase 0 只定义类型和内存实现，不接入生产路径。

### 4.3 架构门禁

新增依赖方向测试。

```text
agentmailbox 不得导入 chat、supervision、toolbroker、subagentbatch
agentcoord 不得导入具体 SQLite store
subagentbatch 不得导入 chat 或 toolbroker
supervision 不得直接构造父模型 prompt
toolbroker 不得返回 obligation 内部行
```

### 4.4 验收

- 新包单元测试通过。
- 依赖方向检查通过。
- 生产行为零变化。
- 旧测试全部保持通过。

## 5. Phase 1 单一路径 outbox

### 5.1 执行账本 outbox

在 child 执行账本中加入 outbox 表。它属于未来唯一交付路径，不是一个可并行启用的影子副本。

```text
child_report_outbox
  report_id
  batch_id
  task_id
  task_version
  payload_json
  published_at
  attempts
  next_attempt_at
  last_error
  created_at
```

写入规则

- 任务进入终态时，在同一个 SQLite 事务中更新任务状态并插入 outbox。
- 任务进入 needs_attention 时插入 attention outbox，不伪造终态。后续决策完成后再写 completed、failed 或 canceled。
- 同一任务重复进入终态时，`report_id` 保持不变。
- batch 级终态不替代 task 级消息。父 agent 需要的是每个 task 的状态和结果。
- batch 可以额外产生一条 summary 消息，但父模型不以 batch 为等待单位。
- Team 只发布 Team 级状态和结果消息。Team 内部节点、lease 和 task graph 不进入父模型上下文。
- 后台 job 使用同一个消息 schema，结果正文按大结果规则处理。

### 5.2 Relay

新增 relay。

```text
backend/internal/agentmailbox/relay.go
```

职责

- 读取待发布 outbox。
- 调用 `agentmailbox.Store.Append`。
- 按 `message_id` 幂等。
- 成功后写 `published_at`。
- 失败按有界退避重试。
- 超出重试上限后产生一条 `needs_attention` 消息或交给 critical notification，不无限重试。

### 5.3 物理存储

第一阶段允许两种适配。

- 独立 `agent_mailbox` SQLite 表。
- 现有 durable global mailbox registry 的 typed adapter。

选择标准只有一个。父 session 必须能按 `seq` 读取，消息必须 durable，`message_id` 必须幂等。内部表形态不进入上层接口。

建议第一阶段使用独立表，避免把现有 agent-to-agent mailbox 的 projection 语义混入 child report。现有 `agentcontrol` mailbox 继续服务 agent 之间的普通消息。

### 5.4 激活边界

outbox 代码可以先实现和测试，但生产只有两种状态。

- `coordinationMode=legacy`，outbox 不写，旧路径运行。
- `coordinationMode=mailbox`，outbox 写，relay 运行，邮箱是唯一消费路径，旧父 turn settlement 入口停用。

禁止第三种“同时写、同时消费”的状态。旧的 `TurnSuspension` 只服务于 legacy 行和恢复兼容，不再服务新 mailbox turn。

### 5.5 验收

- 所有 child 终态都有 outbox 行。
- 重复终态只产生一条消息。
- 邮箱不可用不影响 child 退出。
- 重启后 outbox 可继续发布。
- legacy 模式行为不变，mailbox 模式不启动旧消费者。

## 6. Phase 2 邮箱消费与 wait 适配

### 6.1 消费者游标

新增 parent session 游标。

```text
agent_mailbox_cursors
  parent_session_id
  consumer
  acked_seq
  updated_at
```

消费者只允许 `parent` 和 `debug`。UI 不写游标。

消息进入父上下文或父历史后，再推进游标。读取本身不推进。

### 6.2 Wait API

新增 `agent_wait` 的新返回契约。

```text
WaitResult
  satisfied
  timed_out
  messages[]
  attention[]
  pending_task_ids[]
  reason
```

旧 `AgentWaitResult` 保留为兼容解码和 debug 接口，但不再作为新模型路径的返回结构。

### 6.3 Wait 模式

- `any`
- `all`
- `quorum(n)`
- `deadline`

超时返回 `timed_out=true`，父 agent 决定重试、降级、取消或进入 attention。超时不再自动变成普通 parked。

Attention 消息返回在 `attention[]`。它可以触发父决策，但不满足 `all`，也不等于子任务终态。

### 6.4 唤醒

`supervision` 只负责把邮箱终态或 attention 消息转换为一次有界 wake。

- 同一消息最多触发一次 resume。
- 父 actor 正在运行时，不抢占，只标记 unread。
- 父 actor 空闲时，按 parent session 和 turn identity 准入。
- 旧消息、旧 turn、旧 epoch 不能投递到新 run。
- 唤醒失败写回 durable next_retry，不丢失终态消息。

### 6.5 验收

- 一条终态消息只唤醒一次。
- 父 actor 忙碌时消息不丢失。
- 父 actor 重启后能继续从游标读取。
- 旧 turn 的消息不会污染新 turn。
- `any`、`all`、`quorum` 和 deadline 单元测试通过。

## 7. Phase 3 步骤就绪与非阻塞执行

### 7.1 StepGate

父执行循环在每一步开始前调用 StepGate。

```text
ready = StepGate.Ready(parent, currentStepInputs)
```

如果 ready，继续执行。
如果不 ready 且存在独立工作，执行独立工作。
如果不 ready 且没有独立工作，进入 waiting 或调用 wait。
如果 timeout，进入 attention 或 fallback。

### 7.2 TurnGate

TurnGate 只在父 turn 收尾时调用。

检查项

- 所有 required task 都有终态消息。
- 没有未决 attention case。
- 结果已进入父上下文或父历史。
- 没有未完成 required wait。
- 父历史提交成功。

TurnGate 不因为部分结果到齐而提前完成。

### 7.3 非阻塞派发

派发 child 后，父 run 不自动 park。

只有以下条件允许父 run 进入 waiting。

- 当前 StepGate 未满足。
- 没有独立工作可执行。
- 当前 wait 有 deadline 或 watchdog。

### 7.4 单路径切换

切换在一个明确边界完成。

1. 停止为新的 parent turn 写旧 suspension。
2. 启动 mailbox relay 和 parent mailbox consumer。
3. 新 turn 只使用 StepGate/TurnGate。
4. 旧 `TurnSuspension` 只服务切换前遗留的 turn 和只读诊断。
5. 遗留 turn 收敛后删除旧父 turn settlement 入口。

切换过程中不允许同一 turn 同时由旧 obligation join 和新 TurnGate 推进。

### 7.5 验收

- 三个 child 完成一个，父可以推进不依赖其他 child 的步骤。
- 父没有独立工作时才 waiting。
- 失败消息到达后，wait 满足并进入父策略。
- 所有 child 未完成时，TurnGate 仍不能 finalized。
- 长时间无进展进入 attention，不无限 parked。

## 8. Phase 4 模型可见面切换

### 8.1 新模型上下文

父模型只接收

- 未读终态消息和 attention 消息。
- 当前 wait condition。
- 需要决策的 attention case。

### 8.2 删除字段

以下字段从父 prompt、工具结果和 resume 消息中删除。

```text
obligation_ids
obligation_policies
terminal_count
terminal_delta
children_settled
wait_budget
lease_owner
lease_until
epoch
version
attempt
wake_reason
wake_failures
next_retry_at
batch_id
batch_task_state
parked_at
parked_episode
```

这些字段仍可存在于 debug inspect 和内部存储。

### 8.3 契约测试

新增序列化快照测试。

- `agent_wait` 模型可见 JSON 不得包含禁止字段。
- resume prompt 不得包含禁止字段。
- 父历史中的工具结果不得包含内部状态字符串。
- UI 投影可以包含聚合计数，但不得回写模型上下文。

### 8.4 大结果

- 摘要始终有界。
- 结果正文超过预算时只带 `result_ref`。
- `read_result` 校验 parent session、task id、child id 和 result version。
- 截断、读取失败、版本不匹配不签发消费完成。

### 8.5 验收

- 旧字段不再出现在模型可见面。
- 结果正文和失败原因仍然完整可读。
- 大结果可读取但不炸 prompt。
- 旧客户端可通过兼容接口读取，但新模型路径不使用。

## 9. Phase 5 UI 投影与遗留清理

### 9.1 UI 投影

UI 从邮箱和父 turn 的 required task 集合生成聚合。

```text
active_count
completed_count
failed_count
attention_count
pending_count
oldest_pending_age
latest_event
```

删除 UI 自己维护的完成布尔值。完成摘要只从 durable turn terminal 和成功终态派生。

### 9.2 调试接口

保留 debug inspect。

- 可显示 obligation、lease、epoch、receipt。
- 只读。
- 不进入模型上下文。
- 不用于完成判定。

### 9.3 遗留路径

- 旧 `AgentWaitResult` 只保留兼容解码。
- 旧 `TurnSuspension` 只作为内部恢复记录。
- 旧 prompt 字段不再写入。
- 旧 UI 字段不再作为权威。
- 现场历史 parked 记录只读诊断，不自动修复。

### 9.4 验收

- UI 最终状态与 durable turn terminal 一致。
- attention 和 failed 不再显示成 running 或 done。
- 旧历史不会被当成新消息再次消费。
- 完成摘要不会被子 agent 消息覆盖。

## 10. Phase 6 默认启用与清理

### 10.1 默认启用顺序

1. `coordinationMode=mailbox`
2. 停止新 turn 写旧 suspension
3. 清理旧模型字段
4. 删除不再使用的旧路径

每一步都保留回退开关和审计日志。

### 10.2 清理条件

- 切换前遗留的 legacy turn 已全部收敛。
- 两宿主回归通过。
- 旧客户端兼容窗口结束。
- 现场没有未知身份 parked 记录需要新 worker 接管。

### 10.3 清理范围

- 删除父模型可见的 obligation 字段。
- 删除 UI 中重复的完成 bool。
- 删除旧的 wait ledger 序列化路径。
- 保留 durable 存储字段直到迁移窗口结束。

## 11. 数据与迁移

### 11.1 新增表

```text
agent_waits
  parent_session_id
  parent_turn_id
  wait_id
  condition_json
  state
  deadline_at
  created_at
  updated_at
  version

agent_mailbox_messages
  parent_session_id
  seq
  message_id
  origin_turn_id
  task_id
  child_id
  display_name
  kind
  status
  summary
  result_ref
  result_body
  partial
  error_class
  retryable
  created_at

agent_mailbox_cursors
  parent_session_id
  consumer
  acked_seq
  updated_at
```

`child_report_outbox` 位于 child 执行账本，不要求与父邮箱同库。

### 11.2 迁移原则

- 只新增表，不在第一阶段删列。
- 旧表继续可读。
- 新表默认空，不自动采用历史数据。
- 现场历史记录不批量导入邮箱。
- 需要恢复的历史任务走只读调试和人工决策。
- 所有迁移在临时文件库和隔离目录验证。

### 11.3 保留策略

- Terminal 消息保留到父 session 消费后超过保留窗口。
- Progress 只保留每个 task 最新一条。
- 父 session 删除时按保留策略清理。
- Debug inspect 不延长保留期。

## 12. 测试矩阵

| 场景 | 期望 |
|---|---|
| 三个 child 只完成一个 | 父可执行不依赖其他 child 的步骤 |
| 当前步骤依赖两个 child | `all` 满足后才继续 |
| 拿到两个评审结果就够 | `quorum(2)` 满足 |
| 任意一个结果先到 | `any` 满足 |
| child 失败 | 产生 failed 消息，wait 满足，父可重试或降级 |
| child 取消 | 产生 canceled 消息，父不阻塞 |
| child 超时 | 产生 timed_out 消息，不无限等待 |
| child 崩溃 | recovery 产生终态消息 |
| child 需要决策 | attention 消息到达，父决定继续等待、降级或取消，之后仍有终态消息 |
| 邮箱不可用 | child 正常退出，outbox 重试 |
| 重复终态 | 只产生一条 message_id |
| 消息重复投递 | 父上下文按 message_id 去重 |
| 消息乱序 | 不同 child 可交错，同 child 保持顺序 |
| 父 actor 空闲 | 终态消息只唤醒一次 |
| 父 actor 忙碌 | 消息进入未读队列，不抢占模型流 |
| 父 actor 重启 | 从 durable 游标继续读取 |
| 旧 turn 消息迟到 | 不污染新 turn |
| detached 收尾 | 父可完成，消息留给后续 turn |
| required 收尾缺结果 | 不能 finalized |
| 父取消 | 请求取消 child，父 turn 直接 canceled |
| 模型可见面 | 不包含 lease、epoch、attempt、obligation、batch 内部字段 |
| 依赖方向 | 新包不反向依赖上层 |
| 文件 SQLite 崩溃窗口 | outbox 可重放，不重复消息 |

## 13. 可观测性

### 13.1 指标

```text
agent_mailbox_append_total
agent_mailbox_duplicate_total
agent_mailbox_lag_ms
agent_mailbox_pending_total
agent_wait_total
agent_wait_duration_ms
agent_wait_timeout_total
agent_step_ready_total
agent_parent_waiting_total
agent_parent_resume_total
agent_attention_total
agent_child_terminal_without_report_total
agent_model_visible_internal_field_total
```

### 13.2 告警

- `child_terminal_without_report_total > 0` 持续 5 分钟。
- `mailbox_lag_ms` 超过阈值。
- `parent_waiting` 无 deadline 且超过阈值。
- `model_visible_internal_field_total > 0`，这是契约违规。
- `attention` 长时间未处理。

## 14. 风险与回退

| 风险 | 缓解 |
|---|---|
| 切换边界撕裂 | 单路径 gate，旧 turn 先收敛，禁止两个消费者同时推进 |
| 消息丢失 | terminal outbox，relay 重试，崩溃恢复测试 |
| 消息重复 | message_id 幂等，父上下文去重 |
| 旧 turn 污染 | origin_turn_id，游标，准入校验 |
| prompt 膨胀 | 摘要有界，结果引用，预算控制 |
| 子任务永不报告 | 执行超时和 lease recovery 产生终态消息 |
| UI 与模型再次耦合 | 三视图分离，契约测试 |
| 迁移中断 | 只增表，默认关闭，按 gate 回退 |
| 现场历史被误接管 | 新路径只处理新 task，旧记录只读 |

回退顺序

1. 将 `coordinationMode` 切回 `legacy`。
2. 停止 relay，保留 outbox 和邮箱数据。
3. 新 turn 恢复旧路径，已有 mailbox turn 先按显式 attention 或兼容读取收敛。
4. 不删除表，不清理历史。
5. 修复后重新执行一次单路径切换，不恢复双写。

## 15. PR 拆分

1. `agentmailbox` 类型、内存 store、SQLite store、游标测试。
2. `agentcoord` WaitCondition、StepGate、TurnGate、ParentCoordinator。
3. child 执行账本 outbox 和迁移。
4. outbox relay 和幂等发布测试。
5. `agent_wait` 新契约和旧结果只读兼容层。
6. supervision 邮箱唤醒和旧 turn 隔离。
7. 父 actor 消费游标和 prompt 注入。
8. StepGate 非阻塞执行和 TurnGate 收尾。
9. 模型可见面快照测试和字段删除。
10. UI 聚合投影和完成摘要收敛。
11. 两宿主文件 SQLite 回归、崩溃恢复和负载测试。
12. 文档、默认开关和清理。

## 16. 完成定义

- 父 agent 只通过邮箱读取 child 状态和结果。
- 子 agent 失败、取消、超时和崩溃都有终态消息。
- needs_attention 有独立的 attention 消息，解决后仍有终态消息。
- 父有独立工作时不会因为 child 存在而整体停滞。
- 当前步骤只等待自己的依赖，不等待所有 child。
- Turn 收尾仍然严格，required 未消费不能 finalized。
- 模型可见面没有内部协调字段。
- 没有无限 parked。所有等待都有 deadline、watchdog 或 attention。
- outbox 崩溃窗口可重放，不重复消息。
- 新旧路径可切换，默认关闭，现场历史不被自动改写。

## 17. 实施进度

### 17.1 2026-12-13 已完成

Phase 0 已完成代码骨架和测试。

- `backend/internal/agentmailbox`
  - `Message`、`Kind`、`Status` 和稳定 message id
  - `Store` 端口和消费者游标
  - 内存 store
  - 文件 SQLite store
  - 幂等写入、冲突检测、游标单调推进
- `backend/internal/agentcoord`
  - `WaitCondition` 的 any、all、quorum、deadline 语义
  - `Gate.Ready` StepGate
  - `Gate.Decide` 和纯函数 `DecideTurn` TurnGate
  - `ParentCoordinator` 只读邮箱，输出未读消息、StepGate 和 TurnGate
  - 文件 SQLite mailbox 集成测试

Phase 1 已完成通用基础。

- `agentmailbox.Outbox` 端口
- 内存 outbox
- `Relay.RunOnce` 幂等发布、失败退避、重复 append 不重复消息
- `agentmailbox.PendingMessage.ExternalID`，让执行账本 outbox key 和邮箱 message id 解耦
- `backend/internal/agentmailboxadapter`
  - `TaskReport` 把 `subagentbatch` 终态任务和结果 capsule 转成邮箱消息
  - 成功、失败、失败带结果、取消、跳过、超时映射
  - 真实文件 SQLite 执行账本到邮箱的集成测试
  - `ChildReportOutboxBridge` 把执行账本 outbox 接到通用 relay

2026-12-13 方向校正。宿主的并行 relay 接线已移除。outbox 和 relay 只在单路径切换时启动，不在 legacy 运行时并行运行。`coordinationMode=mailbox` 时旧父 turn settlement 必须同时停用，不能只打开新消费者。

`subagentbatch` 执行事务 outbox 已完成。

- migration v20 新增 `subagent_child_report_outbox`。
- `StoreConfig.EnableChildReportOutbox` 默认关闭，只在 `coordinationMode=mailbox` 的单路径切换中使用。
- `UpdateTask`、`UpdateTasks`、`RecordTaskResult` 在终态写入同一事务里插入 outbox。
- `RecoverySnapshot` 的 batch timeout 路径同样写入 outbox。
- outbox 保存不可变 `ChildReportSnapshot`，包含结果 capsule、任务版本和父会话身份。
- `ListPendingChildReports`、`MarkChildReportPublished`、`DeferChildReport` 支持重试。
- 真实文件 SQLite 测试覆盖成功、取消、批量终态、失败退避、feature gate 关闭和 recovery timeout。

### 17.2 验证

```bash
go test -mod=readonly -p 1 -vet=off -count=1 ./internal/agentmailbox ./internal/agentcoord ./internal/agentmailboxadapter ./internal/subagentbatch
go test -mod=readonly -p 1 -vet=off ./internal/architecture -run '^TestArchitectureInvariants$' -count=1 -v -args -arch-strict
```

两组均通过。架构门禁报告 9 条规则全部通过。

### 17.3 2026-12-14 Team 级邮箱接入

Team 只发布 Team 级状态和结果消息，内部 task graph、lease 和节点状态不进入父模型上下文。

- `agentmailboxadapter.TeamReport` 把 Team 终态映射成不可变邮箱消息。
  - `done` → `completed`；`failed` → `failed`；`partially_completed` → `failed` + `partial=true`；`canceled` → `canceled`
  - `task_id = team:<run_id>`（无 Run 时退回 `team:<team_id>`），与 batch task id 分属不同命名空间
  - message id 由 status、Run version 和 summary source 决定，重复 reconcile 不会重复写入
- `team.TerminalTeamServices.OnTerminal` 在终态和摘要落库后回调，回调在 summary 锁之外执行；已经终态的 Team 再次 reconcile 也会回调，宿主按稳定 message id 去重，从而可以补投失败的报告。
- `team.TeamRunTerminalRef` / `ReadTeamRunTerminalRef` 提供 run id、来源 session、goal 和 version；没有 product Run 的历史 Team 退回 Team 记录的 lead session。
- CLI 与 API 宿主都把该回调接到父邮箱；`Orchestrator.TerminalReporter` 覆盖 orchestrator 路径。
- `team_run_start` 成功后把 `team:<run_id>` 注册为该 turn 的 required task，TurnGate 在 Team 终态报告被消费前不放行。注册失败不影响已经启动的 Run，只在工具结果里报告。

验收证据（本机实测）：

```bash
go test -count=1 ./internal/team ./internal/agentmailboxadapter ./internal/agentcoord ./internal/agentmailbox
go test -count=1 ./internal/toolbroker
go test ./cmd/aicli/commands/ -run '(Mailbox|Team|TurnGate|Required)' -count=1
```

CLI 集成用例 `TestReportTerminalTeamMailboxFeedsParentMailboxAndTurnGate` 覆盖：Team 终态前 required task 保持 pending、终态后写入一条 `team:<id>` 终态消息、未消费时 TurnGate 不放行、ack 后放行、再次 reconcile 不重复写入。

### 17.4 尚未实施

- relay 在 CLI/API 宿主的后台生命周期和关闭顺序。
- mailbox SQLite 路径、outbox feature gate 和宿主配置接线。
- 父 actor 的邮箱消费游标和模型上下文注入。
- `agent_wait` 新返回契约与旧 `AgentWaitResult` 兼容层。
- StepGate 非阻塞执行切换。
- 模型可见字段删除和契约快照测试。
- UI 聚合投影。
- 新表的正式迁移版本和现场数据库迁移验证。
- background job 的 execution-side outbox（当前仍在事件回调里直接 append）。
- 大结果 result capsule 和 `read_result`。
- mailbox 被动唤醒、retention 和背压。

下一步从 background job 的执行侧 outbox 开始，复用 `subagentbatch` 已落地的事务内写入 + relay 重试模式。

### 2026-12-14 结果读取单路径

父模型保留 `subagent_inspect_task` 作为唯一结果读取工具。它只覆盖 batch
task capsule 和 mailbox v2 的 terminal report，不再读取 AgentControl
completion mailbox。

旧生命周期/摘要工具已从模型面移除：

- `subagent_status`
- `subagent_ack_lifecycle`
- `subagent_control`
- `supervision_snapshot`
- `supervision_descendants`
- `read_agent_result`

CLI/API 两个宿主只注入 `AgentResultReader`（单方法
`ReadAgentResult`），不再把 `LocalControlService` 或 supervision digest
控制器接到 tool broker。

`subagent_wait` 的消费回执已从 CLI/API controller 移出，改由 ReActLoop
在持久化父历史后提交（`commitPendingMailboxAcks`）；工具返回本身不再推进游标。
被动唤醒已由 `SessionActor.watchWaitingMailbox` 实现（同一 turn、限次、
10 分钟窗口）。仍待补齐：mailbox retention/backpressure 和 required
background job 的执行侧 outbox。
