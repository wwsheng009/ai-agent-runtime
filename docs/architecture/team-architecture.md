# Team 功能架构与实施状态

> 状态：当前架构基线（current baseline）
> 核对日期：2026-11-27
> 范围：`backend/internal/team`、`backend/internal/api/runtimeapi`、`backend/internal/toolbroker`、`backend/cmd/aicli`、前端 Team 相关界面
> 结论：Team 执行内核已经落地；产品层是部分闭环；仓库中此前没有一份独立的 Team 当前架构文档，本文作为首份基线。

## 0. 一句话结论

当前 Team 已经不是“只有设计稿”的功能：Team 数据模型、SQLite 存储、orchestrator、supervisor、task graph、mailbox、path claim、lease/fencing、teammate runner、Team 专用工具和 Runtime API 都已存在，并完成过端到端执行验证。

但 Team 的“产品完整度”仍低于“内核完整度”，两者之间还有明显差距：

- **内核已可用**：可以创建 Team、绑定 teammate session、建立任务依赖、调度 task、回写结构化 outcome、生成终态与 final summary。
- **产品层部分闭环**：Definition/Run、preflight、start、terminal projection、Run draft 删除和 Definition archive 已可用；pause/resume/cancel/retry/replan、独立 Run 事件流、artifact/attempt lineage 等仍未实现。
- **默认本地部署有运行前提**：server 模式默认不落盘；没有显式 durable Team/AgentControl store 时，`team_spawn` 会返回 `blocked_no_executor`，而不是假装已经启动。这是有意的失败关闭，不是“Team 内核不可用”。
- **Team 与普通 subagent 是两种不同产品模式**：前者是持久化协作单元，后者是父会话派发的有界 child session；两者不能被 `team_wait` / `subagent_wait` 或 teammate ID / child session ID 互相替代。

## 1. 文档现状：有设计、计划和评审，但没有独立架构文档

`docs/architecture/` 下此前没有 Team 专题文档。现有 Team 文档分散在以下位置：

| 文档 | 作用 | 不能替代本文的原因 |
| --- | --- | --- |
| `docs/multi-agents/teams/design/team1.md` ～ `team9.md` | Team/多智能体方向的设计思想与分阶段设计 | 设计意图，不等于当前实现；部分内容早于现有代码 |
| `docs/multi-agents/teams/plan/multi-agent-processing-chain.md` | 处理链与触发方式分析 | 偏运行链说明，未形成当前对象模型、状态边界和完整实施矩阵 |
| `docs/plan/team-product-closure-and-usage-plan-20261122.md` | 产品闭环、入口、TUI/Web 使用方案 | 产品计划，包含大量“建议能力”，不能当作已实现事实 |
| `docs/implementation/team-product-closure-implementation-plan-20261122.md` | 目标调用链、能力矩阵和改造方向 | 实施计划；本文用它核对“计划 vs 当前代码”，但不把计划状态写成现状 |
| `docs/review/team-feature-usage-and-gap-review-20261126.md` | 2026-11-26 的真实 UI/API/运行态审查与修复记录 | 时间点评审；需要与当前工作树和源码再次对齐 |
| `docs/skill_runtime/team_task_outcome_contract.md` | Task outcome 的规范契约 | 只覆盖 outcome 子域，不覆盖 Team 整体架构 |
| `docs/multi-agents/agents/design/current.md` | 多代理总体方向 | 同时覆盖 child agent 与 Team，粒度较粗 |

因此：**没有一份“当前 Team 架构 + 实施状态 + Team/subagent 边界”的统一文档**。本文补上这个空白。

> 证据说明：本文以当前工作树源码为准，并参考 2026-11-26 的实测评审。当前工作树包含大量未提交改动；其中 Team 相关修复包括本地回环身份回退、executor availability probe、Team Run session liveness、Team 删除、Run draft 删除、Definition archive、任务依赖默认返回等。若文档与源码冲突，以源码为准。

## 2. 对象模型：Team 不等于 Team Run，legacy Team 仍是执行真相

Team 体系里最容易混淆的是“Team”、“Team Run”、“legacy Team”和“Teammate”。当前实现的边界如下：

