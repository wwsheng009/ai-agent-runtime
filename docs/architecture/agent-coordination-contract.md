# Agent 协调契约：执行所有权、取消、等待义务与结果消费

> 核对日期：2026-12-12。范围：普通 subagent / batch、父 turn 挂起与恢复；Team 仅通过执行记录参与父 turn 的义务汇合。本文不是 Team 调度器的替代设计。
>
> 2026-12-13 后续：父模型可见契约正在迁移到 [Agent 邮箱协作架构 v2](./agent-mailbox-coordination-v2.md)。本文的 lease、CAS、结果消费和恢复边界仍然有效，但 obligation、parked 分段和 wait budget 不再作为父模型可见字段继续扩展。

## 1. 当前结论

当前代码**有分层协调机制，但还不是一个端到端、单一权威的协调状态机**。不能简单说成“全靠几个 bool”，也不能把已有多个 coordinator 的存在称为“已经统一”。

- session actor 管理一次父运行的执行所有权；宿主 turn gate / session lease 约束是否允许进入执行。
- `subagentbatch` 保存 batch/task 事实、父 turn 的义务集合、状态、版本、epoch、恢复预算与消费回执。
- `supervision.TurnResumeService` 汇合义务并决定恢复，CLI/API 提供不同的 admission 与投递适配。
- mailbox/event bus 承担传输、观察与通知；收到事件不等于结果已进入父历史。
- Team 有自己的 task graph、lease、mailbox 和 summary 协调；不能用普通 subagent 的会话 ID、wait 或终态规则替代。

此前的主要缺陷是**跨层契约漂移**：忙时丢失恢复边沿、终态汇总被当成结果消费、旧回执确认新分段、run end 被当成交付证据、恢复扫描反复补充预算。这些问题应通过明确权威、CAS 和不可变回执修复，而非添加更多独立的“已处理”标志。

2026-12-12 补充原则：**让父 agent 返回并作出决策，不等于允许父 turn 完成**。缺失、读错、未知状态及耗尽预算必须保持完成门禁关闭，但不应阻止一次有界的异常恢复。该路径以 durable `needs_attention` 表示仍未完成、需要决策的 turn，而不是把未知子任务伪装成已完成。

## 2. 每种事实只有一个权威

| 问题 | 权威来源 / 决策边界 | 不能据此推断 |
| --- | --- | --- |
| 子任务执行到哪里 | batch/task store，或对应执行器的 `ExecutionRecord` resolver | UI 文案、heartbeat 或结果摘要不能自行改成终态 |
| 是否请求取消 batch / task | batch 的 `CancelRequestedAt` / durable task cancellation request | 请求落库、actor 停止或 registry closed 均不能证明 worker 已退出 |
| 父 turn 还欠哪些结果 | durable `TurnSuspension.ObligationIDs`，经严格 join 解析 | 当前一次 wait 返回的子集不是全部义务 |
| 谁可以启动父运行 | actor ownership + 宿主 gate + session lease | `TurnSuspension.Status=running` 不是活跃 actor 的证据 |
| 哪个恢复者拥有一次投递 | `TryLeaseTurn` 的版本 CAS 与 lease owner | 一个通知/定时器不是恢复所有权 |
| 哪个异常已经返回给父 agent | 精确快照的 attention claim 与 `turn_attention_receipts` | attention 接受不代表子任务终态、结果消费或父任务成功 |
| 结果是否已送达父历史 | 对完整结果包捕获的 identity + 父历史持久化后的 receipt | 子终态、mailbox_received、events/inspect 被调用均不充分 |
| 本次能否解除等待 | `TurnResumeService.CompleteRecord` + 严格义务 join + 精确消费 gate + 快照 CAS | 所有 child 结束不代表父任务完成 |
| 是否还有自动恢复预算 | 持久化 delivery accounting | 查询、拒绝投递、普通父 run end 不收费 |

`ExecutionRecord` 统一不同执行器的事实表示；它仍是执行事实，不是消费回执。`ObligationView` / UI / supervision ledger 是投影，不应成为第二个写入权威。

## 3. 身份与并发边界

一次结果分段由以下信息约束：

```text
parent session + logical turn + park episode + parked-at + epoch
                  + 该分段的 obligation cohort
```

