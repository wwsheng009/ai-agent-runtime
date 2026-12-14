# 旧协调架构删除清单

> 状态：执行清单，2026-12-13。目标不是兼容旧路径，而是删除旧父 turn 协调架构。
> 执行原则：只删除，不为旧测试保留适配，不新增兼容字段，不双写，不影子运行。

## 1. 保留的新架构

只保留以下组件作为父 turn 协调路径。

```text
backend/internal/agentmailbox
backend/internal/agentcoord
backend/internal/agentmailboxadapter
backend/internal/subagentbatch/child_report_outbox.go
backend/internal/subagentbatch/recovery_snapshot.go 的 outbox 写入
```

职责边界。

- `subagentbatch` 只在 child task 终态事务里写 outbox。
- `agentmailbox` 负责消息、游标、relay 和 durable 投递。
- `agentcoord.ParentCoordinator` 负责 StepGate、TurnGate 和父端快照。
- 父 turn 的 required task id 直接来自 batch store 的 `parent_turn_id` 与 task 行。
- 父模型只接收邮箱消息。
- 旧 `TurnSuspension`、旧 obligation join、旧 resume prompt、旧 `AgentWaitResult` 账本不再参与父 turn。

## 2. 删除清单

### 2.1 父模型可见契约

删除以下字段和序列化路径。

```text
backend/internal/toolbroker/types.go
  AgentWaitResult.Obligations
  AgentWaitResult.TerminalCount
  AgentWaitResult.TerminalDelta
  AgentWaitResult.WaitBudgetExhausted
  AgentWaitResult.WaitBudgetConsecutive
  AgentWaitResult.WaitBudgetLimit
  AgentWaitResult.ChildrenSettled
  AgentWaitResult.FinalizationRequired
  AgentWaitResult.MarshalJSON 中为旧账本服务的分支
  AgentWaitObligation
  AgentWaitReceipt 的父模型可见序列化
```

删除以下旧等待装配和账本计算。

```text
backend/internal/toolbroker/agent_wait_flow.go
backend/internal/toolbroker/agent_wait_completion.go
backend/internal/toolbroker/agent_wait_job.go
backend/internal/toolbroker/agent_wait_receipt.go
backend/internal/toolbroker/agent_wait_stopped_replay.go
backend/internal/toolbroker/agent_wait_terminal.go
backend/internal/toolbroker/agent_wait_session.go
```

删除对应测试。

```text
backend/internal/toolbroker/agent_wait_budget_test.go
backend/internal/toolbroker/agent_wait_completion_test.go
backend/internal/toolbroker/agent_wait_flow_test.go
backend/internal/toolbroker/agent_wait_generation_fence_test.go
backend/internal/toolbroker/agent_wait_job_pages_test.go
backend/internal/toolbroker/agent_wait_job_test.go
backend/internal/toolbroker/agent_wait_ledger_test.go
backend/internal/toolbroker/agent_wait_receipt_test.go
backend/internal/toolbroker/agent_wait_session_test.go
backend/internal/toolbroker/agent_wait_terminal_test.go
backend/internal/toolbroker/broker_team_wait_budget_test.go
```

### 2.2 旧父 turn 状态机

删除以下 durable suspension、obligation、lease、attempt、epoch 和唤醒状态代码。

```text
backend/internal/subagentbatch/turn_suspension.go
backend/internal/subagentbatch/turn_suspension_append.go
backend/internal/subagentbatch/turn_suspension_clear.go
backend/internal/subagentbatch/turn_suspension_kinds.go
backend/internal/subagentbatch/turn_suspension_lock.go
backend/internal/subagentbatch/turn_suspension_references.go
backend/internal/subagentbatch/settlement_snapshot.go
backend/internal/subagentbatch/turn_state.go
backend/internal/subagentbatch/turn_transition_sql.go
backend/internal/subagentbatch/turn_attention.go
backend/internal/subagentbatch/turn_sweep.go
backend/internal/subagentbatch/turn_resume_receipts.go
backend/internal/subagentbatch/turn_results_consumption.go
backend/internal/subagentbatch/turn_wake_admission.go
backend/internal/subagentbatch/sqlite_turn_suspension.go
backend/internal/subagentbatch/obligation_resolver.go
backend/internal/subagentbatch/obligation_view.go
backend/internal/subagentbatch/wait_ledger.go
```

