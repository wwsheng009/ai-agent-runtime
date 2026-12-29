# Code Knowledge Runtime（知识层）文档索引

先读[落地进度](#4-落地进度)，区分实现、离线测试、真实会话和发布门槛。按阶段定位代码和复现步骤，请查[实施指引 §4](06_implementation_index_and_guidance.md)。

---

## 1. 文档状态表

| 文档 | 定位 | 状态 | 事实源角色 |
|---|---|---|---|
| [`archive/00_Code_Intelligence_Project_Knowledge_Layer.md`](archive/00_Code_Intelligence_Project_Knowledge_Layer.md) | 早期对话记录合集 | **已归档**（2026-09-28 移入 `archive/`） | 仅供追溯，不作规范 |
| `01_low_token_multilanguage_ai_agent_harness_design.md` | 架构意图（原则、分层、目标、非目标） | **已加事实源边界**（2026-09-28，见其 §0；逐节删减未执行） | 架构意图 |
| `02_agent_harness_technical_design_spec_sqlite.md` | 技术规格（SQLite DDL 最全） | 待补应用顺序声明 | **core schema 唯一事实源** |
| `03_agent_harness_supplement.md` | **拆分索引**（原补充规格；正文已迁入 `supplement/*`） | **已拆分**（2026-09-28） | 历史引用映射；**extension schema 事实源 = `supplement/*`** |
| `supplement/` | `03` 拆分出的补充规格（`01`–`16`，含既有的集成文档 `05`） | **已建立**（2026-09-28 拆分完成） | **extension schema 唯一事实源** + 集成 / 检测 / LSP 规格 |
| `04_completeness_review_and_optimized_plan.md` | 完整性评审 + 优化落地计划 | **已完成，执行中** | 落地计划与验收事实源 |
| `GLOSSARY.md` | 术语表 | **已建立**（2026-09-20） | **术语唯一事实源** |
| `CHANGELOG.md` | 变更日志 | **已建立**（2026-09-20） | 变更历史 |
| [adr/](adr/README.md) | 架构决策与生效条件 | 各项状态见 ADR 原文及索引 | 决策依据 |
| [06 实施索引与指引](06_implementation_index_and_guidance.md) | 代码位置、交付切片、测试和遗留问题 | 按阶段查阅 | 实施记录 |

> **跨目录入口**：本目录 LSP 规格（[`supplement/05_runtime_integration_project_detection_and_lsp.md`](supplement/05_runtime_integration_project_detection_and_lsp.md) §1–§9 设计与接入、§10 extension schema）的**落地实施文档**位于 [`../lsp/`](../lsp/README.md)（参考实现分析 → runtime 集成设计 → 实施顺序与验收）。该目录仅为**实施方案**，不改变本目录的事实源边界。

---

## 2. 推荐阅读顺序

**新人（了解是什么）**
1. 本 README
2. `04` 的 §0 TL;DR
3. `01` 的架构意图部分
4. `GLOSSARY.md`

**实施者（准备动手）**

> 先读[实施指引](06_implementation_index_and_guidance.md)了解顺序、测试和文件位置，再查 [ADR 索引](adr/README.md)确认已生效的决策。`04` 附录 B 保留原始讨论。

0. `06_implementation_index_and_guidance.md` —— 实施顺序、ADR 门禁、每 Phase 文件落点与验收
1. `04` 的 §3（与仓库现状对齐）→ §4（v1 方案）→ §5（路线图）
2. `02` 的 core schema（注意顶部“待补应用顺序声明”标注）
3. `supplement/01_symbol_identity.md`（稳定符号 ID）、`supplement/05`（集成 / 项目检测 / LSP 工程化，extension schema 见其 §10）
4. `04` 的 §7（验收指标）

**评审者（判断对不对）**
1. `04` 的 §2（完整性问题）→ §6（风险登记）→ 附录 B（矛盾点）
2. 对照 `01` / `02` 与 `supplement/*`（原 `03`）原文逐条裁决
3. 在 `adr/` 记录裁决结果

---

## 3. 单一事实源声明

| 内容 | 唯一事实源 | 其他文档 |
|---|---|---|
| core 数据库 schema | `02` | 只引用，不复制 DDL |
| extension schema | `supplement/*`（2026-09-28 由 `03` 拆入；`03` 为拆分索引），且必须在 `02` 顶部声明应用顺序 | — |
| 架构意图与原则 | `01` | 02/03 不重复原则性内容 |
| 术语 | `GLOSSARY.md` | 所有文档使用规范名 |
| 决策 | `adr/*.md` | 推翻既有设计必须先写 ADR |
| 落地计划与验收 | `04` | Phase 状态与本 README 同步 |
| LSP 落地实施方案 | [`../lsp/`](../lsp/README.md) | 只引用，不复制 LSP 规格；与 `supplement/*` 冲突时以本目录为准 |
| 变更历史 | `CHANGELOG.md` | — |

**已裁决的关键决策（决策唯一事实源：[`adr/`](adr/README.md)；下列为摘要，`04` 附录 B 已不再是决策依据）**

- 数据库：v1 用 SQLite（不用 PostgreSQL）。
- 运行模式：进程内库 + 可选 LSP 子进程（不做独立服务）。
- DB 路径：`<workspace>/.aicli/knowledge/knowledge.db`。
- 代码位置：`backend/internal/knowledge/`。
- 工具面：`code.*` 是 `grep/view` 的增强前端，不替换。
- 记忆分层：`memorystore`（笔记）/ `factledger`（事实）/ exploration memory（任务工作集）三层分离。
- 测试文件：索引并标记 `is_test`，不再忽略。
- 语义检索：FTS5 为主，embedding 默认关闭。
- v1 表集：≤ 23 张（见 `04` §0.3；= `02` §8【v1 core】的 22 表 + `symbol_fts` 虚表；口径见 [ADR-0009](adr/0009-v1-table-set-scope.md)）。
- 并发：单写者（owner 仲裁）+ 只读降级。

---

## 4. 落地进度

本表汇总已记录的验证范围。验收指标按 [04 的定义](04_completeness_review_and_optimized_plan.md)判断，具体数据以对应报告为准。

| 阶段 | 已实现 | 离线验证 | 真实环境验证 | 门槛与遗留 |
| --- | --- | --- | --- | --- |
| 0 基线与契约 | 基线采集、探索归因表 | [基线与复算](reports/phase0_baseline_report.md) | 报告含真实任务样本 | 提供对照基线 |
| 1 索引 | 索引、粗符号与软删除对账 | [400 次调用重放](reports/phase1_shadow_report.md) | CLI/TUI、ACP、runtime-server 三个入口已验证 | ADR-0008 口径下 M1 为 35.95%，通过 31% 主门槛。单文件增量在该轮未通过 |
| 2 Exploration Memory 与 Planner | W1–W7 | [测量装置与有界回放](reports/phase2_exploration_report.md) | 回放无法证明实际收益 | 重复探索和安全复用仍需足量 A/B |
| 3 Code API | 5 个代码工具及降级路径 | 工具与配置测试通过 | [实施指引 §4](06_implementation_index_and_guidance.md)记录 `code_search` → `code_callers` 命中索引 | 探索 token、回退率和 M3 待测 |
| 4 Adapter SPI 与 LSP | 适配器、进程管理与语义查询 | 1,765 条基准样本，内置适配器精度 100%、召回 85.1% | [实施指引 §4](06_implementation_index_and_guidance.md)记录真实 LSP 定义和引用查询 | 已测通道通过精度和召回门槛，tree-sitter 仍走降级路径 |
| 5 Change Manager | 切片 1–8，增量更新、外部变更校正与恢复 | 100 次编辑后与全量结果一致，切换版本后陈旧检测 50/50 | [7 轮真实会话](reports/phase5_real_session_e2e_report.md)覆盖编辑、校正和删除传播 | 尚缺端到端 p95 统计验收 |
| 6 Context Compiler | 切片 1–7 | [进程内验收](reports/phase6_context_compiler_report.md)通过正确性、性能和回滚检查 | [早期 A/B](reports/phase5_ab_report.md)验证开关注入行为，只有 8 对有效任务 | M5 收益未验收 |
| 7 语义检索 | 可选，后置 | — | — | 等待 Phase 6 验收 |
| 8+ 跨语言、运行证据、ABAP | 延后 | — | — | 单独评估 |

**M5 仍未通过。** 早期 A/B 中 prompt token 平均下降 3.03%，置信区间跨零，两组配对任务均成功 8/8。验收要求至少 20 对任务、下降至少 25% 且成功率不降。仍需补测端到端 p95 增幅是否在 10% 以内。

---

## 5. 与相邻计划的边界

| 相邻计划 | 边界 |
|---|---|
| `docs/plan/aicli-tool-capability-convergence-plan.md` | 工具命名与优先级以其为准；本方案只补 `code.*` 的索引侧语义与降级协议 |
| `docs/plan/tool-output-artifact-cascade-audit-and-optimization-plan-20260919.md` | 工具输出归档/截断以其为准；本方案复用 `internal/artifact` |
| `docs/plan/composer-at-file-reference-workspace-search-plan.md` | 工作区搜索 UI/交互以其为准；本方案提供可选索引后端 |
| `docs/plan/llm-cache-analytics-unified-plan.md` | 缓存与分析口径以其为准；`cache_entries` 需对齐其 cache key 规范 |
| `docs/plan/session-usage-analytics-and-agent-diagnostics-plan.md` | 指标埋点与展示以其为准；本方案只新增探索归因字段 |
| `docs/plan/codex-compact-token-usage-observation-analysis.md` | 压缩策略以其为准；本方案复用 `compactruntime` |
| `docs/plan/agent-trajectory-view-implementation-plan.md` | 轨迹展示以其为准；`exploration_*` 表可作为其数据源 |
| `docs/ANALYSIS-sqlite-lock-problem.md` | SQLite 锁问题的既有分析；本方案的单写者仲裁是其直接对策 |

---

## 6. 变更流程

```text
提出变更
  → 若是 schema / 接口 / 术语 / 已决策项的改动：先写 ADR
  → 更新唯一事实源文档
  → 更新 CHANGELOG.md
  → 更新本 README 的状态表与进度表
  → 若影响落地计划：更新 04 的 Phase 状态与验收
```

---

## 7. 关键约束速查

- 不要在本目录新增"第 5 份并列设计文档"；新内容应归入 `supplement/` 或 `adr/`。
- 不要在 `02` 之外复制 DDL（extension schema 例外，落点是 `supplement/*`；`03` 为拆分索引）。**`04` 不得含 `CREATE TABLE`**——见 ADR-0007 §4.3；`index_jobs` DDL 已于 **2026-09-28 迁至 [`supplement/15`](supplement/15_change_management.md) §15.3**，`04` §4.3 其余 core 表 DDL 的引用化见 `06` §9 待办 **#19**。
- 不要在没有基线的情况下写死阈值。
- **阈值类 Gate 必须可达成**：α 与 Phase 1 门槛数值的 Gate 是 `Phase1-shadow`，**不是** `Phase0-baseline`（Phase 0 为 `mode=off`，结构上产不出 shadow 对比数据）——见 ADR-0003 §10。
- 不要让 `knowledge.mode=off` 时的行为发生任何改变。
- 任何新增表都必须回答"没有它哪个 Phase 会失败"，否则推迟。
- `06_implementation_index_and_guidance.md` 是**实施索引 / 指引**，不是"第 5 份并列设计文档"；新增此类元文档需同步更新 §1 状态表与 `CHANGELOG.md`。