- `episode` 表示逻辑等待阶段，不能单独标识结果分段。
- 同 episode、同 `parked_at` 下，SQLite 的增量合并和版本化替换在写事务内比较**合并后的义务 ID → 有效策略**。集合或有效策略变更时，`epoch` 与 `attention_generation` 至少推进一代，清除旧消费位，重开新工作的尝试预算。已由 `AppendObligation` 推进的计数不再重复增加。仅改变排列或省略默认策略不改变集合。
- 首次挂起一律从未消费开始，不能用 `ResultsConsumed=true` 代签。增量写入先合并策略再省略默认值：未声明保留旧策略，显式 `required` 撤销旧的非阻塞例外。增量 API 不授予新 version，转入版本化写入前须重读。
- 同一批工作的普通重试不能回退 epoch、generation 或已花费的 attempt，也不能把未消费写成已消费。仅推进 `attention_generation` 不可补充预算；同一 ID 重新派工由 `MarkObligationReengaged` 同时推进 epoch 和 generation。已消费后重新要求交付，即使 ID 不变也要隔离旧回执。新 `parked_at` 或新 episode 不继承旧消费位，epoch 可以复用。
- `version` 用于状态更新 CAS；`epoch` 用于分段隔离，两者不可混用。
- 父 run end 从待判定的持久记录捕获 `SettlementSnapshot`。完成和重挂起都要求 session、turn、episode、parked-at、epoch、version 和消费位未变。写 `done` 还要匹配用 park 写入器编码的 `obligation_ids_json` 和 `obligation_policies_json`：有正确版本的局部投影也不能省略义务或把 required 降为 detached。并发替换或 ACK 使决定失效，不能重读最新行代替旧决定签字。
- Batch 执行者在取得执行权时固定 `ExecutionClaim`（batch、owner、fencing token）。Task 写入事务内核对该身份；心跳不换身份，同 owner 换 token 仍使旧写入失效。恢复扫描不得仅按 task ID 反查子会话；缺少绑定时只接受批次与任务确定的候选及匹配的作用域。
- `BatchParked` 清租后并不开放写入。普通 `UpdateTask`、`UpdateTasks`、`RecordTaskResult` 均不能补写 parked 任务；超时收敛走受限的管理事务，不模拟 worker。
- `RecoverySnapshot` 固定扫描时的批次版本、状态、执行权、全部任务版本和决策用到的 child 分段。SQLite 在写事务内复核这些事实，然后才允许撤销旧租约、判定 orphan、超时或取得恢复执行权。已绑定 child 的挂起记录已清除也是一项需要复核的观察；未绑定时不能以缺行为准入证据。若观察失效，本次决定作废，不发布成功事件。
- 回执在构造完整 prompt / 结果包时捕获，回调不得重新读取可变 `ResumeContext` 并把旧回执升级为当前身份。
- identity 不匹配是安全的 CAS miss：保留 gate、暴露降级，不得退回 episode-only 或 epoch-only ACK。旧 `MarkResultsConsumed` 签名保留，但 SQLite 不再接受这种缺少分段证据的确认；调用方必须提供精确分段字段或完整 settlement identity。
- lease owner 标识一次投递所有权；预算去重应持久化并绑定投递身份，不能仅在进程内记录一个 bool。

## 4. 父 turn 恢复状态机

主路径：

```text
parked --严格 join / admission / lease CAS--> delivering
       --父历史 durable accepted-----------> running
       --父 run end + 全部终态 + 精确消费---> done
       --父 run end + 尚有未满足条件--------> parked (epoch + 1)
```

异常路径：

```text
parked / needs_attention --异常快照 claim CAS--> delivering
                         --attention accepted--> needs_attention
needs_attention --事实修复后重新严格汇合-------> 正常 settlement 路径
```

| 输入 / 情况 | 合法效果 |
| --- | --- |
| 部分子任务仍健康执行 | 保留 parked；允许有节制的 progress-only 报告，不 ACK 整组 |
| 父 actor / host gate / session lease 忙 | 保留 parked；不收费；gate release 提供新边沿，有界退避补遗漏 |
| 投递被拒绝，未 durable accepted | 释放本次 lease 回 parked；不收费 |
| durable accepted，但后续 receipt/marker 出错 | 不能当成未投递而立即再次提交；保持投递所有权并返回错误 |
| delivering 的 lease 过期 | 通过 owner fence 释放，再重新判断，不绕过 admission |
| running 长时间无父执行 | 在截止时间与父 runnable 检查后，CAS 重新开放该分段 |
| strict join 有缺失、错误或未知义务 | 完成判定 fail closed；保留可读 sibling，以非终态 attention 返回异常与决策入口 |
| Team 的实际类型、ID 或 Lead 明确不匹配 | 不暴露错属执行内容，不租用、不计费，也不因为该挂起记录发出 attention |
| 结果消费自动预算已耗尽 | 转入 needs_attention，去重返回决策；不重置预算，不重复自动 settlement |
| 决策窗口过期或某个未终态义务 5 分钟无进展 | attention 决策检查；不取消子任务，不强造 timed_out/orphaned，不自动 abandon |
| 父主动结束但结果未消费 | 不能直接清记录，也不能因 run end 就收费 |

注意：`running` 是恢复控制记录的阶段，不保证模型此刻正在生成。恢复 abandoned running 必须结合执行所有权检查，不能只看时间。以上状态机也不能代替模型完成父任务本身的工作。

API 以独立的 session lease store 为准；仅未装配专用 store 时回退到具备租约能力的 runtime store。无有效租约时，空闲 actor **可以尝试准入**，不是已取得写权限。其他进程持有有效租约或读取失败时拒绝；实际执行仍由 `PrepareRun` 取得租约。CLI 持有期不同，不能据此放宽 CLI 的所有权检查。

Team Supervisor 的 `TeamOwnerAllowed` 同样只是启动前的 **advisory read**，不能替代
`team.Orchestrator.RunWithWake` 的 authoritative durable lease acquire/renew。若读取
Team owner lease 时遇到 `database is locked` 或 `database table is locked` 这类瞬时
SQLite 锁，advisory read 没有足够事实判定“无资格”；必须允许继续进入
`RunWithWake`，由 durable lease CAS 和 owner token fencing 决定唯一调度者，避免把
active Team 隐藏到下一个 scan interval。该例外只适用于明确识别的瞬时锁；权限错误、
损坏或其他非瞬时读取错误仍 fail-closed。因而“允许继续尝试”不等于“已经拥有
ownership”，也不放宽 stale owner 的执行围栏。

### 4.1 异常决策不是另一个完成通道

