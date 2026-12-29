# Mailbox 运行时架构

本文按 2026-12-26 的提交 `e870a22e` 梳理 CLI 本地宿主和 runtime-server。早期方案与迁移背景见 [Agent 邮箱协作架构 v2](./agent-mailbox-coordination-v2.md)。

父会话负责派发任务和消费结果，收件会话的 `SessionActor` 负责执行指令、处理交互和结束运行。父模型准备给出最终答复时，`ParentCoordinator.TurnDecision` 核对当前逻辑轮次要求的任务、匹配的终态报告和父会话的消费游标。三者分别回答“要等谁”“谁已有结果”“哪些结果已交付给父会话”。

## 一次派发如何回到父会话

```mermaid
flowchart TD
    P["父会话 ReActLoop"] --> B["ToolBroker 与 CLI / API 宿主"]
    B -->|"登记本轮任务"| R["required 集合"]
    B -->|"持久化工作或控制指令"| I["收件会话邮箱"]
    I -->|"通知或重扫"| A["子会话 SessionActor"]
    A -->|"执行终态、审批或提问"| D["宿主事件订阅与报告适配器"]
    D --> O["通用 outbox"]
    J["后台 Job / Team Run"] -->|"终态事件或重放"| O
    T["Batch 任务结算"] --> X["Batch outbox"]
    X --> L["Relay"]
    O --> L
    L -->|"幂等追加并分配 seq"| M["父会话报告邮箱"]
    M -->|"subagent_wait 或被动注入"| P
    P -->|"确认已交付的报告"| C["父会话消费游标"]
    R --> G["TurnGate"]
    M --> G
    C --> G
    G -->|"继续、等待、请求处理或收尾"| P
```

图中展示持久化报告链路。父轮次的 required 集合由宿主按需合并，图里的集合对应下文三处存储。CLI 与 API 各自装配依赖，共用 `agentmailbox` 的存储和投递、`agentmailboxadapter` 的报告转换、`agentcoord` 的判定逻辑。

### 三种邮箱各自负责什么

| 边界 | 写入与读取 | 何时算处理完 |
|---|---|---|
| 会话指令 | 发送方投递 `team.MailMessage`。会话事件存储优先走 AgentControl 接口，兼容 `mailbox_received` 事件。全局注册表提供跨来源记录和唤醒通知 | 收件 Actor 分别记录触发轮次的消息和控制信号的处理结果。发送方收到 `accepted / queued` 表示指令已受理 |
| 父会话报告 | 各执行器产生 `agentmailbox.Message`，按 `parent_session_id` 排序。模型通过等待工具或被动注入收到报告 | 以父会话的 `consumer=parent` 游标确认报告消费。TurnGate 另按轮次和任务身份筛选有效结果 |
| Team 成员通信 | `team.MailboxService` 处理成员间发送、广播、未读查询和已读确认 | 成员已读只影响团队内部通信。父会话跟踪整个 Run 的汇总报告 |

入口见 [会话投递](../../backend/internal/chat/mailbox_event.go)、[AgentControl 注册表](../../backend/internal/agentcontrol/global_mailbox_store.go)、[父报告协议](../../backend/internal/agentmailbox/message.go) 和 [Team 成员邮箱](../../backend/internal/team/mailbox.go)。

### 指令的持久化和执行

1. `subagent_spawn` 创建子会话，在有父轮次的 direct 路径上登记任务和执行代次，再投递初始提示。后续带 `trigger_turn` 和正文的 followup、带新提示的 interrupt 通过 `BindAgentMailboxDispatch` 绑定新一代执行。普通消息、审批、回答和关闭沿用原执行关系。
2. 宿主调用 `DeliverMailboxEventFirstDurable`。写入失败时回滚本次登记。写入成功后唤醒失败，已受理的指令仍可由收件侧重扫。指令携带来源轮次与代次，收件 Actor 接受派发时绑定执行上下文。
3. `drainTriggerTurnMailbox` 处理新工作，`consumeMailboxSignal` 处理控制信号。审批和回答由收件 Actor 校验请求标识。带新提示的中断先等原运行退出，再转成 followup。关闭的证据和恢复规则见下文。

