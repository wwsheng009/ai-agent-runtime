# Team Product 功能缺口收敛执行计划（非状态登记）

> 当前唯一的产品状态矩阵是 `docs/architecture/team-architecture.md` §6.2；本文只保留实施切片、验收条件和历史来源映射，不再作为第二份缺口登记册。
> 状态：已批准，Wave 0-6 后端/API/client、Run UI、Workflow editor 和 Blueprint editor 主路径已执行；Composer、Team Memory、浏览器 E2E 及其余 Wave 7-9 项仍待继续
> 基准：2026-11-27/28 源码与测试审计结果，以及当前 dirty worktree
> 目标：按可独立验收的切片修复已确认的未实施/部分实现能力，不把目标设计误报为已交付

## 0. 执行进度（2026-11-27）

- Wave 0：基线执行；现有 `GetTeamRun` 已使用 guarded DB handle。
- Wave 1：已实现 effective settings snapshot、concurrency/writers 投影、retry cap、mailbox broadcast 校验、preview assignee 检查、manifest hash。
- Wave 2：已实现 Run plan GET/POST/PUT、CAS/idempotency、append-only plan edit、Start execution snapshot freeze 和后端/API/client 测试。
- Wave 3：已实现 pause/resume/cancel/retry/replan、durable operations、event cursor、SSE stream、attempt lineage 和后端/API/client 测试。
- Wave 4：已实现 review task 编译、结构化 verdict、`team_run_gates` 状态机、approved/blocked/changes_requested、有界 fix/review rework、`GET /team-runs/{id}/gates`、capability 和前端 gate client/type；后端/API/client 测试通过。
- Run UI：已接入 Plan JSON editor、lifecycle controls、事件时间线/SSE fallback、attempt 链和只读 Gate panel；全部按 capability 门控，并完成组件/集成测试。
- Wave 5：已实现 budget usage 表/状态、agent→session→task usage 传播、Orchestrator dispatch gate、Runner 剩余 token/tool/wall+deadline、terminal budget fallback、`GET /team-runs/{id}/budget` 和 Run UI budget meter；后端/API/UI 测试通过。
- Wave 6：已实现 migration 39、Run 文件 artifact、幂等上传、owner/workspace scoped list/download/delete/prune、standard/ephemeral/permanent retention、TaskOutcome `result_ref` 绑定、动态 capability 和 Run UI artifact panel；后端/API/UI 测试通过。
- Workflow editor / facade 与 Blueprint editor 主路径已接入并完成聚焦验证；尚未实施：AI Composer、Product AI planner、Team Memory 和浏览器 E2E；对应 Wave 7-9 的剩余工作保留。

## 1. 目标与边界

本计划关闭以下已确认缺口：

1. Policy / Preferences 仅保存、未稳定接入执行链。
2. Product Run 的 plan edit / review 闭环缺失（plan edit 已由 Wave 2 + Run UI 关闭；review gate 已由 Wave 4 关闭后端/API/UI 主路径）。
3. Product Run pause / resume / cancel / retry / replan 缺失（Wave 3 + Run UI 已关闭后端/API/UI）。
4. Product Run 独立 event cursor / history / event stream 缺失（Wave 3 + Run UI 已关闭 event cursor/SSE/UI；没有独立 `/history` 聚合端点）。
5. Run / task attempt lineage 缺失（Wave 3 + Run UI 已关闭 API/domain/UI）。
6. Review Gate / verdict / bounded rework 已完成后端/API/UI 主路径；浏览器 E2E 与独立 reviewer 身份认证仍未完成。
7. 预算字段、usage 落账、调度门和 Runner hard-stop 已由 Wave 5 关闭；Composer budget 仍只约束 section composition。
8. Artifact retention / download / task-result artifact 生命周期已由 Wave 6 关闭主路径；worker 专属上传令牌、后台 retention ticker 和浏览器 E2E 仍未完成。
9. AI Team Composer 和 Product AI planner 模式缺失。
10. Team-scoped Memory 缺失。
11. Blueprint / Workflow 前端编辑主路径已接入；仍缺少 AI planner/Composer、Team Memory UX、字段级 Plan graph editor 和浏览器 E2E；Run lifecycle/timeline/gate/attempt/Plan JSON/Artifact UI 已接入。

实施必须遵守：

- 不重写 Orchestrator、Scheduler、TeammateRunner；所有新增能力最终投影到现有 Team/Task/Teammate 执行内核。
- 不破坏现有 `/api/runtime/teams/*` legacy API 与已启动 Team。
- 所有资源继续执行 owner/workspace scope、CAS、idempotency、结构化错误 envelope。
- 已启动 Run 的执行 snapshot 不可被后续配置或 plan edit 追溯修改。
- 工作区已有未提交改动必须保留；每个切片开始前重新读取相关 diff，不做 reset/checkout/覆盖。
- 能力 map 只有在该运行时实际实现并测试通过后才从 `unsupported` 改为 `supported`。

## 2. 交付策略

按 P0 → P3 分波交付，每一波必须能独立编译、测试和回滚。后续波不得依赖未测试的半成品。

| 优先级 | 波次 | 交付能力 |
|---|---|---|
| P0 | Wave 0 | 基线保护、已知 SQLite race 修复、契约测试 |
| P0 | Wave 1 | Effective settings 执行链、Prompt 执行/预览一致性 |
| P0 | Wave 2 | Run draft plan 编辑、Plan-owned contract、Start 时 execution snapshot freeze |
| P1 | Wave 3 | pause/resume/cancel/retry/replan、event/history/SSE、attempt lineage |
| P1 | Wave 4 | Review Gate、结构化 verdict、bounded rework |
| P2 | Wave 5 | Token/tool-call/wall-time budget hard-stop（已执行） |
| P2 | Wave 6 | Team Run artifacts、retention、download（已执行） |
| P3 | Wave 7 | AI Team Composer、Lead planner mode；Blueprint/Workflow/Run UI 主路径已执行 |
| P3 | Wave 8 | Team-scoped Memory、候选审批、prompt retrieval |
| P3 | Wave 9 | 文档状态矩阵、能力契约、回归/E2E 收口 |

## 3. 核心架构决策

### 3.1 Working snapshot 与 Execution snapshot 分离

当前 `team_runs.config_snapshot_json` 在 Draft 创建时冻结，导致无法支持目标要求的 plan review/edit。改造为：

- **Working snapshot**：`config_snapshot_json`，Draft 期间可通过受控 plan edit API 在 CAS 下替换；仍校验 metadata/checksum。
- **Execution snapshot**：新增 `team_run_execution_snapshots`，Start 事务内生成一次 immutable snapshot；Start 后执行、preview、history 均引用它。
- 旧 Run 没有 execution snapshot 时保持兼容，继续使用原 config snapshot，不重写历史。

### 3.2 受控 Draft mutation，不开放任意 snapshot 写入

只允许两条计划编辑路径：

- `POST /team-runs/{id}/plan`：绑定已存在 Plan revision，或从已发布 Blueprint 确定性编译。
- `PUT /team-runs/{id}/plan`：用户编辑完整 `TeamPlanConfig`，服务端验证 role/DAG/task limits。

两者都只能在 `draft` 状态执行，必须带 `expected_version`，并写入 append-only `team_run_plan_edits` 审计表。

### 3.3 Run lifecycle 与 Workflow phase 分离

Run 状态仍以独立列表达：

- `draft` → `active` → `paused` → `canceled|done|failed|partially_completed`
- `phase` 只作为运行阶段 projection：`draft|starting|running|paused|terminal`

Workflow phase 始终留在 Plan/Snapshot 中，不混入 Run status/phase。

### 3.4 Gate 使用普通任务，不引入表达式引擎

按目标方案 §7.5：

