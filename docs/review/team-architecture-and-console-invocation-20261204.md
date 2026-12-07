# Team 架构梳理与 Console 内调用机制

> 日期：2026-12-04
> 触发问题：文档没有说明「先在 team 界面定义能力/团队，再在聊天里引用使用」；且角色/用户没有清晰架构——正常应是「把需求丢给某个 team，team 里包含用户及其对应角色」。
> 与 `team-console-unified-entry-plan-20261204.md`（v2 删除优先）的关系：v2 解决**机制重复**，本文解决**身份分层与引用入口**，两者不冲突。

---

## 一、结论

运行时里其实**已经有完整的四层模型**，但它只对面板可见、对聊天不可见，而且**「人」这一层是空的**：

| 层 | 现有资源 | 代码 | 状态 |
|---|---|---|---|
| 身份 | `owner_id` + `workspace_id`（请求头身份）、`session.user_id`（额度归因） | `team_product_identity.go`、`handler.go:5527` | 有，但只是字符串，不是实体 |
| 角色 | `TeammateProfile`：角色提示词/职责/专长/工作风格/决策策略/输出契约/评审/工具/技能/模型偏好/上下文策略，带版本与发布 | `team/teammate_profile.go:32`、`team_profile_registry.go` | **完整** |
| 组织 | `TeamBlueprint`：`lead_profile_ref` + `members[]`（角色槽）+ `goal_template` + `workflow_ref` + `limits` | `team/team_blueprint.go:32` | **完整** |
| 计划 | `TeamPlan` + `LeadPlanner`（把 goal 拆成 tasks + dependencies） | `team/team_plan.go`、`team/lead_planner.go` | **完整** |
| 运行 | `TeamRun`（草稿→启动）→ legacy 投影 → 每个成员槽实例化成一个 teammate session | `team/product_resources.go:93`、`team_run_start.go` | **完整** |

缺的不是模型，而是三处接口：

1. **「人」没有进入团队**：`TeamBlueprintMember` 的注释原文就是「members are role slots, not live sessions」（`team_blueprint.go:31-33`）。团队成员 = 角色槽 + 运行时新建的会话；没有「谁在这个角色上」。
2. **聊天看不到已定义的团队**：会话提示词里只有一行工具说明（`prompt/environment_context.go:333`），**没有注入 workspace 的团队/角色目录**，所以 agent 无法「选一个团队」。
3. **没有引用语法**：用户只能打开面板填表单；输入框、消息元数据、工具参数里都没有 `team_ref`。

---

## 二、现状调用链（为什么只能从面板进）

```
面板向导 → POST /team-runs（inline config 或 definition_id）→ plan → preflight → start
                                                              ↓
                                                    legacy 投影 teamrun_<runID>
                                                              ↓
                                     teammate session（每角色槽一个，由前端或服务端建）
```

- 定义链是完整的：Profile 发布 → Blueprint 发布时**固化 profile 版本**（`team_blueprint_sqlite.go:275 resolveTeamBlueprintProfilesTx`）→ Run 快照引用版本。
- 但入口只有一个：面板。聊天侧唯一相关工具 `team_spawn` 走的是 legacy 直建（无 blueprint、无预检、队友无 session），已在 v2 判为删除对象。
- 会话与团队的绑定只发生在**运行内部**：agent 的 run metadata 携带 `Team.TeamID`（`agent/tool_list.go:33`），团队专用工具据此可见。这套机制只服务「我是这个 run 的成员」，不服务「我要发起一个 run」。

---

## 三、目标架构（补上「人」与「需求」）

```
Workspace（隔离边界）
├── User（人：发起者 / 审批者 / 被指定承担角色的人）
│     └── RoleBinding：user × profile_key × capacity        ← 新增
├── Profile（角色/能力包：prompt、职责、工具与模型策略，版本化）
├── Workflow（协作流程，版本化）
├── Blueprint / Definition（团队：lead 角色 + 成员角色槽 + 需求模板 + 限制）
└── Run（一次需求的处理）
      ├── Goal（用户丢进来的需求，覆盖 goal_template）
      ├── 快照（blueprint 版本 + 解析后的 profile 版本，不可变）
      ├── Tasks（LeadPlanner 拆解，带 depends_on）
      └── Teammate sessions（角色槽 → 实例；有 binding 则归因到该 user）

Team 是「能力组织」，不是「人的集合」；人是可选的执行者绑定。
需求（Goal）是输入，不进团队定义。
```

一句话：**Profile = 能做什么；Blueprint = 谁和谁按什么流程做；Run = 这次做什么、由谁执行**。

---

## 四、Console 内调用机制（定义在 UI，引用在聊天）

### 4.1 定义阶段（UI，已有 ①②，需补 ①.5）

| 步 | 界面 | 资源 | 补充 |
|---|---|---|---|
| ① 角色 | 能力 → 角色 | Profile（key + 版本） | 已有 |
| ①.5 成员 | 能力 → 角色 → 成员绑定 | `RoleBinding`（人 × 角色） | **新增**，可留空表示「由系统开新会话」 |
| ② 团队 | 能力 → 团队 | Blueprint（lead + 成员槽 + 需求模板 + limits） | 已有，成员槽可选绑定到人 |
| ③ 运行 | 运行视图 | Run | 已有 |

### 4.2 引用阶段（聊天，三处新增）

**A. 目录注入（让 agent 能选）**
会话构建时注入一段 `available_teams`：`key / name / 一句话能力 / 成员角色 / goal_template / 是否需要审批`，最多 N 条，按 workspace 过滤。没有这段，模型只能瞎猜或要求用户填表。

