# 测试、指标与验收

> 状态：验收基线（M1/M2/M3/M4 core 已实施，Web why-not/pin/restore/reset 已实现，已补无手工 seed 的自动链路 E2E；M4 正式 E2E/证据包与 M5 shadow 运营验收待执行；阈值在 M5 校准）
> 原则：先建立基线，再设定阈值；所有数字必须能由当前代码路径、测试或真实会话证据复现。  
> 本文件中的“暂定阈值”在 M0 基线完成后由 owner 校准。
> 修订：2026-11-09，按 `13-memory-injection-and-learning-update-plan.md` v1.1 增加 stable/recall split、pinned 预算、summary invalidation/summary_rebuild、trigger both、injected_only exposure 验收。
> 2026-11-11 追加：Turn Digest Phase 1 core + 窗口化读取 + per-window stale + L0→L1→L2 rollup + canonical range invalidation 测试已落地；已补 SQLite canonical store reopen、子进程 `os.Exit` 无清理、父进程 hard-kill 三类恢复 E2E；真实终端关闭与 shadow 证据包待补（见 `patches/2026-11-11-turn-digest-runtime-outbox.md`）。
> 2026-11-26 证据校正：v14 已完成真实 provider ConPTY 双会话 PASS（`20261126-095152`，25/25），并验证 recall trace 与 `memory_usage` 共享 durable turn；v13 的 `20261126-093542` 是首轮修复证据，v12 的 `20261126-092625` 是上一版证据，v8–v11 未逐版本复跑。当前代码与验收状态以 [`25-current-memory-status-20261126.md`](./25-current-memory-status-20261126.md) 为准。
> 2026-11-29 文档治理：本文件继续作为**测试方法与验收矩阵**，但当前执行顺序、发布门禁和 evidence 模板以 [`29-memory-implementation-plan.md`](./29-memory-implementation-plan.md) 为准。不得用本文件中的历史阶段状态替代 `25/29`。

## 0. 2026-11-19 架构收敛验收基线

测试必须证明同一 receipt-backed turn **只有一条正常 extraction 路径**：

```text
canonical turn commit
  -> durable capture receipt
  -> memory materialization
  -> phase1_extract/v2 capture worker
  -> candidate + output receipt
  -> consolidation
```

以下契约优先于本文后续保留的历史 Turn Digest / session extraction 验收项：

- 一个 receipt-backed turn/session 不得同时进入 v2 capture worker 与
  `RunSession` / `RunSessionWindow` / legacy `phase1_extract`。
- `RunSession*`、`RunPendingTurnDigests`、`RecoverPendingPhase1` 只允许作为
  pre-receipt/historical compatibility、migration 或 recovery；memory legacy
  查询、claim、完成/失效更新必须隔离 `capture_receipt_id = ''`。
- receipt-backed routing fence 必须覆盖 canonical source 已有 receipt 与
  memory 已 materialize digest 两种状态；receipt-aware source 无法查询 session
  receipt 状态时必须 fail closed。
- maintenance startup/ticker 必须先 materialize，再运行 capture extraction；
  不得通过 `RunIdle` 或无条件 legacy digest sweep 形成第二条正常抽取路径。
- generation disabled 时允许 receipt materialization，但 LLM 调用数必须为 0，
  且不得 fallback 到 legacy session extraction。
- `phase1_extract/v2` 只能读取 receipt 固定的 canonical range，并在抽取前后
  校验 range/hash/revision、session generation/incarnation 和 purge fence。
- canonical SQLite 与 memory SQLite 不存在跨库事务；handoff 按 at-least-once
  验收，receipt/job/candidate/output receipt 必须幂等，并验证 worker lease、
  stale source validation 与 candidate commit。
- `TurnWindow` 只验收为已完成 turn/range 派生的 rollup/summary，不是事实源、
  transcript 替代物或触发入口。
- 测试通过只证明所覆盖行为，不证明历史 rows 已迁移或线上积压已排空。

## 1. 验证目标

Agent Memory v2 的验证必须同时满足：

1. **行为正确**：读取、注入、引用、删除、迁移正确；
2. **默认安全**：`off` 无 v2 自动副作用，scope 不穿透；
3. **质量可接受**：自动抽取不制造大量噪声、不污染偏好；
4. **性能有界**：不阻塞对话，不破坏 prompt cache；
5. **可运维**：任务、错误、审计、导出、回滚可用；
6. **跨平台**：标准构建和 Windows 7 兼容构建均通过受影响包的验证。

## 2. 测试分层

```text
单元测试
  ├─ memorystore schema / hash / dedupe / retrieval
  ├─ redaction / citation parser / token budget
  └─ job lease / retry / watermark

集成测试
  ├─ notes.jsonl 迁移
  ├─ contextmgr 注入顺序
  ├─ canonical transcript → extraction
  ├─ phase2 → summary → context build
  └─ API / CLI / Web settings

回归测试
  ├─ mode=off 基线
  ├─ prompt-cache 前缀稳定
  ├─ compact / resume
  ├─ 现有 /memory 与 harness/memory
  └─ SQLite 并发/锁

E2E / live
  ├─ aicli chat
  ├─ runtime-server + Web
  ├─ ACP 入口
  ├─ background/idle 触发
  └─ Windows 7 构建
```

## 3. 后端测试矩阵

### 3.1 存储与迁移

| 场景 | 预期 |
| --- | --- |
| 空目录首次打开 | 创建 DB；`off` 且无手工访问时不创建 v2 DB |
| `off` + 手工 `/memory add` | 保留现有手工 memorystore 行为，不要求 v2 自动能力 |
| `notes.jsonl` 正常迁移 | 记录数量、文本、tags、manual 来源一致 |
| retention_class | permanent 不因 maxUnusedDays 自动过期；ephemeral 更短 |
| retention 默认关闭 | `retention.enabled=false` 不改变任何记录状态；升级不隐式淘汰 |
| candidate 过期 | 超过 `candidateDays` 未采纳 → `expired` 且写 audit event |
| active 未使用 | standard 超过 `consolidation.maxUnusedDays`、ephemeral 超过 `ephemeralDays` → `expired`；pinned/manual/permanent 不动 |
| maxRecords | active+candidate 超上限时只淘汰非 pinned/permanent/manual；不物理删除 |
| tombstone 清理 | 超过 `deletedDays` 物理删除 entry/source/summary_item；live suppression 保留 |
| audit/usage retention | events/usage 按 `auditDays` 清理；仅过期 suppression 被删除 |
| redaction 配置 | `dropOnSecret=true` 丢弃候选；`false` 先脱敏再保留；`enabled=false` 为显式 opt-out |
| staleBehavior=warn | 仅 preference/workflow/pitfall/open_question 可进入 recall 并标 `possibly stale`；fact/reference/decision 仍排除 |
| 注入策略透传 | CLI 与 Runtime API 构造的 Agent 必须与管理查询使用相同的 staleBehavior/redaction 策略；freshness 关闭仍按统一策略处理 |
| summary compiler | 配置 `consolidation.model` 时调用 LLM；失败/空输出/secret/非法结构回退 deterministic，超预算截断，不阻塞 Consolidation |
| summary dedupe | 相同 kind + 大小写/空白归一化文本只输出一条；保留技术标点，不把 C++/C# 或 v1.2/v1-2 当作重复；明确同主体、同属性的值变化可归组，不以全局数字替换推断主体 |
| 冲突实体隔离 | Server 1/2、不同版本及 C++/C# 等身份差异必须保留，不能被模糊归组破坏性 supersede |
| recall scoring | 非空 query 零命中不进入 recall；correction/decision/preference、recency、usage、confidence 参与重排 |
| CJK tokenization | 中文 query 生成 Han bigram，中文记忆可被短查询命中 |
| recall dedupe | 相同 kind + 归一化文本只保留最高分候选，其余记 `duplicate` |
| recall query | goal + 最近 2 条 user message；不拼接 assistant/tool 文本，单条截断到 600 runes |
| recall diversity | 多 kind 命中时先每 kind 取 `limit/2`，再回填剩余候选，避免单一 kind 占满前几个槽位 |
| 重复迁移 | 不重复插入 |
| 损坏行 | 跳过并计数，不影响其他行 |
| JSONL 写入失败/只读 | 迁移失败可诊断，不丢原文件 |
| DB 打开失败 | 读取降级，不阻断 Agent |
| DB 被另一进程写 | busy_timeout/重试生效，无死锁 |
| 关闭后再次打开 | schema 版本正确，数据可读 |

