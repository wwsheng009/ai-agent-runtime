# aicli FAQ

常见启动、登录、模型切换与环境问题。快速上手见 [quickstart.md](./quickstart.md)；完整配置说明见 [install.md](./install.md)。

## 1. 找不到配置 / `providers` 为空

先确认当前实际加载了哪个配置：

```bash
aicli config
aicli config --output json
```

常见原因：

- 还没执行 `aicli init --global` 或 `aicli login`
- 用户级 `~/.aicli/config.yaml` 不存在，当前 cwd 下也没有可用的项目级配置
- 当前加载的配置里 `providers.items` 仍为空（只初始化了 starter，还没 login）
- 从仓库根运行时，误以为会自动读取 `backend/configs/config.yaml`（默认不会）

说明：**项目级 `./.aicli/config.yaml` 优先级高于用户级 `$HOME/.aicli/config.yaml`**；两边都存在时以项目级为准（默认单文件语义：只加载命中的那一个文件，低层不补键）。若你只想用用户级配置，用 `aicli -c ~/.aicli/config.yaml …` 显式指定。

处理建议：

```bash
aicli init --global
aicli login --provider openai --protocol openai --base-url https://api.openai.com --api-key sk-... --set-default
# 或显式指定配置
aicli -c ~/.aicli/config.yaml config
```

## 2. `aicli login` 校验 models endpoint 失败

优先用 dry-run 排查，不写配置：

```bash
aicli login --provider openai --protocol openai --base-url https://api.openai.com --api-key sk-... --dry-run --json
```

检查项：

- `base_url` 是否正确（不要把完整 chat path 写进 base_url）
- `models-path` 是否需要覆盖（本地兼容服务常见）
- API key / 网络代理是否可用
- provider `protocol` 是否匹配上游

本地 OpenAI 兼容服务示例：

```bash
aicli login \
  --provider local \
  --protocol openai \
  --base-url http://127.0.0.1:4000 \
  --models-path /v1/models
```

若上游 models 路径非默认，务必显式传 `--models-path`。

### `--protocol auto` 如何确认 Responses 等协议

`/v1/models` 返回成功只证明模型列表可读取，不证明某个模型支持
`/v1/chat/completions` 或 `/v1/responses`。`aicli login` 和 `/login` 默认按模型卡与列表协议分类，
不发送补全请求。交互时会先显示模型数和计划发送的请求数，输入 `y` 或 `yes` 才同意，回车跳过。
`--yes` 不授权探测；`aicli chat --script` 中的 `/login`、管道输入和 JSON 输出需显式传 `--probe-models` 才会探测。
`--skip-model-probe` 跳过询问和探测，不能与 `--probe-models` 同用。

同意后，API key 登录用**实际请求结果**判断协议支持；模型卡补充能力信息，并在探测无法定性时提供回退提示：

- 检查 OpenAI Chat、Codex Responses、Anthropic Messages；当前协议、模型 ID
  或模型卡提示涉及 Gemini 时也检查 Gemini。图片模型与 `openai_image` 协议
  不做对话补全探测。
- 一个模型可同时命中多个实测支持的协议；能力卡片（上下文、推理档位等）仍保留。
- 协议发现阶段，鉴权、配额、限流、超时等结果为 `unknown`，不能据此判断协议是否支持。所有已测协议均被明确拒绝的模型不会自动导入；全部被排除时登录失败，不写凭据。
- 写入前单独核对**最终默认模型和协议**。该组合实测返回 401（检查凭据）、403（检查模型权限）、429（稍后重试）、服务错误、超时或无效响应时，普通登录和 `--dry-run` 都非零退出，不覆盖配置。其他备选协议失败不否定目标组合的成功。
- 每轮最多探测 32 个模型，优先覆盖指定的默认模型；默认并发 6，单请求最多
  15 秒，整轮最多 `min(--timeout, 30)` 秒。超出数量/时间预算会明确提示未验证。
- **探测可能计费**。`--dry-run` 不写 provider、auth store 或用户模型卡，确认后仍会发送请求。
  探测映射只在本次登录中使用。非 dry-run
  将最终协议和模型分组按正常登录流程保存。

如接受计费风险，可先查看探测结果再正式登录：

```bash
aicli login --provider gateway --protocol auto --base-url https://gateway.example.com --api-key "$GATEWAY_API_KEY" --probe-models --dry-run --json
```

