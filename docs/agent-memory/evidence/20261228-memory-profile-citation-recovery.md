# 2026-12-28 项目记忆权限、引用和回退任务验证

## 验证范围

在 Windows 上使用隔离的 HOME、工作区、可写 TEMP 和 TMP。新编译的 CLI 通过本机 HTTP 模拟服务执行 `aicli exec --enable-tools --profile <名称>`。测试使用临时记忆和模拟回复，未把项目对话发送给真实模型。

| Profile | 模型请求中的记忆工具 | 实际结果 |
| --- | --- | --- |
| default、review | memory_search、memory_read | 流式输出只显示答案，分别记录一次 read 和 cited |
| docs、solo | memory_search、memory_read | 非流式输出只显示答案，分别记录一次 read 和 cited |
| minimal | 无 | 自动注入仍生效，只记录一次 cited |

实际权限解析另外验证了 coding 和 full 已具备搜索、读取能力。内置模板不覆盖已有 Profile。已有白名单的更新方法见 [运行 Profile 指南](../../aicli/profiles.md#项目记忆工具)。

## 引用诊断

对满足采样条件、有有效记忆来源且完成记录的最终回答，可检查 `llm.request.finished` 事件中的 `project_memory.citation_status`。

| 值 | 含义 |
| --- | --- |
| cited | 至少一条明确引用通过当轮来源校验 |
| omitted | 回答没有附加引用块 |
| no_valid_entry | 有引用块，没有合格条目 |
| malformed | 块未闭合或条目解析失败，整次不记引用 |

`invalid_citation_count` 统计未通过白名单的不同 ID 数量，事件不回显这些无效 ID。单独注入不增加使用次数。工具成功读取时记录 read，回答引用时另记 cited。模拟响应验证了这条路径，实际采纳率仍需从后续真实会话观察。

### 交接后只读复核

2026-12-28 以 SQLite `mode=ro`、`PRAGMA query_only=ON` 查询项目库。12 月 27 日 00:00 UTC 至交接时，33 个会话的 100 条有台账记录的回答合计产生 1,306 条 `injected_only`，没有 `read` 或 `cited`。最后一条使用记录的时间为 12 月 28 日 16:49:17 UTC，早于本次构建。对 3,373 条激活记忆按条目核对，`use_count` 均等于对应的 `read` 和 `cited` 行数之和。

交接时间为 17:24:05 UTC。项目 solo 的两个新会话分别在 17:29:56 和 17:37:46 UTC 选中 15 条记忆，轨迹均为 `injected=1`。截至 17:42:08 UTC，两个会话均未产生本轮摘要，普通与 Core 使用台账均无新增样本。召回轨迹反映选择结果，无法单独证明模型收到、使用或明确引用了记忆。两个会话使用原有 CLI，未加载下述边界修复。

后续可在只读连接中将 `:since` 绑定为观察起点的 UTC 时间。按回答合并普通和 Core 台账，排除工具单独产生的 `read`。没有样本时百分比返回 `NULL`。该口径只反映有台账证据的回答中的显式引用比例，未涵盖未采样或只读后未记曝光的回答。

```sql
WITH usage_rows AS (
  SELECT tenant_id, project_key, session_id, turn_id, message_id, use_kind, used_at FROM memory_usage
  UNION ALL
  SELECT tenant_id, project_key, session_id, turn_id, message_id, use_kind, used_at FROM memory_core_usage
), answers AS (
  SELECT tenant_id, project_key, session_id, turn_id, message_id,
         max(use_kind = 'cited') AS cited
  FROM usage_rows
  WHERE julianday(used_at) >= julianday(:since) AND use_kind IN ('injected_only','cited')
    AND session_id <> '' AND turn_id <> '' AND message_id <> ''
  GROUP BY tenant_id, project_key, session_id, turn_id, message_id
)
SELECT count(*) AS answers_with_evidence, coalesce(sum(cited), 0) AS cited_answers,
       round(100.0 * avg(cited), 2) AS explicit_citation_pct
FROM answers;
```

### 异常引用回归

重复的 `id` 属性在首值为空时曾误计引用。嵌套引用块中的第一个结束标签也曾导致后面的私有内容进入正文。现在流式输出与最终答案共用 `memorystore.CitationFilter`，按层级剥离，并跳过 XML 注释、CDATA 和处理指令中的结束标签。解析完整 XML 时拒绝嵌套引用块、错误的外层属性和重复 ID 属性。

`TestMemoryCitationStreamSplits` 覆盖逐字节输入及每个两段切分点。`TestMemoryCitationStreamCreditsOnlyExplicitSentIDs` 通过本机 HTTP 检查四种事件状态、两条流式输出路径、会话历史和 SQLite 台账。仅自动注入且引用畸形时，只记曝光。

隔离构建的 CLI 对上述五个 Profile 各验证一次正常引用和一次畸形引用，共 10 组通过。流式场景使用跨片段的嵌套块，非流式场景使用首值为空的重复 `id`。异常组中，前四个 Profile 均保留一次成功的 `read`，minimal 仅记录一次 `injected_only`。五组均无 `cited`，输出中没有引用标签和私有尾部。未替换正在使用的 CLI。

## 回退与历史数据

在同一事务中让受回退影响的摘要失效并取消身份匹配的待抽取任务。仍有有效租约、处于清理保护期、需要人工修复或已经终结的任务保持原状。恢复旧任务时先核对原始回执，无法在本地定位来源时保留任务。

项目库先经过两次副本验证。对照项目会话回执后，单独事务仅把两个已回退任务改为 `cancelled`，原因为 `capture_digest_invalidated`。SQLite `quick_check` 返回 `ok`。当时 v2 抽取待处理数由 8 降至 6，剩余 6 个缺少本地回执。303 个历史失败任务未重放，当中 239 个未在已检查的本地会话库里找到回执，64 个有已物化回执。恢复前还需核对会话归属、版本及失败原因。

434 条已激活但过时的记忆中，374 条到期需复核，60 条来源已变化。可优先核对到期组里曾被使用的 6 条，来源变更组需要新证据。没有批量刷新、归档或删除记录。

## 回归范围

补充回归按顶层用例计，后端核心 747 项、集成 161 项、本机权限临时 Go overlay 1 项，共 909 通过，3 跳过，0 失败。跳过项为 `TestE2ESQLiteCrashChild`、`TestLiveModelMemoryPipeline` 和 `TestPhase2CalibrationDrill`。定向竞态检测通过，未重复计入。前端两个记忆面板共 4 项通过。

在 `backend` 下可运行仓库中的回归用例。

```powershell
go test -count=1 -p 1 ./internal/memory... ./internal/contextmgr ./internal/profile ./internal/profileinput
go test -count=1 -p 1 ./internal/agent ./internal/llm ./internal/toolkit/tools ./internal/tools ./internal/api/runtimeapi ./cmd/aicli/commands ./internal/runtimehost ./internal/config -run '^Test.*(Memory|ProjectMemory|FirstTokenMsForToolCallOnlyStream|Citation|Emit.*Delta|StreamSink)'
go test -race -count=1 -p 2 ./internal/memoryruntime ./internal/agent -run '^Test(ParseMemoryCitations|MemoryCitation|RecordAnswerExposure)'
```

首次 CLI 隔离测试的进程无法写默认临时目录，出现 `sqlite_extended=IOERR(6410)`。将测试进程的 TEMP、TMP 指向可写的隔离目录后，五个 Profile 全部通过。未更改系统环境变量。
