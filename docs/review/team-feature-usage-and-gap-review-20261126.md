# AI Agent Runtime — Team 功能使用实况与能力缺口审查

**审查日期**: 2026-11-26
**审查对象**: `http://localhost:5193/workspace`（前端）+ `http://127.0.0.1:8101`（runtime-server 后端）
**审查目标**: 弄清 Team 功能实际怎么用 → 在 workspace 里真实跑一次 → 把验证出的缺口落到本目录
**审查方式**: 真实 UI 操作 + 会话原始记录（`session_history.sqlite`）+ 运行态快照（`/api/runtime/health`）+ 源码定位

> 本报告只回答三个问题：**Team 到底有几个入口、哪个能用？**、**建起来的 team 为什么没干活？**、**要修哪里？**
> 每条结论都标了证据等级，凡未能证实的假设单独标注为「假设」，不与事实混写。

---

## 一、证据等级

| 标记 | 含义 |
|---|---|
| **[实测]** | 真实调用 / 真实页面观察，附原始回执或 request_id |
| **[源码]** | 已定位到具体文件与行号 |
| **[运行态]** | 来自 `/api/runtime/health` 的实际运行快照 |
| **[假设]** | 依据现有证据的推断，需开发侧确认，**未验证** |

---

## 二、结论摘要

**一句话**：Team 有两个入口，**Web 产品入口全量 401 不可达**，**Chat 宿主入口可以真的把 team 建出来**；但建出来的 team 永远停在「任务 ready、agent 数为 0」——因为服务端**没有配置 AgentControl store，编排器没有执行者可派发**。

| 编号 | 问题 | 严重度 | 证据 |
|---|---|---|---|
| P0-1 | Web 侧 Team 产品接口（teams/summary/definitions/runs）全部 `401 TEAM_PRODUCT_UNAUTHENTICATED`，默认安装无法自服务打通 | **P0** | [实测] |
| P0-2 | `team_spawn` 成功建 team 后，任务永远停在 `ready`，**零执行、零事件**（根因：AgentControl store 未配置） | **P0** | [实测][运行态][源码] |
| P0-3 | `team_spawn` 返回「2 tasks」但任务状态在工具回执里显示为 `pending`，与运行态的 `ready` 不一致，且 `team_wait` 永不返回终态 | **P0** | [实测][运行态] |
| P0-4 | 服务端 Team store 走**内存库**（`team_store_path=""`），进程重启即丢，无法审计与恢复 | **P0** | [运行态] |
| P1-1 | `team_wait` 只有超时语义，无「当前到底卡在哪」的诊断输出 | P1 | [实测] |
| P1-2 | 大量产品 Run 能力后端自报 `unsupported`（pause/resume/cancel/retry/replan/event_stream/history…） | P1 | [源码] |
| P1-3 | Chat 与 Web 两套 Team 生命周期实现不一致（`chat_team_lifecycle.go` vs `runtimeapi/team_lifecycle.go`） | P1 | [源码] |
| P2-1 | 文档中的 TUI `/team help|status|list` 未在斜杠命令目录注册，疑似未实现 | P2 | [假设] |

---

## 三、实测过程与原始证据

### 3.1 入口一：Web「Runtime Teams」面板 —— 不可用

在 `?team_view=teams` / `?team_view=dispatch` 三个视图下操作，面板显示 **`0 个团队`**，并常驻错误横幅：

```
verified user and workspace identity are required
(request_id: a4fc4900-a3e3-4ad5-9392-ee2e8234e903)
```

直接打后端接口复核（均 401）：

| 接口 | 状态 | request_id |
|---|---|---|
| `GET /api/runtime/teams` | 401 `TEAM_PRODUCT_UNAUTHENTICATED` | `515f6857…` |
| `GET /api/runtime/teams/summary` | 401 | `3da9695b…` |
| `GET /api/runtime/team-definitions` | 401 | `b3009b06…` |
| `GET /api/runtime/team-runs` | 401 | `953959a5…` / `da6a05f1…` |

补证：手动带 `X-User-ID` / `X-Workspace-ID` 仍 401（服务端设计上不信任这两个头）。检查鉴权现状：

```json
GET /api/runtime/auth/policy
{"enabled":true,"api_key_scope_count":0,"jwt_claims_enabled":false,
 "jwt_secret_configured":false,"admin_roles":null}

GET /api/runtime/auth/access/status
{"authenticated":true,"configured":false,"local":true,"required":false}
```

`access/status` 显示 `local:true, required:false`，**但这个状态不是 Team 身份来源**——Team 产品接口走的是另一条更严格的判定（JWT claims 或 APIKeyScope 二选一）。当前两者都为空，于是 `api_key_scope_count=0` + `jwt_claims_enabled=false` + 前端 `fetchRuntimeJson` 不注入任何身份头 ⇒ 必然 401。

**根因定位 [源码]**
- `backend/internal/api/runtimeapi/team_authorization.go` — `resolveTeamProductIdentity` 只认 JWT claims 或 APIKeyScopes，loopback 与 access token 明确**不算**身份（有单测 `team_authorization_test.go` 固化该行为）。
- `backend/internal/api/runtimeapi/team_product_identity.go`
- `frontend/src/api/runtime/shared.ts` — `fetchRuntimeJson` 无任何身份头注入；`grep X-User-ID|X-Workspace-ID frontend/src` 无匹配。

**结论**：默认本地安装下，Web 侧 Team 全套功能（列表/摘要/定义/运行）**不可用且无自服务修复路径**。错误文案 `verified user and workspace identity are required` 对本地开发者零指引，看不出「该去配 api_key_scopes 还是 JWT」。

---

### 3.2 入口二：Chat 宿主 `team_spawn` —— 可建，不可跑

由于 Web 侧被 401 挡住，改从 Chat 侧真实调用。会话 `session_20261126170147_2wUVeDlr` 中 `team_spawn` 返回 **成功**：

```
Created Team team_verify_min (compatibility Run ID team_verify_min, mode=legacy_team_view)
with 2 teammates and 2 tasks. The host Team lifecycle sync was requested;
worker readiness/execution has not been verified.
Preflight status=not_run (capability=unsupported).
```

关键 `tool_metadata`：

```json
{
  "operation": "team_spawn", "team_id": "team_verify_min",
  "compatibility_mode": "legacy_team_view", "created_team": true,
  "auto_start_requested": true, "auto_started": true,
  "start_result": {"requested": true, "status": "lifecycle_sync_requested"},
  "preflight": {"status": "not_run", "capability": "unsupported",
    "reason": "team_spawn uses the legacy Team compatibility path and does not evaluate an independent product Team Run preflight"},
  "capabilities": {
    "team_wait": "supported", "team_event_cursor": "supported",
    "team_lifecycle_sync": "supported",
    "product_run_resource": "unsupported", "product_run_preflight": "unsupported",
    "independent_run_history": "unsupported"
  },
  "event_seq": 0
}
```

调用方（模型）实际传入 `attempted_args`：`team_id=team_verify_min, auto_start=true, max_teammates=2, max_writers=2, strategy=parallel-fanout, tasks=[2 条], teammates=[2 条]`。

**注意回执自己就说清了边界**：`lifecycle_sync_requested` 只代表「已请求宿主做生命周期同步」，**不代表 worker 就绪或正在执行**。这句不是事后解释，而是 `broker.go` 里写死的文案。

### 3.3 `team_wait` 实测：正常返回，但永远等不到终态

连调两次（`timeout_ms` 分别 60s、120s，累计 180s），两次语义完全一致：

```
Team team_verify_min status=active.
Wait timed out before terminal state; team execution continues.
Task ledger: 2 rows, 2 pending, 0 terminal.
Next action: team execution continues; wait timeout only ended this observation.
```

结构化字段：`status=active, terminal=false, terminal_count=0, pending_count=2, latest_seq=0, next_cursor=0, timed_out=true, waited_ms=60000/120000`。

