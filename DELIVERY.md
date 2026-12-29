# Team 架构修复交付文档

- 日期 2026-12-26
- 仓库 `E:\projects\ai\ai-agent-runtime`，分支 `main`，基线 `ba2c3319`，开始时领先 `origin/main` 25 个提交
- 目标驱动和聊天入口各完成 3 个任务。聊天入口的父邮箱收到 1 条对应 Run 的完成报告。

## 1. 目标与验收标准

用户提交目标后，由 Lead 生成计划，宿主审核、预检并显式启动，Orchestrator 领取 Task，Worker 通过 Session 执行并上报 outcome，系统收敛状态、生成总结并回报父会话。启动重试要幂等，API、CLI 和 Tool Broker 共用一份执行状态。

## 2. 架构边界

```text
RoleSpec → TeamTemplate → TeamRun
                          ├─ Task 图与 RunWorker
                          ├─ Event 与 Attempt
                          ├─ Review Gate 与 Budget
                          └─ Artifact
```

模板承载可复用配置，Run 承载一次执行。Lead 的计划提案只读，应用计划走 CAS，Start 冻结快照。Supervisor 发现和恢复循环，Orchestrator 持有租约并调度任务，WorkerRunner 负责单任务执行和结果应用。

## 3. 本轮改动

- `backend/internal/toolbroker/team_run_tools.go` 在已有 Start 幂等记录时交由 Store 处理重放。`team_run_start_idempotency_test.go` 覆盖相同 tool call ID 携原始草稿版本重试。
- `backend/internal/team/worker_runner.go` 删除未调用的 `buildTaskPrompt`。`backend/scripts/memory-p25-verify.go` 与 `remote_task_conpty.go` 通过构建标签隔离独立入口。
- `backend/internal/runtimehost/team_lifecycle.go` 和 `team_terminal.go` 统一 active Run 扫描、租约预检、循环启动、监督事件、当前总结回放、并发清理去重和 Lead 保护。API 与 CLI 负责各自的会话范围、等待和关闭协议。
- `backend/internal/team/run_worker_recovery.go` 将补员移至取得租约后的事务。产品 Run 用冻结快照恢复成员，旧内部 Run 按已有任务和成员上限恢复空名册。有效租约是写入前提，已有成员状态保留。
- 前端修复 React 状态同步、请求失效处理和依赖声明，调整下拉控件测试。向导的会话创建与失败回滚提取到 `team-wizard-sessions.ts`，Run 详情匹配与总结判断合入 `runtime-team-runs-view-utils.ts`。
- 续跑时修复两处短测试失败。`agentstatus.ApplyRuntimeState` 同时保留原始状态和标准执行状态，未知状态清空旧值。用 `cmd/contractgen` 根据后端注册表重生成前端事件契约，并同步测试名单。
- `backend/scripts/team-run-live-e2e.go` 分开记录草稿与启动状态，检查 Start 返回的 Run ID，等待总结提交后的父邮箱投递，并校验对应 Run 的完成状态和摘要。
- `backend/internal/output/tool_result_content.go` 将创建、启动、状态、计划提案四个 Team Run 工具纳入协作结果渲染。此前模型只看到 JSON 键名，无法取得草稿 ID。新增测试验证模型可见 Run 标识、版本和预检阻断原因。
- 全仓回归还发现配置默认值、事件登记、SQLite 写事务、测试时钟及 Gemini 测试解析问题。恢复文档约定的等待预算 6，登记 `tool.call_id_collision_repaired` 为零通道诊断事件，完成和修复 outbox 的事务使用 `WriteTxOptions`。记忆阈值测试统一时钟，Gemini 测试展开 `functionDeclarations` 后逐项检查。Windows ConPTY 通过原生接口按值传递伪控制台句柄，清理启动失败时的管道句柄。
- 同一工作树中，修正 `provider.go` 和 `codex_websocket.go` 对 `ResolveModelCapabilitySpec` 返回值个数的使用，抽取 `model-capability-draft.ts` 的文本合并逻辑。保留并行开发的模型配置和传输改动。
- 更新 [当前架构](docs/architecture/team-architecture.md) 及 [实施计划](docs/plan/team-architecture-subtractive-simplification-plan-20261219.md)。

## 4. 验收记录

