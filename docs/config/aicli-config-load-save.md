# aicli 配置加载与保存架构梳理

> 范围：启动时 provider/model/reasoning effort 的解析链、运行中 `/provider` `/model` 等切换命令的持久化、保存后的重新加载时机。
> 代码版本基准：2026-09-19 主干。所有路径相对 `backend/`（未标注则位于 `cmd/aicli/commands/` 或 `internal/agentconfig/`）。

## 一、目录布局总览

| 位置 | 角色 | 典型内容 |
|---|---|---|
| `~/.aicli/`（用户层，decision D4 默认写目标） | 全局用户配置 + 运行数据 | `config.yaml`、`providers.yaml`（可选）、`runtime.yaml`、`.env`、`auth.json`、`presets.yaml`、`model_cards.yaml`、`workspace_directories.yaml` |
| `./.aicli/`（项目层，最高优先级） | 项目级覆盖，仅显式创建（`aicli init --project`）才出现 | `config.yaml`、`providers.yaml`（可选）、`runtime.yaml`、`mcp.yaml`、`model_cards.yaml`、`agent-worktrees/`、`memory/` |
| `~/.aicli/workspace/<hash>/`（D5 workspace 层） | 按工作区根路径隔离的聊天偏好 | `chat-prefs.yaml` |
| `~/.aicli/sessions/`、`chat-logs/`、`cache/`、`data/`、`logs/`、`.backups/` | 运行时数据，非配置 | `session_history.sqlite` 等 |

## 一之补、职责边界：config.yaml vs runtime.yaml（2026-10-03 梳理）

两个文件按"引导/入口层 ↔ 运行时执行层"分工，**同一个键只允许出现在一个文件**：

| 文件 | 职责 | 典型键 | 明确不包含 |
|---|---|---|---|
| `~/.aicli/config.yaml`、`./.aicli/config.yaml`（`agentconfig.Config`） | 引导与入口：选谁、连哪、偏好与开关 | `aicli.chat` 偏好、`profiles`、`supervision`、`log`、`skills_runtime`（技能系统**入口与对话行为**：`enabled`、`skill_dirs`、`mention_*`、`catalog_resident`、`discipline_block`、`argument_substitution`、`disabled_skills`）；未拆分时仍可含 `providers` | 运行时执行参数：workspace、agent 循环、工具与 sandbox、知识层、checkpoint、background、images、performance、hotReload、rollout、observe、lsp |
| `~/.aicli/providers.yaml`、`./.aicli/providers.yaml`（`agentconfig` fragment，可选） | provider/model 定义专用补充文档 | `providers`、`provider_groups`；不包含 `aicli`、`gateway`、`log` 等通用配置 | 凭据本体（继续用 `auth.json` / `api_key_ref` / `auth_ref`）；chat/routing 选择键仍在 `config.yaml` |
| `runtime.yaml` 层栈：`./.aicli/runtime.yaml`（project）→ `~/.aicli/runtime.yaml`（user），`internal/config.RuntimeConfig` | 运行时执行层：进程/引擎怎么跑 | `workspace`、`agent`/`agents`、`router`/`embedding`、`context`（compact/recall）、`tools`/`sandbox`、`knowledge`、`lsp`、`checkpoint`、`background`、`images`、`performance`、`hotReload`、`rollout`、`observe`、`catalog`（技能引擎侧） | providers/凭据、`aicli.chat`、`skills_runtime` 对话行为开关 |
| `skills_runtime.config_file`（config.yaml 内） | **仅"显式覆盖"指针**，不是开关、不是层栈成员 | `config_file: /abs/path/runtime.yaml` | 约定值（裸 `runtime.yaml`、`configs/runtime.yaml`、`backend/configs/runtime.yaml`、`.`）会被识别并忽略，自动回落到 `.aicli` 层栈；缺省（空串）同样走层栈 |

- **错放即告警**：把 runtime.yaml 专属顶层键写进 config.yaml（历史常见：`knowledge:`）会被全局加载器忽略，
  并在加载时告警（`config.yaml: top-level key "knowledge" belongs to runtime.yaml ...`）。
- **发现与指针解耦（2026-10-03 修复）**：chat 解析 `.aicli/runtime.yaml` 层栈不再要求
  `skills_runtime.config_file` 非空；该键仅保留"显式覆盖"语义（此前删除指针会静默放弃整个运行时层，
  与 runtime-server 的无条件解析行为不一致）。
- **开发目录布局**：`configs/runtime.yaml` / `backend/configs/runtime.yaml` **不是配置层**，仅在调用方
  显式传入时读取（如在引导配置中用 `skills_runtime.config_file` 指定绝对路径）；starter config 不再写入这两个约定值。

## 二、启动加载：分层合并（decision D3）

### MergeMode

由环境变量 `AICLI_CONFIG_MERGE` 控制（`config_layers.go`）：

| 模式 | 行为 |
|---|---|
| `off` | 历史单文件行为：层栈中第一个存在的候选文件生效 |
| `dry-run` | 只计算合并结果，不落盘 |
| `on`（默认） | 从低到高逐层深合并，高层只覆盖其显式写的 key；显式 `null` 为 Helm 式"屏蔽下层" |

`runtime-server --config` 选择引导配置。服务进程的运行参数默认只加载用户层（`GlobalRuntimeConfigLayerStack`），工作区 shell 配置按会话解析。Win7 运行参数文件名为 `runtime.win7.yaml`。

### bootstrap config 层栈（`ConfigLayerStack()`，从低到高）

```
1. ./configs/<name>        portable（随二进制/仓库附带）
2. ./<name>                legacy 散落文件
3. ./aicli.yaml            legacy 命名
4. ~/.aicli/<name>         user 层
5. ./.aicli/<name>         project 层（最高）
```

