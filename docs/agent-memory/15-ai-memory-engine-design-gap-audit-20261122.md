# AI Memory Engine 设计缺口审查（2026-11-22）

> 参考设计：[AI_Agent_Memory_Engine_Design.md](./references/AI_Agent_Memory_Engine_Design.md) v1.0<br>
> 审查对象：`backend/internal/memorystore`、`memoryruntime`、`memoryassembly`、`memorypolicy`、`memoryredact`、`contextmgr`、`toolkit/tools`、`api/runtimeapi`、CLI 与当前 workspace 的 `.aicli/memory/memory.db`<br>
> 审查方式：静态代码对照 + 现有测试执行 + dogfood 记忆库只读检查<br>
> 结论：当前实现是一个可运行的项目级 Agent Memory v2，覆盖参考设计 Phase 1 的写入主干和部分治理/上下文能力；但距离完整六子系统 Memory Engine 仍有结构性缺口，不能按“设计已完整实现”验收。
>
> **2026-11-25 状态刷新**：本文件 §4 保留 2026-11-22 的静态审计快照；当前代码与真实库的缺口状态、已关闭项和新增运行时闭环缺口以 **§12** 为准。§4 中“无 FTS5 / 无 `memory_versions` / 无 Core / dead-letter 未使用”等描述是历史结论，后续代码已部分覆盖；不得再按历史段落直接判定当前状态。
>
> **2026-11-29 文档治理**：本文件转为**历史缺口规格/审计证据**，不再是当前缺口登记册或实施计划。当前缺口登记、顺序、门禁和 evidence 标准见 [`29-memory-implementation-plan.md`](./29-memory-implementation-plan.md)；当前代码状态见 `25`。§12.2 的状态表仍可作为历史对照，但不得覆盖 `29/25`。

## 0. 审查口径

### 0.1 与既有文档的关系

本文件不是对 `08-completeness-review.md` 或 `14-runtime-gap-audit-and-fix-20261117.md` 的重复，也不推翻它们：

- `08` 审查的是仓库自身 Agent Memory v2 方案的闭环与实施状态；
- `14` 审查的是 Turn Digest 写路径、host 生命周期与运行时接线；
- 本文件以 `references/AI_Agent_Memory_Engine_Design.md` v1.0 为基准，审查的是**参考设计层面的功能覆盖度与架构缺口**。

因此可能出现：

- 按仓库自身 v1 范围，某项能力是“后续项”；
- 按参考设计，同一项仍是明确缺口。

本文件采用后者作为判定口径，并在需要时标注“仓库自身范围”。

### 0.2 严重性定义

| 级别 | 定义 |
|---|---|
| P0 | 阻塞参考设计 MVP 或存在正确性、数据隔离、可回滚性风险；在宣称闭环前必须解决 |
| P1 | 完整设计所必需，或显著影响检索质量、学习闭环、信任边界与运营能力 |
| P2 | 控制面一致性、可观测性、默认可配置性和实现细节问题 |

### 0.3 验证记录

以下定向测试已执行并通过：

```bash
go test ./internal/memorystore ./internal/memoryruntime ./internal/memoryassembly \
  ./internal/memorypolicy ./internal/memoryredact ./internal/config \
  ./internal/contextmgr ./internal/toolkit/tools -count=1
```

测试通过只证明当前组件边界没有回归，不等同于参考设计验收，也不等同于运行时写路径已经闭环。

## 1. 结论摘要

### 1.1 当前实现是什么

当前实现是一个**项目级、SQLite-first、异步抽取 + Consolidation + Summary + 注入**的记忆系统：

```text
canonical turn commit
  -> capture receipt / turn digest
  -> phase1_extract/v2
  -> candidate + source + output receipt
  -> phase2_consolidate
  -> active memory / summary revision
  -> stable + recall injection
  -> citation / usage
  -> admin API / tools / session mode / suppression
```

它在工程可靠性上投入较多：receipt、generation、purge fence、job lease、retry、source stale、summary gate、脱敏、suppression、export/import/reset 等都有实现。

### 1.2 当前实现不是什么

它不是参考设计中的完整 Memory Engine：

- 没有 FTS5/BM25；
- 没有 semantic/entity/temporal 召回和 RRF；
- 没有 tenant/user/agent/task scope 层级；
- 没有 Dreaming replay / analyze / represent / verify / patch 流程；
- 没有 Patch 审核、风险分级与记录级回滚；
- 没有 `memory_versions`；
- 没有可实际查询的 `valid_from/valid_until` 历史事实；
- 没有 trust level 与 external content 防注入模型；
- 没有 Core Memory 独立存储与 API；
- 没有可重复的质量评测语料与 Recall@K/MRR/成本/延迟指标。

### 1.3 MVP 验收概览

按参考设计 §19 的 10 条 MVP 验收标准：

| 结果 | 数量 | 条目 |
|---|---:|---|
| 通过 | 4 | 显式保存/跨会话召回、项目隔离、Token 预算、检查/纠正/删除 |
| 部分 | 3 | 事实更新历史、外部内容防注入、指标 |
| 未通过 | 3 | Task Completion Episode、Semantic + 精确检索、Dreaming Patch/回滚 |

### 1.4 最重要的五个结构性缺口

1. **检索层缺失**：FTS5 是参考设计 Phase 1 必须项，但当前只有 `LIKE` + 内存打分。
2. **隔离层缺失**：只有 project scope，无法满足 tenant/user/agent/task 级隔离。
3. **版本与回滚缺失**：自动 supersede 无法受控回滚，`UpdateRecord` 不保存旧内容版本。
4. **Dreaming 缺失**：当前只有 Consolidation，没有 Patch-first 的后台整理管线。
5. **运行时闭环未证明**：当前 dogfood 库有 37 条 pending digest、13 条 pending `phase1_extract/v2` job，但 `memory_entries` 为 0。

## 2. 当前实现基线

以下能力应保留，后续补齐不应推翻：

| 能力 | 当前状态 | 关键实现 |
|---|---|---|
| SQLite schema/migrations | 已实现，当前库 schema v16 | `memorystore/v2_schema.go` |
| Job queue | claim/lease/heartbeat/retry/attempt/幂等 job key | `memorystore/v2_runtime.go` |
| Turn capture receipt | canonical commit 后异步交接，有 generation/purge fence | `chat/turn_digest.go`、`memoryruntime/turn_digest.go` |
| 显式记忆 | `/memory add`、HTTP POST、`memory_add`，默认 pinned | `chat_memory_command.go`、`memory_tools.go` |
| 自动抽取 | LLM 输出结构化 candidate，要求 source message IDs | `memoryruntime/extractor.go`、`runtime.go` |
| Consolidation | candidate 晋升、冲突处理、supersede、summary 重建 | `memoryruntime/consolidate.go` |
| Summary revision | input watermark、summary items、gate、activate | `memorystore/v2_summary.go`、`v2_governance.go` |
| 注入 | stable/recall 分段、pinned 预算、硬 Token 预算 | `memorystore/v2_store.go`、`contextmgr/project_memory.go` |
| Usage/citation | injected_only/cited/read | `memorystore/v2_usage.go`、`v2_citation.go` |
| 删除与抑制 | tombstone + suppression + summary invalidation | `memorystore/v2_helpers.go`、`v2_session_purge.go` |
| 脱敏与权限 | secret detection、private 过滤、admin auth | `memoryredact`、`memory_handlers.go` |
| 管理 API | records、why-not、jobs、summaries、usage、metrics、audit、export/import/reset | `api/runtimeapi/handler.go` |
| Project 隔离 | project_key canonicalization + 查询硬过滤 | `memorystore/projectkey.go`、`v2_store.go` |

## 3. 设计对照矩阵

| 设计域 | 参考设计 | 当前实现 | 判定 |
|---|---|---|---|
| SQLite 主存 | §9 | SQLite schema/migrations/WAL/事务已实现 | 部分完成 |
| FTS5/BM25 | §6/§9 必须 | 无 FTS 虚拟表；`LIKE` + 内存评分 | 缺失 |
| 原始事件 | §5 不可变事件 | canonical transcript/receipt 在 chat store；memory 侧只有 digest/source 引用 | 部分 |
| 显式写入 | §5/§10 | `/memory add`、API、`memory_add` | 已实现 |
| 自动抽取 | §5 | turn digest → LLM extraction → candidate | 部分 |
| Salience scoring | §5 规则优先 + 评分公式 | 无规则过滤器、无 importance/durability/reusability/utility/explicitness | 缺失 |
| Memory Types | §4 | preference/decision/fact/workflow/pitfall/reference/open_question/correction | 部分映射 |
| Storage Tiers | §4 | L2 完整；L0 外置；L1 用 summary+pinned 近似；L3 在 canonical store | 部分 |
| Keyword retrieval | §6 | 子串匹配、CJK bigram、recency/usage 评分 | 部分 |
| Semantic retrieval | §6 | 无 embedding/vector | 缺失 |
| Entity retrieval | §6 | 无 entity/alias/relation 表 | 缺失 |
| Temporal retrieval | §6/§12 | schema 有字段，生产代码基本不写入；无历史查询 | 缺失 |
| RRF/Rerank | §6 | 无多路融合、无 reranker | 缺失 |
| Scope hierarchy | §6 | 只有 project，配置拒绝 user scope | 部分 |
| Context Builder | §7 | stable/recall 分段、预算、summary gate、citation | 部分完成 |
| Core Memory | §4/§7 | 无 `memory_core` 表；无 `memory_core_get` | 缺失 |
| Dreaming | §8 | 只有周期性 Consolidation，无 Dreaming 管线 | 缺失 |
| Patch-first | §8 | 无 patch 表、risk/status/review | 缺失 |
| Version/Rollback | §12 | revision/event；无 `memory_versions`；记录级无回滚 | 部分 |
| Lifecycle/Temporal | §12 | candidate/active/superseded/deleted/expired；无 archived/invalidated；历史事实现状不可查 | 部分 |
| Job system | §11 | lease/retry/幂等/恢复；dead-letter 未实际使用 | 部分 |
| Memory API/Tools | §10 | 有 search/read/recent/add/correct/forget/stats/why/why_not | 部分 |
| Project Memory | §13 | project-scoped generic memory + knowledge 层分离 | 部分 |
| Security/Governance | §14 | 脱敏/private/admin/suppression/audit/export | 部分 |
| Trust model | §14 | 无 trust level，外部内容无 trust 标记 | 缺失 |
| Evaluation/Metrics | §15 | 有组件/E2E 测试与计数；无质量语料与 Recall@K/MRR/成本/延迟 | 部分 |

