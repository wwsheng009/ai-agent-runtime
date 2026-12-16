# AI Memory 当前唯一实施计划

> 状态：**当前唯一有效实施计划（Canonical Implementation Plan）**
> 生效日期：2026-11-29
> 适用对象：`backend/internal/memorystore`、`memoryruntime`、`memoryassembly`、`memoryeval`、`contextmgr`、`runtimeapi`、CLI、Agent Memory tools、Web memory 管理面与真实 `.aicli/memory/memory.db` 运营。
> 代码基线：`HEAD e34eeddf` + 当前未提交的 memory 工作区变更；memory schema v34。
> 运行时证据基线：`25-current-memory-status-20261126.md`、`26-g0-real-db-backup-dryrun-20261126.md`、`27-code-gap-verification-20261126.md`、`28-maintenance-lease-lifecycle-fix-20261126.md`。
> 本文件取代 `05`、`16`、`24` 作为**计划与执行顺序**的事实源；这些文件保留为历史输入和技术细节。当前代码/验收状态仍以 `25` 为准，测试方法与验收矩阵仍以 `06` 为准，设计契约仍以 `03/04/09/13` 为准。

## 0. 文档权威与使用规则

### 0.1 单一事实源

| 文档 | 角色 | 是否可定义当前计划 |
|---|---|---|
| 本文件 `29-memory-implementation-plan.md` | 当前唯一实施计划：目标、顺序、工作包、门禁、证据标准 | **是** |
| `25-current-memory-status-20261126.md` | 当前代码/验收状态快照 | 否；只回答“现在做到哪” |
| `15-ai-memory-engine-design-gap-audit-20261122.md` | 历史缺口规格与关闭标准输入 | 否 |
| `16-ai-memory-engine-implementation-plan-20261122.md` | 历史缺口施工模板与技术细节 | 否 |
| `24-project-memory-v1-closure-plan-20261123.md` | 历史 v1 范围/门禁收敛稿；其有效内容已吸收到本文件 | 否 |
| `05-implementation-plan.md` | 历史 M0–M5 计划 | 否 |
| `06-test-and-acceptance.md` | 测试方法、矩阵与证据包格式 | 否；测试方法仍有效 |
| `26/27/28-*.md` | 真实库、代码缺口、lease 修复证据 | 否 |
| `03/04/09/13-*.md` | 目标架构、数据契约、召回预算、读写闭环设计 | 否；设计契约仍有效 |

### 0.2 冲突处理

1. **计划冲突**：以本文件为准。
2. **状态冲突**：以 `25` 的最新证据为准；`25` 未更新的，执行人必须先把证据写回 `25`，再改本文件状态。
3. **设计/字段/API 冲突**：以 `03/04` 为准；本计划不得成为第二套数据契约。
4. **测试方法冲突**：以 `06` 为准；本计划只定义“当前要跑哪些门禁”。
5. **证据冲突**：可复现证据高于任何文档结论；没有证据的 checkbox 一律视为未完成。

### 0.3 变更规则

- 计划、优先级、工作包、门禁变化只改本文件；
- 进度和证据变化先改 `25` 或独立 evidence 文件，再回填本文件；
- 不新增平行“当前计划”文档；`05/16/24` 新内容只能作为历史输入或技术附录；
- 任何计划项必须有：负责人、依赖、目标版本、验证命令、关闭证据、失败降级；
- 任何删除/降级门禁必须记录决策理由和影响范围。

### 0.4 角色与职责

| 角色 | 职责 |
|---|---|
| Plan Owner | 维护本文件；批准工作包顺序、门禁变化和延期 |
| Status Owner | 维护 `25`；确保状态与 evidence 一致 |
| Runtime Owner | 负责 G0/G1 运行时、真实库、lease、backlog、部署 |
| API/CLI Owner | 负责 HTTP/CLI/tool/Agent 工具的三端一致性 |
| QA/Evidence Owner | 负责 corpus、负向测试、evidence 包和可复现性 |
| Security Reviewer | 负责 scope、secret、citation、destructive API 负向门禁 |
| Release Approver | 用户/指定负责人；批准真实库写入、二进制替换、v1 发布 |

> 默认所有角色由当前 memory owner 兼任；当角色分开时，本表是唯一的责任边界。

---

## 1. 当前基线

### 1.1 代码与数据基线

2026-12-15 [修复与复验记录](./evidence/20261215-memory-recovery.md)补充了 `PLAN-002` 的副本限量恢复证据。真实库仍未执行恢复。表中的运行实例信息沿用原核查日期。

| 项 | 当前值 | 说明 |
|---|---|---|
| 仓库 HEAD | `e34eeddf` | 2026-11-29 文档修订时 |
| memory schema | v34 | `memory_v34_dream_provider_usage` |
| memory 代码 | 大量未提交工作区变更 | 与 team/frontend 改动混合，发布前必须隔离 |
| 最近构建 | `e79d298f` 加本地变更，CLI 和 Runtime Server | 2026-12-15 构建，未部署 |
| 运行实例 | 2026-11-26 核查时 60609 运行旧二进制 | 12 月复验未重启服务 |
| 真实 memory DB | 2026-12-15 只读检查 | 临时副本中限量重排 1 个任务 |
| 真实库 backlog | 49 个待处理任务，306 个失败任务 | 其中 294 个 v2 抽取失败，含 130 个 HTTP 404 |
| 最近真实 E2E | `20261215-113232`，25/25 PASS | 隔离工作区，验证第二个会话的注入及引用 |
| 当前 docs | 已完成权威重定向 | `29` 定义计划；`25` 定义状态；`05/15/16/24` 标记历史 |

### 1.2 已证明与未证明

**已证明（截至现有证据）：**

- canonical turn → durable capture receipt → materialization → `phase1_extract/v2` → candidate → consolidation → summary 的主链路可在真实 provider ConPTY E2E 中跑通（v14）；
- FTS5/BM25、LIKE fallback、统一 `SearchRecords`、多值过滤已有代码和测试；
- lexical + entity RRF 已有代码和回归；
- record versions/rollback/as-of、Core 基础闭环、Episode/Patch/Dreaming 基础闭环、Trust/Feedback/Entity 基础能力已有代码级实现；
- 维护 lease 永久持有问题已定位并修复到 v15 代码；
- 真实库已完成一致备份与 dry-run，副本 apply 演练通过。

**未证明（不能据此宣布完成）：**

