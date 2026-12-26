# Team 架构修复续接（2026-12-26，HEAD e870a22e）

## 1. 当前总目标与验收标准

完成从 Lead 规划、审核和显式 Start 到持租约调度、Worker 执行、总结和父会话回报的单一 Team 执行链。两条真实模型路径、Start 幂等和缺员恢复已验证。剩余工作集中在收集最后一轮门禁结果与交付记录。先读 DELIVERY.md 和本节涉及的改动，再从第 4 节继续。文末保留另一个会话的两份 Mailbox 记录，其任务独立。


## 2. 已完成改动清单

后端路径相对 backend/。

- internal/runtimehost/team_lifecycle.go 的 NewTeamSupervisor 统一扫描、owner 预检、RunWithWake、租约竞争和事件。internal/runtimehost/team_terminal.go 的 ReplayTeamTerminalEvents、TerminalWorkerCleanup、CloseTerminalWorkers 统一当前总结回放、并发清理合并及 Lead 保护。
- internal/api/runtimeapi/team_lifecycle.go 和 cmd/aicli/commands/chat_team_lifecycle.go 接入共享服务，CLI 保留 Lead 筛选和交互恢复，删除 synthesizeLocalRunWorkers。cmd/aicli/commands/chat_actor_registry.go 仅移除失去调用的 normalizeLocalSessionSegment、对应正则与 import，其余差异属并行 Mailbox 任务。
- internal/team/orchestrator.go 取得租约并安装释放逻辑后调用 Store.RecoverRunWorkers。internal/team/store.go 增加方法，internal/team/sqlite_owner_lease.go 复用 validateOrchestratorOwner，internal/team/dependency_failure_sqlite.go 共用 loadRunTaskStatesTx。internal/team/run_worker_recovery.go 在写事务内重新验权，按冻结快照恢复产品成员，旧运行时 Run 仅修复空名册，保留任务绑定和已有成员状态。
- internal/team/run_worker_recovery_test.go 覆盖过期 token、部分缺员、重复恢复与离线状态。internal/api/runtimeapi/team_orchestrator_test.go 通过生产接线配置重启测试。cmd/aicli/commands/chat_actor_host_test.go 等待获租后的异步恢复。
- 继承已落盘的 internal/toolbroker/team_run_tools.go 与 team_run_start_idempotency_test.go 的 Start 重放修复、internal/team/worker_runner.go 删除 buildTaskPrompt、scripts/memory-p25-verify.go 和 scripts/remote_task_conpty.go 脚本标签隔离。
- DELIVERY.md、docs/architecture/team-architecture.md、docs/plan/team-architecture-subtractive-simplification-plan-20261219.md 已同步。前端修复状态同步、陈旧响应、依赖、Select 测试，抽出 provisionMemberSessions / discardProvisionedSessions、canHaveSummary / matchesDetail。文件如下。

```text
frontend/src/components/ui/popover-panel.tsx
frontend/src/components/ui/use-dialog-lifecycle.ts
frontend/src/components/workspace/artifact-detail-dialog.tsx
frontend/src/components/workspace/artifact-panel-checkpoint-surface.tsx
frontend/src/components/workspace/message-list.tsx
frontend/src/components/workspace/runtime-teams/runtime-team-runs-view-utils.ts
frontend/src/components/workspace/runtime-teams/team-wizard/team-wizard-panel.tsx
frontend/src/components/workspace/runtime-teams/team-wizard/team-wizard-sessions.ts
frontend/src/components/workspace/runtime-teams/use-runtime-team-run-monitor.ts
frontend/src/components/workspace/schedule-panel/cron-assist.tsx
frontend/src/components/workspace/schedule-panel/panel.tsx
frontend/src/components/workspace/schedule-panel/task-row.tsx
frontend/src/components/workspace/schedule-panel/use-context-field-options.ts
frontend/src/components/workspace/session-search-dialog.test.tsx
frontend/src/components/workspace/session-search-dialog.tsx
frontend/src/components/workspace/use-session-mcp-surface-data.ts
frontend/src/components/workspace/workspace-shell.tsx
frontend/src/hooks/workspace/agent-chat-turn/use-reasoning-effort.ts
frontend/src/hooks/workspace/composer/use-composer-file-references.ts
frontend/src/hooks/workspace/composer/use-composer-team-directory.ts
frontend/src/hooks/workspace/use-parked-turns.ts
frontend/src/hooks/workspace/use-workspace-live.ts
frontend/src/pages/automation/template-editor-context-fields.tsx
frontend/src/pages/automation/template-editor-dialog.test.tsx
frontend/src/pages/connectors/connector-dialog.test.tsx
frontend/src/pages/connectors/connector-dialog.tsx
frontend/src/pages/logs-page/logs-header.tsx
frontend/src/pages/skills/hot-reload.tsx
frontend/src/pages/usage-analytics/lsp-observability-panel.tsx
frontend/src/pages/usage-analytics/use-request-analysis.ts
frontend/src/pages/workspace-page/use-workspace-page-session-context.ts
frontend/src/pages/workspace-page/use-workspace-page-turn.ts
```