| 对象 | 产品含义 | 当前持久化 | 当前权威来源 |
| --- | --- | --- | --- |
| `TeamDefinition` | 可复用的 Team 配置/模板；不等于一次执行 | `team_definitions` | 产品 API |
| `TeamRun` | 一次 Run 的不可变配置快照 + 生命周期投影 | `team_runs` | 产品 API；终态由 legacy Team 投影 |
| `Team`（legacy Team） | 实际执行中的 Team 记录：状态、lead、并发上限 | `teams` | **当前执行真相** |
| `Teammate` | Team 内的逻辑成员；`session_id` 是执行容器绑定 | `teammates` | Team store |
| Worker Session | 真正承载 teammate 执行的 session actor | sessions/session runtime | session 子系统 |
| `Task` | 持久化工作项：goal、assignee、依赖、读写路径、attempt、lease | `agent_control_task_records` | Team/AgentControl task registry |
| `TaskOutcome` | `done / failed / blocked / handoff` 结构化结果 | task 字段 + event/mailbox | outcome apply 层 |
| `TeamEvent` | task/team 生命周期事件与 cursor | `team_events` | Team store |
| `MailMessage` / `MailReceipt` | teammate、lead、orchestrator 之间的协作消息与确认 | mailbox 相关表 | Team store |
| `PathClaim` | 任务对文件/目录的读写占用与租约 | path claim 相关表 | `PathClaimManager` |
| `FinalSummary` | 终态 Team 的统一总结 | 终态字段 + `team.summary` event | terminal reconciliation |

### 2.1 产品兼容关系

当前处于 staged migration 阶段：

```text
TeamDefinition
    └─ TeamRun draft（不可变 snapshot）
            └─ StartTeamRun
                    └─ 投影为 legacy Team + teammates + tasks
                            └─ 现有 orchestrator / runner / AgentControl task graph 执行
                                    └─ 终态回写 TeamRun（projection）
```

两个关键事实：

1. **`TeamRun` 目前不是独立执行器**。`StartTeamRun` 会把 Run snapshot 投影成 legacy Team，后续仍由现有 Team orchestrator 执行。
2. **`team_spawn` 的 `run_id` 是兼容别名**。`team_spawn` 返回的 `team_id` 和 `run_id` 当前相同，`compatibility_mode` 为 `legacy_team_view`；它不是独立的产品 Run 资源。

产品 API 的 `team_runs` 读模型与 legacy Team 执行状态之间通过 `TeamRunLifecycleProjector` 同步终态；在迁移完成前，legacy Team 仍是执行权威。

## 3. 总体架构

```mermaid
flowchart TB
  subgraph Entry["入口层"]
    Tool["Tool Broker<br/>team_spawn / team_wait / team_*"]
    API["Runtime API<br/>teams / team-definitions / team-runs / agent-control"]
    Web["Web Team UI<br/>directory / details / runs / studio"]
    TUI["aicli chat 本地宿主<br/>actor-first orchestration"]
  end

  subgraph Control["控制面"]
    Auth["身份与 workspace 边界"]
    Preflight["preflight / readiness"]
    Snapshot["TeamDefinition / TeamRun snapshot"]
    Supervisor["Team Supervisor<br/>scan / restart backoff / owner"]
    Lifecycle["Lifecycle service<br/>desired teams / stop / settle"]
  end

  subgraph Execution["执行面"]
    Orchestrator["Orchestrator"]
    Scheduler["Scheduler<br/>round-robin / limits"]
    Lease["Task lease + path claims"]
    Registry["AgentControl task registry"]
    Runner["TeammateRunner"]
    Actor["Session Actor / child session"]
  end

  subgraph Coordination["协调面"]
    Mailbox["Mailbox + receipts"]
    Events["Team events + cursor"]
    Outcome["Structured task outcome"]
    Summary["Terminal reconciliation + final summary"]
  end

  subgraph Persistence["持久化"]
    TeamStore["Team store<br/>teams / teammates / tasks / events"]
    ProductStore["Team product tables<br/>definitions / runs"]
    AgentRegistry["AgentControl identity registry"]
  end

  Tool --> TeamStore
  API --> Auth --> Preflight --> Snapshot --> TeamStore
  Web --> API
  TUI --> Tool
  Lifecycle --> Supervisor --> Orchestrator
  Orchestrator --> Scheduler --> Lease --> Registry
  Registry --> TeamStore
  Orchestrator --> Runner --> Actor
  Runner --> Mailbox
  Orchestrator --> Events
  Runner --> Outcome
  Outcome --> Summary
  Summary --> TeamStore
  Snapshot --> ProductStore
  ProductStore --> TeamStore
```

### 3.1 分层职责

| 层 | 当前实现 | 责任边界 |
| --- | --- | --- |
| 入口层 | `toolbroker`、`runtimeapi`、`aicli chat`、Web | 收集用户意图、暴露工具/API、消费状态；不实现调度真相 |
| 控制面 | auth、preflight、supervisor、lifecycle、snapshot | 身份/工作区边界、可运行性检查、Team loop 生命周期、产品 Run 投影 |
| 执行面 | orchestrator、scheduler、lease、registry、runner、session actor | 任务 ready/claim/执行/结果回写；所有执行事实由 Runtime 产生 |
| 协调面 | mailbox、events、outcome、summary | teammate 协作、事件游标、结构化结果、终态收敛 |
| 持久化 | Team store、product tables、AgentControl registry | 数据持久化与跨进程可见性；store 路径决定是否能真正执行 |

