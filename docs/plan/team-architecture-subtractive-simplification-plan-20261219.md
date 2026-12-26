# Team 架构减法优化方案（功能保留、结构收敛）

> 状态更新于 2026-12-26。P1、P2 已落地。P3 已统一 Run 执行身份、持久化、Worker 恢复及 API/CLI/Chat 生命周期接线。P4 已验证真实 Provider 目标驱动执行。共享协议命名、兼容登记复核和浏览器全量验收仍在跟踪，详见 §11 与 §12。
> 日期：2026-12-19
> 范围：`backend/internal/team`、`backend/internal/runtimehost`、`backend/internal/api/runtimeapi`、`backend/internal/toolbroker`、`backend/cmd/aicli`、前端 `runtime-teams`、相关持久化与文档
> 当前架构基线：[team-architecture.md](../architecture/team-architecture.md)
> 关联历史方案：[agent-team-goal-driven-simplification.md](./agent-team-goal-driven-simplification.md)

## 1. 结论

当前 Team 实现的问题不是“功能太多”，而是**为了承载功能建立过多平行概念、持久化对象、快照层和入口适配层**。角色引用同时存在 `profile_ref` / `agent_ref` 只是最明显的症状，Team 整体对象模型也需要做减法。

本方案的目标是：

1. **保留用户需要的所有 Team 功能**；
2. **减少主概念、表、路由、DTO、快照层和 host 适配**；
3. **每个功能只有一个事实来源**；
4. **禁止为了迁就旧测试或旧内部结构而不断新增兼容分支**；
5. **兼容只允许作为有期限的迁移工具，不允许成为长期架构层**。

一句话目标模型：

```text
RoleSpec（角色属性值对象）
TeamTemplate（唯一模板聚合）
TeamRun（唯一执行聚合）
```

不再把 Profile、Workflow、Blueprint、Plan、legacy Team 作为多套并行产品对象维护。

## 2. 优化原则

### 2.1 先减后加

- 新增一个类型、字段、表、路由或适配层前，必须说明它替代或删除了哪些现有对象；
- 每个实施阶段必须同时列出**删除清单**；只增加不删除的阶段不能验收；
- 禁止为了“以后可能需要”预先抽象多版本、多来源、多兼容分支。

### 2.2 单真相

- 模板只有一个权威定义：`TeamTemplate`；
- 一次执行只有一个权威聚合：`TeamRun`；
- 计划是 `TeamRun` 的组成部分，不是独立 registry；
- 任务、worker、事件、预算、门禁、交付物都归属某个 `TeamRun`；
- 不再把 Product `TeamRun` 投影成另一套 legacy `Team` / `Teammate` 作为执行真相。

### 2.3 测试保护行为，不保护内部结构

- 测试验证用户可见行为和关键不变量，例如：计划 CAS、显式启动、角色策略收窄、任务依赖、事件游标、终态总结；
- 测试不要求保留旧内部类型、旧表、旧 JSON 字段、旧函数名或旧 fallback 分支；
- 现有测试如果依赖将被删除的内部结构，应改写到新契约或删除，不允许为让旧测试继续通过而保留死分支。

### 2.4 兼容是迁移工具，不是产品能力

- 默认不新增兼容层；
- 禁止双写（dual write）、影子表（shadow table）、隐式 fallback 和长期 `Legacy*` / `Compat*` 分支；
- 只有以下两类兼容可进入“兼容登记表”，并必须有移除条件：
  1. 一次性数据迁移脚本：读取旧数据写入新模型，运行时不依赖旧表；
  2. 有外部调用方且无法同步升级的临时只读/路由别名：必须是单向映射、无写路径、有保留截止时间。
- 超过期限或失去存在理由的兼容必须删除。

### 2.5 派生值不持久化

以下内容应由模板快照和 Run 快照计算，不再单独落库成为领域对象：

- effective settings；
- prompt preview；
- 角色投影（Team Profile/RoleSpec → AgentDefinition）；
- 只读的任务/成员视图。

## 3. 当前复杂度盘点

### 3.1 代码与对象规模

截至 2026-12-19：

- `backend/internal/team` 有 89 个非测试 Go 文件，包含 62 个测试文件，约 59,436 行（含测试）；
- 较大的实现文件包括：
  - `sqlite_store.go`：约 6,943 行
  - `agent_task_registry.go`：约 1,917 行
  - `team_plan.go`：约 1,248 行
  - `team_run_start.go`：约 1,244 行
  - `orchestrator.go`：约 1,220 行
  - `preflight.go`：约 1,091 行
  - `teammate_runner.go`：约 1,060 行
  - `product_resources_sqlite.go`：约 924 行
  - `team_run_plan_edit_sqlite.go`：约 896 行
  - `team_profile_registry_sqlite.go`：约 812 行
  - `team_blueprint_sqlite.go`：约 739 行
  - `team_plan_sqlite.go`：约 714 行

规模本身不是唯一问题，但它反映出现有对象层次已经远超“定义 Team、生成计划、启动运行、观察结果”的核心需求。

### 3.2 四组注册表

当前同时存在多组独立 registry：

1. `TeamProfile` / `TeamProfileVersion`
2. `TeamWorkflow` / `TeamWorkflowVersion`
3. `TeamDefinition` / `TeamDefinitionVersion`（内部又对应 Blueprint）
4. `TeamPlan` / `TeamPlanRevision`

每一组都有自己的 CRUD、校验、发布、版本、归档或克隆逻辑；而用户实际需要的是把“团队配置、成员角色、默认计划”保存下来并启动运行。

### 3.3 一次 Run 的多层计划和快照

当前一次 Run 的计划与配置可能分布在：

- published Blueprint revision；
- Team Plan revision；
- TeamRun working snapshot；
- TeamRun plan edit 记录；
- TeamRun execution snapshot；
- legacy Team / Teammate / Task 投影。

对应实现分散在 `team_blueprint*`、`team_plan*`、`team_run_plan*`、`team_run_plan_edit_sqlite.go`、`team_run_start.go`、`team_run_projection_sqlite.go` 等文件中。

这造成：

- 同一份计划需要多层校验、复制和 hash 对齐；
- 编辑、CAS、启动冻结、恢复、兼容读取需要反复适配；
- 出现 bug 时难以判断哪份数据是真相。

### 3.4 两套角色模型和双引用

当前角色定义同时存在：

- `agentdef.Definition`（文件型 Agent Definition）；
- `TeammateProfile` / `TeamProfileVersion`；
- Blueprint 成员的 `profile_ref` 和 `agent_ref` 二选一；
- 运行时最终又统一投影到 `agentdef.RoleSnapshot`。

具体表现：

- `team_blueprint.go` 为 `agent_ref` 增加二选一校验、自定义 `MarshalJSON` 兼容和预留的 `ResolvedProfileReference.Source/AgentRef` 字段；
- Blueprint 发布仍只解析 `profile_ref`，`agent_ref` 是半接入的 schema 分支；
- `agentrole.Resolver` 的 `auto` 路径还要处理文件角色与 Team Profile 的优先级。

这说明角色模型不是缺少一个字段，而是重复定义导致引用层复杂化。

### 3.5 legacy Team 与 Product TeamRun 双真相

当前产品 Run 实际执行方式是：

```text
TeamRun snapshot
  → 投影为 legacy Team + Teammates + Tasks
  → legacy orchestrator / AgentControl task registry 执行
  → 再回写 TeamRun 状态
```

于是同时维护：

- Product Run 状态与 legacy Team 状态；
- Product Run tasks 投影与 AgentControl task records；
- Product Run 成员与 legacy Teammates；
- 两套 host lifecycle、supervisor、summary 与清理适配。

`agent_task_registry.go` 的大体量和 `sqlite_store.go` 的单文件规模，很大程度上来自这层适配与兼容。

### 3.6 入口适配重复

API、本地 CLI、Chat 工具和 Web UI 都在调用 Team 能力，但业务逻辑有时分布在 host-specific adapter 中，导致同一行为在不同入口需要重复实现或重复测试。

## 4. 目标最小架构

### 4.1 唯一角色值对象：`RoleSpec`

`RoleSpec` 是角色属性的唯一 schema：

```text
RoleSpec
  ├── prompt
  ├── description
  ├── provider / model / reasoning_effort
  ├── tools / forbidden_tools
  ├── skills
  ├── read_only / permission_mode
  ├── sandbox / max_turns / completion_requirement
  └── 其他运行时角色属性
```

规则：

- 团队成员直接持有 `RoleSpec`，不再引用 `profile_ref` 或 `agent_ref` 二选一；
- 文件 Agent Definition 是角色预设来源，可以被“选择并复制”为模板成员的 `RoleSpec`，不是模板中的 live reference；
- `subagent_spawn.agent_ref` 仍可显式解析文件 Agent Definition，并使用同一 `RoleSpec` schema 和同一冻结快照逻辑；
- Team 场景不再提供隐式 `auto` 来源推断；来源必须显式或在编辑时完成复制；
- 角色发布后的修改不影响已发布模板或已启动 Run。

> 说明：`TeamProfile` 不再作为独立 Team 领域对象保留。角色预设可以继续来自内置 Agent Definition 或用户文件 Agent Definition；需要复用时复制进 Team Template。

### 4.2 唯一模板聚合：`TeamTemplate`

`TeamTemplate` 合并当前 Blueprint、Profile、Workflow、Plan template 的角色：

```text
TeamTemplate
  ├── template_key / name / description
  ├── goal_template
  ├── planning_mode
  ├── members[]
  │     ├── member_key
  │     ├── display_name
  │     ├── role: RoleSpec
  │     ├── capacity
  │     └── enabled
  ├── default_plan
  │     ├── tasks[]
  │     │     ├── task_key
  │     │     ├── title / prompt
  │     │     ├── assignee_member_key
  │     │     ├── depends_on
  │     │     └── gate（可选，内嵌任务或字段）
  │     └── limits
  ├── policy / preferences
  └── limits
```

- `TeamTemplate` 是可编辑草稿聚合；
- 发布生成唯一不可变 `TeamTemplateRevision`（或 `team_template_versions` 表），保存 canonical config/hash；
- `Workflow` 不再是独立 registry，只是模板内置的默认任务图/阶段配置；
- `TeamProfile` 不再是独立 registry，成员角色是模板的组成部分；
- `TeamPlan` 不再是独立 registry，默认计划只是模板的初值。

### 4.3 唯一执行聚合：`TeamRun`

`TeamRun` 合并当前 Run、Plan、PlanEdit、ExecutionSnapshot、legacy Team/Teammate 投影：

```text
TeamRun
  ├── run_id / owner / workspace
  ├── template_id / template_revision（或纯 goal-driven 来源）
  ├── goal
  ├── config_snapshot          # 创建时冻结的模板/角色配置
  ├── plan                     # 启动前唯一可编辑计划 JSON，带 version CAS
  ├── status / version / attempt
  ├── preflight
  ├── tasks[]                  # 任务、依赖、assignee、attempt、lease、状态
  ├── workers[]                # member_key → session_id + RoleSnapshot
  ├── events[]                 # 唯一事件游标
  ├── budget / gates / artifacts（run 子资源）
  └── summary
```

规则：

- 创建 Run 时从模板初始化 `plan`；
- 计划编辑直接对 `run.plan` 做 CAS，不再创建独立 Plan revision；
- Lead Plan propose 只生成提案；Apply 只更新 `run.plan` 并递增 Run version；
- Start 时校验并冻结 `config_snapshot` / `plan`，之后不可编辑；
- Run 的任务状态、worker 会话绑定、事件和终态是执行真相；
- `GET /team-runs/{id}/tasks|teammates` 只是 Run 内部数据的只读投影，不再有另一套 legacy Team 数据源。

### 4.4 目标持久化表（概念级）

保留/新建：

- `team_templates`
- `team_template_versions`
- `team_runs`
- `team_run_tasks`
- `team_run_workers`（或等价 run 成员绑定表）
- `team_run_events`
- `team_run_budget`
- `team_run_gates`
- `team_run_artifacts`

删除或迁移后废弃：

- `team_profiles` / `team_profile_versions`
- `team_workflows` / `team_workflow_versions`
- `team_definitions` / `team_definition_versions`
- `team_plans` / `team_plan_revisions`
- `team_run_plan_edits`
- `team_run_execution_snapshots`
- legacy `teams` / `teammates` 投影真相表及对应的 TeamControl 适配表（若底层 AgentControl/session store 仍被其他模块使用，则只保留其自身职责，不再作为 Team 执行真相）

> 目标不是简单改表名，而是移除一套独立事实来源。表中的最终命名在实施时与现有 migration 体系对齐。

### 4.5 分层与入口

目标只保留一个 Team 应用层：

```text
HTTP API ─┐
CLI ──────┼──> TeamService（模板 + Run 用例）──> TeamStore / 执行调度
Chat Tools ┘
Web UI ───┘（经 HTTP API）
```