### 本次续接新增改动

以下后端路径相对 backend/。未提交，工作树还包含并行修改。

- internal/output/tool_result_content.go 的 isCollaborationResult 保留 team_run_create、team_run_start、team_run_status、team_run_plan_propose 的结构化正文，防止草稿 ID 和预检详情被折叠为键名。tool_result_content_test.go 新增 TestTeamRunResultsKeepRunIdentityAndPreflightForModel。
- scripts/team-run-live-e2e.go 的 run、readParentReport 区分 draft_status 和 started_status，明确聊天只建草稿，校验启动身份，等待异步回报并按完整 team_run:<RunID>、completed 和非空摘要核对。
- internal/agentstatus/runtime_state.go 的 ApplyRuntimeState 保留原始状态并归一化执行状态，apply_runtime_status_test.go 验证未知值清空旧状态。internal/config/manager.go 恢复 MaxConsecutiveWaitWithoutProgress 默认值 6。internal/supervision/execution_store.go 的 CompleteRunWithIntent、RepairMissingCompletionIntent 使用 sqliteutil.WriteTxOptions。
- internal/events/contract.go、internal/runtimeobserve/known_types.go 和 runtimeobserve_test.go 登记 tool.call_id_collision_repaired 零通道诊断事件。运行 go run -p 1 ./cmd/contractgen 更新 frontend/src/types/runtime/event-contract.ts，同步 event-contract.test.ts。internal/memoryruntime/turn_threshold_test.go 的 newThresholdCaptureRuntime 使用一致时钟。internal/tools/union_contract_test.go 展开 Gemini functionDeclarations 后检查 schema。
- internal/pty/pty_windows.go 的 setPseudoConsoleAttribute 通过原生 API 按值传递句柄，并清理启动失败的管道。并行开发的 internal/llm/provider.go、internal/llm/codex_websocket.go 仅修正 ResolveModelCapabilitySpec 返回值个数，frontend/src/components/workspace/settings/runtime-provider-domain-editor/model-capability-draft.ts 抽出 mergeDraftText 通过行数门禁。
- DELIVERY.md、docs/architecture/team-architecture.md §6.3 和 docs/plan/team-architecture-subtractive-simplification-plan-20261219.md §11、§12 已补入聊天验证与五包结果。

## 3. 已运行验证与真实结果

日志在 PowerShell 的 $env:TEMP 下，文件名前缀 team-1226-。完整命令见 DELIVERY.md。Go 使用 -p 1、GOMAXPROCS=2，前期 GOMEMLIMIT=750MiB，最后批次 480MiB、GOGC=55。

- live.log 目标驱动 Run trun_d42c1fa675d34a5ab322e3c55b446b57，3/3 done，总结 ready，无回退，78.741 秒。chat3.log 首次聊天落草稿后 context deadline exceeded，trace.log 显示工具只给键名，模型又委派查 ID 并遇到 no durable transcript reader。修复渲染后，chat4.log 退出 0，Run trun_d1398ff94c77476dbdbaed835828a9bc，聊天和启动 HTTP 200，3/3 done，总结 ready，父邮箱收到 1 条匹配的 completed，18.997 秒。隔离运行时未注册 mdkj，三项均正常回退至 magpie/opencode-go/deepseek-v4.1-flash/high。
- reg2.log 的 go test -p 1 -timeout 20m -count=1 ./internal/team ./internal/runsupervisor ./internal/toolbroker ./internal/api/runtimeapi ./cmd/aicli/commands 全通过。small2、target、shortfix 全过，pty.log 的读写与真实 ConPTY 测试通过。go vet -p 1 ./...、严格 TestArchitectureInvariants、go build -p 1 ./... 都已有退出 0 记录。git diff --check 通过。
- go test -short -p 1 ./... 的 short4.log 退出 1，223 包通过，26 包无用例。runtimeapi 报 panic: The paging file is too small for this operation to complete.，internal/lsp/baselinesql 链接报 fatal error: out of memory。api5.log 单包也因分页空间不足失败。short5 仅排队，已取消。base6.log 单包通过。compile6 编译 runtimeapi 测试二进制，api6-tests.txt 枚举 1085 个顶层入口，api6.log 19 批中 18 批通过，第 6 批遇到分页错误。api6-retry.log 将索引 300..359 分 6 批重跑，60/60 通过。所有包均有通过记录，全仓单条命令仍未退出 0。
- 前端 ftest2、fteam、fcap 分别通过 76 文件 494 项、17 文件 84 项、8 文件 102 项，覆盖有重叠。flint4、fbuild4 均退出 0，Vite 有语言包混合导入警告。最后一轮串行任务的状态如下。