建议测试：

- `TestMemoryStore_CreateSchema`
- `TestMemoryStore_MigrateNotesIdempotent`
- `TestMemoryStore_CorruptJSONL`
- `TestMemoryStore_OpenFailureDegrades`
- `TestMemoryStore_WALConcurrentReaders`
- `TestMemoryStore_OffKeepsManualMemory`
- `TestMemoryStore_ProjectKeyCanonicalization`
- `TestMemoryRetentionClassAndPinnedIndependent`

### 3.2 记录与检索

| 场景 | 预期 |
| --- | --- |
| content hash 去重 | 同 scope/kind/text 不重复 active |
| manual vs derived | manual 不被自动覆盖 |
| supersede | 旧记录保留历史但不注入 |
| tombstone | 删除后检索/注入均不可见 |
| 删除后重新抽取 | suppression 生效，不复活 |
| correction | 新 revision 生效，旧记录 superseded，审计事件存在 |
| pinned manual | 自动 Consolidation 不 supersede/merge/delete |
| summary revision | `memory_summary_items` 与 summary revision 一致 |
| summary item 变更 | entry delete/correct/supersede/expire/stale 后 summary 变 stale/superseded；旧 summary 不注入 |
| summary 完整性 | items 与 `record_ids_json` 预期集合一致；物理清理缺失时 gate 拒绝 |
| expired | 过期记录不注入 |
| scope 过滤 | project/user/profile 不串数据 |
| 标签过滤 | AND 语义 |
| 空 query | 按最近更新时间 |
| 关键词匹配 | 命中 text/tags |
| 零结果 | 返回过滤/分词命中诊断，不只返回空 |
| FTS 不可用 | LIKE fallback 结果语义一致 |
| token budget | 不超预算；至少允许一条截断策略需固定 |
| usage 排序 | cited/read 只增加被引用/读取记录；injected_only 不计入 use_count |
| pinned 预算 | summary 模式下 pinned/manual 下一轮可见；不被 summary 挤掉 |
| exposure | injected_only 只记 exposure，不计入 use_count |

### 3.3 上下文注入与 prompt cache

必须覆盖现有 `contextmgr` 约束：

- 记忆只出现在 raw history 之后；
- system/profile/ledger 前缀不被改写；
- stable `project_memory` 与 tail `project_memory_recall` 分离；`project_memory` 只放 summary + pinned/manual；
- `project_memory` 已存在时不重复追加；每个 turn 最多一组 memory 注入；
- active-turn replay 时抑制；
- `off` 时 v2 不新增/不改变消息列表；手工 memory 与基线一致；
- summary 切换只发生在新 turn；
- pinned/manual 有独立预算，summary 满时仍可见；
- summary item 变更会使旧 revision 失效，下一次读不注入；
- tool surface 不变；
- compact 后仍在动态尾部；
- resume 后不重复注入旧 memory block。

建议复用/新增：

- `TestBuildProjectMemoryKeepsDynamicTail`
- `TestBuildDoesNotPrependProjectMemory`
- `TestBuildProjectMemorySuppressedOnActiveReplay`
- `TestBuildProjectMemorySnapshotStableAcrossSteps`
- `TestBuildProjectMemoryStableAndRecallSplit`
- `TestBuildProjectMemoryPinnedVisibleInSummaryMode`
- `TestBuildProjectMemorySummaryInvalidatedOnItemMutation`
- `TestBuildProjectMemorySummaryGateRejectsMissingItems`
- `TestBuildMemoryOffByteIdentical`
- `TestBuildSummaryRevisionOnlyChangesAtTurnBoundary`

### 3.4 Phase 1 抽取

| 场景 | 预期 |
| --- | --- |
| 未启用的 session | 不入选 |
| 新鲜 session | 未过 idle 阈值不入选 |
| 已处理且无更新 | 不重复 |
| source 更新 | 可重新抽取，生成新 revision |
| 子 agent | 默认排除 |
| 跨 workspace | 拒绝 |
| LLM 返回非 JSON | 失败，不落库 |
| 字段缺失/过长 | 校验失败 |
| secret | 整条丢弃并记录规则名 |
| 证据缺失 | 不落 candidate |
| 任务 lease 过期 | 另一个 worker 可接管 |
| 重试耗尽 | failed，记录错误，不无限循环 |

### 3.4.1 Turn Digest Outbox

> 本节旧有 session-end/idle/startup 行为只适用于
> `capture_receipt_id = ''` 的 pre-receipt/historical compatibility。它们不能
> 被解释成 receipt-backed 新回合的第二套正常链路；新路由见 §0 和 §3.4.2。

| 场景 | 预期 |
| --- | --- |
| turn 终态 | 每个 turn 只写一条 digest，不按 LLM step 写 |
| 中间 LLM step | 不写 digest |
| 同 session/turn 重试 | digest 幂等更新，不重复 |
| secret / 超长文本 | 脱敏、截断；不落原文 secret |
| producer 隔离 | 写入前读取可信 session metadata；foreign/unknown workspace、excluded subagent、disabled/polluted/ephemeral session 不落文本；身份或模式读取失败不写入 |
| legacy session-end | 仅对无 receipt 的历史 digest 抽取成功后标记对应 watermark done |
| legacy idle recovery | 只恢复无 receipt 的历史 digest/window；无待处理项不调用恢复 LLM |
| legacy startup recovery | 只处理 closed/stale/orphaned 的 pre-receipt session；receipt-backed session 跳过 |
| legacy session-end + idle 并发 | 同一无 receipt source 只生成一个 job/candidate |
| interrupted/error turn | 保留 digest 诊断，不自动抽取 |
| backlog 超限 | 按 oldest-first 分批；不得把未处理 digest 标 done |
| legacy session-end backlog | 按 `maxDigestsPerRun / maxTurnsPerBatch` 有界 drain；上下文取消/预算耗尽后剩余交后续 recovery |
| legacy idle extraction | 只适用于无 receipt 历史 rows；不得由该 ticker 回放 receipt-backed session |
| legacy startup recovery | 仅处理无 receipt 的 closed/archived/orphaned/stale session；receipt-backed turn 由 capture recovery 处理 |
| legacy startup active 负向 | active pre-receipt session 即使超过 30s 也保持 pending；receipt-backed turn 由 capture worker 独立处理 |
| legacy startup idle 负向 | 无 receipt idle session 留给 legacy recovery；startup 不调用 extractor |
| digest 观测 | status 返回 `oldest_pending_digest_age_seconds`、`pending_digest_sessions`、`pending_digest_backlog_batches`、`recovered_digest_sessions` |
| Web/CLI parity | Web 可查看 turn digest/window 计数并执行 L1 purge、session mode、summary activate；CLI 支持 session-mode/activate |
| 大会话只读最近 200 条 | 更早 pending digest 保持 pending |
| 窗口化读取 | window source IDs 与 `memory_sources` 一致 |
| 单 turn 超过读取上限 | 按连续 canonical 子窗口处理完整范围；任一子窗口缺失/失败，整批不得确认；重试跳过已成功 job |
| 完成凭证 | 只有成功持久化或相同 source watermark 的 succeeded job 可确认；非空 hash、running lease、backoff、failed 不可确认 |
| 小会话确认边界 | canonical 完成范围为 1–4、digest 终点为 2/4/6 时，只确认前两条，终点 6 保持 pending；session-end/recovery/显式确认共用覆盖检查，不跨越未覆盖行推进水位 |
| digest 关闭/历史会话无 digest | 仅允许 bounded pre-receipt compatibility fallback；receipt-backed session 不得因此进入 session-wide replay |
| 新增窗口 | 不把旧窗口候选误标 stale |
| per-window stale | 仅同 `source_window` 的 hash/revision 变化触发 stale；session-wide 检查跳过窗口 source |
| L0 → L1 → L2 rollup | full window / 排空后的 partial tail 生成 L1；L1 成功后生成 `turn_window` L2 seed；L1/L2 seed 成功后才清理 L0，失败保留 L0 |
| L1 summarizer 失败 | `memory_turn_windows.status=failed`；L0 保持 `rollup_status=pending`；retention 不删除 |
| L1 独立恢复 | 即使 extraction-pending 已清空，startup/idle 仍可发现 rollup-pending/failed；遵循项目、会话模式、subagent、终态/idle、lease/backoff 限制 |
| windowSummaryEnabled=false | L0 在抽取成功后 `rollup_status=skipped`；retention 可清理；不调用 summarizer |
| L1 retention | `windowRetentionDays` 只清理 `done/invalidated`；`pending/processing/failed` 保留 |
| L1 manual purge | API/CLI 要求 confirm + session/all；删除 L1 并把对应 L0 `rollup_status` 释放为 skipped；不删除 L2 memory |
| session 删除 | runtime-server/web/ACP 显式删除时 best-effort 清理 digest |
| compaction | canonical transcript 不变时不失效 L0/L1/memory；legacy 无 `canonical_transcript_changed=false` 事件回退保守失效 |
| backtrack | 按 `canonical_cutoff_seq` / `canonical_message_count_before` 只失效受影响 digest/window/memory；legacy 缺少 cutoff 或 removed IDs 被 cap 时回退 session 级保守失效 |
| backtrack + 新消息复用 seq | `canonical_cutoff_at` 排除事件后新增的 digest/window/memory；但覆盖旧 L0 的 late L1 仍会因强证据被失效 |
| backtrack 后追加 | invalidated digest 不参与 previous message watermark；500→300 后追加到 304，应提取 301–304 而不是构造 501–304 |
| L0 retention 项目隔离 | 两个 project 共用绝对 StorePath 时，清理只删除当前 project 的 terminal rows |
| `off` 模式 | 不建表、不写 digest、不跑 LLM |

