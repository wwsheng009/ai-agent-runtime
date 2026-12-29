# Team 功能架构与实施状态

> 状态：当前架构基线（current baseline）
> 核对日期：2026-12-26
> 范围：`backend/internal/team`、`backend/internal/runtimehost`、`backend/internal/api/runtimeapi`、`backend/internal/toolbroker`、`backend/cmd/aicli`、前端 Team 相关界面
> 结论：Team 执行内核已落地；产品能力及限制见 §6.2，操作步骤见[用户指南](../user-guide/team.md)。

## 0. 一句话结论

**Team 是产品/协作域，TeamRun 是一次执行，Task 是 Run 拥有的工作项。** `TeamTemplate` 描述可复用的成员角色和可选工作流；创建 Run 后，Plan 进入 Run snapshot；Start 冻结该 snapshot，并为同一 Run 建立 `RunWorker`、运行时 Task graph 和事件。Team orchestrator 才是任务 ready/claim/调度的执行权威。

这里的 Task 不是一个与 Team 平级的通用产品。`TeamPlanTask` 是计划输入，`team.Task` 是运行时工作项，`agentcontrol.TaskRecord` 是共享协议形状；Team 的当前实现把运行时任务写在 `agent_control_task_records`，并通过 `AgentControlTaskRegistry` 接入 AgentControl。其他包里的 subagent batch task、schedule task 也不属于这张 Team task graph。

API、CLI、Tool Broker 和 Web 是入口、宿主或观察面，不另建一套执行真相。Team store 持久化 Run-owned 状态；宿主提供 Session 创建/执行连接及各自的生命周期接线。运行结果要分别看 Run 状态、Task 状态、summary 状态和可用正文。

主执行链是：**发布模板 → 创建并编辑 Run draft → Preflight → Start 冻结 snapshot → Orchestrator 调度 Task → WorkerRunner 执行绑定的 Session → outcome 与 Run summary 收敛**。模板/计划配置、运行状态和执行容器各有边界，但同一 Run 只有一份执行状态。

- TeamTemplate 内嵌 `RoleSpec` 与可选 workflow；workflow 在创建 Run 时编译进 Run snapshot，不另设 Profile、Workflow 或 Plan registry。
- Run 控制、事件、attempt、Review Gate、预算与 artifact 已接入产品主路径；能力状态和验证证据集中见 §6，不在概览重复展开。
- **Start 不等于 worker 已开始执行**：宿主仍需提供 Session 执行服务；持久化配置决定重启恢复与跨进程接管能力（§5.2）。
- Team Run 与普通 subagent 是不同产品模式，分别使用 `team_wait` 与 `subagent_wait`，身份和生命周期不可互换。

### 0.1 简化判断

当前核心模型是合理且已明显减法，但还不能称为“最小架构”。复杂度主要来自真实且不同的生命周期约束，而非需要继续增加领域对象：

| 边界 | 判断 | 原因 |
| --- | --- | --- |
| `TeamTemplate` → `TeamRun` | 保留 | 一个可复用定义、一次冻结执行；Plan 收在 Run snapshot，不另建 registry。 |
| `Task` / `RunWorker` / Session | 保留 | Task 是调度状态，Worker 是 Run 内执行身份，Session 是宿主运行容器；三者不能合并成一个状态对象。 |
| Supervisor / Orchestrator / WorkerRunner | 保留但不扩层 | 分别负责 Run loop 存活、任务 claim/调度、单任务 Session 执行；它们是机制边界，不是额外产品实体。 |
| API / CLI 宿主 | 共用 Run 监督、恢复与清理 | `runtimehost` 装配 Supervisor 并回放终态，Orchestrator 持租约恢复 Worker。各宿主提供会话作用域、等待与投递能力。 |
| AgentControl Task registry | 保留为协议适配 | 它读写同一份 Task 主数据；不要再加一套 Task 表或第二个调度器。 |

因此答案是：**领域架构方向正确；执行真相已收敛到 Run。剩余复杂度应通过减少重复 host glue、退役无消费者旧入口和删除不安全回退来降低，而不是再增加抽象层。**

## 1. 证据范围与相关文档

以下设计、计划和评审用于追溯背景：

| 文档 | 作用 | 不能替代本文的原因 |
| --- | --- | --- |
| `docs/multi-agents/teams/design/team1.md` ～ `team9.md` | Team/多智能体方向的设计思想与分阶段设计 | 设计意图，不等于当前实现；部分内容早于现有代码 |
| `docs/multi-agents/teams/plan/multi-agent-processing-chain.md` | 处理链与触发方式分析 | 偏运行链说明，未形成当前对象模型、状态边界和完整实施矩阵 |
| `docs/plan/team-product-closure-and-usage-plan-20261122.md` | 产品闭环、入口、TUI/Web 使用方案 | 产品计划，包含大量“建议能力”，不能当作已实现事实 |
| `docs/implementation/team-product-closure-implementation-plan-20261122.md` | 目标调用链、能力矩阵和改造方向 | 实施计划；本文用它核对“计划 vs 当前代码”，但不把计划状态写成现状 |
| `docs/review/team-feature-usage-and-gap-review-20261126.md` | 2026-11-26 的真实 UI/API/运行态审查与修复记录 | 时间点评审；需要与当前工作树和源码再次对齐 |
| `docs/skill_runtime/team_task_outcome_contract.md` | Task outcome 的规范契约 | 只覆盖 outcome 子域，不覆盖 Team 整体架构 |
| `docs/multi-agents/agents/design/current.md` | 多代理总体方向 | 同时覆盖 child agent 与 Team，粒度较粗 |

> 实施状态按当前工作树的源码、路由和测试核对。历史评审及端到端记录仅说明当时的环境与结果，不等同于本轮回归。

## 2. 对象模型：Template、Run、Worker、Task 与 Session

运行时执行身份是 Team Run ID。`RunRecord` / `RunWorker` 是 scheduler 视图，不是独立于产品 Run 的 Team / Teammate 资源；模板、执行身份与 Session 容器不可混为一谈。

| 对象 | 产品含义 | 当前持久化 | 当前权威来源 |
| --- | --- | --- | --- |
| `TeamTemplate` | 可编辑的团队模板记录（TeamTemplateConfig 内嵌 RoleSpec 与可选 workflow）；不等于一次执行 | `team_templates` | 产品 API |
| `TeamTemplateVersion` | 已发布的不可变模板 revision；发布时冻结完整 config、内嵌 RoleSpec 与内嵌 workflow 配置 | `team_template_versions` | 发布 revision |
| `TeamProfile` / `TeamProfileVersion` | 已删除；角色统一为 Team Template 内嵌 `RoleSpec`，静态预设与文件 Agent Definition 只作为复制来源 | 无（migration 47 删除旧表） | Team Template revision |
| `TeamWorkflowConfig` | 模板中的可选流程定义（阶段、task templates、gate、limits）；不是 AgentControl 的 workflow discriminator | `team_template_versions.config_json` 内嵌 | Team Template revision |
| `TeamPlanTask` / Run-scoped Plan | Run 的计划输入与任务依赖/成员分配；Plan 进入 Run snapshot，不是运行时 Task 行 | `team_runs.config_snapshot_json` | Run snapshot |
| `TeamRun` | 一次执行及其配置快照、Plan 与整体生命周期；拥有 worker/task/event 等运行时子状态 | `team_runs` + Run-scoped tables | 产品 API；终态直接落在同一 Run 行 |
| `RunRecord` | scheduler/orchestrator 消费的 TeamRun 运行时视图（状态、lead、并发上限、snapshot checksum）；从同一 `team_runs` 行与 Run snapshot 派生，不是独立资源或第二真相 | 由 `team_runs` 派生 | `SQLiteStore.GetRun/ListRuns` |
| `RunWorker` | TeamRun 拥有的逻辑 worker；`session_id` 是执行容器绑定 | `team_run_workers`（`run_id` 外键语义） | Run store |
| Worker Session | 真正承载 RunWorker 执行的 session actor | sessions/session runtime | session 子系统 |
| `team.Task` | 本次 Run 的可调度工作项：goal、assignee、依赖、读写路径、attempt、lease 与结果 | `agent_control_task_records`；Team SQLite 当前主数据 | Team store / Team task adapter |
| `agentcontrol.TaskRecord` | 面向 AgentControl consumers 的 Task 协议/read model；由 Team adapter 从同一 Task 行映射，不是第二份任务实体 | 与 `team.Task` 使用同一 `agent_control_task_records` 行，不重复存储 | `AgentControlTaskRegistry` |
| `TaskOutcome` | task 执行报告/转换输入（done、failed、blocked、handoff）；最终影响 Task 状态并写事件/协作消息 | Task 行 + Run event/mailbox | outcome apply 层 |
| `TeamEvent` | task/team 生命周期事件与 cursor | `team_run_events`（`run_id`） | Run store |
| `MailMessage` / `MailReceipt` | teammate、lead、orchestrator 之间的协作消息与确认 | mailbox 相关表 | Team store |
| `PathClaim` | 任务对文件/目录的读写占用与租约 | path claim 相关表 | `PathClaimManager` |
| `FinalSummary` | 终态 Run 的统一总结 | 终态字段 + `team.summary` event | terminal reconciliation |

### 2.1 产品对象与执行对象的关系

当前生产路径不是“产品 Run 再创建另一支运行时 Team”，而是同一个 Run 的配置与执行两个视图：

```text
TeamTemplate
    └─ TeamRun draft（working snapshot，内嵌可编辑 Plan）
            └─ StartTeamRun
                    └─ Run snapshot freeze（draft → active，禁止后续编辑）
                            └─ 以 Run ID 写入运行时执行状态（team_runs + team_run_workers + tasks + events）
                            └─ 现有 orchestrator / runner / AgentControl task graph 执行
                                    └─ 终态回写 TeamRun
```

两个关键事实：

1. **`TeamRun` 仍由既有 orchestrator 执行，但不再投影为另一套 Team/Teammate 对象**。`StartTeamRun` 以 Run ID 在 `team_runs` / `team_run_workers` / task / event 中直接落运行时状态；旧 `teams` / `teammates` 物理表与对应 Go 领域类型、Store CRUD 名称已删除/改名。scheduler 侧使用 `RunRecord` / `RunWorker`，仍有共享服务边界与少量 `team_id` 协议字段待继续收敛。
2. **`team_run_start` 返回的 `team_id` 就是 Run ID**。start 结果的 metadata 携带 `team_id`（与 `run_id` 相同）与 `event_seq`（事件游标起点），用于绑定 ActiveTeam；不再存在 `teamrun_<run_id>` 前缀或 `legacy_team_id` 字段。migration 49 会把旧数据重映射到 Run ID 并删除持久化列；`team_runs.compatibility_mode` 列与 Go 字段已由 migration 54 彻底删除，不在运行时或响应中保留。

产品执行资源是 `TeamRun` 与 `GET /team-runs/{id}/tasks|workers`（响应以 `run_id` 标识作用域，不暴露 `legacy_team_id`）。`RunRecord` 从同一条 `team_runs` 行派生；`TeamRunLifecycleSynchronizer` 补齐的是该行的 terminal phase、summary state 与 event high-water，而不是同步两个 Run/Team 主实体。另有 `/agent-control/tasks` 低层控制面操作同一任务数据，不能把它遗漏成“只有 Run API”。legacy `/api/runtime/teams/*` HTTP 路由与 `pkg/skillsapi` 对应 client 方法已删除。

### 2.2 Team Template、Plan 与 Run 的冻结边界

这些对象不是同一个层级，冻结发生在不同阶段：

1. **`TeamTemplate`** 是产品配置的 schema 来源。发布时，`TeamTemplateVersion` 将成员的稳定 `MemberKey`、内嵌 `RoleSpec`、内嵌可选 `workflow` 配置与 canonical hash 一起冻结；不存在独立 Profile/Workflow registry，之后的草稿修改不会改变 published revision。
2. **Plan** 不再是独立 registry。内嵌 `workflow` 的已发布模板在创建 Run 时由纯编译器校验内嵌配置并生成任务图，连同 Template revision 元数据、内嵌 workflow 快照、canonical Plan config 和 content hash 一起写入 Run snapshot；未内嵌 workflow 时仍可走 goal-driven 路径。
3. **从模板创建 Run**：目录/工具用 `template_key` 或 `template_id` + version，API 用 `template_id` + `expected_template_version`，另传 goal。当前版本必须已发布且未归档。两种规划模式都从不可变版本读取配置，校验内容哈希，冻结 `template_revision_id`、`template_content_hash` 和模板配置。Workflow 直接编译计划；`goal_driven` 先创建无计划的草稿，之后再应用计划。历史 goal-driven 草稿若两项版本标识都缺失，仍可读取。
4. **编辑草稿**：`GET /team-runs/{id}/plan` 直接读取 Run snapshot 内的 Plan；`PUT` 以同一个 `TeamRun.version` 做 CAS，把新计划写回该 Run snapshot 并递增版本。计划来自 Run 内编译（`compiled`）或手工/Lead 提案应用（`manual`），不再有独立 `PlanEdit` 表或第二套计划版本，见 §4.2。
5. **启动**：若需补齐会话绑定，先单独写回；随后启动事务检查幂等、版本和状态，把 Run 从 draft 转为 active 从而冻结同一份 Run snapshot，并在同一 Run ID 下构建校验 `team_run_workers` 和 task 状态。稳定 `MemberKey` 连接冻结的角色快照与 Run 成员；不存在第二份 `ExecutionSnapshot` 业务表或独立 Team 执行表。

