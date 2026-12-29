# Codex 会话标识对齐计划（Session Identity / Turn Metadata）

- 初稿：2026-12-27；完整性复审修订：2026-12-28
- 状态：2026-12-29 P0/P1 主链和 P2 核心机制已实施；本地验收与未决边界见下。§1–§8 保留评审基线、备选方案和验收要求；其中的“待确认”“未实施”描述为历史状态，不代表当前开关或发布结论。
- 对比基线：
  - Codex：`E:\projects\ai\codex`，`codex-rs` 工作区 HEAD `f8cc658d46`
  - 本项目：`main@8c491522` + 当前工作区未提交改动（含 `backend/cmd/aicli/commands/chat_*.go`、`backend/internal/llm/*` 等）
- 范围：**codex 协议请求的会话/路由标识**，从 CLI、Runtime API、Agent、SessionActor、compact 的身份来源，经 provider 配置与 LLM 发送层，到 HTTP 头/体和 WS 握手/帧。内部调用方按 §3.2.2 分类，不因共用发送层自动纳入。除明确另立任务外，不改会话存储 schema、调度配额、资源访问权限、模型/工具渲染、重试机制或非 codex 协议行为。

## 增量验收（2026-12-29，基线 `eb400e37`）

**当前契约**：普通 Codex 请求缺省仍为 `legacy`。独立自动标题任务使用临时线程、轮次和缓存键，只有此任务缺省用 `full`，不修改 Provider 配置。显式模式在两条路径上均优先；标题的 `legacy` / `headers` 仍保留 `thread_source: thread_title` 操作标记，不提交完整逻辑身份。见[配置说明](../config/aicli-config-load-save.md)、`TestSessionTitleCodexCustomHeaders` 和 `TestCodexIdentityWire`（含缺省模式）。

**切换规则**：同轮粘性状态按实际 provider、model、endpoint、授权等隔离，新轮不沿用。物理连接按 [WS 方案 §3.1](./codex-responses-websocket-alignment-plan-20261228.md) 判定；仅模型或工具属性变化且连接键不变时可复用，但必须全量发送，不自动带旧 `previous_response_id`。若 Gateway 重算 `gw_` 改变了稳定路由头，则连接键也变了。`TestResponsesContinuationBoundaries/model` 与 `/tools` 验证前者，不能外推为跨路由共享。

| 项目 | 本地证据与结论 |
|---|---|
| T01 | `TestCodexIdentityCLIBatchWire` 通过 CLI 批处理执行器注册真实 SessionActor；捕获两级派发的 HTTP 请求，比对独立键、父线程、父/根 turn、`collab_spawn` 与 `thread_spawn`。 |
| T02 | `TestCodexIdentityDelegationScopes` 从 API 普通 spawn 的实际身份分别走 scheduler 直跑、SQLite 批次和宿主 Actor。三级树的逻辑 root 不替代 `RootScopeID`：仅批次所在配额域在运行中满载，终态释放。用子循环绑定的 scope 实读 Artifact：自身、直接父允许；根、兄弟、配额域和无关会话拒绝。 |
| P0.5 | `TestCodexIdentityDebugCacheSurface` 捕获真实 Provider 调试事件；`codex_thread_id`、`codex_logical_session_id` 独立改变时完整请求指纹变化、缓存指纹不变，换 wire key 后缓存指纹变化；仅自由 metadata 不产生两个字段。 |
| T03–T11、T13–T15 | 主要本地证据见下表与分项记录；T04 的恢复入口是显式重交，不新增启动扫描。 |
| T12 | 本地直连与注入的 Gateway 选路器已覆盖；外部宿主选路器热更新、真实兼容服务仍待联调。D8 静态 Headers 另案。 |
| T16 | P2 已由 [WS 方案 §11](./codex-responses-websocket-alignment-plan-20261228.md) 承接；按 W01–W15 分项记录，不将本地通过等同真实上游验收。 |

**历史失败更正**：`TestChatInteractiveDirectWriterInventory` 已在 `e983cb4a` 修复后复测通过。下列 12 月 28 日失败记录仅描述当时工作区。

## 实施记录（2026-12-28，工作区基线 `8c491522`）

用户确认 **DC-1 A′**：默认 `Session-Id` 跟随最终 wire `prompt_cache_key`，不是稳定会话号。**DC-2**：child 独立缓存键，不提供继承开关。**DC-3**：头、体共享同次发送的身份；Gateway 静态 headers（D8）另案。**DC-4**：full 同发 `originator` 头和体，不提供安装 ID。**DC-5 A**：保留 `/responses/compact`，不是原生 v2。**DC-6**：只补单次 WS 握手和帧；P2 另审。

```yaml
providers:
  items:
    my_provider:
      protocol: codex
      codex:
        identity_mode: headers
```

只给已有 provider 添加 `codex.identity_mode`。缺省或 `legacy` 使用旧行为；`headers` 为真实请求增加 Thread/Client 路由头；`full` 再增加窗口、兼容头与 `client_metadata`。按 provider 先试 `headers`，再启用 `full`；严格服务拒绝时改回 `headers` 或 `legacy` 并重载，不隐式重发。未开放 `session_id_source` 或 `inherit_root_cache_key`。合法路由覆盖不改变 body 中的逻辑 ID。按 `client_metadata.session_id` 关联会话树，按 `thread_id` 关联当前线程；调试字段 `codex_logical_session_id`、`codex_thread_id` 不参与缓存指纹。无可信会话快照的旧入口不从自由 metadata 推导身份。

压缩保持裸 session 原始键，Gateway 仍按实际工具面 scope；窗口来自触发时 epoch。`trigger` 为 `manual` / `automatic`，`reason` 取明确的触发原因（缺省 `context_limit`），`phase` 为 `pre_turn` / `mid_turn`，`implementation` 为 `native` / `summary`，不虚构 `strategy`。手动压缩不带 turn。恢复仅用已有会话上下文与匹配的委派，不把 `RootScopeID` 当作树根。

---

### 本次验证证据与边界

| 验收项 | 本次实测 | 仍需验证 |
|---|---|---|
| T01–T04、T15 | CLI/API `Test*BatchWorkerRunsThroughRealSessionActor*` 验真实 actor 派发；`TestSessionIdentityLineage` 验三级委派、缺失与冲突；`TestCodexIdentityChildRestart` 验重建宿主后重试与追问；`TestCodexIdentityQueuedBatchProcessReplay` 验跨进程重放；`TestCodexIdentityOrdinarySpawnAndFork` 验 API 普通 spawn、连续 fork 与独立追问；`TestCodexIdentityCLIOrdinarySpawnWire` 验 CLI fresh、fork 及根窗口推进后的独立追问 | 无幂等重交的启动自动恢复（调度边界见下） |
| T05–T06 | `TestSharedChatCodexIdentityFrozenRoute` 捕获切换前后请求；`TestGatewayClientCall_FallbackScopesCacheKeyToFinalWireToolGeneration` 验 full→headers、`gw_`、粘性隔离；`TestCodexIdentityDynamicRoute` 经真实 ReAct 工具上报、健康门禁和成本护栏捕获 A→B→A（B 分别为 Codex headers 和 OpenAI） | 真实上游路由与缓存亲和观测 |
| T07–T09 | 下文「压缩及窗口提交」与「CLI 共享聊天」：Runtime API、SessionActor、SQLite、ReAct、CLI 及本地 HTTP 验证手动与自动压缩、降级、取消、持久化失败、同轮继续、下一轮恢复及仅前缀改写；Gateway 成功与 503 均只选一次资源。降低编译并发后，`TestSharedChatCodexCompactWire` 定向 `-race` 通过 | 真实上游缓存亲和不在本地验收范围 |
| T10–T12 | `TestCodexIdentityOverridesAndExtensions`、`TestCodexIdentityHeaderBudget`、`TestCodexIdentityConfigRoundTrip`、`TestCodexIdentityWire`、`TestCodexIdentityWS` 覆盖模板、冲突、字节边界、保存失败不落盘、直连与 Gateway Call/aggregate/Stream 及 WS；`TestCodexIdentityHotReloadWire` 验直连 HTTP 与 WS 重拨；`TestCodexIdentityGatewayHotReloadWire` 验配置热更新与跨 provider 重选（注入本地测试选路器，HTTP） | 外部宿主选路器热更新、真实上游缓存亲和 |
| T13–T14 | `TestStreamLLMChat_AttachesSessionMetadataForPromptCaching` 验宿主 turn 与 trace 不同，旧入口仅自由 metadata 时不投影；`TestCodexIdentityAgentChatStreamReopen` 验 API 非 ReAct 同名模型选路、SSE 中断重开及跨 turn 隔离；`TestCodexIdentityBusinessWire`、`TestCodexIdentityInternalWire`、`TestCodexIdentityCLIDiagnosticsWire` 分别捕获 Skill/Orchestrator、内部操作和诊断请求 | §3.2.1–§3.2.2 所列入口之外的新调用方须另验 |
| T16 | 12 月 28 日未纳入 P0/P1；后续 P2 已实施 | 核销见文首链接 |

在 `backend/` 执行 §6.1 基线、§6.2 包组及定向重跑。`GOMAXPROCS=2 go build -p 1 ./...`、`GOMAXPROCS=2 go test -p 1 -count=1 ./internal/llm/...`、`GOMAXPROCS=2 go test -race -p 1 -count=1 ./internal/llm/adapter ./internal/llm -run 'TestCodexIdentity|TestSessionIdentity|TestCodexTurnIsolation'` 通过。§6.2 的 `internal` 包组通过；并行编译 CLI 遇 Windows 1455，改为串行，`cmd/runtime-server` 通过。以上不构成真实后端亲和验证或全量发布批准。

**未通过的回归**：`GOMAXPROCS=2 go test -p 1 -count=1 -json ./cmd/aicli/commands` 仅 `TestChatInteractiveDirectWriterInventory` 失败，单独重跑复现。`8c491522` 中 `chat_memory_command.go:handleMemoryCommand` 已有 19 处 `fmt.Print*`，`chat_command_result_test.go:1135` 的清单为 17；两个文件均未改动。本次未放宽清单或修改 `/memory`，CLI 整包不计通过。最终 provider 名称传递修正后，配置、CLI 身份与子代理定向测试及直连/Gateway WS 的 `-race` 用例通过；Windows 内存不足后重跑 `GOMAXPROCS=2 go build -p 1 ./...` 成功。

### 增量验收（2026-12-28，P0/P1 组合）

- **T13 修复**：两个 provider 同时声明同一模型时，`POST /api/agent/chat` 的非 ReAct 流此前只把显式 provider 写入路由记录，实际请求和重开流都到了默认 provider。现将显式选择传给 `LLMRuntime.Stream`，未显式选择时仍由运行时按模型选路。每次直连流新建 `CodexTurnState`；本地 SSE 首次只发 `response.created` 即结束，第二次请求保留原 turn、窗口和同路由状态，下一轮不再带旧状态。
- **T03/T04、T09 部分**：临时 SQLite 会话库，API scheduler→SessionActor→本地 HTTP。三级委派中，子任务首次发包使用窗口 0，失败后 actor 撤回末尾用户提示并持久化窗口 1。关闭宿主、重开会话库，显式重交同一任务保留子 turn 与父/根 turn，独立追问则仅保留会话树。两者均使用子线程自己的第 1 代键。未模拟整机崩溃、持久 runtime store 或自动账本恢复。
- **T05/T06、T12**：本地 ReAct 先避开不健康候选，经难度工具升级后触发成本护栏返回基线，窗口不变，仅原路由取回 A 的状态。直连配置从 `headers` 切到 `full`，非法保存后仍为 `full`，再切回 `legacy`；逐次比对 HTTP 和 WS 握手/首帧，严格 HTTP 服务拒绝 `full` 未触发隐式重发。此处不验证真实上游缓存命中。
- **竞态验证**：首次 `-race` 发现新测试在启动后台服务后直接替换事件存储，已改为宿主启动前注入隔离存储。`backend/` 下以 `GOMAXPROCS=2 go test -race -p 1 -count=1` 分组验证 `internal/llm/adapter`、`internal/llm`、`internal/agent`、`internal/api/runtimeapi`、`internal/runtimeserver` 身份用例，最终通过。
- **增量回归**：`GOMAXPROCS=2 go build -p 1 ./...` 通过；同环境 `go test -p 1 -count=1` 的 `./internal/agent`、`./internal/llm/...`、`./internal/api/runtimeapi`、`./internal/runtimeserver`、`./cmd/runtime-server` 通过。`./cmd/aicli/commands` 整包失败，`-json` 重跑仅 `TestChatInteractiveDirectWriterInventory` 一项测试失败（`handleMemoryCommand` 期望 17、实际 19），CLI 身份与真实子代理用例通过。未修改这两个 `/memory` 相关文件。

### 审查修复（2026-12-28，T04 / T12）

- **已物化的子会话**：此前 T04 重试时重新提供了 `ParentIdentity`，去掉后真实请求缺失 `root_turn_id`。现在创建会话时在现有 context 保存原批次委派的父/根 turn，独立于收件箱可改写的 `agent_parent_turn_id`。CLI/API 共用提交路径仅对同批次、同任务、同子线程及匹配的当前委派补缺，不从历史消息推断。`TestSessionIdentityBatchRetryBinding` 验旧记录、冲突与显式快照优先。
- **未入场的 queued 批次**：在现有任务 spec JSON 保存请求树根及根 turn；重放从批次行取直接父身份，各任务证据不一致时不取树根。不迁移数据库，不恢复粘性令牌，不用 `RootScopeID` 代替逻辑树根。`TestCodexIdentityQueuedBatchProcessReplay` 用两个独立 Go 测试进程运行 API 宿主：第一个在 SQLite 事务提交、worker 入场前退出，第二个通过同父会话和幂等键重放，核对原任务终态、实际 HTTP 的子/父/根 turn、独立缓存键、窗口和空粘性状态。**此处有显式重交**，不是启动扫描或任意中断任务自动重跑；不改变过期、取消或重复执行策略。
- **配置冲突**：按层检查重名异值，再以 provider 优先校验有效头。`full` 的 `originator` 只接受当前产品标识或 `{client}`，`x-codex-parent-thread-id` 只接受 `{parent_session_id}`；窗口、子代理、turn JSON 不接受静态或模板覆盖。合法别名仍由投影决定是否发送。`headers`、`legacy` 及三个可覆盖路由头的行为不变。`TestCodexIdentityProviderUpdateChecksGlobalHeaders`、`TestCodexIdentityConfigRoundTrip`、`TestCodexIdentityHotReloadWire` 覆盖单 provider、结构化及原始配置保存，冲突不落盘，随后 HTTP/WS 仍使用旧的有效配置。

- **修复后回归**：`TestCodexIdentityChildRestart` 重试阶段同时移除 `ParentIdentity` 和 `ParentTurnID`，实际 HTTP 仍保留原父/根 turn，独立追问不带二者。`TestCodexIdentityHotReloadWire` 还经 `PollOnce` 与生产配置解码器验证外部冲突不替换快照。Windows 首次编译遇内存不足；最终在 `backend/` 以 `GOMAXPROCS=2 GOMEMLIMIT=480MiB` 执行 `go build -p 1 ./...`、`go test -p 1 -count=1 ./internal/agentconfig ./internal/agentcontrol ./internal/subagentbatch ./internal/runtimehost ./internal/llm/... ./internal/agent ./internal/runtimeserver ./internal/api/runtimeapi ./cmd/runtime-server` 均通过。CLI 定向 `TestLocalBatchWorkerRunsThroughRealSessionActorAndIsMessageable`、`TestSharedChatCodexIdentityFrozenRoute` 通过；本轮未重跑 CLI 整包及 `-race`。