- v15 真实 provider E2E 未重跑；
- 真实库未执行 apply/repair/backlog 恢复；
- v15 未部署到 60609，旧 lease 可能仍阻断维护；
- forced consolidation 后真实库 read-path injection 未复验；
- 固定质量 corpus、Recall@K/MRR/precision、成本/延迟基线、CI/API 评测门禁未关闭；
- 五道 v1 Release Gate 尚未形成完整、可复现的证据包；
- vector/rerank、完整 Entity/Relation/Topic/Wiki、完整 Dreaming 质量/成本/rollout 未关闭；
- 完整 multi-tenant/user/profile scope 产品化未进入 v1。

### 1.3 2026-11-29 文档修订验证

本次修订只改文档，但为避免把历史状态当成当前结论，执行了以下包级验证：

```text
go test ./internal/memoryeval ./internal/memorystore -count=1
  ok memoryeval    0.852s
  ok memorystore  54.340s

go test ./internal/memoryruntime ./internal/memoryassembly ./internal/contextmgr ./internal/memoryeval -count=1
  ok memoryruntime   62.764s
  ok memoryassembly   3.441s
  ok contextmgr       1.710s
  ok memoryeval       1.224s
```

边界：这些是当前工作区包测试，不是 v15 真实 provider E2E，也不是真实库 apply/repair、forced consolidation 后 read-path 或五道 Release Gate 证据。

---

## 2. 完成定义与状态词

### 2.1 四级完成定义

| 级别 | 定义 | 不满足时的结论 |
|---|---|---|
| Code Complete | 代码、迁移、定向测试、回滚路径已落地 | 只能写“代码存在” |
| Gate Complete | Code Complete + 可复现证据 + 负向测试 + 操作手册 + 无开放阻断 | 不能写“门禁通过” |
| Release Complete | 目标版本所有 Gate Complete + 无主链路阻断 + owner 签字 | 不能发布 |
| Engine Complete | v1–v4 计划范围内所有发布完成，且完整参考设计能力有独立验收 | 不能称“完整 Memory Engine” |

### 2.2 状态词

本文件统一使用以下状态，不再使用模糊的 `[ ]` / `[x]` 作为唯一进度表达：

| 状态 | 含义 |
|---|---|
| `DONE-EVIDENCED` | 代码、测试、证据、运维闭环均完成 |
| `CODE-ONLY` | 代码已落地，但缺门禁证据或真实运行态验证 |
| `PARTIAL` | 部分组件/路径已实现，仍有明确缺口 |
| `MISSING` | 没有实现或没有可执行方案 |
| `DEFERRED` | 明确不属于当前目标版本，需另开 RFC |
| `BLOCKED` | 依赖外部批准、运行实例、真实库窗口或上游阻塞 |
| `IN-PROGRESS` | 当前正在执行，必须有 owner 和下一个检查点 |
| `PENDING` | 已登记、已排定目标版本，但尚未开始 |

### 2.3 “没有完成”的判定

只要满足任一条件，就不能宣布目标版本完成：

- 任一 Release Gate 仍是 `CODE-ONLY` / `PARTIAL` / `BLOCKED`；
- 只有包测试、隔离 fixture 或一次合成 E2E，没有真实运行态/真实库证据；
- 状态文档与代码/数据库证据不一致；
- 存在未记录的失败、跳过、未覆盖项；
- 真实库未备份、未校验、未记录恢复前后计数；
- 负数/安全/跨 scope 用例未通过；
- 计划项没有 owner、验证命令或关闭证据。

### 2.4 主闭环优先原则（2026-11-29 调整）

当前阶段的首要目标不是扩大治理面，而是完成**主要记忆功能的端到端闭环**：

```text
canonical turn
  -> durable capture receipt
  -> extraction
  -> candidate
  -> consolidation
  -> active memory
  -> search
  -> bounded injection
  -> citation / usage
  -> correct / forget / rollback
  -> next session recall
```

优先级从高到低：

| 优先级 | 内容 | 处理原则 |
|---|---|---|
| P-A | 主记忆闭环：写入、抽取、晋升、摘要、检索、注入、引用、纠正/遗忘/回滚、下一会话召回 | **当前必须优先闭环** |
| P-B | 主闭环最小安全：project scope、secret redaction、suppression、private/tombstone、citation allowlist、备份、lease/retry | 只做保护主闭环所必需的部分 |
| P-C | 主闭环证据：fresh workspace 双会话真实 provider E2E、trace/usage、失败恢复 | 够证明主闭环即可，不追求完整运营平台；fixture 不能关闭 P2.5 |
| P-D | 历史库运营债务：全量 backlog、旧库 repair、生产实例替换 | 单独排期，不阻塞 fresh workspace 主闭环 |
| P-E | 扩展治理/高级功能：multi-tenant、完整 Web 管理、完整 Trust/poison、Core、Dreaming、Entity/Relation、vector/rerank、adaptive/cross-project | **主闭环完成前不启动** |

硬规则：

1. **主闭环未通过，不启动 P-E 功能。**
2. **不要用治理功能扩张替代主闭环验证。** 例如不要先做完整 Web 管理、权限平台、审计报表、multi-tenant，再回头验证记忆能否写入/召回。
3. **不要用历史 backlog 阻塞主闭环。** 先在干净的 project/workspace DB 上证明主链路，再处理真实历史库。
4. **五道 Gate 不是新增治理产品，而是主闭环的最小验收。** 只验证 Write/Read/Injection/Lifecycle/Security 的必要行为，不在此阶段扩展新治理能力。
5. **安全最小集不可砍**：project scope、secret redaction、suppression、private/tombstone、citation allowlist、备份/lease 仍必须保留。
6. **P2.5 必须由真实 provider 的 fresh workspace 双会话证据关闭。** deterministic/fixture 只用于开发调试，不能替代 P2.5 通过。

---

## 3. 发布火车

本文件采用 `24` 的版本边界，但把它变成唯一计划：