以内嵌 Workflow 的 Team Template 为例：

```text
TeamTemplateConfig（内嵌 RoleSpec + 可选 workflow）
    └─ published TeamTemplateVersion（冻结完整 config、角色与内嵌 workflow）
            └─ embedded workflow compile directly into Run snapshot（任务图 + 来源快照 + runtime bindings）
                    └─ Run-scoped plan edits（CAS）
                            └─ runtime execution state keyed by Run ID
```

### 2.3 Team 与 Task 的领域边界

Task 是 TeamRun 内的工作项，不是与 Team 并列的产品根对象。产品级归属链和执行归属链分别是：

```text
TeamTemplate → immutable TeamTemplateVersion → TeamRun
                                              ├─ frozen Run snapshot / PlanTask graph
                                              ├─ RunWorker* → bound Session*
                                              ├─ runtime Task* → assignee RunWorker.ID
                                              └─ Run events / mailbox / path claims / gates / summary
```

| “Task”所指 | 作用和生命周期 | 与 Team Run 的关系 |
| --- | --- | --- |
| `TeamPlanTask` | Run snapshot 中的计划定义；用于编译、编辑、依赖和门禁校验 | Start 时投影成 runtime Task；本身不领取租约、不执行 prompt |
| `team.Task` | 可领取、可重试、可被取消/阻塞并记录结果的执行工作项 | 由一个 Run 作用域；其 `Assignee` 指向该 Run 的 `RunWorker.ID` |
| `agentcontrol.TaskRecord` / `agentcontrol.Task*Request` | AgentControl 的 workflow-neutral 协议 seam/read model | 当前 in-repo 写/读实现是 `team.AgentControlTaskRegistry`；它只实现 `spawn_team`，并把 scope 的 `TeamID` 字段用于 Team Run ID |
| `subagentbatch.TaskSpec` / `SubagentTaskRecord` | 一个 async batch 中派发到 child session 的任务定义与持久记录，有独立 batch/task 状态和结果记录 | 不进入 Team task graph，不能用 `subagent_wait` 观察 Team Run Task |
| `schedule.Task` | 持久 reminder/automation 记录，绑定原会话或其他 schedule target | 是另一产品域，不由 Team orchestrator 派发 |

`/team-runs/{id}/tasks` 是 owner/workspace-scoped 的 Team Run 任务读取面。`/agent-control/tasks` 是较低层的 AgentControl 控制面路由，但当前实现仍接入 Team adapter；路由名称与 DTO 名称不构成独立通用 Task 产品的证据。

`internal/agentcontrol/task.go` 定义接口和 DTO，不自行调度或拥有 Team task 存储。当前生产实现与调用点落在 Team adapter/Store、Team orchestrator/lease/outcome 及 API/CLI 接线中，未发现独立的非 Team Task graph 实现。AgentControl 的 agent identity 或 mailbox 支持其他 workflow，不能据此推断 Task graph 已支持普通 child/batch。

### 2.4 运行时身份与 Task 归属

- **Run ID** 是本次协作执行作用域。Team Run 产生的运行时 Task、Worker、Run events 均归到同一 Run；历史/共享协议部分仍保留 `TeamID` / `team_id` 命名，不应据此把 TeamTemplate 与 Run 混成一个对象。
- **MemberKey** 是模板成员槽位的稳定键；Run projection 把它映射到本次 Run 的 **RunWorker.ID**。`Task.Assignee` 持久化的是 worker ID，不是 MemberKey、SessionID 或通用 Agent ID。
- **SessionID** 标识真正执行 prompt 的 session actor。RunWorker 是 Run-owned 逻辑执行身份，Session 是其执行容器绑定，二者生命周期和用途不同。
- **Plan task ID**（例如 `phase.task`）属于冻结/编辑的计划图；Start 会依据 Run ID 生成运行时 Task ID。工具 outcome 归属必须落到当前运行时 Task，不把 Plan ID 误当 Task 行 ID。
- Team 适配器里的 `agentcontrol.WorkflowSpawnTeam` 是任务协议的 workflow discriminator；它与 TeamTemplate 内嵌 `TeamWorkflowConfig` 不是同一个“workflow”。

### 2.5 Task 创建、存储与执行准入不是同一件事

| 来源/入口 | 当前生产代码 | 契约与限制 |
| --- | --- | --- |
| 初始任务图 | `StartTeamRun` → `buildTeamRunProjection` → `insertProjectedTaskRecordTx` | 从 Run snapshot 实例化 Task/Worker/依赖；创建草稿或 preflight 不提交执行 Task 行 |
| Review Gate 返工 | `createGateReworkTx` → `projectGateRework` | 在同一个 Run 创建 fix/review 任务；受冻结 reviewer、scope、cycle、max_tasks、max_dynamic_tasks 限制，不改原 Plan |
| 阻塞 outcome / replan | `ApplyBlockedTaskOutcome` → 产品 Run ID 判定 → outcome | `trun_` 产品 Run 保持冻结任务图，不调用 LeadPlanner 追加任务；内部 runtime Run 可沿用自己的 task-graph replan |
| AgentControl Task HTTP 写入 | `CreateAgentControlTask` handler → Team adapter → Team SQLite | 内部 runtime Run 可创建任务；`trun_` 产品 Run 的 Task/Dependency 写入拒绝，以免绕过冻结 Plan；不作为产品动态任务入口 |

**产品 Run 的冻结 Plan 与执行准入使用同一任务图。** `ApplyBlockedTaskOutcome` 对 `trun_` Run 只应用 blocked/handoff、通知协作者，并返回明确的 replan 不可用原因；它不会调用 `LeadPlanner` 或写入未投影的 follow-up Task。`composeTeamRunExecutionPrompt` 继续只接受初始投影任务，或 `gateReworkPromptTask` 验证过的当前门禁返工任务。Gate rework 是唯一受控的同 Run 动态任务路径。

产品 Run 遇阻后的恢复走 Run 生命周期：暂停后使用 `ReplanTeamRun` 创建新的 draft attempt，在 draft 中通过提案/CAS 修订 Plan，再 preflight/start。内部 runtime Run 没有产品级冻结 Plan，可保留 `LeadPlanner.ReplanOnFailureWithVersion` 对其 task graph 的原子追加；该路径不适用于 `trun_` 产品 Run。

源码证据：`team_run_start.go:StartTeamRun/buildTeamRunProjection`、`team_run_gate_sqlite.go:createGateReworkTx/projectGateRework`、`task_outcome_apply.go:ApplyBlockedTaskOutcome`、`team_run_execution_prompt.go:composeTeamRunExecutionPrompt/gateReworkPromptTask`、`team_run_lifecycle_sqlite.go:ReplanTeamRun`。

## 3. 总体架构

```mermaid
flowchart TB
  subgraph Entry["入口与观察"]
    Web["Web / HTTP client"]
    API["Runtime API<br/>Template / Run / Task handlers"]
    Tool["Tool Broker<br/>产品工具 / 成员协作工具"]
  end

  subgraph Product["Team 产品域"]
    Catalog["Template draft / published revision<br/>内嵌 RoleSpec + 可选 Workflow"]
    Run["TeamRun<br/>draft snapshot + Plan / Start / lifecycle"]
    Admission["preflight / version / snapshot freeze"]
  end

  subgraph Host["API / CLI 各自的宿主适配"]
    Lifecycle["desired runs / owner check / events / cleanup"]
    Supervisor["共享 RunSupervisor<br/>循环存活 / 重启退避"]
    Client["Session provisioner / TaskTriggerClient"]
  end

  subgraph Execution["Team 执行与协作"]
    Orchestrator["Orchestrator<br/>持 owner lease / ready / select / claim"]
    Registry["Team AgentControlTaskRegistry<br/>同一 Task 的读写协议适配"]
    Runner["WorkerRunner<br/>冻结 prompt / route / heartbeat"]
    Outcome["Task outcome apply<br/>attempt fencing / worker state"]
    Mailbox["Mailbox + receipts"]
    Terminal["Run terminal reconciliation<br/>Gate / Budget / final summary"]
  end

  subgraph Runtime["Session 子系统"]
    Actor["绑定的 Session actor / agent loop<br/>实际执行模型与工具"]
  end

  Store["Team SQLiteStore<br/>Templates / Runs / Workers / Task records<br/>dependencies / events / wake / claims / gates / usage"]
  Web --> API
  API --> Catalog
  Tool --> Run
  Catalog --> Run --> Admission --> Store
  Admission --> Lifecycle
  Lifecycle --> Supervisor --> Orchestrator
  Orchestrator --> Registry --> Store
  API --> Registry
  Orchestrator --> Runner --> Client --> Actor
  Actor --> Tool --> Outcome --> Registry
  Runner --> Outcome
  Runner --> Mailbox --> Store
  Orchestrator --> Terminal --> Store
  Outcome --> Terminal
  Store -. durable events / wake .-> Lifecycle
```

图中按职责画层，不代表每层都有独立进程、服务或数据库。Template 与 Run/task 主数据由同一 Team Store 承载；AgentControl 的 agent identity/mailbox 可有独立存储，但不是第二套 Team task scheduler。`Scheduler.Select` 是 Orchestrator 使用的选人策略，不是另一个执行服务。

### 3.1 分层职责

| 层 | 当前实现 | 责任边界 |
| --- | --- | --- |
| 入口层 | `toolbroker`、`runtimeapi`、`aicli chat`、Web | 收集用户意图、暴露工具/API、消费状态；不实现调度真相 |
| 产品控制面 | Template/Run store、Plan compiler/proposal、preflight、lifecycle commands | 决定配置、冻结输入、Run 控制意图；不是逐任务执行器 |
| 循环监督 | `runsupervisor` + `runtimehost.NewTeamSupervisor` | 扫描 active Run、预检 owner、唤醒与退避重启。Orchestrator 在领取任务前获取持久租约。 |
| 执行面 | orchestrator、scheduler、lease、registry、runner | Orchestrator 负责 ready/claim/选择；Runner 通过宿主连接驱动 Session；registry 操作同一 Task 主数据 |
| Session 执行 | Session actor / agent loop | 接受一次带 Run/Worker/Task 上下文的执行请求，实际调用模型与工具；不自行拥有整个 Team Run |
| 协调面 | mailbox、events、outcome、summary | teammate 协作、事件游标、结构化结果、终态收敛 |
| 持久化 | Team SQLiteStore、Session store、AgentControl identity/mailbox store | Team task 数据不因共享 DTO 变成另一份；Session 与其他控制数据的持久化分别配置 |

### 3.2 入口与工具面

Team 的入口不是单一入口，而是同一执行内核的多个 host：

| 入口 | 典型对象 | 说明 |
| --- | --- | --- |
| `team_run_create` | inert Run draft + preflight | 选择已发布 Team Template；内嵌 Workflow 的模板直接编译计划进入 Run；只建草稿并预检 |
| `team_run_start` | preflighted Run | 需要一次性用户批准；冻结 Run snapshot、以 Run ID 写入运行时执行状态，并返回同值 `team_id` |
| `team_run_status` | Run snapshot | 按 `run_id` 只读查询，可传 `after_seq`；active Run 内也可用 |
| `team_wait` | Team event cursor | 按 `team_id` 或当前绑定观察，可触发终态协调；超时只结束本次观察 |
| `team_send` / `team_mailbox` | mailbox | 在 active Team 内发消息、读 digest；普通 child session 不可用 |
| `team_task_spec` / `team_task_context` | task context | 读取当前任务规格、依赖、mailbox 摘要 |
| `team_task_report` | task outcome | 回写 `done / failed / blocked / handoff`；四种状态统一走同一入口 |
| `team_*` 产品配置工具 | Team Template（内嵌 RoleSpec 与 Workflow） | 使用 `team_<verb>_<object>` 命名；支持 list/read/create/update/publish/validate；可信 owner/workspace 从会话上下文读取 |
| `/api/runtime/team-templates` / `/api/runtime/team-runs` | 产品对象 | Team Template CRUD、Run draft/list/get、preflight、start、delete |
| Web `Runtime Teams` / `Team Studio` | 只读/操作 UI | 目录、详情、roster、任务、事件、mailbox、path claims、结果、预检、Run 监控 |
| `aicli chat` | 本地 actor host | 在 CLI 进程内运行同一套 Team store/orchestrator/lifecycle |

Runtime API 的产品资源端点当前实际按以下边界注册（`/api/runtime` 前缀省略）：