CLI 的 `runtime.yaml` 有独立层栈（`RuntimeConfigLayerStack()`）：`~/.aicli/runtime.yaml`（user）→ `./.aicli/runtime.yaml`（project，最高）。两层**合并**读取（`LoadMergedRuntimeConfigDocument`）：高层只覆盖其显式写的 key，低层其余设置保留；生效来源 = 最高存在层，写回落在最高可写层（全新安装创建 user 层）。

### provider 补充文档层栈（`providers.yaml`，可选，2026-11-17）

`providers.yaml` **不是完整配置候选**，不进入 `ConfigLayerStack()`：它只允许
`providers` / `provider_groups` 两个顶层键，由 `ProviderConfigLayerStack()` 作为
同层补充文档插入。合并顺序（低 → 高）：

```
1. ~/.aicli/config.yaml          user 主配置
2. ~/.aicli/providers.yaml       user provider 补充层
3. ./.aicli/config.yaml          project 主配置
4. ./.aicli/providers.yaml       project provider 补充层
```

- `SourcePath` / `ConfigFilePath` 永远取主配置层（最后存在的非 fragment 层），
  `DefaultWriteLayer` 也不会选 provider 文件。
- 已存在 provider 键按 origin 写回；新 provider 子树键写同层 `providers.yaml`
  （文件存在时）。混合了 `aicli.chat` 等多 section 的写入仍走主配置。
- 首次写入缺失的 provider 文件只创建最小骨架（`providers: items: {}`，0600），
  不会落全量 starter。
- `AICLI_PROVIDERS_FILE=off` 可紧急关闭；`--config` 显式路径和
  `AICLI_CONFIG_MERGE=off` 下不读取 provider 文件。
- `provider_groups` / `providers.default_provider` / `aicli.chat.default_provider`
  / `skills_runtime.gateway_provider_name` 若仍在主配置而 provider 在
  `providers.yaml`，删除 provider 会被跨文件引用检查阻断；先迁移或切换引用。
- 迁移：`aicli config split-providers`（默认 dry-run；`--write --keep-main`
  安全迁移，`--prune-main` 清理主配置副本）。

`configs/runtime.yaml` / `backend/configs/runtime.yaml` 是**开发目录布局，不再是隐式配置层**：CLI 解析顺序为「显式非约定覆盖 → `./.aicli/runtime.yaml` → `~/.aicli/runtime.yaml` → 空」，空表示使用内置默认值且不告警。只有调用方显式传入该文件时才读取（例如通过引导配置的 `skills_runtime.config_file` 指定绝对路径）；旧模板里遗留的这两个约定值会被识别并忽略，不会报"未找到配置文件"。

### 自动生成会话标题（Provider 级）

默认开启。可在工作区或 `aicli micro web` 的 Provider 编辑器中修改，也可以在对应的 `providers.items.<名称>` 下配置：

```yaml
session_title:
  enabled: true   # 不希望产生额外请求时设为 false
  model: ""       # 留空跟随会话模型，也可指定本 Provider 的其他模型
```

普通 `SessionActor` 会话（CLI、Web 默认 ReAct 对话）先显示首条有效用户消息的截断标题。首次主模型调用成功后，后台向**实际响应的 Provider** 额外发一次独立请求，可能计费。

所有协议（包括 Codex）都遵循同一规则。`session_title.model` 省略或留空时，标题请求跟随首个成功主请求实际使用的模型，包括模型别名映射和网关路由结果。只有显式填写该字段才会指定标题模型，且仍使用同一 Provider。清空已填写的模型名即可恢复默认行为。

标题请求只使用标题指令和首条消息文本（按出站隐私配置处理后最多 2000 字符），不继承主会话的历史、记忆或工具。生成结果限制为单行、最多 36 字符。超时、请求失败或标题无效时不重试，保留临时标题。手动改名优先；已有会话不批量补生成。子会话、团队任务及非 ReAct 的兼容直连路径不触发。

**Codex** 使用独立的临时线程、回合和缓存键，标记 `thread_source: thread_title`。唯一可用的工具是 `submit_title`，只能提交一个标题字符串；也接受结构化 JSON 回复。二者不能混用。工具提交直接结束任务，不进入主会话的工具执行器，不开放 Shell、文件、MCP 或图片生成权限。其他协议仍使用无工具的 JSON 请求。

标题请求保留 Provider 的鉴权和路由设置，但不会复用主会话的 `Session-Id`、`Thread-Id`、`X-Client-Request-Id` 或 `X-Codex-Turn-State`。`{session_id}` 按临时线程解析，不填入主会话的父会话、用户或项目标识。

`codex.identity_mode` 的缺省值按请求用途区分。普通聊天沿用 `legacy`；只有独立的自动标题任务缺省按 `full` 发送临时身份，不会改写 Provider 配置。显式设为 `legacy`、`headers` 或 `full` 时两者均遵守该模式。`legacy` 不自动增加线程路由头，`headers` 增加 `Thread-Id` 和 `X-Client-Request-Id`，`full` 再投影逻辑身份、窗口和轮次。前两种模式的标题请求体仍保留 `thread_source: thread_title` 操作标记，不含完整会话身份。上游连该标记也不接受时，可关闭 `session_title.enabled`。

Codex 标题请求默认按实际模型的内置模型卡选择工具格式。支持 Responses Lite 的模型在 `input` 中用 `additional_tools` 声明工具，其他模型使用顶层 `tools`，两者均为 `tool_choice: auto`。如果兼容网关只识别顶层 `tools`，可在该 Provider 下覆盖实际模型的配置：