- Plan compile 为每个 Gate 注入独立 reviewer task，依赖该 phase 的任务。
- Reviewer 必须是与 phase 执行者不同的 member/role；不满足时 Plan/Preflight fail closed。
- Review task 使用扩展后的结构化 TaskOutcome 提交 `approved|changes_requested|blocked`。
- `changes_requested` 创建有限 fix task；fix 完成后创建下一次 review task；达到 `max_fix_cycles` 后终止为 partial/failed。
- Gate 状态投影到 `team_run_gates`，不改变 Task/Team 的执行权威。

### 3.5 Budget 是运行时 hard gate，不是 prompt 估算

- Token/tool-call budget 来自 effective preferences，写入 execution snapshot。
- 每次 claim/task dispatch 前检查 run 累计用量；不足则拒绝新任务并终态化为 budget failure。
- 单个 task 通过 `RunMeta.BudgetTokens`、`RunMeta.MaxToolCalls` 和 context deadline 执行硬限制。
- Prompt composer 的 truncation 仅用于构造 prompt，不用于宣称预算已硬停止。

## 4. Wave 0：基线与已知缺陷

### 4.1 目标

- 固化当前已验证基线，避免大规模改动掩盖回归。
- 修复审计发现的 `GetTeamRun` 在 `Close` 竞争下直接读取 `s.db` 的 race。

### 4.2 改动

- `backend/internal/team/product_resources_sqlite.go`
  - `GetTeamRun`、`ListTeamRuns` 等路径统一通过 guarded handle/锁内拷贝句柄，避免 `Close` 后 nil DB race。
- 新增/扩展测试：
  - `backend/internal/team/product_resources_sqlite_test.go`：并发 `GetTeamRun` / `Close` 压力测试。
  - `backend/internal/team/sqlite_store_test.go`：现有 migration 最新版本断言保持同步。

### 4.3 验证

```text
cd backend
go test ./internal/team -run 'TestSQLiteTeamRun|TestTeamRun' -count=1
go test ./internal/team -count=1
```

### 4.4 退出条件

- race 回归测试在 `-race` 下不 panic。
- 不改任何既有 snapshot/API 行为。

## 5. Wave 1：Effective Settings 与 Prompt 执行一致性

### 5.1 Effective settings

在 `backend/internal/team/` 新增 `team_effective_settings.go`：

- 从 Definition/Blueprint、resolved Profiles、Run config、Task override 计算：
  - Team-wide `TeamEffectiveSettings`
  - 每个 member 的有效 settings
- 各层来源：
  - Team/Blueprint `policy`、`preferences`
  - resolved Profile `review_policy`、`model_preference`、`output_contract`、`context_policy`
  - Run config `preferences`
  - Task-level override（仅执行层允许字段）
- 计算必须保留显式/默认来源，供 Preflight 解释哪些字段被真正执行。

写入 Run snapshot 的新可选字段：

```text
effective_policy_json
effective_preferences_json
effective_settings_hash
member_effective_settings_json
```

为兼容旧 Run，`TeamRunSnapshotSchemaVersion` 升级到 2，但读取器接受 v1/v2；旧 Run 不重写。

### 5.2 可执行字段矩阵

第一版只把有真实执行语义的字段接入执行链：

| 字段 | 执行位置 | 语义 |
|---|---|---|
| `execution.max_concurrency` | Team projection `MaxTeammates` | 与显式 Team limit 取更严格值 |
| `execution.max_writers` | Team projection `MaxWriters` | 与显式 limit 取更严格值 |
| `failure_handling.max_retries` | task retry / replan 入口 | 超限拒绝 retry/replan |
| `collaboration.mailbox_broadcast_allowed` | mailbox send/broadcast | 拒绝不允许的 broadcast |
| `model.provider/model/reasoning_effort` | Task route 默认值 | 仅在无显式 task route 时使用 |
| `budget.*` | Wave 5 budget gate | 快照保存，Wave 5 启用 hard-stop |
| `quality.*` | Gate selection / prompt guidance | Gate 可用时转为 review requirement |
| `output.*`、`delivery.*` | summary/prompt composer | 作为可审计 prompt guidance，不伪造硬执行 |

不可执行或未启用的字段必须在 Preflight/capability 中明确标为 `guidance_only` 或 `unsupported`，不能静默视为生效。

### 5.3 Prompt 一致性

- `PreviewTeamRunPrompt` 校验 `member_id` 与 task 的 frozen `assignee` 一致；不匹配返回 `TEAM_RUN_PROMPT_PREVIEW_INVALID`。
- `team_prompt_composer.go` 增加 aggregate `manifest_hash`（composer version + section key/source/hash + effective prompt hash）。
- Execution 路径与 Preview 共用同一 `composeTeamRunPromptFromSnapshot` 输入。
- `teammate_runner` 追加的 mailbox digest、task context、runtime wrapper 继续不入 composer manifest，但必须在 manifest/预览响应中保留明确的 `runtime_appendix` 说明，不冒充完整模型输入。
- 新增 `team_run_prompt_manifests` 派生表：
  - `run_id`、`snapshot_id`、`member_key`、`task_id`、`manifest_json`、`manifest_hash`、`created_at`
  - 首次 preview/execution composition 时幂等写入；不写完整敏感 prompt，只保存可重建 manifest 和 hash。

### 5.4 API / 前端

- Prompt preview 响应增加 `manifest_hash`、`snapshot_checksum`、`execution_snapshot_id`（存在时）。
- Frontend `runtime-team-prompt-preview.tsx` 展示 manifest hash、runtime appendix 边界。
- 不改变现有 preview read-only 语义。

### 5.5 测试

- `team_policy_preferences_test.go`：每条可执行字段的 merge/provenance。
- `product_resources_sqlite_test.go`：snapshot v1/v2 兼容、effective settings immutable。
- `team_run_prompt_preview_test.go`：assignee mismatch、manifest hash 稳定性。
- `team_run_plan_test.go`：preview/execution 使用同一 frozen task/profile。
- `team_product_handlers_test.go`：错误映射和 preview 响应。
- Runtime API integration：max_concurrency/max_writers 实际限制 claim。

### 5.6 退出条件

- 至少 concurrency、writers、retry cap、broadcast、model default 五项有真实执行测试。
- Prompt Preview 与 Plan-derived execution 对同一 snapshot 的 section/hash 一致。
- 不再把 composition budget 当成 runtime hard-stop。
## 6. Wave 2：Run Plan 编辑与 Start Snapshot Freeze

### 6.1 数据模型

新增 migration（编号从当前 latest 34 顺延）：

```text
team_run_plan_edits
- id TEXT PK
- run_id TEXT NOT NULL FK team_runs(id) ON DELETE RESTRICT
- revision INTEGER NOT NULL
- source TEXT NOT NULL (bound_revision|compiled|manual)
- plan_id TEXT
- plan_revision INTEGER
- plan_content_hash TEXT
- plan_config_json TEXT NOT NULL
- content_hash TEXT NOT NULL
- created_by TEXT NOT NULL
- created_at TEXT NOT NULL
- UNIQUE(run_id, revision)
- UPDATE/DELETE immutable triggers

team_run_execution_snapshots
- run_id TEXT PK FK team_runs(id) ON DELETE RESTRICT
- snapshot_id TEXT NOT NULL UNIQUE
- schema_version INTEGER NOT NULL
- snapshot_json TEXT NOT NULL CHECK(json_valid(snapshot_json))
- checksum TEXT NOT NULL
- frozen_by TEXT NOT NULL
- frozen_at TEXT NOT NULL
- UPDATE/DELETE immutable triggers
```

`team_runs` additive columns：

- `plan_edit_revision INTEGER NOT NULL DEFAULT 0`
- `execution_snapshot_id TEXT NOT NULL DEFAULT ''`
- `execution_snapshot_checksum TEXT NOT NULL DEFAULT ''`

旧 Run 缺省为空，读取逻辑回退到 working snapshot。