### 3.2 入口与工具面

Team 的入口不是单一入口，而是同一执行内核的多个 host：

| 入口 | 典型对象 | 说明 |
| --- | --- | --- |
| `team_spawn` | legacy Team + teammates + tasks | 创建/复用 Team，可选 `auto_start`；`auto_started` 只表示生命周期同步被请求，不证明 worker 已开始 |
| `team_wait` | Team event cursor | 观察 Team 事件/状态；`timeout` 只结束本次观察，不把 Team 判失败 |
| `team_send` / `team_mailbox` | mailbox | 在 active Team 内发消息、读 digest；普通 child session 不可用 |
| `team_task_spec` / `team_task_context` | task context | 读取当前任务规格、依赖、mailbox 摘要 |
| `team_task_report` / `team_task_block` | task outcome | 回写 `done / failed / blocked / handoff`；`team_task_block` 是 blocked/handoff 兼容入口 |
| `/api/runtime/teams/*` | legacy Team 控制面 | roster、tasks、dependencies、events、mailbox、path claims、preflight、readiness、summary |
| `/api/runtime/team-definitions` / `/api/runtime/team-runs` | 产品对象 | Definition CRUD、Run draft/list/get、preflight、start、delete |
| Web `Runtime Teams` / `Team Studio` | 只读/操作 UI | 目录、详情、roster、任务、事件、mailbox、path claims、结果、预检、Run 监控 |
| `aicli chat` | 本地 actor host | 在 CLI 进程内运行同一套 Team store/orchestrator/lifecycle |

旧工具名 `spawn_team`、`wait_team` 等仍作为兼容拼写存在；当前规范名是 `team_spawn`、`team_wait`。

## 4. 执行链

### 4.1 `team_spawn`：创建 legacy Team 并请求生命周期同步

当前 `team_spawn` 的核心步骤：

1. 校验参数（teammates/tasks 结构、`goal`、depends_on、路径字段等）。
2. 创建或复用 legacy `Team` 记录，并把当前聊天 session 绑定为 lead（chat 路径下优先使用当前 session）。
3. 若 `auto_start=true` 且只有 tasks 没有 teammates，broker 会按任务 assignee 或 `mate-N` 合成可执行 teammate。
4. 写入 teammates；为 teammate 分配/绑定 session ID。
5. 通过 `AgentControlTaskRegistry` 创建 task、依赖边，并把它们投影到 `agent_control_task_records`。
6. **执行侧探针**：检查 Team store 是否 durable、AgentControl registry 是否可用。
   - 不可用：`start_result.status=blocked_no_executor`，preflight 变为 `failed/executor_availability`，不谎报已启动。
   - 可用但没有 lifecycle host：`start_result.status=unavailable`。
   - 可用且有 host：触发 lifecycle sync，状态为 `lifecycle_sync_requested`。
7. 返回 Team ID、任务/成员 ID、`compatibility_mode=legacy_team_view`、preflight、start result 和能力表。

关键语义：**创建成功 ≠ worker 已就绪**。调用方必须读取 `start_result`、preflight 和能力表，然后用 `team_wait` 观察持久化状态。

### 4.2 产品 Run：Definition → draft → preflight → start → legacy 投影

产品路径是：

```text
POST /team-definitions
  → POST /team-runs（形成不可变 snapshot，状态 draft）
  → GET /team-runs/{id}/preflight（服务端权威 readiness）
  → POST /team-runs/{id}/start（幂等 + expected_version）
  → 投影为 legacy Team / teammates / tasks
  → 现有 orchestrator 执行
  → terminal 事件回写 TeamRun（status/phase/summary_state）
```

当前实现包含：

- Definition 的 owner/workspace 边界、版本冲突、归档。
- Run snapshot 的 canonical JSON、checksum、版本、幂等键。
- Start 前重复执行 preflight，阻塞时返回 `TEAM_RUN_PREFLIGHT_BLOCKED`，不会消耗 Run。
- session liveness：若 teammate 绑定的 session 已不存在，preflight/start 直接报 `teammate_session_missing`，避免先消耗 Run 再失败。
- Start operation ID 的持久化与重放，便于丢响应后恢复同一操作。
- 终态投影到 `team_runs`；summary state 独立于 terminal state。
- Definition 的 DELETE 语义是 archive；Run 只有未启动的 draft 可以删除，非 draft 由 store 拒绝。

