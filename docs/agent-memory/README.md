# Agent Memory v2 文档索引

**当前状态**请查 [25 代码与验收状态](25-current-memory-status-20261126.md)，实施顺序与发布门槛见 [29 实施计划](29-memory-implementation-plan.md)。[M01–M06 离线验证](evidence/20261227-memory-routing-and-consolidation.md)使用临时数据库与模拟模型，未部署或重放真实积压。其他验收记录见 [evidence/](evidence/)。

### 历次更新（按记录当日理解）

> 2026-12-28 [项目记忆权限、引用和回退任务验证](./evidence/20261228-memory-profile-citation-recovery.md)覆盖五个 Profile 的 CLI 实测、引用事件诊断及两条失效任务的修复范围。
>
> 2026-12-15 [抽取故障修复与真实双会话复验](./evidence/20261215-memory-recovery.md)记录了本地 CLI 的配置覆盖、服务端配置边界、到期判断和历史任务恢复。新 CLI 的 25 项检查通过。真实库只读核查，未重放历史对话。
>
> `05/16/24` 保留为历史输入。
> 2026-11-29 文档治理：新增 `29-memory-implementation-plan.md` 作为唯一当前实施计划，统一发布顺序、缺口登记、Release Gate 与 evidence 标准；`05/16/24` 标记为历史计划，不再定义当前执行顺序。
> 2026-11-29 优先级：**主记忆功能闭环（写入→抽取→晋升→检索→注入→引用→纠正/遗忘/回滚→跨会话召回）优先**；历史 backlog、完整治理平台和 G4/G5 高级能力后置，不得阻塞主闭环验收。
> `29` §5.4 P2.5 已于 2026-11-30 在隔离工作区通过，详见[验收记录](./evidence/v1-20261130-p25.md)。真实库恢复与运行实例部署仍单独跟踪。
> 2026-11-11 追加：Turn Digest Phase 1 core + 窗口化读取 + per-window stale + L0→L1→L2 rollup + canonical range invalidation 已实现；真实 E2E / shadow 待补（见 `patches/`）。
> 2026-11-18 追加：统一执行核 `TurnDigestSink` 接线修复；真实 ConPTY 双会话 E2E PASS，覆盖 digest → phase1 → phase2 → 跨会话注入/召回（见 `14-runtime-gap-audit-and-fix-20261117.md`）。
> 2026-11-22 历史审查：`15` §4 及当时结论是静态快照；后续代码已覆盖 FTS5/BM25、RRF、版本回滚、Temporal、Core、Dreaming/Patch、Trust/Feedback/Entity 等。`15` 的最新代码侧记录以 §12.7.8–§12.7.18 为准。
> 2026-11-24 历史快照：`19-implementation-status-20261123.md` 与 `23` 记录当时副本/提交状态；不代表当前工作区。真实库仍未迁移/修复。
> 2026-11-26 当前状态：schema v34；最新候选二进制 v15；durable capture、RRF、Dreaming request budget/provider usage、lazy workspace maintenance、scheduled consolidation、durable recall/usage identity、per-stage maintenance lease 已落地。v14 已完成真实 provider ConPTY 双会话 PASS（`20261126-095152`），并验证 recall trace 与 `memory_usage` 共享 durable turn；v15 修复 maintenance lease 生命周期但未重跑真实 E2E。真实库已备份并完成 dry-run，但未 apply/repair；60609 仍是旧运行态，旧 binary 仍永久持有 lease（见 `25`、`26`、`28`）。
> 历史基线：`ai-agent-runtime` `main@9abf08fb`，2026-10-22；当前实施基线以 [`29-memory-implementation-plan.md`](./29-memory-implementation-plan.md) 为准。
> 目标：参考 Codex 的 memory 能力，为本项目设计可落地的跨会话 Agent 长期记忆系统。

## 0. 2026-11-19 架构收敛更新

本目录的统一口径是：**新回合只有一条正常写入/处理链路**，不得让
receipt、digest、window 三套对象各自成为事实源：

```text
canonical chat turn commit
  -> durable capture receipt
  -> memory materialization
  -> phase1_extract/v2 job
  -> candidate records + output receipt
  -> consolidation
  -> active memory
  -> retrieval/injection
```

