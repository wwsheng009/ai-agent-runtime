# M01–M06 离线验证：工作区回执、只读诊断、项目摘要、近期交接、工具策略与回合投影

2026-12-27，M01–M04 基于 `98ce0510`，M05 复验基于 `feead71a`，M06 复验基于当前工作区，均含工作区未提交改动。Windows/amd64，Go 1.27.1，SQLite schema v34。对应[优化方案](../../plan/ai-memory-optimization-plan-20261227.md) §4。仅使用临时库、合成记录、模拟抽取器与本地模拟 Provider；未部署，未回放真实积压，未调用真实模型。以下结果不能用来判断旧实例是否已经修复或历史回执能否安全恢复。

## 复现与结果

- **M01 工作区隔离**：[双工作区测试](../../../backend/internal/memoryruntime/capture_route_test.go)让 B 先扫描，队头有 34 份 A 的回执、33 份 B 的子 Agent 回执，另有不同用户样本。领取上限为 1 时，B 仍取得本工作区主会话回执；抽查 A 与子 Agent 的完整回执未变。切换子 Agent 策略后可重新处理。两套会话管理器用独立 SQLite 连接并发扫描同一会话库，每个工作区 4 个不同会话、相同 `turn_id`，5 次测试均各建 4 个 Job，回执无重试。另测身份缺失、代次、清理和错误哈希；坏范围只标记一次 `canonical_review`，不生成 digest。
- **M01 交接重启**：[强杀恢复](../../../backend/internal/memoryruntime/e2e_sqlite_test.go)在项目事务提交、会话确认之前停止子进程。重启预览为 `ack_pending=1, no_job=0`，重放保留原 digest 与 Job ID，只抽取一次、产生一个候选，再次启动不重复处理。
- **M02 只读诊断**：`/memory status`、`/memory jobs backlog`、本地 Web 和 Runtime API 覆盖延期且无 Job、缺失库等场景。已物化、失败、零候选、排除、重复确认和分页截断在运行时测试中核对。缺会话库时 `receipts=null`；缺项目库时仍可展示回执状态，`outcomes_available=false` 时不能把关联计数解释为 0。Job 按状态分别取最新，回执先取最老未物化、再取最新已物化；两者不可相加。晋升按项目留存事件去重，不是回执窗口的转化数。检查读取前后回执一致、缺失文件未被创建、只读连接拒绝写入；jsdom 验证部分、失败和关闭状态不会展示旧计数。
- **M03 摘要选材**：[3,000 条固定排序样本](../../../backend/internal/memoryruntime/consolidation_inputs_test.go)中公共列表请求 256 仍只返回前 200 条。M03 初测后台取得 323 条，入选 23 条，估算 387/400 tokens。M04 取消焦点会话保留位后，后台取得 322 条，入选 23 条，估算 386/400 tokens。第 201 位已确认偏好、257 位已确认纠正、2,500 位复用决策仍入选；第 2,601 位仅因焦点会话入选的记录退出摘要，显式按会话取数仍能查到。14 个边界样本均不入摘要，包括私密、跨租户、时效不符、遗忘和清理来源；其中手动和置顶条目只参与冲突处理。
- **M03 晋升与并发**：401 个候选中前 200 个均低置信度。首轮扫描 400 个、晋升第 201 个；新建合并器后从成功 Job 的游标续扫 1 个、晋升第 401 个。冲突胜出记录因建立替代关系更新版本后会重新取数；生成期间发生外部编辑则拒绝提交，仍有效的旧摘要保留。另复现了仅新增遗忘抑制、来源版本未变时旧摘要仍通过读取校验的问题；修复后晋升、编译和读取都检查项目边界、清理栅栏和抑制。

## M04：稳定约束和按需交接

