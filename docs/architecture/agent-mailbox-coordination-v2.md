# Agent 邮箱协作架构 v2

> 当前实现见 [Mailbox 运行时架构](./agent-mailbox-runtime.md)，涵盖指令投递、报告消费、父轮次收尾、故障恢复和宿主存储位置。

> 状态：设计草案，2026-12-13；2026-12-20 修订主子 agent 边界。范围：父 agent、普通 child、batch、后台 job、Team 结果回传。本文定义模型可见契约和组件边界，不代表全部实现或验收已完成。Team 内部调度器与子 agent 权限模型不在本次重写范围。

关联文档

- [Agent 协调契约](./agent-coordination-contract.md)
- [多 Agent 协调实施记录](../plan/multi-agent-coordination-implementation-20261212.md)
- [邮箱协作实施方案](../plan/agent-mailbox-coordination-implementation-20261213.md)

## 1. 结论

**主 agent 可以通过工具查询子 agent 状态，可以发送消息和控制请求，但不能直接修改子 agent 状态或接管其生命周期。**

- 查询是只读观察，不隐式关闭、恢复、对账改写或创建执行者。
- 发消息只登记投递事实。关闭、中断、恢复、审批和回答等请求由收件侧运行时校验并执行，投递成功不表示操作已生效。
- 子 agent 的运行状态和真实执行结果由收件侧运行时负责。父侧不再维护一套镜像生命周期状态机。
- 当前派发集合的 required 结果全部交付并消费后，父 turn 可以结束；不要求逐个查询或关闭 child。允许按需查询，不把查询当作完成凭据。

邮箱消息同时携带两样东西。

- 子任务状态，running、completed、failed、canceled、timed_out、needs_attention。
- 子任务结果，完整正文、摘要或结果引用。

邮箱是任务报告和完成消费的权威通道，不是唯一允许的观察入口。状态和事件查询工具可以返回有界只读投影；投递工具可以返回 accepted / queued 回执。lease、epoch、内部版本、恢复次数和 parked 分段不作为模型需要维护的状态。

执行等待和 turn 收尾必须拆开。

- 步骤执行只等待当前步骤真正依赖的输入。可以是任意一个、指定几个或 quorum。
- Turn 收尾才要求全部 required 结果被交付并消费。
- 子任务失败、超时、取消都必须产生终态消息，不能变成无限等待。
- 主 agent 有独立工作可做时继续执行，不能因为存在子 agent 就整体挂起。

## 2. 当前失控点

### 2.1 模型可见面和内部账本混在一起

`AgentWaitResult` 同时暴露结果、obligation 列表、terminal count、wait budget、children settled 和 next action。这个结构适合调试，不适合作为父模型契约。

父模型会因此学习 lease、分段、预算和内部调度词汇。每补一个恢复边界，就会再增加一个模型可见字段。

### 2.2 Turn 级 park 被当成步骤级等待

只要存在 required child，父 turn 就可能整体进入 parked。即使父 agent 还能做独立工作，也会停住。

这相当于项目负责人只要有一个成员还在写代码，就不能做需求澄清、接口设计或另一条任务线。

### 2.3 同一事实有多个写入和推断点

child 终态、batch 终态、mailbox 消息、supervision obligation、runtime state、UI 完成态分别表达部分相同事实。一次恢复修复往往需要同时改五处。

### 2.4 失败和超时没有统一的业务出口

失败、取消、超时、进程崩溃和权限问题可能分别走不同路径。父 agent 有时看到 failed，有时只看到“还没完成”，有时只看到 parked。

### 2.5 旧兼容字段继续长出新分支

旧字段可以只读兼容，但不能继续进入新协议。否则每轮兼容都会把内部状态再次泄漏给模型。

## 3. 设计原则