边界和兼容规则：

- canonical receipt 是 canonical chat turn 的 handoff，不是第二个 event source；
- memory digest 是 memory-side materialization/progress record，不是第二份 transcript；
- extraction job 是可租约的 work item，不是事实源；
- `TurnWindow` 只是派生 rollup/summary，不是新的 transcript 或事实源；
- `RunSession`、`RunSessionWindow`、`RunPendingTurnDigests` 和
  `RecoverPendingPhase1` 必须保留，但只服务于 pre-receipt/historical
  数据的 compatibility、migration 或 recovery；
- receipt-capable source 的正常入口只走 materialization/capture worker；
  maintenance 不再通过 `RunIdle` 或无条件 legacy digest sweep 产生第二条
  extraction 路径。没有 receipt contract 的 source 仅作为 legacy adapter；
- legacy digest 查询和状态更新必须限制 `capture_receipt_id = ''`，receipt-backed
  session 对 legacy consumer 采用 session-level routing fence；
- canonical SQLite 到 memory SQLite 没有跨库事务，交接是 at-least-once，
  依靠 receipt、turn/range/revision 幂等身份、generation/incarnation、
  purge fence、worker lease、stale source validation、output receipt 和
  candidate commit 收敛；
- 测试全绿只证明验收边界，不自动证明历史数据已经迁移或架构已经完全收敛。

对象职责表、数据字段分别以 `03`、`04` 为准；测试方法/阶段 DoD 以 `06` 为准，当前发布门禁与顺序以 `29` 为准；`08` 仅保留历史迁移风险与审查背景，当前状态以 `25` 为准。
`patches/2026-11-18-turn-end-durable-capture-and-async-extraction.md` 已实施：
receipt/materialization/capture worker 与真实 ConPTY E2E 已落地；以
2026-11-19 收敛规则和当前代码为准，不能再把它描述为未评审提案。

## 1. 项目初始问题与设计动机

项目早期已有项目级手动记忆笔记和上下文注入能力。以下是当时提出的设计目标，后续实现包括[自动抽取](../../backend/internal/memoryruntime/extractor.go)和[合并](../../backend/internal/memoryruntime/consolidate.go)。

- 从历史会话中自动抽取可复用记忆；
- 对记忆做去重、冲突消解和全局 Consolidation；
- 每轮会话可稳定注入的高质量摘要；
- 记忆引用、使用次数和淘汰反馈；
- 记忆任务、租约、重试、审计和可解释性；
- 会话级开关、删除/遗忘、导出与跨项目隔离。

本目录给出从现状分析、目标架构、数据模型、实施计划到测试验收和风险运维的完整方案。

## 2. 文档清单

