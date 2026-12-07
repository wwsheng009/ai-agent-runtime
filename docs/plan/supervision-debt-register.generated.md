# Supervision 债务登记（自动生成）

> 本文件由 `make arch-report` 从源码 AST 生成，**请勿手工编辑**。
> 门禁与基线说明见 [supervision-architecture-convergence-plan-20261206.md](./supervision-architecture-convergence-plan-20261206.md) 第 5.1 节。
> 基线文件：`backend/internal/architecture/arch_baseline.json`。
> 扫描源：**外部快照**（`ARCH_ROOT`）——反映已提交状态，不含工作区在途改动。

## 汇总

| 规则 | 说明 | 策略 | 当前 | 基线 | 趋势 |
|---|---|---|---|---|---|
| A1 | 同一状态类型只能有一个终态谓词 | `ratchet` | 3 | 3 | 持平 |
| A2 | 义务身份不得用字符串前缀分派 | `ratchet` | 22 | 22 | 持平 |
| A3 | 跨包状态比较必须收敛到 phaseFrom* 适配器 | `ratchet` | 82 | 82 | 持平 |
| A4 | 健康/停滞判定必须单源 | `ratchet` | 8 | 8 | 持平 |
| A5 | 状态列写入必须走唯一转移函数 | `ratchet` | 10 | 10 | 持平 |
| A6 | 禁止新增兼容开关（三态 *bool） | `freeze:6` | 6 | 6 | 持平 |
| A7 | 依赖方向：控制面不得反向依赖存储与宿主 | `ratchet` | 6 | 6 | 持平 |
| A8 | 不得存在无引用的未导出函数 | `ratchet` | 2 | 2 | 持平 |

## A1 同一状态类型只能有一个终态谓词

- 策略：`ratchet`
- 为什么：team.TaskStatus 有 3 个终态谓词（2 个在用、1 个死代码），其中两个对 cancelled 给出不同答案，已造成 task 无法进入/离开 cancelled 的死锁。
- 当前违规数：3（基线 3）

备注（登记项，不参与门禁）：

- 未类型化终态谓词（登记，不门禁）: internal/agentcontrol/global_agent_store.go:1561 agentcontrol.agentWakeEventTerminal(string)
- 未类型化终态谓词（登记，不门禁）: internal/supervision/background_job.go:49 supervision.IsTerminalBackgroundJobStatus(string)
- 未类型化终态谓词（登记，不门禁）: internal/supervision/execution_run.go:89 supervision.IsJoinTerminalStatus(string)
- 未类型化终态谓词（登记，不门禁）: internal/supervision/execution_run.go:95 supervision.RunStatusTerminal(string)
- 未类型化终态谓词（登记，不门禁）: internal/supervision/metrics_readout.go:290 supervision.runSuccessTerminal(string)
- 未类型化终态谓词（登记，不门禁）: internal/supervision/resume_context.go:43 supervision.obligationTerminal(string)
- 未类型化终态谓词（登记，不门禁）: internal/team/team_run_lifecycle_sqlite.go:430 team.isTerminalProductRunStatus(string)

| 位置 | 明细 |
|---|---|
| `internal/team/agent_task_registry.go:1916` | 类型 team.TaskStatus 上有 3 个终态谓词 [team.isAgentControlTerminalTaskStatus, team.isAgentControlClosedTaskStatus, team.IsTerminalTaskStatus] |
| `internal/team/agent_task_registry.go:1925` | 类型 team.TaskStatus 上有 3 个终态谓词 [team.isAgentControlTerminalTaskStatus, team.isAgentControlClosedTaskStatus, team.IsTerminalTaskStatus] |
| `internal/team/types.go:61` | 类型 team.TaskStatus 上有 3 个终态谓词 [team.isAgentControlTerminalTaskStatus, team.isAgentControlClosedTaskStatus, team.IsTerminalTaskStatus] |

## A2 义务身份不得用字符串前缀分派

- 策略：`ratchet`
- 为什么：I-2：义务应是 Obligation{Kind,ID} 类型。前缀分派使新增义务族必然漏改，且编译器无法发现。
- 当前违规数：22（基线 22）