删除对应测试。

```text
backend/internal/subagentbatch/obligation_join_policy_test.go
backend/internal/subagentbatch/obligation_normalize_test.go
backend/internal/subagentbatch/obligation_resolver_join_test.go
backend/internal/subagentbatch/obligation_resolver_matrix_test.go
backend/internal/subagentbatch/obligation_resolver_test.go
backend/internal/subagentbatch/obligation_state_shared_test.go
backend/internal/subagentbatch/obligation_view_consistency_test.go
backend/internal/subagentbatch/obligation_view_execution_value_test.go
backend/internal/subagentbatch/obligation_view_mapping_test.go
backend/internal/subagentbatch/obligation_view_test.go
backend/internal/subagentbatch/parked_turn_state_test.go
backend/internal/subagentbatch/sqlite_turn_suspension_test.go
backend/internal/subagentbatch/turn_attention_test.go
backend/internal/subagentbatch/turn_results_consumption_test.go
backend/internal/subagentbatch/turn_resume_receipts_test.go
backend/internal/subagentbatch/turn_state_columns_migration_test.go
backend/internal/subagentbatch/turn_state_invariants_test.go
backend/internal/subagentbatch/turn_state_lease_invariants_test.go
backend/internal/subagentbatch/turn_suspension_concurrency_test.go
backend/internal/subagentbatch/turn_suspension_drop_legacy_columns_test.go
backend/internal/subagentbatch/turn_suspension_kinds_test.go
backend/internal/subagentbatch/turn_suspension_lock_test.go
backend/internal/subagentbatch/turn_suspension_park_merge_test.go
backend/internal/subagentbatch/turn_suspension_settled_test.go
backend/internal/subagentbatch/turn_suspension_state_fields_test.go
backend/internal/subagentbatch/turn_suspension_state_migration_test.go
backend/internal/subagentbatch/turn_suspension_status_lease_test.go
backend/internal/subagentbatch/turn_sweep_test.go
backend/internal/subagentbatch/turn_transition_sql_test.go
backend/internal/subagentbatch/turn_wake_admission_test.go
backend/internal/subagentbatch/wait_ledger_test.go
```

保留 `subagentbatch` 的 batch、task、result、outbox、recovery 和 SQLite 事务代码。

### 2.3 旧 supervision resume

删除以下旧 obligation prompt、resume context、resume prompt、partial report 和 wake 收据代码。

```text
backend/internal/supervision/turn_resume_service.go
backend/internal/supervision/turn_resume_recovery.go
backend/internal/supervision/turn_resume_context.go
backend/internal/supervision/resume_context.go
backend/internal/supervision/resume_prompt.go
backend/internal/supervision/resume_cohort.go
backend/internal/supervision/resume_announce.go
backend/internal/supervision/resume_batch_results.go
backend/internal/supervision/resume_dispatcher.go
backend/internal/supervision/resume_dispatcher_compat.go
backend/internal/supervision/resume_gate.go
backend/internal/supervision/resume_results.go
backend/internal/supervision/resume_results_receipt.go
backend/internal/supervision/obligation_source.go
backend/internal/supervision/partial_report.go
backend/internal/supervision/turn_attention.go
backend/internal/supervision/wake_compat_types.go
backend/internal/supervision/sqlite_resume_metrics.go
```

删除对应测试。