1. 父侧可查询、可发消息，不直接写 child 状态。报告消费走邮箱，查询不夹带生命周期写入，回执不冒充执行结果。
2. 消息是事件，不是状态快照。消息写入后不可变。
3. 终态消息必须同时携带状态和结果。不能只报“完成”，不给结果。
4. 失败也是结果。completed、failed、canceled、timed_out 是终态。needs_attention 是可决策消息，不是成功，也不自动结束等待。
5. 等待是条件，不是全局屏障。支持 any、all、quorum 和 deadline。
6. 步骤就绪和 turn 收尾分离。前者可以部分满足，后者必须严格。
7. 主 agent 默认不因 child 存在而 park。只有没有可执行工作或被显式依赖阻塞时才等待。
8. 没有无限等待。每个 wait 都有 deadline、watchdog 或明确的人工决策出口。
9. 控制面隐藏。lease、epoch、内部 version、attempt 只存在于内部；模型可见投递回执只表达受理事实。
10. 低耦合。领域层不依赖具体 SQLite 表、CLI 或 Web UI。
11. UI 只做投影。UI 不授权、不推进、不消费。
12. 旧数据只读解释。新写入只走新协议。

## 4. 领域模型

### 4.1 参与者与事实

| 概念 | 含义 | 权威来源 |
|---|---|---|
| ParentSession | 父会话 | session store |
| ParentTurn | 一次逻辑用户请求 | runtime state |
| ParentTurn task set | 当前 turn 派发的 task id 和 required 策略 | parent runtime state |
| ChildReport | 子任务回传的不可变消息 | mailbox |
| WaitCondition | 当前步骤等待的任务集合和模式 | parent runtime |
| StepGate | 当前步骤是否可执行 | coordination service |
| TurnGate | 当前 turn 是否可收尾 | coordination service |
| AttentionCase | 需要人决策的异常 | mailbox 和 runtime state |
| Projection | UI 或 observe 的只读视图 | projection service |

模型可以看到 ChildReport、工具返回的状态/事件只读投影和投递回执。其他概念保留在内部；模型不负责推进子 agent 状态机。

> 2026-12-14 implementation note: the model-facing result surface is
> `subagent_inspect_task` only. It reads batch task capsules and mailbox-v2
> terminal reports. The lifecycle/control surface is
> `subagent_spawn/list/send/followup/input/approve/answer/wait/events/close/
> resume/apply_worktree/discard_worktree`; `subagent_answer` resolves a
> `input_required` attention message, while `subagent_approve` resolves
> `approval_required`. `subagent_status`, `subagent_ack_lifecycle`,
> `subagent_control`, `supervision_snapshot`, `supervision_descendants` and
> `read_agent_result` are retired: the digest/notification lifecycle is not a
> model-visible path. Terminal results must still enter the parent context
> through `subagent_wait` (or the next-turn mailbox preflight) before TurnGate
> can finalize. The legacy AgentControl completion mailbox is never a
> child-result source.

### 4.2 状态收敛

父 turn 只保留四个业务状态。

```text
active      有可执行工作，或正在模型运行
waiting     没有可执行工作，等待邮箱消息或 deadline
attention   需要人或上层策略决策
terminal    finalized、canceled、failed、failed_integrity 的统一外部投影
```

`terminal` 的内部细分可以保留，父模型可以查询其只读投影，但不参与或直接推进子 agent 状态机。

子任务只保留七个状态。

```text
queued
running
completed
failed
canceled
timed_out
needs_attention
```

`needs_attention` 是子任务无法继续自动执行，需要父 agent 或用户决策。它不是成功，也不是普通失败。它可以被后续决策转换为 completed、failed 或 canceled。

等待条件只保留四个状态。

```text
open
satisfied
timed_out
abandoned
```

消息本身不可变，不设“已读状态”。未读由消费者游标表达。

### 4.3 控制面与数据面

| 平面 | 内容 | 可见对象 |
|---|---|---|
| 数据面 | 状态、摘要、结果正文、失败原因 | 父模型、UI、调试 |
| 控制面 | lease、epoch、内部 version、attempt、park 分段、wake 预算 | 调度器、恢复器、存储层 |

