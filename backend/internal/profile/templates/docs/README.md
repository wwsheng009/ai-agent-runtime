# {{name}}

{{description}}

由 `aicli profile create <name> --template docs` 生成。

## 裁剪了什么

- 支持文件读写、内容检索、联网查证和授权内的记忆检索与读取。
- 用 `shell` 验证示例或构建文档。等待超时后，用返回的 `job_id` 调用 `job_output` 读取结果，或用 `job_cancel` 停止构建。
- skills：默认不声明（全部可见）；如需只暴露文档技能，取消 profile.yaml 中的注释

## 用法

```bash
aicli chat --profile {{name}}
aicli profile validate {{name}}
```