### 普通 spawn 与连续 fork（2026-12-28，T03 / T15）

- **修复一**：根会话 epoch=4 时，首个 fork 实发 `fork-one#prompt-cache-epoch-4`。两个宿主改用 `CloneForAgentFork`，保留选定历史，清除父线程的 epoch、上次派发绑定与批次任务标识。`TestLocalActorRegistrySpawn_ForkStartsIndependentThread` 验 CLI 子会话落盘后为独立线程，原会话仍保留原窗口及批次标识。
- **修复二**：第二层 fork 实发 `root_turn_id` 为空。建立子会话时只从与当前父线程、父 turn、树根一致的委派保存待用根轮次。收件 actor 在覆盖派发绑定前核对初始指令、收发双方、来源轮次及执行代次；不从自由消息字段补根轮次。`TestSessionIdentityInitialDispatchBinding` 验错配、陈旧记录与后续消息。
- **实测范围**：`TestCodexIdentityOrdinarySpawnAndFork` 走 API controller → mailbox → SessionActor → 本地 HTTP。对照 fresh、全量 fork、再 fork 最近两条消息的请求内容与缓存键，两个 fork 均从自己的窗口 0 开始。第二次调用 controller 复用第一层 actor 实际接收的上下文，未手工构造父身份；独立追问不带旧委派轮次和粘性状态。该用例连续三次通过；没有模拟模型自行产生嵌套工具调用。
- **启动恢复边界**：CLI `runLocalSubagentStartupRecovery` 使用无 worker 的恢复协调器，按当前父会话收敛过期记录与重放终态；API `SetSubagentBatchStore` 仅注入共享账本。没有把启动扫描改成自动执行。无重交续跑需单独明确可执行范围、父会话授权及去重策略，不属于本次身份修复。
- **回归**：首次将 `GOTMPDIR` 设在仓库内，导致 Windows 路径分隔符、临时目录判定和配置向上查找干扰测试。改用仓库外独立的 Windows 临时目录并统一 `TEMP`、`TMP` 和 `GOTMPDIR`，未改断言。`backend/` 下 `go test -p 1 -count=1 ./internal/agentcontrol ./internal/chat ./internal/runtimehost ./internal/api/runtimeapi`、CLI 的 fork 隔离、工作目录继承、真实批次 actor、共享聊天路由四个定向测试和 `go build -p 1 ./...` 均通过。本轮未重跑 CLI 整包和 `-race`。

### 压缩及窗口提交（2026-12-28，T07–T09）

- **修复**：`POST /api/agent/chat` 的自动压缩原先只替换内存历史，未标记 SQLite 投影替换，也未提交 epoch。实测 native 成功后同轮直连流仍发 `:4` 而非 `:5`。API 与 Actor 手动、自动路径现共用 `Session.ApplyCompactHistory`；写入失败同时恢复原历史、可见范围、替换标记及 epoch。`TestCodexIdentityAPIAutoCompact` 比对本地 HTTP 的头、体、输入和 SQLite 重载后的投影；直连流原有裸键策略不变。
- **手动**：`TestCodexIdentityManualCompact` 经命令路由、Actor、SQLite 与本地 HTTP 验证 11 种情况。手动压缩不复用传入的旧 turn，native 与 summary 都用触发窗口 4 和裸键。允许的 native → summary → 确定性降级只有前两步发包，显式 deterministic 零请求。成功后下一次 Actor 请求使用窗口与缓存键代次 5；显式 native 失败、空输出、空历史跳过、历史拒绝、在途取消及写入失败均保持 4。注入写入失败时分别检查持久化钩子生成的候选副本、回滚后的 Actor 原对象和 SQLite 原记录。
- **取消**：`TestMaybeCompactCancellation` 复现并覆盖刷新期间取消仍返回可提交结果、包裹的 `context.Canceled` 被当成可降级错误。压缩运行时在适配器返回和记忆刷新后检查调用方取消；取消不重试摘要、不转确定性替换。普通上游失败仍允许原有降级。
- **同轮继续**：`TestCodexIdentityCompactContinuation` 通过真实工具循环触发请求数阈值，native 不可用后 summary 仍用原 turn、`mid_turn`、`request_round_limit` 和窗口 4。同轮下一步含检查点，重新创建 loop 的下一轮继续用 5。另一路通过 PreCompact hook 禁止语义压缩，仅改写模型可见前缀，三次请求窗口依次为 4、4、5。
- **Gateway**：`TestGatewayClientRemoteCompactCodexUsesSelectedProviderCompactEndpoint` 与 `TestGatewayRemoteCompactFailureSingleSelection` 分别验证 200、503 时仅一次选路，后者核对实际 `/compact` 请求数、`gw_` 键、路由头和原窗口。上述 HTTP 组合及取消定向验证均连续通过三次；不代表真实上游缓存命中。
- **回归**：Windows 独立临时目录下，`backend/` 执行 `go build -p 1 ./...`、`go test -p 1 -count=1 ./internal/compactruntime ./internal/chat ./internal/agent ./internal/api/runtimeapi ./internal/llm/...` 及 CLI 共享聊天路由、压缩预检、失败继续、状态与缓存键定向测试均通过。`TestMaybeCompactCancellation`、`TestCodexIdentityCompactContinuation`、`TestCodexIdentityManualCompact` 和 `TestCodexIdentityAPIAutoCompact` 另经 `-race -p 1 -count=1` 通过。`gofmt -l` 和 `git diff --check` 无错误。未跑 CLI 整包或全仓 `-race`，未改启动调度、D8、P2。

### CLI 共享聊天（2026-12-28，T07–T09 补充）

- **实发复现**：CLI 自动压缩写盘失败后仍报告成功，同轮普通请求误用窗口 5；请求数阈值触发的预检压缩已替换输入，却仍沿用窗口 4。
- **修复**：`commitSharedChatCompaction` 在独立副本上准备历史、epoch、标题和请求进度，复用原会话写入流程，成功后再更新 CLI。自动压缩写入失败时沿用旧历史；请求数预检写入失败则停止本次请求。预检成功后即使仍超出发送预算，已提交的窗口也只推进一次。取消不继续发起普通请求；请求数和用户轮次触发分别报告 `request_round_limit`、`user_turn_limit`。
- **实测**：`TestSharedChatCodexCompactWire` 经 CLI 执行器、SQLite 和本地 HTTP 检查自动压缩成功、写盘失败、在途取消、请求数预检成功、预检写盘失败及预检后仍超预算六种情况。检查压缩请求使用裸键及原窗口，普通请求使用对应代次的键与输入，重载 SQLite 后再发下一轮。`TestExecuteToolLoop_CompactCancellationStopsPreflight` 验被包装的取消错误不被本地改写吞掉。
- **回归**：`backend/` 下 `go build -p 1 ./...`、`internal/chatcore`、`internal/compactruntime`、`internal/chat`、`internal/agent`、`internal/api/runtimeapi` 整包及 CLI 压缩、路由和会话同步定向测试通过。部分 SQLite 用例首次遇 Windows 分页文件不足，降低并发后定向和整包重跑通过。`chatcore` 取消与历史拒绝定向 `-race` 通过；CLI `-race` 在编译阶段遇 Windows 1455，测试未执行。本次未跑 CLI 整包。

### 身份隔离与 Gateway 重选（2026-12-28，T01 / T03 / T06 / T12 / T14 / T15）

- **CLI 子会话**：`TestCodexIdentityCLIOrdinarySpawnWire` 通过本地 actor 和 HTTP 对照 fresh 与全量 fork。只有 fork 带根历史。根窗口从 4 推进到 5 后，fork 独立追问仍使用自己的缓存键、窗口 0 和原前缀，保留根与直接父线程，换用新 turn，不带旧委派轮次或粘性状态。
- **业务调用**：修复前，只有 thread 的快照也投影了身份，Skill 首步可能借用外层状态，两步间又可能丢失状态。`BusinessCallContext` 仅接受显式、有效的 thread 和 turn，给每次业务调用分配独立状态。`TestCodexIdentityBusinessWire` 对照显式快照、独立调用和缺 turn 三组请求；仅第一组关联业务身份，且只有 Skill 第二步复用第一步状态，Orchestrator 不复用。
- **内部与诊断**：`TestCodexIdentityInternalWire` 曾复现八个内部请求均带外层粘性状态。现在 Planner、四项 Memory、Team 规划与合成、API 审批解释使用 `InternalCallContext` 隔离业务快照和状态，前后对照请求仍能复用外层状态。`TestCodexIdentityCLIDiagnosticsWire` 另验 pipe、test、context 输入与输出、CLI 审批解释、模型列表和两次探测；不附加业务身份，两次探测的合成标识不同。
- **Gateway**：`TestCodexIdentityGatewayHotReloadWire` 走配置文档保存、热更新回调和 `GatewayClient`，注入本地测试 `ResourceManager`。阻塞在途请求并更新配置，503 后重选另一 provider；非法保存不替换有效配置。七次选路与 HTTP 请求一一对应（200、503、200、200、503、200、200）。逐次核对模式、`Session-Id` 与最终 `gw_` 键、同路由状态复用和新 turn 隔离，原始键未被改写。未验证外部宿主的选路器热更新、真实上游路由或缓存命中。
- **定向验证**：`backend/` 下 `go test -p 1 -count=3` 分组运行上述五项，均通过。Windows/amd64、Go 1.27.1，关闭模块下载与在线测试，使用回环 HTTP；`GOMAXPROCS=2`、`GOMEMLIMIT=2600MiB` 下 `go test -race -p 1 -count=1 -json ./internal/api/runtimeapi ./internal/runtimeserver -run '^TestCodexIdentity(Business|Internal|GatewayHotReload)Wire$'` 三项均通过，退出码 0。
- **整包回归**：`go build -p 1 ./...` 通过。`go test -p 1 -count=1` 分组验证 `internal/agent`、`internal/skill`、`internal/memoryruntime`、`internal/runtimehost`、`internal/llm/...`、`internal/runtimeserver` 和 `internal/providerops`，均通过。`internal/api/runtimeapi` 整包首轮失败（138.332s，出现 SQLite / 团队测试栈），独立复跑通过（142.275s，退出码 0）。暂按瞬时失败记录，未确定原因，未修改相关测试或 SQLite 代码。

- **CLI 回归**：`GOMAXPROCS=1`、`GOMEMLIMIT=1350MiB` 下 `go test -p 1 -ldflags='-s -w' -count=1 -json ./cmd/aicli/commands` 退出码 1（267.384s；顶层测试 4453 通过、10 跳过、1 失败）。仅 `TestChatInteractiveDirectWriterInventory` 失败，独立复跑仍退出 1。核对 `8c491522` 与工作区，`handleMemoryCommand` 均有 19 处 `fmt.Print*`，清单均为 17；未改动这两个文件或放宽断言。
- **CLI 竞态补验**：沿用上述 CLI 环境与编译参数，增加 `-race`，用 `-run '^Test(CodexIdentityCLI(Diagnostics|OrdinarySpawn)Wire|SharedChatCodex(IdentityFrozenRoute|CompactWire))$'` 验证诊断、普通 spawn、冻结路由和共享聊天压缩，四项均通过（退出码 0）。此前 Windows 1455 阻塞的 CLI 压缩用例已完成定向验证。未执行全仓 `go test -race ./...`；定向结果不代表 CLI 整包或全仓竞态通过。

## 1. 结论摘要

| 结论 | 说明 |
|---|---|
| 对齐的部分 | `X-Codex-Turn-State` 单轮粘性路由（HTTP header / WS 握手 / WS 帧 / 元数据事件捕获与过滤）；WS v2 `OpenAI-Beta: responses_websockets=2026-02-06`；`prompt_cache_key` 驱动缓存亲和；`Session-Id` 派生 |
| 不对齐、需要补齐 | `Thread-Id`、`X-Client-Request-Id` 自动派生（D1）；`Session-Id` 与 `prompt_cache_key` 解耦（D2）；HTTP/WS 的 `client_metadata`（D3）；`x-codex-window-id` / `x-codex-turn-metadata` / `x-openai-subagent` / `x-codex-parent-thread-id`（D4）；子代理共享 root 身份（D5）；WS 连接复用/增量续接（D6）；remote compact 元数据（D7）；Gateway 路径 provider headers 未传（D8） |
| 最高优先 | P0.0 配置与回滚先行；P0.1a/b 分离 turn、step、attempt 并恢复真实子会话身份；P0.2 打通 `RequestConfig` 与 `AdapterConfig` 双链。先验证传播，再改变 wire。 |
| 决策门禁 | §4.2 的 DC-1（`Session-Id` 来源）、DC-2（子代理 key 继承）须分别取得用户确认；DC-3（双链与 D8 边界）、DC-4（originator/安装 ID）、DC-5（compact 模式）、DC-6（WS 生命周期）在对应工作包开始前确认。推荐项不是批准记录。 |
| 仍未闭合 | D8 不是 `RequestMetadata` 自动修复项。`ProviderResource` 当前没有 `Headers`，Gateway 的静态/自定义 provider headers 仍需独立透传任务与全协议测试，完成前不得宣称关闭 D8 |
| 多 provider / model 切换 | 用户选择下一轮生效；主 Agent 动态改道可在同一 turn 的 step 间生效；Gateway 每次实际选择重算策略。三者都不因单纯改道推进窗口，保留 `gw_` 作用域，见 §4.3。 |
| 实测现状 | §6.1 既有测试命令通过（含 gateway fallback scope 与 Codex turn isolation 定向测试），锁定的正是**当前**行为；DC-1/DC-2 确认后、P0.6/P1 落地时按新契约改写/新增（`codex_turn_test.go:41`、`codex_request_test.go:9-26`、`subagent_cache_prefix_test.go`） |

---

## 2. 目标与非目标

### 2.1 目标

1. 让本项目发出的 codex 请求在**会话身份维度**上可被 Codex 上游 / 兼容网关按 Codex 语义识别，并明确区分两层身份：
   - **路由/缓存亲和身份**：`session-id`（按 DC-1，确认前维持现状）、`thread-id`（默认当前线程）、`x-client-request-id`（默认取最终有效 `thread-id`）、`x-codex-window-id`（`<thread_id>:<window_number>`，本项目用 `prompt_cache_epoch` 表达窗口代数）、`prompt_cache_key`（保留现有 epoch/gateway 作用域）；
   - **逻辑会话身份**：HTTP body / WS frame 的 `client_metadata` 与 `x-codex-turn-metadata` 中的 `session_id`、`thread_id`、`turn_id`、`parent_thread_id`、`subagent_kind`、`request_kind`；路由 `session-id` 与 metadata `session_id` 可以因 fork / Internal 等语义不同。