数据面必须稳定、窄、可版本化。控制面可以继续演进，但不能改变模型契约。

## 5. 邮箱模型

### 5.1 消息类型

只允许三类消息。

- Progress。低频、可合并、可丢弃旧值，只用于让父 agent 知道任务仍在推进。
- Attention。需要父 agent 或用户决策，尚未进入终态。
- Terminal。必须 durable，必须去重，必须携带结果或失败原因。

Progress 不满足 wait。Attention 触发决策，是否满足 wait 由父策略决定。Terminal 满足 wait。

### 5.2 消息字段

```text
message_id
parent_session_id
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
seq
```

字段约束

- `message_id` 是生产者的稳定幂等键。Direct terminal 使用父 turn、child/task 和内部执行代次确定唯一结果槽位，不能因候选状态或结果正文不同而另开槽位。内部执行代次不进入父模型需要维护的状态。
- `task_id` 是父 agent 派发时看到的唯一任务标识。父 agent 不需要 batch id。
- `kind` 只使用 progress、attention、terminal。
- `kind=terminal` 时 `status` 只能是 completed、failed、canceled、timed_out。`kind=attention` 时 `status` 只能是 needs_attention。
- `status` 只使用六个消息状态。`queued` 属于子任务执行盘，不进入邮箱消息。
- `summary` 有界，默认不超过 2 KiB。
- `result_body` 在预算内直接携带。超出预算时只带 `result_ref`。
- `partial=true` 表示有部分产出但不是最终完整结果。
- `error_class` 使用稳定分类，例如 `timeout`、`permission`、`provider_error`、`tool_error`、`canceled`、`integrity`。
- `retryable` 只表示父 agent 是否可以重试，不表示内部恢复预算。

### 5.3 顺序、去重与确认

- 邮箱按父 session 分区，`seq` 单调递增。
- 同一个 child 的消息保持生产顺序。不同 child 可以交错。
- 生产者使用 `message_id` 幂等写入。重复写入返回已有 `seq`。
- 消费者按 session 维护 durable 游标。
- 消息只有在进入父模型上下文或父历史后，游标才推进。
- 崩溃可能导致至少一次重投。父上下文按 `message_id` 去重，不承诺端到端 exactly-once。
- 旧 turn 的消息不会静默丢弃。父 turn 收尾策略决定它是 required、detached 还是 attention。

Direct child 可以跨多个 turn 接受任务；执行结束不等于 child 会话关闭。父侧只为会产生执行的派发登记 required，普通 send、close、resume、approve、answer 不创建新执行；已 materialize 的 batch worker 继续由 batch 账本和 outbox 负责，不重复登记 direct required。

收件侧接受派发后，将本次 origin turn 和内部 generation 回显到真实终态事件。实时投影和恢复均优先使用事件身份，不能用 child 的最新状态快照替旧事件归属；旧结果不能满足新代次。Legacy 事件只有在执行归属唯一且一致时才能兼容，歧义时保留缺口而不猜“最新执行”。每轮有界产出随终态保存，历史回放不能借用后续轮次的 assistant 输出。

宿主的完成订阅跨轮保留，在宿主启动/恢复时接线，在替换或宿主退出时释放；只读查询不负责补接线或对账。恢复扫描有界尾部中的真实 terminal，`final=false` 或较新的 runtime state 都不能吞掉已发生的旧轮结果。显示镜像仅用于展示，不能阻止修复缺失的 mailbox 结果。此处不承诺任意长度历史的全量修复，也不承诺任务 admission 与消费标记跨存储 exactly-once。

### 5.4 Progress 合并

Progress 只保留每个 task 的最新一条。合并键为 `parent_session_id + task_id + kind=progress`。

Progress 不进入长期历史，不作为消费凭据，不触发 turn 收尾判断。

### 5.5 大结果

