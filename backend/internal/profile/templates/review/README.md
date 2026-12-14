# {{name}}

{{description}}

由 `aicli profile create <name> --template review` 生成。

## 裁剪了什么

- 工具面：view / grep / glob / list_dir / web_search / fetch / shell（allowlist）
- `read_only: true`：写操作被拒绝；shell 仅允许运行时只读白名单内的命令
- MCP：`exclude_servers: ["*"]`，所有服务器在连接前被排除

## 用法

```bash
aicli chat --profile {{name}}
aicli profile validate {{name}}
```