2. 保持本项目已有、且已被测试锁定的正确行为：`X-Codex-Turn-State` 单轮粘性路由、`prompt_cache_key` 的 epoch 隔离、gateway 多 provider 作用域。
3. 所有改动有可回归测试；旧测试如与新契约冲突，**按新契约改写或删除**，不为让旧测试通过保留错误行为。涉及 DC-1/DC-2 的测试改写必须先有用户确认。
4. 用统一的类型化 `SessionContext`（而不是自由 map）表达会话树身份，并在所有真实会话、诊断合成请求和显式排除路径上写明来源/回退规则。
5. 多 provider / model 切换、gateway 重试和子代理路由决策遵守 §4.3：请求期快照不可变；逻辑会话树身份稳定；路由/缓存作用域不丢失；`x-codex-turn-state` 与 WS 连接按 route 隔离；`x-codex-window-id` 不充当 provider/model 版本号。

### 2.2 非目标（本轮明确不做）

- 不引入本地 Codex rollout 文件 / `session_index.jsonl` / SQLite 存储形式；本项目的会话存储仍是 `internal/chat` + runtime 会话库。
- 不照搬 Codex 的 `installation_id`、`Guardian`、`ephemeral fork`、`request_country`、`access_programs` 等本仓不存在的概念（可作为后续可选项）。其中 `x-codex-installation-id` 的缺失是显式偏差，见 §4.2 DC-4。
- 不在本计划内改 `realtime`/图像生成/搜索等扩展协议（若后续需要，按本文件的字段映射扩展）。
- 不改变 `prompt_cache_key` 现有 epoch/gateway 隔离策略（`Session-Id` 是否与其解耦见 §4.2 DC-1；`prompt_cache_key` 本身默认保留现有推导）。
- 不把 `pipe` / `context` / `test` / `providerops` 等诊断或合成请求强行伪装成真实用户会话；本轮只定义其 synthetic identity、legacy fallback 或显式排除边界（见 §3.2.1）。
- 不在 D8 未单列任务前宣称 Gateway 静态 provider headers 已对齐；自动派生身份头与静态自定义 headers 是两件事。
- 不改变现有 `/model`、`/provider` 切换的 UX、生效时机或 tool surface 重建策略；不因单纯 model/provider 切换自动推进 `prompt_cache_epoch`/`window_number`。

---

## 3. 现状证据（对比基线）

### 3.1 Codex（codex-rs）的会话标识

| 维度 | 位置 | 行为 |
|---|---|---|
| 身份层级 | `codex-rs/core/src/session/session.rs:1118-1129`；`codex-rs/protocol/src/protocol.rs:3663-3665` | `session_id` = 根 thread ID；每个 thread 有独立 `thread_id`（UUIDv7）；子代理 thread 共享根 `session_id` |
| HTTP 头 | `codex-rs/codex-api/src/endpoint/responses.rs:104-111`；`codex-rs/codex-api/src/requests/headers.rs:27-36` | `session-id`、`thread-id`、`x-client-request-id`(=thread_id)、`x-openai-subagent`；`x-codex-window-id`、`x-codex-turn-metadata`、`x-codex-parent-thread-id` 由 `compatibility_headers` 加入（`core/src/responses_metadata.rs:496-525`） |
| HTTP 头派生 | `codex-rs/core/src/client.rs:883-914` | `responses_session_id` 与 `prompt_cache_key` 策略分离；root 用 `session_derived_cache_key`，非 root 用 `metadata.session_id` |
| route 与 logical identity | `codex-rs/core/src/client.rs:897-913`；`core/tests/suite/prompt_cache_key.rs:194-256` | ephemeral fork 测试显示 route 的 `session-id` 与 metadata `session_id` 可以不同；`Internal(SessionSource)` 还有专用 route key，不应把 derived/fork/internal/review/compact 全部归为 root |
| body | `codex-rs/core/src/client.rs:1384-1405`；`core/src/responses_metadata.rs:452-493` | `client_metadata` 为字符串映射，含 `x-codex-installation-id`、`originator`、`session_id`、`thread_id`、`x-codex-window-id`；可选 `turn_id`、`parent_turn_id`、`root_turn_id`、`x-openai-subagent`、`x-codex-parent-thread-id`、`x-codex-turn-metadata` |
| turn metadata | `codex-rs/core/src/responses_metadata.rs:50, 496-581, 670-749`；`core/src/turn_metadata.rs:125` | 兼容头用 ASCII JSON，排除工具清单；8096 字节是裁剪预算，不保证所有分支都截到上限（`:685-686,719-720` 可返回完整 JSON）。body 与头不必逐字相同。Codex `turn_id` 为 per-turn UUIDv7 |
| 请求类别 | `core/src/responses_metadata.rs:134-200, 584-613`；`protocol/src/protocol.rs:3569-3577` | `turn`、`prewarm`、`compaction`、`memory`；本地和远端模型压缩都有 compaction 语义。Memory 在 turn JSON 中不按普通 thread 填身份；ThreadSpawn 的 header 与 metadata kind 分别为 `collab_spawn` 与 `thread_spawn` |
| `prompt_cache_key` | `codex-rs/core/src/client.rs:884-904`；`core/tests/suite/prompt_cache_key.rs:41-80, 154-188, 194-256` | API-key 子代理默认继承 root key（:154-160）；支持 Custom/Omit；压缩不改 key，窗口由 `x-codex-window-id` 表达；fork/internal/review 等 route 仍按各自 `SessionSource` 处理 |
| WS 握手 | `codex-rs/core/src/client.rs:1889-1924` | 握手带 `session-id/thread-id/x-client-request-id/x-codex-window-id/x-codex-turn-metadata`（有 turn 时）、`OpenAI-Beta: responses_websockets=2026-02-06` |
| WS 帧 | `codex-rs/core/src/client.rs:531-604, 2030-2090, 2756-2764`；`codex-api/src/common.rs:477-514` | `response.create` 带当次 `client_metadata`（窗口键 `x-codex-window-id`，按需追加 turn-state）；续接比较排除逐帧 metadata，以上次 input 加服务端新增 items 为前缀，满足条件才发 `previous_response_id` 和增量 |
| WS 连接 | `codex-rs/core/src/client.rs:395-482, 2197-2308` | 按 thread 的 `ModelClient` 缓存连接、跨 turn 复用、prewarm；auth/owner/header/runtime 变化时重置 |
| turn 粘性 | `codex-rs/core/src/client.rs:395-425, 3314-3338`；`codex-api/src/sse/responses.rs:75-81, 340-349`；`codex-api/src/endpoint/responses_websocket.rs:962-969` | 服务端下发 `x-codex-turn-state`，同 turn 内回传，不跨 turn、不进历史 |
| remote compact v2 | `codex-rs/core/src/compact_remote_v2.rs:305-403, 436-580`；`core/tests/suite/compact.rs:5538-5584` | 使用 `/responses` 语义、`request_kind=compaction`，并解析 compaction input/output；请求元数据包含 `trigger/reason/implementation/phase/strategy` 等 compaction 对象字段 |
| 本地持久化 | `codex-rs/rollout/src/rollout_file_name.rs:10-20, 62-74`；`codex-rs/rollout/src/session_index.rs:26-31`；`codex-rs/rollout/src/state_db.rs:417+` | `rollout-<ts>-<thread-id>.jsonl`（revert 带 `_rollout-id`）；首条 `SessionMeta{session_id, id}`；`session_index.jsonl`；SQLite 索引 |

### 3.2 本项目（ai-agent-runtime）现状

先按业务来源判定能否生成身份，再按发送路径验证是否传到线上。ProviderWrapper 和 GatewayClient 既服务于真实会话，也服务于内部请求；仅凭发送层或 `Metadata["session_id"]` 不能判定来源。

#### 3.2.1 发送路径、诊断和排除边界

| 类别 | 路径 / 入口 | 头部与身份来源 | 当前缺口 / 本轮边界 |
|---|---|---|---|
| 真实会话 | aicli chat（`cmd/aicli/commands/chat_provider_turn.go:80-110`） | `effectiveChatProviderHeaders(session)`（`provider_context.go:28-62`，支持 `{session_id}` 等模板）+ `adapter.BuildHeaders`；`prompt_cache_key` 由 `sharedChatPromptCacheKeyForEpoch(sessionID, epoch)` 生成（`chat_provider_turn.go:437-441`） | `RuntimeSession.Metadata.Context` 中的 `agent_root_session_id` / turn 信息尚未注入请求；当前只能用 `session.RuntimeSession.ID` 作为当前会话 ID。 |
| 共用发送层 | ProviderWrapper 直连（`internal/llm/provider.go:672-686, 938-953`） | `p.config.Headers` + `BuildHeaders`；agent loop 写 `req.Metadata`（`internal/agent/loop.go:2900-2906, 2971-2974, 3583`） | 只有 `session_id`/`prompt_cache_key`，未统一携带 root/thread/turn/parent；`AdapterConfig` 无请求期会话上下文。 |
| 共用发送层 | ProviderWrapper 流式 aggregate（`internal/llm/provider.go:1166-1177, 1531-1539`） | `ProviderWrapper.Call` 在 `req.Stream == true` 时进入 `callStreamingAggregate`，独立构造 `AdapterConfig` | 与上一行同样缺 `RequestMetadata`；**P0.2 必须覆盖此分支**，否则 `Session-Id` 解耦后该路径会静默丢失身份头。 |
| 共用发送层 | GatewayClient（`internal/llm/gateway_client.go:547-602, 811-862, 1103-1166`） | `AdapterConfig` 未传 `Headers`，仅由 `BuildHeaders` 派生；`scopeGatewayPromptCacheKey` 把 key 改写为 `gw_<sha256(original+provider+baseURL+apiPath+protocol+model+tools)[:60]>`（`gateway_client.go:1445-1486`） | 缺 `RequestMetadata`/会话上下文；`ProviderResource` 没有 `Headers`，静态自定义头与 D8 仍未解决。 |
| 诊断 / 合成 | pipe（`cmd/aicli/commands/pipe.go:244-279`） | `PipeSession` 无会话树身份，直接 `BuildHeaders` | legacy：保留现有头与 wire key 行为，不补真实 root/thread/turn。 |
| 诊断 / 合成 | context / test（`cmd/aicli/commands/context.go:300-315, 334-339`、`test.go:96-114`） | 承载模型探测/连通性测试，无真实会话 | legacy：不合成真实身份，不从正在运行的 chat 借用状态。 |
| 诊断 / 合成 | providerops（`internal/providerops/probe.go:283-287`、`models.go:242-246`） | 模型探测已有合成 session 概念（`providerProbeSessionID`） | 保持每个探测独立；若接入 `SessionContext`，使用临时合成身份且不污染真实 root。 |
| 显式排除 | realtime / 图像生成 / 搜索等扩展协议 | 非 `/responses` 会话身份范围 | 本轮不改；后续按 §4.1 映射扩展。 |

#### 3.2.2 业务入口与建议处理（F6）

| 业务来源（相对 `backend/`） | 身份所有者 | 本轮处理 |
|---|---|---|
| CLI shared chat `cmd/aicli/commands/chat_core.go:306-342`、ReAct `internal/agent/loop.go:610-703,2902-2924` | chat 工具循环或 actor/run | 普通 turn；真实子会话按 §4.5 解析。无有效会话的独立调用保留旧行为。 |
| Runtime API 直连流式聊天 `internal/api/runtimeapi/handler.go:3106,9597-9609,9663-9675` | `chat.Session` + 已分配的 turn | 真实会话；补齐非 ReAct 路径，不能只在 `loop.think` 赋值。 |
| Orchestrator 最终回答 `internal/agent/orchestrator.go:703-725`、Skill 工具循环 `internal/skill/executor.go:459-474` | 调用它们的业务 turn | 仅在宿主显式传入可信会话快照时继承；Skill 各 step 不另建 turn。独立调用走 legacy。 |
| Planner `internal/agent/planner.go:100-113`、Team `internal/runtimehost/lead_plan.go:104`、`team_composer.go:114`、审批解释 `internal/api/runtimeapi/session_approval_explain.go:136` | 内部操作 | 本轮保留各自旧请求，不新增用户 turn 或借用其粘性状态，不凭调用栈推断为 review 子代理。 |
| Memory `internal/memoryruntime/{extractor.go:70-88,rollup.go:73-87,summarizer.go:62,dream_analyzer.go:50}` | 后台操作 | 本轮 legacy；已有 `session_id` 只按原用途使用，不新增 thread/turn。以后接入 `memory` 须另验独立投影，不等同于 memory consolidation 子代理。 |
| `internal/compactruntime/{remote.go:37-47,local.go:352-395}` | 压缩调用方 | 模型请求按 §4.6；deterministic 不产生模型请求。 |
| 未分类调用方、无可信上下文的旧 API | 无 | 保留旧 adapter 行为，不反推 root、不新造关联；新增真实入口须先加入矩阵与捕获测试。 |

#### 3.2.3 现状与落点

`CodexAdapter` 现状（`backend/internal/llm/adapter/codex.go`）：

- `BuildRequest`（:150-235）：`model/input/stream/store/prompt_cache_key/...`；不生成 `client_metadata`；`applyCodexResponseMetadata`（:425-454）仅在调用方显式传 `response_metadata` 时发顶层 `metadata`（`session_id` 等为保留键，会被过滤）。
- `resolvePromptCacheKey`（:455-465）：`metadata.prompt_cache_key` → `session_id` → `conversation_id`。
- `BuildHeaders`（:912-926）：`Session-Id` = body `prompt_cache_key`（`validCodexHeaderID` 校验）；`X-Client-Request-Id` 仅在 `cfg.Headers` 存在 `Thread-Id` 时生成；然后合并 `cfg.Headers`（显式配置优先）。
- 全仓（非测试）没有自动生成 `Thread-Id`、`x-codex-window-id`、`x-codex-turn-metadata`、`x-openai-subagent`、`x-codex-parent-thread-id`，也没有共享 `client_metadata` 构造器（仅 `codex_websocket.go:127-145` 对已有 payload 透传并追加 `x-codex-turn-state`）。
- 已对齐项：`CodexTurnState` 单工具循环、transport 层注入/捕获 `X-Codex-Turn-State`（`internal/llm/codex_turn.go:15-157`）；WS 握手 `OpenAI-Beta: responses_websockets=2026-02-06`（`codex_websocket.go:100`）；WS 帧 `client_metadata["x-codex-turn-state"]`（`codex_websocket.go:136-143`）；turn-state 也支持 `response.metadata`/`codex.response.metadata` 事件头（`codex_turn.go:129-157`）。
- WS 现状：仅在模型能力 `prefer_websockets` 时启用（`codex_websocket.go:23-33`）；每个流式调用新 dial 一条连接、发送一次 `response.create` 后关闭（`codex_websocket.go:43-63, 76-158, 221-288`）；无连接缓存、无 prewarm、无自动 `previous_response_id` 增量；打开连接或首帧发送失败时记录 transport 事件并尝试 HTTP，不等于所有流错误都重放。aicli chat 路径（`chat_provider_turn.go:80-110`）只走 HTTP。
- remote compact：`POST <responses path>/compact`，body 仅 `model/input/tools/parallel_tool_calls/instructions/prompt_cache_key/reasoning/text`（`internal/llm/remote_compact.go:66-120`）；`RemoteCompactRequest`（`:38-48`）没有 root/thread/parent/turn 身份，`buildCodexRemoteCompactRequest`（`:64-99`）只回拼部分 body 字段，新增 `client_metadata` 会被丢弃；直连还传 `p.config.Headers`，Gateway 传 nil，均未传独立逻辑身份（`provider.go:388-413`、`remote_compact.go:323-335`、`gateway_client.go:254-285`）。
- 子代理：child session ID = `subagent_<task>_<uuid>` / 持久批次 `subagent_<task>_<batchID>`（`internal/agent/scheduler.go:2003-2019`），scheduler 直跑和宿主 SessionActor 分别构造 `loopRunOptions`、`SessionRunOptions`（`scheduler.go:1299-1352`），`llm.request.*` 载荷带 `parent_session_id`（`loop.go:3187-3195`）；`parent_prompt_cache_key` 已同时写入 `req.Metadata` 和事件载荷（`loop.go:3207-3211`），**当前不作为上游缓存键**；子请求 `prompt_cache_key` 与父不同（测试 `internal/agent/subagent_cache_prefix_test.go:100-190` 锁定）。
- root 传播现状：`batchSettlement`/`BatchStartOptions` 可携带 `RootScopeID`（`subagent_batch_coordinator.go:1792-1810`），但 `runTasksWithProgress` 构造 `SubagentRunOptions` 时未传（`:1466-1476`）；`startBackgroundSubagentBatch` 把控制面 `RootScopeID` 设为当前 `sessionID`（`loop.go:9096-9105`），嵌套时不能据此确定请求的逻辑 root；`orchestrator.go:271-275` 与 `iterate_goal.go:360-364` 直接 `RunChildren` 也未传 root。`agentcontrol.RootSessionID`（`registry.go:176-184`）只查 context/fallback/self，**不会回溯父链**。
- chat 当前可由 `session.RuntimeSession.Metadata.Context` 读取上下文；`chat_provider_turn.go:432-441` 目前只使用 `RuntimeSession.ID`，文档不得写成 `session.Metadata.Context`（`ChatSession` 没有该字段）。
- 本地会话 ID：`session_<YYYYMMDDHHMMSS>_<rand8>`（`internal/chat/session.go:1308-1311`）；子会话 ID 见上。