```text
backend/internal/supervision/obligation_source_parked_obligations_test.go
backend/internal/supervision/obligation_source_test.go
backend/internal/supervision/partial_report_service_test.go
backend/internal/supervision/partial_report_wiring_test.go
backend/internal/supervision/resume_announce_test.go
backend/internal/supervision/resume_cohort_test.go
backend/internal/supervision/resume_context_legacy_turn_test.go
backend/internal/supervision/resume_metrics_test.go
backend/internal/supervision/resume_prompt_partial_test.go
backend/internal/supervision/resume_prompt_test.go
backend/internal/supervision/resume_results_receipt_test.go
backend/internal/supervision/resume_results_test.go
backend/internal/supervision/resume_test_helpers_test.go
backend/internal/supervision/turn_attention_test.go
backend/internal/supervision/turn_resume_busy_partial_test.go
backend/internal/supervision/turn_resume_cancellation_test.go
backend/internal/supervision/turn_resume_complete_test.go
backend/internal/supervision/turn_resume_concurrent_test.go
backend/internal/supervision/turn_resume_context_test.go
backend/internal/supervision/turn_resume_crash_window_test.go
backend/internal/supervision/turn_resume_deferred_settlement_test.go
backend/internal/supervision/turn_resume_gates_test.go
backend/internal/supervision/turn_resume_inject_test.go
backend/internal/supervision/turn_resume_lease_interleave_test.go
backend/internal/supervision/turn_resume_parent_test.go
backend/internal/supervision/turn_resume_process_exit_test.go
backend/internal/supervision/turn_resume_recovery_test.go
backend/internal/supervision/turn_resume_retry_ceiling_test.go
backend/internal/supervision/turn_resume_service_test.go
```

### 2.4 旧 agent loop 父 turn park 与 settle

删除 `backend/internal/agent/loop.go` 中以下函数和调用点。

```text
parkBackgroundTurn
joinParkedTurnRecord
persistParkedTurn
turnSuspensionHasID
mergeParkedTurnPolicies
parkedTurnObligationsSettled
obligationResolvers
mergeParkedTurnIDs
parkTeamObligation
parkTeamObligationsFromResults
parkBackgroundJobObligationsFromResults
backgroundJobResultIdentity
parkBackgroundJobObligation
settleParkedTurnOnRunEnd
settleTurnRecords
projectParkedTurnRetryBump
emitParkedTurnSettled
turnSuspensionHasChildResults
turnStillParked
markTurnResultsConsumed
synthesisWaitResult
```

删除 `backend/internal/agent/suspension_projector.go`、`backend/internal/agent/turn_history_barrier.go`、`backend/internal/agent/child_results_receipt.go` 中仅为旧父 turn 收尾和结果消费服务的代码。

删除 agent 包内旧父 turn 测试。

```text
backend/internal/agent/turn_resume_e2e_test.go
backend/internal/agent/turn_resume_outcome_e2e_test.go
backend/internal/agent/turn_resume_repark_e2e_test.go
backend/internal/agent/turn_resume_restart_e2e_test.go
backend/internal/agent/turn_resume_timeout_e2e_test.go
backend/internal/agent/turn_settlement_test.go
backend/internal/agent/turn_settlement_interleave_test.go
backend/internal/agent/turn_suspension_background_job_test.go
backend/internal/agent/turn_suspension_events_test.go
backend/internal/agent/turn_suspension_park_merge_test.go
backend/internal/agent/turn_suspension_team_test.go
backend/internal/agent/terminal_wait_settlement_test.go
backend/internal/agent/child_results_loop_test.go
backend/internal/agent/child_results_receipt_test.go
backend/internal/agent/child_results_generation_test.go
backend/internal/agent/loop_synthesis_test.go
backend/internal/agent/loop_child_result_read_receipt_test.go
backend/internal/agent/subagent_batch_parked_test.go
```

### 2.5 CLI 宿主

删除以下旧 resume、parked、obligation、wait ledger、critical delivery 和 partial report 接线。