- API、CLI、Chat 工具共享同一个服务实现；
- host 只负责身份/权限/协议适配；
- 一个 supervisor 管理 Run 执行与恢复；
- prompt preview、effective settings 等由同一个 snapshot composition 函数计算，只读、不持久化。

## 5. 减法清单

| 当前对象/分支 | 处理 | 替代 |
| --- | --- | --- |
| `TeamProfile` / `TeamProfileVersion` | 删除独立 registry | 模板成员的 `RoleSpec`；预设来源为内置/文件 Agent Definition |
| `TeamWorkflow` / `TeamWorkflowVersion` | 删除独立 registry | `TeamTemplate.default_plan` |
| `TeamDefinition` / `TeamDefinitionVersion` + Blueprint 双命名 | 合并为 `TeamTemplate` + 不可变 revision | 单一模板模型 |
| `TeamPlan` / `TeamPlanRevision` | 删除独立 registry | `TeamRun.plan`（CAS + 启动冻结） |
| `team_run_plan_edits` / 多层 execution snapshot | 合并 | `TeamRun.version` + `plan/config snapshot` + 事件审计 |
| Blueprint `profile_ref` + `agent_ref` 双引用 | 删除 | 成员内嵌 `RoleSpec`，导入时复制 |
| Blueprint `agent_ref` 预留类型、序列化兼容、校验、快照字段 | 直接删除 | 无；当前尚未形成真实发布链路 |
| legacy `Team` / `Teammate` 作为执行真相 | 删除/退役 | `TeamRun` 的 tasks/workers 聚合 |
| `AgentControlTaskRegistry` 双写投影（若仅服务 Team） | 删除或降为只读查询适配 | Run 任务表为唯一真相 |
| API/CLI 两套 host lifecycle 业务逻辑 | 合并 | 单一 `TeamService` + host 薄适配 |
| Team 场景 `auto` 来源 fallback | 删除 | 显式角色来源/编辑时复制 |
| 派生持久化状态（effective settings/preview 等） | 删除持久化 | 由 frozen snapshot 计算 |
| 旧 `/team-profiles`、`/team-workflows`、`/team-plans`、legacy `/teams/*` 写入面 | cutover 后删除 | 新 `/team-templates`、`/team-runs` 契约 |

不删除的 Team 功能：

- 模板编辑/校验/发布、AI Composer；
- 成员角色配置、工具/技能/权限收窄；
- 目标驱动计划、Lead Plan 提案与人工 Apply；
- Run draft、Plan CAS、Preflight、显式 Start；
- 任务依赖、调度、worker session、结构化结果回传；
- pause / resume / cancel / retry；
- 事件、timeline、attempt、终态和 summary；
- budget、review gate、artifact（作为 Run 子资源保留）。

## 6. 兼容与测试约束（防止“测试驱动兼容膨胀”）

### 6.1 不把内部测试当兼容契约

以下旧内容**不是**必须保留的兼容契约：

- Go 内部 struct/function/type 名称；
- 旧 DTO 字段、旧 JSON wrapper、旧 query 参数别名；
- 旧 SQLite 表和列；
- 旧 handler 函数与内部 mock；
- 仅为了旧测试通过的 fallback、`Legacy*`、`Compat*`、`auto` 分支。

处理方式：

- 把依赖旧内部结构的测试重写为行为测试；
- 不保留死代码来满足旧断言；
- 删除的 API/路由同步更新前端、CLI、Chat 工具和测试；
- 只对真实外部契约保留必要迁移，不对内部实现做“测试兼容”。

### 6.2 兼容登记表

任何被允许的兼容项必须登记：

| 字段 | 要求 |
| --- | --- |
| 兼容项 | 具体字段/路由/表 |
| 存在原因 | 只有数据迁移或真实外部调用方 |
| 读写边界 | 只读优先；禁止双写 |
| 保护测试 | 必须有防误用测试 |
| 移除条件 | 明确版本/日期/迁移完成条件 |
| 负责人 | 必须可追踪 |

默认值为“无兼容项”。没有登记表的兼容代码不得合入。

### 6.3 迁移策略

- **无现存数据的环境**：直接删除旧表和旧路由，不保留迁移层；
- **有现存已发布模板/Run 的环境**：提供一次性 importer：
  - 把 Profile/Workflow/Blueprint/Plan 折叠为 `TeamTemplate` + revision；
  - 把未终态 Run 转为 `TeamRun`；已终态历史 Run 只读归档；
  - importer 运行后，旧写入面关闭；
  - 运行时不再读取旧表，不保留旧解析器 fallback。
- 外部查重键只保留一套：例如模板统一使用 `template_id` / `template_key`，不再长期同时暴露 `definition_id` / `blueprint_key` 等别名；工具提示和测试随新契约更新。

### 6.4 测试分层

1. **纯函数/状态不变量测试**：RoleSpec 校验、计划校验、CAS、状态转换、权限收窄；
2. **服务层测试**：TeamTemplate/TeamRun 用例，SQLite 与重开恢复；
3. **公共接口契约测试**：HTTP、Chat tools、CLI client 的真实调用路径；
4. **端到端**：
   - 隔离 SQLite + 真实 provider 的 goal-driven Team Run；
   - 浏览器 E2E（Web Studio/模板编辑/提案审核/Run 监控）；
   - 迁移 importer 的 fixture 测试（仅在有迁移需求时）。

禁止：

- 复制旧架构测试夹具来保留旧结构；
- 为通过旧测试新增兼容字段；
- 只测 mock AP​​I 而不测真实服务装配；
- 用“测试全绿”替代删除验收：阶段结束时必须同时验证旧路径已不存在。

### 6.5 反模式清单

以下行为在实施中直接判定为不合规：

- 新增 `*Legacy`、`*Compat`、`*Fallback` 而没有兼容登记项；
- 新旧两条写入路径同时存在；
- 新模型写一份、旧模型再投影一份；
- 为了保持旧测试新增重复 DTO / 重复表 / 重复 resolver；
- Team 成员继续支持未接通的二选一角色引用；
- 隐式 `auto` 来源回退掩盖配置错误；
- 保留已无调用方的旧路由只为兼容未知未来。

## 7. 分阶段实施计划

每个阶段都必须“先删除/替换，再验收”，禁止留下永久并行路径。阶段之间按依赖顺序推进；如果某一阶段无法在不新增兼容层的情况下完成，先停下来修改测试或拆分阶段，不向旧架构妥协。

### P0：外部行为契约与基线冻结

目的：明确哪些行为必须保留，哪些内部结构可以删除。

工作项：

- 列出当前真实外部入口及其用户可见行为：
  - Web Team Studio / 模板编辑 / Run 监控；
  - `available_teams` 与 Chat Team 工具；
  - `team_run_*` 工具；
  - 当前仍被 CLI/Web 调用的 HTTP API；
  - `subagent_spawn.agent_ref` 的普通 Agent 行为。
- 把现有测试分为：
  - 行为契约测试：保留并迁移到新公共接口；
  - 实现耦合测试：重写或删除；
  - 旧表/旧内部 DTO/旧 fallback 测试：随实现删除，不保留兼容。
- 记录当前 baseline 证据：
  - 隔离 SQLite + 真实 provider goal-driven E2E；
  - 浏览器 E2E（模板/提案/Run UI）；
  - 定向 Go/前端测试。
- 建立“兼容登记表”，初始为空；只有真实外部调用方或一次性数据迁移可以新增条目。

退出条件：

- 外部行为清单明确；
- 旧内部测试和数据结构的处置清单明确；
- 确认哪些环境存在旧数据需要一次性 importer；
- 禁止再向旧模型添加新字段、新表或新分支。

### P1：角色与模板收敛（RoleSpec + TeamTemplate）

目的：消除双角色模型、四个模板/角色 registry 和 Blueprint 双引用。

工作项：

- 定义唯一 `RoleSpec` 值对象，并让以下路径共用同一 schema 与冻结语义：
  - 文件 Agent Definition 解析后的运行角色；
  - `subagent_spawn.agent_ref`；
  - TeamTemplate 成员内嵌角色。
- 定义 `TeamTemplate` 与唯一的不可变 `TeamTemplateVersion`：
  - 成员直接保存 `RoleSpec`；
  - `default_plan` 内嵌默认任务图/阶段配置；
  - 模板发布时冻结完整 config、角色和默认计划，计算 canonical hash。
- Agent Definition 只作为预设/导入来源：
  - 编辑器选择 Agent Definition 后复制成模板成员的 `RoleSpec`；
  - 不建立 Team 场景的 live `agent_ref`；
  - 不再有 `profile_ref` / `agent_ref` 二选一。
- 更新 API / Chat 工具 / Web Studio / Composer：
  - 对外统一 `template_id`、`template_key`，移除 `definition_id` / `blueprint_key` 双命名；
  - 模板目录和 `available_teams` 由 `TeamTemplateVersion` 提供；
  - Composer 输出 `TeamTemplate` 提案。
- 删除：
  - `TeamProfile` / `TeamProfileVersion` 及对应 SQLite/handler/UI；
  - `TeamWorkflow` / `TeamWorkflowVersion` 及对应 SQLite/handler/UI；
  - `TeamDefinition` / `TeamDefinitionVersion` 命名与 Blueprint 双结构；
  - `TeamBlueprintMember.ProfileRef/AgentRef`、`TeamBlueprintAgentReference`；
  - `agent_ref` 的 `MarshalJSON` 兼容分支、校验、预留 resolved snapshot 字段；
  - Team 场景的 `auto` 角色来源 fallback。

退出条件：

- 发布并列出模板时不需要 Profile/Workflow registry；
- Team 成员进入 Run 后得到冻结 `RoleSnapshot`，且工具/技能/权限仅收窄；
- `subagent_spawn.agent_ref` 行为不退化；
- 旧 Profile/Workflow/Blueprint 类型和路由不再被新代码引用，有一次性 importer 则独立存在并在完成后移除运行时依赖。

### P2：Run 计划与快照收敛

目的：将计划从独立 registry 收回到 Run 聚合，消除多层快照。

工作项：

- `TeamRun` 保存：
  - `template` 来源引用（如有）与创建时冻结的 `config_snapshot`；
  - `plan` JSON；
  - `version`（同时服务计划编辑 CAS 和 Run 操作 CAS）；
  - Preflight、state、summary 等 Run 状态。
- 创建 Run 时：
  - 从 `TeamTemplate.default_plan` 初始化 `plan`；
  - 纯 goal-driven Run 可从空计划/模板阶段开始，由 Lead Plan propose 生成提案。
- 计划编辑：
  - `GET/PUT /team-runs/{id}/plan` 直接读写 `run.plan`；
  - `proposal_hash` / CAS 校验在同一 Run version 上完成；
  - `PlanEdit` 只作为 Run 事件/审计信息，不再独立建表成为第二状态。
- 启动：
  - preflight 检查 `run.plan` 与 `config_snapshot`；
  - Start 在 Run 聚合内确认版本与状态，冻结执行所需 config/plan，锁定后续编辑；
  - 不再另外保存 `TeamRunExecutionSnapshot` 业务表作为第二份计划真相。
- 删除：
  - `TeamPlan` / `TeamPlanRevision` registry、handler、client、UI；
  - `team_run_plan_edit_sqlite.go` 中独立的计划状态与表；
  - `team_run_execution_snapshots` 独立层（必要的历史审计信息进入 Run 事件或冻结字段）；
  - Workflow/Plan 相关的旧 UI 导航和编辑入口。

退出条件：

- Plan propose 只读，不生成 Run 副作用；
- 过期 CAS 返回冲突，不会自动覆盖；
- 未应用计划启动被 preflight 阻止；
- 启动后计划不可编辑；
- 重开数据库后 `TeamRun.plan`、版本、事件和冻结配置一致。

### P3：执行真相收敛（TeamRun 直接执行）

目的：删除 Product `TeamRun` → legacy `Team`/`Teammate`/任务投影的双真相。

工作项：

- 定义唯一 `TeamService` 应用层：
  - 模板用例：create/update/validate/publish/get/list；
  - Run 用例：create/plan/preflight/start/pause/resume/cancel/retry/events/tasks/workers/summary；
  - API、CLI、Chat tools 全部调用该服务，不在 host 中复制业务状态机。
- `TeamRun` 直接拥有：
  - tasks（依赖、assignee、状态、attempt、lease、path claims 等执行字段）；
  - workers（member_key → session_id + `RoleSnapshot`）；
  - events（唯一事件游标）；
  - budget/gates/artifacts 子资源。
- 调度器/orchestrator 以 `run_id` 为入口：
  - 直接读取 Run tasks 和 workers；
  - 通过统一的 worker session provisioner 创建/恢复 worker；
  - 不再先把 Run 复制成 legacy Team 再执行、再把结果投影回 Run。