- attention payload 固定 `Terminal=false`、`Status=needs_attention`，附带可读义务与异常原因；不产生结果消费证明，也不消耗/补充 settlement attempt。
- `Complete` 仍只在 required 义务严格全终态且精确结果已消费时完成；unknown/read error 不能作为终态证据。已确认的失败、取消、超时等终态可进入正常结算，但不等于父任务成功。
- 无进展按每个未终态义务判定，不由健康 sibling 的心跳掩盖；缺失进度时间回退到 `ParkedAt`，未来异常时间不允许无限推迟决策。
- 5 分钟是无进展**检查窗口**，不是执行硬截止，也不是投递 SLA。周期扫描、积压、存储可用性与父 admission 均影响实际交付时间。

### 4.2 去重与过期所有权

attention claim 绑定 session / turn / episode / parked-at / epoch / version / attention generation；接受回执固定在捕获的 generation。普通 repark 保留 generation，新增义务或重新派发才推进 generation，迟到接受不得覆盖新 cohort。

异常键包含原因、义务集合及其状态/错误类别；stall 键仅加入已停滞义务的进度锚点，不因健康 sibling 心跳、错误文本或扫描时间而变化。同一未变化异常已有接受回执时不再次投递；新事实、新工作或新的停滞阶段才可能产生新决策。未接受的 claim 可在 lease 过期后恢复，重启不丢去重回执。

park payload 与恢复状态重置在同一事务写入，避免 park 后的第二次 reset 擦除并发新取得的 lease。attention 状态仍属于 open work，继续被扫描；不能形成另一个无人处理的等待孤岛。

## 5. 投递、消费与最终完成是三件事

1. **接受投递**：父历史已经持久化接受一个恢复 prompt；`AcceptedDeliveryError` 表示接受后 bookkeeping 失败，不是拒绝投递。仅有 drain 通知、父忙或没有 injector 时，不得据此推进 running 或消耗投递预算。
2. **消费回执**：完整、可渲染、无截断/来源错误、覆盖该分段待交付结果集合的结果包进入父历史后，按包含全部 required 义务的精确 identity ACK。
3. **最终完成**：父 run end 执行严格汇合及消费 gate 检查；父仍可继续审查、集成、测试或再委派。

宿主已接受后，投递计费、转 `running`、attention 回执和 partial 水位的记账各使用独立、最长 5 秒的上下文。计费失败不能跳过 `running` 尝试；仍向上返回原请求的取消与记账错误。此规则不延长准入或 actor 执行，不代替结果消费 ACK，更不保证宿主接受与 SQLite 写入跨库原子。

`AcceptedReceiptContext` 只用于**已接受投递或已提交父历史**之后的记账，包括 CLI/API 结果回执、Agent 原生 wait 消费 CAS 和关键通知的已投递标记。它保留原请求的上下文值，但不继承取消信号或原截止时间，另设 5 秒上限。不能只在写入前检查一次 `ctx.Err()`：检查后、SQLite 执行前仍可能取消。准入、投递、历史提交及实际执行不得用该函数绕过取消。

空 events、进度窗口、usage、`no_result_recorded`、部分 inspect、工具名称或 terminal rollup，均不能作为整组结果消费证明。观察工具只有在具有完整的受约束结果包、且父历史持久化完成时才能产生对应 receipt。

严格 join 的集合是 `RequiredObligationIDs()`；`RequiredResultIDs` 仅从中移除由独立协议交付的 Team。Team 未终态、缺行或身份不匹配仍然阻塞。`RequiresResultReceipt()` 对 required Batch、轻量 child、后台 job 均生效，**仅有 job 也不能在终态时自动标为已读**。`HasChildResults()` 只描述子任务投影。新派发必须保留已经终态但尚未消费的结果义务；已消费后才可只带新工作。detached、explicit_followup 不转为必须等待。

Join、wait 账本和监督列表共用 `ResolveTeamObligation`。同一次 Join 的准入判断复用本次读到的身份，不为校验 Lead 再查 Team。旧 resolver 可能只返回状态，不能把这种兼容路径误认为已验证归属。

生产和消费共用 `TaskResult.HasBody()`：至少有一项非空摘要、finding、补丁 diff 或补丁摘要。会话 ID、路径、引用、纯空白与错误诊断本身都不是产出。普通成功报告无正文时按失败处理；有真实产出的失败才标记 `failed_with_result`。挂起和取消仍遵循各自的生命周期。

自动恢复时，Batch 必须带完整任务结果正文，不能以计数或引用代替；与轻量 child 合计超过 4,000 个 Unicode 码点、任务数不符、详情读取失败或输出未排空时，不签自动回执，提示 `subagent_wait`。原生读取仍须校验所属父会话及任务账本；直接观察旧记录可以显示已知状态，但不能把状态当作消费凭据。

### 5.1 混合义务的原生结果读取

2026-12-12 的重复续跑现场说明：“全部子工作已结束”的 rollup 与“结果已消费”之间仍可能断开。旧终态 wait 漏掉 required background job 正文；轻量 child 的通用 `idle / pending / ready` 投影又可能压过已有终态证据。父 agent 即使声明完成，也会因消费门禁未关闭而再次 parked。

