# {{name}}

{{description}}

由 `aicli profile create {{name}} --template solo` 生成。

适合希望由当前代理独立完成任务的场景。与 `default` 相比，`solo` 不开放 `subagent_*`，并显式拒绝这组工具及其别名（包括批量委派 `spawn_subagents`）。

读写文件、执行命令、联网检索、计划与目标、`job_*` 后台任务均保留。技能和 MCP 设置沿用 `default`。

```bash
aicli profile validate {{name}}
aicli chat --profile {{name}}
```