| 资源 | 主要端点 | 语义 |
| --- | --- | --- |
| Team Template | `/team-templates`、`/{id}/validate`、`/{id}/compose`、`/{id}/publish`、`/{id}/versions/{version}` | 模板配置入口（内嵌 RoleSpec 与可选 workflow）；`publish` 生成不可变 `TeamTemplateVersion`；DELETE 是 archive |
| 角色预设 | `/team-role-presets` | 静态只读 RoleSpec 预设目录，仅复制到 Team Template；无 registry/持久化/版本发布。`/team-profiles` 已删除 |
| Plan | Run 内 `/team-runs/{id}/plan`、`/plan/propose` | Plan 属于 Run；内嵌 Workflow 的模板在创建 Run 时编译进入 snapshot；支持 Lead 提案与 CAS 编辑；无独立 `/team-plans` registry |
| Product Run | `/team-runs`、`/{id}/plan`、`/{id}/preflight`、`/{id}/prompt-preview`、`/{id}/start`、`/{id}/{pause,resume,cancel,retry,replan}`、`/{id}/events[/stream]`、`/{id}/attempts` | 创建 draft、draft plan edit、只读预检、snapshot prompt preview、幂等 start/freeze、受控 lifecycle、event cursor/SSE、attempt lineage；只有 draft 可删除 |
| Removed Team HTTP API | 已删除 | `/api/runtime/teams/*` 路由与 `pkg/skillsapi` 对应 client/types 已移除；运行时状态由 Run API 使用 |

`spawn_team` 别名与 `team_spawn` 工具已删除；Team 的唯一入口是 `team_run_create` + `team_run_start`，`team_wait` 仍作为运行观察面保留。

### 3.3 API、CLI 与 runtimehost 的职责

| 边界 | 共同使用的内核 | 仍由各宿主负责 |
| --- | --- | --- |
| Runtime API | Team Store、Orchestrator、WorkerRunner、RunSupervisor、terminal/summary | 可信 owner/workspace、HTTP、SessionHub、事件投影/SSE、会话状态读取与关闭协议 |
| 本地 `aicli chat` | 同一套 Team 内核与生命周期 | 本地 actor、按当前 Lead 会话和 Run 绑定过滤、交互恢复、非交互 drain、历史镜像与收件箱关闭信号 |
| `internal/runtimehost` | 扫描 active Run、租约预检、启动循环、监督事件、终态回放与清理去重 | 宿主注入 Store、Orchestrator、作用域过滤、事件发布及会话操作 |
| Tool Broker | 调用 Team 产品/Task/outcome 服务 | 按 trusted context 区分产品身份与成员 Task 身份；不是因工具名字带 team 就有权改任意 Run/Task |
| Web | 通过 Run API 读取同一数据 | 展示、草稿编辑及显式控制请求、事件 cursor/SSE/轮询；没有独立任务调度状态机 |

API 的 `handlerTeamLifecycleService` 与 CLI 的 `localTeamLifecycleService` 都通过 `runtimehost.NewTeamSupervisor` 配置循环。扫描只读，CLI 额外筛选本会话的 Run。`RunOwnerAllowed` 预检后若另一实例先获得租约，当前循环发布 `team.orchestrator.owner_lease_held` 并等待下次扫描。

`Orchestrator.RunWithWake` 获得租约后调用 `RecoverRunWorkers`。SQLite 在同一写事务内核对 owner、fencing token、有效期和 active 状态。对仍有待执行或执行中任务的产品 Run，复用 Start 的冻结快照投影补回缺失的成员 ID、角色键、能力和会话绑定，保留已有行。仅对 `CreateRun` 创建且名册全空的内部 Run，根据任务 assignee 恢复旧绑定。无指派时按任务数和 `MaxTeammates` 生成成员，避免抢占其他 Run 的 ID。

`ReplayTeamTerminalEvents` 从有限的历史页回放任务和完成事件，另读当前总结。`TerminalWorkerCleanup` 合并同一宿主上同一 Run 的并发清理，等待会话收敛最多 10 秒。`CloseTerminalWorkers` 在等待后复核终态，排除 Lead 和重复会话，交由宿主发送关闭请求。

**Supervisor 监督循环，Orchestrator 调度任务，Session actor 执行一次请求。** 三者不能合并为一个“主 agent 管理所有 worker”的概念；模型 Lead 是规划/协作角色，不拥有 durable owner lease，也不是调度权威。

## 4. 执行链

### 4.0 三组生命周期与两级 attempt

```text
Template：draft --validate/publish--> immutable revision（后续草稿编辑不影响旧 revision）

Run：draft --Start/freeze--> active <---resume--- paused
                              | ----pause---->   |
                              +----cancel--------+--> canceled
                              └─任务/门禁收敛--> done / failed / partially_completed

Task：pending --依赖满足--> ready --claim--> running --outcome--> done / failed
                                            ├─block/handoff--> blocked（非终态）
                                            └─lease 过期--> reclaim_pending --回收--> ready
      cancel 控制可将未终止 Task 转为 cancelled；重试/释放必须走受控 lifecycle
```

图仅表示主路径，不是完整 transition allowlist。`blocked` 和 `reclaim_pending` 都不等于完成；`handoff` 是 outcome/协作意图，不是一个独立 TaskStatus，也不自动证明目标 worker 已接手。Run 终态汇总还要处理依赖失败、忙碌 worker 和 Gate，不能直接把最后一条模型答复当作完成证据。

- **Task attempt**：同一个 runtime Task 的领取/重试次数；lease 与 fencing token 隔离旧 attempt 的迟到结果。
- **Run attempt**：产品 retry/replan 创建新的 Run draft，通过 `RetryOfRunID` / `AttemptNumber` 串联；不是清空旧任务状态再执行原 Run。
- **Summary**：独立的生成/持久化状态。Run terminal 不等于 `summary_state=ready`；取消、失败诊断和降级正文按 §4.6 处理。
- **Worker availability 与 actor 状态**：Task 已通过工具上报后，actor 可能尚未退出；broker 使用 `SkipStateUpdate` 避免过早复用 worker，Runner 回调负责收尾。因此不能由 Task 单个状态字段推断 Session 已停止。

### 4.1 `team_run_create` / `team_run_start`：唯一 Team 入口

1. 创建时提供 `goal` 并选择一种来源（§2.2）。`dry_run` 默认 `true`，传 `false` 会被拒绝，不能绕过审批自动执行。
2. Team Template 自动编译按身份、工作区、会话、轮次、Template 版本与目标去重。同轮换工具调用 ID 仍可复用 Run 草稿；没有轮次时按调用 ID 区分。仅改变路由覆盖会创建不同的 Run。
3. 只有内嵌 Workflow 的 Team Template 的创建请求可指定 `provider`、`model`、`reasoning_effort`，写入 `config.routing_override`。冻结的是覆盖输入，并非模型可用性保证。
4. `team_run_start` 需要 `run_id`、`expected_version` 和单次用户批准。工具结果主体返回 Run，metadata 当前同时含 `run_id`、同值 `team_id` 及 `event_seq`，聊天宿主据此绑定当前 Run；这是工具与宿主接线现状，不是两个运行身份，也不代表所有 HTTP/SSE DTO 都应返回两种字段。旧 `team_spawn` / `spawn_team` 及自动启动路径已删除。

关键语义：**draft 成功 ≠ 已启动**。调用方必须显式 start；start 成功也不等于 worker 已就绪，仍需通过事件/summary 观察持久化状态。

### 4.2 产品 Run：Team Template → draft → preflight → start → 运行时执行

从模板创建的产品路径是：

```text
POST /team-templates
  → 校验并发布当前版本
  → POST /team-runs（形成 working snapshot，状态 draft）
  → GET/PUT /team-runs/{id}/plan（Workflow 可选编辑；goal_driven 启动前必须具备计划；写入使用 CAS）
  → GET /team-runs/{id}/preflight（服务端权威 readiness）
  → POST /team-runs/{id}/start（幂等 + expected_version + freeze Run snapshot）
  → 以 Run ID 写入 team_runs / team_run_workers / tasks / events
  → 现有 orchestrator 执行
  → terminal 事件回写 TeamRun（status/phase/summary_state）
```

Web 模板详情可从当前已发布版本创建草稿，不会自动启动。另有不引用服务端模板的手工入口：Studio 和三步向导提交 `goal + config`。向导为缺少绑定的成员预建 Session；同一弹窗内，响应丢失后原样重试会复用会话和幂等键，明确的 400/422 校验拒绝才回收本次预建的会话。Web 创建没有聊天来源，成功后通过 `team_scope=workspace` 和 `team_run_id` 切到工作区并选中新草稿，不伪造 `source_session_id`。Prompt Preview 从 schema 6 的 `config_snapshot.config` 读取成员和任务。

CLI 中断、交互恢复及空团队恢复对产品 Run 使用 `PauseTeamRun`，按 owner、workspace 和版本提交暂停操作，保持 `status`、`phase` 与版本一致。暂停失败不会按成功路径清理任务。内部 `CreateRun` 行没有产品操作上下文，仅允许通过受限的 `PauseRuntimeOnlyRun` 从 `active/running` 转为 `paused/paused`。

当前实现包含：

- Team Template 的 owner/workspace 边界、版本冲突、归档。
- Working snapshot 的 canonical JSON、checksum、版本、幂等键；草稿期计划更新直接重写 Run snapshot 并递增 Run version，不再写独立 PlanEdit 表。
- `compiled` 表示内嵌 Workflow 的 Team Template 在创建 Run 时直接编译进入 snapshot，保留 Template revision 来源与计划内容哈希；`manual` 表示草稿期人工或 Lead 提案应用的计划编辑，来源、更新者、更新时间和 proposal hash 作为 Run snapshot 审计元数据保存。
- 两种来源都用快照校验和保护计划内容和可执行任务图。运行配置不能覆盖 Plan 的任务、依赖、门禁、角色分配或版本。预览、启动和执行按快照校验，不从可变 Team Template 草稿静默更新 Plan、内嵌 RoleSpec 或内嵌 workflow。
- Draft 期间 effective Team/Role/Run settings 写入 snapshot；concurrency/writers 投影到同一 Run ID 的运行时 limits，retry cap 和 mailbox broadcast 已在 runtime control API 校验。
- 安装会话 provisioner 后，预检可投影尚待绑定的成员，不创建会话或改变版本。Start 在冻结事务外补齐绑定，以版本和校验和做 CAS 并单独提交；后续启动失败不会撤销已提交的绑定。
- 启动事务检查幂等、版本和状态，以 Run snapshot 作为唯一冻结配置与计划真相并校验实际投影、会话及阻塞项；不再写 `team_run_execution_snapshots`。阻塞会回滚该事务，不会重新执行完整路由预览。启动后编辑返回 `TEAM_RUN_NOT_EDITABLE`。
- Pause/resume/cancel 在同一事务核对运行时执行状态（同一 Run ID）的预期状态，提交控制事件、事件序号和一次 Run CAS，不能覆盖已完成但尚未回写的状态。Retry/replan 创建新的草稿 attempt，不修改旧 Run snapshot；幂等重放也必须先校验原 Run 的 owner/workspace。
- Product Run event cursor 读取同一 Run ID 的运行时 events；新增 SSE stream 和 attempt lineage API。
- session liveness：在 product runtime wiring 为 store 安装 session existence checker 时，若 teammate 绑定的 session 已不存在，preflight/start 直接报 `teammate_session_missing`，避免先消耗 Run 再失败；未安装 checker 的兼容 store 不应宣称这一能力。
- Start 持久化 operation ID。若已有启动幂等键，`team_run_start` 将带原始 draft 版本的重试交给 Store 校验幂等键和请求摘要。相同请求返回原操作，首次启动仍检查版本。
- 终态投影到 `team_runs`；summary state 独立于 terminal state。
- Team Template 的 DELETE 语义是 archive；Run 只有未启动的 draft 可以删除，非 draft 由 store 拒绝。

### 4.3 Orchestrator tick：从 ready 到执行

`Orchestrator.RunWithWake` 是 Team 的执行循环：

1. 每个执行循环独立维护 **Team owner lease**，避免同一宿主并行调度多个 Team 时相互覆盖。其他宿主持有有效租约时不能接管。
2. 监听 mailbox wake、task wake 和 fallback ticker。
3. 每次 tick：
   - `LeaseManager.ReclaimExpired`：过期运行中任务先进入 `reclaim_pending`，宽限期后回到 `ready`；
   - 依赖失败传播：默认 `required=true`。快照 schema v4 起，只有显式 `required:false` 的普通任务可为 BestEffort，失败或取消不阻塞下游。v3 保持严格依赖，`review_gate` 和 `gate_fix` 不可降级；
   - `MarkAgentControlTasksReady`：根据依赖和状态把可执行任务标记为 ready；
   - `ClaimReadyTasks`：只拿 `idle` 且已绑定 session 的 teammate，按 pinned assignee / round-robin 分配；
   - 容量限制：`max_concurrency`（并发执行上限；为 0 时回退 `max_teammates`）、`max_writers`、专家并发上限；
   - `ClaimTask`：expected version + owner lease + fencing token；使用 path claims 时同时占用读写路径；
   - 每个 assignment 在局部 runner 副本设置默认预算，再执行 `WorkerRunner.StartTask`，不并发改写共享配置；
   - 没有可分配任务时检查 Team 终态。
