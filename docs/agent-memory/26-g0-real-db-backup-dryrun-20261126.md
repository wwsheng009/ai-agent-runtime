# G0 真实库备份、dry-run 与 recall/usage identity 修复（2026-11-26）

> 定位：本轮真实 `.aicli/memory/memory.db` 的只读运营快照，以及 recall trace /
> memory_usage 身份缺口在 v14 的修复证据。<br>
> 结论边界：**已备份、已 dry-run；未对真实库 apply/repair/forced consolidation，
> 未重启 60609。** 真实库仍在被活动实例写入，任何后续 apply 必须基于新快照重做。

## 1. 真实库一致快照

使用 SQLite backup API 创建一致副本：

```text
source: .aicli/memory/memory.db
backup: backend/.tmp/g0-6-20261126/memory.db
sha256: a8b35dc25d66d3c015ec4c8b354e741bdfe6200b87d2b738eee7674fba322862
```

副本校验：

```text
PRAGMA integrity_check = ok
schema_migrations max(version) = 34
```

观测时间：2026-11-26 09:30 CST。真实库当时已在 schema v34，不再是旧文档中的
v23；旧迁移/backlog 描述只代表历史快照。

## 2. 快照计数

```text
entries total=648
  active=612
  candidate=36
summary revision=6, status=active, freshness=fresh
jobs total=238
  cancelled=1
  failed=136
  pending=11
  succeeded=90
turn_digests total=220
  done=69
  pending=151
turn_windows: done=2, processing=3
pending digest sessions=35
pending digest backlog batches=8
```

## 3. Job backlog dry-run

在副本上运行 `Runtime.PreviewJobBacklog`，不修改 job：

```text
scanned=147
by_class:
  auth=19
  deadline=68
  invalid_json=46
  ready=11
  unknown=3
retryable=114
dead_letters=19
by_kind:
  phase1_extract=10
  phase1_extract/v2=134
  phase1_rollup=3
by_status:
  failed=136
  pending=11
```

## 4. Deadline repair dry-run

```text
dry_run=true
scanned=8
eligible=8
skipped=0
updated=0
```

本轮未 apply deadline repair。

## 5. Digest replay dry-run

在副本上对 151 个 digest candidate 逐个执行 `ReplayDigestDryRun`：

```text
candidates=151
already_queued=8
missing_receipt=17
not_orphaned=126
eligible=0
classification_errors=0
```

`not_orphaned=126` 不是“无 backlog”：这些 digest 对应 failed/pending job，
必须走 operator retry/dead-letter，而不是 automatic replay。17 条 missing
receipt 仍是 legacy extraction 候选，不能直接丢弃。

## 6. recall trace / memory_usage identity 缺口

### 6.1 根因

真实库同时存在 recall trace 与 usage 行；问题不是 `RecordAnswerExposure` 没有执行，
而是两条记录的 turn 身份不一致：

```text
memory_recall_traces.turn_id  -> trace_*
memory_usage.turn_id          -> turn_*
```

2026-11-26 快照中 `memory_usage` 已有 325 行（`cited=18`、`injected_only=307`），
`memory_recall_traces` 有 619 行；但按最新 trace 的 `turn_id` 连接 usage 为 0。
这进一步确认缺口在身份键，而不是曝光写入完全缺失。

代码路径中 `contextmgr.planProjectMemory` 把 `BuildInput.TraceID` 当作
`InjectOptions.TurnID`，而 `BuildInput.TraceID` 是 provider 调用 trace，不是
chat-actor 的 durable turn。修复为：

- `contextmgr.BuildInput` 增加 `TurnID`；
- agent loop 从 `TurnIDFromContext(ctx)` 传入；
- project-memory selection、recall trace 与 context snapshot 优先使用 durable
  `TurnID`，旧调用方继续 fallback 到 `TraceID`；
- prompt compaction 的 active-turn context snapshot 也使用 durable `TurnID`；
- 新增真实 SQLite 测试，验证同一 `session_id + turn_id` 可连接 recall trace 与
  `memory_usage`。

### 6.2 v14 真实 ConPTY 证据

```text
binary:  backend/.tmp/aicli-memory-core-20261126-v14.exe
sha256:  9de5e735bae63d8e82220fdffa14c9106ac8ef80a5e873f4e06a8c9c40d7e093
result:  PASS failed=[]
checks:  25/25 PASS
artifact: output/memory-conpty/20261126-095152
```

第二会话关键值：

```text
session_id=session_20261126095214_bsZwoh0y
trace_id=trace_20636d47-a7a3-491d-88d4-91da9b4f0bd8
trace_turn_id=turn_3c37d3b5-bbe0-43fc-8ff9-286e74983587
trace_injected=1
selected_count=4
usage_same_turn=4
usage_total=4
usage_by_kind={injected_only:4}
```

同一次 E2E 中两个会话的 digest、phase1/v2、rollup、phase2 均完成；capture
chain `fully_linked=2`。这证明新写入的 recall trace 与 usage 共享 durable turn
identity，且注入内容被真实模型正确召回。

v13（`20261126-093542`，25/25）在同一断言下也已通过，保留为首轮修复证据；
v14 是加入 active-turn context snapshot 修正后的最终重跑。

历史 trace 中已有的 `trace_*` turn_id 没有回填；它们不能与后续 durable turn
直接连接。该 E2E 关闭的是新写入路径，不是历史 trace 的回填。

## 7. 未执行与后续

本轮未执行：

