# Team 产品方向调整与可实施架构详细设计

> 状态：实施设计（Target Architecture / Implementation Specification）
> 日期：2026-11-27
> 基线：现有 Team 内核与 `team-architecture.md` 当前架构
> 目标：将 Team 从“多个 Agent 的执行容器”升级为“可配置、可复用、具备专业角色与协作规范的 AI Organization”，同时保留现有执行内核。

> 说明：本文是目标架构与 2026-11-27 实施设计快照。后续已落地的 AI Team Composer `/compose` 路由、目标驱动 Lead Plan、真实 provider E2E 与浏览器 E2E 等，以 [team-architecture.md](team-architecture.md) 的当前基线为准。

> 架构减法更新：独立 Workflow registry（`TeamWorkflow` 资源、版本表/API/工具与前端编辑面板）已删除；协作流程配置改为 Blueprint 的 `workflow` 内嵌字段，随 Blueprint revision 冻结，并在创建 Run 时由纯编译器校验/编译。下文涉及独立 Workflow registry、`/team-workflows`、`team_workflows` / `team_workflow_versions` 与 `workflow_ref` 的内容均视为已被取代的历史目标设计。
>
> 模板命名更新：`TeamDefinition` / `TeamDefinitionVersion` 与 Blueprint 双命名已收敛为 `TeamTemplate` / `TeamTemplateVersion`（migration 48）；对外统一 `template_id` / `template_key`、`/api/runtime/team-templates` 与 `template_*` capabilities。Team 成员角色统一为模板内嵌 `RoleSpec`，Profile registry 已删除；下文涉及旧 `/team-definitions`、`definition_id`、`blueprint_key`、Team Profile 的段落均为历史目标设计或早期实施快照。

---

## 0. 执行摘要

### 0.1 核心决策

**不重写 Team 执行内核；重构/补齐 Team 产品层。**

保留现有 Team Store、Orchestrator、Scheduler、Task Graph、WorkerRunner、Mailbox、Task Outcome、Lease/Fencing、Events、Final Summary、Runtime API 与现有 UI 的运行监控能力。新增一层可复用的组织定义与计划编译能力，使 Team 和普通 Subagent 在产品体验及实际工作模式上有清晰区别。

### 0.2 新定位

- **Agent**：当前会话内的通用智能执行者。
- **Subagent**：临时、边界明确的任务委派，Parent 管理并收取结果。
- **Team**：可复用的 AI 组织（Reusable AI Organization），拥有专业角色、团队策略、偏好、协作流程、质量门禁、可复用模板和 Run 快照。

Team 的差异不以 Agent 数量衡量，而以组织定义、角色专业化、任务图、协作协议、阶段治理、质量验证和可复用性衡量。


### 0.3 产品层优先顺序

1. Teammate Profile（专业角色定义、版本化）
2. Team Policy 与 Team Preferences（结构化规则和偏好）
3. Prompt Composition 与 Preview / Explainability
4. Team Blueprint（可复用组织模板，含成员和工作流）
5. 内嵌 Workflow / Planning / Gate（计划生成、依赖验证、阶段控制）
6. Team Studio / Library / Run UX
7. AI Team Composer（自然语言创建与推荐）
8. Team Memory（后续阶段，建立明确的消费机制后再开发）

---
## 1. 当前架构基线与范围

现有执行内核已包含 Team / Team Run / worker / Task 等对象；Team Run 采用 Template → Run Snapshot → Start → 以 Run ID 写入同一 Run 的 worker/task/event 状态。scheduler/orchestrator 使用 `RunRecord` / `RunWorker` 运行时视图，内部 orchestrator 目前仍是执行权威，但不再存在独立 legacy Team/Teammate 表或 `legacy_team_id` 投影身份。

已有核心能力（以当前架构基线文档为准）：
- Team domain model、SQLite Store 与 migrations
- Orchestrator、Scheduler、ready/claim、依赖调度、task lease/reclaim
- WorkerRunner 与 session binding
- Team mailbox、message receipts、digest/wake
- Task Outcome（done / failed / blocked / handoff）
- Path claims、owner lease、fencing token
- Team events、cursor、terminal reconciliation、final summary
- Team Definition / Run draft / preflight / start 基础产品 API
- Web Team Directory / Details / Roster / Tasks / Events / Mailbox / Path Claims / Summary / Studio 相关页面

当前剩余产品与运行闭环缺口包括 Team Memory、默认入口验证与字段级 Plan graph editor。Blueprint editor 主路径已接入并完成 capability、CAS、finding 路径与编辑边界的聚焦测试；覆盖 Definition catalog/detail/create/update、version read、archive、draft 编辑、非 draft 只读、已发布 Profile 引用选择、内嵌 workflow JSON 配置、validate/publish 和 stale/CAS reload；独立 Workflow registry/editor 已删除。Run 页已接入 Plan JSON 编辑、lifecycle controls、独立 Run event timeline/SSE fallback、attempt lineage、artifact panel、只读 Review Gate panel 与 budget hard-stop 主路径；新增设计仍不得把目标能力描述为已全部交付。

### 1.1 现有执行内核保护原则

- 不在本项目中重写 Orchestrator、Scheduler 或 WorkerRunner。
- 新增产品层输出必须转换成现有 Run/Task/Worker 可接受的执行输入。
- Team Run Snapshot 启动后不可被 Blueprint/Profile 后续修改追溯影响。
- 所有新增配置经过服务端校验和 preflight。
- 保留现有 fail-closed executor probe、durable-store 检查、身份与 workspace scope。
- Profile、Team Policy 与 Blueprint 内嵌 Workflow 都是 Prompt/Plan 的输入；不能覆盖 Runtime/Security Policy。

### 1.2 当前实施状态（源码审计快照：2026-11-27）

本节是对本方案与当前工作树的实施核对，不改变本文“Target Architecture /
Implementation Specification”的定位。判断依据是源码、路由、测试和已经存在的
能力声明；本方案后续章节中的建议接口、Phase 清单和 MVP checkbox 不能单独作为
“已完成”证据。当前实现基线仍以
`docs/architecture/team-architecture.md` 的实施状态矩阵为准。

> 2026-12-19 后续更新：`TeamProfile` / `TeamProfileVersion` registry、`/team-profiles`
> 路由与前端 Profile 面板已删除（migration 47）；Team Blueprint 的 lead 与成员改为
> 内嵌 `RoleSpec`，静态角色预设与文件 Agent Definition 只作为编辑器复制来源。
> `RoleSpec` 值对象已移入 `backend/internal/agentdef` 并作为唯一角色 schema：
> `subagent_spawn.agent_ref` 解析的文件 Agent Definition 与 Team worker 均冻结为
> 同一 `RoleSnapshot` 结构（`ref` + `role_spec` + `content_hash`）。
> migration 49 已将运行时执行身份统一为 Run ID：旧 `teamrun_<run_id>` 数据被重映射，
> `team_runs` / `team_run_gates` / `team_run_budget_state` / `team_run_usage` 的
> `legacy_team_id` 列以及 API/工具/前端响应中的对应字段均已删除；
> migrations 50 / 52 已删除旧 `teams` / `teammates` 物理表，worker 落 `team_run_workers`
> （`run_id` 归属 Run），运行时状态/时间戳直接落同一条 `team_runs` 行；内部 scheduler
> 视图已命名为 `RunRecord` / `RunWorker`，Store runtime CRUD 已使用 Run/Worker 命名，runner
> 实现与文件已命名为 `WorkerRunner` / `worker_runner.go`；API/CLI/Chat/supervisor 的共享
> Run lifecycle 服务边界仍属 P3 后续项。
> legacy `/api/runtime/teams/*` HTTP 路由（含 `/teams/reload`）与 `pkg/skillsapi`
> 中失效的 Team 控制面 client/types/tests 已删除；前端 Team 视图 URL 收敛为
> `team_view=runs|templates`，`team_view=blueprints` 与 `teams`/`dispatch` 兼容别名已移除；
> `team-blueprint-*` 组件/DOM id/imports 与 i18n `panels.teamsPanels.blueprints.*` namespace
> 已统一重命名为 `team-template-*` 与 `panels.teamsPanels.templates.*`。
> 下表涉及 Profile registry 的条目仅保留为历史实施记录。