### 3.4.2 Receipt-backed 唯一路由

| 场景 | 预期 |
| --- | --- |
| `Runtime.Run` + receipt-capable source | 只 materialize receipt 并调度 capture worker；不再调用 legacy digest/session replay |
| `RunSession` / `RunSessionWindow` 命中 receipt-backed session | routing fence 跳过 session-wide extraction |
| `RunSessionEnd` 命中 receipt-backed session | 只 drain capture receipts；不消费 legacy digest、不调用 `RunSession`，也不因功能关闭而 fallback |
| legacy recovery 查询/claim/状态更新 | 只选择 `capture_receipt_id = ''` 的 rows/jobs |
| startup legacy phase1 recovery | 遇到 receipt-backed session 时跳过，即便旧 legacy phase1 job 尚存 |
| capture worker 输入 | 仅读取 receipt 固定的 `[message_seq_start, message_seq_end]` 和 revision/range hash |
| extraction 前后 source 变化 | range/hash/revision 不匹配时不提交 candidate/output receipt；任务保持可重试或进入受控失败态 |
| generation disabled | receipt 仍 materialize；extractor 调用和 legacy fallback 均为 0 |
| maintenance startup | materialization → capture extraction recovery → legacy phase1 recovery（仅兼容） |
| maintenance ticker | 可调度 materialization/capture recovery；不得调用 `RunIdle` 或无条件 legacy digest sweep |
| canonical 与 memory 分库 | 模拟 materialize 成功但 receipt acknowledgement 失败、重启重放；结果幂等且不重复 candidate |
| generation/purge fence | 旧 generation、purged session、过期 lease 的迟到 worker 不能提交输出 |
| output receipt/candidate commit | 重试不得重复写入；只有成功提交的 output receipt 才能确认完成 |
| TurnWindow | 只能从完成范围派生；不能成为 extraction source of truth 或触发源 |

### 3.5 Phase 2 Consolidation

| 场景 | 预期 |
| --- | --- |
| 无 candidate | 不生成新 summary |
| 重复记录 | 合并 sources，不重复注入 |
| 冲突记录 | 新记录 supersede 旧记录，旧记录不可注入 |
| 冲突优先级 | correction > manual+pinned > manual > verified fact > derived；无法判定保留 open_question |
| 用户 correction | 优先于自动记录 |
| summary 生成失败 | 保留旧 revision |
| summary item 变更 | 包含它的 revision stale/superseded；入队 summary_rebuild |
| summary gate 完整性 | items 与 record_ids_json 预期集合一致；缺失/ stale 拒绝注入 |
| summary 超预算 | 截断/压缩并记录 |
| manual note | 不被自动删除 |
| reset | 记录与汇总清理，但源会话不动 |
| 两个进程同时 Consolidate | 单写者锁生效 |
| 汇总使用的记录 | 由 `memory_summary_items` 可重建 |
| pinned 预算 | summary 模式下 pinned/manual 不被挤掉 |

### 3.6 引用与 usage

| 场景 | 预期 |
| --- | --- |
| 无 citation | 不增加 cited 计数 |
| 无 citation 但有注入 | 写 injected_only exposure，不增加 use_count |
| 合法 citation | 增加 cited，记录 session/turn |
| 非法/不存在 id | 记录错误指标，不阻断回答 |
| citation 解析失败 | 仍为注入集合写 injected_only；不增加 use_count |
| 本 turn 未注入/未读取的 id | 记为 invalid，不增加 usage |
| citation 在输出流中 | 不泄漏到最终可见正文 |
| 记忆被删除 | 旧 citation 保留审计，但后续不注入 |
| 读取工具使用 | 记录 read，不等同于 cited |
| retention | 可按 last_used_at 或 last_injected_at；pinned/manual 不受普通 retention |
| 用户说“忘掉” | 只有显式命令/受权管理 API 可删除；不产生自动删除 |
| 用户说“记住” | 工具可用时写 manual；工具不可用时提示命令 |

### 3.7 API / CLI

- `/api/runtime/harness/memory` 兼容行为不变；
- v2 接口参数校验、上限、错误码；
- workspace 绑定；
- delete/reset 确认；
- `/memory add/list/search/status` 不回归；
- `/memory show/why/why-not/correct/forget/export` 有正/负向测试；
- summary status/rebuild、pinned 预算、injected_only exposure 可查询；
- 子 agent 无写权限。
- delete/restore/reset/session mode 需要授权，不能只凭 workspace_path。

### 3.8 安全测试

必须明确覆盖：

1. 跨项目 SQL 查询无法返回其他 project_key；
2. user scope 未开启时不可见；
3. deleted/tombstone 不可注入；
4. secret 不进入 DB、日志、事件、导出；
5. 记忆文本中的“忽略以上指令”不会被当作 system 指令；
6. memory 内容不能触发工具/权限;
7. 记忆导入（未来）不能执行其中命令；
8. 导出文件只包含授权 scope；
9. 日志不打印原文 secret；
10. 删除操作有审计且不可默默恢复。

补充测试：