~~~text
vet6 started 2026-12-26T16:27:22.1711405+08:00
vet6 0 2026-12-26T16:29:12.8641544+08:00
arch6 started 2026-12-26T16:29:12.8706961+08:00
arch6 0 2026-12-26T16:29:17.4010201+08:00
build6 started 2026-12-26T16:29:17.4048470+08:00
build6 0 2026-12-26T16:30:00.7316774+08:00
fcheck6 started 2026-12-26T16:30:00.7375930+08:00
~~~

## 4. 未完成事项与下一步第一条指令

1. 在仓库根目录执行以下 PowerShell，先收齐原有任务结果，避免并行重启。

~~~powershell
Get-Content "$env:TEMP\team-1226-status.txt" -Tail 22
Get-Process -Id 20584 -ErrorAction SilentlyContinue
Get-ChildItem "$env:TEMP\team-1226-*6.log" | Sort-Object LastWriteTime | ForEach-Object { $_.Name; Get-Content $_.FullName -Tail 6 }
~~~

2. 进程 20584 依次执行 vet6、arch6、build6、fcheck6、flint6、fbuild6。只补跑缺失或失败项，前端 fcheck6 为 DELIVERY.md 后两组筛选合并。内存宽裕且其他 Go 进程退出后，可重跑 go test -short -p 1 ./... 争取一次退出 0。若仍遇到内存问题，准确记录分批结果。
3. 更新 DELIVERY.md §4 及架构文档 §6.3 的最终门禁结果，执行 git diff --check。核对后可清理本次临时二进制 $env:TEMP\team-1226-runtimeapi.test.exe。请保留文末并行会话交接。

## 5. 关键约束与已排雷结论

- 不覆盖并行 Mailbox、模型配置、CLI 等改动，不做全仓格式化或擅自提交。两条真实模型链路均已通过，无需重复扣费。保留显式审批、Store 幂等优先、持有效租约后恢复、父邮箱提交后确认，清理不能重入总结。
- Windows 串行低内存运行，禁止把 ConPTY 的句柄改成 &hpc。直接调用 Go 测试二进制时在 backend/internal/api/runtimeapi 目录执行，PowerShell 参数要加引号，如 '-test.short' '-test.run'。切勿把分批通过写成全仓单次通过。

---

以下为独立 Mailbox 会话原文。


# 当前交接 — 主 Agent 等待子 Agent 卡住（2026-12-26，e870a22e）

## 1. 当前总目标与验收标准

解决用户给出的 Mailbox 3 个 P0、4 个 P1 和 1 个 P2。验收为 docs/analysis/mailbox-coordination-20261226 下 10 个 Go 探针（9 个问题、1 个 SQLite 对照）全通过、前端等待/待处理/恢复/收尾正确、相关回归与竞态检测通过，保留正常长等待。下面旧 Team 交接不属于本次任务。

## 2. 已完成改动清单

以下文件均在当前工作树，未提交。后端路径相对 backend/。