- `BuildTerminalAgentWaitResult` 一次读取该挂起分段的**整个 required cohort**，不只读取模型指定的最后一个 child。批任务读取持久结果 capsule；required job 读取所属父 session 下的状态、退出码及完整输出正文。非零退出码如实保留，不把进程退出或取消转成成功。
- 每个 job 从 offset 0 开始，每页 **16 KiB**，另读一个前瞻字节。跨页必须有稳定的版本化 drain，核对终态代际、排空时间、字节数、绝对 offset、页长和页间重叠字节；末页后复核 owner、状态版本、日志路径、终态和退出码。拼接后校验 UTF-8，允许多字节字符跨页。每个作业原始聚合最多 **64 KiB**；超限、不可证明的分页或短读均不签发完整凭据。
- 单个作业的读取上限不是整组交付保证。原生 wait 的局部可见预算仍受渲染层 **64 KiB** 上限约束，包装、转义和其他结果也占空间。最终渲染被折叠时即使原始日志已读完也不得 ACK。单独 `job_output`、生命周期通知和诊断摘要均不能补齐整组消费。
- child 只在 versioned lifecycle 前后两读稳定、身份一致且没有更新执行/交互证据时，允许修正通用 idle/pending/ready 投影。真实 live/unknown run、运行态 task、待审批或问题仍优先；不是全局 `idle => succeeded`。
- 没有最终报告时，只能读取该 lifecycle 的精确 `ResultRef` 所指 mailbox completion，校验父子身份、时间与状态，并返回完整记录和“无已验证最终报告”的说明，标为 `unavailable`。这允许消费明确的无产出结局，不证明委派任务成功；无精确引用的旧记录仍不视为已读。
- CLI 和 API 共用 `chat.ChildCompletionStatus`。同一终态事件在实时总线上的 `SessionStatus` 与 JSON 重放后的字符串必须同判。明确的中断或停止优先于 `success=false`；不能反过来把普通失败都解释为取消。
- 先持久化邮箱消息，再用实际返回的消息 ID 设置 `CompletionRef`，API 启动重放也遵守该顺序。`chat.CopyChildCompletionFields` 保留 `partial_summary`、`partial_source` 和 `partial_steps`，但部分产出不代替最终报告。历史邮箱与生命周期状态冲突时默认拒绝；仅当精确 `ResultRef`、`event_seq`、原始 `session_end(stopped, success=false)`、父子身份、时间、delivery key 和连续的 `agent_failed → agent_interrupted` 行全部吻合时，才允许只读解释为旧停止事件，仍标为 `unavailable`，不改写记录、不签发成功凭据。
- 空终态批次、缺失/不完整正文或重新运行的 child 立即返回 inspect，不打开新的空等窗口，也不凭空签发 receipt。CLI/API 的终态读取均不启动 actor、不执行 reconcile/审批过期处理，也不懒建运行库或 job manager。
- 原生私有 receipt 绑定物化时的 session / turn / episode / parked-at / epoch / cohort 及结果摘要校验值；JSON 重建或仅收到生命周期通知不能获得该证明。必须匹配本次工具调用追加的正文，不能借用历史中相同 call ID 或相同内容的旧条目。

### 5.2 规范历史提交证明

1. `CommitDurableTranscript` 是原生 wait 的强制提交端口。Actor 与 API 在写前调用 `PrepareTranscriptCommit`，核对宿主过滤前后的工具组，固定尾部的消息 ID、角色、工具调用 ID 和正文。
2. 使用同一写入上下文准备、保存、独立读回。Actor 在持久化锁内验证 `Update` 或缺失会话时的 `Save`；FileStorage 重新加载文件，SQLite 查询实际 main 文件并读取规范历史尾部，不能用元数据更新成功或 prompt 投影作证。
3. 懒加载路径先排除内存 DSN，再经 `ensure` 等待打开锁，受原上下文和 `BusyTimeout` 约束。锁竞争不是“不支持持久化”；取消、超时、存储关闭和不支持真实读回均返回错误。
4. 读回匹配才允许提交分段 ACK。缺少提交端口、写失败、读回不一致、分段替换均不能放行。该额外读回仅用于需要证明的提交，不要求普通 checkpoint 逐次执行。

## 6. 通知只是提示，调度器应当有界

本地 nudge 的 `pending`、`deferred`、`wake` 和 retry counter 属于**可丢弃的进程内调度状态**，不是业务完成状态：

- `pending` 仅由独立外部边沿设置，如 child terminal、gate release、扫描；worker 自己遇忙不能制造无限 pending。
- 重试有退避、次数上限和取消；新 gate-release 边沿可打断退避。
- Close 必须取消等待并等待 worker 退出，不能泄漏异步恢复。
- 即使通知合并/丢失，durable parked 行仍是事实；有界 sweep 负责重新判断，而不是直接清掉记录。

API 父忙时，`apiDeferredResumes` 按 session、turn 和完整 `SettlementIdentity()` 合并提示。每个 Handler 最多保留 64 个待重查分段，每个最多尝试 12 次；首次等待 1.5 秒，之后间隔倍增至 60 秒。本进程 Actor 释放执行槽和运行期租约后，`OnRunFinished` 只发送非阻塞信号，不在回调内查库或重新提交。定时器覆盖外部租约释放及注册前错过的信号。

每次重查使用 15 秒上下文，读取原分段，重新执行 Join、父会话准入和版本化租约检查，不重放缓存 prompt。分段已替换或消失即退出；重查自身不递归排队。关闭时停止接收、取消并等待 worker 退出。超出容量、次数耗尽或进程重启后，持久化记录仍由周期扫描处理。

关键通知按 `notification_id + event_seq` 确认。直接入口 `deliverCriticalLifecycle` 接受后尝试写标记；周期扫描调用只投递的 `tryCriticalDelivery`，由 `SweepCriticalNotifications` 写一次标记。两种路径都禁用独立的分段补投，未接受的通知留给后续扫描。扫描准入时取消不得开始投递；接受后取消则先确认已接受版本，再停止扫描。期间出现的新版本仍待投递。单次接受只走一个写入入口，不代表并发扫描与直接投递之间有互斥或跨库原子保证。