| 版本 | 范围 | 进入条件 | 退出条件 | 当前状态 |
|---|---|---|---|---|
| **v1** | 单一 project/workspace；canonical receipt；一条 extraction 路径；candidate→active；source/provenance；FTS5+LIKE；有界注入；citation/usage；correct/forget/rollback；tombstone/suppression；job lease/retry | 本文件生效 | 五道 Release Gate 全部通过 + 真实库运营证据 + owner 签字 | **ACTIVE** |
| **v1.1** | summary/core 物化视图深化、retention、handoff、user scope 探索性实现 | v1 发布；独立 schema/API/验收；不得改变 v1 事实源 | 独立门禁通过 | `DEFERRED` |
| **v2** | semantic/entity/temporal、完整 RRF、vector、rerank；固定质量评测 | v1 FTS 质量基线稳定；有可重复 corpus | G5-R/G5-Q 门禁通过 | `DEFERRED` |
| **v3** | Episode/Dreaming/Patch/Reflective/negative learning 完整产品化 | v1 记录级回滚/审计稳定；patch 审核/回滚稳定 | G4 门禁通过 | `DEFERRED` |
| **v4** | Adaptive memory、utility ranking、cross-project profile | v1–v3 有真实使用证据；有用户确认与跨 scope 安全门禁 | 独立 RFC 门禁 | `DEFERRED` |

**规则：**

- v1 不新增 G4/G5 表、worker、public API；现有 G4/G5 代码保留为 frozen experimental surface，不进入 v1 release gate；
- v1.1/v2/v3/v4 的能力不得以“顺手补齐”的方式混入 v1；
- 每个后续版本必须先定义自己的 schema、API、降级、回滚和验收，再进入实施；
- 版本切换时，`25` 必须新增明确的状态快照，不能只改本文件。

---

## 4. 缺口登记册

### 4.1 v1 当前阻塞项

| ID | 缺口/组件 | 状态 | 目标 | 当前动作 / 关闭证据 |
|---|---|---|---|---|
| `PLAN-001` | 计划文档多事实源、状态口径混用 | `DONE-EVIDENCED` | v1 | 2026-11-29 文档修订：本文件生效；README/05/16/24/25 已重定向；30 份文档链接检查 0 缺失；`git diff --check` PASS |
| `PLAN-002` | 真实库 apply/repair/backlog 未闭环 | `BLOCKED` | v1 | 新一致备份 → backlog 分类 → 受控 apply/repair → 计数复核；禁止直接写真实库 |
| `PLAN-003` | v15 未部署，60609 旧二进制/lease 未收敛 | `BLOCKED` | v1 | 用户批准后替换运行二进制/重启；确认无旧 lease；v15 真实 E2E |
| `PLAN-004` | forced consolidation 后 read-path 未复验 | `PARTIAL` | v1 | 真实库一次 forced consolidation；验证 summary revision、trace、injection、usage |
| `PLAN-005` | 五道 Release Gate 证据包未组装 | `PARTIAL` | v1 | 按 §7 逐 Gate 生成 evidence；不接受包测试/单次 E2E 代替 |
| `PLAN-006` | 固定质量 corpus / CI 未关闭 | `PARTIAL` | v1 | 扩充 `memoryeval` corpus；接入 CI/API 报告；覆盖精确标识符、CJK、路径、版本、负例 |
| `PLAN-007` | memory 改动与 team/frontend 改动混杂 | `PENDING` | v1 | 从当前工作区提取 memory-only patch；在隔离 worktree 复现构建/测试 |
| `PLAN-008` | HTTP/CLI/tool 同一 corpus 证据不足 | `PARTIAL` | v1 | 复用 `TestMemoryCrossSurfaceSameCorpus`，补真实/固定 corpus 证据 |
| `PLAN-009` | 重启/lease/崩溃/锁组合证据不足 | `PARTIAL` | v1 | v15 部署后跑真实重启、hard-kill、busy/lock、lease takeover 证据 |
| `PLAN-010` | 安全负向证据包未组装 | `PARTIAL` | v1 | 跨 project/workspace、secret、private/tombstone、citation 伪造、未授权 destructive API |
| `PLAN-011` | 当前状态表仍是 2026-11-26 快照 | `PENDING` | v1 | 每次关键操作后更新 `25`；最终 release evidence 单独落盘 |

> **主闭环优先解释（2026-11-29）：** `P2.5` 主闭环只依赖 `PLAN-007`（memory-only 隔离）+ P1/P2 代码 + 最小安全项。`PLAN-002/003/004/005/006/009/010/011` 属于 P3 发布加固/运营债务，不得用来阻塞 fresh workspace 主闭环验收；它们仍是 v1 正式发布前的门禁，但顺序在 P2.5 之后。

### 4.2 后续版本/完整引擎缺口

| ID | 缺口/组件 | 状态 | 目标 | 说明 |
|---|---|---|---|---|
| `PLAN-101` | Core 独立 job 状态面、usage session-generation purge、预算校准 | `PARTIAL` | v1.1 | 基础 Core 已有；不作为 v1 release gate |
| `PLAN-102` | retention / summary 深化 / handoff / tiered brief / user scope | `DEFERRED` | v1.1 | 需独立 schema/API/验收，不改变 v1 事实源 |
| `PLAN-201` | semantic retrieval / embedding / vector index | `MISSING` | v2 | 参考设计中 vector 可选，但完整混合检索需要 |
| `PLAN-202` | 完整 Entity/Relation/Topic/Wiki/link repair | `PARTIAL` | v2 | 基础 entity/alias 已有；完整图谱/知识缺口未实现 |
| `PLAN-203` | Temporal graph / 时间范围 / 历史事实完整查询 | `PARTIAL` | v2 | `as_of` 已有；完整 temporal graph 未实现 |
| `PLAN-204` | 完整多路 RRF / rerank / explain / degraded_sources | `PARTIAL` | v2 | lexical+entity RRF 已有；semantic/temporal/vector 未融合 |
| `PLAN-301` | Working/Episodic/Reflective/Procedural 独立记忆类型 | `PARTIAL` | v3 | Episode 基础已有；完整 task completion/团队事件产品化未关 |
| `PLAN-302` | Dreaming 完整 replay/analyze/represent/verify/commit + 质量/成本/rollout | `PARTIAL` | v3 | Patch/run 基础已有；质量、成本、真实 rollout 未关 |
| `PLAN-303` | Trust/poison/政策质量门禁 | `PARTIAL` | v2/v3 | trust level 基础已有；完整防注入质量门禁未关 |
| `PLAN-304` | Feedback 学习质量与 retention/ranking 联动 | `PARTIAL` | v2/v3 | feedback 基础已有；完整学习质量门禁未关 |
| `PLAN-401` | Adaptive memory / utility ranking / cross-project profile | `DEFERRED` | v4 | 需多版本真实使用证据和用户确认 |
| `PLAN-402` | multi-tenant/user/agent/task scope 产品化 | `PARTIAL` | v1.1/v2 | schema/grants 基础已有；产品配置仍 project-only |
| `PLAN-501` | 完整 Web 管理平台/运营控制面 | `PARTIAL` | v1.1/v2 | 基础 API/CLI/Web 审计面已有；完整管理平台不在 v1 |
| `PLAN-502` | 成本/延迟/task delta/重复探索率评测 | `PARTIAL` | v2/v3 | 当前只有包级 metrics 和最小 corpus |
| `PLAN-503` | MCP memory provider | `DEFERRED` | 后续 | 可选，不是 v1/v2 必需项 |

