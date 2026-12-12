# Agents 架构审计：规模增长、控制面边界与协议缺口

- 日期：2026-12-12。
- 范围：`backend/internal/agent`、`supervision`、`subagentbatch`；沿调用链检查 `toolbroker`、`chat`、CLI 和 Runtime API 宿主，Team 仅检查协调边界。
- 基线：HEAD `b7efa117`，但审计对象是**当前工作区**，包含已有未提交和未跟踪文件，而不是只审查 HEAD。审计过程中工作区仍有变化，因此行数是统计快照，不作为精确版本标识。
- 本次没有修改生产代码、既有测试或架构基线。补充探针通过 Go overlay 注入；结果不能被解读为已修复问题。

## 1. 判断

**文件数量没有直接证明架构失控；但控制面已出现明显的职责扩张和协议不闭合，应该进入优先治理，而不是继续只补路径。**

更准确的分层判断：

| 维度 | 判断 |
| --- | --- |
| 文件数量 | 不能据此判失控，约三分之二是测试文件 |
| 执行器与存储分工 | 仍有可辨识的主干，不需要推倒重写 |
| 单次 agent loop | 职责明显过重，已介入父 turn 的历史等待账本维护 |
| 生命周期写入权威 | 局部越界；观察投影能够反向修改执行事实 |
| 身份、进度、提交协议 | 存在具体缺口，其中五个不变量反例已用小测试复现 |
| 工程约束 | 有大量回归测试和架构门禁，但门禁当前越线，且漏掉关键宿主路径 |

这不是“代码已完全不可运行”，也不是“只是测试多所以没有问题”。**功能回归可通过，与跨层不变量仍有缺口，两者同时成立。**

## 2. 规模：应治理生产职责，而不是压缩测试数量

直接统计三个目录中的 `.go` 文件，物理行包含注释、空行：

| 包 | Go 文件 | 生产文件 | 测试文件 | 生产代码行 | 测试代码行 |
| --- | ---: | ---: | ---: | ---: | ---: |
| agent | 201 | 62 | 139 | 33,541 | 33,321 |
| supervision | 129 | 49 | 80 | 17,086 | 12,159 |
| subagentbatch | 82 | 29 | 53 | 7,122 | 7,017 |
| 合计 | **412** | **140** | **272** | **57,749** | **52,497** |

测试文件占约 **66%**。不能用删除测试、合并文件来证明架构变好。

真正的生产热点：

| 文件 | 物理行数 | 问题所在 |
| --- | ---: | --- |
| `agent/loop.go` | 10,176 | 请求装配、工具协议、历史/回执、父 turn 协调共同集中 |
| `agent/subagent_batch_coordinator.go` | 3,803 | 派发、恢复、所有权、取消、结果与最终结算集中 |
| `agent/scheduler.go` | 2,878 | 执行调度与资源策略复杂，不应仅按行数机械拆分 |
| `supervision/execution_supervisor.go` | 1,881 | watchdog、升级、续期、取消、终态通知协调 |
| `chat/actor.go` | 7,956 | 宿主执行、历史提交、恢复与完成门禁交汇 |
| `toolbroker/broker.go` | 4,728 | 工具边界之外也承载协调协议 |

因此，只整理用户指出的三个目录，会漏掉 `chat`、`toolbroker` 和 CLI/API 中的大量实际业务决策。

## 3. 当前架构主干与权威划分

下面是职责/调用关系，不是严格的 Go import 图：

```text
模型工具调用 / toolbroker
          │
          ▼
Agent / ReActLoop ── Scheduler / ChildFactory ── 子执行
          │                     │
          └── SubagentBatchCoordinator
                              │
                     batch/task store（执行事实、结果）
                              │
各执行领域 ── ExecutionRecord / Obligation resolver（派生读模型）
                              │
             supervision.TurnResumeService（join / 恢复决策）
                              │
                    CLI / API 宿主适配
                              │
                  chat.SessionActor（准入 / 投递 / 运行）
                              │
             父历史提交 / 消费回执 / 父 turn 完成门禁
```