| 方案能力 | 状态 | 当前代码/测试证据 | 尚未闭环或限制 |
|---|---|---|---|
| Teammate Profile registry、版本和生命周期 | ✅ 已实现（主路径） | `backend/internal/team/team_profile_registry.go`、`team_profile_registry_sqlite.go`、`backend/internal/api/runtimeapi/team_profile_handlers.go`；支持 draft/update/publish/clone/archive、owner/workspace scope、CAS、不可变版本；前端 `team-profiles-panel.tsx`、`team-profile-editor.tsx` 已接入编辑动作、版本查看和客户端版本差异展示 | 相关 Profile Vitest 覆盖版本差异展示；未发现服务端 diff API，完整浏览器 E2E 未在本轮执行 |
| Built-in Profile catalog | ✅ 已实现 | `backend/internal/team/team_profile_builtin.go` 提供 9 个内置角色（Architect、Backend Engineer、Frontend Engineer、Researcher、QA Engineer、Code Reviewer、DevOps Engineer、Security Analyst、Technical Writer）；`team_profile_builtin_test.go` 和 `team_profile_handlers_test.go` 覆盖目录及 clone | 这是角色模板目录，不等同于可直接修改的 registry 记录 |
| Team Policy / Preferences schema、快照和部分执行接线 | 🟡 部分实现 | `team_policy_preferences.go` 提供严格 normalize、分层 settings、stricter-wins 合并；`team_effective_settings.go` 在 Draft snapshot 保存 team/member effective settings；concurrency/writers 投影到 legacy Team limits，retry cap、mailbox broadcast 和预算上限已接入执行/校验；`team_effective_settings_test.go`、`team_run_effective_settings_integration_test.go`、`team_effective_settings_handlers_test.go`、budget tests 覆盖 | 仍未接入全部执行路径；model preference、review quality、delivery/output 等字段仅作为 snapshot/guidance 或后续 Gate 输入；不存在独立 Policy/Preferences CRUD |
| Team Template schema、内嵌 RoleSpec 校验和发布版本 | ✅ 主路径已实现 | 后端 `team_template_config.go`、`team_template_config_sqlite.go`、`team_template_config_test.go`；路由 `/api/runtime/team-templates`，提供 list/create/get/PATCH/delete(archive)/validate/publish/version 与 `/compose`；前端 Team Template editor 及 fields/state/validation modules 覆盖 catalog/detail/create/update、version read、archive、draft 编辑、非 draft 只读、内嵌 RoleSpec、内嵌 workflow JSON、JSON policy fields、field-addressable findings、normalize-before-validate、publish validation 和 stale/CAS reload；聚焦组件测试与 runtime-teams 浏览器 E2E 覆盖主路径 | 无 clone 路由是明确 API 边界；字段级 Plan graph editor 和完整产品闭环仍未完成。不要把 `/team-blueprints` 当作实际端点 |
| Team Template 内嵌 Workflow 配置与 gate condition 校验 | ✅ 主路径已实现（内嵌配置） | `team_workflow.go`、`team_workflow_test.go` 保留 TeamWorkflowConfig schema/校验；`team_template_config.go` 将 `workflow` 作为 Team Template 内嵌字段并在 validate/publish 时校验；Plan compile 为 gate 生成 review task，运行时 gate/rework 已接入；前端仅在 Team Template editor 中维护内嵌 workflow JSON；独立 Workflow registry、API、工具与编辑面板已删除 | gate condition 仍是固定 verdict 枚举，不提供任意表达式；无独立 workflow 版本、发布或归档入口 |
| Plan compiler、role assignment、DAG | ✅ 已实现（确定性编译主路径） | `team_plan.go`、`team_plan_test.go`、`team_run_plan.go`；基于已发布 Team Template（可选内嵌 Workflow）做确定性编译、依赖/DAG 校验、role assignment；内嵌 Workflow 的 Team Template 创建 Run 时直接编译进 Run snapshot；`team_run_plan.go` 从 Run snapshot 的计划生成执行图，并拒绝 runtime config 覆盖 Plan-owned 字段 | 无独立 Workflow/TeamPlan registry、revision 表或 `/team-plans` 路由；这是确定性模板编译，不是 Team Composer |
| Product Run plan 读取、CAS 编辑和 Start 冻结 | ✅ 已实现（后端/API/client/UI 主路径） | `team_run_plan_sqlite.go`、`team_run_plan_handlers.go`、migration 45：支持 GET/PUT `/team-runs/{id}/plan`，直接读写 Run snapshot 内嵌 Plan，以同一个 `TeamRun.version` 做 CAS；Plan 来源、更新者/时间与 proposal hash 作为 snapshot 审计元数据；不再有 `team_run_plan_edits`、`team_run_execution_snapshots` 表或独立快照字段；`runtime-team-run-plan-panel.tsx` 从 Run snapshot 读取 Plan 和来源/内容哈希，Start 后按 Run 状态只读；`team_run_plan_sqlite_test.go`、`team_run_plan_handlers_test.go`、`runtime-team-run-plan-panel.test.tsx`、Playwright E2E 覆盖 | UI 当前是 JSON editor，不是完整字段级表单或 graph editor；Start 冻结通过 Run 状态转换与 Run snapshot 实现，没有第二份 execution snapshot |
| Lead Plan 提案、审核/应用 | 🟡 部分实现（goal-driven 提案切片） | `team_run_plan_proposal_handlers.go`、`runtimehost/lead_plan_service.go`、`team_plan_proposal.go`、`runtime-team-run-plan-proposal.tsx`；支持只读 Lead Plan 提案、工具/技能关闭的规划边界、按 Run version + `proposal_hash` 应用；`team_run_plan_proposal_handlers_test.go`、`runtime-team-run-plan-panel-proposal.test.tsx`、真实 provider 脚本和浏览器 E2E 覆盖 | 仍是 Lead Plan 提案切片，不是完整 Product AI Composer；提案本身不落盘，只以 read-only response 返回 |
| Prompt Composition、manifest 和 snapshot Prompt Preview | 🟡 部分实现 | `team_prompt_composer.go`、`team_run_prompt_preview.go`、`team_run_execution_prompt.go`；Preview 与 Plan-derived execution 复用 snapshot composition，生成 aggregate `manifest_hash`、sections、来源/version/hash、budget 和 truncation；`team_run_prompt_preview.go` 拒绝 member/task assignee 不匹配；前端 `runtime-team-prompt-preview.tsx` 展示主要信息 | 执行时 `worker_runner.go` 仍追加 mailbox digest、task context 和 route 信息，不进入 composer budget；Preview 不包含 sessions/system prompts/files/live policy；完整 manifest 仍未独立持久化到 Run snapshot；UI 未展示全部 source/hash 字段 |
| Product Run draft snapshot、preflight、start 幂等和运行时执行状态 | ✅ 已实现（主执行路径） | `product_resources.go`、`product_resources_sqlite.go`、`team_run_start.go`、`team_run_plan_sqlite.go`；Run snapshot 是唯一配置与计划真相，草稿期 Plan 更新与 Session 绑定以 Run version/checksum 做 CAS；Start 事务检查幂等、版本和状态后把 Run 转为 active 从而冻结同一份 snapshot，并直接以 Run ID 更新 `team_runs` / `team_run_workers` / task / `team_run_events` 状态；`legacy_team_id` 持久化列与响应字段已由 migration 49 删除，旧 `teams` / `teammates` 表已由 migrations 50 / 52 删除，events/path claims/mailbox receipts/owner leases 由 migration 53 统一为 `team_run_*` + `run_id`；Draft/Preflight/Preview/Start 测试覆盖 | 内部 orchestrator 仍由既有服务边界驱动，现用 `RunRecord` / `RunWorker` 与 Run/Worker Store 方法；task 仍共用 `agent_control_task_records`，API/CLI/Chat/supervisor 的共享 lifecycle/service 命名与职责仍待 P3 收口；snapshot 仍非独立 event/history 内核；没有 complete per-task prompt manifest/artifact manifest 持久化 |
| Product Run start 的执行可用性 | ⚠️ 条件可用 | `teamRunCapabilities` 和 `TeamRunStarter` 明确区分 `run_start`；executor、durable store、session checker 等 wiring 会影响实际 readiness | session existence 检查依赖 checker 注入；不能把 legacy route resolver 或“有 start handler”写成无条件可运行 |
| Product Run pause/resume/cancel/retry/replan、事件流和历史 | ✅ 已实现（后端/API/client/UI 主路径） | `team_run_lifecycle_sqlite.go`、`team_run_lifecycle_handlers.go`、`team_run_event_stream.go`、migration 36；支持 pause/resume/cancel/retry/replan、durable operations、event cursor、SSE stream、attempts lineage；前端 `team-run-controls.tsx` 和 `runtime-team-run-timeline.tsx` 按 capability 接入 controls、CAS 冲突刷新、幂等键、新 Draft attempt 跳转、SSE 优先/轮询降级；`team_run_lifecycle_sqlite_test.go`、`team_run_lifecycle_handlers_test.go`、组件测试覆盖 | retry/replan 创建新的 Draft attempt，不修改旧 Run snapshot；cancel 的任务清理由 handler 编排，store 直接调用只做状态投影；没有独立 `/history` 聚合端点，`run_history` 当前由 event cursor/attempt 读取提供；浏览器 E2E 未执行 |
| Review Gate、verdict、bounded rework | 🟡 部分实现（后端/API/client/UI 主路径） | migration 37 `team_run_gates`；`team_plan.go` 为 gate 生成独立 `review_gate` task 并校验 reviewer role/assignee 独立性；`task_outcome_contract.go` 接收 `review_verdict/review_findings/review_evidence`；`team_run_gate_sqlite.go` 实现 approved/blocked/changes_requested、bounded fix/review rework、max-fix/dynamic-task 终止和 failed-gate 终态裁决；`GET /team-runs/{id}/gates`、前端 gate client/type 与 `runtime-team-run-gates-panel.tsx` 覆盖状态/verdict/findings/fix-cycle 只读展示 | 浏览器 E2E 未执行；reviewer 独立性由 Plan 编译/校验保证，但尚无独立 reviewer 身份认证层；Gate 只使用固定 verdict condition，不引入表达式引擎；panel 不提供 owner 伪造 verdict 的入口 |
| AI Team Composer | 🟡 仅契约切片；产品能力未实现 | `team_composer_contract.go` 已定义严格 proposal envelope、规范化/hash/finding 校验和 tool-free `ComposerSession` 边界；方案中的 `/compose` 仍只是建议接口，当前实际 Definition 路由没有该 handler，也没有 Team-specific Composer proposal surface | 尚无 adapter、LLM 生成、proposal 保存确认或执行前审核闭环；不应把普通 plan/review 或前端 Studio 表单称为 AI Composer |
| Artifact retention/download 与 result_ref lineage | 🟡 部分实现（后端/API/client/UI 主路径） | migration 39 `team_run_artifacts`；`team_run_artifact.go` / `team_run_artifact_sqlite.go` 提供 multipart 幂等上传、SHA-256/bytes、`<ArtifactRoot>/team-runs/<run_id>/<artifact_id>` 文件存储、owner/workspace scope、download、tombstone delete、bounded retention sweep 和 policy；TaskOutcome `result_ref` 仅绑定同 Run 已登记 artifact；`team_run_artifact_handlers.go` 注册 list/upload/download/delete/prune；前端 `runtime-team-run-artifacts-panel.tsx` 按 capability 提供 list/download/upload/delete/prune；后端/API/UI 测试覆盖 | 默认内容根只从 file-backed Team store 派生，memory/DSN-only 默认能力仍 `unsupported`，且没有 YAML 内容根/retention 窗口配置入口；上传当前使用 owner/workspace 身份，无独立 worker upload token；retention 依赖 create/list/start/prune sweep，无后台 ticker；运行中 Run 证据保留到 terminal 后才可清理；浏览器 E2E 未执行 |
| Team-scoped Memory | ⛔ 未实现 | Product capability map 尚没有 Team Memory scope/provenance/consent/retrieval 闭环；通用 session/project memory 能力不能替代 Team-scoped memory | 仍需 migration 40、候选审批、source Run/task lineage、sensitive filtering、revoke 和显式 prompt retrieval |
| Run/task attempt lineage | ✅ 已实现（API/domain/UI） | `team_run_lifecycle_sqlite.go` 提供 retry/replan lineage、attempt number 和 `ListTeamRunAttempts`；task attempt 历史可从 `team_run_events` 读取；capability `attempt_lineage` 已支持；`runtime-team-run-attempts-panel.tsx` 展示链、状态、phase 和 Run snapshot hash | task attempt 读取仍依赖事件查询，不是独立历史表；浏览器 E2E 未执行 |
| Budget hard-stop | 🟡 部分实现（后端/API/UI 主路径） | migration 38 新增 `team_run_usage` / `team_run_budget_state`；冻结 effective settings 中的 token/tool/wall 上限；Team Studio 提供三个预算输入；`agent.Result` → `SessionResult` → `TaskRunResult` 传播 usage/tool calls/duration；Orchestrator dispatch 前 gate、失败未启动任务、Runner 注入剩余 token/tool/wall + deadline；预算耗尽时 terminal fallback reason=`budget_exhausted`；`GET /team-runs/{id}/budget` 与 `runtime-team-run-budget-panel.tsx` 接入；`team_run_budget_*_test.go`、`runtime-team-run-budget-panel.test.tsx` 覆盖 | 并行任务可能拿到相同剩余额度并在终态前短暂超调；usage 在 task 终态落账，不是逐调用共享 meter；wall elapsed 含 pause 时长；浏览器 E2E 未执行；Composer budget 仍只约束 section composition |
| Team Studio / Library / Run UI | 🟡 部分实现 | `team-studio-panel.tsx`、Profile/Blueprint panels、`runtime-team-runs-view.tsx`；Run monitor 已接入 Plan JSON editor、lifecycle controls、event timeline/SSE fallback、attempt lineage、budget meter、artifact panel 和只读 Gate panel，并有组件/集成测试；Blueprint editor 的编辑动作与边界（含内嵌 workflow）已有聚焦测试 | Team Memory UX 和字段级 Plan graph editor 仍未完成；Plan UI 是 JSON editor，不是字段级 graph editor |