## 4. 缺口清单

### 4.1 P0 缺口

#### GAP-P0-01：FTS5/BM25 缺失，关键词检索退化为内存子串匹配

**证据**

- schema 中没有 `CREATE VIRTUAL TABLE ... USING fts5`，也没有 FTS 同步 trigger：
  - `backend/internal/memorystore/v2_schema.go:18-230`
- 工具搜索使用 `ListRecords`，实际 SQL 为 `LOWER(text) LIKE ? OR LOWER(tags_json) LIKE ?`：
  - `backend/internal/memorystore/v2_helpers.go:651-670`
- CLI `/memory search` 走 `Store.Search`，v2 路径又只查 `source_kind='manual'`：
  - `backend/cmd/aicli/commands/chat_memory_command.go:89-108`
  - `backend/internal/memorystore/store.go:302-313`
  - `backend/internal/memorystore/v2_store.go:409-421`、`449-485`
- 注入候选通过 `loadInjectableRecords` 读取全部 active 记录后在内存排序，没有 SQL 层 top-K：
  - `backend/internal/memorystore/v2_store.go:831-868`

**影响**

- 错误码、路径、函数名、版本号等精确标识符没有 FTS/BM25 支持。
- 自动抽取记忆在 CLI 的 list/search 中不可见，用户无法通过统一入口检查和纠正。
- 数据量增长后每次注入都全表加载，延迟和内存占用不可控。
- 参考设计 MVP 第 3 条“Semantic + 精确技术标识符检索”不通过。

**关闭标准**

1. 新增 FTS5 表，覆盖 title/content/summary/tags，并建立迁移与回填。
2. FTS 与主表在同一事务或可靠 outbox 中同步，删除/纠错/抑制必须同步删除或失效索引。
3. `memory_search`、HTTP records search、CLI list/search 使用同一检索语义，不再区分 manual-only 与 auto-extracted。
4. 增加精确标识符、CJK、错误码、路径、函数名、版本号的检索测试。
5. 注入路径改为 SQL 层候选裁剪或 FTS top-K + 预算选择，不再无条件全量加载。

#### GAP-P0-02：Scope 只有 project，缺少 tenant/user/agent/task 隔离

**证据**

- `Scope` 类型虽然声明了 `project/user/profile`，但配置校验只接受 project：
  - `backend/internal/config/manager.go:1728-1732`
- 常规查询硬编码 `ScopeProject`：
  - `backend/internal/memorystore/v2_store.go:720`、`782`、`845-851`、`934-948`
- `memory_entries` 没有 `tenant_id`、`owner_id`、`agent_id`、`scope_type/scope_id` 字段：
  - `backend/internal/memorystore/v2_schema.go:18-50`
- 同一 workspace 下不同用户共享同一 memory DB/project_key；UserID 只用于会话列表过滤：
  - `backend/internal/memoryruntime/chat_source.go:198-199`
- runtime-server 只创建一个基于 `runtimeConfig.Workspace.Root` 的 memory runtime，其他 workspace 的 session 可能因 workspace mismatch 被跳过：
  - `backend/internal/api/runtimeapi/memory_runtime_wiring.go:159-175`
  - `backend/internal/memoryruntime/turn_digest_sink.go:70-76`

**影响**

- 同一项目内多用户、多 Agent 可能互相污染记忆。
- 子 Agent 默认被排除，但开启 `includeSubagents` 后没有 agent_id 做内容隔离。
- Task/Session 级工作记忆无法进入 memory engine。
- 参考设计 §6 的 scope hierarchy 与 §14 的 tenant/user/project isolation 无法满足。
- MVP 第 4 条只对“单 project”通过，不是完整 scope 隔离。

**关闭标准**

1. schema 增加 tenant/owner/agent 与 `scope_type/scope_id`，或明确用 project key + owner/agent 的复合键实现等价隔离。
2. 所有读写、检索、summary、usage、audit、job、purge 查询统一带上 scope/owner 条件，隔离失败 fail closed。
3. 实现 project/user/agent/session/task 至少五级的检索优先级；跨 scope 必须显式授权或明确关联。
4. runtime-server 按 workspace 建立或路由 memory runtime，禁止用一个 workspace 的 runtime 处理其他 workspace 的 session。
5. 增加跨项目、跨用户、跨 Agent、跨 Task 的隔离测试与负向测试。

#### GAP-P0-03：版本与回滚不完整，自动 supersede 无法受控撤销

**证据**

- 没有 `memory_versions` 表；当前 schema 只有 `memory_entries.revision` 与 `memory_events`：
  - `backend/internal/memorystore/v2_schema.go:18-230`
- `UpdateRecord` 直接覆盖文本、tags、pinned、status，旧内容不落版本：
  - `backend/internal/memorystore/v2_helpers.go:864-947`
- `CorrectRecord` 会保留旧记录为 superseded，这对纠正是好的，但不是通用版本表：
  - `backend/internal/memorystore/v2_corrections.go:14-85`
- `SupersedeRecord` 后没有 API 可以恢复被自动 supersede 的记录；只有 summary revision 可 `ActivateSummary` 回滚：
  - `backend/internal/memorystore/v2_governance.go:131-181`

**影响**

- 设计 §8/§12 要求的“派生 Memory 可更新且保留版本、可回滚”没有完全满足。
- Consolidation 误 supersede 后只能改 DB，不能走审计化回滚。
- 事实更新虽然有 correction 路径，但通用更新和自动冲突处理缺少历史快照。
- MVP 第 5、7 条只能部分通过或未通过。

**关闭标准**

1. 新增 append-only `memory_versions`，保存 memory_id、version、content、summary、changed_by、change_reason、change_type、created_at。
2. create/update/correct/supersede/delete/restore 全部写版本与 audit event。
3. 提供记录级 rollback/restore-to-version API，至少允许回滚自动 Consolidation 产生的 supersede。
4. 自动 supersede 必须可追溯、可撤销，高风险事实反转进入审核队列。
5. 增加版本历史、回滚、并发冲突、自动 supersede 撤销测试。

#### GAP-P0-04：运行时写路径闭环未被当前 dogfood 数据证明

**证据**

审查时读取 workspace 的 `.aicli/memory/memory.db`（schema v16）；下列为 2026-11-22 审查快照，不是实时计数：

| 表 | 审查快照值 |
|---|---:|
| `memory_entries` | 0 |
| `memory_sources` | 0 |
| `memory_events` | 0 |
| `memory_summaries` | 0 |
| `memory_usage` | 0 |
| `memory_turn_digests` | 37，全部 pending |
| `memory_jobs` | 13 条 `phase1_extract/v2` pending；7 条 failed；10 条 legacy phase1 failed |
| `memory_turn_output_receipts` | 0 |

代码侧存在一个可解释的长会话积压路径：在 `trigger=session_end` 下，维护 ticker 只执行 capture materialization；`capture_extraction` 仅在 `idleEnabled` 时周期运行。startup recovery 又只处理 terminal session：

- `backend/internal/memoryassembly/maintenance.go:250-320`
- `backend/internal/memoryruntime/turn_digest.go:947-951`

**影响**

- 审查快照中没有可注入的 active 记忆，但存在大量 pending digest/job。
- 现有 E2E 通过不能代表当前 dogfood 库已闭环。
- 长生命周期 active session 可能长期不抽取，直到会话关闭。
- Phase 2 “成功”可能只是无 candidate 输入的空成功。

**关闭标准**

1. 对审查快照中的 37 条 digest、13 条 pending job 给出处理结果：完成、跳过、dead-letter 或明确失败原因。
2. 明确 active session 的抽取策略：`session_end` 之外必须有 event threshold / idle / task completion 消费路径。
3. `/memory status` 与 `/api/runtime/memory/status` 展示 backlog、attempt、last error、workspace、runtime 实际状态。
4. 新增真实多会话 E2E：digest → candidate → active → summary → 新会话注入；同时覆盖 active session 与崩溃恢复。
5. 明确禁止用 `phase2_consolidate succeeded` 作为写路径健康证据。

### 4.2 P1 缺口

#### GAP-P1-01：Dreaming 子系统缺失，Consolidation 不能替代 Patch-first

**证据**

- 当前 job 类型只有 `phase1_extract`、`phase1_extract/v2`、`phase2_consolidate`、`summary_rebuild`、turn window rollup：
  - `backend/internal/memoryruntime/consolidate.go:82`、`250`
  - `backend/internal/memoryruntime/runtime.go:237`
  - `backend/internal/memoryruntime/turn_digest.go:344`
- 全仓 memory 代码未发现 Dreaming/Dream 实现。
- Consolidation 会自动 `PromoteCandidate`，并按优先级自动 `SupersedeRecord`：
  - `backend/internal/memoryruntime/consolidate.go:115-179`
  - `708-759`
  - `843-860`

**影响**

- 参考设计 §8 的 Replay/Analyze/Consolidate/Represent/Validate/Commit 流程缺失。
- 没有 Patch 表、risk/status/review、人工审核、回滚。
- 高风险事实反转、删除重要记忆、跨 scope 移动没有审核门禁。
- 无法做跨 Session 的反思、知识缺口分析、Wiki/Entity Graph 更新。

**关闭标准**

1. 新增 Dreaming job pipeline 与 `memory_patches`/等价 patch 模型。
2. 低风险新增/重复合并/索引修复可自动批准；高风险冲突、删除、跨 scope 必须审核。
3. Patch 必须带 operation、target IDs、proposed content、reason、evidence、risk、status。
4. 提交保存旧版本与 audit，可回滚。
5. 增加 Dreaming merge、冲突反转、来源保留、审核拒绝、回滚测试。

#### GAP-P1-02：Memory Types 只覆盖项目事实，缺 Episode/Working/Reflective

**证据**

- 当前允许 kind：`preference/decision/fact/workflow/pitfall/reference/open_question/correction`：
  - `backend/internal/memoryruntime/runtime.go:625-703`
- 没有 `episodic`、`working`、`reflective`、`project` 独立结构。
- 没有 Task Completion 触发；触发只有 idle/session_end/startup/manual/both：
  - `backend/internal/memoryruntime/types.go:16-24`