- 合并 supervisor 与生命周期：
  - API host 和本地 CLI host 共用同一 supervisor/lifecycle 逻辑；
  - 只保留宿主所需的 session storage 与身份适配。
- 删除：
  - `team_run_projection_sqlite.go` 等 Product Run 到 legacy Team 的投影写入路径；
  - legacy `teams`、`teammates` 作为 Team 执行真相的持久化；
  - legacy `/api/runtime/teams/*` 写面与对应旧前端/CLI 调用；
  - `agent_task_registry.go` 中仅为 Team 双写/同步存在的适配；若 AgentControl 仍有独立消费者，则只保留其自身职责或只读查询适配，不能成为第二执行真相；
  - API/CLI 重复的 lifecycle/supervisor 实现。

退出条件：

- 一次 Run 的任务、worker session、事件、终态、summary 只来自 `TeamRun` 聚合；
- 同 session 串行、lease/fencing、path claim、pause/cancel/retry 等行为不退化；
- 重启后可按 `run_id` 恢复运行与终态协调；
- API、CLI、Chat 工具和 Web 看到同一份任务/成员/事件数据。

### P4：旧实现清理与最终验收

工作项：

- 删除旧表、旧类型、旧 handler、旧路由、旧前端页面和旧测试夹具；
- 更新架构基线文档、用户指南与代码地图，不保留两套架构说明；
- 清理所有兼容登记项：要么已删除，要么仅剩有到期条件的只读历史归档；
- 全仓搜索确认旧概念不再出现在活动代码路径：
  - Blueprint 双引用：`profile_ref` / `agent_ref` 在 TeamTemplate 中不存在；
  - 旧 registry：`TeamProfile`、`TeamWorkflow`、`TeamPlan` 活动代码不存在；
  - 旧执行层：`team_run_projection`、legacy Team 写路径不存在；
  - 未登记 `Legacy` / `Compat` / `Fallback` 分支不存在。
- 跑完整功能验证：
  - 模板创建/发布/目录；
  - Run 创建/计划提案/CAS/Preflight/显式 Start/Worker 执行/终态/summary；
  - pause/resume/cancel/retry、budget、gate、artifact；
  - API、CLI、Chat 工具、Web 浏览器 E2E；
  - 真实 provider 隔离 SQLite E2E。

退出条件：

- 目标架构只有 `RoleSpec`、`TeamTemplate`、`TeamRun` 三个主概念；
- 一次 Run 只有一份计划、一份配置快照、一份任务/事件真相；
- 所有保留功能通过行为与 E2E 验证；
- 兼容登记表为空，或仅剩明确到期的只读历史归档项；
- 本方案的删除目标全部落地，而不是“新旧并存但新路径可用”。

## 8. 验证与验收标准

### 8.1 功能验收矩阵

| 功能主线 | 必须保持的行为 | 新架构上的实现位置 |
| --- | --- | --- |
| 模板管理与发布 | 创建/编辑/校验/发布/版本读取；草稿不影响已发布版本 | `TeamTemplate` / `TeamTemplateVersion` |
| Chat 团队目录 | 只返回 owner/workspace 范围内已发布模板；`team_run_create` 使用单一查找键 + version | 模板查询服务 + Chat directory adapter |
| 角色配置 | 成员携带 prompt、模型偏好、工具/技能 allowlist、只读/权限策略；只能收窄 | 成员内嵌 `RoleSpec`，启动时冻结 `RoleSnapshot` |
| Agent Definition 复用 | 可作为模板成员角色的编辑预设；`subagent_spawn.agent_ref` 仍能显式解析文件角色 | RoleSpec 转换 + 统一快照解析 |
| AI Composer | 生成模板提案，校验引用与 findings；Apply 只回填编辑内容，不自动发布/启动 | TeamTemplate service + tool-free composer adapter |
| Run 计划 | 支持 `default_plan` 初始化、Lead Plan propose、人工编辑、CAS、冲突拒绝 | `TeamRun.plan` + `TeamRun.version` |
| Preflight 与 Start | 空/无效计划被阻止；显式用户批准；Start 冻结配置/计划；不提前创建 worker session | TeamRun service 状态机 |
| 任务与 Worker 执行 | 任务依赖、并发限制、同 session 串行、lease/fencing、path claim、结构化 outcome | TeamRun tasks/workers + orchestrator |
| Run 控制 | pause/resume/cancel/retry；重试不污染旧执行快照；幂等与 CAS 有效 | TeamRun service |
| 事件与观察 | 单调事件 cursor、任务/成员状态读取、终态 summary 与父会话报告 | Run 事件表 + terminal summary |
| Budget / Gate / Artifact | Run 级限制、门禁判定与 rework、artifact 上传/下载/清理 | Run 子资源表与服务 |
| Web 浏览器路径 | 模板编辑、提案审核、Run 启动/监控/控制/面板可操作 | 更新后的 runtime-teams UI |

### 8.2 架构验收指标

以下指标需要同时满足：

1. 活跃 Team 领域只有三个主概念：
   - `RoleSpec`
   - `TeamTemplate`
   - `TeamRun`
2. 模板成员只有一个角色表示：内嵌 `RoleSpec`；
   - 不存在 `profile_ref` / `agent_ref` 两套 TeamTemplate 引用字段；
3. 一次 Run 只有一份可编辑计划 JSON、一个 version、一份冻结配置；
   - 不存在独立 TeamPlan registry、PlanEdit 表、ExecutionSnapshot 双真相；
4. 一次 Run 的任务/worker/事件/终态只有一个事实来源；
   - 不存在 legacy Team 投影写路径和双写；
5. API、CLI、Chat 工具、Web 共享一个应用服务；
   - 不存在 host 内复制状态机；
6. 兼容登记表为空，或只含明确到期时间的只读历史归档项；
7. 每个阶段记录净变化：
   - 删除的文件/函数/表/路由数量；
   - 删掉的旧测试及改写后的行为测试；
   - 是否出现新的兼容分支或并行写路径。

阶段验收不能只看“测试通过”。还必须做删除验收：用仓库搜索、路由表和数据库 schema 确认旧路径已不存在，而不是仅被新路径覆盖。

### 8.3 测试原则

- 领域层：验证 `RoleSpec` 规范化、权限收窄、计划校验、CAS、状态机、任务调度不变量；
- 服务层：验证模板发布、Run 生命周期、重开数据库后的恢复、幂等、冲突；
- 接口层：HTTP、Chat tools、CLI 使用真实服务（不以 mock 替代核心装配）；
- 端到端：
  - 隔离 SQLite + 真实 provider 的 goal-driven Team Run；
  - 浏览器 E2E 覆盖模板编辑、计划提案、显式启动（不自动启动）和 Run 观察；
  - 若存在旧数据，增加一次性 importer fixture 测试，但不在运行时保留旧解析 fallback。
- 删除旧测试时，必须保留对应行为的新测试；不允许以“删掉难改的测试”替代功能验证。

## 9. 范围边界与非目标

本方案只收敛 Team 架构，不扩大产品范围：

- **不做** Team-scoped Memory；
- **不做** 新的规划器、字段级 Plan Graph Editor、新的 Gate 身份认证体系；
- **不重写** session/Agent runtime 底层；复用现有 session/provider/task 基础能力，但 Team 不再维护第二套任务真相；
- **不改变** `subagent_spawn.agent_ref` 的普通子 Agent 语义；
- **不改变** owner/workspace 身份边界、权限只收窄原则和显式 Start 审批要求；
- **不保留** legacy Team 兼容路径作为长期第二产品模型。

## 10. 风险与决策规则

### 10.1 主要风险

1. **历史数据兼容**
   - 已发布模板或运行中的 Run 可能使用旧 Profile/Workflow/Blueprint/Plan。
   - 处理：一次性 importer + 迁移测试；历史已终态 Run 只读归档；运行时不双读旧表。

2. **并发与恢复语义退化**
   - 当前任务 lease/fencing、path claim、同 session 串行、重启恢复依赖多层代码。
   - 处理：先提取行为不变量测试，再替换存储与调度；真实隔离库 E2E 作为回归门禁。

3. **前端与 Chat 工具契约迁移**
   - 模板、角色、计划的字段和资源名会变化。
   - 处理：同一切片更新前端、Chat 工具、CLI client 与测试，不新增长期双命名。

4. **旧测试阻力**
   - 大量测试绑定内部结构或旧投影。
   - 处理：重写为公共行为测试；不为了旧测试新增兼容字段/分支。

5. **阶段中途形成双路径**
   - 新旧模型并行容易长期化。
   - 处理：每个阶段设定切换点；旧写路径在阶段退出前关闭；若无法关闭，暂停新阶段，不通过兼容层绕过。

### 10.2 升级为重新评审的条件

出现以下任一情况，应停止该阶段并回到方案评审，而不是在代码里补兼容：

- 需要同时双写新旧两套 Team 存储；
- 需要为旧内部测试保留 Blueprint `profile_ref` / `agent_ref` 双分支；
- 需要保留独立 TeamProfile/Workflow/Plan registry 才能跑通新主路径；
- 需要两个任务真相源或两个 supervisor；
- 无法在不改变用户可见功能的前提下删除旧路径。

## 11. 实施跟踪清单

- [ ] **P0** 外部行为契约、测试分类、兼容登记表（初始为空）
- [x] **P1** `RoleSpec` + `TeamTemplate` / `TeamTemplateVersion` 落地
- [x] **P1** 删除独立 TeamWorkflow/TeamWorkflowVersion registry 及对应 SQLite/API/工具/UI（改为 Blueprint 内嵌 workflow）
- [x] **P1** 删除 TeamProfile/TeamProfileVersion registry 及对应 SQLite/API/UI（Blueprint 改为内嵌 `RoleSpec`，migration 47）
- [x] **P1** 删除 TeamDefinition/TeamDefinitionVersion 与 Blueprint 双命名及残留 `profile_ref`
- [x] **P1** Agent Definition 预设导入 + `subagent_spawn.agent_ref` 共用 RoleSpec 快照
- [x] **P2** `TeamRun.plan` 内聚、CAS、Lead Plan propose/apply、Start freeze
- [x] **P2** 删除 TeamPlan/PlanRevision/PlanEdit/ExecutionSnapshot 独立层
- [x] **P3** Run 直接调度 tasks/workers/events，删除 legacy Team 投影真相（migrations 50～54，任务复用 AgentControl）
- [x] **P3** 合并 API/CLI/Chat 共享服务与 supervisor/lifecycle（2026-12-26，宿主保留会话与事件适配）
- [ ] **P3** 评估 AgentControl 共享协议中的 `team_id` / `TeammateID` 外部兼容边界
- [ ] **P4** 清理旧表、旧路由、旧 UI、旧类型、旧测试夹具
- [x] **P4** 真实 Provider 目标驱动 Team E2E（2026-12-26，3/3 任务完成，原生总结就绪）
- [x] **P4** 真实聊天创建草稿、显式启动与父邮箱回报（2026-12-26，3/3 任务完成，父邮箱收到 1 条匹配 Run 的完成报告）
- [ ] **P4** 全量行为验收与浏览器 E2E
- [ ] **P4** 确认兼容登记表为空或仅剩到期只读归档项

> 实施记录原则：每完成一个阶段，在本文件对应项记录提交/文件/测试证据与删除结果；未完成删除清单的阶段不得标记为完成。

## 12. 实施记录

### 2026-12-19：P1 第一刀（Blueprint 双引用减法）

已完成：

- 删除 `TeamBlueprintAgentReference`、`TeamBlueprintMember.AgentRef`、自定义 `MarshalJSON` 兼容分支；
- 删除 Blueprint 校验中 `profile_ref` / `agent_ref` 二选一、`agent_ref` 来源/版本校验及 `binding_id` 的 `agent_ref` 特例；
- 删除严格嵌套字段解析中的 `members[].agent_ref` 分支，`agent_ref` 现在作为未知字段被拒绝；
- 删除 `TeamBlueprintResolvedProfileReference.Source` / `AgentRef` 预留字段，恢复 Profile-only 必填快照字段；
- 更新当前架构基线、历史目标驱动方案及相关说明，删除“Blueprint `agent_ref` 发布尚未启用”的过期描述；
- 保留普通子 Agent 的 `subagent_spawn.agent_ref`，不影响既有角色解析和角色快照链路。

验证：

```text
GOMAXPROCS=2 go test -p 1 ./internal/team \
  -run 'TestValidateTeamBlueprint|TestSQLiteTeamBlueprint|TestTeamBlueprint' -count=1
```

结果：通过。新增 `TestValidateTeamBlueprintRejectsMemberAgentRef` 覆盖仅 `agent_ref` 与 `profile_ref + agent_ref` 两种输入，均返回 `members[0].agent_ref` 的 `unknown_field`。

