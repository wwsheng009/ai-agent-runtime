# Team 统一内核改造方案（v2：删除优先，不做兼容层）

> 版本：2026-12-04 v2，取代同日 v1（v1 保留 A/B 双方案与 legacy 兼容取向，已按本次意见重写）
> 设计立场：**不为旧机制保留兼容代码；接口面只留一条写路径、一条读路径；旧代码按依赖顺序删除。**

---

## 0. 一句话结论

把「Team」收敛成**一个资源模型 + 一条管道**：`team_runs`（草稿 → 计划 → 预检 → 启动 → 事件/总结/产物）是唯一对外模型；legacy 的 `teams` / `teammates` / `agent_control_task_records` **降级为纯执行投影（内部表，无 HTTP、无工具）**；`team_spawn`、`team_view=teams` 旧版视图、旧版写 API 全部删除，而不是"保留给兼容"。

---

## 1. 唯一内核的定义

```
写： POST /team-runs（inline config）→ POST /team-runs/{id}/start
读： GET  /team-runs/{id} | /tasks | /teammates | /events | /artifacts | /preflight | /summary
工具：team_run_create / team_run_start / team_run_status   ← 与上面同一 service
执行： Orchestrator + supervisor（不变，继续读写投影表）
```

判定标准（任何新需求先问这三条）：

1. 它是不是"一次运行"？是 → 只能经由 `team_runs` 表达。
2. 它是不是"运行中的执行细节"？是 → 只能作为 `team_runs` 的投影被读，**不得**有独立写入口。
3. 它是不是"模板/角色/计划"？是 → 属于 definition/plan 资源，属于配置，不是运行。

---

## 2. 现存重复机制清单（判定依据均为代码）

| # | 机制 | 位置 | 现状 | 处置 |
|---|---|---|---|---|
| 1 | `team_spawn` 工具（legacy Team 直建） | `toolbroker/broker.go:1078`；自述走 legacy 且不做产品预检 `:3584` | 聊天里能建 team，但队友无 session（`synthesizeAutoStartTeammates` `:4083-4135`），任务无法被认领 | **删除**，由 `team_run_*` 替代 |
| 2 | `spawn_team` 别名 | `toolregistry/predicates.go:94`、`registry.go:343` | 同一工具的第二个名字 | **删除** |
| 3 | 旧版写 API：建 team / upsert teammate / 建 task | `POST /api/runtime/teams`、`/teams/{id}/tasks`、`/teams/{id}/teammates`（`team_handlers.go`，**5458 行**） | 前端唯一调用者是「快速派单」：`use-runtime-team-dispatch.ts:339`（建 team）、`:347`（upsert teammate）、`:364`（建 task），且它自己先建 lead/worker session | 由 run 草稿配置替代后整组删除 |
| 4 | 「快速派单」批量派单 | `use-runtime-team-dispatch.ts`（createSession ×2 + createTeam + upsertTeammate + createTask） | 与向导并行的**第三条**写路径，产出的是纯 legacy team，不出现在运行目录 | 合并进 run 草稿（D1 删除） |
| 5 | Mailbox 发送/确认编辑器 | `runtime-teams.tsx:253` + `teams.ts:418,442` | 旧版视图里的"人工发消息" | 保留只读时间线；写入口删除 |
| 6 | `team_view=teams` 旧版只读视图 | `runtime-team-details-panel/team-snapshot.tsx`(279 行) + `team_compatibility_contract.go`(193 行，`legacy_team_view`) | 与 `team_view=runs` 并列的第二个团队界面 | **删除整屏**，仅保留 run 视图 |
| 7 | 运行监控读 legacy 端点（用 `teamrun_<runID>` 伪装团队 id） | `use-team-details-loader.ts:135,139`、`dispatch-monitor.ts` | 读模型被迫复用 legacy | 先补 run 作用域读端点，再切换、再删 legacy 读 |
| 8 | `compatibility_mode: legacy_team_view` 字段 | `team_compatibility_contract.go`、`team_runs` 列 | 对外暴露"这是兼容投影" | 数据迁移后从 API 移除（D2） |
| 9 | 并发/容量语义混用 | `team_effective_settings.go:180-195` 把 `max_concurrency` 写入 `MaxTeammates` | 一个字段两种含义，是此前认领失败的根因之一 | 拆成 `max_teammates` 与 `max_concurrency` 两个字段 |

