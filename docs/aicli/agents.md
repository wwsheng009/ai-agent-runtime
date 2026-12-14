# aicli Agents 使用说明

> Iteration A harness productization  
> 实现包：`backend/internal/agentdef`  
> 相关入口：`aicli chat --agent`、`spawn_agent.agent_type`、profile 包内 `agents/*/agent.yaml`

## 1. 先分清「Agents」三层

本仓库里 “agent” 不是一个词义，请按层理解：

| 层 | 是什么 | 典型路径 / 入口 | 用途 |
| --- | --- | --- | --- |
| **1. Runtime multi-agent** | 会话协作与编排 | `spawn_agent` / `spawn_team` / AgentControl | 子会话、团队任务图、mailbox、审批 |
| **2. Profile 包 agent** | 项目/用户 profile 内角色包 | `profile.yaml` + `agents/<id>/agent.yaml` | 与 provider/model/skills 目录等一起打包的本地配置 |
| **3. Portable AgentDefinition** | Grok 式可移植角色 def | `.agents/agents/*.md`、`~/.aicli/agents/*`、builtin `explore`/`plan`/`general` | tools / permission / prompt / sandbox / completion 的统一角色定义 |
| （非角色层）Skill 元数据 | Codex skill 展示层 | skill 内 `agents/openai.yaml` | **不是**角色 def；只服务 skill UI/兼容元数据 |

产品主路径：**Portable AgentDefinition（层 3）** 与 **Runtime multi-agent（层 1）** 叠加；Profile 包（层 2）继续可用并经 adapter 进入同一 binding。

```text
                    ┌─────────────────────────────┐
                    │  Runtime multi-agent        │
                    │  spawn_agent / spawn_team   │
                    └─────────────▲───────────────┘
                                  │ agent_type / defaults
          ┌───────────────────────┴───────────────────────┐
          │                                               │
 ┌────────┴────────┐                           ┌──────────┴──────────┐
 │ Profile package │  adapter                  │ AgentDefinition md  │
 │ agents/*/yaml   │ ─────────────────────────►│ .agents/agents/*    │
 └─────────────────┘                           │ builtin explore/... │
                                               └─────────────────────┘
 skill agents/openai.yaml  →  NOT a role system (ignore for roles)
```

## 2. 如何写自定义 AgentDefinition

推荐 Markdown + YAML frontmatter（项目根）：

```text
.agents/agents/explore.md
.agents/agents/plan.md
.agents/agents/my-reviewer.md
```

示例：

```markdown
---
name: my-reviewer
description: Focused code reviewer
tools:
  - view
  - grep
  - glob
  - ls
  - shell
disallowedTools:
  - write
  - edit
  - apply_patch
permissionMode: plan
promptMode: extend
completionRequirement: none
sandbox: read-only
---
You review diffs carefully.
Prefer evidence with file paths.
Do not mutate the workspace.
```

字段要点：

| 字段 | 含义 |
| --- | --- |
| `tools` / `disallowedTools` | 工具 allow / deny（runtime ToolPolicy）。`tools` **省略 = 继承完整工具箱**；`tools: ["*"]` = 显式全量（含 MCP）；deny 优先 |
| `permissionMode` | `default` / `accept_edits` / `plan` / `bypass_permissions` / `dont_ask` |
| `promptMode` | `extend`（追加）或 `full`（替换 role 段） |
| `completionRequirement` | `none` 或 `complete_task`（worker 需 outcome） |
| `sandbox` | 应用层 profile：`off` / `workspace` / `read-only` / `strict`（见下） |
| `read_only` | 显式只读工具面（写型工具移除并硬拒、shell 走只读白名单），独立于 `sandbox`；`sandbox: read-only` 仍隐含它（兼容）。需要只读工具面但不要「仅工作区」路径监狱的角色直接声明 `read_only: true` 且省略 `sandbox`（builtin `explore` 即此形态） |
| `skills` | 可选 skill id 白名单；空 = 走全局 skills route（非空时投影到 session `ProfileSkillSelection.Allowlist`） |
| `model` / `provider` | 可选覆盖 |
| `reasoningEffort` | `none` / `low` / `medium` / `high` / `xhigh` / `max`。未知档位在**加载期**丢弃并记 warning（文件仍加载），运行期再由 modelrouting 按解析出的模型校验/回退 |
| `maxTurns` | 该角色子代理的循环步数上限（0 = 继承会话默认；负数归一化为 0）。当前在 `spawn_subagents` 的 agent_type 通道生效；`spawn_agent` 单会话的 `--agent` 通道仍由运行配置决定 |
| `background` | 声明该角色默认后台运行。当前运行时子代理**一律异步派发**（P3 已删除阻塞路径），字段用于目录/审计与后续前台模式对齐，不是模式开关 |
| `showOutput` | 声明把子代理最终消息原文回显到父 feed。字段已解析/校验并在目录中可见；回显接线（原文 vs 有界摘要）仍走现有 `read_subagent`/transcript 路径 |