**B. 显式引用（让用户能指定）**
composer 已有 mention 解析基础设施（`lib/composer-trigger.ts`、`composer-commands.ts`），复用为 `@<team>`：

- 选中后消息携带 `team_ref { definition_id, blueprint_key, version }`；
- 界面显示「使用团队：X」，用户可切换；
- 有 `team_ref` 时强制走该团队，不交给模型自由决定。

**C. 工具（让 agent 能执行）**
新增三个工具（与 HTTP 走同一 service，见 v2 §3）：

| 工具 | 参数 | 语义 |
|---|---|---|
| `team_run_create` | `blueprint_key` 或 `definition_id`+`version`、`goal`、`dry_run`（默认 true） | 解析已发布版本 → 补成员会话 → 预检，返回 `run_id` + findings |
| `team_run_start` | `run_id`、`expected_version` | 启动；首次需用户确认或显式参数 |
| `team_run_status` | `run_id`、`after_seq` | 任务级进度 + `team.summary` |

关键：**goal 是必填输入，config 不是**。模型不再拼 JSON 配置，只描述需求。

### 4.3 一次完整交互（用户把需求丢给团队）

```
用户：@审查团队 帮我看 PR #123 的回归风险，给出放行建议
  ↓ composer → team_ref(审查团队, v3)
  ↓ agent：team_run_create(definition_id, version=3, goal="帮我看 PR #123…", dry_run=true)
  ↓ 服务端：Blueprint v3（lead=reviewer-v2, members=[reviewer, tester, scribe]）
            → 按 RoleBinding 实例化会话（无绑定则新建，归因 owner）
            → preflight（会话齐备、并发不超限、路径不冲突）
  ↓ ready → agent：team_run_start(expected_version)
  ↓ 事件回流：task.started/completed 摘要 → 聊天内运行卡片
  ↓ team.summary → 作为一条 assistant 消息给出放行建议
  ↓ run 出现在「本会话发起的运行」，可点开完整监控
```

---

## 五、数据模型增量（最小集）

| 变更 | 位置 | 说明 |
|---|---|---|
| 新表 `team_member_bindings` | team store | `(workspace_id, user_id, profile_key)` 唯一；含 `display_name`、`capacity`、`enabled` |
| `TeamBlueprintMember` 增 `binding_id`（可选） | `team_blueprint.go` | 发布时校验 binding 的 profile_key 与 `profile_ref` 一致 |
| `team_runs` 增 `definition_id/version`（已有定义列则复用）、`source_session_id`、`requested_by` | migration 41 `team_run_source_attribution` | 支持按会话/按人列出运行；归属只由 trusted chat/session identity 注入，不接受草稿 API JSON 指定 |
| session 增 `default_team_ref`（可选） | session meta | 会话级默认团队，免每次 @ |
| 预检新增 `MEMBER_BINDING_PROFILE_MISMATCH` | `preflight_contract.go` | 绑定角色与槽位角色冲突时阻塞 |

---

## 六、实施顺序

| 步 | 内容 | 验证 |
|---|---|---|
| S1（本轮已实现） | runtime API 与本地 `aicli chat` 在每轮上下文注入只读 `available_teams`：仅可信 owner/workspace 下的已发布 Blueprint，最多 10 条；目录文本 JSON 化并作为请求级前缀，不落入聊天历史 | targeted `go test` 覆盖发布态过滤、owner/workspace 隔离、真实 definition/key/version 注入与请求前缀剥离；尚未执行真实 provider 的交互验收 |
| S2（已实现） | `team_run_create/start/status` 工具（支持 blueprint_key） | 创建默认只落 draft；Start 单次显式审批 |
| S3（已实现） | 服务端补成员 session（v2 §3 的 D1-2） | API/CLI host 为缺失成员 session 提供 trusted provisioner |
| S4（已实现） | 前端 `@团队` mention + `team_ref` 透传 | 选区及 `team_ref` 强制路由接入 chat 主路径 |
| S5（已实现） | `RoleBinding` 表 + 面板「成员绑定」UI | Run 快照冻结绑定与 user 归因 |
| S6（已实现） | `source_session_id` / `requested_by` 落地 + 运行目录过滤 | Run 行及快照持久化来源归属；retry/replan 保留 lineage attribution；`GET /team-runs?source_session_id=...` 按 owner/workspace 隔离过滤；Composer 当前会话打开运行目录时自动使用该过滤 |

S1–S3 是「能在聊天里调用」的最小闭环，S4 是体验，S5 是「人进入团队」，S6 是可追溯。

---

## 七、验收判据

1. 在面板定义「审查团队」（lead + 2 成员），**不打开面板**，直接在聊天里 `@审查团队` + 一句需求 → 产出 run 且有总结。
2. 该 run 在运行视图与本会话都能看到，任务/队友/摘要与面板发起的一致。
3. 未 @ 时，agent 能从 `available_teams` 里挑出合适团队并说明理由；用户拒绝后不擅自启动。
4. 删除 `team_spawn` 后，聊天里仍能完成上述流程（v2 的删除不破坏能力）。
5. 绑定成员后，teammate session 的 `user_id` 等于绑定人，额度归因正确。

---

## 八、风险

- **审批**：`team_run_start` 会真实消耗额度；默认 `dry_run`，启动需显式确认（会话级「跳过确认」开关可关）。
- **目录膨胀**：`available_teams` 必须限量（建议 ≤10，按最近使用/相关性排序），否则挤占上下文。
- **角色与绑定漂移**：blueprint 固定 profile 版本，binding 若指向更新的 profile 版本会不一致 → 用预检阻塞而不是静默替换。
- **人 vs 会话**：绑定人 ≠ 复用其主会话。teammate 必须是独立会话（否则会污染用户主对话历史），只继承该人的归因与权限。