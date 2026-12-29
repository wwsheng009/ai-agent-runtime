# 自动化任务（Schedule）

从 Web 的 [`/runtime/schedule`](../../frontend/src/pages/schedule-page.tsx) 或 aicli TUI 的 `/schedule` 查看任务。自动化任务负责按时间触发工作，后台作业负责管理运行中的进程。涉及持续协作、任务依赖和 Worker 身份时，请参考 [Team 使用手册](../user-guide/team.md)。

## 功能与接口

| 需求 | 入口 |
| --- | --- |
| 创建、列出、更新、删除排期 | `schedule_create`、`schedule_list`、`schedule_update`、`schedule_delete` |
| 查询规则、任务和投递历史 | `GET /api/runtime/schedule/catalog`、`GET /api/runtime/schedule/list`、`GET /api/runtime/schedule/history` |
| 暂停、恢复、立即执行 | `POST /api/runtime/schedule/pause`、`POST /api/runtime/schedule/resume`、`POST /api/runtime/schedule/run-now` |
| 查看执行记录 | `GET /api/runtime/schedule/runs` |
| 管理独立的后台作业 | `job_start`、`job_output`、`job_cancel`，见[后台作业 API](../skill_runtime/runtime_operations_api.md#background-jobs) |

工具可见性取决于宿主接入和会话策略。检查[工具目录与会话工具](../tools/tool-policy-wildcards.md#4-查询工具和分组)可区分“已注册”和“本会话可用”。立即执行请求被受理后，请在运行记录里确认结果。

## 实施与验证

[实施状态](implementation-status.md)汇总 P0–P4 的交付与验证，包括调度、存储、API、守护进程、Web 和 TUI。P5、P6 按具体机制和验证记录判断。排查时先看[调度逻辑](../../backend/internal/schedule/)、[宿主接线](../../backend/internal/schedulehost/)、[守护进程](../../backend/cmd/scheduled/)和 [HTTP 路由](../../backend/internal/api/runtimeapi/handler.go)。

## 设计与评审记录

下表按原方案的主题保留索引。早期缺口、评审意见和命名建议反映成文时的情况。

| 文档 | 内容 |
|---|---|
| [`analysis-and-implementation-plan.md`](./analysis-and-implementation-plan.md) | 参考系统机制分析、本项目差距、目标架构、数据模型、时间语义、运行时、工具层、权限、Web、**统一路线图（P0–P6）**与验收 |
| [`completeness-review-and-integration.md`](./completeness-review-and-integration.md) | **方案完整性审查**：后端组件清单、四端入口设计（frontend React / micro web / aicli TUI / gateway console）、组件计数、与 workflow/后台作业的配合、缺口补丁 |
| [`data-storage-design.md`](./data-storage-design.md) | **数据存储设计**：SQLite 位置/schema/migration/并发基线/CAS/保留/多实例租约/备份恢复/与其他存储边界 |
| [`frontend-business-chain.md`](./frontend-business-chain.md) | **前端业务链条完整性**：14 项业务场景 × 四端覆盖矩阵、创建/查看/保存/删除/历史/实时闭环、缺口与交付顺序 |
| [`review-of-design-docs.md`](./review-of-design-docs.md) | **设计文档评审**：逐条核验架构假设，2 个阻断级错误（投递机制/会话确认）、5 个重要缺口、逐文档修订清单 |
| [`background-jobs-tool-surface-and-profile-governance.md`](./background-jobs-tool-surface-and-profile-governance.md) | **后台作业工具面与 Profile 治理**：`task_*`→`job_*` 命名区分与描述规范、补 `job_list`/`job_search`、工具分组（tool group）、`background.tools.group` 配置门控、MCP 单入口桥接、profile 收窄 |
| [`tool-surface-inventory-and-naming-review.md`](./tool-surface-inventory-and-naming-review.md) | **工具面梳理与命名规范（全局）**：全量工具清单（作业/计划任务/团队/子代理/文件/监督）、命名问题诊断（`task_*` 三重载）、`job_*`/`team_*`/`subagent_*` 映射表、分批迁移策略 |
| [`scheduler-daemon-design.md`](./scheduler-daemon-design.md) | **调度守护进程设计**：三平面拆分、`cmd/scheduled`、Windows 服务 / systemd、`internal/mesh` 单实例租约、跨进程投递（HTTP + 持久 mailbox）、运维端点与分期 |
| [`embedded-execution-design.md`](./embedded-execution-design.md) | **内嵌执行设计**：delegate/embedded/auto 三模式、复用 `runtimeapi.Handler` 作库（路径 A）vs 抽取 `internal/runtimehost.Executor`（路径 B）、session 租约仲裁、受限 profile、资源/审批约束与分期 |
| [`runtimehost-executor-extraction-plan.md`](./runtimehost-executor-extraction-plan.md) | **执行核抽取分析与方案（路径 B）**：现状核验（Handler 拥有 hub/actor 工厂）、耦合点清单、`internal/runtimehost.Executor` 目标架构与接口草案、E3.0–E3.4 分阶段迁移、风险/测试/验收、开放问题；含两个阻塞缺陷（会话租约域不一致、`mode` 未接线） |
| [`mesh-scheduler-federation-design.md`](./mesh-scheduler-federation-design.md) | **调度面 mesh 化（联盟式调度，v1.1 待评审）**：事故复盘（daemon 不在岗 + store schema v3/v5 不兼容 + 空 URL delegate）、mesh 原语与 bots 多实例先例盘点、driver/deliverer/executor 角色模型、就近投递 L1–L5、能力位/版本握手/任务级 claim/misfire 四机制、S0–S5 切片、配置与接口草案、联动修订清单；**§12 完整性审查**：交付账本（唯一性）、五层多实例状态机、mesh 缺口 M1–M10（含 Renew 竞态与 fencing epoch） |
| [`automation-job-generality-design.md`](./automation-job-generality-design.md) | **自动化作业通用化设计**：`target` 执行上下文（session/workspace/headless）脱离会话绑定、Job=trigger+goal+plan+context+policy+state、作业级执行租约、headless 执行与结果回投、自然语言→规划→执行、J0–J4 分期 |
| [`aicli-executor-reuse-design.md`](./aicli-executor-reuse-design.md) | **aicli 复用执行核（E3.4）详细设计**：两处 actor 工厂逐项差异核验（D1–D8）、`Deps` 差异映射、E3.4-0/a–c 分阶段、契约测试、开放问题 O1–O3；**完整性审查 G1–G7（含阻断级租约模式修正）与架构变更影响面** |
| [`consistency-review.md`](./consistency-review.md) | **文档一致性复核**：链接/编号/术语/分期四类检查、17 处不一致修复清单、各轨分期编号（P/D/E/J/B/G）对齐 |