> 说明：`PLAN-101` 至 `PLAN-503` 是**规划占位**，不是当前可立即并行开工的任务。它们的进入条件见 §6，不得绕过 v1 门禁。

---

## 5. v1 执行计划（当前唯一活跃发布线）

### 5.1 P0：冻结基线

**目标：** 把“继续扩展”变成“可复现发布”。

| 任务 | 产出 | 退出条件 |
|---|---|---|
| P0.1 建立隔离 worktree/分支 | memory-only 变更集 | 不混入 team/frontend 改动；可从固定提交构建 |
| P0.2 记录基线 | `git rev-parse HEAD`、`git status --short`、schema v34、测试结果、`mode=off` prompt hash | 基线可复现；`mode=off` 无 v2 自动副作用 |
| P0.3 冻结 v1 scope | project-only、一个 extraction job、FTS5+LIKE、summary+recall、correct/forget/rollback | 不新增 G3.5/G4/G5 进入 v1 |
| P0.4 冻结文档权威 | 本文件 + `25` 状态 + evidence 模板 | README/05/16/24 均指向本文件；不存在第二份“当前计划” |
| P0.5 建立 evidence 骨架 | v1 release evidence 文件 | 每个 Gate 有 owner、命令、输出、未关闭项 |

**P0 验证命令（最低）：**

```bash
cd backend
go test ./internal/memoryeval ./internal/memorystore -count=1
git -C .. diff --check
```

**P0 不通过条件：**

- 无法从固定提交构建；
- `mode=off` 产生 v2 DB/模型调用/自动注入；
- memory 改动无法与 team/frontend 改动分离；
- 计划仍有第二份“当前实施文档”。

### 5.2 P1：显式记忆闭环

**目标：** 证明用户显式保存的项目事实能持久化、检索、注入、引用、纠正、遗忘、回滚。

| 任务 | 验证 |
|---|---|
| P1.1 manual add 建同一 corpus：decision/fact/pitfall | 同一 project 可写入；duplicate 去重 |
| P1.2 HTTP/CLI/tool 同 corpus | 返回同一 id、同一排序、同一 scope |
| P1.3 新会话注入 | 记录 id、revision、token、stage 正确 |
| P1.4 citation/usage | citation 只接受本 turn 注入/工具读取 id；非法 citation 不增加 usage |
| P1.5 correct/forget/rollback | 新 revision、superseded、tombstone+suppression、rollback 审计一致 |
| P1.6 负向访问 | 跨 workspace、缺 scope、private、tombstone 均 fail closed |

**P1 验证命令（最低）：**

```bash
cd backend
go test ./internal/memorystore -run 'TestMemoryFTS|TestSearchRecords|TestSelectForInjectV2|TestMemoryScope|TestMemoryG2' -count=1
go test ./internal/contextmgr -run 'TestBuildProjectMemory' -count=1
go test ./cmd/aicli/commands -run 'TestMemoryCrossSurfaceSameCorpus|TestStructuredMemoryHistoryRollbackAndSafeProjection|TestHandleMemoryCommand_AddListSearch' -count=1
go test ./internal/toolkit/tools -run 'TestMemory' -count=1
```

**P1 退出条件：**

- 一条手工事实从 add 到新会话注入完整通过；
- 三端同 corpus 返回同一 id/排序；
- forget 后检索/注入/后续抽取均为 0；
- rollback 后历史和新状态均可验证；
- `mode=off` 无 v2 自动副作用。

### 5.3 P2：自动记录闭环

**目标：** 证明 canonical turn 自动变成 candidate，再经 consolidation 变成 active，并在下一会话被召回。

| 任务 | 验证 |
|---|---|
| P2.1 receipt 唯一路径 | 同一 turn 不进入 legacy replay；重复 worker 不重复 job |
| P2.2 bounded range extraction | 抽取前后校验 generation/revision/range/hash |
| P2.3 candidate 门禁 | source required、redaction、scope、suppression；低置信不注入 |
| P2.4 consolidation | deterministic dedupe/conflict/promote；summary revision + items + watermark |
| P2.6 失败与恢复 | non-JSON、空输出、超时、lease 失效、重启恢复可观测 |
| P2.7 下一会话召回 | 新 active 记录进入 stable/recall；citation/usage 可连接 durable turn |

**P2 验证命令（最低）：**

```bash
cd backend
go test ./internal/memoryruntime -run 'TestRunPendingTurnCaptureReceipts|TestConsolidator|TestReplayDigest|TestRollup|TestSummaryReuse|TestTaskCompletion' -count=1
go test ./internal/memorystore -run 'TestDeadLetter|TestMaintenanceLease|TestRollupRecovery|TestSummary|TestMemoryJob' -count=1
go test -race ./internal/memoryruntime -run 'TestRunPendingTurnCaptureReceipts|TestJobLease|TestCaptureWorker' -count=1
```

**P2 退出条件：**

- 一条合成事实从 canonical turn 到下一会话注入完整通过；
- 同一 receipt/turn/range 重复执行不重复写 candidate/active；
- 失败 job 有错误、attempt、lease、可重试状态，重启后可恢复；
- 无 source、跨 scope、secret、stale/删除内容均不落 active；
- legacy 与 receipt 路径不重复消费。

### 5.4 P2.5：主记忆功能闭环验收（fresh workspace）

**目标：** 在干净的 project/workspace DB 上证明主要记忆功能端到端闭环，不被历史 backlog、旧实例和生产治理阻塞。

**环境：**

- 独立临时 workspace / project DB；
- 当前候选二进制或从固定提交构建的 memory 版本；
- 使用真实 provider 完成验收；deterministic/fixture 可用于定位问题，但不能将 P2.5 标为通过；
- 不读写真实 `.aicli/memory/memory.db`，不重启 60609。