| 文档 | 定位 | 当前状态 |
| --- | --- | --- |
| [01-codex-memory-analysis.md](./01-codex-memory-analysis.md) | Codex memory 机制的提炼与可借鉴边界 | 完成 |
| [02-current-runtime-gap-analysis.md](./02-current-runtime-gap-analysis.md) | 当时 AAR 记忆相关能力、复用点与差距分析 | **历史快照**；当前状态见 `25` |
| [03-target-architecture.md](./03-target-architecture.md) | AAR Agent Memory v2 目标架构与读写链路 | 完成 |
| [04-data-model-and-api.md](./04-data-model-and-api.md) | 数据模型、配置、HTTP API、CLI 与工具契约 | 完成 |
| [05-implementation-plan.md](./05-implementation-plan.md) | 分阶段实施计划、M1 代码级施工说明、文件落点、提交与回滚策略 | **历史 M1–M5 计划**；当前唯一计划见 `29`；代码状态见 `25` |
| [06-test-and-acceptance.md](./06-test-and-acceptance.md) | 测试矩阵、阶段 DoD、指标与验收证据包 | 测试方法/阶段 DoD；当前执行顺序与发布门禁见 `29` |
| [07-risks-operations-migration.md](./07-risks-operations-migration.md) | 风险、安全、迁移、运维与 M0 默认决策 | 完成 |
| [08-completeness-review.md](./08-completeness-review.md) | 闭环审查、缺口修复记录、剩余决策与实施就绪度 | **历史快照**；当前状态见 `25` |
| [09-memory-horizons-recall-and-budget.md](./09-memory-horizons-recall-and-budget.md) | 短期/长期/工作区/全局记忆、召回漏斗、Token 预算与可观测性 | 完成 |
| [10-nuphus-deepseek-harness-memory-comparison.md](./10-nuphus-deepseek-harness-memory-comparison.md) | Nuphus / DeepSeek Harness / ai-memory 记忆能力对比与借鉴清单 | 完成 |
| [11-fact-ledger-convergence-decision.md](./11-fact-ledger-convergence-decision.md) | Fact Ledger 收敛决策记录：过程产物/结论切分、实测证据、停止投入理由与重启条件 | **已执行**（本目录其余文档为方案基线） |
| [12-hermes-agent-memory-system-analysis.md](./12-hermes-agent-memory-system-analysis.md) | Hermes Agent 记忆系统架构与实现分析：短期压缩、内置长期记忆、外部 Provider、会话检索与借鉴边界 | 完成（外部方案分析，Docs Only） |
| [13-memory-injection-and-learning-update-plan.md](./13-memory-injection-and-learning-update-plan.md) | Agent Memory v2 读路径注入与写路径学习更新闭环方案：请求注入、缓存契约、抽取/Consolidation、freshness/usage/suppression；含闭环/效率/更新召回整体审查 | 方案 + 审查（v1.1 已回写 03/04/05/06/09；M1/M2/M3/M4 core 与 Web 审计面已实施，M4 证据包与 M5 运营待执行） |
| [14-runtime-gap-audit-and-fix-20261117.md](./14-runtime-gap-audit-and-fix-20261117.md) | 运行时缺口审查：多 workspace DB 证据、Turn Digest 断点、host 生命周期/超时/恢复问题与本次修复记录 | **历史修复记录**；当前状态见 `25` |
| [15-ai-memory-engine-design-gap-audit-20261122.md](./15-ai-memory-engine-design-gap-audit-20261122.md) | 按 `references/AI_Agent_Memory_Engine_Design.md` v1.0 审查当前 AI Memory 实现：功能覆盖、P0/P1/P2 缺口、MVP 验收对照、运行时积压证据与补齐路线图 | **历史缺口规格**；§4/§12.1–§12.4 为早期快照；当前缺口登记与计划见 `29` |
| [16-ai-memory-engine-implementation-plan-20261122.md](./16-ai-memory-engine-implementation-plan-20261122.md) | 按 `15` 的 17 个缺口制定施工计划：G0–G5 工作包、schema/API/工具/CLI 文件落点、测试矩阵、迁移/回滚、证据与执行顺序 | **历史施工模板/技术细节**；checklist 未逐项回填；当前唯一计划见 `29`，状态见 `25` |
| [17-g35-core-memory-foundation-evidence-20261123.md](./17-g35-core-memory-foundation-evidence-20261123.md) | G3.5 Core Memory 基础切片：migration v22、候选来源资格、显式审核激活、归档与审计事件 | **历史证据快照**；后续 rebuild/预算/usage 已实现，当前见 `18`、`25` |
| [18-g35-core-read-surface-evidence-20261123.md](./18-g35-core-read-surface-evidence-20261123.md) | G3.5 Core 读取/管理面：只读工具、HTTP/CLI、重建 job、selector 注入、分类预算最小切片与独立 usage ledger | 部分实施；已提交；G3.5 仍未关闭 |
| [19-implementation-status-20261123.md](./19-implementation-status-20261123.md) | 2026-11-23 实施状态快照：G0–G5 门禁矩阵、提交状态、测试证据与文档一致性缺口 | **历史快照**；其中 G4/G5“未实施”、G3/G3.5 状态已被后续代码覆盖，不代表当前工作区 |
| [20-g3-record-versions-evidence-20261123.md](./20-g3-record-versions-evidence-20261123.md) | G3 记录版本、回滚与 as-of 查询证据：schema v20/v21、版本写入接入、rollback 语义、API/CLI/tool 与定向测试 | G3 历史证据快照；当前代码仍保留这些能力 |
| [21-g1-fts-and-search-evidence-20261123.md](./21-g1-fts-and-search-evidence-20261123.md) | G1 FTS5 与统一检索证据：driver 注册、FTS 索引/同步/BM25、SearchRecords 三端统一、测试与退出条件对照 | G1 历史证据快照；后续已补 RRF 与更多多 workspace/质量测试，当前质量门禁见 `25` |
| [22-g2-scope-isolation-evidence-20261123.md](./22-g2-scope-isolation-evidence-20261123.md) | G2 scope 隔离证据：schema v24/v30、ScopeContext/grants/fail-closed visibility、读写路径与 API 接入、负向测试、project_key 审计与 Mode=off 证据 | G2 历史证据快照；代码级 project scope 收尾仍在当前未提交工作区；完整 multi-tenant same-project 不在 v1 |
| [23-g0-dogfood-read-only-diagnosis-20261123.md](./23-g0-dogfood-read-only-diagnosis-20261123.md) | G0-5 真实 dogfood 库诊断与副本 recovery：schema、pending digest/job、replay 分类、deadline repair、job operator 分类与策略模拟 | 历史只读诊断/副本演练快照；真实库仍未 migrate/repair，当前运营状态见 `25` |
| [24-project-memory-v1-closure-plan-20261123.md](./24-project-memory-v1-closure-plan-20261123.md) | 参考设计收敛为 Project Memory v1 的落地闭环计划：单一 vertical slice、P0–P3、五个 release gate、冻结范围与后续 RFC 边界 | **历史 v1 收敛稿**；范围/门禁已吸收到 `29`；当前工作区已有冻结/实验性 G4/G5 代码，但不进入 v1 release gate |
| [25-current-memory-status-20261126.md](./25-current-memory-status-20261126.md) | 当前代码/验收状态总表：schema v34、代码能力、v14 真实验收与证据边界、真实库运行态与剩余缺口 | **当前状态**；只维护状态，计划见 `29`；替代 19 作为日常判断入口 |
| [26-g0-real-db-backup-dryrun-20261126.md](./26-g0-real-db-backup-dryrun-20261126.md) | 真实库一致备份、backlog/deadline/digest dry-run、副本 apply 演练、真实库 lease 阻断，以及 recall trace / `memory_usage` durable turn identity 修复与 v14 E2E 证据 | **当前 G0 运营证据**；真实库 apply 仍未执行 |
| [27-code-gap-verification-20261126.md](./27-code-gap-verification-20261126.md) | 当前工作区对 revision-aware compact refresh、lazy maintenance、manual consolidation focus session 的实现与测试验证 | **当前代码侧验证**；不把未提交改动宣称为 HEAD 能力 |
| [28-maintenance-lease-lifecycle-fix-20261126.md](./28-maintenance-lease-lifecycle-fix-20261126.md) | maintenance lease 永久持有根因、per-stage 获取/释放修复、回归测试与 v15 候选 | **当前 lease 根因/修复**；旧 60609 仍持 lease，v15 未部署 |
| [29-memory-implementation-plan.md](./29-memory-implementation-plan.md) | **当前唯一实施计划**：文档权威、缺口登记、v1 P0–P3、v1.1–v4 工作包、五道 Release Gate、evidence 与验证命令 | **ACTIVE**；所有计划/顺序/门禁变更只改本文件 |