### 6.2 Store / domain

新增 `TeamRunPlanEditor` optional interface：

```text
GetTeamRunPlan(ctx, owner, workspace, runID)
BindTeamRunPlan(ctx, request)
UpdateTeamRunPlan(ctx, request)
```

- `BindTeamRunPlan`：
  - 只允许 draft。
  - 支持 `plan_id + plan_revision` 或 `blueprint_id + blueprint_version + goal` 编译。
  - 校验 owner/workspace、published Blueprint、Plan role assignment、snapshot member keys。
  - 生成 append-only `team_run_plan_edits`。
  - 替换 working snapshot 的 Plan/Config 字段，计算新 checksum，Run version +1。
- `UpdateTeamRunPlan`：
  - 接受完整 `TeamPlanConfig`。
  - `ValidateTeamPlanJSON` 严格校验。
  - 校验 assignee/member key、DAG、任务/task/replan limits、read/write path claims 预检。
  - 不允许修改 frozen Blueprint/Profile/Workflow references；只允许 Plan task graph 字段。
- `StartTeamRun`：
  - 在现有 immediate transaction 内验证 working snapshot。
  - 创建 `team_run_execution_snapshots`（幂等，重复 Start 返回同一 snapshot）。
  - 投影使用 execution snapshot；随后 working snapshot 不再可编辑。
  - 重复 Start 先检查 start idempotency，再返回原 snapshot/operation。

### 6.3 API

```text
GET  /api/runtime/team-runs/{id}/plan
POST /api/runtime/team-runs/{id}/plan       (Idempotency-Key, expected_version)
PUT  /api/runtime/team-runs/{id}/plan       (expected_version)
```

POST body：

```json
{
  "expected_version": 3,
  "source": "bound_revision|compiled",
  "plan_id": "...",
  "plan_revision": 2,
  "blueprint_id": "...",
  "blueprint_version": 1,
  "goal": "..."
}
```

PUT body：

```json
{
  "expected_version": 3,
  "plan": {
    "schema_version": 1,
    "goal": "...",
    "tasks": [],
    "role_assignments": [],
    "gates": [],
    "limits": {}
  }
}
```

API 规则：

- 仅 draft；非 draft 返回 `409 TEAM_RUN_NOT_EDITABLE`。
- CAS 冲突返回 `409 TEAM_RUN_VERSION_CONFLICT`，包含当前 version。
- POST 重放返回同一 plan edit revision，不追加重复 revision。
- GET 返回 working plan、plan edit revision、source、hash、execution snapshot 状态。
- Start 响应增加 `execution_snapshot_id` / `execution_snapshot_checksum`。

### 6.4 Preflight / Preview

- Draft preflight 使用 working snapshot。
- Started preflight 使用 execution snapshot。
- Prompt preview、plan graph、history 都通过同一 helper 选择 snapshot；不会读取 mutable Plan/Profile/Workflow registry。
- Preflight 增加 blocker：
  - role/member mismatch；
  - dynamic task/fix/replan limits exceeded；
  - gate reviewer unavailable（Wave 4）。

### 6.5 前端

- `team-product.ts` / types 增加 binding/edit API 与 Snapshot 类型。
- `runtime-team-runs-view.tsx` 增加：
  - Plan/Graph 只读展示；
  - Draft plan edit 按钮与表单/CAS 错误；
  - Start 前 snapshot freeze 状态展示。
- `team-plans-panel` 保持 registry inspection；不把手动编辑写回 Plan registry。
- 新增 `team-run-plan-editor.tsx` / `team-run-plan-graph.tsx` 及测试。

### 6.6 测试

- Store：bind/compile/manual edit revision、CAS、idempotency、reopen、snapshot checksum、start freeze、start replay。
- Runtime API：owner/workspace 隔离、draft-only、错误码、start 后不可编辑。
- Plan-owned 字段不能被 runtime config 覆盖（强化已有测试）。
- Frontend：edit payload、CAS 冲突、只读 graph、Start snapshot 展示。
- 旧 Run v1 snapshot 读取/Preflight/Preview 不回归。

### 6.7 退出条件

- 目标 API `POST/PUT /team-runs/{id}/plan` 真实可用。
- Start 后才生成 execution snapshot，Start 后任何配置变更不能改变执行。
- 生产能力 map 增加 `run_plan_read`、`run_plan_edit`、`snapshot_freeze`。

## 7. Wave 3：Run Lifecycle、History 与 Attempt Lineage

### 7.1 数据模型

新增 `team_run_operations`：

```text
id TEXT PK
run_id TEXT NOT NULL
owner_id/workspace_id TEXT NOT NULL
kind TEXT NOT NULL (pause|resume|cancel|retry|replan)
idempotency_key_hash TEXT NOT NULL
request_digest TEXT NOT NULL
status TEXT NOT NULL
event_seq INTEGER NOT NULL DEFAULT 0
request_id TEXT
created_at/completed_at TEXT
UNIQUE(run_id, kind, idempotency_key_hash)
```

`team_runs` 增加：

- `retry_of_run_id TEXT NOT NULL DEFAULT ''`
- `attempt_number INTEGER NOT NULL DEFAULT 1`
- `last_operation_id TEXT NOT NULL DEFAULT ''`

新增 attempt 索引。

### 7.2 Store 操作

新增 `TeamRunController` optional interface：

- `PauseTeamRun`：只允许 active/running；legacy Team status → paused；Run status/phase → paused；不取消 running task，仅停止调度新任务。
- `ResumeTeamRun`：只允许 paused；legacy Team status → active；Run status/phase → active/running；handler `SyncLoops` 恢复。
- `CancelTeamRun`：只允许 active/paused；停止 lifecycle loop；取消 non-terminal tasks；idle teammates；legacy Team → canceled；Run → canceled/terminal；记录 operation/event。
- `RetryTeamRun`：只允许 terminal failed/partially_completed/canceled；创建新 Run Draft，复用原不可变输入，设置 `retry_of_run_id`、`attempt_number+1`；不自动 Start。
- `ReplanTeamRun`：paused/terminal → 新 Run Draft；绑定新的 Plan revision/manual plan edit；设置 lineage；绝不修改旧 Run 的 execution snapshot。

复用现有 cancel 工具：

- `cancelActiveTeamTasksForSuspend`
- `idleTeamMatesForSuspend`
- `handlerTeamLifecycleService.StopLoop/SyncLoops`

避免新写一套 task cancellation。

### 7.3 Event / History / SSE

新增可选 `TeamRunEventReader`：

- `GET /api/runtime/team-runs/{id}/events?after_seq=&limit=&event_type=`：按 `legacy_team_id` 读取 `team_events`，映射为 product envelope。
- `GET /api/runtime/team-runs/{id}/history`：返回 bounded run history（run 状态序列、task outcome、gate/artifact 引用、attempts），不返回未授权 prompt。
- `GET /api/runtime/team-runs/{id}/events/stream`：SSE：
  - 校验 owner/workspace；
  - 支持 `Last-Event-ID` / `after_seq` replay；
  - 订阅 `TeamEventBus`，过滤 legacy team ID；
  - heartbeat/超时/断开清理；
  - 只发送脱敏 payload。

事件 envelope：

```json
{
  "seq": 42,
  "run_id": "trun_...",
  "legacy_team_id": "teamrun_...",
  "type": "task.completed",
  "payload": {},
  "timestamp": "..."
}
```

### 7.4 Attempt lineage API

- `GET /api/runtime/team-runs/{id}/attempts`：
  - Run attempt chain（retry/replan parent/child）；
  - 返回 status、phase、plan edit revision、execution snapshot hash、start/terminal time。
- `GET /api/runtime/team-runs/{id}/tasks/{task_id}/attempts`：
  - 从 `team_events` 重建 task attempt 摘要（claim/dispatch/outcome/reject），不回写事件。