扫描活性有独立约束：

- CLI 在 actor admission 与事件持久化装配完成后，独立启动一次立即恢复 pass，此后每 5 分钟扫描；不依赖可选 ActorRegistry、durable registry 或 reconcile 的 observe/enforce 设置。worker 只启动一次，pass 使用 15 秒 context，Close 取消并 join。
- API 通过已注入的 durable batch store 的 `StartSubagentBatchRecovery` 启动恢复与周期扫描，不以 registry 为前提。两宿主的 maintenance error 不得吞掉独立 critical 通知重试；投递已接受时不得退回通用提示再投一次。
- API 装配义务读取器、扫描空账本时不启动后台作业调度器。解析实际 `job:` 义务或检查 required job 持久性时才按需取得共享 manager；终态正文读取仍只用已有实例。关闭时先停止并等待对账循环，再释放存储。监督关闭后，迟到的调用不得新建 manager 或重启对账循环。
- SQLite migration v18 增加独立 `sweep_seq`：`TakeTurnSweep` 在执行 resolver/injector 前，用短事务选择并轮转有限工作集。顺序为 `sweep_seq / updated_at / session_id / turn_id`；不改 version、updated_at、进度、lease、消费或义务事实。
- 未变化的已报告异常、忙父 agent、resolver 错误均让出下一轮位置；轮转重启后仍保留。`ListParkedTurns` 继续只读，不能靠伪造进度时间解决公平性。非 SQLite 的兼容 store 若未实现该能力，仅有旧扫描接口，不具有此公平性保证。
- `needs_attention_count` 单独计数，不并入 running、done 或纯 parked；该状态表示尚有待决策工作，而不是执行成功。

因此合理目标不是“消灭所有状态变量”，而是**消灭同一个业务事实的多处独立写入与推断**。

## 7. 关闭是取消命令，不是执行终态证明

### 7.1 权威与收敛顺序

`subagent_close` 以 batch ID、task ID、child session ID 或已授权的 agent path 寻址。CLI/API 共用 `toolbroker/agent_close.go` 的解析、展开、命令分发和 durable receipt 投影，而不是分别推断执行已经停止。

```text
可信 caller scope 内解析目标
    -> batch CancelRequestedAt / task cancellation request 持久化
    -> owning worker 观察请求，取消 batch/task context
    -> 子执行 unwind，保留已经产生的报告与证据
    -> 现有 task/batch store 写入合法终态，再投递终态通知
```

- batch 取消沿用 batch 行中的 intent；单 task 取消写入 `subagent_task_cancellation_requests`，以 `(batch_id, task_id)` 幂等，保留首次原因和时间。该表是命令记录，不是第二份 task 生命周期。
- 一次 task close 不能变成 batch cancel。task-local context 的取消只结束该任务；reader wave 必须收集全部 sibling 的结果后，才能返回 wave error。
- owning worker 通过同一 SQLite store 读取请求；进程内 cancel map 只降低延迟，不是跨 coordinator 的正确性前提。relay 定期重读，并在 task admission 前再读一次。存储读取失败必须保留原因与任务身份，不能伪装成用户取消或空结果。
- 取消请求不承诺同步停止。只有已证明无活跃执行的 queued/parked cohort，才可在 claim CAS 和现有 owner/fence 保护下直接结算；`OwnerID` 为空本身不构成证明，running task 行必须交由 owner/recovery 处理。
- idle task 取消不能将未执行的 ready sibling 判失败，也不能重编码 untouched parked sibling 的 partial capsule。已终态任务的状态和结果保持不变；deadline 仍归类为 `timed_out`，但已产生的结果 capsule 必须可读。
- task 结果写入后到 batch terminal CAS 之间仍可能收到取消 intent 或 heartbeat 更新。finalizer 固定本次读到的 owner/token，只在同一执行所有权下对 batch version conflict 有界重试（最多 3 次尝试），每次从新快照重算终态；不得采用 replacement execution 的 token。达到重试上限仍未写成终态时保留 durable non-terminal，不伪发 terminal event；若已有 durable terminal winner，只能投影该 winner 的状态、摘要和取消元数据，不能夹带旧 worker 的错误。
- 请求随符合 prune 条件的 terminal batch 一起删除；pinned 或仍在执行的 batch 请求不能被提前清除。
- 用户显式 interrupt/abandon parked turn 时，先接受各项级联取消请求，再按精确 park identity 清理父挂起记录；任一请求失败则保留记录供重试。该清理是用户放弃父 turn 的结果，不证明子 worker 已退出。running batch 即使没有 owner 也保持 non-terminal，直到 owner/recovery 结算；自动 settle 仍要求全部 obligation 的真实终态证据。内部回执使用 `CancellationRequestedBatchIDs`，HTTP/连接器兼容字段 `abandoned_batch_ids` 同样只表示已接受的 durable 取消请求。

### 7.2 作用域与关闭回执