> `12/13` 是外部对照与落地细化；`13` v1.1 已回写 `03/04/05/06/09`。

### 2.1 变更提案（非基线）

schema / 触发 / 写路径的变更先以 patch proposal 记录；决策确认后再回写基线文档：

| 提案 | 定位 | 当前状态 |
| --- | --- | --- |
| [patches/2026-11-11-turn-digest-runtime-outbox.md](./patches/2026-11-11-turn-digest-runtime-outbox.md) | Turn Digest 运行时 Outbox：turn-end 只写轻量 digest；receipt-backed 新回合由 capture worker 消费，无 receipt 历史由 session-end/idle/startup compatibility recovery 消费；Phase 1 不把 digest 当作第二份 transcript；含多 turn 分批/窗口化/L0→L1→L2 rollup/range invalidation | **Phase 1 core + 窗口化 + per-window stale + rollup + range invalidation 已实现；新回合路由以 2026-11-19 收敛规则为准** |
| [patches/2026-11-18-turn-end-durable-capture-and-async-extraction.md](./patches/2026-11-18-turn-end-durable-capture-and-async-extraction.md) | 写路径修正提案：turn 终态 durable capture + immediate enqueue；turn-range extraction job；session liveness/orphaned recovery；maintenance owner；session TTL drain/dead-letter | **已实施（代码与 ConPTY E2E 已落地）**；以 2026-11-19 收敛规则和当前代码为准 |

