# 用 aicli 验证子 Agent 与 Mailbox

这组演示从仓库根目录运行，让两个子会话分别核对构建版本和会话库。用 [aicli 快速入门](aicli/quickstart.md)配置可用模型，运行 `aicli doctor provider` 检查连接。确认当前 Profile 允许派发、读取文件，并按需允许等待和事件查询。

## 派发一个子会话

将下面的命令交给 [aicli exec](aicli/exec.md)。`--enable-tools` 开启工具调用，已有的 Profile 和权限规则仍然生效。

```bash
aicli exec --enable-tools "请用 subagent_spawn 派发一个只读任务，设置 read_only=true 和 shell=false。让子会话读 backend/go.mod，报告 go 指令和文件路径。收到终态报告后核对结果，说明子会话是否成功。不要修改文件。"
```

期望模型发起的 `subagent_spawn` 参数如下。`read_only` 限制写入类工具，若还需禁止命令执行，应同时设 `shell=false`。可选角色与工作目录见[便携 Agent 定义](aicli/agents.md)。

```json
{
  "message": "读取 backend/go.mod，报告 go 指令和文件路径。",
  "read_only": true,
  "shell": false
}
```

## 批量派发

在 `aicli chat` 中要求模型使用 `subagent_spawn_batch`，按以下参数派发两个独立任务，收到两份终态报告后逐项汇总。批量入口要求 `agents` 数组，每项用 `goal` 写任务正文，见 [decodeSubagentTasks](../backend/internal/agent/loop.go)。

```json
{
  "agents": [
    {
      "id": "build",
      "goal": "读取 backend/go.mod，报告主线要求的最低 Go 版本和依据。",
      "read_only": true,
      "shell": false
    },
    {
      "id": "storage",
      "goal": "读取 backend/configs/runtime.win7.yaml，报告 sessions.storePath 和依据。",
      "read_only": true,
      "shell": false
    }
  ]
}
```

## 判断演示是否成功

1. 检查实际派发回执，核对任务和会话标识。派发成功只代表任务已受理。批量演示中应能分别追踪两项任务。
2. 观察父会话收到的报告。父会话可以继续独立工作，运行时会将新报告注入后续模型请求。需要主动等一条消息时可用 `subagent_wait`。进度、审批请求和终态都可能让等待返回，等待超时也不会取消子任务。
3. 检查本轮所有必需任务的终态都已被父会话消费。被动注入在模型请求成功返回后确认，主动等待在工具结果写入历史后确认。成功的两项结果应能分别对照 [go.mod](../backend/go.mod) 和 [Win7 配置](../backend/configs/runtime.win7.yaml)。失败、取消和超时也要如实汇总。
4. 如果只看到父模型给出正确答案却没有派发回执，不能据此判定协作链路通过。需要定位时，使用 `subagent_list` 或 `subagent_inspect_task` 检查任务。`subagent_events` 无目标时只预览邮箱，有目标时查看子会话事件，均不推进父会话的消费游标。

完整交付与收尾条件见 [Mailbox 运行机制](architecture/agent-mailbox-runtime.md)。普通子会话与 [Team Run](user-guide/team.md) 的 Worker 身份分离，不能用 Worker ID 操作普通子会话。

## 旧脚本兼容

[工具注册表](../backend/internal/toolregistry/registry.go)仍接受部分旧名称。新脚本和权限规则建议使用下表左列。

| 规范名 | 兼容别名 |
| --- | --- |
| `subagent_spawn` | `spawn_agent` |
| `subagent_spawn_batch` | `spawn_subagents` |
| `subagent_wait` | `wait_agent` |
| `subagent_events` | `read_agent_events` |
| `job_start` | `background_task` |
| `job_output` | `task_output` |
| `job_cancel` | `task_kill` |
