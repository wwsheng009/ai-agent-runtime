# M5 shadow 隔离验收记录（2026-12-27）

## 范围与安全边界

本轮只验证隔离候选二进制、临时 workspace/session/log 目录和临时 SQLite；没有读写真实
`%USERPROFILE%/.aicli/memory/memory.db`，没有重启 runtime-server，也没有把 shadow
结果当作默认注入上线证据。早期 headless 记录使用的候选二进制：

- `E:/projects/ai/ai-agent-runtime/.tmp/memory-isolated/artifacts/aicli-memory-e2e.exe`
- SHA-256：`9a66e64c3168c936ac6067dd4082582ade2fc9223fcc2f122df9030b312006ae`
- 构建命令：`GOMAXPROCS=2 GOMEMLIMIT=1500MiB go build -trimpath -ldflags '-s -w' -o ../artifacts/aicli-memory-e2e.exe ./cmd/aicli`

随后用同一工作树重新构建并通过真实 ConPTY 验收的候选二进制：

- SHA-256：`4177ed0a184c2653b6ac4097c4997096997398d4eec8f048704608ff6221e387`
- 构建命令相同；验收输出目录为 `output/memory-conpty/20261227-170141`
  （`on`）和 `output/memory-conpty/20261227-170622`（`shadow`）。

## 已通过的包级回归

在 `backend/` 执行：

```text
GOMAXPROCS=2 GOMEMLIMIT=1500MiB go test -p 1 ./internal/memoryruntime ./internal/memorystore ./internal/memoryassembly -count=1 -timeout=12m
ok  internal/memoryruntime  115.078s
ok  internal/memorystore     94.273s
ok  internal/memoryassembly   3.256s

GOMAXPROCS=2 GOMEMLIMIT=1500MiB go test -p 1 ./internal/chat -run '^TestAppendEventsLockHoldBudget$' -count=50 -timeout=10m
ok  internal/chat  6.369s
```

该结果覆盖 receipt-first runtime、store、maintenance，以及 Windows 时钟量化修复后的锁
计时回归；它不替代真实多进程锁压测。

## Shadow headless 结果

在隔离工作区执行了两次真实 provider headless 会话，配置为 `memory.mode=shadow`，首轮
返回码为 0 并输出 `MEMORY-FIRST-OK`，耗时 12.332 秒；第二轮返回码为 0 并明确输出未
注入跨会话记忆。首轮退出后立即采样到：

```json
{
  "memory_turn_digests": 1,
  "memory_jobs": 1,
  "memory_entries": 0,
  "memory_summaries": 0,
  "jobs_by_status": {"phase1_extract/v2:pending": 1}
}
```

第二轮的 `memory_recall_traces` 为 `injected=0`、`selected_ids=[]`，`memory_usage` 为空，
provider 请求数为 2。这证明 shadow 模式没有把候选记忆注入模型，也没有伪造 usage；但首轮
采样发生在异步 extraction drain 完成之前，因此不能据此宣称 capture→candidate→summary
闭环完成。该 headless runner 的 `RESULT FAIL` 是验收脚本对“首轮已完成抽取”的强断言失败，
不是生产进程崩溃。

stderr 另有既有环境噪声：缺少 `.env`，以及当前用户 `%USERPROFILE%\.aicli\logs` 的
日志轮转 `Access is denied`。这些没有改变进程返回码，但说明下一轮真实终端验收必须使用
可写的独立 home/log 根目录，不能将日志权限错误与 memory pipeline 结果混在一起。

## 后续真实 ConPTY 复验

在隔离、可写的工作区中，用真实 ConPTY 和模拟 provider 完成了两轮双会话验收：

- `memory.mode=on`：`RESULT: PASS failed=[]`；第二会话回忆
  `MEMCONPTY-20261117`、`release/memconpty` 和 `make deploy-memconpty`；
  `memory_recall_traces.injected=1`、`selected_count=2`，同一 durable turn 的
  `memory_usage` 为 `cited=1`、`injected_only=1`。
- `memory.mode=shadow`：`RESULT: PASS failed=[]`；provider 请求不包含 durable
  memory projection，第二会话没有收到上述 durable memory values，且
  `memory_recall_traces.injected=0`、`selected_ids=[]`、`memory_usage` 为空。
- 两轮的首会话都在第二会话启动前等到 capture chain 完整：canonical receipt、
  `phase1_extract/v2`、output receipt、source/entry、window 和 window summary
  均已链接完成。
- 两个隔离数据库的 `pragma quick_check` 均为 `ok`；采样时 `memory.db-wal`
  为 `0` 字节、`memory.db-shm` 为 `32768` 字节，未发现 `sqlite3: disk I/O
  error`、`SQLITE_IOERR` 或 `disk I/O error`。

## 仍未关闭的门禁

- 首次直接 ConPTY 尝试确实在有界观察窗口内没有产生输出并被取消；该次不计为 PASS。
  后续使用独立可写目录重跑并已得到上面的 `on`/`shadow` PASS。
- 历史 `capture_receipt_id=''` rows 与旧 `phase1_extract` jobs 尚未在真实实例上盘点或迁移；
  当前只验证了显式 legacy backfill 不消费 receipt-backed session。
- 尚未完成跨 SQLite 全交接步骤的完整 hard-kill 组合、真实多进程 SQLite 锁压测、10–20 个
  会话标注集和全量测试稳定绿色证据。

因此本记录关闭“隔离 on 跨会话回忆”“隔离 shadow 不注入”和“局部回归绿色”的证据项，
不改变 M5 未完成和默认注入保持关闭的结论。

## SQLite stale-WAL I/OERR 诊断与恢复回归

为复现早期的 `disk I/O error`，测试在隔离数据库中外部截断活动 WAL，然后让旧进程内
handle 继续写入。该操作稳定复现：

```text
sqlite_primary=IOERR(10)
sqlite_extended=IOERR_SHORT_READ(522)
```

新增的 `sqliteutil` 分类/诊断测试、`memorystore` stale-WAL probe 和
`memoryruntime` receipt 处理回归均通过。`phase1_extract/v2` 的原子提交在该错误后只
重开一次旧 handle，并依赖 durable output receipt 的幂等检查避免重复产物；本轮没有把
该人工截断当成生产数据库损坏，也没有对真实用户数据库执行恢复。
