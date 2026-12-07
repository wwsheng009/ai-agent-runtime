# Team 功能架构与实施状态

> 状态：当前架构基线（current baseline）
> 核对日期：2026-12-05（统一内核 v2 清理后复核）
> 范围：`backend/internal/team`、`backend/internal/api/runtimeapi`、`backend/internal/toolbroker`、`backend/cmd/aicli`、前端 Team 相关界面
> 结论：Team 执行内核已经落地；产品层是部分闭环；仓库中此前没有一份独立的 Team 当前架构文档，本文作为首份基线。

## 0. 一句话结论

当前 Team 已经不是“只有设计稿”的功能：Team 数据模型、SQLite 存储、orchestrator、supervisor、task graph、mailbox、path claim、lease/fencing、teammate runner、Team 专用工具和 Runtime API 都已存在，并有历史端到端执行验证；本轮重点补充了 Plan-derived Run、Prompt composition 和 Store 竞态边界的代码核对。

但 Team 的“产品完整度”仍低于“内核完整度”，两者之间还有明显差距：

- **内核已可用**：可以创建 Team、绑定 teammate session、建立任务依赖、调度 task、回写结构化 outcome、生成终态与 final summary。
- **产品层部分闭环**：Profile/Workflow registry、Blueprint publish、Plan revision、Run preflight/start、terminal projection、Run draft 删除、Definition archive、pause/resume/cancel/retry/replan、独立 Run 事件流、attempt lineage、Review Gate、Product Run budget hard-stop 和 Run artifact lifecycle 已有后端/API/client 实现；Run 页已接入 Plan JSON 编辑、lifecycle controls、事件时间线/SSE 降级、budget meter、artifact panel、gate panel 和 attempt 链；Workflow editor/facade 与 Blueprint editor 主路径也已接入并完成聚焦验证。剩余缺口主要在浏览器 E2E、字段级 Plan graph editor、Composer 和 Team Memory。
- **默认本地部署有运行前提**：server 模式默认不落盘；没有显式 durable Team/AgentControl store 时，`team_run_start` 会返回 `blocked_no_executor`，而不是假装已经启动。这是有意的失败关闭，不是“Team 内核不可用”。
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
| `TeamDefinition` | 可编辑的 Team Blueprint 定义记录；不等于一次执行 | `team_definitions` | 产品 API |
| `TeamDefinitionVersion` | 已发布的不可变 Blueprint revision；发布时解析 Profile/Workflow | `team_definition_versions` | 发布 revision |
| `TeamProfile` / `TeamProfileVersion` | 可复用的 teammate 角色/策略配置及其不可变版本 | `team_profiles` / `team_profile_versions` | Profile registry |
| `TeamWorkflow` / `TeamWorkflowVersion` | 阶段、任务模板、gate 和 limits 的工作流配置及其不可变版本 | `team_workflows` / `team_workflow_versions` | Workflow registry |
| `TeamPlan` / `TeamPlanRevision` | 从已发布 Blueprint 编译出的任务图及其不可变 revision | `team_plans` / `team_plan_revisions` | Plan registry；revision 是 Run 输入 |
| `TeamRun` | 一次 Run 的不可变配置快照 + 生命周期投影 | `team_runs` | 产品 API；终态由 legacy Team 投影 |
| `Team`（legacy Team） | **内部执行投影**：状态、lead、并发上限；不再是对外产品资源 | `teams` | orchestrator / supervisor（仅内部读取） |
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
    └─ TeamRun draft（working snapshot + append-only plan edits）
            └─ StartTeamRun
                    └─ execution snapshot freeze
                            └─ 投影为 legacy Team + teammates + tasks
                            └─ 现有 orchestrator / runner / AgentControl task graph 执行
                                    └─ 终态回写 TeamRun（projection）
```

两个关键事实：

1. **`TeamRun` 目前不是独立执行器**。`StartTeamRun` 会把 Run snapshot 投影成 legacy Team，后续仍由现有 Team orchestrator 执行。
2. **`team_run_start` 返回的是 legacy 投影 id**。start 结果的 metadata 携带 `team_id`（本次 Run 投影出的 legacy Team）与 `event_seq`（Team 事件游标起点）；它用于绑定 ActiveTeam，不代表 TeamRun 是独立执行器。`compatibility_mode` 已下线，start 固定写 `none`，该字段也不再出现在对外响应中。

对外唯一模型是 `team_runs` 与 `GET /team-runs/{id}/tasks|teammates` 投影；legacy `teams` / `teammates` / `agent_control_task_records` 只作为内部执行投影存在，由 `TeamRunLifecycleProjector` 回写终态。legacy HTTP 控制面已无前端调用方，写路由收敛列为后续删除项。

### 2.2 Blueprint、Profile、Plan 与 Run 的冻结边界

这四类产品对象不是同一个层级，冻结发生在不同阶段：

1. **Blueprint（`TeamDefinition`）** 是产品配置的 schema 来源。发布时，`TeamDefinitionVersion` 将成员的稳定 `MemberKey`、Profile 的已发布版本/配置/hash，以及可选 Workflow 的已发布版本/配置/hash 一起解析并冻结；之后 Profile 或 Workflow registry 的修改不会改变这个 published revision。
2. **Plan** 从指定的 published Blueprint revision 编译出结构化任务图。`TeamPlanRevision` 保存 Blueprint revision 元数据、resolved Profiles、resolved Workflow、canonical Plan config 和 content hash；它不保存 runtime session，也不承担执行 lease/attempt。
3. **Plan-derived Run** 创建时必须指定 `PlanID + PlanRevision`。Run 只读取该 immutable revision，并把 Plan-owned 的 tasks、dependencies、gates、role assignments 和 plan metadata 投影进 working snapshot；请求仍负责提供 runtime member/session binding 以及其他 runtime-owned 字段。
4. **Draft plan edit** 通过 `GET/POST/PUT /team-runs/{id}/plan` 在 CAS + idempotency 下追加 `team_run_plan_edits`，只允许 draft；用户可绑定/编译 Plan 或提交经过验证的 `TeamPlanConfig`。
5. **StartTeamRun** 在事务内把 working snapshot 冻结为不可变 `team_run_execution_snapshots`，再执行 preflight 和 runtime session 等外部状态检查，之后生成 legacy Team、Teammate 和 Task。稳定 `MemberKey` 是 frozen Profile 与 Run member 的连接点；如果旧 snapshot 没有可用的 MemberKey/Profile 映射，则保留 legacy/inline 兼容行为，并不会假装 Profile 已被冻结。

因此，当前实现的关系是：

```text
Profile / Workflow
    └─ published Blueprint revision（解析并冻结）
            └─ compiled Plan revision（任务图 + 来源快照）
                    └─ Plan-derived Run snapshot（再加 runtime bindings）
                            └─ legacy Team projection / execution