- internal/chat/actor_mailbox.go 的 WatchingMailbox、watchWaitingMailbox、checkWaitingMailbox、changeMailboxPhase、admitMailboxWake 按轮次和 episode 防旧决策，释放监听权后复查，写入或读取失败退避重试并记日志，区分 mailbox_wake_blocked、mailbox_cursor_stalled、过期唤醒，在可解除告警消失后恢复。internal/chat/actor.go 的构造、handleSubmitPrompt、interrupt、retire、运行收尾保留可恢复的子交互，新输入成功接收后旧轮发布 parent.turn.canceled。internal/chat/runtime_state.go 的 BlocksAutoContinuation 和 IsFinalSessionEnd 给 Goal 共享。
- internal/agent/loop.go 被动模式下遇告警也交回 Actor；internal/agentcoord/gate.go 的 Decision.ResolvedInteraction、interactionsCleared 和 latestForTurn 查同轮同代已解除的审批/提问；internal/agentmailboxadapter/attention_report.go 为解除消息携带对应 ResultRef。
- internal/runtimehost/required_task.go 新增 RequiredTaskLiveness，cmd/aicli/commands/chat_actor_required_watchdog.go 和 internal/api/runtimeapi/agent_required_watchdog.go 共享下游账本与租约检查。cmd/aicli/commands/chat_actor_close_lifecycle.go 和 internal/api/runtimeapi/session_lifecycle_close.go 保护告警态关闭。internal/api/runtimeapi/session_runtime_support.go 和 session_goal_driver.go 对等待/告警禁止自动接管，不处理非最终 session_end。
- cmd/aicli/commands/ 的 chat.go、chat_goal_driver.go、chat_goal_auto_continue.go、chat_runtime_events.go 记录主会话轮次和 episode，过滤非最终事件并优先读取 Actor 判断 Goal；web_turn_handlers.go、web_invoke.go 识别 attention_required 和同轮恢复。
- internal/events/contract.go、internal/runtimeobserve/known_types.go 登记 4 个 parent.turn.* 持久事件，go run -p 1 ./cmd/contractgen 更新前端。回归测试新增 internal/chat/actor_mailbox_recovery_test.go、internal/api/runtimeapi/mailbox_coordination_test.go、cmd/aicli/commands/mailbox_coordination_test.go。
- frontend/src/ 下 lib/parked-turn/events.ts 与 events.test.ts，api/runtime/session-runtime.ts 与 session-runtime.test.ts，types/runtime/session-runtime.ts、event-contract.ts 与 event-contract.test.ts，hooks/workspace/use-parked-turns.ts 与 use-parked-turns.test.tsx、use-workspace-live.ts，components/workspace/session-mode-banner.tsx 与 session-mode-banner.test.tsx，i18n/resources/{en-US,zh-CN}/workspace/base.ts。事件、刷新快照、同轮重入、过期事件过滤及中英文待处理提示。docs/architecture/agent-mailbox-runtime.md、agent-mailbox-coordination-v2.md 更新行为。

## 3. 已运行验证与真实结果

- 临时 overlay 运行原始 chat 六探针全部通过，含重建 Actor 与 SQLite 失败/取消 outbox、连续写失败 3 次、跨轮竞争、33 次唤醒、审批和追问。原始 TestAuditAPIParkedChild 通过。原始全套首次运行 CLI vet 内存失败，日志 coordination-host-1226.log 原文 runtime: VirtualAlloc of 8192 bytes failed with errno=1455 / fatal error: out of memory。关闭 vet 后 CLI 定向测试含新增的等价 3 个用例通过（coordination-hosts2-1226.log），该次 API 在改动共享函数过程中报 undefined: chat.IsFinalSessionEnd，随后重编 API 已通过。
- backend 下 go test -p 1 -vet=off -ldflags '-s -w' -timeout=6m -count=1 全包通过 internal/agentcoord、agentmailboxadapter、agentmailbox、runtimehost、runtimeobserve、events；定向 Mailbox|RequiredTask|GoalDriver|WebTurnRecorder|ChatWebInvoke|DirectClose|ParentCoordinator|SubagentWait|ChildCompletion|ParkedTurn|TriggerTurn|EndRunTail|AgentWait 等通过 internal/chat、agent、toolbroker、api/runtimeapi，详见临时目录 coordination-{core,actor,api}-1226.log。前端首轮 npm.cmd test -- --maxWorkers=1 --no-file-parallelism parked-turn session-mode-banner session-runtime.test event-contract.test use-workspace-live 7 文件 87 项通过，之后补充了快照测试。node docs/analysis/mailbox-coordination-20261226/frontend.mjs 已验证等待建条、恢复和终态清条，待处理保留对象用 attentionReason 渲染 alert。git diff --check 无输出。
- 之前工具宿主中断导致 CLI 最新版本、竞态与前端第二轮日志为空。已于 08:23 UTC 以独立隐藏 PowerShell PID 51576 执行 .tmp/coordination-1226-checks.ps1，依次跑 front2、lint、race、cli、type。交接时记录的退出码为 front2 exit=0, lint exit=1。务必读取实际结果，不能视为全部完成。

## 4. 未完成事项与下一步第一条指令