> 与 CommandCode 的语义差异（有意保留）：本地 `tools` 省略是 **fail-open（继承全量）**，CommandCode 是 fail-closed（省略=无工具）。`aicli agents lint` 会对"省略 tools"给出 info 级提示，`tools: ["*"]` 则为显式全量。

> **子代理 shell 边界（2026-10-29）**：`read_only` 只负责写边界，**不会移除 shell 工具**；它把 shell 命令限制在运行时的只读白名单内。是否提供 shell 由独立的布尔选项 `shell` 控制：默认/`true` 沿用父策略（`read_only=true` 时只能跑只读命令，可写子代理沿用父 shell 面）；`false` 移除并硬拒 shell。不再提供 `shell=readonly/full` 这类命令级模式——命令选择由 LLM 决定，边界由运行时分类器执行。`subagent_spawn` / `subagent_spawn_batch` 也不再暴露每任务墙钟 `timeout_sec`：子会话由父代理通过 `subagent_close` / `subagent_cancel` 收敛，`progress_timeout_sec` 只用于识别真正停滞的运行。

`sandbox` 产品语义（应用层，非 OS 隔离）：

| 值 | 行为 |
| --- | --- |
| `off` | 不启用 sandbox 路径/网络/命令限制 |
| `workspace` | 仅允许访问 session workspace 路径（可写） |
| `read-only` | workspace 路径只读 + tool ReadOnly + 危险命令 deny；未显式 `permissionMode` 时可投影为 plan |
| `strict` | read-only + 阻断网络 + 更严命令/env 限制 |

> 内置 `explore` 角色自 2026-10 起不再默认 `sandbox: read-only`，改为 `read_only: true`（只读工具面保留，路径边界随会话准入与父代理一致）。需要恢复路径监狱的项目 def 显式声明 `sandbox: read-only` 即可覆盖内置默认。

workspace root 尚未可知时会 **显式降级并告警**（stderr/log），不会静默宣称已 enforce。chat session 与子 agent 在 workspace 确定后会再次 materialize path bounds。

### 发现顺序（后写覆盖先写）

1. **builtin**：代码内嵌 `explore` / `plan` / `general`
2. **user**：`~/.aicli/agents/*`
3. **project**：`.agents/agents/*` 或 `.aicli/agents/*`
4. **profile 包**：`agents/*/agent.yaml`（adapter → 同一 runtime 对象）

同名时项目/profile 可覆盖 builtin。仓库已带：

- 项目 def：`.agents/agents/explore.md`、`.agents/agents/plan.md`、`.agents/agents/general.md`
- profile 样例：`examples/profiles/coding/`

`general.md` 约定：

- 交互/general chat 默认 `completionRequirement: none`
- **team worker 不读 def 改 completion**：`TeammateRunner` 在 `RunMeta` 上强制 `complete_task`（`report_task_outcome` / `block_current_task`）

### 创建与校验：`aicli agents` 命令组

```bash
# 按来源（builtin/user/project/profile）分组列出定义、覆盖关系与加载告警
aicli agents list
aicli agents list --json

# 展示单个定义：原始声明 + 运行时绑定（read_only/permission/tools/skills）+ lint
aicli agents show my-reviewer

# 全量校验：工具语义、同名覆盖、未知推理档等；存在 warning 时退出码非 0
# （同名覆盖/覆盖内置以 info 标注，可见但不导致失败；未知推理档、空 description 才是 warning）
aicli agents lint

# 从模板创建（默认项目 .agents/agents/<name>.md；不覆盖已有文件）
aicli agents new code-reviewer --description "Reviews diffs for bugs"
aicli agents new safe-reader --template read-only --scope user
```

模板：`read-only`（只读探索）、`writer`（可写实现）、`blank`（最小骨架，`tools: ["*"]`）。
创建时会立即解析并 lint，warning 会打印出来（例如 description 为空、覆盖内置角色名）。

chat 内可用只读视图：`/agents defs [list|show <name>|lint]`（与 `/agents` 的运行期协作面板共用入口，动词不同）。