`latest_seq=0` 是核心异常：`team_event_cursor` 能力自报 `supported`，却**一条事件都没产生**。同时 UI 状态条显示「托管中：2 个任务运行中（0 完成 / 0 异常）」，而工具账本说的是 `2 pending`，**UI 与账本互相矛盾**。

### 3.4 运行态快照：把「到底卡在哪」钉死

`GET http://127.0.0.1:8101/api/runtime/health` 的 `execution_diagnostics`：

```json
"team_orchestrators": {
  "active_teams": 1, "live_loops": 1, "loop_gap": 0,
  "degraded_loops": 0, "extra_loops": 0,
  "restart_pending": 0, "restart_total": 0
},
"team_tasks": {
  "total": 2, "ready": 2, "pending": 0, "running": 0,
  "blocked": 0, "done": 0, "failed": 0, "cancelled": 0
},
"teams": {"total": 1, "active": 1},
"counts": {"agents": {"total": 0, "active": 0}},
"sources": {
  "teams":   {"authority": "team_store",                "status": "ok",          "degraded": false},
  "agents":  {"authority": "agent_control_registry_store", "status": "unavailable", "degraded": true, "error": "not_configured"},
  "sessions":{"authority": "session_runtime_store",      "status": "ok",          "degraded": false}
}
```

这四行同时成立，就把根因锁死了：

1. **编排循环是活的**：`live_loops=1`、`loop_gap=0`、`degraded_loops=0`、`restart_total=0` ⇒ 不是「loop 没起来」。
2. **任务是可执行的**：`ready=2` ⇒ 不是卡在依赖或阻塞（`blocked=0`）。
3. **但一个 agent 都没有**：`agents.total=0`，且 agents 源 `status=unavailable, error=not_configured` ⇒ **编排器手里没有任何 worker 可供派发**。
4. 所以 `done` 永远是 0，`latest_seq` 永远是 0——没有 worker 就没有执行事件。

**根因 [源码][运行态]**：`agent_control` 相关存储路径为空。

```json
"session_persistence": {
  "team_store_path": "",           // ← Team store 退化成内存库
  "agent_control_store_path": "",  // ← AgentControl 未配置
  "default_persistence": "",
  "file_defaults_enabled": false,
  "session_dir": "C:\\Users\\vince\\.aicli\\sessions",
  "runtime_dir": "C:\\Users\\vince\\.aicli\\sessions\\runtime"
}
```

`file_defaults_enabled=false` 时，`sessionruntime.ResolvePaths` 不会给 `Team.StorePath` / `AgentControl.StorePath` 填默认值 ⇒ `team.NewSQLiteStore` 拿到空 Path、空 DSN，走 `resolveLazyDSN` 的内存分支：

```go
// backend/internal/team/sqlite_store.go:5628
func resolveLazyDSN(cfg *StoreConfig) (string, string, error) {
    if path := strings.TrimSpace(cfg.Path); path != "" { return ensureSQLiteDSNOptions(path), path, nil }
    if dsn  := strings.TrimSpace(cfg.DSN);  dsn  != "" { return ensureSQLiteDSNOptions(dsn), "", nil }
    return ensureSQLiteDSNOptions(fmt.Sprintf("file:team-store-%s?mode=memory&cache=shared", uuid.NewString())), "", nil
}
```

这解释了此前一整轮排查的最大困惑：**`team_spawn` 说建成功了，但全盘找不到任何 `team_store.sqlite` 包含 `team_verify_min`**。实测磁盘侧核对：

```
~/.aicli/sessions/runtime/team_store.sqlite  → mtime 2026-11-06 10:48
  teams: 1 行（team_c0d077f9681644cba9ed98c444072dee, active, 2026-07-21）
  teammates=0, agent_control_task_records=0, team_events=0, team_runs=0
今天被写过的 sqlite 里没有任何 team store。
```

> 核对提示：原始 JSON / YAML 中该路径写作 `C:` 反斜杠 `Users` 反斜杠 `...` 反斜杠 `sessions` 反斜杠 `runtime`；
> 因为「反斜杠 + r」在多数终端会被渲染成回车，肉眼容易误读成 `sessions` 丢了字母 r。
> 已用 `od -c` 核验原始字节，**路径本身正常**，不是拼接 bug。

即：**team 数据存在内存里，进程一重启就全没了**；磁盘上那条 7 月的 `active` team 是陈旧残留，与本次无关。

`configs/runtime.yaml` 里对此有明确警告（说明这是**已知的设计取舍**而非疏漏）：

```yaml
sessionRuntime:
  # 注意：defaultPersistence 必须保持 memory（默认）。若设为 file，会级联把
  # Team/AgentControl/Artifact/Background 的 store 路径也填充到共享的
  # ...\sessions\runtime\*.sqlite —— 该目录被正在运行的 aicli CLI 进程持有锁，
  # executionDiagnosticsSnapshot 访问这些 store 时会无视 2s ctx 阻塞在 sqlite
  # busy_timeout（默认 60s），导致 /api/runtime/health 死锁。
  defaultPersistence: memory
  storePath: ../data/runtime/session_runtime.sqlite
```

**取舍成立、但副作用没人兜底**：为了不让 health 死锁而保持 `memory`，结果 Team 编排在 Web 侧变成「能建不能跑」，且 **Team store 落内存这件事没有任何用户可见提示**。

---

## 四、缺口清单

### P0-1 Web Team 产品面默认不可达（鉴权）

- **现象**：4 个 Team 产品接口全 401，面板显示 0 团队，无自服务修复入口。
- **根因**：`resolveTeamProductIdentity` 只接受 JWT claims / APIKeyScope；默认安装两者皆空，前端也不注入身份头。
- **位置**：`backend/internal/api/runtimeapi/team_authorization.go`、`team_product_identity.go`、`frontend/src/api/runtime/shared.ts`。
- **影响**：Web 端 Team 的**全部**产品能力（定义、草稿、预检、运行、摘要）对本地用户完全不可用。
- **建议**：
  1. 本地 loopback 模式（`access/status` 的 `local:true`）提供显式、可审计的「本地身份」通道，并与远程模式区分，而不是复用一个不说人话的 401；
  2. 错误体带修复指引，例如 `hint: "set api_key_scopes via PUT /api/runtime/auth/policy, or enable jwt_claims"`；
  3. 面板在 401 时直接渲染「去配置」按钮，而不是只显示 `verified user and workspace identity are required`。

### P0-2 `team_spawn` 建得出、跑不动：AgentControl 未配置导致零 worker

- **现象**：`created_team=true`，`auto_started=true`，但任务永远 `ready`、`agents.total=0`、`team_events=0`、`latest_seq` 恒为 0。
- **根因**：`agent_control_store_path=""` ⇒ agents 源 `not_configured` ⇒ 编排器无执行者；`team_spawn` 只负责建记录 + 请求 lifecycle 同步，**不校验执行侧是否可用**。
- **证据**：`/api/runtime/health` → `team_tasks.ready=2, done=0`；`team_orchestrators.live_loops=1`；`sources.agents.status=unavailable`。
- **位置**：`backend/internal/toolbroker/broker.go:3520-3620`（spawn 分支）、`backend/internal/api/runtimeapi/handler.go:6320-6352`（broker 装配）、`internal/sessionruntime/paths.go:118-130`（store 路径解析）。
- **建议**：
  1. `team_spawn` 前做**执行侧预检**：agent_control store 不可用时，`preflight.status` 应为 `failed` 并**拒绝自动启动**，而不是 `not_run/unsupported` 后照样返回成功；
  2. `start_result.status` 增加 `blocked_no_executor` 之类可判别状态，别让 `lifecycle_sync_requested` 冒充「已开工」；
  3. 回执里显式写「本 team 存在内存存储、重启丢失」。

### P0-3 三处状态口径不一致（工具账本 / 运行态 / UI）

