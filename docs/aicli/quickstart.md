# aicli Quickstart

最短路径：

```text
安装 aicli → aicli init --global → aicli login → aicli 进入 chat
```

更完整的安装、配置字段、slash commands、session/resume、MCP、卸载说明见 [install.md](./install.md)。常见报错与排查见 [faq.md](./faq.md)。仓库总入口见 [根 README](../../README.md)。

## 0. 首次安装 checklist（含成功信号）

装完二进制后，按下面步骤即可进入可用状态（与根 README「5 分钟上手」一致）：

| 步骤 | 命令 | 目的 | 成功信号 |
|---|---|---|---|
| 0. 安装 | 安装脚本 / Release / `make install-aicli` | 得到可执行的 `aicli` | `aicli version` 打印版本号 |
| 1. 初始化配置 | `aicli init --global` | 写入用户级 `~/.aicli/config.yaml` | `aicli config` 能读到配置路径 |
| 2. 登录 provider | `aicli login ... --set-default`（见下） | 选择默认服务商，保存配置 | 核对“配置已写入”；跳过探测时显示“调用未验证”，不影响保存 |
| 3. 开始使用 | `aicli` | 进入默认交互式 chat | 模型能回复；`/model status` 显示当前 provider/model |

查看配置不调用模型。需要实际诊断时，按需选择一个 `doctor provider` 示例；每次默认做三项真实调用，可能计费：

```bash
aicli config --models
aicli doctor provider
# 或指定你有权限使用的模型
aicli doctor provider --provider openai --model gpt-4.1
```

失败时优先看 [faq.md](./faq.md)（空 providers、login models 校验、HTTP 401、Windows PATH）。

## 1. 安装

**Linux / macOS**

```bash
curl -fsSL https://raw.githubusercontent.com/wwsheng009/ai-agent-runtime/main/scripts/install-aicli.sh | bash
```

默认安装到 `~/.local/bin`（需已在 `PATH` 中）。

**Windows (PowerShell)**

```powershell
iwr -useb https://raw.githubusercontent.com/wwsheng009/ai-agent-runtime/main/scripts/install-aicli.ps1 | iex
```

默认安装到 `%LOCALAPPDATA%\Programs\aicli`，并写入当前用户 `PATH`。  
**装完后请新开一个终端**，再验证：

```powershell
Get-Command aicli
aicli version
```