| 验证 | 结果 |
| --- | --- |
| Start 重试、租约拒绝和冻结成员恢复 | 通过 |
| API 显式启动、Worker outcome、Run 总结及 CLI 恢复清理 | 通过 |
| 严格架构门禁与全仓 Go 构建 | 均通过 |
| 真实目标驱动 Run | `trun_d42c1fa675d34a5ab322e3c55b446b57` 在 78.741 秒内完成 3/3，`done`，`summary_state=ready`，无路由或总结回退 |
| 真实聊天入口与父邮箱 | `trun_d1398ff94c77476dbdbaed835828a9bc` 在 18.997 秒内完成 3/3。聊天和启动均为 HTTP 200，草稿预检通过，`active → done`，总结就绪，父邮箱收到 1 条 `completed` 报告。3 项任务均回退到父模型，详见架构 §6.3 |
| 五包无缓存回归 | `team`、`runsupervisor`、`toolbroker`、`runtimeapi`、`cmd/aicli/commands` 全部通过 |
| 前端 Team 及相关回归 | 76 个文件，494 项通过 |
| 拆分向导和运行监控模块后的定向复测 | 17 个文件，84 项通过 |
| 事件契约、历史挂起事件、模型配置等增量复测 | 8 个文件，102 项通过。各轮前端用例有重叠，不能累加 |
| 前端最终定向复测 | `fcheck6`：25 个文件、188 项全部通过；与前述各轮覆盖有重叠，不能累加 |
| 前端 ESLint 与独立检查 | `flint4` 通过；最后一轮 `flint6` 退出码 134，日志为 Node `Zone Allocation failed` 的进程内存错误。独立串行 ESLint 分批覆盖全部 1,831 个文件且均通过；i18n（1,175 个文件）、备份（1,873 个文件）和消息 token（45 个文件）检查通过，但 `verify:lines` 仍失败：`src/lib/parked-turn/events.ts` 有 566 个非空行，因此当前工作树的完整 `npm.cmd run lint` 不记为通过 |
| 前端生产构建 | `fbuild4`、`fbuild6` 均退出码 0；Vite 保留部分语言资源同时静态/动态导入及 chunk 体积警告 |
| 全仓 Go 短测试 | `go test -short -p 1 ./...` 单次退出码 1：223 个包通过、26 个包无用例；`runtimeapi` 与 `baselinesql` 受到 Windows 分页空间/内存限制影响。后续 `baselinesql` 单包通过，`runtimeapi` 的失败批次经 60/60 分批补验通过，但没有把分批结果写成全仓单次通过 |
| 补充定向验证 | 事件契约、运行状态、工具结果、记忆阈值、配置、SQLite 事务与 Gemini schema 通过 |

## 5. 复验命令

在仓库根目录用 PowerShell 串行执行。真实模型使用本机配置和隔离临时数据库，脚本默认目标要求分析模型路由校验和父模型回退的作用。

```powershell
Set-Location backend
$env:GOMAXPROCS = '2'
$env:GOMEMLIMIT = '750MiB'
go test -short -p 1 -count=1 ./cmd/contractgen ./internal/agentstatus
go test -p 1 -count=1 -v ./internal/pty
go test -p 1 -timeout 20m -count=1 ./internal/team ./internal/runsupervisor ./internal/toolbroker ./internal/api/runtimeapi ./cmd/aicli/commands
go test -p 1 ./internal/architecture -run TestArchitectureInvariants -count=1 -args -arch-strict
go build -p 1 ./...
$env:GOMEMLIMIT = '480MiB'
go test -short -p 1 ./...
go vet -p 1 ./...
go run -p 1 ./scripts/team-goal-driven-live-e2e.go --provider magpie --model opencode-go/deepseek-v4.1-flash --reasoning high
go run -p 1 ./scripts/team-run-live-e2e.go --provider magpie --model opencode-go/deepseek-v4.1-flash --reasoning high --budget-tokens 120000
Set-Location ../frontend
npm.cmd run lint
npm.cmd run build
npm.cmd test -- --maxWorkers=1 --no-file-parallelism team dialog-lifecycle popover-panel artifact-detail checkpoint-surface message-list schedule-panel session-search session-mcp workspace-shell reasoning-effort composer-file parked-turn workspace-live template-editor connector-dialog logs-header hot-reload lsp-observability request-analysis workspace-page
npm.cmd test -- --maxWorkers=1 --no-file-parallelism team-wizard runtime-team-run composer-team-directory
npm.cmd test -- --maxWorkers=1 --no-file-parallelism model-capability-draft provider-model-editor event-contract thread-state/publication parked-turn trajectory/recovery
```

## 6. 跟踪范围

共享 AgentControl 协议中的 `team_id`、`TeammateID` 命名迁移，兼容登记表复核和浏览器全量验收按实施计划跟踪。Team 继续使用共享任务存储。