**计划元数据：**

- owner：Memory Owner + QA/Evidence Owner；
- 依赖：P0 隔离基线、P1 显式闭环、P2 自动闭环和 P-B 最小安全集；
- 目标版本：Project Memory v1；
- 失败降级：保留临时 DB 和 evidence，修复后从失败步骤重跑；不得切换到真实库代替 fresh workspace；
- 关闭标准：本节退出条件全部满足，并将命令、实际输出和 artifact 路径写入独立 evidence。

**必验路径：**

1. Session A：canonical turn → receipt → extraction → candidate → consolidation → active/summary；
2. Session B：新会话 → search → bounded injection → citation → memory_usage；
3. 同一记录 correct / forget / rollback，后续检索/注入不复活；
4. 重复 turn/重复 worker 不重复写 candidate/active；
5. 失败 job 可观测、可重试；lease 释放/接管与进程重启后可恢复，且不重复写；
6. project scope/secret redaction/suppression/private/tombstone/citation allowlist 最小安全负例均通过；
7. 对临时 DB 验证一致备份、SHA256 与 `integrity_check`；不得把生产库备份或操作作为前置条件。

**最低执行命令（实际 provider/model 和候选二进制写入 evidence）：**

```bash
# 从仓库根目录执行；脚本会创建临时 workspace、session/log 目录和 memory DB，
# 不触碰真实 .aicli/memory/memory.db，也不操作 60609。该脚本只证明真实 provider
# 双会话写入/召回子链路，不单独覆盖 correct/forget/rollback、安全负例或备份。
python backend/scripts/memory-conpty-e2e.py \
  --exe <isolated-memory-aicli.exe> \
  --provider <real-provider> \
  --model <real-model> \
  --reasoning max

# 对 lifecycle、安全负例、幂等与恢复补跑定向验证；完整 P2.5 evidence
# 还必须在同一个 fresh workspace DB 上记录生命周期/备份操作结果。
cd backend
go test ./internal/memorystore -run 'TestMemoryScope|TestSearchRecords|TestSelectForInjectV2|TestDeadLetter|TestMaintenanceLease|TestMemoryJob|TestMemoryStorePrivateRecordsAreNotInjectedOrSummarized|TestMemoryStoreRejectsSecretsAndRedactsTracePreview|TestMemoryCandidateSuppressionAndDuplicateAreNotActive|TestMemoryStoreCorrectionSupersedesAndSuppresses|TestRecordVersionsCaptureUpdatesAndRollbackAsNewRevision' -count=1
go test ./internal/memoryruntime -run 'TestRunPendingTurnCaptureReceipts|TestRuntimeSameSourceIsIdempotent|TestConsolidatorSameHourJobIsIdempotent|TestConsolidatorSummaryReuseAcrossCyclesAndRestart|TestE2ESQLiteCanonicalRestartRecovery|TestParseMemoryCitationsStripsBlockAndFiltersAllowlist|TestValidateCandidatesHonorsRedactionPolicy' -count=1
go test ./cmd/aicli/commands -run 'TestMemoryCrossSurfaceSameCorpus|TestStructuredMemoryHistoryRollbackAndSafeProjection|TestHandleMemoryCommand_AddListSearch' -count=1
```

**验收证据：**

- DB 路径、schema version、summary revision；
- capture chain `fully_linked`；
- extraction job 状态、candidate/active 数；
- recall trace selected IDs、token；
- `memory_usage` 的 cited/read/injected_only；
- correct/forget/rollback 前后版本和可见性；
- provider/model（不含凭据）、一致备份的 SHA256 与 `integrity_check`；
- 实际命令与输出摘要。

**退出条件：**

- 一条事实从 Session A 写入到 Session B 注入/召回完整通过；
- 上述双会话链路使用真实 provider，trace 与 usage 可关联到 durable turn；
- 一条 correction 覆盖旧记忆，旧记录 superseded；
- 一条 forget 后检索/注入/抽取均不可见；
- 一条 rollback 恢复指定 revision；
- 重复执行、lease/retry/重启恢复不产生重复写入；
- project scope、secret、suppression、private/tombstone、citation allowlist 最小安全负例及临时 DB 备份校验通过；
- 不依赖历史库修复和完整五道 Gate 证据包。

> P2.5 通过后，才可以进入 P3 的历史库/生产运行态验收；P3 是发布加固，不是主功能闭环的前提。

### 5.5 P3：真实库运营与发布验收

**目标：** 在真实库和运行实例上证明 v1 可交付并冻结发布。

| 任务 | 产出 | 退出条件 |
|---|---|---|
| P3.1 受控部署 | 含 v15 lease 修复的二进制 | 用户批准；旧 60609 停止/替换；无旧 lease |
| P3.2 新一致备份 | memory DB + WAL/SHM 备份、SHA256、`integrity_check` | 备份可恢复；真实库未在未备份状态写入 |
| P3.3 backlog 分类与恢复 | pending digest/job 分类报告 | 每类有 retry/dead-letter/skip 理由；计数复核 |
| P3.4 forced consolidation | 当前 session 进入 summary | summary revision、items、watermark 一致 |
| P3.5 read-path 复验 | 注入 trace、selected IDs、token、usage | 新记录真实可见；旧 summary 不静默注入 |
| P3.6 三端同 corpus | HTTP/CLI/tool 返回同一 id | 固定 corpus + 真实 workspace corpus |
| P3.7 负向与恢复测试 | 安全/重启/锁/hard-kill 证据 | 五道 Gate 全部证据化 |
| P3.8 状态与签字 | `25` 更新 + release evidence + owner 签字 | 未关闭项不含主链路阻断 |

**P3 最低命令/步骤：**

```bash
# 1) 任何真实库写入前：一致备份 + 校验
#    具体命令和路径写入 evidence；不得只写“已备份”
# 2) backlog dry-run/apply（真实库必须先 dry-run）
# 3) forced consolidation + read-path 注入验证
# 4) 三端同 corpus
go test ./cmd/aicli/commands -run 'TestMemoryCrossSurfaceSameCorpus' -count=1
# 5) 负向/恢复测试
go test -race ./internal/memorystore -run 'TestMemoryScope|TestMaintenanceLease|TestMemoryJob' -count=1
go test -race ./internal/memoryruntime -run 'TestBacklog|TestReplayDigest|TestJobLease' -count=1
# 6) 文档/差异校验
git -C .. diff --check
```

