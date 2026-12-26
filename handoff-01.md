# 交接 01 · Team 架构修复（2026-12-26，HEAD e870a22e）

## 1. 当前总目标与验收标准

完成从 Lead 规划、审核和显式 Start 到持租约调度、Worker 执行、总结和父会话回报的单一 Team 执行链。两条真实模型路径、Start 幂等和缺员恢复已验证。剩余工作集中在收集最后一轮门禁结果与交付记录。先读 DELIVERY.md 和本节涉及的改动，再从第 4 节继续。本文件前五节是本次 Team 任务。并行 Mailbox 交接保存在 HANDOFF.md，附录中的模型传输交接另属一个会话。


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
- internal/events/contract.go、internal/runtimeobserve/known_types.go 和 runtimeobserve_test.go 登记 tool.call_id_collision_repaired 零通道诊断事件。运行 go run -p 1 ./cmd/contractgen 更新 frontend/src/types/runtime/event-contract.ts，同步 event-contract.test.ts。internal/memoryruntime/turn_threshold_test.go 的 newThresholdCaptureRuntime 用同一时钟生成测试数据并计算会话年龄。internal/tools/union_contract_test.go 展开 Gemini functionDeclarations 后检查 schema。
- internal/pty/pty_windows.go 的 setPseudoConsoleAttribute 通过原生 API 按值传递句柄，并清理启动失败的管道。并行开发的 internal/llm/provider.go、internal/llm/codex_websocket.go 仅修正 ResolveModelCapabilitySpec 返回值个数，frontend/src/components/workspace/settings/runtime-provider-domain-editor/model-capability-draft.ts 抽出 mergeDraftText 通过行数门禁。
- DELIVERY.md、docs/architecture/team-architecture.md §6.3 和 docs/plan/team-architecture-subtractive-simplification-plan-20261219.md §11、§12 已补入聊天验证与五包结果。

## 3. 已运行验证与真实结果

日志在 PowerShell 的 $env:TEMP 下，文件名前缀 team-1226-。完整命令见 DELIVERY.md。Go 使用 -p 1、GOMAXPROCS=2，前期 GOMEMLIMIT=750MiB，最后批次 480MiB、GOGC=55。

- live.log 目标驱动 Run trun_d42c1fa675d34a5ab322e3c55b446b57，3/3 done，总结 ready，无回退，78.741 秒。chat3.log 首次聊天落草稿后 context deadline exceeded，trace.log 显示工具只给键名，模型又委派查 ID 并遇到 no durable transcript reader。修复渲染后，chat4.log 退出 0，Run trun_d1398ff94c77476dbdbaed835828a9bc，聊天和启动 HTTP 200，3/3 done，总结 ready，父邮箱收到 1 条匹配的 completed，18.997 秒。隔离运行时未注册 mdkj，三项均正常回退至 magpie/opencode-go/deepseek-v4.1-flash/high。
- reg2.log 的 go test -p 1 -timeout 20m -count=1 ./internal/team ./internal/runsupervisor ./internal/toolbroker ./internal/api/runtimeapi ./cmd/aicli/commands 全通过。small2、target、shortfix 全过，pty.log 的读写与真实 ConPTY 测试通过。go vet -p 1 ./...、严格 TestArchitectureInvariants、go build -p 1 ./... 都已有退出 0 记录。git diff --check 通过。
- go test -short -p 1 ./... 的 short4.log 退出 1，223 包通过，26 包无用例。runtimeapi 报 panic: The paging file is too small for this operation to complete.，internal/lsp/baselinesql 链接报 fatal error: out of memory。api5.log 单包也因分页空间不足失败。short5 仅排队，已取消。base6.log 单包通过。compile6 编译 runtimeapi 测试二进制，api6-tests.txt 枚举 1085 个顶层入口，api6.log 19 批中 18 批通过，第 6 批遇到分页错误。api6-retry.log 将索引 300..359 分 6 批重跑，60/60 通过。所有包均有通过记录，全仓单条命令仍未退出 0。
- 前端 ftest2、fteam、fcap 分别通过 76 文件 494 项、17 文件 84 项、8 文件 102 项，覆盖有重叠。flint4、fbuild4 均退出 0，Vite 有语言包混合导入警告。最后一轮串行任务的状态如下。