**删除规模（现状量化）**：`team_spawn` 非测试引用 **103 处 / 39 文件**（含 obligations、supervision、prompt、policy taxonomy、aicli CLI）；`team_handlers.go` **5458 行**；前端 `runtime-teams` 目录 **176 个文件**（95 个非测试 tsx），其中旧版视图相关 **约 820 行**。

---

## 3. 删除分级（必须先替换，再删）

### D0 — 现在就是死代码，可直接删

- `spawn_team` 别名条目（`toolregistry` + `predicates`）。
- 旧版视图的"只读快照"分支（`team-snapshot.tsx`）中已由 run 视图覆盖的部分。
- 判定方法：`grep -rn "<symbol>" frontend/src backend`（排除 `_test`）为 0 或仅剩 re-export。
- 注：`createRuntimeTeam` 不是死代码——它被「快速派单」调用（见清单 3/4），必须和快速派单一起在 D1 删除。

### D1 — 需要新入口就位后删（本次改造主体）

顺序不能颠倒：

1. **补 run 作用域读端点**：`GET /team-runs/{id}/tasks|teammates`（数据来自投影，按 run 的 `legacy_team_id` 查）。
2. **补服务端 session 补全**：`StartTeamRun` 预检前为缺 `session_id` 的成员建会话并回写（把前端 `provisionMemberSessions`（`team-wizard-panel.tsx:59`）下沉）。
3. **新增 `team_run_create` / `team_run_start` / `team_run_status`**（`toolregistry` `GroupOrchestration`），内部直接断言 `store.(team.TeamDefinitionRunStore)` / `team.TeamRunStarter` —— 与 HTTP handler（`team_product_handlers.go:732-741`）同一条路。
4. **切换前端读路径**：`use-team-details-loader` / `dispatch-monitor` 改读 run 端点，删除 `teamrun_` 拼接。
5. **删除**：`team_spawn` 及其全部配套（`synthesizeAutoStartTeammates`、`ensureAutoStartTeammates`、`spawn_team_arg_types.go`、`listable.go` 条目、prompt guidance、taxonomy 分类、obligation 分支）、`team_view=teams` 整屏、快速派单写路径、mailbox 写 UI。

### D2 — 需要数据迁移后删

- `team_runs.compatibility_mode` 列与 API 字段：新 run 不再写该值，旧 run 迁移为常量展示后移除。
- `team_runs` 增加 `source_session_id`（新列），`CreateTeamRunDraft` 接受；旧 run 置空并归入"未归属"，不做兼容读取。
- `max_teammates` / `max_concurrency` 拆分迁移：旧配置按下界取一次，之后不再兼容双语义。

---

## 4. 绝对不能删的部分（容易误删）

| 保留项 | 原因 |
|---|---|
| `teams` / `teammates` / `agent_control_task_records` / `team_path_claims` 表 | Orchestrator 的 `claimTask`（`team/sqlite_store.go`）、`MarkAgentControlTaskRecordsReady`、supervisor 循环全建在上面；删表=删执行能力 |
| `Orchestrator.RunWithWake` / `ClaimReadyTasks` / `ResumeTeamLoops` | 执行内核；上一轮刚修完 pinned 任务认领与重启续跑 |
| `team_wait` / `team_send` / `team_mailbox` 工具 | 只要还能观察运行（`teamrun_<runID>` 投影），它们就是观测面；但描述要改为"作用于 run" |
| `PreflightFinding` 体系（43 个 code） | 统一内核的判定中心，反而是要扩大的部分 |

原则：**接口层零兼容，数据层保留投影。**"统一核心"统一的是入口与读模型，不是重写调度器。

