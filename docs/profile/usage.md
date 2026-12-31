# Profile 使用手册（CLI / TUI / Web）

> **同一工作区只需选一次。** 用 `aicli --profile solo` 启动，或在终端聊天中输入 `/profile use solo`。下次在同一工作区直接运行 `aicli` 即可。
> 配置字段见 [配置参考](./configuration.md)，行为约定见 [设计说明](./design.md)。

---

## 1. 三条入口与命令语法差异（先看这张表）

| 入口 | 切换会话 profile | 说明 |
| --- | --- | --- |
| CLI（启动聊天） | `aicli --profile <ref>` 或 `aicli chat --profile <ref>` | 新聊天启动成功后记住选择，`auto` 除外 |
| 终端 TUI（`aicli chat` 内） | `/profile use <ref>` | 子命令式；裸 ref 会报「未知子命令」 |
| Web composer（会话输入框） | `/profile <ref>` | 参数即候选 ref；`use` **不是**它的子命令 |
| Web 设置页 | 无切换动作 | 只读列表/编辑器 + 项目绑定卡片，卡片给出会话内命令指引 |

`<ref>` 三种写法通用：注册名、`profiles.root` 下的目录名、profile 目录路径。

---

## 2. 选择与生效

新建 Profile 时可参考[内置模板与作业工具对照表](../aicli/profiles.md#按任务选择模板)。小幅修改选 `minimal`，日常开发选 `default`，需要当前代理独立完成时选 `solo`。Web 新建向导默认选中 `minimal`，可在确认页核对所选模板。

### 让每个工作区记住自己的 Profile

假设 `project-a` 和 `project-b` 是两个并列的工作区：

1. 在 `project-a` 运行 `aicli --profile solo`，进入聊天后输入 `/profile status`，确认显示 `profile: solo`。用 `/exit` 退出。
2. 仍在 `project-a` 运行 `aicli`。输入 `/profile status`，应仍显示 `solo`。
3. 在 `project-b` 运行 `aicli`，输入 `/profile use minimal`。以后 B 使用 `minimal`，A 仍使用 `solo`。

如果升级后 `aicli profile list` 里没有 `solo`，运行 `aicli profile seed`（聊天内用 `/profile seed`）补齐缺失的内置 Profile。该操作不会覆盖已有文件，也不会自动切换。

### 工作区如何确定

在聊天中输入 `/status`，查看 `Directory`。如果在两个目录启动后看到的根路径相同，它们就共用一份偏好。

`runtime.yaml` 中的 `workspace.root` 默认为 `.`（启动目录）。如果配置的根路径为空，终端会查找最近的 Git 仓库根目录，找不到时使用启动目录。

如果子目录是独立工作区，它只覆盖自己设置的项，其余逐项继承父目录。比如，子目录只用 `/stream off` 关闭流式输出，仍会继承父目录的 Profile。

### 新聊天如何选择 Profile

按以下顺序查找：

1. 显式 `--profile <ref>`。名称无效时直接报错，不覆盖已有选择。
2. 当前工作区保存的选择；没有记录时，继承最近一个设过该项的父目录。若保存的名称或路径已失效，启动时会告警并改用配置默认值。
3. 配置文件的 `profiles.default_profile`（也可由 `DEFAULT_PROFILE` 提供）。
4. 都未设置时，不绑定 Profile。

**`/profile off` 解除当前会话的绑定，只清除本工作区的 Profile 选择。** 例如，父工作区选择了 `solo`，子工作区选择了 `minimal`。在子工作区执行 `/profile off` 后，当前会话不再绑定 Profile；退出并重新运行 `aicli`，会再次继承 `solo`。模型、推理强度和流式输出等偏好不会被清除。

### 哪些操作会保存选择

| 操作 | 对工作区默认值的影响 |
| --- | --- |
| 新聊天 `--profile <ref>`（非 `auto`）、TUI `/profile use <ref>`、`/profile pick` 确认选择 | 成功后自动保存，不必再执行 `/profile save` |
| `--profile auto` | 路由结果只绑定当前会话，不改工作区选择 |
| `/profile status`、`list`、`show`、`diff`、`reload`，或取消选择 | 不改默认值；`reload` 只重新加载当前绑定 |
| `--resume`、`--session <id>` | 恢复已有会话，不用工作区偏好替换会话绑定，也不把恢复结果存为默认值 |
| `/profile save --to session`（或 `/profile save`） | 会话绑定已随会话保存；此命令不会撤销之前的工作区自动保存 |
| `/profile save --to workspace` | 把当前绑定保存到会话所属工作区，例如把继承来的选择固定下来；回执显示文件路径 |
| `/profile save --to config --yes` | 写入 `profiles.default_profile`，不覆盖已有工作区选择 |

工作区偏好保存在用户目录的 [`~/.aicli/workspace/<hash>/chat-prefs.yaml`](./configuration.md#工作区偏好文件示例)，不修改仓库里的 `.aicli/profile`。如果传入相对目录（如 `--profile ./profiles/team`），保存时会转成绝对路径，方便子工作区继承。

恢复历史会话后再主动切换，保存的是**该会话所属工作区**的选择。子代理会话中的切换不自动保存。Web 输入框里的 `/profile <ref>` 只切换目标会话，不设置终端的工作区默认值。

### 会话存储与旧版兼容

Profile 决定会话如何运行，不决定会话存在哪里。新启动的本地聊天默认共用 `~/.aicli/sessions/session_history.sqlite`。要指定其他存储，使用 `--session-dir` 或宿主的 `runtime.yaml` 中的 `sessions` 配置，不要修改 Profile。

恢复时直接用 `aicli resume <id>`，不必记住创建时的 Profile。若默认库没有这个 ID，CLI 会只读检查可发现的旧版 `profiles/<profile>/agents/<agent>/sessions/session_history.sqlite`。唯一命中时在原库续接，不复制或合并历史；多处命中时需用 `--session-dir` 指定目录。端口绑定只记录连接信息，不能证明当前库里有该会话。

会话列表和不带 ID 的 `resume` 只查当前库，不合并旧库。自动找到旧会话后，`/new` 会沿用当前运行配置，在共享库新建会话。显式指定 `--session-dir` 时，恢复和 `/new` 都使用指定目录，不会搜索其他目录。

### 其他启动方式

- 单独指定 `--agent`、运行 `aicli exec` 或 `aicli agent stdio` 时，不自动套用聊天工作区记住的 Profile。
- `--profile auto`：按**首轮提示词**路由，不覆盖工作区选择（`write/implement/fix/...` → `executor`、`plan/design/...` → `planner`、
  `search/inspect/...` → `explore`，未命中 → `executor`；可用 config `profiles.auto` 整体替换）。仅启动期解析，
  适合 `chat --prompt/--message` 与 `exec`；纯交互式 `chat`、`agent stdio` 没有首轮提示词，启动即报错并给出替代。
- `--agent <id>`：有 profile 时选 profile 内 agent；无 profile 时加载 portable agentdef（builtin / 项目 `.agents/agents`）。
- 切换**下一轮生效**：写入会话身份 + 删除 prompt 冻结锚点 + 驱逐空闲 actor；在途 turn 仍走旧面（回执里会说明）。
- 全新环境的可用集来自**首启播种**：首次引导把内置模板写进 user 层（仅当该层还没有任何 profile），
  来源标注是 `user`、与手工 `aicli profile create` 产物一致；它们只是"可用"，不写 `profiles.default_profile`，
  也不会自动生效（播种纪律见 [configuration.md §7](./configuration.md#7-参考样例与内置模板)）。

---

## 3. CLI 命令参考

```powershell
# 列表标注的是配置默认值；当前会话实际使用哪个 Profile，请在聊天中输入 /profile status
aicli profile list
aicli profile list .\profiles\review --output json

# 解析后视图：工具/skills/mcp/prompts/paths + token 估算（与真实会话同一解析逻辑）
aicli profile show coding
aicli profile show coding --agent explore --output json

# 校验（error 级退出码 1，可直接做 CI 门禁）
aicli profile validate coding

# 生成（内置模板列表见 aicli profile create --help）
aicli profile create my-coding --template coding --dry-run
aicli profile create my-coding --template coding --use --set-default
aicli profile create team --template docs --root .\profiles\team

# 分享闭环
aicli profile export coding                      # 缺省写 ./coding.zip
aicli profile export coding --out dist\coding.zip --dry-run
aicli profile import dist\coding.zip --to project
aicli profile import .\incoming\coding --name coding --dry-run
```

| 命令 | 关键 flag |
| --- | --- |
| `profile list [path]` | `--output text\|json`、`-j/--json` |
| `profile show <ref>` | `--agent <id>`、`--output`、`-j` |
| `profile validate <ref>` | 无额外 flag（退出码即结论） |
| `profile create <name>` | `--template <模板名>`、`--root <dir>`、`--use`、`--set-default`、`--dry-run`、`--force`、`--agent` |
| `profile seed` | `--root <dir>`、`--force`（仅补缺失文件，不覆盖已有文件） |
| `profile export <ref>` | `--out <zip\|dir>`、`--dry-run`、`--output`、`-j` |
| `profile import <path>` | `--to user\|project`（默认 user）、`--name <名称>`、`--dry-run`、`--output`、`-j` |

写回边界：`--root` 缺省 `profiles.root/<name>`，再缺省 `./profiles/<name>`；`--use` / `--set-default` 会额外更新
配置文件（共用写锁与分层写路由），失败时状态零改动。`export` 只读（不写 profile/配置/会话；符号链接与 `*.tmp`
不进包；上限 256 文件 / 单文件 2MiB / 总 8MiB），`import` 先校验、不覆盖同名、绝不自动激活。

---

## 4. 终端 TUI：`/profile` 命令面

```
/profile [status]                                  当前 profile：引用、来源、生效摘要
/profile list                                      可用 profile 列表
/profile show <name>                               只读预览：该 profile 将带来什么（不切换）
/profile diff [<name>]                             与当前对比：tools/skills/mcp/prompt 变化
/profile use <name>                                热切换（下一轮生效），记为本工作区默认
/profile pick                                      交互选择并记为本工作区默认
/profile reload                                    重新解析当前 profile（磁盘编辑后）
/profile off                                       回到无 profile 基线，清除本工作区的选择
/profile save [--to session|workspace|config] [--yes]   持久化默认 profile
/profile seed [--force]                            补齐用户层缺失的内置 Profile
/profile create <name> [--template <模板名>] [--to user|project] [--force]
/profile duplicate <ref> <name> [--to user|project]     复制（不覆盖同名）
/profile save-as <name> [--to user|project]        从当前会话固化差分（D24；不覆盖同名）
/profile edit [<ref>] [--open]                     打印 profile.yaml 路径；--open 拉起 $EDITOR
/profile rename <ref> <new-name>                   重命名（同层；含配置引用改写）
/profile move <ref> --to user|project              层级移动（跨层；同层拒绝）
/profile delete <ref> [--force]                    删除（引用检查 + 文件清单；--force 清空 default）
/profile export [<ref>] [--out <file|dir>]         导出 zip（默认 ./<name>.zip）
/profile import <包路径|目录> [--to user|project] [--name <名字>] [--dry-run]
/profile help                                      显示用法
```

要点：切换只收窄安全基线、不会放宽权限；`save-as` 固化的是与内置默认面的**差分**（prompt / 权限模式不在
`profile.yaml` 字段内，报告里逐项明示哪些没被包含）；复杂编辑建议走前端 Profiles 页。

---

## 5. Web：设置页与 composer

**设置页（Runtime Config → Profiles）**

- 列表：来源（`config` 注册项 / `root` / `layer`(user|project) / `default`，后端不产出 `builtin` 层）、状态（可解析 / 不可用 + 原因）、默认标注、行内「项目绑定」徽标。
- 编辑器：基础字段 / agent / overrides / 范围（层）四张卡片；保存走 PUT（带 `expected_mtime`，冲突 409，不合并）。
- 生命周期：创建（模板/复制/从会话固化）、导入导出、重命名、移动、删除——与 CLI/TUI 同一后端实现。
- 信任提示：工作区未信任时展示项目级提示词被扣留的说明与「信任并重载」动作。
- 项目绑定卡片（只读）：ref、工作区、来源、指针文件、目标目录、目标可用性、提示词扣留提示，以及会话内应用指引。

**composer**

- `/profile`（无参数）：弹出候选选择；`/profile <ref>`：直接切换（下一轮生效）。
- `/profile save-as <名称> [--to user|project]`：从当前会话固化差分。
- 只有宿主从 `GET /api/runtime/profiles` 的 `session_switch` 能力广告确认后端支持后，`/profile` 才注册；旧后端不注册，
  而不是注册后执行时报错。

---

## 6. 典型流程

### A. 创建一个 Profile 并设为配置默认值

```powershell
aicli profile create my-coding --template coding --dry-run
aicli profile create my-coding --template coding --use --set-default
aicli profile validate my-coding
aicli profile show my-coding
```

`--use` 注册名称，`--set-default` 设置配置默认值。已有工作区选择时，仍优先使用该选择。
如果只想在当前工作区使用已有的 `coding`，直接运行 `aicli --profile coding`，无需创建或修改配置。

### B. 会话内切换 / 看差异 / 回基线

```
/profile status            # 现在是谁、来源、生效摘要
/profile diff review       # 切过去会变什么（tools/skills/mcp/prompt）
/profile use review        # 切换（下一轮生效；回执含 cache_notice 与 warnings）
/profile off               # 回到无 profile 基线
```

Web composer 里第 3 步写作 `/profile review`。TUI 切换会更新本工作区新聊天的默认值，
不会改 `profiles.default_profile` 或其他正在运行的会话。`/profile off` 后新聊天重新使用父目录偏好或配置默认值。

### C. 从当前会话固化一个 profile（save-as）

```
/profile save-as team-review --to project
```

差分与落盘在后端完成；报告会说明写了哪些字段、哪些内容没有固化（prompt、权限模式等不在 `profile.yaml` 字段内），
并且**不会**自动激活新 profile——需要切换时再 `/profile use team-review`（或 composer `/profile team-review`）。

### D. 分享给同事

```powershell
aicli profile export coding --out dist\coding.zip     # 只读导出（符号链接/*.tmp 不进包，有大小上限）
aicli profile import dist\coding.zip --to user        # 先 validate；不覆盖同名；不自动激活
```

### E. 项目绑定：仓库里留一个指针，协作者显式采用

```yaml
# 仓库内：<workspace>/.aicli/profile
profile: coding                                       # 只允许单段安全 ref；不得写路径
```

协作者的路径：设置页 Profiles → 「项目绑定（本工作区）」卡片（ref/来源/目标状态/未信任提示）→ 在会话内
显式应用（TUI `/profile use coding`、composer `/profile coding`）。指针文件本身**不会**自动激活 Profile。
通过 TUI 显式选择后，终端会记住这位用户的工作区选择，不会替其他协作者改默认值。
指针文件非法或目标缺失时会明确报错，不会回退到 user/config/default。

### F. 未信任工作区的项目 profile

看到「项目级提示词未应用」提示时，收窄类声明（tools/skills/MCP）其实已经生效，只有 prompt/agent prompt 被扣留：

1. 设置页点「信任并重载」（写本机信任清单），或在 CLI 走 `/trust`；
2. 已在运行的会话执行 `/profile reload` 完整应用；
3. 撤销信任同样走 CLI `/trust`。

### G. CI 门禁

```powershell
aicli profile validate coding   # error 级问题退出码 1；warning 不影响退出码
```

---

## 7. 排错表

| 现象 | 原因 | 处理 |
| --- | --- | --- |
| TUI 里 `/profile coding` 报「未知子命令」 | TUI 的 `/profile` 是子命令式，裸 ref 不是合法子命令 | 用 `/profile use coding`（composer 里才是裸 ref） |
| composer 里 `/profile use coding` 报「没有 coding」 | composer 把整串当 ref 解析（`use coding` 不是 ref） | 用 `/profile coding`；不确定就 `/profile` 打开候选 |
| `profile show <x>` 报未知 profile | ref 不在任何来源，或同名被更高优先级来源覆盖 | 先 `profile list` 看 `source`；同名优先级：config 注册项 > `profiles.root` > project 层 > user 层 |
| 切换了但行为没变 | 切换下一轮生效；在途 turn 仍走旧面 | 看回执 `effective_at`/`in_flight_turn`；必要时 `/profile reload` |
| 启动摘要说提示词被扣留 | 工作区未信任（D29） | 信任工作区 + `/profile reload` |
| 项目绑定卡片显示「绑定不可用」 | 指针文件非法（绝对路径/`..`/未知字段/嵌入对象）或目标 profile 不存在 | 按卡片 error 修正 `.aicli/profile`；不会自动回退 |
| 保存 profile 返回 409 | `expected_mtime` 与磁盘不一致（别处改过） | 刷新列表后重试（不合并、不静默覆盖） |
| 「写入未落在预期路径」 | 配置分层把 `profiles` 段路由到归属层 | `aicli config path` 确认实际文件 |
| 两个目录启动后使用同一个 Profile | 子目录继承了父目录的选择，或两个目录指向同一个 `workspace.root` | 确认工作区根目录；若为独立工作区，可在子目录用 `/profile use <名称>` 单独指定 |
| 启动提示“工作区 profile 不可用” | 保存的名称或目标路径已失效，启动时会告警并回退到配置默认值 | 用 `/profile list` 查看可用项，再用 `/profile use <名称>` 替换，或 `/profile off` 清除本地记录 |
| 切换成功但提示保存失败 | 本次切换已生效，偏好文件未更新 | 检查 `chat-prefs.yaml` 的格式和写权限，修复后用 `/profile save --to workspace` 重试 |
| `agent.yaml` 里的 `tools` 不生效 / validate 报冲突 | 两个消费者形状冲突（解析器要 mapping、portable agentdef 要 list） | 工具策略改写到 `profile.yaml` 的 `agents.<id>.tools` 或 `agents/<id>/tools/policy.yaml` |
| `--profile auto` 启动即报错 | 纯交互式 `chat`/`agent stdio` 没有首轮提示词，不猜 | 用具体 profile，或改用 `chat --prompt/--message`、`exec` |

---

## 8. 常见误解

- **profile ≠ subagent 难度档位**：后者是 subagent 路由机制，与 `profile.yaml` 无关。
- **发现不是启用**：`profile list` 看到项目绑定、设置页卡片显示它可用，都不代表它已生效。
- **`--profile auto` 不是模糊匹配**：只按首轮提示词与规则表路由；命中不存在的 profile 按未知 profile 报错。
- **切换不会换模型/放宽权限**：provider/model/permission_mode 差异只报告（D30），需要显式改配置。
- **删掉绑定文件不会“回退到某个 profile”**：只表示无绑定；有会话已显式应用过的话，那个绑定仍在会话身份里，
  可用 `/profile off` 回到基线。