#### 实际 API 边界

当前注册的产品路由（均位于 `/api/runtime` 下）与本文建议表并不完全相同：

- Team Template 使用 `/team-templates`：`GET/POST` 列表/创建、`GET/PATCH/DELETE
  /{id}`、`POST /{id}/validate`、`POST /{id}/publish`、`GET
  /{id}/versions/{version}`；DELETE 的实现语义是 archive。
- Profile registry 与 `/team-profiles` 已删除（migration 47）；角色由静态预设或文件 Agent Definition 复制为 Team Template 成员内嵌 `RoleSpec`。
- Workflow 没有独立路由/registry；它作为 Team Template 的 `workflow` 内嵌字段随
  模板 validate/publish 校验并冻结，`/team-workflows` 已删除。
- 独立 Plan registry（`/team-plans`）已删除；计划属于 Run，由
  `/team-runs/{id}/plan` 的 GET/PUT 提供 CAS 用户编辑。内嵌 Workflow 的
  Team Template 在创建 Run 时直接编译计划并写入 Run snapshot，不再有 Plan
  draft binding 或独立 revision 资源。
- Run 使用 `/team-runs`，实际支持 list/create draft、get、draft delete、
  preflight、prompt-preview、start，以及 pause/resume/cancel/retry/replan、
  attempts、events、events/stream、gates、budget 和 artifacts。Snapshot freeze
  在 Start 事务内完成；Gate 由 review task outcome 驱动，`GET /gates` 与
  `GET /budget` 都是只读投影。Artifact 使用 `GET/POST /artifacts`、
  `GET /artifacts/{id}/download`、`DELETE /artifacts/{id}` 和
  `POST /artifacts/prune`；list 只返回 metadata/policy，download 在每次读取时
  重新校验 owner/workspace、tombstone、terminal retention 和文件大小。
- Composer 已实现 `POST /team-templates/compose` 与
  `POST /team-templates/{id}/compose`（只返回提案，不保存/发布/启动）；
  Lead Plan 提案已实现 `POST /team-runs/{id}/plan/propose`。Team Memory 仍没有
  对应的已实现路由；不能仅因目标 API 表存在就视为可用。

因此，本文第 11 节的 API 表应理解为历史目标设计和命名建议；其中 `/team-workflows`
与 Team Template `clone` 不按“已实现”记录。Team Template `compose`、Lead Plan 提案、
Run plan edit、lifecycle/event/attempt、只读 gate 和 artifact API 已实现后端
主路径；对应前端 Plan JSON editor、lifecycle controls、event timeline/SSE
fallback、attempt panel、artifact panel 和 gate panel 已接入 Run monitor。没有
独立 `/history` 聚合端点，不能把 `run_history` capability 解释为额外 endpoint。

#### 当前验证范围（以 `team-architecture.md` §6.3 为准）

Workflow registry 减法切片已执行并通过：

```text
cd backend
GOMAXPROCS=2 go test -p 1 ./internal/... ./cmd/... -run '^$'
GOMAXPROCS=2 go test -p 1 ./internal/team ./internal/toolbroker ./internal/toolregistry ./internal/policy -count=1
GOMAXPROCS=2 go test -p 1 ./internal/api/runtimeapi -run 'Test(TeamBlueprint|TeamComposer|TeamRun|LeadPlan|TeamProduct|TeamDirectory|StartTeamRun)' -count=1
GOMAXPROCS=2 go test -p 1 ./internal/runtimehost -run 'Test.*Team|Test.*Composer' -count=1
go build -o /tmp/team-composer-live-e2e.exe scripts/team-composer-live-e2e.go
go build -o /tmp/team-run-live-e2e.exe scripts/team-run-live-e2e.go
go build -o /tmp/team-goal-driven-live-e2e.exe scripts/team-goal-driven-live-e2e.go
go build -o /tmp/team-chat-live-e2e.exe scripts/team-chat-live-e2e.go
```

上述命令覆盖 Team domain/store、Blueprint（含内嵌 workflow）、plan/run 与
runtime API 的定向路径；脚本仅完成构建，未执行真实 provider E2E。未执行全仓库
Go 测试。另执行了 `cd frontend` 下的：

```text
npm test -- --run src/api/runtime/teams.test.ts src/api/runtime/team-run-plan.test.ts src/components/workspace/runtime-teams
npx tsc -b --pretty false
npm run build
npm run lint:i18n
npx playwright test e2e/runtime-teams.spec.ts
```

本轮 runtime-teams 相关 Vitest 为 32 个文件 / 181 个测试通过（已删除独立
Workflow editor/panel 测试）；TypeScript 与 frontend build 通过，仍有既有
chunk-size 和 ineffective dynamic-import 警告；`npm run lint:i18n` 通过；
Playwright `e2e/runtime-teams.spec.ts` 6 项通过。未执行完整前端 Vitest、真实
provider E2E、live deployment 或 production 验证。因此本文不宣称全链路和所有
MVP checkbox 已完成。

---
## 2. 产品模型与关键概念

### 2.1 概念模型

```text
Team Library
  └── Team Blueprint (versioned reusable organization)
       ├── Members (role slots)
       │    └── Teammate Profile (versioned role)
       ├── Team Policy
       ├── Team Preferences
       ├── Workflow（Blueprint 内嵌配置）
       ├── Tool / Skill policies
       └── Output / Quality contracts
             │
             ▼
       Team Run (immutable snapshot)
         ├── Blueprint snapshot
         ├── Profile snapshots
         ├── Policy & preference snapshot
         ├── workflow 内嵌快照
         ├── Prompt composition manifest
         └── Planned Task Graph
               │
               ▼
       Preflight → Start → Existing Team Execution Kernel → Run Projection → Results
```

### 2.2 核心实体定义

| Entity | 说明 | 是否可编辑 | 版本化 |
|---|---|---|---|
| Teammate Profile | 可复用专业角色 | 是 | 是 |
| Team Blueprint | 成员、流程、策略、偏好组合 | 是 | 是 |
| Team Member Slot | Blueprint 中一个角色槽位及绑定配置 | 是 | 随 Blueprint 版本 |
| Team Policy | 团队行为、协作、质量、失败策略 | 是 | 随 Blueprint 版本 |
| Team Preferences | 并发、模型、推理、沟通、预算等偏好 | 是 | 随 Blueprint 版本 |
| Workflow（Blueprint 内嵌配置） | 阶段、任务依赖模板、Gate 和条件 | 随 Blueprint 编辑 | 随 Blueprint revision 冻结，无独立版本 |
| Team Run | 一次团队执行 | 生命周期操作 | 启动配置冻结 |
| Run Snapshot | Run 实际使用的 Blueprint/Profile/Policy/内嵌 Workflow/Prompt 输入 | 否 | 不可变 |
| Prompt Manifest | Prompt 分层、来源、版本、hash、注入摘要 | 否 | 不可变 |
| Task Plan | 计划任务、依赖、assignee、deliverables、验证条件 | start 前可编辑 | Run 版本 |


### 2.3 Profile 与 Blueprint 边界

**Teammate Profile 负责“这个角色如何工作”；Blueprint 负责“这个组织如何组成并协作”。**

Profile 不直接持有具体运行 session ID。Session binding 只属于 Run/执行层。Profile 不绑定固定项目路径，不存放 run-specific task；这些均由任务与 Run Context 注入。

---
## 3. Teammate Profile 详细设计

### 3.1 Profile 配置

建议 Profile 的数据结构采用版本化、结构化 JSON，Prompt text 保留自由编辑能力。