项目特性补充（决定 §4.3 约束）：

- **会话内 model/provider 切换**：`applyRuntimeModelSwitch`（`chat_model_switch.go:205-261`）和 `applyRuntimeProviderSwitch`（`chat_model_switch.go:273-313`）会变更当前配置、重置稳定工具面并刷新 actor；有在途 turn 时 `refreshLocalRuntimeAfterSelection` 延迟到下一轮生效（`chat_actor_host.go:1233-1271`）。因此切换前的请求必须继续使用旧配置和旧请求快照。
- **切换后的前缀稳定性**：`chat_provider_turn.go:308-318` 在记录 assistant 消息时持久化 provider/model 相关的 reasoning replay 决策，明确用于避免 provider switch 后历史序列化变化破坏 prompt-cache 前缀。新身份实现不能破坏这条既有前缀稳定路径。
- **gateway 多 provider 重试**：`GatewayClient.Call` 每次 attempt 重新 `SelectResource`（`gateway_client.go:363-389`），`scopeGatewayPromptCacheKey` 把 provider/baseURL/API path/protocol/model/tools 绑定到 `gw_` key（`:1439-1486`）；既有 `gateway_client_test.go:141-254` 锁定 fallback 后 tool generation 变化会换 key。`CodexTurnState` route key 也已包含 provider/model/endpoint/auth（`codex_turn.go:32-50`）。
- **子代理路由差异**：fork 子代理继承父 provider/model 与共享前缀（`subagent_context.go:17-20`）；fresh 子代理由 route decision 选择 provider/model（`child_factory.go:68-71`）。两者不能共用同一条 root key 继承规则。
- **model/provider 切换只改变路由配置，不是压缩代际**：`prompt_cache_epoch` 的持久化来源见 `chat_core.go:618-656` 与 `internal/chat/actor.go:4073-4080`；切换若没有历史前缀改写或压缩，不应仅因 provider/model 变化自动推进 window。

### 3.3 差异清单（D1–D8）与影响

| 编号 | 差异 | 证据（本项目） | 影响 |
|---|---|---|---|
| D1 | 无自动 `Thread-Id`、`X-Client-Request-Id` 仅在显式 `Thread-Id` 配置存在时生成 | `adapter/codex.go:912-926`；`gateway_client.go:583-590` 未传 Headers；`ProviderWrapper` aggregate 分支 `provider.go:1531-1539` 另有独立 `AdapterConfig` | 上游/网关按 Codex 语义按 thread 归档、路由或追踪时无法识别对话；仅修主路径会漏掉流式 aggregate |
| D2 | `Session-Id` 与 `prompt_cache_key` 强绑定，且值随 epoch / gateway scope 漂移 | `codex.go:917-921`；`chat_provider_turn.go:437-441`、`agent/loop.go:2900-2906`；`gateway_client.go:1445-1486`；测试 `codex_turn_test.go:41` | 压缩后（epoch+1）或 model/tools 变化（`gw_` 重算）"会话身份"改变；是否改为稳定 root 需 DC-1 确认，不能用本计划默认切换 |
| D3 | 无 shared `client_metadata` 构造器，HTTP body 与 WS frame 无完整身份 | `codex.go:150-235`；`request_body_marshal.go:44-50`（仅排序白名单）；`codex_websocket.go:127-145` 只追加 turn-state | 上游无法从 HTTP body / WS 帧关联 session/thread/turn；后续补字段容易在 HTTP/WS/compact 之间漂移 |
| D4 | 无 `x-codex-window-id`、`x-codex-turn-metadata`、`x-openai-subagent`、`x-codex-parent-thread-id`；`originator`/installation-id 未纳入统一矩阵 | 全仓非测试无这些字符串（除 `codex_websocket.go` 的 turn-state） | Codex backend 的策略/计费/审计/turn 归属缺输入；`x-openai-subagent` 需按 runtime 子代理类型映射，不能只看“存在父会话” |
| D5 | 子代理用独立 child session + 独立 `prompt_cache_key`；root 传播链尚未闭合 | `scheduler.go:2003-2019`；`subagent_cache_prefix_test.go:100-190`；root 传播见 §3.2 | 与 Codex API-key 子代理默认继承 root key（`prompt_cache_key.rs:154-160`）存在受控偏差；runtime fresh child 前缀不同，默认是否继承必须由 DC-2 决定 |
| D6 | WS 无连接复用/prewarm/增量续接；帧无完整身份 metadata | `codex_websocket.go:43-63, 76-158`；`codex_turn_test.go:142-188` | 连接成本、无 `previous_response_id` 增量、服务端连接配额/上限行为不对齐；帧级身份缺失；连接键需包含 URL/auth/header/runtime 等，见 §5 P2 |
| D7 | remote compact 使用本项目 `/responses/compact` 兼容形态，且无身份/compaction 元数据 | `remote_compact.go:38-48, 64-120, 323-335`；`gateway_client.go:254-285` | Codex remote v2 实际是 `/responses` 语义、`request_kind=compaction` 并解析 compaction input/output（`compact_remote_v2.rs:305-403, 436-580`）；不能把 `/compact` 描述为直接 Codex parity |
| D8 | Gateway 路径不传 provider 自定义 headers（含 `Thread-Id` 配置、`ChatGPT-Account-Id` 等） | `ProviderResource` 无 `Headers`（`balancer.go:33-45`）；`gateway_client.go:583-589, 845-851, 1157-1163`（`AdapterConfig` 无 `Headers`）；remote compact gateway 也传 nil headers；对照 `provider.go:672-680, 938-946` | `RequestMetadata` 只能补自动派生身份头，**不能替代静态 headers 透传**；D8 必须单列修复任务或明确移出本轮并标为未闭合 |

---

## 4. 目标模型与关键决策

### 4.1 字段映射（目标态）

本节先定“目标态来源”，其中 DC-1/DC-2 未确认的部分不得直接实施。**路由/缓存亲和身份**与**逻辑会话身份**必须分开：前者决定 `Session-Id` / `prompt_cache_key` / `window-id`，后者进入 `client_metadata` 与 `x-codex-turn-metadata`。Codex 的 ephemeral fork 测试（`codex-rs/core/tests/suite/prompt_cache_key.rs:194-256`）已显示两者可以不同；`Internal(SessionSource)` 还有专用 route key（`codex-rs/core/src/client.rs:897-903`）。

| Codex 字段 / 概念 | 本项目来源与目标态 | 说明 / 待确认边界 |
|---|---|---|
| route header `session-id` | **DC-1 A（待确认）**：稳定 `root_session_id`（根会话=自身）；**A'（回退）**：维持 wire `prompt_cache_key`；统一由 `codex.session_id_source` 选择 | 不能把 route `Session-Id` 与 metadata `session_id` 无条件等同；fork/Internal/review/compact 需各自定义 route key，且不得在 DC-1 确认前切换 |
| `prompt_cache_key` | 保持现有推导：`sessionID` / `sessionID#prompt-cache-epoch-N`；gateway 下 `gw_...`；子代理独立或继承由 **DC-2** 决定 | 默认不属于本轮改动；若 DC-2 选继承，必须限定场景并处理 gateway scope，不能影响非 codex 协议 |
| `thread-id` | 默认当前逻辑 thread（顶层为自身、子代理为 child session ID） | 可显式覆盖路由头，不用 route key 反推；见 §4.4 |
| `x-client-request-id` | 默认取最终有效的 `thread-id` | 合法显式值可单独覆盖 |
| 逻辑 `session_id`（`client_metadata` / turn metadata） | `metadata_session_id`：顶层或独立会话取自身；真实 spawn/fork 取已确认的树根；模型压缩沿用所属 thread 的逻辑会话 | 不改内部 `LLMRequest.Metadata["session_id"]` 的当前会话语义；Internal/不明来源按 §3.2.2、§4.5，不套用 root |
| `thread_id`（metadata） | 当前 `SessionContext.thread_id` | 无覆盖时与路由头一致，显式路由覆盖不改此值或窗口前缀 |
| `turn_id` | 优先 `TurnIDFromContext(ctx)` / 当前 run 的 `loop.turnID`；真实工具循环缺失时仅在入口分配一次；无所属 turn 时省略 | 沿用本地 durable ID（含 `turn_child_<task>`），不伪装成 Codex UUIDv7，不取 trace、logicalTurnID 或单次请求 ID；重试和恢复见 §4.5 |
| `parent_turn_id` / `root_turn_id` | 本次委派的直接父 turn / 发起本链的根 turn，确认有值时写入 `client_metadata` 和 turn JSON | 不用 session ID 代替；独立后续 turn 不借用旧委派，未知省略 |
| `x-codex-window-id` / `window_id` | `<thread_id>:<window_number>`，初始 0，取本次请求的有效 epoch | 使用逻辑 thread；持久化值是恢复基线，不覆盖 run 内已生效的代际（§4.6） |
| `window_number` | `prompt_cache_epoch` 的非负整数 | 与 `x-codex-window-id` 和 turn metadata 保持一致；不受 route `Session-Id` 的 `gw_` 值影响（DC-1 A） |
| `context_window_id` | 不生成（留空） | 可选，后续按需；若生成需与 window 语义一致 |
| `x-openai-subagent` / `subagent_kind` | 由实际代理来源分别映射，见 §4.5；ThreadSpawn 为 `collab_spawn` / `thread_spawn` | 不能复用同一个字符串，也不能由是否有 parent 或请求种类推断 |
| `x-codex-parent-thread-id` | 直接父 thread / `parent_session_id`（不是 root） | 顶层无父则省略；嵌套子代理指向直接父 thread |
| `client_metadata`（HTTP body / WS frame / 模型压缩 body） | 字符串映射：`session_id`、`thread_id`、`x-codex-window-id`；可选 `turn_id`、父/根 turn、`x-codex-parent-thread-id`、`x-openai-subagent`、`x-codex-turn-metadata`；originator/安装 ID 按 DC-4 | WS 握手只带兼容头，无此对象。WS 帧可额外追加 transport 的 turn-state。各载体共享字段语义，非逐字相等。 |
| `x-codex-turn-metadata` | ASCII JSON 字符串：`session_id`、`thread_id`、可选 `turn_id`、`window_id`、数字 `window_number`、可选 `parent_thread_id`、`parent_turn_id`、`root_turn_id`、`subagent_kind`、`request_kind`；压缩再加 `compaction` 对象 | 在兼容头与 `client_metadata` 分别投影；本项目对兼容头执行 8096 字节硬限制，超限处理见 §4.4 |
| `originator` | `buildinfo.Originator()`（当前 `aicli`）头 + 可选 `client_metadata["originator"]` | DC-4 明确是否两者都发；Codex 默认两者均有，若只发 header 应标注偏差 |
| `x-codex-installation-id` | 默认不提供（无稳定 installation ID 概念） | DC-4 决策；若未来引入，需稳定生成/持久化并同步 HTTP/WS/compact；当前缺失属于显式偏差 |
| `request_kind` | `turn`（普通）/ `compaction`（native、local summary）/ `prewarm`（仅 P2）；`memory` 本轮不自动生成 | 只在 turn JSON 内表达，不新造同名顶层字段或独立 HTTP 头 |

### 4.2 关键决策点（实施前需确认）

> 以下决策会影响对外 wire 契约与既有测试；标 ★ 的为强建议。**DC-1 与 DC-2 尚未确认：未确认前不得实施对应 P0.3/P0.6、测试改写、继承开关或任何默认切换。**

- **DC-1 ★ `Session-Id` 与 `prompt_cache_key` 解耦（待确认）**
  - **方案 A（推荐，Codex 对齐目标；仅对通过能力验证的 selected provider）**：`Session-Id` = 顶层会话/根 session 的稳定标识（不随 epoch、gateway 哈希变化）；`prompt_cache_key` 继续承载缓存世代与 gateway 作用域；`x-codex-window-id` 表达窗口。
    - 影响：改 `adapter/codex.go:917-921`；改 `codex_turn_test.go:41` 的 `Session-Id == prompt_cache_key` / gateway `gw_` 断言；gateway/ProviderWrapper 需透传 `SessionContext`（包括 aggregate 分支 `provider.go:1531-1539`）。
    - 风险（必须验证）：Codex `client.rs:906-913` 注释说明 ChatGPT 从 `session-id` 头推导 cache affinity；改用稳定 root 后，本项目通过 `#prompt-cache-epoch-N` 在 ChatGPT backend 上隔离压缩前缀的目标可能失效（仅对其他按 `prompt_cache_key` 取缓存的上游有效）。需以真实/录制 ChatGPT codex backend 与 gateway 路由验证，不能只看 mock。
    - 多 provider/model 冲突（必须按 §4.3 验证）：Gateway 的 `gw_` key 故意包含 provider/baseURL/API path/protocol/model/tools（`gateway_client.go:1439-1486`），且 gateway 每次 attempt 都可能重新选 provider（`:363-389`）。若 upstream 以 `session-id` 头做亲和，A 的稳定 root 会失去这层 provider/model 隔离；因此 A 不能无条件作为全局默认。
    - 兼容边界：`codex.session_id_source = root | wire_cache_key` 必须按**最终 selected provider** 的 provider config / compatibility profile 解析，而不是在会话创建时缓存一个全局值；每次 gateway attempt 重算。native Codex 与第三方 gateway 的验证结果可不同，未知/未验证时按已确认的保守回退处理。
  - **方案 A'（兼容回退，不是完全对齐）**：`Session-Id` 仍取 wire `prompt_cache_key`（现状），另行提供稳定 `thread-id`（root/thread）作为外部会话关联主键；只补 `Thread-Id`、`client_metadata` 等，不动 `Session-Id`。gateway 多 provider 场景若无法证明 upstream 接受稳定 root 的亲和语义，优先使用此回退。
  - **方案 B**：维持现状，只在文档/工具中说明 `Session-Id` 是“缓存亲和键”而非稳定会话 ID（成本最低，但外部按 Codex 语义解析仍不兼容）。