- `Task.Attempt` 保持当前 attempt；事件提供历史。

### 7.5 API / 前端

```text
POST /team-runs/{id}/pause
POST /team-runs/{id}/resume
POST /team-runs/{id}/cancel
POST /team-runs/{id}/retry
POST /team-runs/{id}/replan
GET  /team-runs/{id}/events
GET  /team-runs/{id}/events/stream
GET  /team-runs/{id}/history
GET  /team-runs/{id}/attempts
```

实际实现未注册独立 `GET /history` 聚合端点；`run_history` capability 由
event cursor + attempt 读取提供，见 8.8。

前端：

- `team-run-controls.tsx`：按 capability 展示按钮；CAS、idempotency、operation 状态。
- `runtime-team-run-timeline.tsx`：使用 event cursor/SSE；断线或能力缺失时回退轮询并按游标恢复。
- retry/replan 返回新 draft 并跳转/选中。
- capability map 更新：`run_pause`、`run_resume`、`run_cancel`、`run_retry`、`run_replan`、`run_event_cursor`、`run_history`、`event_stream`、`attempt_lineage`。

### 7.6 测试

- Store：状态合法/非法、CAS、idempotency replay、reopen、cancel 清理、pause 不取消 running、resume 触发调度。
- Handler：scope、错误码、loop Sync/Stop 调用、SSE replay/断线/取消。
- Retry/replan：不修改旧 snapshot、lineage 链、attempt number。
- Frontend：controls、capability gating、timeline/SSE fallback、retry 跳转。

### 7.7 退出条件

- 所有 lifecycle mutation 有 durable operation + event。
- `run_event_cursor/event_stream/attempt_lineage` 从 `unsupported` 变为真实支持；
  `run_history` 仅作为事件游标/attempt 兼容语义，不表示独立 `/history` endpoint。
- 文档明确：pause 停止新 claim；cancel 取消非终态任务。
## 8. Wave 4：Review Gate 与 Bounded Rework

> 实施状态（2026-11-27）：后端/API/client 主路径已执行。
> - Plan compile 为每个 gate 生成独立 `review_gate` task，校验 reviewer role/assignee 独立性，并把 role 映射到实际 member key。
> - `TaskOutcomeContract` 支持 `review_verdict`、`review_findings`、`review_evidence`；普通任务不能携带 review 字段。
> - migration 37 新增 `team_run_gates`；Start 从 execution snapshot 幂等创建 gate，review task ready 时进入 `waiting_review`。
> - `approved` / `blocked` / `changes_requested` 驱动 gate 状态；`changes_requested` 生成 bounded fix + re-review task，超过 `max_fix_cycles` 或动态任务上限后 gate 终止为 `failed`。
> - Review task 在提交 verdict 前运行失败时，通过 `TeamReviewGateFailureApplier` 将 gate 终止为 `failed`，不会永久停在 `waiting_review`。
> - fix task 失败导致 re-review 被依赖失败收敛时，也会关闭对应 gate，避免 gate 保持 `fix_required` 但已无活跃任务。
> - 终态裁决在存在 failed gate 时不会把全部 task done 误报为 `done`，而是按是否存在成功任务输出 `partially_completed` / `failed`。
> - 新增 `GET /api/runtime/team-runs/{id}/gates`、前端类型/client，并动态声明 `gate_read`、`gate_runtime`、`review_gate`、`bounded_fix_cycle` capability。
> - 验证：`go test ./internal/team -count=1`、`go test ./internal/api/runtimeapi -count=1`、`go vet ./internal/team ./internal/api/runtimeapi`、前端 gate client Vitest 与 `npm run build`。
> - 后续 Run UI 已补只读 Gate panel 与通用事件时间线；仍缺浏览器 E2E。全量 `runtimeapi` 首次运行出现一次既有 `TestRecoverAgentChildCompletionsReplaysAndRebinds` 抖动，单测重跑通过，随后全量重跑通过；仍不应把一次通过解释为不存在 flaky test。

### 8.1 Schema 扩展

`TeamWorkflowGate` 增加可选：

```json
{
  "reviewer_role": "reviewer"
}
```

`TeamPlanGate` 增加：

```json
{
  "reviewer_role": "reviewer",
  "review_task_id": "review.implementation-review"
}
```

`TeamPlanTask` 增加可选：

```json
{
  "kind": "task|review_gate",
  "gate_key": "review-gate"
}
```

保持 schema_version 1，字段向后兼容。旧 Workflow 没有显式 `reviewer_role` 时，Plan compile 使用确定性 fallback：`reviewer` → `qa` → `lead` → 字典序首个未被该 phase 任务占用的 role。fallback 仍必须满足 reviewer role/assignee 与被审核任务不同；没有独立 role 时 fail closed。手动 Plan 校验则要求显式 `reviewer_role`。

### 8.2 Plan compile

- 对每个 gate：
  - 解析 `reviewer_role` 为 enabled member key；reviewer 不能是 gate 依赖任务的 assignee。
  - 生成 review task：
    - id: `<phase_key>.review-gate`
    - task_key: `review-gate`
    - phase_key: phase_key
    - role/assignee: reviewer
    - goal: 审核 phase 产出，输出结构化 verdict
    - depends_on: 原 phase `TaskIDs`
    - deliverables: `review_verdict`, `review_findings`
    - kind: `review_gate`
    - gate_key
    - required: true
  - gate `TaskIDs` 保留被审核任务，`ReviewTaskID` 指向新 task。
- 检查 task limits、max_dynamic_tasks、reviewer independence；否则 Plan compile fail。

### 8.3 TaskOutcome 扩展

`TaskOutcomeContract` 增加 optional fields：

```json
{
  "review_verdict": "approved|changes_requested|blocked",
  "review_findings": [
    {"severity": "high", "summary": "...", "file": "...", "line": 1}
  ],
  "review_evidence": ["..."]
}
```

规则：

- `TaskType=review_gate` 的任务必须提交合法 verdict；普通任务提交 verdict 被拒绝。
- `changes_requested` 必须至少一条 finding。
- `approved` 不允许 blocker。
- verdict 只对 review task 进入 gate 状态机，不改变普通 TaskOutcome 语义。
- Tool schema/prompt guidance 对 review task 单独生成，避免普通任务伪造审核字段。
- `ApplyTerminalTaskOutcome` 持久化 review fields 后调用 optional `TeamReviewGateApplier`。

### 8.4 Gate state / rework

新增 `team_run_gates`：

```text
id TEXT PK
run_id TEXT NOT NULL
gate_key TEXT NOT NULL
phase_key TEXT NOT NULL
condition TEXT NOT NULL
on_fail TEXT NOT NULL
reviewer_member_key TEXT NOT NULL
review_task_id TEXT NOT NULL
status TEXT NOT NULL (pending|waiting_review|approved|fix_required|failed)
verdict TEXT
fix_cycle INTEGER NOT NULL DEFAULT 0
max_fix_cycles INTEGER NOT NULL
findings_json TEXT NOT NULL DEFAULT '[]'
version INTEGER NOT NULL DEFAULT 1
created_at/updated_at TEXT NOT NULL
UNIQUE(run_id, gate_key)
```

Start 时从 plan snapshot 幂等创建 gate rows（只创建一次）。

Review outcome handling：

- `approved`：gate approved；允许后续 phase/Run 继续。
- `changes_requested`：
  - `fix_cycle < max_fix_cycles`：创建一条 fix task（或按 phase 模板创建有界修复任务），依赖当前 review task；再创建新的 review task，依赖 fix task；gate → `fix_required`；`fix_cycle+1`。
  - 超限：当前 review task 标记 failed，gate → `failed`。
- `blocked`：review task failed，gate → `failed`。
- fix task 必须继承原 phase 的 role/assignee、read/write paths 和 findings；不能扩大权限。
- 动态任务受 `limits.max_dynamic_tasks`、`max_tasks` 和 Blueprint/Definition hard limits 约束。