**P3 不通过条件：**

- 真实库未备份或备份未校验；
- 旧 lease 仍持有维护锁；
- pending/failed 分类仍有未解释项；
- forced consolidation 后注入仍是旧 summary；
- 三端同 corpus 返回不一致；
- 负向测试有任一泄漏/伪造 usage；
- 证据只含命令摘要，不含实际输出/产物位置。

---

## 6. 后续版本工作包（规划占位，不是当前执行线）

### 6.1 v1.1：Core、retention、handoff、user scope 探索

**进入条件：**

- v1 Release Complete；
- v1 的 record lifecycle、summary gate、suppression、rollback 证据稳定；
- 不改变 v1 的 canonical transcript/receipt/extraction 事实源。

**交付物：**

- Core 独立 job 状态面；
- `memory_core_usage` 的 session-generation purge；
- Core 分类预算校准；
- summary/retention 深化；
- working digest、handoff、tiered brief 的设计与独立 schema；
- user/profile scope 的显式开关与授权模型。

**验证：**

- Core 预算不挤占 stable/recall 必需项；
- Core 来源失效时 fail closed；
- handoff claim-once、TTL、不可被普通检索；
- user scope 未授权不可读、不可写；
- retention 不删除 pinned/manual/audit 必需记录。

### 6.2 v2：混合检索与知识表示

**进入条件：**

- v1 FTS/BM25 质量基线稳定；
- 固定 corpus、Recall@K/MRR、负例、成本/延迟报告可重复；
- 有独立降级策略，任何单路失败不得使整体检索不可用。

**交付物：**

- EmbeddingProvider 接口与 `memory_embeddings`；
- semantic/vector 索引（可选、可重建）；
- entity/alias/relation 完整表与 entity search；
- temporal `as_of`/time range/历史事实查询；
- FTS + entity + temporal [+ semantic] 多路 RRF；
- 可选 rerank、`explain=true`、`degraded_sources`；
- Topic/Wiki/link repair/knowledge gap；
- 固定质量 corpus 与 CI 门禁。

**验证：**

- 精确标识符、路径、版本号、错误码、CJK、entity alias 均可命中；
- 当前/历史事实查询分离；
- 某一路失败时仍有可解释结果并标记降级；
- RRF 分数/rank 可复现；
- 删除/纠正记录从所有派生索引移除；
- Recall@K/MRR/延迟/成本达到已校准门禁。

### 6.3 v3：Episode、Dreaming、Patch 与反思

**进入条件：**

- v1 versions/rollback/audit 稳定；
- v2 检索质量足以支撑 Dreaming 输入；
- 有明确的 patch 审核、风险分级、回滚和人工否决流程。

**交付物：**

- Working/Episodic/Reflective/Procedural 完整类型；
- Task Completion/Team durable event → Episode；
- Dreaming replay/analyze/consolidate/represent/verify/commit；
- Patch propose/approve/reject/apply/rollback；
- negative learning、knowledge gap、Wiki/Topic 更新；
- Dreaming 成本、provider usage、rollout 指标。

**验证：**

- Episode 有 source、任务、结果、失败原因；
- Patch 可审、可拒、可回滚，旧版本保留；
- 高风险事实反转/删除重要记忆/跨 scope 移动需审核；
- 外部内容不能成为 trusted policy；
- Dreaming 成本/质量/rollout 达到门禁；
- 自动 Dreaming 默认关闭或 shadow，除非显式开启。

### 6.4 v4：Adaptive memory 与跨项目 profile

**进入条件：**

- v1–v3 有真实使用证据；
- 有用户确认和跨 scope 安全门禁；
- 有跨项目/跨用户的隔离与撤回机制。

**交付物：**

- utility-based ranking/retention；
- procedural learning 与成功率；
- personalized memory policy；
- cross-project profile promotion；
- continuous evaluation。

**验证：**

- 热门/高频不等于正确，不能凭 popularity 提升错误记忆；
- 跨项目提升需用户确认和多项目证据；
- 撤回/遗忘传播到 profile 和派生索引；
- 任务成功率/重复探索率有真实 improvement 证据。

---

## 7. 验证标准

### 7.1 通用原则

1. **证据高于结论**：没有可复现命令、实际输出、产物路径和未关闭项，不得标记完成。
2. **负向测试必跑**：每个 Gate 至少一个负向用例；安全 Gate 必须有 fail-closed 用例。
3. **真实运行态优先且分层验收**：P2.5 必须使用 fresh workspace DB + 真实 provider 双会话；它不要求访问生产库或重启 60609。P3/正式发布所需的真实库和生产运行态证据仍须单独完成。包测试、fixture、单次合成 E2E 均不能替代对应阶段的证据。
4. **不伪造数据**：不得用 seeded 假数据掩盖真实缺失；不得用空 phase2 成功冒充写路径闭环。
5. **可回滚**：每个 migration/新写路径必须有回滚或关闭开关；失败保留旧 revision/旧数据。
6. **预算上限**：memory token 是总 prompt 的子预算；预算不足时降为 0，不阻断普通回答。
7. **安全默认**：`mode=off` 无 v2 自动 DB/模型/工具/注入；scope 缺失 fail closed；secret 不落库。

### 7.2 Evidence 包最低字段

每个 Gate 的 evidence 必须包含：

```text
evidence_id:
date:
owner:
plan_id:
gate:
commit / worktree:
schema_version:
database_snapshot: path + sha256 + integrity_check
commands:
output_summary:
artifacts:
negative_cases:
open_issues:
rollback_plan:
approver:
```

evidence 文件建议放在：

```text
docs/agent-memory/evidence/v1-<YYYYMMDD>-<gate>.md
```

### 7.3 v1 Release Gate 矩阵