| 来源 | 同一批任务的描述 |
|---|---|
| `team_wait` 文本 | `2 pending, 0 terminal` |
| `/api/runtime/health` | `ready=2, pending=0, done=0` |
| UI 状态条 | 「托管中：2 个任务运行中（0 完成 / 0 异常）」 |

第三个是**事实错误**：`running=0`，没有任务在运行。用户看到「运行中」会一直等下去。
- **位置**：`frontend/src`（Runtime Teams / 会话状态条）、`broker.go` team_wait 文案。
- **建议**：统一以 `team_tasks` 的 `ready/pending/running` 为准；UI 只展示这三种真值，`ready` 不得显示为「运行中」。

### P0-4 Team store 落内存，且无任何提示

- **现象**：`team_store_path=""`；磁盘 `team_store.sqlite` 停在 11 月 06 日；今天创建的 team 全盘不可寻。
- **根因**：`file_defaults_enabled=false` + 空 Path ⇒ 内存 DSN（`sqlite_store.go:5628`）。这是为规避 health 死锁做的取舍。
- **影响**：重启丢团队、无法审计、无法跨进程协作、`team_store_active = "|"`（空 key）。
- **建议**：
  1. 为 Team/AgentControl 提供**独立于 `defaultPersistence`** 的显式路径（不进 CLI 锁竞争的目录，例如 `backend/data/runtime/team_store.sqlite`），并让 `refreshTeamStore` 采用它；
  2. 至少在 `/api/runtime/health` 与 UI 上标注「Team 存储：内存（重启丢失）」。

### P1-1 `team_wait` 只有超时语义，没有卡因诊断

- 两次共 180s，返回内容对「为什么没进展」零信息。
- **建议**：超时时附 `diagnostics: {ready, running, agents_available, executor_status}`，直接回答「有几个可执行 worker」。

### P1-2 产品 Run 能力大面积 `unsupported`

后端自报（`team_product_handlers.go`）：
- supported：`definition_read/update`、`run_draft_create/read/list`、`run_preflight`
- unsupported：`run_route_preview`、`run_event_cursor`、`run_history`、`run_retry`、`run_replan`、`run_pause`、`run_resume`、`run_cancel`、`worker_session_liveness`、`budget_hard_stop`、`event_stream`、`artifact_download`、`artifact_retention`、`attempt_lineage`

⇒ 无法暂停/恢复/取消/重跑，无法看单次尝试的血缘与产物。这与「Team 是一个产品级编排能力」的定位不匹配。

### P1-3 两套 Team 生命周期实现并存

- Chat 侧：`backend/cmd/aicli/commands/chat_team_lifecycle.go`（`desiredTeamIDs` 还会用 `teamBelongsToHostLead` 过滤）
- Web 侧：`backend/internal/api/runtimeapi/team_lifecycle.go`（`desiredTeamIDs` 只按 `status=active` 取，**没有** lead 过滤）

同一件事两条实现，语义已经分叉（本次 Chat 侧建 team、Web 侧跑 loop 的混合路径正好踩在中间）。建议收敛到一份共享 service。

### P2-1 TUI `/team` 子命令疑似未实现

方案文档里写了 `/team help|status|list`，但在 `chat_slash_command_catalog.go` 未找到注册。**未最终确认**，仅记录待查。

---

## 五、复现步骤（最小路径）

```bash
# 1) 确认运行态缺口（无需登录）
curl -s http://127.0.0.1:8101/api/runtime/health | jq '.execution_diagnostics, .session_persistence'
#   期望复现：team_tasks.ready>0 且 done=0；sources.agents.status=unavailable
#            team_store_path="" 且 agent_control_store_path=""

# 2) 确认 Web 产品面 401
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8101/api/runtime/teams
#   期望：401

# 3) 在 workspace 会话里让模型调用 team_spawn（auto_start=true, max_teammates=2）
#    再 team_wait(after_seq=0, timeout_ms=60000) 两次
#   期望：team_spawn 成功；team_wait 两次均 timed_out=true 且 latest_seq=0

# 4) 验证存储落内存
ls -l ~/.aicli/sessions/runtime/team_store.sqlite   # mtime 不会是今天
```

---

## 六、总体评价

Team 的**数据模型与工具面是完整的**（spawn/wait/send/mailbox/task_spec/report/block 齐备，定义与运行草稿也有），说明设计已经走到了可用的阶段。

但**端到端闭环断在两处**：一是 Web 侧被鉴权挡在门外（P0-1），二是就算从 Chat 侧绕过建了 team，执行侧没有 worker（P0-2），且底层存储是内存（P0-4）。三者叠加后，用户的实际体验是：

> 「点了创建，提示创建成功，然后永远什么都没有发生，而且重启后连创建记录都不见了。」

优先级建议：**P0-2 与 P0-4 是同一个根因的两面（store 路径为空），应合并成一个修复项**（给 Team/AgentControl 配独立显式路径 + spawn 前预检执行侧）；P0-1 是独立的鉴权产品化问题；P0-3 是纯前端口径修正，成本最低、收益立竿见影，可先做。

---

## 七、修复记录（2026-11-26，第二轮：用 MCP 修缺口）

> 本章记录针对第四节缺口清单的**实际改动**、**验证方式**与**剩余阻塞**。凡未取得证据的一律标「未验证」。
> 修复原则：不改鉴权/安全配置（P0-1 未获授权）、不擅自重启宿主进程、不动无关代码。

### 7.1 修复状态总览

| 编号 | 状态 | 一句话 |
|---|---|---|
| P0-2 | ✅ 已修（代码） | `team_spawn` 前先探执行侧，不可用即返回 `blocked_no_executor`，不再谎报 `auto_started` |
| P0-3 | ✅ 已修（前后端） | UI 不再把 `ready` 说成「运行中」；`team_wait` 摘要输出 `Task states: ready=N` 分档 |
| P0-4 | ⚠️ 部分修复 | 配置层已用显式路径且**隔离实例端到端验证成功**；health 新增可判别内存态标记；UI 提示未接（前端无 health 通路） |
| P0-1 | ⛔ 未修 | 属鉴权/安全配置，未获授权；且已证明与 store 配置无关（隔离实例同样 401） |
| P1-1 | ⚠️ 部分缓解 | `team_wait` 现给出任务状态分档，但仍未给 `agents_available` |
| P1-2 / P1-3 / P2-1 | ⛔ 未修 | 属能力实现/重构/待确认，超出「修缺口」合理范围 |

### 7.2 根因链（为什么 Team 建得出却跑不动）

按代码逐层确认，四个条件同时成立才导致「建队成功但零进展」：

1. **`team_spawn` 不校验执行侧**：只建记录 + 请求 lifecycle 同步，`preflight` 直接给 `not_run/unsupported`，`start_result` 仍是 `lifecycle_sync_requested`（`backend/internal/toolbroker/broker.go` spawn 分支）。
2. **`agent_control_store_path` 为空** ⇒ agents 源 `not_configured` ⇒ 编排器无可派发执行者（`backend/internal/api/runtimeapi/execution_diagnostics.go`，`h.agentControlAgentStore == nil` 判 `not_configured`）。
3. **store 路径为空时退化为内存库**：`resolveLazyDSN` 在 Path 与 DSN 皆空时生成 `file:team-store-<uuid>?mode=memory&cache=shared`（`backend/internal/team/sqlite_store.go`）。
4. **server 模式下默认不落盘是既定设计**，不能靠翻转默认值修：`ShouldUseFileDefaults` 需 `sessionRuntime.defaultPersistence=file` 才启用 file defaults（`backend/internal/sessionruntime/paths.go`），而 `backend/configs/runtime.yaml` 明确要求 `defaultPersistence: memory`（否则落到 `…\sessions\runtime\*.sqlite` 会被 aicli CLI 持锁，触发 health `busy_timeout` 死锁）。