父 turn 的通用等待账本 `turn_suspensions` 目前也存放在 `subagentbatch`。这解释了为什么名称上像“批处理存储”的包，实际被普通 child session、Team、background job 和宿主恢复共同依赖。

应保持以下事实分离：

| 事实 | 合理权威 | 不应混同 |
| --- | --- | --- |
| child/batch/task 执行结果 | 对应执行器与领域 store | UI、通知、heartbeat |
| 父 turn 还欠什么 | `TurnSuspension` + 严格 obligation join | 某次 wait 的返回子集 |
| 谁能运行父 actor | actor ownership、宿主 gate、session lease | durable turn 的 `running` 字样 |
| 一次恢复由谁投递 | lease/claim 与 CAS | 收到定时器或通知 |
| prompt 是否被接受 | actor durable acceptance | 模型已执行完、结果已消费 |
| 结果是否进入父历史 | 完整结果正文 + 固定分段身份 + 真正提交证明 | 子任务终态或通知 ACK |
| 父 turn 能否完成 | 终态 join + 消费 gate + 宿主最终化 | child 结束、session idle |
| 异常是否还需决策 | notification 的 decision/resolution | 执行终态、结果消费 |

`ExecutionRecord` 是派生读契约，不是新增事实表，见 `subagentbatch/execution_record.go:24`。不应为“统一”再建一张平行的执行状态表，也不能把上面所有事实压成一个状态枚举。

## 4. 正确性发现：先修协议，再讨论拆包

以下 P1 表示应优先于结构整理修复；并不表示所有条件都已在线上出现。证据级别明确区分为“动态探针复现”和“源码机制确认、后果依赖交错/崩溃”。

### 4.1 P1：进度更新与全行 CAS 不共享并发协议

**证据：动态探针复现两种反例。**

- `supervision/execution_store.go:221` 的 `UpdateExecutionRunCAS` 全行覆盖 `last_progress_at`、`progress_seq` 等字段，依赖 `version` CAS。
- 同文件 `:407`、`:427` 的 `RecordExecutionProgress` 更新这些字段却不递增 version。
- 显式 seq 路径只对序号取 `MAX`，没有过滤过期事件，仍刷新 `last_progress_at`。

确定性顺序即可触发，不需要碰运气运行并发线程：

```text
读取旧快照 V / seq=1
→ 写入新进度 seq=9，version 仍为 V
→ 用旧快照 CAS(V) 修改 decision window，成功
→ seq 回退为 1，进度时间回退 1 分钟
```

另一个探针先写 seq=9，再投递 seq=2：序号保持 9，但进度计时向前刷新 1 分钟。旧事件可被当作新的活跃证据。

**影响：** watchdog 的停滞判断可能使用倒退或虚假的进度；版本号看似提供隔离，实际上没有覆盖全部写者。现有 `execution_store_test.go:99` 只断言 seq 不回退，未验证重放不刷新时间，也未覆盖与全行 CAS 的组合。

**方向：** 对进度使用有序事件条件更新，并让全行状态更新与进度更新共享版本协议，或把两者隔离为不互相覆盖的窄更新。验收必须覆盖 stale CAS、低/相同 seq 重放、终态拒写及真实新进度。

### 4.2 P1：终态提交与 outbox intent 分离，重放还可能使用败选状态

**证据：动态探针复现两个反例；不是已做真实断电测试。**

`supervision/execution_supervisor.go:358–403` 的 `CompleteRun` 顺序为：

1. `MarkExecutionRunTerminal`；
2. 重读 run；
3. 序列化 payload；
4. 单独调用 `EnqueueCompletionOutbox`；
5. 投影终态。

探针用不能 JSON 编码的 payload 在第 3 步注入失败，观察到：**方法返回错误，但 run 已 succeeded，outbox 为零。** 这是可重现的部分提交窗口，不表示生产调用方正在传递这种 payload；进程在两次写之间退出也需要同类恢复协议。

