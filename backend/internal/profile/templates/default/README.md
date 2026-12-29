# {{name}}

{{description}}

由 `aicli profile create <name> --template default` 生成。

## 定位

适合日常开发，支持文件编辑、命令验证、联网检索、计划与目标、后台任务和子代理委派。技能和 MCP 沿用已有配置。

## 工具面

- allowlist（只收窄，硬闸门；支持 `prefix_*` 通配）：
  - 读取/检索：`view` / `grep` / `glob` / `list_dir`
  - 记忆检索与读取由 `memory_search` 和 `memory_read` 提供，需启用记忆工具。
  - 编辑：`write` / `edit` / `multiedit` / `apply_patch` / `append_write`
  - 命令执行：`shell` / `aicli_exec`
  - 网络：`fetch` / `web_search` / `download`
  - 产物：`artifact_read`
  - 控制/计划/目标：`ask_user_question` / `todos` / `plan_*` / `get_goal` / `update_goal`
  - `job_output` 读取命令结果，`job_cancel` 停止任务，`job_list` 找回作业编号。
  - `job_start` 主动启动后台任务，`job_input` 向交互任务发送输入。
  - `subagent_*` 包含批量委派 `subagent_spawn_batch`。
- `read_only: false`：允许写操作
- 未列入的工具（`team_*` / `schedule_*` / `code_*` / `openai_image_generate` 等）**不可用**

## 与其它模板的关系

| 模板 | 工具面 | 技能 | MCP |
| --- | --- | --- | --- |
| `minimal` | 读/搜 + 基础编辑 + shell | 全部关闭 | 全部排除 |
| **`default`** | 读/搜 + 编辑 + shell + 网络 + 计划/目标 + job/subagent | 全部可见 | 全部沿用 |
| `full` | `allowlist: ["*"]` 全量 | 全部可见 | 全部沿用 |

需要 `job_search`、`job_monitor` 或 `job_control` 时选用 `coding` 或 `full`。需要单代理工作时选用 `solo`。

## 用法

```bash
aicli chat --profile {{name}}
aicli profile validate {{name}}
```