```text
backend/cmd/aicli/commands/chat_actor_direct_nudge.go
backend/cmd/aicli/commands/chat_actor_reconcile.go
backend/cmd/aicli/commands/chat_actor_terminal_wait.go
backend/cmd/aicli/commands/chat_actor_terminal_wait_test.go
backend/cmd/aicli/commands/chat_actor_partial_report.go
backend/cmd/aicli/commands/chat_actor_critical_delivery.go
backend/cmd/aicli/commands/chat_actor_critical_delivery_test.go
backend/cmd/aicli/commands/chat_actor_agent_obligations.go
backend/cmd/aicli/commands/chat_actor_agent_obligations_test.go
backend/cmd/aicli/commands/chat_actor_agent_obligations_teammate_test.go
backend/cmd/aicli/commands/chat_actor_background_job_obligations.go
backend/cmd/aicli/commands/chat_actor_team_obligations.go
backend/cmd/aicli/commands/chat_actor_team_obligations_test.go
backend/cmd/aicli/commands/chat_actor_resume_results.go
backend/cmd/aicli/commands/chat_actor_resume_admission_test.go
backend/cmd/aicli/commands/chat_actor_wait_ledger_test.go
backend/cmd/aicli/commands/chat_actor_wait_obligations_direct_test.go
backend/cmd/aicli/commands/chat_actor_parked_batch_resume.go
backend/cmd/aicli/commands/chat_actor_parked_sweep_test.go
backend/cmd/aicli/commands/chat_parked_status.go
backend/cmd/aicli/commands/chat_parked_status_test.go
backend/cmd/aicli/commands/chat_debug_supervision.go
backend/cmd/aicli/commands/chat_debug_supervision_cas_test.go
backend/cmd/aicli/commands/chat_debug_supervision_progress_test.go
backend/cmd/aicli/commands/chat_debug_supervision_test.go
backend/cmd/aicli/commands/chat_supervision.go
backend/cmd/aicli/commands/chat_supervision_tools.go
backend/cmd/aicli/commands/chat_supervision_tools_test.go
backend/cmd/aicli/commands/chat_supervision_result_tools_test.go
backend/cmd/aicli/commands/chat_supervision_scope_test.go
backend/cmd/aicli/commands/turn_resume_e2e_test.go
backend/cmd/aicli/commands/critical_delivery_fallback_test.go
```

保留 mailbox、relay、`ParentCoordinator` 和宿主生命周期接线。

### 2.6 API 宿主

删除以下旧 resume、parked、obligation、wait ledger、critical delivery 和 partial report 接线。

```text
backend/internal/api/runtimeapi/supervision_direct_nudge.go
backend/internal/api/runtimeapi/supervision_partial_report.go
backend/internal/api/runtimeapi/supervision_critical_delivery.go
backend/internal/api/runtimeapi/supervision_deferred_resume.go
backend/internal/api/runtimeapi/supervision_batch_parked_resume.go
backend/internal/api/runtimeapi/supervision_batch_projector.go
backend/internal/api/runtimeapi/supervision_batch_recovery.go
backend/internal/api/runtimeapi/supervision_parked_repair.go
backend/internal/api/runtimeapi/supervision_parked_state.go
backend/internal/api/runtimeapi/supervision_progress_check.go
backend/internal/api/runtimeapi/supervision_progress_mirror.go
backend/internal/api/runtimeapi/supervision_resume_results.go
backend/internal/api/runtimeapi/supervision_turn_events.go
backend/internal/api/runtimeapi/session_agent_obligations.go
backend/internal/api/runtimeapi/session_agent_terminal_wait.go
backend/internal/api/runtimeapi/session_background_job_obligations.go
backend/internal/api/runtimeapi/session_team_obligations.go
```

删除对应测试。

