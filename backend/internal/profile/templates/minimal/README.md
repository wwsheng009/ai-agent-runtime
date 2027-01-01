# {{name}}

{{description}}

由 `aicli profile create <name> --template minimal` 生成。

## 工具白名单

- 用 `view` 读取文件，用 `grep` 搜索内容。
- 用 `write` 创建或完整覆盖文件，支持 `custom` 压缩保存交接文档。
- 用 `apply_patch` 新增、修改或删除文件。
- 用 `shell` 运行验证命令。等待超时后保留返回的 `job_id`，用 `job_output` 读取后续结果。

此模板允许写操作，关闭技能和 MCP。它不提供独立启动、列举或取消作业的工具。运行时仍可提供读取大段输出所需的 `artifact_read`。

## 用法

```bash
aicli chat --profile {{name}}
aicli profile validate {{name}}
```

需要更多编辑方式或后台任务管理时，选用 `default` 或 `solo`。