Run terminal behavior：

- review/fix tasks 是普通任务，pending/running 时 Run 保持 active。
- gate failed 后不再创建任务；所有任务终态后由现有 terminal reconciliation 产生 partial/failed，summary 明确 gate failure 与 fix cycle。
- 不新增通用表达式执行器。

### 8.5 API / UI

```text
GET /team-runs/{id}/gates
```

只读 gate timeline；不提供 owner 任意伪造 verdict 的普通 overlay endpoint。Review verdict 必须来自 review task outcome，保证 reviewer task/session/assignment 绑定。

前端：

- `team-run-gates-panel.tsx`：gate 状态、review task、findings、fix cycle、终态原因。
- Timeline 显示 review/fix events。
- capability `gate_runtime` 变 `supported` 仅当 Plan/Store/ReviewTask wiring 全部存在。

### 8.6 测试

- Compiler：reviewer role、独立 assignee、DAG/review task 生成、limits。
- Outcome：review_verdict schema、普通任务拒绝、changes_requested findings、approved/blocked。
- Gate store：等待、approved、fix cycle、超限、terminal summary。
- Orchestrator：review task 调度、fix task 依赖、不重写执行内核。
- Runtime API/UI：gate state、所有权隔离、capability。
- 回归：无 gate 的 Plan 仍按原路径执行。

### 8.7 退出条件

- `gate_runtime` 为真实支持的 review task 闭环。
- 达到 `max_fix_cycles` 必定终态为 partial/failed，不无限重试。
- Reviewer 与执行者不能是同一 member/session。

### 8.8 Run UI 实施状态（2026-11-27）

- 新增 `runtime-team-run-plan-panel.tsx` / `runtime-team-run-plan-sections.tsx`：
  - 读取 Run-scoped plan edit 或绑定 Plan revision；
  - draft + `run_plan_edit` 下提交 canonical Plan JSON，CAS 冲突刷新；
  - Start 后 execution snapshot 冻结，只读展示任务、Gate 和 limits。
- 新增 `team-run-controls.tsx`：按状态与 capability 提供
  pause/resume/cancel/retry/replan；每个动作带 CAS 与幂等键，
  retry/replan 成功后选中新的 Draft lineage。
- 新增 `runtime-team-run-timeline.tsx` / `use-team-run-timeline.ts`：
  event cursor 读取；SSE 可用时流式追加，断线或能力缺失时回退轮询，
  页面隐藏时停止读取。
- 新增 `runtime-team-run-gates-panel.tsx`：只读状态、verdict、findings、
  reviewer、review task、fix cycle 和 max fix；不提供 owner 直接写 verdict。
- 新增 `runtime-team-run-attempts-panel.tsx`：展示 retry/replan attempt 链、
  phase、plan edit revision 和 execution snapshot hash。
- 所有面板按 `run_plan_read/run_plan_edit`、`run_pause/resume/cancel/retry/replan`、
  `run_event_cursor/event_stream`、`gate_read/gate_runtime/bounded_fix_cycle`、
  `attempt_lineage` 门控。
- 验证：Team/API 目录 62 个 Vitest 文件、565 个测试通过；i18n shape 和
  changed-file ESLint 通过；`npm run build` 通过。浏览器 E2E 未执行。

## 9. Wave 5：Budget Hard-Stop

### 9.1 用量采集

- `agent.Result`/`team.SessionResult` 增加/传播：
  - `Usage *types.TokenUsage`
  - `ToolCalls int`（若现有 agent result 无字段，必须在 agent loop 汇总）
- `TaskRunResult` 增加 `Usage`、`ToolCalls`。
- `sessionResultFromActorRun` 保留 usage，不丢字段。
- `task_dispatch_event.go` 将 usage 写入事件 payload。
- 新增 `team_run_usage` 按 task/attempt 记录 token/tool/elapsed；支持按 run 汇总。

### 9.2 Run budget policy

从 effective preferences 读取：

- `budget.token_budget`
- `budget.tool_call_budget`
- `budget.wall_time_seconds`

写入 execution snapshot。`TeamRun` 响应暴露只读 budget 状态：

```json
{
  "limit": {"tokens": 100000, "tool_calls": 200, "wall_time_seconds": 1800},
  "used": {"tokens": 23400, "tool_calls": 40, "elapsed_ms": 300000},
  "remaining": {"tokens": 76600, "tool_calls": 160, "wall_time_ms": 1500000},
  "exhausted": false,
  "last_error": ""
}
```

### 9.3 Enforcement

- Orchestrator 增加 optional `TaskBudgetGate`：
  - claim/task dispatch 前检查累计 token/tool/wall；
  - 接近/超过上限时停止新任务；
  - 已 running 任务通过剩余 deadline 和 budget 限制收敛。
- `TeammateRunner`：
  - `RunMeta.BudgetTokens = remaining tokens`
  - `RunMeta.MaxToolCalls = remaining tool calls`
  - `RunMeta.Deadline = start + remaining wall time`
- Chat actor：
  - 将 `MaxToolCalls` 应用到本次 loop config；
  - deadline 作为 context timeout；
  - token budget 继续使用现有 TurnBudget hard-stop。
- Budget exhausted：
  - 取消/阻止新 task；
  - terminal summary `budget_exhausted`，包含最后已用/限额/未完成原因；
  - 不把未用预算强行填充（遵循用户既有 memory 偏好：budget 上限不是下限）。

### 9.4 API / UI

- `GET /team-runs/{id}/budget` 返回只读 snapshot/usage/remaining。
- Run detail 展示 budget meter、exhausted 原因。
- capability `budget_hard_stop` 在 store/runner/actor wiring 存在时支持。

### 9.5 测试

- token 超限阻止新 task；单个 task token stop；
- tool-call 超限 stop；
- wall-clock deadline stop；
- 无 budget（0/未设置）不限制；
- executor 崩溃/重放后 usage 幂等；
- UI budget state 与 server 一致。

### 9.6 退出条件

- 至少 token 与 wall-time 在真实执行路径产生 hard stop。
- 预算只作为上限，不因剩余额度不足而阻塞合法配置；测试覆盖 0/未设置。
- 不宣称 prompt truncation 为 runtime hard-stop。

### 9.7 实施状态（2026-11-27）

- migration 38：`team_run_usage`（按 run/task/attempt 记录 token/tool/elapsed）
  与 `team_run_budget_state`（首个 exhausted 原因/时间）。
- 上限来源：冻结 effective settings 的 `preferences.budget.*`；Start 时状态行
  建立，worker 不读取可变 Team/Profile 预算。
- 用量链：`agent.Result.Usage/ToolCalls/Duration` → `team.SessionResult` →
  `TaskRunResult` → Orchestrator 落账；replay 使用同 attempt 的 upsert max，
  不把 usage 回退到更小值。
- 调度门：Orchestrator 在 claim 前读取聚合状态；耗尽时停止 claim、将
  pending/ready/blocked 任务失败、发布 `run.budget.exhausted`，并保持 running
  任务继续收敛。terminal final summary 在预算耗尽时跳过 planner，使用
  `fallback_reason=budget_exhausted`。
- 运行中限制：Runner 将剩余 token/tool/wall 与绝对 deadline 注入 RunMeta；
  chat actor 把 MaxToolCalls/MaxRunDuration/deadline 应用到 loop config。
- API/UI：`GET /team-runs/{id}/budget`；capability `budget_hard_stop` 在 store
  实现完整 budget interface 时 supported；Run 页 budget panel 展示
  limits/used/remaining/exhausted reason；Team Studio 增加 token/tool/wall
  三个预算输入。
