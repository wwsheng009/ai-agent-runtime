# 用户目录 `.aicli` 存储实测（2026-12-30 UTC）

范围：本机用户主目录的 `.aicli`，不含仓库的 `./.aicli`。以 03:18 UTC 的目录扫描为基线；用户目录下的临时文件和桌面应用数据另列，不计入此基线。SQLite 和日志在运行中分批只读取样，不是跨库原子快照。仅汇总数量和大小，不记录具体会话、请求、凭据或内容哈希。

**18,748 个文件共 8,857.53 MiB（8.65 GiB），99.62% 在会话、聊天日志和 Profile 目录。** `cache/` 只有约 4 KiB。重复主要发生在记录和字段层面。清存量应优先复核失去会话或任务主记录的明细；控增量应优先限制 HTTP 正文和召回消息中的元数据。

## 7 天清理结果

| 对象 | 累计已删除 | 保留边界 |
|---|---:|---|
| Mesh 文件、Python 缓存 | 467、7 个文件 | 不按整个目录的修改时间删除 |
| 用量明细 | 156,062 条 | 不是会话正文 |
| 旧 Agent 控制库唤醒事件 | 210,343 条 | 未按事件类型清空注册表或邮箱 |

已清理库的完整性检查通过。清理记录中新增的 **111.88 MiB 是库内可复用空间，不是 C 盘新增可用空间**。未压缩数据库、未强停进程，也未使用 `--fast`。

