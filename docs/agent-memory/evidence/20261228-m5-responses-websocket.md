# Codex Responses WebSocket M3-M5 验收记录

日期：2026-12-28  
范围：M3 增量续接、M4 惰性启动、M5 本地生产入口、帧、网络与容量回归  
结论：本地入口、回环互操作、短时压力和 CLI 定向竞态通过。未连接真实上游，不据此修改默认值或宣称已放量。

## 已验证

- `go test ./internal/llm -count=1 -v`：通过，`internal/llm` 全套回归通过。
- `go test -p 1 ./internal/llm -run '^TestResponsesStartup' -count=1 -v`：通过；`off/connect/prewarm`、空预热结果复用、非空预热输出不提交、同线程前台竞争串行化、预热失败租约保留、预热 429 不污染业务冷却共 7 例通过。
- `go test -race ./internal/llm -run '^(TestResponsesStartup|TestResponses(FullReuse|IncrementalReuse)|TestResponsesContinuationRecovery|TestResponsesHistory|TestCodexResponsesReuse|TestCodexContinuation)' -count=1`，`GOMAXPROCS=1`：通过。
- `go test -p 1 ./internal/llm ./internal/llm/adapter ./internal/runtimeserver ./cmd/aicli/commands ./internal/api/runtimeapi -run 'Web[Ss]ocket|CodexTurn|CodexIdentity|CodexNativeHistory|SharedChatCodex|ProviderCodexWebSocketConfig' -count=1 -json`：通过，直连 Stream/aggregate、Gateway Stream/aggregate、CLI 共享聊天、Runtime/API 身份与配置往返均通过。
- 复验：`internal/llm` 增量/恢复/历史/启动定向回归及同范围 `-race` 通过；`internal/llm/adapter`、`internal/runtimeserver`、`cmd/aicli/commands`、`internal/api/runtimeapi` 的 Codex WebSocket/身份入口回归通过。

## 关键证据

- W01：`TestResponsesFullReuse` 与 `TestResponsesIncrementalReuse` 覆盖四条 LLM 入口；服务端实际计数为 `1 Upgrade / 3 create / 0 POST`，增量组只在匹配前缀时携带 `previous_response_id`，断线后全量重拨。
- W02：同组用例检查握手无旧 token、同轮业务帧携带、新轮不带。单次模式仍保留原粘性断言。
- W03-W05：历史改写、历史缩短、显式 ID、`previous_response_not_found`、连接限制和空闲断线测试通过；显式 ID 不污染自动基线。
- W06-W08：426、Retry-After 2/8 分钟、401/403/429/5xx、HTTP 回退与不可重放场景测试通过；已写入或已有业务输出的请求不自动重放。
- W09-W13：终态、取消、慢消费、队列、TTL/LRU、热重载、消息上限、压缩协商、心跳和本地读上限测试通过。
- W14：启动三态和预热失败/冷却隔离通过；预热使用空 `input` 与 `generate:false`，敏感动态 metadata 不发送；非空预热输出不会成为首个业务请求的自动续接基线。
- W14 并发：`TestResponsesStartupPrewarmSerializesSameThreadBusinessRequests` 验证同线程两次业务请求共 `1 Upgrade / 1 预热 create / 2 业务 create`，第二请求等待首请求完成，不重复预热、不并发发帧。
- W15：Provider 配置保存/加载/重载、三态能力判断、CLI 配置接口与非目标入口回归通过。

## 新增回归

- `backend/internal/llm/codex_responses_test.go`：新增 `TestResponsesStartupPrewarmDoesNotCommitNonEmptyOutput` 与 `TestResponsesStartupPrewarmSerializesSameThreadBusinessRequests`，分别锁定非空预热结果清基线、首业务全量发送，以及同线程竞争不重复预热的契约。

## HANDOFF-04 补验（2026-12-28）

以下计数依次为服务端 Upgrade / 全部 create / POST。命令及内存参数原记录于阶段交接文件 `HANDOFF-04.md` §3（未入库）。