**源码编译**（需要 [Go 1.26.0+](https://go.dev/dl/) 与 Make）

```bash
git clone https://github.com/wwsheng009/ai-agent-runtime.git
cd ai-agent-runtime
make install-aicli   # 安装到 $GOBIN 或 $(go env GOPATH)/bin
```

网络受限时，也可从 [GitHub Releases](https://github.com/wwsheng009/ai-agent-runtime/releases) 下载对应平台二进制，放到已在 `PATH` 的目录。

**成功信号**

```bash
aicli version
```

能打印版本号即可。

## 2. 初始化配置

推荐首次使用写用户级配置（不必先手改 YAML）：

```bash
aicli init --global
```

**成功信号**

```bash
aicli config
```

能读到配置路径（通常是 `~/.aicli/config.yaml`）。

默认配置查找顺序（**高→低优先级，首个存在即采用**）：

1. `-c/--config <path>`（显式指定；只读该文件，不做层合并）
2. `./.aicli/config.yaml`（项目级）
3. `$HOME/.aicli/config.yaml`（用户级，推荐由 `aicli init --global` 创建）
4. `./aicli.yaml`（遗留单文件）
5. `./config.yaml`（遗留散落文件）
6. `./configs/config.yaml`（便携默认）

没有配置时，启动某些命令也可能自动创建 starter；显式 `aicli init` 更清晰。字段与环境变量说明见 [install.md](./install.md)。

## 3. 登录 Provider

### 最小示例（OpenAI 兼容 API Key）

API key 登录先拉取模型列表，**默认不发送补全请求**。交互时会提示本次探测的模型数、请求数和计费风险。输入 `y` 或 `yes` 才探测；直接回车跳过，仍可保存配置。

- `--probe-models`：明确同意本次探测，不再询问。即使使用 `--dry-run`，补全请求也可能计费。
- `--skip-model-probe`：不询问，直接跳过探测。非交互、JSON 输出和 `--yes` 默认也跳过，除非指定 `--probe-models`。

交互使用可省略 `--api-key`，按提示输入；脚本可引用预先设置的环境变量：

```bash
aicli login \
  --provider openai \
  --protocol openai \
  --base-url https://api.openai.com \
  --api-key "$OPENAI_API_KEY" \
  --set-default
```

**Windows PowerShell**

```powershell
aicli login `
  --provider openai `
  --protocol openai `
  --base-url https://api.openai.com `
  --api-key $env:OPENAI_API_KEY `
  --set-default
```

“模型列表已读取”“默认模型调用已验证”“配置已写入”分别表示三件事。显示“调用未验证”时，不能据此判断模型可用。默认模型在选定协议上探测失败时，登录会返回非零退出码且不覆盖配置。

**成功信号**

```bash
aicli provider list
# 可选：要检查实际调用时，明确指定目标
aicli doctor provider --provider openai --model gpt-4.1
```

`provider list` 确认已登记；`doctor provider` 的直连、脚本和聊天三项都通过才返回 0。默认不调用工具。

### 其他常见场景

```bash
# 本地 OpenAI 兼容服务
aicli login \
  --provider local \
  --protocol openai \
  --base-url http://127.0.0.1:4000 \
  --models-path /v1/models

# Codex OAuth
aicli login \
  --provider codex \
  --protocol codex-oauth \
  --base-url https://api.openai.com \
  --auth-ref codex \
  --set-default
```

登录成功后也可再查：

```bash
aicli config
aicli config --models
```

chat 内也可以用 `/login`，与 `aicli login` 共用同一套逻辑。更多 provider 写法见 [install.md](./install.md)。

## 4. 开始聊天

```bash
# 默认进入交互式 chat（与 aicli chat 等价）
aicli

# 启动时指定 provider / model
aicli --provider openai --model gpt-4.1
aicli chat --provider openai --model gpt-4.1 --reasoning-effort medium
```

进入 chat 后建议先：

```text
/model status
/help
```

然后直接提问，例如：

```text
用三句话介绍当前目录这个项目是做什么的
```

**成功信号**：模型能回复；`/model status` 显示当前 provider/model。

退出：`/exit` 或 `Ctrl+C`。

其他常用 slash：

```text
/model gpt-4.1
/model --provider openai --model gpt-4.1
/stream on
/status
/exit
```

完整 slash 列表见 [install.md](./install.md)。

### 可选：为当前项目选择 Profile

想让当前代理独立工作，不启用子代理？在项目目录里运行：

```bash
aicli --profile solo
```

已经进入聊天时，直接输入 `/profile use solo`。用 `/exit` 退出后，在同一目录运行 `aicli`，再输入 `/profile status`。看到 `profile: solo` 就说明上次选择已生效。

升级后找不到 `solo`？在终端运行 `aicli profile seed` 补齐缺失的内置 Profile。要更换或清除本地选择，用 `/profile pick` 或 `/profile off`。详见 [工作区选择与继承](../profile/usage.md#2-选择与生效)。

## 5. 第一次真正“用起来”的 3 个例子

```bash
# 1) 交互：在仓库根目录打开 chat，让 agent 帮你看代码
cd /path/to/your/repo
aicli --prompt "总结这个仓库的目录结构，并指出入口命令"
# 启动消息完成后仍停留在交互界面，可继续输入

# 2) 非交互：一条命令拿结果（脚本 / 管道友好）
aicli chat --no-interactive --prompt "用 bullet 总结当前目录 README 的要点"

# 3) Headless / CI 风格
git diff --stat | aicli exec -p "根据下列统计概括变更范围"
```

## 6. 卡住了？先确认目标

```bash
aicli config
aicli config --models
# 确认目标后再发真实请求
aicli doctor provider --provider openai --model gpt-4.1
```

| 现象 | 优先看 |
|---|---|
| 找不到 `aicli`（尤其 Windows） | 新开终端；`Get-Command aicli`；[faq.md](./faq.md) 的 PATH 段 |
| `providers` 为空 / 没配置 | 是否做过 `init --global` 与 `login` |
| login 校验 models 失败 | base-url / key / 网络；[faq.md § login](./faq.md) |
| HTTP 401 | key 与 provider 是否匹配 |
| chat 里 `/model` 切不过去 | [faq.md](./faq.md) |

完整排错清单：[faq.md](./faq.md)。

## 7. 常用后续命令

```bash
# 诊断
aicli doctor provider
aicli doctor provider --provider openai --model gpt-4.1

# 非交互 / CI
aicli chat --no-interactive --prompt "summarize this repo"
aicli exec "解释这段代码的作用"

# 配置查看
aicli config --provider openai
aicli config --models --output json
```

## 下一步

| 需求 | 文档 |
|---|---|
| 安装细节、配置字段、slash、session、MCP、卸载 | [install.md](./install.md) |
| 常见问题与排错 | [faq.md](./faq.md) |
| headless `exec` / CI | [exec.md](./exec.md) |
| portable agent definition | [agents.md](./agents.md) |
| 图片生成 `aicli image` / `/image` | [tool_image_generate.md](./tool_image_generate.md) |
| skills 暴露与路由 | [../skill_runtime/aicli_skills_usage.md](../skill_runtime/aicli_skills_usage.md) |
| 仓库总入口 | [根 README](../../README.md) |