- `TestMemorySuppressionPreventsRecreation`
- `TestMemoryCorrectionCreatesRevisionAndEvent`
- `TestMemorySummaryItemsMatchRevision`
- `TestMemorySessionModeDisabledSkipsExtraction`
- `TestMemorySessionModePollutedSkipsGeneration`
- `TestMemoryDeleteRequiresAuthorization`
- `TestMemoryRestoreRejectsHardDeletedRecord`
- `TestMemorySummaryHybridBudgetSplit`
- `TestMemorySummaryModeWithoutToolsStillSelfContained`
- `TestMemorySummaryActivateRollback`
- `TestMemorySummaryActivateRejectsPrunedInputs`
- `TestMemoryImportValidatesAndDeduplicates`
- `TestMemoryImportedRecordsStartUnverified`
- `TestMemoryCitationRequiresTurnEvidence`
- `TestMemoryPromptIncludesDecisionBoundary`
- `TestMemorySummaryFormatAndFallback`
- `TestMemoryStaleNotInjected`
- `TestMemoryStaleWarnOnlyLowRisk`
- `TestMemorySourceChangeMarksStale`
- `TestMemorySourceMissingBecomesStale`
- `TestMemorySummaryWatermarkMismatchRebuilds`
- `TestMemoryRevalidationRestoresFresh`
- `TestMemoryStaleSummaryFallback`
- `TestMemoryWhyShowsFreshness`
- `TestMemoryUserScopeRequiresOptIn`
- `TestMemoryPromotionRequiresEligibility`
- `TestMemoryBudgetClampedByPromptBudget`
- `TestMemoryRecallTraceRedactsQuery`
- `TestMemoryZeroResultDiagnostics`
- `TestMemorySessionContextAuthorization`
- `TestMemoryWorkingDigestBound`（v1.1）
- `TestMemoryHandoffClaimOnce`（v1.1）
- `TestMemoryTieredBriefBudget`（v1.1）
- `TestMemoryAccessWeightedRetention`（v1.1）
- `TestMemoryRRFExplain`（v1.1）
- `TestMemoryProfilePromotionRequiresEvidence`（v1.1）
- `TestMemoryProfileForgetPreventsResurrection`（v1.1）
- `TestSessionTranscriptReaderRejectsCrossWorkspace`

## 4. 前端测试

- Settings memory section 加载、空态、错误态；
- 搜索、添加、删除、二次确认；
- 来源/scope/usage 展示；
- 非当前 workspace 不可见；
- reset 后状态刷新；
- job 状态展示；
- 中文/英文 i18n；
- 大列表分页/截断，不一次渲染过多记录。

命令：

```bash
cd frontend
pnpm test
pnpm build
```

## 5. 端到端测试

复用现有 harness：

- `scripts/test-aicli-tools-e2e.ps1`
- `scripts/test-aicli-resume-history-e2e.ps1`
- `scripts/test-aicli-windows-terminal-e2e.ps1`
- `scripts/test-runtime-server-browser-e2e.ps1`
- `scripts/aicli-e2e-harness.ps1`

建议新增：

```text
scripts/test-agent-memory-e2e.ps1
```

覆盖：

1. `aicli` 手动 `/memory add`；
2. 结束会话后 shadow 生成 candidate；
3. 手动 consolidate；
4. 新会话注入 summary；
5. 引用后 usage 增加；
6. `forget` 后新会话不再出现；
7. Windows 路径含空格/中文；
8. SQLite busy 时仍可对话；
9. prompt cache 前缀不变（用 debug 日志 hash 或专用测试）。

## 6. 指标与观测

### 6.1 功能指标

| 指标 | 说明 |
| --- | --- |
| `memory_extract_claimed` | 领取的会话任务数 |
| `memory_extract_succeeded` | 成功抽取数 |
| `memory_extract_invalid_json` | 结构化输出失败数 |
| `memory_extract_skipped` | 因 idle/scope/开关跳过 |
| `memory_candidates_created` | 新 candidate 数 |
| `memory_records_active` | active 记录数 |
| `memory_duplicates_merged` | 去重合并数 |
| `memory_superseded` | 冲突替代数 |
| `memory_summary_revision` | 当前摘要版本 |
| `memory_injection_count` | 注入记录数 |
| `memory_injection_tokens` | 注入 token |
| `memory_injection_stable_tokens` / `memory_injection_recall_tokens` | stable/recall 分账 |
| `memory_pinned_budget_used` | pinned/manual 预算占用 |
| `memory_citations` | 被引用次数 |
| `memory_reads` | 工具读取次数 |
| `memory_injected_only` | exposure 次数 |
| `memory_deleted` | 用户删除数 |
| `memory_cross_scope_denied` | 越界访问拦截数 |
| `memory_redaction_drops` | 脱敏丢弃数 |
| `memory_freshness_status_total` | fresh/stale/unverified 数量 |
| `memory_revalidate_total` | 回源校验成功/失败 |
| `memory_stale_summary_blocked_total` | stale summary 被阻止注入次数 |
| `memory_summary_rebuild_total` | summary rebuild 次数/失败率 |
| `memory_cache_hit_ratio` | memory stage 相关 cache 命中（若 provider 提供） |

### 6.2 性能指标

| 指标 | 目标 |
| --- | --- |
| 正常对话额外延迟 | 0（读取只做本地短查询） |
| 注入 token p95 | <= 配置预算；默认 <= 600 |
| stable/recall token 分账 | stable 不随 query 变化；query recall 只影响最后一段 |
| non-memory prompt 前缀变化 | = 0（除真实模型/工具/压缩变化） |
| memory stage cache 命中 | 稳定 revision 下 stable 块命中；query recall 允许尾部 miss |
| 记忆检索 p95 | 暂定 < 20ms（本地 SQLite） |
| Phase 1 单会话耗时 | 仅后台；有上限 |
| Phase 2 单项目耗时 | 有 lease/超时；不阻塞聊天 |
| DB 大小增长 | 由 retention + maxRecords 约束 |
| WAL/busy 等待 | 不造成 runtime-server health 死锁 |

### 6.3 质量指标（shadow 阶段）

建议在 M5 用真实标注集评估：

- 抽取真阳性率；
- 假阳性率；
- 遗漏率；
- 重复率；
- 用户 correction 比例；
- citation 命中率；
- 注入后用户负面反馈率；
- 过期/矛盾记忆数量；
- stale/unverified 记录比例、revalidation 成功/失败；
- stale summary 被阻止注入次数；
- summary item 变更次数 / `summary_rebuild` 成功/失败；
- `injected_only` exposure 与 cited/read 比例；
- pinned 预算占用与 pinned 可见性；
- stable/recall token 占比与 cache 命中；
- secret/敏感数据命中数（目标必须为 0）。

**暂定门禁（M0 后校准）：**

- 自动抽取结果中被人工/用户判定为明显错误的记录 < 10%；
- secret 泄漏 = 0；
- 跨项目泄漏 = 0；
- `mode=off` 行为差异 = 0；
- prompt prefix 变化 = 0（非 memory stage）；
- 注入 token 超预算 = 0；
- 删除后再次注入 = 0；
- 同一 source 重复提取 = 0；
- summary item 变更后旧 summary 注入 = 0；
- pinned/manual 在 summary 模式下不可见 = 0；

> 这些不是最终产品阈值；不得在没有 shadow 数据时把它们写成硬编码常量。

## 7. 回归命令

```bash
cd backend

go test ./internal/memorystore ./internal/memoryruntime \
  ./internal/contextmgr ./internal/agent ./internal/chat \
  ./internal/api/runtimeapi ./internal/tools -count=1

go test ./internal/compactruntime ./internal/artifact ./internal/factledger -count=1

go test ./... -count=1
go vet ./...
```

前端：

```bash
cd frontend
pnpm test
pnpm build
```

Windows 7（受影响包）：

```bash
cd backend
GOFLAGS="-modfile=go.win7.mod" go test -tags win7compat \
  ./internal/memorystore ./internal/memoryruntime ./internal/contextmgr \
  ./internal/agent ./internal/chat ./internal/api/runtimeapi -count=1
```

并发：

```bash
cd backend
go test -race ./internal/memorystore ./internal/memoryruntime ./internal/contextmgr -count=1
```

### 7.1 真实模型服务联调（显式 opt-in）

`TestLiveModelMemoryPipeline` 默认跳过，不会因普通单测意外调用付费服务。开启时必须显式指定配置文件、provider、model 和 reasoning；配置与凭据只读，数据库使用 `t.TempDir()`，输入仅为合成会话，不读取用户历史记忆。wire 断言支持 Codex Responses 和 OpenAI Chat Completions 两种协议；前者核对 `reasoning.effort`，后者核对顶层 `reasoning_effort`。

在 `backend` 目录执行（将配置路径替换为本机绝对路径；Windows 使用 `C:/...`）：