| 位置 | 明细 |
|---|---|
| `internal/subagentbatch/turn_suspension.go:310` | 义务标签 helper: IsAgentSessionObligation |
| `internal/subagentbatch/turn_suspension.go:348` | strings.HasPrefix 按义务标签分派 "AgentSessionObligationPrefix" |
| `internal/subagentbatch/turn_suspension.go:355` | strings.HasPrefix 按义务标签分派 "AgentSessionObligationPrefix" |
| `internal/subagentbatch/turn_suspension.go:358` | strings.TrimPrefix 按义务标签分派 "AgentSessionObligationPrefix" |
| `internal/subagentbatch/turn_suspension.go:368` | 义务标签 helper: IsAgentSessionObligation |
| `internal/subagentbatch/turn_suspension.go:369` | 义务标签 helper: AgentSessionIDFromObligation |
| `internal/subagentbatch/turn_suspension.go:370` | 义务标签 helper: IsTeamObligation |
| `internal/subagentbatch/turn_suspension.go:371` | 义务标签 helper: TeamIDFromObligation |
| `internal/subagentbatch/turn_suspension.go:372` | 义务标签 helper: IsBackgroundJobObligation |
| `internal/subagentbatch/turn_suspension.go:373` | 义务标签 helper: BackgroundJobIDFromObligation |
| `internal/subagentbatch/turn_suspension.go:391` | 义务标签 helper: AgentSessionIDFromObligation |
| `internal/subagentbatch/turn_suspension.go:413` | strings.HasPrefix 按义务标签分派 "TeamObligationPrefix" |
| `internal/subagentbatch/turn_suspension.go:420` | strings.HasPrefix 按义务标签分派 "TeamObligationPrefix" |
| `internal/subagentbatch/turn_suspension.go:423` | strings.TrimPrefix 按义务标签分派 "TeamObligationPrefix" |
| `internal/subagentbatch/turn_suspension.go:438` | 义务标签 helper: TeamIDFromObligation |
| `internal/subagentbatch/turn_suspension.go:461` | strings.HasPrefix 按义务标签分派 "BackgroundJobObligationPrefix" |
| `internal/subagentbatch/turn_suspension.go:468` | strings.HasPrefix 按义务标签分派 "BackgroundJobObligationPrefix" |
| `internal/subagentbatch/turn_suspension.go:471` | strings.TrimPrefix 按义务标签分派 "BackgroundJobObligationPrefix" |
| `internal/subagentbatch/turn_suspension.go:486` | 义务标签 helper: BackgroundJobIDFromObligation |
| `internal/subagentbatch/turn_suspension.go:528` | 义务标签 helper: IsAgentSessionObligation |
| `internal/subagentbatch/turn_suspension.go:528` | 义务标签 helper: IsBackgroundJobObligation |
| `internal/subagentbatch/turn_suspension.go:528` | 义务标签 helper: IsTeamObligation |

## A3 跨包状态比较必须收敛到 phaseFrom* 适配器

- 策略：`ratchet`
- 为什么：I-3：109 处跨词汇转换点，任何状态语义修正都要人工核对 109 处。Phase 3 后目标 ≤ 8。
- 当前违规数：82（基线 82）

