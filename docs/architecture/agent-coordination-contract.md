# Agent 协调契约：执行所有权、取消、等待义务与结果消费

> 核对日期：2026-12-10。范围：普通 subagent / batch、父 turn 挂起与恢复；Team 仅通过执行记录参与父 turn 的义务汇合。本文不是 Team 调度器的替代设计。

## 1. 当前结论

当前代码**有分层协调机制，但还不是一个端到端、单一权威的协调状态机**。不能简单说成“全靠几个 bool”，也不能把已有多个 coordinator 的存在称为“已经统一”。

- session actor 管理一次父运行的执行所有权；宿主 turn gate / session lease 约束是否允许进入执行。
- `subagentbatch` 保存 batch/task 事实、父 turn 的义务集合、状态、版本、epoch、恢复预算与消费回执。
- `supervision.TurnResumeService` 汇合义务并决定恢复，CLI/API 提供不同的 admission 与投递适配。
- mailbox/event bus 承担传输、观察与通知；收到事件不等于结果已进入父历史。
- Team 有自己的 task graph、lease、mailbox 和 summary 协调；不能用普通 subagent 的会话 ID、wait 或终态规则替代。

此前的主要缺陷是**跨层契约漂移**：忙时丢失恢复边沿、终态汇总被当成结果消费、旧回执确认新分段、run end 被当成交付证据、恢复扫描反复补充预算。这些问题应通过明确权威、CAS 和不可变回执修复，而非添加更多独立的“已处理”标志。

## 2. 每种事实只有一个权威

| 问题 | 权威来源 / 决策边界 | 不能据此推断 |
| --- | --- | --- |
| 子任务执行到哪里 | batch/task store，或对应执行器的 `ExecutionRecord` resolver | UI 文案、heartbeat 或结果摘要不能自行改成终态 |
| 是否请求取消 batch / task | batch 的 `CancelRequestedAt` / durable task cancellation request | 请求落库、actor 停止或 registry closed 均不能证明 worker 已退出 |
| 父 turn 还欠哪些结果 | durable `TurnSuspension.ObligationIDs`，经严格 join 解析 | 当前一次 wait 返回的子集不是全部义务 |
| 谁可以启动父运行 | actor ownership + 宿主 gate + session lease | `TurnSuspension.Status=running` 不是活跃 actor 的证据 |
| 哪个恢复者拥有一次投递 | `TryLeaseTurn` 的版本 CAS 与 lease owner | 一个通知/定时器不是恢复所有权 |
| 结果是否已送达父历史 | 对完整结果包捕获的 identity + 父历史持久化后的 receipt | 子终态、mailbox_received、events/inspect 被调用均不充分 |
| 本次能否解除等待 | `TurnResumeService.Complete` + 严格义务 join + 精确消费 gate | 所有 child 结束不代表父任务完成 |
| 是否还有自动恢复预算 | 持久化 delivery accounting | 查询、拒绝投递、普通父 run end 不收费 |

`ExecutionRecord` 统一不同执行器的事实表示；它仍是执行事实，不是消费回执。`ObligationView` / UI / supervision ledger 是投影，不应成为第二个写入权威。

## 3. 身份与并发边界

一次结果分段由以下信息约束：

```text
parent session + logical turn + park episode + parked-at + epoch
                  + 该分段的 obligation cohort
```

- `episode` 表示逻辑等待阶段，不能单独标识结果分段。
- 同 episode 追加义务也必须改变分段身份。旧结果包的回执不能确认新 cohort。
- `version` 用于状态更新 CAS；`epoch` 用于分段隔离，两者不可混用。
- 回执在构造完整 prompt / 结果包时捕获，回调不得重新读取可变 `ResumeContext` 并把旧回执升级为当前身份。
- identity 不匹配是安全的 CAS miss：保留 gate、暴露降级，不得退回 episode-only ACK。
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

| 输入 / 情况 | 合法效果 |
| --- | --- |
| 部分子任务仍执行 | 保留 parked；允许有节制的 progress-only 报告，不 ACK 整组 |
| 父 actor / host gate / session lease 忙 | 保留 parked；不收费；gate release 提供新边沿，有界退避补遗漏 |
| 投递被拒绝，未 durable accepted | 释放本次 lease 回 parked；不收费 |
| durable accepted，但后续 receipt/marker 出错 | 不能当成未投递而立即再次提交；保持投递所有权并返回错误 |
| delivering 的 lease 过期 | 通过 owner fence 释放，再重新判断，不绕过 admission |
| running 长时间无父执行 | 在截止时间与父 runnable 检查后，CAS 重新开放该分段 |
| strict join 有缺失、错误或未知义务 | fail closed；不能假装全部结束 |
| 自动预算已耗尽 | 停留 parked 并可观察；周期扫描不能无限重置 |
| 父主动结束但结果未消费 | 不能直接清记录，也不能因 run end 就收费 |

注意：`running` 是恢复控制记录的阶段，不保证模型此刻正在生成。恢复 abandoned running 必须结合执行所有权检查，不能只看时间。以上状态机也不能代替模型完成父任务本身的工作。

## 5. 投递、消费与最终完成是三件事

