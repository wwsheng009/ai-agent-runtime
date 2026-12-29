# 历史设计与调查索引

从[文档首页](../README.md)查当前实现。本索引保留旧方案、决策过程和当时的验证结果。除单独归档的前端路线图外，以下材料沿用原路径，方便追溯已有引用。文中出现的“当前”、版本、命令和待办均以记录时点为准。

## 前端迁移

[2026-03 页面与工作区方案](../workspace_migration_team_plan.md) · [早期任务记录](../working/frontend-migration-team-20260331.md) · [2026-05 迁移评估](frontend-migration/roadmap-20260509.md)。后续方向见[前端路线图](../roadmap.md)。

## 多 Agent 与技能平台

- [多 Agent 历史目录](../multi-agents/README.md)保留早期 Profile、Team 和网关整合工作。当前产品边界见 [Team 架构](../architecture/team-architecture.md)。
- [托管轮次简化方案](../plan/multi-agent-parked-turn-gap-and-simplification-20261206.md)已冻结。[挂起与巡检方案](../plan/supervised-turn-suspension-and-agent-task-control-plan-20260923.md)的状态及恢复部分和[父会话收尾建议](../plan/subagent-parent-finalization-synthesis-optimization-20261104.md)中的旧收尾条件已被取代。当前投递和消费见 [Mailbox](../architecture/agent-mailbox-runtime.md)。
- [Skill 分篇设计](../skill_runtime/design/) · [整合稿](../skill_runtime/design2/skills_runtime_design.md) · [早期待办](../skill_runtime/plan/IMPLEMENTATION_TODO.md) · [早期进展](../skill_runtime/plan/PROGRESS.md)。接入服务请按[现行契约](../skill_runtime/README.md)。

## TUI 渲染

[渲染器架构设计 §7.3](../architecture/aicli-tui-renderer-architecture-design.md#73-与旧文档的关系规范性声明)定义目标和适用边界。以下材料可用于查找设计动机和迁移批次。

- [早期 UI 路线](../plan/aicli-ui-refactor-codex-inspired-plan.md)
- [保留式视口设计](../plan/aicli-tui-p5-owned-viewport-design.md)
- [Scene presenter 方案](../plan/aicli-tui-scene-presenter-convergence-design.md)
- [统一渲染重构计划](../plan/aicli-tui-unified-render-architecture-refactor-plan.md)
- [渲染数据面迁移记录](../plan/aicli-tui-render-data-plane-codex-migration-plan.md)

## 问题调查

[后台作业生命周期提案](../background-job-lifecycle.md) · [SQLite 锁调查](../ANALYSIS-sqlite-lock-problem.md) · [渲染区域分析](../unified-renderer-band-analysis.md) · [工作记录](../working/README.md) · [调试记录](../debug/)。复现前请核对当前代码和配置。专题下的测试报告与验收证据保留在原目录。