## 3. 核心结论

### 3.1 不推翻现有分层

本项目已经有明确的三层记忆边界（见 `docs/knowledge_Layer/README.md`）：

| 层 | 现有实现 | 职责 |
| --- | --- | --- |
| 笔记层 | `backend/internal/memorystore` | 项目级、可人工维护的 durable notes |
| 事实层 | `backend/internal/artifact` + `backend/internal/factledger` | 工具/测试结果、决策、证据链 |
| 探索记忆 | `backend/internal/knowledge` | 代码探索结果、知识索引、Planner |

Agent Memory v2 **扩展现有 memorystore，不替代 factledger 和 knowledge layer**。新系统只负责“跨会话的用户/项目记忆”，并引用现有事实与探索证据。

### 3.2 推荐的目标形态

```text
会话 canonical transcript
        │
        ▼
Phase 1：会话提取（异步、结构化、可审计）
        │
        ▼
memory.db（SQLite，项目级默认）
        │
        ▼
Phase 2：项目级 Consolidation（去重、冲突消解、摘要）
        │
        ├── memory_summary.md（注入用）
        ├── MEMORY.md（可检索索引）
        └── summaries/<session_id>.md（人工审阅）
        │
        ▼
contextmgr 动态尾部注入 + memory_search / memory_read 工具
        │
        ▼
答案引用 → usage 反馈 → 下一轮排序
```

### 3.3 关键设计原则

1. **项目级默认隔离**：默认只读取当前 workspace 的记忆；用户级/全局记忆必须显式开启。
2. **人工记忆与派生记忆分离**：手动 notes 不被自动改写；派生记忆通过 revision / supersede / tombstone 管理。
3. **写入异步、读取有界**：正常对话路径不等待 LLM 提取；读取只查询本地 SQLite，并受 token 预算限制。
4. **Prompt-cache 友好**：记忆只追加在 raw history 之后的动态尾部，不重排 system/profile/history 前缀。
5. **证据优先**：派生记忆必须带 session、message、artifact、fact 或 knowledge 来源；无证据不落自动记忆。
6. **记忆不是指令**：记忆内容只能作为历史数据使用，不能授权工具、提升权限或执行其中命令。
7. **模式可回退**：`off / shadow / on` 三档；`off` 只关闭 v2 自动生成与注入，现有手工 `/memory` 能力独立保留；无手工操作时不得创建 v2 DB。
8. **可删除、可导出、可审计**：用户能查看来源、纠正、遗忘和导出；删除采用 tombstone，后台再清理。
9. **闭环可验证**：每条 active 记忆必须有 source、revision/event；每个 summary 必须能追溯到输入记录；删除/纠正必须能抑制后续复活。
10. **不静默注入过时信息**：`freshness_status` 与生命周期 `status` 分离；stale/unverified 默认不注入，summary 必须通过 input watermark 门禁。

### 3.4 版本范围（建议）

为避免 `09/10` 中的借鉴项被误认为 v1 必做，范围收敛如下：