- caller 来自 runtime-stamped session context；CLI 可回退宿主 BaseSession。内部 supervision/Team 清理从持久化 execution/agent/Team lead 记录传入 caller，不能借用模型参数提供权限。
- batch/task 查找受 caller parent session 约束；session/path 查询受 caller 的 root scope 约束。相同 UserID 不授权跨 root 关闭，未知目标不能退化成任意 session ID，存储错误不能作为“没找到”吞掉。
- 关闭一个子树时，还需递归请求这些已授权 session 拥有的 nested batch，包括尚未绑定 child session 的任务；不得沿 batch sibling 扩张。关闭根 session 本身时，其未绑定 batch/task 也在关闭范围内。
- 普通 spawn 与 batch 可以交错成树。展开器只从可信 root 的 registry 读取 owner/child 图，用 `ParentSessionID` 和 legacy `AgentPath` 补足中间层；已关闭的 identity 也可能仍有未结算的 durable work，因此不能直接跳过。搜索 ancestor/其他 owner 是为了查 task binding，不授权关闭这些 owner 或其 sibling；只有已在关闭集合中的 session 才扩张其后代和 owned batch。
- nested batch 在生产中可把 immediate parent 写为 `RootScopeID`，不能机械地只按整棵树 root 过滤。展开时先限定 `ParentSessionID`，再只接受空 scope、该 parent 或可信树 root；同 parent 下其他显式 root 的 batch 仍被排除。
- `ClosedCount` / `ClosedSessionIDs` 描述宿主关闭路径处理的 session container，不是 worker unwind 证明。`CloseTargets` 从 store 读取每个 batch/task 的 `status`、`execution_status` 和 `cancel_requested_at`；它只是投影，不另存状态。
- registry identity 清理按实际解析出的 session ID 集合执行，不能拿原始 task/batch ID 当 session ID 查询。identity subtree closed 只是身份路由与 container 清理；读取或关闭 registry 失败应传播，不能由 identity closed 推断 durable execution 已终态。
- 任一受影响执行尚未终态时，回执保持 `status=running`、`execution_status=running`、`next_action=wait_for_durable_terminal`。这表示尚有 durable 义务，未必代表模型正在生成。batch 的状态必须读取整个 batch，不能用第一个已完成 child 代替。

## 8. 本轮实现与验证边界