此外，`execution_store.go:498–502` 对任意已有终态返回幂等成功，而 `CompleteRun` 在 `:394` 仍用传入 status 构造 outbox，未采用持久化胜者。探针先持久化 failed，再调用 succeeded completion，观察到：**run=failed、outbox=succeeded**。

缺失 intent 也不是现有 outbox 重试能自行解决的：`ScanOnce` 扫 active runs 并重试已存在 outbox；API `session_runtime_support.go:1287` 跳过已终态 run。

**方向：** 同库内将 terminal CAS 与 outbox intent 放入一个事务；返回明确的持久化胜者，后续通知/投影均使用它。对已有终态但缺 intent 的历史行提供有界修复。不要把“有 outbox 表”当成“已具备 transactional outbox”。

### 4.3 P1：会话级完成投影能关闭同一 session 的新一轮 run

**证据：动态探针复现存储/服务边界反例；尚未做真实宿主事件乱序测试。**

- `supervision/projection.go:176–184` 的 `AgentCompletionIdentity` 没有 execution run/attempt/fence。
- `:241` 的通知投影会反向调用 `finalizeChildExecutionRuns`。
- `:326–334` 按 child session 查询，然后把该 session 的所有 active run 写成终态。

探针顺序：旧 run 已完成 → 同 session 新建 attempt=2/fence=2 的 running run → 投影旧 terminal event。结果新 run 被改为 succeeded。

**影响：** session 是可复用容器，不能充当不可变执行代次。即使通知有独立 TerminalEventID，执行事实写入仍没有使用它隔离新旧 run。这里也暴露了职责反向依赖：本应观察事实的 projection 能改变事实。

**方向：** 执行所有者先按捕获的 run/attempt/fence 提交终态，再发事件；projection 只写观察模型。兼容修复若必须存在，应是显式、有资格条件的命令，不能按 session 扫描并关闭所有活跃执行。

### 4.4 P1：身份受保护的 clear 后，又无条件删除同一权威表

**证据：源码机制已确认；新 park 被删除的并发交错未动态复现。**

- `subagentbatch/sqlite_turn_suspension.go:538–542` 先按 session/turn/episode/parkedAt/epoch 删除。
- CAS 成功后 `:553` 再调用 `deleteTurnState`。
- `subagentbatch/turn_state.go:85–87` 的该 helper 如今也是删除 **同一张 `turn_suspensions` 表**，但只按 session/turn。
- 真实清理调用见 `chat/actor_abandon.go:142`。

```text
旧分段条件 DELETE 成功
→ 另一路为同 session/turn park 新分段
→ 旧 clear 的第二次无条件 DELETE 删除新分段
```

**方向：** 单行权威迁移后，删除遗留 shadow cleanup 的写副作用；clear 应以那一次身份受保护的删除为完整操作。补确定性交错测试，而不是再加一个“已清理”标志。

### 4.5 P1：lease CAS 后的无保护重读，可能混合新身份与旧 join

**证据：源码机制已确认；具体并发交错未动态复现。**

- `subagentbatch/turn_state.go:299–306` 按旧 version 获取 lease。
- `:317–321` 在该 SQL 之外重读 suspension 并返回，没有验证返回行仍属于刚才的 owner/version。
- `supervision/turn_resume_service.go:256` 在 lease 之前取得 views；`:346–360` 将重读的 `leased` 与旧 views/verdict 一起投递。
- 同时 `sqlite_turn_suspension.go:224–236` 的 repark 可以改变 epoch、cohort 并清除 lease。
- `supervision/turn_resume_context.go:60–80` 从 record 取身份，从 views 取明细和终态判断。

可能顺序：join(A) → lease(A) → repark/append(B) → lease 方法重读得到 B → 投递 identity(B) + views(A)。

**影响：** 即使后续 receipt 使用精确 CAS，也不能弥补“最初就把错误身份附给旧结果”的问题。普通 child-session materialization 还有重读/cohort 校验，能拒绝一些不一致；不能因此认定所有 resume 路径安全，尤其 batch-only prompt 在 `resume_prompt.go:41–44` 直接根据通用投影宣布 ready。