```json
{
  "schema_version": 1,
  "profile_key": "backend-engineer",
  "name": "Backend Engineer",
  "description": "Implements backend services and data access changes",
  "role_prompt": "You are a senior backend engineer...",
  "responsibilities": ["API implementation", "business logic", "database changes"],
  "expertise": ["Go", "HTTP APIs", "SQL", "testing"],
  "working_style": {
    "approach": "inspect-before-edit",
    "verbosity": "concise-evidence-based",
    "autonomy": "task-bounded"
  },
  "decision_policy": ["Follow existing architecture", "Avoid unnecessary dependencies"],
  "output_contract": {
    "required_sections": ["Summary", "Files changed", "Tests", "Risks", "Unverified items"],
    "format": "markdown"
  },
  "review_policy": {
    "self_review_required": true,
    "evidence_required": true
  },
  "tool_policy": {
    "allowlist": [],
    "denylist": [],
    "inherit_team_policy": true
  },
  "skill_policy": {
    "mode": "auto",
    "preferred": [],
    "required": []
  },
  "model_preference": {
    "provider": null,
    "model": null,
    "reasoning_effort": null
  },
  "context_policy": {
    "include_task_context": true,
    "include_team_digest": true,
    "include_dependency_outcomes": true,
    "max_context_budget": null
  }
}
```

### 3.2 字段分组

| 字段 | 类型 | 说明 |
|---|---|---|
| `profile_key` | stable string | Profile 稳定标识，slug，不随显示名变更 |
| `name` / `description` | string | UI 展示 |
| `role_prompt` | text | 专业角色固定指令 |
| `responsibilities` | string[] | 角色职责 |
| `expertise` | string[] | 技术/领域能力标签 |
| `working_style` | object | 工作方法、沟通风格、自主程度 |
| `decision_policy` | string[] | 角色决策原则 |
| `output_contract` | object | 输出格式、必需字段、证据要求 |
| `review_policy` | object | 自检及验证要求 |
| `tool_policy` | object | 工具权限与继承策略；只可缩小授权，不可绕过运行时权限 |
| `skill_policy` | object | Skill 加载模式：auto/preferred/required |
| `model_preference` | object | 模型/Provider/Reasoning preference，空值表示继承 |
| `context_policy` | object | Context 选择与预算偏好 |

### 3.3 Profile 版本

- Profile 每次编辑形成新的 revision/version。
- Blueprint member 引用 Profile 的明确版本，或引用 `latest`（仅编辑态）；发布 Blueprint 时必须解析为具体 Profile version。
- Run snapshot 永远保存已解析 Profile 版本和原始配置内容，不依赖后续 Profile 更新。
- 删除 Profile 采用 archive/soft-delete；若被 Blueprint/Run 引用，不允许物理删除。
- Profile version 可从旧版本复制形成新版本；不允许直接覆盖已发布版本。

### 3.4 内置角色（第一批）

| Profile | 责任边界 | 不负责 |
|---|---|---|
| Architect | 架构、技术方案、接口边界、风险与决策记录 | 未授权的直接实现 |
| Backend Engineer | 后端逻辑、API、数据库实现、测试 | 修改无关前端或基础设施 |
| Frontend Engineer | UI、交互、状态管理、组件与前端测试 | 后端架构决策 |
| Researcher | 调研、来源收集、事实核验、比较 | 未经证据的结论 |
| QA Engineer | 测试策略、运行测试、验收、缺陷报告 | 直接修改待测实现（除非任务明确允许） |
| Code Reviewer | 独立审查、问题分级、证据与影响说明 | 默认直接修复被审代码 |
| DevOps Engineer | 部署、CI/CD、监控、环境和运维分析 | 未经授权的生产变更 |
| Security Analyst | 安全风险、威胁模型、权限与依赖检查 | 无授权的攻击性操作 |
| Technical Writer | 文档、用户指南、API 文档、变更说明 | 未经证据编造实现行为 |

内置 Profile 应可复制、修改、保存为用户自定义版本；不要将角色集合硬编码为唯一允许值。

---
## 4. Team Blueprint 详细设计

### 4.1 Blueprint schema

```json
{
  "schema_version": 1,
  "blueprint_key": "software-engineering-team",
  "name": "Software Development Team",
  "description": "Plan, implement, test, review and deliver software changes",
  "goal_template": "{{user_goal}}",
  "lead_profile_ref": {"profile_key": "team-lead", "version": 1},
  members": [
    {
      "member_key": "architect",
      "display_name": "Architect",
      "profile_ref": {"profile_key": "architect", "version": 1},
      "capacity": 1,
      "task_assignment_mode": "pinned-or-role-match",
      "enabled": true
    },
    {
      "member_key": "backend",
      "display_name": "Backend Engineer",
      "profile_ref": {"profile_key": "backend-engineer", "version": 1},
      "capacity": 1,
      "enabled": true
    }
  ],
  "workflow": null,
  "policy": {},
  "preferences": {},
  "skill_policy": {},
  "tool_policy": {},
  "output_contract": {},
  "limits": {
    "max_teammates": 5,
    "max_tasks": 30,
    "max_replan_cycles": 1
  }
}
```

> Schema 示例中 Blueprint 可以引用 Profile 的发布版本；Draft 可允许临时引用，Publish/Run Create 时必须校验并解析版本。`workflow` 是 Blueprint 自身的内嵌配置（可为 `null`，或完整 `TeamWorkflowConfig` 对象，见 §7.2），不再使用独立 Workflow 引用或发布版本。实现时 JSON Schema 应校验格式并在 API 层验证引用与权限。

### 4.2 Blueprint 状态

```text
Draft → Published → Archived
```
- Draft：可编辑、可预览、可运行（可选；推荐只允许在 preflight 通过后创建 snapshot）。
- Published：可复用的稳定版本，不代表永远不可修改；编辑创建新 revision。
- Archived：停止新建 Run，但历史 Run 仍可访问。

### 4.3 Blueprint 设计要点
- Blueprint 的成员是 Role Slots，不是已创建的运行 session。
- 每个 member slot 有 `member_key`，不依赖名称进行运行时匹配。
- 同一 Profile 可被多个 slot 引用，但需要明确是否允许同角色多实例。
- Lead 是特殊 slot，具有规划/协调/最终交付责任，不与普通 worker 的执行任务混同。
- Blueprint 只提供默认容量/偏好；实际运行限制仍由 Runtime policy 与 Preflight 决定。

---
## 5. Team Policy 与 Preferences

### 5.1 Policy 与 Preference 的区别
- **Policy**：规范、约束、必须遵守的行为；不可被任务 prompt 轻易覆盖。
- **Preference**：偏好、默认选择；允许 Run/task 在安全范围内覆盖。

### 5.2 Team Policy schema

```json
{
  "collaboration": {
    "peer_contact": "when_blocked_or_dependency_needed",
    "mailbox_broadcast_allowed": true,
    "duplicate_work_policy": "avoid_and_report_overlap"
  },
  "quality": {
    "require_evidence_for_completion": true,
    "review_required_for_code_changes": true,
    "test_required_when_applicable": true,
    "review_severity_levels": ["critical", "high", "medium", "low"]
  },
  "conflict_resolution": {
    "strategy": "lead_decides_after_evidence",
    "record_decision": true
  },
  "failure_handling": {
    "max_retries": 1,
    "retry_requires_reason": true,
    "escalate_after_exhaustion": true
  },
  "delivery": {
    "must_report_unverified_items": true,
    "must_report_blockers": true,
    "must_include_task_summary": true
  }
}
```

### 5.3 Team Preferences schema

```json
{
  "execution": {
    "mode": "dependency_aware_parallel",
    "max_concurrency": 4,
    "max_writers": 2
  },
  "planning": {
    "planning_depth": "standard",
    "task_granularity": "medium",
    "replan_on_blocker": true
  },
  "communication": {
    "progress_updates": "milestones_and_blockers",
    "peer_messages": "task_relevant_only"
  },
  "model": {
    "provider": null,
    "model": null,
    reasoning_effort": null
  },
  "budget": {
    "token_budget": null,
    "wall_time_seconds": null,
    "tool_call_budget": null
  },
  "output": {
    "detail_level": "normal",
    "final_format": "structured_markdown"
  }
}
```

### 5.4 配置继承与冲突解析

建议从低到高应用默认值，但安全与 Runtime policy 始终为最高约束：

```text
Runtime/Security Constraints (hard boundary)
  > Global User Defaults
  > Blueprint Policy (hard within team scope)
  > Profile Policy (role-specific, can narrow)
  > Run Overrides (preference-only, validated)
  > Task Instructions (goal/details, not policy override)
```

Preference 采用 merge；Policy 采用 constraint intersection / stricter-wins 规则，不做字符串拼接覆盖。对无法安全自动合并的冲突，在 preflight 中返回 validation error，提示用户修正。

---
## 6. Prompt Composition Engine

### 6.1 Prompt 分层

```text
Runtime/System Policy
       ↓
Global User Defaults (preferences only)
       ↓
Team Policy
       ↓
Teammate Profile (role prompt, responsibility, style, output contract)
       ↓
Workflow Phase / Task Specification
       ↓
Run Context (goal, dependencies, mailbox digest, files, artifacts, budget)
       ↓
Prompt Composer → Effective Prompt + Prompt Manifest
```

### 6.2 组合规则
- Prompt composer 不可修改 Runtime/System Policy。
- Global/Team/Profile Prompt 采用明确的 section，不拼成无法解释的巨型字符串。
- Task prompt 只包含当前 task 目标、限制、deliverable、依赖和验证条件。
- Context 注入应使用预算和相关性过滤；优先 Task Spec、依赖 outcome、相关文件摘要、Team mailbox digest。
- Prompt 组件需要来源标签、版本号、hash、长度、是否被裁剪、裁剪原因。
- Profile Prompt 不得包含 API secrets、tokens 或密码等凭据。
- 运行时执行 prompt 不应暴露可被非授权用户读取的敏感 system policy；Preview 仅显示用户可见的 composition sections 与摘要，权限受控。