大结果不直接塞入邮箱正文。

- `summary` 始终有界。
- `result_ref` 指向完整结果 capsule。
- 父 agent 需要全文时调用 `read_result`，或由宿主在预算内自动附带。
- 结果读取必须校验 parent session、task id、child 身份和结果版本。
- 单个结果和整组消息都有预算上限。超出预算时返回明确截断标记，不签发消费完成。

### 5.6 保留与背压

- Terminal 消息保留到父 session 消费并超过保留窗口。
- Progress 消息只保留最新值。
- 邮箱满时优先拒绝 Progress，Terminal 必须写入。
- Terminal 写入失败进入 outbox 重试，不阻塞 child 进程退出。
- 父 session 被删除时，邮箱按保留策略清理，不能反向阻塞删除。

## 6. 等待与就绪

### 6.1 WaitCondition

```text
WaitCondition
  task_ids      []string
  mode          any | all | quorum
  quorum        int
  deadline      time.Time
  scope         step | turn
```

语义

- `any`，任意一个指定任务进入终态即可满足。
- `all`，指定任务全部进入终态。
- `quorum(n)`，至少 n 个指定任务进入终态。
- `deadline`，到期仍未满足时产生 `timed_out` 等待结果，不是静默继续 parked。
- `scope=step` 只影响当前步骤。
- `scope=turn` 只用于最终收尾门禁。

失败、取消、超时都属于终态。它们可以满足 wait，是否继续由父 agent 的策略决定。Attention 不是终态，它会产生一个待决策项，父 agent 可以选择等待解决、降级或取消。

### 6.2 步骤就绪与 Turn 收尾

步骤就绪只回答一个问题。

```text
当前要执行的动作，输入是否齐了
```

Turn 收尾回答另一个问题。

```text
这次逻辑 turn 的 required 结果是否都已交付并消费
```

两个问题使用不同接口。

```text
StepGate.Ready(parent, step)
TurnGate.Decide(parent, turn)
```

步骤可以因为部分结果到齐而继续。Turn 不能因为部分结果到齐而完成。

### 6.3 非阻塞规则

主 agent 的默认执行策略如下。

1. 派发 child 不阻塞父 run。
2. 父 agent 继续执行不依赖 child 的步骤。
3. 只有当前步骤的 WaitCondition 未满足且没有其他可执行工作时，父 run 才进入 waiting。
4. 任一终态消息到达后，重新计算 StepGate。
5. StepGate 满足就唤醒父 run，不要求其他无关 child 完成。
6. Waiting 超过 deadline 或无法继续自动收敛时，进入 attention，不无限停在 waiting。
7. Turn 收尾仍执行 TurnGate。required 未消费时不能 finalized。

这条规则保证两件事。主流程不会因为 child 卡住，完成语义也不会被放松。

### 6.4 超时与看门狗

每一层都有独立的超时。

| 层 | 超时后行为 |
|---|---|
| child execution | 产生 `timed_out` 终态消息 |
| child crash or lease expiry | recovery 写入 `failed` 或 `timed_out` 消息 |
| mailbox delivery | outbox 重试，达到上限后进入 attention |
| step wait | 返回 `timed_out` 等待结果，由父 agent 决定 |
| turn wait | 进入 attention，要求放弃、重试或人工处理 |

任何一层都不能用“继续保持 parked”代替终态。

## 7. 主 Agent 执行循环

### 7.1 循环

```text
active
  drain unread mailbox messages
  build model context from messages
  decide next action
  if dispatch
      record required task ids in the parent turn
      continue
  if independent work
      execute
      continue
  if current step needs inputs
      wait(step condition, deadline)
      if satisfied
          continue
      if timed_out
          attention or fallback policy
  if no work and no wait
      finalize or wait for user
```

### 7.2 主动等待和被动唤醒

主动等待来自父 agent 的 `agent_wait` 工具调用。等待条件由父 agent 指定。

