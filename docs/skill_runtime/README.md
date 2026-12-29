# Skill Runtime

独立服务的路由由 [runtimeapi.Handler.RegisterRoutes](../../backend/internal/api/runtimeapi/handler.go) 注册。以下示例从仓库根目录启动服务，显式使用端口 8081，便于复用本目录的示例。

```bash
cd backend
go run ./cmd/runtime-server serve --listen 127.0.0.1:8081
```

在另一个终端执行 `curl http://127.0.0.1:8081/api/runtime/skills` 查看已加载的技能。若部署启用了访问控制，请按[治理说明](governance_api_guide.md)提供所需凭据。

## 选择接口

| 需求 | 入口 | 说明 |
| --- | --- | --- |
| 与 Agent 对话 | `POST /api/agent/chat` | [JSON 响应](skills_api_result_contract.md) · [SSE 事件](skills_api_stream_contract.md) · [Go 客户端](skills_api_client.md) |
| 列出、创建或检索技能 | `GET /api/runtime/skills`、`POST /api/runtime/skills`、`GET /api/runtime/skills/search` | [来源、写入与重载](skill_sources_and_persistence.md) |
| 调试单个技能 | `POST /api/runtime/skills/{name}/execute` | 仅用于管理和调试 |
| 管理普通子会话 | `/api/runtime/sessions/{id}/agents` | [会话 API](session_agent_api.md) · [Mailbox](../architecture/agent-mailbox-runtime.md) |
| 管理 Team | `/api/runtime/team-templates`、`/api/runtime/team-runs` | [Team 使用](../user-guide/team.md) · [任务和 Worker 查询](runtime_operations_api.md#team-模板和运行实例) |
| 上报 Team 任务结果 | 活动 Worker 调用 `team_task_report` | [结果契约](team_task_outcome_contract.md)。产品 HTTP API 不提供上报端点 |

## 使用与排障

- [运行架构](current_architecture.md)和[服务运维 API](runtime_operations_api.md)介绍进程、会话、配置、日志和后台作业。
- [CLI 技能使用](aicli_skills_usage.md)和[调用机制](skill_invocation_mechanism.md)介绍如何检查目录、路由、函数暴露与实际调用。
- [配额](skills_usage_quota.md)、[搜索监控](search_monitoring_guide.md)和[搜索排障](search_monitoring_playbook.md)用于检查策略与索引。

仓库中的[技能目录](../../.agents/skills/)包含 [skill_runtime_smoke](../../.agents/skills/skill_runtime_smoke/skill.yaml)、[fetch_url_content](../../.agents/skills/fetch_url_content/skill.yaml) 和 [imagegen](../../.agents/skills/imagegen/skill.yaml) 等示例。实际可用性取决于加载目录、运行环境和会话策略。

## 设计与历史

[早期分篇设计](design/)、[合并设计](design2/skills_runtime_design.md)、[阶段进展](plan/PROGRESS.md)和[当时的待办](plan/IMPLEMENTATION_TODO.md)记录原始方案及其演进。[平台路线图](platform_runtime_roadmap.md)和[沙箱方案](sandbox_execution_plan.md)用于追溯规划。查询已交付行为时请从上表进入对应契约。