| 能力 | v1 | v1.1 | 后续/不做 |
| --- | --- | --- | --- |
| L0/L1 会话内记忆 | 现有能力 | 增加 working digest | — |
| L2 project memory | 必做 | — | — |
| L3 user/global memory | 不默认开启 | 可选实现 | 不做系统级全局池 |
| SQLite + 关键词 | 必做 | FTS5 可选/降级 | — |
| embedding/语义检索 | 不做 | 评估 | 可选 |
| 工作记忆 journal tail | 不做 | 借鉴 Nuphus，2K 上限 | — |
| SessionEnd handoff / 续作包 | 不做 | 借鉴 ai-memory | — |
| L0/L1/L2 tiered brief | 不做 | 借鉴 ai-memory | — |
| access-weighted retention | 不做 | 借鉴 ai-memory | — |
| 多路 RRF / explain | 不做 | 借鉴 ai-memory | — |
| `as_of` / typed edges | 不做 | 评估 | 后续 |
| 按 kind retention | 必做 | — | — |
| memory_session_context | 必做只读工具 | — | — |
| zero-result 诊断 | 必做 | — | — |
| freshness / stale gate / summary watermark | 必做 | — | — |
| cross-session snapshot | 不做 | 可选 | 后续 |
| MCP memory provider | 不做 | — | 后续 |
| Tenet 类策略 | 不做 | — | 留给 policy 层 |

> `04` 是 schema/API 事实源；`29` 负责当前实施范围、顺序和门禁；`09` 负责层级/召回/预算；`10` 只是外部对照，不直接改变基线。任何从 `10` 采纳的能力，必须回写到 `03/04/29/06`。
>
> **v1.1 只保留扩展点，不进入 v1。** SessionEnd handoff、tiered brief、access-weighted retention、RRF/explain、cross-project profile 等能力，必须先补齐 `03/04` 的视图/存储契约、`29` 的版本边界和 `06/07` 的门禁，再另开迭代实现；不得在 v1 代码中隐式开启。
>
> **2026-11-26 当前工作区补充：** G4/G5、Core、Episode、Dreaming/Patch、Entity、Trust、RRF 等已有冻结/实验性代码与测试，但 v1 发布范围按 `29` 冻结；代码存在不代表 release gate 通过，详见 `25`。

### 3.5 术语

| 术语 | 含义 |
| --- | --- |
| L0 | 当前 turn working set |
| L1 | 当前会话短期记忆：observation、canonical transcript、compact、fact ledger |
| L2 | 当前 workspace 的跨会话长期记忆 |
| L3 | 可选的 user-level 跨项目记忆 |
| L4 | profile 静态资源 |
| working digest | 面向下一轮/下一会话的近期工作摘要；v1.1 |
| candidate/active | 自动抽取候选/已可注入记忆 |
| summary revision | 可回滚的摘要版本 |
| recall trace | 一次召回的候选、过滤、排序、预算和丢弃记录 |

## 4. 与现有模块的边界

| 现有模块 | 本方案如何处理 |
| --- | --- |
| `internal/memory` | 保持为运行期 observation memory，不承担跨会话长期记忆 |
| `internal/memorystore` | 作为兼容门面和迁移入口，底层升级到记忆存储接口 |
| `internal/artifact` / `factledger` | 不在本系统复制事实；通过 `fact_id` / `source_refs` 引用 |
| `internal/knowledge` | 不在本系统复制代码探索记忆；通过 `knowledge_ref` 引用 |
| `internal/compactruntime` / checkpoint | 复用 canonical transcript、compaction 边界和来源定位，不把 compact summary 当作长期记忆 |
| `internal/chat` | 作为会话 transcript 与状态来源，不改写其 canonical 语义 |
| `contextmgr` | 扩展现有 `project_memory` stage，新增 v2 摘要/记录注入 |
| `profile` memory | 保持 profile 级别的静态资源，不自动提升为项目记忆 |

## 5. 推荐阅读顺序

1. 本 README；
2. [02 初期差距分析](02-current-runtime-gap-analysis.md) 仅用于理解设计动机，现状见 [25](25-current-memory-status-20261126.md)。
3. `03-target-architecture.md`：确认目标边界和读写链路；
4. `04-data-model-and-api.md`：确认 schema、配置和契约；
5. `29-memory-implementation-plan.md`：确认当前唯一实施顺序、缺口登记和 Release Gate；
6. `25-current-memory-status-20261126.md`：确认当前代码/运行态状态；
7. `06-test-and-acceptance.md` 与 `07-risks-operations-migration.md`：验证方法和上线前检查；
8. `09-memory-horizons-recall-and-budget.md`：确认记忆层级、召回与 token 预算的实现口径；
9. `10-nuphus-deepseek-harness-memory-comparison.md`：确认其它 agent 的可借鉴机制与不适用边界；
10. `05/16/24`：仅在需要历史施工细节或 v1 范围背景时阅读，不作为当前计划。

