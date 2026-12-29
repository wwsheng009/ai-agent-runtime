# 历史设计与调查索引

从[文档首页](../README.md)查当前实现。本索引保留旧方案、决策过程和当时的验证结果。除已迁入本目录（`frontend-migration/`、`plan/`）的材料外，其余专题历史文档沿用原路径，方便追溯已有引用。文中出现的“当前”、版本、命令和待办均以记录时点为准。

## 前端迁移

[2026-03 页面与工作区方案](../workspace_migration_team_plan.md) · [早期任务记录](../working/frontend-migration-team-20260331.md) · [2026-05 迁移评估](frontend-migration/roadmap-20260509.md) · [会话分支前端实施](plan/frontend-session-branch-fork-plan.md) · [多页签文件管理器实施记录](plan/workspace-file-manager-tabs-implementation-record-20260919.md)。后续方向见[前端路线图](../roadmap.md)。

## 多 Agent 与技能平台

- [多 Agent 历史目录](../multi-agents/README.md)保留早期 Profile、Team 和网关整合工作。当前产品边界见 [Team 架构](../architecture/team-architecture.md)。
- [托管轮次简化方案](plan/multi-agent-parked-turn-gap-and-simplification-20261206.md)已冻结。[挂起与巡检方案](../plan/supervised-turn-suspension-and-agent-task-control-plan-20260923.md)的状态及恢复部分和[父会话收尾建议](plan/subagent-parent-finalization-synthesis-optimization-20261104.md)中的旧收尾条件已被取代。当前投递和消费见 [Mailbox](../architecture/agent-mailbox-runtime.md)。
- Team 产品闭环历史执行稿：[实现规划](../implementation/team-product-closure-implementation-plan-20261122.md) · [执行方案](../implementation/team-product-closure-execution-plan.md)。
- [Skill 分篇设计](../skill_runtime/design/) · [整合稿](../skill_runtime/design2/skills_runtime_design.md) · [早期待办](../skill_runtime/plan/IMPLEMENTATION_TODO.md) · [早期进展](../skill_runtime/plan/PROGRESS.md)。接入服务请按[现行契约](../skill_runtime/README.md)。
- 滞留专题目录的早期方案：[Skill Summary-First（2026-03）](../skill_runtime/skill-summary-first-implementation-2026-03-18.md) · [Skill 沙箱执行方案](../skill_runtime/sandbox_execution_plan.md) · [Image Generation Tool 早期方案](../tools/image_generation_tool_plan.md) · [渐进式工具披露 v1](../tools/progressive-tool-disclosure-plan.v1-20261014.md) · [Provider Usage Auto-Compact 方案](../compact/provider-usage-first-auto-compact-implementation-plan-20261011.md)。

## TUI 渲染