尚未完成：Team Profile/Workflow/Plan 注册表收敛、成员的 `RoleSpec` 内嵌、TeamTemplate/TeamRun 聚合重做、legacy Team 去投影、API/CLI/前端契约迁移与 P4 删除验收。

### 2026-12-19：P2.1（删除 TeamPlan 独立 registry）

已完成：

- 删除 `TeamPlan` / `TeamPlanRevision` registry 类型、`TeamPlanRegistry` 接口、`team_plan_sqlite.go`、`team_plan_handlers.go` 及 `/api/runtime/team-plans*` 路由；
- 新增 migration 44，删除 `team_plans`、`team_plan_revisions`、`team_plan_idempotency` 三张表及触发器；
- 保留纯编译器 `CompileTeamPlanFromBlueprint` / `TeamPlanConfig`；Workflow-backed Blueprint 在 `CreateTeamRunDraft` 事务内直接编译计划，写入 Run snapshot 的 `compiled` 计划与 Blueprint revision 来源；
- 删除 Run Plan `POST` bind 接口、`bound_revision` 来源、`TeamRun` / `TeamRunPlanEdit` 的 `plan_id` / `plan_revision` / `plan_revision_id` 字段；草稿期只保留 `GET` 读取与 `PUT` CAS 编辑（`manual` 或 Lead 提案应用）；
- 删除聊天工具 `team_list_plans`、`team_compile_plan`、`team_read_plan` 及其 schema/审计/策略登记；`team_run_create` 不再接受 `plan_id` / `plan_revision`；
- 删除前端独立 Plan 面板、Plan 编译对话框、Team Studio Plan binding、Plan 注册表 API/类型/同步事件；Run Plan 面板改为从 `run.config_snapshot.plan_config` 读取初始编译计划；
- 更新当前架构基线与用户指南，删除 `/team-plans`、`bound_revision`、`plan_id + plan_revision` 等过期说明。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team ./internal/toolbroker ./internal/toolregistry ./internal/policy -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi -run 'Test(TeamRun|TeamBlueprint|TeamProduct|TeamDirectory|TeamComposer|StartTeamRun|LeadPlan)' -count=1`：通过；
- 前端 `npm test -- --run src/api/runtime/team-run-plan.test.ts src/api/runtime/teams.test.ts src/components/workspace/runtime-teams`：35 个文件、202 项通过；
- `npx tsc -b`、`npm run build`、`npm run lint:i18n`：通过；
- `npx playwright test e2e/runtime-teams.spec.ts --reporter=list`：更新后的 Blueprint → Run 两阶段 E2E 通过；
- `go test ./internal/... ./cmd/... -run '^$'`：全部可编译（`backend/scripts` 目录存在既有多个 `main` 声明，未作为本阶段回归）。
- `GOMAXPROCS=2 go test -p 1 ./cmd/aicli/commands -run 'Test(LocalTeamPlanProposer|ApplyLocalRoleSnapshot)' -count=1`：通过；
- `go build -o /tmp/team-goal-driven-live-e2e.exe scripts/team-goal-driven-live-e2e.go`、`go build -o /tmp/team-chat-live-e2e.exe scripts/team-chat-live-e2e.go`：通过；
- `docs/architecture/team-product-direction-implementation-architecture.md` 中的 `/team-plans` 与 draft binding 过期说明已同步删除。

该阶段结束时尚未完成：PlanEdit / ExecutionSnapshot 表收敛、Team Profile/Workflow 注册表收敛、`RoleSpec` / `TeamTemplate` 聚合、legacy Team 去投影、Chat/API/CLI 最终契约收敛与 P4 删除验收。

### 2026-12-19：P2.2（收敛 PlanEdit / ExecutionSnapshot 第二状态层）

已完成：

- 删除 `TeamRunPlanEdit`、`TeamRunPlanState`、`TeamRunExecutionSnapshot` 类型，以及 `TeamRun` 上的 `plan_edit_revision` / `execution_snapshot_id` / `execution_snapshot_checksum` 字段；`TeamRunAttempt` 只保留源自 Run 自身的 `snapshot_checksum`；
- 删除 `team_run_plan_edit_sqlite.go`（替换为 `team_run_plan_sqlite.go`）：`GET /team-runs/{id}/plan` 直接返回 Run，`PUT` 以同一个 `TeamRun.version` 做 CAS 并直接重写 Run snapshot；计划来源、更新者/时间与 `proposal_hash` 写入 Run snapshot 审计字段，不再维护独立 PlanEdit 表或 Plan 更新幂等表；
- Start 不再创建执行快照副本：Run 从 draft 转为 active 即冻结同一份 Run snapshot；prompt preview、retry/replan、gate rework 与 budget 读取都直接使用 Run snapshot；
- 新增 migration 45：删除 `team_run_plan_edits`、`team_run_execution_snapshots` 两张表和对应触发器，并删除 `team_runs` 的三个旧列；
- API 响应删除 `plan_edit` 与 `execution_snapshot` 字段；前端删除 `RuntimeTeamRunPlanEdit` / `RuntimeTeamRunExecutionSnapshot` 类型和旧字段，Plan panel 直接读取 Run snapshot 的 `plan_config`、`plan_source` 与 `plan_content_hash`，Start 后按 Run 状态只读；attempt panel 改为展示 Run snapshot hash；
- 更新依赖旧模型的测试与 E2E fixture，验证 CAS 冲突、快照审计字段、Start 冻结同一快照，以及旧表/旧列已被 migration 45 删除。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team -run 'Test(SQLiteTeamRunPlan|SQLiteTeamRunFreezesMemberBinding|TeamRunSchema3|TeamRunPlan|TeamRunDraftCompilesWorkflowPlan|LeadPlan)' -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/team -count=1`：整包通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/team -run 'TestSQLiteStoreMigratesAgentControlTaskDifficultyMetadata' -count=1`：通过（含 migration 45）；
- `GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi -run 'Test(TeamRunPlan|LeadPlanAPI|TeamRunBlueprint|TeamRunStart|TeamRunLifecycle)' -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi -run 'Test(TeamRun|TeamBlueprint|TeamProduct|TeamDirectory|TeamComposer|StartTeamRun|LeadPlan)' -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./cmd/aicli/commands -run 'TestLocalTeamPlanProposer' -count=1`：通过；
- `go build -o /tmp/team-goal-driven-live-e2e.exe scripts/team-goal-driven-live-e2e.go`：通过；
- `go test ./internal/... ./cmd/... -run '^$'`：全部可编译；
- 前端 `npm test -- --run src/api/runtime/team-run-plan.test.ts src/api/runtime/teams.test.ts src/components/workspace/runtime-teams`：35 个文件、202 项通过；
- `npx tsc -b`、`npm run build`、`npm run lint:i18n`：通过；
- `npx playwright test e2e/runtime-teams.spec.ts --reporter=list`：6 项通过。

尚未完成：Team Profile/Workflow 注册表收敛、`RoleSpec` / `TeamTemplate` 聚合、legacy Team 去投影、Chat/API/CLI 最终契约收敛与 P4 删除验收。

### 2026-12-19：P1 第二刀（删除独立 Workflow registry）

已完成：

- 删除 `TeamWorkflowRegistry`、`TeamWorkflowStatus`、`TeamWorkflowVersion`、`TeamWorkflowResolvedReference`、`TeamBlueprintWorkflowReference`，以及 Workflow CRUD/publish/archive/clone/get/read API、SQLite 实现、工具、权限和命名登记；
- `TeamBlueprint` 改为内嵌 `TeamBlueprint.Workflow *TeamWorkflowConfig`（JSON 字段 `workflow`）；发布时校验并冻结内嵌配置，创建 Run 时直接编译进 Run snapshot；`goal_driven` Blueprint 禁止同时携带内嵌 workflow；
- 删除 Blueprint 校验中对缺失 `workflow_key` / `name` 的隐式自动填充，内嵌 workflow 必须按完整 schema 显式配置；
- 删除 Chat Composer 的 Workflow registry 引用解析/生成，`team_workflow_*` 工具与 Agent Control 命名登记；Composer 提示收敛为只生成 `goal_driven` Blueprint 且省略 workflow；
- 删除前端 Workflow API、类型、面板、编辑器、导航和快捷创建入口；Blueprint editor 改为编辑内嵌 `workflow` JSON 字段，并清理对应 i18n 键；
- 新增 migration 46 `drop_team_workflow_registry`：删除 `team_workflows`、`team_workflow_versions` 表及 `team_definition_versions.resolved_workflow_json` 列；
- 更新 `docs/user-guide/team.md`、`docs/architecture/team-architecture.md`、`docs/architecture/team-product-direction-implementation-architecture.md` 与 E2E/脚本 fixture。

删除验收：

- 全仓搜索已删除的 Workflow registry 符号、`workflow_ref` / `resolved_workflow`、`/team-workflows` 路由和 `team_*_workflow` 工具后，生产代码无残留；仅剩历史 migration 中旧表/旧列的创建与 migration 46 的删除 SQL、`sqlite_store_test.go` 中“旧表和旧列已删除”的断言，以及明确标注为历史设计的文档；
- `sqlite_store_test.go` 断言 `team_workflows`、`team_workflow_versions` 不存在、`team_definition_versions.resolved_workflow_json` 不存在，且当前 migration 版本为 46。

本轮审计复核（2026-12-19）：

- `GOMAXPROCS=2 go test -p 1 ./internal/... ./cmd/... -run '^$'`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/team ./internal/toolbroker ./internal/toolregistry ./internal/policy -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi -run 'Test(TeamBlueprint|TeamComposer|TeamRun|StartTeamRun|TeamProduct|TeamDirectory)' -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/runtimehost ./cmd/aicli/commands -run 'Test.*(Team|Composer|LeadPlan|Role|PlanProposer)' -count=1`：通过；
- 前端 `npm test -- --run src/api/runtime/team-run-plan.test.ts src/api/runtime/teams.test.ts src/components/workspace/runtime-teams`：32 个文件、181 项通过；
- `npm run lint:i18n`：通过（1182 文件、0 violations）；
- `npx playwright test e2e/runtime-teams.spec.ts --reporter=list`：6 项通过；
- 本轮未重跑真实 provider E2E。

尚未完成（整个 P1 仍不得标记为完成）：

- `TeamProfile` / `TeamProfileVersion` registry 及对应 SQLite、API、工具、前端 Profile 面板仍存在；
- `TeamDefinition` / `TeamDefinitionVersion` 与 Blueprint 双命名、`profile_ref`、`TeamBlueprintResolvedProfileReference` 仍存在；`RoleSpec` / `TeamTemplate` 尚未落地；
- `TeamRun` 仍保留 `legacy_team_id` 投影语义，Start 仍投影为 legacy Team 执行（P3）；
- legacy 表/路由/类型清理、兼容登记表复核与 P4 最终验收尚未完成。

### 2026-12-19：P1 第三刀（删除 TeamProfile registry，Blueprint 内嵌 RoleSpec）

已完成：

- `TeamBlueprint` 改为自包含配置：`lead` 为内嵌 `RoleSpec`，`members[].role` 为内嵌 `RoleSpec`；删除 `lead_profile_ref`、`profile_ref`、`TeamBlueprintResolvedProfileReference`、`TeamBlueprintProfileReference`、`TeamBlueprintRevisionEnvelope` 等旧引用类型与校验分支；`goal_driven` 仍禁止内嵌 workflow；
- 删除 Team Profile registry 的生产路径：Profile store/handler/types/tools/policy capability/路由、`team_profiles`/`team_profile_versions` 表与 `team_definition_versions.resolved_profiles_json` 列；新增 migration 47 `embed_team_roles_and_drop_profile_registry`，一次性把旧 Blueprint、发布版本、Run snapshot（含 blueprint_config、resolved_profiles、runtime config、effective settings）、teammates/member bindings 转换为内嵌角色与 `member_key`，同时数据迁移前的只读兼容分支全部删除；
- 新增静态角色预设目录 `GET /api/runtime/team-role-presets`（`team.BuiltInRolePresets()`，9 个内置 RoleSpec 模板）；预设只作为编辑器复制来源，不持久化 registry、不做运行时引用；
- Agent Definition 作为唯一可复用文件角色来源：`agentrole` 只解析文件 Agent Definition（无版本）与内置 `team_role` 预设，删除 TeamProfile fallback；`subagent_spawn.agent_ref` 仍只指向文件 Agent Definition；前端 Blueprint role editor 支持从静态预设与 Agent Definition 复制 RoleSpec；
- Team Run snapshot schema 升级到 5：删除 `resolved_profiles` 与旧 schema 1/3/4 兼容读取；effective settings 从 Blueprint 内嵌 RoleSpec 与 Run config 合并；prompt composer 的 `profile_role` 收敛为 `role_spec`，manifest 删除 `profile_version_pinned`；goal-driven draft 的 runtime `config` 与 Blueprint config 分离，迁移后的旧 snapshot 也会清理为 runtime-safe config；
- member binding 的 `profile_key` 改为 `member_key`，`teammates.profile` 改为 `member_key`；相关校验错误码收敛为 `ErrTeamMemberBindingRoleMismatch`；
- 前端删除 Team Profile API/类型/面板/编辑器/测试、Profile 快捷创建与导航视图；Blueprint editor、Member section、Blueprint detail summary、Composer result 改为读写内嵌 `RoleSpec`；Run 执行面板与团队目录改读 `member_key`/`role_name`；删除 5 个 Profile API/组件测试并更新受影响的 Blueprint/Composer/Studio/E2E fixture；
- 更新 4 个真实 provider live E2E 脚本，改用内嵌 `team.RoleSpec`（不再创建 TeamProfile）；更新 i18n 角色文案并清理 Profile 面板、快捷创建与旧字段文案。