- W04：`TestResponsesContinuationBoundaries`、`TestCodexOutputEvidence` 等覆盖空后缀、参数/指令/属性变化、迟到工具结果、加密 reasoning 及输出证据冲突。四入口非法工具配对 `tool_output_missing`，均 `0/0/0`。`TestCodexCompactContinuationWindow` 实测 `1/3/0`，压缩回滚后仍续接，提交后全量。
- W14：`TestResponsesStartupUpgradePolicy` 的 connect/prewarm 两种模式遇到 426，两次采样均为 `1/0/2`；403 或 429 限期内为 `1/0/0`。预热不透传逐轮 metadata，不把预热令牌交给业务，不预发动态指令，断线重拨不再预热。
- W15：诊断只记录是否携带前序/响应 ID，自动和显式 ID 在线路上保持原值；`internal/llm/adapter`、`internal/llm` 全包及 adapter/llm/chat/agent 定向 `-race -count=2` 通过。

## M5 增补：W11–W13 与 CLI 竞态

环境：Windows amd64，Go 1.27.1，Gorilla WebSocket v1.5.3，仓库 `8c4915222379` 加当前工作树。下列命令从 `backend/` 执行，测试端点为本机回环，数据为合成请求。

```powershell
$env:GOMEMLIMIT='700MiB'; $env:GOMAXPROCS='2'
go test -race -p 1 ./internal/llm -run '^TestResponses(RuntimeCapacity|SnapshotCapacity|NetworkPolicy|MessageBoundary|PingInsideFragmentedCompletion)$' -count=10
go test -race -p 1 ./internal/pkg/httpclient -run '^TestProviderWebSocket' -count=2 -v
$env:GOMAXPROCS='1'
go test -race -p 1 ./cmd/aicli/commands -run '^(TestSharedChatCodex|TestChatCodex|TestProviderCodexWebSocketConfig)' -count=2 -json
```

- **W11**：`codex_capacity_test.go` 的 `TestResponsesRuntimeCapacity` 用服务端屏障同时占满默认 32 槽，40 个不同线程均已进入传输层，8 个等待容量。释放后对 32 个驻留线程各追加 8 轮；逐帧检查线程内容、单项后缀和同连接前序 ID。每轮 `40 Upgrade / 296 业务 create / 0 POST`，退出后 40 个 reader 均结束，连接、线程和快照字节归零。10 轮合计 `400 / 2960 / 0`，无竞态报告。`TestResponsesSnapshotCapacity` 按记账值填满 64 MiB、拒绝额外 1 字节、释放后重用；不是实际 RSS 测量。
- **W12**：`codex_message_test.go` 的 `TestResponsesMessageBoundary` 从客户端原始写入解析长度、掩码、RSV1、continuation 和 FIN，解掩码并独立解压，与序列化的 create 逐字节比对。1 MiB 跨汉字边界和拒绝压缩均为 2 帧；协商压缩后重复文本为 1 帧，低可压缩输入为 2 帧，均只产生 1 条业务 create。超握手上限为 `1 / 0 / 1` 且 POST 原文不变。`TestResponsesPingInsideFragmentedCompletion` 在入站分片中插入 Ping，收到 Pong、正确恢复汉字并在同连接续接，计数 `1 / 2 / 0`。
- **W13**：`codex_network_test.go` 的 `TestResponsesNetworkPolicy` 对直连、环境代理、环境 NO_PROXY、显式代理、显式绕过各做两次同线程采样，再由另一线程触发 426 回退。每组 `2 Upgrade / 2 create / 1 POST`；代理组走 3 次本地 CONNECT 且 0 次直拨，直连和绕过组相反。TLS 主机名不匹配原先会拨号 3 次；修正 `codexWebSocketRoute.dial` 后在允许重试的预算下只拨 1 次，返回 `tls_verification_failed`，无 Upgrade、create 或 POST。
- **W13 拨号策略**：`websocket_network_test.go` 的 `TestProviderWebSocketDialPolicy` 先复现显式 HTTP 代理和 NoProxy 路径忽略 HTTP 自定义拨号器，修正 `ProviderWebSocketDialer` 后两条路径均保留拒绝结果。`TestProviderWebSocketDualStack` 使用本机 localhost 双栈解析，在套接字创建时注入首地址族不可用，两轮均回落到 tcp4；仅单栈环境会跳过此例。
- **CLI**：共享聊天、压缩、全量/增量、失败防重放和配置共 7 个顶层用例各通过 2 次。此前 `VirtualAlloc errno=1455` 编译限制本次未复现；不代表整个 CLI 测试包都跑过 `-race`。
- **回归范围**：`go test -p 1 ./internal/llm ./internal/pkg/httpclient -count=1 -json` 通过 486 + 28 个顶层用例；`go test -p 1 ./internal/llm/adapter ./internal/runtimeserver ./internal/api/runtimeapi ./internal/agentconfig -run 'Web[Ss]ocket|CodexTurn|CodexIdentity|CodexNativeHistory|SharedChatCodex|ProviderCodexWebSocketConfig' -count=1 -json` 通过 2 + 4 + 8 + 3 个顶层用例。工作区随后出现并行启动生命周期改动，再执行 `go test -race -p 1 ./internal/llm -run '^TestResponses(RuntimeCapacity|SnapshotCapacity|NetworkPolicy|MessageBoundary|PingInsideFragmentedCompletion|Startup|IncrementalReuse|FullReuse)' -count=1` 通过；全包计数对应之前的测试快照。