被动唤醒来自邮箱终态消息。父 actor 空闲时，消息到达触发一次 resume。按 `turn_id + mailbox seq` 去重，同一逻辑轮次最多自动恢复 32 次。达到上限或游标不再前进时会进入待处理状态，用户可以发送新提示读取剩余报告。等待没有全局截止时间，恢复执行沿用模型循环自身的限制。父 actor 正在运行时，消息进入未读队列，在下一个安全工具边界注入，不抢占当前模型流。

父循环在当前工具组结束、下一次模型请求发出前读取未读消息。被动投递把一页报告合并为独立的 `user` 消息，使用 `child_mailbox` 提醒和 `mailbox_seq` 标识。父循环先校验持久化历史，再发送模型请求，模型成功响应后才推进消费游标。显式 `subagent_wait` 通过工具结果投递，历史提交成功后确认消费。`peek=true` 只查询。只要仍有必需任务未完成或未消费，父轮就不能完成。

两条路径共用同一个邮箱、同一个 StepGate 和同一个 TurnGate。不能各写一套。

### 7.3 消息进入模型上下文的时机

只允许三个时机。被动恢复使用共享 `ParentCoordinator.UnreadPrompt` 读取未读页，模型成功响应后才推进父 mailbox cursor。

- 父 run 启动前，读取未读消息。
- 工具调用返回后的安全边界。
- 父 actor 空闲且邮箱触发 resume 时。

禁止在模型流式生成中途插入新消息。禁止 UI 事件直接写入模型上下文。禁止通过唤醒次数、事件计数或 UI 状态替代真实消息。

### 7.4 Prompt 结构

自动注入父模型的子任务上下文包含三块。按需调用只读状态/事件查询工具仍然允许，其结果不会代替终态报告消费。

```text
Unread child reports
  task id, display name, status, summary, result ref or body

Current wait condition
  any | all | quorum, task ids, deadline

Attention cases
  reason, allowed decisions
```

自动注入不附带 lease、epoch、attempt、obligation policy、wake reason 或 recovery counter。工具可以返回寻址所需的 batch id、有界任务状态及 accepted / queued 投递回执，但不要求父模型据此管理 child 生命周期。

### 7.5 端到端例子

父 agent 派发三个任务。

```text
A 实现接口
B 补测试
C 更新文档
```

执行过程

1. A 完成，邮箱写入 completed 消息。父 agent 执行依赖 A 的集成步骤。
2. B 失败，邮箱写入 failed 消息。父 agent 决定重试 B，或先用 A 的结果继续。
3. C 完成，邮箱写入 completed 消息。父 agent 执行依赖 A 和 C 的验证步骤。
4. 父 agent 没有独立工作时，才调用 wait 等待 B 或进入 attention。
5. B 重试成功，最后一条终态消息到达。
6. TurnGate 检查 required 结果都已消费，父 turn 才能 finalized。

整个过程中，A 完成不需要等待 B 和 C。B 失败也不会让父流程停住。只有当前步骤缺少依赖时，父 agent 才等待。

## 8. 组件与依赖方向

### 8.1 组件图

```text
                +----------------------+
                |      chat actor      |
                |  parent turn loop    |
                +----------+-----------+
                           |
          +----------------+----------------+
          |                                 |
+---------v---------+             +---------v---------+
|  agentcoord       |             |  agentmailbox     |
|  step + turn gate |             |  message + cursor |
+---------+---------+             +---------+---------+
          |                                 ^
          |                                 |
+---------v---------+             +---------+---------+
|  toolbroker wait  |             |  report adapters  |
+-------------------+             |  batch/job/team   |
                                  +---------+---------+
                                            ^
                                            |
                                  +---------+---------+
                                  |  outbox relay     |
                                  +---------+---------+
                                            ^
                                            |
                                  +---------+---------+
                                  | child execution   |
                                  +-------------------+
```

### 8.2 包边界

建议新增两个低层包。