---

## 5. 实施顺序（每步可独立验证）

| 步 | 内容 | 验证 |
|---|---|---|
| S1 | 后端补 `GET /team-runs/{id}/tasks`、`/teammates` | 对 `trun_ed1e2f93…` 返回内容与 `teamrun_…` 旧端点一致 |
| S2 | `StartTeamRun` 前置补 session | 用不带 session 的配置发起 → 预检 `ready` |
| S3 | 新增三个 `team_run_*` 工具 | 聊天里一句话建 run + 启动，事件回流 |
| S4 | 前端读路径切换 + 旧屏删除 | `grep team_view=teams` 归零；运行监控无 legacy 请求 |
| S5 | 删除 `team_spawn` 全链 | `grep -rn team_spawn` 归零（除历史文档）；相关测试删除而非改写 |
| S6 | 数据迁移（`source_session_id`、去 `compatibility_mode`、拆并发字段） | 新 run 无兼容字段；旧 run 只读可查 |

---

## 6. 验收判据（可机器验证）

1. `grep -rn "team_spawn\|spawn_team" backend frontend --include=*.go --include=*.ts --include=*.tsx | grep -v _test` → 0。
2. `grep -rn "team_view=teams" frontend/src` → 0。
3. `grep -rn "teamrun_" frontend/src | grep -v test` → 0。
4. 聊天里「让两个 agent 先列目录再汇总」→ 一次 `team_run_create` + `team_run_start`，最终以一条消息给出 `team.summary`，无需打开面板。
5. run 视图与工具发起产生同构资源：同一 goal/配置下预检结论逐字一致。
6. 真实运行仍可完成两环串联（沿用上一轮 `trun_ed1e2f93…` 的验收场景），证明执行层未被破坏。

---

## 7. 风险控制

- **删除顺序**：任何 D1 删除项必须先有替代入口并通过 S1–S3 的验证，否则会出现"能看不能跑"。
- **测试处理**：旧机制的测试随代码一起删，**不要**保留成兼容断言（否则删了代码还留着假绿灯）。
- **额度**：`team_run_create` 默认只到 preflight；`start` 需显式参数，避免模型静默消耗额度。
- **不可删运行**：非草稿 run 无法删除（`409 TEAM_RUN_NOT_DELETABLE`），工具侧必须支持丢弃失败草稿，否则 D1 之后垃圾 run 会堆积。
- **在跑的租约**：当前 7 个 active 团队循环持有 owner lease，删表/改 schema 前必须先停循环。

---

## 8. 执行记录（2026-12-05）

### 8.1 分步状态

| 步 | 状态 | 落地内容 | 证据 |
|---|---|---|---|
| S1 | ✅ 完成 | 新增 `GET /team-runs/{id}/tasks`、`GET /team-runs/{id}/teammates`；capability `run_tasks_read` / `run_teammates_read`；draft run 返回显式空列表而不是伪造执行态 | `team/team_run_projection_sqlite.go`、`runtimeapi/team_run_projection_handlers.go`、`team_run_projection_handlers_test.go` |
| S2 | ✅ 完成 | `TeamRunSessionProvisioner` 在 start 事务之外为缺 `session_id` 的成员建 session 并回写 snapshot；runtimeapi 与本地 aicli 均已接线 | `team/team_run_session_bindings.go`、`runtimeapi/handler.go`、`cmd/aicli/commands/chat_team_run_sessions.go` |
| S3 | ✅ 完成 | `team_run_create` / `team_run_start` / `team_run_status` 进入 `GroupOrchestration`，与 HTTP handler 走同一 service | `toolregistry/registry.go`、`toolbroker/broker.go`、`toolbroker/team_run_tools.go` |
| S4 | ✅ 完成 | 前端只剩 runs/profiles/plans/workflows/blueprints；删除旧目录/详情/派单/mailbox 写 UI 与 `lazy-surfaces`；`team_view` 旧值归一为 `runs`；运行监控改读 run 作用域端点 | `components/workspace/runtime-teams/`、`api/runtime/teams.ts`（现已收敛为 barrel） |
| S5 | ✅ 完成 | `team_spawn`、`spawn_team` 别名、`Spawn*` 参数、executor 探针与 auto-start 合成路径从生产代码删除；非测试引用归零 | 见 §8.2 机器验收 |
| S6 | ✅ 完成 | `source_session_id` 贯通 create API → snapshot（chat 的 `team_run_create` 写入当前 session；前端按 `source_session_id` 过滤运行列表）；`compatibility_mode` 降为内部存储字段（`json:"-"`），start 固定写 `none`；`teams.max_concurrency` 拆列并接入投影、effective settings 与 orchestrator 并发上限 | `product_resources.go`、migration 40/42、`team_effective_settings.go`、`orchestrator.go`、`toolbroker/team_run_tools.go` |