```

## 3. 总体架构

```mermaid
flowchart TB
  subgraph Entry["入口层"]
    Tool["Tool Broker<br/>team_run_create / team_run_start / team_wait / team_*"]
    API["Runtime API<br/>teams / team-definitions / team-runs / agent-control"]
    Web["Web Team UI<br/>directory / details / runs / studio"]
    TUI["aicli chat 本地宿主<br/>actor-first orchestration"]
  end

  subgraph Control["控制面"]
    Auth["身份与 workspace 边界"]
    Preflight["preflight / readiness"]
    Catalog["Profile / Workflow / Plan registries<br/>published revisions"]
    Snapshot["Blueprint / Plan / TeamRun snapshots"]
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
    ProductStore["Team product tables<br/>profiles / workflows / definitions / plans / runs"]
    AgentRegistry["AgentControl identity registry"]
  end

  Tool --> TeamStore
  API --> Auth --> Preflight --> Snapshot --> TeamStore
  Catalog --> Snapshot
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
| `team_run_create` | inert Run draft + preflight | 从已发布 Blueprint/Definition（或 Plan）生成草稿并返回预检；不启动执行 |
| `team_run_start` | preflighted Run | 需要一次性用户批准；冻结执行快照、投影 legacy Team，并返回可绑定的 `team_id` |
| `team_run_status` | Run snapshot | 读取有界任务/事件/最新 summary，不需要打开面板 |
| `team_wait` | Team event cursor | 观察 Team 事件/状态；`timeout` 只结束本次观察，不把 Team 判失败 |
| `team_send` / `team_mailbox` | mailbox | 在 active Team 内发消息、读 digest；普通 child session 不可用 |
| `team_task_spec` / `team_task_context` | task context | 读取当前任务规格、依赖、mailbox 摘要 |
| `team_task_report` / `team_task_block` | task outcome | 回写 `done / failed / blocked / handoff`；`team_task_block` 是 blocked/handoff 兼容入口 |
| `team_*` 产品配置工具 | Profile / Workflow / Definition / Plan | 使用 `team_<verb>_<object>` 命名；支持 list/read/create/update/publish/validate/compile，创建并发布 Blueprint、编译 Plan；可信 owner/workspace 从会话上下文读取 |
| `/api/runtime/teams/*` | legacy 执行投影 | roster、tasks、dependencies、events、mailbox、path claims、preflight、readiness、summary；前端与 CLI 已无调用方，写入口收敛仍是后续删除项 |
| `/api/runtime/team-definitions` / `/api/runtime/team-runs` | 产品对象 | Definition CRUD、Run draft/list/get、preflight、start、delete |
| Web `Runtime Teams` / `Team Studio` | 只读/操作 UI | 目录、详情、roster、任务、事件、mailbox、path claims、结果、预检、Run 监控 |
| `aicli chat` | 本地 actor host | 在 CLI 进程内运行同一套 Team store/orchestrator/lifecycle |

Runtime API 的产品资源端点当前实际按以下边界注册（`/api/runtime` 前缀省略）：

| 资源 | 主要端点 | 语义 |
| --- | --- | --- |
| Definition / Blueprint | `/team-definitions`、`/{id}/validate`、`/{id}/publish`、`/{id}/versions/{version}` | Definition 是 Blueprint 配置入口；`publish` 生成不可变 Blueprint revision；DELETE 是 archive |
| Profile | `/team-profiles`、`/{id}/versions`、`/{id}/publish`、`/{id}/archive`、`/{id}/clone` | Profile registry、版本发布、归档和克隆；DELETE 也走归档语义 |
| Workflow | `/team-workflows`、`/{id}/versions`、`/{id}/publish`、`/{id}/archive`、`/{id}/clone` | Workflow registry 与不可变版本；被 Blueprint 发布时解析 |
| Plan | `/team-plans`、`/{id}/revisions`、`/{id}/revisions/{revision}` | 从已发布 Blueprint 编译 Plan；revision 是 Run 的 immutable 输入 |
| Product Run | `/team-runs`、`/{id}/plan`、`/{id}/preflight`、`/{id}/prompt-preview`、`/{id}/start`、`/{id}/pause|resume|cancel|retry|replan`、`/{id}/events[/stream]`、`/{id}/attempts` | 创建 draft、draft plan edit、只读预检、snapshot prompt preview、幂等 start/freeze、受控 lifecycle、event cursor/SSE、attempt lineage；只有 draft 可删除 |
| Legacy Team | `/teams`、`/teams/{id}/*` | 现有执行控制面；其删除与 Product Run 删除是两套独立语义 |

`spawn_team` 别名与 `team_spawn` 工具已删除；Team 的唯一入口是 `team_run_create` + `team_run_start`，`team_wait` 仍作为运行观察面保留。

## 4. 执行链

### 4.1 `team_run_create` / `team_run_start`：唯一 Team 入口