### 6.3 Prompt Manifest

Run Member Snapshot 建议保存：

```json
{
  "composer_version": "1",
  "sections": [
    {"key": "runtime_constraints", "source": "runtime", "hash": "...", "included": true},
    {"key": "team_policy", "source_version": 3, "hash": "...", "included": true},
    {"key": "profile_role", "source_version": 2, "hash": "...", "included": true},
    {"key": "task_spec", "task_id": "task_x", "hash": "...", "included": true},
    {"key": "team_context", "hash": "...", "included": true, "truncated": false}
  ],
  "total_estimated_tokens": 0,
  "truncation": [],
  "route": {"provider": "inherited", "model": "inherited", "reasoning_effort": "inherited"}
}
```

### 6.4 Prompt Preview UI
用户应能看到：
- Profile Role Prompt
- Team Instructions / Policy（可见范围内）
- Task Prompt
- Context sources：任务依赖、mailbox、文件、skills
- Model route 的选择来源（Profile/Team/Global/Runtime）
- Tool/Skill 权限来源
- Token estimate、context truncation
- Prompt sections 的版本、来源与 hash

Preview 应支持「Explain this choice」视图，解释成员角色、模型、Skill、Tools 和 context 的选择依据。不要提供泄露运行时机密的 Raw System Prompt 导出。


---
## 7. 内嵌 Workflow 配置与计划编译

### 7.1 Workflow 目标
Workflow 是 Blueprint 可选的内嵌协作配置，定义阶段、任务类型、依赖规则、质量门禁和交付要求。它不独立持久化、版本化或发布；Blueprint 发布时随 revision 冻结，内嵌 Workflow 的 Blueprint 在创建 Run 时由纯编译器校验并编译为现有 Task Graph。它不直接启动 worker；未内嵌 Workflow 的 Blueprint 走 Definition-only 或 goal-driven 路径。

### 7.2 Workflow DSL（第一版采用 JSON，不先引入复杂 YAML/脚本）

以下 JSON 即 Blueprint `workflow` 字段的内容：

```json
{
  "schema_version": 1,
  "workflow_key": "engineering-standard",
  "name": "Plan → Implement → Verify → Review → Deliver",
  "phases": [
    {
      "phase_key": "planning",
      "name": "Planning",
      "task_templates": [
        {
          "task_key": "analyze",
          "role": "lead",
          "goal_template": "Analyze the request and define acceptance criteria",
          "deliverables": ["plan", "acceptance_criteria"],
          "depends_on": [],
          "required": true
        }
      ]
    },
    {
      "phase_key": "implementation",
      "name": "Implementation",
      "task_templates": [
        {
          "task_key": "implement_backend",
          "role": "backend",
          "goal_template": "Implement the backend work defined in the approved plan",
          "depends_on": ["planning.analyze"],
          "deliverables": ["code_changes", "tests"],
          "required": true
        }
      ]
    },
    {
      "phase_key": "verification",
      "name": "Verification",
      "task_templates": [
        {
          "task_key": "verify_backend",
          "role": "qa",
          "goal_template": "Verify implementation and report evidence",
          "depends_on": ["implementation.implement_backend"],
          "deliverables": ["test_results", "issues"],
          "required": true
        }
      ]
    },
    {
      "phase_key": "review",
      "name": "Review",
      "task_templates": [
        {
          "task_key": "review_changes",
          "role": "reviewer",
          "goal_template": "Independently review changes against requirements and quality policy",
          "depends_on": ["verification.verify_backend"],
          "deliverables": ["review_findings", "review_verdict"],
          "required": true
        }
      ],
      "gate": {
        "gate_key": "review_gate",
        "condition": "review_verdict == approved",
        "on_fail": "bounded_fix_cycle"
      }
    },
    {
      "phase_key": "delivery",
      "name": "Delivery",
      "task_templates": [
        {
          "task_key": "finalize",
          "role": "lead",
          "goal_template": "Summarize deliverables, evidence, known risks, and unresolved items",
          "depends_on": ["review.review_changes"],
          "required": true
        }
      ]
    }
  ],
  "limits": {
    "max_fix_cycles": 1,
    "max_dynamic_tasks": 10
  }
}
```

### 7.3 Workflow 编译步骤

```text
Blueprint + User Goal
       ↓
1. Resolve Profile versions and validate embedded Blueprint workflow
       ↓
2. Validate member slots and capabilities
       ↓
3. Generate planning input for Lead / Planner
       ↓
4. Generate candidate task plan
       ↓
5. Normalize task schema (role, goal, dependencies, paths, deliverables, priority)
       ↓
6. Resolve role slot → teammate instance
       ↓
7. Validate dependency graph (unknown refs, cycle, required role, writer conflicts)
       ↓
8. Apply Workflow gates / policy constraints
       ↓
9. Prompt composition per task/member
       ↓
10. Preflight + human review when needed
       ↓
11. Freeze Run Snapshot
       ↓
12. Start → existing Team orchestrator
```

### 7.4 Planning 可控范围

第一版不允许 Planner 任意创造无限成员或任务：
- Planner 只能使用 Blueprint 已声明的 Role Slots。
- 可以建议新增角色，但必须经过用户批准并更新 Blueprint 或 Run Draft。
- 任务数量、最大动态任务数、replan cycle 有硬限制。
- Planner 生成的任务必须结构化；禁止依赖纯自然语言文本解析执行。
- 任务 graph 必须通过 DAG validation。
- 任务路径 claims 与并发写入限制仍由现有内核负责；Preflight 提前发现潜在冲突。

### 7.5 Review Gate 的第一版实现建议
现有内核已有依赖和结构化 TaskOutcome，但 workflow gate 需要新增 gate projection/service。第一版优先使用普通任务依赖与 Lead decision task 实现有限 Gate，不先开发通用表达式执行器。
- Review task 输出结构化 verdict：`approved` / `changes_requested` / `blocked`。
- `changes_requested` 触发有限的修复任务（仅一次，配置默认 1 次）。
- 修复任务依赖 Review findings；复审依赖修复结果。
- 达到 retry/fix cycle 上限后终止为 partial/failed，并在 summary 明确说明。
- Gate condition 使用固定 enum/contract，禁止执行任意用户 DSL/代码。

---
## 8. Team Composer（AI 自动创建团队）

### 8.1 目标
允许用户用自然语言描述工作目标，AI 建议 Blueprint（含可选内嵌 Workflow）、角色、Policy 与 Preference；用户确认后保存。

### 8.2 MVP 流程
```text
User describes desired team
       ↓
LLM proposes Blueprint draft (strict schema)
       ↓
Server validates schema, Profile refs, budgets, tools and policies
       ↓
UI displays proposed members / workflow / settings
       ↓
User edits or confirms
       ↓
Save Blueprint Draft → Publish
```

Composer 不得直接执行 Team Run。创建和执行必须分离，并由用户确认启动。

### 8.3 Composer 输入与输出
输入：目标、领域、任务类型、技术栈、希望具备的角色、质量要求、成本/并发限制。
输出：Blueprint Draft JSON、角色建议、内嵌 Workflow、默认 Policy、Preferences、风险/缺口说明。

### 8.4 Composer Guardrails
- 只允许选择已有/用户授权的 Profiles、Skills、Tools。
- 生成配置先经过 JSON Schema 与 domain validation。
- 不能自动授予额外工具权限。
- 不能自动执行或更改生产环境。
- 默认提供可解释推荐和用户编辑。
- 对成本/并发/动态成员数量设置上限。

---
## 9. Team Memory（后续阶段）

### 9.1 与其他 Memory 的边界
- User Memory：用户偏好/背景。
- Agent Memory：Agent 自身跨任务经验（若已有系统）。
- Session Memory：当前对话上下文。
- Project Memory：项目级知识和规范。
- Team Memory：该 Team 组织的协作经验、决策、复盘、规则补充。

### 9.2 Team Memory 内容建议
- Team-approved conventions
- Architecture decision records
- Repeated lessons learned
- Successful/failed workflow notes
- Review checklist refinements

### 9.3 Memory 写入与使用策略
- Run 完成后由总结/评估流程提出候选 memory，不自动将所有内容写入长期记忆。
- 需要去重、置信度、来源 Run、适用范围、更新时间与可撤销机制。
- Memory 只通过显式 Context Retrieval 注入，不默认全量加载。
- 不保存 secrets、个人敏感信息或未经确认的事实。
- 先实现 Profile/Policy/内嵌 Workflow 与 Context Retrieval，再做 Memory；避免成为无人消费的存储。

---
## 10. 数据库设计与迁移

> 数据表名为建议；需根据现有 migration、命名规范和 SQLite Store 约束进行调整。第一阶段应避免大规模重构现有 `team_definitions` / `team_runs`。

### 10.1 新增/扩展表

#### `team_profiles`
- `id` TEXT PK
- `profile_key` TEXT UNIQUE
- `owner_id` / `workspace_id` (scope)
- `name` TEXT
- `description` TEXT
- `status` TEXT (`draft`, `published`, `archived`)
- `latest_version` INTEGER
- `created_at`, `updated_at`

#### `team_profile_versions`
- `id` TEXT PK
- `profile_id` TEXT FK
- `version` INTEGER
- `schema_version` INTEGER
- `config_json` TEXT
- `content_hash` TEXT
- `created_by`, `created_at`
- UNIQUE(profile_id, version)

> 独立 `team_workflows` / `team_workflow_versions` 不在当前实现中：workflow 配置直接保存在 `team_definition_versions.config_json` 的 `workflow` 字段，随 Blueprint revision 冻结；migration 46 已删除旧 registry 表与 `resolved_workflow_json`。

#### `team_blueprint_versions`（现实现复用 `team_definition_versions`）
如果当前 `team_definitions` 已承担 Blueprint 的实体和版本管理，优先扩展现有结构；如其缺少 immutable revision，则增加版本表：
- `id` TEXT PK
- `definition_id` TEXT FK
- `version` INTEGER
- `schema_version` INTEGER
- `config_json` TEXT（现实现列名）
- `content_hash` TEXT
- `created_at`
- UNIQUE(definition_id, version)

