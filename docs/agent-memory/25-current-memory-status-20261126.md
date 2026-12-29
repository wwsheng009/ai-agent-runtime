# AI Memory 当前状态总表（2026-12-28 离线复验）

2026-12-28 的[项目记忆权限、引用和回退任务验证](./evidence/20261228-memory-profile-citation-recovery.md)覆盖默认只读 recall、CLI/runtime-server/agent 边界、引用落库与可见回复剥离、启动失败与回退任务恢复。所有改动仅在隔离测试环境验证，未写 `.aicli/memory/memory.db`，未重启运行中的 60609 实例。

2026-12-27 的 [M05 工具一致性复验](./evidence/20261227-memory-routing-and-consolidation.md#m05工具定义与实际执行)覆盖新会话、运行中切换策略、恢复和工具续请求。模拟 Provider 主动请求搜索和读取时，显式授权用例成功，默认、solo、minimal、自定义拒绝及 `disable_tools` 用例均被拒绝。`/memory status` 和管理员 API 现在把当前注册与策略、最近请求的组装与序列化结果分开显示。8 个包全量和 3 个包定向回归通过。未扩大模板权限，未部署，未调用真实模型。

2026-12-27 的[M01–M04 离线验证](./evidence/20261227-memory-routing-and-consolidation.md)覆盖工作区回执隔离、只读积压诊断、候选续扫、大库摘要选材和按需交接。M04 跨会话样本中，6 次临时窗口更新没有改变长期摘要版本，续做仅选出 1 条近期交接。8 个包全量和 6 个包定向回归通过；另将 M04 边界用例连续运行 3 次，均通过。10 万条热读样本中，续做选择平均 5.230 ms，未触发 SQLite 全表扫描计数。结果仅针对工作区代码，未部署、未恢复真实积压，不替代真实模型验收。

2026-12-15 的[抽取故障修复与跨会话复验](./evidence/20261215-memory-recovery.md)覆盖 CLI 项目配置、服务端配置边界、抽取失败处理、读取时的新鲜度检查和通知过滤。新 CLI 通过真实模型双会话测试的全部 25 项检查。真实库只读快照有 1,576 条活跃记忆，294 个 v2 抽取失败任务中有 130 个 HTTP 404。恢复演练只在临时副本和合成数据上执行。常驻实例未升级，下文 11 月的版本号和统计保留为当时的记录。

> 定位：当前代码与验收状态的**唯一汇总入口**。<br>
> 计划口径：当前唯一实施计划见 [`29-memory-implementation-plan.md`](./29-memory-implementation-plan.md)；本文件只维护状态与证据，不定义实施顺序。<br>
> 优先级：主记忆功能闭环优先（`29` §2.4）；历史 backlog、生产实例替换和扩展治理不得阻塞 fresh workspace 主闭环验收。<br>
> `29` §5.4 P2.5 于 2026-11-30 在隔离工作区通过，当日未读写真实 `.aicli/memory/memory.db`，未重启 60609。真实库恢复与实例部署单独记录。<br>
> 依据：当前工作区代码、schema v34、定向 Go 测试、v16 真实 provider ConPTY 双会话 E2E、同一 fresh workspace DB 的隔离生命周期/安全/备份验证；完整路径、命令和结果见 [`evidence/v1-20261130-p25.md`](./evidence/v1-20261130-p25.md)。<br>
> 历史文件：`02/08/14/17/19/20/21/22/23` 是当时快照；`15 §4`、`15 §12.1–§12.4` 也是早期审计快照。不得直接用它们判断当前代码。

## 1. 历史发布快照基线（2026-11-29/30；部署前需重核）

> 以下基线块保留为 2026-11-29/30 P2.5 验收与候选二进制构建时的历史快照；2026-12-15、2026-12-27、2026-12-28 的后续修复均在更晚提交的工作区代码上完成离线验证，均未升级 60609 实例，也未修改真实 `.aicli/memory/memory.db`。

```text
仓库 HEAD:           e34eeddf（2026-11-29 文档修订时）
memory 改动:         大量未提交工作区代码变更（与 team/frontend 改动混合，发布前需隔离）
代码基线引用:        6949287a（2026-11-26 快照引用；当前 HEAD 已前进）
memory schema:       v34
最新候选二进制:      backend/.tmp/aicli-memory-core-20261128-v16.exe
运行中 60609:       旧二进制，未重启
真实 memory DB:      schema v34；已备份 + dry-run；未 apply/repair/写
最近真实 ConPTY:     v16（20261130-100949，25/25 PASS；P2.5 evidence）
v13/v12:             20261126-093542 / 20261126-092625 PASS；v8–v11 未逐版本复跑
v16:                 fresh workspace 双会话真实 provider E2E 通过；未部署到 60609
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
| compact memory refresh | ✅ 当前工作区 | MemoryRefresh barrier、revision-aware checkpoint invalidation、compactruntime 测试 |
| manual consolidation focus | ✅ | `RunMemoryConsolidationForWorkspace(..., sessionID)` 走 forced focus session |
| scheduled consolidation | ✅ | 周期维护使用 scheduled `Consolidator.Run`，manual 才 forced |
| maintenance lease lifecycle | ✅ code (v15) | lease 改为 per-stage 获取/续期/释放；idle 时不持有；v15 未部署 |
| recall trace / memory_usage identity | ✅ | contextmgr 优先使用 durable `TurnID`；v14 E2E 验证同 session/turn 可连接 |
| 真实库运营收敛 | 🟡 | 2026-11-26 已完成一致备份与 backlog/deadline/digest dry-run；未 apply/repair/forced consolidation |

---

## 3. 当前真实剩余缺口

### G0 运营闭环

- 真实库在 2026-11-26 快照时已是 schema v34；
- 一致备份已生成：`backend/.tmp/g0-6-20261126/memory.db` 与二次快照
  `backend/.tmp/g0-6-20261126-applyready/memory.db`，`integrity_check=ok`；
- 二次快照仍有 152 个 pending digest、12 个 pending job、136 个 failed job；
- 首轮 dry-run 分类：114 可 retry、19 需 dead-letter、151 个 digest candidate 中
  `eligible=0`；二次快照 pending digest 增至 152，replay 分类待重跑；详见 `26`；
- 副本 apply 演练已通过：deadline repair 9、1 个 invalid_json retry、1 个 auth
  dead-letter（linked digest 原子 invalidated）；
- 真实库 apply 尝试被 60609 的活动 maintenance lease 阻断（`acquired=false`），
  未产生任何写入；未执行 forced consolidation；
- apply 后只读复核显示宿主继续推进 job 状态（failed 136→137、pending 12→11），
  真实库并非静止；后续 apply 必须使用新的维护窗口快照；
- 程序重启后新 runtime 仍持有 lease（fencing token 29），并有 running
  `phase1_extract/v2`；等待 lease 的受控 apply 在获得前被取消，operator audit=0；
- extraction 结束后二次等待 3 分钟仍超时，lease 继续由 runtime/fencing 29 续期；
  未留下无人值守 apply 进程，真实库仍未写入；
- 根因已定位并修复：旧 `runMaintenance` 把 lease 包在持久 ticker loop 外，
  进程启动即永久持有；v15 改为每个 stage 获取/释放，见 `28`；
- 但运行中的 60609 仍是旧二进制，lease 仍由旧进程持有；真实 apply 要等 v15
  或后续包含 `6f75dfc9` 的构建进入运行态；
- 二次快照 summary 为 revision 7、active/fresh，但尚未证明由当前 v15 代码重新生成；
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

- v16 已完成真实 provider ConPTY 双会话 PASS（`20261130-100949`，25/25）：首会话 capture → digest → phase1/v2 → phase2 → summary，第二会话注入/召回；
- v16 第二会话验证通过：`trace_injected=1`、`selected_count=4`、`usage_same_turn=4`、`usage_by_kind={cited:1,injected_only:3}`，trace 与 usage 共享 durable turn；
- v16 的同一 fresh workspace DB 通过隔离 verifier（44/44）：correct/forget/rollback、幂等、job retry/lease takeover、store restart recovery、project scope、secret/private/tombstone、citation allowlist、复制 DB SHA256/sidecar SHA256、`PRAGMA integrity_check=ok`；
- P2.5 已按 `29` §5.4 标记 `DONE-EVIDENCED`；证据与命令见 [`evidence/v1-20261130-p25.md`](./evidence/v1-20261130-p25.md)；
- 历史真实库中已有的 `trace_*` turn_id 未回填；本次证据关闭的是 fresh workspace 新写入路径；
- P2.5 不替代固定质量 corpus、真实库 apply、forced consolidation 后 read-path 验收或 60609 运行态验收；这些属于 P3/正式发布边界；
- v14/v13/v12 的 PASS 保留为历史证据；本次 P2.5 通过也不等于 v1 release gate 或完整 Memory Engine 通过。

---

## 4. 文档优先级

| 用途 | 当前应读 |
|---|---|
| 当前代码/验收状态 | 本文件 `25` |
| 真实库备份与 dry-run | `26` |
| 代码侧 gap 5–7 验证 | `27` |
| maintenance lease 根因/修复 | `28` |
| 当前 runtime 修复细节 | `15 §12.7.8–§12.7.18` |
| 目标架构/数据契约 | `03`、`04` |
| 测试与证据 | `06`、`20/21/22/23`（仅作历史证据） |
| v1 发布范围/当前实施顺序 | `29`（范围来源可参考 `24` 历史稿） |
| 历史审查 | `02/08/14/17/19`、`15 §4/§12.1–§12.4` |

`29` 的 v1 范围仍是发布决策：G4/G5、独立 Core、扩展 scope 不进入 v1 release gate。
但“未进入 v1”不等于“代码未实现”；当前工作区已有 G4/G5 冻结/实验性代码与 API。

---

## 5. 证据与限制

- 本次状态汇总访问真实 memory DB 仅用于一致备份和只读/dry-run，未写入；
- 真实库备份 SHA256：`a8b35dc25d66d3c015ec4c8b354e741bdfe6200b87d2b738eee7674fba322862`；
- 二次快照 SHA256：`5d276133a6735d38cf1c5199bbc28e9fe2b5f85cda57d337bfa6d230d26876ee`；
- 未执行真实库 migrate/repair/reset/retry/forced consolidation；
- 未重启 60609；
- 所有结论以当前工作区代码和隔离测试为准；
- 当前工作区有大量未提交改动，HEAD 与 memory 工作区不一致；发布必须在隔离提交上复现。
- 2026-11-29 文档修订时定向包测试通过：
  - `go test ./internal/memoryeval ./internal/memorystore -count=1`：PASS（0.852s / 54.340s）；
  - `go test ./internal/memoryruntime ./internal/memoryassembly ./internal/contextmgr ./internal/memoryeval -count=1`：PASS（62.764s / 3.441s / 1.710s / 1.224s）；
  - 这些只是当前工作区包测试，不替代 v15 真实 E2E、真实库 apply/repair、forced consolidation 后 read-path 或五道 Release Gate 证据。