1. `team_run_create` 只接受 `goal` 与已发布 Blueprint/Definition（或 Plan revision），生成 inert draft 并返回 preflight；默认 `dry_run=true`，不启动执行。
2. `team_run_start` 需要 `expected_version` 与一次性用户批准；store 在事务中冻结 execution snapshot，投影 legacy Team/teammates/tasks，再交给现有 orchestrator。
3. Start 返回 `team_id`（legacy 投影 id）与 `event_seq`；聊天/CLI 用它绑定 ActiveTeam，后续 `team_wait` / `team_send` 才可用。
4. `team_spawn` 及其 `spawn_team` 别名、`Spawn*` 参数类型、executor probe 与 auto-start 合成路径已删除；不再存在“建 team 即跑”的第二条写路径。

关键语义：**draft 成功 ≠ 已启动**。调用方必须显式 start；start 成功也不等于 worker 已就绪，仍需通过事件/summary 观察持久化状态。

### 4.2 产品 Run：Definition → draft → preflight → start → legacy 投影

产品路径是：

```text
POST /team-definitions
  → POST /team-runs（形成 working snapshot，状态 draft）
  → GET/POST/PUT /team-runs/{id}/plan（可选 plan review/edit，CAS）
  → GET /team-runs/{id}/preflight（服务端权威 readiness）
  → POST /team-runs/{id}/start（幂等 + expected_version + execution snapshot freeze）
  → 投影为 legacy Team / teammates / tasks
  → 现有 orchestrator 执行
  → terminal 事件回写 TeamRun（status/phase/summary_state）
```

当前实现包含：

- Definition 的 owner/workspace 边界、版本冲突、归档。
- Working snapshot 的 canonical JSON、checksum、版本、幂等键；Draft plan edit 写入 append-only `team_run_plan_edits`。
- Plan-derived Run 额外保存 `PlanID`、`PlanRevision`、`PlanRevisionID`、`PlanContentHash`、Blueprint revision metadata、`PlanConfig`、`ResolvedProfiles` 和 `ResolvedWorkflow`；这些字段与 executable task graph 一起由 snapshot checksum 保护。
- Runtime config 不能覆盖 Plan-owned 的 `tasks`、`dependencies`、`gates`、`role_assignments`、`plan_config`、`plan_id`、`plan_revision`。Start/preview/执行会从 pinned Plan 重建并校验 executable task graph，而不是重新读取当前 mutable Plan/Profile/Workflow registry。
- Draft 期间 effective Team/Profile/Run settings 写入 snapshot；concurrency/writers 投影到 legacy limits，retry cap 和 mailbox broadcast 已在 legacy control API 校验。
- Start 时生成不可变 `team_run_execution_snapshots`；Start 后 plan edit 返回 `TEAM_RUN_NOT_EDITABLE`。
- Pause/resume/cancel/retry/replan 使用 `team_run_operations`、CAS 和 idempotency；retry/replan 创建新的 Draft attempt，不修改旧 execution snapshot。
- Product Run event cursor 读取 legacy Team events；新增 SSE stream 和 attempt lineage API。
- Start 前重复执行 preflight，阻塞时返回 `TEAM_RUN_PREFLIGHT_BLOCKED`，不会消耗 Run。
- session liveness：在 product runtime wiring 为 store 安装 session existence checker 时，若 teammate 绑定的 session 已不存在，preflight/start 直接报 `teammate_session_missing`，避免先消耗 Run 再失败；未安装 checker 的兼容 store 不应宣称这一能力。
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
   - 容量限制：`max_concurrency`（并发执行上限；为 0 时回退 `max_teammates`）、`max_writers`、专家并发上限；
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

对于拥有稳定 frozen Profile 映射的 Plan-derived Run，prompt 的主体来自 Run snapshot：`PreviewTeamRunPrompt` 与 `TeammateRunner.StartTask` 共用 `composeTeamRunPromptFromSnapshot` / `ComposeTeamPrompt`，因此预览和实际执行的 Team/Profile/Task composition 保持同源。实际执行只在 snapshot prompt 之后追加 mailbox digest、Team context、route 和 outcome 约束等 runtime 协作上下文；这些追加内容不能覆盖 snapshot 中的 task spec、read/write paths 或 frozen Profile。Legacy Team、inline Run，以及没有稳定 `MemberKey` 的旧 Plan snapshot 保留历史 fallback，不能把它们描述成同样的 frozen Profile 行为。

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

删除语义需要区分三个资源：

| 操作 | 当前行为 | 历史数据 |
| --- | --- | --- |
| `DELETE /team-definitions/{id}` | archive：写入 `archived_at` 并标记 `archived` | 保留 Definition 和 published revisions，保证历史 Run 引用仍可解析 |
| `DELETE /team-runs/{id}` | 仅删除尚未启动且仍为 `draft` 的 Run；started/terminal Run 返回不可删除 | 保留已开始 Run 作为执行记录 |
| `DELETE /teams/{id}` | legacy Team store 的独立删除/控制操作 | 不等同于 Product Run 删除；Product Run 的 projection/lifecycle 语义不由此端点替代 |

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

Store 生命周期也属于一致性边界：path-backed SQLite store 构造时可以不打开数据库；首次需要读取已有文件或执行写操作时才打开并迁移，memory/DSN-backed store 则在构造时打开。对一个尚不存在的 path-backed 文件，`ensureForRead()` 可以返回空结果而不创建文件；首次写入才创建并初始化。常规操作先取得稳定的 `dbHandle()`，因此不会直接和可变的 `SQLiteStore.db` 指针竞争；`Close()` 将 store 标记为 closed 并关闭 `*sql.DB`，之后的新操作失败。`database/sql` 允许 `Close()` 与已取得本地 handle 的操作并发，不会产生 store 指针数据竞争，但正在执行或尚未提交的操作仍可能因关闭而返回错误；这不等于 `Close()` 会取消或回滚业务意图。

### 5.2 durable store 是 Team 可执行性的前提

`sessionruntime` 的路径解析规则：