⇒ 因此修复方向定为**显式 storePath**，而非改默认值。

> **已否决的方案（勿重复尝试）**：把 server 模式默认改成落盘。`paths_test.go` 的 `TestApplyDefaultsServerKeepsMemoryByDefault` 与 `TestLeaseStorePathIsSharedEvenWhenRuntimePersistenceDiffers` 已固化「server 默认内存」契约，且 `configs/runtime.yaml` 注释说明这是为规避 CLI 锁冲突。

### 7.3 配置修复：给 Team / AgentControl 配显式独立路径

**改了什么**：`~/.aicli/runtime.yaml` 追加 `team.storePath` 与 `agentControl.storePath`，指向服务自有的 `~/.aicli/data/runtime/`（避开 aicli CLI 持锁的 `sessions/runtime/`）。
**备份**：`~/.aicli/runtime.yaml.bak.20261126`（修复前 298 B）。

**为什么必须显式配置**：`ResolvePaths` 只要 `storePath` 非空就生效，与 `fileDefaults` 开关无关——这一点是绕过第 4 条设计的唯一干净入口。

**关键约束（实测确认）**：**该配置无法热生效，必须重启宿主进程**。依据：
- `ReloadRuntimeTeams` 读的是 `h.runtimeConfig`（启动期内存快照），不重读磁盘（`backend/internal/api/runtimeapi/handler.go`）；
- `refreshTeamStore` 只在 `configKey` 变化时重建 store，key 同样来自传入的内存 config；
- `LoadGlobalRuntimeConfigDocument()` 的调用点仅 `cmd/runtime-server/main.go` 与 workspace shell 路径；
- 全仓库 backend 内无 `SIGHUP`/`SIGUSR` 重载信号（仅 `cmd/aicli` 有 SIGUSR2）；
- 配置写入路由中 `team`/`agentControl` 在 `topLevelConfigPath` 被判 `inactive`，`PUT /api/runtime/config/document` 不会应用这两个段。

#### 隔离实例端到端验证（正面证据）

为避免重启主服务（`:8101`），另起一个隔离实例验证配置本身是否成立：

```bash
cd backend
./runtime-server.exe serve --listen 127.0.0.1:8199 --pid-file ./logs/runtime-server-probe.pid
curl -s http://127.0.0.1:8199/api/runtime/health -o h8199.json
```

`h8199.json` 结果（注意字段在 `runtime.session_persistence` 与 `runtime.execution_diagnostics` 下，**不在顶层**）：

| 字段 | 值 | 含义 |
|---|---|---|
| `runtime.session_persistence.team_store_path` | `…\.aicli\data\runtime\team_store.sqlite` | store 路径已生效、非空 |
| `runtime.session_persistence.agent_control_store_path` | `…\.aicli\data\runtime\agent_control.sqlite` | 同上 |
| `runtime.execution_diagnostics.sources.agents` | `{"authority":"agent_control_registry_store","degraded":false,"status":"ok"}` | **agents 源已从 `not_configured` 恢复为 ok** |
| `runtime.execution_diagnostics.sources.teams` | `{"authority":"team_store","degraded":false,"status":"ok"}` | team 源 ok |
| `runtime.execution_diagnostics.counts.agents` | `{active:177, closed:47, total:224, unknown:0}` | 注册表确实读到了 agent |
| `runtime.execution_diagnostics.counts.team_tasks` | 全 0 | 新库，尚无用例 |

磁盘侧：`~/.aicli/data/runtime/` 新增 `agent_control_agents.sqlite`（315392 B，含 `-shm`/`-wal`）。

⇒ **结论：配置层修复成立，并已被端到端证明。** `:8101` 因未重启仍为旧状态（见 7.6）。

**同一次探测的附带结论**：`:8199` 的 `/api/runtime/teams`、`/api/runtime/teams/summary` **依旧 401**，`auth/access/status` 与 `:8101` 完全一致（`{authenticated:true,configured:false,local:true,required:false}`）。
⇒ **P0-1 与 store 配置无关，是一个独立缺口**，改 store 不会顺带修掉它。

### 7.4 P0-2 修复：`team_spawn` 先探执行侧，拒绝谎报开工

**改动**

| 文件 | 改动 |
|---|---|
| `backend/internal/toolbroker/types.go` | 新增 `ExecutorAvailability{Durable, RegistryAvailable, Reason}` 与 `Ready()` / `ReasonText()` / `NextAction(fallsBack)` |
| `backend/internal/toolbroker/broker.go` | `Broker` 新增 `ExecutorProbe func() ExecutorAvailability`；spawn 分支先探执行侧：不可用 → `start_result.status="blocked_no_executor"` + `next_action`；可用但无 lifecycle host → `unavailable`；可用且有 host → `lifecycle_sync_requested`（原路径不变） |
| `backend/internal/toolbroker/cache_safe_summary.go` | spawn 摘要新增 `blocked_no_executor` 文案与 `Next action:` 行 |
| `backend/internal/api/runtimeapi/handler.go` | 接线 `broker.ExecutorProbe = h.teamExecutorAvailability`；实现 `teamExecutorAvailability()`（每次 spawn 重新评估：`ResolvePaths` 判 durable + `agentControlAgentStore != nil` 判 registry）与 `memoryStoreReason()` |

**语义变化**：执行侧不可用时，`preflight` 由 `not_run/unsupported` 升级为 `failed/executor_availability` 并带具体原因；`auto_started` 不再为真。
`ExecutorProbe` 为 nil 时保持旧行为，因此不影响其他调用方。

**验证**：`go build ./...` 通过；`go test ./internal/toolbroker/ -count=1` **ok（29.882s）**，含 spawn 摘要、cache-safe summary、`team_wait` 全部分支。

### 7.5 P0-3 修复：三处口径统一到 `team_tasks` 真值

先纠正上一轮的候选误判：**`frontend/src/runtime-teams/runtime-team-details-panel/team-snapshot.tsx` 是正确的**（`ready`→「待命」、`running`→「运行中」分列），不是错误源。
真正的错误源是**会话上沿状态条**：它把子代理身份行的 active 计数说成「N 个任务运行中」。

| 文件 | 改动 |
|---|---|
| `frontend/src/i18n/resources/zh-CN/workspace/base.ts` | `parkedTurn.tasks` → 「托管中：{{running}} 个子代理在跑（{{completed}} 完成 / {{failed}} 异常）」+ 口径注释 |
| `frontend/src/i18n/resources/en-US/workspace/base.ts` | 同步英文 `Parked: {{running}} sub-agent(s) running (…)` |
| `frontend/src/components/workspace/session-agents-panel-shared.ts` | 给 `projectParkedTurnTaskCounts` 补注释，明确其**不是** `team_tasks` 权威计数（无逻辑改动） |
| `frontend/src/components/workspace/session-mode-banner.test.tsx` | 断言改为新文案 + `not.toContain("任务运行中")` |
| `backend/internal/toolbroker/cache_safe_summary.go` | 新增 `teamTaskStateBreakdown()`，按 `ready/running/pending/blocked/done/failed/cancelled` 分档（仅打印非零）；`team_wait` 摘要先输出 `Task states: ready=2.`，再保留原 `Task ledger: N rows, N pending, N terminal.` |
| `backend/internal/toolbroker/broker_team_test.go` | 新增 `TestWaitTeamCacheSafeSummaryReportsReadyTasksAsReady`（断言含 `ready=2`、**不含** `running=`）、`TestWaitTeamCacheSafeSummaryOmitsEmptyStateBreakdown` |

**验证**：
- `npx vitest run session-mode-banner.test.tsx session-agents-panel-shared.test.ts` → **2 files / 53 tests passed**；
- `go test -run TestWaitTeamCacheSafeSummary ./internal/toolbroker/` → ok；
- 全包 `go test ./internal/toolbroker/ -count=1` → ok。

