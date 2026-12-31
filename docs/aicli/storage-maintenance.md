# aicli 本地存储维护与按龄会话清理

> 适用范围：本地 SQLite 文件库及 CLI HTTP 诊断文件。路径按当前配置解析，不等同于整个 `~/.aicli/`。
>
> **旧预演不能沿用。** 使用包含拆库保护的新版本，等相关进程正常退出后重新独占预演。占用报错不代表没有候选；不要强停进程或移除 SQLite 辅助文件。见[跨库复核实测](../analysis/home-storage-audit-20261230.md#跨库复核)。

所有 `prune-*` 命令默认只预演。保留近 7 天、清理孤儿数据且不压缩，按[第 8 节](#8-推荐运行手册)操作。不要加 `--fast`（跳过孤儿会话）或 `--compact-after`（执行 `VACUUM`）。

## 1. 数据分布

| 库 | 默认位置 | 主要内容 |
|---|---|---|
| 会话历史 | `~/.aicli/sessions/session_history.sqlite` | `sessions`、`session_messages`、`session_prompt_messages` |
| TUI cell 缓存 | `~/.aicli/sessions/session_cells.sqlite` | `session_cells`（可重建写穿缓存） |
| 会话 runtime | `~/.aicli/sessions/runtime/session_runtime.sqlite` | 运行事件、工具回执、缓存请求镜像、runtime state、旧版 mailbox/lease |
| 独立租约 | `~/.aicli/sessions/runtime/session_leases.sqlite` | 租约与心跳，独立文件只参与保护 |
| 用量分析 | `~/.aicli/sessions/runtime/usage_analytics.sqlite` | `usage_requests`、turns、tool calls、LSP、subagent、route 等 |
| Artifacts | `~/.aicli/sessions/runtime/artifacts.sqlite` | artifacts、checkpoints、checkpoint files、memory entries、blobs |
| Agent control | `~/.aicli/sessions/runtime/agent_control.sqlite` | agent 注册表、wake events、global mailbox |
| Background | `~/.aicli/sessions/runtime/background.sqlite` | 后台 job、job events |
| Team | `~/.aicli/sessions/runtime/team_store.sqlite` | teams、teammates、team events、task/wake/mailbox 历史 |
| Schedule | `~/.aicli/data/schedule/schedule.sqlite` | 自动化任务、pending messages、delivery history/intents |

各库的职责边界、核心表、跨库关联键与权威/派生关系见
[`storage-databases.md`](./storage-databases.md)；本文只讨论维护与清理动作。

实际路径由 CLI-local `sessionruntime.ResolvePaths` 与 `aiclipaths` 默认值解析；显式配置 `storePath` 时以配置为准。

## 2. 维护动作的区别

| 动作 | 作用 | 是否删除数据 | 是否回收文件空间 |
|---|---|---|---|
| 在线保留策略 | 新写入时按会话限制事件/回执/缓存条数和字节 | 会裁剪旧行 | 否，空闲页留在 freelist |
| `storage prune-runtime` | 清理 runtime 库内部的历史回执、缓存明细、旧事件和旧内联工具面 | 是 | 否 |
| `storage prune-sessions` | 按最后活动时间整场删除会话，并跨关联库级联 | 是 | 否 |
| `storage prune-background-events` | 按任务组回收无主后台事件，不依赖会话候选 | 是 | 否 |
| `storage compact` | 独占访问下 `VACUUM` | 否 | **是** |

删行释放的空闲页可由同一数据库复用。只有需要缩小文件时才另行考虑离线压缩。

## 3. 在线保留默认值

当前 runtime store 默认按会话保留：

- `session_events`：最近 2,048 条
- 单条事件 `payload_json`：最多 256 KiB（超限写 truncation stub）
- `session_tool_receipts`：最近 2,048 条 / 最多 8 MiB
- `cache_requests`：最近 4,096 条
- `agent_control_mailbox_records`：最近 2,048 条

这些限制只在新写入路径触发，不会自动回溯清理历史行。历史数据请使用下面的离线命令。

### 3.1 CLI HTTP 诊断文件

- 默认只记录筛选后的诊断字段、正文大小与 `body_capture` 状态。`chat` / `exec` 显式加 `--debug-http` 时，仅在进程启动后 15 分钟内采集完整、可解析且不超过 256 KiB 的 JSON 对象；先脱敏，再限制每份正文最多 32 KiB。仍可能包含对话内容，不应公开分享。
- 单个 HTTP 目录限 256 份或 64 MiB。同一日志根目录下，识别出的 HTTP 文件达到 512 MiB 时停止正文采集，达到 1 GiB 时停止写新文件，不挤掉近 7 天记录。预算在进程内同步；其他进程的写入在复扫时计入。
- 首次写入和之后间隔至少 30 分钟的写入触发扫描。只回收日期分区下已结束且归属匹配的其他会话中、超过 168 小时的 HTTP JSON。目录时间、会话结束与最后活动、文件时间和采集时间均须过期，文件名与内容必须匹配。当前目录、独立目录、重解析点、无法核验或超过 2 MiB 的单文件不删；不清空聊天记录、图片或导出。

## 4. 安全前置

1. 等待相关进程正常退出，维护期间避免自动重启或新的连接。如需恢复能力，先做所有涉及库的一致备份，命令不生成备份。
2. 用当前配置和新版本执行独占预演，核对路径、截止点、保护原因和预计行数。独占探测只是瞬时检查，不是贯穿清理的文件锁。非 Windows 不支持 `--require-exclusive`。
3. 确认范围后按同样参数加 `--apply`。每次启动独立计算截止点和候选，不会绑定上一次预演；中途有新写入、配置变化或间隔较长时需重新预演。
4. 检查退出码、各库或各批的实际删除量。逐库只读运行 `PRAGMA quick_check`，按相同保留期重新预演，核对新增过界和剩余候选。

> **`--older-than` 不是最终删除边界。** history 会话还要满足 `sessions.expires_at` 不在未来（见 6.3/6.4）；`UpdateState` 关闭/归档会话时会写入 `now + 30d` 的过期时间，所以仍在 TTL 宽限期内的会话即使超过 7 天也不会被删，报告表现为 `history_sessions>0` 但 `known_candidates=0`。同时 `--fast` 会跳过 orphan 扫描，此时 `orphan_candidates=0` 只表示「没扫」，不表示「没有」。要清理 7 天前的残留数据，必须去掉 `--fast`（orphan 扫描在数 GB 库上通常需要十几分钟）。

> `prune-sessions` **不是跨库原子事务**。某个库失败时，前面的库可能已经提交。保留报告，排除错误后重新预演并核对残留，不要假定所有库均已回滚。

## 5. `storage prune-runtime`

只处理 `session_runtime.sqlite` 内部的按会话保留，不删除整场会话。

```bash
aicli storage prune-runtime \
  --db "$HOME/.aicli/sessions/runtime/session_runtime.sqlite" \
  --dry-run --json
```

实际执行：

```bash
aicli storage prune-runtime \
  --db "$HOME/.aicli/sessions/runtime/session_runtime.sqlite" \
  --tool-receipt-rows 2048 \
  --tool-receipt-bytes 8388608 \
  --cache-request-rows 4096 \
  --event-rows 2048 \
  --streaming-event-retention 48h \
  --apply
```

参数：

| 参数 | 默认 | 说明 |
|---|---:|---|
| `--tool-receipt-rows` | 2048 | 单会话工具回执条数 |
| `--tool-receipt-bytes` | 8388608 | 单会话工具回执 message_json 总字节 |
| `--cache-request-rows` | 4096 | 单会话缓存请求明细条数 |
| `--event-rows` | 2048 | 单会话事件条数 |
| `--streaming-event-retention` | `48h` | `assistant_delta` / `assistant.reasoning` 按龄保留；`0` 关闭 |
| `--dry-run` | 由 `--apply` 决定 | 显式只统计、不删除；不能与 `--apply` 同时使用 |
| `--apply` | false | 实际执行删除 |
| `--json` | false | JSON 报告 |
| `--require-exclusive` | false | Windows 句柄级独占探测 |

该命令还会：

- 删除与 `UNIQUE(session_id, seq)` 重复的显式事件索引；
- 按龄删除 `assistant_delta` / `assistant.reasoning` 流式事件，保留最终 `assistant_message` 与工具事件；
- 清理历史内联 `stable_tool_surface_json`，迁移到内容寻址表；
- 不执行 `VACUUM`。

## 6. `storage prune-sessions`

按会话最后活动时间选择候选，并跨库级联删除。

### 6.1 基本命令

```bash
# 默认 dry-run；不会删除
aicli storage prune-sessions --older-than 30d --include-team --require-exclusive --json

# 实际删除
aicli storage prune-sessions \
  --older-than 30d \
  --include-team \
  --apply \
  --require-exclusive
```

### 6.2 参数

| 参数 | 默认 | 说明 |
|---|---|---|
| `--older-than` | `30d` | 支持 `30d`、`2w`、`72h`、`90m` |
| `--apply` | false | 缺省只 dry-run |
| `--fast` | false | 仅 apply；跳过 orphan 全表扫描和预计行数统计，按候选 ID 走索引化删除 |
| `--profile` | false | 输出候选/保护/各库阶段耗时 |
| `--compact-after` | false | apply 成功后立即执行 `storage compact --target all` |
| `--compact-force` | false | 即使 freelist=0 也执行 VACUUM；仅 `--compact-after` 生效 |
| `--compact-skip-integrity-check` | false | VACUUM 时跳过 quick_check；仅 `--compact-after` 生效 |
| `--include-orphans` | true | 包含 history 已不存在、其它库仍有数据的 orphan 会话 |
| `--include-team` | false | 纳入 Team 候选发现和级联删除；不影响活跃保护 |
| `--require-exclusive` | false | 预演也做 Windows 独占探测；Windows 上 `--apply` 自动开启 |
| `--timeout` | 1800 秒 | 总超时 |
| `--json` | false | JSON 报告 |

### 6.3 候选选择

候选分为两类：

1. **history 候选**：`sessions.updated_at < cutoff`，且 `expires_at` 不在未来；
2. **orphan 候选**：history 中没有对应行，但从 runtime、cells、usage analytics、artifacts、agent-control、background、schedule（以及启用时的 team）计算出的最近活动时间仍早于 cutoff。

因此即使历史库已经清理过，runtime/analytics 中残留的孤儿会话仍会被发现。

### 6.4 活跃保护

候选中满足任一条件即跳过：

- runtime 状态为 `running / waiting_approval / waiting_input / rewinding`，且 `updated_at` 在最近 24 小时内；
- 运行状态近期更新或时间不明；合库或独立租约未过期、近期心跳或租约时间不明；
- background job 状态不是终态；
- 活跃且未关闭的 Agent（含父/根会话），或注册、唤醒、邮箱有近期活动或时间不明；
- schedule task 为 `active` / `paused`，或 lease 未过期；
- 活跃 Team 或成员，即使未要求删除 Team 数据；
- 其他 Profile 历史库已有同 ID 的会话、清退未完成、关联表存在近期活动等。

独立租约、拆分的 Agent 注册和邮箱、另行发现的旧控制库及 Profile 历史库只用于保护，不因发现这些文件而新增删除目标。核对解析出的路径；解析配置失败或使用不支持的 DSN 时停止。

Windows 在扫描前和执行写入前探测全部参与库，按文件身份去重并检查变化。执行只复核本次扫描选出的 ID，不扩大范围。保护发生变化则中止；历史库在写事务内再次比对归属、时间、TTL、会话代际和清退状态。

### 6.5 删除范围

| 库 | 删除内容 |
|---|---|
| history | `session_messages`、`session_prompt_messages`、`sessions`，以及 `<session-artifacts>/<id>` 目录 |
| cells | `session_cells`（可重建的 TUI 写穿缓存） |
| runtime | `session_events`、`session_tool_receipts`、`cache_requests`、`session_runtime_state`、`agent_control_mailbox_records`、`session_actor_leases` |
| analytics | `usage_requests`、`usage_sessions`、`usage_turns`、`usage_tool_calls`、`usage_session_turn_keys`、`usage_lsp_requests`、`usage_lsp_first_publish`、`usage_render_fence_drops`、`usage_routes`、`usage_subagents`、legacy 表 |
| artifacts | `artifacts`、`checkpoints`、`checkpoint_files`、`memory_entries`；无引用的 `blobs` 会被删除，仍被其它 checkpoint 引用的 blob 保留 |
| agent-control | `agent_control_agents`、`agent_control_agent_wake_events`、`agent_control_global_mailbox_records` |
| background | `background_jobs`、`background_job_events`，提交后回收这些作业在配置日志目录下的输出和运行文件 |
| schedule | `schedule_tasks`、pending messages、job runs、delivery history/intents |
| team（可选） | teams、teammates、team events/signals、task records、wake/mailbox 历史 |

归档库有两种布局。支持 FTS5 的新库使用 v6 外部内容索引，删除主记录时由触发器同步移除索引，旧版程序不能打开 v6。已有 v5 不自动迁移；若存在旧版 `artifacts_fts`，会话清理仅同步删除归档 ID 和会话 ID 都与待删除主记录匹配的副本。缺少主记录的索引项没有可信时间，不按 7 天推断。不要手工改动 FTS 内部表。

历史库默认仍是 v9，`session_prompt_messages` 保存模型输入。**实验性的 v10 仅供隔离新库**：存储层 `PersistentSessionStorageConfig.WritePromptReferences` 须显式启用，CLI 不默认启用，已有 v9 库不会切换。旧程序不会可靠拒绝 v10，不能混用。关闭写入开关只让新行恢复内联，仍须保留兼容读取端。

v10 中 `byte_count` 是展开后的长度；`ref_seq` 非空时须按同一会话、代际、序号和摘要从 `session_messages` 解析。不能将空 `payload_json` 当作可删行。整场删除时先删投影；单独改写或删除被引用的历史行时触发器先还原投影。单会话快照会校验并展开引用，校验失败则不生成快照。此策略不改变原有外置消息文件的备份要求。

### 6.6 报告字段

```json
{
  "status": "planned",
  "cutoff": "2026-10-03T22:34:47Z",
  "history_sessions": 143,
  "known_candidates": 0,
  "orphan_candidates": 1485,
  "protected_candidates": 0,
  "candidate_count": 1485,
  "candidate_samples": ["..."],
  "stores": [
    {
      "name": "runtime",
      "status": "planned",
      "tables": [
        {"table": "session_events", "rows": 431403},
        {"table": "session_tool_receipts", "rows": 45021}
      ]
    }
  ]
}
```

- `status=planned` 表示 dry-run；
- `status=pruned` 表示执行完成，实际删除数可能为零；
- `status=blocked` 表示执行被阻止；若入口独占探测失败，只输出错误并以非零状态退出；
- `status=partial` 表示至少一个库失败，需修复后重跑；
- `known_candidates` 是 history 命中的会话；
- `orphan_candidates` 是 history 已无对应行的会话；
- `guard_paths` 为额外保护路径；`protected_candidates` 按会话去重，`protection_counts` 按原因分别计数，不能相加作为保护总数；
- 各 `tables[].rows` 是 dry-run 预计删除行数或 apply 实际删除行数。

### 6.7 `storage prune-background-events`：无主任务事件

这是独立命令，不依赖 `sessions` 或会话候选。默认按配置定位后台库，可用 `--db` 指定已有文件。`--older-than` 默认和最小值都是 `7d`。默认只预演，`--apply` 强制独占探测，目前仅支持 Windows 执行删除。

- 只处理 `background_jobs` 中已不存在的非空 `job_id`。整组所有 `created_at` 都要可解析、非零且严格早于截止点。混有近期、等于边界或时间异常的事件，整组保留。
- 执行前再次探测，随后每批最多 500 组，写事务内重查主记录、时间与行数。恢复主记录或组发生数量变化时跳过；删除数量不符则回滚本批。只删 `background_job_events`，不删任务、日志或会话。
- `candidate_jobs` / `deleted_jobs` 表示候选和已清理的**事件组**，`candidate_events` / `deleted_events` 是事件行数。JSON 另报 `committed_batches`、`max_batch_ms`、`peak_wal_bytes`（批后采样）和 `free_pages`。`partial` 时已提交批次不回滚，排除错误后重新预演剩余组。

## 7. `storage compact`

仅在另有缩小文件的需求时，安排独占压缩：

```bash
aicli storage compact --target all --require-exclusive
```

只压缩个别库：

```bash
aicli storage compact --target runtime --require-exclusive
aicli storage compact --db "$HOME/.aicli/sessions/runtime/session_runtime.sqlite" --require-exclusive
```

`compact` 不会决定删什么，只执行 `VACUUM`。没有先删除数据时，它不会显著缩小文件。

## 8. 推荐运行手册

**Windows：保留近 7 天，不压缩。** 按第 4 节取得维护窗口后，使用新版本一次处理一项。以下命令均不删除数据：

```bash
aicli storage prune-background-events --older-than 7d --require-exclusive --json
aicli storage prune-sessions --older-than 7d --include-team --require-exclusive --json
```

对成功预演且确认范围的项目，原命令末尾追加 `--apply`。建议先处理无主事件，再对会话重新预演。任一步报错即停，查看该步报告。执行后检查完整性并复跑预演。`prune-runtime` 会在保留会话内部按其他规则裁剪，不能代替这两项，也不属于此流程。

## 9. 常见问题

### 9.1 dry-run 很慢

旧路径会扫描 runtime events、tool receipts、analytics、artifacts、agent-control 等库；数 GB 库几分钟是查询缺口，不是命令功能必须经过的验证。表里有大量 `(session_id, ...)` 复合索引，但按时间求 `MAX()` / `GROUP BY` 时时间列通常是第二列，SQLite 仍需扫完整索引。实测 2.78 GiB runtime 库上 `session_events` 分组约 6–16 秒、`session_tool_receipts` 可能超过 20 秒；预演又会对每张表做 `COUNT(*)` 统计，进一步放大耗时。

`--apply --fast` 使用小表汇总判断近窗口活跃会话，再对候选 ID 用现有 `(session_id, ...)` 索引做精确探测；不做全库 orphan 分组、不逐表预统计。若确需保留完整 orphan 报告，仍可跑默认 dry-run，并加 `--profile` 看 `candidate_last_seen` / `protection` / `store_*` 各阶段耗时。

数据库中的时间索引情况：多数库有 `(session_id, created_at)` 或 `(session_id, started_at_unix_nano)` 类索引，适合按会话 ID 删除，但不适合独立按 cutoff 找「最近 7 天活跃会话」；`session_events` 只有 `(session_id, seq)`，没有 `created_at` 前导索引。强行补 `created_at` 索引会拖慢写入并增大数 GB 库，当前优化选择复用现有覆盖表与会话 ID 索引，而不是新增全库时间索引。

### 9.2 为什么 `history_sessions` 有 143，但 `known_candidates=0`

说明当前历史会话都还没有超过阈值；真正可清理的是 runtime/analytics 等库中的 orphan 会话（history 行已被 TTL 清掉）。这是当前版本最常见的形态。

### 9.3 为什么 `protected_candidates=0`，但仍有一些 running 会话

保护数只统计进入按龄候选后又被排除的会话。近期活跃的会话可能根本没进入候选。陈旧的 `running` 状态不会永久阻止清理，但仍会检查保留期内的活动、租约等信号。

### 9.4 为什么 team 没被清理

team store 默认跳过；需要显式加 `--include-team`。active team 会自动保护。

### 9.5 删除后磁盘没有变小

数据库空闲页保留供后续写入复用，不等于操作系统新增可用空间。

### 9.6 `require-exclusive` 报占用

等待 aicli / runtime-server / scheduled 或其它 SQLite 客户端正常释放句柄，再重新独占预演。不要强停进程，也不要跳过保护重试。

### 9.7 想更激进地清理

首次核对可先用更短阈值 dry-run 对比：

```bash
aicli storage prune-sessions --older-than 7d --include-team --json
aicli storage prune-sessions --older-than 14d --include-team --json
```

仅用于比较；实际维护请按第 8 节重新独占预演。

### 9.8 删除是否可恢复

所有清理动作都没有回收站。`prune-sessions` 还可能清理对应会话的外置文件和任务日志。需要可恢复性时先自行备份。

## 10. 相关实现与测试

- `backend/cmd/aicli/commands/storage_prune_runtime.go`
- `backend/cmd/aicli/commands/storage_prune_sessions.go`
- `backend/cmd/aicli/commands/storage_prune_paths.go`
- `backend/cmd/aicli/commands/storage_prune_background_events.go`
- `backend/cmd/aicli/commands/chat_http_retention.go`
- `backend/internal/artifact/fts.go`
- `backend/internal/sessionpurge/`
- `backend/internal/chat/runtime_retention.go`
- `backend/internal/chat/sqlite_storage_prompt_refs.go`
- `backend/internal/chat/session_runtime_store_batch.go`
- `backend/internal/chat/session_runtime_store_cache.go`

测试：

```bash
go test -p 1 ./internal/sessionpurge ./internal/contextmgr ./internal/artifact -count=1
go test -p 1 ./internal/chat -count=1
go test -p 1 ./cmd/aicli/commands -run 'TestStoragePrune|TestParsePruneSessionsAge|Test.*RuntimeHTTP' -count=1
```

## 11. 相关文档

- [SQLite WAL 损坏根因与离线压缩](../analysis/sqlite-wal-corruption-and-offline-compaction-20260926.md)
- [aicli 会话导出与导入](./session-export-import.md)
- [automation tasks 数据存储设计](../automation-tasks/data-storage-design.md)
