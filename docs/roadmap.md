# 前端路线图

本页按产品工作流汇总已交付内容和后续事项。页面入口以 [App.tsx](../frontend/src/App.tsx) 为准。各项进度与验收证据由对应专题维护。

## 当前工作台

| 场景 | 已有入口 | 核对实现与验收 |
| --- | --- | --- |
| 会话与对话 | `/workspace/sessions`、`/workspace/chats/:threadId` | [工作台组件](../frontend/src/components/workspace/)与[会话 API](skill_runtime/runtime_operations_api.md#sessions-checkpoints-images) |
| 团队协作 | Team 模板与运行实例，草稿经预检和批准后启动 | [使用流程](user-guide/team.md)与[当前架构](architecture/team-architecture.md) |
| 运行配置与技能 | `/runtime/config`、`/runtime/skills` | [配置加载与保存](config/aicli-config-load-save.md)、[Skill Runtime](skill_runtime/README.md) |
| 自动化任务 | `/runtime/schedule` | [功能和实施记录](automation-tasks/README.md) |
| 排障与用量 | `/logs`、`/usage`、`/analytics` | [运行与运维 API](skill_runtime/runtime_operations_api.md) |

## 后续方向

[2026-12-27 UI/UX 方案](plan/frontend-ui-ux-optimization-plan-20261227.md)的第 9 节记录了窄屏操作、配置失败保护和可访问性等修复与验证。第 7 节另列以下后续工作，具体排期以对应实施记录为准。

- 从独立页面返回时恢复原会话、视图与滚动位置。
- 简化 Team 创建向导，按模板、配置、计划和运行组织步骤。
- 统一多页面顶栏与后台配置信息架构。
- 按语言和命名空间拆分国际化资源，继续处理文件规模检查的遗留问题。

## 历史

[2026-05-09 迁移评估](archive/frontend-migration/roadmap-20260509.md)保留早期 Deer Flow 对照、文件规模、旧 Team 控制面和决策过程。更多材料见[归档索引](archive/README.md)。