JSON 中 `list_verified` 表示是否读取了列表，`call_status` 表示默认模型调用状态（`verified`、`unverified`、`failed`），`config_written` 表示是否写入。目标调用失败时查看 `details.failure_category`。成功报告的 `model_probes` 包含模型 × 协议的判定，`model_probe_warnings` 包含未确认、
跳过或排除的说明。OAuth 登录不做补全探测；`--no-model-cards` 只禁用能力元数据补齐，不代表同意或拒绝探测。

TUI 的 `/provider refresh` 和 `/model` 刷新列表时，只对新模型询问是否探测。跳过后仍刷新列表和能力数据，
但不会自动加入需要验证的新模型。`/provider refresh` 也支持 `--probe-models` 和 `--skip-model-probe`。

## 3. chat 里 `/model` 切换失败

先看状态：

```text
/model status
/status
```

再检查：

```bash
aicli config --models
aicli doctor provider --provider <name> --model <model>
```

常见原因：

- `provider 'xxx' not found`：先 `aicli login` / `aicli config` 确认 provider 已写入
- `没有可用的 providers`：配置里 `providers.items` 为空，或都未启用
- `provider 'xxx' 未配置默认模型`：给该 provider 设置 `default_model`，或 `/model --provider xxx --model <name>`
- 目标 provider 未启用，或 `supported_models` 未包含该模型
- 切换成功但重启后没保留：检查 `~/.aicli/workspace/<hash>/chat-prefs.yaml` 的写权限和保存告警
- 启动参数 `--provider`、`--model` 或 Profile 指定的模型覆盖了工作区偏好
- 使用了独立 `~/.aicli/providers.yaml`：provider 在 fragment 中，通用配置仍在
  `config.yaml`；`aicli config` 的 `Providers:` 行会显示来源文件。不要在两处
  重复维护同一个 provider；迁移可用 `aicli config split-providers`（默认 dry-run）。

## 4. HTTP 401 / Invalid API key

优先检查：

1. `.env` 或环境变量是否已设置（`OPENAI_API_KEY` 等）
2. `config.yaml` 是否写成了 `${OPENAI_API_KEY:-}` 且变量确实存在
3. 是否写到了**当前实际加载**的配置文件（`aicli config` 会显示当前配置来源）

```bash
aicli config
aicli test --provider openai --message "ping"
aicli doctor provider --provider openai
```

重新登录：

```bash
aicli login --provider openai --protocol openai --base-url https://api.openai.com --api-key sk-... --set-default
```

## 5. Windows 安装后找不到 `aicli`

安装脚本默认写入 `%LOCALAPPDATA%\Programs\aicli` 并追加用户 PATH。  
**需要新开一个 PowerShell / Windows Terminal** 才会生效。

若仍找不到：

```powershell
Get-Command aicli -ErrorAction SilentlyContinue
$env:Path -split ';' | Select-String aicli
& "$env:LOCALAPPDATA\Programs\aicli\aicli.exe" version
```

## 6. 临时使用另一份配置

```bash
aicli -c ./mycfg.yaml config
aicli -c ./mycfg.yaml chat
aicli --config ~/.aicli/config.yaml doctor provider
```

以下参数只覆盖本次聊天的设置，不会把参数值写成工作区偏好：

```bash
aicli --provider openai --model gpt-4.1 --reasoning-effort medium --stream
```

注意：新聊天的 `--profile <名称>` 会自动保存。只想预览时，用 `aicli profile show solo` 或聊天中的 `/profile diff solo`。

## 7. 日志在哪里

默认常见路径：

- Linux / macOS：`~/.aicli/logs/aicli.log`
- Windows：`%USERPROFILE%\.aicli\logs\aicli.log`

也可用：

```bash
aicli --logfile ./aicli.log chat
```

或在配置中设置 `aicli.log.file_path`。

### 怎样确认 Codex 流式请求实际走了 WebSocket？

在 `protocol: codex` 的 provider 下，为目标模型设置
`model_capabilities.<模型名>.prefer_websockets: true`。这是优先尝试，不保证握手成功。
用 `exec --stream` 验证，不用直接发送 HTTP 的 `aicli test --stream`：

```bash
aicli exec --runtime-mode local --provider mdkj --model gpt-6.1-sol --stream --disable-tools --fail-fast --timeout 75s --log-dir ./ws-logs "Reply with exactly PONG."
rg --no-ignore -g debug.log 'phase=transport' ./ws-logs
```