4. Runner 回调结束后更新 task/teammate 状态、发事件、写 mailbox、触发终态收敛。可选任务失败仍标为 `unverified`，纳入实际结果计数；部分成功为 `partially_completed`。

### 4.4 WorkerRunner：把 Run task 变成一次 session run

`WorkerRunner.StartTask` 的职责：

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

Team Template-backed Run 的 prompt 主体来自 Run snapshot：`PreviewTeamRunPrompt` 与 `WorkerRunner.StartTask` 共用 `composeTeamRunPromptFromSnapshot` / `ComposeTeamPrompt`，保持 Run/RoleSpec/Task composition 同源。执行时只追加 mailbox digest、Run context、route 和 outcome 约束等协作上下文，不能覆盖冻结的任务边界或角色。内部 runtime Run 若没有 Template snapshot，则只使用基础 task prompt，不具备冻结角色语义。

任务指派给未列入名单的 `lead` 时，预览、启动、执行及门禁返工使用同一稳定顺序补入隐式 Lead。动态 `gate_fix` 还需按门禁与冻结内容验证任务身份、负责人、路径和目标。

### 4.5 `team_wait`：观察窗口，不是执行超时

`team_wait` 基于 Team 持久化事件游标和任务账本：

- 返回 `status`、`terminal`、`terminal_count`、`pending_count`、`latest_seq`、`next_cursor`、`timed_out`、`waited_ms`。
- 续读时把上次的 `next_cursor` 传给 `after_seq`。`latest_seq` 是高水位，摘要证据序号和 Run CAS 版本也都不是分页游标。
- timeout 只结束本次观察窗口，Team 仍可继续执行；调用方不得把 timeout 当成 Team failed。
- terminal state 与 `summary_state` 独立：Team 可以 terminal 但 summary 仍 `pending` 或 `failed`。

### 4.6 终态、summary 与清理

协调器核对 Team、任务和成员，提交终态后再处理总结与 Run 投影。清理非 Lead 会话受 owner/lease 保护，按 best-effort 执行。**Team 已结束，不代表总结已生成；有正文，也不代表主总结成功。**

#### 4.6.1 哪份总结有效

`TeamSummarySnapshot` 从持久化事件读取状态、正文和证据。已知 Run 时使用 `TeamRunTerminalRef.ReadSummary`；只知道 Team 时用 `ReadTeamSummary`。在 `team.summary` 和 `team.summary.failed` 中只认序号最新的一条，不回退到历史正文，也不把 `team.summary.generated` 等通知当作正文。已验证的显式取消优先。

| 证据 | `summary_state` | 当前正文 |
| --- | --- | --- |
| Run 与 Team 匹配的 `team.run.canceled`，且 Team 已取消 | `not_applicable` | 无，忽略迟到总结 |
| 自然终态，无总结或最新总结为空白 | `pending` | 无 |
| 最新为 `team.summary.failed` | `failed` | 无，诊断不是正文 |
| 非空 `team.summary` 带非空 `error_type` | `failed` | 有，可展示降级正文 |
| 非空 `team.summary` 无错误类型 | `ready` | 有，也可能来自 fallback |

未终止且无总结的 Team 观察快照为 `not_applicable`；产品 Run 启动时的持久化字段则初始化为 `pending`。自然任务取消仍可生成总结。`SummaryReady` 指有可用正文，不能代替状态判断；CLI 非交互执行只允许 `ready` 总结替代执行错误。

#### 4.6.2 写入、恢复与父会话投递

- SQLite 在提交前复查最新状态，复用并发写入方已提交的有效结果。生成失败且有降级正文时，诊断和正文在同一事务提交后再发布。仅有失败诊断时结束等待，不自动重试，不发送最终报告。
- Lead 会话确实拒绝准入且宿主支持独立总结时，最多尝试一次同 owner 临时会话，不根据任意 provider 错误中的 “busy” 重试。临时会话只带必要的租户、项目、工作区和路由信息，不继承对话历史、系统提示、Team 绑定、权限或外部目录授权。禁用工具与技能路由，使用 `team:summary`、`completion_requirement=none`；结束后先停 actor 再删会话。
- `team_wait` 可协调已终止但缺少总结的 Team，补写成功后通过 `OnTerminal` 投递。API 生命周期回放仍按页处理任务和完成事件，但单独读取当前总结，不从历史页恢复旧正文。
- API 与 CLI 将产品 Run 结果发到来源会话的父邮箱，这与 Team 内部 mailbox、事件总线和历史镜像不同。只投递已提交的正文，唯一无需正文的例外是匹配当前 Run 的显式取消。投影和投递按 Run ID 精确查找，不按创建时间选择其他 Run。
- 父邮箱回放按每种终态最多读取 1000 条 Team 记录，仅投递最近 48 小时终止的产品 Run。它不调用模型；证据已提交而 Run 投影滞后时，可先补投影并复核 Run、来源会话、状态和事件序号。
- 实时与回放按同一证据事件序号生成 `event:` 消息键，不受 Run 版本或清理事件影响。旧版键基于版本、状态和来源，无法可靠还原事件序号；升级后的回放窗口内，旧结果可能重复一次。不能按文本或当前版本猜测去重，否则会吞掉真正的新总结。

#### 4.6.3 只读详情与 Web 监控

`GET /team-runs/{id}` 校验 owner/workspace 后，为有关联 Team 的终态 Run 读取当前总结。响应副本可包含 `latest_summary`、`latest_summary_seq`、`latest_summary_fallback`；读取不会改写持久化状态、版本或 `event_seq`。监控页从详情展示纯文本正文，区分失败和降级，不从历史时间线推断结果。终态 `pending` 最多自动观察 8 次，之后可手动刷新。

时间线从 `max(0, event_seq - 200)` 开始，按页校验序号和 `next_cursor`，非法页不推进游标。按序号去重，最多保留 1000 条。运行中优先 SSE，断线可回退轮询；转入终态后停止订阅和持续轮询，补读最多 5 页，仍有后续时手动继续。总结状态变化可触发补读。切换 Run、隐藏页面或卸载时清理旧订阅与请求。

#### 4.6.4 删除边界

删除语义需要区分三个资源：

| 操作 | 当前行为 | 历史数据 |
| --- | --- | --- |
| `DELETE /team-templates/{id}` | archive：写入 `archived_at` 并标记 `archived` | 保留 Team Template 和 published revisions，保证历史 Run 引用仍可解析 |
| `DELETE /team-runs/{id}` | 仅删除尚未启动且仍为 `draft` 的 Run；started/terminal Run 返回不可删除 | 保留已开始 Run 作为执行记录 |

## 5. 持久化、并发与一致性

### 5.1 Store 与数据面

当前 Team store 是 SQLite（可配置 Path/DSN），主要承载：

- `team_runs`（含 runtime status/phase/updated_at）、`team_run_workers`（旧 `teams` / `teammates` 已删除）；
- `agent_control_task_records`、任务依赖、task wake；
- `team_run_events`、`team_run_path_claims`、`team_run_mailbox_receipts`、`team_run_owner_leases`（migration 53 从旧 `team_*` / `team_id` 改名，统一 `run_id`）；
- mailbox 与 task lease；
- `team_templates`、`team_runs`（产品资源）；
- 终态 summary 相关字段/事件。

`AgentControlTaskRegistry` 是 Team task 与 AgentControl task graph 的适配层；当前 SQLite Team store 中的 `agent_control_task_records` 是任务主数据。AgentControl 的 agent identity registry 是另一条控制面，可由独立 store 承载。

Store 生命周期也属于一致性边界：path-backed SQLite store 构造时可以不打开数据库；首次需要读取已有文件或执行写操作时才打开并迁移，memory/DSN-backed store 则在构造时打开。对一个尚不存在的 path-backed 文件，`ensureForRead()` 可以返回空结果而不创建文件；首次写入才创建并初始化。常规操作先取得稳定的 `dbHandle()`，因此不会直接和可变的 `SQLiteStore.db` 指针竞争；`Close()` 将 store 标记为 closed 并关闭 `*sql.DB`，之后的新操作失败。`database/sql` 允许 `Close()` 与已取得本地 handle 的操作并发，不会产生 store 指针数据竞争，但正在执行或尚未提交的操作仍可能因关闭而返回错误；这不等于 `Close()` 会取消或回滚业务意图。

### 5.2 区分持久化、启动能力与 worker 就绪

- **持久化**：`sessionruntime` 优先使用各自显式路径。CLI local 默认启用文件路径；server 可按需配置 Team/AgentControl 独立路径或 `sessionRuntime.defaultPersistence=file`。示例 `backend/configs/runtime.yaml` 虽为 `defaultPersistence: memory`，仍显式配置了 `sessionRuntime.storePath`。会话、Team、AgentControl 和 lease 不能按同一开关推断；内存中的 Team 数据无法跨重启恢复。
- **启动**：API 的 `run_execution` 表明 store 实现了 `TeamRunStarter`。审批、版本、归属、绑定和启动事务检查通过后才有已启动的 Run；该能力不是执行服务健康检查。
- **执行**：Runtime API 通过 SessionHub 安装会话执行客户端。部署时要分别验证会话可用性、任务实际领取与事件进度，不应只凭预检或 Start 响应判断 worker 已运行。
- **换库**：API 配置刷新或强制换库会解绑旧实例、重建宿主依赖，并在解锁后异步回放父邮箱。回调沿用其捕获的 store，避免跨库投影。该路径不保证任意配置都能通过 SIGHUP 生效。

### 5.3 一致性机制

| 机制 | 作用 |
| --- | --- |
| Owner lease | 每个 Team 只有一个活跃 orchestrator；支持跨进程所有权和故障接管 |
| Task lease + reclaim | 运行中任务过期先 `reclaim_pending`，宽限期后重新 ready |
| Fencing token | 旧 attempt 的结果不能覆盖新 attempt |
| Path claims | 写路径冲突在 claim 阶段拒绝；lease 续期/释放随任务生命周期 |
| Expected version | task/definition/run 的 CAS 更新，避免静默覆盖 |
| Idempotency key | Run draft/create/start 等动作可安全重放 |
| Event cursor | `team_run_events` 的 Run-local 游标；Web/TUI 增量读取 |
| Preflight | 任务、依赖、cycle、assignee、session、path claim、route 的服务端只读检查 |
| Terminal reconciliation | 统一判定 done/failed/partial/canceled，并生成 summary |

