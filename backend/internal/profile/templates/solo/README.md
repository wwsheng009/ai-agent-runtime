# {{name}}

{{description}}

由 `aicli profile create {{name}} --template solo` 生成。

适合希望由当前代理独立完成任务的场景。与 `default` 相比，`solo` 不开放 `subagent_*`，并显式拒绝这组工具及其别名（包括批量委派 `spawn_subagents`）。

保留文件读写、命令执行、联网检索、计划和目标。可用 `job_output`、`job_cancel` 和 `job_list` 跟进命令，也可用 `job_start` 和 `job_input` 启动后台任务并与交互任务通信。技能和 MCP 设置沿用 `default`。

当 `memory.mode=on` 且 `memory.tools.enabled=true` 时，可通过 `memory_search` 搜索和 `memory_read` 读取授权范围内的记忆。该模板不授权修改记忆的工具；读取可能记录使用事件。已有 Profile 不自动更新。

```bash
aicli profile validate {{name}}
aicli chat --profile {{name}}
```