查看 `--log-dir`（默认 `~/.aicli/chat-logs`）下的
`YYYY/MM/DD/<会话ID>/debug/debug.log` 和同一会话的 `http/*_transport_*.json`，
无需开启 `--debug-http`。按同一次请求的 `request_id`（JSON 中通常为
`provider_request_id`）对照 `transport_event`：

- `attempt` → `handshake_succeeded`（101）→ `write_succeeded`（`response.create`）
  → `read`（如 `response.created`）→ `verified`：已通过 WebSocket 收发有效响应。
  单独的 101 只证明握手成功。
- 文本响应通常还能看到 `read`（`response.output_text.delta`）和
  `completed`（`response.completed`）。重复的同类事件只记录首次读取，累计接收条数和
  字节数见 `transport_frame_count`、`transport_read_bytes`。`verified` 只表示传输已验证，
  后续仍可能 `failed` 或 `closed`。
- `fallback`（如 HTTP 426）→ `transport=http transport_event=selected`：已选择
  HTTP 回退。仅收到 `PONG`、看到响应状态 200 或 SSE 文本无法判断传输方式；
  WebSocket 消息也会在客户端转换为 SSE 交给解析器。

## 8. 仓库里的示例配置为什么读不到

`./configs/config.yaml` 是相对**当前工作目录**解析的。仓库示例实际位于 `backend/configs/config.yaml`：

- 从 `backend` 目录运行时，可能被默认候选命中
- 从仓库根运行时，请显式指定：

```bash
aicli -c backend/configs/config.yaml config
# 或创建项目级配置
aicli init
```

## 9. doctor 相关怎么用

```bash
# 复现 provider 调用链（真实调用，可能付费；按需二选一）
aicli doctor provider
aicli doctor provider --provider openai --model gpt-4.1 --json

# 预览子 Agent / Team 难度路由（不调用模型）
aicli doctor subagent-route --difficulty hard --goal "review auth changes" --json

# 查看本地命令实际使用哪个 shell（候选链、探针、方言）
aicli doctor shell
aicli doctor shell --json
```

- `doctor provider`：默认只测直连、无工具 `exec`、无工具 `chat`。三项都是实际请求，重试可能增加费用。任意已选项失败，先输出完整报告，再非零退出。`aicli test` 的调用失败也返回非零；脚本不要仅以“收到了 JSON”判成功。
- 仅当需要验证工具兼容性时加 `--include-tool-chat`。`--include-yolo` 另加一次**免审批**的工具执行检查，可能修改本地文件。两者互相独立，默认都关闭。
- `doctor provider` 与普通 `exec` 优先采用显式参数，其次查工作区偏好、`aicli.chat` 偏好、服务商默认配置。没有明确目标时，即使只有一个已启用服务商，也不会猜测或发起调用。给旧脚本补上 `--provider`、`--model`，或登录时使用 `--set-default`。
- `doctor subagent-route`：只 dry-run 路由结果，不会真正调模型
- `doctor shell`：只读探测本地 shell 候选链，不改配置

## 10. 网络代理（proxy）怎么配

支持两级 proxy 配置：

- 全局：`providers.proxy`（对所有未单独配置 proxy 的 provider 生效）
- provider 级：`providers.items.<name>.proxy`（只对单个 provider 生效，优先级高于全局，运行时与全局合并、provider 级字段优先）

CLI 管理 provider 级 proxy：

```bash
# 新增/更新：只传部分字段时保留原有其他字段；首次设置默认启用
aicli provider proxy set openai --http http://127.0.0.1:7890
aicli provider proxy set openai --http http://127.0.0.1:7890 --https http://127.0.0.1:7890 --no-proxy localhost,api.openai.com

# 保留配置但停用代理（不删除）
aicli provider proxy set openai --disable

# 删除该 provider 的 proxy（不影响全局 providers.proxy）
aicli provider proxy remove openai

# 查看当前 proxy（provider 详情里会显示）
aicli provider show openai
aicli config --provider openai --no-tui
```

CLI 管理全局 proxy：

```bash
# 设置全局代理（对所有未单独配置 proxy 的 provider 生效）
aicli provider proxy global set --http http://127.0.0.1:7890
aicli provider proxy global set --http http://127.0.0.1:7890 --https http://127.0.0.1:7890 --no-proxy localhost,127.0.0.1

# 只传部分字段时保留其余全局字段（首次设置默认启用）
aicli provider proxy global set --disable          # 保留配置但停用
aicli provider proxy global set --http ""          # 清空 http 字段

# 删除全局 proxy（providers.proxy；不影响 provider 级 proxy）
aicli provider proxy global remove
```