**方向：** lease 原子返回获取时的固定快照/claim，或返回捕获的身份并重验 owner、version、epoch/cohort；发生变化就放弃旧 views 并重新 join。禁止拿“最新重读”升级已经计算出的结果身份。

### 4.6 P1：结果消费所依赖的 durable history 契约没有被真实 callback 闭合

**证据：已追踪真实 actor 调用链；崩溃后是否丢失历史未做端到端复现。**

- `agent/child_results_receipt.go:97–125` 在 `persist(messages)` 返回 nil 后，把 receipt 标为 persisted，后续 `:159` 写消费 CAS。
- 真实 actor 在 `chat/actor.go:2765`、`:2781` 调用 `RunWithSession` / `ContinueWithSession`。
- 这两个入口在 `agent/loop.go:635–639`、`:662–666` 的 callback，只做 `session.ReplaceHistory`、无错误返回的 checkpoint 通知，然后返回 nil。
- `chat/session.go:290–324` 的 ReplaceHistory 是内存替换。
- `chat/actor.go:5193–5203` 的 checkpoint 可以被节流跳过，失败只发布事件；`:5264–5270` 还允许只更新 partial-product 快照而不落库。

**影响：** “内存历史包含正文”和“磁盘已经提交正文”不是同一证明。消费 gate 可能先于真正历史持久化开放；后续正常 post-turn persist 并不能消除中间的退出/失败窗口。

当前协调文档 `docs/architecture/agent-coordination-contract.md:192` 已明确承认这个宿主契约边界。它不是另一张 shadow 表，也不只是两个数据库无法原子提交的问题：首先需要真实 callback 能证明一次成功提交。

**方向：** 将 error-returning 的 durable transcript commit port 与 best-effort checkpoint observer 分离；消费回执只信前者。保留现有正文核验、当前追加范围、固定分段身份和 CAS，不要为“简化”撤掉它们。

## 5. 结构性问题：失控趋势主要在哪里

### 5.1 agent 不只是执行内核，已经拥有历史账本修复职责

`agent/loop.go:9379–9457` 的 `settleParkedTurnOnRunEnd` 不仅处理本轮结果，还扫描本 session **全部** suspension，并创建 `supervision.TurnResumeService` 结算历史行。单次 ReAct 执行、长期账本修复与监督协调形成了语义回路。

这也与 `agent/batch_lifecycle.go:10–13` “agent deliberately does not depend on supervision”的注释不符。问题不是 Go 编译层面的循环 import，而是原本宣称的依赖方向已经失效。

**建议：** loop 输出明确的 RunEnded / ResultsPersisted 等事实；长期 turn 协调在一个明确的应用服务边界处理。不能简单删除目前的历史修复逻辑，否则会丢掉真实活性保证；应先让宿主/恢复服务承接并建立回归，再移走旧调用。

### 5.2 通用 turn 协议挂在 batch 存储名下，接口权限过宽

`subagentbatch/store.go:36–105` 的 BatchStore 同时提供 batch/task CRUD、结果、父 turn park/list/clear。`turn_state.go:50–69` 又暴露另一组相同权威行的写入口。supervision 的通用恢复协议因此依赖整个 batch store，而不是最小 turn capability。

这不是“多一个接口就失控”，而是拿到 batch 执行能力的调用者也能操纵父 turn；兼容写面还可能保留较弱的无条件更新。本次同表二次删除就是具体例子。

**建议：** 先按 execution、turn lifecycle、delivery/consumption receipt、sweep cursor 划分窄接口并验证构造能力；再迁移调用点和删除旧 mutation。中性契约可以独立于 batch-specific 实现，但不需要先迁表，也不要只换包名而保留全部写权限。

### 5.3 CLI/API 不只是 I/O 适配，还存在恢复策略装配漂移

CLI 已在 `cmd/aicli/commands/chat_actor_direct_nudge.go:71–84` 集中构造 TurnResumeHost，包含 Runnable、InjectResume、PartialReport 和 DeferSettlement。