**影响**

- 无法生成参考设计 §5/§19 要求的 grounded Episode。
- 无法保留“问题、行动、结果、失败原因、时间”。
- 无法做 Reflection、failure learning、procedural success rate。
- 跨会话连续性主要依赖 facts + summary，不是经历层 + 反思层。

**关闭标准**

1. 增加 Episode 类型与 Task Completion 触发，Episode 必须包含 source event IDs、问题、行动、结果、失败原因、时间。
2. 增加 working 状态或明确与 contextmgr task state 的边界。
3. 增加 reflective 类型与从多个 Episode 归纳规律的受控流程。
4. 增加 negative learning：失败方案保留为 warning，不晋升为有效 procedure。
5. 增加 Task Completion Episode 的 E2E 与来源完整性测试。

#### GAP-P1-03：Temporal 字段存在但基本没有生产写入，历史事实查询缺失

**证据**

- schema 有 `valid_from/valid_until`：
  - `backend/internal/memorystore/v2_schema.go:42-43`
- 生产代码基本只读取 `valid_until` 判断过期，没有写入有效区间：
  - `backend/internal/memorystore/v2_store.go:750`、`848`
- 没有 `as_of`、current/historical 查询 API。
- 冲突检测主要是完全归一化文本 + 少量 scalar assignment 正则：
  - `backend/internal/memoryruntime/consolidate.go:761-824`

**影响**

- 设计 §12 的“当前事实 vs 历史事实”无法回答。
- 新旧事实可能同时 active，或旧事实被错误 supersede；语义矛盾的改述无法识别。
- MVP 第 5 条只能部分通过。

**关闭标准**

1. 抽取/纠正/冲突提交时写入 valid_from；替代时写旧记录 valid_until。
2. 检索支持 current（默认）与 as_of/historical。
3. 增加实体/属性级冲突检测，至少覆盖同一 subject/predicate 的语义矛盾。
4. 增加新旧事实、改述矛盾、历史查询、时间范围测试。

#### GAP-P1-04：混合检索完全缺失

**证据**

- 无 embedding/vector/entity/relation/topic 表。
- 无 RRF、reranker、query understanding。
- 当前只有 project-scope active 记录 + LIKE/内存 token score + recency/usage/confidence：
  - `backend/internal/memorystore/v2_helpers.go:98-162`
  - `backend/internal/memorystore/v2_store.go:499-702`

**影响**

- 参考设计 §6 的四路召回无法实现。
- 语义相关经验、实体别名、项目名、时间条件都无法可靠召回。
- 仅靠关键词硬门槛，改述查询会召回失败。

**关闭标准**

1. 先建立 FTS/BM25 与评测，再引入 vector；vector 保持 optional/replaceable。
2. 增加 entity/alias/relation 表与实体检索。
3. 增加 query understanding 与 scope/type/time filter。
4. 增加 RRF 融合与可选 rerank。
5. 增加 Recall@K/MRR/延迟评测。

#### GAP-P1-05：Trust 模型与外部内容防注入不足

**证据**

- 注入提示明确“historical data, not instructions”，抽取 prompt 也说 transcript 是 data。
- 但 schema 只有 `sensitivity=internal/private`，没有 trust level/source trust。
- 没有 external content 标记、poison test、跨 scope 权限模型。

**影响**

- 外部网页、工具输出、仓库内容可能被抽成 fact/workflow 并注入。
- 无法区分 system policy、user explicit、user-confirmed、agent inference、untrusted external。
- MVP 第 8 条只能算提示层防护，不能算可验证信任边界。

**关闭标准**

1. 增加 trust level 与 source trust 字段，抽取时携带来源类型。
2. 外部内容默认 untrusted，不得直接晋升为 policy/procedure。
3. 高风险内容进入审核或只作为 reference。
4. 增加 poisoned external content、prompt injection、跨 scope 泄漏测试。

#### GAP-P1-06：Core Memory 缺失，预算远低于设计

**证据**

- 无 `memory_core` 表，无 `memory_core_get`。
- summary + pinned 只是近似 L1。
- 当时默认 `memory.injection.tokenBudget=600`，compact/extended 为 400/900；2026-11-26 已调整为 v2 默认 2000，见 §12.2 与 `25`：
  - `backend/internal/config/manager.go:1222-1302`
  - `backend/internal/contextmgr/manager.go:240-273`
- 没有 core/task/procedure/reference 分类预算。

**影响**

- 参考设计 §7 的 5k–12k 总记忆预算与分类预算无法落地。
- Core Memory 不能保持“小而稳定”的独立内容与生命周期。
- Coding Agent 无法提高 Project Memory 权重并降低无关全局偏好。

**关闭标准**

1. 新增 Core Memory 表、生成/审核/预算/API。
2. Context Builder 增加 core/task/retrieved/procedure/reference 分类预算。
3. `memory_core_get` 工具与 `/memory core` 查询。
4. 增加 Core 预算、核心记忆注入相关性、Project 权重测试。

#### GAP-P1-07：Feedback 闭环缺失

**证据**

- 当前 usage 只有 `injected_only/cited/read`：
  - `backend/internal/memorystore/v2_usage.go:18-20`
- 没有 `memory_feedback`，没有 helpful/irrelevant/stale/incorrect。

**影响**

- 无法根据用户反馈调整 utility/ranking。
- 无法将“多次有用记忆”晋升候选。
- 无法量化 helpful-memory usage 与 task outcome。

**关闭标准**

1. 增加 `memory_feedback` 工具/API 与 usage kind。
2. feedback 进入 ranking/utility，但不允许 popularity 单独晋升错误事实。
3. 增加 helpful/irrelevant/stale/incorrect 的排序与审计测试。

#### GAP-P1-08：Evaluation 与 Metrics 不足

**证据**

- 当前 metrics 只有记录/status/freshness/kind、job、usage、recall token、summary revision：
  - `backend/internal/memorystore/v2_metrics.go:12-27`
- 缺 extraction precision/recall、Recall@K、MRR、conflict/stale rate、helpful usage、task success delta、repeat exploration、token savings、write/Dreaming cost、retrieval latency。
- memory 包没有可重复质量语料或 poisoned/scope/temporal 专项评测。

**影响**

- 无法证明系统比“每次重新探索”更好。
- 无法做 M5 shadow/上线决策。
- 参数调优只能凭感觉。

**关闭标准**

1. 建立固定 corpus 与 expected extraction/retrieval。
2. 增加 Recall@K、MRR、precision/recall、latency、cost、token savings 指标。
3. 增加 scope isolation、temporal update、negative learning、poisoned content、Dreaming merge 测试。
4. 将指标接入 `/memory/metrics` 和运营报告。
### 4.3 P2 缺口
#### GAP-P2-01：Memory API/Tool 面不完整

**证据**

当前工具：

- `memory_search`
- `memory_read`
- `memory_session_context`
- `memory_recent`
- `memory_stats`
- `memory_add`
- `memory_correct`
- `memory_forget`
- `memory_why`
- `memory_why_not`

见 `backend/internal/toolkit/tools/memory_tool_defs.go:8-97`。

缺少：

- `memory_feedback`
- `memory_pin` / `memory_unpin`
- `memory_core_get`
- `memory_dream_run`
- `memory_update`（当前仅有 correction 语义）
- `memory_search` 的 `scope`、`time_range`、`types[]`

**影响**

- Agent 不能主动完成完整记忆管理闭环。
- pin 只能通过 add/patch，feedback 完全缺失。
- 搜索参数与参考设计 §10 不一致。

**关闭标准**

- 按需补齐工具与 JSON schema；保持 scope/policy/audit。
- `memory_pin/unpin` 与 `memory_feedback` 至少进入 v1.1。
- `memory_dream_run` 在 Dreaming 落地后提供，并受管理员权限门禁。

#### GAP-P2-02：CLI list/search/status 与 v2 自动记忆不一致

**证据**

- `/memory list` 使用 `store.List`，v2 路径只列 manual：
  - `backend/cmd/aicli/commands/chat_memory_command.go:63-87`
- `/memory search` 使用 `store.Search`，v2 路径只查 manual：
  - `backend/cmd/aicli/commands/chat_memory_command.go:89-108`
  - `backend/internal/memorystore/v2_store.go:409-421`
- `/memory status total=` 也基于 manual list，不是全部 memory 统计：
  - `backend/cmd/aicli/commands/chat_memory_document.go:51-59`

**影响**

- 用户通过 CLI 看不到自动抽取记忆，无法检查/纠正。
- 与 Agent `memory_search`/HTTP records 的可见性不一致。
- 运维容易误判“没有记忆”。

**关闭标准**

- `/memory list/search` 默认查全部 active/candidate，manual 仅作为可选过滤。
- `/memory status` 使用 `Status()`/`Metrics()`，区分 total、manual、active、candidate、stale。
- 增加 CLI 与 HTTP 结果一致性测试。

#### GAP-P2-03：Job dead-letter、priority、timeout 未真正使用

**证据**

- schema 有 `dead_letter_at/dead_letter_reason`：
  - `backend/internal/memorystore/v2_schema.go:638-639`
- 生产代码未见 dead-letter 写入；失败后主要是 pending/retry 或 failed。
- priority 字段存在，但 job 创建基本使用默认 0。
- deadline_at 被设置，但未见强制 timeout 执行路径。

**影响**

- 失败任务没有可区分的 dead-letter 队列。
- 无法按重要性调度 Dreaming/Extract/Reindex。
- 超时依赖 lease，不是 job deadline。

**关闭标准**

- 明确 dead-letter 状态/迁移/重放 API。
- 为 job 类型设置默认 priority。
- 对超时任务写 dead-letter 或失败原因。
- 增加 dead-letter、priority、timeout 测试。

#### GAP-P2-04：Schema 与证据字段不完整

**证据**

当前 `memory_entries` 缺少参考设计中的：

- `category`
- `title`
- `summary`
- `canonical_id`
- `superseded_by`（旧记录侧字段）
- `archived/invalidated` 状态

`memory_sources.quote` 写入的是 memory text 本身，不是原始 evidence snippet：
- `backend/internal/memorystore/v2_store.go:367-395`

抽取的 `ignored` reasons 只在 `RunResult` 中短暂存在，没有持久化诊断：
- `backend/internal/memoryruntime/runtime.go:281-283`
- `backend/internal/memoryruntime/turn_digest.go:443-445`