## 6. 实施顺序摘要

**2026-11-29 的阶段摘要**。最新执行顺序与发布条件以 [29](29-memory-implementation-plan.md) 为准。

| 阶段 | 内容 | 退出条件 |
|---|---|---|
| P0 | 冻结基线、隔离 worktree、文档权威、evidence 骨架 | 基线可复现；无第二份当前计划 |
| P1 | 显式记忆闭环：add/search/inject/citation/correct/forget/rollback | 三端同 corpus；生命周期完整 |
| P2 | 自动记录闭环：receipt → extraction → candidate → consolidation → next session | 幂等/lease/重启/legacy 路由通过 |
| P2.5 | 主记忆功能闭环验收（fresh workspace） | **真实 provider** 双会话写入/召回、citation/usage、correct/forget/rollback、幂等/恢复、最小安全负例；不访问真实库或重启 60609 |
| P3 | 真实库运营、forced consolidation、read-path、五道 Gate | 五道 Release Gate `DONE-EVIDENCED` |

**历史 M0–M5 摘要（仅背景，不定义当前顺序）：**

| 阶段 | 内容 | 是否改变现有行为 |
| --- | --- | --- |
| M0 | 基线、开关、契约与测试 | 否 |
| M1 | SQLite 记忆存储、notes 迁移、读取/注入门面 | `off` 不变；`on` 可读 |
| M2 | 会话自动提取、脱敏、任务租约 | 默认 shadow |
| M3 | Consolidation、摘要、引用与 usage 反馈 | 需要显式启用 |
| M4 | 记忆工具、HTTP API、Web/TUI 管理 | 可独立开关 |
| M5 | shadow 评估、质量校准、逐项目上线 | 渐进式 |

## 7. 事实源与变更规则

- 本目录是 Agent Memory v2 的**方案事实源**。
- 数据模型与 API 以 `04-data-model-and-api.md` 为准。
- 实施顺序、缺口登记与发布门禁以 `29-memory-implementation-plan.md` 为准；测试方法以 `06-test-and-acceptance.md` 为准。
- 当前代码/验收状态以 `25-current-memory-status-20261126.md` 为准；`05/15/16/24` 只作为历史输入。
- 测试方法的阶段 DoD 以 `06-test-and-acceptance.md §8` 为准；当前执行顺序与发布门禁以 `29` 为准；未满足不得进入下一阶段。
- 任何会改变 schema、scope、工具权限、注入位置或删除语义的改动，必须先更新本目录文档并补充测试，再改代码。
- 尚未评审的变更先放在 `patches/` 下；评审通过后再回写 `03/04/29/06/13` 等基线文档。
- 不再新增平行“当前实施计划”；计划/顺序变化只改 `29`，状态/证据变化先改 `25` 或 evidence 文件，设计和测试方法分别回写 `03/04/06/09/13`。
- 本文档不替代现有 `docs/knowledge_Layer/`、`docs/compact/` 或 `docs/product/harness-settings.md` 的既有事实源边界。

## 8. 非目标（v1 明确不做）

- 向量数据库 / embedding 语义检索；
- 云端跨设备同步；
- 自动学习模型权重或微调；
- 将记忆自动转化为权限授权；
- 未经用户同意把项目记忆提升为全局记忆；
- 默认记录完整原始会话到记忆库；
- 让记忆内容直接执行 shell、MCP 或写操作。

## 9. 当前代码锚点

- `backend/internal/memorystore/store.go`
- `backend/internal/contextmgr/manager.go`
- `backend/internal/contextmgr/facts.go`
- `backend/internal/agent/agent.go`
- `backend/internal/chat/sqlite_storage.go`
- `backend/internal/artifact/store.go`
- `backend/internal/api/runtimeapi/harness_handlers.go`
- `frontend/src/components/workspace/settings/harness-settings-page/memory-section.tsx`
- `docs/compact/README.md`
- `docs/knowledge_Layer/README.md`
- `docs/product/harness-settings.md`