### 4.3 Orchestrator tick：从 ready 到执行

`Orchestrator.RunWithWake` 是 Team 的执行循环：

1. 获取/续租 **Team owner lease**；另一个 host 持租约时不会启动第二个循环。
2. 监听 mailbox wake、task wake 和 fallback ticker。
3. 每次 tick：
   - `LeaseManager.ReclaimExpired`：过期运行中任务先进入 `reclaim_pending`，宽限期后回到 `ready`；
   - 依赖失败传播：依赖失败会让下游任务得到明确失败，而不是无限等待；
   - `MarkAgentControlTasksReady`：根据依赖和状态把可执行任务标记为 ready；
   - `ClaimReadyTasks`：只拿 `idle` 且已绑定 session 的 teammate，按 pinned assignee / round-robin 分配；
   - 容量限制：`max_teammates`、`max_writers`、专家并发上限；
   - `ClaimTask`：expected version + owner lease + fencing token；使用 path claims 时同时占用读写路径；
   - 对每个 assignment 启动 goroutine 执行 `TeammateRunner.StartTask`；
   - 没有可分配任务时检查 Team 终态。
4. Runner 回调结束后更新 task/teammate 状态、发事件、写 mailbox、触发终态收敛。

### 4.4 TeammateRunner：把 Team task 变成一次 session run

`TeammateRunner.StartTask` 的职责：

- 要求 teammate 有 `SessionID`，否则不能执行。
- 读取 mailbox digest 和 Team context（受预算限制）。
- 解析本次 task 的 route（provider/model/reasoning effort）并记录 route audit。
- 组装 task prompt：任务边界、读写路径、deliverable、Team 协作约束。
- 通过 session actor 或 AgentControl `TriggerTask` 提交 prompt。
- 注入 `RunMeta`：
  - `TeamID`、`AgentID`、`CurrentTaskID`、`FencingToken`；
  - `CompletionRequirement=complete_task`；
  - route 信息。
- 监听心跳/租约续期。
- 将 session 输出解析为结构化 outcome；若 worker 已通过 `team_task_report` 回写，则直接恢复该结果，避免双写。

### 4.5 `team_wait`：观察窗口，不是执行超时

`team_wait` 基于 Team 持久化事件游标和任务账本：

- 返回 `status`、`terminal`、`terminal_count`、`pending_count`、`latest_seq`、`next_cursor`、`timed_out`、`waited_ms`。
- `after_seq` 用于增量续读；`latest_seq` 只是高水位，不能当作分页游标。
- timeout 只结束本次观察窗口，Team 仍可继续执行；调用方不得把 timeout 当成 Team failed。
- terminal state 与 `summary_state` 独立：Team 可以 terminal 但 summary 仍 `pending` 或 `failed`。

### 4.6 终态、summary 与清理

终态回调包括：

- 重新核对 Team、task、teammate 是否都进入可收敛状态；
- 生成 `FinalSummaryResult`，写 `team.summary` / `team.summary.failed`；
- 触发 `TeamRun` 终态投影；
- 关闭非 lead 的 teammate session（best-effort，owner/lease 保护）；
- 向 mailbox 和 runtime event bus 发布终态事件；
- 通过 Team event replay 让 Web/TUI 的状态面板可见。

## 5. 持久化、并发与一致性

### 5.1 Store 与数据面

当前 Team store 是 SQLite（可配置 Path/DSN），主要承载：

- `teams`、`teammates`；
- `agent_control_task_records`、任务依赖、task wake；
- `team_events`；
- mailbox/mail receipt；
- path claims；
- owner/task lease；
- `team_definitions`、`team_runs`（产品资源）；
- 终态 summary 相关字段/事件。

`AgentControlTaskRegistry` 是 Team task 与 AgentControl task graph 的适配层；当前 SQLite Team store 中的 `agent_control_task_records` 是任务主数据。AgentControl 的 agent identity registry 是另一条控制面，可由独立 store 承载。

### 5.2 durable store 是 Team 可执行性的前提

`sessionruntime` 的路径解析规则：

- CLI local 模式默认启用 file defaults，因此 Team/AgentControl 会落到会话目录。
- server 模式需要显式 `Team.StorePath` / `AgentControl.StorePath`，或显式设置 `sessionRuntime.defaultPersistence=file`。
- 仓库自带的 `backend/configs/runtime.yaml` 为 `defaultPersistence: memory`，并注释说明这是为避免与 CLI 的 SQLite 锁竞争。
- 在 server 模式空路径下：
  - Team store 退化为进程内存，重启丢失；
  - AgentControl registry 不可用，orchestrator 没有可派发的 worker；
  - `team_spawn` 通过 executor probe 返回 `blocked_no_executor`，preflight 变 `failed`。