- 验证：`go test ./internal/team ./internal/agent ./internal/chat -count=1`、
  全量 `go test ./internal/api/runtimeapi -count=1`、四包 `go vet`、62 个前端
  Team/API Vitest 文件/565 测试、i18n shape、changed-file ESLint 和
  `npm run build` 均通过。
- 未闭环风险：已 running 的并行任务可能同时拿到相同剩余额度，在终态落账前
  短暂超调；usage 不是逐 token/tool 的共享实时 meter；wall elapsed 包含 pause
  时间；浏览器 E2E 未执行。

## 10. Wave 6：Artifact Lifecycle

实施状态（2026-11-27）：后端/API/client/UI 主路径已执行。

- migration 39 新增 `team_run_artifacts`，记录 owner-scoped Run/task lineage、media type、bytes、SHA-256、retention、tombstone 和上传幂等 digest；实际 schema 额外包含 `idempotency_key_hash` / `request_digest`。
- 文件根默认从 file-backed Team store 派生为 sibling `team-artifacts`；实际内容路径为 `<ArtifactRoot>/team-runs/<run_id>/<artifact_id>`。`StoreConfig.ArtifactRoot` 可显式覆盖；纯 memory/无法派生内容根时 capability 保持 `unsupported`。
- `POST /team-runs/{id}/artifacts` 接受 multipart，服务端重新计算 SHA-256，限制单文件/Run 总量/请求大小，并执行 owner/workspace scope、文件名安全检查与幂等回放。
- `GET /artifacts` 只返回 metadata/policy；`GET /artifacts/{id}/download` 在每次下载前重新校验 owner/workspace、tombstone、terminal retention 和文件大小；响应不暴露 storage path。
- `DELETE` 先写 tombstone 再尽力删除内容；`POST /artifacts/prune`、create/list/start 均执行 bounded sweep。仅 terminal Run 的过期 artifact 会被清理，draft/active/paused Run 的运行中证据保留。
- TaskOutcome `result_ref` 可绑定 `artifact:<id>`、`artifact://<run>/<id>` 或裸 `tart_...` 到同一 Run 的已登记 artifact；绑定失败不回滚 task 终态，普通 opaque ref 保持 opaque。
- 前端新增 `runtime-team-run-artifacts-panel.tsx` / sections / client / types / i18n，提供 capability-gated list、下载、上传、删除、prune 和 policy 展示。
- Wave 6 历史验证：`go test ./internal/team`（9.9s）与 `go test ./internal/api/runtimeapi`（268.7s）通过，`go vet` 通过；当时 frontend Team/API 目录为 64 文件 / 577 测试、i18n 1152 文件、changed-file ESLint 和 `npm run build` 通过，`verify:lines` 尚有 9 个既有超限文件，浏览器 E2E 未执行。当前工作树的后续验证以 `docs/architecture/team-architecture.md` §6.3 为准。

### 10.1 存储

新增 `team_run_artifacts`：

```text
id TEXT PK
run_id TEXT NOT NULL
task_id TEXT
name TEXT NOT NULL
media_type TEXT NOT NULL
bytes INTEGER NOT NULL
sha256 TEXT NOT NULL
storage_key TEXT NOT NULL
retention_class TEXT NOT NULL
retention_until TEXT
visibility TEXT NOT NULL DEFAULT 'run_owner'
created_by TEXT NOT NULL
created_at TEXT NOT NULL
deleted_at TEXT
```

- 内容存 `ArtifactRoot/team-runs/<run_id>/<artifact_id>`。
- 上传流式落盘，计算 sha256，限制单文件/总量/请求大小。
- 路径拼接必须清理并拒绝 `..`/绝对路径穿越。
- 下载必须重新校验 owner/workspace、retention、deleted_at。
- Artifact 产生方式：
  1. 新增 `POST /team-runs/{id}/artifacts` multipart/stream（worker/owner）。
  2. TaskOutcome `result_ref` 若指向已登记 team artifact，则绑定。
  3. 保留 opaque ref 兼容，不把普通 `result_ref` 假称为可下载 artifact。

### 10.2 Retention

- 默认 retention class standard（配置天数）；ephemeral/permanent。
- 在创建、list、start/prune 时执行 bounded sweep；可选后台 ticker。
- 只清除已过期且没有任何 active run 引用的 artifact；先标记 tombstone，再物理删除。
- 提供运维 `POST /team-runs/{id}/artifacts/prune`（当前为 owner/workspace scope，无独立 admin role）和只读 retention state。

### 10.3 API / UI

```text
GET  /team-runs/{id}/artifacts
POST /team-runs/{id}/artifacts
GET  /team-runs/{id}/artifacts/{artifact_id}/download
DELETE /team-runs/{id}/artifacts/{artifact_id}
POST /team-runs/{id}/artifacts/prune
```

- 响应只返回 metadata，不返回存储路径。
- Frontend `runtime-team-run-artifacts-panel.tsx` list/download/upload/delete/prune + policy。
- capability `artifact_download`、`artifact_retention` 在 storage wiring 存在时支持。

### 10.4 测试

- scope/路径穿越/大小限制/哈希；
- retention sweep + tombstone + download denial；
- idempotent upload、reopen；
- `result_ref` 与 artifact 绑定；
- UI download/error/empty state。

### 10.5 退出条件

- 有真实可下载 artifact，不再只有 `result_ref`。
- retention 在不破坏运行中证据的前提下收敛。
## 11. Wave 7：AI Team Composer、Lead Planner 与编辑 UI

### 11.1 Composer backend

新增 `TeamComposer` 服务：

- 输入：goal、domain、task types、stack、desired roles、quality/cost/concurrency constraints、现有 Definition draft。
- 使用现有 session hub/LeadSession 调用（测试用 fake SessionClient）。
- 输出严格 JSON proposal：
  - Blueprint draft
  - member/role suggestions
  - workflow reference
  - default Policy/Preferences
  - risks/gaps
- 必须用 `ValidateTeamBlueprint` + reference resolution；不能自动 Publish/Start。
- `POST /api/runtime/team-definitions/{id}/compose`（或明确的 compose endpoint）返回 proposal；用户保存时走现有 Definition PATCH。
- Guardrails：
  - 只选已授权/已发布 Profile、Workflow、Skill；
  - 不扩大 tool permission；
  - 不写 execution store；
  - 请求/生成次数限流；
  - 输出失败/未知字段 → 结构化 findings，不静默截断。

### 11.2 Product AI planner mode

`POST /team-runs/{id}/plan` 增加 `mode=lead`（或 `source=lead`）：

- 仅 draft；
- 要求 config 中有 lead/session 或可解析的 lead session；
- 使用 Lead session 输出结构化 `TeamPlanConfig`；
- 服务端严格校验 role slots/DAG/limits；
- 作为 plan edit revision 保存；用户仍可 PUT 编辑后再 Start。
- 不把 legacy `LeadPlanner.InitialPlan` 原样当作 Product Plan。
- 失败不污染现有 working snapshot。

### 11.3 Blueprint / Workflow editors

契约复核结果：实际资源名是 Team Definition（其 `config` 遵循 Blueprint v1），不是 `/team-blueprints`。后端没有 Definition clone 或 `/compose` 路由；不能按旧计划假定这些接口存在。