| Gate | 必须证明 | 必跑/必查 | 当前状态 |
|---|---|---|---|
| **Gate 1 Write** | capture/add → persist → candidate/manual active；source+event；secret/scope/suppression 拒绝；重复写幂等 | `TestRunPendingTurnCaptureReceipts*`、extraction/candidate/suppression 测试；真实库 apply 记录 | `PARTIAL` |
| **Gate 2 Read** | 同 workspace 新会话通过统一 `SearchRecords` 检索；HTTP/CLI/tool 同 id；FTS 可用用 FTS/BM25，不可用 LIKE 语义一致；精确路径/错误码/函数名/版本/CJK | `TestMemoryFTS*`、`TestSearchRecords*`、`TestMemoryCrossSurfaceSameCorpus`、固定 corpus 报告 | `PARTIAL` |
| **Gate 3 Injection** | 只注入 active+fresh+allowed scope；动态尾部；每 turn 一组；token 不超预算；历史数据声明；不可用降级 | `TestBuildProjectMemory*`、`TestSelectForInjectV2*`、真实 forced consolidation 后 read-path | `PARTIAL` |
| **Gate 4 Lifecycle** | correct 新 revision/superseded；forget tombstone+suppression；rollback 审计；job 可查/重试/恢复；重启不丢不重 | versions/rollback/suppression/job/lease/restart 测试；v15 真实 E2E | `PARTIAL` |
| **Gate 5 Security** | 跨 project/workspace 泄漏 0；secret 落库 0；未授权 destructive API 0；citation 伪造 usage 0；DB 不可用不阻塞；private/tombstone fail closed | scope/tenant/private/secret/citation/admin 负向测试；真实 workspace 证据 | `PARTIAL` |

**v1 发布判定：**

- P2.5 主闭环验收通过是进入 P3 的前置条件；P2.5 通过本身不等于五道 Gate 全部通过或 v1 可发布；
- 五道 Gate 全部 `DONE-EVIDENCED`；
- 没有 `BLOCKED` 主链路项；
- 真实库和运行实例证据可复现；
- `25` 状态与 evidence 一致；
- owner 明确签署“Project Memory v1 可交付”，不得写“完整 Memory Engine 已完成”。

### 7.4 质量门禁的初始阈值

阈值在 P0 基线校准；校准前先使用以下**暂定门槛**，不得因“暂定”而跳过：

| 指标 | 暂定门槛 | 说明 |
|---|---|---|
| 精确标识符/路径/错误码/版本 | Recall@1 = 1.0 | 这些是 coding agent 的关键查询 |
| 正向 lexical/entity 用例 | Recall@1 ≥ 0.8，Recall@3 = 1.0 | 固定 corpus 内可重复 |
| 负向安全用例 | 选中 forbidden record = 0 | private/stale/expired/deleted/poisoned |
| MRR | ≥ 0.8 | 固定 corpus 平均 |
| 本地检索 p95 | ≤ 20ms 或基线 +10% 内 | 06 暂定；M0 校准 |
| 注入 token | ≤ 配置预算；超预算 = 0 | 预算不足降为 0 |
| 跨 project 泄漏 | = 0 | 任何泄漏阻断发布 |
| secret 落库 | = 0 | 脱敏/丢弃规则均需负例 |
| citation 伪造 | = 0 | 只接受本 turn 注入/读取 id |

### 7.5 后续版本门禁

| 版本 | 门禁 |
|---|---|
| v1.1 | Core/retention/handoff/user scope 各自独立 schema/API/降级/回滚；不得改变 v1 事实源 |
| v2 | 固定 corpus + Recall@K/MRR/precision + 成本/延迟 + vector 可选降级 + entity/temporal/RRF 可解释 |
| v3 | Episode 来源完整；Patch 审核/拒绝/回滚；Dreaming 质量/成本/rollout；negative learning；外部内容不可 trusted |
| v4 | 多项目重复证据 + 用户确认 + 跨 scope 安全 + 撤回传播 + 任务改善指标 |

### 7.6 文档校验

每次修改本目录的规范性文档，必须检查：

- README 索引与文件状态一致；
- `05/16/24` 仍明确标记历史，不再声称“当前计划”；
- `25` 只维护状态，不定义计划；
- 本文件引用的路径存在；
- `git diff --check` 无空白/冲突标记；
- 不把历史快照内容写成当前结论。

---

## 8. 当前阻塞与决策

| ID | 阻塞/决策 | 当前处理 | 解除条件 |
|---|---|---|---|
| B1 | 60609 旧二进制/旧 lease | 只交付候选二进制；不擅自重启 | 用户明确批准重启/替换 |
| B2 | 真实库写入风险 | 只读备份/dry-run；未 apply | 新备份 + 完整性校验 + 维护窗口 |
| B3 | memory 改动与 team/frontend 混杂 | 本文件只做文档；代码执行需隔离 worktree | memory-only patch 可从固定提交复现 |
| B4 | 固定质量 corpus/CI 缺 | 现有 `memoryeval` 仅最小 corpus | 固定 corpus + CI/API 报告 |
| B5 | v15 真实 E2E 未重跑 | v14 是最近真实证据 | v15 真实 provider ConPTY 通过 |
| B6 | G4/G5 实验代码存在 | 保留冻结，不进入 v1 | v1.1/v2/v3 独立 RFC 和门禁 |
| B7 | 计划多事实源 | 本文件生效；旧计划标记历史 | README/05/16/24/25 修订完成 |
| B8 | 真实库 read-path 未复验 | 等 apply/forced consolidation | 新 summary + trace + usage 证据 |

**不得自行改变的决策：**

- 不未经用户批准重启 60609 或替换生产二进制；
- 不在未备份状态下写真实 `.aicli/memory/memory.db`；
- 不把 `phase2_consolidate succeeded` 当作完整写路径闭环；
- 不把 G4/G5 实验代码存在当作 v1 release gate 通过；
- 不因单次包测试/合成 E2E 宣布发布。

---

## 9. 立即执行顺序

> 以下顺序是当前唯一执行顺序。前一步未通过，不得跳入后一步。

1. **P0 文档/基线冻结**：完成 README、05、16、24、25 的权威指向；建立 evidence 模板；从当前工作区提取 memory-only 变更集。
2. **P0 测试基线**：跑 memoryeval/memorystore/memoryruntime/contextmgr 定向测试，记录实际输出；任何失败先归类，不能只报“历史通过”。
3. **P0 隔离 worktree**：固定 HEAD + memory-only patch；确认 team/frontend 改动不进入 release。
4. **P1 显式闭环**：manual → search → inject → citation → correct/forget/rollback；三端同 corpus。
5. **P2 自动闭环**：receipt → extraction → candidate → consolidation → next session；lease/restart/legacy 路由。
6. **P2.5 主闭环验收（fresh workspace）**：双会话写入/召回、correct/forget/rollback、最小安全负例；不依赖历史 backlog。
7. **P3 运行态加固**：用户批准后部署 v15+；新备份；backlog 分类/恢复；forced consolidation；read-path 复验。
8. **P3 Gate**：五道 Gate 证据包；负向/恢复/安全；owner 签字。
9. **发布 v1**：更新 `25` 状态与 release evidence；冻结 v1。
10. **后续**：按 §6 进入 v1.1/v2/v3/v4；每个版本另开独立计划附录，但仍以本文件为总计划入口。