## W11、W12、W14 接续补验（2026-12-28）

Windows amd64，Go 1.27.1，工作树基线 `8c491522`。均为本机回环合成请求，从 `backend/` 执行：

```powershell
$env:GOMAXPROCS='2'; $env:GOMEMLIMIT='520MiB'
go test -race -p 1 ./internal/llm -run '^TestResponses(Startup|OutboundLimit|Protocol|ReloadInFlight|NoReplay|RetryAfter|CancelQueue|BusyShutdown|IdleAndRollback|IsolationAndEviction|RuntimeCapacity|SnapshotCapacity)' -count=10
go test -p 1 ./internal/llm -run '^$' -bench '^BenchmarkResponsesRuntimeSoak$' -benchtime=180s -count=1 -v
go test -race -p 1 ./internal/llm -run '^$' -bench '^BenchmarkResponsesRuntimeSoak$' -benchtime=50x -count=1 -v
go test -p 1 ./internal/llm -run '^TestResponsesIndependentPeer$' -count=3
```

- **W11 持续复用**：`codex_soak_test.go` 在同一 runtime 保持 32 条连接，每个线程逐轮切换 turn，交替提交全量与增量。`llmtest.Responses.TakeFrames` 每批移交帧并清空引用，累计序号和计数不重置。每批核对连接归属、单项输入、前序 ID 和物理连接预算。实跑 217.669s，16,964 个计时批次加 2 个准备批次，`32 Upgrade / 542,912 业务 create / 0 POST`，无重拨。另跑 `-race` 50 个计时批次，`32 / 1,664 / 0`。两次关闭后 32 个 reader 均退出，连接、线程、快照字节归零。
- **W11 资源口径**：非竞态运行的批末快照记账峰值 13,804 B；准备后及关停前各执行两次 GC，Go `HeapAlloc` 分别为 2,818,312 B 和 2,856,080 B。对该 `llm.test` 进程采样 `Get-Process -Id <pid>` 的 `PeakWorkingSet64` 最大读数 88,059,904 B（83.98 MiB，含本机服务端和测试框架），不是生产内存上界，也不代表长时间运行绝无泄漏。
- **W12 独立实现**：`codex_interop_test.go` 用已依赖的 `golang.org/x/net/websocket` v0.58.0 作为非 Gorilla 服务端，验证客户端提出压缩但服务端未启用时，1 MiB 首帧与尾帧能还原完整中文输入；第二次在原连接上仅发后缀并引用首次响应。3 次均 `1 / 2 / 0`。独立端未测试协商成功后的压缩；FIN、掩码和独立解压仍以原始帧用例为准。
- **W14 失效与并发**：`codex_startup_lifecycle_test.go` 在握手成功、426、预热完成前分别阻塞服务端，再替换 Provider、关闭并同名重开线程或回滚。修复前替换/回滚的 6 例分别出现旧代 `1 / 2 / 0`（含一次业务）或 `1 / 0 / 1`。修复后旧代只有原握手及至多一次已发预热，零业务、零 POST，返回不可重放错误；新代可正常全量发送。无响应预热曾阻塞排队者，现可释放同线程及容量等待者，已写业务仍能按原快照结束。
- **W14 超限**：测试预热时握手上限为零或首文本前收到 1009，原先两次采样分别 `2 / 2 / 0`、`2 / 3 / 0`。修复后分别 `1 / 0 / 2`、`1 / 1 / 2`，仅 HTTP 发送完整业务，未携带预热属性，5 分钟后首次采样全量重拨。已收 metadata 再收到 1009 不触发 HTTP。上述生命周期、超限和关联竞态组重复 10 次通过。