这是**运维配置问题**，不是 Team 领域模型缺失。实际部署应配置独立 durable 路径（不要直接指向 CLI 正在持有的共享 `sessions/runtime/*.sqlite`），并在配置变更后重启宿主；当前代码没有 Team/AgentControl 的 SIGHUP 热重载。

### 5.3 一致性机制

| 机制 | 作用 |
| --- | --- |
| Owner lease | 每个 Team 只有一个活跃 orchestrator；支持跨进程所有权和故障接管 |
| Task lease + reclaim | 运行中任务过期先 `reclaim_pending`，宽限期后重新 ready |
| Fencing token | 旧 attempt 的结果不能覆盖新 attempt |
| Path claims | 写路径冲突在 claim 阶段拒绝；lease 续期/释放随任务生命周期 |
| Expected version | task/definition/run 的 CAS 更新，避免静默覆盖 |
| Idempotency key | Run draft/create/start 等动作可安全重放 |
| Event cursor | `team_events` 的 Team-local 游标；Web/TUI 增量读取 |
| Preflight | 任务、依赖、cycle、assignee、session、path claim、route 的服务端只读检查 |
| Terminal reconciliation | 统一判定 done/failed/partial/canceled，并生成 summary |

## 6. 实施状态

### 6.1 状态定义

| 标记 | 含义 |
| --- | --- |
| ✅ 已实现 | 源码、测试或真实运行证据已经形成可复用闭环 |
| 🟡 部分实现 | 主路径可用，但产品或兼容面尚未闭环 |
| ⚠️ 条件可用 | 代码存在，但依赖显式配置、宿主重启或特定运行环境 |
| ⛔ 未实现 | 当前在能力表中明确 `unsupported`，或没有可调用 surface |

### 6.2 能力矩阵

| 能力 | 状态 | 当前证据/说明 |
| --- | --- | --- |
| Team 领域模型、Store、SQLite migrations | ✅ | `backend/internal/team/`；`go test ./internal/team` 通过 |
| legacy Team/Teammate/Task HTTP 控制面 | ✅ | `backend/internal/api/runtimeapi/team_handlers.go` 注册 team/task/dependency/mailbox/path claim 路由 |
| Orchestrator、ready/claim/依赖/回收 | ✅ | `orchestrator.go`、`lease.go`、`agent_task_registry.go` |
| Team Supervisor、owner lease、重启退避 | ✅ | `internal/teamsupervisor`、`runtimehost/team_owner.go`、`runtimeapi/team_lifecycle.go` |
| AgentControl task graph 适配 | ✅ | `team.AgentControlTaskRegistry`，使用 `agent_control_task_records` |
| TeammateRunner、session 绑定、route audit | ✅ | `teammate_runner.go`；`RunMeta` 注入 `complete_task` |
| Mailbox、receipts、digest、wake | ✅ | `mailbox.go`；broker 的 `team_send` / `team_mailbox`；`team_mailbox_handler_test.go` |
| Path claims、lease/fencing、reclaim | ✅ | `path_claims.go`、`lease.go`、`lease_fencing_test.go` |
| Team 专用工具面 | ✅ | `team_spawn`、`team_wait`、`team_send`、`team_mailbox`、`team_task_spec`、`team_task_context`、`team_task_report`、`team_task_block` |
| `team_spawn` 执行侧 preflight | ✅ | 当前工作树 `ExecutorProbe`；不可用返回 `blocked_no_executor` / `preflight.status=failed` |
| Team Definition / Run draft / preflight / start | 🟡 | 主要路径可用；终态投影、删除、幂等和 session liveness 已接入；完整 Run 生命周期未闭环 |
| 产品 Run 暂停/恢复/取消/重试/重规划 | ⛔ | `teamRunCapabilities` 自报 `run_pause/resume/cancel/retry/replan=unsupported` |
| 独立 Run 事件流/历史 | ⛔ | `run_event_cursor`、`run_history`、`event_stream` 为 `unsupported`；legacy Team 事件可 polling |
| Route preview（产品 Run） | ⛔ | `run_route_preview=unsupported`；legacy preflight 在注入 resolver 时可做 route preview |
| Artifact download/retention、attempt lineage | ⛔ | 产品能力表明确 `unsupported`；task 有 `result_ref` 但未形成通用 artifact 生命周期 |
| Budget hard stop | ⛔ | 字段/能力未闭环，产品能力表 `unsupported` |
| Web Team UI | 🟡 | 目录、详情、roster、task queue、timeline、mailbox、path claims、summary、preflight、Run 监控和 Team Studio 已存在；浏览器的完整多成员/多阶段 E2E 仍需补证 |
| 本地回环 Team 身份回退 | ✅ | 当前工作树 `team_authorization.go` + `team_authorization_local_identity_test.go`；远程仍 fail-closed |
| 默认 server 配置直接运行 Team | ⚠️ | 仓库示例 `defaultPersistence: memory`；必须显式配置 durable Team/AgentControl 路径并重启宿主 |
| 同一 session 并发执行多个 Team task | ⚠️ | 已知缺口 GAP-E；session actor 一次只能运行一个 turn，调度层尚未在 preflight 阶段统一告警/拆分 |
| Chat 与 runtime-server 两套 host lifecycle 适配 | 🟡 | 核心 supervisor/orchestrator 共享，但 host adapter 与 desired-team/cleanup 逻辑仍有重复，需持续收敛 |