**效果**：`ready=2` 现在在两条链路上都表述为「待命/ready」，不会再出现「2 个任务运行中」这种与 `running=0` 相矛盾的说法。

### 7.6 P0-4 修复：可判别的内存态标记 + 显式路径

| 文件 | 改动 |
|---|---|
| `backend/internal/api/runtimeapi/handler.go` | `sessionPersistenceSnapshot()` 新增可判别布尔 `team_store_in_memory`、`agent_control_store_in_memory`；新增 helper `teamStoreRunsInMemory` / `agentControlStoreRunsInMemory`（路径空且 config DSN 空 → true） |
| `backend/internal/api/runtimeapi/handler_session_persistence_test.go` | 新增 `TestSessionPersistenceSnapshotFlagsInMemoryTeamStores`、`TestSessionPersistenceSnapshotExplicitTeamPathClearsInMemoryFlag`；既有测试补两条 `false` 断言 |

**验证**：
- `go test -run "SessionPersistenceSnapshot|RuntimeStatusSnapshotIncludesSessionPersistence" ./internal/api/runtimeapi/` → ok；
- 全包 `go test ./internal/api/runtimeapi/ -count=1` → **ok（315.877s）**；
- `go test ./internal/sessionruntime/ ./internal/team/ -count=1` → 均 ok。

**明确未做**：前端渲染「Team 存储：内存（重启丢失）」提示。原因：`grep "runtime/health|runtimeHealth|session_persistence" frontend/src` **零命中**，前端当前没有 health 数据通路，接入需新增 API 层与状态管理，成本高于本次收益。已在 health 侧提供可判别字段，供后续 UI 直接消费。

### 7.7 仍需处理（本轮未解决的阻塞）

1. **重启 `:8101` 才能让配置生效**（唯一路径）。需先 `go build -o runtime-server.exe ./cmd/runtime-server` 更新二进制，再重启进程；会中断当前会话，**未获授权未执行**。
   重启后应按此清单核验：`team_store_path` / `agent_control_store_path` 非空、`team_store_in_memory=false`、`sources.agents.status=ok`、`counts.agents.total>0`，然后在会话内重跑 `team_spawn` + `team_wait` 观察 `latest_seq>0` / `done>0`。
2. **worker 派发链路未验证**：隔离实例无 orchestrator 触发，`team_tasks` 与 `team_orchestrators` 计数全 0，只证明了「store 可读写、注册表可读」，**未**证明「任务真的会被 worker 领走并执行到 done」。
3. **`team_store.sqlite` 落盘未直接观测**：`ls` 只见 `agent_control_agents.sqlite`（team 侧尚无写入触发）。
4. **P0-1（鉴权）需授权**：`api_key_scopes` / JWT / 本地身份通道三种方案涉及安全策略，未确认前不动。
5. **前端文案改动未目视验证**：`:5193` 运行中可能已热更新，但未在页面确认实际渲染。

### 7.8 本轮验证命令汇总

```bash
# 后端
cd backend && go build ./...                                   # BUILD_OK
go test ./internal/toolbroker/ -count=1                        # ok 29.882s
go test ./internal/api/runtimeapi/ -count=1                    # ok 315.877s
go test ./internal/sessionruntime/ ./internal/team/ -count=1    # ok 0.480s / 6.425s

# 前端
cd frontend && npx vitest run session-mode-banner.test.tsx session-agents-panel-shared.test.ts
# 2 files / 53 tests passed
```

**改动文件清单**（10 个，均未提交）：前端 4（i18n zh/en、panel-shared、banner 测试）、后端 6（`toolbroker/types.go`、`broker.go`、`cache_safe_summary.go`、`broker_team_test.go`、`runtimeapi/handler.go`、`handler_session_persistence_test.go`）。

> **披露**：`git status` 显示工作区存在大量与本任务无关的既有 `M` 改动（`backend/configs/runtime.yaml`、`chat_*`、`memory_*` 等）。本次仅在上述 10 个文件内做定点追加，未回滚、未重排任何既有改动；`runtimeapi/handler.go` 等文件在本轮之前已处于 `M` 状态，其 diff 含他人/前序改动，评审时需按 hunk 区分。

---

## 八、鉴权死锁修复记录（`verified user and workspace identity are required`）

### 8.1 报错原文

```
HTTP 401
{"code":"TEAM_PRODUCT_UNAUTHENTICATED",
 "error":{"category":"authorization",
          "message":"verified user and workspace identity are required",
          "request_id":"459b1570-e31a-4637-88b4-c45f61261035",
          "retryable":false}}
```

`request_id` 每次请求都不同（观测到 `0609ee23…`、`63c59c24…`、`9e00030e…`、`f6c978aa…`），**不是稳定标识**，排查时不能拿它做关联键。

### 8.2 根因（两条，叠加）

1. **运行的不是新二进制**。磁盘 `backend/runtime-server.exe` 已是修复版（74174976 B，`sha256=1f82ffb844a970d42f9d8c747a3bc4fb4b25fde28dc19c0e636a11725e8ad8f7`，与 `runtime-server-new.exe` 一致），但 `:8101` 上跑的进程 CreationDate 为 19:15:22，早于 exe 的 20:03:30 落盘时间，即**内存里是旧映像**。用户所说「已重启」重启的是旧文件。
2. **`api_key_scopes` 被前序探针写脏**。`/auth/policy` 一旦存在任一 `api_key_scope`，`teamIdentitySourceConfigured()` 即返回 true，本地回退分支被跳过，loopback 也不再自动注入主身份。清理后 `api_key_scope_count:0`，回退恢复。

### 8.3 修复点（代码层，已存在，本轮确认无需再改）

- `internal/api/runtimeapi/team_authorization.go` L59–75：`isDirectLoopbackRequest(r) && !teamIdentitySourceConfigured(...)` → 注入固定 `local-user` / `local-workspace` 主身份，并置 `legacyTeamLocalModeContextKey`。
- `internal/api/runtimeapi/team_product_handlers.go` L472–497：`requireTeamProductIdentity` 走同一 `localSingleUserTeamIdentityAllowed` 回退；L499+ 的 401 响应会追加可操作提示后缀——**有无该后缀是新旧二进制的最快判别法**。
- 判定边界：仅 **direct loopback**（`isLoopbackIP(RemoteAddr host)`）放行；带 `X-Forwarded-For` 或非 loopback 源**仍然 fail-closed**。这是有意设计，不是缺口。

### 8.4 验证证据（本轮）

| 项 | 结果 |
|---|---|
| 鉴权单测 `go test ./internal/api/runtimeapi/ -run 'TestLegacyTeam\|TestTeamIdentitySource\|TestLocalSingleUser'` | 全 PASS（含 loopback 建队、remote 仍 fail-closed、product 路由接受本地主身份三子用例） |
| 隔离探针 `:8211`（同一新 exe，同 config） | `teams` / `team-definitions` / `team-runs` / `teams/summary` **全部 200** |
| 正式端口 `:8101`（用户重启后，pid 7840） | 同上四路由 **全部 200**；浏览器直开 `/api/runtime/teams` 渲染出正常 JSON（含 `capabilities`、`compatibility_mode:"legacy_team_view"`），**不再是 401** |
| `/auth/policy` | `enabled:true`、`jwt_claims_enabled:false`、`jwt_secret_configured:false`、`api_key_scope_count:0`、`admin_roles:null` |
| `/auth/access/status` | `{"authenticated":true,"configured":false,"local":true,"required":false}` |

**结论：401 已闭环。** 复现条件若再次出现，按此顺序查：① `:8101` 进程启动时间是否晚于 exe mtime；② `/auth/policy` 的 `api_key_scope_count` 是否被非零污染；③ 报错体末尾有无 remediation 提示（判断新旧二进制）。

### 8.5 重启方式的两个坑（运维须知）