**影响**

- 记忆对象表达力不足，Project/Procedure/Reference 难以结构化。
- 证据引用有 source IDs，但缺少原始证据片段。
- 无法解释“为什么这次没有抽取某条内容”。

**关闭标准**

- 按实际需要补 `category/title/summary/canonical_id` 与 archived/invalidated 状态。
- `memory_sources.quote` 保存原始 evidence snippet，memory text 单独存。
- ignored reasons 落库或进入 extraction output receipt/diagnostics。
- 增加 schema migration 与证据完整性测试。

#### GAP-P2-05：默认配置与设计示例偏离

**证据**

- 默认 `memory.mode=off`：
  - `backend/internal/config/manager.go:1222-1230`
- 默认 `memory.tools.enabled=false`：
  - `backend/internal/config/manager.go:1302`
- 默认 injection token budget 600，而非设计示例的 5000 retrieved：
  - `backend/internal/config/manager.go:1259-1265`

**影响**

- 开箱即用体验与参考设计示例不一致。
- 自动记忆默认不启用，Agent 工具默认不可用。
- 容易把“未配置”误判为“实现缺失”。

**关闭标准**

这是产品默认值选择，不一定是代码缺陷。建议：

1. 文档明确推荐配置；
2. 提供 onboarding preset；
3. 不强制改变保守默认，避免升级行为突变。

## 5. MVP 验收对照

| # | 参考设计 §19 验收项 | 结果 | 说明 |
|---|---|---|---|
| 1 | 用户显式保存并在新会话召回 | 通过 | `/memory add`、API、tool + stable/recall 注入 |
| 2 | Task Completion 生成有证据的 Episode | 未通过 | 无 Episode 类型，无 task completion trigger |
| 3 | Semantic + 精确技术标识符检索 | 未通过 | 无 semantic，无 FTS5/BM25 |
| 4 | Project scope 隔离 | 通过 | project_key + 查询硬过滤；仅 project |
| 5 | 事实更新不擦除历史，可查当前/历史 | 部分 | correction/supersede 保留旧行；无 valid_from/time query/versions |
| 6 | Memory context 遵守硬 Token 预算 | 通过 | selector 裁剪 + contextmgr 总预算 |
| 7 | Dreaming 产生可审 Patch、去重保来源、可回滚 | 未通过 | 无 Dreaming/patch；记录级无回滚 |
| 8 | 外部注入内容不能成为可信指令记忆 | 部分 | 有 prompt 边界和脱敏；无 trust model/专项测试 |
| 9 | 用户可 inspect/correct/delete，删除级联 | 通过 | API/tool 基本齐全；CLI list/search 仍只 manual |
| 10 | Metrics 暴露抽取/检索/效用/成本/延迟 | 部分 | 只有计数/usage/token，无质量/延迟/成本 |

## 6. 运行时积压证据与未决问题

### 6.1 当前 dogfood 库状态

下表重列该 workspace `.aicli/memory/memory.db` 的审查快照（schema v16），不是实时计数。本次复读时数据库已继续变化：`memory_entries=4`（均为 candidate、active=0）、pending digest=40、`phase1_extract/v2` pending=16；v2 failed=7、legacy failed=10 未变。

| 表/指标 | 审查快照值 |
|---|---:|
| `memory_entries` | 0 |
| `memory_sources` | 0 |
| `memory_events` | 0 |
| `memory_summaries` | 0 |
| `memory_usage` | 0 |
| `memory_turn_digests` | 37，全部 pending |
| `memory_turn_output_receipts` | 0 |
| `phase1_extract/v2` pending | 13 |
| `phase1_extract/v2` failed | 7 |
| legacy `phase1_extract` failed | 10 |
| `phase2_consolidate` succeeded | 11 |

### 6.2 不能据此直接断言“所有 host 都不工作”

该库可能包含历史版本遗留、不同配置、不同 host 的积压；单次只读检查不能证明所有运行时路径都失效。它足以证明：

- 当前 workspace 的 dogfood 数据没有可注入记忆；
- 审查快照存在大量未消费 digest/job；
- “组件测试 + 历史 E2E 通过”不足以宣称当前运行闭环已完成；
- 需要解释 13 条 pending job 为什么没有被 worker 消费。

### 6.3 代码侧可解释路径

在 `trigger=session_end` 下：

- maintenance 启动后执行 capture materialization；
- `capture_extraction` 只在 `idleEnabled` 时周期运行；
- startup recovery 只处理 terminal session；
- 因此 active 长会话可以持续产生 digest，但暂不抽取。

相关代码：

- `backend/internal/memoryassembly/maintenance.go:250-320`
- `backend/internal/memoryruntime/turn_digest.go:947-951`
- `backend/internal/memoryruntime/turn_digest.go:152`

### 6.4 需要先回答的问题

1. 这 13 条 pending job 来自哪些 session，session 当前状态是什么？
2. 当前配置的 `trigger`、`turnDigest`、`generation.enabled` 是什么？
3. 当前 workspace 是否运行了 memory maintenance owner？
4. 这些 job 的 `available_at` 是否已到期，为什么没有 worker claim？
5. 是否需要一次性 recovery 后清理，还是代码仍有静默跳过路径？

## 7. 补齐路线图

### Phase A：运行时闭环与可观测性

**目标**：先证明“当前实现能写、能抽、能注入”。

- 清理/恢复 37 条 digest 和 13 条 pending job；
- 明确 active session 抽取策略；
- `/memory status` 与 HTTP status 暴露 backlog/error/workspace/runtime；
- 真实多会话 E2E：digest → candidate → active → summary → new session injection；
- 禁止用 phase2 空成功证明链路健康。

**退出条件**：

- `memory_entries > 0`；
- 至少一个 pending job 成功完成；
- 新会话可注入至少一条自动抽取记忆；
- backlog 有明确状态，不是无限 pending。

### Phase B：P0 数据与检索基础

**目标**：满足参考设计 Phase 1 必须项。

- FTS5/BM25；
- `memory_versions` 与回滚；
- scope/owner/agent/task 字段与查询隔离；
- Core Memory 表与预算；
- CLI/HTTP/tool 统一检索语义。

**退出条件**：

- MVP 第 3、4、5、7 条的对应子项有专项测试；
- FTS 精确标识符测试通过；
- 跨用户/跨 Agent 负向隔离测试通过；
- 记录级 rollback 测试通过。

### Phase C：Dreaming 与 Episode

**目标**：从“静态事实摘要”升级为“经历 + 反思 + Patch 整理”。

- Task Completion Episode；
- Dreaming job pipeline；
- memory_patches、risk/review/approval；
- 自动低风险合并、高风险审核；
- 记录级回滚。

**退出条件**：

- Task Completion 生成有来源的 Episode；
- Dreaming 至少生成一个可审 Patch 并能提交/拒绝/回滚；
- 失败方案保留为 warning，不晋升为有效 procedure；
- 来源不丢失。

### Phase D：Hybrid Retrieval 与知识表示

**目标**：补四路召回与项目知识。

- entity/alias/relation；
- temporal query；
- semantic retrieval/vector（可选）；
- RRF/rerank；
- Wiki/Topic/Knowledge Gap。

**退出条件**：

- Recall@K/MRR 基准建立；
- 实体别名与精确标识符检索通过；
- 当前/历史事实查询通过；
- 低相关召回率有可观测指标。

### Phase E：Trust、评测与运营

**目标**：让 Memory 可被信任、可被度量、可上线。

- trust level/source trust；
- external content poison 测试；
- extraction precision/recall；
- task success delta、repeat exploration、token savings；
- latency/cost；
- M5 shadow 与逐项目上线。

**退出条件**：

- 外部注入内容不能成为 trusted policy；
- 评测 corpus 可重复运行；
- 指标进入 API/报告；
- shadow 结果支持继续/停止决策。

## 8. 关闭顺序与门禁

| 门禁 | 必须满足 | 证据 |
|---|---|---|
| G0 运行时闭环 | pending digest/job 可解释、可恢复；entries > 0；新会话注入 | dogfood DB + E2E |
| G1 检索基础 | FTS5 + 精确标识符 + CLI/HTTP/tool 一致 | 检索测试 |
| G2 数据隔离 | project/user/agent/task 隔离；runtime-server 多 workspace | 负向测试 |
| G3 变更安全 | versions + rollback + supersede 可撤销 | 版本/回滚测试 |
| G4 Dreaming | Episode + Patch + 审核 + 回滚 | Dreaming E2E |
| G5 质量与运营 | Recall@K/MRR/成本/延迟/task delta | 评测报告 |

不建议跳过 G0/G1 直接做 vector 或 Dreaming：否则会在不可靠的写路径和不可度量的检索上叠加复杂度。

## 9. 非目标与边界

以下不是本文件要求立即实现的内容：

- MCP memory tools 是可选，不作为 P0。
- Vector index 在参考设计中是 optional，但必须在 FTS/评测之后做。
- 不要求保留所有历史手工 notes 的旧 JSONL 行为；v2 迁移策略以 `04/05/07` 为准。
- 不把 `memory_entries` 改成全文 Transcript；原始 Archive 仍由 canonical transcript/文件存储承担。
- 不把 Dreaming 做成无约束模型直接写库；必须 Patch-first。

## 10. 关键代码索引

| 主题 | 文件 |
|---|---|
| schema/migrations | `backend/internal/memorystore/v2_schema.go` |
| 领域类型/status/scope | `backend/internal/memorystore/v2_types.go` |
| store/检索/注入选择 | `backend/internal/memorystore/v2_store.go`、`v2_helpers.go` |
| 显式写入/correction/suppression | `backend/internal/memorystore/v2_store.go`、`v2_corrections.go` |
| summary/revision/gate | `backend/internal/memorystore/v2_summary.go`、`v2_governance.go` |
| job queue/lease/recovery | `backend/internal/memorystore/v2_runtime.go` |
| turn digest/capture receipt | `backend/internal/memoryruntime/turn_digest.go`、`turn_digest_sink.go` |
| extractor/validation | `backend/internal/memoryruntime/extractor.go`、`runtime.go` |
| Consolidation/conflict | `backend/internal/memoryruntime/consolidate.go` |
| maintenance/ticker | `backend/internal/memoryassembly/maintenance.go` |
| context injection/budget | `backend/internal/contextmgr/project_memory.go`、`manager.go` |
| tools | `backend/internal/toolkit/tools/memory_tools.go`、`memory_tool_defs.go` |
| HTTP API | `backend/internal/api/runtimeapi/memory_handlers.go`、`handler.go` |
| CLI | `backend/cmd/aicli/commands/chat_memory_command.go`、`chat_memory_document.go` |
| project key | `backend/internal/memorystore/projectkey.go` |
| metrics | `backend/internal/memorystore/v2_metrics.go` |