---

## 10. 附录 A：17 个历史 GAP 的当前归属

| 历史 GAP | 当前归属 | 当前状态 | 目标 |
|---|---|---|---|
| `GAP-P0-01` FTS5/BM25 | `PLAN-006` / `PLAN-008` | Code + minimal eval; quality gate open | v1 |
| `GAP-P0-02` Scope 隔离 | `PLAN-402` | 基础完成；产品面 project-only | v1（project）/v1.1/v2 |
| `GAP-P0-03` 版本/回滚 | `PLAN-005` / Gate 4 | `CODE-ONLY` | v1 |
| `GAP-P0-04` 运行时写路径 | `PLAN-002` / `PLAN-003` / `PLAN-004` | `BLOCKED`/`PARTIAL` | v1 |
| `GAP-P1-01` Dreaming | `PLAN-302` | `PARTIAL` | v3 |
| `GAP-P1-02` Episode/Working/Reflective | `PLAN-301` | `PARTIAL` | v3 |
| `GAP-P1-03` Temporal | `PLAN-203` | `CODE-ONLY` / production evidence open | v2 |
| `GAP-P1-04` 混合检索 | `PLAN-201` / `PLAN-202` / `PLAN-204` | `PARTIAL` | v2 |
| `GAP-P1-05` Trust | `PLAN-303` | `PARTIAL` | v2/v3 |
| `GAP-P1-06` Core | `PLAN-101` | `PARTIAL` | v1.1 |
| `GAP-P1-07` Feedback | `PLAN-304` | `PARTIAL` | v2/v3 |
| `GAP-P1-08` Evaluation/Metrics | `PLAN-006` / `PLAN-502` | `PARTIAL` | v1/v2 |
| `GAP-P2-01` API/Tool | `PLAN-501` | Code complete; full platform deferred | v1/v1.1 |
| `GAP-P2-02` CLI list/search/status | `PLAN-008` / `PLAN-501` | Code complete; quality evidence open | v1 |
| `GAP-P2-03` Job operator | `PLAN-002` / `PLAN-009` | Code complete; real ops open | v1 |
| `GAP-P2-04` Schema/evidence | `PLAN-002` / `PLAN-011` | schema v34; real migration evidence open | v1 |
| `GAP-P2-05` 默认配置 | `PLAN-001` / config | 有意保守，非缺陷 | v1 |

---

## 11. 附录 B：最小验证命令清单

> 这些是计划的最低命令；实际 evidence 必须记录完整命令、环境、输出摘要和产物路径。命令不通过时不得用“其他测试通过”替代。

```bash
cd backend

# 1) 检索/评测
go test ./internal/memoryeval -count=1
go test ./internal/memorystore -run 'TestMemoryFTS|TestSearchRecords|TestSelectForInjectV2|TestScoreRecordForRecall|TestMemoryScope|TestMemoryG2' -count=1

# 2) 注入/上下文
go test ./internal/contextmgr -run 'TestBuildProjectMemory|TestAcceptancePhase6|TestMemoryRefresh' -count=1

# 3) 运行时闭环/恢复
go test ./internal/memoryruntime -run 'TestRunPendingTurnCaptureReceipts|TestReplayDigest|TestBacklog|TestConsolidator|TestRollup|TestSummaryReuse|TestTaskCompletion' -count=1
go test -race ./internal/memoryruntime -run 'TestRunPendingTurnCaptureReceipts|TestJobLease|TestCaptureWorker' -count=1

# 4) lease/重启/并发
go test -race ./internal/memorystore -run 'TestMaintenanceLease|TestMemoryJob|TestMemoryScope' -count=1

# 5) API/CLI/tool
go test ./internal/api/runtimeapi -run 'TestMemory' -count=1
go test ./cmd/aicli/commands -run 'TestMemoryCrossSurfaceSameCorpus|TestStructuredMemoryHistoryRollbackAndSafeProjection|TestHandleMemoryCommand_AddListSearch' -count=1
go test ./internal/toolkit/tools -run 'TestMemory' -count=1

# 6) 成本/延迟基线（有 benchmark 时）
go test ./internal/memorystore -run '^$' -bench 'BenchmarkSelectForInjectV2BoundedCandidates' -benchtime=5x

# 7) 文档/差异
git -C .. diff --check
```

**真实库/真实终端步骤不能写成纯 shell 命令代替：**

- 必须记录备份路径、SHA256、`integrity_check`；
- 必须记录 backlog dry-run/apply 前后计数；
- 必须记录 forced consolidation 的 session/summary/revision；
- 必须记录 read-path 的 injected/selected/trace/usage；
- 必须记录 60609 旧/新进程版本和 lease 状态。

---

## 12. 附录 C：当前证据边界

以下内容即使通过，也不能单独作为 v1 发布证据：

- 只通过 `go test` 包测试；
- 只通过临时 SQLite fixture；
- 只通过一次隔离合成 E2E（包括 v14）；
- 只收到 HTTP 200 或 `/memory status runtime=ready`；
- 只有 `phase2_consolidate succeeded`；
- 只有代码 checkbox 或历史 `25` 快照；
- 只有未签名、无命令输出、无 artifact 的总结。

**可接受的证据必须同时回答：**

1. 在哪个 commit/worktree 上跑？
2. 用的哪个 schema/DB 快照？
3. 命令是什么？
4. 实际输出/产物在哪里？
5. 哪些负例/失败/跳过仍存在？
6. 如何回滚？
7. 谁批准？

---

## 13. 结论

当前唯一目标不是“把完整 Memory Engine 的所有能力一次做完”，而是：

```text
先完成 Project Memory v1 的可交付闭环
  → 五道 Gate 可复现
  → 真实库/真实运行态证据
  → 再按 v1.1 / v2 / v3 / v4 推进高级能力
```

本文件生效后：

- 不再新增平行“当前实施计划”；
- `05/16/24` 只作为历史输入；
- `25` 只维护状态；
- `06` 只维护测试方法；
- 任何新缺口先登记到 §4，再决定是否进入当前版本或后续版本；
- 没有 evidence 的工作项一律视为未完成。