#### `team_run_snapshots`
- `run_id` TEXT PK/FK
- `blueprint_version_id` TEXT
- `blueprint_snapshot_json` TEXT
- `workflow_snapshot_json` TEXT（Blueprint 内嵌 workflow 配置快照）
- `policy_snapshot_json` TEXT
- `preferences_snapshot_json` TEXT
- `prompt_manifest_json` TEXT
- `snapshot_hash` TEXT
- `created_at`

可选 `team_run_member_snapshots`：
- `id` TEXT PK
- `run_id` TEXT
- `member_key` TEXT
- `profile_version_id` TEXT nullable（内置/导入 Profile 可无数据库 FK）
- `profile_snapshot_json` TEXT
- `effective_preferences_json` TEXT
- `prompt_manifest_json` TEXT
- `session_id` TEXT nullable（运行时绑定，不在 Profile）
- UNIQUE(run_id, member_key)

### 10.2 数据存储原则
- 版本化配置以 canonical JSON 存储，避免过度规范化导致迁移成本。
- 关键查询维度（owner/workspace/status/key/version）用列保存；配置内容用 JSON。
- 所有 JSON 保存前 canonicalize 并校验 schema；hash 用 canonical representation 计算。
- Profile/Blueprint revisions 不覆盖；workflow 随 Blueprint revision 冻结，发布版本不可变。
- Run Snapshot 是审计真相，保留足够配置和 Prompt Manifest 以重现“为什么这样执行”。
- SQLite 迁移遵循现有 Team store migration pattern；保持旧 Definition 兼容。

### 10.3 迁移策略
1. 新增 schema migrations，不修改/删除 legacy Team tables。
2. 为既有 Team Definition 增加 `schema_version` / `blueprint_version` 兼容字段或生成初始版本。
3. 老 Definition 无 Profile/内嵌 workflow 时转换为 Legacy Blueprint：通用 Profile + 自由 task graph，确保旧运行路径可用。
4. 新旧 API 在一个过渡期并存；现有 `team_spawn` 可继续使用 legacy payload，但 UI 推荐新 Blueprint/Run 流程。
5. Run start 统一生成 snapshot；legacy Team Run 同样生成 minimal snapshot，保证可审计。
6. 做数据迁移 dry-run、备份、回滚测试；旧 Run 不重写。

---
## 11. API 设计

> 路由应沿用现有 `/api/runtime` auth、workspace scope、version/CAS、error envelope 和 idempotency 约定。以下是建议接口，实施时核对当前 API naming。

### 11.1 Profiles

> 历史目标设计：Profile registry 与 `/team-profiles` 已删除（migration 47）；角色统一为 Team Template 内嵌 `RoleSpec`。

| Method | Route | 作用 |
|---|---|---|
| GET | `/api/runtime/team-profiles` | Profile 列表/过滤 |
| POST | `/api/runtime/team-profiles` | 创建 Draft Profile |
| GET | `/api/runtime/team-profiles/{id}` | Profile 详情及版本列表 |
| PUT | `/api/runtime/team-profiles/{id}` | 更新 Draft metadata/config，带 expected_version |
| POST | `/api/runtime/team-profiles/{id}/publish` | 发布 revision |
| POST | `/api/runtime/team-profiles/{id}/archive` | 归档 |
| POST | `/api/runtime/team-profiles/{id}/clone` | 克隆 Profile |
| GET | `/api/runtime/team-profiles/{id}/versions/{version}` | 获取版本详情 |

### 11.2 Workflows（内嵌配置）

独立 Workflow 路由与 registry 已删除，不再提供 `/api/runtime/team-workflows`。`workflow` 配置通过 Team Template 的 `POST/PATCH /api/runtime/team-templates` 保存，并由 `POST /api/runtime/team-templates/{id}/validate` 与 `publish` 校验/冻结。

### 11.3 Team Templates（历史目标接口表；当前实际端点见 §1.2）

| Method | Route | 作用 |
|---|---|---|
| GET/POST | `/api/runtime/team-templates` | Team Template 列表/创建 |
| GET/PATCH/DELETE | `/api/runtime/team-templates/{id}` | 模板读/更新/archive |
| POST | `/api/runtime/team-templates/{id}/publish` | 发布不可变 `TeamTemplateVersion` |
| POST | `/api/runtime/team-templates/{id}/compose` | AI 生成模板 Draft proposal（不保存/发布/启动） |
| POST | `/api/runtime/team-templates/{id}/validate` | Team Template schema / 内嵌 RoleSpec / Workflow 校验 |
| GET | `/api/runtime/team-templates/{id}/versions/{version}` | 读取不可变模板版本 |

### 11.4 Run planning / Prompt Preview / Preflight

| Method | Route | 作用 |
|---|---|---|
| POST | `/api/runtime/team-runs` | 创建 Run Draft（保存 snapshot candidate） |
| GET | `/api/runtime/team-runs/{id}` | Run 详情 |
| POST | `/api/runtime/team-runs/{id}/plan` | 生成或更新 Task Plan（draft state only） |
| PUT | `/api/runtime/team-runs/{id}/plan` | 用户编辑计划，CAS 更新 |
| POST | `/api/runtime/team-runs/{id}/prompt-preview` | 预览成员/task prompt composition |
| GET | `/api/runtime/team-runs/{id}/preflight` | 验证 Profile、Blueprint 内嵌 workflow、Plan、Session、Store、Route、权限 |
| POST | `/api/runtime/team-runs/{id}/start` | 确认启动，冻结 snapshot 并投影至现有执行层 |
| GET | `/api/runtime/team-runs/{id}/budget` | 读取冻结的 token/tool/wall 上限、用量、剩余与 exhausted 原因（只读） |

### 11.5 API 行为约定
- 所有资源必须验证 owner/workspace scope。
- Draft 更新支持 `expected_version` / CAS。
- Create/Compose/Start 支持 idempotency key（按现有约定）。
- Publish/Archive 使用明确动作 endpoint，不用隐式状态修改。
- Compose 返回 proposal，不直接持久化/执行，除非用户明确保存。
- Prompt preview 只返回授权用户可见内容。
- Preflight 是服务端权威；UI 不自行判断可启动。
- 版本冲突返回结构化错误，包括当前 version 与可采取操作。
- 限制请求大小、成员数、任务数、Prompt 字符量和 AI composer 生成次数。

---
## 12. Team Run 生命周期与 Snapshot

### 12.1 Run 状态建议
保留当前 Team Run 生命周期，逐步增加 planning/review phases 的可观测 projection；不要把 Workflow Phase 与 Team Run 状态混成一个枚举。

```text
Team Run lifecycle:
Draft → Preflight → Starting → Running → Terminal

Workflow phases (within run snapshot/plan):
Planning → Implementation → Verification → Review → Delivery
```

### 12.2 Run Snapshot 内容
Start 时冻结：
- Blueprint revision 和 canonical JSON
- Profile revision + full resolved profile JSON for each member
- Blueprint 内嵌 Workflow 配置快照
- Policy / Preferences
- Role slot mapping
- Task plan 与依赖图
- Tool/Skill access resolution manifest
- Model route resolution manifest
- Prompt Composer version 与 per-member/task manifest
- Context policy
- Budget / concurrency limits
- User goal 与 acceptance criteria
- Snapshot hash / created timestamp

### 12.3 Snapshot 生成顺序
```text
Create Draft
  → Compose Blueprint (optional AI assistance)
  → Validate Blueprint
  → Plan tasks (optional AI planner)
  → User review/edit plan
  → Validate task graph
  → Prompt preview (optional)
  → Preflight
  → Snapshot freeze (transactional/idempotent)
  → Start operation
  → Projection into legacy Team executor
```

Preflight 与 Snapshot Freeze 之间必须防止配置 revision 变化：使用 resolved version IDs 和 CAS；Snapshot freeze 成功后，Start 仅引用 Snapshot ID。

---
## 13. UI / UX 详细设计

### 13.1 信息架构

```text
Teams
├── Library
│   ├── My Teams
│   ├── Templates
│   └── Archived
├── Profiles
│   ├── Built-in Roles
│   ├── My Profiles
│   └── Profile Editor
├── Team Studio
│   ├── Overview
│   ├── Members
│   ├── Embedded Workflow
│   ├── Policies
│   ├── Preferences
│   ├── Tools & Skills
│   └── Prompt Preview
└── Runs
    ├── Plan / Graph
    ├── Members / Sessions
    ├── Tasks / Attempts
    ├── Events / Mailbox
    ├── Review / Gates (future capability-aware UI)
    └── Results / Artifacts
```

### 13.2 Team Library
- Team cards：名称、目的、成员角色、内嵌 Workflow、最近 Run、状态。
- Create Team：Blank、Template、AI Compose。
- Duplicate/Archive/Import/Export。
- Filter by use case, role, owner/workspace。

### 13.3 Team Studio 编辑器

- **Overview**：名称、描述、目标模板、版本、发布状态、默认限制。
- **Members**：Role Slot card、Profile selector、职责、容量、模型偏好、工具/Skill policy。
- **Workflow（内嵌）**：在 Blueprint 内编辑阶段列表、任务模板、依赖与 Gate 配置，随 Blueprint 发布冻结；无独立流程库/编辑器。
- **Policies**：Review、测试、Evidence、Conflict、Failure、Delivery。
- **Preferences**：Concurrency、Planning depth、Communication、Model、Reasoning、Budget、Output。
- **Prompt**：Team Prompt、Profile Prompt、Task Template、Prompt Preview。
**Validation**：即时 schema/domain validation、缺角色、引用失效、依赖循环、权限冲突、预算过高。

### 13.4 Run Workspace
- Header：Team name、Run status、snapshot version、goal、elapsed、budget status。
- Plan：Task Graph、依赖、assignee、phase、deliverable、acceptance condition。
- Members：Profile snapshot、session state、current task、route summary、last activity。
- Timeline：Task lifecycle events、phase transitions、messages、replan events。
- Review：Review findings、verdict、fix cycles（gate 能力未实现时显示只读/unsupported，不展示假按钮）。
- Results：Summary、completed/failed/blocked tasks、files/artifacts、tests、risks、unverified items。