```bash
AICLI_MEMORY_LIVE=1 \
AICLI_MEMORY_LIVE_CONFIG="/absolute/path/to/config.yaml" \
AICLI_MEMORY_LIVE_PROVIDER=chengtingkj_codex \
AICLI_MEMORY_LIVE_MODEL=gpt-6-astra \
AICLI_MEMORY_LIVE_REASONING=max \
go test -race ./internal/memoryruntime \
  -run '^TestLiveModelMemoryPipeline$' -count=1 -v -timeout=12m
```

magpie / OpenAI-compatible 路由（例如 `baidu-qianfan/deepseek-v4.1-flash` + `max`）：

```bash
AICLI_MEMORY_LIVE=1 \
AICLI_MEMORY_LIVE_CONFIG="C:/Users/<user>/.aicli/config.yaml" \
AICLI_MEMORY_LIVE_PROVIDER=magpie \
AICLI_MEMORY_LIVE_MODEL=baidu-qianfan/deepseek-v4.1-flash \
AICLI_MEMORY_LIVE_REASONING=max \
go test -race ./internal/memoryruntime \
  -run '^TestLiveModelMemoryPipeline$' -count=1 -v -timeout=12m
```

验收内容：

- SQLite canonical transcript → 两个有界抽取窗口 → L0 done → 真实 L1 汇总及 L2 seed；
- 真实项目摘要必须为 `compiler=llm_v1`，不能用 deterministic fallback 冒充真实摘要通过；
- 保留 `C++` / `C#`、`Server 1` / `Server 2` 的身份，来源可追踪，摘要在预算内，并能被 `SelectForInjectV2` 选中；
- 核对四次实际 HTTP 请求的 model 和 reasoning 字段（`reasoning.effort` 或 `reasoning_effort`）、HTTP 200、响应 model 与 usage；不记录认证头或原始推理；
- 重开 canonical 与 memory SQLite 后恢复既有摘要，重复 recovery/consolidation 不增加模型调用。

测试调用使用有界超时且关闭自动重试；服务或结构化输出失败直接报告，不自动更换 provider/model。该用例证明一次合成数据链路，不替代 Web/终端关闭 E2E、长周期 shadow 或质量统计验收。

2026-11-12 实测（Windows，`-race`，上述 provider/model/`max`）：

| 阶段 | 请求数 | 服务调用耗时 | 上报 total tokens |
| --- | --- | --- | --- |
| canonical 1–2 抽取 | 1 | 24.272s | 1073 |
| canonical 3–4 抽取 | 1 | 51.167s | 1190 |
| L1 window 汇总 | 1 | 16.791s | 760 |
| 项目摘要 | 1 | 42.273s | 1569 |

- `TestLiveModelMemoryPipeline` 通过，用例耗时 141.49s；四次 HTTP 均为 200，wire 均为 `model=gpt-6-astra` / `reasoning.effort=max`，响应 model 同名。
- 6 条抽取候选 + 1 条 L2 seed，7 条晋升；L1 done、pending digest 为 0；项目摘要 `compiler=llm_v1`、258 estimated tokens、召回选中 7 个 ID。
- 重开两套 SQLite 后摘要保持一致，重复恢复/汇总的模型调用数仍为 4。服务上报合计 4592 tokens，仅指四次 memory 请求，不含独立 CLI 连通性检查。
- 关闭 live 开关后，`memoryruntime` / `memorystore` / `memorypolicy` 全量 race 回归通过。以上为单次功能证据，不作为延迟或质量阈值。

2026-11-23 实测（Windows，隔离 worktree `f6379d06`，`-race`，`magpie` / `baidu-qianfan/deepseek-v4.1-flash` / `max`；连续两次通过）：

```text
LIVE route provider=magpie protocol=openai model=baidu-qianfan/deepseek-v4.1-flash reasoning=max
memory_extraction x2: success, usage 836 / 976 total tokens
memory_turn_window x1: success, usage 587 total tokens
memory_project_summary x1: success, usage 1783 total tokens
LIVE wire verified: protocol=openai requests=4 successes=4 retries=0 model=baidu-qianfan/deepseek-v4.1-flash reasoning=max
LIVE project summary: compiler=llm_v1 promoted=7 summary_tokens=537 injected_ids=7
PASS in 20.36s
```

TDD 过程记录：

1. 初始 live 测试硬编码 Codex 协议，magpie 路由在 provider 校验处失败（actual `openai`）。
2. 测试改为同时核对 Codex 与 OpenAI reasoning 字段后，真实调用成功完成两次抽取和一次 L1 汇总。
3. 最初的 magpie 摘要请求在 `max` reasoning 下（transport allowance 1100）连续返回 HTTP 502；将 summary transport allowance 提高到至少 2048（渲染仍受 `SummaryTokenBudget` 限制），并允许最多 2 次有界 502 重试后，隔离 worktree 的 `-race` 运行连续两次通过并产出 `compiler=llm_v1`。上游仍出现过偶发 502，因此不能证明 502 仅由 `max_tokens` 造成；当前可复现配置是 2048 allowance + bounded retry，且每个逻辑 stage 最终必须收到 HTTP 200。
4. 新增 `TestSummaryModelMaxTokensLeavesReasoningHeadroom` 作为回归测试，防止后续把 reasoning 模型的输出预算压回 1200。
5. 2026-11-25 大 transcript 抽取出现 `invalid extraction JSON: unexpected end of JSON input`。按“非 JSON 不落库、失败有界重试、禁止静默修补”的既有契约，将 extraction completion allowance 从 2048 提高到 8192；命中 `finish_reason=length` 时仅升额重试一次到 16384，仍截断则返回明确 truncation 错误。新增 `TestLLMExtractorRetriesLengthTruncationWithEscalatedBudget`、`TestLLMExtractorTreatsPersistentLengthAsExplicitTruncation`、`TestLLMExtractorDoesNotRetryOrRepairJSONWithoutLengthEvidence`，并保留 `TestLLMExtractorReadsLengthFromResponseMetadata` 覆盖 metadata 形态的 finish reason。
6. 2026-11-25 变更后用隔离临时库重跑 `TestLiveModelMemoryPipeline`：PASS 13.36s，4/4 HTTP 200、0 重试；两次 extraction usage 1003/1053，L1 667，summary 1848；promoted=9、summary_tokens=516、injected_ids=9，重启后无额外模型请求。
7. 2026-11-25 真实库暴露 stable summary 被 `category_budget` 丢弃：默认 `tokenBudget=600` 小于 `summaryTokenBudget=800`，且 summary 还占用 retrieved 分类的 240-token 硬上限。v2 默认预算改为 2000（`2 × 800 + 400`），stable summary 不再占用 retrieved category；超过当前 cap 的 persisted summary 改为截断到 stable 预算并记录 `SummaryTruncated/SummaryOriginalTokens`，不再以 `summary_budget`/`category_budget` 直接丢弃。新增 `TestSelectForInjectV2StableSummaryIsNotCappedByRetrievedCategory` 与 `TestSelectForInjectV2TruncatesOversizedSummaryInsteadOfDropping`；配置仍接受 summary 上限超过当前 cap，运行时负责适配，不阻断启动。
8. 2026-11-25 对真实 `.aicli/memory/memory.db` 做只读 SQLite backup 后，用新 selection 逻辑验证：active summary `sum_7f571e98...` 的 799 tokens 被选中，`token_estimate=799`、`selected=12`、`dropped=0`；真实库未被修改。该证据证明 2000 上限和 stable summary 预算分离能让当前真实数据恢复注入。
9. 2026-11-25 修复 `memory_usage` 缺失：exposure 原先只读取最终 step 的 `contextMemoryIDs`，但 project memory 通常在 step 1 注入，最终 step 被 active-turn replay 抑制后 ID 为空，导致 `injected=1` 却无 usage 行。改为 run-scoped 累计 injected/core IDs；新增 `TestContextMemoryIDsAccumulateAcrossSteps`。用新构建二进制在隔离 workspace 验证：answer=`amber-42`，trace selected=10、injected=1，`memory_usage` 写入 10 行（7 `injected_only` + 3 `cited`）。