入口见 [派发绑定](../../backend/internal/toolbroker/agent_mailbox_dispatch.go)、[CLI 宿主](../../backend/cmd/aicli/commands/chat_actor_registry.go)、[API 宿主](../../backend/internal/api/runtimeapi/session_runtime_support.go)、[工作指令](../../backend/internal/chat/trigger_turn_drain.go) 和 [控制信号](../../backend/internal/chat/actor_instructions.go)。

## 本轮需要哪些结果

CLI 的 `localMailboxRequiredTasks` 和 API 的 `buildAPIParentCoordinator` 按父会话、逻辑轮次查询以下来源，合并并去重任务 ID。direct 和 Team 共用 required 表，Batch 和 Job 各有执行账本。

| 执行来源 | 本轮任务身份 | 终态如何进入父邮箱 |
|---|---|---|
| direct 子会话 | `task_id = child_session_id`。同一父会话、轮次和任务取最新绑定代次 | 宿主将最终事件交给 `DirectChildReport`。SQLite 的 `CommitDirectTerminal` 为每次执行选定唯一终态，并在同一事务中保存待投递快照 |
| Batch | `ListRequiredTaskIDsForTurn` 展开本轮批次中的各个任务 ID | 任务结算时将快照写进批次库的 `subagent_child_report_outbox`，`ChildReportOutboxBridge` 转成逐任务报告 |
| 后台 Job | `RequiredJobIDs` 选取本轮策略为 `required` 的 Job ID | 终态事件经 `BackgroundJobReport` 入通用 outbox。宿主可从作业账本重放。独立运行的 `detached` 作业不阻塞父轮次 |
| Team Run | 启动后由 `registerRequiredTeamRun` 登记 `team:<run_id>` | `ReportTerminalTeamMailbox` 读取已提交的汇总或明确取消事件，按 Run 产出一条报告。可按持久化证据重放 |

direct 的执行键为 `(parent_session_id, origin_turn_id, task_id, execution_generation)`。同轮再次派发可递增代次，新轮可以重新从第 1 代开始。当前绑定要求轮次和代次精确匹配。对缺少标记的旧事件，解析器检查归属是否唯一，拒绝把有歧义的事件归给最新执行。通用 required 表中无显式绑定的旧 direct 记录兼容第 1 代，保留的 `team:` 前缀排除这种推断。Team 汇总可凭 Run 任务 ID 匹配空轮次、零代次的报告。

入口见 [执行绑定](../../backend/internal/agentmailbox/required_tasks.go)、[事件身份解析](../../backend/internal/agentmailbox/direct_completion.go)、[direct 终态事务](../../backend/internal/agentmailbox/direct_terminal_sqlite.go)、[Batch 快照](../../backend/internal/subagentbatch/child_report_outbox.go)、[Job 适配](../../backend/internal/agentmailboxadapter/background_job.go) 和 [Team 汇总](../../backend/internal/runtimehost/team_mailbox.go)。

### 后台 Job 与 Shell 输出边界

一条命令的输出按消费面拆成四层。模型上下文只看到有界窗口；完整字节留在原 Job 上，不需要为了看结尾或中段而重跑命令：

| 消费面 | 内容 | 超出预算或截断时 |
|---|---|---|
| Job 日志 | 执行期间写入 `log_path` 的完整输出；只有无日志的内存模式使用环形缓冲 | 内存模式淘汰前缀后用 `output_base_offset` 标出起点，`total_output_bytes` 保留总量；`job_output` 按偏移续读 |
| Mailbox 终态报告 | `ResultBody` 只取原输出尾部（默认 16 KiB） | 截断时 `Partial=true`。在线投影以终态事件为准，不能把 `output_drain` 首次可见当作终态版本已经提交。重放使用相同的投影；预览优先保留尾部，并提示 `job_output job_id=<id> offset=0` |
| 同步 `shell` | 头部 + 提示 + 真实尾部，合计最多 32 KiB（远端可进一步收窄） | 采集不完整时保留原 Job，按同一快照的总字节数定位尾部。正文、`next_action` 和 `next_offset` 指向连续头部结束处，不跳过未展示的中段。诊断文字和尾部采样不推进游标 |
| `artifact_read`（可选） | 仅在完整归档成功后提供指针 | 归档以实际窗口为准，不以远端默认 64 KiB 上限为准。无存储、超出归档容量或写入失败时仍可用原 Job 的 `job_output` 读取；远端写入失败同时报告 `ARTIFACT_WRITE_FAILED` |

