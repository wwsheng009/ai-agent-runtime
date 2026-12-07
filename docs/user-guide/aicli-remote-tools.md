# 远程工具使用手册（aicli-remote-tools + aicli --remote）

> 对应程序：
> - 目标机：`backend/cmd/aicli-remote-tools`（`aicli-remote-tools`）
> - 本机：`backend/cmd/aicli`（`aicli chat --remote`）
>
> 作用：让本机 Agent 像使用本地工具一样，读写另一台主机上的文件、执行命令。
> 服务端可以选择可读的 `toolPrefix`，但不要求配置或跨 server 唯一；aicli
> 在客户端按 MCP server 身份把远程工具投影为
> `mcp__<server>__<raw_tool>`，因此不会和本地工具或其他远程 server 重名。
>
> 默认不启用；`--remote` 是**会话级加法**，与已有 MCP 服务器共存，不独占工具面。

---

## 目录

1. [拓扑与传输](#1-拓扑与传输)
2. [目标机部署](#2-目标机部署)
3. [启动目标机服务](#3-启动目标机服务)
4. [本机连接](#4-本机连接)
5. [工具面与 profile](#5-工具面与-profile)
6. [工作目录与路径边界](#6-工作目录与路径边界)
7. [命令管控](#7-命令管控)
8. [权限模型](#8-权限模型)
9. [凭据、认证与审计](#9-凭据认证与审计)
10. [多目标与声明式配置](#10-多目标与声明式配置)
11. [故障排查](#11-故障排查)
12. [安全清单](#12-安全清单)
13. [相关文档](#13-相关文档)

---

## 1. 拓扑与传输

```
本机（运行 aicli chat）                         目标机（被操作）
┌──────────────────────┐                     ┌──────────────────────────┐
│ aicli + Agent        │   MCP (Streamable)  │ aicli-remote-tools       │
│  mcp__server__view ──┼────────────────────►│  workspace jail          │
│  mcp__server__shell  │   HTTP 或 SSH stdio │  command policy          │
└──────────────────────┘                     │  audit / jobs / artifacts│
                                             └──────────────────────────┘
```

| 传输 | 连接方式 | 适用场景 | 目标机是否常驻 |
|------|----------|----------|----------------|
| `http` / `https` | 直连 `host:port`，Bearer Token | 内网、已做 SSH 端口转发、容器 | 是（`serve --http`） |
| `ssh-stdio` | 本机 `ssh-client` 拉起远端进程，走 stdin/stdout | 不想开放端口，复用 SSH 凭据 | 否（每次会话启动） |
| `ssh-http` | SSH 本地转发 + HTTP（需先手动启动转发） | 高级拓扑 | 是 + 转发进程 |

首次接入建议先用 `http` 在本机回环打通，再扩展到 SSH 或跨机。

---

## 2. 目标机部署

### 2.1 构建二进制

在本机 `backend/` 下交叉编译（目标机不需要 Go 环境）：

```bash
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 \
  go build -trimpath -ldflags "-s -w" \
  -o aicli-remote-tools ./cmd/aicli-remote-tools
```

`uname -m` 为 `aarch64` 时把 `GOARCH` 换成 `arm64`。`CGO_ENABLED=0` 生成静态二进制，避免目标机 glibc 版本不匹配。

### 2.2 安装到目标机

```bash
sudo install -m 0755 aicli-remote-tools /usr/local/bin/aicli-remote-tools
# 或
scp aicli-remote-tools ops@target:/tmp/
```

### 2.3 自检

```bash
aicli-remote-tools doctor --workspace /srv/app --profile ops
aicli-remote-tools doctor --config /etc/aicli/remote.yaml --json
aicli-remote-tools tools  --config /etc/aicli/remote.yaml
```

`doctor` 会打印**归一化后的生效值**（`workspace`、`allowedRoots`、profile、工具列表、audit/jobs/artifacts 是否可写、HTTP 地址与 token 是否已设置），并额外给出：

- `allow all`：是否配置了 `shell.allowedCommands: ["*"]`
- `allow rules` / `deny rules`：合并后的生效规则，标明 `prefix:` 或 `glob:`
- `lint`：常见误配和高风险组合（不改变策略，只报告）

`doctor` 在配置自相矛盾时返回非零退出码；`lint` 是诊断，不会因为警告本身失败。

不启动服务、也不执行命令即可单独检查策略：

```bash
aicli-remote-tools policy test --config /etc/aicli/remote.yaml "git status"
aicli-remote-tools policy lint --config /etc/aicli/remote.yaml
```

`policy test` 返回 `decision: allow|deny`、命中的规则以及失败原因；它只评估策略，不执行命令。评估完成即退出 0（deny 也是有效结果，看 `decision`）；`policy lint` 有发现时返回非零退出码，适合放进部署前检查。

> `token set=false` 只表示当前 shell 没导出该变量；服务真正启动前必须设置好。

### 2.4 分层帮助

根帮助保持简短，具体参数只在对应命令下展开：

```bash
aicli-remote-tools -h          # 命令列表 + 通用配置项
aicli-remote-tools serve -h    # 完整 serve/stdio/http/gateway/envd/命令策略参数
aicli-remote-tools init -h     # 只显示 init 的写配置参数
aicli-remote-tools doctor -h
aicli-remote-tools tools -h
aicli-remote-tools policy -h
```

`serve -h` 会明确列出 `--allow-all`、`--allow-command`、`--deny-command`、
`--allow-command-pattern`、`--deny-command-pattern`、旧的逗号列表参数，以及 YAML
字段映射（`shell.deniedCommands` 等）。不要再从根帮助猜 `allow` / `deny` 的拼写。

---

## 3. 启动目标机服务

### 3.1 最小配置

```yaml
# /etc/aicli/remote.yaml
workspace: /srv/app        # 必填：相对路径锚点 + 默认 jail 根 + 默认 cwd
profile: all               # 默认暴露全部工具；需要最小权限时改 readonly
# toolPrefix: remote_srv    # 可选：仅影响服务端发布的原始工具名
targetName: srv            # 描述与审计里显示的名字
descriptionStyle: explicit # 描述里带 [remote:srv]，模型不会误认成本地文件
```

### 3.1.1 配置文件位置与优先级

不带 `--config` 时的查找顺序：

1. `--config-b64 <base64-json>`
2. `--config <file>`
3. `<当前工作目录>/.aicli/remote-tools/config.yaml`
4. `~/.aicli/remote-tools/config.yaml`
5. 内置默认值

Windows 上第 4 项通常是：

```text
C:\Users\<用户名>\.aicli\remote-tools\config.yaml
```

注意：项目级路径按**启动时的当前工作目录**计算，`--workspace` 不参与配置文件查找。首次运行 `serve` 会自动生成用户级配置；`aicli-remote-tools init` 默认写到同一位置，也可用 `--config` 指定。持久 token 是独立文件，通常是 `~/.aicli/remote-tools/mcp.token`，不要写进 YAML；临时流程可用 `serve --generate-token`，它只在进程内生效。

### 3.2 HTTP 常驻服务

```bash
export AICLI_REMOTE_TOKEN="$(openssl rand -hex 32)"

aicli-remote-tools serve --http \
  --config /etc/aicli/remote.yaml
```

默认监听 `127.0.0.1:18765/mcp`。常用覆盖项：

```bash
aicli-remote-tools serve --http \
  --config /etc/aicli/remote.yaml \
  --http-listen 127.0.0.1:18765 \
  --http-path /mcp \
  --http-token-env AICLI_REMOTE_TOKEN
```

- **非回环监听必须配置 token**，否则启动失败（fail-closed）。
- token 可从 `tokenFile`/`--http-token-file` 或环境变量读取；文件优先于环境变量。
- 若不想预先生成 token，可使用内置的 `--generate-token`（不依赖 Python/OpenSSL）：

  ```bash
  aicli-remote-tools serve --http \
    --workspace /srv/app \
    --http-listen 127.0.0.1:18765 \
    --generate-token
  ```

  服务绑定成功后会在 stderr 回显一次随机 token，并在内存中使用它；token
  **不会写入文件**，进程重启后会重新生成。复制该值给本机的
  `aicli chat --remote ... --remote-token <token>`（远程连接时先建立 SSH 本地转发）。
  `--generate-token` 会覆盖本进程的 `tokenFile` / `tokenEnv` 值，但不修改文件或配置。
  如果希望重启后保持不变，请改用 `--http-token-file` 或 `--http-token-env`。
- HTTPS：同时提供 `--tls-cert` 与 `--tls-key`；mTLS 另见 `http.clientCAFile` / `http.requireClientCert`。

### 3.3 systemd 示例

```ini
# /etc/systemd/system/aicli-remote-tools.service
[Unit]
Description=aicli remote tool server
After=network.target

[Service]
User=aicli
Group=aicli
EnvironmentFile=/etc/aicli/remote.env
ExecStart=/usr/local/bin/aicli-remote-tools serve --http --config /etc/aicli/remote.yaml
Restart=on-failure

# 进程级隔离（推荐）
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
ReadWritePaths=/srv/app -/var/lib/aicli
NoNewPrivileges=yes

[Install]
WantedBy=multi-user.target
```

```bash
# /etc/aicli/remote.env（chmod 600）
AICLI_REMOTE_TOKEN=<随机长串>
```

### 3.4 SSH stdio（无常驻进程）

目标机只需装好二进制，不需要启动服务。本机 `--remote ssh://...` 会通过 `ssh-client` 拉起：

```bash
ssh-client -T ops@target -- aicli-remote-tools serve --stdio --config-b64 <base64>
```

因此：

- 目标机的 `aicli-remote-tools` 必须在 PATH 中，或用 `?binary=/abs/path` 指定。
- SSH 认证、跳板机、known_hosts 全部沿用本机 SSH 配置。
- 工作区、profile、toolPrefix 通过 base64 配置传入，不经过 shell 拼接。

---

## 4. 本机连接

### 4.1 HTTP 直连

```bash
# 目标机已在本机 18765 端口（或已做 SSH 本地转发）
export AICLI_REMOTE_TOKEN="<与目标机相同的 token>"

aicli chat --remote http://127.0.0.1:18765
```

也可以只对当前会话直接指定 token（适合配合 `serve --generate-token` 的一次性
token；不会写入 `mcp.yaml`）：

```bash
aicli chat --remote http://127.0.0.1:18765 \
  --remote-token "粘贴服务启动时回显的 token"
```

`--remote-token` 只对 HTTP/HTTPS 生效，并覆盖本次会话从
`AICLI_REMOTE_TOKEN` 读取的值。由于命令行参数可能出现在 shell 历史或进程列表，
脚本和长期配置仍推荐使用环境变量或 `.env` 文件。

HTTPS 直接把 scheme 换成 `https://` 即可，短语法会保留 HTTPS（默认仍使用
`/mcp` 路径）。如果需要网关挂载路径或自定义 MCP path，请使用
`.aicli/mcp.yaml` / `remote-targets.yaml` 的完整配置方式。

### 4.2 SSH 直连

```bash
# 默认 all（全部工具）；#readonly 可收窄
aicli chat --remote ssh://ops@target

# 指定远端工作区与深度
aicli chat --remote ssh://ops@target/srv/app#ops

# 非默认端口 / 指定私钥 / 指定二进制（查询参数写在 #depth 之前）
aicli chat --remote 'ssh://ops@target:2222/srv/app?identity=~/.ssh/id_ed25519&binary=/usr/local/bin/aicli-remote-tools#standard'
```

### 4.3 spec 语法

```
<scheme>://[user@]host[:port][/path][?workspace=...&binary=...&identity=...][#depth]
```

| 部分 | 说明 |
|------|------|
| `scheme` | `http` / `https` / `ssh`，必填 |
| `host` | 必填；HTTP 默认端口 `18765` |
| `/path` | 仅 SSH：远端 workspace；省略时服务端用 `"."`（登录用户家目录） |
| `#depth` | `all`（默认）/ `readonly` / `standard` / `ops` |
| `?workspace=` | 仅 SSH：显式远端工作区，优先级高于 URL path |
| `?binary=` | 仅 SSH：远端二进制路径，默认 `aicli-remote-tools`（走 PATH） |
| `?identity=` | 仅 SSH：私钥路径 |

> 查询参数必须写在 `#depth` **之前**（`...?query#depth`）。解析器先按最后一个 `#` 切出 depth，把 `#` 后面的整段都当作 depth；写成 `#ops?identity=...` 会得到 `unknown depth` 错误。

**`#depth` 的真实含义**：

| 传输 | 效果 |
|------|------|
| `ssh-stdio` | 作为**目标服务端的 profile** 传入，真正决定暴露哪些工具 |
| `http` / `https` | **不会改变已运行的服务**；仅打印警告。要改工具面，请修改目标机配置并重启 |

这条差异是刻意显式提示的：`--remote http://host#ops` 不会伪装成"已收窄/已放开"。

### 4.4 token 放在哪里

**HTTP / HTTPS 传输**下，客户端默认从**本机环境变量** `AICLI_REMOTE_TOKEN` 读取，
并作为 `Authorization: Bearer ...` 发送；本次命令也可用
`--remote-token <value>` 覆盖。SSH stdio 由 SSH 自身认证，不需要 Bearer token。

`aicli` 启动时会自动加载 `.env`（首个存在的文件生效，且不覆盖已存在的进程环境变量）：

1. `<工作区>/.aicli/.env`（项目级）
2. `~/.aicli/.env`（用户级，所有项目共用）
3. `./.env`
4. `./configs/.env`（旧路径）

推荐：

```bash
# ~/.aicli/.env
AICLI_REMOTE_TOKEN=<token>
```

```bash
chmod 600 ~/.aicli/.env
```

> 不要把 token 写进 `remote-targets.yaml` 或 `mcp.yaml` —— 这两个文件通常需要提交。
> 临时覆盖仍可用 `export` / `$env:AICLI_REMOTE_TOKEN=...`，进程环境变量优先于 `.env`。

### 4.5 与已有 MCP 的关系

- `--remote` 合成的服务器**在内存中**，不写入任何配置文件。
- 它与 `mcp.yaml` 中的服务器**合并**，不替换；其他 MCP 工具仍然可用。
- 同名服务器冲突时，命令行 `--remote` 优先（因为这是你本次显式输入的）。
- 一个 `--remote` 只能指定一个目标；多目标见 [§10](#10-多目标与声明式配置)。

启动时会打印一行提示，例如：

```
remote: added server "127-0-0-1" (transport=streamable, requested profile=ops); tool-name collisions are qualified client-side after discovery
```

若目标连接失败，会明确报错，而不是静默降级为空工具面。

### 4.6 网络断连与重连

**HTTP / Streamable**

- 每个 tool call 是一次 POST + SSE 响应；**没有针对工具调用的透明重试**。
- 远程 MCP 会话启用 SDK keepalive ping（30s）；ping 失败会关闭会话，通常 30s 左右发现死链。
- 客户端健康检查每 `global.healthCheckInterval`（默认 1m；ITSM 的 `mcp.yaml` 为 1m）执行一次 `ListTools` 探针，失败则重建 MCP 会话；检测 + 重连通常需要 1–2 分钟。
- 下一次工具调用如果发现 client 已断开，会**在调用前同步重建会话**；如果已有重连在进行，则返回“正在重连”，不会重放上一次调用。
- 断连时当前调用会失败：`view` / `ls` / `glob` / `grep` / `status` 可以安全重试；`write` / `shell` / 部署脚本不要盲目重试，先查状态再决定。
- 服务端 `ReadHeaderTimeout=10s`、`IdleTimeout=120s`，不设整体 `WriteTimeout`（允许长调用）。
- `shell` 默认先把命令登记为 core background job；`timeout_ms` / `limits.commandTimeout` 只限制本次等待，不杀 job。等待到期返回 promoted 结果和 `job_id`，命令继续运行。
- 请求取消会 cancel 整个 job 进程组；server 关闭也会收敛运行中的 job，避免构建子进程残留。
- `limits.maxConcurrentCalls` 已在 HTTP MCP 入口强制执行：只统计 POST 工具调用，超出时返回 **429** + `Retry-After: 1`；`/metrics` 不占并发名额。
- `limits.maxConcurrentStreams`（默认 64）单独限制 GET SSE 长连接；每个已初始化会话通常占一条。DELETE 是 session 关闭路径，不占工作槽或流槽，避免池满时无法释放。

**SSH stdio**

- 每个 MCP 会话一个 `ssh-client` + 远端 `aicli-remote-tools serve --stdio` 进程；连接断开即会话结束。
- `--remote ssh://` 生成的参数已带：

  ```
  -o ServerAliveInterval=15 -o ServerAliveCountMax=3
  ```

  死链约 45 秒内会被发现。
- `ssh-client` 的自动重连/退避只用于 `-N` 端口转发模式；**stdio 模式不会自动重连**，由 MCP 健康检查重建会话。
- `ssh-client -C` / `Compression yes` 会输出明确告警：`x/crypto/ssh` 只协商 `none`，压缩不生效。
- SSH stdio 每个连接一个远端进程；连接断开时该进程结束，运行中的 job 也会被取消。需要跨进程存活的长任务请使用目标机上的 `setsid nohup` / systemd 托管。
- 同一连接内，`shell` 等待超时会自动 promoted；也可直接用 `job_start` 提交、`job_output` 按 cursor 读取。

**推荐做法**

- 部署脚本做成幂等、可检查点：`status → build → wait → up`；
- 长任务放到目标机自身 service manager；HTTP daemon 内的 job 只在原 MCP logical session 内可续读，重连/重启导致 session 变化时不会继承旧 job；
- 监控审计/访问日志以及 `mcp.health.failed` / `mcp.reconnected` 生命周期事件。

---

## 5. 工具面与 profile

### 5.1 profile 决定"有哪些工具"

| profile | 暴露的工具 |
|---------|------------|
| `all`（默认） | 9 个核心工具（read + write + shell）+ `artifact_read` + `job_*`（默认 jobs.root 可用时） |
| `readonly` | `view` `ls` `glob` `grep` |
| `standard` | readonly + `write` `edit` `append_write` `apply_patch` |
| `ops` | standard + `shell` + `job_*`（默认 jobs.root 可用时） |
| `custom` | 完全由 `tools:` 列表决定 |

补充规则：

- **默认是 `all`，默认实际是 14 个工具**：`view` `ls` `glob` `grep` + `write` `edit` `append_write` `apply_patch` + `shell` + `artifact_read` + `job_start` `job_output` `job_cancel` `job_list`。`profile: all` 表示“当前配置和存储能力下所有可用工具族”，不是无条件列出所有潜在工具。
- `artifact_read` 默认可见：未配置 `artifacts.root` 时，服务会把 `Normalize` 的默认值落到 `<workspace>/.aicli/artifacts`；它不是可选的“额外 1 个”之外的隐式行为，而是默认工具面的一部分。
- **默认是 `all`**：挂载令牌持有者会看到写文件和 shell 工具；需要最小权限时显式写 `profile: readonly`。
- `shell` 工具可见 ≠ 任意命令可执行：`shell.allowedCommands` / `allowedCommandPatterns` 为空时仍然 fail-closed，所有命令被拒绝。
- `readOnly: true` 是硬覆盖：即使 profile 写成 `ops`，也不会暴露写工具。
- `job_*` 与 `shell` 共用同一个 core background manager。`jobs.root` 省略时自动使用并创建 `<user-home>/.aicli/remote-tools/jobs`；只有显式把 `jobs.root` 设为不可写目录才会启动失败。
- `job_*` 只出现在 `all` / `ops` / `custom` 的命令控制面；`readonly` / `standard` 不暴露。
- `artifacts.root` 非空时，追加 `artifact_read`（用于取回被折叠的完整输出）。
- `tools:` 非空时是**最终白名单**，不能扩大 profile；`custom` 必须显式列出工具，`job_*`/`artifact_read` 也要列入才可见。
- 可选工具默认不暴露；需要通过 `optionalTools.enabled`（或 `tools:`）显式开启，且仍受 profile/network 门控，见 §5.4。
- **例外：结果契约依赖会被自动补入**。`tools:["shell"]` 会自动带上 `job_output`，见 §5.5；`tools:[]`（空列表）仍然是空面，不会被补成有工具。

### 5.2 工具命名与前缀

目标机：

```yaml
toolPrefix: remote_srv
```

MCP 服务端（以及直接调用服务端的诊断命令）可能看到的原始名字：

```
remote_srv__view
remote_srv__write
remote_srv__shell
```

- 如果配置 `toolPrefix`，它必须是 `[A-Za-z0-9_-]+`，长度 ≤ 24；省略则使用
  服务端发布的原始工具名。
- `toolPrefix` 是服务端侧的可读命名提示，不是客户端唯一性约束；可以省略，
  也可以在多个 server 上使用相同值。
- `--remote` 不会猜测或注入服务端前缀。aicli TUI/Agent 工具面在发现并合并
  工具后统一使用 `mcp__<server>__<raw_tool>`，例如：

  ```
  mcp__127-0-0-1__view
  mcp__wsl__write
  ```

  这个客户端名称只负责模型调用；执行时仍按原始 MCP server 和原始 tool name
  路由到远端。

### 5.3 查看实际暴露面

```bash
aicli-remote-tools tools --config /etc/aicli/remote.yaml
# 或 MCP 层：tools/list
```

### 5.4 可选工具与 profile/配置门控

`remote-tools` 直接复用 `internal/toolkit/tools` 的现有实现，不复制工具逻辑。默认不开启下列工具：

| 可选工具 | 最低 profile | 额外条件 | 说明 |
|---|---|---|---|
| `multiedit` | `standard` | 无 | 复用现有批量编辑实现 |
| `download` | `standard` | `network.enabled: true` | 复用现有下载实现，目标路径仍受 workspace jail |
| `fetch` | `ops` | `network.enabled: true` | 复用现有 URL 内容获取实现 |
| `sourcegraph` | `ops` | `network.enabled: true` | 复用现有 Sourcegraph 搜索实现 |

显式开启全部可选工具：

```yaml
profile: ops
optionalTools:
  enabled: ["*"]
network:
  enabled: true
  allowedHosts:
    - sourcegraph.com
    - example.com
  deniedHosts: []
```

只开启部分工具：

```yaml
profile: all
optionalTools:
  enabled: [multiedit, fetch]
network:
  enabled: true
```

也可以用命令行：

```powershell
aicli-remote-tools serve --profile ops `
  --optional-tools "*" `
  --network `
  --network-allowed-hosts "sourcegraph.com,example.com"
```

门控顺序：

1. `optionalTools.enabled` 或 `tools:` 必须点名该工具；`*` 表示所有可选工具；
2. profile 必须达到该工具的最低档位；
3. 网络工具还要求 `network.enabled: true`；
4. `readOnly: true` 会移除所有可选工具；
5. `tools:` 非空时再做最终白名单收窄。

`network.allowedHosts` 为空时，启用网络后允许任意主机；生产目标建议显式配置 allowlist。网络工具目前只支持本地 backend；envd backend 不会暴露这些依赖 bridge 本机进程的实现。

### 5.5 依赖自动补入（`shell` 与 `job_output`）

`tools:` 是最终白名单，但有一个**结果契约依赖**的例外：`shell` 超时后会把执行提升为 job 引用，模型必须能调用 `job_output` 才读得到后续输出。因此当 `shell` 出现在生效面上时，`job_output` 会被自动补入。

```yaml
profile: custom
tools: ["shell"]        # 实际生效：shell + job_output
```

这条规则不会扩大权限面：

- **只补只读消费者**。`job_output` 是只读的；起停/监控类工具（`job_start`、`job_cancel`）**不会**被自动补入，仍须显式列出；
- **空列表不复活**。`tools: []` 仍然是空工具面，不会被补成有工具——契约只填补遗漏项；
- **`readonly` 面不触发**。read-only 下 `shell` 本身不出现，因此也不会带入 `job_output`。

查看哪些工具是被自动补入的：

```bash
aicli-remote-tools doctor --config /etc/aicli/remote.yaml
#   tools (2)        : shell, job_output
#   auto-exposed     : job_output (added by tool dependencies)
```

`doctor` 的 `auto-exposed` 行只在存在补入项时出现；`--json` 输出对应 `autoExposedTools` 字段。

> **注意**：远程 `tools:` 按**精确名**匹配，不做别名归一。写 `tools: ["bash"]` 不会匹配 `shell`（也不会触发补入）；请使用 `shell`。本地 `aicli --allow-tool` 支持别名。

---

## 6. 工作目录与路径边界

这是远程工具最容易误解的部分：**文件工具和 shell 受不同的边界约束**。

### 6.1 workspace：默认 cwd + 相对路径锚点 + jail 根

```yaml
workspace: /srv/app
allowedRoots:
  - /srv/shared     # 可选：额外放行的绝对根
```

`workspace` 在启动时被 `filepath.Abs` + `Clean` 成绝对路径，并做存在性校验（必须是目录）。之后：

| 行为 | 结果 |
|------|------|
| `view src/main.go` | `/srv/app/src/main.go`（相对 workspace，**不是**进程 CWD） |
| `view /srv/shared/x.txt` | 允许（在 `allowedRoots` 内） |
| `view /etc/passwd` | `PATH_DENIED` |
| `view ../etc/passwd` | `PATH_DENIED`（Clean 后前缀校验失败） |
| `ws/link -> /etc`，`view link/passwd` | `PATH_DENIED`（符号链接解析后二次校验） |

生效根集合 = `workspace` + `allowedRoots`（去重，workspace 永远在内）。

启动时的相对路径（如 `--workspace app`）按**启动进程的当前目录**解析；服务跑起来后，进程 CWD 不再影响任何工具路径。

### 6.2 启动时指定 cwd

最直接的方式就是把 `workspace` 指到想要的位置：

```bash
aicli-remote-tools serve --http --workspace /srv/app --profile ops
```

或：

```yaml
workspace: /srv/app
```

```bash
aicli-remote-tools serve --http --config /etc/aicli/remote.yaml
```

优先级：**命令行 flag > 配置文件 > 内置默认**。

### 6.3 只改默认 cwd、不缩小 jail

现有配置没有独立的 `defaultWorkdir` 字段，但可以这样组合：

```yaml
workspace: /srv/app/src        # 默认 cwd = src/
allowedRoots:
  - /srv/app                   # 仍然允许访问整个 app/
```

效果：

```bash
# 以下假定本机 mcp.yaml 的 server key 为 wsl，且服务端没有设置 toolPrefix
mcp__wsl__shell {"command":"pwd"}
# /srv/app/src

mcp__wsl__view {"file_path":"../README.md"}
# 允许：/srv/app/README.md
```

反过来（jail 在父目录、默认 cwd 指向子目录）目前不支持，需要新增配置字段。

### 6.4 单次调用覆盖 workdir

`shell` 与 `job_start` 支持 `workdir`：

```json
{"command":"go test ./...", "workdir":"services/api"}
```

- 相对路径：相对 `workspace`
- 绝对路径：必须落在 `workspace` / `allowedRoots` 内
- 必须是已存在的目录
- 不传时：使用**本会话生效的 workspace 根**

> 会话通过 MCP Roots 收窄后，默认 cwd 会跟随收窄后的根（不是服务端的 base root）。

### 6.5 shell 命令内部的路径不受 jail 约束

这是必须明确的边界：

| 操作 | 是否受路径 jail |
|------|-----------------|
| `view` / `ls` / `glob` / `grep` / `write` / `edit` / `apply_patch` 的参数 | ✅ |
| `shell` / `job_start` 的 `workdir` | ✅ |
| `shell` 命令文本中的路径（如 `cat /etc/hostname`） | ❌ |

实测（目标机 workspace = `/home/user/ws`）：

```
mcp__wsl__view  /etc/hostname           → PATH_DENIED
mcp__wsl__shell {"workdir":"/etc"}      → PATH_DENIED
mcp__wsl__shell {"command":"cat /etc/hostname"} → 成功
```

原因是 `shell` 真正执行的是启动时解析出的 shell（Unix 通常 `sh -c "<command>"`；Windows 按 `git-bash → msys-bash → busybox → pwsh → powershell → cmd` 自动探测），进程以服务账号身份运行，拥有该账号的全部文件权限。`denyShellMetachars` 开启时只拦截 `; && || |`、反引号、`$(`、`>`、`<` 和换行，不拦截路径参数；该项**默认关闭**，因此管道等组合默认可用，需要收紧时请显式设为 `true`。

**如果要求"命令也只能访问 workspace"**，必须使用 OS 级隔离，而不是再加一层 agent 配置：

1. 专用低权用户 + 仅 workspace 可读写（最低成本）
2. systemd 命名空间（`ProtectSystem=strict`、`ProtectHome=yes`、`ReadWritePaths=...`）
3. 容器 / `bwrap`，只 bind mount workspace

示例见 [§3.3](#33-systemd-示例) 与 [§12](#12-安全清单)。

### 6.6 MCP Roots：只能收窄

客户端可以在 MCP 会话中声明 roots（`file://` URI）。服务端执行**交集**：

- 声明 `.../ws/src` → 会话只能在 `src/` 内操作
- 声明 `/etc` → 被拒绝并记录 violation，不会扩大权限
- 不声明 → 使用服务端完整 workspace

Roots 中的相对路径按服务端 workspace 解析；指向不存在目录的声明会被忽略。
若所有声明都无效，会话回退到服务端完整 workspace（仍然不会超出服务端允许的根）。

---

## 7. 命令管控

`shell` 是显式 opt-in：`profile: ops` 只是让工具出现，**能否执行某条命令由目标侧策略决定**。
`profile: all` 同理；此外 `readOnly: true`、`tools` 白名单或 `profile: readonly/standard` 都会让 shell **根本不出现在工具列表**。先运行 `aicli-remote-tools doctor` 看 `shell visible` 与 `allow rules / deny rules`，再判断是“工具没暴露”还是“命令被策略拒绝”。

### 7.1 四道闸（顺序固定）

策略真源：`internal/remotetools/sandbox.go` 的 `CheckCommand`。

| 顺序 | 检查 | 行为 |
|------|------|------|
| 1 | `deniedCommands` / `deniedCommandPatterns` | **永远优先**，即使同时出现在 allowlist 中也拒绝 |
| 2 | `allowedCommands` / `allowedCommandPatterns` | 至少一个非空；两者都空 = 全拒（与本地"空=全放"相反） |
| 3 | `denyShellMetachars` | **可选，默认关闭**；开启后拒绝 `;` `&&` `\|\|` `\|` 反引号 `$(` `>` `<` 和换行（引号内不算） |
| 4 | 破坏性分类器 | 共享 `shellrisk`：递归删除根/家目录等，即使二进制在 allowlist 中也拒绝 |

### 7.2 两种匹配方式：argv 前缀 与 整条命令通配

```yaml
shell:
  allowedCommands:
    - echo
    - git status
    - lscpu
  allowedCommandPatterns:      # 显式 opt-in，适合脚本族/可变参数
    - "deploy238_*.sh"
    - "deploy238_*.sh *"
    - "systemctl restart itsm-*"
  deniedCommands:
    - rm
    - dd
  deniedCommandPatterns:
    - "sh -c *"
    - "rm -rf *"
```

CLI 等价写法（适合 systemd 之外的临时启动）：

```powershell
aicli-remote-tools serve --http --workspace D:\srv\app `
  --allow-command git --allow-command "go test" `
  --allow-command-pattern "deploy*.sh *" `
  --deny-command rm --deny-command-pattern "sh -c *"
```

`allowedCommands` / `deniedCommands` 的语义不变：

| 条目 | 匹配 | 不匹配 |
|------|------|--------|
| `echo` | `echo hi`、`echo -n x` | `echox` |
| `git status` | `git status --short` | `git commit` |
| `lscpu` | `lscpu`、`lscpu -e` | — |
| `*` | 全部（仍受第 3、4 道闸约束） | — |

`allowedCommandPatterns` / `deniedCommandPatterns` 是**整条命令**的通配：

| pattern | 匹配 | 不匹配 |
|---------|------|--------|
| `deploy238_*.sh` | `deploy238_a.sh` | `deploy238_a.sh --force` |
| `deploy238_*.sh *` | `deploy238_a.sh --force`、`deploy238_a.sh a b` | `deploy238_a.sh`（pattern 要求一个空格） |
| `systemctl restart itsm-*` | `systemctl restart itsm-backend` | `systemctl stop itsm-backend` |
| `kubectl rollout restart deployment/*` | `... deployment/itsm` | `... deployment/itsm --watch` |
| `sh -c *`（deny） | `sh -c "echo hi"` | — |

规则：

- 只支持 `*`（任意长度）与 `?`（单个字符），**不是正则**；
- 匹配不区分大小写；
- 命令与 pattern 都会先做 quote-aware token 化，再以单空格连接；
- `argv[0]` 统一取 basename，所以 `./deploy.sh`、`/opt/tools/deploy.sh`、`deploy.sh` 是同一个程序；
- 通配是**全串匹配**，`*` 可以跨空格：需要额外参数时在 pattern 末尾写 ` *`；
- `deniedCommandPatterns` 先于所有 allow 规则；
- `*` 仍然是显式全放行。

> ⚠️ `allowedCommandPatterns` 允许程序名通配（例如 `deploy238_*.sh`）。如果 workspace 可写，
> 这等价于「可以先创建 `deploy238_evil.sh` 再执行」。只在受控 target 上使用；更稳的写法是
> 固定受控入口，把可变部分放到参数里，例如 `itsm-deploy-238 deploy-script deploy238_*.sh`。

### 7.2.1 怎么选：prefix 还是 glob

| 你想允许的内容 | 用哪个 | 例子 |
|---|---|---|
| 固定程序及其任意参数 | `allowedCommands`（prefix） | `git`、`go test`、`kubectl get` |
| 固定脚本入口，参数不固定 | `allowedCommands` | `/opt/ops/deploy.sh` |
| 脚本名本身不固定 | `allowedCommandPatterns`（glob） | `"deploy238_*.sh *"` |
| 整个 target 全部单条命令 | `--allow-all` 或 `allowedCommands: ["*"]` | 仍受 deny / destructive 闸门（metachar 闸门默认关闭） |

不要用 `allowedCommands` 写 `deploy*.sh`：它不是通配符。也不要用
`allowedCommandPatterns: ["*"]` 表达“全部放行”；虽然效果相同，但语义不清晰，
而且容易掩盖程序名通配的风险。

### 7.2.2 先验证再重启

`doctor` 会打印合并后的 `allow rules` / `deny rules` 和 lint；单独验证一条命令时用：

```bash
aicli-remote-tools policy test --config /etc/aicli/remote.yaml "git status"
aicli-remote-tools policy test --config /etc/aicli/remote.yaml -- "deploy238_a.sh --force"
aicli-remote-tools policy lint --config /etc/aicli/remote.yaml
```

`policy test` 会显示：

```text
decision         : allow
matched rule     : allowedCommands:git
metachar gate    : allow
allow rules      : prefix:git
deny rules       : -
```

若被拒绝，会额外显示 `code`、`reason`、`next`。它只评估，不执行命令。
`policy lint` 有发现时返回非零退出码，适合部署前检查。

### 7.3 执行约束

| 约束 | 默认值 / 行为 |
|------|---------------|
| 等待预算 | 30s（低于常见 MCP 客户端请求超时）；调用方可传 `timeout_ms`。到期返回 promoted + `job_id`，不杀命令 |
| 作业 | `shell` 默认 job-first；`job_start` 只提交不等待；快速完成的前台 job 自动 `Forget` |
| 作业 owner | 绑定 MCP logical session；HTTP 使用有状态会话（`Mcp-Session-Id`，空闲 30m 回收）；无法提供稳定 session 时 fail closed |
| 输出上限 | 256 KiB（`limits.maxOutputBytes`）；超限折叠中间并明确标注 |
| 完整输出 | 配置 `artifacts.root` 后归档，返回 `artifact_id` 可翻页 |
| 进程组 | 独立进程组；调用取消 / server 关闭时收敛整棵进程树 |
| shell | 启动时复用 aicli/TUI 的 `executor.ResolveShell` 候选链：Windows `git-bash` → `msys-bash` → `busybox` → `pwsh` → `powershell` → `cmd`；Unix `$SHELL` → `zsh` → `bash` → `sh` |
| 失败结果 | 保留真实退出码，并把 stderr/命令正文随错误一起返回；promoted 不是错误 |
| 空输出 | 退出码 0 且无输出时明确返回 `Command completed successfully with no output.` |
| 大输出 | 未配置 `artifacts.root` 时中间部分不保留，并在提示中要求配置 |
| 环境变量 | 默认继承目标进程完整环境（Windows 为系统变量与用户变量的并集，凭证类名称过滤）；可用 `envAllowlist` 收紧或 `disableEnvInheritance` 关闭 |
| 工作目录 | 必须是 jail 内的已存在目录 |

Windows 目标不再固定使用 `cmd.exe` 或 PowerShell。remote-tools 启动时调用与 aicli/TUI 相同的 `executor.ResolveShell`：按 `git-bash` → `msys-bash` → `busybox` → `pwsh` → `powershell` → `cmd` 的顺序逐个定位并执行哨兵探针，选中第一个真正可用的 shell。结果同时用于 `shell`、`job_start` 和工具描述，不会出现“描述是 PowerShell、实际跑 bash”的漂移。

不写任何 shell 配置也能工作。代码默认值等价于：

```yaml
shell:
  autoDetect: true
  probeTimeout: 3s
  strictProbe: true
```

`prefer` 为空时使用平台候选链，因此升级后新增的候选仍会自动生效。首次运行自动生成的配置和 `init` 生成的配置都会写入上面这组默认值。注意：`allowedCommands` **不会**有默认值，shell 仍然 fail-closed；零配置只省略 shell 选择，不等于默认放行所有命令。

显式指定候选项：

```yaml
shell:
  prefer: [git-bash, pwsh, cmd]   # 只按这个顺序探测，不自动追加默认链
```

```bash
aicli-remote-tools serve --http --shell git-bash
```

也可以强制一个可执行文件（仍会执行探针验证）：

```yaml
shell:
  path: C:\Program Files\Git\bin\bash.exe
```

可选字段与 `runtime.yaml` 的 `shell:` 语义一致：

| 字段 | 默认值 | 说明 |
|------|--------|------|
| `prefer` | 空 | 稳定候选 ID 顺序；非空时完全替代默认链 |
| `path` | 空 | 强制一个 shell 二进制，仍必须通过探针 |
| `program` | 空 | 兼容旧配置：候选 ID 或可执行文件；新配置优先用 `prefer` / `path` |
| `autoDetect` | `true` | 未配置 `path` / `prefer` / `program` 时是否使用默认链 |
| `probeTimeout` | `3s` | 单个候选的哨兵探针超时 |
| `strictProbe` | `true` | 所有候选失败时启动失败，而不是静默回退到其他方言 |

支持的候选 ID：`git-bash`、`msys-bash`、`busybox`、`wsl`、`pwsh`、`powershell`、`cmd`、`bash`、`zsh`、`sh`。WSL 不在默认链中，需要时在 `prefer` 里显式写入。

> remote-tools 不自动读取 aicli 的 `.aicli/runtime.yaml`：目标机上的服务应有自己的显式配置。希望和本机 TUI 完全一致时，把相同的 `shell.prefer` / `shell.path` 复制到 remote-tools 配置即可。

`doctor` 会显示解析后的路径、`shell id`、`shell type`、`shell dialect`、`source`、版本、候选链和探针超时；`doctor --json` 对应 `shellId` / `shellDialect` / `shellSource` / `shellCandidates` 等字段。

工具描述会按实际 shell 动态生成语法提示：PowerShell 提示 `Get-Location` / `Select-Object`，cmd 提示 `%VAR%` / `cd`，POSIX 提示 `$VAR` / `pwd`。输出侧复用内置 shell 的硬化：`NO_COLOR=1`、`TERM=dumb`、清空 `COLORTERM`/`CLICOLOR`、`PAGER=cat`，PowerShell 使用 `-NoProfile -NonInteractive` 并注入 UTF-8 输出前缀。

省略 `envAllowlist` 时默认继承目标进程的完整环境。Windows 上这就是系统环境变量与用户环境变量的并集，因此 `LOCALAPPDATA`、`APPDATA`、`TEMP`、`GOCACHE` 等构建工具依赖的变量不会丢失。默认仍会过滤名称包含 `KEY`、`SECRET` 或 `TOKEN` 的凭证类变量，避免把服务端凭据带进命令。

需要收紧环境时，显式配置 `envAllowlist`。非空列表表示“平台基线 + 指定变量”，会停止完整继承；此时可以按需显式放行某个凭证变量：

```yaml
shell:
  envAllowlist: [LOCALAPPDATA, APPDATA, USERNAME]
```

显式写 `envAllowlist: []` 会清空环境（裸命令通常因此无法解析）。如果要关闭完整继承但保留最小平台基线，使用独立开关：

```yaml
shell:
  disableEnvInheritance: true
```

或启动时传 `--disable-env-inheritance`。`doctor` 会显示当前是 `inherit all`、`allowlist` 还是 `none`。

Windows 含空格的路径必须整体加引号；PowerShell 下调用这类外部程序还要加 `&`：

```powershell
& "C:\Program Files\Git\cmd\git.exe" --version
```

```bat
"C:\Program Files\Git\cmd\git.exe" --version
```

> `envAllowlist` 只作用于本地 `aicli-remote-tools` 后端；`envd` 后端由目标机 daemon 决定环境，不会应用此列表。
> `shell.prefer` / `shell.path` / `shell.program` / `--shell` 同样只作用于本地后端；`envd` 固定通过目标机的 `/bin/sh -c` 执行。

### 7.4 常见错误

```
COMMAND_DENIED: command "lscpu" is not in the allowlist
```

→ 把 `lscpu` 加入 `shell.allowedCommands` 并重启目标服务。

```
COMMAND_DENIED: remote shell is fail-closed: no allowedCommands/allowedCommandPatterns configured
```

→ `profile: ops/all` 且 shell 可见，但两种 allow 都为空。这是有意的 fail-closed。

启动横幅与 `doctor` 现在会直接打印可操作指引：

```text
warning: shell is visible but no allowlist is configured; every shell call will be refused (fail-closed)
  enable: set shell.allowedCommands: ["git","go"] (argv prefix) or
          shell.allowedCommandPatterns: ["deploy*.sh *"] (whole command)
```

```
COMMAND_DENIED: command "deploy" is denied by pattern "deploy*"
```

→ 命中了 `deniedCommandPatterns`；deny 永远优先于 allow。

```
COMMAND_DENIED: command contains a pipe (|)
```

→ 去掉管道/重定向/命令拼接；需要组合逻辑时写脚本并在 allowlist 中放行该脚本。

```
Command completed successfully with no output.
```

→ 这是**成功**结果，不是失败；`Set-Content`、`Remove-Item`、`New-Item` 等 cmdlet 成功时通常不产生 stdout。

```
output window: ... This target has no artifact store, so the omitted middle was NOT kept ...
```

→ 配置 `artifacts.root`（或启动时 `--artifacts-root`）后重启，服务会暴露 `artifact_read`，可回读完整输出。未配置时请先用 `Select-Object -First` / `Select-String` 等缩小输出范围。

### 7.5 完全放开（仅可信 target，不推荐）

如果确实要让该 target 执行任意命令，必须**同时**显式做两件事：

```yaml
profile: all
readOnly: false
shell:
  allowedCommands: ["*"]        # 显式全放行；仍受 deny 与破坏性分类器约束
  denyShellMetachars: false     # 默认即为 false；显式写出便于审计，允许 | ; && > <
```

CLI 等价写法：

```bash
aicli-remote-tools serve --http --workspace /srv/app \
  --allow-all --deny-shell-metachars=false
```

`--allow-all` 等价于 `shell.allowedCommands: ["*"]`，只是把它做成一个可读的显式
opt-out；不会自动打开元字符闸门（该闸门**默认关闭**，需显式
`--deny-shell-metachars=true` 才开启），也不会绕过 `deniedCommands` 或破坏性分类器。

即使这样，`deniedCommands` / `deniedCommandPatterns` 仍然优先，`shellrisk` 的破坏性分类器仍会拒绝递归删除根/家目录等命令。`allowedCommands: ["*"]` 配合 `denyShellMetachars: false` 等于把目标机账号的 shell 交给持有挂载令牌的客户端；只应在本机、受控 CI 或一次性沙箱中使用。

---

## 8. 权限模型

### 8.1 只有一层：本地 permission mode

远程工具不引入额外的授权层。它们和本地工具、普通 MCP 工具一样，由**会话的 permission mode** 决定是否放行：

```bash
aicli chat --remote http://127.0.0.1:18765 --permission-mode default
aicli chat --remote ... --plan
aicli chat --remote ... --accept-edits
aicli chat --remote ... --yolo          # = bypass_permissions
```

| mode | 读类工具 | 写类工具 | 执行类（shell） |
|------|----------|----------|------------------|
| `default` | 放行 | 需审批 | 需审批 |
| `accept_edits` | 放行 | 自动放行 | 仍需审批 |
| `plan` | 放行（只读探索） | 拒绝 | 拒绝 |
| `bypass_permissions` / `--yolo` | 放行 | 放行 | 放行 |
| `dont_ask` | 放行 | 未预授权则拒绝 | 未预授权则拒绝 |

关键点：

- 这里的"写类/执行类"由**工具自身属性**判定，与工具名前缀无关；例如 `mcp__wsl__write` 和本地 `write` 走同一套判定。
- `plan` 模式下远程写工具与 `shell` 都会被拒绝，不会因为"它是远程的"而绕过。
- `accept_edits` 只放宽文件编辑，不会自动执行命令。
- `--deny-tool 'mcp__wsl__shell'` 可以硬拒绝某个远程工具（假设 server key 为 `wsl`；优先于 allow 规则）。

### 8.2 目标侧策略是第二道、独立的边界

```
本地 permission mode  → 允不允许发起这次调用（allow / ask / deny）
目标 profile          → 这个工具是否存在
目标 command policy   → 这条命令能不能执行
```

三者是**与**关系。即使本地 `--yolo`，目标侧 `allowedCommands` 仍然会拒绝未授权的命令。

### 8.3 已废弃的 `policy:` 块

旧版 `remote-targets.yaml` 支持 `policy: {allowWrite, allowShell, subagentTargets...}`。这些字段**已不再生效**，加载时会打印警告：

```
target "srv": the `policy:` block (allowWrite) no longer gates anything;
remote tools are governed by the session permission mode like local ones ...
```

处理方式：删除 `policy:` 块。需要收窄时用：

1. 目标机 `profile`（决定工具面）
2. 本地 `--permission-mode` / `--deny-tool`
3. 目标机 `shell.allowedCommands`

---

## 9. 凭据、认证与审计

### 9.1 Token

| 侧 | 配置 |
|----|------|
| 目标机 | `http.tokenFile`（推荐）或环境变量（默认 `AICLI_REMOTE_TOKEN`，由 `http.tokenEnv` 指定变量名） |
| 本机 | 同名环境变量；`--remote` 自动加 `Authorization: Bearer ...`；也可用本次会话的 `--remote-token` 覆盖 |

- 回环监听（`127.0.0.1` / `::1` / `localhost`）可以不带 token。
- 非回环监听必须配置 token，否则启动失败。
- 客户端若拿不到 token，请求会得到 `401 Unauthorized`；不会静默降级。
- `serve --generate-token` 生成 32 字节随机 token（64 个十六进制字符），绑定成功
  后回显一次并仅保存在当前进程内；它不会覆盖已有 token 文件或配置。由于回显内容
  可能进入终端滚屏或服务日志，生产环境应优先使用 `tokenFile`。
- 生产环境请用 `chmod 600` 保护 `.env` / `remote.env`，并在 systemd 中用 `EnvironmentFile=` 注入，而不是写在 unit 的 `ExecStart` 里。
- **轮换 = 重启**：服务在启动时读取一次 `http.tokenFile` 或 `http.tokenEnv`，之后不再重读；
  `--generate-token` 则每次启动都生成新值。换持久 token 的次序是：更新目标机
  token 文件/env → 重启目标服务 → 更新本机同名变量或 `--remote-token`。
  重启后旧 token 立即失效（不保留双活窗口），因此本机与目标机必须同步更新，
  否则下一次调用直接 `401`。
  比较使用 `crypto/subtle.ConstantTimeCompare`；audit/access 日志只记
  `bearer:<8 位 hash>`，不落 token 原文（`internal/remotetools/token_rotation_test.go` 固定该行为）。

### 9.2 TLS / mTLS

```yaml
http:
  listen: 0.0.0.0:18765
  tlsCert: /etc/aicli/server.crt
  tlsKey: /etc/aicli/server.key
  clientCAFile: /etc/aicli/client-ca.crt
  requireClientCert: true
```

- `tlsCert` / `tlsKey` 必须成对出现。
- `clientCAFile` + `requireClientCert` 启用 mTLS，可与 Bearer Token 叠加。
- 客户端使用 `https://...`；证书校验默认开启，测试环境才考虑跳过。

**本机测试不想跳过校验（推荐）**：把自签证书导入本机信任根，`curl` 就不必带 `-k`：

- Windows（导入当前用户信任根）：`certutil -addstore -f Root server.crt`
  - 删除：`certutil -delstore Root <证书 CN 或指纹>`
  - 浏览器/严格校验客户端若仍报红，重启浏览器或点「高级 → 继续前往」。
- macOS：`sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain server.crt`
- Linux：`sudo cp server.crt /usr/local/share/ca-certificates/ && sudo update-ca-certificates`

证书 SubjectAltName 必须包含你要连的地址，否则仍会校验失败：

```bash
openssl req -x509 -newkey rsa:2048 -nodes \
  -keyout server.key -out server.crt -days 365 \
  -subj "/CN=127.0.0.1" \
  -addext "subjectAltName=DNS:localhost,IP:127.0.0.1"
```

**回环监听用 `127.0.0.1`，不要写 `localhost`**：Windows 上 `localhost` 常优先解析到 IPv6 `::1`，而服务若只监听 `127.0.0.1`（IPv4），`localhost`→`::1` 会连不上。固定用 `127.0.0.1`。

完整可复用配置见 [`backend/docs/config/examples/remote-https-token.yaml`](../../backend/docs/config/examples/remote-https-token.yaml)。

### 9.3 审计

```yaml
audit:
  path: /var/log/aicli/remote-audit.ndjson
  maxSizeMB: 64
  maxBackups: 5
  commandPreviewBytes: 0      # 0=不记录命令文本；>0 记录前 N 字节
```

每次工具调用写一行 NDJSON。字段：

| 字段 | 说明 |
|------|------|
| `ts` / `target` / `transport` | 时间、目标名、传输 |
| `tool` | 工具名（含前缀） |
| `decision` | `allow` / `deny` / `error` |
| `reason` | 错误码或策略原因 |
| `workspace` / `paths` | 工作区、被修改的路径 |
| `program` | `argv[0]` basename（shell/job_start） |
| `command_hash` | 归一化命令的 SHA-256 |
| `policy_rule` | 命中的规则，如 `allowedCommandPatterns:deploy238_*.sh` |
| `exit_code` | shell/job 的真实退出码（失败时保留） |
| `bytes_out` / `truncated` / `duration_ms` | 输出与耗时 |
| `principal` / `remote_addr` / `session_id` / `tool_call_id` | 凭据标签、来源地址、MCP 会话、调用关联 id |
| `command_preview` | 仅当 `commandPreviewBytes > 0` 时出现 |

**默认不记录文件内容，也不记录完整命令行**：只记录程序名、命令哈希和命中规则。
`commandPreviewBytes` 是显式 opt-in，开启后可能把 token/密码写进审计，需自行评估。

```bash
tail -f /var/log/aicli/remote-audit.ndjson | jq .
```

审计写入是 best-effort：写失败只报 stderr / journal，不会阻断工具调用；请同时监控服务日志。

### 9.4 HTTP 访问日志与指标

```yaml
http:
  accessLog: /var/log/aicli/remote-access.ndjson
  accessLogMaxSizeMB: 64
  accessLogMaxBackups: 5
```

访问日志记录**每个 HTTP 请求**（包括 401 和 `/metrics`）：

| 字段 | 说明 |
|------|------|
| `ts` / `remote_addr` | 时间、客户端地址 |
| `method` / `path` / `status` | 请求方法与状态码 |
| `bytes` / `duration_ms` | 响应字节与耗时 |
| `user_agent` | 客户端 UA |

不会记录 `Authorization` 头。与工具审计配合，可以区分「请求被 401 拒绝」和「工具被策略拒绝」。

指标端点（与 MCP 同端口、同一 Bearer Token）：

```bash
curl -H "Authorization: Bearer $AICLI_REMOTE_TOKEN" \
  http://127.0.0.1:18765/metrics
```

返回总调用数、失败/拒绝数、输出字节、最近延迟，以及按工具的调用计数。计数在进程内，重启归零。

### 9.5 后台作业与完整输出

```yaml
jobs:
  # 可省略；省略时使用并创建 <user-home>/.aicli/remote-tools/jobs
  root: /var/lib/aicli/jobs
  retention: 168h                    # 终态 job 和日志保留 7 天
artifacts:
  root: /var/lib/aicli/artifacts     # 默认 <workspace>/.aicli/artifacts
  maxBytes: 33554432
```

- `shell` / `job_start` / `job_output` / `job_cancel` / `job_list` 共用目标进程内的 **core `background.Manager`**，没有第二套 remote job 实现。
- `jobs.root` 是持久化根：job store 为 `<root>/background.db`，输出日志为 `<root>/logs`。目录创建或写探针失败时启动失败，不会退回内存 job 或旧 remote JobManager。
- `shell` 默认 job-first：快速完成的命令返回普通结果并自动 `Forget`；等待预算到期返回 promoted 结果和 `job_id`/`next_offset`，命令继续运行。
- `job_output` 使用 core cursor：默认从 `offset=0` 开始，把返回的 `next_offset` 原样传回即可续读；不再把 `offset=0` 解释为 tail。
- job 绑定调用方的 MCP logical session（stdio 使用目标进程的稳定 principal）；`job_output` / `job_cancel` / `job_list` 只能看到本 session 的 job。HTTP 使用有状态会话（`Mcp-Session-Id`）；客户端不维持 session 时创建/读取 job 会 fail closed。
- 升级时旧 `<root>/jobs/<id>/job.json` / `output.log` 会被启动清理：running 记录按 PID 尝试终止进程树，然后删除旧目录；旧 job 不迁移、不可查询。
- 输出被折叠时，服务端先归档完整内容并返回 `artifact_id`，模型可用 `artifact_read` 翻页。

---

## 10. 多目标与声明式配置

### 10.1 什么时候需要

- 只有一台目标：直接用 `--remote`，不需要任何文件。
- 多台目标、需要固定拓扑、需要在团队内共享连接声明：用 `.aicli/remote-targets.yaml`。
- 已有 `mcp.yaml` 的普通 MCP 服务器：照常保留，与上述两者共存。

### 10.2 文件位置

按顺序查找，首个存在者生效：

1. `<工作区>/.aicli/remote-targets.yaml`
2. `~/.aicli/remote-targets.yaml`

### 10.3 示例

```yaml
remoteTargets:
  wsl:
    transport: ssh-stdio
    ssh:
      host: 127.0.0.1
      user: wangweisheng
      port: 22
      # identityFile: ~/.ssh/id_ed25519
    remote:
      workspace: /home/wangweisheng/aicli-demo/ws
      binary: /home/wangweisheng/aicli-demo/aicli-remote-tools
      profile: ops
      toolPrefix: remote_wsl
      descriptionStyle: explicit

  prod:
    transport: http
    remote:
      listen: 127.0.0.1:18765     # 本机可直连的地址（含 SSH 转发后的回环）
      workspace: /srv/app         # http 下仅用于通过校验；实际 jail 由运行中的服务决定
      profile: readonly           # http 下不会改变已运行服务，仅提示
      toolPrefix: remote_prod
      tokenEnv: AICLI_REMOTE_TOKEN
      descriptionStyle: explicit
```

### 10.4 合并规则

- 声明生成的是**普通 MCP 服务器条目**，不需要再写一份 `mcp.yaml`。
- 与 `mcp.yaml` 同名服务器视为冲突并报错，必须只保留一份声明。
- `--remote` 与声明可以同时使用：声明先合并，`--remote` 后合并；同名时命令行优先。
- `transport: ssh-http` 需要先自行启动 `ssh-client -N -L <local>:<remote>`；未启动时调用会失败并提示。

### 10.5 相关告警

| 告警 | 含义 | 处理 |
|------|------|------|
| `the \`policy:\` block (...) no longer gates anything` | 旧授权字段已失效 | 删除 `policy:`，改用 mode / profile / allowlist |
| `profile "ops" is not applied to an http target` | HTTP 服务已运行，`#depth` 改不了它 | 修改目标机配置并重启 |
| `the remote profile "ops" must be started with the same workspace` | SSH 传入了 profile，需确认远端配置一致 | 检查远端 `--workspace` / base64 配置 |

---

## 11. 故障排查

| 现象 | 常见原因 | 处理 |
|------|----------|------|
| `401 Unauthorized` | 本机未设置 token / token 不一致 | 检查两侧 `AICLI_REMOTE_TOKEN`；确认 `.env` 位置 |
| `503 Service Unavailable` | gateway/上游瞬时不可用，或连接正在重建 | 退避重试；检查 gateway 与本地 listener 状态，不要把它当成命令失败 |
| MCP 服务标识从 `itsm` 变成 `itsm_2` | 同名 MCP server 被重复注册，客户端自动加了后缀 | 删除旧的 `itsm` 条目，只保留一个；需要固定身份时用 `--target-name` / `--instance` / `--gateway-self-slug` |
| 连 `localhost` 报 connection refused，但 `127.0.0.1` 能通 | Windows 上 `localhost` 常优先解析到 IPv6 `::1`，而服务只监听 IPv4 `127.0.0.1` | 固定用 `127.0.0.1`，不要写 `localhost`（详见 [§9.2](#92-tls--mtls)） |
| `connection refused` | 目标服务未启动 / 端口写错 / SSH 转发未建立 | `doctor` 看监听地址；`ss -ltnp`；重建转发 |
| `remote: added server ...` 后无远程工具 | 服务端 profile 未包含目标工具 / 会话策略裁剪 | `tools` 子命令确认服务端工具面；在 TUI 中查看 `/tools` 的客户端投影 |
| 启动直接失败：`workspace ... is not accessible` | 路径不存在或不是目录 | 修正 `workspace`；注意相对路径按启动 CWD 解析 |
| `PATH_DENIED` | 路径越出 `workspace`/`allowedRoots`，或符号链接逃逸 | 改路径，或把根加入 `allowedRoots` |
| `COMMAND_DENIED: not in the allowlist` | 目标侧 allowlist 未包含该命令 | 加入 `shell.allowedCommands` 并重启 |
| `COMMAND_DENIED: no allowedCommands configured` | `profile: ops` 但 allowlist 为空 | 显式配置 allowlist（fail-closed） |
| 裸命令找不到（`'git' is not recognized` / `command not found`） | 显式配置了 `envAllowlist: []`，或目标机自身没有 PATH | 删除显式空列表以恢复完整继承，或加入 `PATH`、`PATHEXT`、`HOME` 等 |
| 含空格路径报 `'C:\Program' is not recognized` | 路径没有整体加引号，或 PowerShell 下漏了 `&` | cmd：`"C:\Program Files\...\git.exe" --version`；PowerShell：`& "C:\Program Files\...\git.exe" --version` |
| `doctor` 显示 shell 是 `cmd.exe` | 目标机没有可用的 Git Bash / MSYS2 / busybox / PowerShell，或显式指定了 `cmd` | 安装 Git for Windows / PowerShell 7；或用 `shell.prefer` / `shell.path` / `--shell` 指向可用 shell |
| `doctor` 显示 `shellResolved` 为 Git Bash，但命令仍按 PowerShell 语法写 | 默认链已选中 `git-bash`（`posix-full`） | 改用 `$VAR`、`pwd`、`git status` 等 POSIX 写法；需要强制 PowerShell 时设 `shell.prefer: [pwsh]` |
| 失败时只看到 `exit status 1` | 运行的是旧版服务，或错误投影仍丢弃正文 | 重新构建并重启服务；新版会保留真实退出码和 stderr |
| 写命令成功但没有回显 | cmdlet 本身没有 stdout | 看到 `Command completed successfully with no output.` 即为成功；仍建议用 `Test-Path` 复核关键写操作 |
| 输出里的 `common\tenantctx` 显示成 tab | 可能是请求侧把单反斜杠当成 JSON 转义，或客户端对 `TextContent` 文本做了二次解码；服务端未损坏原始字节 | 看 `metadata.command_has_tab` / `command_has_backslash` / `command_escaped`：TAB 在命令里 = 请求侧；命令有反斜杠而正文是 tab = 响应侧客户端。用原始 MCP 响应或 HTTP 抓包核对；不要服务端二次转义 |
| shell 等待到期 | 命令仍在运行，结果返回 `promoted=true` + `job_id`，不是 `TIMEOUT` | 用 `job_output job_id=... offset=<next_offset>` 续读；需要停止时 `job_cancel` |
| job 状态 `timed_out` | job 自身的运行时限到期（独立于 shell 等待预算） | 检查 job 输出、目标配置或改成长任务 |
| 输出中间被省略（`NOT kept`） | 超过模型窗口且未配置 `artifacts.root` | 用 `grep`/`tail` 收窄，或配置 `artifacts.root` 后重启并翻页 |
| `COMMAND_DENIED: contains a pipe/separator` | 该 target 显式开启了 `denyShellMetachars: true` | 拆成多条命令，或删掉该项 / 改为 false（默认即允许组合） |
| `policy:` 告警 | 使用了已废弃的授权块 | 删除，改用 mode / profile / allowlist |
| `#ops` 在 HTTP 下无效 | 服务已运行，profile 固定 | 修改目标机配置并重启 |
| SSH 模式报 `binary not found` | 远端 PATH 中没有二进制 | 用 `?binary=/abs/path` |

`shell` 结果新增的 `command_has_tab` / `command_tab_count` / `command_has_backslash` / `command_backslash_count` / `command_escaped` 只在 metadata 中，**不改变正文**。`command_escaped` 是 Go 引号形式：反斜杠显示为 `\\`，TAB 显示为 `\t`。

### 11.1 快速定位顺序

```bash
# 1) 目标机配置与监听
aicli-remote-tools doctor --config /etc/aicli/remote.yaml
ss -ltnp | grep 18765

# 2) 目标机工具面
aicli-remote-tools tools --config /etc/aicli/remote.yaml

# 3) 本机 token
echo "${AICLI_REMOTE_TOKEN:-<unset>}"    # PowerShell: $env:AICLI_REMOTE_TOKEN

# 4) 直接探测 MCP 端点（HTTPS）：无 token → 401，带 token → 200 + 握手
#    （自签证书已导入信任根时不必带 -k；否则临时用 -k 跳过校验）
curl -i -k https://127.0.0.1:18765/mcp                                                  # 期望 401 Unauthorized
curl -i -k -H "Authorization: Bearer $AICLI_REMOTE_TOKEN" https://127.0.0.1:18765/mcp # 期望 HTTP 200

# 注意：浏览器/地址栏直接打开 /mcp 会返回 405/400（协议合规），
#       请用 MCP 客户端（如 `aicli chat --remote https://127.0.0.1:18765`）接入。
```

---

## 12. 安全清单

- [ ] 目标服务以**专用低权用户**运行，只对 workspace 有写权限。
- [ ] `workspace` 指向业务目录，不要指向 `/`、`/home`、`/etc`。
- [ ] `allowedRoots` 只添加确实需要共享的目录，不要整盘放行。
- [ ] 非回环监听必须启用 token；公网/跨网段再加 TLS 或 mTLS。
- [ ] `chmod 600` 保护 `.env` / `remote.env`；token 不进 shell history。
- [ ] `shell.allowedCommands` 从最小集合开始；不要放行 `sh`、`bash`、`python`、`env` 等可执行任意代码的解释器。
- [ ] `deniedCommands` 至少包含 `rm`、`dd`、`mkfs`、`shutdown` 等。
- [ ] 需要"命令也出不去"时，使用 systemd 命名空间或容器，而不是仅依赖 allowlist。
- [ ] 定期检查审计日志中的 deny 记录与异常命令。
- [ ] 升级后运行 `doctor` 与 `go test ./internal/remotetools`，确认配置仍被接受。

---

## 13. 相关文档

- 设计文档：[docs/plan/aicli-remote-tools-ssh-http-design-20261021.md](../plan/aicli-remote-tools-ssh-http-design-20261021.md)
- 工具层抽象方案：[docs/plan/tool-layer-abstraction-design-20261022.md](../plan/tool-layer-abstraction-design-20261022.md)
- 从零配置（含历史背景）：[docs/plan/aicli-remote-tools-setup-guide.md](../plan/aicli-remote-tools-setup-guide.md)
  > 注意：该文成文较早，其中 `remote-targets.yaml` 的 `policy:` 授权块已废弃；以本手册为准。
- 权限收敛记录：[docs/plan/aicli-remote-tools-permissions.md](../plan/aicli-remote-tools-permissions.md)
- SSH / SFTP 客户端：[docs/user-guide/ssh-client.md](ssh-client.md)
- aicli 主手册：[docs/user-guide/aicli.md](aicli.md)
- 运行时权限模式说明：`docs/analysis/commandcode-permissions-design-borrowing-20260926.md`