- `Start-Process -PassThru -WindowStyle Hidden` 起的新进程会被作业收尾器连带杀掉（日志 `descendants kept the output pipe open… process tree was terminated`），表现为「启动成功但端口无监听」。**不要用这种方式托管常驻服务。**
- 该端口当前由某个后台 job 持有；job 被回收则正式端口掉线。生产部署应改为独立 detached 进程 / Windows 服务 / NSSM 托管。

---

## 九、本轮 Team 功能复测结果

测试统一走 `http://127.0.0.1:8101/api/runtime`，全部为 loopback 直连。

### 9.1 通过项

| 能力 | 证据 |
|---|---|
| 建队 | `POST /teams {"id":"v3-210251","strategy":"parallel-fanout","max_teammates":2,"auto_start":true}` → **201**，`workspace_id:"local-workspace"`，`status:"active"` |
| 加成员 | `POST /teams/{id}/teammates` ×2 → **200 / 200** |
| 建任务 | `POST /teams/{id}/tasks` → **201**，`goal` 保留、`status` 生效 |
| 依赖写入 | `POST /teams/{id}/tasks/b/dependencies {"depends_on_id":"a"}` → **200**；`GET …/b/dependencies` → `{"count":1,"dependencies":["a"]}` |
| **依赖阻塞语义** | 干净团队 `dep3-210409`（`auto_start:false`）：建 `a`(ready)、`b`(pending)，`b→a` 依赖后列表仍为 `a ready / b pending`；`POST .../tasks/a/outcome {"task_status":"done"}` → **200**，随后列表变为 **`a done / b ready`**（自动解锁）。**本轮首次取得干净的阻塞→释放证据** |
| definition | `POST /team-definitions`（含 `members`/`tasks`）→ **201** |
| run 草稿 | `POST /team-runs`（带 `goal` + `Idempotency-Key` + `expected_definition_version`）→ **201**，`status:"draft"`，`owner_id:"local-user"`，`workspace_id:"local-workspace"` |
| preflight | `GET /team-runs/{id}/preflight` → **200**，`{"ready":true,"blocker_count":0,"status":"draft"}` |
| start | `POST /team-runs/{id}/start` → `operation.status:"completed"`，run 转 `active/running` |
| **端到端真跑** | `trun_484c3d6986ad47c3a7c0424a1e01c095`（成员 session = 真实 `session_20261125173744_sDV7dpSX`，任务目标「Reply with the single word OK. Do not use tools.」）→ run 最终 **`done` / `terminal` / `summary_state:"ready"`**，legacy task **`done`**，`summary:"OK"`。**这是首个完整走通「definition → run → start → worker 执行 → 结果回写」的案例** |
| GAP-A（跨团队同名 task 覆盖） | **已修复**：`gapA-r2-205826` 与 `gapA2-r2-205844` 各建 `task-1` 均 201，互不覆盖，ID 互异 |

### 9.2 仍存在的缺口

**GAP-B｜teammate ID 跨团队静默迁移（数据完整性，P0）**

`gb1-210448` 加 `dup-worker` → 200；`gb2-210448` 加同名 `dup-worker` → **也是 200（不报冲突）**；随后 `GET /teams/gb1-210448/teammates` → **`count:0`**，`gb2-210448` → `count:1`。响应体中 `created_at` 保持首次时间、`updated_at` 刷新，符合 `ON CONFLICT(id) DO UPDATE SET team_id=excluded.team_id` 的行为。

- 位置：`internal/team/sqlite_store.go` L551–563。
- 影响：**A 团队的成员被 B 团队静默夺走，A 无任何报错**，多团队共存场景下会丢成员。
- 建议：改 `ON CONFLICT(id) DO NOTHING` 并返回 409 `teammate_exists`，或把主键改为 `(team_id, id)`。**注意与 GAP-A 对齐**：任务侧已按团队隔离，成员侧未同步，属于同一类问题的遗漏面。

**GAP-C｜preflight 不校验成员 session 是否存在（P1）**

definition 成员 `session_id:"sess-does-not-exist-xyz"`，preflight 返回 `ready:true / blocker_count:0`；直到 `start` 之后才在任务上暴露 `[SESSION_NOT_FOUND] session not found: sess-does-not-exist-xyz`，run 直接 `failed/terminal`。

- 自证性证据：`/team-runs` 能力表自己声明 `"worker_session_liveness":"unsupported"`。
- 影响：preflight 的语义承诺（「ready 即可 start」）不成立，用户会在不可回退的地方（已消耗一次 run）才拿到失败。
- 建议：preflight 增加 `teammate_session_missing` blocker；或在 start 前置校验并返回 400 而非消耗 run。

**GAP-D｜任务列表不返回依赖字段（契约，P2）**

`GET /teams/{id}/tasks` 返回的对象里没有 `depends_on` / `dependencies` 字段（本轮实测恒为 `None`），依赖关系只能逐个调 `GET /teams/{id}/tasks/{tid}/dependencies` 才能拿到。缺失字段名不在错误提示中出现，属静默缺失，集成方极易误判「依赖没写进去」。

**GAP-E｜`auto_start:true` 时同 session 多任务互相踩（P1）**

`v3-210251`（`auto_start:true`，两个成员复用同一 session）下，任务 `tb-210251` 直接 `failed`，`summary:"session is busy (running)"`，而 `ta-210251` 处于 `running`。

- 这不是纯环境问题：引擎允许把多个任务派到同一 session，再由 session 侧拒绝，失败面暴露在任务上而非建队/派发前。
- 建议：建队或 preflight 阶段检测「同一 session 被多个 member/task 引用」并给 warning，或在文档中明确「一个 session 同时只能跑一个任务」。

**GAP-F｜run 事件流未实现（P2）**

`GET /team-runs/{id}/events?limit=20` → **`404 page not found`**（纯文本，非 JSON 错误体）。能力表亦声明 `"event_stream":"unsupported"`、`"run_event_cursor":"unsupported"`。缺事件流意味着外部无法观察 run 内部进度，只能轮询 `run.status` + legacy team 的 tasks。

### 9.3 契约补充（接口字段名，踩坑后确认）

| 场景 | 必须这样写 | 写错的后果 |
|---|---|---|
| 加依赖 | `{"depends_on_id":"..."}` | 若写 `depends_on` 则无效/400 |
| 回写任务结果 | `{"task_status":"done","summary":"..."}` | 写 `status` 无效 |
| 建 team definition | `config` 必须非空，成员/任务放在 `config.members` / `config.tasks` | 空 config 报错 |
| 建 run | body **必须含 `goal`**（≤16384 B），并带 `Idempotency-Key` 与 `expected_definition_version` | 缺 goal → 400 `invalid team product resource: goal is required and must be at most 16384 bytes`；缺幂等键 → 400 `Idempotency-Key header is required` |
| start | 必须带 `Idempotency-Key`，body `{"expected_version":N}` | 缺幂等键 → 400 |

### 9.4 环境侧观察（非产品缺陷，但影响可演示性）

- `/health`：`healthy:false`，`degraded_providers:45` / `unhealthy_providers:45`；默认 provider `workbuddy`（`127.0.0.1:7863`）connection refused。
- 但 `magpie*` / `deepseek*` / `modelscope` / `nvidia` / `mimo_anthropic` / `sensenova` / `mdkj_open*` / `axion_*` 可用——**端到端成功正是靠这些健康 provider 跑通的**，说明「run 跑不动」不能一律归因于产品。
- `sources.agents:{"authority":"agent_control_registry_store","degraded":true,"error":"not_configured"}`，`agent_control_store_in_memory:true`。任务持久化语义仍受此影响。

### 9.5 本轮未覆盖

- 前端 Team 面板未在浏览器中取得「可用」结论（访问 `/workspace?team_view=teams` 被重定向到 `/workspace/chats/new`，未渲染面板；可能与无 team 数据/挂载点有关，不能据此断言不可用）。
- `run_cancel` / `run_pause` / `run_resume` / `run_retry` / `artifact_*` 全部 `unsupported`，未测。
- `runtimeapi` 全包回归本轮未重跑（上一轮耗时约 316s）。