[渲染器架构设计 §7.3](../architecture/aicli-tui-renderer-architecture-design.md#73-与旧文档的关系规范性声明)定义目标和适用边界。以下材料可用于查找设计动机和迁移批次。

- [早期 UI 路线](plan/aicli-ui-refactor-codex-inspired-plan.md)
- [保留式视口设计](plan/aicli-tui-p5-owned-viewport-design.md)
- [Scene presenter 方案](../plan/aicli-tui-scene-presenter-convergence-design.md)
- [统一渲染重构计划](../plan/aicli-tui-unified-render-architecture-refactor-plan.md)
- [渲染数据面迁移记录](plan/aicli-tui-render-data-plane-codex-migration-plan.md)
- [chat 渲染中间层设计](plan/aicli-chat-render-intermediate-layer-design-plan.md)
- [P1-1 Step 4 规划单线程增量](plan/aicli-render-p1-1-step4-planning-incremental-plan.md)
- [P2 replay 切片执行方案](plan/aicli-render-p2-replay-slice-plan-20261006.md)

## 已归档的完成/取代计划（`docs/archive/plan/`）

以下 20 篇计划已确认完成、已冻结或被后续架构取代，且无源码注释依赖，统一迁入 `docs/archive/plan/`：

| 文档 | 归档原因 |
| --- | --- |
| [aicli-chat-render-intermediate-layer-design-plan.md](plan/aicli-chat-render-intermediate-layer-design-plan.md) | 已实施（2026-08-29） |
| [aicli-render-p1-1-step4-planning-incremental-plan.md](plan/aicli-render-p1-1-step4-planning-incremental-plan.md) | Stage 0–5 全部完成（2026-10-07） |
| [aicli-render-p2-replay-slice-plan-20261006.md](plan/aicli-render-p2-replay-slice-plan-20261006.md) | S1–S5 全部完成（2026-10-06） |
| [aicli-tui-p5-owned-viewport-design.md](plan/aicli-tui-p5-owned-viewport-design.md) | historical/superseded baseline（2026-08-06） |
| [aicli-tui-render-data-plane-codex-migration-plan.md](plan/aicli-tui-render-data-plane-codex-migration-plan.md) | historical migration record（2026-07-31） |
| [aicli-ui-refactor-codex-inspired-plan.md](plan/aicli-ui-refactor-codex-inspired-plan.md) | historical roadmap（2026-07-31） |
| [background-jobs-p0-plan-20260928.md](plan/background-jobs-p0-plan-20260928.md) | P0 已实施并通过验证（2026-09-28） |
| [codex-image-generation-runtime-server-and-frontend.md](plan/codex-image-generation-runtime-server-and-frontend.md) | historical implementation plan; endpoint implemented |
| [codex-skills-compatibility-analysis.md](plan/codex-skills-compatibility-analysis.md) | historical analysis（2026-03 调研快照） |
| [frontend-session-branch-fork-plan.md](plan/frontend-session-branch-fork-plan.md) | 批次 1–4 已实施（2026-09-14） |
| [implementation-execution-plan-20261103.md](plan/implementation-execution-plan-20261103.md) | P0/P1/P2 tracked scope complete（2026-11-03） |
| [mcp-management-ui-plan.md](plan/mcp-management-ui-plan.md) | 已完成（2026-09-18） |
| [multi-agent-parked-turn-gap-and-simplification-20261206.md](plan/multi-agent-parked-turn-gap-and-simplification-20261206.md) | 已冻结并被新架构文档取代（2026-12-07） |
| [profile-scenario-context-pruning-plan-20260924.md](plan/profile-scenario-context-pruning-plan-20260924.md) | Batch 0–14 已实施（2026-09-24） |
| [provider-compatibility-adapter-layer-plan.md](plan/provider-compatibility-adapter-layer-plan.md) | done（2026-05-05） |
| [subagent-parent-finalization-synthesis-optimization-20261104.md](plan/subagent-parent-finalization-synthesis-optimization-20261104.md) | historical synthesis gate superseded（2026-11-12） |
| [subagent-tool-surface-optimization-findings-plan-20260927.md](plan/subagent-tool-surface-optimization-findings-plan-20260927.md) | F1–F8 全部落地（2026-09-27） |
| [tool-execution-failure-cascade-root-cause-analysis-and-fix-plan-20260919.md](plan/tool-execution-failure-cascade-root-cause-analysis-and-fix-plan-20260919.md) | P0 已实施并通过验证矩阵（2026-09-19） |
| [tui-skill-turn-invocation-plan.md](plan/tui-skill-turn-invocation-plan.md) | 已完成（2026-09-18） |
| [workspace-file-manager-tabs-implementation-record-20260919.md](plan/workspace-file-manager-tabs-implementation-record-20260919.md) | 已实施并验证（2026-09-19） |

## 问题调查

[后台作业生命周期提案](../background-job-lifecycle.md) · [SQLite 锁调查](../ANALYSIS-sqlite-lock-problem.md) · [渲染区域分析](../unified-renderer-band-analysis.md) · [工作记录](../working/README.md) · [调试记录](../debug/)。复现前请核对当前代码和配置。专题下的测试报告与验收证据保留在原目录。
