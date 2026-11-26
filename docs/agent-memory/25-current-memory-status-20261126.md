# AI Memory 当前状态总表（2026-11-26）

> 定位：当前代码与验收状态的**唯一汇总入口**。<br>
> 依据：当前工作区代码、schema v34、隔离 SQLite/Go 测试、v12 真实 provider ConPTY E2E；未写真实 `.aicli/memory/memory.db`，未重启 60609。<br>
> 历史文件：`02/08/14/17/19/20/21/22/23` 是当时快照；`15 §4`、`15 §12.1–§12.4` 也是早期审计快照。不得直接用它们判断当前代码。

## 1. 代码基线

```text
仓库 HEAD:           docs 状态提交；代码基线 6949287a
memory 改动:         大量未提交工作区代码变更
memory schema:       v34
最新候选二进制:      backend/.tmp/aicli-memory-core-20261125-v12.exe
运行中 60609:       旧二进制，未重启
真实 memory DB:      未迁移、未修复、未写
最近真实 ConPTY:     v12（20261126-092625，双会话 PASS）
v8–v11:              未逐版本复跑；v12 为累计候选
```

> “当前最新程序”指当前工作区构建候选，不等同于正在运行的 60609 进程。

---

## 2. 当前代码能力（code-level）

| 能力 | 当前代码 | 说明 |
|---|---|---|
| durable capture | ✅ | canonical receipt、materialization、capture worker、output receipt |
| receipt/legacy 路由隔离 | ✅ | receipt-backed 不入 legacy digest/replay 正常路径 |
| turn digest / L1 rollup | ✅ | digest、window、rollup recovery、dead-letter digest convergence |
| extraction | ✅ | JSON mode、wrapped JSON 解析、预算提升重试、capture due queue |
| FTS5 / BM25 / LIKE fallback | ✅ | `memory_entries_fts`、统一 `SearchRecords` |
| lexical + entity RRF | ✅ | `SearchRecords` 内 lexical/entity 双通道 RRF |
| vector / rerank | ❌ | 尚未实现 |
| record versions / rollback | ✅ | append-only `memory_versions`、HTTP/CLI/tool rollback |
| temporal as-of | ✅ | store `ListRecordsAsOf`、HTTP `as_of` |
| scope / grant | ✅ 基础能力 | tenant/project/user/agent/session/task schema 与隔离测试 |
| scope 产品配置 | 🟡 project-only | `memory.scope=project+user` 仍被配置校验拒绝 |
| Core Memory | ✅ 基础闭环 | candidate/activate/archive/rebuild、分类预算、usage、工具/API/CLI |
| Core 独立 job 状态面 | 🟡 | `core_rebuild` 可运行，但独立状态面仍不完整 |
| Core usage session-generation purge | 🟡 | `memory_core_usage` 仍无 `session_generation` |
| Episode / Task Completion bridge | ✅ 基础能力 | store/API/bridge/tests 已存在 |
| Dreaming / Patch | ✅ 基础闭环 | run/patch/propose/approve/reject/apply/rollback、shadow、source dedupe |
| Dreaming 请求预算 | ✅ | pipeline run budget 进入 provider `max_tokens` |
| Dreaming provider usage | ✅ | prompt/completion/total usage 落库 |
| Trust / external content | 🟡 基础能力 | trust level、untrusted promotion guard、测试存在；完整 poison/quality gate 未关 |
| Feedback | ✅ 基础闭环 | helpful/incorrect 等反馈影响 score，usage 落库 |
| Entity / alias | ✅ 基础能力 | entity 自动抽取、link、entity-only search |
| evaluation | 🟡 package only | `internal/memoryeval` 有 Recall@K/MRR/latency；未形成固定 corpus + API/CI 门禁 |
| backlog / job operator | ✅ code-level | backlog classify、retry/dead-letter、deadline repair、replay-preview、backfill |
| runtime-server 多 workspace | ✅ maintenance 生命周期 | registry、per-workspace runtime、lazy maintenance loop、config refresh 重启 |
| scheduled consolidation | ✅ | 周期维护使用 scheduled `Consolidator.Run`，manual 才 forced |
| 真实库运营收敛 | ❌ | 未备份、未 dry-run/apply、未 forced consolidation、未迁移 v34 |

---

## 3. 当前真实剩余缺口

### G0 运营闭环

- 真实库仍未升级到 schema v34；
- failed/pending extraction、digest、rollup backlog 未按运营流程处理；
- active summary 仍不是当前代码重新生成的 revision；
- 60609 仍运行旧二进制；
- 运行实例 trigger 仍为旧配置；
- 真实库 read-path injection 未在 forced consolidation 后复验。

### G1 检索质量

- FTS5/BM25、RRF、多值过滤、统一 `SearchRecords` 已存在；
- 固定质量 corpus、Recall@K/MRR/precision、成本/延迟基线、CI/API 评测门禁仍未关；
- vector/rerank 未实现。

### G2 scope

- schema/grants/负向测试基础存在；
- 产品配置仍 project-only；
- 完整 multi-tenant same-project 共存不在 v1；
- user/profile scope 不是默认产品面。

### G3 / G3.5

- versions/rollback/as-of 代码与 API/CLI/tool 已具备；
- Core 基础闭环已具备；
- Core 独立 job 状态面、usage session-generation purge、独立 Core 预算校准仍有残留。

### G4 / G5

- Episode、Dreaming、Patch、Trust、Feedback、Entity、RRF 已有代码级实现；
- 这些能力不属于 Project Memory v1 release gate；
- 质量、运营、评测、真实 rollout 与成本计价仍未关闭。

### 证据边界

- v12 已完成真实 provider ConPTY 双会话 PASS（`20261126-092625`）：首会话 capture → digest → phase1/v2 → phase2 → summary，第二会话 provider request 注入记忆并由模型正确召回；
- 该 E2E 不覆盖 `memory_usage` 曝光、第二会话 extraction/usage、固定质量 corpus、真实库运营或 60609 运行态；
- 产物在第二会话退出后立即采集，仍有一个 `pending` digest；不能把它当作第二会话 extraction 已完成；
- v12 的真实 E2E 通过不等于 v1 release gate 通过。

---

## 4. 文档优先级

| 用途 | 当前应读 |
|---|---|
| 当前代码/验收状态 | 本文件 `25` |
| 当前 runtime 修复细节 | `15 §12.7.8–§12.7.18` |
| 目标架构/数据契约 | `03`、`04` |
| 测试与证据 | `06`、`20/21/22/23`（仅作历史证据） |
| v1 发布范围 | `24` |
| 历史审查 | `02/08/14/17/19`、`15 §4/§12.1–§12.4` |

`24` 的 v1 范围仍是发布决策：G4/G5、独立 Core、扩展 scope 不进入 v1 release gate。
但“未进入 v1”不等于“代码未实现”；当前工作区已有 G4/G5 冻结/实验性代码与 API。

---

## 5. 证据与限制

- 本次状态汇总未访问真实 memory DB；
- 未执行真实库 migrate/repair/reset/retry/forced consolidation；
- 未重启 60609；
- 所有结论以当前工作区代码和隔离测试为准；
- 当前工作区有大量未提交改动，HEAD 与 memory 工作区不一致；发布必须在隔离提交上复现。