路由预览与会话存活检查是两项独立能力。产品 Run 在 resolver 可用时可预览；预检按冻结 snapshot 投影输入，不改写状态或版本。预检与执行共用路由解析逻辑，显式覆盖仍受实时路由开关、策略、健康度、父会话默认值和 provider 目录约束；预览不会预留路由。会话存活 checker 只参与产品 Run 的 Preflight/Start，未接入时能力明确为 unsupported/unknown。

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
| Team Template（内嵌 RoleSpec + 可选内嵌 Workflow）编辑、校验、发布 | 🟡 主路径已实现 | `team_template*` 与前端 Team Template editor 已覆盖 CRUD、CAS、内嵌 RoleSpec 校验、内嵌 workflow 编辑、publish/archive；独立 Profile/Workflow registry、API、工具与旧面板已删除。Team Template/TeamTemplateVersion 命名及 `template_id` / `template_key` 已收敛（migration 48）。没有 clone 路由是明确 API 边界；AI compose 提案路由见 AI Team Composer 行。浏览器 E2E 归证据项。 |
| 确定性内嵌 Workflow → Run draft → Plan edit → Preflight / Prompt Preview → Start freeze | ✅ 主路径已实现 | 内嵌 Workflow 的 Team Template 在创建 Run 时直接编译计划进入 snapshot；草稿期支持手工 CAS 编辑，启动冻结独立提交（§4.2）。独立 Workflow registry 与 TeamPlan registry 已删除。JSON editor 不是字段级 graph editor。Lead Plan 提案仅适用于 `goal_driven` 草稿，见 AI Team Composer / Product AI planner 行。 |
| Run 执行、控制、事件与尝试链 | ✅ API/domain/client/UI 主路径已实现 | 支持启动、暂停、恢复、取消、重试和重规划。操作事件与控制状态原子提交，尝试链和时间线可查询。当前总结从只读详情获取，不依赖历史页；父会话报告、恢复和升级限制见 §4.6。 |
| Run 可执行性与并发正确性 | 🟡 条件能力；调度串行缺口已收敛 | Product Run `worker_session_liveness` 只有在可查询 SessionManager/storage 存在时才 supported；无依赖时明确 unsupported/unknown，读取错误 fail-closed。`run_route_preview` 依赖 resolver，预检和执行共用任务路由逻辑，但不预留模型。`run_execution` 表示可调用 Start，不代表 worker 已就绪。GAP-E 已由 orchestrator session-aware 选择与 SQLite 原子 claim guard 收敛：同 session 的任务在 `running` / `reclaim_pending` 期间保持串行，不同 session 仍可并行。 |
| Review Gate、Budget、Artifact | 🟡 主路径已实现，边界待收敛 | Gate verdict/bounded rework、budget dispatch/runner 限制、artifact upload/download/prune 已有；reviewer 身份认证、并行预算短暂超调、后台 retention ticker/worker token 属边界扩展，不拆成多条重复功能缺口；E2E 归证据项。 |
| AI Team Composer / Product AI planner | 🟡 Composer 后端与 Web UI 主路径已实现；Product AI planner 后端提案、聊天工具、Run 详情页审核、真实 provider goal-driven E2E 与提案面板浏览器 E2E 已跑通；默认入口验证未闭环 | `team_composer_contract.go` 提供严格 proposal envelope、规范化/hash/finding 校验和 tool-free `ComposerSession` 边界；`team_composer_proposal.go` 解析模型文本、由服务端注入 provenance/content_hash 并校验 Team Template 的内嵌 RoleSpec、settings 与内嵌 workflow 结构；`runtimehost/team_composer.go` 是无工具/无技能、仅使用 LLM runtime 的 adapter；`POST /api/runtime/team-templates/compose`（新建）与 `POST /api/runtime/team-templates/{id}/compose`（已有目标）在 owner/workspace 校验下只返回提案与 findings（已有目标额外返回 `template_id` 与 `expected_version`），不修改模板、不发布、不创建 Run。Team templates 视图提供「AI 生成模板」与草稿的「AI 优化模板」入口；`TeamTemplateComposerDialog` 支持 prompt、可选 provider/model/reasoning、重新生成、findings/风险/待补充项展示和不可应用门控；Apply 仅把规范化提案回填到现有 Team Template 编辑器，保存仍由用户显式确认（新建 `POST /api/runtime/team-templates`，已有草稿 `PATCH` 携带 `expected_version`）。前端提供 `composeNewRuntimeTeamTemplate` 与 `composeRuntimeTeamTemplate` 客户端/类型。2026-12-19 后续已接入 `planning_mode=goal_driven`、`LeadPlanProposal`/tool-free Lead adapter、`POST /api/runtime/team-runs/{id}/plan/propose`、聊天工具 `team_run_plan_propose`（API/CLI 均注入只读 proposer）、Run 详情页 Plan 提案审核（携带 `proposal_hash` 走现有 Plan Edit/CAS，409 刷新而不自动覆盖）和 Start 前计划必需 blocker；2026-12-20 已在隔离 SQLite 用真实 `magpie/opencode-go/deepseek-v4.1-flash` 跑通 goal-driven 提案→CAS 应用→显式启动→3 Worker 执行→总结（§6.3）；新增提案面板的浏览器 E2E 已通过，默认入口验证仍待补齐；legacy `LeadPlanner`、确定性 Plan compile 不算该能力。 |
| Chat-side Team discovery / invocation | 🟡 目录、显式引用与工具主路径已接通；真实 provider E2E 已跑通 | runtime API chat 与本地 `aicli chat` 注入 owner/workspace scoped 的已发布 `available_teams`（最多 10 条、请求级、不写入历史）；`team_run_create/start/status`、`@团队` / `team_ref` 强制路由、成员绑定快照和来源会话归属已接通。目录/选中团队提示词与 `team_run_create` 的单一查找键契约已对齐。隔离库真实 provider 已验证“聊天建草稿 → 宿主显式启动 → 三任务执行 → 总结就绪 → 父会话邮箱报告”（§6.3）；聊天内运行卡片/最终 summary 的浏览器 E2E 仍待补充。 |
| Team-scoped Memory 消费 | ⛔ 未实现 | 现有 memory engine、project/session scope、Task `TeamID` 事件不等于 Team read/write/approval/revoke/retrieval → prompt injection；只登记这一条主线，不拆 Memory engine、UX、retrieval。 |
| 浏览器 E2E、发布/生产运维、全量回归 | ⚪ 验证/运营缺口，不是产品功能 | E2E、Release Gate、默认 durable store、真实运行实例和 host lifecycle 收敛不计入产品功能缺口数量。 |

### 6.2.1 能力与证据索引（不计数）

| 能力 | 状态 | 当前证据/说明 |
| --- | --- | --- |
| Team 领域模型、Store、SQLite migrations | ✅ | `backend/internal/team/`；本轮包测试与历史 race、vet 证据分列于 §6.3 |
| Team Template（内嵌 RoleSpec + Workflow）→ Run-scoped compiled Plan → Run snapshot 冻结链 | ✅ | `team_template_config*.go`、纯编译器 `team_plan.go`、`team_run_plan*`；覆盖 pinned revision、MemberKey、content hash、Plan-owned 字段和 snapshot tamper rejection；无独立 Profile/Workflow/Plan registry/表 |
| Prompt preview 与 Worker 执行的 snapshot composition 一致性 | ✅ | `team_run_prompt_preview.go`、`team_run_execution_prompt.go`、`worker_runner.go`；preview/execution 共用 composition；不带产品 Template snapshot 的内部 runtime Run 使用基础 task prompt |
| SQLite lazy open、read-before-create 与 Close 竞态 | ✅ | `sqlite_store.go`；`ensureForRead`、`dbHandle`、`openOnce/openMu/closed`，并有 targeted race 验证 |
| AgentControl task HTTP 控制面 | ✅ | `backend/internal/api/runtimeapi/team_handlers.go` 注册 `/agent-control/tasks` 的读取、依赖与生命周期动作路由；legacy `/teams/*` 路由已删除 |
| Orchestrator、ready/claim/依赖/回收 | ✅ | `orchestrator.go`、`lease.go`、`dependency_failure*.go`；循环独立持租、局部 runner、按快照版本处理可选任务依赖 |
| 终态总结与父会话报告 | ✅ | `summary_snapshot.go`、`team_run_terminal_ref.go`、`runtimehost/team_mailbox.go`；按最新证据读取，显式取消不等总结，重放有窗口限制 |
| Run Supervisor、owner lease、重启退避 | ✅ | `internal/runsupervisor`、`runtimehost/team_owner.go`、`runtimeapi/team_lifecycle.go`；Supervisor 的 scope 字段已使用 `RunID` / `DesiredRuns` |
| AgentControl task graph 适配 | ✅ | `team.AgentControlTaskRegistry` 直接使用共享 `agent_control_task_records`；旧 Team Store task-record fallback 已删除，不维护第二套 `team_run_tasks` 表 |
| WorkerRunner、session 绑定、route audit | ✅ | `worker_runner.go`；`RunMeta` 注入 `complete_task` |
| Mailbox、receipts、digest、wake | ✅ | `mailbox.go`；broker 的 `team_send` / `team_mailbox`；`team_mailbox_handler_test.go` |
| Path claims、lease/fencing、reclaim | ✅ | `path_claims.go`、`lease.go`、`lease_fencing_test.go` |
| Team 专用工具面 | ✅ | `team_run_create`、`team_run_start`、`team_run_status`、`team_run_plan_propose`、`team_wait`、`team_send`、`team_mailbox`、`team_task_spec`、`team_task_context`、`team_task_report`，以及 `team_list_templates` / `team_read_template` / `team_create_template` / `team_update_template` / `team_validate_template` / `team_publish_template` / `team_read_template_version`；独立 `team_compile_plan` / `team_read_plan`、Profile/Workflow registry 工具、旧 outcome 工具及旧 `team_definition_*` 名称均已删除 |
| AI Team Composer（后端提案 + Web UI） | 🟡 | `team_composer_contract.go`、`team_composer_proposal.go`、`runtimehost/team_composer.go`、`runtimeapi/team_composer_handlers.go`、`POST /api/runtime/team-templates/compose` 与 `POST /api/runtime/team-templates/{id}/compose`；tool-free adapter、服务端 envelope/hash、内嵌 RoleSpec 校验、`composeNewRuntimeTeamTemplate`/`composeRuntimeTeamTemplate` 客户端/类型；`team-template-composer-*` 与 Team templates 入口把提案回填到 Team Template 编辑器，用户手动保存（新建 POST 或已有草稿 PATCH CAS），不自动发布/启动；Product AI planner 后端提案/应用、聊天工具 `team_run_plan_propose` 与 Run 详情页提案审核已接入并跑通真实 provider goal-driven E2E（§6.3）；新增提案面板浏览器 E2E 已通过，默认入口验证仍待补齐 |
| `team_run_start` 启动检查 | ✅ | 需单次批准；校验作用域、版本、幂等及真实投影阻塞项，不重复完整路由预览（§4.2） |
| Run 执行读取 | ✅ | `GET /team-runs/{id}/tasks`、`GET /team-runs/{id}/workers`；capability `run_tasks_read` / `run_workers_read`；worker/task 响应使用 `run_id`，内部 `team_run_workers` / task 行均按 Run ID 存储，前端 Run 监控只走 Run API；`/teams/*` 路由已删除 |
| Team Template（内嵌 RoleSpec + workflow）publish、Run-scoped Plan、Run draft/plan edit/preflight/start freeze | ✅ | 主路径可用；内嵌 Workflow 在创建 Run 时编译计划；终态投影、draft 删除、Run snapshot 内计划 CAS 编辑、Start 冻结与幂等已接入；独立 Profile/Workflow/PlanEdit/ExecutionSnapshot 表层已删除；Product Run session existence 仅在 checker 可用时受检，不可用时明确为 `unsupported`/unknown |
| 产品 Run 暂停/恢复/取消/重试/重规划 | ✅（API/domain/client/UI） | `team_run_operations` + `team_run_lifecycle_sqlite.go`；retry/replan 创建新 Draft attempt；前端 `team-run-controls.tsx` 按状态与 capability 展示 pause/resume/cancel/retry/replan，携带 CAS、幂等键、冲突刷新和 retry/replan 新 Draft 跳转；组件测试覆盖 capability 门控与错误 |
| Run 事件流/历史 | 🟡（API/domain/client/UI） | event cursor、SSE stream、attempt lineage APIs；前端按 `next_cursor` 续读，执行中优先 SSE、可降级轮询，终态有限补读后停止；没有独立 `/history` 聚合端点，`run_history` 当前与事件游标/attempt 读取同源 |
| Review Gate / 结构化 verdict / bounded rework | 🟡（API/domain/client/UI） | migration 37 `team_run_gates`；`team_plan.go` 生成独立 `review_gate` task 并校验 reviewer 独立性；`task_outcome_contract.go` 接收 verdict/findings/evidence；`team_run_gate_sqlite.go` 实现 approved/blocked/changes_requested、review task 无 verdict 失败、fix 失败/依赖失败关闭 gate、fix/review cycle、max-fix 与 dynamic-task 上限；failed gate 会阻止全部 task done 被误报为 done；`GET /team-runs/{id}/gates`、前端 gate client/type 和只读 `runtime-team-run-gates-panel.tsx` 已接入；浏览器 E2E 和独立 reviewer 身份认证层仍未完成 |
| Route preview（产品 Run） | 🟡 条件可用 | Runtime API 注入 `TaskRouteResolver`；基于 Run snapshot projection 返回 route、fallback、warning 与 error，且不改 Run snapshot/status。无 resolver 时能力为 unsupported；预览不会冻结/预留之后执行的路由。 |
| Artifact download/retention | 🟡（后端/API/UI 主路径） | migration 39 `team_run_artifacts`；owner/workspace scoped upload/list/download/delete/prune；内容存 `<ArtifactRoot>/team-runs/<run_id>/<artifact_id>`，SHA-256/bytes/幂等 digest/retention tombstone 持久化；TaskOutcome `result_ref` 可绑定已登记 artifact；`GET /team-runs/{id}/artifacts`、download、DELETE、prune 和 Run UI artifact panel 已接入。内容根默认只从 file-backed Team store 派生，纯 memory/DSN-only 默认保持 `unsupported`；上传使用 owner/workspace 身份，未实现独立 worker upload token；retention 由 create/list/start/prune 的 bounded sweep 驱动，无后台 ticker；terminal Run 过期证据可清理，draft/active/paused Run 保留；浏览器 E2E 未执行 |
| Attempt lineage | ✅（API/domain/UI） | retry/replan lineage + attempts API；task attempt 历史由 events 重建；前端 `runtime-team-run-attempts-panel.tsx` 展示 attempt 链、状态、phase 和 Run snapshot hash |
| Budget hard stop | 🟡（后端/API/UI 主路径） | migration 38 新增 `team_run_usage` / `team_run_budget_state`；token/tool/wall 上限来自冻结 effective settings；agent result → SessionResult → TaskRunResult 传播 usage/tool calls/duration；Orchestrator dispatch 前检查并失败未启动任务，Runner 注入剩余 token/tool/wall 与绝对 deadline；`GET /team-runs/{id}/budget` 和 `runtime-team-run-budget-panel.tsx` 展示 limits/used/remaining/exhausted；`team_run_budget_sqlite_test.go`、`team_run_budget_handlers_test.go`、Runner/agent/UI 测试覆盖。并行任务在耗尽前同时启动时，token/tool 聚合仍可能短暂超出上限；usage 仅在任务终态落账，不是逐 tool/token 的实时共享 meter；wall elapsed 当前从 Start 到 terminal/now 计算，包含 pause 时长；browser E2E 未执行 |
| Web Team UI | 🟡 | 目录、详情、roster、task queue、timeline、mailbox、path claims、summary、preflight、Run 监控和 Team Studio 已存在；支持 Run 直链、创建 Run 后选中新草稿、按详情显示总结及降级标识、路由预览、Plan JSON 编辑、Lead Plan 提案审核（仅 goal_driven 草稿、capability 门控、`proposal_hash` 应用、409 刷新）、运行控制、时间线、预算、交付物、门禁和尝试链；独立 Workflow 面板、Plan 面板与 Plan 编译向导已删除。Team Template editor 主路径支持 create/update/validate/publish/archive（含内嵌 RoleSpec 与 workflow JSON 配置，没有 clone 路由），有 CAS、finding 定位和 capability 门控的聚焦覆盖。Team Composer 已接入 Team templates 视图：支持新建入口、草稿的 AI 优化入口、capability 门控、Apply 回填编辑器与手动保存；组件/集成测试与 runtime-teams 浏览器 E2E 覆盖该主路径。Lead Plan 提案审核由前端定向组件测试与 runtime-teams 浏览器 E2E 覆盖（goal_driven 草稿生成、模型设置、审核、Apply 后 Start 解锁且不自动启动）；runtime-teams 浏览器 E2E 现有 6 项通过，完整多成员/Run 监控全生命周期仍未验证。 |
| Chat available_teams directory | ✅（runtime API / 本地 CLI） | `runtimeapi/team_directory_context.go` 与 `cmd/aicli/commands/chat_team_directory.go` 基于可信 Team 身份读取已发布 Team Template revision，最多 10 条；条目使用 `template_id` / `template_key`；JSON data-only request prefix，不进入 durable transcript；无可信 workspace identity 或能力接口不可用时 fail-closed omission。 |
| 本地回环 Team 身份回退 | ✅ | 当前工作树 `team_authorization.go` + `team_authorization_local_identity_test.go`；远程仍 fail-closed |
| server 执行与恢复 | ⚠️ | 任务派发需要会话执行服务，重启恢复依赖各存储配置；换库后回放已提交的父会话报告（§5.2） |
| 同一 session 并发执行多个 Team task | ✅ | Orchestrator 按 session 去重选择，SQLite 普通与 path-claim 两条 claim 路径均在事务中阻止跨 teammate/跨 Team 重复 claim；`running` 和可续租的 `reclaim_pending` 都占用 session，不同 session 保持并行。Roster 中多个 teammate 绑定同一 session 仍由 preflight blocker 明确报出。 |
| Chat 与 runtime-server 生命周期 | ✅ 共用监督和恢复 | `runtimehost/team_lifecycle.go`、`runtimehost/team_terminal.go`、`team/run_worker_recovery.go`。会话范围与关闭协议见 §3.3。 |