| 契约 | 实现入口 | 回归覆盖 |
| --- | --- | --- |
| 忙时不租用、不计费，gate 释放主动重查 | CLI `turnResumeRunnable`、`acquireActorTurnGateWithNudge`、有界 nudge worker | 专用 lease store 优先、外部 lease 拒绝、退避/合并/取消、真实 foreground executor → actor 的同 turn 恢复 |
| API 父忙解除后按原分段补投 | `turnResumeRunnable`、`apiDeferredResumes`、`OnRunFinished` | `TestAPIDeferredResume*` 覆盖真实 Actor 释放、外部租约、替换分段、容量和关闭；投递由测试 dispatcher 接收，不代表第二次模型调用 |
| Team 首次构建 Actor 不等待未启用的目录信任库 | `applyAgentHooks` → `foldertrust.Resolve` | `TestResolveFeatureOffDoesNotWaitForStore` 验证关闭时不等待注册表锁，仍提供路径、配置种类和决策来源。开启时仍执行原有的授权和拒绝逻辑，不复用关闭状态下的决定 |
| Team owner advisory read 不隐藏 active Team | `runtimehost.TeamOwnerAllowed` → `team.Orchestrator.RunWithWake` | `TestTeamOwnerAllowedDelegatesTransientSQLiteLocksToAuthoritativeAcquire`：瞬时 SQLite 锁继续尝试权威 acquire；非瞬时读取错误 fail-closed；`TestTeamOwnerAllowedFencesLiveLease` 保持 foreign lease 围栏 |
| 回执不因请求在写入途中取消而丢失 | `AcceptedReceiptContext`、`MarkTurnResultsConsumedIfMatch` | `TestChildWaitReceiptCancellationDuringCAS` 在历史回调成功、CAS 入口已收到上下文后取消原请求，再转发文件 SQLite |
| 关键通知仅确认接受的版本 | `MarkAcceptedCriticalNotification`、`SweepCriticalNotifications` | `TestSweepCriticalNotifications*` 覆盖取消、接受后报错和版本更新；API/CLI 的 `CriticalDeliveryMarksOnlyAcceptedFallback` 分别检查 marker 调用次数与未投递列表 |
| 结果身份在物化时固定，不在 ACK 时补读 | broker `AgentWaitSettlement` / `AgentWaitReceipt`；agent `childResultsReceipt` | wait 前后代际切换、同 ID followup、JSON round-trip 丢失证明、结果正文篡改、alias 投影 |
| 工具结果写入父历史后才可消费 | `persistToolResultsWithReceipts`；CLI/API 的 `ResumeResultsReceipt` | 写入失败、没有 writer、正文截断/替换、部分 cohort、旧 episode/epoch 回执 |
| 混合终态 cohort 不漏 required job | broker `ReadTerminalJobResult`、`AgentWaitFlow.TerminalJobRead` 与 CLI/API adapters | 完整/空输出、非零退出、owner/身份错误、offset/drain/UTF-8、超限、JSON 伪证和 alias 深拷贝 |
| 空扫描和迟到的查询不重建后台作业库 | API `apiBackgroundJobResolver`、`getBackgroundManager`、`CloseSessionHub` | `TestAPIResumeSweepOpensBackgroundStoreOnlyForJob`、`TestAPIResumeJobResolverAfterShutdown` 覆盖空扫描、共享文件读取、持久性探测和关闭后的查询 |
| idle/ready 修正有 lifecycle 围栏 | `LoadTerminalAgentSessionResult` 与两宿主只读 snapshot | 版本/引用/时间变化、新 run、live/unknown task、交互 pending、读错与无副作用读取 |
| 无报告结局不得冒充委派成功 | `ReadAgentSessionCompletion`、旧停止事件只读兼容分支与 completion `ResultRef` 投影 | 精确最新引用、旧引用缺失、父子/时间/状态不符、有界分页、旧停止冲突的全证据核验、完整记录与 `unavailable` |
| 子会话取消在实时和重放路径同判 | `chat.ChildCompletionStatus`、`chat.CopyChildCompletionFields` 与两宿主的邮箱投影 | `TestLocalStoppedChildCompletionEvidence` 对同一事件先实时处理再重放，验证去重及精确引用；`TestAPIStoppedChildCompletionEvidence` 分别验证实时和启动恢复。两者均通过严格读取器核对取消后的部分产出 |
| 混合结果真正解除消费挂起 | `TestTerminalWaitMixedResultsReleaseTurn` 的原生读取 → 持久化回调 → run end | 完整组可收敛；缺 job、截断、篡改、旧代际、写失败不收敛；取消分类不变 |
| 结果义务不随重新挂起而丢失 | `TestNewParkCannotSupplyResultReceipt`、`TestParkFencesChangedReceiptCohort`、`TestParkExplicitRequiredOverridesDetached`、`TestParkUnchangedCohortBudget` | 首次写、增量、替换、显式改策略、等价重排、重新派工、旧回执和重试预算 |
| 作业正文进入规范历史 | `TestTerminalJobPagedReceipt`、`TestTerminalWaitPagedJobHistory`、`TestAgentChatPagedWaitSQLiteReceipt`、`TestSessionActorReceipt*` | 页边界、渲染预算、历史写失败、懒加载竞争、文件重载与 SQLite 重开 |
| 恢复过程异常退出 | `TestTurnResumeAfterProcessExit` | 子进程取得租约、提交投递回执、转 running 后分别退出；重开文件库核验计费、旧租约和旧回执 |
| 交互进程退出发布不抢先于 job 终态 | pipe/PTY waiter 先执行终态转移，再 `markExited` | 三类终态的确定性发布点快照、PowerShell 长脚本与输出边界重复回归；不把 OS 退出信号代替 durable 成功 |
| wake prompt admission 与已接受的父模型执行分离 | actor `SubmitBackgroundPromptWithReceipt`；CLI/API wake host 保留独立、有界 `runCtx`，并仍由 actor interrupt/stop 与 host shutdown 取消 | receipt 后立即取消投递 context、预取消 admission、不重复提交、interrupt 与 hub shutdown 终止真实 provider 调用 |
| 父完成摘要只认逻辑 turn finalized | actor `session_end(success=true, turn_phase=finalized)`；CLI bridge 绑定 run epoch，迟到 teardown 由 composer sequence fence | 真实恢复 run 再次调用 provider 并 finalized 后显示 `Worked for`；parked、canceled、failed 与过期 run 不显示或覆盖摘要 |
| 真正接受投递才收费，同一分段不重复收费 | `RecordTurnResumeDelivery` + `turn_resume_delivery_receipts`，receipt insert 与 attempt update 同事务 | 并发、数据库重开、身份过期、事务回滚 |
| 历史错误计费只自动修复一次 | `RepairLegacyTurnAttempt` + `turn_resume_legacy_repair_receipts` | stale version、重启后再次耗尽、现代投递预算不得自动补充、事务回滚 |
| 终态与父完成分离 | `TurnResumeService.Complete` 与 durable consumption gate | strict join、未消费重挂起、run end 不计费 |
| 异常返回与完成权限分离 | `deliverTurnAttention` / `TurnAttentionStore` / `NewTurnResumeDeliveryContext` | unknown、read error 保留 sibling、决策窗过期、无进展、耗尽、非终态 payload、generation 隔离、重启与过期 claim |
| 有界扫描不饿死后续 turn | `TurnSweepStore.TakeTurnSweep`、CLI 独立 recovery worker | 重开库后轮转、事务失败回滚、旧 attention/忙父/读错不饿死后排、无 registry 启动、并发 once、Close 取消并 join |
| 接受与公告保持一致 | CLI/API resume injector 与 critical fallback | accepted bookkeeping error 仍公告但不重复投递；拒绝不公告；maintenance error 不阻断 critical 重试 |
| durable 取消与 sibling 隔离 | `Cancel` / `CancelTask`、worker cancellation relay、scheduler `runTask` / `runReaderWave` | 独立 SQLite handles 的跨 coordinator task 取消、batch 取消等待 worker unwind、admission 前取消、context refresh 故障仍保留 sibling 结果 |
| idle 取消保持已有证据 | `settleIdleCancellation` 与 `finalizeBatchResults` | parked sibling capsule 字节不变、已完成结果不改写、mixed parked/ready cohort 不误判、deadline capsule 仍可读 |
| terminal CAS 竞争保持执行 fence | `finalizeBatchResults` 的固定 owner/token 与有界 version retry | CAS 前取消 intent、纯 heartbeat 冲突、replacement token 拒绝、连续冲突达到上限不发终态、durable terminal winner 摘要和取消元数据不被旧 worker 覆盖 |
| 取消命令幂等与清理 | `RequestTaskCancellation`、terminal prune | 首次原因/时间、重复请求、SQLite 重开与 migration replay、pinned/live 请求保留 |
| 显式放弃父 turn 与子执行终态分离 | actor `AbandonSuspendedTurn`、API/连接器 interrupt 投影 | durable 取消 intent、running batch 不伪终态、父挂起记录清理、stale stop 无副作用、级联失败保留记录 |
| 两宿主采用相同关闭边界 | broker close helpers、CLI registry、API controller | foreign/missing caller、跨 root 拒绝、未绑定 queued batch、普通 spawn 与 nested batch 混合树、session/path/task 三种入口的 identity 清理、整个 batch 的真实 receipt、Team 完成与重放清理 |
| registry 搜索不扩大关闭权限 | `closeRegistrySessionTree`、`CloseScopedAgentSessionIdentities` | legacy 缺 parent 的路径关联、closed owner 的 durable work、ancestor/sibling 与 foreign root 不关闭、registry 读写错误传播 |