### 13.5 Subagent 与 Team UX 分流
- Subagent Spawn：强调“委派单个任务”，输入 goal、context、completion expectation；快速完成。
- Team Run：强调“选择组织 → 定义目标 → Plan → Review → Start”，配置与运行分开。
- Team 使用模板和 Profiles；Subagent 默认使用一次性 prompt，不显示完整 Team Studio。
- 当任务明显需要多阶段依赖/质量 Gate 时，可向用户建议升级为 Team；不得静默迁移已有 child session。
- Team Run 不要求用户每次从零选择成员，Blueprint 应提供保存、复制和模板。

---
## 14. Team / Subagent 决策规则

### 14.1 使用 Subagent
适合：
- 单一边界清楚任务
- 一次性调研/分析/审查
- Parent 能自然串行管理
- 不需要共享任务状态/依赖
- 需要低配置、快速委派

### 14.2 使用 Team
适合：
- 多阶段任务
- 任务依赖关系明显
- 需要不同专业角色
- 需要独立 QA/Review
- 需要可观察进度、协作消息、统一任务账本
- 组织配置要重复使用
- 需要 workflow / gate / bounded rework

### 14.3 建议 UI 提示（非强制）
```text
Task appears single-scope → Recommend Subagent
Task has multiple independent investigations → Recommend Subagent Batch
Task requires role-specialized stages / dependencies / QA → Recommend Team
```
提示应基于任务分析结果和成本预估；用户始终可以选择。

---
## 15. 安全、权限与治理

- Profile/Blueprint（含内嵌 Workflow）均按 owner/workspace scope 授权。
- Team Tool Policy 只能减少可用权限，不可扩大 Runtime/Session 权限。
- Tool allowlist 需与当前 session runtime tool registry 合并，并执行安全校验。
- Skill 只能引用当前用户/Workspace 可访问且经过校验的 Skill。
- Prompt text、内嵌 Workflow 配置、Team Memory 都属于 untrusted content；不能作为系统指令覆盖 Runtime policy。
- AI Composer 结果先 validation，不能直接启动。
- Prompt Preview 对敏感 sections 做权限过滤。
- Run Snapshot 记录配置和执行决策，避免审计不可追溯。
- Import/Export 对 JSON schema、大小、恶意 prompt、tool grants、path constraints 做验证。
- 成员数、任务数、动态任务数、重试次数、并发、token/time/tool budgets 必须有服务端 hard limits。
- 用户确认是 Start 的必需条件；AI Compose 不能自动触发外部/生产执行。

---
## 16. 失败处理与可观测性

### 16.1 Preflight 检查
- Blueprint/Profile revisions resolved and published；内嵌 Workflow 配置校验通过
- Member slots valid and unique
- Lead present
- Required roles available
- Role assignments valid
- Task count within limit
- Dependency references exist and DAG has no cycle
- Session availability/liveness
- Durable Team/AgentControl store available
- Tool permissions resolved
- Skill refs valid
- Model route available
- Context/budget constraints valid
- Writer/path conflicts flagged
- 内嵌 Workflow gate contracts valid

### 16.2 诊断事件
建议记录以下新事件或 projection（复用现有 Team events 机制）：
- `team.plan.created`
- `team.plan.updated`
- `team.plan.validated`
- `team.profile.resolved`
- `team.prompt.composed`
- `team.prompt.truncated`
- `team.workflow.phase.started`
- `team.workflow.phase.completed`
- `team.workflow.gate.evaluated`
- `team.workflow.rework.started`
- `team.workflow.rework.exhausted`

事件应结构化、脱敏；避免将完整敏感 Prompt 或凭据写入 event log。

### 16.3 Metrics
- Team Run completion / partial / failed rates
- Task retry rate
- Replan count
- Review defect count / severity
- Gate pass rate
- Time per workflow phase
- Agent idle time
- Task handoff/message volume
- Prompt token estimate / context truncation rate
- Cost per Run (when provider usage data available)
- Blueprint reuse count
- Run success by Blueprint/Profile version

指标第一阶段只记录可靠可获得的数据；不要把模型主观评分作为唯一质量指标。

---
## 17. 实施阶段与任务拆解

### Phase 0 — Domain/API Audit & Contract Freeze
**目标**：确认现有 Team Definition/Run schema、auth、versioning、UI 路由、store migration pattern，形成新实体与旧实体映射。

Tasks:
1. Audit current TeamDefinition/TeamRun JSON and database fields.
2. Confirm owner/workspace scope and CAS/idempotency patterns.
3. Identify current Profile/Agent configuration reuse points, if any.
4. Freeze Profile, Blueprint (embedded Workflow), Policy, Preference schemas v1.
5. Add schema validation and golden fixtures.

Acceptance:
- Schema documentation and examples checked into repo.
- Existing Team Run APIs unchanged or explicitly versioned.
- Backward-compatibility tests pass.

### Phase 1 — Teammate Profile Registry
**目标**：可创建、编辑、发布、复制、归档 Profiles。

Tasks:
1. SQLite migrations for profile and version tables.
2. Store/service layer with workspace authorization.
3. CRUD + publish/clone/archive APIs.
4. Built-in role seed data (Architect, Backend, Frontend, QA, Reviewer, Researcher, DevOps, Security, Writer).
5. Profile editor UI with schema-aware fields and advanced Prompt editor.
6. Version diff and immutable published versions.

Acceptance:
- Create/edit/publish/clone/archive works.
- Profile versions are immutable.
- Cross-workspace access is denied.
- Referenced profiles cannot be hard-deleted.

### Phase 2 — Team Policy & Preferences
**目标**：结构化团队行为规范与偏好，支持继承与验证。

Tasks:
1. Define policy/preference schemas and merge rules.
2. Add to Blueprint draft model and API.
3. Validation of conflicting/unsupported preferences.
4. UI sections for Collaboration, Quality, Failure, Output, Execution, Planning, Model, Budget.
5. Resolve effective settings per member/task.

Acceptance:
- Preference inheritance produces deterministic output.
- Policy cannot be weakened by Task Prompt or unauthorized overrides.
- Unsupported capabilities are surfaced, not silently ignored.

### Phase 3 — Prompt Composer & Preview
**目标**：可解释、可追踪 Prompt composition。

Tasks:
1. Prompt section builder with typed sections.
2. Prompt hash and version manifest.
3. Context budgeting/truncation policy.
4. Preview API for selected Run/member/task.
5. UI Prompt Preview / Explain panel.
6. Tests for policy boundaries, truncation, deterministic section ordering.

Acceptance:
- Same snapshot + same inputs yields deterministic composition manifest.
- Prompt composition source/version/hash is inspectable.
- Secrets/runtime system policy are not exposed.
- Context truncation is transparent.

### Phase 4 — Blueprint Versioning & Team Studio
**目标**：可复用的 Team Organization 定义。

Tasks:
1. Extend existing Team Definitions into versioned Blueprint model (avoid parallel duplicate concept).
2. Member slots reference published Profile revisions.
3. Embedded workflow and policy/preferences saved in Blueprint; no standalone workflow references.
4. Draft/Publish/Archive/Clone endpoints.
5. Team Studio UI: Overview, Members, Policies, Preferences, Prompt.
6. Validation endpoint and UI.
7. Create Blueprint from legacy Team Definition migration.

Acceptance:
- Blueprint revisions immutable after publish.
- Blueprint clones independently.
- Validation errors are field-addressable.
- Legacy Team definitions remain runnable.

### Phase 5 — 内嵌 Workflow 配置与 Plan Compiler
**目标**：Blueprint 能定义协作阶段，并将用户 Goal 编译成可执行 Task Graph。

Tasks:
1. Workflow schema v1 embedded in Blueprint (no standalone registry/versioning).
2. Embedded workflow editing in Blueprint editor (initially phase list + task templates; no arbitrary scripting).
3. Planner prompt and structured plan response schema.
4. Role slot resolution.
5. DAG validation and dependency normalization.
6. Bounded task count / replan / rework cycles.
7. Plan review/edit screen before Start.
8. First templates: Research, Engineering, QA, Architecture.

Acceptance:
- Plan uses only configured member slots.
- DAG cycles and invalid references are rejected.
- Task goal, deliverable, dependency, role, priority are inspectable/editable.
- No Run starts before explicit user confirmation.

### Phase 6 — Run Snapshot / Start Integration
**目标**：将新的 Product Blueprint（含内嵌 Workflow）输出接入当前执行 Kernel。

Tasks:
1. Snapshot freeze transaction.
2. Profile/Policy/Preference resolution and immutable snapshot; embedded workflow frozen with Blueprint revision.
3. Prompt manifest snapshot.
4. Start operation idempotency and version CAS.
5. Project members/tasks into existing legacy Team execution model.
6. Run projection sync and terminal summary.
7. Run workspace displays snapshot and resolved settings.

Acceptance:
- Snapshot remains unchanged if Blueprint/Profile edited later.
- Start retries do not duplicate execution.
- Existing Team orchestrator remains execution authority.
- Preflight errors block start clearly.

### Phase 7 — Review Gate / Bounded Rework
**目标**：实现有限 Review Gate 与返工闭环。

Tasks:
1. Define Review Outcome contract.
2. Implement Gate projection/service.
3. Generate bounded fix tasks from review findings.
4. Re-review dependencies.
5. UI gate state and rework history.
6. Hard stop when max fix cycles reached.

Acceptance:
- Gate cannot pass without required verdict.
- Fix cycle count is bounded.
- Exhaustion produces explicit partial/failed result.
- Reviewer independence is maintained by policy.

### Phase 8 — AI Team Composer
**目标**：自然语言创建 Blueprint draft。

Tasks:
1. Composer prompt/schema.
2. Existing Profile catalog retrieval and embedded workflow schema validation.
3. Proposal generation and schema validation.
4. UI proposal diff/accept/edit.
5. Guardrail checks for tool/skill/model/budget changes.