### 6.3 验证记录

**2026-12-26 生命周期与真实 Provider 回归**

在隔离 SQLite 上运行 `backend/scripts/team-goal-driven-live-e2e.go`，模型为 `magpie/opencode-go/deepseek-v4.1-flash`，推理档位为 `high`。Run `trun_d42c1fa675d34a5ab322e3c55b446b57` 在计划应用前启动返回 409，Lead 提案保持草稿版本 1，过期 CAS 返回 409。应用后版本为 2，预检通过，显式 Start 返回 200。分析、独立验证、Lead 综合三项任务全部完成，3 个会话均有角色快照，终态为 `done`，总结为 `ready`，路由和总结回退次数均为 0，耗时 78.741 秒。

同日使用 `backend/scripts/team-run-live-e2e.go` 验证聊天入口。首次草稿已写入，聊天请求在 8 分钟时超时。诊断复跑发现模型只看到 JSON 键名和大小，随后尝试派子任务查找 Run ID。修复协作结果渲染后，模型可读取 Run 标识、版本和预检信息。脚本明确限定聊天只创建草稿，宿主独立检查预检结果并发起 Start。

复验 Run `trun_d1398ff94c77476dbdbaed835828a9bc` 的聊天和 Start 均返回 HTTP 200，状态依次为 `draft → active → done`。三项任务全部完成，总结为 `ready`。来源会话 `session_20261226150614_6Yp1MHp4` 的父邮箱收到 1 条带摘要的 `completed` 终态报告，引用为 `team_run:trun_d1398ff94c77476dbdbaed835828a9bc`。全程 18.997 秒。此脚本保留本机四档路由配置，隔离运行时未注册配置中的 `mdkj`，三项均以 `provider_unresolved` 回退至父路由 `magpie/opencode-go/deepseek-v4.1-flash/high`。未改用户配置。

同日最后一轮门禁中，`go vet -p 1 ./...`、严格架构门禁和 `go build -p 1 ./...` 均退出码 0。`go test -short -p 1 ./...` 的单次运行退出码为 1：223 个包通过、26 个包无用例；`runtimeapi` 与 `baselinesql` 受到 Windows 分页空间/内存限制影响。`baselinesql` 单包补验通过，`runtimeapi` 编译出的 1085 个顶层测试入口分批执行，失败批次随后按 10 个一组重跑并达到 60/60；这些分批结果不能替代全仓短测的单次退出码。

前端最终定向复测 `fcheck6` 共 25 个文件、188 项全部通过。`fbuild6` 生产构建退出码 0，仅有既有 Vite 语言资源静态/动态导入和 chunk 体积警告。最后一轮完整 lint 进程 `flint6` 退出码 134，日志报告 Node `Zone Allocation failed` 的进程内存错误；独立串行 ESLint 分批已覆盖全部 1,831 个文件并通过，i18n、备份和消息 token 检查也通过，但 `verify:lines` 仍报告 `src/lib/parked-turn/events.ts` 有 566 个非空行，因此当前工作树的完整 `npm.cmd run lint` 不记为通过。

**2026-12-19 后续验证：真实 provider、浏览器 E2E 与 AI Team Composer**

| 范围 | 结果 |
| --- | --- |
| 真实 Team 全链路（`backend/scripts/team-run-live-e2e.go`） | ✅ 隔离 SQLite + 真实 `mdkj/gpt-6.3-astra`（reasoning `medium`）：真实聊天创建草稿 → 预检 ready → 宿主 REST 显式启动 → 3/3 任务 `done` → `status=done`、`summary_state=ready`、父会话邮箱收到 1 条 `completed` 的 `team_run:...` 报告。用户级 `aicli.teams.routing.levels` 仍全部指向不可用的 `mdkj/gpt-6.1-terra`，3 条任务路由审计均回退到 `mdkj/gpt-6.3-astra`（`fallback_used=true`、`model_unsupported`、`model_fallback_parent`） |
| 真实 Composer（`backend/scripts/team-composer-live-e2e.go`） | ⚪ 历史结果（2026-12-19）：隔离 SQLite + 真实 `mdkj/gpt-6.3-astra`（reasoning `medium`）返回 HTTP 200、`valid=true`，当时生成引用独立 Workflow 的 Blueprint 提案；目标 Definition 版本/内容未变，Run 数为 0。架构减法后脚本已改为 goal-driven、无独立 Workflow 引用，仅完成 go build，尚未重跑真实 provider |
| 浏览器 E2E | ✅ `cd frontend && npm run build && npx playwright test e2e/runtime-teams.spec.ts --reporter=list`：5 项通过（Runs 空目录、Runs 直链/关闭清理、definition→plan→run 三阶段导航、Team templates 关闭、AI Composer 新建→生成提案→Apply 回填编辑器→用户确认保存）。该 spec 不覆盖 Run 监控全生命周期 |
| Team 路由/流式/Composer 定向回归 | ✅ `TestWantsStreamingTransport`、`TestResolveTaskModelRoute*`、`TestRenderAvailableTeamPrompt*`、`TestLLMComposerSession*`、`TestParseComposerProposalText*`、`TestValidateComposerProposalReferences`、`TestTeamComposerAPI*`（含新建模式 `POST /team-templates/compose`）、`TestTeamBlueprintAPI*`、`TestTeamRunStartAPISupervisesProjectedTaskThroughOutcomeAndSummary`、`TestBuildAgentContextMessagesIncludesAvailableTeams`、`TestSelectedTeamPromptMessageUsesStableReference` |
| 前端客户端、Web Composer 与类型 | ✅ `npm test -- --run src/api/runtime/teams.test.ts src/components/workspace/runtime-teams/`（34 个文件、208 项通过，含 `team-template-composer-state/dialog`、`team-templates-panel-composer`）、`npx tsc -b`、`npm run lint:i18n`、改动文件 ESLint、`npm run build` |
| AI Team Composer Web UI 与浏览器验证 | ✅ 新建模式 `POST /api/runtime/team-templates/compose` 只返回提案、无 `template_id`/`expected_version`；Web UI 支持新建/草稿入口、prompt 校验、可选模型设置、findings 禁用 Apply、关闭中止在途请求、Apply 仅回填编辑器且必须由用户点击保存；浏览器 E2E 验证了生成→审核→Apply→手动保存全链路（Composer 请求与保存请求均被断言） |

**2026-12-19 目标驱动 Team、Lead Plan 入口与角色策略收敛**

| 范围 | 结果 |
| --- | --- |
| Team 角色快照与 Goal-driven 定向测试 | ✅ `GOMAXPROCS=2 go test -p 1 ./internal/team -run 'TestFrozenTeamProfileRoleSnapshot\|TestLeadPlanProposal\|TestTeamBlueprintGoalDriven\|TestTeamRunPlan' -count=1` |
| 技能收窄与路由克隆 | ✅ `GOMAXPROCS=2 go test -p 1 ./internal/skill -count=1`；覆盖 `Registry.FilteredCopy` 不修改共享源表、空 allowlist 保持接收者、`Router.CloneForRegistry` 保留路由设置、技能列表/路由收窄 |
| 工具命名与策略对账 | ✅ `GOMAXPROCS=2 go test -p 1 ./internal/toolregistry ./internal/policy ./internal/toolkit -count=1` 与完整 `./internal/toolbroker` 通过；`team_run_plan_propose` 已登记为 orchestration canonical，能力解析为只读 + `agent_management`，并进入核心可列表面 |
| 前端 Lead Plan 提案面板 | ✅ `npm test -- --run src/components/workspace/runtime-teams/runtime-team-run-plan-panel-proposal.test.tsx src/components/workspace/runtime-teams/runtime-team-run-plan-panel.test.tsx src/components/workspace/runtime-teams/runtime-team-run-plan-proposal-state.test.ts src/api/runtime/team-run-plan.test.ts`：4 个文件、17 项通过 |
| 后端聊天工具与提案入口 | ✅ 本轮较早运行 `GOMAXPROCS=2 go test -p 1 ./internal/toolbroker ./internal/runtimehost ./internal/api/runtimeapi ./cmd/aicli/commands -run 'Test(TeamRunPlanPropose\|LeadPlan\|TeamComposer\|ApplyLocalRoleSnapshot\|SubagentSpawn\|SessionRole\|BuildSessionAgentApplies\|TeamRunPlan)' -count=1`；验证 `team_run_plan_propose` 只读提案、API propose/apply/CAS、worker 角色快照装配 |
| 角色策略、Agent 装配与本地提案 | ✅ `runtimehost` 技能策略单测、API/CLI 角色快照装配（技能 allowlist 收窄、`role_prompt_external` 跳过重复 prompt）及 `localTeamPlanProposer` 只读提案测试通过；共享源 registry 不被修改 |
| 尚未覆盖 | ⚪ 新增提案面板的浏览器 E2E 与真实 provider Lead 规划/执行 E2E 已在下节补齐；Team 成员的角色引用字段已按减法方案删除（只保留 `subagent_spawn.agent_ref`），成员角色统一为 Team Template 内嵌 `RoleSpec` |

**2026-12-20 目标驱动 Lead Plan 真实 provider E2E**