在 `aicli config` 交互界面里也可以配置 provider 级 proxy：

```text
aicli config            # 进入交互界面（默认 TUI）
  2. Provider 管理       → 输入 provider 编号/名称
  p. 配置代理 (proxy)      → 进入代理菜单
    1. HTTP 代理          输入代理地址（回车保留，clear 清除）
    2. HTTPS 代理         同上
    3. no_proxy           同上
    4. 启用/禁用          true/false
    r. 删除该 provider 的 proxy（回退到全局代理，需确认）
    b. 返回
```

全局 proxy 在 `aicli config` 主菜单 5 里管理：

```text
aicli config
  5. 全局代理 (providers.proxy)
    1. HTTP 代理    输入代理地址（回车保留，clear 清除）
    2. HTTPS 代理   同上
    3. no_proxy     同上
    4. 启用/禁用    true/false
    r. 删除全局 proxy（需确认；删除后相关 provider 不再使用代理）
    b. 返回
```

交互中新建的 proxy 默认启用（`enabled: true`）；仅输入一个字段时，其他已配置字段保持不变，
`clear` 可单独清除某个字段。配置会立即写入当前 `config.yaml`。

代理地址支持 `http://`、`https://`、`socks5://` 三种 scheme，设置时会做格式校验；
URL 中的密码在命令回显里会被打码。也可以直接编辑配置文件：

```yaml
providers:
  proxy:                # 全局代理：对未单独配置 proxy 的 provider 生效
    http: http://127.0.0.1:7890
    https: http://127.0.0.1:7890
    enabled: true
  items:
    openai:
      proxy:
        http: http://127.0.0.2:7890   # provider 级优先于全局
        enabled: true
```

## 11. Shell 自动检测需要手动开启吗

不需要。当前版本 `autoDetect` 默认是 `true`，`strictProbe` 默认也是 `true`；
即使 `runtime.yaml` 中没有 `shell:` 段，也会自动探测候选 shell。

```bash
aicli doctor shell --json
```

如果输出 `auto_detect: true`、`selected.source: autodetect`，说明默认自动检测已生效。
Windows 默认顺序为：

```text
git-bash -> msys-bash -> busybox -> pwsh -> powershell -> cmd
```

手工配置时先以 `doctor shell` 输出的 `config_path` 为准。CLI 项目层
`./.aicli/runtime.yaml` 会覆盖用户层 `$HOME/.aicli/runtime.yaml` 的同名字段。

```yaml
shell:
  autoDetect: true
  prefer: [git-bash, pwsh, powershell, cmd]  # 非空时完全替代内置链
```

想强制指定时使用 `path`；它优先于 `prefer` 和内置链。需要 WSL 时必须把 `wsl`
显式写进 `prefer`。完整覆盖矩阵、API 入口和 `SHELL_UNAVAILABLE` 排查见
[Shell 自动检测与配置](../user-guide/shell-auto-detection.md)。

## 12. 为什么重新启动后用的 Profile 和预期不同？

先在聊天中输入 `/profile status` 查看实际绑定。`aicli profile list` 中的默认标记来自配置文件，不一定是当前工作区的选择。

- **换了配置默认值，启动时仍是 `solo`**：工作区选择优先。输入 `/profile off` 清除本地选择，再退出并运行 `aicli`。
- **执行过 `/profile off`，重启后又有 Profile**：当前会话已经解除绑定，但新聊天会继续查找父目录偏好和 `profiles.default_profile`。要在此目录固定另一项，输入 `/profile use <名称>`。
- **恢复历史会话后不是上次选择的 Profile**：恢复会话沿用原绑定。要验证工作区默认值，直接运行 `aicli`，不要带 `--resume` 或 `--session`。
- **升级后找不到 `solo`**：运行 `aicli profile seed` 补齐缺失的内置 Profile，再运行 `aicli --profile solo`。已存在的文件不会被覆盖。

不同目录如何继承、如何重试保存，见 [Profile 使用手册](../profile/usage.md#2-选择与生效)。

## 相关文档

- [quickstart.md](./quickstart.md)
- [install.md](./install.md)
- [exec.md](./exec.md)
- [agents.md](./agents.md)
- [tool_image_generate.md](./tool_image_generate.md)
- [Shell 自动检测与配置](../user-guide/shell-auto-detection.md)