- **DC-2 ★ 子代理 `prompt_cache_key` 是否继承 root（待确认）**
  - 现有测试 `subagent_cache_prefix_test.go:100-190` 要求每个 child 独立 key、不得复用父 key（本项目缓存隔离决策）。
  - Codex API-key 子代理测试 `prompt_cache_key.rs:154-160` 显示 root/child 默认相同；但 runtime fresh child 的 prompt 前缀不同（`scheduler.go:2003-2019`），且 fresh 子代理由 route decision 选择 provider/model（`child_factory.go:68-71`）；照搬继承可能污染缓存命名空间。
  - fork 子代理继承父 provider/model 并共享前缀（`subagent_context.go:17-20`），才具备 root key 继承的前提；fresh、跨 provider/model、前缀不一致、Internal/review 等场景不得继承。
  - 推荐保留 child 独立；若用户只确认独立策略，不引入继承开关。仅当用户明确批准可选继承时，才按 §4.5 的候选算法实施 `codex.inherit_root_cache_key`（建议默认 false）。`Session-Id` 是否共享仍按 DC-1。
- **DC-3 ★ 请求头/体双链与 Gateway 静态 headers（D8）**
  - 推荐按 §4.3–§4.4 让 `RequestConfig` 和 `AdapterConfig` 消费同一份 typed 快照；自由 `Metadata` 只作旧入口适配，不作身份权威来源。D8 单列，未批准前不纳入 P0/P1 交付。
  - **D8 不能用 `RequestMetadata` 代替**：静态 provider headers（`ChatGPT-Account-Id`、用户配置的 `Thread-Id` 等）需单独给 `ProviderResource` 增加 `Headers` 并让 GatewayClient 的四个 AdapterConfig 位置透传，并做全协议测试；若本轮不做，必须把 D8 明确移出并列为未闭合项，不能宣称已补齐。
- **DC-4 `originator` / `x-codex-installation-id`**
  - `originator` 可用 `buildinfo.Originator()` 直接补（低风险），但需决定只发 header 还是同时写入 `client_metadata`；Codex 默认两者均有，若只发 header 应标注偏差。
  - `x-codex-installation-id` 需决定是否引入稳定安装 ID（读取/生成并持久化）；默认不引入时，必须把它列为显式偏差并验证严格上游接受缺失该字段。建议 P1 可选，不阻塞主干。
- **DC-5 remote compact（D7）**
  - **方案 A（推荐，先兼容）**：继续本项目 `/v1/responses/compact`，补 `client_metadata` + `thread-id` + `x-codex-turn-metadata`（`request_kind=compaction`）；这是兼容模式，不应写成与 Codex 请求形态完全一致。
  - **方案 B（Codex native 对齐）**：改走 `/responses` 语义，携带 `request_kind=compaction`、compaction trigger/input，并正确解析 compaction output；影响 compact 路由、响应解析与测试，不是简单“改 URL + 加 header”。
  - 两方案均需支持 `compaction` 对象字段（trigger/reason/implementation/phase/strategy）或明确列出裁剪偏差；先验证上游实际拒绝原因再决定是否升级 B。gateway compact 也必须按最终 selected provider/model 计算 `gw_` 和 `Session-Id` 来源，不能复用普通 turn 的旧 provider 作用域。
- **DC-6 WS 生命周期（D6）是否本轮 P0/P1 做**
  - 推荐放到 P2：先补身份/元数据收益最大、风险可控；连接复用/增量涉及连接生命周期与重试语义，单独立项并配 WS 假服务器测试。P2 前需确认连接键至少覆盖 API provider/base URL/API path、model、auth revision/owner、runtime ID、response headers、parent routing affinity，并定义同会话并发请求的串行化/池化策略；model/provider 切换、gateway fallback 与 auth/header 变更必须触发连接隔离/重建。

### 4.3 多 provider / model 切换与 gateway 重试不变量（项目特性）

#### 4.3.1 三层快照（F3）

| 生命周期 | 在哪里冻结 | 包含内容及变化边界 |
|---|---|---|
| Turn | 宿主分配 turn 或恢复同一任务时 | `SessionContext` 的来源、当前 session/thread、root、metadata session、直接父、代理来源、当前/父/根 turn。用户选择基线在本轮固定，不锁死实际路由。 |
| Request / Step | 每次 `think`、`Provider.Complete` 或模型压缩派发前 | 继承 turn，取当前有效 provider/model、请求种类、有效 epoch、原始缓存键、前缀和冻结工具面；同 turn 内下一次请求允许变化。 |
| Attempt | 解析最终 selected provider、映射模型和能力时 | 从本次请求重建 endpoint、协议、配置策略、模板上下文和最终工具面；路由头与 `gw_` 只属于该次发送。不能从上次序列化结果反推。 |

`main_agent_route.go:111-118,258-318,388-449,688-700` 在 turn 入口选 floor，允许难度上报和成本护栏改写后续 step 的配置。`loop.go:2902-2906,7729-7730,7904-7905` 在 think 和 compact 取实际路由。`GatewayClient.Call` 在 `gateway_client.go:363-389` 循环选路；`GatewayClient.Stream`（`:1070-1099`）单次选择，重开流由 `llm/runtime.go:749-765` 驱动；compact 见 §4.6。测试须从实际拥有重试循环的入口发起。

#### 4.3.2 切换矩阵

1. **不可变的是已发起的请求**：用户 `/model`、`/provider` 修改下一轮基线（`chat_actor_host.go:1233-1271`）。共享 chat 不能只冻结身份而继续从可变 session 分别读取 adapter、URL、model、headers；发送、解析与重试使用同一选路快照。主 Agent 按既有 step 规则改道，不受用户切换延迟规则限制。
2. **逻辑身份与路由作用域分离**：root/thread/logical metadata `session_id`/`turn_id` 在同一逻辑 turn 及其重试中保持稳定；provider、model、baseURL、API path、protocol、tools 只影响 route/cache 层。`Session-Id` 的来源按 DC-1 最终 selected provider 策略决定，不能把 root 稳定化当作无条件全局默认。
3. **现有 gateway cache scope 不回退**：`prompt_cache_key` 继续按 `gw_` 规则包含 provider/baseURL/API path/protocol/model/tools（`gateway_client.go:1439-1486`）。不得为了稳定 `Session-Id` 而把 gateway `prompt_cache_key` 改成裸 root。
4. **窗口不等于 provider/model 版本**：以请求有效 `prompt_cache_epoch` 为准；单纯切换、重试不推进，真实前缀改写与持久化时序见 §4.6。
5. **route state / WS 连接按 selected route 隔离**：`x-codex-turn-state` 保持现有 `provider/model/endpoint/auth` route key（`codex_turn.go:32-50`）；P2 WS 连接键还需覆盖 BaseURL/API path、auth owner/revision、runtime、response headers、routing affinity 等（见 P2.1）。

| 场景 | root / thread / logical identity | `prompt_cache_key` | `Session-Id`（DC-1 定稿后） | `window_id` | route-state / WS |
|---|---|---|---|---|---|
| 同 provider 切换 Codex model | root/thread/logical session 稳定；下一 turn 生成新 `turn_id` | ProviderWrapper 直连保持现有 `sessionID[#epoch]`；gateway 按新 model/tools 重算 `gw_` | A：稳定 root；A'：维持当前 wire key | 无压缩/前缀重写时不变 | provider/model 改变，旧 route token 不复用；WS 连接键失配时重建 |
| 切换 Codex provider | root/thread/logical session 稳定；切换延迟到下一 turn | gateway 按 provider/baseURL/API path/protocol/model/tools 重算 `gw_`；直连按选中 provider 现有规则 | 按最终 selected provider 的 `codex.session_id_source` 解析；未验证 gateway 可用 A' | 无压缩/前缀重写时不变 | 新 provider route 独立；D8 静态 headers 仍单独列为未闭合/任务 |
| Gateway 重试 A→B（同一 turn） | 同一逻辑 turn 的 root/thread/turn_id 稳定；不篡改 root | 每次 attempt 按新 selected provider/model/tools 重算 `gw_` | A：root 稳定；A'：header 跟随本次 wire key | 同一 epoch，不因重试递增 | A 的 turn-state/WS 连接不发送给 B；B 的 route state 不回写 A |
| 同 turn 动态升级/降级、成本护栏回退、健康门禁选 floor | root/thread/turn 不变 | 用实际生效路由；Gateway 重算 `gw_` | 按最终 provider 重解 | 无改写则不变 | A→B→A 的 token 规则见下，改道后不沿用 B 连接 |
| Codex → 非 Codex → Codex | 同 turn 保持身份；新 turn 分配新 ID | 非 Codex 维持原协议，返回后重新计算 | 非 Codex 不注入 Codex 头/metadata | 仅 epoch 决定 | 中间请求不带 Codex token；返回按同 turn 同 route 规则，跨 turn 清空 |
| fresh child 使用不同 provider/model | logical root/thread 可由 lineage 定义；`x-codex-parent-thread-id` 指向直接父 thread | **默认独立 key**；即使开启 `inherit_root_cache_key`，跨 provider/model 也强制回退独立 | 按 DC-1/selected provider；不能因继承开关改变逻辑 root | 使用子 thread 自己的 epoch | 子 route/WS 与父隔离；`x-openai-subagent` 按 `subagent_kind` |
| fork child（同 provider/model、共享前缀） | root 共享；thread=child；parent=直接父 | DC-2 严格模式在同 provider/model/同前缀时可选择继承 root key；默认仍独立 | 按 DC-1 | 使用子 thread 自己的 epoch，不复制父 window number | route/WS 仍按子 thread 和 selected route 隔离 |
| 用户在途切换 model/provider | 在途请求保持旧快照；下一轮新基线生效 | 当前 attempt 不被用户修改；下一轮重算 | 当前请求不被切换打断 | 当前 window 不被切换改写 | 下一轮新 route 独立 |
| model/provider 切换后 compact | 归属当前 thread；有所属 turn 才带 turn | 按 compact 自己的 selected provider/model/实际工具面重算 `gw_` | 按 DC-1/selected provider 解析 | 请求用 N，替换成功后后续请求用 N+1 | 不借普通模型步骤的粘性状态 |

**相关判定规则：**

- 同一工具循环 A→B→A：保留现有 `CodexTurnState` 的 `LoadOrStore` 语义（`codex_turn.go:42-80`）。仅当仍属同一状态实例，且 provider/model/完整 endpoint/auth 均相同时，返回 A 才可取 A 首个有效 token；A 未捕获则不发，B 永不覆盖 A。新 turn、重启、子循环不从 durable ID 恢复 token；连接能否复用另按 P2 判定。
- 每次 attempt 用最终 `SelectedResource` 的配置解析策略；直连按当次 provider 和映射后模型解析。adapter 不读全局配置，配置变更不回写已建快照。
- `codex.inherit_root_cache_key` 的前置条件至少是：native Codex、同一 provider、同一 model、兼容的 prompt/tool 前缀、非 Internal；不满足时自动回退独立 key。见 `subagent_context.go:17-20` 与 `child_factory.go:68-71`。
- `x-codex-window-id` / `x-codex-turn-metadata` 不携带 provider/model 版本；切换本身不改窗口，新 turn 仍要更新 turn 字段。`prompt_cache_key` 负责 gateway 缓存作用域。
- 如果 upstream 以 `session-id` 头做 cache affinity，且 gateway 多 provider 场景无法验证 DC-1 A 的稳定性，则该 provider 必须选择 A' 或显式保守配置；不得用“全局 A 已对齐 Codex”作为默认假设。

### 4.4 同一次发送的构造顺序与覆盖规则（F1、F8、F9）

`adapter/adapter.go:12-37,87-91` 的 `BuildRequest(RequestConfig)` 先于 `BuildHeaders(AdapterConfig)`。例如 `gateway_client.go:547-590` 在构造头之前已经序列化 body，不能等到 `BuildHeaders` 才解析身份或开关。

1. **带入来源**：宿主建立 typed 逻辑上下文，经 `LLMRequest` → 直连 `toChatRequest` / `ChatRequest` → `convertRequest`，或 Gateway `buildAdapterRequest` → 共用 `providerAdapterRequestInput`。shared chat 经 `ProviderTurnRequest` → `adapterRequestConfig`；压缩经 §4.6。不得向自由 map 整体写入可序列化的内部上下文。
2. **冻结 attempt**：实际路由确定后，解析该 provider 的策略和模板，复制可变字段，生成一次身份投影。`RequestConfig` 与 `AdapterConfig` 显式持有同一只读值或其等价副本；`ValidateRequest`、重建请求、aggregate 和重开流不得漏传。配置对象和共享 adapter 上不保存当前会话。
3. **先构造体**：`BuildRequest` 使用投影生成 `client_metadata`；经现有兼容处理，确定最终工具面和原始缓存键（DC-2 未确认不变），Gateway 仅对原始键 scope 一次，再序列化。不得把 `gw_` 写回调用方或用于下一 attempt 输入。
4. **再构造头**：`BuildHeaders` 消费同一投影和最终 body；仅 DC-1 的 wire 策略读取最终缓存键，不从它解码身份。WS 复用这次的头和已构造的 body，transport 只追加本轮可用的粘性状态。HTTP 回退不携带 WS 专属字段。

**覆盖顺序（建议契约，启用新身份路径时适用）：**