| 范围 | 结果 |
| --- | --- |
| 真实 goal-driven Team Run（`backend/scripts/team-goal-driven-live-e2e.go`） | ✅ 隔离 SQLite + 真实 `magpie/opencode-go/deepseek-v4.1-flash`（reasoning `high`；测试进程内把各级 Team routing 固定到该目标路由，不修改用户配置）。Run `trun_6a30508e43b34d4f9bf78d84e7835d05`：Lead Plan 提案 HTTP 200、`valid=true`、`llm-lead-plan-v1`、`tools_enabled=false`/`skills_enabled=false`/`persisted=false`、hash `53e4af08f027ef798dcd70d5253d4431135860dc678151799be0af0568087c2a`；提案后 Run 仍为 version=1、snapshot checksum 不变、0 tasks；未应用计划时 preflight 因 `team_tasks_empty` 阻断 Start（HTTP 409 `TEAM_RUN_PREFLIGHT_BLOCKED`、0 sessions）；过期 CAS 返回 409 `TEAM_RUN_VERSION_CONFLICT`；CAS 应用 HTTP 200（Run version=2、snapshot checksum 更新、proposal_hash echo）；preflight ready 后显式 Start HTTP 200；3 个 worker Session 均带冻结 RoleSnapshot 与 `role_prompt_external`；3/3 任务 `done`；最终 `done`、`summary_state=ready`、`summary_fallback=false`；3 条路由审计均为 `magpie/opencode-go/deepseek-v4.1-flash/high`（`route_source=difficulty_level`、`fallback_used=false`） |
| 真实运行暴露并修复的边界 | ① 快照任务提示将 Plan 标识明确标为 `Plan task ID`，outcome 提示要求常规上报省略 `task_id`；`loadScopedTask` 仅在 Plan ID 别名匹配当前 scoped task 时解析到当前投影任务，不能把上报改投给其他任务。② task-scoped worker 隐藏 `team_run_status`/`team_wait`（Worker 无产品身份且不应等待自身 Run），父会话/lead 上下文仍保留。③ `prepareSessionAgentForRunPolicy` 不再对 role/agentdef 作用域会话执行会扩权的 live-tool allowlist sync，避免 Role Profile 的显式工具 allowlist 被完整工具目录扩大；真实请求工具面确认 当时 Worker 仅见 `team_task_block/context/report/spec`；`team_task_block` 已在后续清理中删除，当前唯一 outcome 工具为 `team_task_report` |
| 真实模型 Chat 多步冒烟（`backend/scripts/team-chat-live-e2e.go`） | ✅ 隔离 SQLite + 真实 `magpie/opencode-go/deepseek-v4.1-flash`（reasoning `high`、`budget-tokens=120000`、`permission_mode=dont_ask`）：Chat 调用 `team_run_create` 成功，后续模型回合在 7.5s 内返回最终文本；Run `trun_3ffa8f064bf7494d91bb76f7b5edf839` 为 `draft`、有 `source_session_id`、preflight blocker 为 `team_tasks_empty`、未启动。默认 30,000 预算会在工具后的下一步因 `prompt tokens 20168 > budget 9822` 被拒绝；`dont_ask` 用于避免 harness 无审批人时被模型额外 shell 工具请求阻塞，不代表绕过权限审批 |
| 2026-12-20 Lead Plan 浏览器 E2E | ✅ `cd frontend && npm run build && npx playwright test e2e/runtime-teams.spec.ts --reporter=list`：6 项通过。新增用例覆盖 goal-driven 草稿的 Lead Plan 提案 UI：打开提案面板、填写 instruction 与 `magpie/opencode-go/deepseek-v4.1-flash/high` 模型设置、生成只读提案并显示 rationale/`ready to apply`、未应用前 Start 禁用、Apply 请求携带 `expected_version + plan + proposal_hash`、应用后显示 applied notice 且 Start 解锁、未触发 `/start` |
| 2026-12-20 定向回归 | ✅ `GOMAXPROCS=2 go test -p 1 ./internal/team ./internal/toolbroker -count=1`；`go test -p 1 ./internal/agent -run TestReActLoop_GetAvailableTools_HidesTeamOnlyBrokerToolsUntilRunMetaActive -count=1`；`go test -p 1 ./internal/api/runtimeapi -run 'Test(PrepareSessionAgentForRun|LeadPlan|TeamRunPlanAPI|TeamComposerAPI|TeamBlueprintAPI|BuildSessionAgent|TeamRunStartAPI)' -count=1`；`go build ./scripts/team-goal-driven-live-e2e.go` |

**Workflow registry 减法切片验证（本轮）**

| 范围 | 结果 |
| --- | --- |
| 后端编译与定向测试 | ✅ `GOMAXPROCS=2 go test -p 1 ./internal/... ./cmd/... -run '^$'`；`internal/team`、`internal/toolbroker`、`internal/toolregistry`、`internal/policy`、`internal/api/runtimeapi` Team 定向用例与 `internal/runtimehost` Team/Composer 定向用例均通过 |
| 后端脚本构建 | ✅ `backend/scripts/team-composer-live-e2e.go`、`backend/scripts/team-run-live-e2e.go`、`backend/scripts/team-goal-driven-live-e2e.go`、`backend/scripts/team-chat-live-e2e.go` 均通过 `go build`；未执行真实 provider E2E |
| 前端验证 | ✅ `npx tsc -b`、`npm run lint:i18n`、`npm run build`；`npm test -- --run src/api/runtime/teams.test.ts src/api/runtime/team-run-plan.test.ts src/components/workspace/runtime-teams` 为 32 个文件 / 181 项通过（已删除独立 Workflow editor/panel 测试） |
| 浏览器 E2E | ✅ `npx playwright test e2e/runtime-teams.spec.ts`：6 项通过 |

本次后续验证修复的真实问题：

- **verified `supported_models` 优先规则在 Team 路由层有定向回归**：Provider 能力卡里仍有模型，但 `supported_models`（账号实际可用列表）缺失时，Team 任务路由回退父模型并记录 `model_unsupported` / `model_fallback_parent`。
- **`available_teams` / selected-team 提示词与 `team_run_create` 契约对齐**：旧提示词要求同时传 `template_id`、`template_key` 和 `version`，而工具要求二者只能传一个；真实模型按提示同时传入被拒绝。现明确“只传一个查找键 + version”，并保留 Team/Composer 相关断言。
- **Team 内部轮次启用 streaming transport**：`mdkj` 的 `/v1/responses` 对同样的最小请求在 `stream=false` 时返回 HTTP 400，在 `stream=true` 时成功；主聊天原本流式，只有后台 worker/summary 命中。现在 runtime API 与本地 CLI 的 Team worker / summary 提交入口都在提交前启用 streaming（`team.WantsStreamingTransport`），不改变权限、工具或用户可见语义。
- **AI Team Composer 后端主路径与 Web UI 闭环**：新增 `team_composer_proposal.go`（模型文本解析、服务端注入 provenance/content_hash、引用校验）、`runtimehost/team_composer.go`（无工具/无技能的 LLM adapter）、`POST /api/runtime/team-templates/{id}/compose` 与新建模式 `POST /api/runtime/team-templates/compose`（只提案、不持久化）、`template_compose` capability，以及前端 `composeNewRuntimeTeamTemplate`/`composeRuntimeTeamTemplate` 客户端/类型。新增 `TeamBlueprintComposerDialog`/结果组件并接入 Team templates 视图：capability 门控、prompt 校验、模型设置、findings 审核与 Apply 禁用、在途请求中止、Apply 回填 Blueprint 编辑器（不自动保存/发布/创建 Run），由用户显式点击新建或保存草稿（`POST` / `PATCH` 带 `expected_version`）。浏览器 E2E 发现并修复了带 `title` 的 Composer 弹层缺少 `titleId` 导致对话框无可访问名称的问题。

**2026-12-19 工作树回归**（基线 `80adc26c`）：

| 范围 | 结果 |
| --- | --- |
| Team 联合回归（`-count=3`） | `team`、`modelrouting`、`agentmailboxadapter`、`toolbroker`、`runtimeapi`、`cmd/aicli/commands` 共 76 个顶层测试连续三轮通过（228 次）。覆盖创建重放、冻结与路由、执行策略、控制与尝试链、总结恢复、详情和父邮箱 |
| 后端十包整包测试（`-count=1`） | `team`、`runtimehost`、`agentmailboxadapter`、`agentmailbox`、`modelrouting`、`llm`、`architecture`、`toolbroker`、`cmd/aicli/commands` 通过；`internal/api/runtimeapi` 有以下两项失败 |
| Runtime API | `TestAPIAgentApprovalSubscriptionProjectsAndResolves` 和 `TestSessionAgentController_ForkedChildDropsParentCompleteTaskContext` 在干净基线亦失败。`go test ./internal/api/runtimeapi -run '^Test(Team\|APITeam)' -count=1` 通过，含只读详情和生命周期回放的五种总结场景 |
| Web 运行监控 | `npm test -- src/components/workspace/runtime-teams/`：30 个文件、183 项通过；`npx tsc -b`、改动文件 ESLint、`npm run lint:i18n` 通过 |

该轮回归未用真实模型启动 Team，未执行浏览器 E2E 或全仓回归；后续验证见上。下方为**此前历史验证**，其中整包通过、race、vet 和构建记录均不是该轮结果。

| 命令 | 结果 |
| --- | --- |
| `go test ./internal/team -run 'TestTeamRunPlanFrozenProfileFeedsPreviewAndTeammateExecution\|TestSQLiteStoreReadAfterCloseBeforeFirstOpenReturnsClosed\|TestSQLiteStoreOperationsAreSafeWhileStoreCloses\|TestPopulateTeamExecutionPromptSnapshotHandlesClosedStore' -count=1` | ✅ ok（约 0.36s） |
| `go test -race ./internal/team -run 'TestSQLiteStore(ReadAfterCloseBeforeFirstOpenReturnsClosed\|OperationsAreSafeWhileStoreCloses\|PopulateTeamExecutionPromptSnapshotHandlesClosedStore)\|TestTeamRunPlanFrozenProfileFeedsPreviewAndTeammateExecution' -count=1` | ✅ ok（约 2.55s） |
| `go vet ./internal/team` | ✅ ok |
| `go test ./internal/api/runtimeapi -count=1` | ✅ ok（约 312.9s） |
| `go test ./internal/toolbroker -count=1` | ✅ ok（约 36.0s） |
| `go test ./internal/team -count=1`（当时新增 candidate/lifecycle/plan edit/effective settings） | ✅ ok（约 9.1s） |
| `go test ./internal/api/runtimeapi -count=1`（当时新增 plan/lifecycle/event/effective settings API） | ✅ ok（约 261.6s） |
| `go test ./internal/team -run 'TestTeamRunGate\|TestCompileTeamPlan\|TestValidateTeamPlanJSON' -count=1` | ✅ ok（Review Gate state machine、review task compile、reviewer independence、limits） |
| `go test ./internal/api/runtimeapi -run 'TestTeamRunGateAPI\|TestTeamRunPlanAPI' -count=1` | ✅ ok（gate 只读 API、owner/workspace scope、capability） |
| `go test ./internal/team -count=1 -timeout=120s` | ✅ ok（published directory projection、scope filtering、10-entry/text bound、prompt data escaping；约 16.7s） |
| `go test ./internal/api/runtimeapi -run 'TestAvailableTeamDirectoryForAgentChat\|TestBuildAgentContextMessagesIncludesAvailableTeams' -count=1 -timeout=120s` | ✅ ok（可信 owner/workspace 来源、request context 注入与历史剥离；约 0.4s） |
| `go test ./cmd/aicli/commands -run 'TestBuildLocalAvailableTeamsTurnMessageUsesLocalProductScope' -count=1 -timeout=120s` | ✅ ok（本地 actor 每轮目录注入；约 0.3s） |
| 历史整包 `go test ./internal/api/runtimeapi -count=1` | ✅ 最终 ok（约 252.8s）；首次运行出现既有 `TestRecoverAgentChildCompletionsReplaysAndRebinds` 抖动，该测试单独重跑和随后全量重跑均通过，仍不能断言不存在 flaky test |
| Frontend：历史 targeted `team-run-plan` + `team-run-lifecycle`（含 gate client）共 9 个测试 | ✅ 通过；此前基线有 9 个 Team/API Vitest 文件、69 个测试通过 |
| `go test ./internal/team ./internal/agent ./internal/chat -count=1`（budget usage / runner / terminal） | ✅ ok（约 10.2s / 20.5s / 36.2s） |
| `go test ./internal/api/runtimeapi -count=1`（budget API + capability） | ✅ ok（约 251.0s） |
| `go test ./internal/team -run 'TestTeamRun(PreflightBlocksMissingSession\|StartRejectsMissingSession\|PreflightAllowsLiveSession)' -count=1` | ✅ ok；覆盖 Product Run 缺失/存活 session 的 preflight 与 Start 边界 |
| `go test -race ./internal/team -run 'TestTeamRun(PreflightBlocksMissingSession\|StartRejectsMissingSession\|PreflightAllowsLiveSession)' -count=1` | ✅ ok |
| `go test ./internal/api/runtimeapi -run 'TeamProduct\|TeamRun\|SessionLiveness\|Compatibility' -count=1` | ✅ ok；覆盖无 SessionManager/storage 时 capability 降级、可查询 storage 时 supported、读取错误 fail-closed |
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

历史工作树的后续复核（不覆盖整个仓库）：

