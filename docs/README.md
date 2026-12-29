# AI Agent Runtime 文档

## 安装与日常使用

- 首次使用从 [aicli 快速入门](aicli/quickstart.md) 开始。[安装与配置](aicli/install.md)、[常见问题](aicli/faq.md)和 [CLI 索引](aicli/README.md)提供完整说明。
- 部署独立服务见[操作手册](user-guide/README.md)。配置来源与写回规则见[配置加载与保存](config/aicli-config-load-save.md)。Windows 7 用户请使用[兼容包](aicli/windows7.md)。
- 命令与数据操作见[非交互执行](aicli/exec.md)、[计划模式](aicli/plan-mode.md)、[会话导入导出](aicli/session-export-import.md)、[存储维护](aicli/storage-maintenance.md)和[图像生成](aicli/tool_image_generate.md)。

## 当前实现和操作入口

| 主题 | 从这里开始 | 相关材料 |
| --- | --- | --- |
| Runtime 与技能 | [Skill Runtime](skill_runtime/README.md) | [运行与运维 API](skill_runtime/runtime_operations_api.md) · [Go 客户端](skill_runtime/skills_api_client.md) |
| 工具与 MCP | [内置工具分类与功能重叠分析](tools/builtin-tool-inventory.md) · [工具策略、目录与会话可见性](tools/tool-policy-wildcards.md) | [工具注册表](../backend/internal/toolregistry/registry.go) · [MCP 接入](mcp/README.md) |
| 普通子 Agent 与 Mailbox | [运行机制](architecture/agent-mailbox-runtime.md) | [派发演示](DEMO_AGENTS.md) · [会话 API](skill_runtime/session_agent_api.md) · [目标设计](architecture/agent-mailbox-coordination-v2.md) |
| 持久 Team | [架构与实施状态](architecture/team-architecture.md) | [操作手册](user-guide/team.md) · [Worker 结果契约](skill_runtime/team_task_outcome_contract.md) |
| 角色与配置 | [Profile 专题](profile/README.md) | [便携 AgentDefinition](aicli/agents.md) · [CLI Profile](aicli/profiles.md) |
| 自动化任务 | [Schedule 使用入口](automation-tasks/README.md) | [实施记录](automation-tasks/implementation-status.md) · [后台作业 HTTP API](skill_runtime/runtime_operations_api.md#background-jobs) |
| Agent Memory | [代码与验收状态](agent-memory/25-current-memory-status-20261126.md) | [专题索引](agent-memory/README.md) · [实施计划](agent-memory/29-memory-implementation-plan.md) · [验收证据](agent-memory/evidence/) |
| Knowledge Layer | [阶段进度与验收范围](knowledge_Layer/README.md#4-落地进度) | [实施指引](knowledge_Layer/06_implementation_index_and_guidance.md) · [架构决策](knowledge_Layer/adr/README.md) |
| TUI 渲染 | [阅读指南](aicli/tui-render-architecture.md) | [规范性目标](architecture/aicli-tui-renderer-architecture-design.md) · [实现说明](architecture/aicli-chat-unified-renderer-architecture.md) |
| Web 工作台 | [前端路线图](roadmap.md) | [页面路由](../frontend/src/App.tsx) |

独立服务用 `POST /api/agent/chat` 对话，管理接口位于 `/api/runtime/*`。核对方法与路径请查 [runtimeapi.Handler.RegisterRoutes](../backend/internal/api/runtimeapi/handler.go)，附件上传等附加路由见[服务组装](../backend/cmd/runtime-server/main.go)。Team 模板与运行实例分别使用 `/api/runtime/team-templates` 和 `/api/runtime/team-runs`，Worker 在运行上下文内通过 `team_task_report` 上报结果。

## 开发与验证

- [开发规范](development-guidelines.md) · [主线 Go 版本](../backend/go.mod) · [Win7 构建](aicli/windows7-build.md) · [Provider 配置](../backend/docs/config/README.md)
- [架构文档](architecture/) · [检查点设计](design/checkpoint-design.md) · [沙箱与挂载](architecture/fuse-local-mount.md) · [进程网格](aicli-mesh/README.md)
- [端到端验证](e2e/debug-guide.md) · [性能基线](performance/README.md) · [验收记录](evidence/)
- [Codex 集成](codex/) · [消息通道](bots/README.md) · [网关应用](gateway-app/README.md) · [原型分析](dsh-superagent-prototype/README.md)

## 计划与历史

[plan/](plan/) 同时保留进行中的方案和已被取代的阶段记录。先看文首状态，再核对实施记录和验收范围。例如[跨工作区策略](plan/subagent-workspace-policy-repair-20261213.md)和[子会话关闭](plan/mailbox-subagent-close-gap-20261220.md)分别跟踪尚待验证的问题。

[归档索引](archive/README.md)收录早期前端迁移、[多 Agent 设计](multi-agents/README.md)、旧渲染方案及排障材料。历史文档的接口、源码路径和测试结果仅适用于记录时的版本。