```yaml
model_capabilities:
  "gpt-6.3-astra":
    use_responses_lite: false
```

`use_responses_lite` 同时影响 Codex 普通对话和自动标题的请求格式，不改变工具权限或 HTTP/WebSocket 传输选择。出站格式按请求别名显式值 → 实际模型显式值 → `*` 显式值 → 实际模型的内置卡解析。`true` 使用 Lite，`false` 使用标准 Responses；删除字段恢复继承。精确模型卡只配置上下文等其他能力时，仍继承 `*` 的格式选择。别名覆盖仅选择格式，不替换实际模型或其余能力。

`codex.request_profile` 是独立的兼容开关，省略或设为 `legacy` 保持原布局。仅对已验证的 Codex 网关启用 `cli`：

- 标准 Responses 将前导 system 和 developer 按原顺序逐项作为 developer 写入 `input`，不再合并成 `instructions`。普通 user、developer 和 Lite 的 `additional_tools` 使用客户端生成的稳定 ID；不改写上游原生消息和推理块。Lite 的工具位置和推理格式不变。
- 标准模式不把隐式本地预留作为 `max_output_tokens`，保留显式请求、环境覆盖和网关支持限制。推理有 effort 时默认 `summary: auto`，没有显式 verbosity 时不添加该字段。普通函数默认允许并行；显式并行设置、图像工具限制及宿主权限仍然有效。
- 标准模型摘要的工具声明为 `tools: []`、`tool_choice: auto`、`parallel_tool_calls: false`，不提供可调用工具；恢复后继续使用本会话原有工具。专用 `/responses/compact` 接口不受该开关影响，`cli` 不开启 V2 或 WebSocket。

例如网关要求标准 Responses、逐项指令和完整逻辑身份时，可在现有 Codex Provider 下合并以下字段。`identity_mode` 不负责选择请求格式或布局。`full` 为已确认的根线程发送当前轮次的 `root_turn_id`，不为缺少委派信息的子会话补造根轮次。客户端仍使用 AICLI 自身身份。

```yaml
codex:
  identity_mode: full
  request_profile: cli
model_capabilities:
  "*":
    use_responses_lite: false
  "example-lite-model":
    use_responses_lite: true
```

**上游限制**：切换声明格式不保证上游接受标题任务。2026-12-29 经 Magpie 测试 `pirten/gpt-6.3-astra` 时，网关在两种格式中都识别到了 `submit_title`，但均收到上游 400。若路由不支持独立标题请求，可在同一 Provider 的 `session_title.model` 指定支持该任务的模型，或设置 `session_title.enabled: false` 只保留本地临时标题。

### 模型卡片目录 `model_cards.yaml`（provider 元数据）

模型卡片目录独立于上面的 bootstrap 层栈，按**低 → 高**五层加载
（`internal/providerops/catalog.go`）：

1. 内嵌 builtin（`go:embed configs/model_cards.yaml`）
2. `aicli.model_cards.builtin_path`
3. `~/.aicli/model_cards.yaml`（`aicli.model_cards.user_path` 可覆盖）
4. `./.aicli/model_cards.yaml`（`aicli.model_cards.workspace_path` 可覆盖）
5. `--model-cards <path>`（请求级附加，最高）

合并维度（`internal/modelcard/layers.go`）：

- `provider_templates` / `cards` 以 `id`（大小写不敏感）为身份做字段级深合并：
  高层覆盖同名标量与数组（列表整体替换、不拼接），低层独有字段保留；
- 不同 id 的卡片并集保留，匹配阶段按 `priority` → 匹配分 → 层序
  （工作区 > 用户 > builtin_path > 内置）排序后逐字段补齐；
- 同一文件内重复 id 视为错误：strict 中止，非 strict 丢弃该层并记 warning；
- 某层读取/解析/校验失败在非 strict 下只 warning 并跳过该层，低层结果不受影响。

开关：`aicli.model_cards.enabled=false` 关闭整条链（显式 `--model-cards` 例外）；
`aicli provider refresh-model-cards` 提供 `--no-user-cards` /
`--no-workspace-cards` 跳过对应层。探测结论（`provider model-probe`）仍只写
用户层 `~/.aicli/model_cards.yaml`，用户层或工作区层已有同 id / 同
template × model 手工卡时跳过不写。

### `.env` 发现（`bootstrap.go`）

与 config 层栈同目录派生，按最高优先级先到先得：

```
./.aicli/.env  →  ~/.aicli/.env  →  ./.env  →  configs/.env
```

godotenv **不覆盖已有进程环境变量**——因此 `~/.aicli/.env` 的 `PROVIDERS_DEFAULT=gemini_local` 能盖过 config.yaml 中 `${PROVIDERS_DEFAULT:-nvidia}` 占位符（参见 2026-09-19 gemini_local 排障记录 `docs/debug/tool-output-artifact-cascade-debug-20260919.md`）。

## 三、启动保存：写路由（decision D3 / D4）