- 最后一轮 vet6、arch6、build6 退出码均为 0。fcheck6 合并运行 Team、事件契约和模型配置相关测试，25 个文件、188 项全部通过。下表为写入时的原始进程记录。

~~~text
base6 started 2026-12-26T16:24:28.1257541+08:00
base6 0 2026-12-26T16:24:35.3547240+08:00
compile6 started 2026-12-26T16:24:35.3888704+08:00
compile6 0 2026-12-26T16:24:47.2627394+08:00
api6 1025/1085 19 batches 2026-12-26T16:27:22.1576751+08:00
vet6 started 2026-12-26T16:27:22.1711405+08:00
api6-retry 60/60 2026-12-26T16:28:07.8691404+08:00
vet6 0 2026-12-26T16:29:12.8641544+08:00
arch6 started 2026-12-26T16:29:12.8706961+08:00
arch6 0 2026-12-26T16:29:17.4010201+08:00
build6 started 2026-12-26T16:29:17.4048470+08:00
build6 0 2026-12-26T16:30:00.7316774+08:00
fcheck6 started 2026-12-26T16:30:00.7375930+08:00
fcheck6 0 2026-12-26T16:30:46.6630876+08:00
flint6 started 2026-12-26T16:30:46.6669143+08:00
flint6 134 2026-12-26T16:31:14.0390921+08:00
fbuild6 started 2026-12-26T16:31:14.0840719+08:00
~~~

## 4. 未完成事项与下一步第一条指令

1. 在仓库根目录执行下列 PowerShell，核对最后一轮前端 lint 和生产构建退出码。原串行任务的 PowerShell PID 为 20584。状态文件中 started 表示启动，后续同名记录中的 0 表示成功。若进程仍在运行，等待完成，避免重复启动。

~~~powershell
Get-Content "$env:TEMP\team-1226-status.txt" -Tail 18
Get-Process -Id 20584 -ErrorAction SilentlyContinue
Get-Content "$env:TEMP\team-1226-flint6.log" -Tail 15
Get-Content "$env:TEMP\team-1226-fbuild6.log" -Tail 15
git status --short
~~~

2. 前端缺失或失败的项在 frontend 下用 npm.cmd run lint 或 npm.cmd run build 补验。后端已完成分批验证。若需单次全仓成功记录，在其他 Go 任务结束、内存足够时进入 backend，设置 $env:GOMAXPROCS='2' 和 $env:GOMEMLIMIT='480MiB'，执行 go test -short -p 1 ./...。保留分批日志，不能用分批结果替代单次退出码。
3. 将上述结果、全仓短测试的内存限制和补验口径补进 DELIVERY.md §4、docs/architecture/team-architecture.md §6.3，执行 git diff --check。确认不再需要后可清理临时测试二进制 $env:TEMP\team-1226-runtimeapi.test.exe。无需重跑已成功的真实模型脚本。

## 5. 关键约束与已排雷结论

- 不覆盖并行 Mailbox、模型配置、CLI 等改动，不做全仓格式化或擅自提交。两条真实模型链路均已通过，无需重复扣费。保留显式审批、Store 幂等优先、持有效租约后恢复、父邮箱提交后确认，清理不能重入总结。
- Windows 串行低内存运行，禁止把 ConPTY 的句柄改成 &hpc。直接调用 Go 测试二进制时在 backend/internal/api/runtimeapi 目录执行，PowerShell 参数要加引号，如 '-test.short' '-test.run'。切勿把分批通过写成全仓单次通过。

---

# 附录 · 原有的模型传输交接

以下为本文件原有内容，保留供对应会话参考。接续 Team 任务时按上方第 4 节执行。

# 会话交接 01

## 1. 当前总目标与验收标准

最终目标是在 `aicli micro web client` 的模型能力配置中增加请求 `User-Agent` 覆盖和 Codex WebSocket 传输开关，让 Codex Responses 流式请求优先使用 WebSocket，握手不可用或失败时自动回退到 HTTP SSE，同时保证配置持久化、模型卡片合并、前后端构建及相关测试通过。当前代码已通过下面列出的后端测试和前端构建，但完整验收还需要补齐 `GatewayClient` 的 WebSocket 路径、核对真实 Codex WebSocket 协议头并完成真实服务联调。

## 2. 已完成改动清单

