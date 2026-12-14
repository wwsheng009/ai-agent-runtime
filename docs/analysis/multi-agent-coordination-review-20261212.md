# 多 Agent 协调架构深度审查（2026-12-12）

**审查快照**：`main` / `7a9005e66a0301e87cc7dfc11567f6d6f052697b`，Windows amd64，Go 1.27.1。本文保留修复前的证据，不表示当前代码仍有这些问题。实施结果见[优化目标与实施记录](../plan/multi-agent-coordination-implementation-20261212.md)。另见[协调契约](../architecture/agent-coordination-contract.md)与[此前的架构审计](agents-architecture-audit-20261212.md)。以下代码位置相对 `backend/`，行号以审查快照为准。

**当前进展**：[第三轮反例与修复后证据](#7-第三轮反例与修复后证据) · [最新验收与未覆盖项](../plan/multi-agent-coordination-implementation-20261212.md#6-第三轮实施与验收)。前两轮的失败记录和数字保留作对照。

## 1. 总体判断

保留 Actor、ReActLoop、Scheduler、Durable Batch/Task、TurnSuspension 单行权威、严格 Join、SQLite CAS、Lease/Fencing、Attention、有界恢复和独立 Team 调度。问题不在缺少状态，而在于**读取模型已部分统一，状态提交却仍接受不同强度的身份证明和交付证据**。已有终态保护甚至会永久保留先写入的错误结果。无需另建一套总状态机。

```text
用户 → Session Actor → ReActLoop → Tool Broker
  ├── Child Session → Supervision Store
  ├── Batch Coordinator → Scheduler → Batch/Task Store
  └── Team Scheduler → Team Store
              ↓
执行事实 ExecutionRecord → ObligationView → TurnSuspension
              ↓
TurnResumeService → CLI/API Host → Session Actor
              ↓
完整结果进入父历史 → Results Receipt → 严格汇合与父 run end
```

子任务终态、恢复请求被接受、结果进入父历史、用户逻辑 turn 最终完成是四个不同事实。通知只提示重查，不授予状态写权限。以下六个 P1 是针对本快照的动态反例，不是将旧审计的已修复项重新列为缺陷。

## 2. 已复现的数据正确性问题

### P1-A：过期 Worker 写入接管者的 Task

真实 SQLite 上，Coordinator A 开始执行后暂停，回拨心跳，执行 stale recovery 恢复为 parked；Coordinator B 带不同 owner/token 接管。依次放行 A 和 B，分别返回 `OLD_RESULT` 和 `NEW_RESULT`。

```text
after stale commit batch=running currentOwnerStillB=true task=succeeded result=OLD_RESULT
after B returned batch=completed task=succeeded result=OLD_RESULT
```

`internal/agent/subagent_batch_coordinator.go:1762–1787,2459–2495,2676–2685,2959–2973` 中心跳持有原凭据，最终 Task 写却可以读取新版本再提交；`internal/subagentbatch/sqlite_store.go:1263–1321` 未在写事务内同步检查原 Batch 执行权。Batch 终态 CAS 检查太晚；B 正确地保留了一个不应存在的终态。需从 claim 成功时固定身份，对开始、进度、绑定、挂起和结果写均做存储级校验，保留取消/恢复的管理路径。

### P1-B：旧分段完成判定关闭新等待（ABA）

在 `TurnResumeService.Complete` 严格检查旧 A 后、实际写入前，通过生产 `persistParkedTurn` 新建同一 session/turn/episode 的 B。A 已消费，B 未消费，park 时间不同。

```text
A version=1 epoch=0; replacement B version=2 epoch=0 consumed=false
after A completion obligations=[batch-new] status=done consumed=true
```

`internal/agent/loop.go:8988–9033,9401–9481` 可重置 epoch；`internal/supervision/turn_resume_service.go:416–489` 到 `internal/subagentbatch/turn_state.go:371–438` 只按局部身份落库，还能直接设置 consumed。不能单靠递增 epoch 修正；应校验判定时的精确分段与版本。参照 `turn_results_consumption.go:71–117`，旧决定只能 CAS miss，不能替代新分段的消费证明。

### P1-C：缺失 ChildSessionID 时跨父会话绑定

Parent-A/Batch-A 与 Parent-B/Batch-B 均有 `review`，仅 B 有已绑定 child 和挂起记录。调用 A 的 `ResumeParkedBatches` 后：

```text
resumed=0 parent-A task bound="subagent_review_batch-B"
```

`internal/agent/scheduler.go:1958–1979` 的 durable ID 包含 batch，但 `turn_child_<taskID>` 不含；`subagent_batch_coordinator.go:1412–1446,1738–1760` 的兼容逻辑全局取首个相同 turn。已证明错误持久绑定，未证明有内容实际跨会话交付。应优先已有可信绑定，缺失时只按精确候选及作用域恢复，无法证明宁可不绑定。

## 3. 已复现的投递与结果问题

### P1-D：API 标记 running，但没有投递

在有有效进程 session lease、真实终态回调与 SQLite store 的条件下，用计数回调观察 `DeliverResume`。直接恢复为对照，事件组先挂起再触发完成。

| 路径 | 状态 | attempt | 实际投递 |
|---|---|---:|---:|
| 直接恢复（两组） | running | 1 | 1 |
| Team 完成事件 | running | 0 | 0 |
| Child 完成事件 | running | 0 | 0 |

`internal/api/runtimeapi/session_team_obligations.go:131–140` 与 `session_runtime_support.go:1363–1374` 先手工构造缺少 InjectResume/Drain 的 host，后调用 `supervision_direct_nudge.go:12–44`。第一次 Nudge 经 `internal/supervision/turn_resume_service.go:238–402` 取得 lease 后空转到 running，第二次跳过。90 秒停滞阈值和 API 约 5 分钟周期扫描可能补救，并非必然永久停滞。建议复用 CLI 的构造模式，区分观察和可投递 host，真实接受才允许推进；不能以更多 Nudge 代替。

### P1-E：Batch 成功结果缺席仍可 ACK

SQLite 中写入无 Artifact 的成功 Task，唯一正文 `ONLY_RESULT_179289`。使用生产 Join、恢复上下文、Prompt、Receipt、消费 CAS 和 Complete，模拟宿主接受；分别正常读取及注入 ListTasks 错误。两组均得到：

```text
allTerminal=true promptCarriesStoredResult=false ready=true receipt=true
after Complete status=done consumed=true
```

`internal/subagentbatch/obligation_view.go:110–133` 偏重错误与取消摘要，`internal/supervision/turn_resume_context.go:104–242` 主要汇总计数及 artifact；`resume_prompt.go:19–45` 对无轻量 child 的 Batch 假定已完整内联。证据只针对该 Prompt，不推断其他渠道一定未读。应物化真实结果或要求原生 wait 完整读取；缺失、截断、读错不签发消费回执。

### P1-F：Team + Batch 全终态仍无法正常结算

生产挂起逻辑将 `[batch-A, team:team-1]` 合入同一分段；Team 用终态 resolver，原生 wait 用可观测 reader。结果：

```text
allTerminal=true ready=false receipt=false
terminal wait readers=[batch] pending=[team:team-1] nativeReceipt=false
after Complete status=parked consumed=false
```

`turn_suspension.go:296–331` 要求 Batch 消费；`resume_cohort.go:26–46` 拒绝混入 Team；`wait_ledger.go:132–155` 正确包含 Team，但 `internal/toolbroker/agent_wait_terminal.go:88–94` 将 Team 当成不支持对象，`agent_wait_receipt.go:119–129` 无法确认整组。应由共享策略区分阻塞集合和结果集合；Team 仍严格汇合，其独立结果不能伪装为普通 child 正文。Attention 不是正常结算的替代品。

## 4. 架构成因与优化顺序

1. **写权限不完整**：读取新快照不能授予旧执行者新权限；提交需要执行凭据或精确分段 CAS。
2. **副作用隐蔽**：观察、租用、投递、记账和公告混在 Nudge 调用链，宿主手工装配容易遗漏能力。CLI/API 应只适配准入与 I/O。
3. **语义重复**：各模块单独解释执行类型、终态和消费资格。先统一集合与物化证据，再整理依赖方向。
4. **Loop 职责过宽**：正常 run end 同时修复历史 turn。保留修复能力，先把写入收回服务/存储边界，再考虑拆分历史扫描。
5. **局部测试不足**：已有 `TestTurnResumeE2E` 模拟 injector 并手动 ACK，不能证明真实回调装配正确。需要真实回调、确定性交错和缺失结果的反向用例。

## 5. 原始验证基线与局限

`internal/subagentbatch`、`internal/supervision` 整包通过；`internal/agent`、`internal/toolbroker`、`internal/api/runtimeapi`、`cmd/aicli/commands` 相关定向测试通过。临时 Go Overlay 的 `TestProbeStaleWorker`、`TestProbeOldDoneAfterFreshPark`、`TestProbeUnboundTaskAcrossParents`、`TestProbeAPI{Team,Child}Nudge`、`TestProbeReceiptBoundaries/{batch,details_error,team_batch}` 按期望正确行为断言，均复现对应缺陷。正式回归入口见实施记录。

`go test -p 1 -vet=off ./internal/architecture -run '^TestArchitectureInvariants$' -count=1 -v -args -arch-strict` 修复前已失败（254 项）。超基线项如下，不能调整基线掩盖问题：

| 规则 | 当前/基线 |
|---|---:|
| A2 义务字符串前缀 | 25/22 |
| A3 跨包状态比较 | 107/82 |
| A5 状态列写入 | 16/10 |
| A7 依赖方向 | 13/6 |
| A8 无引用内部函数 | 2/0 |
| A9 无类型字符串常量 | 474/463 |

未据此推断生产发生率或跨库 exactly-once。审查阶段未做全仓测试、Race Detector、真实多进程崩溃恢复、真实模型端到端测试。所有交错在测试库构造，不操作现场数据。

## 6. 第二轮反例与修复后证据

本节记录第一轮之后继续检查的边界，不改写前五节的原始快照。重点是**做决定时读到的事实，能否支撑稍后发生的写入**。

| 反例 | 修复后的判据与回归 |
|---|---|
| 扫描器判断 orphan 后，另一执行者已 park；或者 child 在 readiness 与接管之间重挂。两种写入都不一定改变 Batch 版本。 | `RecoverySnapshot` 将执行身份、任务版本集合和已观察的 child 分段（包括已绑定但记录不存在）带入写事务复核。`TestStaleOrphanRejectsConcurrentPark`、`TestResumeClaimRejectsChildSegmentChange` 要求旧决定失效。清租不代表普通调用者获得写权限，`TestExecutionClaimGuardsAllTaskWrites` 覆盖单写、批写及结果写。 |
| 新 episode 可以复用旧 epoch；按 epoch 确认会替换掉新一轮的待消费状态。 | `TestTurnStateEpochOnlyReceiptCannotConsumeReplacement` 验证弱接口拒绝写入。两宿主 E2E 以实际投递捕获的 episode 与分段身份确认，使用文件 SQLite；只改测试存储，不放宽 durable 要求。 |
| Scheduler 可把空报告记成成功，或把只带会话 ID 的失败当成有部分成果。 | `TestSchedulerEmptyOutputSettlesAsFailure`、`TestBatchFailedReportNeedsRealBody` 校验生产与消费共用的正文判据。失败诊断保留，但不能代替成果。 |
| 父历史已接受，随后请求被取消。仅在写入前检查 `ctx.Err()` 不能覆盖写入途中取消；计费或消费回执丢失会导致重复恢复。 | `TestNudgeAcceptedSettlementSurvivesCancellationAndExpiry` 模拟过期回收；`TestChildWaitReceiptCancellationDuringCAS` 在历史提交回调之后、转发到文件 SQLite 之前取消父请求，检查独立截止时间、上下文值及实际消费位。未提交、正文不完整和旧分段仍拒绝确认。 |
| API 查错租约库，或把空闲时释放租约误判为外部占有。事件又可能先于父 Actor 释放执行槽。 | `TestAPIDurableResumeLeaseAndTeamOwnership`、`TestAPIDeferredResume*` 覆盖权威库、本进程、空闲、外部占有、释放信号和替换分段。父忙不收费，释放后重查原分段，不需要测试手动再发一次事件。真实 Actor 负责释放，恢复投递由测试 dispatcher 接受。 |
| resolver 返回别的 Team 或 Lead；若仅按终态判断，可能让错误父会话收到结果或异常提示。 | `TestTeamJoinAndWaitRejectMismatchedExecution`、`TestForeignTeamCannotWakeParentOrCompleteProjection` 与两宿主身份测试覆盖 Join、读取和路由。API 用独立已就绪 Batch 作对照：错误事件零投递，正确 nudge 可投一次。旧 resolver 只提供状态时不能称为身份已核实。 |

**原扫描测试为何未暴露问题。** 过去无租约即拒绝，只有监督库和 BatchStore、没有父 Actor 的夹具从未走到投递。允许空闲会话尝试准入后，两项测试才暴露 `parent actor not found`。现在一项显式让另一个 PID 持租，检查零投递、零尝试和延迟重查；另一项先断言缺少 Actor 时失败且保留挂起，再接入接收端，确认同一分段只接受一次、转 `running` 但未消费。生产错误没有被改成成功。

**关键通知的重复写与取消窗口。** 原扫描回调和扫描器各写一次 `notified_seq`，只查最终列值看不出重复。API、CLI 的 `CriticalDeliveryMarksOnlyAcceptedFallback` 在真实存储前计数，区分拒绝、接受后报错及接受后取消，再执行两次扫描。共享 SQLite 测试还在投递期间更新同一通知：旧版本已确认，较新版本仍待投递。这里保护的是一次接受的写入路径，不是跨进程互斥；宿主已接受但标记写入失败时仍可能重放。

**Windows 后台库重开。** `TestRuntimeServerHandlerReadsSharedBackgroundStoreFromConfig` 原样运行 10 次，1 次在清理 `background.sqlite` 时失败。仓库外 overlay 在创建和移交 manager 时记录实例、库路径和调用栈。另跑 20 次，20 个库共创建 39 个 manager，关闭 20 个；19 次额外创建均来自 `Reconciler.RunLoop → sweepTurnResumes → turnResumeHost → obligationResolvers → backgroundJobObligationResolver`。原 manager 的 `Close` 已成功，问题在于测试直接拆掉存储，却没有先停止对账循环。即使没有待结算的 job，扫描装配也会触发新 manager 的启动恢复。

修复后使用 `CloseSessionHub` 的停止顺序，空扫描不再创建 manager，关闭后禁止重新安装。两项新增测试先在旧实现失败，再验证空扫描、实际 job 读取、`JobStoreDurable()` 与迟到调用。重跑相同追踪，20 个不同库各一次创建、一次成功关闭，扫描栈创建数为 0。核对按库路径与实例配对；跨测试仅按 Handler 指针计数会将 Go 地址复用误报为重开。未增加删除重试、放宽断言或延长超时。

**同一条取消事件被判成两种结局。** 现场整组读取报 `terminal wait: completion status does not match lifecycle`。其中一个已关闭的 child 在邮箱中为 `failed`，错误是 `context canceled`，生命周期却记录为中断。Actor 发布的 `status` 动态类型是 `chat.SessionStatus`，JSON 重放后才是 `string`。原分类器仅断言 `string`，实时路径因而落到 `success=false` 的失败分支。重放识别出 `stopped` 后，生命周期更新为取消，但稳定 ID 去重保留了原来的失败消息。

两项新回归先在旧实现上验证了三个失败点：CLI 对同一事件先实时处理再重放，严格读取器复现上述冲突；API 实时路径得到 `failed` 而非 `canceled`；API 启动重放丢弃了邮箱返回值，`ResultRef` 为空。此外，两宿主均漏传 Actor 已生成的部分产出。

修复在写入端统一分类和字段白名单，API 重放把实际邮箱消息 ID 传给生命周期投影。`TestLocalStoppedChildCompletionEvidence` 断言去重后恰有一条消息，`TestAPIStoppedChildCompletionEvidence` 分别走实时总线和启动恢复。两者均由 `ReadAgentSessionCompletion` 校验引用并读回摘要、来源、步数和“非成功证明”说明。**修复防止新写入发生分歧，不自动迁移旧数据。**

第四轮针对现场冲突增加了只读兼容读取：当精确 `ResultRef`、邮箱 `event_seq`、原始
`session_end(stopped, success=false)`、父子身份、时间、delivery key，以及连续的
`agent_failed → agent_interrupted` 生命周期行全部吻合时，读取器才将旧行解释为同一
次停止事件，并继续标记 `unavailable`。任何一项缺失仍拒绝消费。`TestLocalTerminalWaitLegacyStoppedReplay`
用文件 SQLite 复现混合义务 Join；定向 toolbroker/API/CLI 回归通过。该分支不改写现场
记录，也不把部分产出称作成功。

**Team 启动时重复解析目录。** 两次 API 整包均在等待 provider 启动的 5 秒断言失败。对未修改的 `TestTeamRunStartAPISupervisesProjectedTaskThroughOutcomeAndSummary` 用 `go test -trace` 连跑 3 次，再用 `go tool trace -pprof=syscall` 按调用栈统计。`TriggerTask → SessionHub.GetOrCreate → buildSessionActor → applyAgentHooks → workspaceFolderTrust → foldertrust.Resolve` 在首次调用 provider 之前执行。该环境没有开启目录信任功能，`Decide` 的结果不依赖注册表，原 `Resolve` 却仍加载注册表，`Store.IsTrusted` 逐项解析路径及符号链接。

| 三次定向运行 | 优化前 | 优化后 |
|---|---:|---:|
| 单次测试墙钟耗时（秒） | 2.48、2.76、3.01 | 0.80、0.35、0.44 |
| `buildSessionActor` 累计系统调用等待 | 6,187.56 ms | 122.02 ms |
| `foldertrust.Resolve` 累计系统调用等待 | 6,069.48 ms | 6.26 ms |

调用栈耗时相互包含，不相加，也不是 provider 首次启动时间。新回归 `TestResolveFeatureOffDoesNotWaitForStore` 持有注入的注册表锁，旧实现 5 秒后失败；修复后不需要等待锁。关闭分支仍用 `Decide` 和 `ProjectScopeAllowed` 得出结论，并返回工作区、项目配置种类与注册表路径；开启分支仍读取决定，不缓存授权。没有修改 Team 测试、延长超时或切换功能开关。定向追踪证明这条路径有额外开销，不证明它是两次整包超时的唯一原因。

优化后重跑 API 整包，1,169 项全部通过，未跳过测试。原来超时的 Team 集成测试用时 0.95 s，未再触发 5 秒断言。复测范围、仍未通过的检查与未覆盖项见[第二轮实施与验收](../plan/multi-agent-coordination-implementation-20261212.md#5-第二轮实施与验收)。

## 7. 第三轮反例与修复后证据

### 7.1 哪些结果还欠交付

最小反例是一个已经退出的 required job，没有 Batch 或 child。旧路径把「没有子任务结果」当成「没有任何结果」，既能直接写 `done`，又能在下一次派发时丢掉未读作业。`TestSettlementRequiredJobCannotBeTriviallyConsumed`、`TestTurnResumeCompleteRequiredJobNeedsReceipt`、`TestParkBackgroundJobCarriesUnreadOutputIntoNextDispatch` 分别在存储、恢复服务和父循环复现，修复后均通过。现在先检查严格 Join，再按 `RequiresResultReceipt()` 检查正文交付。Team 参与前者，按独立协议交付；detached 和 explicit_followup 不加入必等集合。

**版本号正确也可能拿错输入。** 从同一持久行复制局部投影，删除作业或改为 detached，并不改变版本。写 `done` 时，SQLite 现在额外比对与挂起写入器同编码的义务和策略 JSON。删项、降级、仅在内存设消费位均不能改变持久行；实际消费 CAS 后用新快照可以完成。`TestTurnSuspensionDropsLegacyColumns` 还对升级夹具执行完成并读回审计行：仍有 `batch-v13`、状态为 `done`、消费位为真、epoch 不变、version 加一。这不证明任意手写的非规范 JSON 均可迁移。

### 7.2 一次挂起不是一次消费

以下回归使用文件 SQLite，比较写入后重读的记录和旧回执实际命中的行，而不是只看写入函数是否返回成功。

| 反例与修复前结果 | 修复后应满足的约束 |
|---|---|
| `TestParkFencesChangedReceiptCohort` 的 `merge`、`replace`、`policy`、`copied_ack` 失败。相同 episode 和挂起时间不保证仍是同一批工作。 | 写事务内比较合并后各 ID 的有效策略。集合或有效策略改变时隔离旧 epoch、旧 attention 回执和旧消费位，给新工作独立预算。`advanced` 不重复计数，`retry` 不退回旧计数。 |
| `TestNewParkCannotSupplyResultReceipt` 的增量和版本化首次写入都能携带 `ResultsConsumed=true`，未交付便得到 `done`。 | 两种首次写入均清除消费位。需要「已消费旧段」的夹具先落库，再用精确身份执行消费 CAS，不能用初始化字段代签。 |
| `TestParkExplicitRequiredOverridesDetached` 在 `merge`、`append` 得到 `[batch]` 而非 `[batch, job:j]`，`replace` 正常。 | 缺省与显式 required 含义不同。前者保留旧声明；后者撤销旧例外。增量先合并再省略默认值，追加时比较有效策略。 |
| `TestParkUnchangedCohortBudget/generation_only` 仅推进 generation 就把已用 3 次变成 0。 | 单改 generation、重排 ID、补写默认值均不给新预算。同一 ID 重新派工同时推进 epoch 和 generation；已消费后仅要求重交付则隔离旧回执，不返还预算。 |

四组共 15 个子场景均已通过。**分段隔离与版本 CAS 用途不同**：新 episode 或新 `parked_at` 可复用 epoch；消费凭据必须包含完整分段身份。增量写入不向调用方颁发新 version，改走版本化替换前必须重读。

### 7.3 已读完整日志，仍不一定能确认交付

从作业到父历史有三处会丢正文，各自需要反例：

1. **读取。** `TestTerminalJobPagedReceipt` 检查跨页的排空证据、偏移、重叠字节和最终身份。每页 16 KiB，另读一个前瞻字节；只有稳定的版本化输出排空记录才能拼页。拼接后再校验 UTF-8，避免将跨页字符误判成坏数据。单作业原始正文最多 64 KiB。
2. **渲染。** `TestTerminalWaitPagedJobHistory` 覆盖不足一页、多页、写入失败和 `escaped_over_budget`。哪怕所有字节都已读出，JSON 转义、包装和同组结果也可能让最终呈现超过整组 64 KiB 预算。折叠后不能确认；多次独立 `job_output` 没有整组身份，也不能拼成回执。
3. **持久化。** 内存更新、无目标的 checkpoint、只写元数据的成功回调，都曾不足以区分「已接受请求」和「正文已落盘」。Actor 与 API 现在在写前固定工具组和各消息身份，写后从规范历史独立读回。`TestAgentChatPagedWaitSQLiteReceipt` 比较成功、写失败、缺提交端口；`TestSessionActorReceipt*` 覆盖文件重载、SQLite 重开、伪持久化目标和懒加载锁竞争。持锁时取消或 50 ms 截止返回错误，释放锁后可正常提交，关闭后拒绝。普通 checkpoint 不必多读一次。

**现场存量组尚未取得真实消费凭据。** 兼容分支已在临时文件库验证同类冲突可被严格识别并安全读取，但没有把本次测试结果、单项检查或通知确认当作现场
`subagent_wait` 的消费。真实宿主仍需在不改写现场记录的前提下成功完成整组读取，之后才能关闭
该历史义务；若现场行缺少任一精确证据，仍应保持阻塞。

### 7.4 恢复和进程退出分别能证明什么

- `TestTurnResumeAfterProcessExit` 让写进程在取得租约、投递回执提交后、进入 running 后分别 `os.Exit(77)`，再由父进程重开文件库。三次的 attempt 分别为 `0 → 1`、`1 → 1`、`1 → 2`；仅最后一项重开分段。第二次扫描不再投递，旧决策、旧租约或旧分段回执不能改变恢复后的记录。这里使用测试投递端，未模拟断电，也未证明模型副作用只执行一次。
- Windows 上，`TestDetachedPosixRunnerTerminateKillsWholeTree` 在一次 5 连跑中失败 1 次：Bash 后代仍更新活性文件。修复分别处理检查通知误撤最大运行期限、启动回写覆盖取消、接管进程树的身份与退出确认。对正在退出的进程，只在原句柄上限时确认，不将拒绝访问视为成功。相关 5 项测试随后各通过 25 次；不能外推为所有权限、PID 复用及快照竞态均已覆盖。

测试命令、包级统计、架构门禁和剩余风险见[第三轮实施与验收](../plan/multi-agent-coordination-implementation-20261212.md#6-第三轮实施与验收)。

### 7.5 Team 首次启动的 owner lease advisory-read 竞态

第三轮整包之后，对原先偶发的
`TestTeamRunStartAPISupervisesProjectedTaskThroughOutcomeAndSummary` 失败继续做了窄化
分析。失败观察点不是 Team 终态或父历史消费，而是
`team_run_start_integration_test.go:170` 在窗口内没有看到 projected task 进入真实
runtime session/provider。Supervisor 的启动前检查链为：

```text
reconcile → TeamOwnerAllowed → GetOrchestratorLease → RunWithWake
```

`TeamOwnerAllowed` 的 lease 读取只是 advisory read。SQLite 在其他连接短暂持有锁时，
读取可能返回 `database is locked`；旧实现把所有读取错误都解释成“不允许启动”，因此
直接跳过 `RunWithWake`。这不是安全地拒绝第二个 owner，而是把一个尚未得出结论的
观察失败变成了调度抑制；active Team 只能等下一次扫描，恰好落入 provider 启动断言的
时间窗口。

当前最小修复在 `internal/runtimehost/team_owner.go`：

- 正常读到有效 foreign lease 仍拒绝，过期/空 lease 仍允许继续竞争；
- 只有 `team.IsSQLiteLockError` 识别的瞬时 SQLite 锁允许继续进入
  `Orchestrator.RunWithWake`；
- `RunWithWake` 的 durable acquire/renew 和 owner token fencing 不变，advisory read
  不授予 ownership；
- 权限错误等非瞬时读取错误仍 fail-closed，避免以未知状态启动第二个 owner。

`TestTeamOwnerAllowedDelegatesTransientSQLiteLocksToAuthoritativeAcquire` 对
`database is locked` 和 `permission denied` 做了正反断言，
`TestTeamOwnerAllowedFencesLiveLease` 保留有效 lease 围栏。修复后的专项 TeamRun
provider 测试连续 50 次通过（32.340 s）；随后 `runtimehost`、
`teamsupervisor`、`team`、`runtimeapi` 组合回归全部通过，`runtimeapi` 整包用时
183.359 s。严格架构门禁重新运行退出 0，9 条规则全部通过。该证据支持“消除了这条
advisory read 抑制路径”的结论，不支持把一次进程内测试外推为跨进程 exactly-once，
也不证明其他 provider、权限或物理故障窗口均已覆盖。

历史的整包失败记录仍保留用于说明问题如何被发现；当前回归通过不改写历史日志，也不
构成现场存量 `subagent_wait` 的真实消费凭据。现场 SQLite 未写入，真实整组读取仍需
由宿主在不改写现场记录的前提下完成后才能解除该义务。