1. **接受投递**：父历史已经持久化接受一个恢复 prompt；`AcceptedDeliveryError` 表示接受后 bookkeeping 失败，不是拒绝投递。
2. **消费回执**：完整、可渲染、无截断/来源错误、覆盖该分段全部义务的结果包进入父历史后，按精确 identity ACK。
3. **最终完成**：父 run end 执行严格汇合及消费 gate 检查；父仍可继续审查、集成、测试或再委派。

空 events、进度窗口、usage、`no_result_recorded`、部分 inspect、工具名称或 terminal rollup，均不能作为整组结果消费证明。观察工具只有在具有完整的受约束结果包、且父历史持久化完成时才能产生对应 receipt。

## 6. 通知只是提示，调度器应当有界

本地 nudge 的 `pending`、`deferred`、`wake` 和 retry counter 属于**可丢弃的进程内调度状态**，不是业务完成状态：

- `pending` 仅由独立外部边沿设置，如 child terminal、gate release、扫描；worker 自己遇忙不能制造无限 pending。
- 重试有退避、次数上限和取消；新 gate-release 边沿可打断退避。
- Close 必须取消等待并等待 worker 退出，不能泄漏异步恢复。
- 即使通知合并/丢失，durable parked 行仍是事实；有界 sweep 负责重新判断，而不是直接清掉记录。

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
| 结果身份在物化时固定，不在 ACK 时补读 | broker `AgentWaitSettlement` / `AgentWaitReceipt`；agent `childResultsReceipt` | wait 前后代际切换、同 ID followup、JSON round-trip 丢失证明、结果正文篡改、alias 投影 |
| 工具结果写入父历史后才可消费 | `persistToolResultsWithReceipts`；CLI/API 的 `ResumeResultsReceipt` | 写入失败、没有 writer、正文截断/替换、部分 cohort、旧 episode/epoch 回执 |
| wake prompt admission 与已接受的父模型执行分离 | actor `SubmitBackgroundPromptWithReceipt`；CLI/API wake host 保留独立、有界 `runCtx`，并仍由 actor interrupt/stop 与 host shutdown 取消 | receipt 后立即取消投递 context、预取消 admission、不重复提交、interrupt 与 hub shutdown 终止真实 provider 调用 |
| 父完成摘要只认逻辑 turn finalized | actor `session_end(success=true, turn_phase=finalized)`；CLI bridge 绑定 run epoch，迟到 teardown 由 composer sequence fence | 真实恢复 run 再次调用 provider 并 finalized 后显示 `Worked for`；parked、canceled、failed 与过期 run 不显示或覆盖摘要 |
| 真正接受投递才收费，同一分段不重复收费 | `RecordTurnResumeDelivery` + `turn_resume_delivery_receipts`，receipt insert 与 attempt update 同事务 | 并发、数据库重开、身份过期、事务回滚 |
| 历史错误计费只自动修复一次 | `RepairLegacyTurnAttempt` + `turn_resume_legacy_repair_receipts` | stale version、重启后再次耗尽、现代投递预算不得自动补充、事务回滚 |
| 终态与父完成分离 | `TurnResumeService.Complete` 与 durable consumption gate | strict join、未消费重挂起、run end 不计费 |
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
- `PersistHistory` 成功是工具回执依赖的宿主契约；只更新内存/通知 checkpoint 的调用方，不能据此声称磁盘持久化完成。真实宿主的 durable acceptance 需要单独验证。
- 父历史接受与 delivery accounting 属于不同存储事务；本轮保证的是计费回执与计数原子、每个精确分段至多计费一次，不是两个数据库间的原子提交。
- 自动 legacy repair 只适用于没有现代 delivery receipt 的旧 park episode；现代预算耗尽仍需显式操作或修复结果交付，不能靠每次启动重置。
- durable batch task、child session、supervision ledger 仍是多个执行/观察层；关闭一个 session 不应被推断为 durable task 已结束。投影不一致必须保留为可观察故障，不能直接改现场数据库使其“看起来收敛”。
- 跨 coordinator 取消测试使用同一 SQLite 文件的独立 handles，不共享取消 map；这验证了跨进程所依赖的持久化边界，但不等同于已做真实多进程崩溃/恢复故障注入。远端 worker 的取消还依赖 store 可读与执行器响应 context；读失败会暴露错误，不提供同步停止保证。
- canonical turn-range 的 sequence-gap 检查是另一条历史完整性边界；不能为恢复等待而取消该检查，也不能把本轮通过的 receipt 测试当作它已被修复。

## 9. 后续统一方向

建议沿现有状态机收敛成显式命令与事件协议，而不是新增一个与现有 store 平行的“总协调器状态”：

1. 统一 `Park / ObligationsChanged / ResumeAccepted / ResultsPersisted / RunEnded` 输入，每条命令携带固定的 turn/episode/epoch 与幂等键。
2. 由 durable aggregate 负责校验合法转换；actor、CLI/API host 和 UI 只能提供 admission/投递能力或读取投影，不能各自推断业务完成。
3. 明确每次写入后的事件与失败语义；跨存储边界若要求更强恢复保证，应采用 outbox/可重放 receipt 协议，而不是补偿 bool。
4. 逐步移除重复的 task/session 终态推断和 legacy fallback，保留层次间必要但非权威的缓存、锁与通知状态。

目标是**一套协调协议、每类事实一个写入权威、多种执行器与宿主适配**，而不是把所有状态强塞进一个枚举或一个巨大 coordinator。