- `team-product.ts` 已有 Definition list/create/get/update facade；当前切片补齐并测试了 validate/publish/version-read/archive facade。Archive 实际使用 `DELETE /team-definitions/{id}`；capability map 没有 Definition clone/create/archive 专用键。
- `team-workflows.ts` 已接入 create/update/publish/archive/clone；`team-workflows-panel.tsx` 与 `team-workflow-editor-panel.tsx` 已有对应 UI、版本 CAS、finding 路径定位和 fail-closed capability gating。
- Definition 后端实际提供 `GET/POST /team-definitions`、`GET/PATCH/DELETE /team-definitions/{id}`、`POST /{id}/validate`、`POST /{id}/publish`、`GET /{id}/versions/{version}`。版本读取没有 list endpoint。
- `definition_validate`、`definition_publish`、`definition_version_read` 只在 store 实现 `TeamDefinitionBlueprintStore` 时声明 supported；`definition_read` / `definition_update` 是普通 Definition 能力。验证支持可选 `expected_version`；发布要求正数 `expected_version`，并按 Definition 当前版本 CAS。
- Publish 创建不可变 revision，并在事务内解析/固定已发布 Profile 和 Workflow 版本；草稿验证对外部引用问题返回 warnings，Publish 时则成为阻断错误。revision read 按已验证 owner/workspace 隔离。
- Blueprint editor 主路径已实现：`team-blueprints-panel.tsx` 提供 Definition catalog/detail/create/update、version read、archive、stale/CAS reload；`team-blueprint-editor.tsx` 及其 fields/state/validation modules 覆盖 Blueprint v1 canonical fields、Profile/Workflow 已发布 catalog 引用、JSON policy fields、字段级 finding 定位、draft 编辑边界和非 draft 只读。保存/validate/publish 前先 normalize 并执行本地校验；发布必须使用当前版本 validation 成功结果，父 panel 负责 expected-version CAS 与 `TEAM_DEFINITION_VERSION_CONFLICT` 的 stale/reload 处理。组件测试覆盖字段、finding、invalid save、capability gating、publish/archive 和 busy state；不得提供假 clone 或 compose action。
- 默认路径保留现有 Profile/Run Studio。
- Compose proposal 显示 diff/风险，必须显式保存。
- Workflow gate 编辑包含 `reviewer_role`（Wave 4 schema）。

### 11.4 Run UI

- Plan edit / graph / Start freeze。
- Lifecycle controls + timeline。
- Gate panel / artifact panel / budget panel。
- Capability-driven unsupported states，不展示假按钮。

> 实施状态：Plan JSON editor、lifecycle controls、event timeline/SSE fallback、
> attempt lineage、只读 Gate panel、budget meter 和 artifact panel 已接入 Run
> monitor；Team Studio 支持 token/tool/wall 预算输入。字段级 Plan graph editor
> 和浏览器 E2E 仍待后续 Wave。

### 11.5 测试

- Composer fake session：合法 proposal、非法 JSON、越权 tool/skill、未发布 ref、idempotency。
- Planner mode：合法/无效 role/DAG、超限、CAS。
- Client API tests：exact URL/body/headers/signal。
- Component tests：editor validation、capability gating、proposal save、errors。
- Backend API tests：scope/error mapping。
- No auto Start from Composer/Planner。

### 11.6 退出条件

- `blueprint_validate/publish`、`workflow_*` 前端闭环已由当前切片覆盖；`definition_compose`
  仍没有实现路由，不能作为已交付能力。
- `planner_compile` 仅在 lead planner wiring 存在时 supported。
- Composer proposal 不持久化、不执行，需用户明确 save/start。

### 11.7 本轮复核的收敛决策（2026-11-30）

本轮复核确认，当前不能把 legacy Lead Planner 或 deterministic
`CompileTeamPlan` 直接标记为 Product AI planner：

- legacy `POST /teams/{id}/plan` 调用 `LeadPlanner.InitialPlan`，解析的是
  legacy task/dependency payload，并且在 `AutoPersist` 时可以直接写入 legacy
  Task store；它不是 `TeamPlanConfig`，也不经过 Product Run 的 plan-edit CAS
  和 Start freeze。
- Product `POST /team-plans` 只把已发布 Blueprint/Workflow revision 确定性地
  编译为 immutable Plan revision，没有 LLM/session 输入。
- Product Run 已有 `GET/POST/PUT /team-runs/{id}/plan`、严格
  `ValidateTeamPlanJSON`、expected-version CAS 和 Start 时的 execution snapshot
  freeze；Composer 必须接在这条链上，不能另建 execution 或 publish 路径。
- 现有 `team.SessionClient` 只表达 `SubmitPrompt`，而 legacy lead meta 使用
  `bypass_permissions`。在没有显式的 tool-free Composer adapter、模型路由和
  session provenance 契约前，复用它会把“生成 proposal”误变成可执行的 lead
  turn，违反 Composer 不执行的边界。

因此本轮**不新增** `/compose`、`mode=lead` 或新的 GAP 编号，也不把
`planner_compile` capability 改成 AI planner。下一个可接受的最小切片只做
契约和纯校验，顺序固定为：

1. 定义 `ComposerProposal` 的严格 JSON envelope（schema version、normalized
   Blueprint draft、role/member suggestions、workflow reference、policy /
   preferences、risks/gaps、provenance、content hash 和 field-addressable
   findings），未知字段、截断输出和空 proposal 都必须失败；纯函数测试使用
   fake session，不接 Store 写路径。
2. 定义独立的 `ComposerSession` adapter contract：请求必须显式禁止 tools /
   skill execution，明确 provider/model/reasoning route 和 lead-session
   provenance；adapter 只能返回模型文本，不能创建 legacy Team/Task/Run。
3. 在 adapter 和 validator 通过后，才增加只读的 Definition-scoped compose
   handler：按已认证 owner/workspace 读取现有 draft，返回 proposal、findings、
   request/provenance/hash 审计字段；不 Publish、不 Start、不写 execution
   store。用户保存仍调用现有 Definition PATCH + CAS，发布仍调用现有
   validate/publish。
4. Product AI planner mode 另行复用同一 adapter，但输出必须是
   `TeamPlanConfig`，只允许 draft Run 的 plan-edit CAS；失败不得覆盖 working
   snapshot，用户仍须 PUT 编辑并通过现有 Preflight 后才能 Start。

该切片的验收必须明确断言：Composer 请求不会调用
`CreateTeamDefinition`、`CompileTeamPlan`、`CreateTeamRunDraft`、
`StartTeamRun` 或 legacy task persistence；跨 workspace、未发布/未授权
Profile/Workflow/Skill reference、未知字段、非法 DAG/role/limits 和 session
失败均 fail-closed。提案的“可审计”最低要求是 response/runtime event 中保留
request id、session/provider/model provenance、normalized content hash 和
validation findings；是否需要 durable proposal history 在此契约切片完成后单独
决定，不能通过偷偷写 execution store 代替。

本轮已落地此顺序的**第一步纯契约切片**：`backend/internal/team/team_composer_contract.go`
定义严格 proposal envelope、规范化与 SHA-256 content hash 校验，并将
Blueprint / role suggestions / workflow projection / findings / provenance
作为纯值校验；未知字段、重复 JSON key、截断或额外 JSON、空 proposal、
无效 Blueprint role/limits、workflow projection 不一致及 hash mismatch
均 fail-closed。独立 `ComposerSession` 接口只承载显式 tool/skill/创建能力
关闭的请求与纯文本/route provenance 响应。针对性和 `internal/team` 全包测试
通过。该切片**没有**增加 adapter 实现、HTTP route、Store/执行接线，也没有
执行跨 workspace 或外部引用授权解析；这些仍属于后续 handler 的责任。

## 12. Wave 8：Team-Scoped Memory

### 12.1 范围

只实现 Team organization memory，不混淆 user/project/session memory。

新增 `team_memory_entries`：

```text
id TEXT PK
owner_id/workspace_id TEXT NOT NULL
definition_id TEXT NOT NULL
scope_key TEXT NOT NULL
kind TEXT NOT NULL
title/summary/text TEXT
status TEXT NOT NULL (candidate|active|rejected|superseded)
source_kind/source_id TEXT
source_run_id/source_task_id TEXT
source_quote TEXT
content_hash TEXT
confidence REAL
sensitivity TEXT
retention_until TEXT
supersedes_id TEXT
approved_by TEXT
created_at/updated_at TEXT
UNIQUE(scope_key, content_hash)
```