- CLI local 模式默认启用 file defaults，因此 Team/AgentControl 会落到会话目录。
- server 模式需要显式 `Team.StorePath` / `AgentControl.StorePath`，或显式设置 `sessionRuntime.defaultPersistence=file`。
- 仓库自带的 `backend/configs/runtime.yaml` 为 `defaultPersistence: memory`，并注释说明这是为避免与 CLI 的 SQLite 锁竞争。
- 在 server 模式空路径下：
  - Team store 退化为进程内存，重启丢失；
  - AgentControl registry 不可用，orchestrator 没有可派发的 worker；
  - `team_run_start` 的 executor probe 返回 `blocked_no_executor`，preflight 变 `failed`。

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

注意：上表的 `Preflight` 同时覆盖两种层次。legacy Team 的 `PreflightService` 与 Product Run 都可在 route resolver 可用时生成 route preview；Product Run 将冻结 Run snapshot 投影为 Team/task/member 输入，并由 Runtime API 注入现有 resolver，不修改 Run snapshot/status。该 resolver 仍读取当前 Runtime 路由配置、session defaults 和 provider catalog，因此结果是 preflight 时点的路由预览，不是 Start 时的 route reservation；配置变化后执行可能重新解析。Product Run 对“绑定 session 是否仍存在”的检查是另一项可选能力：只有 store 装有 session existence checker 时才执行，并由 capability 动态报告。

## 6. 实施状态

### 6.1 状态定义

| 标记 | 含义 |
| --- | --- |
| ✅ 已实现 | 源码、测试或真实运行证据已经形成可复用闭环 |
| 🟡 部分实现 | 主路径可用，但产品或兼容面尚未闭环 |
| ⚠️ 条件可用 | 代码存在，但依赖显式配置、宿主重启或特定运行环境 |
| ⛔ 未实现 | 当前在能力表中明确 `unsupported`，或没有可调用 surface |

### 6.2 用户可见主线收敛矩阵

> 本表是当前唯一的 Team 产品功能缺口收敛矩阵。历史 review、Wave
> plan、GAP 编号和 Gate 只作为证据/来源引用，不再各自产生一条待办；
> 同一用户可见能力只在本表保留一个归属。浏览器 E2E、发布门禁、生产运维
> 和全量回归证据统一标为验证/运营项，不计入产品功能缺口数量。

| 用户可见主线 | 状态 | 唯一未闭环行为 / 归并范围 |
| --- | --- | --- |
| Team Definition / Blueprint + Workflow 编辑、校验、发布 | 🟡 主路径已实现 | `team_blueprint*`、`team_workflow*` 与前端 editor/facade 已覆盖 CRUD、CAS、引用校验、publish/archive；旧 Blueprint editor 缺失登记、GAP-G（archive/delete）不再计数。没有 clone/compose 路由是明确 API 边界；浏览器 E2E 归证据项。 |
| 确定性 Plan → Run draft → Plan edit → Preflight / Prompt Preview → Start freeze | ✅ 主路径已实现 | `team_plan*`、`team_run_plan*`、`team_run_start.go` 已接通 revision pinning、CAS、working/execution snapshot。JSON editor 不是字段级 graph editor，但不等于 Plan 功能缺失；`planner_compile` 仍不是 AI planner。 |
| Run 执行、控制、事件与尝试链 | ✅ API/domain/client/UI 主路径已实现 | start、pause/resume/cancel/retry/replan、event cursor/SSE、attempt lineage、timeline 已接通；旧 GAP-F 与 GAP-9.x 中的 lifecycle/events/attempt unsupported 清单已过期；没有单独 `/history` 聚合端点不另计缺口。 |
| Run 可执行性与并发正确性 | 🟡 条件能力；调度串行缺口已收敛 | Product Run `worker_session_liveness` 只有在可查询 SessionManager/storage 存在时才 supported；无依赖时明确 unsupported/unknown，读取错误 fail-closed。`run_route_preview` 已由 Runtime API 将冻结 snapshot projection 接入现有 resolver，返回逐 task route 明细且不修改 Run；resolver 未配置的兼容 store 仍 unsupported，且结果读取 preflight 时点的 Runtime routing config/session defaults/catalog，不保证配置变化后 Start 仍选同一路由。GAP-E 已由 orchestrator session-aware 选择与 SQLite 原子 claim guard 收敛：同 session 的任务在 `running` / `reclaim_pending` 期间保持串行，不同 session 仍可并行。 |
| Review Gate、Budget、Artifact | 🟡 主路径已实现，边界待收敛 | Gate verdict/bounded rework、budget dispatch/runner 限制、artifact upload/download/prune 已有；reviewer 身份认证、并行预算短暂超调、后台 retention ticker/worker token 属边界扩展，不拆成多条重复功能缺口；E2E 归证据项。 |
| AI Team Composer / Product AI planner | 🟡 仅契约切片；产品能力未实现 | `team_composer_contract.go` 已提供严格 proposal envelope、规范化/hash/finding 校验和 tool-free `ComposerSession` 边界；但 Composer adapter、proposal/compose HTTP surface、保存确认闭环与 Product planner 的 LLM 生成/审核仍不存在。legacy `LeadPlanner`、确定性 Plan compile 不算该能力。合并所有 Composer/planner/lead-mode 历史登记为一条。 |
| Chat-side Team discovery / invocation | 🟡 目录、显式引用与工具主路径已接通 | runtime API chat 与本地 `aicli chat` 注入 owner/workspace scoped 的已发布 `available_teams`（最多 10 条、请求级、不写入历史）；`team_run_create/start/status`、`@团队` / `team_ref` 强制路由、成员绑定快照和来源会话归属已接通。仍缺真实 provider 交互验收，以及聊天内运行卡片/最终 summary 的产品级浏览器 E2E。 |
| Team-scoped Memory 消费 | ⛔ 未实现 | 现有 memory engine、project/session scope、Task `TeamID` 事件不等于 Team read/write/approval/revoke/retrieval → prompt injection；只登记这一条主线，不拆 Memory engine、UX、retrieval。 |
| 浏览器 E2E、发布/生产运维、全量回归 | ⚪ 验证/运营缺口，不是产品功能 | E2E、Release Gate、默认 durable store、真实运行实例和 host lifecycle 收敛不计入产品功能缺口数量。 |