```text
backend/internal/api/runtimeapi/session_agent_obligations_test.go
backend/internal/api/runtimeapi/session_agent_terminal_wait_test.go
backend/internal/api/runtimeapi/session_agent_wait_ledger_ctx_test.go
backend/internal/api/runtimeapi/session_agent_wait_ledger_test.go
backend/internal/api/runtimeapi/supervision_batch_projector_test.go
backend/internal/api/runtimeapi/supervision_batch_recovery_test.go
backend/internal/api/runtimeapi/supervision_deferred_resume_test.go
backend/internal/api/runtimeapi/supervision_event_delivery_test.go
backend/internal/api/runtimeapi/supervision_parked_state_test.go
backend/internal/api/runtimeapi/supervision_parked_sweep_test.go
backend/internal/api/runtimeapi/supervision_progress_check_api_test.go
backend/internal/api/runtimeapi/supervision_progress_check_test.go
backend/internal/api/runtimeapi/supervision_progress_mirror_source_test.go
backend/internal/api/runtimeapi/supervision_resume_admission_test.go
backend/internal/api/runtimeapi/supervision_results_receipt_test.go
backend/internal/api/runtimeapi/supervision_turn_events_test.go
backend/internal/api/runtimeapi/turn_resume_e2e_test.go
backend/internal/api/runtimeapi/critical_delivery_fallback_test.go
```

### 2.7 UI 旧 parked 投影

删除旧 parked turn UI 和重复完成布尔值。

```text
backend/cmd/aicli/commands/web/js/parked.js
backend/cmd/aicli/commands/web_parked_turn_asset_test.go
```

删除 `chat_parked_status.go` 后，UI 只从邮箱聚合和 durable turn terminal 派生完成状态。

## 3. 一次性执行顺序

严格按顺序执行，不插入兼容层。

1. 停止新 turn 写 `TurnSuspension`。
2. 删除父模型可见 obligation、lease、attempt、epoch、budget 和 resume 字段。
3. 删除旧 `agent_wait` 账本外壳。
4. 删除 `TurnSuspension`、obligation join、resume prompt 和 partial report。
5. 删除 agent loop 的 park/settle 调用点。
6. 删除 CLI 和 API 旧接线。
7. 删除旧测试和旧 UI。
8. 保留 `agentmailbox`、`agentcoord`、outbox 和 relay。
9. 编译失败时继续删除旧调用方，不恢复旧路径。

## 4. 完成判定

- 父 turn 不再写 `TurnSuspension`。
- 父模型不可见 obligation、lease、epoch、attempt、budget、batch 内部状态。
- `agent_wait` 只返回邮箱消息和等待条件。
- 父 turn 收尾只调用 `ParentCoordinator`。
- 旧 `TurnResumeService`、`AgentWaitFlow`、obligation join 和 resume prompt 文件不存在。
- 不再有双写、影子模式或兼容分支。

## 5. 执行结果

已按本清单删除旧文件和旧引用。

- `backend` 生产代码中 `TurnSuspension`、`TurnResumeService`、`AgentWaitFlow`、`AgentWaitObligation`、`SettlementSnapshot`、`WaitLedger`、`ObligationView`、`ParentTurnSnapshot`、`SuspendedTurnID`、`TurnParked`、`ResumeDelivery`、`ResumeContext` 引用为 0。
- `backend` 测试代码中 `TurnSuspension`、`TurnResumeService`、`AgentWaitFlow`、`AgentWaitObligation`、`SettlementSnapshot`、`WaitLedger`、`ObligationView`、`ParentTurnSnapshot`、`SuspendedTurnID`、`ResumeDelivery`、`ResumeContext` 引用为 0。`TaskParked` / `BatchParked` 仅保留为旧库行的只读状态值，生产代码已无 `task.parked` / `batch.parked` 事件发射点。
- 旧 `agent_wait` 账本、旧 resume prompt、旧 obligation join、旧 parked sweep、旧 critical delivery 接线已删除。
- `agentmailbox`、`agentcoord`、`agentmailboxadapter` 和 `subagentbatch` outbox 保留。
- 本轮尚未运行真实单测。按用户要求在旧入口移除完成前只做编译型检查。
- 编译型检查已通过。`agentcoord`、`agentmailbox`、`agentmailboxadapter`、`subagentbatch`、`toolbroker`、`agent`、`chat`、`agentcontrol`、`agentstatus`、`supervision`、`api/runtimeapi`、`events`、`runtimeobserve`、`connectors`、`acp`、`cmd/aicli/commands`、`cmd/runtime-server` 均返回 `[no tests to run]`。
- `session_runtime_state` 的 `suspended_turn_id` / `suspended_episode_id` 已从 SELECT、UPSERT 和 v28 迁移中删除；旧库升级时 v28 直接 DROP COLUMN。
- `subagentbatch` v21 迁移物理删除 `turn_suspensions`、`parked_turn_states`、`turn_resume_delivery_receipts`、`turn_resume_legacy_repair_receipts`、`turn_attention_receipts`。