删除验收：

- 后端生产代码搜索 `TeamProfile`、`team_profile`、`profile_ref`、`lead_profile_ref`、`resolved_profiles`、`profile_key` 后，仅剩历史 migration 中的旧表/旧列创建与 migration 47 的自有删除/转换 SQL，以及注释中的历史说明；无 runtime/API 读写旧 registry；
- 前端生产代码搜索 `TeamProfile`、`team-profile`、`lead_profile_ref`、`resolved_profiles`、`profile_key`、`profile_version_pinned` 后，仅剩会话 profile 相关命中和“角色不含 profile_ref”的防回归测试；
- `sqlite_store_test.go` 断言 `team_profiles`/`team_profile_versions`/`resolved_profiles_json`/`profile_key` 不存在且 migration 最新版本为 47；新增 `TestMigration47EmbedsRolesAndDropsProfileRegistry` 覆盖旧定义、发布版本、Run snapshot、teammates、member bindings 的数据迁移与 runtime config 可解码性；新增 `TestTeamRolePresetsAPIRequiresIdentityAndReturnsStaticCatalog` 覆盖 `/api/runtime/team-role-presets` 鉴权与静态目录。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./cmd/aicli/commands -run 'Test.*(Team|LeadPlan|Role|Teammate|Blueprint|PromptPreview)' -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/... ./cmd/... -run '^$'`：全部可编译；
- 4 个 live E2E 脚本逐个 `go build`：通过；
- 前端 `npx tsc -b`、`npm run build`、`npm run lint:i18n`：通过；
- 前端 `npm test -- --run src/components/workspace/runtime-teams src/api/runtime`：66 个文件、562 项通过；
- `npx playwright test e2e/runtime-teams.spec.ts --reporter=list`：6 项通过；
- 本轮未重跑真实 provider E2E。

尚未完成（整个 P1 仍不得标记为完成）：

- `TeamDefinition` / `TeamDefinitionVersion` 与 Blueprint 双命名尚未收敛为 `TeamTemplate` / `TeamTemplateVersion`；
- `subagent_spawn.agent_ref` 与 Team RoleSpec 尚未共享同一 RoleSpec 值对象快照；
- `TeamRun` 仍保留 `legacy_team_id` 投影语义，Start 仍投影为 legacy Team 执行（P3）；
- legacy 表/路由/类型清理、兼容登记表复核与 P4 最终验收尚未完成。

### 2026-12-19：P1 第四刀（共享 RoleSpec 值对象与 RoleSnapshot 冻结快照）

已完成：

- 将 `RoleSpec`、嵌套策略类型、校验与规范化收口到 `backend/internal/agentdef/role_spec.go`，删除 `backend/internal/team/role_spec.go` 中重复的类型定义，并删除原先无调用方的 `ValidateRoleSpec` / `NormalizeRoleSpecJSON` helpers 及 `maxRoleSpecJSONBytes`；
- 删除 `backend/internal/team/team_role_agentdef.go`，把 Agent Definition ↔ RoleSpec 转换移入 `backend/internal/agentdef/role_spec_definition.go`（`RoleSpecFromDefinition` / `RoleSpecToDefinition`），Team 与 `agentrole` 共用同一转换，不再维护 Team 私有投影实现；
- `agentdef.RoleSnapshot` 冻结载荷从 `definition` 改为共享 `role_spec`（结构为 `ref` + `role_spec` + `content_hash`）；`Binding()` 直接从 RoleSpec 投影 Agent Definition 运行绑定并保留 `ref.source`（含 `profile` 来源不得声明 `bypass_permissions` 的安全校验），不再持久化一份 Agent Definition 副本；
- `agentrole.Resolve` 对 `subagent_spawn.agent_ref` 与旧 `agent_type` 文件解析路径先把文件 Agent Definition 转成 RoleSpec，再按 canonical RoleSpec JSON 计算 `content_hash` 并冻结 RoleSnapshot；Team `FrozenTeamRoleSnapshot` 直接冻结 Blueprint 内嵌 RoleSpec；
- `runtimehost` 解包角色快照时校验 `spec.name`，不再识别旧 `definition` 形状；`RolePromptForSnapshot` 的回退读取 `spec.role_prompt`；`team` 的 prompt preview / effective settings / migration / composer 统一改用 `agentdef.NormalizeRoleSpec`；
- 新增 `agentdef.RoleSnapshot` 往返与来源安全测试、Team snapshot 的 `role_spec`/Binding 测试、旧 `definition` 形状快照被忽略的防回归测试；更新 Team、`agentrole`、`runtimehost`、`toolbroker`、`runtimeapi`、CLI commands 与 4 个 live E2E 脚本的类型引用；
- 更新用户指南中过期的“独立新建角色/先建角色再建模板”说明，改为在团队模板编辑器内直接编辑或从静态预设/文件 Agent Definition 复制内嵌 RoleSpec；更新架构基线的角色解析代码地图。

删除验收：

- `backend/internal/team/role_spec.go` 与 `backend/internal/team/team_role_agentdef.go` 已删除，`internal/agentdef` 是 `RoleSpec` 的唯一类型定义位置；
- 全仓搜索 `RoleSpecFromAgentDefinition`、`RoleSpecToAgentDefinition`、`team.RoleSpec`、`snapshot.Definition` 已无生产代码引用；仅存在新共享函数 `RoleSpecFromDefinition` / `RoleSpecToDefinition` 与 `agentdef.RoleSpec`；
- 新增测试明确断言 RoleSnapshot JSON 只输出 `role_spec`、不输出 `definition`，且 `ExtractSessionContext` 忽略旧 `definition` 形状快照（无兼容回退读取）；
- 未新增 `Legacy*` / `Compat*` 分支或第二套角色 schema。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team ./internal/agentdef ./internal/agentrole ./internal/runtimehost ./internal/toolbroker -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./cmd/aicli/commands -run 'Test.*(Team|Role|RoleSnapshot|SubagentSpawn|ApplyLocal)' -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/... ./cmd/... -run '^$'`：全部可编译；
- 4 个 live E2E 脚本逐个 `go build -o /dev/null`：通过；
- 前端本轮未改（RoleSpec JSON schema 保持不变）。

尚未完成（整个 P1 仍不得标记为完成）：

- `TeamDefinition` / `TeamDefinitionVersion` 与 Blueprint 双命名尚未收敛为 `TeamTemplate` / `TeamTemplateVersion`，对外查重键仍是 `definition_id` / `blueprint_key`；
- `TeamRun` 仍保留 `legacy_team_id` 投影语义，Start 仍投影为 legacy Team 执行（P3）；
- legacy 表/路由/类型清理、兼容登记表复核与 P4 最终验收尚未完成。

### 2026-12-19：P1 第五刀（TeamDefinition / Blueprint 收敛为 TeamTemplate / TeamTemplateVersion）

已完成：

- 后端领域模型与存储命名收敛：`TeamDefinition` / `TeamDefinitionVersion` / `TeamBlueprint` 统一为 `TeamTemplate` / `TeamTemplateVersion` / `TeamTemplateConfig`；`team_blueprint.go`、`team_blueprint_sqlite.go`、`team_blueprint_test.go`、`team_blueprint_handlers.go` 及对应测试重命名为 `team_template_*`；`TeamRun` JSON 与快照元数据统一为 `template_id` / `template_version` / `template_revision_id` / `template_content_hash` / `template_config`；
- 新增 migration 48 `rename_team_definitions_to_templates`：把 `team_definitions` / `team_definition_versions` 与 `team_runs.definition_id/definition_version` 重命名为模板表/列，重建索引与不可变触发器，并把持久化模板配置、发布版本配置、Run snapshot 与 Plan 中的 `blueprint_key`/旧来源字段改写为 `template_key`/`template_id` 等并对受影响内容重算 hash（保留一次性历史迁移代码，不作为运行时兼容分支）；
- API / 工具 / 目录 / Chat 契约统一：路由只保留 `/api/runtime/team-templates`（含 `/compose`、`/{id}/compose`、`validate`、`publish`、`versions/{version}`）；响应字段统一为 `templates` / `template` / `template_id` / `template_key`；能力键统一为 `template_read` / `template_create` / `template_update` / `template_archive` / `template_validate` / `template_publish` / `template_compose` / `template_version_read`；`team_run_create` 请求使用 `template_id` + `expected_template_version`；`available_teams`、`team_ref` 与工具 schema 统一 `template_id` / `template_key`；
- Composer 与计划契约统一：`ComposerProposal` 输出 `template`（不再输出 `blueprint`），finding 路径前缀为 `template.*`，提示词与文档不再要求 Profile/catalog 引用；`LeadPlanProvenance` 与 `TeamPlanConfig` 使用 `template_key` / `template_revision_id` / `template_content_hash`，计划 finding 路径/错误码改为 `template_revision.*` / `template_*`；
- 前端契约迁移：`types/runtime/team-product-definitions.ts` 与 `api/runtime/team-product-definitions.ts` 重命名为 `team-product-templates.ts`；`RuntimeTeamDefinition*` / `TeamBlueprint*` 类型及 API client 函数收敛为 `RuntimeTeamTemplate*` / `TeamTemplate*`；模板客户端改调 `/api/runtime/team-templates` 并读取 `templates` / `template` / `template_id` 响应；Composer 读取 `proposal.template`；Run 监控读取 `template_id` / `template_version` / `template_revision_id` / `template_content_hash`；Run 计划模式读取 snapshot 的 `template_config`；目录、`team_ref`、`runtime-team-runs` 请求与 `LeadPlanProvenance` 全部改用模板命名；删除 `team-blueprint-editor-state.ts` 中重复的模板记录/版本类型，复用 `types/runtime` 的单一类型；同步更新 capability 门控、i18n 文案、组件测试与 Playwright fixture；
- 删除前端/后端旧双路径：不再存在 `/team-definitions`、`team-definition` API 客户端、`definition_*` capability、`proposal.blueprint`、`blueprint_key` 或 `definition_id` 的运行时读写；旧 Profile/Workflow/Plan registry 与旧 `/team-profiles`、`/team-workflows`、`/team-plans` 路由保持删除；
- 更新 `docs/user-guide/team.md`、`docs/architecture/team-architecture.md`、`docs/architecture/team-product-direction-implementation-architecture.md` 的当前基线与入口说明，并修复 4 个 live E2E 脚本使用新 `TeamTemplate`/`TeamRun` 字段。

删除验收：