- **跨会话**：[A/B/C 用例](../../../backend/internal/memoryruntime/handoff_test.go)通过真实 SQLite、模拟摘要器和 `contextmgr.Build` 检查两个记忆块。A 的 Core 候选审核前不可见，激活后保留。B 连续加入 6 个窗口，合计 7 次 `session_end` 强制合并只调用 1 次摘要器，revision 保持 1。C 切回 A 时没有 B 的交接；明确续做或匹配 B 时，稳定块不变，动态块只包含第 6 步。短追问优先沿用最近一个有效用户话题，不把更早的话题拼进匹配条件。
- **摘要复用**：[使用次数改变顺序](../../../backend/internal/memoryruntime/summary_reuse_test.go)但未改变入选集合时，按上次实际生成顺序复核指纹，不增加 revision。预算、模型设置、来源版本或内容改变仍须重新判断；不能靠重排复用旧内容。旧版混入临时来源的 Core 和摘要在读取时整体跳过，不尝试从生成文本中删除个别句子。
- **来源和时效**：[交接选择](../../../backend/internal/memorystore/v2_handoff_test.go)只使用可见且有效的项目条目，不直接拼接原始窗口。按原始进展时间计算 7 天有效期；迟到的汇总不能覆盖更新的进展或重置期限。已结束或取消的任务、已改变的窗口、与稳定内容共享证据的交接，以及关联已纠正或遗忘来源的窗口不能重新注入。相同任务、会话 ID 不能跨租户或项目读取。
- **预算与空结果**：[总预算回归](../../../backend/internal/memorystore/v2_budget_test.go)复现了两条动态记录分别可容纳、合计却达到 94/93 tokens 的问题。修复后保留 Core 和续做交接，剔除超额召回；分类上限和条数上限仍生效。空目标不再用最近记录填充；[上下文可用预算为零](../../../backend/internal/contextmgr/project_memory_v2_test.go)时不调用 V2 或旧选择器。此处验证选择器估算值，不代表最终序列化请求的精确 token 数。

局限：交接是现有条目的只读投影，每个补充查询分支至多取 16 条，最多复核 8 个候选，最终取 0 或 1 条；可能遗漏位于短名单之外的进展。主题匹配为词法判断，跨记录去重依赖同一会话代次的共享回合或消息 ID，不证明无来源关联的改写也能被识别。本轮未改变工具授权、历史消息回放或会话快照策略。

## 10 万条热读对照

[基准](../../../backend/internal/memorystore/v2_consolidation_inputs_test.go)在 AMD Ryzen 7 5800H 上使用一个临时项目，10% 决策，无并发写入，每项预热后测 10 次。计时只含存储层读取，不含建库、摘要生成或完整请求。

| 操作 | ms/op | 返回记录或核验来源/op | SQLite VM 步/op | FULLSCAN_STEP/op | busy 等待 ns/op |
|---|---:|---:|---:|---:|---:|
| 公共最近页 `recent` | 2.684 | 200 | 11,882 | 0 | 0 |
| 后台多集合 `multi` | 15.579 | 474 | 89,935 | 0 | 0 |
| 请求侧摘要校验 `request_gate` | 0.743 | 24 | 1,947 | 0 | 0 |

上表为 M03 初测。M04 复验在同样的基础语料中额外加入 1 条有效待办。`resume` 在新会话发出“继续”，任务 ID 不匹配，关闭 trace，实际调用 `SelectForInjectV2`，返回 24 个摘要来源 ID 和 1 条动态交接。该项包含 `request_gate`，两者不能相加。

| M04 操作 | ms/op | 返回记录或核验来源/op | SQLite VM 步/op | FULLSCAN_STEP/op | busy 等待 ns/op |
|---|---:|---:|---:|---:|---:|
| 公共最近页 `recent` | 3.032 | 200 | 11,882 | 0 | 0 |
| 后台多集合 `multi` | 22.474 | 474 | 103,067 | 0 | 0 |
| 请求侧摘要校验 `request_gate` | 1.779 | 24 | 3,507 | 0 | 0 |
| 续做选择 `resume` | 5.230 | 25 | 5,516 | 0 | 0 |

后台取数较公共最近页更慢，没有将这项查询移到请求侧。`FULLSCAN_STEP` 不统计索引范围遍历，返回行数也不是实际访问行数。零 busy 只说明此无竞争样本未触发等待，不代表并发写入时零锁等待。回执路由依赖会话元数据，按规范路径在 Go 层过滤后才计入页大小；其他工作区或策略排除项很多时，扫描量仍可能超过页大小。跨库诊断不是原子快照。

