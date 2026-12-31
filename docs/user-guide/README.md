# ai-agent-runtime 操作手册

> 面向运维和开发者的本地 AI Agent 运行时操作指南，涵盖安装、配置、启动、构建与故障排查。

---

## 目录

1. [产品概述](#1-产品概述)
2. [安装与部署](#2-安装与部署)
3. [配置](#3-配置)
4. [启动服务](#4-启动服务)
5. [日常操作](#5-日常操作)
6. [构建](#6-构建)
7. [故障排查](#7-故障排查)
8. [升级与卸载](#8-升级与卸载)

> 📖 **各 cmd 程序使用手册索引**见下方 [0. 程序使用手册](#0-程序使用手册)。

---

## 0. 程序使用手册

`backend/cmd/` 下各程序的使用手册（命令、参数、示例）：

| 程序 | 手册 | 说明 |
|------|------|------|
| `aicli` | [aicli.md](aicli.md) | AI CLI：交互式 Chat / Headless Exec / 配置管理 |
| `aicli-remote-tools` | [aicli-remote-tools.md](aicli-remote-tools.md) | 远程工具服务端；本机用 `aicli chat --remote` 接入 |
| `aicli-console` | [aicli-console.md](aicli-console.md) | aicli 原生 Windows 控制台启动器（仅 Windows） |
| `aicli-render-fixture` | [aicli-render-fixture.md](aicli-render-fixture.md) | 终端渲染 E2E 测试 fixture（仅 Windows） |
| `conpty-probe` | [conpty-probe.md](conpty-probe.md) | ConPTY 可用性探测（仅 Windows） |
| `echo-mcp-server` | [echo-mcp-server.md](echo-mcp-server.md) | MCP WebSocket 演示服务器（echo/add 工具） |
| `runtime-server` | [runtime-server.md](runtime-server.md) | HTTP API 服务 + Web 控制台后端 |
| `sftp-client` | [sftp-client.md](sftp-client.md) | SFTP 客户端（交互/批处理/直传） |
| `skillsapi-demo` | [skillsapi-demo.md](skillsapi-demo.md) | Skills API 演示客户端 |
| `ssh-client` | [ssh-client.md](ssh-client.md) | SSH 客户端（shell/命令/端口转发） |
| `ssh-keygen` | [ssh-keygen.md](ssh-keygen.md) | SSH 密钥生成与证书签发 |
| `toolkit-mcp-server` | [toolkit-mcp-server.md](toolkit-mcp-server.md) | MCP 服务器（暴露 toolkit 工具） |

> SSH/SFTP 客户端完整手册（认证、config、FAQ）另见 [docs/tools/ssh-sftp-clients-usage.md](../tools/ssh-sftp-clients-usage.md)；aicli 详细文档见 [docs/aicli/](../aicli/README.md)。
> 跨主机读写文件与执行命令（`--remote` / SSH stdio / 多目标声明）见 [aicli-remote-tools.md](aicli-remote-tools.md)。
> 对**正在运行的** aicli TUI 做脚本化远程操作（`/web/api/*`：注入 prompt、SSE 流式、
> 审批/提问、屏幕快照、会话管理、写令牌）见 [aicli-tui-remote.md](aicli-tui-remote.md)。
> Hooks（生命周期回调）配置与调试见 [hooks.md](hooks.md)。
> Shell 自动检测默认开启；如何确认当前 shell、调整候选链或强制指定路径见
> [shell-auto-detection.md](shell-auto-detection.md)。

---

## 1. 产品概述

`ai-agent-runtime` 提供一套**本地优先**的 AI Agent 运行时，包含三个主要组件：

| 组件 | 说明 | 默认入口 |
|------|------|----------|
| **aicli** | CLI 聊天/执行工具，核心用户界面 | `backend/cmd/aicli` |
| **aicli-console** | 原生 Windows 控制台启动器 | `backend/cmd/aicli-console` |
| **runtime-server** | HTTP API 服务 + Web 控制台后端 | `backend/cmd/runtime-server` |
| **前端控制台** | Web 管理界面（React + Vite） | `frontend/` |
| **SSH/SFTP 工具** | SSH 客户端、SFTP 客户端、ssh-keygen | `backend/cmd/ssh-*` |

### 架构简图

```
┌─────────────┐     ┌──────────────────┐     ┌─────────────────┐
│   aicli     │     │  runtime-server  │     │  Web 控制台     │
│ chat/exec   │     │  HTTP / SSE API  │◄────│  React + Vite   │
└──────┬──────┘     └────────┬─────────┘     └─────────────────┘
       │                     │
       └──────────┬──────────┘
                  ▼
        backend/internal/*
        agent · chat · toolkit · policy
        skills · team · provider · storage
```

### 核心能力

- **交互式 Chat**：`aicli` / `aicli chat`，流式对话、slash 命令、session 恢复、模型切换
- **Headless Exec**：`aicli exec`，JSON/JSONL 输出，适合脚本与 CI
- **工具与工作区**：文件读写、搜索、shell、patch；权限审批与策略
- **Provider 接入**：OpenAI 兼容协议、Codex OAuth；`aicli login` 交互/非交互登录
- **Skills / MCP**：将 skills 暴露为可调用能力；接入 MCP server 扩展工具面
- **多 Agent**：portable agent 定义、`subagent_spawn` 子会话、team 任务编排
- **HTTP + Web**：runtime-server 提供 `/api/agent/chat`、`/api/runtime/*`；前端工作台管理会话与 team

---

## 2. 安装与部署

### 2.1 安装 aicli

**Linux / macOS**

```bash
curl -fsSL https://raw.githubusercontent.com/wwsheng009/ai-agent-runtime/main/scripts/install-aicli.sh | bash
```

**Windows（PowerShell）**

```powershell
iwr -useb https://raw.githubusercontent.com/wwsheng009/ai-agent-runtime/main/scripts/install-aicli.ps1 | iex
```

安装完成后新开终端，验证：

```bash
aicli version        # 显示版本信息
Get-Command aicli    # Windows 确认 PATH
```

**源码安装**（需要 Go 1.26.0+）

```bash
git clone https://github.com/wwsheng009/ai-agent-runtime.git
cd ai-agent-runtime
make install-aicli
```

> 详细安装说明见 [docs/aicli/install.md](../aicli/install.md) 和 [docs/aicli/quickstart.md](../aicli/quickstart.md)。

### 2.2 部署 runtime-server

#### 从源码编译

```bash
cd backend
go build -o dist/runtime-server.exe ./cmd/runtime-server
```

#### 使用构建脚本

```powershell
# 主构建（先按 §2.3 生成 frontend/dist，或加 -EmbedPlaceholder 仅嵌入占位页）
pwsh -File ./scripts/build.ps1 -Target windows -Tools runtime-server -Version v1.0.0

# Win7 兼容构建
pwsh -File ./scripts/build.ps1 -Target win7 -Tools runtime-server -Version win7-v1.0.0
```

产物位于 `backend/dist/runtime-server.exe`（主线）或 `backend/dist/runtime-server-win7.exe`（Win7）。

#### 启动 runtime-server

```bash
# 前台启动（开发调试）
./backend/dist/runtime-server.exe serve --listen 127.0.0.1:8101

# 后台启动（生产）
./backend/dist/runtime-server.exe start --listen 127.0.0.1:8101 --wait 30s
```

### 2.3 部署 Web 控制台

1. 确保 Node.js 和 pnpm 已安装：
   ```bash
   node --version
   pnpm --version
   ```

2. 安装前端依赖并构建：
   ```bash
   cd frontend
   pnpm install --frozen-lockfile
   pnpm build
   ```

3. 从仓库根目录运行 [构建脚本](../../scripts/build.ps1)，把 `frontend/dist` 暂存到 `backend/internal/webui/dist` 后编译进二进制。前端有变化时需要重新构建服务，单独重启不会嵌入新文件。

   ```powershell
   pwsh -File ./scripts/build.ps1 -Target windows -Tools runtime-server -Version dev
   ```

> 构建时可用 `-EmbedPlaceholder` 跳过前端嵌入，仅放入占位符；可用 `-KeepEmbeddedWebUI` 保留现有嵌入资源。

---

## 3. 配置

### 3.1 配置文件体系

| 配置文件 | 用途 | 默认路径 |
|----------|------|----------|
| `config.yaml` | aicli 与 runtime-server 的引导配置 | 用户层 `~/.aicli/config.yaml`，项目层 `./.aicli/config.yaml` |
| `aicli.yaml` | 兼容旧版引导配置名 | `./aicli.yaml` |
| `runtime.yaml` | 标准版运行参数 | `~/.aicli/runtime.yaml` |
| `runtime.win7.yaml` | Win7 版运行参数 | `~/.aicli/runtime.win7.yaml` |

### 3.2 runtime.yaml 配置详解

```yaml
version: "v1"

shell:                                     # 默认自动检测；整段省略即使用这些默认值
  autoDetect: true
  strictProbe: true
  probeTimeout: 3s
  scriptDelivery: stdin

sessions:
  backend: sqlite                          # 会话存储后端（仅支持 sqlite）
  storePath: session_history.sqlite        # 会话数据库路径（与 aicli 共享的主库，相对 sessions.dir）

agent:
  maxSteps: 0                              # Agent 最大步数（0=无限制）
  maxToolCalls: 0                          # 最大工具调用次数（0=无限制）
  timeout: 0s                              # Agent 超时（0=无限制）
  enableParallelTools: true                # 启用并行工具执行
  maxParallelToolCalls: 4                  # 最大并行工具数

background:
  defaultTimeout: 0s                       # 后台任务默认超时（0=无限制）
  monitorInterval: 250ms                   # 后台任务监控轮询间隔
  heartbeatTimeout: 30s                    # 后台任务心跳超时
  launchMaxAttempts: 3                     # 后台任务启动最大重试次数
  recoveryMaxAttempts: -1                  # 后台任务恢复最大重试次数（-1=无限）

context:
  fallbackMaxPromptTokens: 32000           # 上下文窗口回退 token 上限

images:
  cacheMaxAge: 1h                          # 图片缓存有效期
  generations:
    default_model: gpt-image-2             # 默认图片生成模型
    default_size: "1024x1024"              # 默认图片尺寸
    request_timeout: 5m                    # 图片生成请求超时

observe:
  enabled: true                            # 启用运行时观测 API

sessionRuntime:
  defaultPersistence: memory               # 会话运行时持久化模式（memory 或 file）
  storePath: ../data/runtime/session_runtime.sqlite  # 运行时专用存储路径
```

> `shell:` 段可以完全省略，自动检测仍然开启。候选顺序、强制路径、WSL 与配置覆盖规则见
> [shell-auto-detection.md](shell-auto-detection.md)。

### 3.3 配置搜索路径

**引导配置**由 `runtime-server serve --config <路径>`（简写 `-c`）显式选定。省略时，默认按以下顺序从低到高合并，同名设置由高层覆盖。

1. `./configs/config.yaml`
2. `./config.yaml`
3. `./aicli.yaml`
4. `~/.aicli/config.yaml`
5. `./.aicli/config.yaml`

`AICLI_CONFIG_MERGE=off` 时只取优先级最高的现存文件。层级定义见 [ConfigLayerStack](../../backend/internal/agentconfig/config_layers.go)。

**运行参数**单独加载。需要指定文件时，在引导配置的 `skills_runtime.config_file` 中填写绝对路径。否则 [runtime-server](../../backend/cmd/runtime-server/main.go) 的进程级配置只读用户层，文件缺失时使用内置默认值。工作区的 shell 设置按会话解析，服务启动目录下的项目设置不会成为所有工作区的运行参数。仓库的 `backend/configs/runtime*.yaml` 可用作示例。详见[配置加载与保存](../config/aicli-config-load-save.md)。

### 3.4 会话存储模式

同一用户下，标准版、Win7 版、aicli 和 runtime-server 默认共同读写 `~/.aicli/sessions/session_history.sqlite`。SQLite 用 WAL 和 `busyTimeout` 协调并发访问。旧版定时复制机制已移除。

---

## 4. 启动服务

### 4.1 启动 runtime-server

```bash
# 查看帮助
runtime-server --help
runtime-server serve --help

# 前台启动（默认监听 :8101）
runtime-server serve

# 显式选择已有的引导配置（Bash）
runtime-server serve -c "$HOME/.aicli/config.yaml" --listen 127.0.0.1:8101

# 启用 pprof 诊断
runtime-server serve --pprof

# 后台启动（带等待确认）
runtime-server start --listen 127.0.0.1:8101 --wait 30s

# 停止服务
runtime-server stop

# 查看状态
runtime-server status
```

### 4.2 启动 Web 控制台

runtime-server 内置嵌入式 Web 前端，启动后访问：

```
http://localhost:8101/
```

#### 统一设置面板

在工作台点 **设置**，即可在同一个大窗口调整偏好、管理运行配置和安排任务。顶栏的 **自动化任务** 和 **更多入口 → 运行时配置** 也是这个窗口的快捷入口，分别直达任务和 Provider 配置。

- **桌面**：在左侧搜索或选菜单，右侧显示对应内容。可以搜“主题”“后端配置”或“定时任务”。选中结果后会恢复完整菜单并标出当前项。
- **窄屏**：点左上角“设置菜单”，选一项进入内容。只想回到刚才的内容，点左上角返回箭头，搜索词会保留。右上角 × 才是关闭设置。

| 想做什么 | 设置菜单 | 可用的直达地址 |
|---|---|---|
| 改主题、语言、密度或聊天默认值 | 个人偏好 → 外观、工作区、聊天默认值 | `/settings`、`/settings/workspace` |
| 管理定时任务、模板与运行日志 | 任务与执行 → 自动化任务 | `/automation` 或 `/runtime/schedule`，模板用 `/runtime/schedule?view=templates` |
| 配置模型供应商与路由 | 模型与路由 → Provider 配置 | `/runtime/config` |
| 管理联网搜索、技能和连接器 | 工具与集成 | `/runtime/skills`、`/runtime/connectors` |
| 调整限流、并发与重试 | 性能与可靠性 | 从设置菜单选择 |
| 查看网络、认证或配置源码 | 系统与网络 | 从设置菜单选择 |

**哪些修改要保存？** 外观等前端偏好即时生效。文件配置和联网搜索分别保存，切到其他分区时可点“返回未保存的配置”（窄屏“回到草稿”）继续编辑。关闭或后退时如提示放弃修改，选取消即可留下。创建任务、保存连接器等操作各自提交，关闭设置不会撤销已提交的操作。

**如何回到刚才的位置？**

- 从自动化模板新建任务，取消后仍在模板页签，创建成功才转到任务列表。设置窗口内切换分区也会保留所选任务页签。
- 在连接器编辑表单中，模型路由的返回箭头回到路由摘要；关闭路由选择器回到编辑表单，取消编辑才回列表。
- 从工作台打开设置，关闭后回到原会话，保留聊天草稿，焦点回到打开窗口的按钮（从“更多入口”进入则回到该按钮）。
- 服务日志 `/logs` 和使用分析 `/usage` 仍是独立页面。从这些页面进入运行时配置，关闭设置会回到本标签页最近的工作台。新标签页没有原会话时，关闭设置回到新聊天。

### 4.3 健康检查

```bash
# HTTP 健康检查端点
curl http://localhost:8101/api/runtime/health
```

成功响应包含 `runtime` 和 `health`。若收到 HTTP 403，请检查管理权限，详见[治理说明](../skill_runtime/governance_api_guide.md)。

### 4.4 日志

前台运行时先看终端输出，再检查 `~/.aicli/logs/runtime-server.log` 或部署所指定的日志路径。也可以通过[日志 API](../skill_runtime/runtime_operations_api.md#runtime-logs)查询。

---

## 5. 日常操作

### 5.1 aicli 基本用法

```bash
# 初始化配置
aicli init --global

# 登录 provider
aicli login

# 进入交互式聊天
aicli

# 执行单次对话（默认不提供工具；需分析本地内容时可从标准输入传入）
aicli exec "解释什么是幂等性"

# 查看版本
aicli version
```

`exec` 和 `doctor provider` 不再按列表顺序猜测服务商。旧脚本若依赖这一行为，请指定 `--provider`、`--model`，或登录时用 `--set-default` 确认默认目标。读取模型列表、验证实际调用、写入配置是三件不同的事；登录探测即使使用 `--dry-run` 也可能计费。

`doctor provider` 默认检查直连、无工具执行、无工具聊天，共三项真实调用，重试可能增加费用。`test` 调用失败或诊断有任一必测项失败时，命令会输出结果并非零退出。脚本应同时检查退出码和报告。详见[执行说明](../aicli/exec.md)与[诊断选项](../aicli/faq.md#9-doctor-相关怎么用)。

### 5.2 会话管理

**在 Web 工作台开始对话**：需要操作项目文件时，先在新聊天中“添加目录”或选择已有目录。不选目录则使用运行时默认目录。快捷任务卡只填入文字；已有内容会保留，可用“撤销插入”撤回最后一次追加。模型菜单里的协议示例不代表可用，旧服务端未提供来源时显示“来源未知”。

**首次发图**：添加图片，看到“已上传，待发送”后输入问题并发送，无需先发占位消息。等待结果或审批时不要重复发送。批准工具前核对范围；只想批准本次就不要勾选记忆。审批说明不能代替权限限制。

| 工作台提示 | 下一步 |
|---|---|
| 任务未提交 | 检查输入或重新选择团队模板，修改后再发送。若已开始写下一条，可先复制原文。 |
| 提交结果待确认 | 先看最近会话和历史。“恢复上一条”只回填文字，不会重新执行。确认未执行后再决定是否重发。 |
| 会话创建结果待确认 | 可能已有空会话，但图文未发出。先查最近会话，复制原文后再丢弃快照；刷新后需要重新添加图片。 |
| 停止未确认 | 点“查看进度”。仍是原回合且需要停止时再点“重试停止”。断开浏览器不等于取消，停止也不会撤销已写入的文件。 |

发送恢复快照在当前标签页中最多保留 30 分钟，不保存图片。若提示存储不可用，请在刷新或离开前先复制文字。

**短屏手机**：长草稿可在输入框内上下滚动。屏幕高度不足时，快捷任务卡可能收起；缩短草稿或切回竖屏后再看。若看不清发送、停止或审批结果，先确认当前任务状态，不要重复提交。

- **Session 恢复**：runtime-server 支持会话断线恢复，通过 `/api/runtime/sessions/{id}/runtime/events` 回放事件
- **Session 历史**：存储在 SQLite 数据库中，默认路径为 `~/.aicli/sessions/session_history.sqlite`
- **Session 自动压缩**：超过阈值后自动压缩历史，减少数据库膨胀

### 5.3 多 Agent 与 Team

- **Portable Agent**：通过 `aicli chat --agent <definition>` 使用自定义 agent 定义
- **Team 编排**：runtime-server 支持 team 任务创建、分派与结果汇总
- **子 Agent**：`subagent_spawn` 工具可创建子会话，`subagent_spawn_batch` 并行执行独立子任务

> 参见[子会话与 Mailbox](../architecture/agent-mailbox-runtime.md)、[便携 Agent 定义](../aicli/agents.md)和 [Team 使用手册](team.md)。

### 5.4 Skills / MCP

- **Skills**：注册为可调用能力的工具集合，通过 `aicli chat` 自动暴露
- **MCP Server**：可在 `backend/configs/` 中配置 MCP 服务器端点，扩展工具面

> 详细说明见 [docs/skill_runtime/README.md](../skill_runtime/README.md)。

### 5.5 数据库运维

#### 查看数据库信息

```bash
# 检查 SQLite 数据库大小
python -c "
import os, glob
for f in glob.glob(os.path.expanduser('~/.aicli/sessions/*.sqlite')):
    size = os.path.getsize(f) / 1024 / 1024
    print(f'{f}: {size:.1f} MB')
"
```

#### 查找缺失的历史与迁移数据库

历史列表不一致时，先核对各进程的运行账户、`sessions.dir` 和 `sessions.storePath`。重启服务不会同步两份不同的数据库。

1. 确认所有使用原库的进程都已正常退出。保留原库，用 SQLite 的 `.backup` 命令生成一致性备份。若有未合并的 WAL 数据，单独复制 `.sqlite` 文件会遗漏记录。
2. 在新位置验证备份，确认 `PRAGMA integrity_check` 返回 `ok`。在各端实际加载的运行配置中把 `sessions.storePath` 指向同一个新文件，建议使用绝对路径。Win7 与标准版的运行配置文件名不同。
3. 启动后从 CLI 和 Web 分别核对历史，确认两端都能看到新会话，再处理旧库。详见[存储维护](../aicli/storage-maintenance.md)。

---

## 6. 构建

### 6.1 统一构建脚本

仓库提供 `scripts/build.ps1` 统一构建所有工具，支持三个目标平台：

| 参数 | 取值 | 说明 |
|------|------|------|
| `-Tools` | `all` 或逗号分隔列表 | 要构建的工具集 |
| `-Target` | `windows`, `win7`, `both` | 构建目标平台 |
| `-Version` | 版本字符串 | 注入到二进制中的版本号 |
| `-OutputDir` | 目录路径 | 产物输出目录（默认 `backend/dist`） |
| `-SkipTests` | 开关 | 跳过测试 |
| `-SkipDependencyCheck` | 开关 | 跳过依赖检查 |

**示例**

```powershell
# 构建所有工具 × Win7
pwsh -File ./scripts/build.ps1 -Target win7 -Tools all -Version win7-v1.0.0

# 构建 runtime-server 主线版
pwsh -File ./scripts/build.ps1 -Target windows -Tools runtime-server -Version v1.0.0

# 构建 SSH 工具族（Win7）
pwsh -File ./scripts/build.ps1 -Target win7 -Tools ssh-client,sftp-client,ssh-keygen

# 同时构建两套目标
pwsh -File ./scripts/build.ps1 -Target both -Tools all -Version v2.0.0
```

### 6.2 向后兼容的旧脚本

旧脚本名保留为薄壳包装器，参数不变：

| 旧脚本 | 等价于 build.ps1 调用 |
|--------|----------------------|
| `build-aicli-win7.ps1` | `-Tools aicli,aicli-console -Target win7` |
| `build-runtime-server-win7.ps1` | `-Tools runtime-server -Target win7` |
| `build-ssh-sftp-clients-win7.ps1` | `-Tools ssh-client,sftp-client -Target win7` |

### 6.3 Win7 构建说明

Win7 构建使用 **Go 1.21.4** 工具链和独立的 `go.win7.mod` 依赖图，确保二进制在 Windows 7 SP1 上可运行。

- 构建标签：`-tags win7compat`
- CGO：`CGO_ENABLED=0`
- 产物后缀：`-win7.exe`

> 详细构建说明见 [docs/aicli/windows7-build.md](../aicli/windows7-build.md)。

### 6.4 Makefile 目标

| 目标 | 说明 |
|------|------|
| `make build` | 构建所有工具 |
| `make aicli` | 构建 aicli |
| `make install-aicli` | 安装 aicli 到 `$GOBIN` |
| `make test` | 运行测试 |
| `make lint` | 代码检查 |
| `make frontend-build` | 构建前端 |

---

## 7. 故障排查

### 7.1 STORE_TIMEOUT / 503

**现象**：Web 页面访问会话列表时返回 "会话存储查询超时（共享数据库被并发写入占用）"（503）。

**原因**：aicli 与 runtime-server 同时操作同一 SQLite 数据库，aicli 写入锁阻塞了 runtime-server 的读取。

**解决**：
1. 检查是否有残留的旧进程（`aicli` 或 `runtime-server`）未正常退出：
   ```bash
   # Windows
   Get-Process | Where-Object { $_.ProcessName -match 'aicli|runtime-server' }
   # Linux
   ps aux | grep -E 'aicli|runtime-server'
   ```
2. 强制结束旧进程后重启 runtime-server
3. 若仍频繁超时，可调大 `sessions.busyTimeout`（默认 5s）

### 7.2 SQLite 文件锁

**现象**：`os.Remove` 无法删除文件，或 `os.Rename` 失败。

**原因**：Windows 上被其他进程打开的文件无法删除/重命名。若其他进程（aicli 或 runtime-server）正在读写该 SQLite 文件则会失败。

**解决**：
- 确保 aicli 进程已退出后再重启 runtime-server
- 避免在 runtime-server 运行时手动操作 SQLite 文件

### 7.3 启动失败：端口被占用

**现象**：`runtime-server serve` 报端口绑定失败。

**解决**：
```bash
# 查找占用端口的进程
# Windows
netstat -ano | findstr :8101
# Linux
ss -tlnp | grep 8101

# 使用 --listen 指定其他端口
runtime-server serve --listen 127.0.0.1:8102
```

### 7.4 Web 前端 404 / 空白页

**现象**：访问 `http://localhost:8101/` 返回 404 或空白页。

**原因**：runtime-server 二进制中未嵌入前端资源（使用了 `-EmbedPlaceholder` 构建）。

**解决**：
1. 重新用前端构建产物编译 runtime-server（去掉 `-EmbedPlaceholder`）
2. 或直接访问 API 端点：`http://localhost:8101/api/runtime/health`

### 7.5 aicli 登录失败

**现象**：`aicli login` 报 401 或 "no providers configured"。

**解决**：
1. 确认已执行 `aicli init --global` 初始化配置
2. 检查网络能否访问 provider 端点
3. 查看日志：`aicli doctor`
4. 详细 FAQ 见 [docs/aicli/faq.md](../aicli/faq.md)

### 7.6 Win7 构建启动崩溃

**现象**：Win7 上启动 exe 即报 `0xc0000005 PC=0x0`。

**原因**：产物不是用 Go 1.21.4 + `win7compat` 构建（例如遗漏了 build tag 或使用了标准 go.mod）。

**验证**：
```bash
go version -m dist/runtime-server-win7.exe | head -1
# 必须输出 "go1.21.4"
```

**解决**：使用 `build.ps1 -Target win7` 重新构建，确保 `-tags win7compat` 和 `-modfile=go.win7.mod` 同时生效。

---

## 8. 升级与卸载

### 8.1 升级二进制

```bash
# 拉取最新代码
git pull

# 重新构建并安装
make install-aicli

# 或使用构建脚本
pwsh -File ./scripts/build.ps1 -Target windows -Tools all -Version v2.0.0
```

### 8.2 升级数据库

升级前先按 [§5.5 数据库运维](#55-数据库运维) 备份会话库，保留原配置和旧版本。启动后核对历史与读写结果。

### 8.3 卸载

```bash
# Linux / macOS
make uninstall-aicli

# Windows
# 删除安装目录（默认 %LOCALAPPDATA%\Programs\aicli）
# 删除配置目录（默认 %USERPROFILE%\.aicli）
```

---

## 附录 A：相关文档索引

| 主题 | 文档 |
|------|------|
| 首次安装与快速上手 | [docs/aicli/quickstart.md](../aicli/quickstart.md) |
| 完整安装与配置 | [docs/aicli/install.md](../aicli/install.md) |
| 常见问题 | [docs/aicli/faq.md](../aicli/faq.md) |
| Headless exec | [docs/aicli/exec.md](../aicli/exec.md) |
| Portable agents | [docs/aicli/agents.md](../aicli/agents.md) |
| 图片生成工具 | [docs/aicli/tool_image_generate.md](../aicli/tool_image_generate.md) |
| Win7 构建 | [docs/aicli/windows7-build.md](../aicli/windows7-build.md) |
| Shell 自动检测与配置 | [shell-auto-detection.md](shell-auto-detection.md) |
| 运行时 / Skills / Multi-agent | [docs/README.md](../README.md) |
| 开发指南 | [docs/development-guidelines.md](../development-guidelines.md) |
| Skills 运行时 | [docs/skill_runtime/README.md](../skill_runtime/README.md) |
| 多 Agent | [子 Agent 与 Mailbox](../DEMO_AGENTS.md) · [Team](team.md) |
| SSH/SFTP 客户端 | [docs/tools/ssh-sftp-clients-usage.md](../tools/ssh-sftp-clients-usage.md) |

---

## 附录 B：常用命令速查

```bash
# === aicli ===
aicli --version                        # 查看版本
aicli init --global                    # 初始化配置
aicli login                            # 登录 provider
aicli                                  # 进入聊天
aicli exec "prompt"                    # 执行一次对话
aicli chat --session <id>              # 恢复指定会话
aicli doctor                           # 诊断检查

# === runtime-server ===
runtime-server serve                   # 前台启动
runtime-server start --wait 30s        # 后台启动
runtime-server stop                    # 停止
runtime-server status                  # 查看状态
runtime-server serve --listen :8101    # 指定端口
runtime-server serve --pprof           # 启用诊断

# === 构建 ===
pwsh -File scripts/build.ps1 -Target win7 -Tools runtime-server -Version dev
pwsh -File scripts/build.ps1 -Target both -Tools all -Version v1.0.0

# === 数据库 ===
# 查看 SQLite 文件大小
python -c "import os; print(f'{os.path.getsize(os.path.expanduser(\"~/.aicli/sessions/session_history.sqlite\"))/1024/1024:.1f} MB')"
```