## 6. 主 Agent 状态访问审计

主 Agent 不再直接读取或修改子 Agent 执行状态。

- 从模型可见工具面移除 `subagent_list`、`subagent_events`、`subagent_send`、`subagent_followup`、`subagent_input`、`subagent_approve`、`subagent_close`、`subagent_resume`、`subagent_status`、`subagent_inspect_task`、`subagent_ack_lifecycle`、`subagent_control`、`supervision_snapshot`、`supervision_descendants`、`read_agent_result`。
- `Broker.ExecuteToolCall` 对上述工具直接拒绝，避免模型绕过定义面直接调用。
- `subagent_wait` 强制 `MailboxOnly=true`，通过 `agentmailbox` 只读取父邮箱消息，不再接受 child session id 或 batch task id 来读取执行账本。
- 主 Agent 仍可派发 `subagent_spawn`、`subagent_spawn_batch`，并通过 `subagent_wait` 消费邮箱消息。
- 旧 `turn_suspensions` SQLite 表由 `subagentbatch` v21 迁移物理删除；历史 migration 只保证版本号连续，不再作为新 turn 的存储。

> 2026-12-14 后续：纯通信/生命周期操作工具恢复
> （`subagent_list/events/send/followup/input/approve/close/resume`），但
> `subagent_status`、`subagent_ack_lifecycle`、`subagent_control`、
> `supervision_snapshot`、`supervision_descendants` 和 `read_agent_result`
> 不再进入模型面。唯一结果读取工具是 `subagent_inspect_task`；
> mailbox 仍是终态结果的权威消费通道。

## 7. 2026-12-14 收口：父邮箱成为唯一模型可见通道

- CLI 与 API 的父 turn preflight 改为读取 `agentmailbox` 的未读 child reports；父 turn 不再注入 `supervision_lifecycle_notifications` digest。
- CLI/API 的 `subagent_wait` 通过 `agentcoord.ParentCoordinator.ReadNew/WaitNew` 读取同一父邮箱，并在消息进入父历史后推进 consumer cursor。
- 轻量 `subagent_spawn` 终态在本进程内写入同一父邮箱；batch task 仍由 `subagent_child_report_outbox` 在任务终态事务内写入，relay 负责幂等发布。
- 轻量 child 在 spawn 成功后把 child session id 注册为父 turn required task。`ParentCoordinator.Required` 合并 batch task、required background job 和轻量 child。注册失败时 spawn 失败，避免产生不会被 TurnGate 约束的 child。
- child approval/question 写入同一父邮箱的 `attention` 消息。父模型通过 `subagent_wait` 看到请求，并通过用户决策处理；后续 child terminal 消息仍负责解除 TurnGate。
- child completion 和 execution supervisor 不再写旧 AgentControl mailbox。旧 mailbox 只保留普通 agent-to-agent 消息和 Team 控制消息。展示用 completion envelope 只在内存中构造，不形成第二份 durable 权威。
- mailbox terminal 消息对同一 task 保持终态优先。terminal 之后的 progress 或 attention 不会把 task 重新变成 pending。
- `turn_gate` reminder 不再暴露 `recovery_attempt`。preflight 父邮箱 prompt 增加 32 KiB 聚合预算。
- `agent` 循环在最终答复前执行 `ParentCoordinator.TurnDecision`。required 结果未消费时注入一次 turn-gate reminder，要求先 `subagent_wait`；预算耗尽则关闭完成门，不再伪装成功。
- `chat` actor 在发布 finalized 前再次执行 `ParentTurnDecision`。仍有 required 结果未消费时进入 `attention_required`，不写 finalized 身份。
- `background_job` 终态只有在 `finalization_policy=required` 时写入父邮箱；detached 后台作业完成不再生成历史通知积压，也不写 supervision attention。
- 旧 supervision preflight、parked ESC watcher、旧 resume/preflight 测试已移除；旧 `turn_suspensions` 表由 v21 迁移物理删除。
- 本轮修复验证通过：`agentmailbox`、`agentmailboxadapter`、`agentcoord` 全量单测；API/CLI 的 mailbox preflight、wait、attention、required child、background job 定向测试；受影响包编译型检查。