1. 在根目录先执行 Get-Content "$env:TEMP/coordination-checks-1226.txt" 和 Get-Process -Id 51576 -ErrorAction SilentlyContinue，再看 .tmp/coordination-1226-checks.ps1 及 "$env:TEMP/coordination-*-1226.log" 对应输出。若仍在跑就等并检查，勿重复启动。修复真实失败，必要时分开复跑。重点留意 Windows 内存及 TypeScript 本身的类型检查结果。
2. 在 backend 下设 GOMAXPROCS=1、GOMEMLIMIT=440MiB、GOFLAGS='-vet=off -ldflags=-w'，用 & ../docs/analysis/mailbox-coordination-20261226/repro.ps1 -Count 3 跑 10 个原始探针，落日志，用退出码、PASS 与 FAIL 行核实。另核对 go run -p 1 ./cmd/contractgen -check 和 git diff --check。检查最终 diff，按需跑分包静态检查。用户要求继续修复，不要求提交。
3. 若检查发现缺口，继续修复复验。可再关注监听器响应瞬时写故障后是否保留原拒绝原因、Goal 旧事件不会影响新轮、前端快照与过期事件。最终用中文说明自动唤醒保留 32 次，超限明确告警，发新消息可读取未读结果；追问接受新轮并记录旧轮取消；测试范围与局限。

## 5. 关键约束与已排雷结论

- 保留用户及其他会话现有改动，工作树最初已存在大量 Team、Provider、前端等改动，包含 events/contract.go、runtimeobserve/known_types.go、event-contract.ts 及测试、use-parked-turns.ts、use-workspace-live.ts 和两份架构文档。不要回滚无关差异，旧交接原文在下方。
- 不加全局超时，不跳游标，不取消 required，不伪造子任务完成，不把 Busy 全局改成等待也 busy。未访问真实用户数据库，无需在线模型。实验 watcher.patch 针对修复前版本，正式代码已改，请运行默认 repro.ps1，勿传 -Experiment。
- Windows 分页文件曾不足，PowerShell 并发进程也会 OutOfMemoryException。按 .tmp 脚本顺序控制内存，勿结束其他进程。仓库规定单个补丁保守小于 6000 字符，78~80 轮交接。

---

# Mailbox 修复交接（2026-12-26，基准 ba2c3319）

## 1. 当前总目标与验收标准

按用户“按建议进行修复”落实 Mailbox 审查的六项问题。六个原始复现、共享 CLI/API 消费逻辑及相关回归均已通过。

## 2. 已完成改动清单

下列路径均相对 backend/。先读根目录 .tmp/mailbox-review-ba2c3319/README.md（修复前报告）及相关改动，git diff 可查看具体实现。

- internal/toolbroker/parent_mailbox_events.go 的 ReadParentMailboxPage、NewMailboxWaitResult 统一两个宿主的取页和回执。消费读取的 after_seq 不能超过持久游标，允许只读预览向前翻页。internal/toolbroker/types.go 新增仅内部 MailboxPreview，internal/toolbroker/subagent_tool_definitions.go 更新参数说明。cmd/aicli/commands/chat_actor_registry.go 和 internal/api/runtimeapi/session_runtime_support.go 的 peek、wait 与审批桥接改用共享实现。
- internal/agentmailbox/required_tasks.go、direct_completion.go 统一排除 team: 前缀的旧 direct 绑定推断，保留旧子会话第 1 代兼容，提取 EventExecutionGeneration。internal/agentmailboxadapter/team_report.go 复用前缀和识别函数。Batch、Job 仍从各自账本读取。
- internal/agentmailboxadapter/attention_report.go 的 PublishAttention、AttentionReport、AttentionResolutionReport 使用事件轮次和代次，缺标记时走已有 ResolveDirectCompletionKey 的唯一绑定规则，按轮次与代次区分消息 ID。internal/agentmailbox/relay.go 的投递失败告警保留代次。
- internal/agentmailbox/required_watchdog.go 的 newRequiredTaskAttention 加入轮次，内存锁内及 SQLite pendingWatchWhere 在更新、标记、结算时校验最新代次。过期写入返回 ErrRequiredTaskWatchMissing，已有调用方将它视作已收敛。审批期间推迟检查，解除后恢复，只有终态结算监控。
- internal/agentmailbox/store.go、memory_store.go、sqlite_store.go 新增 TaskMessagePager、VisitTaskMessages、ReadTaskMessagesBefore，按 seq 倒向分页，按轮次与代次合并进度。internal/agentcoord/gate.go 的 latestForTurn 和 keepLatest 汇总每页，StepGate 和 TurnGate 共享身份过滤、终态优先规则。未修改数据库 schema。
- CLI 测试 cmd/aicli/commands/chat_actor_mailbox_v2_test.go、chat_actor_required_watchdog_test.go、chat_team_mailbox_test.go。API 测试 internal/api/runtimeapi/agent_required_watchdog_test.go、session_agent_controller_test.go。两端的 watchdog 测试初始状态补齐真实代次。
- 其他测试 internal/agentcoord/gate_test.go、internal/agentmailbox/relay_test.go、required_tasks_test.go、required_watchdog_test.go、internal/agentmailboxadapter/attention_report_test.go、internal/toolbroker/broker_subagent_surface_test.go。覆盖跳读、只读预览、跨代、跨轮、审批解除、Team 和 1001 条历史。
- 未跟踪目录 .tmp/mailbox-review-ba2c3319/ 包含前次检查留下的脚本、overlay 和用例，本次写入 results-after.txt，保留了修复前 results.txt。