| 命令 | 最近一次结果 |
| --- | --- |
| `go test ./internal/team ./internal/api/runtimeapi -count=1` | ✅ `internal/team`（12.767s）与 `internal/api/runtimeapi`（329.221s）均通过 |
| `cd frontend && npm test -- --run src/api/runtime src/components/workspace/runtime-teams` | ✅ 74 个文件 / 605 个测试通过 |
| `cd frontend && npx tsc -b --pretty false` | ✅ 通过 |
| `cd frontend && npm run build` | ✅ 通过；保留既有 chunk-size / ineffective-dynamic-import 警告 |
| `cd frontend && npm run lint:i18n` | ✅ 通过（scanned=1203，violations=0） |
| `cd frontend && npm run verify:lines` | ✅ 通过（扫描 1772 个 `.ts/.tsx`，0 个超过 500 非空行） |
| `cd frontend && npm run lint` | ✅ 退出码 0；ESLint 0 errors / 1 existing warning，后续 i18n、backup、max-lines、message-token 检查通过 |
| `git diff --check` | ✅ 通过；Git 仅提示一个现有 CRLF 文件将被规范化 |
| `cd backend && go test ./internal/team -run 'Test(SQLiteStore(ClaimTaskKeepsSessionReservedDuringReclaimGrace\|ConcurrentClaimsShareOneRuntimeSession\|PathClaimsSerializeTasksSharingRuntimeSession\|ClaimTaskWithPathClaims\|ClaimTaskDoesNotRequireLegacyTaskMirror)\|SQLiteOwnerFencedClaimChecksLeaseAtCommitBoundary\|Orchestrator(Serializes\|KeepsDistinct\|ClaimReadyTasks)\|PreflightDuplicateRuntimeSession)' -count=1` | ✅ ok；覆盖普通/path-claim 与 owner-fenced guard、并发 claim、reclaim grace、跨 Team 串行、不同 session 并行与 preflight |
| `cd backend && go test -race ./internal/team -run 'Test(SQLiteStore(ClaimTaskKeepsSessionReservedDuringReclaimGrace\|ConcurrentClaimsShareOneRuntimeSession\|PathClaimsSerializeTasksSharingRuntimeSession)\|Orchestrator(Serializes\|KeepsDistinct))' -count=1` | ✅ ok；GAP-E targeted race 子集 |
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

2026-12-05 清理时的机器判据：

- `rg "team_spawn" backend frontend -g "!*_test*"` → 0；
- `rg "team_view=teams" frontend/src` → 0；
- `rg "teamrun_" frontend/src -g "!*test*"` → 0；
- `rg "legacy_team_id" backend/internal -g "!*_test.go"` → 仅历史 schema migration 与 migration 49 重映射/删列逻辑；活动生产代码 0 命中；
- `rg -n '"/teams|/api/runtime/teams' backend/internal/api/runtimeapi backend/pkg/skillsapi backend/cmd -g '!*_test.go'` → 0（`/api/runtime/teams/*` 路由与 legacy client 已删除）；
- `rg -i "blueprint" frontend/src frontend/e2e` → 0（Team Template 组件文件名、DOM id、i18n namespace 与视图参数均已收敛）；
- `spawn_team` 仅作为内部 workflow/analytics 稳定键保留，不再对应任何工具或入口。

截至 2026-12-26，migrations 50～54 已将 Worker、事件、路径声明、邮箱回执和 owner lease 归入 Run，删除旧 `teams`、`teammates` 和 `team_runs.compatibility_mode`。API、CLI、Chat 的监督与终态处理见 §3.3。AgentControl 共享协议仍沿用部分 `team_id` / `TeammateID` 字段。真实 Provider 验收见 §6.3，浏览器覆盖范围沿用已有记录。

此外，2026-11-26 的实测评审记录了以下端到端证据（本文未重新执行）：

- Team Run `trun_484c3d6986ad47c3a7c0424a1e01c095` 从 definition → draft → preflight → start → worker 执行 → `done/terminal/summary_state=ready` 完整跑通。
- 依赖阻塞与释放：上游 task `done` 后下游 task 自动 `ready`。
- 无效 session 在 preflight 阶段被 `teammate_session_missing` 拦截（GAP-C 修复）。
- 同名 teammate 跨 Team 的静默迁移已改为 409 冲突（GAP-B 修复）。
- Run draft 删除与 Team Template archive 端点已补齐（GAP-G 修复）。

上述历史前端全量 lint 退出码为 0，仍有一个既有 hook dependency warning；早期 `npm run verify:lines` 失败在拆分 session-agent helper 后已通过。当时未执行浏览器 E2E、全仓库 Go 测试或生产验证。

### 6.4 验证与运行边界（不计产品功能缺口）

本节不再维护第二份缺口/优先级清单。浏览器 E2E、Release Gate、全量回归证据、默认 durable store 与生产部署属于验证或运行环境边界；它们不会增加 §6.2 的产品功能主线数量。GAP-E 的同 session 调度串行已在 §6.2 收敛；AI Team Composer 后端提案主路径与 Web UI 已实现闭环（保存/发布仍需用户显式确认）；Product AI planner 的 Lead 规划后端、聊天工具、Run 详情页提案审核、真实 provider goal-driven E2E 与提案面板浏览器 E2E 已接入并验证（§6.3），默认入口验证与全量回归仍属验证边界；Team 成员的旧引用字段已删除，成员角色统一为 Team Template 内嵌 `RoleSpec`；Team-scoped Memory 仍是待实现的独立产品主线。

## 7. Team 与普通 subagent 的功能区别

> 本节中的“普通 subagent”严格指 `subagent_spawn` 创建的 child session。`subagent_spawn_batch` 是独立的批量 child 机制，`Fan-out` 是多个独立运行单元，二者都不是 Team Run 的别名。

### 7.1 核心区别一句话

- **subagent**：把一件边界清楚的子任务交给一个 child session；父 agent 负责监督、汇总和结束。
- **Team**：围绕一个共同目标，把 work 拆成持久化 task graph，由 Team orchestrator 调度多个 teammate，并通过 mailbox、依赖、path claim、outcome 和 final summary 统一收敛。

“有多个 agent”不是 Team 的充分条件；Team 也可以只有一个 teammate、一个 task。**是否需要共享 task 状态、依赖、交接、协作消息和持久化结果**才是分界线。

### 7.2 对象与生命周期对比

| 维度 | 普通 subagent（`subagent_spawn`） | Team Run |
| --- | --- | --- |
| 工作单元 | 一个 bounded task + 初始 prompt | 一个共同目标，可包含多个 teammate 和多个 task |
| 对象图 | parent session → child session；可选 AgentControl child identity | Run → workers → task graph → attempt/outcome/event/mailbox/claims |
| 身份 | `AgentTypeChild`；child session 是执行容器 | `AgentTypeTeamTeammate`；teammate 是逻辑成员，`session_id` 是执行容器绑定 |
| 任务拆解 | 父 agent 自己决定是否继续拆分；child 本身不自带 task graph | task 是持久化记录，可声明 assignee、depends_on、read/write paths、deliverables、priority |
| 依赖与调度 | 由 parent 的调用顺序/follow-up 管理，没有 Team task DAG | orchestrator 统一判定 ready、依赖、claim、容量限制和 reclaim |
| 生命周期权威 | parent 控制 child；`subagent_close` / 取消 / follow-up | Run supervisor + orchestrator + owner lease；`team_wait` 观察 |
| 等待语义 | `subagent_wait` 等待 child/batch 就绪或终态 | `team_wait` 观察 Team-local event cursor；timeout 只结束观察 |
| 协作消息 | parent ↔ child 的 send/message/follow-up/input；不是 Team peer 协作 | Team mailbox：teammate ↔ lead / broadcast / task 关联消息 |
| 共享上下文 | child 有一份独立 session context；父结果由父汇总 | task prompt 注入 Team context、依赖、mailbox digest；成员共享 Team 任务视图 |
| 结果形态 | child 返回结果；parent 决定是否整合、追问或结束 | task outcome + Team events + mailbox + final summary；terminal 与 summary 分离 |
| 完成契约 | 普通 child 默认 `completion_requirement=none` | Team worker 注入 `complete_task`，要求成功调用 `team_task_report` |
| 持久化重点 | child session + 可选 batch 账本 | Run store + task graph + events + mailbox + claims |
| 适用场景 | 单点调查、独立审查、一个范围明确的实现/验证子任务 | 多阶段工作流、review → implement → verify、handoff、资源/路径约束、统一进度和结果 |
| 不适用场景 | 需要跨成员依赖、共享 mailbox、统一 task 状态时 | 只需一个独立答案、或只是多个互不依赖任务的并行产出时 |

### 7.3 工具面边界

| 工具族 | 只作用于 | 不能混用的原因 |
| --- | --- | --- |
| `subagent_spawn` / `subagent_list` / `subagent_send` / `subagent_followup` / `subagent_input` / `subagent_approve` / `subagent_wait` / `subagent_events` / `subagent_close` / `subagent_resume` | 普通 child session / batch | `subagent_wait` 明确拒绝 Team teammate ID；它不知道 Team task 状态 |
| `team_run_create` / `team_run_start` 及定义、计划管理 | 产品控制面 | active Team Run 内不暴露，避免成员管理自身控制面 |
| `team_run_status` | 产品 Run | 父会话/lead 上下文按 `run_id` 只读；task-scoped worker（`CurrentTaskID` 非空）隐藏，因为 worker 没有产品身份且需要专注单任务；仍须通过 owner/workspace 校验 |
| `team_wait` | Team Run | 按 Run ID 或当前绑定观察，可能协调终态；task-scoped worker 隐藏（不应等待自身 Run）；不能用 child ID 代替 |
| `team_send` / `team_mailbox` / `team_task_spec` / `team_task_context` / `team_task_report` | active Team Run / teammate | 依赖 Team 上下文；Team 结果不通过 child-session wait 读取 |

代码中的边界约束：

- 工具列表按上下文区分产品控制、状态查询、等待与成员协作；不是所有 `team_*` 工具都要求 active Team。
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
| 角色解析与统一装配 | `backend/internal/agentdef/role_spec.go`、`role_spec_definition.go`、`definition.go`、`backend/internal/agentrole/role.go`、`backend/internal/team/team_role_presets.go`、`team_role_snapshot.go`、`backend/internal/runtimehost/assembly.go`、`role_prompt.go`、`backend/internal/toolbroker/spawn_agent_role.go` |
| 编排与调度 | `backend/internal/team/orchestrator.go`、`scheduler.go`、`lease.go`、`path_claims.go` |
| 任务/AgentControl 适配 | `backend/internal/team/agent_task_registry.go`、`agent_projection.go`、`dependency_failure*.go` |
| Worker 执行与路由 | `backend/internal/team/worker_runner.go`、`task_model_route.go`、`context.go`、`mailbox.go` |
| 终态与 summary | `backend/internal/team/terminal_state.go`、`terminal_summary.go`、`summary_snapshot.go`、`team_run_terminal_ref.go`、`final_summary_result.go`、`lead_planner.go` |
| 宿主总结与父会话报告 | `backend/internal/runtimehost/team_summary.go`、`team_mailbox.go`、`backend/internal/agentmailboxadapter/team_report.go` |
| Lead Plan 与 AI Team Composer | `backend/internal/team/team_plan_proposal.go`、`team_composer_contract.go`、`team_composer_proposal.go`、`backend/internal/runtimehost/lead_plan.go`、`lead_plan_service.go`、`team_composer.go`、`backend/internal/api/runtimeapi/team_run_plan_proposal_handlers.go`、`team_composer_handlers.go`、`frontend/src/components/workspace/runtime-teams/runtime-team-run-plan-proposal*.tsx`、`team-template-composer-*.tsx` |
| Team Run 产品资源 | `backend/internal/team/product_resources.go`、`team_run_start.go`、`team_run_lifecycle*.go`、`team_run_session_bindings.go`、`team_run_session_liveness.go` |
| Runtime API | `backend/internal/api/runtimeapi/team_handlers.go`、`team_product_handlers.go`、`team_lifecycle.go`、`team_preflight_handlers.go`、`team_authorization.go` |
| 工具面 | `backend/internal/toolbroker/broker.go`、`team_tools.go`、`team_run_tools.go`、`team_product_tools.go` |
| Run Supervisor | `backend/internal/runsupervisor/supervisor.go`、`backend/internal/runtimehost/team_owner.go` |
| Subagent 对照 | `backend/internal/api/runtimeapi/session_runtime_support.go`、`backend/internal/subagentbatch/types.go`、`backend/internal/agentcontrol/agent_registry.go` |
| Web | `frontend/src/components/workspace/runtime-teams*`、`frontend/src/api/runtime/teams.ts` |
| CLI 本地宿主 | `backend/cmd/aicli/commands/chat_team_lifecycle.go`、`chat_team_binding.go`、`chat_team_drain.go` |
| 真实与浏览器验证 harness | `backend/scripts/team-goal-driven-live-e2e.go`、`team-chat-live-e2e.go`、`frontend/e2e/runtime-teams.spec.ts` |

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