04:12 UTC 复扫：19,295 个文件，8,937.06 MiB（8.73 GiB），C 盘可用约 15.67 GiB。`chat-logs/` 增至 1,208.75 MiB，仍无超过 7 天的文件；`profiles/` 增至 546.93 MiB。扫描期间仍在写入，前后目录差值不能衡量清理效果。Mesh 再次预演（`gc --stale-ttl 168h --keep-days 7`）只列出 114 个租约；[租约过期不受 7 天限制](../../backend/internal/mesh/cli.go#L1420)，复扫未见超过 7 天的租约文件，未执行该批。

04:23 UTC 再次只读执行 `PRAGMA quick_check`，旧 Agent 控制库与用量库均返回 `ok`，当时库内空闲页分别为 505.21 和 257.00 MiB，含原有空间。历史、后台、运行、独立租约、拆分 Agent 与邮箱库仍被占用。

**仍未删除的两批数据**：补齐跨库保护后的非独占预演曾有 **470 个会话候选**；后台独立预演曾有 **206,604 个无主任务组、1,901,471 条事件**。这些是运行中的取样，不是批准执行的静态清单。与下文各时间点的数字有重叠，不可相加。

06:06、06:07 UTC 分别用当时源码执行 `prune-sessions` 和 `prune-background-events` 的 7 天独占预演，在 `session_history.sqlite`、`background.sqlite` 上均返回 `database file is held by another process`（CLI 退出码 2）。两项都未进入删除阶段。待正常释放后，按[维护手册](../aicli/storage-maintenance.md#8-推荐运行手册)重新预演，不复用之前的候选数。

06:44 UTC 复查，这两个文件的 Windows 只读零共享探测仍返回错误 32，未执行 `--apply`。06:44–06:45 UTC 以 `mode=ro` 再次检查 `usage_analytics.sqlite` 和旧 `agent_control.sqlite`，`PRAGMA quick_check` 均为 `ok`，库内空闲页分别为 255.89 和 505.21 MiB。

## C 盘复测与开发缓存

06:40–06:42 UTC 分批扫描，跳过重解析点。此时 `.aicli` 共 19,698 个文件、9,061.85 MiB，其中 `sessions/` 7,150.2 MiB、`chat-logs/` 1,277.2 MiB、`profiles/` 600.7 MiB。日志没有修改时间超过 7 天的文件。以下目录不计入 `.aicli`：

| 目录 | 扫描时 MiB | 处理 |
|---|---:|---|
| `%LOCALAPPDATA%/go-build` | 12,647.34 | 用 `go clean -cache` 清理可重建的编译缓存，不清模块依赖；命令结束时目录剩余 94.45 MiB，包含独立可执行文件 |
| `%TEMP%` | 4,517.63 | 仅约 0.10 MiB 的 `.tmp` 修改时间超过 7 天，最近一天仍有访问记录，保留。扫描有 2 处读取错误 |
| `Downloads/` | 4,950.59 | 超过 7 天的 `.db` 和 `.sqlite3` 合计约 2,703 MiB，不能当安装包；未确认用途的可执行文件及压缩包也保留 |
| `~/.cache/` | 2,286.85 | 主要为其他应用目录，未批量删除 |

**06:42:44–06:43:30 UTC，C 盘可用空间从 10.326 GiB 增至 22.599 GiB，净增 12.273 GiB。** 这是命令前后的卷空间差值，含并发写入的影响。清理前已确认没有正在执行的 Go 构建。后续构建会重新生成缓存，首次构建会较慢。

清理缓存前，`./internal/sessionpurge`、`./internal/chat` 全包测试通过；随后复跑 `TestPromptReferencesStorageParity`、`TestPromptReferencesVersionAndRollback` 和 `./cmd/aicli/commands` 的 `TestStoragePrune|TestParsePruneSessionsAge|Test.*RuntimeHTTP` 均通过。CLI 为定向回归，非全包测试。

## 文件与用途

| 相对路径 | MiB | 内容 |
|---|---:|---|
| `sessions/` | 7,146.40 | 默认会话、运行时、归档、作业、分析等，含 WAL 等附属文件 |
| `chat-logs/` | 1,166.94 | 按日期和会话分目录的 HTTP 记录、事件 JSONL、主日志、调试信息等；扫描时没有修改时间超过 7 天的文件 |
| `profiles/` | 510.40 | `minimal` 约 480、`solo` 约 30；含独立 `agents/default/sessions/`，不是整库备份 |
| `data/`、`remote-tools/` | 13.76、11.36 | 用量账本、调度、消息、团队、远程任务等；远程工具还包含认证材料 |
| 其余 | 约 8.68 | Agent 资源、计划、运行日志、进程发现信息和配置等 |

小目录包括 `.agents/`、`plans/`、`logs/`、`mesh/`、`workspace/`、`cache/`、`certs/`。根目录另有模型、运行参数、工作区和信任配置，以及登录和连接器凭据；不是清理缓存的对象。默认路径见 [paths.go](../../backend/internal/aiclipaths/paths.go)，会话日志布局见 [logger.go](../../backend/cmd/aicli/commands/logger.go)。

### 默认 `sessions/` 下的大文件

| 文件 | 文件 MiB | 空闲页 MiB | 主要表或索引的页占用（MiB） |
|---|---:|---:|---|
| `session_history.sqlite` | 2,279.69 | 378.63 | 消息 1,600.63、模型视图 260.12；另有会话元数据和索引 |
| `runtime/session_runtime.sqlite` | 1,937.57 | 1.29 | 事件 1,025.13、工具回执 797.29、工具定义内容 33.34 |
| `runtime/background.sqlite` | 993.32 | <0.01 | 任务事件 767.42、两个同列索引各 107.91、任务 9.42 |
| `runtime/artifacts.sqlite` | 684.04 | 0.43 | 归档 280.79、全文索引的内容表 287.60、倒排索引数据 78.10、检查点 35.56 |
| `runtime/agent_control.sqlite` | 510.46 | 393.34 | 唤醒事件 56.41、相关索引约 56；210,190 / 211,019 条为 `upsert`，不是已证实的相同内容 |
| `runtime/usage_analytics.sqlite` | 369.31 | 257.70 | 请求 28.77、工具统计 27.89、`analytics_legacy_*` 连同相关索引约 30.82 |
| `runtime/supervision/supervision.db` | 201.48 | 149.68 | 生命周期通知及索引 |
| `session_cells.sqlite` | 80.46 | <0.01 | 转录渲染单元及修订 77.42 |

**口径**：文件大小为文件长度，不等于 NTFS 分配量。表和索引来自只读 `dbstat` 的 `aggregate=TRUE`，含页内开销；下文内容字节不含索引等开销。默认 `sessions/` 的数据库合计已有 **1,182.29 MiB** 空闲页（各库 `freelist_count × page_size`），包含早先清理后产生的空间。只能由所在库复用，不等于 C 盘可用空间；未执行 `VACUUM`。

### 有没有整份大文件重复？

03:26–03:27 UTC 复扫 `.aicli` 时为 18,803 个文件、8,869.48 MiB。其中 **146 个至少 1 MiB 的文件**共 8,040.16 MiB。先按字节长度分组，再对 5 组同长度的 14 个文件计算 SHA-256，复核读取前后的大小和修改时间。没有读取失败、文件变动或整文件相同的匹配。该结论不覆盖小文件，也不代表库内记录没有重复。

`sessions/session_runtime.sqlite` 是 0 字节空文件，真正存数据的是下一层 `sessions/runtime/session_runtime.sqlite`。`sessions/session-artifacts/` 另有 29 个 JSON 共 29.84 MiB，存放[超出内联上限的消息](../../backend/internal/chat/sqlite_storage.go#L3187)，不应当成导出备份删除。

## 哪些内容确实存了多份

以 SHA-256 比对原始字节。会话消息限定相同 `session_id`，工具回执还要求相同 `tool_call_id`。每条副本至多计一次，未读入外置消息。以下统计不等于可以安全删除的字节数。

| 存储范围 | `sessions` 数 | 与历史消息完全相同的 prompt 行 / 总行数 | 重合 MiB | 与历史工具消息完全相同的回执 / 总行数 | 重合 MiB |
|---|---:|---:|---:|---:|---:|
| 默认 | 365 | 24,403 / 25,600 | 233.32 | 33,683 / 87,642 | 288.84 |
| `minimal` | 42 | 7,338 / 7,370 | 44.83 | 7,787 / 7,835 | 62.22 |
| `solo` | 6 | 406 / 418 | 1.92 | 218 / 218 | 1.15 |
| 合计 | 413 | 32,147 / 33,388 | **280.07** | 41,688 / 95,695 | **352.21** |

- 三个会话注册表的 ID 交集两两为空。`minimal` 的历史库 215.38 MiB、运行库 165.03 MiB，不能因为文件同名就删除。
- `session_messages` 是权威历史，`session_prompt_messages` 还包含**只在模型视图里存在的压缩摘要**。不能清空后从原始消息直接重建。适合把相同部分改为引用，保留独有摘要与顺序。见 [投影恢复](../../backend/internal/chat/sqlite_storage.go#L2776)。
- `session_tool_receipts.message_json` 负责工具结果恢复。默认库按 `content` 单字段比对另有 34,027 条命中（195.45 MiB，**与上表重叠**）。不能因为部分回执已进入历史而批量删回执。
- 旧版[写入分析](storage-write-path-and-duplication-analysis-20261106.md)中的三个大项已变化：默认库只有 571 条非空 `preview_json`（8.08 MiB），与本行正文完全相同的为 0；`cache_requests` 为 0 行；27,396 条用量工具记录中，顶层 `output`、`protocol_result`、`render_output` 均为 0 个。见 [相同预览不再写入](../../backend/internal/chat/sqlite_storage.go#L3197)。

### 默认历史消息中，元数据比正文更大

03:29–03:34 UTC 逐条解析 JSON。第一列大小取原始载荷，其余字段按排序、紧凑、不转义中文的 UTF-8 JSON 单独计量，不能相加还原文件长度。

| 来源 | 非空记录 | 原始载荷 MiB | `metadata` MiB | `content` MiB |
|---|---:|---:|---:|---:|
| 历史库内联消息 | 164,560 | 1,432.58 | 731.80 | 605.85 |
| 历史库外置 JSON | 29 | 29.84 | 26.22 | 3.48 |
| 运行库工具回执 | 87,642 | 716.56 | 208.91 | 491.47 |

内联历史消息中，按同会话、同字段、相同规范化值统计至少 1 KiB 的后续副本：

| 元数据字段 | 字段总量 MiB | 重复次数 | 重复 MiB |
|---|---:|---:|---:|
| `reasoning_details` | 392.93 | 1,813 | 22.30 |
| `tool_metadata` | 139.41 | 1,927 | 3.53 |
| `recall_artifacts` | 80.95 | 417 | 53.15 |

**值得优先改的是归档召回时复制整份元数据，而非直接删最大字段。** 采样时的旧实现除了 ID、摘要和预览，还会复制 `hit.Metadata`。以归档 ID 关联 `artifacts.metadata_json`，对排序紧凑 JSON 做 SHA-256 比对：

- 641 条内联消息的 1,742 次召回中，1,740 次元数据与归档相同，79.51 MiB；另外 2 次未找到来源。
- 全部 29 个外置文件都与历史表路径、字节数和校验值一致。22 个含召回结果，66 次命中仅涉及 13 个归档 ID，元数据全部与归档相同，22.72 MiB。仅嵌套的 `tool_metadata.rows` 和 `digest` 就占 12.35 和 9.49 MiB。
- **两处共 1,806 次、约 102.23 MiB 重存归档元数据**，与上表的同会话重复有交集。建议写入时仅携带回放必要字段和稳定引用；须覆盖归档过期、源记录缺失和旧会话恢复，不能直接删历史字段。

### 全文检索另存了归档内容

默认库 `artifacts` 有 5,351 行，正文 231.28 MiB。按 `artifacts.id = artifacts_fts_content.c0` 配对、比较 `content` 与 `c3` 原始字节：

- 4,725 行正文完全重复，207.94 MiB。主表内部另有 126 条同内容的后续记录（9.10 MiB），用途可能不同。
- 2,106 条全文索引记录找不到主表 ID，正文 75.83 MiB，其会话 ID 也不在默认历史注册表中。反向有 626 条归档找不到索引。索引没有可据以直接判定 7 天的时间字段。
- 采样时旧版分别写主表和 FTS5，搜索时回连主表；旧版会话清理未同步删 FTS，实库未见触发器。**删除主记录不代表清除了所有正文**。新版的兼容路径和新库索引见 P2；不要直接编辑 FTS 内部表。

## 后台任务：历史残留与重复索引是两个问题

`background_job_events` 共 2,076,409 行，其中 **2,031,002 行（97.81%）找不到 `background_jobs.id`**。这些是孤立记录，不代表内容重复。按 `job_id` 取最后事件时间，以 2026-12-23 03:15:24 UTC 为 7 天截止点：

| 任务分组 | 不同任务 ID | 事件数 | 仅 `payload_json` MiB |
|---|---:|---:|---:|
| 无主记录，最后事件早于截止点 | 206,596 | 1,901,405 | **519.43** |
| 无主记录，最后事件在近 7 天 | 12,852 | 129,597 | 20.44 |
| 有主记录 | 2,481 | 45,407 | 7.74 |

[当前后台任务实现](../../backend/internal/background/store.go#L296)删除任务时已在同一事务内先删事件，[追加事件](../../backend/internal/background/store.go#L982)也会确认主记录存在。不能据存量推断新版还在制造孤立事件。但 [prune-sessions](../../backend/internal/sessionpurge/stores.go#L583) 从主记录收集任务 ID，无法覆盖已经失去主记录的事件。新版用独立的 `prune-background-events` 处理。

以下为只读复核示例（`background.sqlite`；固定审计时间便于对照，不是删除脚本）：

```sql
WITH missing AS (
  SELECT e.job_id, count(*) AS n, sum(octet_length(e.payload_json)) AS bytes,
         count(unixepoch(e.created_at)) AS valid, max(unixepoch(e.created_at)) AS last_t
  FROM background_job_events e NOT INDEXED
  LEFT JOIN background_jobs j ON j.id = e.job_id
  WHERE j.id IS NULL GROUP BY e.job_id
)
SELECT count(*) AS jobs, sum(n) AS events, round(sum(bytes)/1048576.0, 2) AS MiB
FROM missing WHERE valid = n AND last_t < unixepoch('2026-12-23T03:15:24Z');
```

另有 **107.91 MiB 同列索引**：旧版同时声明 `UNIQUE(job_id, seq)` 和普通索引 `idx_background_job_events_job_seq`。`PRAGMA index_xinfo` 确认列、排序、排序规则相同。新版[建表逻辑](../../backend/internal/background/store.go#L1112)只建唯一约束，[分页测试](../../backend/internal/background/store_test.go#L75)验证 `EXPLAIN QUERY PLAN` 命中唯一索引且跨页序号连续。启动时不删除存量索引。若先清孤立事件，索引也会变小，不能把两项直接相加估算回收量。

## 日志与运行事件

03:19–03:23 UTC 继续扫描 `chat-logs/`，运行中比目录基线多约 7 MiB。HTTP 776.27 MiB、事件 226.99 MiB、聊天主日志 93.35 MiB、调试日志 76.65 MiB。HTTP 中请求文件 634.37 MiB，响应文件 136.96 MiB，其余约 4.94 MiB。

### 请求日志重复的是上下文片段，极少是整份请求

| 请求记录 | 文件数 | 文件 MiB | 提取的主体 MiB | 跨请求相同块 MiB |
|---|---:|---:|---:|---:|
| `body_text` | 1,717 | 542.42 | 429.25 | 239.14 |
| `body_json` | 465 | 91.95 | 63.80 | 42.31 |

- 从每个主体起点按 4 KiB 不重叠切块，忽略尾部不足一块的部分。文本按解码后的 UTF-8，JSON 按排序紧凑序列化；同一会话目录、同类主体在**此前其他请求**中已出现的块合计 **281.45 MiB**。整个主体相同的后续记录只有 22 条，约 1.41 MiB。不是整文件重复，也不是删除请求日志就能单独省下的字节数。
- `body_text` 全部有截断，不能从截断内容反推完整请求。仅在可解析的 `body_json` 中，提取到的输入文本和工具输出字符串共 32.53 MiB，其中 5,333 次、22.45 MiB 与同会话历史 `content` 完全相同。该统计可能与重复块重叠。
- 旧版 HTTP 写入只按**每个会话目录**限制 256 文件 / 64 MiB。关闭调试输出并不等同于禁止写入请求文件。新版区分诊断元数据和正文，见 P1。

### 事件、回执和日志并不等价

- 默认运行库中 `assistant_delta`、`tool_finished`、`assistant.reasoning` 的 `payload_json` 分别为 329.48、224.41、111.32 MiB。增量供续传和回放，不能把这些体积全算成重复。
- 三套库中按会话和工具调用配对，`tool_finished.output` 有 12,041 次、约 60.04 MiB 与回执 `content` 相同。默认库另有 32,399 条 `tool_receipt_recorded` 已用引用加预览，见 [回执事件](../../backend/internal/chat/actor.go#L8023)。
- 按会话 ID、事件类型和排序紧凑 JSON 的 payload 哈希一对一匹配，日志 107,159 条对象载荷里有 4,642 条（约 6.73 MiB）命中运行库。事件日志可能[合并流式增量](../../backend/cmd/aicli/commands/chat_runtime_events.go#L326)，不应把整份 JSONL 当作数据库副本。

## `.aicli` 外的用户目录数据

### Windows 临时目录

03:29–03:32 UTC 按 `%TEMP%` 下首级名称以 `aicli` 开头筛选，跳过重解析点。12,443 个文件合计 **1,143.15 MiB**，修改时间超过 7 天的文件为 **0**。这是名称匹配范围，不能据此认定都是产品日常生成的缓存。

- `.exe` 642.67 MiB，集中在 `aicli-prof-*`、`aicli-ws-probe-*`、`aicli-gemini-*`、`aicli-ws-recheck*`。另有 `.zip` 108.82 MiB、`.go` 66.50 MiB。目录中有开发和测试产物，不能把所有可执行文件当安装包。
- `.sqlite` 181.63 MiB、`.sqlite-wal` 61.10 MiB。79 个 `aicli-commands-usage-analytics-*` 目录合计 54.48 MiB，与 [CLI 测试入口](../../backend/cmd/aicli/commands/usage_analytics_testmain_test.go#L27) 的命名一致。入口在测试结束后尝试删除目录，但忽略删除错误。仅凭目录存在不能判定测试已结束，不要单删 WAL。
- 至少 1 MiB 的 46 个文件中只有 3 个同长度，SHA-256 均不同。**文件不同仍可能包含同一批会话**。

### 三份临时历史库

三个目录下都是 `session_history.sqlite`，文件修改时间均为 12 月 29 日 UTC，共 **147.87 MiB**。以相同会话 ID、`payload_json` 原始字节 SHA-256 和长度比对，按出现次数一对一匹配。

| `%TEMP%` 下的目录 | 文件 MiB | 历史消息匹配 `minimal` / 总数 | prompt 匹配 `minimal` 同表 / 总数 |
|---|---:|---:|---:|
| `aicli_session_copy` | 43.80 | 3,260 / 3,260 | 1,848 / 1,886 |
| `aicli_session_copy2` | 46.04 | 3,404 / 3,404 | 1,990 / 2,030 |
| `aicli_session_check` | 58.03 | 4,247 / 4,247 | 2,827 / 2,837 |

三个库对应同一批 11 个会话，均在 `minimal`，不在默认或 `solo` 消息表。按每个匹配键在三库出现次数的最大值取并集，10,911 条历史消息合并为 4,247 条，全部命中 `minimal`。但 2,877 条 prompt 并集中有 50 条未命中其 prompt 表，其中 36 条命中历史表，**14 条（258,292 字节）在这两张表均无完全相同的载荷**。未核对所有表和语义等价性，不能断言整库可删。

### 桌面应用和诊断文件

`%LOCALAPPDATA%/online.ttai.aicli.gateway/EBWebView` 有 197 个文件、14.52 MiB，虽均超过 7 天，但含浏览器用户状态，不是纯缓存。`%APPDATA%/online.ttai.aicli.gateway` 有 3 个文件、374 字节，见[桌面偏好与窗口状态](../gateway-app/07-desktop-ux.md#L108)。用户主目录的 `aicli-gateway/` 为空，`aicli-pipe-debug.log` 为 0 字节；[管道诊断](../../backend/cmd/aicli/commands/chat_pipe_console_line.go#L37)按当前工作目录打开文件。

## 7 天保留与处理优先级

### 区分未到期会话和无主记录

按前述 7 天截止点，用默认历史库 `sessions.id` 对照运行库。对未注册的 ID，要求本表同组 `created_at` 均能解析且最大值早于截止点。统计仅含消息或事件 JSON 字节，不含索引和数据库页开销。

| 来源 | 未注册且本表已超 7 天：会话数 / 行数 | 载荷 MiB | 已注册、超 7 天但 TTL 未到：载荷 MiB |
|---|---:|---:|---:|
| 运行库 `session_tool_receipts` | 338 / 53,573 | 424.18 | 187.66 |
| 运行库 `session_events` | 536 / 802,600 | 452.26 | 228.37 |
| 历史库 `session_messages`（内联） | 0 / 0 | 0 | 926.87 |
| 历史库 `session_prompt_messages` | 0 / 0 | 0 | 178.80 |

338 个会话均在 536 个事件会话中。两张运行表这部分载荷合计约 **876.43 MiB**（按未取整值相加），是**单库复核范围，不是删除清单**。跨库预演的 574 个孤儿会话覆盖更多表，还要核验其他库的最后活动和保护条件。不能把两个数量相加，也不能与失去后台任务主记录的事件混为一谈。

默认注册表 365 条中，307 条早于截止点但 `expires_at` 尚未到期。[候选逻辑](../../backend/internal/sessionpurge/purge.go#L148)会跳过它们。不能用文件修改时间替代会话 TTL，也不能用只裁剪运行库的 `prune-runtime` 代替整场会话的按龄判断。

### 跨库复核

以 04:01:07 UTC 为基准回看 168 小时，复用 `sessionpurge` 的候选与保护逻辑，只读扫描默认路径并包含 Team。此次为 **573** 个孤儿候选，原保护逻辑命中 **0**。先前的 574 是不同时间的预演，不是固定清单。573 个候选中，486 个有运行事件（714,442 条、403.52 MiB），290 个有工具回执（50,392 条、390.10 MiB），两项载荷按未取整值合计 **793.63 MiB**。

[路径解析](../../backend/internal/sessionruntime/paths.go#L41)区分租约、Agent 注册和邮箱库；当时清理入口只传了运行库和单一 `AgentControl` 路径，独占探测同样没有单列拆库路径。对相同候选增加只读交叉检查：

| 补查来源 | 命中候选 | 累计需保留 |
|---|---:|---:|
| `data/runtime/agent_control_agents.sqlite`：活跃且未关闭的 Agent，包括父、根会话 | 15 | 15 |
| 同库：近 7 天 Agent 更新或唤醒事件 | 63 | 63 |
| `sessions/runtime/agent_control.sqlite`：旧库活跃 Agent，含父、根会话 | 29 | 92 |
| `sessions/runtime/session_leases.sqlite`：未过期租约 0，近期心跳 1 | 1 | 92 |
| 拆分邮箱近期更新、非终态清退记录、`minimal` / `solo` 会话注册 | 0 | 92 |

**至少 92 个需要保留复核**，对应事件 69.40 MiB、回执 109.99 MiB，合计 179.38 MiB。旧库 `active` 可能陈旧，不等于已确认在线；在查明前不能忽略。剩余 481 个、约 614.24 MiB 仅表示未命中以上信号，并未证实可删。另有 349 个候选存在终态清退记录，不能据此推断所有库都已清完或没有同 ID 的新一代会话。

03:36 及 04:11 UTC，Windows 只读零共享探测历史库、转录单元库、运行库、归档库、后台库和用量库均返回 `ERROR_SHARING_VIOLATION`（32）。复查时独立租约、拆分 Agent 和邮箱库也被占用。[维护命令](../aicli/storage-maintenance.md#L130) `aicli storage prune-sessions --older-than 7d --include-team --require-exclusive --json` 再次在历史库报 `database file is held by another process`。**这是独占预演失败，不是零候选。未执行跨库删除。**

## 架构优化顺序

下文区分源码实现、隔离测试和真实库操作。**运行中的进程未替换，存量数据库未迁移。** 重复字段、待清理记录、索引页和既有空闲页存在重叠，不能相加当成磁盘回收量。

### P0：让预演和执行使用相同的保护条件

1. **路径与角色**：[CLI 路径清单](../../backend/cmd/aicli/commands/storage_prune_paths.go)纳入独立租约、注册、邮箱、旧库及发现的 Profile 历史库。额外库只保护，不扩展级联范围。Windows 探测按文件身份去重。
2. **候选与保护**：[保护逻辑](../../backend/internal/sessionpurge/candidates.go#L327)核验近期活动、租约、Agent、非终态任务、调度、Team、Profile 归属和清退状态。拆分注册库实测 21 行活跃 Agent 的 `session_id` 为 NULL；现在仍检查父和根。报告提供各原因计数与保护样本。
3. **执行复查**：Windows 在扫描前、写入前各探测一次。写入前针对本次扫描的固定候选复核保护，历史库写事务内复核归属、代际、TTL 和清退状态。[回归测试](../../backend/internal/sessionpurge/guards_test.go)覆盖新增租约、空 ID 的父/根、代际变化等。独占探测是瞬时检查，不是跨库事务，两次独立调用也不共享计划。

**独立处理后台无主事件。** 新增 [`storage prune-background-events`](../../backend/internal/sessionpurge/orphan_events.go)，按 `job_id` 分组，每批最多 500 组，以 `BEGIN IMMEDIATE` 重查主记录仍缺失、ID 非空、行数未变、全组时间有效且严格早于截止点。只删事件，不猜测日志路径。报告已提交批次、最长批次耗时、批后 WAL 峰值与空闲页；失败可重新预演剩余组。

内存 SQLite 实验：预演命中 3 组；执行前恢复一组主记录、给另一组追加新事件，重查仅剩 1 组 2 行。回滚恢复全部 12 行，提交后重跑删除 0 行，混合新旧、非法时间、恰好到界、空 ID 和有主记录的组均保留，`quick_check` 通过。**未在实库执行这批删除。**

### P1：先减少 HTTP 日志和归档召回的新增写入

04:15–04:20 UTC 只读模拟：59 个 `http/` 目录内取 9,851 份带 `phase` 的稳定 JSON，另跳过 967 份扫描开始后写入、发生变化、格式不符等文件。4,299 份含正文字段，模拟去掉 `body_text`、`body_json`、`body_preview` 后按双空格缩进重新序列化，其余按原大小计。

| 样本 | 文件数 | 当前 MiB | 模拟后 MiB |
|---|---:|---:|---:|
| 请求 | 2,145 | 625.11 | 37.72 |
| 响应 | 2,158 | 132.47 | 3.35 |
| 其他 | 5,548 | 4.62 | 4.62 |
| 合计 | 9,851 | 762.20 | 45.69 |

样本体积减少约 **94.0%**，含序列化差异，不是所有日志的降幅，也未重写存量。单个目录最大仅 47.35 MiB，说明只设每目录 64 MiB 不够。

- **采集入口**：[HTTP 文件](../../backend/cmd/aicli/commands/chat_http_artifacts.go)默认只保留诊断字段。显式 `--debug-http` 仅在进程启动后 15 分钟内采集符合要求的 JSON，脱敏后每份正文最多 32 KiB，仍可能含对话。调试文本和失败快照不再另存正文。
- **自动保留**：[日志预算](../../backend/cmd/aicli/commands/chat_http_retention.go)按根目录计量，512 MiB 停采正文、1 GiB 停写新文件；单目录仍限 256 份 / 64 MiB。首次写入和每隔至少 30 分钟的写入触发扫描，跨进程用量在复扫时合并。只回收归属匹配、已结束且超过 7 天的已识别 HTTP 文件，不提前淘汰近 7 天记录。
- **归档召回**：[新写入](../../backend/internal/contextmgr/manager.go#L1167)保留模型可见文本、归档 ID、工具名与调用 ID、来源引用、有界摘要和预览，过滤明确归属于其他会话的命中。不再把 `hit.Metadata` 整包写入历史，不改旧记录。

### P2：全文检索只维护倒排索引

- **支持 FTS5 的新库**：[v6 结构](../../backend/internal/artifact/fts.go)保留 `artifacts.id`，增加 `docid INTEGER PRIMARY KEY`。FTS5 使用 `content='artifacts', content_rowid='docid'`，只索引 `tool_name`、`content`。增改删由同库触发器同步，不另存正文。搜索按 `docid` 回连主表并限定会话，保留 `LIKE` 回退。
- **旧库兼容**：不在打开时自动迁移 v5。已有内置内容索引的库，[写入](../../backend/internal/artifact/store.go#L289)用同一事务提交主记录和索引，不再忽略索引错误；[清理](../../backend/internal/sessionpurge/stores.go#L411)只同步删归档 ID 和会话 ID 都匹配待删除主记录的索引项。无主或归属不符的旧副本不按龄推断。

**容量对照实验**：04:16 UTC 只读提取归档主表 5,352 行（377 个会话，正文 231.31 MiB），在内存 SQLite 3.49.1 同一份数据上分别新建两种 FTS5 索引。用新增已用页乘 4 KiB 计量，不含主表。现行内置内容结构占 300.13 MiB，外部内容结构占 65.68 MiB，按未取整值相差 **234.44 MiB**。这是两套新索引的差，不是修改实库后的结果。50 行正文不能严格解码为 UTF-8，实验按原始字节读取再在 SQLite 内转换为 TEXT，未用替换字符改写。

两种索引均通过 FTS5 完整性检查。10 个非空检索词的 `(session_id, id)` 命中集合逐一相同，不代表全部查询和排序均已验证。[归档测试](../../backend/internal/artifact/fts_test.go)和[级联测试](../../backend/internal/sessionpurge/artifact_index_test.go)使用隔离库验证中文、会话过滤、排序、增改删、重开、异常字节保留、缺项重建、失败回滚及 `integrity-check`（`rank=1`）。连字符回退沿用原回归测试。旧版打开 v6 会触发版本拒绝，生产迁移前须统一写入端、确认无主索引的处置与恢复方案；本次不提供自动存量迁移。

### P3：先同库引用，再处理跨库回执

| 数据 | 谁持有完整内容 | 何时允许只存引用 |
|---|---|---|
| 历史与 prompt（重合 280.07 MiB） | 历史持有原始消息，prompt 持有模型独有的摘要和变换结果 | 仅同一会话代际、载荷逐字节相同且能定位确切历史序号时，用 `position → seq + sha256`。保留顺序和重复出现次数，不能只存一组 ID |
| 工具回执（重合 352.21 MiB） | 历史提交前由运行库持有完整回执，提交后历史可作为正文来源 | 历史提交成功、按会话代际和工具调用配对且校验一致后，才允许异步缩成引用。历史保留期短于回执、可独立删除或读取依赖不可用时保留原文 |
| 运行事件与日志 | 事件负责续传，日志负责诊断 | `tool_finished` 优先引用可恢复的回执并保留展示预览。只有断线重连可从持久快照继续后，才能按续传窗口裁剪增量 |

**已实现的范围：仅同库 prompt 引用。** [v10 存储层](../../backend/internal/chat/sqlite_storage_prompt_refs.go)仅在显式开启 `PersistentSessionStorageConfig.WritePromptReferences` 且新建空库时启用。CLI 默认仍建 v9，已有 v9 不转换。旧程序不一定拒绝 v10，只能在隔离环境试用。关闭开关后新写入恢复内联，仍需兼容读取端解析旧引用。

- 写入时序号只作定位提示。至少 1 KiB、未超内联上限、非压缩摘要的消息还须与同会话历史的长度、摘要和原始字节一致，否则内联。直接追加时先补齐消息和轮次 ID，再写历史和投影，避免两者序列化结果不同。
- 读取时校验会话代际、序号、长度及实际载荷摘要。引用异常时报告错误，不静默跳过。单独删除或改写来源行时触发器先还原内联；清空会话时先删投影。单会话快照在同一读事务中校验并展开，原有外置文件仍须单独保留。
- [隔离对照](../../backend/internal/chat/sqlite_storage_prompt_refs_test.go)：32 组工具调用和结果、共 64 条消息，按 `(page_count - freelist_count) × page_size` 计算，整库已用空间由 **1,572,864 降至 937,984 字节**，少 620 KiB（40.36%）。两库读取一致，`quick_check` 通过，截断到前 8 条后重开会话结果一致。另覆盖混合投影、压缩摘要、快照、坏引用、写入回滚和开关回退。**不是生产库降幅，也不是本次磁盘释放量。**

**未实施：跨库回执和事件引用。** 需先在隔离副本上注入“回执已落库、历史未提交”“历史已提交、引用未切换”两处崩溃，验证恢复不重做工具、不丢结果，并评估未解析引用、错配、读延时和写入字节。存量迁移另行预演，不与按龄删除合并。