| 输入 | 处理规则 | 关联字段与例外 |
|---|---|---|
| 全局与 provider headers | 大小写无关合并，provider 优先；同层同名异值拒绝配置，禁止依赖 Go map 遍历顺序 | 仅处理当前发送层实际收到的 headers；Gateway 未接入 D8 时不假定有静态覆盖 |
| 模板 | 保存未展开模板，按当前 thread、直接父、实际 provider、映射后 model 展开一次；不复用注册时的父会话值 | 核查 `provider_context.go:28-59`、`chat_actor_host.go:2896`、`chat_core.go:822`、`skills_integration.go:1717`。不改变非 Codex 模板语义 |
| `Session-Id`、`Thread-Id`、`X-Client-Request-Id` | 合法显式值优先。先定 Session 和 Thread，再用最终有效 Thread 派生未显式配置的 Client ID | 显式值只覆盖路由头，不改逻辑身份、window 或缓存键。空值、未解析模板、非法或超长 ID 不参与覆盖，退回合法派生值，仍无效则省略 |
| 自动生成的 window、parent、subagent、turn JSON | 由逻辑投影统一控制；与显式同名且不一致时，启用前报告配置冲突，不能静默改写用户配置或让头体矛盾 | ID 按 `validCodexHeaderID` 校验；JSON 单独校验，禁止把 256 字节 ID 限制套给 JSON。最后一次合并后再校验，不能让 `mergeHeaderMaps` 写回无效项 |
| `extra_body.client_metadata` | 在 `applyCodexExtraBody` 之前单独取出并复制；接受字符串映射及 JSON 解码出的等价对象，保留非保留字符串项。类型错误在请求验证阶段报错 | §4.1 的身份键、originator、安装 ID、turn-state 为保留项；同值去重，冲突或不应出现时由系统投影决定，禁止从扩展复活省略项。空映射不发送 |
| 顶层 `metadata` | `response_metadata` 仍只接受显式非空字符串并过滤保留键；`extra_body.metadata` 适用同一过滤，并保持现有顶层覆盖顺序 | 不把 `client_metadata`、内部 lineage、策略或 turn-state 混入顶层 `metadata`。其他 `extra_body` 字段保持原合并顺序 |
| 严格上游 | `headers` 不自动生成 P1 字段，`legacy` 走原路径；保留既有显式合法扩展与原 transport 行为。两者都不是清除用户扩展的开关，见 §4.7 | 已有 WS `client_metadata["keep"]` 不丢；自动 turn-state 在 HTTP/握手走头，在 WS 帧追加，不复制进 HTTP body、历史或调试字段 |

兼容头按 ASCII 转义后的**字节数**计量，先移除可选扩展，再整体移除非必要描述字段并重新编码。若核心字段仍超过 8096 字节，省略整条兼容头并记录原因，保留 body 合法投影；不截断 ID、转义序列或 JSON。测试 8095/8096/8097 字节、非 ASCII、控制字符和超长必需字段。比较头体时解析 JSON，对共同字段验值，不要求字节序相同。

### 4.5 子代理、恢复与缓存继承边界（F2、F7、F10）

**身份来源与冲突处理：**

1. 当前执行的 session ID 决定 thread。调度器直跑从 `SubagentRunOptions` 传到 `loopRunOptions`；宿主执行分支要独立填充 `SubagentChildSessionRequest.SessionRunOptions`，经 `runtimehost.SubmitSubagentChildPrompt`、`WithSessionRunOptions`、`SessionActor` 到 `RunWithSessionOptions` / `ContinueWithSessionOptions`。不能只改 `scheduler.go:1299`，还要改 `:1336`。
2. 普通 spawn、独立后续消息和重启后可能没有 overrides。按字段先读与当前 child/委派匹配的运行参数，再从当前会话的 `agent_parent_session_id`、`agent_root_session_id`、代理来源补缺；CLI 通过 `withChatRuntimeSessionRead` 或等价受保护快照读取。使用已有 `agentcontrol` 常量，不变更存储 schema。
3. 仅确认为顶层时以自身为 root。已知 child 缺 root 时，宿主可用现有可信父记录补齐（限定同一会话树、限制深度并检测环）；父链缺失、冲突、自指或仅有 `RootScopeID` 时，不猜 root，不继承 key。保留已核实的 thread，省略不确定的关联与依赖它的 JSON，路由退回原 wire 规则，记录不含原值的降级原因。不得因 nil session 生成空 ID 或 `:0`。
4. `ParentTurnID` / `agent_parent_turn_id` 只在能匹配本次委派时使用；首层委派可用已确认的顶层父 turn 作为 `root_turn_id`，深层显式传递，缺失则省略。调度任务重试沿用 `childTaskTurnID`（`scheduler.go:1200-1208,2021-2030`）；新消息使用 actor 分配的新 turn，不继承上次委派的 turn 链。独立恢复只恢复有依据的字段。
5. 请求 lineage 只读，**不得回写执行授权或配额**。`loop.go:1105` 的 artifact 访问范围仍由原执行上下文决定；`subagent_batch_coordinator.go:538,556`、`subagentquota/gate.go:109-146` 的 `RootScopeID` 仍按原控制面规则使用。通过独立请求字段或宿主解析传递逻辑 root，不为修身份改变 admission、授权或账本；若要调整配额另案评审。

| 已确认的运行来源 | `x-openai-subagent`（头与 client_metadata） | turn JSON `subagent_kind` | 路由边界 |
|---|---|---|---|
| ThreadSpawn（fresh / 实际 fork） | `collab_spawn` | `thread_spawn` | 当前 thread 独立，父为直接父，root 归所属树；DC-1 决定头 |
| 专用 Review / Compact / MemoryConsolidation 子代理 | 分别为 `review`、`compact`、`memory_consolidation` | 同左 | 只认显式类型；未定义专用策略时保留独立 wire key，不继承 |
| Internal | Codex 可用 source 字符串；本仓未显式映射则省略 | 省略 | 本轮 legacy，不拼造 Codex Internal 专用键 |
| 顶层、未知来源 | 省略 | 省略 | 不依据任务名或 parent 存在猜类型；普通 thread 的压缩不是 Compact 子代理 |

**DC-2 候选算法，未确认不得实现或增加开关：**

- 区分诊断用 `ParentPromptCacheKey`（直接父，`subagent_context.go:247-261`）与 root 原始、未 scope 的 key。只在实际 fork 且共享前缀可证时，随委派冻结 root 的原始键、代际、最终路由与前缀证据；不读取之后变化的 root。`Root → fresh → fork` 不能把中间父的独立键冒充 root。
- 每次发送在最终路由和工具转换后复核：已验证 native Codex、明确启用、同 provider/映射模型/端点、同一连续 fork 链、相同冻结指令和工具定义、root 共享输入为 child 的完整有序前缀。使用相同 wire 规范化方式比较共享段长度和指纹；仅有 fork 标记、历史条数或 `ForkSnapshotHash` 不足以证明最终前缀相同。
- 同一任务重试复用同一候选快照，不能因 root 后续压缩改绑；改道不匹配、本地前缀重写、子窗口推进、恢复缺证据均回退 child 独立键。Gateway 仅对选出的原始键按本次最终工具面 scope 一次，绝不二次 scope。子窗口始终使用 child 自己的 epoch。

### 4.6 压缩输入、回退和窗口提交（F4）

- **来源**：`agent/loop.go:7776,7957`（preflight recovery、pre/mid-turn）、`chat/actor.go:3572,3838`（自动/手动）、`chat_core.go:533,735`（shared chat 自动/预检）、`api/runtimeapi/handler.go:4776`（API）均从调用方捕获同一份压缩输入。无所属 turn 的手动操作省略 `turn_id`，不得复用上个 turn。
- **传递**：扩展 `compactruntime.Request`（`runtime.go:40-70`）携带请求身份、有效 epoch、独立原始缓存键及压缩描述；分别进入 `remote.go:37-47` → `RemoteCompactRequest` → 直连/Gateway 请求重建，或 `local.go:352-395` → `LLMRequest`。两路都走 §4.4。当前两路以裸 `SessionID` 作为 key；本轮不借补窗口改变既有缓存策略，不把带 epoch 或 `gw_` 的键当作 session。若要改成普通请求的 epoch key 须单独确认与迁移。
- **描述**：`trigger` 取手动/自动入口，`reason` 取触发原因（上下文、轮次/请求数或预检），`phase` 取规范化 pre/mid-turn；`implementation` 随实际 native/summary 分支切换，`strategy` 仅在能映射真实算法时发送。DC-5 评审时固定枚举映射和裁剪清单；不冒称 Codex 专有策略，不把响应结果写进请求。启用时两路均为 `request_kind=compaction`；非 Codex 不发这些字段。
- **回退**：`GatewayClient.RemoteCompact`（`:211-303`）每次只选一次资源；按实际 compact body 的工具面计算 `gw_`，不承诺与普通 turn 相同。仅 `ModeAuto` 且 `ShouldFallbackToSummary` 允许时由 `compactruntime/runtime.go:219-229,255-260` 转 summary；显式 native、取消和历史拒绝不得转摘要。summary 保留已有 deterministic 降级条件，纯确定性步骤不发模型请求。不增加 Gateway compact 跨 provider 重试。

| 时间点 | 窗口与提交责任 |
|---|---|
| 派发压缩、允许的 retry / native → summary | 用触发时有效 N；同一操作保持逻辑身份，按实际分支重建路由与描述。与 Codex `session/session.rs:809-839` 的当前/捕获窗口语义对应。 |
| 失败、取消、跳过或无替换 | 仍为 N；不能由 adapter、重试次数或收到 2xx 推进。 |
| 成功应用一次历史替换 | 既有历史所有者只推进一次；后续请求（含同 turn 下一 step）用 N+1，不等下一轮。Actor 持久化失败恢复原历史和 N（`actor.go:3900-3912`）。 |
| 仅改写模型可见前缀 | 以 `loop.go:2881-2895,2972-2975` 的 `requestCacheEpoch` 为准；本地 run 进度按既有提交点保存，不在 adapter 重复递增。撤销项目记忆后按 `:3579-3584` 更新后续请求，不追改已发快照。 |
| 恢复/回滚 | 读恢复后的实际 epoch；只有原逻辑已判定前缀换代才推进。shared chat 从同一受保护快照取 ID、epoch 和键，禁止解析键字符串推算窗口。 |

### 4.7 配置先行与兼容回滚（F5）

建议在 `providers.items.<name>.codex` 放置类型化策略，不把多个独立选项编码成 `compatibility.profile` 字符串（现为封闭枚举，`agentconfig/config.go:371-401`）。以下为待评审的配置设计，不代表已支持：

| 配置 | 预期语义及门禁 |
|---|---|
| `session_id_source` | DC-1 确认后才按选定方案开放 `wire_cache_key` / `root`；旧配置、未知能力和无法证明 root 时维持原 wire 派生。若选 B，不发布相应切换。 |
| `inherit_root_cache_key` | DC-2 批准可选继承才引入；缺省 false，true 也必须通过 §4.5。 |
| `identity_mode`（建议） | `legacy` 关闭全部自动新增身份项并使用原路由和独立键；`headers` 只启用 P0 自动头，关闭 P1 新增项；`full` 允许已批准的 P0/P1 投影。严格上游可按拒绝范围降至 `headers` 或 `legacy`。旧配置和未经验证的 provider 建议先用 `legacy`。 |

显式合法 provider 设置优先于已评审的 profile 默认，再回退保守值；非法枚举或矛盾组合在加载时拒绝，重载失败保留上个有效快照。旧配置缺省不等于用户显式启用。只对最终 Codex 路径生效，禁止通过识别 provider 名称猜能力。

配置链：`agentconfig` 加载/验证、`provider_persistence.go` 保存、`runtimeserver/config_document.go` 合并与重载 → CLI `chat_actor_host.go:2881`、`chat_core.go:807`、`skills_integration.go:1702` / 服务端 `cmd/runtime-server/main.go:1979`、`internal/runtimeserver/provider_config_runtime.go:42` → `llm.ProviderConfig` 与 bootstrap 克隆，或 `ProviderResource` / `SelectedResource`（含 `Config` 指针、值和 nil）→ attempt 快照。shared chat 独立入口使用相同解析器。保存再加载、运行时切换和配置回滚必须在最终 HTTP/WS 捕获中可见。

---

## 5. 实施计划

### P0 · 会话身份主干（`Thread-Id` / `Session-Id` / `X-Client-Request-Id` 与元数据来源）

依赖顺序：P0.0 → P0.1a → P0.1b → P0.2 → P0.4 / P0.7（补齐来源）→ P0.3（输出）→ P0.5 / P0.6。保留原编号以便追踪。P0 的普通请求不包括尚未完成 P1.5a/b 的模型压缩；未接入分支必须显式走 legacy，不能误投影为普通 turn。

> **前置门禁**：DC-1 未确认前不实施 P0.3/P0.6、不改旧断言；DC-2 未确认前不实现继承、不引入继承开关、不改独立键测试。其余工作包在对应设计获批后可先验证不改变 wire 的传递与隔离；通过这些测试不等于 P0 验收。

| 编号 | 改动 | 落点（主要） | 测试 |
|---|---|---|---|
| P0.0 | 先建 §4.7 配置加载、校验、转换、克隆、解析和回滚链；未决项只保留原行为，不提前开放选项 | `agentconfig`、CLI/服务端 provider 工厂、`bootstrap`、`llm` | 旧配置、非法配置、保存重载、selected provider 值/指针/nil、失败保留旧快照 |
| P0.1a | 定义 §4.3 三层 typed 快照与唯一构造入口；区分当前 session、逻辑 session、路由来源及操作种类 | `llm/adapter`、`agent/loop.go`、`chatcore` | nil、并发 sibling、输入 map 修改、跨 run 清空；无 wire 变化 |
| P0.1b | 按 §4.5 传递请求专用 lineage；覆盖直跑及两个宿主的 actor、batch 恢复、普通 spawn、续接 | `loop.go:610-703,9096`、`scheduler.go:1299,1336`、`subagent_batch_coordinator.go:1466,1792`、`orchestrator.go:271`、`iterate_goal.go:360`、`runtimehost/subagent_child.go`、`chat/actor.go` | T01–T04；三级 parent/root、缺失与冲突、配额及 artifact 范围不变 |
| P0.2 | 按 §4.4 打通 `RequestConfig` 和 `AdapterConfig`，覆盖普通 Call、Call(stream) aggregate、Stream、shared chat 的构造与重建 | `provider.go:642,908,1524,2171,2362`、`provider_adapter_request.go:37,135`、`gateway_client.go:551,816,1125,1489`、`chat_provider_turn.go:45-94` | 构造器测试验证身份同源；真实发包捕获验证旧行为不变，之后由 P0.6/P1 验证新增字段 |
| P0.3 | **DC-1 确认后**按 §4.4 派生三项路由头，处理模板、显式覆盖及降级；若选 B 则按决议缩减范围 | `adapter/codex.go:912-937`、`adapter/headers.go`、`provider_context.go` | T10；非法值不得经最终合并重新出现 |
| P0.4 | 工具循环入口确定一次 turn，按 step 取生效路由，attempt 重算策略；覆盖 Runtime API 非 ReAct 直调 | `agent/main_agent_route.go`、`loop.go:869,2902`、`chatcore/provider_loop.go:133-155`、`chat_core.go:306-342`、`runtimeapi/handler.go:9663` | T05、T06、T12、T13；trace 不同、跨 turn、用户在途切换、重开流 |
| P0.5 | 给 codex 响应/请求调试日志和 cache analytics 标记“稳定会话 id vs 缓存 key”，避免下游把 `Session-Id` 当唯一会话键（或反之） | `internal/llm/http_debug.go`（如需）；`internal/cacheanalytics/*` 仅核对不改字段 | 现有 analytics 测试保持通过；新增字段语义文档/断言 |
| P0.6 | **受 DC-1 门禁**：按批准方案补充有真实上下文的路由头、Gateway scope 和 aggregate 捕获；只有旧契约确实失效才迁移断言 | `internal/llm/codex_turn_test.go:21-80`、`adapter/codex_request_test.go:9-26`、`gateway_client_test.go:141` 及 CLI 切换测试 | A 验 root 与 wire 分离，A' 验 wire 亲和，B 验原行为；仅传 cache key 的旧样例不能证明 root 传播 |
| P0.7 | 对 §3.2.1–§3.2.2 逐入口标记真实、内部、合成、legacy 或排除；有业务 turn 的 Skill/Orchestrator 显式传递 | CLI 诊断、`providerops`、`agent`、`skill`、`runtimehost`、`memoryruntime`、`runtimeapi` | T14；对有/无业务上下文分别捕获，不把旧 session 字段升级为真实用户 turn |