- 后端生产代码（排除历史 migration 与迁移测试）搜索 `TeamDefinition`、`TeamDefinitionVersion`、`TeamBlueprint`、`definition_id`、`blueprint_key`、`team-definitions`、`definition_*` capability 均无运行时引用；仅历史 migration 48/47 与迁移测试保留旧表名/旧列名/旧 JSON key 的改写逻辑，tool naming contract 测试保留旧工具名为禁止项；
- 前端生产代码搜索 `RuntimeTeamDefinition`、`TeamDefinition`、`TeamBlueprint`、`team-definitions`、`definition_id`、`definition_version`、`blueprint_key`、`proposal.blueprint`、`definition_*` capability 均无结果；旧 `team-product-definitions` 文件已删除；
- `TeamTemplate` / `TeamTemplateVersion` 是唯一模板聚合与不可变版本类型；migration 48 后新表为 `team_templates` / `team_template_versions`，Run snapshot 与模板配置只写 `template_*` key；
- 未新增 `Legacy*` / `Compat*` 兼容分支，测试代码仅随新契约更新而未反向保留旧模型。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/runtimehost ./internal/toolbroker ./internal/toolregistry ./internal/policy ./internal/agentrole ./internal/agentdef -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./cmd/aicli/commands -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/... ./cmd/... -run '^$'`：全部可编译；
- 4 个 live E2E 脚本（`team-composer-live-e2e.go`、`team-run-live-e2e.go`、`team-goal-driven-live-e2e.go`、`team-chat-live-e2e.go`）逐个 `go build`：通过；本轮未重跑真实 provider；
- 前端 `npx tsc -b`、`npm run build`、`npm run lint:i18n`：通过；Team 相关 12 个核心测试文件 75 项通过，`runtime-team-run-timeline.test.tsx` 单独复跑 13 项通过；此前一次并行运行中该时间线测试因 5s 超时抖动，单独复跑通过；
- 前端全量 Vitest 运行仍有 5 个与本轮无关、未修改文件的既有 `<select>` 渲染失败（`file-browser-surface.test.tsx`、`session-search-dialog.test.tsx`、`connector-dialog.test.tsx`、`subscription-editor.test.tsx`、`subagent-session-dialog.test.tsx`）；Team 相关目录与 API 测试全部通过；
- `npx playwright test e2e/runtime-teams.spec.ts --reporter=list`：6 项通过。

尚未完成（P1 已收口，剩余 P3/P4）：

- `TeamRun` 仍保留 `legacy_team_id` 投影语义，Start 仍投影为 legacy Team 执行（P3）；
- legacy 表/路由/旧 UI 组件文件名的最终清理、兼容登记表复核与 P4 全量行为验收尚未完成。

### 2026-12-19：P3 第一刀（运行时执行身份统一为 Run ID）

已完成：

- `TeamRun` 不再持有或持久化 `legacy_team_id`：新增 migration 49 `unify_team_run_execution_identity`，把旧 `teamrun_<run_id>` / 历史 `legacy_team_id` 映射到所属 Run ID，同步重映射 `teams.id`、`teammates.team_id`、`agent_control_task_records.team_id`、`agent_control_task_dependencies.team_id`、`team_events.team_id`、任务图/唤醒/mailbox/lease 等所有含 `team_id` 列的运行时表，并重写 `/root/teams/<id>/...` 的 agent path；随后删除 `team_runs`、`team_run_gates`、`team_run_budget_state`、`team_run_usage` 的 `legacy_team_id` 列及旧索引，为 gate 建立 `(run_id, status)` 索引；
- `StartTeamRun` 直接以 `run.ID` 写入运行时 `teams` / `teammates` / task / event 状态，不再生成 `teamrun_<run_id>` 投影前缀；草稿可编辑判定收敛为统一的 `teamRunIsDraft`（status/phase/started_at），事件、gate、budget、artifact 与 terminal projection 全部按 Run ID 读取同一执行身份；
- 删除生产契约中的 `LegacyTeamID` / `legacy_team_id`：`TeamRun`、`TeamRunPreflightReport`、`TeamRunGate`、`TeamRunBudgetStatus`、`team_run_start`/事件/轨迹工具/`team_run_status` 工具、API 响应（`/team-runs/{id}/tasks|teammates|events`、start metadata `team_id`）、前端 `team-product-runs.ts` 类型与测试 fixture 均只使用 `run_id` / 同值 `team_id`；`GetTeamRunBudgetByTeamID`、`TeamRunEffectiveSettingsForLegacyTeam`、`BindTeamRunArtifactResult`/gate 回调参数统一改为 `runID` 语义；
- 旧 `TeamRun` 投影相关测试不再保留重复绑定/旧列兼容断言：删除 `TestProjectTeamRunTerminalStateUpdatesOnlySelectedRunWhenLegacyLinkIsDuplicated`，migration 测试改为显式构造旧 schema（含 `legacy_team_id` 列）验证 migration 49 重映射与删列；live E2E 脚本改用 Run ID 查询任务和事件；
- 更新 `docs/architecture/team-architecture.md` 与 `docs/architecture/team-product-direction-implementation-architecture.md`，明确当前边界为“Run ID 即运行时执行 ID；内部 orchestrator 与 `teams`/`teammates` 表仍复用（P3 剩余项）”。

删除验收：

- 后端活动生产代码（排除历史 schema 定义与 migration 49 的一次性重映射代码）搜索 `LegacyTeamID` / `legacy_team_id` 无结果；`teamrun_` 仅存在于历史 migration 47 旧 ID 迁移逻辑与 migration 49 映射函数；
- 前端 `frontend/src` 搜索 `legacy_team_id` / `LegacyTeamID` 无结果；`TeamRun` 及相关响应类型不再带该字段；
- `team_run_start` metadata 的 `team_id` 与 `run_id` 相同；`GET /team-runs/{id}/tasks|teammates` 响应只返回 `run_id` 和 Run 作用域数据；运行时 `teams`/`teammates`/task/events 的外键值均为 Run ID；
- migration 49 后的新库与升级库中 `team_runs`、`team_run_gates`、`team_run_budget_state`、`team_run_usage` 均不存在 `legacy_team_id` 列；未新增 `Legacy*` / `Compat*` 运行分支。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/toolbroker ./internal/runtimehost ./cmd/aicli/commands -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/... ./cmd/... -run '^$'`：全部可编译；
- 4 个 live E2E 脚本逐个 `go build`：通过；本轮未运行真实 provider；
- 前端 `npx tsc -b --pretty false`、`npm run lint:i18n`、`npm run build`：通过；Team 相关 35 个测试文件 185 项通过；
- `npx playwright test e2e/runtime-teams.spec.ts --reporter=list`：6 项通过。

尚未完成（P3 剩余与 P4）：

- `StartTeamRun` 仍复用内部 `teams` / `teammates` 表与现有 Team orchestrator，`TeamRun` 尚未直接拥有唯一的 `team_run_tasks` / `team_run_workers` / `team_run_events` 执行表（P3 下一刀）；
- legacy `teams` / `teammates` 表退役、legacy `/api/runtime/teams/*` 路由、旧 UI 组件文件名与 i18n namespace 清理、兼容登记表复核与 P4 全量行为验收尚未完成。

### 2026-12-19：P4 第一刀（删除 legacy Team HTTP/Client 残留，收敛 Team 视图 URL）

已完成：

- 删除最后一个 legacy `/api/runtime/teams/*` HTTP 路由 `/teams/reload`，同时删除 `ReloadRuntimeTeams`、`splitTeamStoreKey`、`buildTeamReloadAuditPayload` 及旧的 forced reload HTTP 分支；配置热更新仍走内部 `refreshTeamStore`（并保留对应回放测试）；
- 删除 `backend/pkg/skillsapi` 中已无对应路由的 legacy Team 控制面 client/types（`CreateTeam`/`ListTeams`/`ListTeammates`、`PlanTeamTasks`/`GetTaskGraph`、`ReportTaskOutcome`/`CompleteTask`/`FailTask`/`BlockTask`、`GetTeamTask`/`ListTeamTasks`/`CreateTeamTask`/`UpdateTeamTask`、`AddTaskDependency`/`ListTaskDependencies`/`ListTaskDependents`、`ClaimReadyTasks`/`ReclaimExpiredTasks`/`MarkReadyTasks`/`ReplanTask`、Team mailbox client 方法与对应 DTO），并删除同步依赖的 2 段失效测试；AgentControl task/mailbox client 与测试保留；
- 前端 Team 视图 URL 值从 `blueprints` 收敛为 `templates`：`RuntimeTeamsView` 只允许 `runs | templates`，删除 `teams`/`dispatch` 旧 query 别名归写分支，`RuntimeTeamRunLineage`/`TeamStageNav`/`RuntimeTeams`/Playwright E2E 与测试 fixture 同步更新；`summary.blueprintsTab` 重命名为 `summary.templatesTab`（en-US / zh-CN）；landing mock artifact 不再描述已删除的 `/api/runtime/teams`；
- 更新 `docs/architecture/team-architecture.md` 与 `docs/architecture/team-product-direction-implementation-architecture.md` 的当前入口/边界与删除验收说明。

删除验收：