- `backend/internal/agentmailbox`
  - 消息类型
  - 存储端口
  - 消费者游标
  - 幂等写入
  - 读模型
- `backend/internal/agentcoord`
  - WaitCondition
  - StepGate
  - TurnGate
  - 超时和 attention 决策

现有包只做适配。

- `backend/internal/subagentbatch` 负责执行账本和 outbox 写入，不再定义父模型契约。
- `backend/internal/supervision` 负责 wake admission，不再 build 完整 obligation prompt。
- `backend/internal/toolbroker` 负责 `agent_wait` 工具适配，不再返回完整账本。
- `backend/internal/chat` 负责父 turn 生命周期和消息注入，不解析 batch 内部状态。
- `backend/internal/agentcontrol` 可提供现有 durable mailbox 存储适配，不把 registry 类型泄漏给上层。
- CLI 和 API 只做装配。

依赖方向必须单向。

```text
chat / toolbroker / supervision
              |
              v
         agentcoord
              |
              v
        agentmailbox
              ^
              |
   subagentbatch / job / team adapters
```

`agentmailbox` 不导入 chat、supervision、toolbroker 或 subagentbatch。
`agentcoord` 不导入具体存储。
`subagentbatch` 通过 outbox 和窄 writer 接口发布消息。

### 8.3 核心接口

```go
package agentmailbox

type Kind string
type Status string

const (
    KindProgress Kind = "progress"
    KindAttention Kind = "attention"
    KindTerminal Kind = "terminal"
)

const (
    StatusRunning       Status = "running"
    StatusCompleted     Status = "completed"
    StatusFailed        Status = "failed"
    StatusCanceled      Status = "canceled"
    StatusTimedOut      Status = "timed_out"
    StatusNeedsAttention Status = "needs_attention"
)

type Message struct {
    MessageID       string
    ParentSessionID string
    OriginTurnID    string
    TaskID          string
    ChildID         string
    DisplayName     string
    Kind            Kind
    Status          Status
    Summary         string
    ResultRef       string
    ResultBody      string
    Partial         bool
    ErrorClass      string
    Retryable       bool
    CreatedAt       time.Time
    Seq             int64
}

type Store interface {
    Append(ctx context.Context, msg Message) (Message, bool, error)
    ReadAfter(ctx context.Context, parentSessionID, consumer string, afterSeq int64, limit int) ([]Message, error)
    Ack(ctx context.Context, parentSessionID, consumer string, seq int64) error
    LastSeq(ctx context.Context, parentSessionID, consumer string) (int64, error)
}
```

```go
package agentcoord

type WaitMode string

const (
    WaitAny    WaitMode = "any"
    WaitAll    WaitMode = "all"
    WaitQuorum WaitMode = "quorum"
)

type WaitCondition struct {
    TaskIDs  []string
    Mode     WaitMode
    Quorum   int
    Deadline time.Time
}

type WaitResult struct {
    Satisfied bool
    TimedOut  bool
    Messages  []agentmailbox.Message
    Pending   []string
    Reason    string
}

type StepGate interface {
    Ready(ctx context.Context, parentSessionID string, condition WaitCondition) (WaitResult, error)
}

type TurnGate interface {
    Decide(ctx context.Context, parentSessionID, turnID string) (Decision, error)
}
```

### 8.4 Outbox

child 终态和邮箱写入不能依赖跨库事务。

每个执行器在自己的写事务里同时写入任务终态和 outbox 行。独立的 relay 读取 outbox 并调用邮箱 writer。

并行读任务按完成顺序逐个提交，慢任务不会阻止其他任务的报告入箱。写任务携带补丁时，调度器在验证信息确定后随批次结算提交。每次写入都受执行所有权和任务版本约束。批次结算复用已提交的终态，补交早期写入失败的结果，并按原任务顺序汇总。父会话可能分多次读取同一批次的报告。