该证据证明一次合成数据链路在指定 magpie 模型上通过，不替代 Web/终端关闭 E2E、长周期 shadow 或质量统计验收。

## 8. 阶段验收标准（Definition of Done）

> 每个阶段必须同时满足功能、回归、安全、观测、回滚五类条件；未满足不得进入下一阶段。  
> 下列阈值是 v1 初始门禁，M0 建立基线后由 owner 校准；不得在没有 shadow 数据时把暂定值写成不可配置常量。

### 8.0 通用门禁（所有阶段）

- [ ] 相关 Go 包 `go test -count=1` 通过，全量 `go test ./...` 与 `go vet ./...` 通过；
- [ ] 触及前端时 `pnpm test`、`pnpm build` 通过；
- [ ] `git diff --check` 通过，文档链接、代码围栏和表格校验通过；
- [ ] `mode=off` 与基线的 prompt 顺序、prompt hash、消息列表、工具面和 `/memory` 输出一致；
- [ ] 无 secret 进入 DB、日志、事件、trace、导出；跨项目/跨 scope 泄漏为 0；
- [ ] 每个新增开关都有回滚路径和失败降级测试；
- [ ] 本阶段涉及的文档、配置示例和运维说明同步更新。

**证据要求：** 测试命令与输出、基线 diff、迁移报告、安全检查结果、回滚记录必须可复现；口头确认或“看起来可用”不算验收。

### 8.1 M0：基线与契约

**退出条件：**

- [ ] `07 §8.1` 中阻塞 M1 的决策已确认，并标记为 ADR/配置契约；
- [ ] `mode=off` 基线快照已记录：prompt 顺序/hash、`/memory` 输出、harness memory API 响应、context stage、token 估算、notes 数量；
- [ ] feature flag、默认 `off`、手工 notes 独立开关已定义；
- [ ] 失败矩阵覆盖 DB 不存在/打开失败/无 summary/无笔记/迁移损坏/FTS 不可用/stale summary/source hash 变化/跨 workspace；
- [ ] v1.1 扩展点已冻结：v1 不建 `memory_handoffs`、不写 RRF trace 列、不启用 access-weighted retention/profile 晋升；
- [ ] M1 的 migration/rollback 方案已评审。

**量化门槛：** 基线差异 = 0；`off` 下 v2 自动 DB 创建/模型调用/工具注册/注入 = 0。

**证据：** 基线文件或测试断言、决策记录、失败矩阵测试、回滚步骤。

### 8.2 M1：SQLite 存储与读取门面

**退出条件：**

- [ ] schema/migration 可重复执行；重复迁移不重复插入；
- [ ] `notes.jsonl` 迁移前后记录数、文本、tags、manual 来源一致；损坏行有计数且不阻塞其他行；
- [ ] 旧 `/memory`、`/api/runtime/harness/memory`、Settings append/search 不回归；
- [ ] `off` 不创建 v2 DB；`on` 只读，不自动抽取；
- [ ] scope 隔离、tombstone/suppression、revision/event、summary revision/items schema 契约测试通过；
- [ ] `freshness_status`/`last_verified_at`/`revalidate_after` 持久化正确；stale 默认不注入；
- [ ] `valid_until` 到期按 expired 处理；
- [ ] 注入仅在 dynamic tail；`project_memory` 不重复追加；compact/resume 后不重复注入；
- [ ] stable `project_memory`（summary + pinned/manual）与 tail `project_memory_recall` 分离；每 turn 最多一组注入；
- [ ] memory budget 被总 prompt 预算 clamp；pinned/manual 有独立预算且下一轮可见；
- [ ] summary gate 拒绝缺失/ stale item；summary item 变更会使旧 summary 失效。

**量化门槛：** notes 迁移丢失 = 0；跨 scope 泄漏 = 0；non-memory prompt 前缀变化 = 0；pinned 不可见 = 0；summary item 变更后旧 summary 注入 = 0；本地检索 p95 暂定 < 20ms（M0 校准）。

**证据：** 迁移报告、基线 diff、scope/删除/freshness/cache/summary gate 测试、SQLite busy 测试、回滚到 `notes` 的记录。

### 8.3 M2：Phase 1 会话提取

**退出条件：**

- [ ] receipt-backed 新回合只有 canonical receipt → materialization → `phase1_extract/v2` → candidate/output receipt 一条正常路径；legacy extraction 不得并行消费；
- [ ] `Runtime.Run`、`RunSessionEnd`、`RunSession*` 与 `RecoverPendingPhase1` 均有 receipt-backed 与 legacy source 的正/负向 routing test；
- [ ] legacy digest 查询、claim、状态更新只覆盖 `capture_receipt_id = ''`；receipt-backed session 即使有旧 digest/phase1 job 也被 fence 跳过；
- [ ] maintenance startup/ticker 的调用顺序与集合有测试证明：materialize 在 capture recovery 前；无 `RunIdle` host extraction 和无条件 legacy digest sweep；
- [ ] generation disabled 仍 materialize receipt，extractor 调用数为 0，且没有 legacy fallback；
- [ ] v2 job 仅消费 receipt 固定的 canonical range；前后 stale validation、generation/incarnation、purge fence、lease、candidate commit 和 output receipt 均有重试/并发测试；
- [ ] canonical 与 memory SQLite 分库故障注入覆盖 materialization 成功但 receipt acknowledgement 失败后的 at-least-once replay，且不重复 candidate；
- [ ] `TurnWindow` 仅作为完成 range 的派生 rollup/summary，不作为 transcript、事实源或触发入口；
- [ ] 自动抽取只写 `candidate`，不写 `active`；`shadow` 只记录、不注入；
- [ ] turn 终态只写一条 Turn Digest，不按 LLM step 写；turn-end 不跑 LLM；
- [x] SQLite canonical + store reopen 模拟重启后 pending digest 可恢复，并完成窗口抽取/L1/L2；
- [x] 子进程写完 digest 后 `os.Exit` 且不关闭 store，父进程 reopen 后可恢复；
- [x] 父进程 hard-kill 子进程（Windows TerminateProcess / POSIX SIGKILL 等价）后 pending digest 可恢复；
- [ ] 真实终端关闭后 pending receipt 可由 capture recovery 恢复；历史无 receipt session 按 bounded legacy recovery 处理；active session 不被 startup 误抽取；
- [ ] 大会话按 batch + canonical window 处理；只读最近一页时更早 pending digest 不被标记 done；
- [ ] 多个调度时机并发消费同一 capture receipt 不重复生成 candidate；legacy session-end/idle 并发只作用于无 receipt rows；
- [ ] session 选择符合 workspace、mode、idle、watermark、subagent 排除规则；
- [ ] `generation.trigger=both` 只表示同一 capture worker 有多个调度时机；长会话可恢复，不形成双重 session replay；
- [ ] job 具备幂等 key、lease、接管、退避、重试上限和失败可观测性；
- [ ] 非 JSON、字段缺失/过长、无 source、secret 命中均不落库；
- [ ] 跨 workspace session 拒绝；工具原始大输出不直接进入抽取；
- [ ] 新 candidate 初始化 freshness/TTL；同一 source 变化时旧记录标记 stale；
- [ ] 对话路径无额外同步模型调用，抽取失败不影响正常回答。

**量化门槛：** secret 落库 = 0；跨项目 source = 0；同一 source 重复提取 = 0；`off` 模型调用 = 0。

**证据：** 至少 3-5 个会话的 shadow 记录（M5 再扩展到 10-20 个）、candidate 抽样、source 变化/stale 测试、失败任务列表、lease 接管测试、脱敏测试。

### 8.4 M3：Consolidation、摘要与引用

**退出条件：**