## 3. CLI：`aicli chat --agent`

### 不依赖 profile（Portable def）

```bash
# 从 backend/ 或仓库根运行均可；discovery 以 cwd 解析项目 .agents
aicli chat --agent explore
aicli chat --agent explore --provider nvidia --no-interactive -M "Locate the spawn_agent entrypoint"
```

行为：

1. 无 `--profile` 且无默认 profile 时，`--agent <name>` 走 `agentdef.Resolve`
2. 映射 tools / permission / prompt / sandbox 到 session
3. **显式 CLI 优先**：`--permission-mode`、`--yolo`、`--provider`、`--model` 覆盖 agentdef 默认

### 与 profile 一起

```bash
aicli chat --profile ./examples/profiles/coding --agent explore
aicli chat --profile coding --agent default
```

有 profile 时，`--agent` 仍是 **profile 内 agent id**（现有 profile 路径），不会改成“只看 portable def”。

### 优先级（实现约定）

| 来源 | 优先级 |
| --- | --- |
| 用户显式 CLI（`--permission-mode` / `--yolo` / provider / model） | 最高 |
| Profile 包 resolved agent | 中（有 profile 时） |
| Portable AgentDefinition / builtin | 无 profile 时作为 chat 默认；spawn 时填充空字段 |
| Runtime 全局默认 | 最低 |

### 可观测：Agent Source

会话绑定 agentdef/profile agent 后，会在 **session info**（启动 stderr / `printSessionInfo`）与 **`/debug`** 打印一行：

```text
Agent Source:      project · E:\repo\.agents\agents\explore.md
Agent Source:      builtin · builtin:explore
Agent Source:      profile · E:\repo\examples\profiles\coding\agents\coder\agent.yaml
```

| 字段 | 含义 |
| --- | --- |
| source class | `builtin` / `user` / `project` / `profile` |
| path | 胜出 def 文件路径；builtin 为 `builtin:<name>`（不绝对化）；profile 优先 `agent.yaml`，否则 agent dir |

实现上是 **session 绑定字段**（`ChatSession.AgentSource` / `AgentSourcePath`），不是 discovery registry 的额外 API。

## 4. `spawn_agent` 与 agent_type

子 agent 可只传角色名，其余由 def 补齐：

```json
{
  "agent_type": "explore",
  "message": "Find where permission ModePlan is enforced"
}
```

默认填充（字段为空且调用方未显式给出时）：

- `permission_mode`（explore → `plan`）
- `read_only`（sandbox read-only → true）
- `model` / `provider` / `reasoning_effort`（若 def 声明）

**显式参数永远赢**，例如：

```json
{
  "agent_type": "explore",
  "permission_mode": "default",
  "read_only": false,
  "message": "..."
}
```

不会被 explore 的 plan/read-only 默认覆盖。

### 显式工作区绑定（`subagent_spawn`）

`subagent_spawn` 支持可选 `workspace_path`，用于把子任务绑定到父工作区之外的兄弟仓库：

```json
{
  "agent_type": "general",
  "workspace_path": "E:\\projects\\sibling",
  "message": "Inspect this repository"
}
```

- 必须是已存在的绝对目录。空白、相对路径、目录不存在或与 `isolation=worktree` 组合都会在参数层拒绝。
- 宿主在创建子会话前完成验证：先检查父策略的全部静态沙箱层，再按父工作区、父会话已准入根与当前权限模式判定目录准入。
- `default` / `accept_edits` 模式下，未准入目录需要先 `/add-dir <path>`；`bypass_permissions` 自动准入；`dont_ask` 直接拒绝。拒绝不会留下可运行的子会话。
- 绑定只决定任务根，不复制父会话的 `allowed_roots`，也不授予额外写权限。子会话的相对路径、shell 默认 cwd 与角色发现都以该目录为锚点。
- 批量通道 `subagent_spawn_batch` 不接受 `workspace_path`，会返回 `only supported by subagent_spawn`。

### `spawn_subagents` 的 agent_type（批量通道）

`spawn_subagents` 的每个任务条目支持 `agent_type`：引用目录中的一个便携定义，未显式给出的字段由该定义补齐：

- `read_only`（sandbox read-only → true，并在子提示词标注来源）
- `tools_whitelist`（def 的 tools 减去 disallowedTools；显式 `tools_whitelist` 永远赢）
- `model` / `provider` / `reasoning_effort`（显式参数永远赢；provider 覆盖受 routing 的显式开关约束）
- `max_turns`（映射为子代理循环步数上限，取 def 与运行配置的较小值）
- `completion_requirement`