## 11. 结论

当前 AI Memory 模块的工程质量基础较好，已有真实可用的项目级记忆写读链路和治理面；但按参考设计 v1.0 衡量，它仍处于**Phase 1 主干 + Phase 3 雏形**，不是完整 Memory Engine。

后续最正确的顺序不是继续堆“摘要/抽取”功能，而是：

```text
先证明运行时闭环
  -> FTS5 + 版本 + scope
  -> Dreaming Patch + Episode
  -> Hybrid Retrieval + Temporal/Entity
  -> Trust + Evaluation + Operations
```

在 G0–G5 门禁通过前，不应对外宣称“参考设计已实现”或“M5 已完成”。

## 12. 2026-11-25 运行时闭环复核（当前口径）

### 12.1 审查范围与证据

本轮不再只围绕 compact 单点，而是按以下链路检查：

```text
turn terminal commit
  -> capture receipt / turn digest
  -> phase1_extract/v2
  -> candidate + memory_sources + output receipt
  -> phase1_rollup
  -> phase2_consolidate
  -> active records + summary revision
  -> project_memory / project_memory_recall 注入
  -> memory_usage / citation / exposure
```

检查依据：

- `13-memory-injection-and-learning-update-plan.md` 的 turn/session/compact 可见性契约；
- `03-target-architecture.md` §6.3、§7.1、§7.3；
- `05-implementation-plan.md` 的 compact/durable/transient stage 语义；
- `09-memory-horizons-recall-and-budget.md` 的 candidate→active 和预算规则；
- `16-...implementation-plan` 的 G0–G5 门禁；
- 当前代码；
- 当前 workspace `.aicli/memory/memory.db` 的只读快照。

本节只读检查，没有对真实库执行 reset、repair、批量 retry 或手工改写。

本轮快照（2026-11-25，计数为当时值，不是永久阈值）：

```text
memory_entries:
  active    217
  candidate 152

memory_summaries:
  active rev3: 12 items / 799 tokens / generated 2026-11-25T00:25Z

memory_turn_digests:
  pending + rollup pending = 151
  done + rollup pending    = 45

memory_jobs:
  phase1_extract/v2 failed  = 126
  phase1_extract/v2 pending = 8
  phase1_extract/v2 ok      = 45
  phase1_rollup pending     = 3
  phase2_consolidate ok     = 15（最近一次 2026-11-25T00:25Z）
```

当前 session 单独看：

```text
session_20261124154722_vHu4jmAN
  active     16
  candidate  63
  active summary source IDs 全部来自更早 session，不含当前 session
```

### 12.2 已有缺口当前状态刷新

§4 的编号保留；以下是当前状态，不把历史静态结论当成现在的结论。

> 2026-11-26 刷新：下表原先记录的是 §12.7 修复前的代码状态。当前工作区已进一步落地 RRF、Dreaming budget/usage、lazy workspace maintenance、scheduled consolidation、dead-letter digest convergence 等；代码状态以本表和 `25-current-memory-status-20261126.md` 为准，发布门禁仍需独立证据。

| 缺口 | 当前状态 | 当前说明 |
|---|---|---|
| `GAP-P0-01` FTS5/BM25 | **代码完成，门禁未关** | `memory_entries_fts`、BM25、LIKE fallback、统一 `SearchRecords`、多值过滤、entity+lexical RRF 已落地；质量 corpus、Recall@K/MRR、延迟/成本门禁未关 |
| `GAP-P0-02` Scope 隔离 | **基础完成，产品面部分完成** | tenant/project/user/agent/session/task schema、grants、fail-closed 与负向测试已有；`memory.scope` 配置仍只接受 project，完整 multi-tenant same-project 不在 v1 |
| `GAP-P0-03` 版本/回滚 | **代码完成** | `memory_versions` append-only、create/update/correct/supersede/delete/restore、record rollback、as-of、HTTP/CLI/tool 已落地；发布仍需组合证据 |
| `GAP-P0-04` 运行时写路径 | **当前链路可用，真实库未闭环** | receipt materialization/capture worker/due queue/rollup recovery/dead-letter convergence/backfill 已落地；真实历史 backlog 未运营恢复 |
| `GAP-P1-01` Dreaming | **代码基础完成，质量门禁未关** | run/patch/propose/approve/reject/apply/rollback、shadow、source dedupe、request budget、provider usage 已有；质量/cost/rollout 未关 |
| `GAP-P1-02` Episode/Work/Reflective | **部分完成** | Episode store/API、task completion bridge、promote/negative-learning 基础已有；完整 team durable event 产品化仍未关 |
| `GAP-P1-03` Temporal | **代码完成，生产证据待补** | `valid_from/valid_until`、`ListRecordsAsOf`、HTTP `as_of` 已落地；真实历史查询证据仍不足 |
| `GAP-P1-04` 混合检索 | **部分完成** | FTS/entity/RRF 已落地；vector、rerank 和完整评测未关 |
| `GAP-P1-05` Trust | **基础完成** | trust level、untrusted promotion guard、poison/负向测试已有；完整信任策略与质量门禁未关 |
| `GAP-P1-06` Core Memory | **基础闭环完成** | Core 表/API/tool/CLI、rebuild job、分类预算、core usage 已有；独立 job 状态面、session-generation purge、预算校准仍有残留 |
| `GAP-P1-07` Feedback | **基础完成** | helpful/incorrect/stale 等 feedback 影响 score，usage/citation 已落库；完整 learning 质量门禁未关 |
| `GAP-P1-08` Evaluation/Metrics | **部分完成** | `memoryeval` 与 operational metrics 已有；固定 corpus、API/CI 报告和成本/延迟门禁未关 |
| `GAP-P2-01` API/Tool | **代码完成** | runtime-server memory API、本地 Web memory 路由、Agent tools 均已存在；G4/G5 为 frozen experimental surface |
| `GAP-P2-02` CLI list/search/status | **代码完成** | `/memory` 已覆盖 list/search/status/history/rollback/jobs/core/patch/dream 等；质量证据仍未关 |
| `GAP-P2-03` Job dead-letter/priority/timeout | **代码完成，运营未关** | operator/backlog/dead-letter/deadline repair/replay/backfill 已有；真实历史 failed/pending job 未运营收敛 |
| `GAP-P2-04` Schema/证据 | **schema v34，迁移证据未关** | versions/episode/patch/dream/source/tenant/trust 等已扩展；真实库未迁移，完整证据字段/运营门禁未关 |
| `GAP-P2-05` 默认配置 | **有意保守/非缺陷** | `mode=off` 和 tools 默认关闭是产品默认；当前真实 workspace 已显式开启 |

新增运行时缺口使用独立编号，避免与参考设计的 `GAP-P0/P1/P2` 混淆。

### 12.3 新增运行时闭环缺口

#### GAP-RT-P0-01：Consolidation 被 24h UTC bucket 硬门控，新记忆不能按 turn/session 边界生效

**设计意图**

`13-memory-injection-and-learning-update-plan.md` 要求：

```text
写路径的产物只在下一个 turn 边界被读路径看到；
session-end / manual 应完成最终抽取/Consolidation；
新 memory revision 在下一个 turn 可见。
```

`04-data-model-and-api.md` 的 `intervalHours: 24` 只是后台调度配置，不是“24h 内禁止新 revision”。

**当前证据**

- `memoryruntime/consolidate.go` 的 `runPhase2` 使用：

```go
jobKey := "project:" + projectKey + ":" +
    now.Truncate(interval).Format("200601021504")
```

- 当 `interval=24h` 时，job key 是 UTC 日切桶；
- `succeeded`、`running`、`failed` 都直接 `return result, nil`；
- 因此同一日 00:25 成功一次后，session-end、manual `/memory consolidate`、maintenance 均可能 no-op；
- 当前真实库最近 phase2 仍是 `2026-11-25T00:25Z`，之后新增的 candidate 没有晋升；
- 当前 session 有 63 条 candidate，全局有 152 条 candidate，active summary 仍是 rev3 的 12 条旧来源。

**影响**

- 新 memory 的写入成功与可读生效脱节；
- compact 之后可能继续注入旧 summary；
- 用户显式 `/memory consolidate` 也可能无法立即刷新；
- failed phase2 在同一天不能自动重试。

**关闭标准**

1. scheduled consolidation 与 forced consolidation 分离；
2. session-end/manual/compact 使用 force 或独立 job key；
3. job key 至少包含 candidate watermark / summary input watermark / reason；
4. 同一 candidate 集合并发安全、幂等，不重复 revision；
5. `failed` 不应在同一 interval 永久 no-op，必须有 bounded retry 或 dead-letter；
6. 新增测试：phase2 成功后新增 candidate，同一 24h bucket 内 session-end/manual/compact 能生成新 revision。

#### GAP-RT-P0-02：Compact 不是 memory refresh barrier，当前 session 新记忆没有进入注入路径

**设计意图**

`05-implementation-plan.md` M1 要求：

```text
project_memory_recall 是 turn-local/transient，compact 后由下一次 build 重新生成；
project_memory durable 语义保持；
compact 替换 prompt projection，但不删除 canonical transcript。
```

`13-memory...` 要求下一个 turn 可见新 revision。业务要求至少 compact 后能使用记忆内容。

**当前缺口**

- compact 路径没有触发当前 session 的 extraction/Consolidation 刷新；
- compact 后如果旧 `project_memory` 被当作 durable stage 保留，新 active summary revision 可能无法替换旧块；
- 当前 session 的 16 条 active 和 63 条 candidate 都不在 active summary 中；
- 当前注入 block 的 12 个 source ID 全部来自更早 session（2026-11-22/23），不是当前 session。

**影响**

- compact 压掉原始历史后，模型只能看到旧项目 summary，当前 session 的新事实可能丢失；
- `project_memory_recall` 虽可 transient 重建，但候选记录未 active/summary 时仍不可见；
- 不满足“compact 后至少能使用记忆内容”的业务边界。