- internal/agent/mailbox_ack_test.go 中 TestFlushPendingMailboxAcksRequiresDurableTranscriptCommit 增加提交失败和重试断言，验证首次失败时游标为 0 且待确认项保留，重试成功才推进游标。

## 3. 已运行验证与真实结果

2026-12-26 在 backend 下设置 GOMAXPROCS=2、GOMEMLIMIT=1400MiB，以 go test -p 1 串行执行。上次受 Windows 提交空间不足影响的 CLI 编译已成功，以下命令退出码均为 0。

- 核心六包完整通过。
  `go test -p 1 -count=1 -timeout 210s ./internal/agentmailbox ./internal/agentcoord ./internal/agentmailboxadapter ./internal/toolbroker ./internal/subagentbatch ./internal/sessionpurge`
- 原始复现 6/6 通过。CLI 跳读回到首条，历史提交后游标为 1，第二条仍待消费。Team 终态确认后正常结束。审批、跨轮告警、过期监控写入和 1,001 条报告用例均通过。
  `go test -p 1 -overlay ../.tmp/mailbox-review-ba2c3319/overlay.json -count=1 -timeout 180s -v -run '^TestAudit' ./internal/agentcoord ./cmd/aicli/commands`
- CLI、API 等八包定向回归通过。
  `go test -p 1 -count=1 -timeout 240s -run 'Mailbox|RequiredTask|RequiredWatchdog|DirectClose|ChildCompletion|AgentApproval|TurnGate|StepGate|SubagentWait|TeamReport|ReportTerminalTeam|DirectCompletion|TriggerTurn|TeamRunRequired|ChildReport|CompletionMaintenance|SignalConsumed|AgentSignal|RequiredTeam|TerminalTeam' ./cmd/aicli/commands ./internal/api/runtimeapi ./internal/agent ./internal/chat ./internal/toolbroker ./internal/subagentbatch ./internal/agentcontrol ./internal/team`
- 补充提交失败与重试断言后再次通过。
  `go test -p 1 -count=1 -timeout 240s -v -run 'Mailbox|SubagentWait' ./internal/agent`
- 本任务 Go 文件 gofmt -l 和 git diff --check 均无输出。回归范围为上述包，未运行全仓 go test ./...。

## 4. 未完成事项与下一步第一条指令

Mailbox 六项修复和交接指定验证均已完成。复查测试结果可从项目根目录执行 `Get-Content -Encoding UTF8 .tmp/mailbox-review-ba2c3319/results-after.txt`。工作区包含并行开发改动，尚未提交。

## 5. 关键约束与已排雷结论

- 此次交接由会话 78~80 轮规则触发。不要重做已完成的修改。当前可能有并行开发。其他人改动的 backend/internal/team/worker_runner.go、internal/toolbroker/team_run_tools.go、internal/toolbroker/team_run_start_idempotency_test.go、internal/runtimehost/team_lifecycle.go、internal/runtimehost/team_terminal.go、scripts/memory-p25-verify.go、scripts/remote_task_conpty.go 均保留，不要覆盖或统一格式化。
- 保留收件侧生命周期权和 direct 代次严格校验。不能靠取消 required、伪造终态或把任何零代次当作首代来修复 Team。progress 合并可造成合法序号空洞。subagent_events 只读，subagent_wait 即使 peek 也在历史提交后确认。
- Windows 内联命令和补丁按 AGENTS.md 控制长度。源代码中没有为 overlay 加入测试入口，测试桥只在临时编译中可见。无需在线模型或实际用户数据库。