### 6.3 验证记录

本轮在 `backend/` 下实际运行：

| 命令 | 结果 |
| --- | --- |
| `go test ./internal/team -count=1` | ✅ ok（约 5.6s） |
| `go test ./internal/toolbroker -run 'Team\|SpawnAgent\|Subagent' -count=1` | ✅ ok（约 2.1s） |
| `go test ./internal/teamsupervisor ./internal/subagentbatch -count=1` | ✅ 两个包均 ok |
| `go test ./internal/api/runtimeapi -run 'Team\|SessionAgent\|AgentControl' -count=1` | ⚠️ 3 个测试失败，均为“测试期待 `worker_session_liveness=unsupported`，实际已是 supported”；不是运行时代码崩溃 |

失败测试：

- `TestTeamProductDefinitionAPIRequiresTrustedIdentityAndScopesResources`
- `TestTeamProductRunDraftAPIIdempotencyAndLifecycleBoundary`
- `TestTeamProductRunStartAPIProjectsAndReplaysWithTrustedScope`

这是当前工作树中的**测试期望未同步**。产品能力从硬编码 `unsupported` 改为动态 `supported` 后，旧断言仍期望 `unsupported`。在声称“全量回归通过”之前，需要更新这些测试或明确保留 legacy 能力含义。

此外，2026-11-26 的实测评审记录了以下端到端证据（本文未重新执行）：

- Team Run `trun_484c3d6986ad47c3a7c0424a1e01c095` 从 definition → draft → preflight → start → worker 执行 → `done/terminal/summary_state=ready` 完整跑通。
- 依赖阻塞与释放：上游 task `done` 后下游 task 自动 `ready`。
- 无效 session 在 preflight 阶段被 `teammate_session_missing` 拦截（GAP-C 修复）。
- 同名 teammate 跨 Team 的静默迁移已改为 409 冲突（GAP-B 修复）。
- Run draft 删除与 Definition archive 端点已补齐（GAP-G 修复）。

### 6.4 当前主要缺口

| 优先级 | 缺口 | 影响 | 建议 |
| --- | --- | --- | --- |
| P0（运维） | server 默认无 durable Team/AgentControl store | `team_spawn` 能建记录但返回 `blocked_no_executor`，无法真正执行 | 显式配置独立 store path（避开 CLI 共享锁目录），重启宿主后核验 `team_store_in_memory=false`、`sources.agents.status=ok` |
| P1 | 产品 Run 无事件流/cursor | 外部只能轮询 run 状态，无法观察 attempt/task 过程 | 复用 legacy Team event / AgentControl wake，先做 cursor polling，再考虑 SSE |
| P1 | `run_pause/resume/cancel/retry/replan` 缺失 | 失败后只能新建 Run 或直接操作 legacy Team/task API | 先定义状态机与幂等动作契约，再开放 API/UI |
| P1 | 同一 session 多 task（GAP-E） | 并发任务在 session 侧失败为 `session is busy (running)` | preflight 检测同一 session 被多个 active task 引用，给 warning 或强制串行 |
| P1 | 两套 host lifecycle 适配 | Chat 与 Web/Server 的 desired-team、cleanup 语义可能漂移 | 抽出共享 lifecycle service，保留 host-specific hooks |
| P2 | 产品 route preview、artifact、attempt lineage、budget hard stop | 产品能力表不完整，成本/产物不可追踪 | 逐项定义契约，不要只加 enum 或 UI 按钮 |
| P2 | runtimeapi 测试期望滞后 | 3 个 Team 产品测试在当前工作树失败 | 同步断言到动态 capability，并在 CI 中覆盖 legacy vs product 能力边界 |
| P2 | Web `?team_view` 深链、错误 envelope、状态术语 | 入口可达性和可分享性不足 | 产品化 UI 专项，不应由后端补文案兜底 |