## 8. 2026-12-14 现场复盘：旧 prompt 投影会自行复活通知积压

现场会话：`session_20261213174356_m2yfG3Vq`。

只读核对 `~/.aicli/sessions/session_history.sqlite` 的 `session_prompt_messages`（70 条模型视图）得到：

- 45 条消息包含 `subagent_ack_lifecycle` / `subagent_status` / `supervision_snapshot` 调用或结果。
- 49 条消息包含 `notification_id`。
- 29 条消息包含 `critical_unresolved`。
- 8 条消息包含 `[Child lifecycle preflight]`。
- 会话 metadata 的 `system_prompt_frozen` 仍是旧 supervision 指南；`session_prompt_messages[0]` 是旧 compact 摘要，明确写着“18 条历史生命周期通知的核对与确认”。

因此积压不是来自正在运行的任务，而是来自**旧模型视图本身的回放**：

1. 旧 supervision preflight / `subagent_status` / `subagent_ack_lifecycle` 结果被 compact 进 prompt；
2. `system_prompt_frozen` 把旧工具指南冻结在会话头；
3. 每次 resume 都重新把这段历史送给模型，模型于是继续处理已经不存在的历史通知。

本次修复：

- `system_prompt_frozen` 增加 `system_prompt_contract_version`；版本不匹配时删除旧锚点并重新组合当前 prompt。
- `internal/agent/legacy_coordination.go` 在**模型视图**中移除旧 supervision 工具调用/结果、旧 preflight 文本与相关 compact 段落；durable transcript 不重写。
- 用现场会话的 70 条 `session_prompt_messages` 做只读 fixture 验证：过滤后模型视图为 24 条，上述旧标记全部消失；普通用户对“历史通知”的讨论不会被误删。
- 迁移边界插入一次性提示，明确旧 supervision 通知/parked/obligation/delivery receipt 不再有效，唯一子任务通道是 `subagent_wait` 邮箱报告。
- `subagent_spawn_batch` 终态不再写 supervision notification；只保留 `child_report_outbox -> agentmailbox`。
- 轻量 child 终态不再写 supervision notification；只写邮箱报告。
- required background job 终态改为写父邮箱消息（`TaskID=job_id`），并纳入同一 TurnGate required 集合；detached job 与 monitor tick 不再产生任何父 turn 通知。
- host 的 `ExecutionSupervisor` 默认关闭 lifecycle notification 投影，只保留 durable execution run / 配额 / 恢复决策；需要旧告警的测试/运维宿主可显式打开。
- 父模型工具面移除 `subagent_status`、`subagent_ack_lifecycle`、
  `subagent_control`、`supervision_snapshot`、`supervision_descendants`、
  `read_agent_result`；保留 `subagent_inspect_task` 作为唯一结果读取工具，
  并补 `subagent_answer` 作为 `input_required` attention 的回答入口。

## 9. 2026-12-14 结果读取单路径收口

`subagent_inspect_task` 的结果兜底已完全切到 mailbox v2，不再读取旧
AgentControl completion mailbox。