- **写目标路由**（`config_write_route.go`）：merge 模式开启时，加载阶段记录 `ConfigOriginFiles`（每个 key 来自哪一层）。写入时按 key 的 origin 找归属层；跨层写入取最高层；新 provider 子树 key 落同层 `providers.yaml`（文件存在时），其它新 key 落最高可写主层。安全前提：merge on + 路径在层栈内 +（至少一个 origin 或 provider 子树目标 fragment）。
- **provider 补充层**：provider 文件是 fragment，不是完整配置；`SourcePath`/`ConfigFilePath`/`DefaultWriteLayer` 均排除 fragment。混有 `aicli.chat` 等多 section 的写入不会被路由进 provider 文件；`UpdateAICLIChatPreferences` 只按 `aicli.chat` 键路由。
- **默认写目标**（D4）：无显式路径时一律写 `~/.aicli/<config>`（`ResolveWritableConfigPath`）；project 文件只在显式创建时出现。runtime.yaml 的 fallback 同理（`RuntimeConfigWriteTarget`）。
- **文档级 diff 写回**（`config_merged_document.go`）：`ApplyMergedDocumentChanges` 把 merged 与 updated 的叶子差异写回各自拥有该 key 的层；消失的 key 写显式 `null` 屏蔽；不重写未触碰的层，保住 `${VAR}` 占位符和手工格式。`GET /config/document` 把 merged 视图同时喂给 CLI 与 Web UI，三方看到同一份有效配置。

## 四、Chat 偏好的三级持久化