### 6.2.1 能力与证据索引（不计数）

| 能力 | 状态 | 当前证据/说明 |
| --- | --- | --- |
| Team 领域模型、Store、SQLite migrations | ✅ | `backend/internal/team/`；本轮已通过 targeted team tests、race 子集和 `go vet ./internal/team`；未据此声称全仓库回归通过 |
| Blueprint → Profile/Workflow → Plan revision → Run snapshot 冻结链 | ✅ | `team_blueprint*`、`team_plan*`、`team_run_plan*`；覆盖 pinned revision、MemberKey、content hash、Plan-owned 字段和 snapshot tamper rejection |
| Prompt preview 与 Teammate 执行的 snapshot composition 一致性 | ✅ | `team_run_prompt_preview.go`、`team_run_execution_prompt.go`、`teammate_runner.go`；preview/execution 共用 composition，legacy/inline 保留 fallback |
| SQLite lazy open、read-before-create 与 Close 竞态 | ✅ | `sqlite_store.go`；`ensureForRead`、`dbHandle`、`openOnce/openMu/closed`，并有 targeted race 验证 |
| legacy Team/Teammate/Task HTTP 控制面 | ✅ | `backend/internal/api/runtimeapi/team_handlers.go` 注册 team/task/dependency/mailbox/path claim 路由 |
| Orchestrator、ready/claim/依赖/回收 | ✅ | `orchestrator.go`、`lease.go`、`agent_task_registry.go` |
| Team Supervisor、owner lease、重启退避 | ✅ | `internal/teamsupervisor`、`runtimehost/team_owner.go`、`runtimeapi/team_lifecycle.go` |
| AgentControl task graph 适配 | ✅ | `team.AgentControlTaskRegistry`，使用 `agent_control_task_records` |
| TeammateRunner、session 绑定、route audit | ✅ | `teammate_runner.go`；`RunMeta` 注入 `complete_task` |
| Mailbox、receipts、digest、wake | ✅ | `mailbox.go`；broker 的 `team_send` / `team_mailbox`；`team_mailbox_handler_test.go` |
| Path claims、lease/fencing、reclaim | ✅ | `path_claims.go`、`lease.go`、`lease_fencing_test.go` |
| Team 专用工具面 | ✅ | `team_run_create`、`team_run_start`、`team_run_status`、`team_wait`、`team_send`、`team_mailbox`、`team_task_spec`、`team_task_context`、`team_task_report`、`team_task_block`，以及 `team_list_profiles` / `team_create_profile`、`team_list_workflows` / `team_create_workflow`、`team_create_definition` / `team_validate_definition` / `team_publish_definition`、`team_compile_plan` / `team_read_plan` |
| `team_run_start` 执行侧 preflight | ✅ | Start 前重复 preflight + `ExecutorProbe`；不可用返回 `blocked_no_executor` / `preflight.status=failed` |
| Run 执行投影读取 | ✅ | `GET /team-runs/{id}/tasks`、`GET /team-runs/{id}/teammates`；capability `run_tasks_read` / `run_teammates_read`；legacy 表只读投影，前端 Run 监控不再依赖 `/teams/*` 写面 |
| Profile/Workflow registry、Blueprint publish、Plan revision、Run draft/plan edit/preflight/start freeze | ✅ | 主路径可用；终态投影、draft 删除、plan edit、execution snapshot freeze 和幂等已接入；Product Run 的 session existence 仅在 checker 已连接且存在可查询 SessionManager/storage 时声明 `worker_session_liveness=supported`，否则能力为 `unsupported`、检查保持 unknown 不阻断；legacy Team preflight 与该 Product Run 检查分层 |
| 产品 Run 暂停/恢复/取消/重试/重规划 | ✅（API/domain/client/UI） | `team_run_operations` + `team_run_lifecycle_sqlite.go`；retry/replan 创建新 Draft attempt；前端 `team-run-controls.tsx` 按状态与 capability 展示 pause/resume/cancel/retry/replan，携带 CAS、幂等键、冲突刷新和 retry/replan 新 Draft 跳转；组件测试覆盖 capability 门控与错误 |
| Run 事件流/历史 | 🟡（API/domain/client/UI） | event cursor、SSE stream、attempt lineage APIs；前端 `runtime-team-run-timeline.tsx` 使用游标读取，SSE 可用时优先流式追加，断线/能力缺失时回退轮询；没有独立 `/history` 聚合端点，`run_history` 当前与事件游标/attempt 读取同源 |
| Review Gate / 结构化 verdict / bounded rework | 🟡（API/domain/client/UI） | migration 37 `team_run_gates`；`team_plan.go` 生成独立 `review_gate` task 并校验 reviewer 独立性；`task_outcome_contract.go` 接收 verdict/findings/evidence；`team_run_gate_sqlite.go` 实现 approved/blocked/changes_requested、review task 无 verdict 失败、fix 失败/依赖失败关闭 gate、fix/review cycle、max-fix 与 dynamic-task 上限；failed gate 会阻止全部 task done 被误报为 done；`GET /team-runs/{id}/gates`、前端 gate client/type 和只读 `runtime-team-run-gates-panel.tsx` 已接入；浏览器 E2E 和独立 reviewer 身份认证层仍未完成 |
| Route preview（产品 Run） | 🟡 条件可用 | Runtime API 注入与 legacy Team 共用的 `TaskRouteResolver`；基于 Run snapshot projection 返回 capability、route/fallback/warning/error 明细，preflight 不改 Run snapshot/status。无 resolver 的兼容 store 仍 unsupported；这是时点预览，不会冻结/预留之后执行的路由。 |
| Artifact download/retention | 🟡（后端/API/UI 主路径） | migration 39 `team_run_artifacts`；owner/workspace scoped upload/list/download/delete/prune；内容存 `<ArtifactRoot>/team-runs/<run_id>/<artifact_id>`，SHA-256/bytes/幂等 digest/retention tombstone 持久化；TaskOutcome `result_ref` 可绑定已登记 artifact；`GET /team-runs/{id}/artifacts`、download、DELETE、prune 和 Run UI artifact panel 已接入 | 内容根默认只从 file-backed Team store 派生，纯 memory/DSN-only 默认保持 `unsupported`；上传使用 owner/workspace 身份，未实现独立 worker upload token；retention 由 create/list/start/prune 的 bounded sweep 驱动，无后台 ticker；terminal Run 过期证据可清理，draft/active/paused Run 保留；浏览器 E2E 未执行 |
| Attempt lineage | ✅（API/domain/UI） | retry/replan lineage + attempts API；task attempt 历史由 events 重建；前端 `runtime-team-run-attempts-panel.tsx` 展示 attempt 链、状态、phase、plan edit revision 和 execution snapshot 引用 |
| Budget hard stop | 🟡（后端/API/UI 主路径） | migration 38 新增 `team_run_usage` / `team_run_budget_state`；token/tool/wall 上限来自冻结 effective settings；agent result → SessionResult → TaskRunResult 传播 usage/tool calls/duration；Orchestrator dispatch 前检查并失败未启动任务，Runner 注入剩余 token/tool/wall 与绝对 deadline；`GET /team-runs/{id}/budget` 和 `runtime-team-run-budget-panel.tsx` 展示 limits/used/remaining/exhausted；`team_run_budget_sqlite_test.go`、`team_run_budget_handlers_test.go`、Runner/agent/UI 测试覆盖 | 并行任务在耗尽前同时启动时，token/tool 聚合仍可能短暂超出上限；usage 仅在任务终态落账，不是逐 tool/token 的实时共享 meter；wall elapsed 当前从 Start 到 terminal/now 计算，包含 pause 时长；browser E2E 未执行 |
| Web Team UI | 🟡 | 目录、详情、roster、task queue、timeline、mailbox、path claims、summary、preflight、Run 监控和 Team Studio 已存在；Run 监控已接入 route preview 明细、Plan JSON 编辑、lifecycle controls、事件时间线、budget meter、artifact panel、gate panel 和 attempt 链；Workflow editor/facade 主路径支持 create/update/publish/archive/clone，Blueprint editor 主路径支持 create/update/validate/publish/archive（没有 Blueprint clone/compose 路由）；两者均有 CAS、finding 定位和 capability 门控的聚焦覆盖；浏览器完整多成员/多阶段流程仍未验证。 |
| Chat available_teams directory | ✅（runtime API / 本地 CLI） | `runtimeapi/team_directory_context.go` 与 `cmd/aicli/commands/chat_team_directory.go` 基于可信 Team 身份读取已发布 Blueprint，最多 10 条；JSON data-only request prefix，不进入 durable transcript；无可信 workspace identity 或能力接口不可用时 fail-closed omission。 |
| 本地回环 Team 身份回退 | ✅ | 当前工作树 `team_authorization.go` + `team_authorization_local_identity_test.go`；远程仍 fail-closed |
| 默认 server 配置直接运行 Team | ⚠️ | 仓库示例 `defaultPersistence: memory`；必须显式配置 durable Team/AgentControl 路径并重启宿主 |
| 同一 session 并发执行多个 Team task | ✅ | Orchestrator 按 session 去重选择，SQLite 普通与 path-claim 两条 claim 路径均在事务中阻止跨 teammate/跨 Team 重复 claim；`running` 和可续租的 `reclaim_pending` 都占用 session，不同 session 保持并行。Roster 中多个 teammate 绑定同一 session 仍由 preflight blocker 明确报出。 |
| Chat 与 runtime-server 两套 host lifecycle 适配 | 🟡 | 核心 supervisor/orchestrator 共享，但 host adapter 与 desired-team/cleanup 逻辑仍有重复，需持续收敛 |