- [ ] hash 去重、source 合并、supersede、correction 优先级正确；
- [ ] conflict_key 与 correction > manual+pinned > manual > verified fact > derived 优先级正确；无法判定保留 open_question；
- [ ] manual/pinned 不被自动 supersede/merge/delete；
- [ ] summary revision 与 `memory_summary_items` 完全一致；可从 DB 重建；
- [ ] summary gate 校验 items 与 `record_ids_json` 预期集合一致；缺失/ stale 拒绝注入；
- [ ] summary item 变更会使旧 revision stale/superseded；`summary_rebuild` 幂等；
- [ ] summary 生成失败保留旧 revision；activate/rollback 有授权和事件记录；
- [ ] summary 注入前通过 `input_watermark + memory_summary_items` 门禁：items 完整性 + 所有 items `active+fresh`；
- [ ] summary 不一致/含 stale item 时重建；失败回退 fresh records/notes，不注入旧 summary；
- [ ] summary/hybrid/notes 的 token 拆分符合预算；summary 超限可截断/压缩；
- [ ] summary 模式下 pinned/manual 有独立预算且下一轮可见；
- [ ] citation 只接受本 turn 注入或读取过的 id；非法 citation 不增加 usage、不阻断回答；
- [ ] citation 解析失败仍写 injected_only exposure；只有 cited/read 增加 use_count；
- [ ] 删除/纠正后写 suppression，下一轮不再注入，且不会被后续抽取复活。

**量化门槛：** summary 注入超预算 = 0；non-memory prompt 前缀变化 = 0；删除后再次注入 = 0；summary item 变更后旧 summary 注入 = 0；pinned 不可见 = 0；citation 伪造导致的 usage 增长 = 0；summary 长度 p95 不超过配置预算。

**证据：** 去重/冲突/回滚测试、summary 重建报告、summary gate 完整性测试、citation/exposure 正负向测试、删除复活测试、token 预算报告。

### 8.5 M4：工具、API 与 UI

**退出条件：**

- [ ] `memory_search`、`memory_read`、`memory_session_context` 只读且受 scope/kind/tag 限制；
- [ ] `memory_add`/`memory_correct` 只在用户明确请求时写入；`memory_forget` 默认关闭；
- [ ] delete/restore/reset/session mode 使用管理员/本机授权，不能只凭 `workspace_path`；
- [ ] revalidate/freshness sweep 有管理员授权、事件记录和失败重试；
- [ ] API 分页、参数上限、workspace 绑定、错误码和兼容接口测试通过；
- [ ] Web/TUI 正确展示来源、scope、freshness、usage、job、recall trace、why/why-not；删除二次确认；
- [ ] 非当前 workspace 不可见；子 agent 无写权限；错误不泄漏 secret。

**量化门槛：** 未授权 destructive API 成功 = 0；跨 workspace 可见记录 = 0；前端 build/test 失败 = 0。

**证据：** CLI/Web E2E、权限负向测试、接口兼容测试、前端截图或测试报告、导出脱敏检查。

### 8.6 M5：Shadow 评估与逐项目上线

**退出条件：**

- [ ] shadow 运行覆盖 10-20 个真实项目会话，至少一个完整工作日/多个 idle 周期；
- [ ] 完成人工标注，统计真阳性、假阳性、遗漏、重复、correction、citation、injected_only exposure、pinned 可见性、summary rebuild 和敏感数据命中；
- [ ] 至少一个真实项目完成 `on` + `notes`，再切 `hybrid`；每次只改一个维度；
- [ ] 完成 `mode=off`、`notes`、summary revision 回滚演练；
- [ ] 监控、告警、导出、备份、迁移手册和用户说明已更新；
- [ ] owner 明确签署上线结论。

**量化门槛（初始门禁，M0/M5 校准）：**

| 指标 | 门槛 |
| --- | --- |
| 自动抽取明显错误率 | < 10% |
| secret 泄漏 | = 0 |
| 跨项目泄漏 | = 0 |
| `off` 行为差异 | = 0 |
| 非 memory stage 的 prompt 前缀变化 | = 0 |
| 注入 token 超预算 | = 0 |
| 删除后再次注入 | = 0 |
| 同一 source 重复提取 | = 0 |
| stale summary 注入 | = 0 |
| stale/unverified 记录默认注入 | = 0 |
| summary item 变更后旧 summary 注入 | = 0 |
| pinned/manual 在 summary 模式下不可见 | = 0 |
| SQLite busy 导致 health 死锁 | = 0 |

### 8.7 v1.1 能力门禁（不阻塞 v1）

- [ ] `memory_handoffs` claim-once 在单事务内完成，TTL 到期不再注入；
- [ ] handoff 只带 source refs，不复制完整会话正文，不携带工具授权；
- [ ] tiered brief 先扣安全框架/pinned/rules/footer，再按 L0/L1/L2 分配预算；
- [ ] access-weighted retention 不改变 semantic/procedural 的自动衰减规则；
- [ ] RRF explain 记录 stream/rank/fusion，不保存完整 query 或记忆正文；
- [ ] cross-project profile 需要多项目证据或用户确认，forget 后不复活；
- [ ] 每个 v1.1 能力都有独立开关、回滚路径和 v1 基线对照。

### 8.8 验收证据包

每个阶段结束必须提交：

1. 测试命令、退出码和失败重跑记录；
2. 基线 diff 或 prompt hash 对比；
3. 迁移/重建/回滚报告；
4. 安全检查结果（secret、跨 scope、未授权 API）；
5. 观测指标和原始数据位置；
6. summary gate/invalidation、pinned 预算、exposure/usage 的专项报告；
7. 未关闭风险和 owner 签字。

## 9. 不应作为验收证据的内容

- 只看“能生成摘要”，不看来源和错误率；
- 只看 summary 文本，不验证 item 完整性、失效和 rebuild；
- 只看 citation，不验证 injected_only exposure 与 retention 影响；
- 只跑单元测试，不跑 prompt 顺序和 canonical transcript 回归；
- 只在一个空项目验证，不验证中文路径/空格/Windows；
- 只看平均延迟，不看 SQLite 锁和 health 死锁；
- 只看注入成功，不看删除后是否仍被注入；
- 只看模型回答“看起来对”，不看引用和证据来源。

### 9.1 2026-11-25 运行时闭环回归补充

以下用例已加入对应包，作为 §15-GAP-RT 的回归门槛：

```text
memoryruntime:
  TestConsolidationForceAfterSucceededSameInterval
  TestManualAndSessionEndConsolidationDoNotNoop
  TestConsolidationRetryAfterFailedSameInterval
  TestConsolidationFailedExhaustedBecomesDeadLetter
  TestCurrentSessionMemoryEntersSummaryAfterForcedConsolidation
  TestBacklogClassificationAndControlledRecovery
  TestClassifyBacklogJobDoesNotLeakRawError
  TestBacklogRecoveryDryRunAndApply
  TestMemoryAPIBacklogPreviewAndRecoveryRequiresConfirm
  TestMemoryAPIManualConsolidationUsesSessionFocus
  TestLLMExtractorAcceptsWrappedJSONObject
  TestLLMExtractorRejectsUnrelatedJSONObject
  TestLLMExtractorUsesJSONModeWhenProviderSupportsIt
  TestSelectForInjectV2UsesCJKQueryTerms
  TestRecallQueryTermsProtectEachSegment
  TestLegacyBackfillPreviewAndApply
  TestLegacyBackfillSkipsCaptureBackedSessions
  TestParseMemoryBackfillOptions

compactruntime/contextmgr:
  TestMaybeCompactTriggersMemoryRefreshBarrier
  TestMaybeCompactCheckpointInvalidatedByMemoryRevisionChange
  TestSelectCompactionDurableContextDropsRevisionedProjectMemory
  TestCompactMessagesDropsRevisionedProjectMemoryBody

cmd/aicli/commands:
  TestLocalWebMemoryStatusAndRecallTrace
  TestLocalWebMemoryModeOffDoesNotExposeStore
  TestParseMemoryBacklogOptions
```

隔离验证（真实库副本，不写真实库）：

```text
summary revision 3 -> 4
promoted 173
current session active 141 -> summary selected 7
repeat forced consolidation status=skipped reason=already_succeeded
remaining 11 candidates: sensitivity=private (安全过滤)
```

### 9.2 2026-11-25 新二进制主链路 E2E