解析失败不会拒绝整批：任务照跑，并在回执的 `route_warnings` 写入 `agent_type_not_found:<name>`，便于父模型纠正。

工具面会把已发现定义渲染进 `spawn_subagents` 的工具描述（`name: description (source, read-only)`），父模型无需自行扫描目录即可选择角色。
参考实现：`internal/agent/agentdef_bridge.go`、`internal/agent/loop.go`（`decodeSubagentTasks`）。

### `spawn_subagents` 的 writer 治理与 `write_paths`

一个批次可以声明多个 writer（非 `read_only` 且工具面可写，或显式声明了 `write_paths` 的任务）：

- **批内串行**：writer 在一个 batch 里逐个执行（reader 仍并发成波次）。
- **跨批栅栏**：进程级单写者栅栏按声明路径仲裁——`write_paths` 不相交的 writer 可并发；路径重叠或未声明的 writer 串行等待（等待被取消时报 `single-writer fence wait cancelled ... next_action=retry_later_or_split_writers`）。
- **声明建议**：能写文件的 shell 型任务请声明 `write_paths`（这也会让它被归类为 writer、纳入栅栏）；纯分析任务保持 `read_only=true`。多 writer 且未声明 `write_paths` 的批次会在派发回执里带 route_warning。
- **关闭栅栏**：`agents.singleWriterMode: "off"`（默认 `enforce`）。

`completion_requirement` 对普通 `spawn_agent` 固定为 `none`：schema 不再宣传 `complete_task`，显式 snake/camel 或 agentdef 解析出 `complete_task` 会在创建 child 前被拒绝，并提示改用 `spawn_team` / Team assignment。fork 会复制父上下文，但 route context 会覆盖为 `none`；真正的 teammate `complete_task` 只由 `TeammateRunner` 在绑定了 `TeamID` + `CurrentTaskID` 的 `RunMeta` 上注入。

子会话启动时还会按 def 叠加 tool allow/deny、read-only 与 **sandbox profile materialize**（local actor host；workspace 已知时写入 path bounds）。

> Team teammate 的 `profile` 在可解析为 portable agentdef 时与 `spawn_agent` 对齐：投影 `agent_type`、默认 `permission_mode` / `read_only`，RunMeta 采用 def 权限（如 `explore` → `plan`），local/API actor 叠加 tool allow/deny 与 sandbox。未设置 profile 或仅合成 `team_teammate` 时仍默认 `bypass_permissions`（无人值守兼容）。任务 run 的 `complete_task` 仍由 runner 边界强制，不从 def 推断。

## 5. 与 skill `agents/openai.yaml` 的区别

| | Portable AgentDefinition | Skill `agents/openai.yaml` |
| --- | --- | --- |
| 目的 | 会话角色：tools、权限、prompt、completion | skill 展示/兼容元数据（Codex） |
| 加载 | `internal/agentdef` discovery | skill loader companion |
| 是否改变 permission / tool surface | 是 | 否（不应当角色系统） |
| 示例路径 | `.agents/agents/explore.md` | `.agents/skills/*/agents/openai.yaml` |

**不要**把 skill 内 `openai.yaml` 当成 `aicli chat --agent` 的角色源。

## 6. 与 Skills 的关系（避免假阴性）

- Skills **默认启用**（`skills_runtime.enabled` 默认 true；chat 默认暴露 tools/skills）。
- 暴露是 **route + top-k**，不是全量 dump。详见 [`docs/skill_runtime/aicli_skills_usage.md`](../skill_runtime/aicli_skills_usage.md)。
- `aicli exec` 对**纯文本 headless** 常默认 `--disable-tools`，这不是 “skills 没装”，而是 headless 安全默认；需要工具时用 `--enable-tools` / `--yolo` / 非 default permission / 带 profile|agent。
- AgentDefinition 的 `skills: []` 表示走全局 route；非空时投影到 session `ProfileSkillSelection.Allowlist` 生效（与全局 top-k 叠加，不替代 loader）。

## 7. Permission 可观测（A4 摘要）

决策管道顺序固定：

```text
hooks → rules → grants → readonly_auto → mode → ask / headless_deny
```

- `Decision.Stage` / `Decision.Reason` 带 stage 前缀（如 `readonly_auto:shell_readonly`）。
- Shell 只读表对 `git status` / `rg` / `ls` / `pwd` 等可 auto-allow（default 模式；可关 `DisableReadOnlyAuto`）。
- `bypass_permissions` **不能**绕过 hook deny / hard deny rules。