Acceptance:
- Composer only proposes; never starts Run.
- Unknown role/profile references are rejected or proposed for user creation.
- Permissions are never elevated by generated configuration.

### Phase 9 — Team Memory & Analytics (Later)
- Candidate memory extraction and user/team approval.
- Scoped memory retrieval with source provenance.
- Team performance dashboard.
- Profile/workflow improvement recommendations.
- Export/import and marketplace only after core stability.

---
## 18. 技术实现建议（Go + SQLite + Web UI）

### 18.1 Backend package boundaries
建议沿用 `internal/team` 主领域，但将产品层子模块独立：

```text
backend/internal/team/
  execution/ (or existing kernel files retained as-is)
  profiles/        # profile domain, versioning, validation
  blueprints/     # team definition versioning, composition
  workflows/      # embedded workflow schema and validation
  policy/         # policy and preference merge/validation
  promptcompose/  # prompt section composition and manifest
  planner/        # plan proposal and role resolution
  snapshot/       # immutable Run snapshot builder
```

若当前 package layout 不适合新增子包，可先按文件边界拆分，再根据依赖方向决定是否物理拆包。避免一次性大规模 package migration。

### 18.2 Dependency direction

```text
API / UI adapters
       ↓
Team Product Services (Profile/Blueprint + embedded Workflow/Planner)
       ↓
Domain schemas + validators + snapshot composer
       ↓
Existing Team execution interfaces
       ↓
Team Store / Session Runtime / AgentControl
```

Prompt composer 与 planner 不应直接写 execution store；由 Product service/Run service 将 validated plan 转成执行请求。

### 18.3 Validation
- JSON Schema for structure.
- Domain validators for references, ownership, role slots, dependencies, limits.
- DAG validation (topological sort; cycle error with cycle path).
- Prompt size/token estimate with deterministic truncation.
- Policy conflict resolution via typed merge.
- API-level authorization.

### 18.4 Frontend components

```text
TeamLibraryPage
TeamStudioPage
ProfileRegistryPage
ProfileEditor
BlueprintWorkflowSection
TeamMemberSlotEditor
TeamPolicyEditor
TeamPreferencesEditor
PromptPreviewPanel
PlanReviewGraph
TeamRunWorkspace
ReviewGatePanel
RunResultsPanel
```

建议前端组件复用现有 runtime-teams 组件/路由和 API client，避免另起一套 Team UI。

---
## 19. Testing Strategy

### 19.1 Unit Tests
- Profile schema/field validation
- Profile version publish/clone/archive
- Policy merge and strictness
- Preference merge/override precedence
- Prompt composition order, hashes, truncation
- Workflow schema validation
- Task DAG cycle/reference validation
- Role slot resolution
- Snapshot canonicalization/hash
- Gate verdict and bounded rework

### 19.2 Integration Tests
- Profile CRUD with SQLite
- Blueprint version + member Profile references
- Embedded workflow validation and Blueprint snapshot
- Plan creation → validation → prompt preview
- Preflight → snapshot freeze → start projection
- Start idempotency/replay
- Workspace isolation and authorization
- Legacy Definition conversion
- Runtime unavailable/durable store missing failure behavior

### 19.3 E2E Tests
1. Create Profile → publish.
2. Create Blueprint → add role slots → edit embedded Workflow → set Policy/Preference.
3. Validate Blueprint.
4. Enter task goal → AI Plan proposal.
5. Edit plan and approve.
6. Prompt Preview for teammate.
7. Preflight.
8. Start Team Run.
9. Monitor tasks/events.
10. Verify QA/Review gate (when implemented).
11. Confirm terminal summary and snapshot immutability.
12. Edit Profile/Blueprint after Run; verify previous Run snapshot unaffected.

### 19.4 Regression
- Existing `team_spawn` / `team_wait` / `team_send` / task report tools remain compatible.
- Subagent APIs and lifecycle do not change as a side effect.
- Team/subagent ID boundary tests remain.
- Existing Team kernel lease/fencing/path-claim tests remain.
- API capability tests remain synchronized with actual supported capabilities.

---
## 20. MVP Acceptance Criteria

第一期完成应达到：

- [ ] 用户可创建自定义 Teammate Profile。
- [ ] 系统提供不少于 6 个 built-in Profile。
- [ ] Profile 可 Draft/Edit/Publish/Clone/Archive，Published version 不可变。
- [ ] Team Blueprint 可选择多个 Profile、定义 member slot 与 Lead。
- [ ] Team Policy/Preferences 结构化配置可保存、验证、预览。
- [ ] Prompt Composer 组合 Profile + Team Policy + Task + Context。
- [ ] Prompt Preview 展示来源与有效配置；不泄露安全敏感 prompt。
- [ ] Team Definition/Blueprint 支持版本化或明确 revision snapshot。
- [ ] Run 创建时冻结 Profile/Policy/Preference、内嵌 Workflow 与 Prompt manifest。
- [ ] Preflight 识别缺角色、无效引用、任务 DAG 错误、权限/route/store 不可用。
- [ ] Team Run 使用现有 Orchestrator/Runner，不产生第二套执行内核。
- [ ] Subagent UI/使用方式继续保持快速、轻量、一次性。
- [ ] Team UI 体现组织定义、规划、运行、结果四个阶段。
- [ ] 所有现有 Team 与 Subagent regression tests 通过。

内嵌 Workflow 的 Planning/Gate 与 AI Composer 可在后续 phase 完成，不要求 MVP 一次性全做。

---
## 21. 最终建议与范围控制

### 21.1 必须做
- Profile Registry 与版本
- Team Policy/Preference schema
- Prompt Composition 与 Preview
- Blueprint versioning 与 member slots
- Run snapshot freeze
- Team Studio UX
- 与旧 Team Run/legacy Team 执行内核兼容

### 21.2 建议做
- Blueprint 内嵌 Workflow 配置
- Planning/Plan review
- Role resolution
- DAG validation
- bounded Review/Rework
- AI Team Composer

### 21.3 暂缓
- 自动学习修改 Profile
- 无限制动态角色创建
- 自定义脚本化 Workflow DSL
- Marketplace/社区模板
- Team Memory 自动写入
- 多 Team 联合组织/跨 Team 协调
- 自动升级权限或自动生产执行

### 21.4 产品原则
1. **Team 是可复用组织，不是多 Agent 数量容器。**
2. **Profile 定义角色；Blueprint 定义组织（可内嵌 Workflow 定义协作）；Run Snapshot 定义一次执行。**
3. **Prompt 是可解释的组合产物，不是不可见的黑盒字符串。**
4. **Planning 与 Execution 解耦，执行前可查看、修改、验证 Task Graph。**
5. **安全/运行时权限始终优先于用户偏好、Profile 和 Task Prompt。**
6. **Team 不替代 Subagent；两者面向不同任务成本与复杂度。**
7. **新增产品层应复用当前执行内核，避免重复建设 Scheduler、Session Runner、Task Store。**
8. **优先改善用户创建、理解、配置、复用 Team 的体验，再持续补齐 Run Lifecycle、Artifact 与预算能力。**

---
## 22. 建议开发 Agent 的执行顺序

开发 Agent 应按以下顺序实施，完成一阶段后运行测试并提交阶段报告，不要一次性跨越所有阶段：

1. **Audit**：对现有 TeamDefinition、TeamRun、API、UI、SQLite migration、权限、版本、CAS 和 idempotency 做源码审计，产出旧/新模型映射。
2. **Schema Freeze**：提交 Profile/Blueprint（含内嵌 Workflow）/Policy/Preference schema v1、JSON Schema、样例与 validation tests。
3. **Profile Backend**：Profile tables/store/service/API/seed/version lifecycle。
4. **Profile UI**：Profile library/editor/version history。
5. **Policy & Preferences**：schema、merge rules、validation、API、UI。
6. **Prompt Composer**：composition sections、manifest/hash、budget、preview API/UI。
7. **Blueprint Versioning**：将当前 Team Definitions 兼容升级为 versioned Blueprint；支持 member slots。
8. **Team Studio**：Overview/Members/Policy/Preferences/Prompt/Validation。
9. **内嵌 Workflow**：Blueprint 内嵌 workflow schema、JSON 编辑与 validator（不建独立 registry）。
10. **Planner & Plan Review**：structured planner output、role resolver、DAG validation、plan edit/review。
11. **Run Snapshot & Projection**：freeze、preflight、start idempotency、投影到现有 Team Kernel。
12. **Gate & Bounded Rework**：review contract、fix cycle、re-review、终止条件。
13. **AI Composer**：只生成 Blueprint proposal；用户确认后保存。
14. **Memory/Analytics**：最后实现，建立 retrieval、provenance、consent 与可评估指标。

每阶段需包含：代码、测试、迁移、API 文档、UI 验证、能力矩阵更新。不得把未实现的能力显示为 supported。


## 23. 结论

Team 产品方向建议确定为 **Reusable AI Organization**。现有内核是基础优势，产品改造应集中在组织定义和执行前规划层：

- `Teammate Profile` 让成员拥有稳定专业角色；
- `Team Policy` 让团队拥有可治理的协作与质量规范；
- `Team Preferences` 让执行风格可配置；
- `Prompt Composer` 让 Prompt 可组合、可解释、可审计；
- `Team Blueprint` 让组织可复用；
- `内嵌 Workflow + Planner` 让协作从手动派发走向阶段化、依赖驱动；
- `Run Snapshot` 保证执行可重现；
- `Review Gate` 让团队具有质量闭环；
- `Team Composer` 降低创建专业团队的门槛；
- `Team Memory` 在后续阶段积累组织经验。

**实施第一阶段的范围应控制在 Profile + Policy/Preferences + Prompt Composer + Blueprint Versioning + Run Snapshot 基础。** 以此解决 Team 与 Subagent 体验相似的根因，再逐步建设内嵌 Workflow 的 Planning/Review Gate，避免同时重写执行内核和产品层导致项目膨胀。