**P0 验收**：
- 已批准启用且身份有效的普通会话（含 `ProviderWrapper.Call` streaming aggregate 与 GatewayClient）发往 `/responses` 的请求带 `Thread-Id`、`X-Client-Request-Id`；`Session-Id` 按 DC-1 定稿；
- 根 → 子 → 孙 root 传播一致；`orchestrator`/`iterate_goal`/batch coordinator 均不丢 root；`RuntimeSession` 为 nil 时安全 fallback；
- 诊断/合成请求行为在矩阵中已明确，DC-1 切换不会让 `pipe/context/test/providerops` 静默丢失或伪造真实 root；
- 若 DC-1 选 A：同一会话跨 turn/压缩后 `Session-Id` 稳定，`prompt_cache_key` 仍按现有 epoch/gateway 规则变化；若选 A'：保持现有 wire key 并明确 `Thread-Id` 关联；
- §4.3 的用户切换、同 turn 动态改道、Gateway 重试分别通过，窗口不因纯改道而推进；§6.2 的必跑回归通过。

### P1 · Codex turn / window / subagent 元数据与 compact 对齐

| 编号 | 改动 | 落点 | 测试 |
|---|---|---|---|
| P1.1 | `CodexIdentityMetadata` 统一构造 §4.1 的字符串映射与兼容头；按 §4.4 分离 `extra_body` 和 `response_metadata`，不改变扩展与保留键之外的字段 | `adapter/codex.go:150-235,386-453`、`openai_request_options.go:46-53` | T11；空值、类型、冲突、strict/legacy、调用方 map 不变 |
| P1.2 | 用本次有效 epoch 构造 window；按 §4.4 编码 turn JSON，区分头和 body 投影 | `adapter/codex_identity.go`（拟新增）、`codex.go` | 数字窗口、可选字段、ASCII 转义、8096 边界、裁剪后有效 JSON 或省略头 |
| P1.3 | 承接 P0.1b，按 §4.5 分别投影 header、kind、父链和 turn 链。仅在 DC-2 明确批准可选继承时实施对应守卫 | `adapter/codex.go`、`agent`、`runtimehost`、实际选路和 scope 位置 | T01–T04、T15；未确认前不改 `subagent_cache_prefix_test.go` |
| P1.4 | `originator` 补齐（DC-4）：`buildinfo.Originator()` 至少作为 header；是否同时进入 `client_metadata` 按确认结果；`x-codex-installation-id` 默认不提供并在文档/测试中标注显式偏差，或按确认引入稳定安装 ID（读取/生成/持久化） | `adapter/codex.go`、`internal/buildinfo`；若引入安装 ID 再加持久化路径 | header/client_metadata 断言；严格上游接受缺失安装 ID 的兼容测试或安装 ID 稳定测试 |
| P1.5a | 从 §4.6 全部入口向 `compactruntime.Request` 传递压缩输入，验证窗口提交责任，不新增 epoch 写入方 | `agent/loop.go`、`chat/actor.go`、`chat_core.go`、`runtimeapi/handler.go`、`compactruntime/runtime.go` | T08、T09；手动无 turn、失败/取消、持久化回滚、同轮继续 |
| P1.5b | DC-5 定稿后打通 native 与 local summary。A 保留 `/compact` 并修复 body 白名单及头派生；B 另补 `/responses` 输入输出解析和回滚后再实施 | `compactruntime/{remote,local}.go`、`llm/remote_compact.go:38-115,323-333`、`provider.go:372-413`、`gateway_client.go:211-303` | T07；直连、Gateway 单选、自动 fallback、显式 native 不降级、deterministic 零请求 |
| P1.6 | WS 握手仅兼容头和 `OpenAI-Beta`；`response.create` 投影 body，按需追加 turn-state，仍每次新建连接 | `llm/codex_websocket.go:91-100,127-145`、`adapter/codex.go` | 假 WS 捕获真实请求，校验首帧、同 turn 再拨、跨 turn 清空和 HTTP 回退 |
| P1.7 | 在 P0.0 配置链上完成元数据能力开关和逐 provider 联合验收，不在此阶段才引入路由策略 | §4.7 所列工厂、`provider.go`、`gateway_client.go`、chat 直调 | T12；重载、退回 headers、完整回滚至 legacy、非 Codex 行为不变 |

**P1 验收**：
- HTTP `/responses` 捕获请求满足 §4.1 字段/载体矩阵（按 DC-1/DC-2 定稿）；
- 按 §4.4 校验握手兼容头、HTTP body 与 WS 帧的共享身份字段；可选项、裁剪和 transport 专属字段分别断言；
- 两类模型压缩请求在 full 下具备 `request_kind=compaction`、已确认的描述和所属身份；明确区分 `/compact` 兼容形态、`/responses` native v2 和普通模型摘要；
- 多 provider/model 切换与 gateway 重试遵守 §4.3：`gw_` 以最终 selected provider/model/tools 计算，`Session-Id` 按 selected provider 策略解析，window 不随单纯切换递增，route-state/WS 不串用；
- 严格兼容上游可通过配置开关关闭 P1 新增字段，默认值的评审结论与回滚行为均有测试；
- §6.2 必跑回归及 §6.3–§6.4 的 P0/P1 适用场景通过；未决、未验证项单独列出，不能计为通过。

### P2 · WebSocket 生命周期对齐（F11，DC-6 独立评审）

P1 仅完成握手与帧的身份投影。P2 将连接、续接基线、逐帧 metadata 分开管理，不能用整个请求 JSON 或全量握手头作连接键。实施前明确并评审每个 runtime 的连接上限、空闲 TTL、等待超时和独立关闭开关；未设有界策略不启用复用。

| 编号 | 改动 | 落点 | 测试 |
|---|---|---|---|
| P2.1 | 连接归属 runtime + thread，另核对实际 provider、URL/path、auth owner/revision、稳定路由头及响应亲和信息、父路由、代理配置。模型参与续接比较，不单独作为物理连接键。每连接一个在途响应，等待可取消；满额仅淘汰空闲连接 | `llm/codex_transport.go`、`provider.go`、`gateway_client.go` | 同键两轮一次握手；不同 child 即使共享 root 也隔离；变更重连，超时和并发无交错 |
| P2.2 | 区分仅握手 preconnect 与可选 `generate:false` prewarm；后者标 `request_kind=prewarm`，收到成功终态才可用，取消/超时丢弃；不计为业务 turn | WS 与 Agent 启动入口 | 无用户 prompt 外发；预热失败不重放业务请求，不计入业务 usage/analytics |
| P2.3 | 按下述差分规则构建续接；每帧重新生成当次 metadata，不能把首帧 turn-state 绑定到连接 | WS 请求构建和响应事件处理 | T16；属性、前缀、工具结果、窗口不匹配均发全量，不重复发送输出 |
| P2.4 | 区分未发送、已明确拒绝、写入结果未知、已部分输出。握手 426 可按能力回退；401/403/429、连接上限、关闭码与超时按既有错误/重试策略分类 | WS、provider 和 runtime 重试层 | 明确未执行且允许重试才走全量或 HTTP；未知写入、部分输出、主动取消不自动重放，验证上层也不重复发送 |
| P2.5 | 空闲过期、失效、关闭、取消、会话结束、runtime 退出或关闭开关时释放相应连接和基线，不将任何连接缓存写入历史 | WS 池和 transport 事件 | 假时钟、等待队列和退出清理；事件仅记录阶段、原因码、计数，不输出凭证、原始头体或 token |

**差分与提交规则**（对照 `core/src/client.rs:531-604,2030-2090`）：

1. 同一有效连接、同 thread/请求类型/窗口才比较 model、指令、tools、tool_choice、parallel、reasoning、store、stream、include、service_tier、缓存键及选项、text；逐帧 `client_metadata`、turn ID、turn-state、传输选项不参与等价判断。新增未知属性一律先回退全量。
2. 成功终态且有非空 response ID、完整有序输出时，原子提交「本次完整 input（非仅增量）+ 服务端新增 output items + 请求属性 + response ID」。下一次 input 必须逐项包含上述拼接前缀，才发送 `previous_response_id` 与剩余后缀。延迟工具结果按 call ID 校验顺序与唯一性，不能证明则不用增量。
3. 基线缺失、历史缩短/改写、失败、取消、部分输出或重连时清空不可信基线。发送前发现不匹配可用全量；发送后是否允许再发由 P2.4 决定。回滚到 P1 单次连接模式不得保留旧续接状态。

---

## 6. 验证与测试计划

### 6.1 实施前基线（原 8 项，复审已复跑）

```
cd backend
go test ./internal/llm/adapter -run 'TestCodexHeadersUseWireAffinityAndRespectOverrides' -count=1
go test ./internal/llm -run 'TestCodexTurnDirectAndGateway|TestCodexTurnWebSocketHandshakeAndFrame|TestCodexTurnMetadataFrames' -count=1
go test ./internal/agent -run 'TestConcurrentChildrenKeepDistinctCacheKeys|TestSubagentRetryReusesExpectedCachePrefix' -count=1
go test ./internal/llm -run 'TestGatewayClientCall_FallbackScopesCacheKeyToFinalWireToolGeneration|TestCodexTurnIsolation' -count=1
```

这些测试锁定的是**现状**（默认 `Session-Id == prompt_cache_key`、gateway 下 `gw_`、子代理 key 互异、WS 帧保留已有扩展并追加 turn-state）。DC-1/DC-2 确认后只迁移与批准契约冲突的断言；保留显式兼容模式和无上下文旧调用的回归覆盖。

2026-12-28 复审记录：上述 8 项及额外 17 项定向测试通过（CLI/API 真 actor、压缩、epoch、动态路由、模板、配置和配额等）。Windows 默认并行链接遇到分页文件不足，`GOMAXPROCS=2 go build -p 1 ./...` 通过。**未运行 §6.2 全套，未验证真实 ChatGPT/Gateway 缓存亲和；现有测试通过不等于 T01–T16 已验收。**

### 6.2 实施后必跑

```bash
cd backend
go test -p 2 -count=1 \
  ./internal/agentconfig/... ./internal/llm/... ./internal/agent/... \
  ./internal/chat/... ./internal/chatcore/... ./internal/runtimehost/... \
  ./internal/compactruntime/... ./internal/providerops/... ./internal/subagentquota/... \
  ./internal/api/runtimeapi/... ./internal/runtimeserver/... ./internal/bootstrap/... \
  ./internal/cacheanalytics/... ./internal/skill/... ./internal/memoryruntime/... \
  ./cmd/aicli/commands/... ./cmd/runtime-server/...
GOMAXPROCS=2 go build -p 1 ./...
```

验收证据分三层：构造器单测验证快照与编码；`httptest` / 假 WS 服务器捕获**实际发出**的头、body、帧和发送次数；CLI/API 宿主测试从真实 turn 或恢复入口触发。直连与 Gateway 均覆盖 `Call`、`Call(Stream=true)` aggregate、`Stream` 及允许的重试。shared chat 在 `cmd/aicli/commands` 验 HTTP，不强加 WS 能力。并发与重载用例另在支持的环境跑 `-race`。

每个工作包记录版本、命令、命中用例、结果、跳过原因及脱敏证据。DC-1 A 另需逐 provider 对比相同前缀、压缩前后、切换模型/工具和重试时的实际路由与缓存观测；只有 mock、无观测或证据不明确时，不批准该 provider 使用稳定 root。

### 6.3 验收矩阵（最小）

以下正向场景假设已获相应批准、启用对应模式、身份有效且无显式覆盖。P0 只验来源和头；P1 加验 body/帧；P2 单独验收。legacy、headers、显式覆盖、无 turn 和缺失 lineage 按 §4.4–§4.7 的例外分别测试。

| 场景 | 请求路径 | 期望 |
|---|---|---|
| 主会话普通 turn | HTTP + WS | `Thread-Id`=当前；`X-Client-Request-Id`=当前；body/frame `client_metadata` 含 `session_id/thread_id/turn_id`、`x-codex-window-id`；`Session-Id` 按 DC-1 定稿 |
| 同 provider 切换 Codex model | HTTP + WS | root/thread/logical identity 稳定；下一轮新 `turn_id`；gateway `gw_` 按新 model/tools 重算，直连 key 按现有规则；无压缩/前缀重写时 window 不变；不沿用原模型 token 或自动续接 ID。物理连接键不变可复用健康 WS，否则重拨 |
| 切换 Codex provider | HTTP + WS | 逻辑 root/thread 稳定；`Session-Id` 按最终 selected provider 策略（A 或 A'）；新 provider route/WS 独立；D8 静态 headers 仍按未闭合/已修复状态验真 |
| Gateway 重试 A→B（同 turn） | HTTP + WS | 同一逻辑 turn 的 root/thread/turn_id 稳定；每次 attempt 按新 selected provider/model/tools 重算 `gw_`；A 的 turn-state/WS 不发送给 B |
| 用户在途切换 model/provider | HTTP + WS | 当前请求使用旧快照；下一轮切换到新基线；不阻止系统按 T05–T06 在 step 间动态改道 |
| 同会话压缩后下一 turn | HTTP + WS | `window_id`/`window_number` 递增；`prompt_cache_key` 按现有 epoch/gateway 规则；DC-1 A 时 `Session-Id` 稳定，A' 时维持 wire key |
| 子代理（fresh / fork）与 Internal 对照 | HTTP + WS | 真实 child 的 `Thread-Id`=子；代理类型与父链按 §4.5 分别投影，缓存键按 DC-2；Internal 保留原行为 |
| 嵌套子代理 / 直接调度 | ProviderWrapper/agent | 三级 root 一致，orchestrator/iterate_goal/batch coordinator 不丢 root；失败重试不篡改 root |
| gateway 路由 | HTTP + WS | `Thread-Id`/`X-Client-Request-Id` 可派生（不依赖 `cfg.Headers`）；`prompt_cache_key` 保持现有 `gw_` 规则；D8 静态 headers 要么已透传并测试，要么标为未闭合 |
| 模型压缩 | remote HTTP、local summary 实际传输 | remote 形态按 DC-5；两路按 §4.6 发送身份、`request_kind=compaction` 和获批的描述，无所属 turn 时省略 turn |
| compact 在 model/provider 切换后 | HTTP | gateway 按 selected provider/model/tools 重算 `gw_`，不复用旧 provider scope；root/thread/turn 稳定，window/compaction 元数据一致 |
| 诊断 / 合成 | HTTP | `pipe/context/test/providerops` 按矩阵执行 synthetic/fallback/排除，不污染真实会话 root 或 gateway 缓存 |
| 严格上游/关闭开关 | HTTP + WS | 按 §4.7 分别验证 headers 和 legacy，provider 独立配置生效 |
| P2 WS 生命周期 | WS | 同连接键复用、变更重置；并发无交错；按 P2.4 判定是否可回退，不重复执行；日志无 token/header/body |