### 接续后的回归范围

- `go test -p 1 ./internal/llm/adapter ./internal/llm ./internal/pkg/httpclient -count=1` 全部通过；新增独立端用例后，`go test -p 1 ./internal/llm -count=1` 再次通过。
- `go test -race -p 1 ./internal/llm -run '^TestResponses(IndependentPeer|MessageBoundary|PingInsideFragmentedCompletion|Startup|IncrementalReuse|FullReuse|NetworkPolicy)' -count=3` 通过。
- 阶段交接记录 `HANDOFF-04.md`（未入库）§3 中的 adapter、llm、chat、agent 定向竞态命令和 `GOMAXPROCS=1`、`GOMEMLIMIT=600MiB` 下的 `go test -race -p 1 ./cmd/aicli/commands -run '^TestSharedChatCodex' -count=2` 均复测通过。未重跑全仓。

### 本次接续复测（2026-12-28）

- `GOMAXPROCS=2`、`GOMEMLIMIT=520MiB` 下，`go test -race -p 1 ./internal/llm -run '^(TestResponsesIndependentPeer|TestResponsesMessageBoundary|TestResponsesPingInsideFragmentedCompletion|TestResponses(RuntimeCapacity|SnapshotCapacity|OutboundLimit|IsolationAndEviction))$' -count=3 -v` 三轮全部通过。每轮均覆盖 Gorilla 服务端成功压缩协商、压缩拒绝、1 MiB 多字节边界、独立端、Ping 分片、容量和隔离回收。
- `BenchmarkResponsesRuntimeSoak` 以 `-benchtime=30s` 通过：32 条长连接、110,560 条业务 `create`、0 次 POST，峰值快照记账 13,804 字节，`HeapAlloc` 从 2,832,800 增至 2,852,288 字节，关闭后 reader、连接、线程和快照归零。该数字是本机合成负载结果，不是生产容量承诺。
- `golang.org/x/net/websocket` v0.58.0 的独立端实现明确返回 `ErrUnsupportedExtensions`，不发送 `Sec-WebSocket-Extensions`，因此不能诚实覆盖“独立实现端成功协商 permessage-deflate”；成功协商路径由 Gorilla `TestResponsesMessageBoundary/compression` 与 `compressed-fragments` 覆盖，独立端保留未协商兼容性覆盖，不伪造压缩成功证据。

## 未验证与环境限制

- `go test ./... -count=1` 仍有两个非目标失败：`cmd/aicli/commands` 的 `TestChatInteractiveDirectWriterInventory`（期望 17、实际 19）和 `internal/toolkit/tools` 的两个 `rg` 参数断言；本次未修改这两处。

- 未运行获准的真实兼容端点联调，未验证真实 Gateway/代理/DNS/TLS/上游计费语义。
- 本地帧和网络证据不代替获准兼容端点的握手、分片、压缩、续接、中断或真实出口验证。未覆盖真实 SOCKS5、外部 DNS 或企业证书环境。
- 仅完成分钟级本地持续负载，未做小时级长稳、真实业务内存峰值与发布前后首事件延迟、上传字节、失败率对比。启动仍在首业务请求前惰性执行，非 actor 后台预热。
- 当前未改变 `supports_websockets`、`reuse`、`incremental`、`startup` 的默认值，也未启用真实端点放量。