API 在 `internal/api/runtimeapi/supervision_batch_projector.go:157–167`、`:213–220` 以及 completion/recovery 等路径内联构造不同字段集合，没有同等统一装配；对比路径也缺少 CLI 的 DeferSettlement。

**风险不是已证明 API 永久卡死**：周期恢复仍可能兜底。问题是同一个业务状态的活性保证取决于调用入口，增加新 callback 时需要人工找到并修改多处。

**建议：** 两宿主共享恢复策略与一套 conformance tests，每个宿主只有一个经过验证的构造入口。actor gate、session lease、提交方式等真实 I/O 差异应保留，不能把两宿主锁实现强行合并。

### 5.4 执行 claim 没有完整贯穿 task 写权限，需作为下一项专项审计

源码中 `agent/subagent_batch_coordinator.go:1992–2016` 捕获 claim token 并用于 heartbeat，但后续 task lifecycle/result helper 没有接收这一原始 claim。`recordTaskEvent` 在 `:2330` 使用 task version=-1；`prepareTaskResult` 在 `:2469–2494` 重读 batch/task，取得当前 task version。`subagentbatch/sqlite_store.go:1263–1303` 的结果 API/事务校验 batch 非终态与 task version，不校验调用者捕获的 owner/token。

现有 batch terminal fence 和 task 结果事务是有价值的保护，不能说这里“完全无并发控制”。需要补充的问题是：**某个仍存活的旧 worker 能否通过 fresh task version 获得新 claim 的写资格？** 本次只确认接口与调用链缺少原始 claim 参数，没有做接管后旧 worker 写结果的动态复现，不把它算入五个已复现反例。

正确治理方向是将不可变 execution claim 贯穿 task binding、progress、park、result、finalize，并在持久化事务内检查；不能仅在 heartbeat 上使用 fence，也不能用获取“当前版本号”代替所有权证明。

## 6. 架构门禁：有建设，但还不是完整防线

严格模式运行失败，超过基线的有六类：

| 规则 | 当前 | 基线 |
| --- | ---: | ---: |
| A2：字符串前缀义务分派 | 25 | 22 |
| A3：跨包状态比较 | 107 | 82 |
| A5：SQL 状态写点 | 15 | 10 |
| A7：控制面依赖方向 | 13 | 6 |
| A8：无引用未导出函数 | 2 | 0 |
| A9：无类型字符串常量 | 474 | 463 |

这些是扫描规则的代理指标，**不等于六类业务缺陷全部已证明**。例如迁移 SQL 会被状态写规则计入，合法 classifier 比较也会触发跨包统计；不能为追求数字删除正确协议。输出中的“251 项”也不是本审计发现了 251 个架构 bug。

门禁的两处实际盲点：

1. `internal/architecture/corpus_test.go:37–46` 不扫描 `chat`、`toolbroker`、`cmd/aicli/commands`、`internal/api/runtimeapi`；`.github/workflows/arch-invariants.yml:20–46` 的路径触发也未覆盖这些宿主。最容易漂移的跨层策略恰好没有纳入完整范围。
2. 基线“只能下降”目前主要依赖评审约定。`gate_test.go:261–291` 可以按当前扫描重建基线；已读 workflow 没有和 PR base 对比、禁止提高预算的步骤。同一变更提高 baseline 可能让 strict 相对新基线通过。

**建议：** 扩展协调相关宿主范围；把基线单调约束变成 CI 事实；对少数必要例外做有理由、有责任人的精确豁免。优先治理语义风险，不要直接提高全部预算，也不要将所有字符串强行变成 enum。

## 7. 验证结果与证据边界

### 7.1 既有测试通过

在 `backend` 下运行，Go `go1.27.1 windows/amd64`：

```bash
GOMAXPROCS=2 go test -p 1 -vet=off \
  ./internal/subagentbatch ./internal/supervision \
  ./internal/agent ./internal/toolbroker -count=1 -timeout=180s
```