### 6.4 复审项与增量验收用例（验收状态见文首实施记录）

| 用例 | 复审项 / 工作包 | 触发与最小断言 |
|---|---|---|
| T01 | F2、F7 / P0.1b、P1.3 | CLI batch 通过真实 SessionActor 执行；从最终请求验证 root、child、直接父、父/根 turn、`collab_spawn` 与 `thread_spawn`，不只检查落库结果。 |
| T02 | F2 / P0.1b | API batch 通过宿主执行，并与 scheduler 直跑、普通 spawn 对照；三级嵌套不丢 root，配额统计与 artifact 可读范围和变更前一致。 |
| T03 | F2、F7 / P0.1b、P0.4 | 向同一 child 发送后续独立消息；保留 thread/root/直接父，新 turn 不带旧委派 turn 和粘性状态。 |
| T04 | F2 / P0.1b | 重启后恢复持久 child、重试同任务、无 overrides 续接；同任务使用原 durable turn，缺父链、冲突和环按 §4.5 降级。 |
| T05 | F3 / P0.4 | 健康门禁选 floor，再触发同 turn 动态升级/降级；选中模型与 provider 策略实时变化，turn 不变，窗口不误增。 |
| T06 | F3 / P0.4、P0.6 | 成本护栏 A→B→A、同轮 Gateway retry、跨协议往返分别测试；相同 route 才取原 A token，变更 endpoint/auth 或新 turn 不取。 |
| T07 | F4 / P1.5b | 自动 native 不可用→local summary→允许的确定性降级；核对 N、路由、implementation 和发送次数，Gateway remote 仅选择一次。显式 native、取消、历史拒绝不得改走摘要。 |
| T08 | F4 / P1.5a | 注入 Actor 持久化失败、取消、空结果；恢复历史及 N，下一请求不得用 N+1。 |
| T09 | F4 / P1.5a | 同轮压缩后继续、下一轮恢复、仅 prompt 改写分别测试；成功换代只推进一次，已发请求不变，窗口与当次有效 epoch 一致。 |
| T10 | F1、F8 / P0.2、P0.3 | 父子共用 provider，模板各自展开；覆盖 Thread 后默认 Client 跟随，逻辑 thread 不变；大小写重复、空值、非法值和显式 Client 分别断言。 |
| T11 | F1、F9 / P1.1、P1.2、P1.6 | `extra_body.client_metadata` 与保留字段冲突，验证非保留项、顶层 `metadata` 隔离、类型错误和超限 JSON；WS 首帧保留扩展，不把 turn-state 写回 HTTP。 |
| T12 | F1、F5 / P0.0、P0.2、P1.7 | 配置保存/重载、失败回滚，严格上游 `headers` → `full` → `legacy` 选路；逐 attempt 比对头、body、WS 帧和 `gw_`，原始键不被污染。 |
| T13 | F1、F6 / P0.2、P0.4 | Runtime API 非 ReAct 直接流式聊天；从宿主触发并捕获实际请求，turn 与 trace 不同，重开流仍用原 turn。 |
| T14 | F6 / P0.7 | Memory、Planner、Team、审批解释及各诊断路径不新增用户身份；Skill/Orchestrator 有明确业务上下文才关联，独立调用保留原行为。 |
| T15 | F10 / P1.3 | root→fresh→fork、连续 fork、root 后续压缩、任务重试和恢复缺证据。未批准继承时仅验独立键；获批后按 §4.5 另验正反例及单次 scope。 |
| T16 | F11 / P2.1–P2.5 | 同连接跨 turn 更新 metadata；用上次完整输入加服务端输出验证后缀。断线、部分输出、迟到工具结果、超时淘汰与关闭开关均不重复发起业务请求。 |

---

## 7. 风险、边界与回滚

1. **`Session-Id` 语义变更的下游影响**：HTTP 调试面板、cache analytics、外部日志若把 `Session-Id` 当唯一会话键，需要同步调整展示/查询（现 `prompt_cache_key` 才是 cache 维度）。回滚开关必须落到配置层：`codex.session_id_source = root | wire_cache_key`，并按最终 selected provider 解析；DC-1 确认前默认维持现状，确认后按评审结论设置并测试回滚。
2. **ChatGPT codex backend 的缓存亲和**：Codex `client.rs:906-913` 注释表明 ChatGPT 从 `session-id` 头推导缓存亲和；改成稳定 root 后，压缩/epoch 不再改变亲和（与 Codex 一致，但与本项目 `#prompt-cache-epoch-N` 隔离意图可能冲突）。需要真实/录制上游与 gateway 验证；若不能接受，使用 DC-1 A'，并明确它不是完全 Codex 对齐。
3. **多 provider/model 切换与 gateway 路由作用域**（项目特性风险）：`scopeGatewayPromptCacheKey` 故意将 provider/baseURL/API path/protocol/model/tools 绑定到 `gw_`（`gateway_client.go:1439-1486`），gateway 每次 attempt 还可能切换 provider（`:363-389`）。DC-1 A 的稳定 root 若被 upstream 用于 `session-id` 亲和，会丢失这层 provider/model scope；因此 A 只能按 selected provider 验证后启用，不能全局默认。另需保证在途切换快照、`window_id` 不因切换递增、route-state/WS 不跨 provider 串用、fresh/fork 子代理继承规则分离（§4.3）。
4. **子代理 cache key 继承与否（DC-2）**：默认保持独立。即使用户批准可选继承，也必须满足 §4.5 全部条件；缺前缀证据时只回退缓存键，不篡改逻辑父链。DC-2 未确认前不得实现开关。
5. **D8 静态 provider headers**：`RequestMetadata`/typed `SessionContext` 只解决自动派生身份头；`ProviderResource.Headers` 缺失与 GatewayClient 不传 `Headers` 仍需独立任务。多 provider 场景下 `ChatGPT-Account-Id`、租户/账号 header、自定义 `Thread-Id` 可能因 provider 不同而不同，若不修，必须逐 provider 列为未闭合项，不能以“身份头已补齐”掩盖。
6. **remote compact 形态（D7/DC-5）**：`/compact` 是兼容路径；Codex native remote v2 是 `/responses` 语义 + `request_kind=compaction` + compaction input/output。新增 `client_metadata` 必须同时扩展 `RemoteCompactRequest` 传递链，否则 `buildCodexRemoteCompactRequest` 会丢掉新字段；方案 B 需单独评估请求/响应解析和回滚；gateway compact 还需按最终 selected provider/model 计算作用域。
7. **严格校验的上游**：Codex 客户端使用的 `client_metadata` 和兼容头不代表所有 Responses 服务都接受。逐 provider 验证 full / headers / legacy（§4.7）；拒绝新增字段时不擅自更改协议、切换全局默认或隐式重发业务请求。
8. **WS 连接复用（P2）**：影响重试/鉴权/取消/进程生命周期与同会话并发，风险最高；不进入 P0/P1 同一提交。连接键不能只用 `provider+model+auth+session`，需覆盖 URL/auth owner/header/runtime/routing affinity，并保证 `x-codex-turn-state` 不跨 turn、日志不泄密；model/provider 切换、gateway fallback、auth/header 变化必须触发连接隔离/重建。
9. **测试迁移与实施门禁**：DC-1/DC-2 未确认前，保留相关旧断言不动；确认后只改写或删除已失效的契约，保留授权兼容路径的回归测试。按 §6.4 逐项记录实施结果。

**发布与回滚演练**：先在单个已验证 provider 启用获批模式，观察请求拒绝、缓存亲和、父子归属与重复发送。任一身份串用、非 Codex 行为改变、授权/配额变化或重复发送都阻断发布。按影响范围关闭 P2 复用、撤销已获批的继承、将受影响 provider 退回 legacy 并清除冲突选项；保留在途请求的既有快照，不写历史、不重置 epoch。重新加载后捕获下一次直连、Gateway、子代理、压缩请求，与 §6.1 旧行为比较；仍不一致则回滚对应提交。

---

## 8. 参考证据索引

### 8.1 Codex（`E:\projects\ai\codex\codex-rs`）

| 主题 | 文件:行 |
|---|---|
| session/thread 关系 | `core/src/session/session.rs:1118-1129`；`protocol/src/protocol.rs:3663-3665`；`protocol/src/thread_id.rs:16-32, 27-32` |
| 会话头构造 | `codex-api/src/requests/headers.rs:27-36`；`codex-api/src/endpoint/responses.rs:104-111` |
| 会话路由/缓存策略 | `core/src/client.rs:883-914, 1975-2012`；其中 `:897-903` 为 Internal SessionSource 专用 route key，`:906-913` 为 ChatGPT 从 `session-id` 头推导 cache affinity 的注释 |
| client_metadata / turn metadata | `core/src/responses_metadata.rs:452-581, 752+`；`core/src/turn_metadata.rs:125, 355-389, 437-457`；8096 裁剪预算和完整 JSON 回退：`responses_metadata.rs:50, 670-749` |
| WS 握手/帧/复用 | `core/src/client.rs:531-604, 1889-1924, 2030-2090, 2197-2308, 2756-2764`；`codex-api/src/common.rs:477-514` |
| turn-state | `core/src/client.rs:395-425, 3314-3338`；`codex-api/src/sse/responses.rs:75-81, 340-349`；`codex-api/src/endpoint/responses_websocket.rs:962-969` |
| 子代理/共享 root/fork | `core/tests/suite/prompt_cache_key.rs:154-188, 194-256`；`core/src/guardian/review_session_setup.rs:158-161`；`ext/guardian-reviewer/src/session.rs:18-30` |
| 持久化 | `rollout/src/rollout_file_name.rs:10-20, 62-74`；`rollout/src/session_index.rs:26-31`；`rollout/src/state_db.rs:417+` |
| 代理来源与投影 | `core/src/responses_metadata.rs:584-613`；`protocol/src/protocol.rs:3569-3577` |
| compact 元数据 | `core/src/responses_metadata.rs:134-200, 527-581`；`core/src/session/session.rs:809-839`；`core/src/compact_remote_v2_attempt.rs:250-259`；`core/src/compact_remote_v2.rs:305-403, 436-580`；测试 `core/tests/suite/compact.rs:5538-5584` |

### 8.2 本项目（`backend`）

| 主题 | 文件:行 |
|---|---|
| Adapter 请求/头 | `internal/llm/adapter/codex.go:150-235, 455-465, 912-926` |
| 响应 metadata / 保留键 / client_metadata | `internal/llm/adapter/codex.go:395-455`；`internal/llm/request_body_marshal.go:41-69` |
| Gateway prompt_cache 作用域 | `internal/llm/gateway_client.go:1409-1428, 1445-1486` |
| Gateway 多 provider/model 重试与选择 | `internal/llm/gateway_client.go:363-389, 547-602, 811-862, 1103-1166`；测试 `gateway_client_test.go:141-254` |
| Gateway AdapterConfig 未传 Headers / ProviderResource | `internal/llm/balancer.go:33-45`；`internal/llm/gateway_client.go:583-589, 845-851, 1157-1163`；remote compact gateway `:254-285` |
| ProviderWrapper 路径 | `internal/llm/provider.go:672-686, 938-953, 1166-1177, 1531-1539`；`internal/llm/codex_websocket.go:23-63, 76-158` |
| 诊断/合成路径 | `cmd/aicli/commands/pipe.go:244-279`；`context.go:300-315, 334-339`；`test.go:96-114`；`internal/providerops/probe.go:283-287`、`models.go:242-246` |
| turn-state / route key | `internal/llm/codex_turn.go:15-157`（route key `:32-50`）；测试 `internal/llm/codex_turn_test.go:21-188` |
| prompt_cache_key / epoch | `internal/agent/loop.go:2900-2906, 2971-2974, 3583, 6725-6731`；`cmd/aicli/commands/chat_provider_turn.go:437-441` |
| turn_id 来源 | `internal/agent/loop.go:869, 2904-2906`；`internal/chatcore/provider_loop.go:149-155`；`cmd/aicli/commands/chat_provider_turn.go:416-419` |
| model/provider 切换与请求快照 | `cmd/aicli/commands/chat_model_switch.go:205-261, 273-313`；`chat_actor_host.go:1233-1271`；`chat_provider_turn.go:308-318`；`internal/chat/actor.go:4073-4080`；`cmd/aicli/commands/chat_core.go:618-656` |
| 子代理 fork/fresh route | `internal/agent/subagent_context.go:17-20`；`internal/agent/child_factory.go:68-71`；`internal/agent/scheduler.go:1299-1305, 2003-2019` |
| 子代理身份 / root 传播 | `internal/agent/scheduler.go:295-331,1200-1208,1299-1352,2003-2030`；`subagent_batch_coordinator.go:1466-1476,1792-1810`；`loop.go:9096-9105`；`orchestrator.go:271-275`；`iterate_goal.go:360-364`；`subagent_cache_prefix_test.go:100-190` |
| 宿主执行 / 恢复 | `internal/agent/subagent_session_executor.go:13-52`；`internal/runtimehost/subagent_child.go:91-118,275-291`；`internal/chat/actor.go:2892-2908`；`internal/agent/loop.go:610-703` |
| CLI/API 真实 actor 基线 | `cmd/aicli/commands/chat_actor_subagent_executor_test.go:50`；`internal/api/runtimeapi/session_agent_subagent_executor_test.go:50` |
| 配额 / 资源访问范围 | `internal/agent/subagent_batch_coordinator.go:538,556`；`internal/subagentquota/gate.go:109-146`；`internal/agent/loop.go:1101-1105` |
| 同轮动态路由 / 流式重试 | `internal/agent/main_agent_route.go:111-118,258-318,388-449,688-700`；`internal/llm/gateway_client.go:1070-1099`；`internal/llm/runtime.go:749-765` |
| 请求头体双链 / 扩展字段 | `internal/llm/adapter/adapter.go:12-37,87-91`；`internal/llm/provider_adapter_request.go:37,135-150`；`internal/llm/adapter/openai_request_options.go:46-53`；`internal/llm/adapter/headers.go:11-21` |
| 父链/root 解析 | `internal/agent/loop.go:340, 1093-1101, 3187-3195, 3207-3211`；`internal/agentcontrol/registry.go:13-36, 176-184` |
| chat 路径 | `cmd/aicli/commands/chat_provider_turn.go:80-110, 432-441, 475-483`；`cmd/aicli/commands/provider_context.go:28-62` |
| 本地 session ID | `internal/chat/session.go:1308-1311` |
| remote compact | `internal/llm/remote_compact.go:38-48,64-120,323-333`；`internal/compactruntime/remote.go:37-47`；`internal/llm/gateway_client.go:211-303` |
| summary / 压缩回退与窗口 | `internal/compactruntime/runtime.go:40-70,219-229,255-260`；`internal/compactruntime/local.go:193-316,352-395`；`internal/chat/actor.go:3572,3838,3900-3912`；`internal/agent/loop.go:1325-1328,2093-2096,2881-2895` |
| 请求体字段序（codex） | `internal/llm/request_body_marshal.go:41-69` |