本地及远端 `job_output` 均返回 JSON。`limit` 请求输出字节数（远端兼容 `tail_bytes`），整页含诊断和 JSON 转义最多 32 KiB，远端还受 `modelVisibleCap` 限制。即使 Job 已完成，只要 `next_offset < total_output_bytes`，仍要从 `next_offset` 继续读取。`output_base_offset > 0` 表示内存模式已淘汰的前缀。

分页按原始字节计数，极小的 `limit` 至少允许一个完整 UTF-8 字符。运行中的日志若恰好停在半个字符处，游标不越过它；此时应等待更多字节或终态，再用相同偏移读取。读取失败不生成看似成功的空报告，终态报告留待重试。

## 报告投递和消费

### 从 outbox 到父会话

SQLite 宿主把通用 outbox 和 Batch outbox 接到同一个 `RelayRunner`。Relay 默认每秒扫描一轮，每轮取最多 64 条待投递记录，先 `Append` 到父邮箱，再 `MarkPublished`。如果追加成功、标记失败，下次以相同消息 ID 重投，同一父会话内相同内容复用原序号，内容冲突返回错误。没有通用 outbox 能力的存储由 `EnqueueOrAppend` 直接追加。

| 报告类型 | 状态 | 判定方式 |
|---|---|---|
| `progress` | `running` | 同父会话、任务、轮次、代次的进度可合并。审批解除和问题已回答也写进度，覆盖先前的待处理状态 |
| `attention` | `needs_attention` | 表示审批、提问、停滞或投递异常。父会话读过告警后，任务仍需后续进度或终态 |
| `terminal` | `completed / failed / canceled / timed_out` | 相同执行的终态优先于之后的进度和告警。失败、取消和超时也属于必须消费的结果 |

`message_id` 用于重投去重，`seq` 表示父会话内的入箱顺序，`execution_generation` 用于内部校验并保存在存储中。进度合并和清理会留下序号空洞。存储层保证游标单调且不超过已分配的最高序号，读取层负责防止跳过尚未交付的报告。

入口见 [通用 outbox](../../backend/internal/agentmailbox/outbox_store.go)、[Relay](../../backend/internal/agentmailbox/relay.go)、[审批与解除](../../backend/internal/agentmailboxadapter/attention_report.go) 和 [SQLite 存储](../../backend/internal/agentmailbox/sqlite_store.go)。

### 三种读取行为

| 入口 | 读取起点与范围 | 何时推进父游标 |
|---|---|---|
| `subagent_wait`，含 `peek=true` | 默认从持久游标之后读取一条。正数 `after_seq` 可向后回读，向前跳会被限制到持久游标。`peek` 立即返回 | Broker 在工具元数据中附带确认序号。ReActLoop 成功提交工具结果到历史后再确认。提交失败时保留待确认项 |
| 无目标的 `subagent_events` | 使用同一读取函数的只读预览模式，允许指定更靠后的序号。有目标时改查该会话的事件流 | 仅供观察。查询列表、检查任务详情和预览事件都不生成父报告的消费回执 |
| 父模型被动注入 | 从持久游标和本轮已交付待确认序号的较大值之后读一页，按实际渲染窗口截断。已完整出现在历史与当前请求中的同轮 Job 输出可省略重复正文 | 注入时保存历史，在模型请求成功返回后确认本次交付窗口的最后序号 |

例如，父游标是 0，任务 A、B 的终态序号分别为 1、2。此时预览 `after_seq=1` 能看到 B，游标仍为 0。用同一参数调用 `subagent_wait` 会先取得 A，历史提交后游标变为 1。此时 B 仍列在 `MissingResults` 中。B 也被消费后，本轮才满足收尾条件。