| 位置 | 明细 |
|---|---|
| `internal/agent/loop.go:9583` | 跨包状态 case subagentbatch.TurnSettlementRetryExhausted |
| `internal/agent/loop.go:9583` | 跨包状态 case subagentbatch.TurnSettlementStale |
| `internal/agent/result_contract.go:140` | 跨包状态比较 agentresult.StatusSucceeded |
| `internal/agent/subagent_batch_coordinator.go:649` | 跨包状态比较 subagentbatch.BatchQueued |
| `internal/agent/subagent_batch_coordinator.go:844` | 跨包状态比较 subagentbatch.BatchCanceled |
| `internal/agent/subagent_batch_coordinator.go:899` | 跨包状态比较 subagentbatch.BatchCanceled |
| `internal/agent/subagent_batch_coordinator.go:923` | 跨包状态比较 subagentbatch.BatchCanceled |
| `internal/agent/subagent_batch_coordinator.go:945` | 跨包状态比较 subagentbatch.BatchCanceled |
| `internal/agent/subagent_batch_coordinator.go:1086` | 跨包状态比较 subagentbatch.BatchCanceled |
| `internal/agent/subagent_batch_coordinator.go:1159` | 跨包状态比较 subagentbatch.BatchParked |
| `internal/agent/subagent_batch_coordinator.go:1393` | 跨包状态比较 subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:1409` | 跨包状态比较 subagentbatch.BatchParked |
| `internal/agent/subagent_batch_coordinator.go:1432` | 跨包状态比较 subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:1538` | 跨包状态比较 subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:1561` | 跨包状态比较 subagentbatch.BatchParked |
| `internal/agent/subagent_batch_coordinator.go:1577` | 跨包状态比较 subagentbatch.BatchRunning |
| `internal/agent/subagent_batch_coordinator.go:1641` | 跨包状态比较 subagentbatch.BatchRunning |
| `internal/agent/subagent_batch_coordinator.go:1676` | 跨包状态 case subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:1678` | 跨包状态 case subagentbatch.TaskRunning |
| `internal/agent/subagent_batch_coordinator.go:1700` | 跨包状态比较 subagentbatch.TaskRunning |
| `internal/agent/subagent_batch_coordinator.go:1704` | 跨包状态比较 subagentbatch.TaskRunning |
| `internal/agent/subagent_batch_coordinator.go:1718` | 跨包状态比较 subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:1776` | 跨包状态比较 subagentbatch.BatchParked |
| `internal/agent/subagent_batch_coordinator.go:1868` | 跨包状态 case subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:1900` | 跨包状态 case subagentbatch.TaskSucceeded |
| `internal/agent/subagent_batch_coordinator.go:1902` | 跨包状态 case subagentbatch.TaskFailed |
| `internal/agent/subagent_batch_coordinator.go:1902` | 跨包状态 case subagentbatch.TaskFailedWithResult |
| `internal/agent/subagent_batch_coordinator.go:2010` | 跨包状态比较 subagentbatch.BatchQueued |
| `internal/agent/subagent_batch_coordinator.go:2010` | 跨包状态比较 subagentbatch.BatchRunning |
| `internal/agent/subagent_batch_coordinator.go:2013` | 跨包状态比较 subagentbatch.BatchRunning |
| `internal/agent/subagent_batch_coordinator.go:2038` | 跨包状态比较 subagentbatch.BatchRunning |
| `internal/agent/subagent_batch_coordinator.go:2376` | 跨包状态比较 subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:2441` | 跨包状态比较 subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:2447` | 跨包状态比较 subagentbatch.TaskPending |
| `internal/agent/subagent_batch_coordinator.go:2447` | 跨包状态比较 subagentbatch.TaskReady |
| `internal/agent/subagent_batch_coordinator.go:2467` | 跨包状态比较 subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:2467` | 跨包状态比较 subagentbatch.TaskRunning |
| `internal/agent/subagent_batch_coordinator.go:2489` | 跨包状态比较 subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:2518` | 跨包状态比较 subagentbatch.BatchCanceled |
| `internal/agent/subagent_batch_coordinator.go:2530` | 跨包状态比较 subagentbatch.BatchCanceled |
| `internal/agent/subagent_batch_coordinator.go:2530` | 跨包状态比较 subagentbatch.TaskCanceled |
| `internal/agent/subagent_batch_coordinator.go:2537` | 跨包状态比较 subagentbatch.TaskFailed |
| `internal/agent/subagent_batch_coordinator.go:2537` | 跨包状态比较 subagentbatch.TaskFailedWithResult |
| `internal/agent/subagent_batch_coordinator.go:2537` | 跨包状态比较 subagentbatch.TaskSucceeded |
| `internal/agent/subagent_batch_coordinator.go:2539` | 跨包状态 case subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:2539` | 跨包状态 case subagentbatch.TaskPending |
| `internal/agent/subagent_batch_coordinator.go:2539` | 跨包状态 case subagentbatch.TaskReady |
| `internal/agent/subagent_batch_coordinator.go:2568` | 跨包状态 case subagentbatch.TaskRunning |
| `internal/agent/subagent_batch_coordinator.go:2774` | 跨包状态比较 subagentbatch.TaskFailed |
| `internal/agent/subagent_batch_coordinator.go:2779` | 跨包状态比较 subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:2803` | 跨包状态比较 subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:2811` | 跨包状态比较 subagentbatch.TaskParked |
| `internal/agent/subagent_batch_coordinator.go:2921` | 跨包状态比较 subagentbatch.BatchParked |
| `internal/agent/subagent_batch_coordinator.go:2982` | 跨包状态比较 subagentbatch.BatchCanceled |
| `internal/agent/subagent_batch_coordinator.go:3086` | 跨包状态比较 subagentbatch.BatchCanceled |
| `internal/agent/subagent_batch_coordinator.go:3278` | 跨包状态 case subagentbatch.BatchFailed |
| `internal/agent/subagent_batch_coordinator.go:3280` | 跨包状态 case subagentbatch.BatchCanceled |
| `internal/agent/subagent_batch_coordinator.go:3282` | 跨包状态 case subagentbatch.BatchTimedOut |
| `internal/agent/subagent_batch_coordinator.go:3284` | 跨包状态 case subagentbatch.BatchOrphaned |
| `internal/agent/subagent_batch_coordinator.go:3492` | 跨包状态 case subagentbatch.TaskSucceeded |
| `internal/agent/subagent_batch_coordinator.go:3495` | 跨包状态 case subagentbatch.TaskFailed |
| `internal/agent/subagent_batch_coordinator.go:3495` | 跨包状态 case subagentbatch.TaskFailedWithResult |
| `internal/agent/subagent_batch_coordinator.go:3498` | 跨包状态 case subagentbatch.TaskCanceled |
| `internal/agent/subagent_batch_coordinator.go:3501` | 跨包状态 case subagentbatch.TaskTimedOut |
| `internal/supervision/obligation_source.go:271` | 跨包状态比较 subagentbatch.BatchPartiallyCompleted |
| `internal/supervision/obligation_source.go:390` | 跨包状态 case subagentbatch.BatchCompleted |
| `internal/supervision/obligation_source.go:392` | 跨包状态 case subagentbatch.BatchFailed |
| `internal/supervision/obligation_source.go:394` | 跨包状态 case subagentbatch.BatchCanceled |
| `internal/supervision/obligation_source.go:396` | 跨包状态 case subagentbatch.BatchTimedOut |
| `internal/supervision/obligation_source.go:398` | 跨包状态 case subagentbatch.BatchOrphaned |
| `internal/supervision/obligation_source.go:400` | 跨包状态 case subagentbatch.BatchParked |
| `internal/supervision/obligation_source.go:400` | 跨包状态 case subagentbatch.BatchPartiallyCompleted |
| `internal/supervision/obligation_source.go:400` | 跨包状态 case subagentbatch.BatchRunning |
| `internal/supervision/obligation_source.go:413` | 跨包状态 case subagentbatch.TaskSucceeded |
| `internal/supervision/obligation_source.go:415` | 跨包状态 case subagentbatch.TaskFailed |
| `internal/supervision/obligation_source.go:415` | 跨包状态 case subagentbatch.TaskFailedWithResult |
| `internal/supervision/obligation_source.go:417` | 跨包状态 case subagentbatch.TaskCanceled |
| `internal/supervision/obligation_source.go:419` | 跨包状态 case subagentbatch.TaskTimedOut |
| `internal/supervision/obligation_source.go:421` | 跨包状态 case subagentbatch.TaskSkipped |
| `internal/supervision/obligation_source.go:423` | 跨包状态 case subagentbatch.TaskParked |
| `internal/supervision/obligation_source.go:423` | 跨包状态 case subagentbatch.TaskReady |
| `internal/supervision/obligation_source.go:423` | 跨包状态 case subagentbatch.TaskRunning |

## A4 健康/停滞判定必须单源

- 策略：`ratchet`
- 为什么：现有 5 处独立判定（阶梯 / alerts / snapshot / metrics / watchdog），阈值各不相同，同一 run 可同时被判为 stalled 与 healthy。Phase 6 后目标 1。
- 当前违规数：8（基线 8）

| 位置 | 明细 |
|---|---|
| `internal/supervision/alerts.go:72` | 健康判定函数: EvaluateAlerts |
| `internal/supervision/execution_supervisor.go:721` | 健康判定函数: evaluateRunLadder |
| `internal/supervision/execution_supervisor.go:843` | 健康判定函数: progressStalled |
| `internal/supervision/execution_supervisor.go:1298` | 健康判定函数: watchdogForceTerminal |
| `internal/supervision/execution_supervisor.go:1661` | 健康判定函数: runHealthy |
| `internal/supervision/metrics_readout.go:128` | 健康判定函数: ComputeRuntimeCancelMetrics |
| `internal/supervision/metrics_readout.go:192` | 健康判定函数: ComputeRuntimeCancelMetricsFromRuns |
| `internal/supervision/metrics_readout.go:333` | 健康判定函数: MisKillCandidatesFromRuns |

## A5 状态列写入必须走唯一转移函数

- 策略：`ratchet`
- 为什么：7 处内联 allowed-from 集合写在 SQL 里，状态机因此无法被穷举测试。
- 当前违规数：10（基线 10）

| 位置 | 明细 |
|---|---|
| `internal/supervision/execution_store.go:469` | SQL 直接写状态列（绕过唯一转移函数） |
| `internal/supervision/execution_store.go:511` | SQL 直接写状态列（绕过唯一转移函数） |
| `internal/supervision/sqlite_resume_claim.go:82` | SQL 直接写状态列（绕过唯一转移函数） |
| `internal/supervision/sqlite_resume_claim.go:180` | SQL 直接写状态列（绕过唯一转移函数） |
| `internal/supervision/sqlite_resume_claim.go:246` | SQL 直接写状态列（绕过唯一转移函数） |
| `internal/supervision/sqlite_resume_claim.go:340` | SQL 直接写状态列（绕过唯一转移函数） |
| `internal/supervision/sqlite_resume_claim.go:375` | SQL 直接写状态列（绕过唯一转移函数） |
| `internal/supervision/sqlite_store.go:1223` | SQL 直接写状态列（绕过唯一转移函数） |
| `internal/supervision/sqlite_store.go:1764` | SQL 直接写状态列（绕过唯一转移函数） |
| `internal/supervision/sqlite_store.go:2263` | SQL 直接写状态列（绕过唯一转移函数） |

## A6 禁止新增兼容开关（三态 *bool）

- 策略：`freeze:6`
- 为什么：禁令 P1。6 个三态开关的 nil 语义不一致（TurnEndCheck nil=关，其余 nil=开），行为已无法从代码推断。
- 当前违规数：6（基线 6）

备注（登记项，不参与门禁）：

- 同名开关在多个结构重复定义 AutoExtendHealthy: Config.AutoExtendHealthy *bool | ExecutionSupervisorConfig.AutoExtendHealthy *bool
- 同名开关在多个结构重复定义 EscalateFirst: Config.EscalateFirst *bool | ExecutionSupervisorConfig.EscalateFirst *bool

| 位置 | 明细 |
|---|---|
| `internal/supervision/config.go:73` | Config.TurnEndCheck *bool |
| `internal/supervision/config.go:106` | Config.ApprovalTerminalGuard *bool |
| `internal/supervision/config.go:116` | Config.TriggerTurnAuto *bool |
| `internal/supervision/config.go:124` | Config.EscalateFirst *bool |
| `internal/supervision/config.go:128` | Config.SuspensionEnabled *bool |
| `internal/supervision/config.go:154` | Config.AutoExtendHealthy *bool |

## A7 依赖方向：控制面不得反向依赖存储与宿主

- 策略：`ratchet`
- 为什么：supervision 有 11 个文件 import subagentbatch（存储包）；反向依赖让控制面与持久化无法独立演化。
- 当前违规数：6（基线 6）

| 位置 | 明细 |
|---|---|
| `internal/supervision/batch_progress.go:1` | 控制面依赖存储包 subagentbatch（Phase 3 后应只依赖其类型） |
| `internal/supervision/obligation_source.go:1` | 控制面依赖存储包 subagentbatch（Phase 3 后应只依赖其类型） |
| `internal/supervision/resume_admission.go:1` | 控制面依赖存储包 subagentbatch（Phase 3 后应只依赖其类型） |
| `internal/supervision/settled_turn_wake.go:1` | 控制面依赖存储包 subagentbatch（Phase 3 后应只依赖其类型） |
| `internal/supervision/wait_feedback.go:1` | 控制面依赖存储包 subagentbatch（Phase 3 后应只依赖其类型） |
| `internal/supervision/wake_consumer.go:1` | 控制面依赖存储包 subagentbatch（Phase 3 后应只依赖其类型） |

## A8 不得存在无引用的未导出函数

- 策略：`ratchet`
- 为什么：isAgentControlClosedTaskStatus 与 IsTerminalTaskStatus 语义重复且 0 调用点，是重复谓词的直接证据。
- 当前违规数：2（基线 2）

| 位置 | 明细 |
|---|---|
| `internal/team/agent_task_registry.go:1925` | 无引用的未导出函数: isAgentControlClosedTaskStatus |
| `internal/team/sqlite_store.go:6573` | 无引用的未导出函数: resolveDSN |