- 后端生产代码搜索 `"/teams`、`/api/runtime/teams`、`ReloadRuntimeTeams`、`teams/reload` 无结果；`frontend/src` 与 `frontend/e2e` 搜索 `team_view=blueprints` 及 `blueprints` 视图名无活动结果（仅 `types.test.ts` 保留“未知值默认回落到 runs”的纯函数测试数据）；
- `pkg/skillsapi` 不再包含 legacy `/api/runtime/teams/*` 客户端方法与 DTO；`/agent-control/*` client 保持可用；
- Team UI 视图仅使用 `team_view=runs|templates`，旧 `teams`/`dispatch` 不再被重写为 `runs`（未知值仅按默认视图读取）。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi -count=1`：通过（260.825s）；
- `GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi -run '^TestTeamStoreReloadReplaysCommittedRunToExistingMailbox$' -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./pkg/skillsapi -run '^TestClient_(ListAgentControlTasks|ListAgentControlMailbox|AgentControlTaskWriteEndpoints|ListAgentControlTaskDependencies|ListAgentControlTaskGraphEvents)$' -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./cmd/skillsapi-demo ./cmd/aicli -run '^$'`：通过；
- 前端 `npx tsc -b --pretty false`、`npm run lint:i18n`、`npm run build`：通过；`npx vitest run` 涉及视图/导航/摘要/Run 列表的 4 个测试文件 28 项通过；
- `npx playwright test e2e/runtime-teams.spec.ts --reporter=list`：6 项通过（需先 `npm run build`，Playwright 只运行 dist 构建产物）；
- 说明：`go test ./pkg/skillsapi` 全包仍有 `TestClient_SessionAgentLifecycle` 的既有失败（`subagent_close` 返回 `caller session is required`），与本轮删除的 legacy Team client 无关，本轮未改动该生产路径，也未为旧断言恢复实现。

尚未完成（P4 剩余与 P3）：

- 旧 UI 组件文件名 `team-blueprint-*` / `team-blueprints-*` 及 i18n `panels.teamsPanels.blueprints.*` namespace 尚未重命名；
- `teams` / `teammates` 仍作为运行时执行表存在，P3 需要继续收敛为 `TeamRun` 直接拥有 `team_run_tasks` / `team_run_workers` / `team_run_events`；
- 兼容登记表复核与 P4 全量行为验收尚未完成。

### 2026-12-19：P4 第二刀（前端 Blueprint 组件/i18n 命名清理）

已完成：

- 将 `frontend/src/components/workspace/runtime-teams` 下剩余的 Blueprint 命名文件全部收敛为 Template 命名（共 25 个文件，包含实现与测试）：
  - `team-blueprint-*` → `team-template-*`（editor、composer、finding、fields、state、validation 等）；
  - `team-blueprints-*` → `team-templates-*`（catalog、detail、panel、dialogs、publish-next-step 等）；
  - `use-team-blueprint-reference-options.ts` → `use-team-template-reference-options.ts`；
  - `team-blueprint-finding-labels.ts` → `team-template-finding-labels.ts`；
  - 同步更新 `runtime-teams.tsx` 与所有相对导入路径。
- 清理前端 DOM/标识与文案中的旧命名：`team-blueprint-*` 表单/区块 id 改为 `team-template-*`；`blueprintErrorKeys` → `templateErrorKeys`；Team 编辑器/composer/monitor/runs 页面中残留的 “Team Blueprint” 注释与提示文本统一为 Team Template；Composer E2E fixture `proposalBlueprint` → `proposalTemplate`；Run 视图测试 fixture 中 `blueprint-1` / `blueprint-revision-2` / `blueprint-content-hash` 改为 template 命名；
- i18n 命名空间收敛：
  - `panels.teamsPanels.blueprints.*` → `panels.teamsPanels.templates.*`（en-US / zh-CN 同步）；
  - i18n 对象根键 `blueprints` → `templates`；
  - 相关 key 同步改名：`blueprintKey*` → `templateKey*`、`lineageBlueprint` → `lineageTemplate`、`blueprintDefinitionId`/`blueprintVersion`/`blueprintRevisionId`/`blueprintContentHash` → `templateId`/`templateVersion`/`templateRevisionId`/`templateContentHash`、`compileBlueprintLabel`/`compileNoBlueprint`/`sourceBlueprint*` → Template 命名；
  - `types.test.ts` 不再列出旧 `blueprints`/`teams`/`dispatch` 等历史视图值，只用通用未知值验证默认回落到 `runs`。
- 同步更新 `docs/architecture/team-architecture.md` 与 `docs/architecture/team-product-direction-implementation-architecture.md` 的组件/i18n 命名说明。

删除验收：

- `frontend/src` 与 `frontend/e2e` 搜索 `blueprint`（大小写不敏感）无结果；`team-blueprint*`、`use-team-blueprint*`、`teamsPanels.blueprints`、`blueprints:`、`blueprintsTab`、`lineageBlueprint`、`blueprintDefinitionId`、`blueprintKey` 均无活动命中；
- 前端文件列表只保留 `team-template-*` / `team-templates-*` / `use-team-template-*` 命名；
- 未保留旧 `blueprints` i18n 别名；未为旧组件路径或 i18n key 增加兼容 re-export。

验证：

- `npx tsc -b --pretty false`：通过；
- `npm run lint:i18n`：通过（`i18n lint OK（scanned=1174, violations=0）`）；
- `npx vitest run src/components/workspace/runtime-teams`：29/30 个文件、144/145 项通过；`runtime-team-run-timeline.test.tsx` 在整目录并行负载下触发既有 5s 超时，单独复跑 13/13 通过；
- `npm run build`：通过；
- `npx playwright test e2e/runtime-teams.spec.ts --reporter=list`：6 项通过。

尚未完成（P4 最终验收与 P3）：

- `teams` / `teammates` 仍作为运行时执行表存在，P3 需要继续收敛为 `TeamRun` 直接拥有 `team_run_tasks` / `team_run_workers` / `team_run_events`；
- 兼容登记表复核与 P4 全量行为验收尚未完成；本轮前端命名清理未改后端模型，不需要重跑后端功能测试。

### 2026-12-19：P3 第二至四刀（Run-owned workers/runtime state，删除 teams/teammates 与 task-signal 双写）

已完成：

- migration 50 `team_run_owned_workers`：新增 `team_run_workers`（`id`、`run_id`、`name`、`member_key`、`session_id`、`state`、`last_heartbeat`、`capabilities_json`、时间戳）并迁移 `teammates` 行，随后删除 `teammates`；活跃读写（`sqlite_store.go`、`agent_task_registry.go`、`dependency_failure_sqlite.go`、`team_run_start.go`、`team_run_gate_sqlite.go`、`terminal_state.go`、`sessionpurge`）全部改用 `team_run_workers.run_id`，不再存在 `teammates` 物理表或活动 SQL；
- migration 51 `drop_team_task_signal_mirror`：删除 `team_task_signals` 第二套 task signal 存储；`appendTaskSignal` 直接写 `agent_control_wake_events`，`team_seq` 从同一 wake 表按 workflow/kind/team 计算；删除 `AgentControlTaskRegistry` / `AgentControlMailboxRegistry` / `AgentControlMailboxWake` 中仅为旧非 SQLite Store 保留的 fallback 分支、旧 watcher 缓冲、`LastTaskSignalSeq` / `LastAgentControlTaskSignalSeq` / `LastAgentControlMailboxSignalSeq` 等兼容方法及 `agent_control_projection_cursor.go`；
- migration 52 `team_run_owns_runtime_state`：为 `team_runs` 增加 `updated_at` 并从旧 `teams.updated_at`（或 terminal/started/created）回填，随后删除 `teams` 表；`GetTeam` / `ListTeams` / `ListTeamIDs` / `UpdateTeamStatus` 直接读取/更新同一条 `team_runs`（从 `config_snapshot_json` 派生 strategy/lead/limits，从 `status`/`updated_at` 取运行状态），`StartTeamRun` 不再插入 `teams`，`SyncTeamRunTerminalState` 只同步同一行；`CreateTeam` 仅供内部 runtime 装配/测试构造，也改为写入合法的已启动 `team_runs` 行（含校验一致的 snapshot envelope），不再存在第二张 Team 执行表；
- 删除不再可达的 `ErrTeamRunProjectionConflict` 及其 HTTP handler 分支；`ReadTeamRunTerminalRef` 只从 durable Run 读取，不再回退到旧 `teams` 记录；
- `sessionpurge` 从 `team_runs.config_snapshot_json.config.lead_session_id` 与 `team_run_workers` 识别/保护会话；purge Team store 时删除 Run-owned workers、tasks、events、leases、gates/budget/usage/artifacts 等运行数据，并删除匹配的 `team_runs` 行，保护会话对应 Run 保持不变；
- 测试迁移：migration 上限断言更新为 52，migration 47/49/50/51/52 联测显式重建旧 `teams`/`teammates` 布局并断言最终表已删除与 `team_runs.updated_at` 回填；删除非 SQLite fallback 测试夹具（`legacyProjectionStore` / `teamStoreOnly`），改写为在真实 SQLite 上验证统一全局 cursor 的 AgentControl projection 测试；sessionpurge fixture 改用 `team_runs` + `team_run_workers`；
- 更新 `docs/architecture/team-architecture.md` 与 `docs/architecture/team-product-direction-implementation-architecture.md` 的当前持久化边界。

删除验收：

- 活动生产代码（排除历史 schema 定义和 migration 一次性迁移逻辑）搜索 `FROM/JOIN/UPDATE/INTO/DELETE ... teams` 与 `... teammates` 无结果；新库 schema `MAX(schema_migrations)=52`，`teams`、`teammates`、`team_task_signals` 均不存在；
- `team_run_workers` 以 `run_id` 归属 Run；`agent_control_wake_events` 成为 task/team/mailbox wake 的唯一持久化 wake 来源；
- `agent_control_projection_fallback_test.go`、`legacyProjectionStore`、`teamStoreOnly` 已删除，不再存在非 SQLite Team store 投影 fallback 测试或实现。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/sessionpurge -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/toolbroker -count=1`：通过；
- migration 聚焦测试（`TestMigration47...`、`TestSQLiteStoreMigratesAgentControlTaskDifficultyMetadata`）、terminal ref、orchestrator ownership/wake 测试：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/team ./internal/sessionpurge ./internal/toolbroker -run '^$'`：可编译；
- 未能重跑 `runtimeapi` / `cmd/aicli` / `runtimeserver`：工作区既有未提交 `internal/chat` 修改存在与本轮无关的编译错误（`SessionActor.wakeInstructions` 未定义、`actor_close_test.go` 类型不匹配），按保持无关改动原则未修改这些文件。

尚未完成（P3 剩余与 P4）：

- 内部 Go `Team` / `Teammate` 类型与 `GetTeam` / `ListTeams` / `CreateTeam` / `UpsertTeammate` 等适配层命名尚未收敛为 Run/Worker 术语，orchestrator 仍通过这些适配视图执行；
- `team_events`、`team_path_claims`、`team_mailbox_receipts`、`orchestrator_owner_leases` 等仍带旧 `team_*`/`team_id` 命名，task 仍共用 `agent_control_task_records`（非独立 `team_run_tasks` 表）；尚未合并 API/CLI/Chat/supervisor 共享服务；
- 兼容登记表复核、`team_runs.compatibility_mode` 最终处置与 P4 全量行为验收尚未完成。

### 2026-12-19：P3 第五刀（Run-owned runtime tables 命名与 `run_id` 归属）

已完成：

- 新增 migration 53 `run_owned_runtime_tables`，将剩余四张旧 Team 运行时表统一迁到 Run owned 名称并将归属列 `team_id` 改为 `run_id`：
  - `team_events` → `team_run_events`（`run_id`）；
  - `team_path_claims` → `team_run_path_claims`（`run_id`）；
  - `team_mailbox_receipts` → `team_run_mailbox_receipts`（`run_id`）；
  - `orchestrator_owner_leases` → `team_run_owner_leases`（`run_id`）。
- migration 53 同时删除旧索引并重建新索引（`idx_team_run_events_run_seq`、`idx_team_run_path_claims_run`、`idx_team_run_mailbox_receipts_message`、`idx_team_run_owner_leases_owner`）；对旧版 schema 中表不存在的情况保持幂等跳过；
- 全部活跃 SQL 改为 Run-owned 表/列：`sqlite_store.go`、`sqlite_owner_lease.go`、`team_run_start.go`、`team_run_lifecycle.go`、`dependency_failure_sqlite.go`、`agent_task_registry.go`、`sessionpurge/candidates.go`、`sessionpurge/stores.go`；
- `sessionpurge` 按 Run-owned 表删除 events/path claims/mailbox receipts/owner leases；`agent_control_*` 共享任务/图/唤醒表继续保留通用 `team_id` scope 语义（值仍为 Run ID），不引入第二套 task 真相；
- 测试迁移：`team_role_migration_test` 显式撤销 migration 53 的 rename 后重建旧 schema，再重复执行 47~53 并断言最终只存在 `team_run_*` 表与 `run_id` 列；sessionpurge fixture、orchestrator lease 与 terminal event trigger 改用新表名；
- 更新 `docs/architecture/team-architecture.md` 与 `docs/architecture/team-product-direction-implementation-architecture.md` 的持久化表和事件读取说明。

删除验收：

- 活动生产代码中搜索 `team_events`、`team_path_claims`、`team_mailbox_receipts`、`orchestrator_owner_leases`，仅剩历史 migration 定义与 migration 53 的 rename 映射；无活动读写 SQL；
- 新库不包含四张旧表；四张新表归属列均为 `run_id`；`MAX(schema_migrations)=53`；
- `team_run_*` 表由 Run ID 直接归属，agent_control task graph 仍为共享任务底座，未新增 `team_run_tasks` 平行任务表。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/sessionpurge -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/toolbroker -count=1`：通过；
- migration 47/49/50/51/52/53 升级链及 `TestSQLiteStoreMigratesAgentControlTaskDifficultyMetadata`：通过；
- 仍未能重跑依赖 `internal/chat` 的 `runtimeapi` / `cmd/aicli` / `runtimeserver`（工作区既有未提交 `SessionActor.wakeInstructions` / `actor_close_test.go` 编译错误，与本轮无关，未修改）。

尚未完成（P3 剩余与 P4）：

- 内部 Go `Team` / `Teammate` 类型与 `GetTeam` / `ListTeams` / `CreateTeam` / `UpsertTeammate` 适配层仍保留旧命名；orchestrator 仍通过该视图执行；
- task 继续使用共享 `agent_control_task_records`，尚无独立 `team_run_tasks` 表；`API/CLI/Chat/supervisor` 共享服务合并未完成；
- 兼容登记表复核、`team_runs.compatibility_mode` 最终处置与 P4 全量行为验收尚未完成。

### 2026-12-19：P3 第六刀 / P4 兼容字段清理（删除 `team_runs.compatibility_mode`）

已完成：

- 新增 migration 54 `drop_team_run_compatibility_mode`，从 `team_runs` 删除最后的兼容 bookkeeping 列 `compatibility_mode`；旧库升级时直接删列，不再保留只为历史读取的存储字段；
- 删除 `TeamRun.CompatibilityMode`、`TeamRunCompatibilityNone` 及所有 `team_runs` SELECT/INSERT/UPDATE/scan 中的 `compatibility_mode` 字段；`CreateTeamRunDraft`、Start、retry/replan、budget/gate/lifecycle 的 Run 读取统一只基于 status/phase/snapshot；
- 测试迁移：`sqlite_store_test`、`team_role_migration_test` 的旧 schema 显式重建 `compatibility_mode` 以验证 migration 54 删除列；移除 `product_resources_sqlite_test` 对兼容字段的断言；
- 更新 `docs/architecture/team-architecture.md` 的持久化说明与方案状态；兼容登记表（§6.2）当前仍为空，没有为该字段新增兼容项或只读分支。

删除验收：

- 活动生产代码中 `CompatibilityMode` / `compatibility_mode` / `TeamRunCompatibilityNone` 在 `backend/internal/team` 仅剩历史 migration 定义（migration 26 建列、migration 54 删列）与 migration 测试；无任何运行期读取、写入或响应字段；
- 新库 schema `MAX(schema_migrations)=54`，`team_runs.compatibility_mode` 不存在；`team_runs` 无旧 `legacy_team_id`、`compatibility_mode` 等兼容列；
- 未新增双写、影子表、隐式 fallback 或 `Legacy*` / `Compat*` 分支。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/sessionpurge ./internal/toolbroker -count=1`：通过；
- migration 47/49/50/51/52/53/54 联测及 `TestSQLiteTeamRun` 聚焦测试：通过；
- 依赖 `internal/chat` 的包仍受工作区既有 `SessionActor.wakeInstructions` / `actor_close_test.go` 编译错误阻塞，本轮未修改这些无关文件。

尚未完成（P3 剩余与 P4）：

- 内部 Go `Team` / `Teammate` 类型与 `GetTeam` / `ListTeams` / `CreateTeam` / `UpsertTeammate` 适配层旧命名尚未替换为 Run/Worker 术语；orchestrator 仍通过该视图执行；
- task 继续使用共享 `agent_control_task_records`；API/CLI/Chat/supervisor 共享服务合并与 P4 全量行为验收（含真实 provider/浏览器 E2E）尚未完成。

### 2026-12-19：P3 第七刀（移除 Run read/sync 旧 projection 命名）

已完成：

- 删除 `team_run_projection_sqlite.go` 文件名与 `TeamRunProjectionReader` 类型，收敛为 `team_run_execution_sqlite.go` 与 `TeamRunExecutionReader`；
- `TeamRunLifecycleProjector` / `ProjectTeamRunTerminalState` 统一重命名为 `TeamRunLifecycleSynchronizer` / `SyncTeamRunTerminalState`，调用方（runtimehost、runtimeapi、aicli、toolbroker 测试）同步更新；
- 活动 Go 代码不再包含 `TeamRunProjectionReader`、`TeamRunLifecycleProjector`、`ProjectTeamRunTerminalState` 或 `team_run_projection_sqlite.go`。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team -run 'TestSyncTeamRunTerminalState|TestMigration47|TestSQLiteStoreMigratesAgentControlTaskDifficultyMetadata' -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/team ./internal/sessionpurge ./internal/toolbroker -count=1`：随后全量复跑通过。

