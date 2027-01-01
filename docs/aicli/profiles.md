# 运行 profile 指南（`profile.yaml` + `agents/`）

> 状态：已实施（2026-09-24，实施方案 Batch 2：`aicli profile` 命令组 + 内置模板 + 估算单点）。
> 代码位置：`backend/internal/profile/`、`backend/cmd/aicli/commands/profile*.go`。
> 完整文档集（架构 / 设计 / 使用 / 配置，含项目绑定 FR-14）：[../profile/README.md](../profile/README.md)。

本页只讲**运行 profile**（一个目录：`profile.yaml` + `agents/<id>/`），它决定一次会话的
工具面、技能可见性、MCP 服务器、提示词组合与路径。

**命名区分**：`aicli profile` / `profile.yaml` 是"运行 profile"；`AICLISubagentRouteProfile`
是 subagent 的"**路由难度档位**"，与本页无关（见 [agents.md](./agents.md) 与 subagent 路由文档）。

---

## 1. 目录结构与启动方式

```
<profile-root>/
├── profile.yaml                 # 必需：场景声明
├── runtime.yaml                 # 可选：profile 专属运行时配置（含 schedule.enabled）
└── agents/
    └── <agent-id>/
        ├── agent.yaml           # 可选：portable agent definition（角色/权限/沙箱）
        ├── prompts/role.md      # 可选：角色提示词（进入 prompt 组合）
        ├── tools/policy.yaml    # 可选：工具策略（ToolPolicySpec）
        ├── skills/              # 可选：profile 自带技能
        └── workspace/workspace.yaml  # 可选：workspace 级 provider/model/tools 覆盖
```

### 启动、切换与自动记忆

终端新聊天的选择优先级：`--profile` > 工作区上次选择（可继承父目录）> `profiles.default_profile`（可经
`DEFAULT_PROFILE` 环境变量提供）> 无 profile。

例如在项目 A 运行一次 `aicli --profile solo`，以后在 A 直接运行 `aicli` 就会使用
`solo`。TUI 中 `/profile use <名称>` 或 `/profile pick` 成功后也会记住选择，不必再
`/profile save --to workspace`。`/profile off` 解除当前绑定并清除本工作区的选择；
下次新建聊天会重新继承父目录偏好或配置默认值。

选择保存在 `~/.aicli/workspace/<hash>/chat-prefs.yaml` 的 `aicli.chat.default_profile`，
不改项目文件或全局配置。工作区记录失效时会告警并回退；显式指定无效名称仍会报错。
恢复旧会话、单独指定 `--agent`、`exec` 和 `agent stdio` 不套用聊天工作区的 profile。
`--profile auto` 不会替换已记住的选择。