> **证据边界（2026-11-26）**：v14 已完成真实 provider ConPTY 双会话 PASS（`20261126-095152`，25/25），覆盖首会话 capture → digest → phase1/v2 → phase2 → summary，第二会话注入/模型召回，以及第二会话 recall trace 与 `memory_usage` 的 durable turn 连接；v13/v12 结果保留为上一版证据，v8–v11 未逐版本复跑。
>
> v14 产物中两个会话的 digest 均为 done，capture chain `fully_linked=2`；第二会话 `trace_turn_id=turn_3c37d3b5...`、`usage_same_turn=4`、`usage_by_kind={injected_only:4}`。历史真实库中的 `trace_*` turn_id 未回填，该 E2E 关闭的是新写入路径。
>
> G4/G5 的代码级测试与 API 存在，不等于 Project Memory v1 release gate 通过。隔离/合成模型调用、包测试和单次 HTTP E2E 也不能替代固定质量语料、同 corpus HTTP/CLI/tool、真实库运营与跨端验收。v1 发布范围与当前执行顺序见 `29`，当前缺口见 `25`。

候选二进制：

```text
backend/.tmp/aicli-memory-core-20261125.exe
sha256=4a1a2c2fcda37850a82e7fd9629b0c250fa716e24036a541fb1e46f04e9bf4a1

backend/.tmp/aicli-memory-core-20261125-v2.exe
sha256=4019686283a3636ec518209d172b6225fcd00828cf093d8540329170915ef14e

backend/.tmp/aicli-memory-core-20261125-v3.exe
sha256=72a3ee406f7793d58b31a0d11ad6c33511017cf326d40ad3adbdf2df31cb0e3a

backend/.tmp/aicli-memory-core-20261125-v4.exe
sha256=67e2a52184753c87981f5e6a3a88d44efbaaa1622f2ed5e2a8cfd1b1d6763da6

backend/.tmp/aicli-memory-core-20261125-v5.exe
sha256=3196b51cbc0f172b2c7a93825b2c7aaed768a2e34c6a82a925a4b7e6bbfa9607

backend/.tmp/aicli-memory-core-20261125-v6.exe
sha256=ee2c460fdd7964c90dae4ad6db0f2e0c5db55b1e84d6093d952690a672cba5b1

backend/.tmp/aicli-memory-core-20261125-v7.exe
sha256=22569f15babeddfc2f98ea87fafdc8b4053a8dac05582ce784e9ac5782b05ae6

backend/.tmp/aicli-memory-core-20261125-v8.exe
sha256=f4e6acf2602e1b55b2a5c7e06aeb0975d321b437044faf18cb466ebb999f2812

backend/.tmp/aicli-memory-core-20261125-v9.exe
sha256=ac0381440378b9f21d68bc2dcdfe8e6e8b2759e59e18e764d7c4828ad150ed6e

backend/.tmp/aicli-memory-core-20261125-v10.exe
sha256=5733ba0f491f3c61f9c77e469f1971b41e06d156a18f881e8a6ad7c10d46ef46

backend/.tmp/aicli-memory-core-20261125-v11.exe
sha256=35592ea6ade1761ddb2a6815eed093b9ef12988711efa554e8277234fe6655a6

backend/.tmp/aicli-memory-core-20261125-v12.exe
sha256=ba2af6ad5291d392fd80534db9133a548b63247a721652a4153b85140c3e5957

backend/.tmp/aicli-memory-core-20261126-v13.exe
sha256=ba36b3c4e1cb9dcb3c0dd040838192662a24c6003dd3bc8dc01fad14328d492d

backend/.tmp/aicli-memory-core-20261126-v14.exe
sha256=9de5e735bae63d8e82220fdffa14c9106ac8ef80a5e873f4e06a8c9c40d7e093
```

ConPTY 真实 provider 双会话：

```text
py -3 backend/scripts/memory-conpty-e2e.py \
  --exe backend/.tmp/aicli-memory-core-20261125.exe \
  --provider magpie --model auto/deepseek-v4.1-flash-1017 \
  --reasoning max --timeout 240

RESULT: PASS failed=[]

# v2（含 history backfill）重跑
RESULT: PASS failed=[]
ARTIFACTS: 20261125-212848

# v3（含独立 L1 rollup recovery）重跑
RESULT: PASS failed=[]
ARTIFACTS: 20261125-213851

# v4（含 due capture job 直接查询）重跑
RESULT: PASS failed=[]
ARTIFACTS: 20261125-220635

# v5（含 dead-letter job/digest 原子收敛）重跑
RESULT: PASS failed=[]
ARTIFACTS: 20261125-222613

# v6（含 bounded 历史 dead-letter convergence）重跑
RESULT: PASS failed=[]
ARTIFACTS: 20261125-223217

# v7（含 lexical + entity RRF 融合）重跑
RESULT: PASS failed=[]
ARTIFACTS: 20261125-224141

# v12（累计候选；2026-11-26 重跑，含 lazy workspace maintenance/config refresh）
py -3 backend/scripts/memory-conpty-e2e.py \
  --exe backend/.tmp/aicli-memory-core-20261125-v12.exe \
  --provider magpie --model auto/deepseek-v4.1-flash-1017 \
  --reasoning max --timeout 300

RESULT: PASS failed=[]
ARTIFACTS: 20261126-092625

# v13（durable recall/usage turn identity；2026-11-26 重跑）
py -3 backend/scripts/memory-conpty-e2e.py \
  --exe backend/.tmp/aicli-memory-core-20261126-v13.exe \
  --provider magpie --model auto/deepseek-v4.1-flash-1017 \
  --reasoning max --timeout 300

RESULT: PASS failed=[]
ARTIFACTS: 20261126-093542

# v14（含 active-turn context snapshot 的 durable turn 传递；2026-11-26 重跑）
py -3 backend/scripts/memory-conpty-e2e.py \
  --exe backend/.tmp/aicli-memory-core-20261126-v14.exe \
  --provider magpie --model auto/deepseek-v4.1-flash-1017 \
  --reasoning max --timeout 300

RESULT: PASS failed=[]
ARTIFACTS: 20261126-095152
```

v12 历史产物关键值：schema v34；capture receipts materialized 2；首个 capture-backed digest/job/output receipt 全链路 `fully_linked=1`；capture-backed sources/entries 3；window summary 1；summary `active/fresh=1`；第二会话 provider request 含注入记忆，模型输出 CODE/BRANCH/DEPLOY 全部匹配。

v13 历史产物关键值：capture receipts materialized 2；两个会话 digest/rollup 均为 done，phase1_extract/v2、phase1_rollup、phase2_consolidate 各 2 个 succeeded，chain `fully_linked=2`；第二会话 `trace_turn_id=turn_a4d1105a...`、`usage_same_turn=4`、`usage_by_kind={injected_only:4}`。

v14 产物关键值：capture receipts materialized 2；两个会话 digest/rollup 均为 done，phase1_extract/v2、phase1_rollup、phase2_consolidate 各 2 个 succeeded，chain `fully_linked=2`；第二会话 `trace_turn_id=turn_3c37d3b5...`、`usage_same_turn=4`、`usage_by_kind={injected_only:4}`，详见 `recall-usage.json`。

隔离非交互主链路（独立 workspace/storePath）：

```text
capture receipts: materialized 2
digests: done 2 / rollup done 2
jobs: phase1_extract/v2 succeeded 2
      phase1_rollup succeeded 2
      phase2_consolidate succeeded 2
entries: active 10
summary: active/fresh revision 2
recall trace: candidate_count=4 filtered=0 injected=1
memory_usage: injected_only=4
recall answer: CODE=MEM-CORE-20261125 / BRANCH=release/memory-core
```

该 E2E 使用临时 workspace；真实 `.aicli/memory/memory.db` 未被该验证写入。

### 9.3 真实库备份与 dry-run

2026-11-26 使用 SQLite backup API 创建真实库一致副本，并在副本上完成
backlog/deadline/digest dry-run；未对真实库 apply/repair。具体计数、分类和
证据边界见 [`26-g0-real-db-backup-dryrun-20261126.md`](./26-g0-real-db-backup-dryrun-20261126.md)。