## 7. Team 与普通 subagent 的功能区别

> 本节中的“普通 subagent”严格指 `subagent_spawn` 创建的 child session。`subagent_spawn_batch` 是独立的批量 child 机制，`Fan-out` 是多个独立运行单元，二者都不是 `team_spawn` 的别名。

### 7.1 核心区别一句话

- **subagent**：把一件边界清楚的子任务交给一个 child session；父 agent 负责监督、汇总和结束。
- **Team**：围绕一个共同目标，把 work 拆成持久化 task graph，由 Team orchestrator 调度多个 teammate，并通过 mailbox、依赖、path claim、outcome 和 final summary 统一收敛。

“有多个 agent”不是 Team 的充分条件；Team 也可以只有一个 teammate、一个 task。**是否需要共享 task 状态、依赖、交接、协作消息和持久化结果**才是分界线。

### 7.2 对象与生命周期对比

| 维度 | 普通 subagent（`subagent_spawn`） | Team（`team_spawn` / Team Run） |
| --- | --- | --- |
| 工作单元 | 一个 bounded task + 初始 prompt | 一个共同目标，可包含多个 teammate 和多个 task |
| 对象图 | parent session → child session；可选 AgentControl child identity | Team → teammates → task graph → attempt/outcome/event/mailbox/claims |
| 身份 | `AgentTypeChild`；child session 是执行容器 | `AgentTypeTeamTeammate`；teammate 是逻辑成员，`session_id` 是执行容器绑定 |
| 任务拆解 | 父 agent 自己决定是否继续拆分；child 本身不自带 task graph | task 是持久化记录，可声明 assignee、depends_on、read/write paths、deliverables、priority |
| 依赖与调度 | 由 parent 的调用顺序/follow-up 管理，没有 Team task DAG | orchestrator 统一判定 ready、依赖、claim、容量限制和 reclaim |
| 生命周期权威 | parent 控制 child；`subagent_close` / 取消 / follow-up | Team supervisor + orchestrator + owner lease；`team_wait` 观察 |
| 等待语义 | `subagent_wait` 等待 child/batch 就绪或终态 | `team_wait` 观察 Team-local event cursor；timeout 只结束观察 |
| 协作消息 | parent ↔ child 的 send/message/follow-up/input；不是 Team peer 协作 | Team mailbox：teammate ↔ lead / broadcast / task 关联消息 |
| 共享上下文 | child 有一份独立 session context；父结果由父汇总 | task prompt 注入 Team context、依赖、mailbox digest；成员共享 Team 任务视图 |
| 结果形态 | child 返回结果；parent 决定是否整合、追问或结束 | task outcome + Team events + mailbox + final summary；terminal 与 summary 分离 |
| 完成契约 | 普通 child 默认 `completion_requirement=none` | Team worker 注入 `complete_task`，要求 `team_task_report` 等结构化 outcome |
| 持久化重点 | child session + 可选 batch 账本 | Team store + task graph + events + mailbox + claims + Run projection |
| 适用场景 | 单点调查、独立审查、一个范围明确的实现/验证子任务 | 多阶段工作流、review → implement → verify、handoff、资源/路径约束、统一进度和结果 |
| 不适用场景 | 需要跨成员依赖、共享 mailbox、统一 task 状态时 | 只需一个独立答案、或只是多个互不依赖任务的并行产出时 |

### 7.3 工具面边界

| 工具族 | 只作用于 | 不能混用的原因 |
| --- | --- | --- |
| `subagent_spawn` / `subagent_list` / `subagent_send` / `subagent_followup` / `subagent_input` / `subagent_approve` / `subagent_wait` / `subagent_events` / `subagent_close` / `subagent_resume` | 普通 child session / batch | `subagent_wait` 明确拒绝 Team teammate ID；它不知道 Team task 状态 |
| `team_spawn` / `team_wait` / `team_send` / `team_mailbox` / `team_task_spec` / `team_task_context` / `team_task_report` / `team_task_block` | active Team run / teammate | `team_*` 工具在没有 active Team run 时不会出现在工具面；Team 结果不通过 child-session wait 读取 |

代码中的边界约束：

- `DefinitionsForContext` 会根据 `RunMeta.Team` 是否绑定，隐藏 Team-only 工具。
- `subagent_wait` 遇到 teammate ID 会返回明确错误，并提示使用 `team_wait`。
- Team worker 的 `RunMeta` 同时包含 `TeamID` 和 `CurrentTaskID`；普通 subagent 不允许伪造 `complete_task` 身份。
- AgentControl 中两类身份分别记录为 `child` 与 `team_teammate`，便于统一观测但不混淆生命周期。