可选 FTS5 索引；无 FTS 回退 LIKE。

### 12.2 写入 / 审批

- Run terminal 后由总结/评估生成候选：
  - 可从结构化 summary sections / review findings / manual candidate API 提取；
  - 不自动 active；
  - 去重按 content hash；
  - 排除 secrets，source quote bounded/redacted。
- API：
  - `GET/POST /team-definitions/{id}/memories`
  - `POST /team-definitions/{id}/memories/{memory_id}/approve`
  - `POST .../reject`
  - `POST .../supersede`
  - `GET .../memories/search?q=`
- UI `team-memory-panel.tsx`：candidate 审批、来源 Run/task、sensitivity、retention、search。

### 12.3 Retrieval

- 只在显式 prompt composition 中注入 active Team Memory。
- 检索按 definition/scope/task tags，限制条数/token budget，保留 provenance/hash。
- Prompt manifest 增加 `team_memory` section：source memory IDs、hash、score、truncated。
- Start 时冻结本次 run 的 memory selection（或可重建的 retrieval manifest）；执行/preview 使用同一选择。
- 不默认全量加载；候选未批准不注入。

### 12.4 测试

- candidate→approve→active、reject/supersede、去重；
- scope 隔离、跨 workspace 404；
- secret 不落库；
- retrieval budget/provenance/truncation；
- Preview/Execution 同 snapshot；
- UI approve/reject/error。

### 12.5 退出条件

- Team Memory 有 scope、source、consent/approval、retrieval、revoke。
- capability `team_memory` supported；未批准候选不会被注入。

## 13. 数据库迁移总表

编号以启动时的 latest migration 34 为基准；Wave 0-6 已顺延到 39，Wave 7-8 必须继续按实际最新版本顺延，禁止改历史 migration。

| Migration | 内容 |
|---|---|
| 35 | plan edits + execution snapshots + run lineage columns |
| 36 | run operations |
| 37 | gate state |
| 38 | run usage / budget |
| 39 | run artifacts、idempotent upload digest、retention/tombstone |
| 40 | team memory |

所有新表：

- 使用 owner/workspace 列和 FK；
- immutable revision 表使用 UPDATE/DELETE trigger；
- 被 Run/Definition 引用时 `ON DELETE RESTRICT`；
- 迁移测试覆盖 fresh DB、逐版本升级、reopen 幂等；
- 旧数据不重写、不删除。

## 14. 能力契约变更

| capability | 变更 | 条件 |
|---|---|---|
| `run_plan_read` | unsupported → supported | Wave 2 |
| `run_plan_edit` | 新增 supported | Wave 2 |
| `snapshot_freeze` | 新增 supported | Wave 2 |
| `run_pause/resume/cancel` | unsupported → supported | Wave 3 + store/handler wiring |
| `run_retry/run_replan` | unsupported → supported | Wave 3 |
| `run_event_cursor/run_history/event_stream` | unsupported → supported | Wave 3 |
| `attempt_lineage` | unsupported → supported | Wave 3 |
| `gate_runtime` | unsupported → supported | Wave 4 + reviewer task wiring |
| `budget_hard_stop` | unsupported → supported | Wave 5 + budget gate |
| `artifact_download/retention` | unsupported → supported | Wave 6 + storage |
| `planner_compile` | 条件 supported | Wave 7 lead session wiring |
| `definition_compose` | 保持 unsupported（未实现路由） | 不纳入当前交付；不得假定 `/compose` |
| `team_memory` | 新增 supported | Wave 8 |

每个 capability 的能力计算必须来自接口/实际 wiring，不可仅凭 handler 存在。

`run_history` 当前与 event cursor/attempt 读取同源，不是独立的 `/history`
聚合 endpoint；文档和 UI 不应据此宣称存在额外历史 API。

## 15. 验证计划

每波至少执行：

```text
cd backend
go test ./internal/team -count=1
go test ./internal/api/runtimeapi -run 'TestTeam|TestTeamProduct|TestTeamProductRun|TestTeamRun' -count=1
go vet ./internal/team
go vet ./internal/api/runtimeapi
```

前端相关：

```text
cd frontend
npm test -- --run <changed component/api tests>
npm run build
```

最终收口：

- 全量 `go test ./internal/team ./internal/api/runtimeapi ./internal/toolbroker`
- 全仓 Go 测试（若时间/资源允许，明确记录实际执行）
- 全部新增 Vitest + 现有 Team UI tests
- Playwright/浏览器 E2E（若环境可用）：
  - 创建 Blueprint、发布、Plan compile、Run draft、plan edit、preflight、start；
  - pause/resume/cancel；
  - review gate changes_requested → fix → re-review；
  - artifact download；
  - Composer proposal save；
  - Team Memory approve/retrieval。
- `git diff --check`
- 更新 `docs/architecture/team-product-direction-implementation-architecture.md` 与 `team-architecture.md` 的实际状态，不把计划项写成已完成。

## 16. 风险与回滚

1. **Snapshot schema 兼容**：v2 必须接受 v1；否则旧 Run 会被判 corrupt。旧 Run 不重写。
2. **Dirty worktree**：多个 Team/API/memory 文件已有未提交改动；每次编辑前重读 diff，禁止 reset/checkout。
3. **运行中 plan mutation**：只能在 draft edit；Start 后 execution snapshot immutable。
4. **Lifecycle 每次操作多步骤**：用 durable operation + idempotency + CAS；禁止只改 status。
5. **Gate 回归**：没有 gate 的 Plan 必须完全保持原路径；reviewer schema 变更要在 publish/compile 阶段 fail closed，不静默降级。
6. **Budget 误阻塞**：0/未设置为无限制；未使用预算不强行填充；token/tool 用量不能伪造。
7. **Artifact 安全**：路径穿越、跨 scope、retention 删除、下载授权必须有测试。
8. **Memory 污染**：候选不自动 active；secret 检测、去重、source provenance、revoke 必须完整。
9. **SSE**：必须验证 ownership、replay cursor、断线清理；不能把未授权事件泄露给其他 workspace。
10. **Frontend 能力误报**：按钮必须基于 capability，不支持时明确说明，不展示假 lifecycle/gate/artifact 控件。

回滚单位按 migration/feature：

- 每个 capability 通过 optional interface 与 type assertion 暴露；未 wiring 时自动回到 unsupported。
- 新表 additive；旧 API/旧 snapshot 保持读取兼容。
- 单波失败不阻塞已有 Team 执行路径。

## 17. 实施顺序与验收

1. Wave 0 基线/race → 测试通过。
2. Wave 1 effective settings/prompt → 测试通过。
3. Wave 2 plan edit/start freeze → 测试通过，更新 capability。
4. Wave 3 lifecycle/event/attempt → 测试通过，更新 capability。
4.1 Run UI plan/lifecycle/timeline/gate/attempt/budget → 565 个相关 Vitest 通过、build 通过；浏览器 E2E 待 Wave 9。
5. Wave 4 gate → 测试通过，更新 capability。
6. Wave 5 budget → 已完成：usage/gate/runner/terminal/API/UI 测试通过，`budget_hard_stop` 动态 supported。
7. Wave 6 artifacts → 已执行；后端/API/UI 测试通过，capability 动态 supported。
8. Wave 7 composer/editors → 测试通过，更新 capability。
9. Wave 8 memory → 测试通过，更新 capability。
10. Wave 9 文档/E2E/全量回归 → 最终报告记录实际执行范围。

**整体完成定义（DoD）：**

- 本计划列出的 capability 在真实 wiring 下从 unsupported 变为 supported。
- 旧 API/旧 Run snapshot/legacy Team 执行无明显回归。
- 所有新增路径有单元、集成和至少组件/API contract 测试。
- 文档明确区分 implemented / partial / conditional / unsupported / unverified。
- 没有宣称未执行的全仓测试、浏览器 E2E 或生产验证。