- 删除 `CombinedCompletionMailboxReader` 和 `agentmailboxadapter.CompletionMailboxReader`。
- `runtimeserver.SupervisionRuntimeHooks` 只接受 `ResultMailbox agentmailbox.Store`。
- 结果读取顺序固定为 batch task `TaskResult` → `agentmailbox` terminal report；
  `source` 词汇固定为 `task_result | mailbox | none`。
- CLI 与 runtime-server 都直接注入 `agentmailbox.Store`，不再做
  `AgentControlMailboxReaderStore` 类型断言。
- child approval/question 的请求边只写 mailbox v2 `attention`；解决边写
  mailbox v2 `progress` 以覆盖旧 attention，不再 dual-write
  `supervision.ProjectApprovalRequestWithDelivery` / `ResolveApprovalRequest`。
- `internal/supervision/approval_projection.go` 及其测试已删除；旧 approval
  notification 投影不再有生产入口。
- `subagent_inspect_task` 不再为旧 completion metadata 保留 usage/workspace 映射；
  mailbox v2 只按自身字段投影 status/summary/result_ref/result_body/partial/
  error_class/retryable。
- batch 终态不再写 `subagent_batch_terminal_mailbox` 或旧 AgentControl
  completion 行。每个 task 的 `child_report_outbox` 由其终态事务写入，relay
  发布到 `agentmailbox`；coordinator 的 batch terminal sink 只做收敛确认，
  不产生父模型消息。
- 模型面补齐 `subagent_answer`：`error_class=input_required` 的 attention
  通过 actor `AnswerQuestion` 回答，`approval_required` 仍走
  `subagent_approve`。`subagent_wait` 在两种 Definitions 分支都只广告邮箱参数
  `after_seq / timeout_ms / peek`，不再广告旧 `id/ids` 账本等待参数。
- 旧 `subagent_control` 的动作映射：`cancel/close/cancel_subtree` 由
  `subagent_close` 承担；`retry` 用 `subagent_resume` + `subagent_followup`
  （或重新 spawn）；`reassign` 属于 Team task graph，走 Team tools。手动
  `extend_deadline` 目前没有模型工具，执行 supervisor 仍保留健康 run 的自动
  extension；若需要人工续期，应新增 mailbox-native 的 target-based 工具，
  不得恢复 notification-id 驱动的旧 `subagent_control`。

旧 AgentControl mailbox 仅保留普通 agent-to-agent 消息、Team 控制消息和
只读调试接口；它不是任何 child 终态或结果的模型可见来源。

## 10. 2026-12-14 batch replay 隔离修复

现场 `session_20261214173516_OftbW3sP` 在 5 分钟恢复轮出现 54 条历史
`subagent.batch.*` 事件。根因不是 mailbox 重复消息，而是 CLI 恢复回调把
`parentSessionID` 传为空串：

- `ReplayTerminalDeliveries("", 512)` 列出全部历史终态 batch；
- `RecoverStaleBatches("", 512)` 也会扫描全部会话；
- 恢复 coordinator 带 live emitter，把历史 batch 以 `replayed:true` 重新发射到当前
  会话的事件流；
- 事件桥对 `subagent.batch.*` 只检查 `SessionID`，未校验 payload 的
  `parent_session_id`，因此其他会话的 replay 事件也进入了当前
  `runtime-events.jsonl`。

修复：

- `ReplayTerminalDeliveries` / `RecoverStaleBatches` 对空 parent session fail closed；
- CLI 恢复路径从 host base session 取 parent session，终端 replay 不再携带 live emitter；
- `RestartReconcilePolicy.RootSessionID` 限定恢复/孤立判定到当前根会话；
- 事件桥对 critical subagent lifecycle 事件校验 payload
  `parent_session_id`，并丢弃带 `replayed:true` 的恢复副本，避免旧日志重放；
- 新增覆盖：空 parent 拒绝、恢复按 parent 限定、历史 replay 不发事件、跨会话
  batch 事件不进入当前桥。