### 6.3 验证记录

本轮已执行的验证：

| 命令 | 结果 |
| --- | --- |
| `go test ./internal/team -run 'TestTeamRunPlanFrozenProfileFeedsPreviewAndTeammateExecution|TestSQLiteStoreReadAfterCloseBeforeFirstOpenReturnsClosed|TestSQLiteStoreOperationsAreSafeWhileStoreCloses|TestPopulateTeamExecutionPromptSnapshotHandlesClosedStore' -count=1` | ✅ ok（约 0.36s） |
| `go test -race ./internal/team -run 'TestSQLiteStore(ReadAfterCloseBeforeFirstOpenReturnsClosed|OperationsAreSafeWhileStoreCloses|PopulateTeamExecutionPromptSnapshotHandlesClosedStore)|TestTeamRunPlanFrozenProfileFeedsPreviewAndTeammateExecution' -count=1` | ✅ ok（约 2.55s） |
| `go vet ./internal/team` | ✅ ok |
| `go test ./internal/api/runtimeapi -count=1` | ✅ ok（约 312.9s） |
| `go test ./internal/toolbroker -count=1` | ✅ ok（约 36.0s） |
| `go test ./internal/team -count=1`（本轮新增 candidate/lifecycle/plan edit/effective settings） | ✅ ok（约 9.1s） |
| `go test ./internal/api/runtimeapi -count=1`（本轮新增 plan/lifecycle/event/effective settings API） | ✅ ok（约 261.6s） |
| `go test ./internal/team -run 'TestTeamRunGate|TestCompileTeamPlan|TestValidateTeamPlanJSON' -count=1` | ✅ ok（Review Gate state machine、review task compile、reviewer independence、limits） |
| `go test ./internal/api/runtimeapi -run 'TestTeamRunGateAPI|TestTeamRunPlanAPI' -count=1` | ✅ ok（gate 只读 API、owner/workspace scope、capability） |
| `go test ./internal/team -count=1 -timeout=120s` | ✅ ok（published directory projection、scope filtering、10-entry/text bound、prompt data escaping；约 16.7s） |
| `go test ./internal/api/runtimeapi -run 'TestAvailableTeamDirectoryForAgentChat|TestBuildAgentContextMessagesIncludesAvailableTeams' -count=1 -timeout=120s` | ✅ ok（可信 owner/workspace 来源、request context 注入与历史剥离；约 0.4s） |
| `go test ./cmd/aicli/commands -run 'TestBuildLocalAvailableTeamsTurnMessageUsesLocalProductScope' -count=1 -timeout=120s` | ✅ ok（本地 actor 每轮目录注入；约 0.3s） |
| 本轮全量 `go test ./internal/api/runtimeapi -count=1` | ✅ 最终 ok（约 252.8s）；首次运行出现既有 `TestRecoverAgentChildCompletionsReplaysAndRebinds` 抖动，该测试单独重跑和随后全量重跑均通过，仍不能断言不存在 flaky test |
| Frontend：本轮 targeted `team-run-plan` + `team-run-lifecycle`（含 gate client）共 9 个测试 | ✅ 通过；此前基线有 9 个 Team/API Vitest 文件、69 个测试通过 |
| `go test ./internal/team ./internal/agent ./internal/chat -count=1`（budget usage / runner / terminal） | ✅ ok（约 10.2s / 20.5s / 36.2s） |
| `go test ./internal/api/runtimeapi -count=1`（budget API + capability） | ✅ ok（约 251.0s） |
| `go test ./internal/team -run 'TestTeamRun(PreflightBlocksMissingSession|StartRejectsMissingSession|PreflightAllowsLiveSession)' -count=1` | ✅ ok；覆盖 Product Run 缺失/存活 session 的 preflight 与 Start 边界 |
| `go test -race ./internal/team -run 'TestTeamRun(PreflightBlocksMissingSession|StartRejectsMissingSession|PreflightAllowsLiveSession)' -count=1` | ✅ ok |
| `go test ./internal/api/runtimeapi -run 'TeamProduct|TeamRun|SessionLiveness|Compatibility' -count=1` | ✅ ok；覆盖无 SessionManager/storage 时 capability 降级、可查询 storage 时 supported、读取错误 fail-closed |
| `go vet ./internal/team ./internal/agent ./internal/chat ./internal/api/runtimeapi` | ✅ ok |
| Frontend：`npm test -- --run src/api/runtime src/components/workspace/runtime-teams` | ✅ 62 个文件 / 565 个测试通过；新增 budget panel/client、Run controls、Plan JSON editor、timeline/SSE fallback、gate、attempt 测试 |
| `node scripts/verify-frontend-i18n.ts` | ✅ i18n shape 校验通过（1150 个文件） |
| `npx eslint <changed Team/Run files>` | ✅ 通过 |
| `npm run build` | ✅ 通过；有 chunk-size / dynamic-import 警告 |
| `go test ./internal/team -count=1`（Wave 6 artifact） | ✅ ok（约 9.9s）；覆盖 upload/download/idempotency/scope/size/quota/path containment/retention/tombstone/result_ref/reopen |
| `go test ./internal/api/runtimeapi -count=1`（Wave 6 artifact） | ✅ ok（约 268.7s）；覆盖 artifact multipart API、download headers、scope、capability、DELETE/prune |
| `go vet ./internal/team ./internal/api/runtimeapi`（Wave 6） | ✅ ok |
| Frontend：`npm test -- --run src/api/runtime src/components/workspace/runtime-teams`（Wave 6） | ✅ 64 个文件 / 577 个测试通过；新增 artifact client + panel 测试 |
| `node scripts/verify-frontend-i18n.ts`（Wave 6） | ✅ i18n shape 校验通过（1152 个文件） |
| `npx eslint <changed artifact files>`（Wave 6） | ✅ 通过 |
| `npm run build`（Wave 6） | ✅ 通过；保留既有 chunk-size / ineffective-dynamic-import 警告 |
| `npm run verify:lines`（Wave 6 历史记录） | ❌ 当时仍有 9 个历史/既有 >500 非空行文件；新增 artifact panel/sections/utils/test 均低于 500 行。该结果已由后续 helper split/recheck 更新，不能作为当前工作树结果 |