### 9.6 本轮新增测试数据（待清理）

teams：`v3-210251`、`dep3-210409`、`gb1-210448`、`gb2-210448`、`teamrun_trun_9b8a66a6ca954f719636992028ededb4`、`teamrun_trun_484c3d6986ad47c3a7c0424a1e01c095`；
definitions：`tdef_5c31e39922c74d4a9b470ec18ee39ad8`、`tdef_d7751b0d29764407918db46a50508963`；
runs：`trun_9b8a66a6ca954f719636992028ededb4`、`trun_484c3d6986ad47c3a7c0424a1e01c095`；
另含上一轮遗留 `verify-r2-205753`、`gapA-r2-205826`、`gapA2-r2-205844`、`gapB1-r2-205923`、`gapB2-r2-205923` 等。

### 9.7 清理能力缺口（GAP-G，P2）

清理本轮测试数据时发现：**只有 team 支持删除，definition 与 run 没有任何删除端点。**

| 资源 | DELETE 结果 |
|---|---|
| `DELETE /teams/{id}` | **200**（9 个 team 全部删除成功） |
| `DELETE /teams/teamrun_trun_*`（run 派生的 legacy team） | **200** |
| `DELETE /team-runs/{id}` | **404 `page not found`**（纯文本，非 JSON 错误体） |
| `DELETE /team-definitions/{id}` | **404 `page not found`** |

后果：建过的 definition / run **永久残留**，只能直接改 `team_store.sqlite` 或等库被重建。反复调试会在 `/team-runs`、`/team-definitions` 里堆积只能看不能删的记录；由于 team 已删而 run 仍在，还会产生「run 指向不存在的 legacy team」的悬空引用。

建议：补 `DELETE /team-runs/{id}`（限 draft/terminal 态）与 `DELETE /team-definitions/{id}`（无活跃 run 引用时）；或在文档明确「仅 team 可删，run/definition 不提供删除」。

## 十、缺口修复记录（第三轮：用 MCP 修复 + 浏览器复验）

> 环境：Windows + git-bash，仓库 `/e/projects/ai/ai-agent-runtime`，日期 2026-11-26。
> 后端 `:8101`（`backend/runtime-server.exe`），前端 vite `:5193`（proxy → 8101），团队库 `~/.aicli/data/runtime/team_store.sqlite`。

### 10.1 已修复并验证

| 缺口 | 原问题 | 修复位置 | 验证证据 |
|---|---|---|---|
| GAP-A | 跨团队同名 task 互相覆盖 | `internal/team` 任务键改为 `(team_id, task_id)` 复合语义 | 单测 + 探针实测 |
| GAP-B | teammate ID 跨团队静默迁移 | 新增 `internal/team/teammate_conflict.go`，冲突时返回 `VALIDATION_FAILED`(409) | `teammate_conflict_test.go`；API 实测 409 |
| GAP-C | 绑定已死 session 的 teammate 仍被判 ready，start 时才炸 | 新增 `team_run_session_liveness.go`（`SetTeamRunSessionLiveness` + `applySessionLivenessFindings`），preflight/start 均注入 | preflight 返回 `ready=false, blockers=2`（含 `teammate_session_missing`）；start 返回 409 `TEAM_RUN_PREFLIGHT_BLOCKED`，run 仍为 `draft/v1`；真实 session 非回归 `ready=true, blockers=0` |
| GAP-D | 任务列表默认不返回依赖 | `parseOptionalBoolDefault` + `include_dependencies` 默认 `true` | `GET /teams/{id}/tasks` 默认带依赖 |
| GAP-G | definition / run 无删除端点（9.7） | 新增 `team_product_delete_handlers.go`（`DeleteTeamDefinition` / `DeleteTeamRun`）+ `product_resources_delete.go`（`ArchiveTeamDefinition` / `DeleteTeamRunDraft` / `ErrTeamRunNotDeletable`） | `DELETE` draft run → 200 `{"deleted":true}`，再 GET → 404；`DELETE` definition → 200 `{"archived":true}`；`DELETE` active run → 409 `TEAM_RUN_NOT_DELETABLE` |
| GAP-H | 能力表把 `worker_session_liveness` 硬编码为 `unsupported` | 新增 `team_run_session_liveness_reporter.go`（`TeamRunSessionLivenessReporter` + `SQLiteStore.TeamRunSessionLivenessEnabled()`）；`team_product_handlers.go` 改为 `teamRunSessionLivenessCapability(store)` 动态判定 | `GET /api/runtime/team-definitions` 实测 `worker_session_liveness = supported` |

**环境/鉴权侧**：`verified user and workspace identity are required (request_id: 459b1570-…)` 的 401 已闭环（根因为旧映像 + `api_key_scopes` 脏数据；换新 exe + 清理 scope 后同一请求成功，端到端跑通 `trun_484c3d6986ad47c3a7c0424a1e01c095` → `done/terminal`，summary `"OK"`）。详见第八章。

### 10.2 本轮（第四轮）新修复

**GAP-I｜团队视图把「该 legacy 团队不可受控启动」误述为「此 Runtime 不支持」（P2，已修）**

现象：团队详情页同时出现 `Runtime 兼容模式：legacy_team_view` 与 `此 Runtime 不支持受控启动 Team`，而同实例 `GET /api/runtime/team-definitions` 明确 `run_start = supported`。文案把「团队级别的 legacy 兼容限制」说成「实例能力缺失」，与能力表自相矛盾（与 GAP-H 同类：能力/状态报告不真实）。

修复：`frontend/src/i18n/resources/{zh-CN,en-US}/workspace/panels-teams-panels.ts` 的 `controlledStartUnsupported` 改为明确区分层级，并给出下一步操作（在「运行」视图创建新 Run 再启动）。

**GAP-J｜无任务的 Team 总结断言 `completed`（P2，已修）**

现象：legacy FAILED 团队详情显示 `Team <id> completed. No task summary available.`，对一个失败团队断言「完成」，语义误导。

修复：`backend/internal/team/lead_planner.go` 的 `buildSummaryFallback` 在 `tasks` 为空时不再断言 `completed`，改为 `Team <id> finished, but no task summary is available (no tasks were recorded).`（只陈述事实，不推断成功状态）。

**GAP-K｜URL 携带不存在的 `team_run_id` 时报错而非回退（P2，已修）**

现象：从「团队」视图切到「运行」视图时，URL 的 `team_run_id` 仍是 legacy run id，`GET /api/runtime/team-runs/{id}` 返回 404，前端渲染 `无法从 Runtime 加载 Run …: Team Run not found` + `重试 Run 列表`，而不是静默清空选择。

修复：`frontend/src/components/workspace/runtime-teams/runtime-team-runs-view.tsx` 在 `getRuntimeTeamRun` 的 catch 中识别 `RuntimeApiError` 的 `404 / 410`，静默 `selectRun("", true)` 回退到列表首项；其余错误仍按原逻辑展示可重试错误。

**GAP-L｜弹出面板按 Esc 会连带关闭外层团队对话框（P1，UI，已修）**

现象：打开「查看 N 条发现」弹出面板后按 Esc，浮层与整个 `RuntimeTeamsDialog` 一起关闭。根因：`PopoverPanel` 在 `document` 上以**冒泡阶段**监听 `keydown`，而 `RuntimeTeamsDialog` 在 `window` 上监听冒泡；事件先冒泡到 `document` 再 `window`，两边都执行 `onClose()`。

修复：`frontend/src/components/ui/popover-panel.tsx` 改为**捕获阶段**监听（`addEventListener("keydown", handleKeyDown, true)`），并在命中 Esc 时 `preventDefault()` + `stopPropagation()`——浮层是最上层，Esc 由它优先消费，不再冒泡到外层 Dialog。