- 真实库 apply / migration / repair / reset；
- worker retry、dead-letter 或 digest replay；
- forced consolidation；
- 60609 重启或二进制替换；
- 真实库的 read-path 注入验收。

后续若继续，必须：

1. 在真实库停止写入或重新做一致快照后，重新生成 dry-run；
2. 先在副本上按 class 执行受控 retry/dead-letter、deadline repair；
3. 对真实库 apply 使用维护 lease + `confirm=true`，并保留操作审计；
4. 执行一次真实库 forced consolidation 后，再验证 summary revision、新会话
   recall trace、`memory_usage` 和注入证据；
5. 单独批准 60609 的运行态更新。

## 8. 2026-11-26 二次快照、副本 apply 演练与真实库 lease 阻断

### 8.1 二次一致快照

真实库在 09:54:44 仍有活动写入，因此重新创建快照：

```text
source mtime: 2026-11-26 09:54:44 +0800
backup:       backend/.tmp/g0-6-20261126-applyready/memory.db
sha256:       5d276133a6735d38cf1c5199bbc28e9fe2b5f85cda57d337bfa6d230d26876ee
integrity:    ok
schema:       34
```

快照计数：

```text
entries: 648  active=632 candidate=16
summary: revision 7
jobs:    240  failed=136 pending=12 succeeded=91 cancelled=1
digests: 221  done=69 pending=152
```

job backlog `scanned=148`，deadline repair `eligible=9`。

### 8.2 副本 apply 演练

在独立副本 `backend/.tmp/g0-6-20261126-rehearsal/memory.db` 上执行：

```text
deadline repair: applied=9
retry invalid_json: applied=1 job_id=job_df847311-f7e1-44ae-ae99-6d5c9d97cce0
dead-letter auth:   applied=1 job_id=job_4a0130b3-fed4-4545-b122-4d845a59f5d9
```

`DeadLetterJob` 按现有代码原子关闭了 linked digest；副本从
`pending=152` 变为 `invalidated=1/pending=151`，job 从
`failed=136/pending=12` 变为 `failed=134/pending=13/dead_letter=1`。
deadline repair 后 `missing_deadline_jobs` 从 86 降到 75。summary revision 7
不受影响。

演练日志：`backend/.tmp/g0-6-20261126-rehearsal/rehearsal.txt`。

### 8.3 真实库 apply 被活动 lease 阻断

使用同一最小批次对真实库执行 `-apply -confirm` 时，工具在写入前获取维护
lease 失败：

```text
acquired=false err=<nil>
```

真实库 lease 被运行中的 60609 持有并持续续期：

```text
owner_kind=runtime
fencing_token=28
```

第二次观察（约 60 秒后）仍为同一 owner，heartbeat 继续前进。因此没有执行
任何真实库写入；只读复核计数仍为 `failed=136/pending=12/dead_letter=0`，
digest 仍为 `pending=152`，active entries 仍为 632。

随后再次只读复核，宿主已继续推进 job 状态：

```text
failed:  136 -> 137
pending: 12  -> 11
```

这证明真实库在申请 lease 前后都不是静止快照；上述计数不能作为后续真实 apply
的基线，apply 前必须重新做一致快照。

正确处理是等待维护窗口或停止写入后重新做快照，不应抢占/清除 lease，也不应
为绕过 lease 重启 60609。当前真实库 apply 仍未完成。

### 8.4 程序重启后的再次尝试

程序重启后，新 runtime 立即取得新的 maintenance lease：

```text
owner_kind=runtime
fencing_token=29
```

同时有一个 `phase1_extract/v2` job 从 02:55:30 持续 running，deadline 03:25；
lease 继续按 heartbeat 续期。重新创建快照后，使用带
`-apply -confirm -wait-lease 10m` 的受控工具等待 lease：

```text
backup: backend/.tmp/g0-6-20261126-applyready2/memory.db
sha256: 60028f297baf0e4780a142846c4b92cf62e3fabecfcd7d66f803ecab4800bb20
schema: 34
jobs: 243
digests: 224
deadline eligible: 8
```

等待期间 lease 一直被 running extraction 持有；工具在获得 lease 前被取消，
没有执行任何 operator 写入：

```text
memory_job_operator_audit reason like 'operator minimal apply%' = 0
```

真实库在等待期间仍由宿主推进：succeeded 93→94、done digest 71→72、pending
digest 152。当前 lease 仍为 runtime/fencing 29。

结论：重启本身不会释放 lease；只要 runtime 正在跑 extraction，真实库 apply
仍必须 fail-closed。需要维护窗口、停止写入，或等待该 extraction 完成。

根因已在 `28-maintenance-lease-lifecycle-fix-20261126.md` 定位：旧维护循环把
lease 包在持久 ticker loop 外，进程启动即永久持有；v15 改为 per-stage 获取/释放。

extraction 结束后又做了一次新快照并重试 3 分钟：

```text
backup: backend/.tmp/g0-6-20261126-applyready3/memory.db
sha256: 5797ecd71b3d36f4a72dbcc8a9a5c376d29e045c2350943013bc4181f7d84a1b
schema: 34
jobs: 243
digests: 224
```

等待工具在 03:07:33 超时退出：

```text
maintenance lease not acquired before deadline; no writes
operator audit rows = 0
```

真实库计数仍为 failed=137/pending=11/succeeded=94、done digest=72/
pending=152；lease 仍是 runtime/fencing 29 并持续续期。没有留下无人值守的
apply 进程。