## M05：工具定义与实际执行

[请求与执行矩阵](../../../backend/internal/agent/memory_tool_surface_test.go)使用真实工具管理器、临时 SQLite 库和本地 OpenAI 兼容 HTTP 服务。服务不管是否收到定义都返回 `memory_search` 和 `memory_read` 调用。测试检查首次请求、下一次请求的工具名以及本次两条工具结果，不把前一回合的成功记录算作本次成功。

| 当前策略 | 请求携带的记忆工具 | 本次搜索、读取 |
|---|---|---|
| 渲染并解析仓库 `default`、`solo`、`minimal` 模板 | 无 | 均拒绝 |
| 显式允许两项，但拒绝 `memory_*` | 无 | 均拒绝 |
| 仅允许搜索、读取 | 仅这两项 | 两次均返回合成事实 |
| `disable_tools`，分别搭配空白名单和允许读取的策略 | 保留已注册目录或缓存中的两项，`tool_choice=none` | 均拒绝 |

每组使用同一 Agent 切到相反的执行策略再切回，随后用新 Agent、已有历史、旧冻结目录和回合 pin 走 `ContinueWithSession`。这是策略切换和恢复路径测试，不是重新启动 CLI 或服务端的端到端测试。另测显式空回合白名单、`off`、`shadow`、关闭工具开关，以及关闭工具后仍可注入置顶事实。未改 Profile 模板或用户配置。

复验时曾在允许读取的策略下复现：模型忽略 `tool_choice=none` 后，搜索返回了合成事实。现在调度前独立检查 `disable_tools`，不再只依靠宿主构造的空白名单。已批准调用重放也检查当前开关。计划文件路径授权不授予记忆写权限。

### 如何读状态

- `/memory status` 的 `config`、`registered`、`policy_allowed` 和 `blocked` 描述当前配置、实例和策略；`last_request` 是本实例该会话最近一次模型请求，不能用当前策略倒推当时的授权。`from_snapshot`、`filtered` 和 `disable_tools` 可解释缓存裁剪或保留定义的情况。
- `prepared` 来自 Agent 组装结果，`serialized` 只从成功编码的工具字段取名。`unknown`（JSON `null`）表示没有观测，`none`（`[]`）表示确认为空。[编码测试](../../../backend/internal/llm/http_debug_test.go)覆盖 OpenAI、Codex、Anthropic、Gemini 工具格式及旧式 `functions`，无需开启完整请求日志。编码成功不代表服务端收到、模型使用或工具执行成功。
- [Runtime API](../../../backend/internal/api/runtimeapi/memory_handlers_test.go) 的 `GET /api/runtime/memory/status?session_id=…` 仅向管理员返回匹配工作区的活跃会话 `memory_tool_surface`。不指定会话时只能观察配置工作区的实例注册；不为诊断启动会话。该观测不持久化，不含提示、参数、工具结果或记忆正文，不能追溯旧审计中的 5 份请求。

## M06：按回合投影与最终请求

[context manager 回归](../../../backend/internal/contextmgr/project_memory_v2_test.go)验证同一 `TurnID` 的稳定/动态记忆块只选择一次；变更 `TurnID` 后旧块被移除并从选择器重建；JSON 序列化恢复后 `memory_sources` 不能通过类型校验，Resume 会重新选择。Core 的 synthetic ID 与摘要/普通来源 ID 分开，摘要来源在最终稳定块中仍计为普通已发送来源。

[持久化过滤](../../../backend/internal/agent/system_reminder_test.go)验证 `DurableMessagesForPersist` 不保存 `project_memory` / `project_memory_recall` 请求投影。这样 canonical session history 只保留对话事实和必要的持久上下文，跨回合、Resume 或 compaction 不会把旧记忆块当作新选择结果带回。

[最终 wire 复验](../../../backend/internal/llm/project_memory_wire_test.go)验证 Provider 边界再次检查来源；来源失效时删除整个投影块，最终 JSON 不含旧正文，且 `sent` 只由成功序列化的请求产生。HTTP 集成测试 [memory_tool_surface_test.go](../../../backend/internal/agent/memory_tool_surface_test.go) 使用本地 OpenAI-compatible Provider 捕获 20 次工具续请求和终局请求，逐请求核对稳定记忆块恰为 1 组；第二个逻辑回合只有 1 组，session canonical history 中为 0 个记忆投影。