## 8. 最小验收命令

```powershell
# 从 backend 目录
cd E:\projects\ai\ai-agent-runtime\backend

# unit：agentdef chat / spawn wiring
go test ./cmd/aicli/commands -count=1 -run "TestResolveChatProfileState_Agent|TestResolveChatProfileState_Unknown"
go test ./internal/toolbroker -count=1 -run "TestBroker_Execute_SpawnAgentAppliesAgentdef|TestBroker_Execute_SpawnAgentExplicit"
go test ./internal/agentdef -count=1
go test ./internal/policy -count=1 -run "TestEngineShellReadOnly|TestEngineTaxonomyReadOnly|TestIsShellReadOnly|TestEngineBypass"

# unit：agents 管理命令 + 新字段 + agent_type 批量通道 + routing 关闭修复
go test ./cmd/aicli/commands -count=1 -run "TestAgents|TestNormalizeAgents"
go test ./internal/agentdef -count=1 -run "TestDefinition|TestCatalog|TestModelVisible|TestLint|TestUnknownReasoning"
go test ./internal/modelrouting -count=1 -run "TestResolveDisabled"
go test ./internal/agent -count=1 -run "TestApplyAgentdef|TestDecodeSubagentTasksAcceptsAgentType|TestSpawnSubagentsSchemaAdvertises"

# 手工 smoke（需可用 provider）
# aicli chat --agent explore --no-interactive -M "List top-level packages under backend/internal"

# 手工 smoke（无需 provider）
aicli agents list
aicli agents lint
```

## 9. ACP 宿主：`aicli agent stdio`

`aicli agent stdio` 把 aicli 作为外部 Agent 协议宿主，在 **stdin/stdout** 上跑 ACP 子集（JSON-RPC 2.0 over NDJSON）。  
它**不是** `aicli chat --agent` 的别名：

| | `aicli chat --agent` | `aicli agent stdio` |
| --- | --- | --- |
| 用途 | 人类/脚本 chat 绑定 Portable AgentDefinition 或 profile agent | IDE/外部客户端嵌入 |
| stdin | 普通用户输入 / 非交互 message | **协议消息流**（不是 prompt 文本） |
| stdout | 人类可读对话输出 | **仅**协议 NDJSON |
| 日志/诊断 | 终端 + log-dir | stderr / 日志文件 |

当前支持的方法（子集）：

- client → agent：`initialize`、`session/new`、`session/prompt`、`session/cancel`、`session/load`
- agent → client：`session/update`、`session/request_permission`
- capability：`loadSession=true`（`session/load` 回放历史为 `session/update`，结果为空对象 `{}`；ACP v1 的 `LoadSessionResponse` 字段均可选，返回 `null` 会被 Zed 拒绝）

`session/load` 解析顺序：

1. 进程内已附着的 session（`session/new` 之后同 id 可再 load）
2. 持久化会话（需非 ephemeral，例如 `--session-dir`）；默认 `--ephemeral` 时只支持内存 reattach

MCPServers 参数暂不支持。

```bash
aicli agent stdio --provider openai --model gpt-4o
aicli agent stdio --profile default --permission-mode default
aicli agent stdio --yolo --enable-tools
aicli agent stdio --session-dir ~/.aicli/sessions
```

权限 / profile / agentdef 语义与 chat 共用同一套概念（见上文第 3–7 节）；headless 工具代理与输出契约见 [`docs/aicli/exec.md`](./exec.md)。  
安装侧命令索引见 [`docs/aicli/install.md`](./install.md#agent-acp-宿主概览)。

## 10. 相关文档

- 实施计划 / checklist：[`docs/plan/grok-harness-productization-implementation-plan.md`](../plan/grok-harness-productization-implementation-plan.md)
- 架构校正：[`docs/analysis/grok-build-architecture-learning.md`](../analysis/grok-build-architecture-learning.md)
- Skills 使用：[`docs/skill_runtime/aicli_skills_usage.md`](../skill_runtime/aicli_skills_usage.md)
- Profile 加载：[`docs/multi-agents/profile/aicli_profile_loading_flow.md`](../multi-agents/profile/aicli_profile_loading_flow.md)
- `aicli exec` headless 默认：[`docs/aicli/exec.md`](./exec.md)
- 安装与 CLI 索引：[`docs/aicli/install.md`](./install.md)