用 `/profile status` 检查当前会话的实际绑定。`aicli profile list` 标注的是配置默认值；若列表缺少 `solo`，运行 `aicli profile seed` 补齐缺失的内置 Profile。更多示例见 [使用手册](../profile/usage.md#2-选择与生效)。

### 项目记忆工具

在 `memory.mode=on` 且 `memory.tools.enabled=true` 时，新建的 `default`、`solo`、`docs` 和 `review` 可调用 `memory_search`、`memory_read`。它们仅授权搜索和读取，读取会留下使用记录。`coding` 和 `full` 的默认工具策略已覆盖这两项。`minimal` 保留精简白名单。

已有 Profile 不会随模板更新。需要启用时，把这两个工具名加入对应的 `tools.allowlist`，保留原有条目和拒绝规则。重新加载 Profile 后用 `/memory status` 核对策略和最近请求。自动注入由独立开关控制。

### 按首轮提示词自动路由

`--profile auto`（保留引用，不区分大小写）：按**首轮提示词**自动路由到具体 profile，
路由结果即会话绑定（`/profile status` 显示 `路由: auto → <profile>`）。路由表来自
`config profiles.auto`，未配置时为内置启发式（write/implement/fix/add/edit/refactor/
patch/update/change → `executor`；plan/design/compare/proposal/approach → `planner`；
search/inspect/understand/locate/find/investigate → `explore`；未命中 → `executor`）：

```yaml
profiles:
  auto:
    fallback: minimal          # 可选；未命中规则的兜底（默认 executor）
    rules:                     # 可选；非空即整体替换内置映射，首个命中胜出
      - profile: reviewer
        keywords: [review, audit]
```

约束（不猜、不静默降级）：`auto` 只在**启动期**解析——`chat --prompt`/`--message`、
`exec`（含 stdin 管道）可用；纯交互式 `chat` 与 `agent stdio` 无首轮提示词，启动即显式
报错并给出替代（会话内用 `/profile use <name>`）。路由命中不存在的 profile 时按既有
"未知 profile" 报错，不会回落到全量。

`--profile` 可传名称或 Profile 目录路径。按名称查找时，依次检查配置注册项、`profiles.root`、项目层和用户层。

---

## 2. `profile.yaml` 字段

```yaml
profile:
  name: coding              # 必填：`profile list/show/validate` 的标识
  description: ...          # 可选：仅展示用，不影响解析
  default_agent: default    # 可选：未显式 --agent 时选中的 agent

providers:
  default_provider: openai  # 可选：profile 级默认 provider

tools:                      # 工具策略（只收窄，不能放宽安全域）
  allowlist: [view, grep]
  denylist: [shell]
  read_only: true           # 拒绝写操作
  sandbox: {mode: read-only}

skills:                     # 技能可见性（deny 恒优先于 allow；"*" 匹配全部）
  allowlist: [...]
  denylist: ["*"]

mcp:                        # MCP 服务器（exclude 恒优先于 use；"*" 匹配全部）
  use_servers: [docs]
  exclude_servers: [...]

prompts:
  mode: replace             # replace（默认）| append

agents:                     # 按 agent 的内联覆盖（provider/model/tools）
  explore:
    tools:
      allowlist: [view, grep, glob, list_dir, shell]
      denylist: [write, edit, apply_patch, append_write, multiedit]
```

语义要点：

- **只收窄**：denylist / exclude 优先；安全域（密钥、端点、foldertrust、`BlockUntrustedMCP`）
  不能被 profile 覆盖或关闭。
- **零变化**：不声明某项 = 沿用原有全量行为（未引入 profile 的路径行为不变）。
- **错误不猜**：`prompts.mode` 等取值非法时**报错**，不回退到别的语义。

### Profile 级运行时配置

`<profile-root>/runtime.yaml` 存在时，该 profile 的会话会用它作为
`ChatSession.RuntimeConfigPath`，覆盖全局 `.aicli/runtime.yaml` 的运行时行为。
这是 profile 控制自动化任务（Schedule）等运行时能力的入口：

```yaml
# profiles/readonly/runtime.yaml
schedule:
  enabled: false
```

未声明 `schedule.enabled` 时使用默认值（当前默认启用）。显式 `false` 优先，
profile 内的会话不会加载 Schedule 服务，也不会暴露 `schedule_*` 工具。

注意：

- 该文件是 profile 的**独立 runtime 配置源**，不是稀疏 overlay；其中的
  `workspace`、`knowledge`、`lsp` 等运行时设置若需保留，应一并写入。
- `profile.yaml` 的 `tools.allowlist` / `denylist` 仍决定 `schedule_*` 工具是否
  暴露给模型；关闭服务与收窄工具面是两个独立维度。

---

## 3. `agents/<id>/agent.yaml` 的硬约束

`agent.yaml` 同时被两个消费者读取：

| 消费者 | 读取目的 | `tools` 的形状 |
| --- | --- | --- |
| profile 解析器（`profile.AgentSpec`） | provider/model/工具策略合并 | 映射（`allowlist`/`denylist`/`read_only`/`sandbox`） |
| portable agentdef（`agentdef.AdaptProfileAgent`） | 角色定义（body/权限/沙箱） | 列表（`[view, grep, ...]`） |

两者形状不同，**无法共存**：因此 `agent.yaml` 中**不要写 `tools` / `disallowed_tools`**。

工具策略请写到：

1. `profile.yaml` 的 `agents.<id>.tools`（推荐，见上例），或
2. `agents/<id>/tools/policy.yaml`（`ToolPolicySpec` 文件形式）。

`agent.yaml` 里合法且生效的字段（portable definition）：`name`、`description`、`model`、
`provider`、`permission_mode`、`completion_requirement`、`sandbox`（`read-only` / `workspace` /
`strict` / `off`）、`prompt_mode`、`system_prompt`，以及 `prompts/role.md`（角色正文）。

`aicli profile validate` 命中该冲突时会直接给出这条提示。

---

## 4. 命令

```powershell
# 列出可用 profile（配置注册项、profiles.root、项目层、用户层或显式路径）
aicli profile list
aicli profile list .\profiles\review --output json

# 展示解析后的最终生效面：工具/skills/mcp/prompts/paths（与真实会话同一套解析逻辑）
aicli profile show coding
aicli profile show .\profiles\coding --agent explore --output json

# 校验声明（error 级问题退出码为 1，可直接用于 CI 门禁）
aicli profile validate coding

# 从内置模板生成（完整列表见 aicli profile create --help）
aicli profile create my-coding --template coding --use --set-default
aicli profile create my-profile --dry-run

# 可选：创建项目专用的单代理 Profile；创建本身不会切换
aicli profile create project-solo --template solo --root .aicli/profiles/project-solo

# 启动成功后记住当前工作区的选择，不改配置默认值
aicli chat --profile project-solo
```

`create` 的目标目录：`--root` > `profiles.root/<name>` > `./profiles/<name>`；目标目录已存在
且非空时报错，`--force` 才覆盖。`--use` / `--set-default` 会更新配置文件（与其它写点共用同一把
写锁与分层写路由），失败时状态零改动；写回边界只在 profile 目录与配置文件内。

---

## 5. 校验分级

| 级别 | 含义 | 退出码 |
| --- | --- | --- |
| error | 声明无法被满足：`profile.yaml` 解析失败、`profile.name` 缺失、技能 allowlist 引用不存在、`mcp.use_servers` 引用不存在、prompt 文件不可读、`prompts.mode` 非法 | 1 |
| warning | 被满足但冗余/可疑：deny/exclude 引用不存在、工具名未登记（可能是 MCP/动态工具）、prompt 文件为空、声明了 `prompts.mode` 但无 prompt 文件 | 0 |

`aicli profile validate` 复用 `internal/profile` 的校验器，不存在第二套校验口径。

---

## 6. token 估算

`profile show` 展示的 token 数来自**单一实现点** `backend/internal/profile/estimate.go`
（固定 bytes/4 向上取整）。它是明示的**估算**，不是精确分词；展示层必须带"估算"标注，
chat 启动摘要与前端只消费同一结果，不各自换算。

---

## 7. 参考样例与内置模板

- 内置模板：`backend/internal/profile/templates/<name>/`（随二进制嵌入，`aicli profile create` 使用）。
- 参考样例：`examples/profiles/coding/`（含 default + explore 两个 agent）。
- 一致性由测试保证：`backend/internal/profile/consistency_test.go` 校验"每个模板渲染后
  可解析/可校验/可被两个消费者读取"，以及"每个样例与当前 schema 一致"。
- `default` 和 `solo` 模板不在 `agents/default/agent.yaml` 顶层声明 `sandbox: workspace`，工作区外的访问由会话目录准入决定。

### 按任务选择模板

| 模板 | 适用场景 | 本地作业工具 |
| --- | --- | --- |
| `minimal` | 小幅修改与验证，关闭技能和 MCP | `job_output` |
| `review` | 只读评审、检索与查证，关闭 MCP | `job_output` |
| `docs` | 编写文档、核对资料与运行构建 | `job_output`、`job_cancel` |
| `default` | 日常开发、计划与目标、子代理委派 | `job_output`、`job_cancel`、`job_list`、`job_start`、`job_input` |
| `solo` | 沿用 `default`，显式拒绝 `subagent_*` 及其别名 | 与 `default` 相同 |
| `coding` | 使用编码提示词和全部可用工具，省略白名单 | 全部，含 `job_search`、`job_monitor`、`job_control` |
| `full` | 用 `allowlist: ["*"]` 显式放行全部可用工具 | 全部 |
| `remote` | 操作单个远端，使用前配置 `mcp.use_servers` 和远端执行范围 | 禁用本地 shell 和作业工具，远端工具由 MCP 提供 |

`minimal` 模板的工具白名单为 `view`、`grep`、`write`、`apply_patch`、`shell`、`job_output`。运行时还可提供读取大段输出所需的 `artifact_read`，因此实际工具数可能多于白名单项数。

`apply_patch` 支持新增、修改和删除文件，但不能代替 `custom` 文件交接所需的 `write`。若旧版 `minimal` 缺少 `write`，请在使用文件交接前将它加入 `profile.yaml` 的 `tools.allowlist`。这项授权适用于整个 Profile，允许在审批和沙箱限制内创建或覆盖文件，不限于交接文档。

模型调用 `shell` 时，后台管理器会登记作业。前台等待超时后，使用原 `job_id` 和输出偏移量调用 `job_output`，避免重复执行。只有主动创建后台任务时才需要 `job_start`。自定义白名单时也建议同时列出 `shell` 和 `job_output`，以便 CLI 和 Runtime Server 都能读取结果。

### 更新已有配置

升级后二进制中的模板会更新。`aicli profile seed --force` 只补缺失文件，会保留原有 `profile.yaml`。要比较新版模板，可另建一份再查看白名单。

```bash
aicli profile create minimal-v2 --template minimal --root ./profiles/minimal-v2
aicli profile show ./profiles/minimal-v2
```

要核对当前 Profile 的沙箱声明来源和新旧模板差异，可在 TUI 中运行下列预览命令。

```bash
/profile migration-preview
/profile migration-preview "D:\\profiles\\my-profile"
```

  报告只读，不切换解析、不写配置。统一 Resolver 尚未启用；显式 `sandbox` 仍按现有解析生效，跨仓库任务被拒绝是正确结果。