此前 runtimeapi product preflight 中把“没有可路由任务”断言为
`disabled` 的旧测试已同步到当前语义：没有可尝试的任务时为
`not_requested`，resolver 明确禁用某个任务时才为 `disabled`。以上验证没有覆盖
整个仓库，也没有重新执行浏览器完整 E2E，因此不能据此声称“全仓库/全链路全部通过”。

当前工作树的后续复核结果（源码、测试与文档编辑均未覆盖整个仓库）：

| 命令 | 最近一次结果 |
| --- | --- |
| `go test ./internal/team ./internal/api/runtimeapi -count=1` | ✅ `internal/team`（12.767s）与 `internal/api/runtimeapi`（329.221s）均通过 |
| `cd frontend && npm test -- --run src/api/runtime src/components/workspace/runtime-teams` | ✅ 74 个文件 / 605 个测试通过 |
| `cd frontend && npx tsc -b --pretty false` | ✅ 通过 |
| `cd frontend && npm run build` | ✅ 通过；保留既有 chunk-size / ineffective-dynamic-import 警告 |
| `cd frontend && npm run lint:i18n` | ✅ 通过（scanned=1203，violations=0） |
| `cd frontend && npm run verify:lines` | ✅ 通过（扫描 1772 个 `.ts/.tsx`，0 个超过 500 非空行） |
| `cd frontend && npm run lint` | ✅ 退出码 0；ESLint 0 errors / 1 existing warning，后续 i18n、backup、max-lines、message-token 检查通过 |
| `cd frontend && npm test -- --run src/components/workspace/runtime-teams/team-workflow-editor-state.test.ts src/components/workspace/runtime-teams/team-workflow-editor-panel.test.tsx` | ✅ 2 个文件 / 12 个测试通过（本轮 lint 修复后的回归） |
| `git diff --check` | ✅ 通过；Git 仅提示一个现有 CRLF 文件将被规范化 |
| `cd backend && go test ./internal/team -run 'Test(SQLiteStore(ClaimTaskKeepsSessionReservedDuringReclaimGrace|ConcurrentClaimsShareOneRuntimeSession|PathClaimsSerializeTasksSharingRuntimeSession|ClaimTaskWithPathClaims|ClaimTaskDoesNotRequireLegacyTaskMirror)|SQLiteOwnerFencedClaimChecksLeaseAtCommitBoundary|Orchestrator(Serializes|KeepsDistinct|ClaimReadyTasks)|PreflightDuplicateRuntimeSession)' -count=1` | ✅ ok；覆盖普通/path-claim 与 owner-fenced guard、并发 claim、reclaim grace、跨 Team 串行、不同 session 并行与 preflight |
| `cd backend && go test -race ./internal/team -run 'Test(SQLiteStore(ClaimTaskKeepsSessionReservedDuringReclaimGrace|ConcurrentClaimsShareOneRuntimeSession|PathClaimsSerializeTasksSharingRuntimeSession)|Orchestrator(Serializes|KeepsDistinct))' -count=1` | ✅ ok；GAP-E targeted race 子集 |
| `git diff --check -- backend/internal/team/orchestrator.go backend/internal/team/orchestrator_test.go backend/internal/team/preflight_test.go backend/internal/team/sqlite_store.go backend/internal/team/sqlite_store_test.go backend/internal/team/path_claims_test.go docs/architecture/team-architecture.md` | ✅ ok |