### 2026-12-19：migration 47 修复（清理旧 `workflow_ref`）

- migration 47 转换 Team Template/Template 版本与 Run snapshot 时删除旧 `workflow_ref`；当配置没有内嵌 `workflow` 且原 `planning_mode` 为空或 `workflow` 时，将迁移后的模板设为 `goal_driven`，避免已删除 Workflow registry 的引用阻塞升级或留下不可规划的 workflow-mode 模板；
- Run snapshot 迁移同时删除旧顶层 `resolved_workflow` 字段；
- `team_role_migration_test` 增加旧 `workflow_ref` 与 `resolved_workflow` 数据，验证迁移后均被清理、模板版本可严格校验且 snapshot 可重开；
- 验证：`GOMAXPROCS=2 go test -p 1 ./internal/team -count=1` 通过。


### 2026-12-19：P3 宿主终态事件回放读取收敛

已完成：

- 将“读取最近一页终态生命周期事件 + 过滤可回放事件类型”的共享策略移入 `internal/team/events.go`：`ReadReplayableTeamLifecycleEvents` 固定使用 16 条有界窗口，并由同一 `IsReplayableTeamLifecycleEvent` 策略筛选；
- Runtime API `handlerTeamLifecycleService.ReplayStoredTerminalEvents` 与本地 Chat `localTeamLifecycleService.PublishStoredTerminalEvents` 改为调用该 Team 层 helper，删除两份相同的分页查询/事件类型过滤代码；
- API/CLI 的事件发布、active/terminal gating、当前摘要读取、session cleanup 与 mailbox 处理继续由各宿主负责，没有合并宿主特有副作用或改动 Run 状态机；同步入口统一使用 `syncTeamRunTerminalState`，终态事件分类改名为 `IsTeamRunTerminalLifecycleEvent`，移除已过时的 `projection` 命名。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team ./internal/api/runtimeapi ./cmd/aicli/commands -run 'Test(IsReplayableTeamLifecycleEvent|ReadReplayableTeamLifecycleEventsFiltersBoundedEventPage|SyncTeamRunTerminalState|TeamRunDetailAndLifecycleReplayUseCurrentSummary|LocalTeamRunProjectsTerminalEventsAndReplaysMissedSummary|LocalTeamLifecycleReplayOnlyMirrorsCurrentSummary)' -count=1`：通过；
- 本切片未启动真实 Team Run、未调用真实 provider、未运行浏览器 E2E。

仍未完成：API/CLI desired-run 选择、宿主 session cleanup 与 orchestrator/supervisor 适配仍按宿主能力分离；本切片没有完成 P3 整体收敛，也没有执行真实 provider 或浏览器 E2E。

### 2026-12-19：删除 Team Store 到 AgentControl 的旧 task fallback

已完成：

- 删除未被生产调用的 `AgentControlTaskRecords`：该函数会从 Team Store 的 `Task`/`Teammate` 视图重新拼装 AgentControl task records，属于已删除的第二套 task 投影路径；
- 保留 `AgentControlTaskRecord` 作为 SQLite 事务写入时的单向值映射，以及 `AgentControlTaskRegistry` 对共享 `agent_control_task_records` 的读写入口；没有新增 `team_run_tasks` 表或兼容 fallback；
- 删除依赖旧 fallback 的结构测试，新增直接读取共享 AgentControl task records 的行为测试，确认任务、assignee、session、路径、路由字段和状态均来自共享表。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team ./internal/sessionpurge ./internal/toolbroker -count=1`：通过；
- 本切片未启动真实 Team Run、未调用真实 provider、未运行浏览器 E2E。

### 2026-12-19：Store runtime CRUD 命名收敛为 Run/Worker

已完成：

- `Store` 的运行时 CRUD 方法从 `CreateTeam` / `GetTeam` / `ListTeams` / `UpdateTeamStatus` / `ListTeamIDs` 收敛为 `CreateRun` / `GetRun` / `ListRuns` / `UpdateRunStatus` / `ListRunIDs`；
- worker 方法从 `UpsertTeammate` / `GetTeammate` / `ListTeammates` / `UpdateTeammateState` / `UpdateTeammateHeartbeat` 收敛为 `UpsertRunWorker` / `GetRunWorker` / `ListRunWorkers` / `UpdateRunWorkerState` / `UpdateRunWorkerHeartbeat`；
- 全部生产调用方和行为测试已迁移，没有保留旧方法别名或兼容包装；底层表仍使用已确定的 `team_runs` / `team_run_workers` 物理命名，避免把产品 Team Template 与运行时 Run 混为一谈。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi ./cmd/aicli/commands -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/team ./internal/api/runtimeapi ./cmd/aicli/commands -run '^$'`：编译通过；
- 本切片未启动真实 Team Run、未调用真实 provider、未运行浏览器 E2E。


### 2026-12-19：P3 第八刀（Run/Worker 内部执行术语收敛）

已完成：

- `RunTerminalServices` 的残留调用点统一为 `TerminalRunServices`；终态服务字段 `IgnoreBusyTeammates` 改为 `IgnoreBusyWorkers`，busy-worker 查询 helper 改为 `hasBusyRunWorkers` / `countRunWorkersByStateTx`，没有保留旧别名；
- `RunWorkerConflictError` / `ErrRunWorkerExists` 的实现文件及错误说明改为 Run/Worker 术语，文件名从 `teammate_conflict.go` 收敛为 `run_worker_conflict.go`，冲突语义明确为同一全局 worker ID 不可跨 Run 重新归属；对应行为测试同步改名，不改变 store 冲突行为；
- `WorkerRunner` 实现与测试文件名已统一为 `worker_runner.go` / `worker_runner_test.go`；架构文档改用 `RunRecord` / `RunWorker` / `WorkerRunner` 描述当前运行时视图，不再把它们写成 `Team` / `Teammate` Go 类型；
- 本切片未增加表、状态源、兼容别名或 fallback；shared AgentControl task contract 中的 `team_id` 仍按现有协议承载 Run ID，宿主共享服务边界未在本切片伪称完成。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team -count=1`：通过（56.691s）；
- 本切片未启动真实 Team Run、未调用真实 provider、未运行浏览器 E2E；跨包回归仍需在最终验证阶段运行。

仍未完成：API/CLI/Chat/supervisor 的共享 Run lifecycle 服务边界、shared task/tool 协议中剩余的 `team_id` 命名收敛、兼容登记表复核与 P4 全量行为验收（含真实 provider/浏览器 E2E）。


### 2026-12-19：P3 第九刀（Run Supervisor 边界与命名收敛）

已完成：

- 将内部 supervisor 包从 `internal/teamsupervisor` 移至 `internal/runsupervisor`；Supervisor 的内部 scope 字段由 `TeamID` / `DesiredTeams` 收敛为 `RunID` / `DesiredRuns`，宿主配置入口由 `BuildTeamSupervisorConfig` 改为 `BuildRunSupervisorConfig`，owner lease advisory 由 `TeamOwnerAllowed` 改为 `RunOwnerAllowed`；不改变对外 Team lifecycle event 的 `team_id` 协议字段；
- API 与本地 CLI lifecycle adapter 改用 Run supervisor，desired run、run loop、worker cleanup helper 的内部命名同步收敛；Run terminal cleanup 不再以 teammate 命名内部 helper；
- `team_run_execution_sqlite.go` 的本地读取 helper 使用 `runForExecutionRead` / `workers` 命名，避免把 Run-owned worker 数据描述为 legacy teammate；
- 本切片未增加 supervisor 状态源、宿主 fallback 或并行生命周期实现；对外 Team 路由/事件产品名仍保留，只有内部运行时身份和服务边界改为 Run/Worker 术语。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/runsupervisor ./internal/runtimehost ./internal/api/runtimeapi ./cmd/aicli/commands -count=1`：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/team ./internal/runsupervisor ./internal/runtimehost ./internal/api/runtimeapi ./internal/toolbroker ./cmd/aicli/commands -run '^$'`：通过；
- 本切片未启动真实 Team Run、未调用真实 provider、未运行浏览器 E2E。

仍未完成：shared task/tool/preflight/outcome contract 中的 `team_id` / `TeammateID` 对外协议是否进一步迁移、API/CLI/Chat lifecycle adapter 的更深服务合并、P4 全量行为验收（含真实 provider/浏览器 E2E）。


### 2026-12-19：P3 第十刀（Run 执行读取协议与前端 DTO 收口）

已完成：

- Run worker 读取唯一使用 `GET /api/runtime/team-runs/{id}/workers`，移除能力表中的 `run_teammates_read`，统一为 `run_workers_read`；执行面板中英文文案相应改为 Worker/执行者，不再描述旧 Team 投影。
- Run tasks、workers、events 的 JSON 作用域字段改为 `run_id`；Run workers 端点返回 `workers` 数组，不再输出 `team_id` 字段。对外 API 的 Task/Worker/Event JSON tag 与前端类型一致；前端 SSE decoder 也只接受 `run_id`，并有旧 `team_id` 事件拒收回归测试。
- 前端 task、worker、route preview、event 类型收敛为 `RuntimeTeamRunTask`、`RuntimeTeamRunWorkerRecord`、`RuntimeTeamRunRoutePreview`、`RuntimeTeamRunEventRecord`；删除已无活动 API 消费者的 legacy Team/Teammate/Task/事件/mailbox/path-claim DTO 与查询类型，保留共享错误 envelope。
- 清理架构文档与用户指南中仍指向 `/teammates` 的现状描述，并通过 API 测试验证 workers capability、响应数组以及 Run 作用域字段。
- 保留当前持久化 worker ID 的既有不透明前缀，避免改名破坏现有 task assignee、gate 与 snapshot 间的确定性关联；外部字段与协议仍只使用 worker/run 术语。

验证：

- `GOMAXPROCS=2 go test -p 1 ./internal/team -count=1`：通过；
- Runtime API 聚焦测试（Run tasks/workers projection、能力表、lifecycle event、frozen route、session provisioning）：通过；
- `GOMAXPROCS=2 go test -p 1 ./internal/toolbroker ./internal/runtimehost ./internal/runsupervisor -run '^$'`：编译通过；
- 前端 `npx tsc -b --pretty false`、`npm run lint:i18n`：通过；runtime-teams 全目录加 Run lifecycle SSE 测试共 31 个文件、152 项通过；
- 本切片未启动真实 Run、未调用真实 provider、未运行浏览器 E2E。

该阶段保留 AgentControl/shared task、tool、preflight、outcome 与 mailbox 查询协议中的通用 `team_id` / `TeammateID`。字段迁移需连同持久化、事件投影和外部 API 一起评估。

### 2026-12-26 P3 宿主生命周期与 P4 真实模型验证

- 修复 Team Run 工具结果在模型历史中丢失 Run ID、版本和预检详情的问题。聊天入口实测 Run `trun_d1398ff94c77476dbdbaed835828a9bc` 在 18.997 秒内完成三项任务，三项均回退到父模型。父邮箱收到 1 条携带摘要的 `completed` 报告。五包无缓存回归通过。

- `backend/internal/runtimehost/team_lifecycle.go` 统一 active Run 扫描、owner 预检、循环启动、租约竞争及监督事件。`team_terminal.go` 统一回放当前总结、等待清理、排除 Lead 和会话去重。删除 API/CLI 两套重复实现。CLI 保留当前 Lead 的范围过滤与交互恢复策略。
- 删除 CLI 扫描阶段的 `synthesizeLocalRunWorkers`。`backend/internal/team/orchestrator.go` 取得租约后调用 `run_worker_recovery.go`，在事务中复验 fencing token，按冻结快照恢复产品成员。旧内部 Run 仅在名册为空且仍有可执行或执行中任务时恢复。
- `TestRecoverRunWorkersRestoresFrozenRosterOnlyForLeaseOwner`、`TestTeamLifecycleSupervisorRestartsFailedLoopWithoutExternalSync`、`TestTeamRunStartAPISupervisesProjectedTaskThroughOutcomeAndSummary` 和 CLI 恢复、延迟清理、总结回放测试通过。工具 Start 重试保留原始 draft 版本，由 Store 处理相同请求重放。
- 严格架构门禁与 `go build -p 1 ./...` 通过。`team-goal-driven-live-e2e.go` 使用 `magpie/opencode-go/deepseek-v4.1-flash`、`high`，3 个任务全部完成，`summary_state=ready`，无路由或总结回退。运行证据见 [Team 架构 §6.3](../architecture/team-architecture.md)。