- `backend/internal/agentconfig/config.go`
  - `ModelCapabilitySpec` 新增 `UserAgent string` 和 `PreferWebsockets *bool`。
  - YAML、mapstructure、JSON 字段分别使用 `user_agent` 和 `prefer_websockets`，指针用于区分未配置和显式 `false`。
- `backend/internal/agentconfig/provider_persistence.go`
  - `modelCapabilitySpecYAMLNode` 写出两个新字段。
  - `modelCapabilitySpecIsEmpty` 将两个新字段纳入空配置判断。
- `backend/internal/modelcard/merge.go`
  - `fillCapabilityMissing`、`CloneCapabilitySpec`、`CapabilityFieldNames`、`CapabilitySpecsEqual`、`capabilityIsEmpty` 均支持 `UserAgent` 和 `PreferWebsockets`。
- `frontend/src/types/runtime/provider-ops.ts`
  - `ProviderModelCapabilitySpec` 增加 `user_agent` 和 `prefer_websockets`。
- `frontend/src/components/workspace/settings/runtime-provider-domain-editor/model-capability-draft.ts`
  - `ProviderModelDraft` 增加 `userAgent` 和 `preferWebsockets`。
  - 元数据解析、合并、空值判断和提交时 `spec` 转换均支持两个新字段。
- `frontend/src/components/workspace/settings/runtime-provider-domain-editor/provider-model-detail-panel.tsx`
  - 模型详情新增“请求传输”区域，包含模型级 User-Agent 输入框和 Codex WebSocket 勾选框。
- `frontend/src/components/workspace/settings/runtime-provider-domain-editor/provider-model-editor.tsx`
  - 模型列表的“已配置”判断包含 `userAgent` 和 `preferWebsockets`。
- `frontend/src/i18n/resources/zh-CN/runtime-config/editor-providers.ts`
- `frontend/src/i18n/resources/en-US/runtime-config/editor-providers.ts`
  - 增加请求传输配置的中英文标签与说明。
- `backend/internal/llm/provider.go`
  - 新增 `applyModelCapabilityHeaders` 和 `setHeaderValueCaseInsensitive`，按模型能力覆盖大小写不敏感的 `User-Agent` 请求头。
  - `Chat`、`ChatStream`、`callStreamingAggregate` 三条请求路径已应用该逻辑。
  - `ChatStream` 和 `callStreamingAggregate` 的流式发送改用 `doStreamingRequest`。
- `backend/internal/llm/gateway_client.go`
  - `callProvider`、`callProviderStreamingAggregate`、`streamProvider` 三条 HTTP 请求构建路径已应用模型级 `User-Agent` 覆盖。
  - 当前尚未接入 WebSocket 传输。
- `backend/internal/llm/codex_websocket.go`
  - 新增 `shouldUseCodexWebSocket`、`doStreamingRequest`、`openCodexWebSocketResponse`、`websocketURL` 和 `codexWebSocketStream`。
  - 仅当 provider 类型为 `codex` 且模型配置显式设置 `prefer_websockets=true` 时尝试 WebSocket。
  - 握手或连接失败后回退到 `ProviderWrapper.doRequest`。
  - WebSocket 请求体设置为 `type: "response.create"`，并将服务端事件转换为现有 SSE 解析器可消费的帧。
  - 修正了流结束时的 `io.Pipe` 关闭顺序。现在由写端先关闭并向读取端发送 EOF，避免读取端提前关闭导致 `io: read/write on closed pipe`。
- `backend/internal/llm/codex_websocket_test.go`
  - 新增 `TestOpenCodexWebSocketResponseStreamsResponseEvents`，覆盖 User-Agent 握手头、`response.create` 请求、事件桥接和流结束。
  - 新增 `TestWebsocketURLConvertsHTTPAndHTTPS`，覆盖 `http`/`https` 到 `ws`/`wss` 的转换。

## 3. 已运行验证与真实结果

- `gofmt -w backend/internal/llm/codex_websocket.go backend/internal/llm/codex_websocket_test.go`
  - 通过。
- `go test -p 1 -count=1 -timeout 120s -run 'TestOpenCodexWebSocket|TestWebsocketURL' ./internal/llm`
  - 首次失败，原始错误为 `codex_websocket_test.go:74: io: read/write on closed pipe`。
  - 修复 `codexWebSocketStream.pump` 和 `Close` 的关闭顺序后重新运行通过，结果为 `ok github.com/wwsheng009/ai-agent-runtime/internal/llm 0.175s`。