混合树宿主回归分别为 `TestSessionAgentControllerCloseMixedDescendantKeepsAncestorsAndSiblings` 与 `TestLocalActorRegistryCloseMixedDescendantKeepsAncestorsAndSiblings`：不仅检查 cancellation intent 和回执，也断言目标 identity 已关闭、祖先与 sibling 仍 active。它们不把 session/identity 关闭断言当作 owner worker unwind 的证明；执行收敛由跨 coordinator 的取消回归单独验证。

terminal CAS 的确定性交错回归为 `TestCancelDuringTerminalCASConvergesWithoutCrossingOwnerFence` 与 `TestTerminalCASRetriesAreBoundedAndPreserveDurableWinner`。注入点位于 task 结果写入之后、batch terminal CAS 之前；它们断言取消 intent 可被本次 finalizer 观察、接管 token 不被旧执行采用、成功 task capsule 保留，并检查重试上限和 winner 通知的真实来源。该覆盖不是任意存储故障下的无限重试保证。

这些改动**不是**一次完整协调架构重写，也不承诺跨所有存储的 exactly-once 执行：

- delivery receipt 只表示 actor 已持久接受 prompt。接受后的模型执行不再依赖短期 dispatcher/HTTP context，但仍受独立执行截止时间、actor `Interrupt`/`Stop` 和宿主 shutdown 控制；这不是无界后台运行保证。
- UI 的 `Worked for` 是可见投影，不是 durable 完成事实。CLI bridge 只有看到该 run 对应的成功 `turn_phase=finalized` 才发布；结果消费、session idle、普通 `session_end`、parked 或 cancel 都不足以显示成功摘要。
- 普通 `PersistHistory` 返回成功不证明本次工具正文已落盘。原生 wait 依赖 §5.2 的强提交与读回；恢复 prompt 的接受和计费另行验证。
- 父历史接受与 delivery accounting 属于不同存储事务；本轮保证的是计费回执与计数原子、每个精确分段至多计费一次，不是两个数据库间的原子提交。
- attention 的父历史接受与回执写入同样不是跨库原子操作。已知接受后的错误不能触发立即 fallback；若进程在接受与 receipt 之间崩溃，或 receipt 本身无法写入，过期恢复仍可能重放，不能承诺 exactly-once 模型执行或副作用。
- `turn_attention_receipts` 当前独立保留，尚无自动 TTL/prune。不能随普通 repark 删除去重证据；长期增长是明确的运维/后续治理边界，不能把删除行当成业务完成。
- 活性保证依赖 runtime 正在运行、store 可读写及父 actor/gate 可准入。attention 使异常可返回，不承诺在宿主停机、持续存储故障或长期 admission 冲突时强行执行父 agent。
- 自动 legacy repair 只适用于没有现代 delivery receipt 的旧 park episode；现代预算耗尽仍需显式操作或修复结果交付，不能靠每次启动重置。
- durable batch task、child session、supervision ledger 仍是多个执行/观察层；关闭一个 session 不应被推断为 durable task 已结束。投影不一致必须保留为可观察故障，不能直接改现场数据库使其“看起来收敛”。
- 跨 coordinator 取消测试使用同一 SQLite 文件的独立 handles，不共享取消 map；这验证了跨进程所依赖的持久化边界，但不等同于已做真实多进程崩溃/恢复故障注入。远端 worker 的取消还依赖 store 可读与执行器响应 context；读失败会暴露错误，不提供同步停止保证。
- canonical turn-range 的 sequence-gap 检查是另一条历史完整性边界；不能为恢复等待而取消该检查，也不能把本轮通过的 receipt 测试当作它已被修复。
- required job 单独出现时也要交付正文。分页不能突破单作业读取上限和整组最终可见预算（§5.1）；目前没有将多次独立诊断读取拼成整组 receipt 的协议。
- child 最新 user 边界只阻止明显跨用户回合复用旧报告，不提供严格 run-body 关联；legacy completion 无精确引用、有界扫描未找到引用、timeout/orphaned 投影不一致仍拒绝补证。

## 9. 后续统一方向

建议沿现有状态机收敛成显式命令与事件协议，而不是新增一个与现有 store 平行的“总协调器状态”：

1. 统一 `Park / ObligationsChanged / ResumeAccepted / ResultsPersisted / RunEnded` 输入，每条命令携带固定的 turn/episode/epoch 与幂等键。
2. 由 durable aggregate 负责校验合法转换；actor、CLI/API host 和 UI 只能提供 admission/投递能力或读取投影，不能各自推断业务完成。
3. 明确每次写入后的事件与失败语义；跨存储边界若要求更强恢复保证，应采用 outbox/可重放 receipt 协议，而不是补偿 bool。
4. 逐步移除重复的 task/session 终态推断和 legacy fallback，保留层次间必要但非权威的缓存、锁与通知状态。

目标是**一套协调协议、每类事实一个写入权威、多种执行器与宿主适配**，而不是把所有状态强塞进一个枚举或一个巨大 coordinator。
