# 代码侧 gap 5–7 验证与真实库 apply 阻断（2026-11-26）

> 本文只验证**当前工作区**代码，不把未提交改动宣称为 HEAD 能力。<br>
> 真实库 apply 仍被 60609 的 maintenance lease 阻断；本轮未写真实库。

## 1. 推荐顺序中的 5–7

对应 `docs/agent-memory` 的剩余顺序：

```text
5. 旧 project_memory stage/checkpoint 的 revision-aware 失效
6. runtime-server 惰性 memory runtime 接线
7. manual consolidation focus session
```

核查结果：三者都已有实现和测试，不应再新增平行 API。

### 1.1 revision-aware compact refresh

实现：

- `backend/internal/contextmgr/memory_refresh.go`
  - `MemoryRefresher`
  - `MemoryRefreshRequest/Result`
  - `ProjectMemoryRevisionStore`
  - `ActiveSummaryRevision` 读取当前 stable summary revision
- `contextmgr.Manager` 在 prompt compaction 后调用 `RefreshMemoryAfterCompaction`
- `compactruntime.MaybeCompact` 成功后调用同一 barrier
- revision 变化会使旧 summary compaction checkpoint 失效

验证：

```text
go test ./internal/contextmgr ./internal/compactruntime \
  -run 'TestMaybeCompactTriggersMemoryRefreshBarrier|Test.*Revision|Test.*Checkpoint|Test.*ProjectMemory' \
  -count=1
PASS
```

其中 `TestMaybeCompactTriggersMemoryRefreshBarrier` 断言 refresh 被调用并返回新
revision；compactruntime 的 summary checkpoint 测试断言新 memory revision 会使
旧 checkpoint 失效。

### 1.2 runtime-server 惰性 maintenance

实现：

- `backend/internal/api/runtimeapi/memory_runtime_maintenance.go`
  - `lazyMemoryMaintenanceHost`
  - `startLazyMemoryRuntimeMaintenance`
  - `startAllLazyMemoryRuntimeMaintenance`
  - `stopLazyMemoryRuntimeMaintenance`
- lazy host 刻意跳过 consolidation，由主 maintenance loop 统一跑 scheduled
  consolidation，避免每个 workspace 重复周期工作
- `Handler.Close` 先停 lazy loop，再关闭 store

验证：

```text
go test ./internal/api/runtimeapi \
  -run 'TestLazyWorkspaceMaintenance|TestMemoryScheduledConsolidation|Test.*Memory.*Focus' \
  -count=1
PASS
```

`TestLazyWorkspaceMaintenanceStartsAfterLifecycleAndStopsOnClose` 覆盖 lifecycle
启动、配置刷新重启和 Close 停止。

### 1.3 manual consolidation focus session

实现：

- `Handler.RunMemoryConsolidationForWorkspace(ctx, workspace, sessionID ...string)`
- 有 focus session 时调用 `Consolidator.RunForcedForSession(ctx, "manual", session)`
- 无 focus 时保持 `RunForced(ctx, "manual")`
- `RunMemoryConsolidation`/`RunMemoryScheduledConsolidation` 的 scheduled/forced
  语义保持不变

验证：

```text
go test ./internal/memoryruntime \
  -run 'Test.*Focus|Test.*Consolidation' \
  -count=1
PASS
```

`TestCurrentSessionMemoryEntersSummaryAfterForcedConsolidation` 覆盖当前 session
记录进入 summary；API/HTTP 仍走同一 workspace + session 参数。

## 2. 真实库 apply 阻断

真实 `.aicli/memory/memory.db` 的 maintenance lease 在多次观察中均由运行中的
60609 持有并持续续期：

```text
owner_kind=runtime
fencing_token=28
acquired=false
```

因此最小真实批次（deadline repair、invalid_json retry、auth dead-letter）没有
执行；真实库计数在观察期间仍被宿主推进（failed 136→137、pending 12→11）。
详见 `26` §8。

## 3. 结论与剩余

已确认：

- 代码侧 5–7 不需要新增命令/API；
- 当前工作区对应测试通过；
- 真实库 apply 必须等维护窗口或停止写入；不能抢占 lease 或重启 60609 绕过。

仍未关闭：

- 真实库 apply、forced consolidation、read-path 验收；
- trigger=both 的运行态切换（需批准并重启）；
- G1–G5 的固定质量语料/cost/latency/CI/安全门禁；
- vector/rerank、完整 multi-tenant scope、Core 独立状态面/usage purge 等
  v1 之外的残留。

`memory_refresh.go` 等文件仍在当前未提交工作区；本文不把它们列为 HEAD 已提交
能力。发布前仍需在隔离提交上复现。