| 包 | 结果 | 最后一次耗时 |
| --- | --- | ---: |
| subagentbatch | PASS | 9.877s |
| supervision | PASS | 7.036s |
| agent | PASS | 35.685s |
| toolbroker | PASS | 47.965s |

这是对应包的测试结果，不是整个仓库、CLI/API 集成或真实多进程故障验证。未运行 race detector；命令显式关闭 vet，不应声称通过 vet。

### 7.2 额外不变量探针复现五个反例

未修改正式包：通过 `go -overlay` 将临时测试映射为 supervision 包的一份附加 `_test.go`。本机材料位于 `.tmp/agents-architecture-audit-20261212/`，不属于正式提交：

- `protocol_probe_test.go`：探针源码；
- `overlay.json`：Go overlay 映射；
- `probe-results.txt`：原始失败要点记录。

```bash
GOMAXPROCS=2 go test \
  -overlay=../.tmp/agents-architecture-audit-20261212/overlay.json \
  -p 1 -vet=off ./internal/supervision \
  -run '^TestArchitectureAudit' -count=1 -v -timeout=90s
```

五个测试均在期待的不变量断言处失败，没有编译或初始化失败：

| 探针 | 观察值 |
| --- | --- |
| ProgressCASPreservesNewerProgress | 新 seq=9 被旧快照覆盖成 1，时间回退 1 分钟，CAS 仍成功 |
| ReplayedProgressDoesNotRefreshClock | 旧 seq=2 不改变当前 seq=9，却将进度时间向前刷新 1 分钟 |
| TerminalFailureLeavesNoMissingIntent | 返回编码错误，但 run=succeeded，outbox=0 |
| CompletionUsesDurableWinner | run=failed，outbox=succeeded |
| OldSessionProjectionDoesNotCloseNewRun | 旧事件令新 attempt=2/fence=2 的 run=succeeded |

它们证明三个相关协议领域的反例，不等于五起线上故障。特别是不可编码 payload 是确定性故障注入，服务级旧事件测试也不等于已验证宿主必然会投递该乱序。

### 7.3 严格架构测试失败

```bash
GOMAXPROCS=2 go test -p 1 -vet=off ./internal/architecture \
  -run TestArchitectureInvariants -count=1 -v -args -arch-strict
```

结果为上文六类越线。审计没有重写 baseline 或 generated debt register。

### 7.4 尚未动态验证的边界

- clear 与新 park 的确定性交错；lease 获取与新 epoch 追加的交错；
- 实际 checkpoint 跳过/失败后，消费回执已写入时的进程退出恢复；
- 真实 CLI/API 下旧 terminal 事件遇到 session reuse；
- execution claim 接管后旧 worker 写 task/result；
- HTTP、actor、store 的真实多进程崩溃恢复。

这些应成为后续回归清单，不能把源码推导写成“线上已复现”。

## 8. 应保留的设计，不要在治理中误删

1. **单行父 turn 权威。** 旧 `parked_turn_states` 已在迁移中删除；不是两张仍同时有效的生命周期事实表。本次问题是遗留写行为没有一起消除，不是要求重建 shadow 表。
2. **派生统一读模型。** `ExecutionRecord` 统一不同执行域的阅读方式，不争夺写入权威。其设计应保留，位置和接口权限可以逐步调整。
3. **严格 join / fail-closed 完成门禁。** unknown、缺失、读取失败不等于成功。异常可以返回父 agent 作决策，但不应伪造 child 已完成或父 turn 成功。
4. **accepted、consumed、done、attention、attempt 分离。** 通知 ACK、一次展示、一次 run end 不能替代结果消费；attention 也不应收费为一次 settlement 或刷新执行进度。
5. **固定结果分段身份与正文验证。** session/turn/episode/parkedAt/epoch/cohort、当前追加边界、完整正文证明都是必要保护，应修正上游提交/捕获，而非削弱校验。
6. **取消 intent 与执行收尾分离。** session 被关闭、请求被持久接受不等于 worker unwind。task result capsule 与 terminal status 的事务提交也应保留。
7. **不同并发约束的独立意义。** batch 内并发、全局容量、写路径互斥、durable execution owner、actor admission 不是同一把 semaphore 的重复实现。
8. **完整历史与压缩 prompt 视图分离。** 二者不是争夺权威的双持久化历史；不要为减少对象数而合并。
9. **Team 独立执行模型。** task graph、lease、mailbox、summary 有其领域所有权；Team terminal 与 summary ready 不应压成同一成功状态。
10. **公平扫描与预算去重。** sweep cursor 不应被当成执行进展；delivery receipt 不应因扫描或普通 run end 被重复收费。