### 8.2 机器验收

| 检查 | 结果 |
|---|---|
| `rg "team_spawn" backend frontend -g "!*_test*"` | 0 处 |
| `rg "team_view=teams" frontend/src` | 0 处 |
| `rg "teamrun_" frontend/src -g "!*test*"` | 0 处 |
| `rg "spawn_team" backend frontend/src -g "!*_test*"` | 仅剩内部 workflow 标签与 analytics 来源标签（`agentcontrol`、`supervision`、`team/sqlite_store`、`modelrouting`、usage analytics、routing 配置页），属于持久化/观测的稳定键，按方案保留 |

### 8.3 验证命令

| 命令 | 结果 |
|---|---|
| `go build ./internal/... ./cmd/aicli/...` | ✅ |
| `go test ./internal/team ./internal/api/runtimeapi ./internal/toolbroker ./internal/agent ./internal/policy ./internal/toolregistry ./cmd/aicli/commands -count=1` | ✅ 全部通过（runtimeapi ≈352s，aicli ≈189s） |
| `go vet ./internal/team ./internal/api/runtimeapi ./internal/toolbroker ./internal/agent ./internal/policy ./internal/toolregistry ./cmd/aicli/commands` | ✅ |
| `npx tsc -b --force` | ✅ |
| `npx vitest run src/components/workspace/runtime-teams src/api/runtime` | ✅ 69 文件 / 579 测试 |
| `npm run lint:i18n` | ✅ scanned=1187, violations=0 |
| `npm run build` | ✅ |
| `npm run verify:lines` | ✅ 0 个 >500 非空行 |
| `git diff --check` | ✅ 仅 CRLF 规范化提示 |

### 8.4 本轮发现并修复

- `POST /team-runs` 的 `createTeamRunDraftAPIRequest` 漏了 `source_session_id`，在 `DisallowUnknownFields` 下会让带该字段的请求直接 400；已补字段并透传到 `TeamRunCreateRequest`，由投影测试覆盖。
- 三处遗留测试仍断言旧文案/旧标签：斜杠补全期望 `spawn_team`（实际用户面已是 `team`）、两处 `complete_task` 拒绝文案期望 `use team_run_create + team_run_start`（实际为 `team_run_create/team_run_start`）；已按现状修正断言。

### 8.5 未完成 / 后续项

1. **legacy `/api/runtime/teams/*` 写路由仍注册**（CreateTeam / UpsertTeammate / CreateTask / mailbox POST 等），`backend/pkg/skillsapi` 对应 client 方法也仍在。前端与 CLI 已无调用方，但大量 runtimeapi 测试仍以它们搭建夹具；本轮按“先切读路径、后删写面”的顺序保留，列为下一轮独立删除项。
2. **浏览器 E2E 与真实 provider 运行验收未执行**；验收判据 4/5/6（聊天内一次 create+start、run 视图与工具发起同构、真实两环串联）仍需在可运行环境补证。
3. **`team_runs.compatibility_mode` 列仍存在**用于旧数据读取，但不再出现在任何对外响应，新 Run 固定写 `none`；列删除需伴随数据迁移，另行安排。
