# Runtime Operations API

本文列出独立 `runtime-server` 的常用操作。进程参数见 [main.go](../../backend/cmd/runtime-server/main.go)，主要 HTTP 路由见 [Handler.RegisterRoutes](../../backend/internal/api/runtimeapi/handler.go)。文中示例显式监听 8081。

## 启动与进程管理

`runtime-server` 支持以下子命令：

- `serve [--config PATH] [--listen HOST:PORT] [--pid-file PATH]`
- `start [--config PATH] [--listen HOST:PORT] [--pid-file PATH] [--wait 30s]`
- `stop [--pid-file PATH] [--pid PID] [--wait 10s]`
- `status [--config PATH] [--listen HOST:PORT] [--pid-file PATH]`

推荐本地开发启动方式：

```bash
cd backend
go run ./cmd/runtime-server serve --listen 127.0.0.1:8081
```

兼容说明：

- 不带子命令时等价于 `serve`，旧的 `go run ./cmd/runtime-server --listen ...` 写法仍可用。
- 默认 PID 文件为 `./logs/runtime-server.pid`。
- `--config` 指定引导配置。默认按层合并，运行参数另行加载，见[配置搜索路径](../user-guide/README.md#33-配置搜索路径)。

## 主入口

- `POST /api/agent/chat`
  - 当前 agent chat 主入口。
- `/api/runtime/*`
  - skills、sessions、Team 模板和运行实例、AgentControl、观测、配置、日志、文件与后台任务等运行期 API。

旧文档中的 `/api/skills/runtime/*`、`/api/skills/teams/*`、`/api/skills/agent/chat` 不应作为当前仓库的 live route，除非外层代理自行映射。

## Service Control

源码：

- `backend/internal/api/runtimeapi/service_control_handlers.go`
- `backend/internal/runtimeserver/service_api.go`

Endpoints:

- `GET /api/runtime/service`
- `POST /api/runtime/service/restart`

`GET /api/runtime/service` 返回 `service` 对象，主要字段包括：

- `running`
- `pid`
- `pid_file`
- `listen_addr`
- `config_path`
- `cwd`
- `executable`
- `started_at`
- `restart_supported`
- `note`

`POST /api/runtime/service/restart` 返回 `202 Accepted`，响应体包含 `restart.accepted`、`message`、`requested_at`。当前实现通过 runtime-server service control 层执行重启；如果未来重启脚本继续增长，应优先改成临时 `.ps1` 文件，而不是继续扩展内联 `powershell -Command`。

## Runtime Logs

源码：

- `backend/internal/api/runtimeapi/log_viewer_handlers.go`

Endpoints:

- `GET /api/runtime/logs`
- `GET /api/runtime/logs/stream`

这两个入口需要 usage/admin 授权。

`GET /api/runtime/logs` query:

- `limit`
  - 默认 `200`，最大 `500`。
- `level`
  - 可选，按日志级别过滤。
- `query`
  - 可选，按文本过滤。

响应包含：

- `entries`
- `count`
- `exists`
- `file_path`
- `next_cursor`
- `filters`

`GET /api/runtime/logs/stream` query:

- `after`
  - 可选，日志 cursor。
- `poll_ms`
  - 可选，默认约 `750ms`，最大 `5s`。
- `level`
- `query`

SSE event:

- `ready`
- `log`
- `reset`
- `error`

## Config Document

源码：

- `backend/internal/api/runtimeapi/config_document_handlers.go`
- `backend/internal/runtimeserver/config_document_runtime.go`

Endpoints:

- `GET /api/runtime/config/document`
- `PUT /api/runtime/config/document`
- `POST /api/runtime/config/document/preview`
- `POST /api/runtime/skills/config/write`

保存与预览 request 可包含：

- `raw`
- `parsed`
- `mode`
- `changed_by`

响应中的 `document` 主要字段：

- `path`
- `format`
- `raw`
- `parsed`
- `sections`
- `size_bytes`
- `updated_at`
- `warnings`
- `restart_required`
- `supports_structured_save`
- `runtime_impact`

`runtime_impact` 会标出 `changed_paths`、`hot_reload_paths`、`restart_required_paths`、`inactive_paths`、`applied_paths` 等信息。

## Agent Max Steps

源码：

- `backend/internal/api/runtimeapi/agent_max_steps.go`
- `backend/internal/runtimeserver/runtime_agent_max_steps.go`

Endpoints:

- `GET /api/runtime/config/agent/max-steps`
- `PUT /api/runtime/config/agent/max-steps`

同一个后端键（runtime 配置文件的 `agent.maxSteps`）对应两种作用域：

- 服务端缺省：请求未携带 `max_steps` 时生效，重启后仍然保留；由这组端点读写。
- 每轮请求值：聊天请求携带的 `max_steps`（工作区设置里的「最大步骤数」，本地即时生效），会覆盖服务端缺省。

`GET` 响应字段：

- `limit`：后端接受的取值上限（0 = 不限制）
- `max_steps`：当前服务端缺省值（0 = 不限制）
- `config_file`：该值所在的 runtime 配置文件路径

`PUT` request 为 `max_steps`（取值 0–`limit`），响应为 `updated`、`max_steps`、`config_file`。写入会同时更新 runtime 内存快照与配置文件：配置文件按时间戳先备份，再用 `yaml.Node` upsert 只改 `agent.maxSteps` 一个键（其余键、注释与顺序保留），成功后发布 skills-changed 事件。

配置文件尚未落盘（全新安装）时不算错误：`GET` 回默认值 `max_steps: 0` 加目标路径（`RuntimeManager.Load` 把「文件不存在」当成功并用默认值继续跑），`PUT` 会新建文件与父目录、只写 `agent.maxSteps` 这一个键——与 `skills_runtime` 策略的落盘行为一致，因此「读取缺省 → 填值保存」是闭环的。

未配置 provider 时 `GET` 返回 `503`；读取或落盘失败返回 `500`，错误文案在 `error` 字段。

## Models

源码：

- `backend/internal/api/runtimeapi/handler.go`

Endpoint:

- `GET /api/runtime/models`

用于列出前端可用的聊天 provider / model 目录。

## File Transfer

源码：

- `backend/internal/api/runtimeapi/file_transfer_handlers.go`

Endpoints:

- `POST /api/runtime/fs/read-file`
- `POST /api/runtime/fs/write-file`
- `POST /api/runtime/fs/append-file`

读文件 request:

```json
{
  "path": "relative/or/absolute/path"
}
```

写入与追加 request:

```json
{
  "path": "relative/or/absolute/path",
  "data_base64": "..."
}
```

`read-file` 响应中的 `file.data_base64` 为 base64 内容；`write-file` 返回 `200 OK`，`append-file` 返回 `202 Accepted`。

## Background Jobs

源码：

- `backend/internal/api/runtimeapi/background_handlers.go`
- `backend/internal/background/*`

Endpoints:

- `GET /api/runtime/background/jobs`
- `GET /api/runtime/background/jobs/{id}`
- `POST /api/runtime/background/jobs/{id}/cancel`
- `POST /api/runtime/background/jobs/{id}/pause`、`POST /api/runtime/background/jobs/{id}/resume`
- `POST /api/runtime/background/jobs/{id}/abandon`、`POST /api/runtime/background/jobs/{id}/requeue`
- `POST /api/runtime/background/jobs/{id}/input`、`POST /api/runtime/background/jobs/{id}/resize`
- `GET /api/runtime/background/jobs/{id}/events`
- `GET /api/runtime/background/jobs/{id}/output`

`GET /api/runtime/background/jobs` query:

- `session_id`
- `status`
  - 可用逗号分隔。当前 [parseBackgroundStatusFilter](../../backend/internal/api/runtimeapi/background_handlers.go) 只接受 `pending`、`running`、`completed`、`failed`、`cancelled`。查询其他状态时省略该过滤器，再按返回的作业状态筛选。
- `limit`
- `offset`

`events` 支持 `after` 与 `limit`；`output` 支持 `offset` 与 `limit`。

## Sessions, Checkpoints, Images

常用 route group:

- `GET/POST /api/runtime/sessions`
- `GET/PATCH/DELETE /api/runtime/sessions/{id}`
- `GET/DELETE /api/runtime/sessions/{id}/history`
- `GET /api/runtime/sessions/{id}/runtime`
- `GET /api/runtime/sessions/{id}/runtime/events`
- `GET /api/runtime/sessions/{id}/runtime/stream`
- `POST /api/runtime/sessions/{id}/runtime/commands`
- `GET /api/runtime/sessions/{id}/runtime/tool-receipts`
- `GET /api/runtime/sessions/{id}/generated-images/{name}`
- `GET /api/runtime/sessions/{id}/checkpoints`
- `GET /api/runtime/sessions/{id}/checkpoints/{checkpoint_id}/files`
- `POST /api/runtime/sessions/{id}/checkpoints/{checkpoint_id}/preview`
- `POST /api/runtime/sessions/{id}/checkpoints/{checkpoint_id}/restore`

Child-agent 控制面详见 [Session Agent HTTP API](./session_agent_api.md)。

## Team 模板和运行实例

Team 产品接口会校验调用者身份。准备好服务端认可的身份后，按[使用手册](../user-guide/team.md)操作。

| 操作 | HTTP 请求 |
| --- | --- |
| 列出、创建模板 | `GET /api/runtime/team-templates`、`POST /api/runtime/team-templates` |
| 列出运行实例、创建草稿 | `GET /api/runtime/team-runs`、`POST /api/runtime/team-runs` |
| 预检、批准后显式启动 | `GET /api/runtime/team-runs/{id}/preflight`、`POST /api/runtime/team-runs/{id}/start` |
| 查看任务、Worker | `GET /api/runtime/team-runs/{id}/tasks`、`GET /api/runtime/team-runs/{id}/workers` |
| 查看事件 | `GET /api/runtime/team-runs/{id}/events` |

表中的 `{id}` 是 Run ID。活动 Worker 在受信任的任务上下文中调用 [`team_task_report`](team_task_outcome_contract.md)。产品 HTTP API 没有任务结果上报端点。不要在任务路径后拼接 `/outcome`，也不要用 `/api/runtime/agent-control/*` 的底层任务操作代替 Worker 上报。

## 工具与自动化

- [工具目录与会话工具](../tools/tool-policy-wildcards.md#4-查询工具和分组)分别使用 `GET /api/runtime/tools/catalog` 和 `GET /api/runtime/sessions/{id}/runtime/tools`。
- [自动化任务](../automation-tasks/README.md)通过 `GET /api/runtime/schedule/list` 查询排期，`GET /api/runtime/schedule/runs` 查询执行记录。