入口见 [共享读取逻辑](../../backend/internal/toolbroker/parent_mailbox_events.go)、[工具回执](../../backend/internal/toolbroker/broker.go)、[注入窗口](../../backend/internal/agent/mailbox_context.go) 和 [历史提交与确认](../../backend/internal/agent/loop.go)。

## 何时继续，何时收尾

- **等待一条报告**。`subagent_wait` 调用 `ReadNew` 或 `WaitNew`，进度、告警和终态都能让这次读取返回。等待窗口超时只结束本次调用。
- **判断步骤就绪**。内部 StepGate 对选定任务的终态计数，支持 `any`、`all`、`quorum` 和截止时间。`ParentCoordinator.Snapshot` 使用带轮次的判定。公开的 `Gate.Ready` 和 `Gate.Decide` 保留无轮次调用方式。
- **判断父轮次收尾**。模型准备结束时，ReActLoop 先处理待确认项，再调用 `TurnDecision`。内存和 SQLite 存储按任务、按序号向前分页扫描，每页 100 条，逐页按轮次与代次筛选、保留各任务的有效报告。单个任务的高频消息无法遮住另一个任务在更早页面的终态。

判定按下表顺序返回。父会话游标跨轮共享，required 集合和 direct 执行身份按逻辑轮次计算。

| `Reason` | 条件 | 运行时动作 |
|---|---|---|
| `no_required_tasks` | 本轮没有必需任务 | 允许正常收尾 |
| `attention_required` | 有任务需要处理 | 被动模式下 Actor 保留轮次和运行信息。已解除的子任务交互可以恢复等待，其他异常需显式处理 |
| `pending_children` | 仍有必需任务缺少有效终态 | 等待后续报告。若另有终态未消费，也会产生唤醒信号 |
| `unconsumed_results` | 终态齐全，仍有终态序号超过父游标 | 继续交付剩余结果 |
| `finalized` | 全部必需任务的有效终态都已消费 | 允许正常收尾，任务自身的成功与失败仍由报告状态表达 |

启用被动注入时，收尾受阻会返回 `WaitingForMailbox`。父 Actor 收到通知或每 250 毫秒复查一次。存在未消费终态且无待处理告警时，`WakeSeq = 已消费序号 + 1`，实际报告序号可以更大。Actor 复核轮次、episode、空闲状态、交互、租约和唤醒预算后继续同一轮。等待没有固定期限。监听器退出时先释放监听权，再检查当前轮次是否需要接替。检查或状态写入失败会记录日志并退避重试。

- 子任务审批或提问解除后，Gate 核对同轮同代的交互引用或后续终态。所有相关交互都解除且父端无待决交互时，Actor 恢复等待。Watchdog 和持久化故障等告警不会因普通进度消息解除。嵌套等待需要当前轮次有下游任务且执行租约有效。
- 同轮自动唤醒 32 次后仍有结果会进入 `mailbox_wake_blocked`。游标未前进时为 `mailbox_cursor_stalled`。等待期间任务账本消失或 Gate 意外判定可完成时为 `mailbox_no_pending_tasks`。这些状态保留未读游标。用户发来新提示后，Actor 接受新轮并为旧轮发布 `parent.turn.canceled`，原因是 `superseded_by_new_prompt`。新轮可读取未读报告，子任务本身不会被伪造为已取消。
- CLI、API 仅对最终的 `session_end` 评估 Goal 续跑。界面按 `parent.turn.waiting`、`parent.turn.attention_required`、`parent.turn.finalized` 和 `parent.turn.canceled` 展示逻辑轮次。恢复以同轮新 episode 的 `session_start` 为准，刷新时从 `state.turn_phase` 还原。

入口见 [ParentCoordinator](../../backend/internal/agentcoord/parent.go)、[StepGate 和 TurnGate](../../backend/internal/agentcoord/gate.go) 及 [等待中的父 Actor](../../backend/internal/chat/actor_mailbox.go)。

## 故障恢复与保留