- `go test -p 1 -count=1 -timeout 180s ./internal/agentconfig ./internal/modelcard ./internal/llm ./internal/runtimeserver`
  - 全部通过。
  - `internal/agentconfig` 9.046s，`internal/modelcard` 0.462s，`internal/llm` 23.229s，`internal/runtimeserver` 6.919s。
- `git diff --check -- <本次相关文件>`
  - 通过，无空白错误。该命令不检查尚未被 Git 跟踪的新文件；两个新增 Go 文件已单独执行 `gofmt`。
- 在 `frontend` 目录执行 `npm run build`
  - 在最终 Go 修复之前已通过。TypeScript 编译和 Vite 构建成功，仅保留项目既有的动态导入和大 chunk 警告。后续修改只涉及 Go 文件，未改变前端产物。
  - `npm run -s typecheck` 不存在，退出码为 1，仓库当前没有名为 `typecheck` 的 npm script。

## 4. 未完成事项与下一步第一条指令

第一条指令是读取本文件并执行 `git status --short`，先区分本任务文件与工作区中原有的并行开发改动，再按下面顺序继续。

1. 为 `GatewayClient` 接入 Codex WebSocket。当前 `prefer_websockets` 只由 `ProviderWrapper.doStreamingRequest` 读取，`GatewayClient.callProviderStreamingAggregate` 和 `GatewayClient.streamProvider` 仍直接使用 HTTP 客户端，因此经 Gateway 发起的流式请求不会受该模型配置影响。
2. 对照本机参考项目 `E:\projects\ai\codex\codex-rs\core\src\client.rs` 完善握手协议。参考实现会发送 `OpenAI-Beta: responses_websockets=2026-02-06`，当前 `openCodexWebSocketResponse` 只克隆原 HTTP 请求头，尚未注入该值。
3. 用真实 Codex/OpenAI 端点做联调，核对 WebSocket 握手状态码、`426 Upgrade Required` 回退、错误事件格式、Ping/Pong、空闲超时、上下文取消、连接关闭和长响应流。参考实现还包含连接复用、`previous_response_id` 续传、预连接、连接数上限和降级冷却，当前实现为每次请求建立单次连接，需要确认这是否满足实际服务端约束。
4. 补充测试。现有测试没有独立锁定模型级 `User-Agent` 在 `ProviderWrapper` 和 `GatewayClient` 三条路径上的覆盖行为，也没有覆盖 `prefer_websockets` 的 YAML 往返、模型卡片合并、显式 `false` 与未配置的区别，以及 Gateway 流式回退。
5. 完成代码后重新执行相关后端包测试、`frontend` 构建和真实协议联调，再更新本交接文件或清理它。

## 5. 关键约束与已排雷结论

- 工作区已有大量与本次请求优化无关的修改和未跟踪文件，包括根目录旧的 `HANDOFF.md`。不要回退、格式化、覆盖或清理这些内容，也不要改动与本次任务无关的文件。
- 当前新增的 `backend/internal/llm/codex_websocket.go` 和 `backend/internal/llm/codex_websocket_test.go` 仍为未跟踪文件，尚未执行 `git add` 或提交。
- 本仓库在 Windows 下运行命令。长补丁、长 JSON 和长 PowerShell 命令应拆分为小补丁或临时脚本，单条内联命令不要逼近 `cmd.exe` 的 8191 字符限制。
- `io.Pipe` 的读端提前关闭会让后续读取得到 `io.ErrClosedPipe`。本任务的 WebSocket 桥接必须让写端关闭以产生 EOF，外部 `Close` 才关闭读端并中断阻塞读取。
- 参考 Codex 的 Responses WebSocket 使用 `/responses` 路径、JSON 文本帧和 `type: "response.create"` 请求，并且 V2 握手明确设置 `OpenAI-Beta: responses_websockets=2026-02-06`。未加该协议头就宣称与参考 Codex 完全兼容是不成立的。
- 普通非流式 `ProviderWrapper.Chat` 仍走 HTTP。只有流式路径会尝试 WebSocket，这符合当前实现约定。若后续认为普通请求也必须支持 WebSocket，应先单独确认协议需求和回退语义。