### 7.4 如何选择

```text
只需要一个边界清楚、可独立回答/交付的子任务
  → subagent_spawn

多个互不依赖的独立任务，只需要并行产出，由 parent 汇总
  → subagent_spawn_batch（若当前宿主暴露该能力）
  → 或由 parent 管理多个独立 child

任务之间存在依赖、handoff、共享 mailbox/context、统一 task 状态或 Team summary
  → team_spawn / Team Run

同一输入需要多个隔离环境/配置分别尝试，并横向比较
  → Fan-out（多个独立 Team/Run，不要合并成一个 Team）

不确定时
  → 先用普通 subagent；只有当协作/依赖/持久化成为真实需求时再升级为 Team
```

### 7.5 升级与降级

- 普通 subagent 执行中发现工作扩展为多个有依赖的任务时，可以把已完成结果作为输入创建新 Team；**不得把现有 child session 静默改造成 Team teammate**。
- Team 对当前工作过重时，可以结束当前 Team，后续任务改用普通 subagent；**不得把正在运行的 Team 原地降级成 child session**。
- 两种模式的 ID、wait 工具、完成契约和取消语义不同，跨模式只能通过显式的输入/结果交接，不能共享状态机。

## 8. 代码地图与相关文档

### 8.1 代码地图

| 模块 | 主要文件 |
| --- | --- |
| Team 领域模型与 Store | `backend/internal/team/types.go`、`store.go`、`sqlite_store.go`、`product_resources*.go` |
| 编排与调度 | `backend/internal/team/orchestrator.go`、`scheduler.go`、`lease.go`、`path_claims.go` |
| 任务/AgentControl 适配 | `backend/internal/team/agent_task_registry.go`、`agent_projection.go`、`dependency_failure*.go` |
| Teammate 执行 | `backend/internal/team/teammate_runner.go`、`context.go`、`mailbox.go` |
| 终态与 summary | `backend/internal/team/terminal_state.go`、`terminal_summary.go`、`final_summary_result.go`、`lead_planner.go` |
| Team Run 产品资源 | `backend/internal/team/product_resources.go`、`team_run_start.go`、`team_run_lifecycle.go`、`team_run_session_liveness.go` |
| Runtime API | `backend/internal/api/runtimeapi/team_handlers.go`、`team_product_handlers.go`、`team_lifecycle.go`、`team_preflight_handlers.go`、`team_authorization.go` |
| 工具面 | `backend/internal/toolbroker/broker.go`、`team_tools.go`、`agent_wait_flow.go` |
| Supervisor | `backend/internal/teamsupervisor/supervisor.go`、`backend/internal/runtimehost/team_owner.go` |
| Subagent 对照 | `backend/internal/api/runtimeapi/session_runtime_support.go`、`backend/internal/subagentbatch/types.go`、`backend/internal/agentcontrol/agent_registry.go` |
| Web | `frontend/src/components/workspace/runtime-teams*`、`frontend/src/api/runtime/teams.ts` |
| CLI 本地宿主 | `backend/cmd/aicli/commands/chat_team_lifecycle.go`、`chat_team_binding.go`、`chat_team_drain.go` |

### 8.2 相关文档

- 设计思想：`docs/multi-agents/teams/design/team1.md` ～ `team9.md`
- 处理链：`docs/multi-agents/teams/plan/multi-agent-processing-chain.md`
- 产品闭环计划：`docs/plan/team-product-closure-and-usage-plan-20261122.md`
- 实施计划与目标调用链：`docs/implementation/team-product-closure-implementation-plan-20261122.md`
- 真实使用与缺口评审：`docs/review/team-feature-usage-and-gap-review-20261126.md`
- Outcome 契约：`docs/skill_runtime/team_task_outcome_contract.md`
- 多代理总体方向：`docs/multi-agents/agents/design/current.md`

### 8.3 维护约定

1. 本文件描述**当前实现**；产品提案、未来阶段和未落地 API 应写入 `docs/plan/` 或 `docs/implementation/`，不要混入“已实现”矩阵。
2. 能力表是产品契约的一部分：`unsupported` 不是“暂时没测”，而是调用方应据此隐藏/禁用的显式信号。
3. 修改 Team 公共工具、API、对象模型或持久化边界时，同步更新本文件的架构图、状态矩阵和 Team/subagent 边界。
4. 若当前工作树与本文不一致，先以源码为准，再更新本文；不要用旧评审文档覆盖新代码事实。
