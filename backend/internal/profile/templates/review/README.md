# {{name}}

{{description}}

由 `aicli profile create <name> --template review` 生成。

## 裁剪了什么

- 用 `view`、`grep`、`glob`、`list_dir` 检查文件，用 `web_search`、`fetch` 查证资料，在授权范围内用 `memory_search`、`memory_read` 查阅记忆。
- `read_only: true` 会限制写入工具。请仅用 `shell` 做只读验证，具体命令仍受会话权限策略约束。
- `job_output` 可读取超时命令的结果。此模板不提供独立启动、交互输入或取消作业的工具。
- MCP：`exclude_servers: ["*"]`，所有服务器在连接前被排除

## 用法

```bash
aicli chat --profile {{name}}
aicli profile validate {{name}}
```