```text
execution store transaction
  update task/batch terminal
  insert child_report_outbox

relay
  read pending outbox
  mailbox.Append(message_id)
  mark outbox published

crash between append and mark
  relay retries
  mailbox dedups by message_id
```

这样 child 退出不会因为邮箱不可用而失败。邮箱恢复后消息仍会到达。

### 8.5 异构执行器适配

父 agent 只认识 `task_id`。执行器类型属于内部实现。

| 执行器 | 父可见单位 | 适配方式 |
|---|---|---|
| 轻量 child | 每个 child 一条终态消息 | child lifecycle adapter |
| batch | 每个 task 一条终态消息，可选 batch 摘要 | task outbox adapter |
| 后台 job | 每个 `required` job 一条终态消息 | job result adapter |
| Team | Team 级别一条状态/结果消息 | team result adapter |

Batch 和 Team 的内部 task graph、lease、节点状态不进入父模型上下文。父 agent 不需要知道一个任务是通过 child、batch 还是 Team 完成的。

支持 Mailbox 恢复的父轮中，非交互 `job_start` 默认使用 `required`。服务和长期监控应显式使用 `detached`。交互作业及无可恢复父轮的调用默认使用 `detached`。`detached` 和 `explicit_followup` 均不阻止父轮结束，也不发送自动完成通知，可用 `job_output` 查询。普通 `shell` 仅在前台等待超时且进程仍未结束时，将原作业绑定到可恢复父轮。快速完成的命令直接返回工具结果。后台 Job 的终态报告只携带原输出尾部，超过窗口时标 `Partial`；完整内容通过原 `job_id` 的 `job_output` 按连续字节偏移分页读取，不重跑命令。

若同一轮的 `job_output` 已完整覆盖终态报告（读到 `next_offset >= total_output_bytes` 且尾部与报告匹配），且工具结果同时存在于持久化历史和模型请求中，自动注入时省略重复正文。部分读取、运行中状态和已被压缩掉的工具结果仍保留终态报告。整页按原序列提交，模型请求成功后才推进游标。等待者注册本身不构成消费凭证。

## 9. 失败、取消与超时

| 事件 | 子任务状态 | 邮箱消息 | 父流程 |
|---|---|---|---|
| 正常完成 | completed | 结果正文或引用 | wait 满足，父决定下一步 |
| 业务失败 | failed | error class、可重试性、部分结果 | wait 满足，父决定重试或降级 |
| 用户取消 | canceled | 取消原因、已产生结果 | wait 满足，父继续收尾 |
| 执行超时 | timed_out | 超时分类、部分结果 | wait 满足，父决定重试或放弃 |
| 进程崩溃 | failed 或 timed_out | recovery 写入终态 | 不能无限等待 |
| 需要权限或输入 | needs_attention | 决策类型、可选项，不等于终态 | 父或用户决策，之后仍有 completed/failed/canceled 终态消息 |
| 邮箱不可用 | 任务状态不变 | outbox 重试 | child 不被阻塞，父可能稍后收到 |
| 父 turn 取消 | 请求取消 child | child 终态消息仍写入 | 父 turn 直接 canceled，不等待 child 退出 |

## 10. 完成语义

### 10.1 TurnGate

TurnGate 只检查当前父 turn 派发集合的 required 结果。同一 child 被再次派发时，报告须匹配本次 origin turn 和执行代次，不能用上一轮终态满足本轮任务。

- 所有 required task 都已产生终态消息。
- 结果正文或结果引用已被父上下文消费。
- 父历史提交成功。
- 没有未决 attention case。
- 没有未完成的 required wait。

任何一项缺失都不能 finalized。只读查询观察到 completed、closed 或 actor 缺失均不能替代报告交付和消费；required 报告已全部消费后，也不要求再逐个查询或关闭 child。

### 10.2 Finalization policy

| 策略 | 行为 |
|---|---|
| required | 必须等 required 结果消费后才能收尾 |
| detached | 父 turn 可以先收尾，child 消息留给后续 turn 或后台通知 |
| explicit_followup | 父 turn 可以收尾，但必须明确后续入口 |