**验证（浏览器实测，`:5193` + `:8101`）**：打开 `RuntimeTeamsDialog` → 「运行」视图 → 选中 draft run `trun_3466a617163f4f12aedf8ff7aa2df72a` → 点「查看 1 条发现」→ 浮层出现 → 按 Esc → **浮层关闭，`团队详情` 对话框仍在**（`heading "团队详情"` 与 `关闭运行团队详情` 仍在快照中，`查看 1 条发现` 触发器 `expanded="false"`）。

### 10.3 仍未修复（保留缺口）

| 缺口 | 状态 | 说明 |
|---|---|---|
| GAP-E | 未修 | `auto_start:true` 下同 session 多任务报 `session is busy (running)`；建议 preflight 阶段给 warning 或在文档明确「一个 session 同时只能跑一个任务」 |
| GAP-F | 未修 | `GET /team-runs/{id}/events` 仍 `unsupported`/404，外部只能轮询 run 状态；也是会话页「连接中断/运行时降级」banner 的可能诱因之一（未定位） |
| GAP-9.x | 未修 | `run_cancel` / `run_pause` / `run_resume` / `run_retry` / `replan` / `artifact_*` / `budget_hard_stop` / `attempt_lineage` 全部 `unsupported` |

### 10.4 回归与静态检查（本轮）

| 检查 | 命令 | 结果 |
|---|---|---|
| 后端格式 | `gofmt -l internal/team/lead_planner.go` | 无输出 |
| 后端编译 | `go build ./internal/...` | EXIT 0 |
| 前端类型 | `npx tsc --noEmit` | EXIT 0 |
| 前端单测 | `npx vitest run src/components/workspace/runtime-teams` | 13 文件 / 78 测试全通过 |

未跑：`go test ./internal/api/runtimeapi/` 全包（历史约 316s，存在并发争用用例），属于剩余验证空白。

## 十一、Team 功能 UI/UX 优化与弹出面板改造

### 11.1 设计目标

1. **结论优先**：进入 Run 详情先看到「能不能启动」，而不是先读一堆字段。
2. **不打断主流程**：明细（finding 列表、修复建议）按需展开，用锚定弹出面板而不是新开模态框或整页跳转。
3. **状态诚实**：阻塞项、能力缺失、legacy 兼容限制各自说清层级，不互相冒充。

### 11.2 具体改造

| 改造 | 文件 | 说明 |
|---|---|---|
| 动作栏上移到详情顶部 | `runtime-team-runs-view.tsx`（`RunActionBar`） | 「启动 Run / 刷新 Run」置于标题下方首屏；禁用时通过 `title` 给出原因，并在动作栏下方常驻一行状态提示（如 `仍有 1 个预检阻塞项，启动保持禁用。`），避免用户猜测为什么点不动 |
| 预检结论摘要行 | `runtime-team-runs-view.tsx`（`RunPreflightSummary`） | 一行给出结论（`启动已阻塞` / 可启动）+ `N 个阻塞项 · M 个警告 · K 条信息` + 「查看 N 条发现」触发器 + 「首个阻塞项：…」摘要 |
| 发现明细入弹出面板 | `runtime-team-runs-view.tsx` + `components/ui/popover-panel.tsx` | 详情默认不再铺满屏；点「查看 N 条发现」在触发器下方（`side="bottom"`，width 420，`maxHeight` 460 内滚动）弹出 `role="dialog" aria-labelledby="team-run-preflight-details-title"`，含阻塞项 code、对象、message、remediation |
| 通用锚定浮层组件 | `components/ui/popover-panel.tsx` | portal 渲染 + `resolvePopoverPosition` 定点；Esc 与外部点击关闭；`useFocusRestore` 关闭后焦点回触发器；`resize` / 捕获阶段 `scroll` 重定位；`aria-modal="false"`（非模态，不锁滚动） |
| liveness 警告条件收紧 | `runtime-team-runs-view.tsx` | 仅当 `worker_session_liveness === "unsupported"` 时才提示存活探测不可用（配合 GAP-H 修复，避免能力已支持还告警） |
| 文案层级纠正 | i18n `panels-teams-panels.ts` | GAP-I/J 文案修正；新增 7 个键：`preflightShowDetails`、`preflightFirstBlocker`、`preflightDetailsTitle`、`preflightDetailsHint`、`preflightDetailsClose`、`startBlockedByFindings`、`startBlockedByPreflightError` |

### 11.3 浏览器实测验收结果（`:5193`，真实 `:8101` 数据）

测试对象：definition `tdef_beb2309ffa0d49c2b3293a83c6d44848`（`ui-verify-8101`，member `w1` 绑定不存在的 `sess-gone-xyz`）+ draft run `trun_3466a617163f4f12aedf8ff7aa2df72a`。

| 验收点 | 结果 | 证据 |
|---|---|---|
| 入口可达 | ✅ | 侧边栏「运行时概览」→「打开运行时团队详情」打开 `RuntimeTeamsDialog`（**注意：直接访问 `?team_view=*` 不渲染面板**，URL 只控制对话框内部 tab/选中项） |
| 动作栏在详情顶部 | ✅ | 快照顺序：`独立 TEAM RUN 监控` → 标题 → `启动 Run`(disabled) / `刷新 Run` → 状态行 → 字段区 |
| 启动按钮禁用 + 原因 | ✅ | `button "启动 Run" disabled` + `仍有 1 个预检阻塞项，启动保持禁用。` |
| 预检摘要行 | ✅ | `启动已阻塞` + `1 个阻塞项，0 个警告，0 条信息` + `button "查看 1 条发现" hasPopup="dialog"` + `首个阻塞项：The teammate is bound to a runtime session that does not exist: sess-gone-xyz` |
| 弹出面板内容 | ✅ | `dialog "预检发现"`：`TEAMMATE_SESSION_MISSING`、`队友：mate_1036b397f893cc7ec4c6e4415d880e02`、message、`Bind the teammate to an existing runtime session before starting the Run.` |
| 浮层视觉锚定 | ✅ | 截图确认浮层贴合在触发器下方、不遮挡标题与动作栏、面板内可滚动 |
| Esc 只关浮层 | ✅（修复后） | 修复前 Esc 连同 `RuntimeTeamsDialog` 一起关闭；修复后浮层关闭而 `团队详情` heading 与关闭按钮仍在 |
| 无 liveness 误报 | ✅ | 因 `worker_session_liveness = supported`，不再显示「存活探测不可用」 |

### 11.4 仍待改进的 UI/UX 观察

1. **首屏信息密度**：Run 详情字段区仍是 2 列 6 项（阶段/版本/事件序号/总结就绪度/创建/开始/终止/兼容模式），窄屏会拉长首屏；建议折叠到「技术细节」浮层或 disclosure。
2. **团队视图与运行视图的语义重叠**：同一份数据在两处呈现，术语不完全一致（`团队` / `Run` / `legacy team`）；建议在团队视图顶部加一句定位说明（「团队=定义+历史投影；Run=不可变执行快照」）。
3. **错误与空状态**：`Team Run not found` 类错误现已静默回退（GAP-K），但其它 5xx 仍是纯文本错误 + 重试按钮，建议统一为「原因 + 下一步 + 请求 id」三段式。
4. **URL 与面板的耦合**：`?team_view=*` 不能独立打开面板，外部链接（文档、告警、IM 里贴的链接）无法直达；建议支持「带 `team_view` 时自动打开对话框」，对可分享性影响较大。
5. **中文乱码边界**：`curl` 直接读 run goal 显示乱码（控制台编码），但浏览器列表项里同样出现 `UI ��֤��Ԥ��…` —— 说明该 goal 写入时就已是非 UTF-8 字节，属于**数据侧**问题而非纯显示问题，建议在建 run 的入口加 UTF-8 校验。