**终端新聊天的 Profile**：`--profile` > 工作区选择（含父目录继承）> `profiles.default_profile` > 无绑定。工作区的 `aicli.chat.default_profile` 只在 `chat-prefs.yaml` 中生效。恢复会话不套用工作区的 Profile。示例见 [选择与生效](../profile/usage.md#2-选择与生效)。

**其他聊天偏好**（以 provider、model 为例）：启动时先用 Profile 的 provider/model 补齐未指定的启动选项，再按以下顺序解析：

```
启动选项 > session 恢复上下文 > workspace 偏好 > 配置 aicli.chat > 交互式选择器 > provider 默认
```

| 层 | 文件 | 作用域 |
|---|---|---|
| 全局 | `~/.aicli/config.yaml` 的 `aicli.chat` | 所有 cwd 共享 |
| workspace | `~/.aicli/workspace/<hash>/chat-prefs.yaml` | 写入会话所属工作区，读取时逐项继承父目录 |
| session | session store 的 `Metadata.Context` | 单次会话恢复 |

**工作区标识**（`chat_persistence_workspace.go` 的 `projectIDForPath`）：对清理后的工作区根路径计算 SHA-256，取前 8 字节转为十六进制。恢复会话后使用会话绑定的工作区，不随启动目录变化。

**读写**：`resolveWorkspaceChatPreferences` 从父目录到当前工作区逐项合并偏好，读取失败只告警。`SaveWorkspaceChatPreferencesForPath` 只合并当前工作区文件和本次更新，不把继承的值复制到子目录，也不调用修改 `config.yaml` 的 `UpdateAICLIChatPreferences`。

**失效处理**：恢复会话的 provider 若已停用，且无法按 protocol 找到替代项，继续查找工作区、配置和默认值。工作区和配置中的 provider 也必须已启用。

## 五、聊天启动决策流

1. 进程启动：从 `StartupDotEnvSearchPaths` 找第一个 `.env` 注入环境（不覆盖已有）
2. `ConfigLayerStack` 定位 config（off 模式取第一个存在的；on 模式深合并 + 记录 origins）
3. `resolveChatStartupProfileState` 解析 Profile；`applyProfileDefaultsToChatOptions` 补齐启动选项
4. `resolveChatProviderChoice` 按上节顺序选择 provider，最后依次尝试 `providers.default_provider` 和第一个启用的 provider
5. `resolveProviderExecutionContext` 确定协议、adapter 和 baseURL
6. `resolveChatModelChoice` 解析模型。交互选择新 provider 时跳过旧的模型偏好；否则工作区模型仍须适用于当前 provider
7. 新聊天启动成功后，`persistChatStartupPreferences` 只保存显式指定的非 `auto` Profile 和交互选择的偏好。`--model` 等一次性参数不会被写回，恢复会话也不会触发这次保存

### 复制 Provider

- 主前端：在 Provider 行的「更多操作」中选择「复制为新 Provider」，修改建议名称后选择「复制到草稿」，最后保存配置。原有「复制创建配置」仍只写入剪贴板。
- aicli Micro Web：在「配置 → Providers」中选择「复制」，确认名称后「复制并保存」。`POST /web/api/config/providers/copy` 接受 `source`、`target` 和可选的 `include_auth`，只返回状态和新名称。写入遵循 `providers.yaml` 分层规则。

副本保留启用状态、模型能力、代理和扩展字段，不改变默认 Provider、分组或源配置，不复制账户缓存。名称不区分大小写检查冲突。默认排除 API Key、认证引用和常见认证头（`Authorization`、`Proxy-Authorization`、`X-API-Key`、`API-Key`、`Cookie`）。自定义请求头和代理仍可能包含敏感信息，切换地址前请检查。勾选复制认证时，内联密钥一并复制，Key Store 引用仍指向同一条凭据；如需独立更换密钥，请勿复用引用。

### Codex WebSocket

在主前端编辑 Provider，选择 `codex` 协议后打开「连接与凭据 → Codex WebSocket」。在 aicli Micro Web 中，选择该协议后，Provider 编辑弹窗会在 API Key 下方显示相同的设置。单个模型仍可在模型编辑器中选择传输方式。

对 Codex Responses 流式请求，供应商设为「优先使用 WebSocket」即可让未指定传输方式的模型使用 WebSocket。模型选择 HTTP 或供应商强制 HTTP 都会禁用 WebSocket。供应商未声明时，运行时直连与网关按模型偏好（含模型卡）决定，两者都未声明时使用 HTTP。独立 CLI 直连执行器要求供应商显式启用。

以下是供应商条目中的最小启用示例，省略的选项由运行时计算，保存时无需写入默认值。

```yaml
protocol: codex
codex:
  supports_websockets: true
```

| `codex.websocket` 下的字段 | 未设置时 | 可选行为 |
| --- | --- | --- |
| `reuse` | 同一会话内复用连接 | `false` 每次请求新建连接，同时关闭隐式增量和预热 |
| `incremental` | 开启。仅在同一连接上确认历史前缀和请求属性匹配时发送新增输入 | `false` 每轮发送完整历史，继续复用连接 |
| `startup` | `prewarm`，尝试一次空输入预热 | `connect` 只预连接，不发空请求；`"off"` 等首轮才连接，不预热 |

交互式 `aicli chat` 启用流式输出、使用本地运行时且直连路由已确定时，首屏显示后会在后台尝试建立连接。**即使尚未输入消息，服务端也可能收到带认证的握手和预热请求**。如需避免提前连接 Responses 端点，请将 `codex.websocket.startup` 设为 `"off"`。已有初始消息、脚本执行或需要网关动态选路时，不提前选账号，等首轮确定路由后再按配置处理。

预热帧使用 `generate: false` 和空 `input`，不上传对话历史、动态指令、工具定义或授权内容。它不创建业务轮次，也不保证上游免费。用户输入先到时，已就绪的连接直接交给首轮；首轮等待后台预热的宽限期最多为 100 毫秒，超时就取消预热，正常请求另计。连接断开或缓存代次变化后，下一轮发完整历史。没有可靠会话和轮次标识的业务请求只用单次连接。调试日志中的 `transport_prewarm=true` 标记预热事件，不能将其计为业务请求。

手写 YAML 时，`reuse: false` 不能与 `incremental: true`、`startup: connect` 或 `startup: prewarm` 同时使用。中转服务无法正确续接历史时，先尝试只关闭增量。若服务不接受空预热请求，再把启动方式设为 `"off"`。

### 模型请求的 User-Agent

在 micro web client 和 frontend 的模型编辑器中，先选择 User-Agent 模式，再填写该模式需要的值。配置位于 `providers.items.<provider>.model_capabilities`：

```yaml
model_capabilities:
  model-a:
    user_agent_mode: inherit
  model-b:
    user_agent_mode: codex
    codex_version: "0.180.0"
  model-c:
    user_agent_mode: custom
    user_agent: "MyClient/1.0"
```

- **继承**：不覆盖 provider / 全局请求头。未配置时默认继承；显式 `inherit` 还会阻止模型卡为此模型补入 UA。
- **Codex 风格**：只保存版本号。发请求时按运行时主机生成，例如 `codex_cli_rs/0.180.0 (Windows 10.0.26300; x86_64; WindowsTerminal)`。主机不是打开页面的浏览器，无法获取的环境信息显示为 `unknown`。
- **自定义**：按文本发送。即使填入 `0.180.0`，也不会自动展开。旧配置中单独的 `user_agent` 仍按自定义处理，包括已展开的 `codex_cli_rs/...`。如需随主机变化，请手动切换到 Codex 风格并确认版本号。

### 模型级压缩方式

`providers.items.<provider>.model_capabilities.<model>.auto_compact_mode` 决定**如何压缩**，与触发阈值分开设置。省略时可继承模型卡的偏好。

- `auto`：自动选择。`supports_remote_compact: true` 时优先使用原生协议，否则使用模型摘要。
- `summary`：模型摘要压缩。通过普通模型接口生成摘要，不是离线模式；摘要不可用时保留规则兜底。
- `native`：原生协议压缩。使用供应商专用接口，例如 Codex 的 `/responses/compact`。自动压缩时若接口不可用，会尝试模型摘要。
- `deterministic`：本地规则摘要，不调用模型。
- `custom`：自定义文件交接。与模式同级填写 `auto_compact_prompt` 和 `auto_compact_resume_prompt`，两个编辑器会为新配置预填简短提示词。模型调用 `write` 写入文档，再按续接提示词读取同一路径。`{{file}}` 只替换为同一个 `HANDOFF-<UUID>.md` 文件名，可在两段中指定 `./tmp/{{file}}`，也可使用固定路径 `notes/next.md`。详见[自定义文件交接](../compact/README.md#自定义文件交接custom)。

旧配置中的 `local`、`remote` 需分别改为 `summary`、`native`。`supports_remote_compact` 仍是能力声明，不是压缩模式。详见[上下文压缩](../compact/README.md)。

`providers.items.<provider>.codex.remote_compaction` 单独选择 Codex 原生压缩协议。省略或 `v1` 使用专用 `/responses/compact`，仅确认网关支持时设 `v2`。V2 在该供应商的普通 Responses 路径通过 HTTP/SSE 发送 `compaction_trigger`，不使用 WebSocket。此开关不改变模型的 `supports_remote_compact`、压缩触发阈值、`request_profile` 或身份设置。

两个前端都可在编辑 `codex` 供应商时设置「Codex 原生压缩协议」：主前端进入「连接与凭据」，AICLI Micro Web 在供应商表单中、Codex WebSocket 设置上方选择。「默认（V1）」删除 `remote_compaction`，另两项显式写入 `v1` 或 `v2`。此选择适用于该供应商下所有使用原生压缩的模型，即使强制 HTTP 也可用。模型级的「原生压缩接口」仅声明支持能力，不能切换协议版本。

例如，在现有 Codex 供应商下配置（将 `example-model` 替换为实际模型名）：

```yaml
codex:
  remote_compaction: v2
model_capabilities:
  example-model:
    supports_remote_compact: true
    auto_compact_mode: auto
    compact_reasoning_effort: high
```

V2 需要 `response.completed` 的成功终态和唯一的可回放加密压缩块。普通文本、截断、重复或冲突的压缩块都不算成功。自动模式失败后可转入一次既有摘要流程，不再尝试 V1；明确指定原生探测、取消或上游拒绝历史时不改写历史重试。

`aicli exec --disable-tools` 的纯文本请求在 V2 压缩和摘要回退时同样省略工具声明和工具控制字段，包括 Lite 的 `additional_tools`。这与只禁止执行、仍保留工具前缀的权限策略不同；后者不会因此丢失会话工具快照。

### Codex 压缩后的会话

`compact_session_strategy` 与 `auto_compact_mode` 同级。`codex` 保留上游线程并推进窗口，`new_session` 另开上游线程但保留本地聊天。优先级是具体模型、`*`、默认 `codex`。清空表示继承。`native` 不允许搭配 `new_session`；`auto` 需要跨线程时选择可移植摘要。

```yaml
providers:
  items:
    example:
      protocol: codex
      compact_session_version: 1
      model_capabilities:
        '*': {compact_session_strategy: codex}
        isolated: {auto_compact_mode: summary, compact_session_strategy: new_session}
```

没有版本号、也没有显式策略的旧 `custom` 配置按原行为迁移到 `new_session`。新配置建议写明版本号。更改在下次成功压缩时生效，不重新绑定已保存窗口。

### 模型级按计数自动压缩

同一份 `model_capabilities` 还可以为模型配置按计数触发的自动压缩：

```yaml
model_capabilities:
  model-a:
    auto_compact_mode: summary
    auto_compact_round_limit: 20
    auto_compact_round_mode: request
```

- `auto_compact_round_mode: turn`（省略时默认）：按同一次模型输入中的 **`user` 消息数 + `assistant` 消息数** 计数。以 `user` 发送的上下文、提醒和压缩摘要都算；一条消息中的多个内容块或多个工具调用仍只算 1 条。工具结果不计。
- `auto_compact_round_mode: request`：按该 provider/model 成功完成的模型请求计数；带工具的回合中每次实际模型请求各计一次，失败请求、工具调用本身和摘要请求不计入。
- 达到 `auto_compact_round_limit` 后，在下一次业务模型请求前检查压缩。会话压缩成功后，`turn` 按新窗口的请求消息重新计数，所有模型的 `request` 计数归零。计数可随 SQLite 会话恢复，不代表上游配额。
- `auto_compact_round_limit: 0` 或省略会关闭该触发器，且不影响 token/比例阈值、`auto_compact_mode` 或原生协议压缩能力。

例如，Codex 请求将 `AGENTS.md` 和环境信息合成一条 `role: user` 消息，用户提问是另一条。若该请求还携带 12 条助手消息，上限为 80，状态栏显示 `[2+12] 14/80 turn`。本次新生成的回复在下次作为输入发送前不计入，工具续请求再次携带相同上下文也不重复累加。详见[按计数触发](../compact/README.md#按计数触发)。

### 模型级上游预算和最低要求

| 界面 | 配置模型 | 查看当前会话 |
| --- | --- | --- |
| React 工作台 | 设置 → Provider 配置 → 编辑 → 模型配置 → 选择模型 → 配置策略。应用后点「保存 provider」，再点「保存到文件」。 | 会话详情 → 会话用量；点「完整用量」查看近期发送和归档。 |
| aicli Micro Web | 配置 → 编辑 Provider → 点击模型名 → 配置策略。应用后在 Provider 表单点「保存」。 | 分析 → 范围：当前会话 → 展开「上游会话预算与最低要求」。全局范围不显示单会话预算。 |

「暂无上游会话快照」表示没有可展示的快照，不代表用量为零。保存模型策略不会补造历史用量。

模型详情中的「自动压缩与会话策略」展示生效摘要。点击「配置策略」在原 Provider 弹窗内切换到策略面板，修改时可查看预览。组合无效时会显示原因并禁用「应用配置」。

- **压缩条件**：各项条件按「或」判断，先满足的条件触发同一套压缩流程。
  - **Token 用量**：正数 Token 阈值优先于比例。
  - **消息与请求次数**：当前窗口的成功业务请求次数和消息数可分别设置。旧 `turn` 卡新增正请求阈值时，只有仍生效的旧消息阈值才会转存到 `auto_compact_message_limit`，不会覆盖已有或继承的值（含 `0`）。
  - **上游会话限额（Codex）**：同一上游会话的助手轮数或实际发送次数达到「上限 − 预留」时交接。**80 轮、95 次、各预留 5 是可选模板，不是默认值。**
- **压缩方式**：选择压缩模式和原生压缩接口开关。Codex 还可选择压缩后沿用会话或新建上游会话。启用任一上游硬上限时，必须选择或继承「新建上游会话」。即使窗口条件更早触发，压缩成功后也会更换上游会话，保留本地聊天。
- **最低要求**：可填入五项验收模板。最低要求不触发也不推迟压缩。
- **交接提示词**：选择自定义文件交接后，可编辑交接和续接两段提示词。两段应指向同一路径，默认是工作区下的 `./.tmp/{{file}}`。

**「应用配置」只更新当前模型的草稿**，仍需按上表保存。「恢复继承」清空当前模型各分区的策略设置，需应用并保存才会写入文件。在策略面板点「取消」、右上角关闭或按 Esc，都会丢弃本次未应用的修改并返回模型详情。

参见[可加载的 Codex 配置示例](../../backend/docs/config/examples/codex-session-budget.yaml)。只合并需要的模型卡字段。

| `model_capabilities.<model>` 下的字段 | 含义 |
| --- | --- |
| `auto_compact_message_limit` | 当前窗口 `user + assistant` 消息阈值。设置后替代旧 `turn` 阈值（包括显式 `0`），不替代旧 `request` 成功请求阈值。 |
| `auto_compact_assistant_turn_limit`、`auto_compact_assistant_turn_reserve` | 当前上游线程的助手轮上限和交接预留。一次回复含多个工具调用仍是一轮。 |
| `auto_compact_call_limit`、`auto_compact_call_reserve` | 同线程的实际发送上限和交接预留。工具执行本身不扣次数，合并回传算一次，重发另算。 |
| `session_requirements` | 同一上游线程的最低要求。模板为 `min_user_interactions: 2`、`min_history_assistant_messages: 15`、`require_system_instruction: true`、`require_valid_tool_definition: true`、`min_paired_tool_calls: 1`。仅作验收，不自动补发。 |

**继承和保存**：以上字段及 `session_requirements` 的各子项按具体模型 → `*` 逐项解析。留空或删除覆盖项恢复继承；`0` 关闭对应计数限制、最低要求或预留，`false` 关闭对应布尔要求。刷新、探测和导入模型时保留本地策略。`model_capabilities["*"]` 是默认卡，`supported_models` 中的通配项是支持规则，均不是可选择或探测的模型 ID。

**校验继承后的组合**（[代码](../../backend/internal/agentconfig/session_policy.go)）：

- 数值均为非负整数。启用任一上游硬上限时必须使用 Codex 协议和 `compact_session_strategy: new_session`，不能搭配 `auto_compact_mode: native`。可选择 `deterministic` 在本地生成检查点。
- 各启用维度都要求 `0 ≤ 预留 < 上限`；上限为 0 时相应预留不生效。普通请求达到任一 `上限 − 预留` 即准备交接，示例为 **75 轮或 90 次**。
- `min_history_assistant_messages` 必须严格小于每个启用维度的交接线；若要求至少一组配对，此项校验按至少 1 条历史计算。原因是新回复要到下一次请求才成为输入历史。例如最低历史 15、上限 20、预留 5 会被拒绝。通过校验不保证任务自然达标。

更多计数、换代和证据边界见[上游预算与验收](../compact/README.md#上游预算与验收)。

### Codex 请求明细与回放

输入 `/status` 查看当前窗口、供应商和模型的**最近一次成功请求**。`Logical history` 是投影前的角色数和模型输出数，`Full input` 是本次完整的 Responses 输入项数，`Assistant text` 只计带非空 `output_text` 的助手消息。纯工具调用不会多算一条正文。`WebSocket frame` 单列实际帧的项数和字节数，增量帧不代表完整历史。相同数据可从 `/debug/chat/status` 的 `last_codex_request` 读取。

不设轮次上限也能查看明细；底栏不增加这些字段。重试不会累加，失败保留上次成功值。压缩提交后，直到新窗口首次请求成功前不显示旧明细。

`providers.items.<provider>.codex.supports_internal_replay` 仅适用于 Codex 协议。默认仅对 OpenAI API 和 ChatGPT Codex 的 HTTPS 端点回放内部归属、普通输出密文及加密工具参数。仅在确认中转端点支持这些字段时设为 `true`，设为 `false` 可显式关闭。此设置不改变原有路由隔离，也不会删除合法的推理或压缩密文。

## 六、运行中切换：一条命令的三段式处理

### (1) 命令入口（chat_model_switch.go）

| 入口 | 位置 | 行为 |
|---|---|---|
| `handleProviderCommand` | chat_model_switch.go:37 | 裸 `/provider` 打开 provider→model→reasoning 三级 picker；带参数直接应用；`/provider status` 只读打印；`/provider refresh [name…] [--all] [--dry-run]` 重新拉取端点 `/models` 并写回 `supported_models` / `model_capabilities`（`chat_provider_refresh_command.go`，与 web「获取模型列表」同源语义，下一回合生效） |
| `handleModelCommand` | chat_model_switch.go:79 | 裸 `/model` 只开 model picker；带参数直接应用 |

统一交互输出模式下先走结构化路径（`executeStructuredProviderCommand`；chat_command_result.go:233-243 注明 `/provider` `/model` 已完全迁移），返回 `ChatCommandResult`，`OpenModelPicker` 作为 effect 再开 picker。

`/provider refresh` 的 `refresh` token 在 `parseModelCommandRequest` 之前由 `parseChatProviderRefreshCommand` 拦截，确保它不会退化成 provider 名 / 模型名；写配置成功后重载会话配置并对账当前 provider（`refreshChatSessionAfterProviderModelRefresh`）。

模型列表（picker）第一行是「⟳ 刷新模型列表」（`buildModelPickerItemsWithRefreshRow`，chat_model_picker.go），选中即调用 `refreshChatPickerProviderModels`（chat_provider_refresh_command.go）重新拉取该 provider 的 `/models` 并写回 `supported_models` / `model_capabilities`，随后把列表重开在原位；`/model` 与 `/provider` 的模型阶段共享这一行，目录为空时也不再提前退出（刷新/手动添加仍可把模型写回配置）。

刷新/添加/删除的结果以**副屏内回执**呈现：picker 全程持有 alternate screen lease，transcript 在其间不可见，若只写 `renderChatCommandResult`，则「清单没变（已是最新）」与「刷新失败」两种结果在屏幕上都无法与「没按」区分。故模型阶段循环用跨迭代的 `stageSummary/stageDetail` 承载回执——摘要进 picker header（`chatModelPickerModelStageSubtitle(providerName, stageSummary)`），详情进刷新行 `Preview`（`buildModelPickerItemsWithRefreshRowDetail`；回执结构 `chatModelPickerRefreshReceipt` 与 `refreshChatPickerProviderModelsWithReceipt` 在 chat_provider_refresh_command.go）。无回执时 header 文本与 items 均与旧的 `buildModelPickerItemsWithRefreshRow` 逐字一致（`refreshIndex=0/addIndex=1/optionIndexOff=2` 契约不变）。

### (2) 内存切换（`applyRuntimeModelSwitch`，chat_model_switch.go:171）

纯内存变更，立即生效：

| 行号 | 操作 |
|---|---|
| :184 | `config.ApplyModelMapping` 应用模型映射 |
| :193-205 | 按模型能力目录（`reasoningEffortCatalogForModel`）决定是否弹 reasoning 选择 |
| :212 | `session.Model = resolvedModel` |
| :213 | `session.ReasoningEffort = reasoningEffort` |
| :214 | `session.BaseURL = buildProviderURL(...)` 按 URL 模板重建 |
| :215 | `session.ContextWindowTokenCount = 0` 上下文窗口重置 |
| :219 | `syncRuntimeSessionFromChat` → 持久化到 session store |
| :220 | `refreshLocalRuntimeAfterModelSelection` → 刷新本地运行时 |

`refreshLocalRuntimeAfterModelSelection`（chat_actor_host.go:1264）通过 `SessionHub.StopContext` 停掉旧运行时上下文，下一个请求按新 model/baseURL 重建——即"切换后无需重启即生效"的机制。

### (3) 双层持久化

**第一层：session store（会话级，立即写）** — `syncRuntimeSessionFromChatMode`（chat_session.go:662）把当前 chat 态快照进 runtime session 的 `Metadata.Context`：

| key | 来源 | 行号 |
|---|---|---|
| `provider_name` / `provider_protocol` | session.ProviderName / GetProtocol() | :681-682 |
| `model` / `reasoning_effort` | session.Model / NormalizeReasoningEffort | :683-684 |
| `requested_*` / `effective_*`（provider/model/effort/permission） | 对应 session 字段，空值删除 | :685-702 |
| `stream` / `fast_mode` / `disable_tools` / `debug_mode` | session 开关 | :709-712 |
| token 计数族 | session 各计数器，0 值删除 | :715-744 |

随后 `SessionManager.Update`（不存在则 `Save` 兜底，chat_session.go:789-797）落库。**注意：这只在恢复该会话时生效，不构成跨会话默认值。**

**第二层：workspace 偏好（跨会话默认值，D5）** — `persistModelCommandPreferences` → `persistChatPreferences` → `saveSessionChatPreferences`：

```go
saveSessionChatPreferences(session, config.AICLIChatPreferenceUpdate{
    DefaultProvider: ..., DefaultModel: ..., ReasoningEffort: ...,
})
```

写入 `~/.aicli/workspace/<hash>/chat-prefs.yaml`，不写全局 `aicli.chat`。优先按会话工作区锚点或持久化的 `workspace_path` 定位，仅无绑定时回退到 cwd。读取时逐键继承父目录，写入时只更新本目录，失败只告警。

新聊天的 `--profile <ref>`（`auto` 除外）和 TUI `/profile use`、`/profile pick` 成功后自动保存 `aicli.chat.default_profile`。旧版 `/profile save --to workspace` 写入的 `profiles.default_profile` 可兼容读取，下次写入时迁移。`/profile off` 只清除本目录的 profile 选择。

### 其他配置命令对照

| 命令 | 持久化函数 | 写入字段 | 位置 |
|---|---|---|---|
| `/model` `/provider` | persistChatPreferences | provider+model+reasoning | chat_model_command.go:434 |
| `/reasoning_effort` | saveReasoningEffortCommandPreference | reasoning_effort | chat_reasoning_command.go:247 |
| `/stream` | saveStreamCommandPreference | stream | chat_stream_command.go:139 |
| `/fast` | saveFastCommandPreference | fast_mode | chat_fast_command.go:140 |

共同模式：**写 workspace 偏好文件 + 同步内存镜像 `session.Config.AICLI.Chat`**（如 chat_fast_command.go:151-156），使运行中会话继续读到一致值。

## 七、重新加载的三个时机

| 时机 | 加载点 | 效果 |
|---|---|---|
| 会话内即时 | 切换命令直接改内存 + `SessionHub` 停旧上下文重建 | 无需任何"重载"，下一请求生效 |
| 同 workspace 下次启动 | `resolveChatProviderChoice`（chat_preferences.go:112）→ `LoadWorkspaceChatPreferences` 读 chat-prefs.yaml | 偏好按 flag > session > workspace > config 链生效，picker 不再弹 |
| `/resume` 恢复会话 | session 恢复分支读 `Metadata.Context` 的 storedProvider/model/effort（chat_preferences.go:84-107） | 带失效降级：provider 不在启用集合时退回偏好链，不硬报错 |

## 八、全链路总图

```
启动:  .env 注入 → config 层栈加载(记 origin) → 偏好链解析 provider/model/effort
       flag > session context > workspace chat-prefs.yaml > aicli.chat > 选择器 > 默认
运行中: /model /provider /stream /fast /reasoning_effort
       → 内存切换(立即生效) + SessionHub 上下文重建
       → session store (Metadata.Context, 会话级)
       → workspace chat-prefs.yaml (目录级默认值, 下次启动加载)
保存:  chat-prefs.yaml 原子写; 全局 config.yaml 仅经写路由/配置 TUI 改动
重载:  会话内免重载; 下次启动按同一偏好链自然读到新值
```

**分层职责总结**：全局 config.yaml 走分层合并 + 写路由（D3/D4）；chat 偏好走 workspace 哈希目录（D5）；session 上下文走 `Metadata.Context`（带失效降级）。三层各有明确职责，互不越界。