**关闭标准**

1. compact 前/后检查 pending capture/digest/extraction；
2. 有 candidate 时执行 bounded forced consolidation；
3. compact 后的下一次 build 使用最新 active summary revision；
4. 旧 `project_memory` 不能无条件钉住；revision 变化时必须替换或重新注入；
5. `project_memory_recall` 仍为 transient，但下一轮必须重新生成；
6. 新增测试：compact 后下一 build 的 memory block 包含当前 session 的新 active 记录；不重复注入；旧 revision 不复活。

#### GAP-RT-P0-03：全局 extraction/digest backlog 未闭环

**当前证据**

```text
memory_turn_digests:
  pending + rollup pending = 151
  done + rollup pending    = 45

phase1_extract/v2:
  failed  = 126
  pending = 8
  ok      = 45
```

failed extraction 错误类别：

```text
job deadline exceeded  59
invalid_json           46
deadline                9
auth                    9
incomplete window       3
```

新版本的 8192/16384 extraction budget 已修复新 job 的截断路径，但不能自动关闭历史 failed job；其对应 digest 仍 pending。

**影响**

- 多个历史 session 的 memory 永远不会进入 candidate/active；
- summary 的输入覆盖不完整；
- 仅看新 job 成功会误判全局闭环；
- 旧 job 还占 maintenance 队列和诊断噪声。

**关闭标准**

1. 按错误类别做只读分类；
2. 对可恢复 job 做受控 retry；对参数/身份永久错误做 dead-letter；
3. 保留 audit 和 attempt history；
4. 恢复前备份真实库，使用 dry-run；
5. 恢复后报告每类计数、成功/失败/跳过和剩余 backlog；
6. 增加 fixture 覆盖 deadline、invalid JSON、auth、source missing、generation mismatch 的分类。

#### GAP-RT-P1-01：L0 -> L1 rollup 仍有积压

**当前证据**

```text
pending + rollup pending = 151
done    + rollup pending = 45
phase1_rollup pending    = 3
```

`done` digest 没有完成 L1 window rollup，说明 extraction 完成不代表 rollup 完成，也不代表 L2 summary 更新。

**影响**

- L1 window summary 缺失；
- L2 Consolidation 缺少窗口输入或延后；
- L0 retention 可能长期受 pending rollup 保护，存储持续增长。

**关闭标准**

1. rollup job 有明确 claim/lease/重试/dead-letter；
2. pending rollup 能按 backlog 优先级收敛；
3. 完成/失败的 rollup 有 per-window 结果和错误；
4. 不允许用 `phase1_extract/v2 succeeded` 代表 L1 完成。

#### GAP-RT-P1-02：当前 session 的 active/candidate 没有进入 active summary

**当前证据**

- 当前 session：16 active、63 candidate；
- active summary：12 source items，全部来自更早 session；
- 当前 injection：12 个旧 summary IDs；
- 当前 summary revision 的 `source_count=12`，不包含当前 session 的 active/candidate。

**影响**

- 当前 session 新学到的项目知识不在稳定 summary 中；
- 依赖 query-specific recall 可能仍无法命中（当前 trace `candidate_count=0`）；
- compact 后当前 session 的内容尤其容易丢失；
- 用户会认为“memory 已保存但不可用”。

**关闭标准**

1. 新一轮 forced consolidation 后，当前 session 符合条件的 active 记录进入 summary 或可解释地不进入（token/rank/suppression 明确）；
2. summary source IDs 和 active records 的覆盖差异有诊断；
3. compact 前后的 revision/source IDs 可比较；
4. 测试当前 session active/candidate 在 summary/injection 中的可见性。

#### GAP-RT-P1-03：触发策略覆盖不足，长 active session 可能不抽取

**当前证据**

- 当前配置 `generation.trigger=session_end`；
- 文档推荐 idle + session_end 或 both；
- 长 gateway/CLI 会话可能永不 session-end；
- 虽然 maintenance 有 capture extraction，但 trigger 配置/边界仍不完整。

**影响**

- 抽取覆盖依赖进程和维护 tick；
- active session 的新内容可能长期停留在 digest/pending；
- 崩溃/关闭/重启边界与 trigger 交互不清晰。

**关闭标准**

1. 对长会话至少启用 idle 或 turn_threshold；
2. trigger 状态在 status 中可解释；
3. 不同 trigger 来源可去重、幂等；
4. 测试 session_end、idle、turn_threshold、manual 并发不重复生成 job。

#### GAP-RT-P1-04：历史 failed job 没有完整的运营收敛路径

**当前证据**

- 126 条 `phase1_extract/v2 failed`；
- 8 条 pending；
- 10 条 legacy phase1 failed；
- 旧 failed 与 pending 仍出现在队列；
- 当前新 job 可以成功，但旧 backlog 不会被自动修复。

**影响**

- 历史 session 的记忆不会补齐；
- status/backlog 告警噪声长期存在；
- 人工 retry 无统一 dry-run/分类/审计证据。

**关闭标准**

1. 提供只读分类报告；
2. 可按错误类别选择 retry/dead-letter/skip；
3. 每次恢复有审计、source/generation 校验和幂等；
4. 不支持的输入进入 dead-letter，不无限重试。

#### GAP-RT-P2-01：本地 Web 缺少 memory 专用观测面

**当前证据**

- `/debug/endpoints` 没有 memory 专用 route；
- `/web/api/runtime/memory/status` 返回 not found；
- `/api/runtime/observe/v1/sessions/{id}` 当前只返回 session state/turn ID；
- runtime-server 有 memory API，但本地当前 Web 面不能直接看 records/jobs/summary/recall trace。

**影响**

- 本地排查只能通过 SQLite/CLI；
- 用户无法从当前 endpoint 列表看到 memory 状态；
- compact/consolidation/backlog 的运营可见性不足。

**关闭标准**

1. 本地 Web 暴露只读 memory status/jobs/recall traces；
2. 响应脱敏、scope 过滤、mode=off 不建库；
3. 至少覆盖 pending/failed/dead-letter/summary revision/current session injection；
4. 与 runtime-server API 的字段语义一致。

### 12.4 当前门禁状态

> 以下按“发布门禁”而非“代码是否存在”判定。2026-11-26 代码能力已明显增加；当前总状态见 `25`。

| 门禁 | 当前状态 | 原因 |
|---|---|---|
| G0 运行时闭环 | **发布未关闭** | receipt/capture/rollup/backlog operator 代码已落地，E2E 已有；但真实库 schema/backlog/summary/运行实例未运营收敛 |
| G1 检索 | **代码完成，质量门禁部分** | FTS5/BM25/统一 SearchRecords/RRF 已落地；固定 corpus、Recall@K/MRR、延迟/成本证据未关 |
| G2 Scope | **v1 project scope 代码完成，发布复现待补** | schema/grants/fail-closed/负向测试已有；配置仍 project-only，完整 multi-tenant same-project 不在 v1，隔离提交复现未完成 |
| G3 Versions/Rollback | **代码完成，组合证据待补** | versions/rollback/as-of/API/CLI/tool 已落地；发布级组合证据仍需固定提交 |
| G3.5 Core/预算 | **部分完成** | Core/rebuild/budget/usage 已有；独立 job 状态面、session-generation purge、预算校准未关 |
| G4 Episode/Dreaming | **代码基础完成，质量门禁未关** | Episode/Patch/Dreaming/review/apply/rollback/shadow/budget/usage 已有；默认关闭、质量/cost/rollout 未关，且不在 v1 release gate |
| G5 Trust/Evaluation | **部分完成** | trust/entity/feedback/RRF/memoryeval 已有；完整 poison 策略、固定 corpus、Recall@K/MRR、cost/latency、CI 门禁未关 |

### 12.5 修复顺序与验收

建议顺序：

```text
1. GAP-RT-P0-01：force consolidation / job key / failed retry
2. GAP-RT-P0-02：compact memory refresh barrier
3. GAP-RT-P0-03：全局 extraction/digest backlog 分类与受控恢复
4. GAP-RT-P1-01：L0→L1 rollup 收敛
5. GAP-RT-P1-02：当前 session active/candidate 进入 summary 或明确排除
6. GAP-RT-P1-03：trigger 覆盖长会话
7. GAP-RT-P1-04：历史 failed job 运营面
8. GAP-RT-P2-01：本地 Web memory 观测面
9. 再按 GAP-P0/G1/G2/G3/G4/G5 完成参考设计剩余门禁
```

必须新增的回归：

```text
TestConsolidationForceAfterSucceededSameInterval
TestConsolidationRetryAfterFailedSameInterval
TestManualAndSessionEndConsolidationDoNotNoop
TestCompactRefreshesMemoryRevisionBeforeNextBuild
TestCompactDoesNotInjectStaleProjectMemoryRevision
TestCompactRegeneratesProjectMemoryRecall
TestCurrentSessionMemoryEntersSummaryAfterForcedConsolidation
TestBacklogClassificationAndControlledRecovery
TestRollupBacklogDrainsWithoutAckingFailedWindows
TestLocalWebMemoryStatusAndRecallTrace
```

### 12.6 结论

```text
当前不是“24h 参数太小/太大”的单点问题；
而是写路径产出与读路径可见性之间缺少可配置的业务边界。

已有能力：
  extraction / candidate / source / output receipt
  active / summary / stable + recall injection
  memory_usage / citation / exposure
  FTS5 / versions / Core / Episode / Dreaming schema 的部分实现

代码修复前仍未闭环（2026-11-25 已落地 §12.7 的代码侧修复）：
  candidate → active/summary 的 forced refresh
  compact 后的 memory refresh barrier
  全局 failed/pending extract 与 rollup backlog
  当前 session active/candidate 进入稳定注入
  长会话 trigger 覆盖
  本地 Web memory 观测面
```

在该边界和 backlog 关闭前，不能对外宣称“抽取、写入、召回已完整闭环”。

### 12.7 2026-11-25 实施进展（代码侧）

本节只登记已经落地并有测试/隔离证据的实现；真实库的运营 recovery 仍按 §12.3/§12.5 的独立边界执行。

#### 12.7.1 GAP-RT-P0-01：scheduled/forced 分离与失败收敛

已实现：