M06 定向复验命令（在 `backend/`）：

```bash
AICLI_MEMORY_LIVE=0 GOMAXPROCS=2 GOMEMLIMIT=1500MiB go test -p 1 ./internal/llm ./internal/agent ./internal/contextmgr ./internal/compactruntime -run 'Test.*(Memory|ProjectMemory|Checkpoint|Citation|TurnCapture)' -count=1 -timeout=8m
```

结果：四个包均通过。此前一次并行运行受本机 Go build cache 中间文件缺失影响，低并发重跑后通过；该次失败没有作为代码回归结论。

## 复验命令

在 `backend/` 执行。M05 的 8 个包全量与 3 个包定向测试均通过；M06 的 `llm`、`agent`、`contextmgr`、`compactruntime` 四个包在低并发下全量通过。补齐已批准调用重放检查后，再次运行 `./internal/agent` 全量测试通过。追加定向回归时 CLI 编译器内存不足；限制并发和 Go 内存预算后，API、CLI、Chat 三包复跑通过。

```bash
export AICLI_MEMORY_LIVE=0
go test -p 3 ./internal/agent ./internal/chat ./internal/llm ./internal/policy ./internal/profileinput ./internal/tools ./internal/toolregistry ./internal/runtimehost -count=1 -timeout=5m
go test -p 2 ./internal/api/runtimeapi ./cmd/aicli/commands ./internal/toolkit/tools -run 'Test.*(Memory|ToolSurface|ProfileToolPolicy|DisableTools|ParallelTool|ToolPolicyAllowlist|ToolExecutionPolicy)' -count=1 -timeout=5m
GOMAXPROCS=2 GOMEMLIMIT=1700MiB go test -p 1 ./internal/api/runtimeapi ./cmd/aicli/commands ./internal/chat -run 'Test.*(MemoryTool|MemoryAPIStatusScopesLiveToolEvidence|ProfileToolPolicy|DisableTools|ApprovedTool|ApprovalResume|ApproveToolDecision)' -count=1 -timeout=3m
```

M04 复跑 8 个包全量、6 个包定向和基准均通过。此前 M01–M03 的并发重复测试和 Web 检查保留下列复验命令；Web 脚本使用已有的 `frontend/node_modules/jsdom`（Node 24.14.0、jsdom 26.1.0），不等同于真实浏览器验收。

```bash
export AICLI_MEMORY_LIVE=0
go test -p 2 ./internal/memorystore ./internal/memoryruntime ./internal/memoryassembly ./internal/memorypolicy ./internal/contextmgr ./internal/memoryeval ./internal/runtimehost ./internal/sqliteutil -count=1 -timeout=5m
go test -p 2 ./cmd/aicli/commands ./internal/agent ./internal/toolkit/tools ./internal/api/runtimeapi ./internal/chat ./internal/compactruntime -run 'Test.*(Memory|TurnCapture|Citation|CaptureReceipt)' -count=1 -timeout=5m
go test -p 2 ./internal/memoryruntime ./internal/memorystore ./internal/contextmgr -run 'Test(ProjectBriefAndRecentHandoff|Handoff|ConsolidatorSummaryReuseAfterUsage|SelectForInjectV2Handoff|SelectForInjectV2Category|SelectForInjectV2ExplicitZero|ProjectMemorySkipsSelector|MemoryRecallQuery)' -count=3 -timeout=3m
go test ./internal/memoryruntime -run '^TestCaptureReceiptConcurrentWorkspaceSweeps$' -count=5 -timeout=2m
go test ./internal/memorystore -run '^$' -bench '^BenchmarkConsolidationInputs100K$' -benchtime=10x -count=1 -timeout=5m
node --check cmd/aicli/commands/web/js/memory.js
node scripts/verify-micro-web-memory-diagnostics.mjs
node scripts/verify-micro-web-memory-config.mjs
```