策略由父 agent 派发时声明，或由宿主配置决定。父模型不需要看到内部 policy 字段。

### 10.3 不能无限 parked

父 turn 进入 waiting 时必须满足至少一个条件。

- 有 deadline。
- 有明确的 attention 决策窗口。
- 有独立 watchdog 把无进展转换为 failed 或 attention。

没有 deadline 且没有 watchdog 的 parked 记录不允许创建。

## 11. UI、调试与模型可见面

### 11.1 三种视图

| 视图 | 数据源 | 用途 |
|---|---|---|
| Model view | 未读邮箱消息、工具返回的有界只读状态/事件投影与投递回执 | 父模型决策，不直接修改 child 状态 |
| Human view | 邮箱聚合和任务投影 | 用户观察 |
| Debug view | 完整内部状态 | 运维和故障诊断 |

三个视图不能共用同一个序列化结构。

### 11.2 Model view 禁止字段

以下内部协调字段不应成为父模型 prompt、工具结果或 resume 消息中需要解释或维护的协议。

```text
lease_owner
lease_until
epoch
version
attempt
wake_reason
wake_failures
next_retry_at
parked_at
parked_episode
obligation_policy
sweep_seq
```

这里不禁止工具返回业务状态、寻址用 batch id 或 accepted / queued 回执。查询工具只读取状态和事件，不夹带 reconcile、close、revive、清理或 child 状态回写。`subagent_wait` 的结果消费只推进父侧报告游标，不接管 child 的运行状态。

### 11.3 Human view

UI 可以显示聚合信息。

```text
active_count
completed_count
failed_count
attention_count
pending_count
oldest_pending_age
latest_event
```

UI 不显示 lease、epoch 和 CAS 细节，除非进入 debug 面板。

## 12. 状态减法

| 当前状态或字段 | 新归属 | 处理 |
|---|---|---|
| session status | 保留 | 会话级事实 |
| turn phase running/finalizing/parked/attention/finalized/canceled | 收敛 | 外部 active/waiting/attention/terminal |
| TurnSuspension.status parked/delivering/running/needs_attention/done | 内部 | 不再进入父 prompt |
| obligation ids | 内部 | 只用于 TurnGate |
| obligation policy | 内部 | 只在派发时声明 |
| attempt/wake failures | 内部 | 调度器预算 |
| lease owner/until | 内部 | 并发 fencing |
| epoch/version | 内部 | CAS |
| batch/task rows | 内部执行账本 | 允许工具提供有界只读状态投影，不提供父侧状态写入口 |
| AgentWaitResult obligations/counts | 删除 | 改为 mailbox messages |
| dynamicStatusCompleted 等 UI bool | 派生 | 从 durable phase 和消息派生 |
| 旧 terminal string 兼容 | 只读 | 不再扩展 |

## 13. 非目标

- 不重写 Team 内部 task graph。
- 不取消 durable lease 和 CAS。
- 不承诺跨 SQLite exactly-once。
- 不把模型端副作用变成事务性。
- 不自动修复现场历史 parked 记录。
- 不在第一阶段删除旧存储字段。

## 14. 架构决策

1. 主 agent 可通过工具查询状态和发送消息；child 状态与生命周期仅由其运行时推进，任务报告与完成消费走邮箱。
2. 消息不可变，状态和结果同消息。
3. 步骤等待和 turn 收尾分离。
4. 主流程不因 child 存在而默认阻塞。
5. 失败、取消、超时必须产生终态消息。
6. 控制面字段不进入模型上下文。
7. UI 只投影，不参与协调。
8. 旧兼容只读，不进入新协议。
9. 跨库通过 outbox 和幂等消息收敛。
10. 迁移采用单路径切换。默认使用 legacy，切到 mailbox 后新路径是唯一权威路径，不保留并行消费者。