- `memoryruntime.Consolidator.Run` 保留 scheduled 语义；
- 新增 `RunForced` / `RunForcedForSession`；
- forced job key 携带 reason + focus session + `ConsolidationState.Fingerprint()`；
- `ConsolidationState` 聚合 candidate/active count、最新更新时间、summary revision/watermark/freshness；
- `failed` job 在 attempt 未耗尽时 `RequeueJob`，耗尽时显式转为 `dead_letter`；
- session-end/manual/API 的显式触发改为 forced；后台 maintenance 仍用 scheduled。

隔离证据（真实库副本，不写真实库）：

```text
before_revision=3
after_revision=4
first status=succeeded promoted=173
second status=succeeded summary=<same revision 4>
third status=skipped reason=already_succeeded
```

新增回归：

```text
TestConsolidationForceAfterSucceededSameInterval
TestManualAndSessionEndConsolidationDoNotNoop
TestConsolidationRetryAfterFailedSameInterval
TestConsolidationFailedExhaustedBecomesDeadLetter
```

#### 12.7.2 GAP-RT-P0-02：compact memory refresh barrier

已实现：

- `contextmgr.Manager.MemoryRefresh` 可注入 `MemoryRefresher`；
- `compactruntime.Runtime.MaybeCompact` 成功后调用 post-compact refresh；
- `memoryassembly.CompactMemoryRefresher` 独立执行 bounded extraction 与 forced consolidation；
- CLI/runtime-server agent 构造时挂接同一 memory runtime；
- runtime-server 在 memory runtime 尚未构建时按需 `EnableMemoryRuntimeForWorkspace`，不再静默跳过 compact barrier；
- `project_memory` 不再作为 compact durable message 被钉住；下一次 Build 按 revision 重新注入；
- compact summary checkpoint 记录 `memory_revision`；revision 变化时旧 checkpoint 不再复用；
- compact event 记录 `memory_refresh` 与 `memory_refresh_degraded`。

新增回归：

```text
TestMaybeCompactTriggersMemoryRefreshBarrier
TestMaybeCompactCheckpointInvalidatedByMemoryRevisionChange
TestSelectCompactionDurableContextDropsRevisionedProjectMemory
TestCompactMessagesDropsRevisionedProjectMemoryBody
```

#### 12.7.3 GAP-RT-P0-03 / P1-01 / P1-04：backlog 分类与受控运营面

已实现：

- `Runtime.PreviewJobBacklog`：只读分类 failed/pending/dead_letter、extraction/rollup/consolidation job；
- 分类包含 `deadline / invalid_json / truncated / incomplete_window / auth / source_invalid / dead_letter / ready / unknown`；
- 不返回 job key、session identity 或原始错误；
- `JobDiagnostic` 增加 `max_attempts`；
- CLI `/memory jobs backlog [limit 1..500] [--class <class>] [--retry|--dead-letter] [--apply --yes] [--reason <text>]`；
- `Runtime.RecoverJobBacklog` 提供按类别的 dry-run/apply；apply 必须显式确认；
- runtime-server 增加 `GET /api/runtime/memory/jobs/backlog` 与 `POST /api/runtime/memory/jobs/backlog-recover`；后者 `apply=true` 必须 `confirm=true`；
- runtime-server CLI 同步转发 backlog 预览与受控恢复；
- 既有 `/memory jobs retry|dead-letter|deadline-requeue` 作为显式恢复动作。

真实库的 126 failed extraction、151 pending digest、3 pending rollup 尚未自动修复；需要按 §12.5 的 dry-run/备份/显式 apply 流程处理。

新增回归：

```text
TestBacklogClassificationAndControlledRecovery
TestClassifyBacklogJobDoesNotLeakRawError
TestBacklogRecoveryDryRunAndApply
TestMemoryAPIBacklogPreviewAndRecoveryRequiresConfirm
```

#### 12.7.4 GAP-RT-P1-02：当前 session 进入 summary

已实现：

- forced consolidation 接收 focus session；
- `deterministicSummaryForSession` 在全局预算内为 focus session 保留最多 2 个高置信 bullet；
- summary metadata 增加 `summary_focus_session / summary_focus_available / summary_focus_selected`；
- CLI `/memory consolidate` 与 runtime-server manual consolidate 使用当前 session focus。

真实库副本验证：

```text
summary_source_count=10
current_session_active_count=141
current_session_selected=7
summary_focus_selected=7
```

说明：当前副本仍有 11 个 candidate 因 `sensitivity=private` 没有被晋升，这是安全过滤结果，不是 forced no-op。

新增回归：

```text
TestCurrentSessionMemoryEntersSummaryAfterForcedConsolidation
TestMemoryAPIManualConsolidationUsesSessionFocus
```

#### 12.7.5 GAP-RT-P1-03：长会话 trigger

- 仓储默认配置 `backend/configs/runtime.yaml` 已是 `trigger: both`；
- runtime 已支持 `idle / session_end / both / manual / turn_threshold`；
- 本地 Web status 现在返回当前 `trigger`；
- 当前运行实例的配置仍是 `session_end`；本仓库未在真实运行进程上改配置或重启，因此长会话配置仍需宿主显式调整。

#### 12.7.6 GAP-RT-P2-01：本地 Web memory 观测面

已实现：

- `GET /web/api/memory[/status]`：status/jobs/summary/backlog/当前 session recall traces；
- `GET /web/api/memory/backlog`：只读 backlog 分类；
- `GET /web/api/memory/recall`：当前 session recall traces；
- `mode=off` 返回最小载荷，不打开/创建 v2 DB；
- 不返回 DB path、job key、session identity 或原始 provider 错误；
- `/debug/endpoints` 已登记 `/web/api/memory`。

新增回归：

```text
TestLocalWebMemoryStatusAndRecallTrace
TestLocalWebMemoryModeOffDoesNotExposeStore
```

#### 12.7.7 当前结论

代码侧 P0-01、P0-02、P0-03 分类与批量 dry-run/apply、P1-02、P2-01 已有实现与回归；真实库仍保持只读，未执行 reset/repair/批量重试。G0 仍不能标记为全局关闭，因为：

1. 真实运行实例仍在使用旧 summary revision；
2. 真实 backlog 尚未按运营流程恢复；
3. 当前运行实例的 trigger 仍为 `session_end`；
4. 真实库尚未经过一次受控的 `RunForcedForSession` 后 read-path 注入验收。

#### 12.7.8 核心主链路补充：抽取与中文召回

本轮继续修复主链路中的两个直接功能缺口：

**抽取解析**

- `LLMExtractor` 现在接受被 provider 包在 prose / markdown fence 中的单个 JSON object；
- 仍要求对象包含 `records` 或 `ignored` 字段，不能把无关 JSON 误认成抽取结果；
- 不修复括号、逗号或截断 JSON，语法错误仍显式失败；
- provider 声明 `SupportsJSONMode` 时，extraction 请求带 `response_format=json_object`；
- 保留 `finish_reason=length` 的有界升额重试契约。

回归：

```text
TestLLMExtractorAcceptsWrappedJSONObject
TestLLMExtractorRejectsUnrelatedJSONObject
TestLLMExtractorUsesJSONModeWhenProviderSupportsIt
TestLLMExtractorDoesNotRetryOrRepairJSONWithoutLengthEvidence
```

**中文召回**

- FTS5 trigram 对短中文词（如 `修复`、`记忆`）经常无法命中；
- `searchRecallCandidates` 现在按完整 query、用户 segment、CJK 2/3-gram 做有界 term search；
- 多个 term 的命中结果按加权 RRF 分数合并，而不是把整个 query 当成唯一 LIKE 字符串；
- 完全无词法命中且 query 含 CJK 时，最多回退 12 条 recent active records，并通过后续 private/fresh/secret 过滤；
- 不扩大 scope，不绕过 retrieval gate。

回归：

```text
TestSelectForInjectV2UsesCJKQueryTerms
TestRecallQueryTermsProtectEachSegment
```

**保存与写入现状**

真实库只读快照已证明：

```text
memory_turn_output_receipts: 最近 candidate_count 6–19
memory_entries: session_extract active 217 / candidate 243
memory_usage: 最近 turn 有 injected_only 10–12 + cited 2
memory_recall_traces: injected=1，selected_ids 非空
```

因此保存、output receipt、injection selection、usage/exposure 不是当前主缺口；当前主要剩余是历史 extraction backlog、真实 consolidation、以及真实 recall 在重启后的验证。

#### 12.7.9 历史无 receipt 会话回填

新增 `Runtime.BackfillLegacySessions`：

- 只扫描 bounded session list；
- 已 capture-backed 的 session 明确跳过，不能与 receipt 路径双写；
- 无 receipt 的历史 session 走显式 `TriggerManual` legacy extraction；
- 默认 dry-run，`Apply=true` 才执行；
- CLI `/memory jobs backfill [limit] --apply --yes`；
- runtime-server `POST /api/runtime/memory/sessions/backfill`，`apply=true` 必须 `confirm=true`。

这补上了此前“capture-less 旧会话默认不会自动进入记忆”的显式入口。

回归：

```text
TestLegacyBackfillPreviewAndApply
TestLegacyBackfillSkipsCaptureBackedSessions
TestParseMemoryBackfillOptions
```

#### 12.7.10 GAP-RT-P1-01：L1 rollup-only 独立恢复

此前的 `recoverPendingRollups` 只在 legacy pending-digest 扫描末尾执行。
capture-backed 会话的 extraction 已完成、但进程在 L1 window 创建前退出时，
`status=done + rollup_status=pending` 不会再次进入 extraction discovery，因而
可能长期悬空。

本轮新增：

- `Runtime.RecoverPendingRollups(ctx, trigger)`：独立发现 `done + rollup pending/failed`
  会话，不依赖 pending extraction；
- maintenance 启动阶段与 digest ticker 都执行 `rollup_recovery`；
- `idle/both` 配置使用 `TriggerIdle`，否则使用 terminal-only 的 `TriggerStartup`；
- rollup 仍通过既有 `phase1_rollup` job、window watermark、retry/backoff 和
  per-window summary 提交，不重新读取 canonical transcript，也不重新调用 extractor。

回归：

```text
TestRecoverPendingRollupsDrainsCaptureBackedL1WithoutExtraction
TestMaintenanceRollupRecoveryRequiresWindowSummary
TestMaintenanceRunsRollupOnlyWorkWithoutPendingExtraction
```

真实库中历史 rollup backlog 仍需按 §12.5 的备份、dry-run、受控恢复流程处理；
本项只关闭运行时代码侧的独立发现与周期恢复缺口。

