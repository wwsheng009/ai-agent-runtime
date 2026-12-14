# 多 Agent 协调优化目标与实施记录（2026-12-12）

依据：[六项 P1 审查与修复前证据](../analysis/multi-agent-coordination-review-20261212.md) · [协调契约](../architecture/agent-coordination-contract.md)。基线 `7a9005e6`。本文是实施和验证状态入口，不改写原始反例。

**当前状态见[第三轮实施与验收](#6-第三轮实施与验收)**；§4、§5 是前两轮当时的实现和测试记录，不作为最新验收结论。

## 1. 目标与边界

保留独立执行器、Actor、单行 TurnSuspension 与既有 CAS / lease 机制，让同一事实只能凭同一协议推进。不新增并行状态机，不靠定时器掩盖丢投递，不降低 strict join，不重置预算，不修改架构基线。优先修改提交点与调用者，结构拆包晚于正确性。

| 契约 | 权威与约束 | 失败语义 |
|---|---|---|
| ExecutionClaim | 从取得执行权起固定 batch、owner、token；SQLite 在 Task 写入事务内核验，另保留取消/恢复的受限管理路径 | 失效不能写进度、绑定、状态或结果，也不能发虚假终态 |
| SettlementSnapshot | 完成与重挂起在严格判定后使用同一 session、turn、episode、park 时间、epoch、version 的快照 CAS；消费另按分段身份 | 冲突无副作用，不读取新代替旧决定，不代签消费 |
| DeliveryReceipt | CLI/API 共用服务；完整宿主具备准入和实际投递能力。先确认接受，再按已有 receipt 计费、公告、推进 | 无能力/忙/拒绝不变成 running；已接受后的记账错误不立即重投 |
| ResultReceipt | 从精确分段推导阻塞集合与待交付结果；只在完整结果进入父历史后确认；Team 独立结算语义 | 缺失、截断、读错、身份失配不得 ACK；允许诊断恢复或完整原生 wait |

## 2. 施工顺序与验收矩阵

先将外部 overlay 反例固化为包内测试。分支按文件边界独立实施，集成时按以下依赖验收：

| 阶段 | 项 | 主要修改边界 | 验收条件 |
|---|---|---|---|
| 1 | A | Coordinator → Task store | 旧 A 在 B 接管后迟到，B 的 Task 不变且最终只有新结果；当前 owner、取消、park、stale recovery 正常 |
| 1 | B | TurnResumeService.Complete → TurnStateStore | 完成判定与写入间真实插入新分段，确认拦截被调用；同 epoch 下新义务仍未消费、未完成；正常完成和重挂起不回归 |
| 1 | C | Coordinator 的 parked child 查找 | 同名任务不跨父会话；精确候选及已绑定记录仍可恢复，不明作用域不猜测 |
| 1 | E | ResumeContext → Prompt → Receipt | 成功正文必须可见才 ACK，否则显式引导完整 wait；详情读错、遗漏或截断不消费 |
| 2 | D | API 事件、恢复宿主、服务投递边界 | Team/Child 真实回调及对照组均投递一次；无 injector、拒绝、重复回调、接受后错误与忙父不破坏预算和准入 |
| 3 | F | 统一结果集合 → 自动恢复与原生 wait | 混合 Batch/Child/Team/Job 有合法关闭路径；Team 未完成仍阻塞，不伪造 Team 结果；保留 detached、explicit-followup、job 兼容行为 |
| 4 | 集成 | 收窄上述入口职责，保留历史修复 | 新增反例与既有六包回归、严格架构差异、工作区检查；同步契约与剩余风险 |

## 3. 验证与回退

在 `backend/` 下，Windows Bash 用 `export GOMAXPROCS=2 GOMEMLIMIT=900MiB`，`go test -p 1 -vet=off ... -count=1`，优先针对确定性交错，再扩至六包。严格检查用 `go test -p 1 -vet=off ./internal/architecture -run '^TestArchitectureInvariants$' -count=1 -v -args -arch-strict`，与审查基线逐类比对。仓库根执行 `git diff --check` 和 `git status --short`。

不修改现场库或重置历史状态；兼容已有 durable 记录，旧接口不能降级绕过执行或完成围栏。若验证不通过，按受影响的契约回退对应代码并保持可恢复/未确认状态，不写补偿性成功。真实崩溃、跨库原子性及模型端到端不由单进程 fixture 证明。

## 4. 实施记录

已核对基线、既有工作区改动与三份外部探针。先保留审查快照和验收矩阵，再将反例转成包内回归测试。以下路径相对 `backend/`；实现未引入新的数据表，也没有重置既有任务状态或预算。

### 4.1 六项修复与回归入口

| 项 | 落地位置与效果 | 回归测试（通过） |
|---|---|---|
| A | `internal/agent/subagent_batch_coordinator.go` 在准入时固定执行身份。`internal/subagentbatch/{execution_claim,sqlite_store}.go` 在写事务内核对 owner 和 token；`execution_recovery.go` 按批次和全部任务版本原子撤销旧执行权。终态事件等批次提交成功后发布。 | `TestSubagentBatchStaleWorkerAfterParkedTakeover`、`TestSubagentBatchSameOwnerRotationAtTaskWrite`、`TestExecutionClaimGuardsAllTaskWrites`、`TestExecutionClaimStaleRecoveryChecksWholeSnapshot` |
| B | `internal/agent/loop.go` 将实际判定记录交给 `internal/supervision/turn_resume_service.go` 的 `CompleteRecord`。`internal/subagentbatch/{settlement_snapshot,turn_state}.go` 将完成、重挂起与当时非 child 的自动消费收束为快照 CAS，通过 `RETURNING` 返回本次写入结果。第三轮已排除 required job 的自动消费。 | `TestTurnSettlementCannotCloseReplacementSegment`：`complete` 在写前插入同 epoch 新段，`repark` 在写前插入消费 ACK；两种旧决定均不能覆盖新事实。 |
| C | `internal/agent/subagent_batch_coordinator.go` 先用已绑定子会话；未绑定时只查 batch + task 派生的持久候选，校验 turn、episode 与作用域。扫描只读，取得恢复执行权后才回填。 | `TestSubagentBatchUnboundTaskAcrossParents`、`TestSubagentBatchParkedChildScope`（同父不同批、错误根、错误 episode、精确候选、已绑定旧会话） |
| D | `internal/api/runtimeapi/supervision_direct_nudge.go` 统一构建 `turnResumeHost`；Team、轻量 child、Batch 投影及恢复走同一准入和投递路径。`internal/supervision/turn_resume_service.go` 区分未接受、已接受和接受后记账失败。 | `TestAPITeamEventDeliversResumeOnce`、`TestAPIChildEventDeliversResumeOnce`：重复事件仍只接受一次，`Attempt=1`。另有 `TestNudgeWithoutInjectorCannotMarkSettlementRunning`、`TestNudgeInjectErrorLeavesTurnParked`、`TestNudgeAcceptedMarkerFailureDoesNotRedeliver`。 |
| E | `internal/subagentbatch/result_cohort.go` 核验完整任务账本并序列化正文。`internal/supervision/{turn_resume_context,resume_batch_results,resume_context,resume_prompt}.go` 只为真正进入 prompt 的、与当前分段匹配的结果生成回执。CLI/API 的 `chat_actor_terminal_wait.go`、`session_agent_terminal_wait.go` 同样核验父会话与任务结果。 | `TestTurnBatchResultsRequireDeliveredBody/{batch,details_error}`、`TestTurnResumeContextCarriesSettledBatchResults`、`TestTurnResumeContextOversizePacketNeedsWait`、`TestCompleteTaskResultsRequiresWholeLedger` |
| F | `internal/subagentbatch/{turn_suspension,wait_ledger}.go` 区分 required 义务和结果集合。`internal/supervision/resume_cohort.go` 与 `internal/toolbroker/agent_wait_{terminal,receipt}.go` 保留 Team 的严格终态检查和完整分段身份，仅从 child 结果读取中排除 Team。 | `TestTurnBatchResultsRequireDeliveredBody/{team_batch,team_wait}`、`TestAgentWaitReceiptSeparatesTeamJoinFromChildResults`（Team 缺失、未终态、错绑均不签发）、`TestTerminalWaitMixedResultsReleaseTurn` |

### 4.2 兼容与降级

- 父忙、没有 injector 或只有 drain 提示时保留等待记录，不写 `running`，不扣预算。扫描将已汇合但暂不能投递的记录计入 `Retained`，不计入已安排投递。未接受时释放 lease；已接受后的错误保留投递事实，避免立即重投。
- 自动内联 Batch 与轻量 child 的正文总预算为 4,000 个 Unicode 码点。超限、截断、详情读取失败、缺少有效正文或混有 required job 时，引导原生 `subagent_wait` 读取整组；不能以计数、引用或部分正文代签。没有结果的已取消任务可由原生路径说明未产出。
- 空批次立即返回 `inspect`。直接查询缺少 capsule 的旧任务时，`internal/toolbroker/agent_wait_flow.go` 保留可见状态，但不保留物化集合或回执。`TestLocalAgentSnapshotFallsBackToBatchTaskRow` 同时验证状态可见和不可签发回执。
- 无法验证旧记录的执行归属、子会话或结果时不做猜测性修复。严格汇合不依赖 UI 状态；第一轮单独的 Team 或 job 沿用原来的非 child 结束策略。第三轮已区分 Team 的独立交付和 required job 的正文回执，见 §6。

### 4.3 验证方法与结果

Windows amd64、Go 1.27.1。在 `backend/` 下分组执行，避免把定向复测与整包结果混为一谈：

```bash
export GOMAXPROCS=2 GOMEMLIMIT=900MiB
go test -p 1 -vet=off ./internal/subagentbatch ./internal/supervision ./internal/agent ./internal/toolbroker -count=1 -timeout=600s
go test -p 1 -vet=off ./cmd/aicli/commands -count=1 -timeout=1200s -v
go test -p 1 -vet=off ./internal/api/runtimeapi -count=1 -timeout=1200s -v
```

- **专项回归通过**：六包共 22 个顶层测试各运行 3 次，66 次均通过（不另计子用例）。覆盖表中 A～F、拒绝/接受后错误、空批次、旧任务观察、延迟投递的扫描统计。
- **取消批次后复核**：`worker-claim`、`turn-snapshot`、`api-delivery` 三个子任务均已取消，批次成功数为 0。直接核对共享工作区的执行权校验、分段快照和 API 投递代码后，按前三轮日志中的 22 个测试名精确筛选，在六包中以 `-count=1` 重跑，22/22 通过。四轮累计 88/88；此轮不包含下述 API 整包失败的两项测试。
- **五包整包通过**：`subagentbatch` 7.936 s、`supervision` 7.316 s、`agent` 34.159 s、`toolbroker` 43.750 s、`cmd/aicli/commands` 308.012 s。
- **API 定向复测通过**：22 个顶层测试，7.281 s，含 Team/Child 事件、等待账本、恢复准入、终态读取、扫描，以及下述两项有间歇性失败的测试。此结果不替代整包验收。
- **API 整包未通过**：最终一次 `internal/api/runtimeapi` 用时 680.712 s，失败两项。`TestRuntimeServerHandlerReadsSharedBackgroundStoreFromConfig` 在 Windows 清理临时目录时，`background.sqlite` 仍被占用；`TestTeamRunStartAPISupervisesProjectedTaskThroughOutcomeAndSummary` 在 5 秒内未观察到 provider 启动（`team_run_start_integration_test.go:170`）。两项在上述定向复测分别用时 0.19 s 和 3.28 s，均通过。未证实失败与本次改动无关，不能按历史问题豁免。后续应分别追踪后台存储关闭时序和 Team 从调度到 provider 的耗时，保留原断言。

### 4.4 严格架构门禁

按 §3 的命令复查。使用 `git archive 7a9005e6` 导出门禁扫描的八个源码目录，以 `ARCH_ROOT` 指向仓库外的原始快照，再清除该变量扫描工作区。两次命令均退出 1，均报 **254 项**，不能计为通过。门禁计数包含定位和提示行，不是下表各规则原始命中数的合计。

| 规则 | 允许基线 | 原始快照 | 实施后 | 变化 |
|---|---:|---:|---:|---:|
| A2 义务身份字符串分派 | 22 | 25 | 24 | −1 |
| A3 跨包状态比较 | 82 | 107 | 104 | −3 |
| A5 状态列写入 | 10 | 16 | 16 | 0 |
| A7 依赖方向 | 6 | 13 | 13 | 0 |
| A8 无引用内部函数 | 0 | 2 | 2 | 0 |
| A9 无类型字符串常量 | 463 | 474 | 474 | 0 |

以上各规则均未增长。对两份输出中 `新增:` 定位行去行号排序后比较，无差异。未改动 `arch_baseline.json`。完整架构债务收敛须独立验收；本次不将门禁失败标为绿灯。

### 4.5 交付边界

六项 P1 均已实施并通过专项回归，但 API 整包和严格架构门禁未通过，尚不能据此判定可发布。已同步[协调契约](../architecture/agent-coordination-contract.md)，本次 Go 文件 `gofmt -l` 无输出，`git diff --check` 通过。保留原有工作区改动，未提交。

未运行全仓测试、Race Detector、真实多进程断电/崩溃恢复或真实模型端到端测试；单进程 SQLite 交错和注入式投递测试不能证明跨库 exactly-once。若存量任务缺少可验证正文或绑定，仍需通过诊断路径处理，不能手动补写成功或消费位来消除挂起。

## 5. 第二轮实施与验收

本节是 §4 之后的增量，不覆盖第一轮结果。环境为 Windows amd64、Go 1.27.1。`backend/` 下用 `GOMAXPROCS=2 GOMEMLIMIT=820MiB`、`go test -p 1 -vet=off`，除重复测试外均指定 `-count=1`。反例及回归定位见[审查记录 §6](../analysis/multi-agent-coordination-review-20261212.md#6-第二轮反例与修复后证据)。

### 5.1 第二轮修复范围

| 边界 | 实际变化 |
|---|---|
| 执行权与子会话（A、C） | `RecoverySnapshot` 固定执行身份、批次和所有任务版本、已观察的 child 分段及已绑定记录不存在的事实。SQLite 写事务复核后才可接管或判 orphan；清租后普通单写、批写、结果写仍需 claim，不能靠读取新状态替旧决定授权。 |
| 精确消费与取消（B） | 旧的 epoch-only ACK 拒绝写入。API/CLI 用实际接受的 episode 与 `SettlementIdentity()` 确认。投递已接受或父历史已提交后，`AcceptedReceiptContext` 为回执、状态或水位写入提供独立的 5 秒预算，不改变准入、投递和执行的取消语义。 |
| 投递与补投（D） | API 使用独立的权威租约库；空闲可尝试准入，外部持有、读错或父 Actor 忙均不能投递。按 session、turn、完整分段身份合并提示，每 Handler 最多 64 段，每段最多 12 次，退避 1.5～60 秒。释放信号可提前触发；每次限 15 秒，重读分段、重做严格 Join、准入和租约，替换即停。 |
| 关键通知（D） | 直接调用由宿主确认，周期扫描由共享扫描器确认，均只标记实际接受的 `notification_id + event_seq`。接受后取消或返回错误仍尝试确认，取消后不再处理下一条。通知扫描不再另开分段补投。 |
| 正文与混合义务（E、F） | Scheduler、Coordinator 与读取方共用 `TaskResult.HasBody()`：空成功改判失败，失败仅有会话 ID、引用或诊断不能算部分成果。Team 类型、ID、Lead 明确错属时不结算、不发异常提示；事件路由也检查实际 Team ID。旧 resolver 只返回状态不等同于身份已验证。 |
| API 关闭顺序 | `apiBackgroundJobResolver` 延迟到实际读取 job 或检查持久性时才取共享 manager，保留 `JobStoreDurable()`。空账本扫描不启动调度器。持久化测试先经 `CloseSessionHub` 停止对账循环，再释放存储；对账循环和 manager 的安装均在锁内检查关闭状态。 |
| 轻量子会话终态 | CLI/API 通过 `chat.ChildCompletionStatus` 统一实时 `SessionStatus` 和重放字符串，明确停止优先于 `success=false`。两宿主传递 `partial_summary`、`partial_source`、`partial_steps`，API 重放将已落库的邮箱消息 ID 传入 `CompletionRef`。部分产出不算成功，读取端仍校验精确引用和状态。 |
| Team 启动 | 目录信任功能关闭时，`internal/foldertrust/resolve.go` 不再加载注册表或解析每个历史目录，保留 `Decide` 决策、配置种类、路径和来源。功能开启时仍按原规则读取、授权与拒绝。未改 Team 集成测试或其 5 秒超时。 |

### 5.2 定向回归和恢复 E2E

第一批扩展专项 87 项通过。加入两项后台库生命周期回归后，在六包重跑，**89/89 个顶层测试通过**。统计按包和测试名去重，不另计子用例；原 22 项与三个 `TestTurnResumeE2E` 已含在内。

| 包 | 初次扩展 | 加入关闭回归后 |
|---|---:|---:|
| `cmd/aicli/commands` | 20 | 20 |
| `internal/agent` | 18 | 18 |
| `internal/api/runtimeapi` | 29 | 31 |
| `internal/subagentbatch` | 3 | 3 |
| `internal/supervision` | 16 | 16 |
| `internal/toolbroker` | 1 | 1 |

- 恢复 E2E 分别位于 Agent、API 和 CLI。两宿主使用文件 SQLite 和实际投递记录，不用内存库绕过持久化条件。
- `TestAPIDeferredResume*` 连续 3 轮通过。真实 Actor 与运行期租约释放后自动重查，测试没有手动再次 nudge；接收端是 dispatcher 测试替身，不是第二次真实模型调用。
- API 对账、持久化、后台事件、关闭和 Team 启动另选 20 项通过，不与上表叠加计数。第一轮 API 整包失败的两项、两项新回归与显式共享库读取共 5 项另跑 3 轮，15/15 通过。
- 子会话取消修复后，六包 **89/89**、上述 API 宿主 **20/20** 和 `TestAuditDurableAPIResume` 均重跑通过。另跑终态、重放、邮箱和部分产出专项，**26/26** 通过（API 7、CLI 9、toolbroker 4、chat 6）。两项新增回归 `TestAPIStoppedChildCompletionEvidence` 和 `TestLocalStoppedChildCompletionEvidence` 各再跑 3 次，全部通过。各组独立统计。
- `TestResolveFeatureOffDoesNotWaitForStore` 在旧实现上因等待注册表锁而失败。修复后 `go test -p 1 ./internal/foldertrust -count=3` 通过（10 项 × 3）；API、runtimeserver 和 CLI 的信任、配置及 hooks 相关测试分别通过 8、4、10 项。相同 `-trace -count=3` 下，Team 启动集成测试中位耗时从 2.76 s 降至 0.44 s；仅代表本机三次定向样本。
- 目录信任优化后，六包协调专项 **89/89**、API 宿主专项 **20/20** 和独立审计 `TestAuditDurableAPIResume` 再次通过。

### 5.3 核心整包及独立审计

- 五个核心包整包通过：`internal/subagentbatch` 5.387 s、`internal/supervision` 4.833 s、`internal/agent` 32.900 s、`internal/toolbroker` 74.262 s、`internal/runtimehost` 0.471 s。该组不含 API、CLI 或 background 整包。
- 仓库外 Go overlay 审计 8 项通过：旧 epoch ACK、Team 错属、仅会话 ID 的失败、child 分段变化、park 后旧 orphan 决定、空正文、接受后取消、清租后无权写入。另有 `TestAuditDurableAPIResume` 通过，后台库修复后再次通过：本进程、已释放、共享库对照各接受一次，错属 Lead 零次且 `Attempt=0`。

### 5.4 严格架构门禁

子会话取消修复和目录信任优化后，按 §3 清除 `ARCH_ROOT` 再跑严格检查，退出 1，仍报告 **250 项**，原始快照及第一轮为 254 项。下表是规则命中数，不应相加作为门禁报告项数。未改 `arch_baseline.json`。

| 规则 | 允许基线 | 原始快照 | 第一轮 | 第二轮 |
|---|---:|---:|---:|---:|
| A2 | 22 | 25 | 24 | 24 |
| A3 | 82 | 107 | 104 | 103 |
| A5 | 10 | 16 | 16 | 16 |
| A7 | 6 | 13 | 13 | 13 |
| A8 | 0 | 2 | 2 | 0（不再上报） |
| A9 | 463 | 474 | 474 | 474 |

### 5.5 整包复测、剩余失败和交付边界

Windows 共享后台库问题已定位到对账循环在 `Close` 后重建 manager。原样 10 次中失败 1 次；修复后原样连续 30 次通过。另做 20 次带调用栈的追踪，按数据库路径统计，重复打开从 19 个库降至 0 个，20 个实例逐一关闭。未重试删除文件、跳过 Windows 或修改原测试断言。

**API 整包最新复测通过。** 后台库修复后、子会话取消修复和目录信任优化前，`internal/api/runtimeapi` 用时 664.211 s，顶层测试 1,167 通过、1 失败、0 跳过。唯一失败是 `TestTeamRunStartAPISupervisesProjectedTaskThroughOutcomeAndSummary`，在 `team_run_start_integration_test.go:170` 等待 provider 启动 5 秒超时。

完成两项改动后，以相同的 `-count=1 -timeout=1200s` 重跑 API 整包，**1,169/1,169 通过，0 失败、0 跳过，用时 140.726 s**。按顶层测试名核对，原有 1,168 项全部保留，仅新增 `TestAPIStoppedChildCompletionEvidence`。本次 Team 启动测试用时 0.95 s，共享后台库测试 0.22 s，子会话取消证据测试 0.11 s。未修改 Team 测试或延长超时。本次整包未再复现超时，不证明此前的超时只有一个原因。

**`internal/background` 整包未通过**（131.893 s）。与 API 关闭后重开 SQLite 是不同的失败现场：

| 测试 | 观测结果 |
|---|---|
| `TestDetachedPosixRunnerTerminateKillsWholeTree` | `terminateProcess` 退出 1，后代进程仍在写活性文件，临时目录清理也失败。 |
| `TestMonitorMaxDurationCancelsJob` | 40 秒内未见 `cancelled`，最终为 `completed`、命令退出码 1。 |
| `TestOrphanReaperKillsLeftoverProcessOfTerminalJob` | 回收后残留进程仍存活。 |

独立探针对自己创建的短时子进程调用相同的 Windows `taskkill /T /F`，退出 1，提示“内存不足”。这只证明该调用曾在本机失败，不能解释上述所有失败，尤其不能证明 monitor 的取消路径正确。本轮未改 `internal/background`。

**第二轮结束时的边界（历史）：** `internal/background` 仍有 3 项失败，严格架构门禁仍报告 250 项，不能据 API 整包通过判定可发布。required job 正文超过 16 KiB 暂无分页合并凭据；旧邮箱与生命周期冲突、缺少引用时仍拒绝消费。宿主接受与 SQLite 记账不具备跨库原子性。未运行全仓测试、Race Detector、真实多进程断电恢复或真实模型端到端验证。保留工作区，未提交。

## 6. 第三轮实施与验收

### 6.1 实施范围与结果

**代码回归通过，现场存量结果仍未确认交付。** Windows amd64、Go 1.27.1 下，最后一次代码修改后的 12 包整包测试退出 0，逐名核对得到 8,313 项通过、0 失败、15 跳过；严格架构门禁 9 条规则均通过。现场整组读取错误及验证范围见 §6.6。修复前的复现记录见[第三轮反例](../analysis/multi-agent-coordination-review-20261212.md#7-第三轮反例与修复后证据)。

保留 Actor、Scheduler、SQLite 和单行 `TurnSuspension`。将义务身份解析、跨包状态转换和 SQLite 状态写入分别收束到类型化义务、`phaseFrom*` 适配器与 `transitionTurn`。每种写操作限定来源状态、可写列和 CAS 条件；`TestTurnTransitionSQLMatrix` 用真实 SQL 验证状态边界。未修改架构基线、放宽严格 Join 或延长测试内的等待断言。

### 6.2 消费回执、重新挂起与预算

1. **先查终态，再查交付。** `RequiredObligationIDs()` 决定严格 Join 的范围。`RequiresResultReceipt()` 覆盖 required Batch、轻量 child 和后台 job，`HasChildResults()` 只描述子任务投影。只有一个已退出的 required job 时，未读正文仍阻止完成；父循环再次派发时保留旧义务，消费后才可移出等待集合。Team 参与 Join，按独立协议交付；`detached` 和 `explicit_followup` 不强制等待。
2. **写入 `done` 时复核判定输入。** `SettlementSnapshot` 固定会话、回合、episode、挂起时间、epoch、version 和消费位；`encodePark` 提供与写入一致的义务和策略编码。完成 CAS 同时匹配 `obligation_ids_json` 和 `obligation_policies_json`，拦截本地删项、降级和伪造消费位。`TestSettlementRequiredJobCannotBeTriviallyConsumed` 验证拒绝后原行不变，真实分段 ACK 后用新快照才能完成。
3. **初次挂起与重挂起分开处理。** 新行一律清除消费位。`persistRepark` 在写事务内读取旧行，合并增量或校验替换版本，按最终 ID 和有效策略比较；新行冲突不覆盖，已有行按 version 替换。提交成功才回写调用方。增量接口不发新版本令牌，转版本化替换前须重读。
4. **区分换工作与重试。** 同一 episode 和挂起时间下，集合或有效策略变化使 epoch、attention generation 至少各推进一代，清除旧回执并重开预算。已推进的计数不重复增加。增量和追加未声明策略时保留原声明，显式 `required` 撤销旧例外。仅重排、补写默认值、单改 generation 都不退回已花费的 attempt。同 ID 重新派工由 `MarkObligationReengaged` 同时推进两个计数；仅要求重新交付时隔离旧回执，保留已用预算。新 episode 或新挂起时间允许复用 epoch，不能继承消费位。

文件 SQLite 上的 `TestParkFencesChangedReceiptCohort`（6）、`TestNewParkCannotSupplyResultReceipt`（2）、`TestParkExplicitRequiredOverridesDetached`（3）、`TestParkUnchangedCohortBudget`（4）共 **15 个子场景全部通过**。最后的专项 `new-park-after.log` 包含上述 4 项及下列 6 项，合计 10 项顶层测试通过，不另加到整包总数：

- `TestTurnStateEpochOnlyReceiptCannotConsumeReplacement`、`TestTurnSuspensionVersionCAS`、`TestParkTurnSuspensionMergesObligations`；
- `TestParkBackgroundTurnPreservesUnreadTerminalChild`、`TestTurnSettlementCannotCloseReplacementSegment`；
- `TestTurnSuspensionDropsLegacyColumns`：升级后实际调用 `CompleteTurn`，重读审计行仍有 `batch-v13`，状态为 `done`，已消费，epoch 不变，version 加一。此项只验证既有迁移夹具，不保证任意手写 JSON 编码兼容。

### 6.3 分页交付与规范历史证明

原生 `subagent_wait` 只有在以下三步均成功后才能确认对应分段。具体接口见[协调契约 §5](../architecture/agent-coordination-contract.md#5-投递消费与最终完成是三件事)。

| 步骤 | 实施与拒绝条件 | 回归入口 |
|---|---|---|
| 读取作业 | 从 offset 0 起每页 16 KiB，另读 1 个前瞻字节。跨页核对版本化排空记录、代际、字节数、绝对偏移、页长与重叠字节；末尾重验归属、状态版本、路径、终态和退出码。拼接后校验 UTF-8，允许字符跨页。每个作业原始正文最多 64 KiB。 | `TestTerminalJobPagedReceipt` |
| 渲染整组 | 整组最终可见内容另受 64 KiB 限制，包含 JSON 转义、包装及其余结果。原始字节读全后，渲染若被折叠仍不能确认。独立 `job_output` 或摘要不携带整组凭据。 | `TestTerminalWaitPagedJobHistory`，含 `escaped_over_budget` |
| 写入并读回父历史 | Actor/API 走 `CommitDurableTranscript`。`PrepareTranscriptCommit` 在写前固定消息 ID、角色、工具调用 ID、工具组和正文。用同一上下文写入后独立读回：FileStorage 重载文件，SQLite 检查实际 main 库文件并读取规范历史尾部。不接受只有元数据、内存库、无目标或已关闭的存储。 | `TestAgentChatHistoryCommitRejectsUnanchoredTool`、`TestAgentChatPagedWaitSQLiteReceipt`、`TestSessionActorReceipt*` |

懒加载通过 `ensure` 等待打开锁，遵守取消和等待期限。`TestSessionActorReceiptLazyConcurrentOpen` 验证持锁时取消和 50 ms 截止均返回错误，释放后可成功，关闭后拒绝。只有需要交付证明的提交增加读回，普通 checkpoint 不增加这次读取。

### 6.4 Windows 生命周期和 SQLite 异常退出

**Windows。** 监控检查不再撤销后续最大运行期限，启动回写不能复活已取消作业。对接管的进程树，固定根进程身份并按创建时间校验后代，先处理后代。`TestDetachedPosixRunnerTerminateKillsWholeTree` 曾在 5 连跑中失败 1 次，Bash 后代仍写活性文件。短命进程退出时 `TerminateProcess` 可能返回 `ERROR_ACCESS_DENIED`；现在只在已持有的同一进程句柄上最多等 100 ms 确认退出，不重新按 PID 打开，也不忽略未确认的拒绝访问。

`bg-25.log` 中下列 5 项各通过 25 次，共 **125 次**，独立于 §6.5 的单次整包统计：

- `TestDetachedPosixRunnerTerminateKillsWholeTree`、`TestOrphanReaperKillsLeftoverProcessOfTerminalJob`；
- `TestMonitorMaxDurationCancelsJob`、`TestMonitorCheckPreservesLaterKillDeadline`、`TestStartupAcceptanceExitCannotReviveMonitorCancellation`。

**文件 SQLite。** `TestTurnResumeAfterProcessExit` 启动真实写入子进程，在指定窗口执行 `os.Exit(77)`，父进程确认退出码后重开同一文件库。首次扫描只推进过期判定时间，不改库或等待真实超时。

| 子进程退出位置 | 恢复前后 attempt | 分段及迟到写 |
|---|---|---|
| 取得租约后 | 0 → 1 | 保持 epoch，旧租约不能写 running |
| 投递回执提交后 | 1 → 1 | 保持 epoch，同段不重复计费，旧租约失效 |
| 进入 running 后 | 1 → 2 | epoch 加一，旧段结果回执不能确认新段 |

三种窗口均只向测试投递端恢复一次，第二次扫描无新投递，旧结算决定不能覆盖恢复记录。

### 6.5 完整回归与严格架构门禁

在仓库根目录用 Bash 复现。两次调用分别检查整包与严格规则，均退出 0。命令未提高 Go 测试超时，关闭了 vet；临时日志名分别为 `new-park-full.log` 和 `new-park-strict.log`。

```bash
cd backend
export GOMAXPROCS=2 GOMEMLIMIT=900MiB
unset ARCH_ROOT ARCH_UPDATE ARCH_REPORT
go test -p 1 -vet=off -count=1 -v \
  ./internal/subagentbatch ./internal/supervision ./internal/agent \
  ./internal/toolbroker ./internal/output ./internal/runtimehost \
  ./internal/foldertrust ./internal/background ./internal/architecture \
  ./internal/chat ./internal/api/runtimeapi ./cmd/aicli/commands

go test -p 1 -vet=off ./internal/architecture \
  -run '^TestArchitectureInvariants$' -count=1 -v -args -arch-strict
```

| 包 | 顶层通过 | 失败 | 跳过 | 用时（秒） |
|---|---:|---:|---:|---:|
| `internal/subagentbatch` | 156 | 0 | 0 | 7.781 |
| `internal/supervision` | 315 | 0 | 0 | 7.101 |
| `internal/agent` | 841 | 0 | 0 | 35.329 |
| `internal/toolbroker` | 388 | 0 | 0 | 38.298 |
| `internal/output` | 105 | 0 | 0 | 0.405 |
| `internal/runtimehost` | 31 | 0 | 0 | 0.523 |
| `internal/foldertrust` | 10 | 0 | 0 | 1.490 |
| `internal/background` | 153 | 0 | 2 | 83.049 |
| `internal/architecture` | 1 | 0 | 0 | 2.261 |
| `internal/chat` | 640 | 0 | 3 | 51.997 |
| `internal/api/runtimeapi` | 1,171 | 0 | 0 | 149.138 |
| `cmd/aicli/commands` | 4,502 | 0 | 10 | 274.153 |
| **12 包** | **8,313** | **0** | **15** | — |

**统计校正。** CLI 有 380 个通过标记前带终端控制符、回车或其他输出，按 `^--- PASS:` 只会得到 CLI 4,122、合计 7,933。按包提取顶层 `=== RUN` 与 `--- PASS/FAIL/SKIP:` 的名称，允许标记前有输出，排除带 `/` 的子测试；逐包对照，8,328 个顶层启动各有且仅有一个结束记录。另查无嵌套失败或跳过。旧 CLI 失败用例 `TestWaitAgentReturnsInspectWithoutBlockingOnEmptyTerminalLedger`、`TestLocalAgentSnapshotFallsBackToBatchTaskRow` 本次均通过，`TestLocalResumeAdmissionGateReleaseAutomaticallyResumesSameTurn` 也通过。旧失败通知保留原退出码。

**严格门禁。** `TestArchitectureInvariants` 报告 9 条规则全部通过。日志明确列出低于基线的命中数（当前 / 基线）：A2 0 / 22、A3 57 / 82、A5 8 / 10、A9 461 / 463。门禁仍提示扫描路径存在未提交改动；本次检查的是工作区，不代表裸 HEAD。`backend/internal/architecture` 无修改，`arch_baseline.json` 的磁盘 Git 对象哈希与 HEAD 同为 `ebc9e67fe0dee206c29ee7ceb25541114c9f727e`。通过代表符合现有门禁，尚有基线内的存量问题。

### 6.6 第四轮兼容修复与剩余风险

**旧停止事件的兼容读取已补齐。** 只读核对发现现场冲突不是两次工作：原始
`session_end` 的 payload 是 `status=stopped, success=false`，实时宿主曾把它写成
`failed`，JSON 重放又写成 `agent_interrupted`；确定性 mailbox ID 让第一条错误状态仍
然保留。新写入路径继续由 `chat.ChildCompletionStatus` 统一分类；读取路径增加了一个
严格的历史兼容分支，必须同时满足：

1. `ResultRef` 精确命中唯一 mailbox 行，父子身份、父邮箱、来源类型、时间和 delivery
   key 均匹配；
2. mailbox 的 `event_seq` 能在同一 child 的事件存储中读回唯一 `session_end`，事件含
   trace、`stopped` 和 `success=false`，且部分产出字段与 mailbox 一致；
3. 同一父、同一 child、同一终态事件同时存在旧 `agent_failed` 和新的
   `agent_interrupted` 生命周期行，最后一行仍是当前 `Version/LastProgressAt`；
4. child 没有被后续终态或新一代执行插入，任何一个条件缺失都继续返回状态冲突，不能
   按“最近一条消息”、ACK 或 session snapshot 猜测修复。

兼容分支只返回带 `unavailable` 标记的完整 mailbox 记录和验证到的停止事件摘要，不把
部分工作提升为成功，也不改写现场 SQLite。新增
`TestLocalTerminalWaitLegacyStoppedReplay` 用文件 SQLite 复现批次、轻量 child 和
required job 的混合 Join，验证三类结果都被交付，旧邮箱仍只有一条；toolbroker、
API、CLI 的定向回归均通过。现场数据库仍未被写入，实际整组消费凭据仍需由真实宿主
完成一次成功的 `subagent_wait` 后才能宣称。

该兼容专项是在 §6.5 的 12 包整包统计之后加入，新增测试不冒充
`8,313/0/15` 的整包计数；它单独通过了 CLI `1` 项，以及同批次复跑的
toolbroker、supervision、API 和 CLI 终态专项。

**本次 15 个顶层跳过项：**

| 包 | 测试 | 原因 |
|---|---|---|
| background | `TestOpenTerminalTTYFallsBackToPipeWhenUnsupported` | 本机支持 PTY，不走管道回退 |
| background / CLI | `TestBackgroundSharedStoreHelperProcess`、`TestMCPHelperServerProcess` | 仅作为子进程入口运行 |
| chat | `TestEventPersistBufferLoad1k`、`TestReadPoolLoadComparison`、`TestSnapshotSessionConcurrentWriteLatency` | 未启用事件负载、读池对比、快照并发写延迟专项 |
| CLI | `TestAICLIChatActorExecutor_LiveDocsPromptCreatesTeamAndUsesLocalReadFlow`、`TestAICLIChatActorExecutor_LiveDocsPromptClearsPromptBeforeAsyncTimeline`、`TestAICLIChatActorExecutor_LiveDocsTranscriptUsesObservedListingForTeamTasks` | 未启用在线文档编排、提示交互与记录回归 |
| CLI | `TestResidencySoak`、`TestChatRuntimeEventBridge_ActiveBandRunningRowFullReplay` | 未配置长跑时长及完整回放 JSONL |
| CLI | `TestTTY_LiveLoop_RealProvider_OpenCode_DeepSeekV4FlashMax`、`TestTTY_LiveLoop_RealProvider_OpenCode_LongOutput` | 未启用在线 OpenCode TTY 测试 |
| CLI | `TestResidencyStatusSampleEvidence`、`TestZZCaptureDump` | 未配置证据采样路径及转储开关 |

**验证边界。** 只运行上述相关包和专项，未跑全仓、Race Detector、真实模型端到端、长时负载或物理断电。真实子进程退出测试使用测试投递端。父历史提交与 SQLite 回执按顺序执行，不具备跨库原子性；两次提交之间异常退出仍可能重放，不能保证外部副作用恰好一次。Windows 重复回归没有穷尽权限差异、PID 复用和进程树快照竞态。

### 6.7 Team Supervisor owner lease advisory read 修复

第三轮整包之后，仍有一条启动竞态需要单独收窄：`runtimehost.TeamOwnerAllowed` 的
owner lease 查询只是调度前的 advisory read，不是取得 Team 所有权的操作。此前该查询
遇到 SQLite 瞬时锁时统一返回 `false`，Supervisor 会在进入
`team.Orchestrator.RunWithWake` 前静默跳过 active Team，直到下一次扫描间隔；这会把
真实的 provider 启动延迟放大为偶发的“未进入 runtime session/provider”。

当前修复位于：

- `backend/internal/runtimehost/team_owner.go`
- `backend/internal/runtimehost/team_owner_test.go`

规则保持 fail-closed 的最小范围：

1. `GetOrchestratorLease` 成功时，仍按有效的 durable lease、owner ID 和时间判断；
2. `team.IsSQLiteLockError` 识别的 `database is locked` /
   `database table is locked` 只允许继续尝试后续权威 `RunWithWake` acquire；
3. 权威 acquire/renew 仍由 `RunWithWake` 执行，继续使用 durable lease fencing，旧 owner
   不能因 advisory read 失败而获得调度权；
4. 权限错误、损坏或其他非瞬时读取错误继续返回 `false`，不以“可能是空闲”放宽所有权。

新增 `TestTeamOwnerAllowedDelegatesTransientSQLiteLocksToAuthoritativeAcquire` 覆盖
锁错误放行和权限错误拒绝；既有 `TestTeamOwnerAllowedFencesLiveLease` 继续覆盖有效
foreign lease。专项 TeamRun provider 测试连续 50 次通过（32.340 s）；当前修复后的
`runtimehost`、`teamsupervisor`、`team`、`runtimeapi` 组合回归分别报告
0.561 s、1.261 s、29.182 s、183.359 s 且全部通过。此前已通过的核心包回归仍包括
`internal/agent`、`internal/subagentbatch`、`internal/supervision`、
`internal/toolbroker` 和 `cmd/aicli/commands`；本轮 API 整包不再复现 provider 启动
失败。

本轮另以
`go test -p 1 -vet=off ./internal/architecture -run '^TestArchitectureInvariants$' -count=1 -v -args -arch-strict`
重新执行严格门禁，9 条规则全部通过；日志仍提示工作区存在未提交改动和可收紧的债务
基线，但没有修改 `arch_baseline.json`。这项修复不把 advisory read 当成 ownership
证明，也不把测试中的一次成功推断为跨进程 exactly-once。

**现场消费边界保持不变。** 现场历史整组 `subagent_wait` 仍没有取得真实宿主成功完成
的消费凭据；临时文件库兼容测试、专项回归、后台通知确认和本次 Team provider 回归都
不能代替该凭据。现场 SQLite 未写入。仍未执行全仓 Race Detector、真实模型端到端、
长时压力或物理断电恢复，因此不能据此宣称所有历史生命周期通知已消费或所有外部副作用
恰好一次。


## 7. 现场 parked turn 收敛修复计划（2026-12-13）

### 7.1 计划目的与现场基线

本节针对会话 `session_20261212230635_A7SiYioM` 的现场反例安排后续修复，**不是现场数据修复记录，也不覆盖 §6 已完成的代码验收**。当前证据为只读采集：

- `session_runtime_state`：`status=idle`、`current_turn_id=null`、`active_job_ids=[]`，但 `turn_phase=parked`，仍挂有 `turn_56e4ba51-a0fd-432c-bd6d-18b9d6d6a193`；
- `/web/api/turn?id=...`：该 turn 为 `failed`，错误为 `canonical turn range has a sequence gap`，且存在 2 个未恢复 tool error；
- 最新 `session_end`：`final=false`、`resume=false`、`turn_parked=true`、`continuation=supervision_wake`；
- `/debug/chat/status`：模型执行已 idle，graph 节点已 closed/stopped，mailbox 为空；
- `observe` projection：`sessions.count=0`，目标 session 查询为 `observe_session_not_found`；
- UI 事件尾部仍为 `agent.turn.finished → parent.turn.parked → runtime.render_fence_dropped`；
- debug 日志曾反复出现 `wake rejected: session already has an active run`、resolver `context deadline exceeded` 与 `sqlite3: interrupted`。

**目标**：让“执行结束但父 turn 尚未完成”能够在没有下一次用户输入、没有旧 run bridge、resolver 短暂失败或迟到事件的情况下，可靠地进入以下某一种明确终态：

```text
finalized
attention_required
failed（带完整原因和可重试性）
canceled
```

不得继续停在无期限的 `idle + parked`，也不得用 UI 事件、通知 ACK 或 `pending_count=0` 伪造完成。

### 7.2 约束与非目标

1. **不写现场数据**：开发、迁移、回归只使用临时文件 SQLite 或隔离测试目录；不删除现场 `suspended_turn_id`，不手工写 `results_consumed`，不重放现场 prompt。
2. **不重置历史**：保留 canonical sequence gap、失败 turn、render fence drop 和历史通知的原始证据；兼容读取必须是只读解释，不把历史失败改写为成功。
3. **不新增并行状态机**：继续以 `TurnSuspension`/严格 Join/SettlementSnapshot/CAS 为父 turn 挂起和结算权威；runtime/UI/observe 只能投影该事实。
4. **不降低严格 Join**：`pending_count=0` 仅表示没有仍运行的 obligation；只有终态、结果正文/Team 独立协议、父历史提交和精确消费回执全部满足，才允许 `finalized`。
5. **分离取消语义**：wake delivery 的 context、父 actor 接受后的 model-run context、执行超时和 host shutdown 必须保持独立；投递取消不得取消已接受的模型执行。
6. **不以更多重试掩盖拒绝**：每次 admission 拒绝、resolver 超时和 render fence drop 都必须可观测、可分类、可持久化重试或明确转 `attention_required`。

### 7.3 目标状态转移与权威字段

优先复用现有 `TurnSuspension`、`TurnResumeService` 和 runtime state；实现前先核对字段是否已存在，只有缺失时才追加迁移字段。建议的最小权威事实如下：

```text
session_id
turn_id
episode_id
turn_phase
suspension_version
obligation_epoch
run_epoch（若当前 durable record 尚无此字段）
lease_owner / lease_token（若由现有 receipt 承担则不得重复造字段）
results_consumed
last_delivery_id
wake_attempt
wake_reason
next_retry_at
failure_reason / attention_reason
```

允许的核心转移：

```text
RUNNING → FINALIZING
FINALIZING → FINALIZED
FINALIZING → PARKED
PARKED → RESUMING
RESUMING → RUNNING
PARKED/RESUMING → ATTENTION_REQUIRED
任何状态 → CANCELED（仅有权威取消证据）
```

每次转移必须携带同一 `session_id + turn_id + episode_id + suspension_version + epoch` 快照，并由 SQLite CAS 拒绝旧 run、旧事件、旧 receipt 和替换分段。

### 7.4 分阶段施工安排

#### P0-A：统一 parked settlement coordinator

**修改边界**：

- `backend/internal/supervision/turn_resume_service.go`
- `backend/internal/subagentbatch/turn_suspension.go`
- `backend/internal/subagentbatch/turn_state.go`
- `backend/internal/subagentbatch/settlement_snapshot.go`
- `backend/internal/agent/loop.go`

**安排**：

1. 将“严格 Join、结果交付、父历史提交、消费回执、最终 CAS”明确建模为一个 settlement attempt；
2. `settleParkedTurnOnRunEnd` 只触发 coordinator，不再自行承担完整结算和隐式重试；
3. coordinator 对每个分段返回结构化决定：`settled`、`deferred`、`blocked`、`attention_required`、`conflict`；
4. `conflict` 只表示 CAS 失败并重新读取，不得以新快照替换旧决定；
5. resolver 部分失败时保留原挂起记录，并记录失败原因和下一次尝试时间；达到有界阈值后进入 `attention_required`，不无限保持普通 `parked`；
6. 继续禁止 required job、Team 或缺失正文通过计数、引用、session snapshot 或通知 ACK 代签结果。

**验收测试**：

- run end 后没有下一次用户 turn，独立 settlement 仍能推进；
- strict Join 成功但结果未消费时保持 `parked`；
- resolver 超时达到阈值后转 `attention_required`，并保留可诊断上下文；
- 替换分段、旧 epoch、旧 version、旧 receipt 均不能完成新分段；
- settlement worker 重入不重复投递、不重复计费、不重复消费。

#### P0-B：统一 wake admission 与 durable deferred wake

**修改边界**：

- `backend/cmd/aicli/commands/chat_actor_host.go`
- `backend/cmd/aicli/commands/chat_actor_direct_nudge.go`
- `backend/internal/api/runtimeapi/session_runtime_support.go`
- `backend/internal/api/runtimeapi/supervision_direct_nudge.go`
- `backend/internal/supervision/turn_resume_service.go`
- 现有 lease/receipt store 及其测试

**安排**：

1. 把 runtime store、host turn gate、actor lease、session lease、bridge active epoch 和 `RunWithWake` 组成一个统一 admission coordinator；
2. advisory `Runnable()` 只能提供候选，不得单独推进 `running`；
3. admission 返回明确原因：`accepted`、`already_running`、`lease_conflict`、`epoch_conflict`、`host_gate_busy`、`resolver_unavailable`、`session_closing`；
4. 被拒绝时在 durable 记录中保存 `wake_reason`、`wake_attempt`、`next_retry_at` 和分段身份；
5. accepted receipt 写入后，delivery context 结束不得取消 actor 已接受的 model-run context；
6. CLI、API、周期扫描只调用同一 coordinator，不再各自装配一套 host 能力。

**验收测试**：

- durable actor 已 idle 但旧 bridge active 时，wake 不静默丢失，转为 deferred 并按 deadline 重试；
- bridge epoch 已关闭时，旧事件不能投递到新 run；
- 有效 foreign lease 仍拒绝，瞬时 SQLite lock 交给权威 acquire，非瞬时错误继续 fail-closed；
- 同一 delivery key 在重复扫描、取消、超时和接受后记账失败窗口内最多接受一次；
- accepted 后取消不会撤销已接受的运行，也不会制造第二次运行。

#### P0-C：独立 durable settlement worker

**修改边界**：

- `backend/internal/supervision` 的恢复/扫描入口；
- `backend/internal/agent` 的 parked settlement 调用点；
- CLI/API 的 session lifecycle close、wake 和 reconcile 接线；
- 对应 worker、lease、backoff 测试。

**安排**：

1. 扫描 `PARKED`、`RESUMING` 和 `ATTENTION_REQUIRED` 候选，按 session/turn/episode/version 取得 CAS lease；
2. worker 负责严格 Join、结果读取、wake admission、delivery receipt 和最终 settlement；
3. 使用持久化 `next_retry_at` 和有界指数退避，进程重启后可继续；
4. worker 与前台 run end 幂等合并，不能重复创建另一套挂起记录；
5. 进程关闭时先停止扫描，再关闭 background resolver/store，禁止关闭后的迟到调用重建 manager；
6. 对长期 blocked 记录生成 attention notice，UI 可见但不标记为 active run。

**验收测试**：

- 没有新的用户输入时 parked row 仍可收敛；
- worker 崩溃在 lease、delivery receipt、running、父历史提交四个窗口重启后不重复副作用；
- 两个 worker 竞争同一分段时只有一个获得 CAS；
- worker 停止和 store close 顺序不产生 SQLite 重开或新 manager 泄漏。

#### P1-D：render fence drop 后从 durable snapshot 重建

**修改边界**：

- `backend/cmd/aicli/commands/chat_runtime_events.go`
- `backend/cmd/aicli/commands/chat_actor_parent_snapshot.go`
- `backend/cmd/aicli/commands/chat_debug_supervision.go`
- Web/observe projection 对应只读接口与测试

**安排**：

1. 保留 epoch fence 的拒绝行为，禁止迟到事件覆盖新 run；
2. 每次 `runtime.render_fence_dropped` 记录 `session_id/turn_id/episode_id/event_epoch/current_epoch/reason`；
3. 对可恢复的 drop 触发一次有界 durable snapshot rehydrate，而不是只丢事件；
4. snapshot 渲染明确区分：`running`、`parked`、`waiting_for_receipt`、`wake_deferred`、`attention_required`、`failed`；
5. observe projection 无 session 时显示“projection unavailable”，不得将空列表投影成“没有 session”；
6. active、terminal-unconsumed、attention-required、historical-total、failed 使用独立计数和文案。

**验收测试**：

- 旧 epoch 事件被拒绝后，UI 最终显示 durable `parked` 或 `attention_required`，不残留旧 Waiting 文案；
- 新 run 不被旧事件污染；
- observe 暂不可用不改变 chat actor 的权威状态；
- `7 running` 类历史聚合不能覆盖真实 `active_count=0`。

#### P1-E：canonical sequence gap 的完整性终态

**修改边界**：

- `backend/internal/chat/turn_capture_receipt.go`
- canonical history commit/readback 相关 actor/API 代码；
- `backend/internal/chat` 的 capture receipt 测试；
- runtime/supervision 的 attention 映射。

**安排**：

1. sequence gap 继续拒绝伪造 receipt，但必须生成结构化 integrity incident；
2. 将 gap 映射为 `ATTENTION_REQUIRED` 或明确 `FAILED_INTEGRITY`，不能只返回普通 failed 后保留无期限 parked；
3. 保存 turn、消息范围、缺口位置、已读回条数、canonical store、重试次数和可重试性；
4. 设计只读诊断/修复入口：能证明连续范围时才重试 capture，无法证明时保持阻塞并要求人工介入；
5. runtime terminal phase、父历史 receipt 和 UI projection 不得各自进入互相矛盾的终态；
6. 不提供删除消息、补写成功消息或直接清消费位的“解卡”捷径。

**验收测试**：

- 连续消息范围可重试生成 receipt；
- 缺口、重复序列、错误 turn 或错误 store 均进入 integrity attention；
- capture 失败不会把父 turn 标成成功 finalized；
- 进程重启和重复重试不会生成重复 canonical message。

#### P1-F：跨 SQLite outbox/inbox 与 reconcile 收敛

**修改边界**：

- runtime state、canonical history、supervision/agent registry 的交界；
- `agentcontrol/reconcile.go` 及相关 projection；
- 现有事件/receipt 记录格式和测试。

**安排**：

1. 保持 split SQLite 时，用 outbox/inbox 记录跨库事实，幂等键至少包含 `session_id + turn_id + episode_id + event_type + version`；
2. 每个 projection 带 source version、delivery id 和处理状态，不能用“最终应该到达”替代确认；
3. reconcile 默认仍可 observe，但对已满足 CAS 前置条件的安全修复提供显式、幂等、可审计模式；
4. `JOB_NOT_FOUND`、`TOOL_BROKER_FAILURE`、resolver timeout、SQLite interrupted、projection not found 分成稳定错误类别；
5. 对账修复不跨 owner、lease、epoch 或 version 边界，不删除未知记录。

**验收测试**：

- 任意单库提交成功、另一库提交失败时 outbox 可重放且不重复；
- projection 延迟、重复、乱序、缺失时最终 snapshot 可重建；
- reconcile 的 observe 与 repair 输出可区分，repair 失败不伪造成功；
- 多进程 owner fencing 和跨库故障只读测试均保留原始失败原因。

### 7.5 数据迁移、兼容和发布策略

1. 先实现只读字段探测和旧记录解码；新字段使用安全默认值，旧 `parked` 记录不能自动被视为已消费。
2. 首次发布只启用观测、retry reason 和 snapshot rehydrate；不自动修复现场存量，不触碰目标 SQLite。
3. 在临时副本上导入三类夹具：正常 parked、resolver 永久失败、canonical sequence gap；验证迁移前后身份、version、epoch 和 receipt 不变。
4. 通过 feature gate 分阶段启用 durable settlement worker，再启用 `attention_required` 自动落盘；每阶段保留关闭开关和审计日志。
5. 回退只能停止新 worker、保留已写入的幂等 receipt 和 attention 事实；不得回退数据库 schema、删除挂起行或把 attention 改回 success。
6. 发布前必须明确哪些测试证明单进程一致性，哪些测试仍不能证明跨库 exactly-once、真实模型副作用恰好一次或物理断电恢复。

### 7.6 验证矩阵与完成条件

**定向单元/集成测试**：

```bash
cd backend
export GOMAXPROCS=2 GOMEMLIMIT=900MiB

go test -p 1 -vet=off ./internal/subagentbatch ./internal/supervision ./internal/agent \
  ./internal/chat ./internal/toolbroker ./internal/api/runtimeapi \
  ./cmd/aicli/commands -count=1 -timeout=1200s
```

新增或补齐的必测场景：

- `idle + parked` 的无用户输入自动收敛；
- active bridge/host gate 拒绝后的 durable deferred wake；
- resolver timeout、SQLite interrupted 和 `JOB_NOT_FOUND` 的分类退避；
- late epoch event 被拒绝后 snapshot rehydrate；
- canonical gap 的 attention 和可重试 capture；
- worker 崩溃窗口、重启、重复扫描和双 worker CAS；
- split SQLite outbox 重放、乱序和 projection 重建；
- required job、Team、Batch、轻量 child 混合 Join；
- 旧记录只读兼容，禁止凭 ACK、计数或历史摘要完成。

**架构与工作区检查**：

```bash
go test -p 1 -vet=off ./internal/architecture \
  -run '^TestArchitectureInvariants$' -count=1 -v -args -arch-strict
gofmt -l <changed-go-files>
git diff --check
git status --short
```

**验收门槛**：

- 新增定向反例全部通过，且至少一组真实文件 SQLite 重启回归通过；
- 原有六项协调契约、12 包核心回归不回退；
- 不再出现无期限的普通 `idle + parked`，未解决记录必须有 `next_retry_at` 或 `attention_reason`；
- render fence drop 后最终 projection 与 durable snapshot 一致；
- sequence gap 不会生成 successful finalized 或消费成功回执；
- 所有测试均不写目标现场 SQLite；
- 验收报告明确列出未覆盖的跨库原子性、Race、真实 provider E2E、断电恢复和外部副作用 exactly-once 风险。

### 7.7 实施顺序与责任边界

建议按以下顺序进入实现，而不是同时修改所有层：

```text
1. P0-A settlement decision/result model
2. P0-B unified wake admission + deferred receipt
3. P0-C durable worker + shutdown ordering
4. P1-E canonical gap integrity state
5. P1-D render snapshot rehydrate
6. P1-F outbox/reconcile and metric semantics
7. full regression, documentation, guarded rollout
```

每个阶段完成后先跑对应定向回归，再进入下一阶段；任何阶段出现旧 receipt 被接受、旧 epoch 写新分段、busy 被错误记 running 或失败被标 success，应停止推进并保持未确认状态。代码实现、测试和文档应分别记录实际修改路径、命令、退出码、失败原因和未覆盖边界。

**本节完成标志**不是“现场旧会话被强行清空”，而是代码、测试和运维流程共同证明：新的 parked turn 能可靠收敛，无法收敛时能进入明确 attention/failed 状态，且 UI、observe、runtime 和 canonical history 不再各自显示互相矛盾的终态。


## 8. 修复执行排程与交付物（2026-12-13 增补）

本节将 §7 的架构计划细化为可执行的修复批次。当前仍处于“计划已安排、实现未开始”状态；不把本次后台诊断通知的确认视为代码修复或现场 turn 消费成功。

### 8.1 批次与依赖

| 批次 | 优先级 | 依赖 | 主要交付物 | 完成判据 |
|---|---|---|---|---|
| R0 现场安全边界 | P0 | 无 | 测试隔离策略、feature gate、只读现场核验清单 | 任何测试不写目标 SQLite；禁止直接清理 parked row |
| R1 Settlement 决策模型 | P0 | R0 | 统一 settlement outcome、快照 CAS、错误分类 | run end 无新输入时可由测试 worker 结算；旧分段不能关闭新分段 |
| R2 Wake admission | P0 | R1 | CLI/API/扫描器共享 admission coordinator、deferred wake receipt | busy/epoch/lease 拒绝均持久化且可重试；不会假记 running |
| R3 Durable worker | P0 | R1、R2 | parked settlement worker、lease/backoff、关闭顺序 | 进程重启后可恢复；双 worker 只有一个成功取得 CAS |
| R4 Canonical integrity | P1 | R1 | sequence-gap incident、attention/failed-integrity 终态、只读重试 | gap 不产生 finalized success，不清除消费位 |
| R5 Projection recovery | P1 | R2、R4 | render fence 后 snapshot rehydrate、observe 状态区分 | 旧事件被丢弃后 UI 最终与 durable snapshot 一致 |
| R6 Cross-store reconcile | P1 | R1～R5 | outbox/inbox、幂等 projection、显式 repair 模式 | 单库失败可重放，不重复投递，不越过 version/lease |
| R7 发布验收 | P0/P1 | 全部 | 回归报告、迁移说明、回退说明、风险清单 | 通过验收矩阵后才允许打开默认 feature gate |

### 8.2 R0：现场安全边界（先做）

- 为所有新测试建立临时文件 SQLite；禁止使用 `C:/Users/vince/.aicli/sessions` 下的现场库作为写入目标。
- 增加测试辅助断言：目标 session ID、目标 turn ID 和目标数据库路径不得进入写事务。
- 记录当前现场事实快照，但不在代码中硬编码“清除 `suspended_turn_id`”或“设置 `results_consumed=true`”的补偿逻辑。
- 对旧 `idle + parked` 记录只做兼容读取和诊断展示；现场修复另行审批，不能由新 worker 自动接管未知身份。

**交付物**：隔离测试 fixture、现场库只读检查脚本说明、feature gate 默认关闭、回退操作说明。

### 8.3 R1：先实现结算决定，再接入 worker

建议拆为三个小提交，避免同时改变状态存储和调度：

1. `SettlementDecision`：定义 `settled/deferred/blocked/attention_required/conflict`，携带原因、版本、epoch、retry deadline；
2. `SettlementSnapshot`：统一固定 obligation IDs、有效策略、episode、park 时间、version、消费位和父历史证据；
3. `Complete/Repark` CAS：写入前重新核验完整快照，冲突只返回 `conflict`，禁止旧决定覆盖新分段。

**必须先通过的测试**：

- required job 已终态但正文未交付不能完成；
- Team 仍按独立协议参与严格 Join；
- 新分段插入、策略降级、旧 receipt、旧 epoch 均不能完成当前分段；
- resolver 超时保留原记录，并能在下一次 retry deadline 再次尝试。

### 8.4 R2：统一唤醒准入

将以下入口改为同一服务调用，入口只负责传递上下文和接收结构化结果：

```text
CLI direct nudge
API direct nudge
periodic recovery sweep
run-end settlement trigger
```

统一服务必须先执行 durable CAS/lease，再调用 host/bridge，且明确区分：

```text
candidate      = advisory read
accepted       = host 已实际接受 resume
running        = actor 已开始新 model run
settled        = 父历史与消费回执均已完成
```

任何 `wake rejected: session already has an active run` 都必须变为可查询的 deferred reason，而不是仅写 debug log 后结束当前尝试。

### 8.5 R3：worker 和关闭顺序

- worker 只扫描有明确 `next_retry_at <= now` 的 durable 候选；
- 每个候选按完整 identity 取得 lease，处理完后用 CAS 释放或推进状态；
- backoff 上限、最大尝试次数和 attention 阈值必须配置化且落盘；
- resolver/store 关闭前先停止扫描器并等待当前 sweep 退出；
- 关闭后禁止通过迟到 resolver 调用重新创建 background manager；
- worker 不直接执行模型副作用，模型 run 仍由 actor 的 authoritative admission 创建。

**进程退出测试窗口**：取得 lease、delivery receipt、actor accepted、父历史提交前后分别 `os.Exit`，重启后验证不会重复 delivery、不会跳过 receipt、不会把旧 epoch 写进新分段。

### 8.6 R4～R6：完整性、可见性与跨库投影

R4 先于 R5：只有 canonical gap 被映射成明确完整性状态后，UI 才能安全显示 `attention_required`，不能先在 UI 层把 parked 改成失败。

R5 的 rehydrate 只能从 durable snapshot 得出事实；render fence 仍拒绝旧 epoch 事件。UI 文案必须使用以下独立指标：

```text
active_count
terminal_unconsumed_count
attention_required_count
historical_total
failed_total
```

R6 的 outbox/inbox 只处理已经由权威状态机提交的事实，不授予任何新的写权限。每条跨库消息必须带：

```text
idempotency_key
source_store
source_version
turn identity
processing state
last error / next retry
```

### 8.7 本轮诊断通知的处理边界

本轮新增的 9 条后台诊断通知已逐项 acknowledge，仅表示结果已审查且不再重复注入；它们仍保持历史 `unresolved`，不构成现场成功消费凭据。`subagent_inspect_task` 对这些 job 没有独立 durable result，因此计划只采用已有的直接 API、SQLite 和事件观察，不把缺失的子任务结果补写进因果链。

纳入计划的证据类别包括：

- screen/session list：用于验证 chat surface、会话列表和 observe projection 的口径差异；
- runtime-events 与 lifecycle 检索：用于补充 `agent.turn.finished → parent.turn.parked → render_fence_dropped` 回归；
- debug 日志：用于验证 wake rejection、resolver timeout、SQLite interrupted 的分类和 retry；
- canonical chat history：用于 sequence-gap integrity 状态和只读兼容读取；
- runtime/lease SQLite：用于 worker identity、owner lease 和 durable state 的 CAS 测试。

### 8.8 最小实现顺序

在正式修改代码时按以下顺序执行，每完成一步先验证再进入下一步：

```text
R0 安全 fixture / gate
→ R1 settlement decision + CAS
→ R1 定向回归
→ R2 admission + deferred receipt
→ R2 CLI/API 回归
→ R3 worker + shutdown/restart 回归
→ R4 canonical integrity 回归
→ R5 render/observe rehydrate 回归
→ R6 outbox/reconcile 回归
→ R7 核心包、架构门禁、文档和发布审查
```

任何下列情况出现时立即停止后续批次，并保持状态未确认：

- 旧 receipt 能消费替换分段；
- wake 被拒绝后没有 durable retry；
- busy 被记成 running；
- sequence gap 生成 success/finalized；
- render fence drop 后 UI 只显示历史 Waiting；
- worker 在关闭后重新打开 resolver/store；
- 测试为了通过而清理现场 parked row 或放宽严格 Join。

### 8.9 计划状态

```text
计划文档：已更新
现场数据：只读，未修复
实现代码：未开始本批次 R0～R7
服务状态：未重启
现场历史：未重写
下一步：先实现 R0 安全 fixture，再进入 R1 settlement decision/CAS
```


## 9. 最新现场证据纳入与修复计划校正（2026-12-13）

本节记录本轮新增的 9 项只读后台诊断结果及其对 §7、§8 计划的校正。9 条通知已逐项 acknowledge；这只表示结果已审查并停止重复注入，通知本身仍为历史 `unresolved`，不构成代码通过、现场 turn 消费或现场修复成功。

### 9.1 新增证据与计划影响

| 证据来源 | 计划影响 |
|---|---|
| canonical `session_history.sqlite` 只读查询 | R4 必须保留消息范围、缺口位置、turn identity、capture receipt 和可重试性；任何补偿性补消息都禁止直接进入现场库 |
| runtime `session_runtime.sqlite` 多次只读查询 | R0 增加查询失败与空结果的区分；R1/R3 使用完整 identity、version、phase 和 retry deadline，不能把读取失败解释为无挂起记录 |
| chat status 的 session/authority/runtime/agents/projection | R5 必须分离执行事实、authority、agent graph、projection 和 UI surface；`idle`、`parked`、`active` 不得由单一字段互相推导 |
| `runtime-events`、debug 日志和 lifecycle 检索 | R2/R3/R5 必须覆盖 `wake rejected`、resolver timeout、SQLite interrupted、late event、render suppression 以及 finished→parked 因果链 |
| observe snapshot / endpoints | R5/R6 必须显示 projection unavailable 与真实空集的区别；observe 端点存在不代表目标 session 已进入 observe projection |

### 9.2 R0 安全边界补充

1. 只读诊断脚本必须使用 SQLite URI `mode=ro`，并在打开后校验 `PRAGMA query_only=1`；脚本失败、超时、空行、`session not found` 和真实空集分别输出不同诊断代码。
2. 任何未来 repair 命令必须显式要求隔离副本路径和预期 `session_id/turn_id/episode_id/version`；默认拒绝 `C:/Users/vince/.aicli/sessions` 下的现场数据库。
3. 不能因为 `session_runtime.sqlite` 查询失败就清除 `suspended_turn_id`，也不能因为 observe `sessions.count=0` 就认为 runtime 没有会话。
4. 继续禁止通过 ACK 后台通知、删除 lease、写 `results_consumed` 或补写 canonical message 来解除现场 parked 状态。

### 9.3 R1/R2/R3 的新增失败分类

统一错误分类必须至少包含：

```text
runtime_state_unavailable
canonical_history_unavailable
resolver_timeout
sqlite_interrupted
wake_already_running
wake_epoch_conflict
wake_lease_conflict
host_gate_busy
projection_unavailable
canonical_sequence_gap
result_receipt_missing
```

分类规则：

- **可重试**：`resolver_timeout`、瞬时 `sqlite_interrupted`、临时 `host_gate_busy`、短暂 `wake_already_running`；必须落 `next_retry_at` 和 attempt。
- **需要重新读取**：`wake_epoch_conflict`、`wake_lease_conflict`、分段 version 不匹配；丢弃旧决定，重读当前快照，不自动覆盖。
- **完整性关注**：`canonical_sequence_gap`、错误 turn/store、重复序列、无法验证父子 identity；转 `attention_required` 或 `failed_integrity`，不继续普通重试。
- **投影不可用**：`projection_unavailable` 不改变 runtime 权威状态，只触发 projection rehydrate 或 observe 重建。
- **未知/权限/损坏错误**：默认 fail-closed，不能当作空闲或无挂起。

### 9.4 新增回归矩阵

在 R1～R6 对应测试中增加以下现场形状：

1. runtime state 可读但 canonical history 不可读：父 turn 不得 finalized，保留完整性 attention；
2. canonical history 可读但 runtime state 查询超时：不得创建第二个 wake，不得清理旧 parked row；
3. 两次并发只读诊断与一次 worker CAS：读取快照可以相同，但只有一个 worker 推进 version；
4. observe `sessions.count=0`、chat status 仍附着目标 session：UI 显示 projection unavailable，不显示“无会话”或伪造 active；
5. `agent.turn.finished → parent.turn.parked → render_fence_dropped` 后没有新事件：snapshot rehydrate 仍显示 parked/attention 的 durable 状态；
6. `wake rejected: session already has an active run` 后 bridge 迟迟不释放：记录 bounded retry，达到阈值进入 attention，不无限制造运行计数；
7. `pending_count=0` 但结果正文/父历史 receipt 缺失：继续阻塞，不签发消费；
8. SQLite `interrupted` 发生在 lease、delivery receipt、父历史提交前后：重启后按 receipt/version 决定是否重投，不能用上下文取消制造成功；
9. canonical range gap、消息重复、错误 turn 和错误 session 混合出现：均拒绝 capture success，保存可诊断 incident。

### 9.5 UI 与完成反馈约束

- 只有同一逻辑 parent turn 同时满足 `turn_phase=finalized` 和成功 terminal `session_end`，才能显示成功完成反馈；
- `parked`、`failed`、`canceled`、stale run、仅 child completed、仅 receipt consumed、render fence drop 均不得生成或覆盖成功摘要；
- UI 的 `Worked for` 或类似完成时间只能在 durable finalized evidence 后冻结；
- late foreground cleanup、旧 epoch 事件和历史聚合不得覆盖 recovery-round 状态；
- active、terminal-unconsumed、attention-required、historical 和 failed 必须分开统计和显示。

### 9.6 交付顺序调整

结合本轮新增证据，正式实现顺序调整为：

```text
R0 只读 fixture、现场库防误写与错误分类
→ R1 SettlementSnapshot / decision / CAS
→ R2 统一 wake admission 与 deferred receipt
→ R3 durable settlement worker、lease、backoff、shutdown
→ R4 canonical integrity incident 与 attention 状态
→ R5 render fence 后 durable snapshot rehydrate
→ R6 observe/outbox/reconcile 与统计口径
→ R7 定向回归、核心整包、架构门禁和发布审查
```

在 R4 之前不得把 UI 的 parked 文案直接改成 failed；在 R5 之前不得移除 render fence；在 R6 之前不得把 observe projection 当作 runtime 权威源。

### 9.7 当前计划状态

```text
新增现场证据：已纳入
新增 9 条后台通知：已 acknowledge，仍为历史 unresolved
实现代码：本轮未修改
现场 SQLite：未写入
会话历史：未改写
服务：未重启
当前实现入口：R0 只读 fixture/防误写门禁
```

## 10. 第四轮实施状态校正与回归（2026-12-13）

§8.9 与 §9.7 的“本轮未修改”是当轮快照。本节按工作区实际代码和本轮命令更新状态，不改写前文证据，也不把测试通过等同于现场 turn 已消费。

### 10.1 R0–R7 实际状态

| 批次 | 状态 | 实际落地 | 本轮证据与剩余 |
|---|---|---|---|
| R0 现场安全边界 | 已完成 | `backend/scripts/parked_turn_probe.py` 只用 `mode=ro` 和 `query_only=1`，带查询超时、身份/version 校验和稳定错误码。新测试只在私有临时目录创建文件库。新 wake 预算只由 `AICLI_TURN_WAKE_RETRY_LIMIT` 显式开启，默认 0，旧行不自动采用。 | Python 探针测试 3/3 通过。现场库仍未写入，服务未重启。 |
| R1 Settlement 决策与 CAS | 已实现核心 | `settlement_snapshot.go`、`turn_transition_sql.go`、`turn_state.go`、`sqlite_turn_suspension.go` 以完整 session/turn/episode/parked_at/epoch/version/消费位做完成与重挂起 CAS。同 episode 再挂起保留 `wake_limit`、`wake_failures`、`next_attempt_at`、`wake_reason`。完整性阻塞转 `needs_attention`。 | `internal/subagentbatch` 整包通过。仍需补 worker 重启和双 worker 的服务层交错测试。 |
| R2 统一 wake admission | 已实现主路径 | `turn_wake_admission.go` 增加 `ClaimTurnLease`、`FinishTurnLease`、`DeferTurnWake`、`BlockTurnHistory`。`turn_resume_service.go` 在投递前取得精确租约，接受后才写回执和 running，并用 `AcceptedReceiptContext` 隔离接受后的记账取消。`turn_resume_receipts.go` 的回执插入和计费共享完整 claim 谓词，重用 owner 的旧 claim 不能占 dedup key 或消耗新预算。 | `internal/subagentbatch`、`internal/supervision` 整包通过。新增 `TestNudgeBusyParentPersistsDeferredWakeAndResumes` 验证 busy 父写入 durable backoff，deadline 到期后只投递一次并进入 running。CLI 与 API 的周期扫描都调用同一 `TurnResumeService`。仍需补 rejected 耗尽和进程退出窗口。 |
| R3 Durable worker | 部分实现 | 现有周期 sweep 就是 worker。`TakeTurnSweep` 持久化轮转，`next_attempt_at`、`wake_failures`、`wake_limit` 落盘，CLI 5 分钟、API 对账节拍调用。文件 SQLite 测试验证关闭重开后预算和 deadline 不丢失。 | 没有单独的 feature-gated worker 进程，也没有显式 `RESUMING` 状态，当前复用 delivering/running。关闭顺序、双 worker 竞争和四类退出窗口尚未在服务层完整覆盖。 |
| R4 Canonical integrity | 已实现核心 | `turn_capture_receipt.go` 区分 gap、range missing、identity conflict。`agent/turn_history_barrier.go` 调用 `BlockTurnHistory`，actor 写 `turn_phase=attention_required` 和 `LastRunTerminalReason`，不发成功完成事件。 | `TestActorHistoryBarrierQuarantinesGap` 等既有回归保留。完整 incident 读模型、只读重试入口和 API/UI 一致性尚未完成。 |
| R5 Projection recovery | 本轮新增 | CLI 新增 `chatSurfaceStatusAttention`。render fence 仍拒绝迟到事件，随后最多 2 秒从 durable `TurnPhase` 重投影 parked/attention/idle。活动 run 和 modal surface 不被覆盖。可疑完成摘要不会在 attention 状态出现。parked 采样器改为按 runtime `SuspendedTurnID` 或 attention `CurrentTurnID` 加精确 episode 固定记录，读取失败或未知义务不再投影成 running。observe 的 session 查询和当前 BaseSession 摘要增加 durable runtime fallback，resident actor 缺失不再直接等于 session 不存在。 | 定向 CLI 测试通过。observe snapshot 仍只能补当前 BaseSession，不能枚举全部 durable session，完整 projection unavailable 语义仍属 R6。 |
| R6 Cross-store reconcile | 未实现 | 没有 outbox/inbox，没有显式 repair 模式，observe projection 不可用语义仍不完整。 | 下一批的主要缺口。不得用 observe 空列表替代 runtime 权威状态。 |
| R7 发布验收 | 部分完成 | 本轮运行了 subagentbatch、supervision、chat、API 协调专项和 CLI 定向回归。CLI 较早一次整包通过，最终代码后的整包复跑出现两项 workspace binding 顺序性失败。既有 §6.5 的 12 包结果仍是历史证据。 | API 整包、严格架构门禁和 12 包全量未在本轮重跑。两项 workspace 失败需独立修复。未提交。 |

### 10.2 本轮验证记录

| 命令或范围 | 结果 |
|---|---|
| `go test -mod=readonly -p 1 -vet=off -count=1 ./internal/subagentbatch ./internal/supervision` | 退出 0，`subagentbatch` 12.208 s，`supervision` 8.930 s；加入服务层 busy/deferred 测试后复跑为 8.335 s 和 6.800 s |
| `go test -mod=readonly -p 1 -vet=off -count=1 ./cmd/aicli/commands` 的 parked、surface、fence、observe durable fallback 定向用例 | 退出 0 |
| `go test -mod=readonly -p 1 -vet=off -count=1 -timeout=1200s ./cmd/aicli/commands` 整包 | 较早一次退出 0，211.240 s。最终代码后的整包复跑出现两项 workspace binding 顺序性失败，两项单独复跑均通过。另一次复跑在 Windows 编译阶段 `VirtualAlloc` OOM，不是断言失败。 |
| `internal/chat` 的 capture、history barrier、terminal save 定向用例 | 退出 0 |
| `internal/api/runtimeapi` 的 deferred resume、lease gate、settled sweep、Team/Child 投递和 resume E2E 定向用例 | 退出 0 |
| `python -m unittest test_parked_turn_probe -v` | 3/3 通过，覆盖只读边界、独立观察、缺失 schema 和重复 sequence |
| `gofmt`、`git diff --check` | 相关 Go 文件无格式差异，`git diff --check` 退出 0 |

CLI 曾有一次整包通过，但最终代码后的整包复跑没有达到全绿。两项失败集中在 `TestLocalActorRegistrySpawn_BypassAdmitsExplicitWorkspace` 和 `TestLocalActorRegistrySpawn_RejectsUnauthorizedExplicitWorkspace`，单独执行均通过，且它们所在的文件先于本轮新增测试执行，未发现与本轮修改的因果链。该顺序性失败仍需独立修复，不能按历史问题豁免。API 只跑了定向用例，不等同于 API 整包。严格架构门禁和 12 包全量仍未在本轮重跑。

### 10.3 未完成与风险

1. 现场 `session_20261212230635_A7SiYioM` 仍保留原始 parked、canonical gap、render fence 和失败 turn。没有删除租约、没有写消费位、没有补 canonical message、没有重启服务。
2. R6 的 outbox/inbox 和 reconcile repair 尚未实施。observe 已补 session 查询与当前 BaseSession 的 durable runtime fallback，但不能枚举全部 durable session，完整 projection unavailable 语义仍未完成。
3. 新 wake 预算默认关闭。未设置 `AICLI_TURN_WAKE_RETRY_LIMIT` 时，旧行为仍是普通 parked，不自动获得有界 admission retry。
4. `TurnLeaseCASStore` 的旧接口 fallback 仍保留给非生产 store 和既有故障注入测试。生产 sqlite store 走精确 CAS，但不能据此推断第三方包装器也具备同等 fencing。
5. 未运行 Race Detector、真实 provider E2E、物理断电恢复或跨库 exactly-once 验证。单进程文件 SQLite 交错测试不能证明外部副作用恰好一次。
6. API 整包和严格架构门禁本轮未重跑。§6.5 的通过记录不能被当作本轮新结论。

### 10.4 下一步顺序

```text
1. 完成 CLI 整包、actor/chat 定向回归和 API 整包
2. 补 service 层 rejected 耗尽、restart、双 worker CAS 交错测试
3. 完成 R6 observe projection unavailable 全量语义与 outbox/inbox 幂等收敛
4. 重跑 12 包和严格架构门禁
5. 更新协调契约和最终验收报告
```

这份排程已被新的邮箱协作方向取代。后续架构与迁移顺序见 [Agent 邮箱协作架构 v2](../architecture/agent-mailbox-coordination-v2.md) 和 [Agent 邮箱协作实施方案](agent-mailbox-coordination-implementation-20261213.md)。旧的 obligation、parked 与 wake 修复保留为内部恢复能力，不再作为父模型可见契约继续扩展。
