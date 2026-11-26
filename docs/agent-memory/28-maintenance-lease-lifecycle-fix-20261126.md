# Maintenance lease 生命周期根因与修复（2026-11-26）

> 本文解释为什么反复重启仍得到同一个“lease busy”结论，以及 v15 的修复边界。<br>
> 真实库未写入；60609 未由本轮重启或替换。

## 1. 根因

`backend/internal/memoryassembly/maintenance.go` 原来的结构是：

```text
runMaintenance
  acquire maintenance lease
  runMaintenanceOwned
    initial stages
    for { select ticker ... }   // 持久循环，不返回
  release lease (只有 ctx 取消/进程退出时)
```

`runMaintenanceOwned` 是**进程级持久 ticker loop**，包含：

- 30 分钟 maintenance tick；
- capture/idle digest tick；
- deadline repair tick；
- Core rebuild / Dreaming tick。

外层却把 lease 的 acquire、heartbeat、release 包在整个 `runMaintenanceOwned` 生命周期上。
结果：

- 进程启动后很快取得 lease；
- 即使没有 running job，lease 仍由 heartbeat 永久续期；
- operator 的 `AcquireMaintenanceLease` 永久返回 `acquired=false`；
- 重启只是让新进程重新取得 lease，结论完全相同；
- 只有停止进程或抢 lease 才能释放，但抢占会破坏 fencing 语义。

真实库证据：lease 多次重启后 owner/fencing 变化，但始终存在；operator apply 的
`memory_job_operator_audit` 为 0。详见 `26` §8。

## 2. 修复

提交：

```text
6f75dfc9 fix(memory): release maintenance lease between stages
```

改动：

- `runMaintenance` 只做 mode 检查并调用 `runMaintenanceOwned`；
- lease 改为**每个 maintenance stage 获取一次**；
- heartbeat 只在 stage 执行期间运行；
- stage 结束立即释放 lease；
- ticker 等待、进程空闲时不持有 lease；
- operator/API 可以在两次 stage 之间取得 lease；
- 不修改真实库、不新增 API、不改变 scheduled/forced consolidation 语义。

新增/更新回归：

```text
TestMaintenanceReleasesLeaseWhileIdle
```

它验证 maintenance loop 在 idle 时不再永久持有 lease，竞争 owner 可以取得 lease。

## 3. 验证

```text
go test ./internal/memoryassembly -count=1
PASS

GOMAXPROCS=2 go build -p 1 ./...
PASS
```

v15 候选：

```text
backend/.tmp/aicli-memory-core-20261126-v15.exe
sha256=f886c626d45d6b5d4ac616bd24e9903ee547ff3d49e7644ae3e0b21cfd9f0b11
```

v15 包含 v14 的 durable recall/usage turn identity 修复，以及本次 lease 生命周期
修复；v15 尚未重跑真实 provider ConPTY E2E，当前真实 E2E 证据仍是 v14。

## 4. 为什么重启仍失败

如果重启的是旧 `backend/aicli-2x.exe`，它仍执行旧的“永久持有 lease”代码。
重启后的新进程会再次取得 lease 并永久续期，所以 operator 仍然 `acquired=false`。

要真正解决运行态：

1. 停止/替换 60609 当前旧二进制；
2. 用 v15 或后续包含 `6f75dfc9` 的构建启动；
3. 确认 idle 时 lease 可被 operator 获取；
4. 再执行最小真实库 apply。

停止/重启 60609 需要单独批准；本轮没有执行。

## 5. 当前边界

- 真实库 apply：未执行；
- forced consolidation：未执行；
- 60609：未重启、未替换；
- 真实库 lease：仍由旧运行实例持有；
- v15：已构建，未部署；
- 代码修复：已提交并通过包测试/全量构建。