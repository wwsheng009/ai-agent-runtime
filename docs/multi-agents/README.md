# 多 Agent 历史设计与演进记录

本目录保留早期网关、多 Agent、Team 和 Profile 设计及当时的交付报告。旧文档标题中的 `current`、完成度、API 路径与操作命令均对应各自的记录日期。

## 当前使用和实现

| 主题 | 阅读入口 |
| --- | --- |
| 普通子会话 | [派发与收取结果](../DEMO_AGENTS.md) · [会话 HTTP API](../skill_runtime/session_agent_api.md) |
| Mailbox | [运行机制](../architecture/agent-mailbox-runtime.md) · [目标架构](../architecture/agent-mailbox-coordination-v2.md) |
| 持久 Team | [架构与实施状态](../architecture/team-architecture.md) · [操作手册](../user-guide/team.md) · [Worker 上报契约](../skill_runtime/team_task_outcome_contract.md) |
| 角色与策略 | [便携 AgentDefinition](../aicli/agents.md) · [Profile 专题](../profile/README.md) |

## 历史资料

- [早期多代理设计](agents/design/)与[整合计划](agents/plan/)记录仓库拆分前后的探索。
- [Team 设计](teams/design/)与[阶段计划和报告](teams/plan/)保留旧控制面的设计取舍。不要把旧 Teams 地址直接替换为 Team Run 地址。
- [Profile 早期方案](profile/)记录当时的配置假设。当前加载与写回规则见[配置专题](../config/aicli-config-load-save.md)。