| 场景 | 恢复依据和动作 |
|---|---|
| 报告写入失败 | Relay 退避重试。达到默认 8 次后尝试投递 `delivery_failed` 告警，保留原 outbox 快照继续重试。投递成功后才标记已发布 |
| direct 任务无进展 | watchdog 只扫描有显式执行绑定的待检查任务。首次观察到停滞后默认宽限 5 秒，最多尝试唤醒 3 次，持续停滞则发出 `required_task_stalled`。探测错误单独退避。写入观察、告警标记和结算时复核最新代次 |
| 子会话等待审批或输入 | 警告和解除事件携带原轮次与代次。存在待处理报告时推迟探测，解除进度到达后恢复。旧一代的解除事件无法清除当前请求 |
| 关闭过程中退出 | 收件侧先记关闭意图，再取消并等待运行退出，处理剩余交互和排队工作，核实执行结果。重启后优先复用已有终态，只有已确认取消且缺少终态时才能补写 `canceled`。证据不足时重试并升级为告警，保留 required 任务 |
| 宿主重启 | 从已保存的子会话终态事件、Job 账本和 Team 汇总事件重放。Team 恢复按终态类别各查最多 1,000 个 Run，使用 48 小时窗口。Batch 从自己的 outbox 续投 |
| 历史清理 | 默认每 5 分钟维护一次。已消费的进度满 24 小时、已消费的终态满 7 天可清理。required 表仍引用的任务终态受保护。删除会话时检查未完成义务、待投递快照和清理围栏 |

入口见 [任务监控](../../backend/internal/agentmailbox/required_watchdog.go)、[关闭恢复](../../backend/internal/agentmailbox/direct_close_recovery.go)、[投递调度](../../backend/internal/agentmailbox/runner.go) 和 [历史保留](../../backend/internal/agentmailbox/retention.go)。

## 宿主与排查入口

| 宿主 | 报告库位置 | 恢复调度 |
|---|---|---|
| CLI 本地 | 优先使用 `<SessionDir>/runtime/agent_mailbox/default.sqlite`。未指定目录时按会话运行库所在目录解析。临时会话使用 SQLite `:memory:` | [chat_actor_host.go](../../backend/cmd/aicli/commands/chat_actor_host.go) 在启动、Relay 每轮回调和维护回调中安排恢复 |
| runtime-server | `<默认认证存储所在目录>/data/agent-mailbox/mailbox.db` | [main.go](../../backend/cmd/runtime-server/main.go) 启动 Relay，[agent_mailbox.go](../../backend/internal/api/runtimeapi/agent_mailbox.go) 装配协调器并在安装存储后立即及每秒执行恢复 |

遇到父轮次持续等待，先确认宿主和父会话 ID，再沿下面的顺序核对。下表中的 `agent_mailbox_*` 表都在父报告库中。

| 要确认的事实 | 查看位置 |
|---|---|
| 本轮要等哪些任务，当前 direct 是第几代 | `agent_mailbox_required_tasks`、`agent_mailbox_direct_execution_bindings`，以及 Batch、Job 各自账本 |
| 子会话是否已接受并处理本次工作 | 收件会话指令、触发轮次和信号消费记录，结合子会话运行事件 |
| 是否已有执行结果，是否仍在待投递阶段 | `agent_mailbox_direct_terminals`、`agent_mailbox_direct_close_intents`、`agent_mailbox_outbox`，以及批次库的 `subagent_child_report_outbox` |
| 结果是否到达父邮箱 | `agent_mailbox_messages` 中匹配任务、轮次和代次的报告。`agent_mailbox_high_water` 仅表示已分配的序号上界 |
| 父会话是否消费了该结果 | 对照终态的 `seq` 和 `agent_mailbox_cursors` 中同一父会话、`consumer=parent` 的 `acked_seq`，再核对历史提交和 `TurnDecision` 的 `Pending`、`MissingResults`、`Attention` |

可从 [CLI 跳读与翻页](../../backend/cmd/aicli/commands/chat_actor_mailbox_v2_test.go)、[API 预览和消费](../../backend/internal/api/runtimeapi/session_agent_controller_test.go)、[历史提交失败重试](../../backend/internal/agent/mailbox_ack_test.go)、[Team 消费前后](../../backend/cmd/aicli/commands/chat_team_mailbox_test.go)、[跨页和跨代判定](../../backend/internal/agentcoord/gate_test.go) 及 [监控恢复](../../backend/internal/agentmailbox/required_watchdog_test.go) 复核这些行为。