## 9. 分阶段收敛建议与验收

### 阶段一：修写入与提交不变量，不先搬包

优先处理 4.1–4.6：

- 删除 clear 的同表二次无条件写；lease 返回捕获的不可变身份。
- 分离真实历史 commit 与 best-effort observer。
- 进度事件条件写入、消除全行 CAS 覆盖新进度。
- terminal 与 outbox intent 原子化，所有后续动作采用 durable winner。
- 完成命令绑定具体 execution generation；projection 不再按 session 关闭活跃 run。

**验收：** 五个探针改为正式回归并全部通过；新增 clear/repark、lease/append 的确定性交错测试；覆盖 checkpoint 跳过、提交失败、终态已写但通知未写、旧事件重放等失败点。不能用测试重试、忽略 error 或放宽期望让它们变绿。

### 阶段二：收窄命令与能力，统一宿主策略

- 明确 `Park / ObligationsChanged / ResumeAccepted / ResultsPersisted / RunEnded` 的身份、幂等键及失败语义。
- 由现有事实所有者校验相应转换，不新增一个平行“总协调器状态”。
- 每个宿主只有一处 TurnResumeHost 生产装配；共享策略测试，保留宿主特有 admission/lease I/O。
- execution claim 贯穿 task 写入；构造阶段检查强 capability，兼容层不能静默降级安全保证。

**验收：** CLI/API 同一套输入场景得出同一业务决策：busy、accepted-but-mark-failed、partial、unknown、exhausted、restart、same-session followup。旧 mutation 在迁移后确实无生产调用并删除，而不只是新增 façade。

### 阶段三：按职责减重 Loop 和 Coordinator

Loop 可按下面的独立职责逐步抽出：

- 请求装配：context、preflight、provider/cache 参数；
- 工具执行协议：普通、批准后重放、并行路径共享阶段/结果语义；
- 结果提交：历史 commit 与 receipt；
- turn 协调：run-ended 事实交给协调服务，历史账本 repair 移出单次 ReAct 内核。

Coordinator 保留执行调度与领域所有权，通用父 turn 协议通过窄 port 访问。不要把 `loop.go` 机械切成十几个 `loop_*.go` 就宣布重构完成，也不要用一个更大的 `AgentManager` 同时接管所有状态。

**验收：** 改一种 turn 生命周期语义不再需要同时修改 loop、broker、多处 CLI 和 API 分支；关键写命令具有明确单一所有者；删除被取代的旧路径；既有权限/取消/完整结果与 prompt 语义不回退。

### 可并行推进：补齐架构棘轮

- 将协调相关的 `chat`、`toolbroker`、CLI/API 入口纳入扫描和 workflow 触发。
- 对 PR base 校验 baseline 预算不得增加；必要结构性例外显式评审。
- 用职责边界、权威写者、兼容入口数量和协议回归衡量治理，而非把总文件数和净删行数当唯一 KPI。

## 10. 最终建议

**停止以“再加一个恢复入口/标志”作为默认修法。先闭合当前协议，再让现有多个入口收敛。**

项目已经有可利用的架构资产：严格 join、单行 turn 账本、结果身份、取消 intent、事务结果胶囊与大量测试。当前最昂贵的不是 412 个文件，而是同一个完成/恢复条件需要跨多层共同维护，且个别层拿不到足够强的提交或执行身份凭证。

因此，建议定性为：**执行主干仍可维护，控制面进入明显的边界漂移阶段，局部正确性协议需要优先止损。采取增量收敛，不进行大一统重写。**