### 6.3.1 2026-12-05 统一内核清理（v2）复核

| 命令 | 结果 |
| --- | --- |
| `go build ./internal/... ./cmd/aicli/...` | ✅ |
| `go test ./internal/team ./internal/api/runtimeapi ./internal/toolbroker ./internal/agent ./internal/policy ./internal/toolregistry ./cmd/aicli/commands -count=1` | ✅ 全部通过（runtimeapi ≈352s，aicli ≈189s） |
| `go vet ./internal/team ./internal/api/runtimeapi ./internal/toolbroker ./internal/agent ./internal/policy ./internal/toolregistry ./cmd/aicli/commands` | ✅ |
| `cd frontend && npx tsc -b --force` | ✅ |
| `cd frontend && npx vitest run src/components/workspace/runtime-teams src/api/runtime` | ✅ 69 文件 / 579 测试 |
| `cd frontend && npm run lint:i18n && npm run build && npm run verify:lines` | ✅ i18n 0 violations；build 通过；0 个 >500 非空行 |
| `git diff --check` | ✅ 仅 CRLF 规范化提示 |

本轮清理的机器判据：

- `rg "team_spawn" backend frontend -g "!*_test*"` → 0；
- `rg "team_view=teams" frontend/src` → 0；
- `rg "teamrun_" frontend/src -g "!*test*"` → 0；
- `spawn_team` 仅作为内部 workflow/analytics 稳定键保留，不再对应任何工具或入口。

未完成项：legacy `/api/runtime/teams/*` 写路由与 `pkg/skillsapi` 对应 client 方法仍注册（前端/CLI 已无调用方），列为后续独立删除；浏览器 E2E 与真实 provider 端到端验收未在本轮执行；`team_runs.compatibility_mode` 列保留用于旧数据读取，但已不对外暴露。

此外，2026-11-26 的实测评审记录了以下端到端证据（本文未重新执行）：

- Team Run `trun_484c3d6986ad47c3a7c0424a1e01c095` 从 definition → draft → preflight → start → worker 执行 → `done/terminal/summary_state=ready` 完整跑通。
- 依赖阻塞与释放：上游 task `done` 后下游 task 自动 `ready`。
- 无效 session 在 preflight 阶段被 `teammate_session_missing` 拦截（GAP-C 修复）。
- 同名 teammate 跨 Team 的静默迁移已改为 409 冲突（GAP-B 修复）。
- Run draft 删除与 Definition archive 端点已补齐（GAP-G 修复）。

本轮未执行浏览器 E2E 或全仓库 Go 测试；frontend 全量 lint 已执行并以退出码 0
完成，但仍有一个既有 hook dependency warning。
此前记录的 `npm run verify:lines` 失败已被后续 session-agent helper split 和当前复核关闭；
仍不能据此声称完成浏览器 E2E、全仓库 Go 测试或生产验证。

### 6.4 验证与运行边界（不计产品功能缺口）

本节不再维护第二份缺口/优先级清单。浏览器 E2E、Release Gate、全量回归证据、默认 durable store 与生产部署属于验证或运行环境边界；它们不会增加 §6.2 的产品功能主线数量。GAP-E 的同 session 调度串行已在 §6.2 收敛；AI Team Composer/Product AI planner（已有纯契约切片，但运行时产品能力未闭环）与 Team-scoped Memory 仍是待实现的独立产品主线。

## 7. Team 与普通 subagent 的功能区别

> 本节中的“普通 subagent”严格指 `subagent_spawn` 创建的 child session。`subagent_spawn_batch` 是独立的批量 child 机制，`Fan-out` 是多个独立运行单元，二者都不是 Team Run 的别名。

### 7.1 核心区别一句话

- **subagent**：把一件边界清楚的子任务交给一个 child session；父 agent 负责监督、汇总和结束。
- **Team**：围绕一个共同目标，把 work 拆成持久化 task graph，由 Team orchestrator 调度多个 teammate，并通过 mailbox、依赖、path claim、outcome 和 final summary 统一收敛。

“有多个 agent”不是 Team 的充分条件；Team 也可以只有一个 teammate、一个 task。**是否需要共享 task 状态、依赖、交接、协作消息和持久化结果**才是分界线。

### 7.2 对象与生命周期对比

| 维度 | 普通 subagent（`subagent_spawn`） | Team（Team Run / legacy 投影） |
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
| `team_run_create` / `team_run_start` / `team_run_status` / `team_wait` / `team_send` / `team_mailbox` / `team_task_spec` / `team_task_context` / `team_task_report` / `team_task_block` | active Team run / teammate | `team_*` 工具在没有 active Team run 时不会出现在工具面；Team 结果不通过 child-session wait 读取 |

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
  → team_run_create / team_run_start（Team Run）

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