#### 12.7.11 GAP-RT-P0-03 / P1-04：capture job due 发现不再被成功历史挤出

`RunDueCaptureJobsBounded` 原先调用 `ListJobs(500)`（按 `created_at DESC`、包含
succeeded/failed/cancelled 等全部状态），再在内存里做 due 过滤。只要成功历史
超过 500 条，较早的 pending capture job 就会永远排不进扫描窗口，导致
capture-backed digest 长期停留在 pending。

本轮改为存储层直接查询：

- `Store.ListDueCaptureExtractionJobs(ctx, now, limit)`；
- 只选择 `phase1_extract/v2`、`pending/running`、`repair_only=0`；
- 要求完整的 receipt/session/generation/range/hash 身份；
- 过滤未到 `available_at/retry_at/deferred_until` 的行；
- `running` 仅保留 lease 缺失或已过期的行；
- 按 priority、created_at 排序，终态历史不再占用扫描预算。

`RunDueCaptureJobsBounded` 不再把终态 job 页面当作 due 队列。

回归：

```text
TestListDueCaptureExtractionJobsFiltersTerminalBackoffAndMalformedRows
TestRunDueCaptureJobsIgnoresTerminalHistoryPage
TestRunDueCaptureJobsProcessesNewestCaptureFirst
TestRunDueCaptureJobsBoundsProviderTimeoutBeforeStageDeadline
```

真实库中已有的 failed/pending capture backlog 仍需在新二进制上线后按 §12.5
的受控恢复流程处理；本项关闭的是“可执行 pending 被成功历史永久遮挡”的调度缺口。

#### 12.7.12 GAP-RT-P0-03 / P1-04：dead-letter job 与 linked digest 原子收敛

此前 `DeadLetterJob` 只修改 job；对应的 receipt-backed digest 仍保持 pending，
因此即使 operator 已判定为不可恢复，backlog/status 仍会永久显示 pending，且
后续 dead-letter 历史无法自动清理。

本轮修复：

- `DeadLetterJob` 在同一事务中关闭 linked capture digest：`invalidated`，
  `rollup_status=skipped`，写 `close_digest` audit；
- 没有 linked digest 的 legacy/job 类型行为不变；
- `RequeueJob` 对 dead-letter job 仍可用，并只重开由 `close_digest` 关闭的
  digest（`pending` + `rollup pending`），写 `reopen_digest` audit；
- purge/其他原因导致的 `invalidated` 不会被 retry 重新打开；
- 新增 `Store.ConvergeDeadLetterDigests`，maintenance 启动和 digest ticker
  会 bounded 清理“job 已 dead_letter、digest 仍 pending”的历史行；
- 自动清理仍经过 receipt/job identity、output receipt 和 audit 校验；不一致行
  跳过，不阻塞其他行。

回归：

```text
TestDeadLetterJobClosesLinkedDigestAtomically
TestCloseDeadLetterDigestHandlesManuallyDeadLetteredJob
TestBacklogDeadLetterClosesLinkedCaptureDigest
TestConvergeDeadLetterDigestsClosesHistoricalRows
TestMaintenanceConvergesHistoricalDeadLetterDigest
```

真实库尚未执行自动收敛；新二进制上线后 maintenance 只处理可验证的 linked
dead-letter digest，仍需保留备份和只读前后快照。

#### 12.7.13 GAP-P1-04 / G5-R：lexical + entity 真正的 RRF 融合

此前 `SearchRecords` 虽然返回 `hybrid`，实际逻辑是：

- lexical/FTS 结果先占满结果集；
- entity 结果只追加未重复项；
- lexical 已满 `limit` 时 entity-only 记忆被直接丢弃；
- 重叠加权没有合并，只是沿用 lexical 排名。

本轮新增 `fuseRecordSearchHits`：

- lexical 与 entity 通道分别按排名贡献 `1/(60+rank)`；
- 同一 memory 在两个通道命中时分数相加；
- entity-only 结果参与 top-K 竞争，不再被完整 lexical 页挤出；
- 最终按 fused score、通道排名、ID 确定性排序；
- `backend=hybrid` / `MatchSource` 保持既有语义：只有 entity 确实新增结果时才标记 hybrid，
  单纯重叠不会改变 lexical backend。

回归：

```text
TestFuseRecordSearchHitsUsesReciprocalRankFusion
TestSearchRecordsFusesEntityAndLexicalChannels
TestEntityAutoLinkAndEntityOnlySearch
TestSearchRecordsUsesUnifiedFTSAndMatchesListRecords
```

剩余 G5-R 项：vector 通道、可选 rerank、完整 Recall@K/MRR/cost/latency 运营报告。

#### 12.7.14 GAP-P1-01：Dreaming 请求预算真正生效

此前 `memory.dreaming.maxTokens` 只用于 Dreaming 产出后的 `tokenCost` 截断；
`LLMDreamAnalyzer` 的 provider 请求仍硬编码 `max_tokens=1024`，因此低预算配置
无法限制实际模型输出成本。

本轮修复：

- `memoryruntime.Config` 新增 `DreamingMaxTokens`，默认 800、上限 4000；
- runtime factory 将 `memory.dreaming.maxTokens` 注入 analyzer；
- 新增可选接口 `DreamAnalyzerWithMaxTokens`；
- `RunDreamPipeline` 把本次 run 的 `MaxTokens` 传给 analyzer；
- `LLMDreamAnalyzer` 的 provider 请求使用 run budget，并保留 800/4000 归一化；
- 旧 analyzer 不实现新接口时继续走原接口，保持兼容；
- 生成内容的 store-side 截断仍保留，作为第二道边界。

回归：

```text
TestLLMDreamAnalyzerAppliesConfiguredAndPerRunTokenBudget
TestDreamPipelinePassesRunTokenBudgetToAnalyzerRequest
TestBuildFromRuntimeConfigWiresMemoryStageProviders
```

剩余 Dreaming 成本项：`DreamRun.TokenCost` 目前仍是反射文本的估算值，
尚未记录 provider prompt/completion usage 与真实计费成本。

#### 12.7.15 GAP-P1-01：Dreaming provider usage 落库

上一项只让请求预算生效，`DreamRun.TokenCost` 仍是反射文本估算。本轮补上
provider usage 的可查询记录：

- schema v34 为 `memory_dream_runs` 增加
  `prompt_tokens / completion_tokens / total_tokens`；
- `DreamAnalysis` 增加 `DreamUsage`；
- `LLMDreamAnalyzer` 将 `LLMResponse.Usage` 映射为 Dream usage；
- `RunDreamPipeline` 在 shadow 和有 patch 的成功路径写入 usage；
- provider 未返回 usage 或 deterministic fallback 时保持 0；
- `TokenCost` 继续表示反射文本预算估算，避免改变既有字段语义。

回归：

```text
TestLLMDreamAnalyzerAppliesConfiguredAndPerRunTokenBudget
TestDreamPipelinePassesRunTokenBudgetToAnalyzerRequest
TestDreamPipelineShadowRecordsReflectionWithoutPatch
TestMemoryV34UpgradeAddsDreamUsageColumnsWithoutRewritingHistory
```

剩余成本项：尚未把 token usage 映射为实际货币成本；不同 provider/model
的计价表仍是后续运营配置。

#### 12.7.16 GAP-RT-P0-01：runtime-server 周期 consolidation 回到 scheduled 语义

runtime-server maintenance host 之前调用 `RunMemoryConsolidation`，而该方法对
全部已注册 workspace 执行 `RunForced(..., "manual")`。周期 ticker 因此会在
每个 30 分钟维护周期绕过 scheduled interval bucket，和 CLI/shared host 的
`Consolidator.Run` 语义不一致。

本轮修复：

- 新增 `Handler.RunMemoryScheduledConsolidation`；
- runtime-server maintenance host 改用它；
- scheduled 方法遍历全部已注册 workspace，并对每个 runtime 执行
  `NewConsolidator(...).Run(ctx)`；
- 显式 manual API 继续使用 `RunMemoryConsolidation` 的 forced 语义；
- 多 workspace 汇总仍保持既有 `SummaryID` 消歧规则。

回归：

```text
TestMemoryScheduledConsolidationCoversRegisteredWorkspacesWithoutForcing
```

本项只修复周期 consolidation 的 bucket/workspace 语义；懒加载 runtime 的
独立 maintenance loop 见 §12.7.17。

#### 12.7.17 GAP-RT-P2-01 / G2：lazy workspace 独立 maintenance loop

此前 runtime-server 只给配置 workspace 的 runtime 启动 maintenance；通过
`EnableMemoryRuntimeForWorkspace` 懒加载的其他 workspace 只依赖 session-end
或显式 API，长 active session 的 capture extraction/rollup/retention 可能不收敛。

本轮修复：

- Handler 记录每个非默认 workspace runtime 的 maintenance stop；
- lifecycle context 可用后，为所有已注册的非默认 workspace 启动独立
  `memoryassembly.StartMaintenance`；
- 后续懒加载 runtime 在注册后立即启动 loop；
- `CloseMemoryRuntime` 先停 lazy maintenance，再关闭对应 store；
- lazy loop 的 consolidation 由主 runtime-server scheduled consolidation 统一
  覆盖，lazy host 不重复执行 consolidation；
- `MaintenanceEnabled=false` 时不创建空 loop；
- lifecycle context 重建时停止旧 loop 并按新 context 重启。

回归：

```text
TestLazyWorkspaceMaintenanceStartsAfterLifecycleAndStopsOnClose
TestMemoryScheduledConsolidationCoversRegisteredWorkspacesWithoutForcing
```

#### 12.7.18 GAP-RT-P2-01：config snapshot 刷新重建 lazy maintenance

§12.7.17 的 lazy maintenance loop 在启动时捕获 `handler.runtimeConfig`。若之后
runtime config 被热更新，旧 loop 仍会使用旧快照。

本轮修复：

- `Handler.SetRuntimeConfig` 在写入新配置后停止旧 lazy maintenance loop；
- 再依据新配置和当前 lifecycle context 重启所有非默认 workspace loop；
- 若新配置未启用 maintenance，则不启动 no-op loop；
- 默认配置 workspace 仍由 runtime-server boot 管理。

回归扩展：

```text
TestLazyWorkspaceMaintenanceStartsAfterLifecycleAndStopsOnClose
```