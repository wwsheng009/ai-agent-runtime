# 主 Agent 请求阶段路由实施方案（按会话 LLM 请求计数切换 Provider/Model/Reasoning Effort）

> 初稿：2026-12-27；审查后修订：2026-12-28
> 状态：**修订稿，待复核，未实施**。§8 为施工顺序，§9 为待执行验收，非测试结果。
> 首版范围：经 SessionActor 执行、具备持久会话上下文的主对话 ReAct 请求；各入口边界见 §5.6
> 首版入口：仅配置文件 `aicli.main_agent.request_phases`；TUI 切换命令列入后续阶段
> 关联文档：
> - `docs/analysis/main-agent-dynamic-provider-model-switching.md`（主 Agent 动态路由可行性分析）
> - `docs/plan/main-agent-dynamic-provider-model-switching-plan-20260921.md`（难度驱动主 Agent 路由实施方案）
> - `docs/plan/session-scoped-agent-routing-management-plan-20260922.md`（会话级路由覆盖与 `/routing` 命令面）
> - `docs/plan/task-difficulty-model-routing-plan.md`（既有难度路由主设计）

---

## 0. 已确认决策

| 决策项 | 结论 | 说明 |
| --- | --- | --- |
| “请求”口径 | **主 Agent 逻辑 dispatch** | Loop 完成预检并决定提交给 LLM Runtime 时计 1 次；不以网络写出或成功响应为准，内部重试不重复计数（§2.1） |
| 计数作用域 | **按会话** | 计数保存在会话上下文；新会话重置；恢复会话继续累计（见 §2.3） |
| 切换时机 | **允许 turn 中途切换** | 阈值跨过时，下一次逻辑 LLM 请求立即使用新阶段，不等待下一个用户 turn |
| 第一阶段入口 | **仅配置文件** | 策略定义与总开关都在 `aicli.main_agent.request_phases`；不做 TUI 编辑面板、不做 HTTP/前端配置 |
| 开关与 TUI 命令 | 预留会话级开关；例如后续 `/request-phases on\|off` | 用户可用开关决定当前会话是否采用策略；首版先用配置文件 `enabled`，命令列入 Phase 3（§6） |
| 与既有难度路由关系 | **与 `aicli.main_agent.routing` 互斥** | 两者都是主 Agent 动态 route 来源，v1 不同时生效：全局双开配置校验报错；会话/工作区显式启用难度路由时优先级更高并跳过阶段策略（§4.4、§5.4） |
| 路由来源 | **保留原始意图** | Web 补齐的默认值是基线；显式指定任一路由字段才锁定该 run。仅在首版适用且策略开启时执行新增仲裁（§5.4） |
| 阶段生效点 | **压缩决策前准备，dispatch 时提交** | 按实际目标绑定预算、压缩进度及参数降级记忆；命中不可用阶段而回退的 dispatch 也计数（§5.3、§5.5） |
| “xx 次”的配置语义 | 统一使用 1-based 的 `from_request` | “前 20 次用 A、第 21 次起用 B” 写成 `from_request: 1` + `from_request: 21`；避免“之前/之后”边界歧义（§2.2、§4.1） |

---

## 1. 目标、非目标与不变量

### 1.1 目标

| 编号 | 目标 | 验收锚点 |
| --- | --- | --- |
| G1 | 主 Agent 主会话的 provider/model/reasoning_effort 由会话级逻辑 LLM 请求计数按阶段切换 | §9.2 E2E-1 / E2E-2 |
| G2 | 计数按会话持久化：新会话从 0 开始，resume 续接，compaction/turn 边界不清零 | §9.1 / §9.2 E2E-4 / E2E-7 |
| G3 | turn 中途切换，压缩、preflight、实际模型参数同源 | §9.2 E2E-2 / E2E-3 / E2E-15 / E2E-16 / E2E-26 |
| G4 | 与子 Agent/Team 辅助运行隔离；关闭时请求行为不变 | §9.2 E2E-5 / E2E-11 / E2E-22 |
| G5 | 配置互斥、路由来源可验证，阶段与实际执行结果能在分析库对齐 | §7、§9.2 E2E-13 / E2E-17 / E2E-19 / E2E-23 / E2E-25 |

### 1.2 非目标（v1）

1. **不做 TUI 策略编辑/面板/配置写入**。首版只能编辑配置文件；TUI 仅预留后续开关命令设计（§6）。
2. **不改子 Agent/Team 路由**：`aicli.subagents.routing` / `aicli.teams.routing` 的解析、调度、审计均不变。
3. **不做工作区/会话级阶段定义覆盖**：阶段列表只来自全局配置；后续若需要，可再引入会话覆盖层。
4. **不做跨会话/全局请求配额**：不做按用户/工作区/天维度的计数或限流；这需要独立持久账本，不属于本策略。
5. **不在 v1 做模型候选链与健康门禁**：阶段 route 不做 `availability` / `prompt_cache` / `candidates` 选择；主选不可用时按 §5.5 回退，后续可复用 `modelrouting` 的解析能力。
6. **不做与难度预测的混合编排**：v1 两套动态策略互斥；混合模式需单独设计优先级与防振荡规则。
7. **不改变 `/model`、`/provider`、`/reasoning_effort` 的既有持久化语义**：策略生效期间它们是会话 baseline；策略关闭后继续按既有行为生效。

### 1.3 不变量

| 编号 | 不变量 | 说明 |
| --- | --- | --- |
| INV-1 | **关闭即请求路径零变化** | nil/disabled 时不读写阶段计数、不改既有路由仲裁、不发阶段事件或附加字段。显式清空历史是生命周期操作，仍须删除已有计数键（§5.7） |
| INV-2 | **会话与运行双重隔离** | 仅 base session 的正常主对话 run 参与；子会话、Team worker、绑定任务、最终摘要等不参与，即使复用主会话 ID |
| INV-3 | **route 三字段整体应用** | 每个阶段把 `provider` / `model` / `reasoning_effort` 作为一组快照应用；禁止只换 provider 却保留旧 model 的跨 provider 错配 |
| INV-4 | **请求边界才切换** | 仅在发出下一次逻辑 LLM 请求之前应用新 route；不修改已发送消息/历史，不在一次请求中途改字段；同一请求内部的 LLM runtime 重试仍属同一请求 |
| INV-5 | **计数单调、不随压缩重置** | 会话内计数只增不减（除 `/clear` 或新会话 ID）；压缩、turn 结束、rewind、resume 不清零；持久化失败不阻断本轮请求 |
| INV-6 | **策略解析确定性** | 相同的配置与计数必得同一个阶段；配置校验 fail-fast；阶段列表按 `from_request` 严格升序且第一段为 1 |
| INV-7 | **显式覆盖优先** | 在新增仲裁范围内，显式路由 > 生效的难度路由 > 阶段 > 基线；`RunRouteOverride` 非 nil 或解析后字段非空不是显式意图的证据 |
| INV-8 | **核心快照吸收** | 配置快照克隆、loop 深拷贝必须保留新字段；漏拷不得导致静默 “配置看起来生效但运行期不生效”（§5.6） |
| INV-9 | **实际模型同源** | 每个逻辑请求只用一个已解析的路由快照；压缩桶、能力、预算、降级记忆按实际 provider/model 取值，不按命中但未应用的阶段取值 |

---

## 2. 术语与计数语义

### 2.1 什么算一次“请求”

**计数单位：适用 run 的一次逻辑 dispatch**。Loop 完成自身校验、压缩、preflight 和可能提前退出的等待，决定把本请求交给 `LLMRuntime.Call` 时，在 `llm.request.started` 前提交一次。`Completed` 表示**已提交数**，不是成功数、`think()` 进入次数、step 号、HTTP 次数或计费请求数。事件是否有订阅者不影响计数。

| 场景 | 是否计数 | 依据 / 说明 |
| --- | --- | --- |
| 主对话一次 dispatch（含 provider 不可用而回退后提交） | ✅ 计 1 | 一个 `llm_request_id`、一次 started、一次或多次 `callModel()`，只提交一次 |
| LLM runtime 内部 transport retry / provider 重试 | ❌ 不重复计数 | 仍是同一次逻辑请求（同一 `llm_request_id`） |
| 同一 `think()` 内参数降级重试（`downgradeUnsupportedProviderRequest`）与截断预算升级重采样 | ❌ 不重复计数 | 属于同一逻辑请求的重试路径，不是下一次请求；计数器不在 `callModel` 内递增 |
| 提交后 Runtime 参数校验、provider 查找失败，或调用报错、超时、取消 | ✅ 计 1 | `llm/runtime.go:622-665` 在 dispatch 后仍可拒绝请求，即使没有网络写出也不回滚 |
| 提交前退出（构建、Loop 校验、压缩、preflight、等待被取消等） | ❌ 不计 | 即使已生成 `llm_request_id` 或准备好路由，也不消费序号 |
| 工具调用后的下一 step `think()`、malformed/ reasoning-only 恢复后的新 `think()`、meta-only 上报后的续轮 `think()` | ✅ 各计 1 | 每次都是新的逻辑请求（新的 `llm_request_id`）；对应 §5.5 的 turn 中途切换 |
| 上下文压缩、历史摘要（mid-turn / pre-turn / session auto-compact）触发的 LLM 调用 | ❌ 不计 | 属于辅助调用，不经过主 `think()` 的逻辑请求计数点；也不应推动阶段切换 |
| 子 Agent、Team teammate、memory extraction / dream / rollup、标题生成等辅助模型调用 | ❌ 不计 | 不属于主 Agent 主会话的请求；也不应改变主会话计数 |
| 关闭、范围外、显式锁定、难度路由优先或无计数读写能力 | ❌ 不计 | 按 §5.4–§5.6 跳过整个 run；不同于仅回退路由的 dispatch |

**唯一提交点**：`agent/loop.go` 中 `guardMemoryRequest` 后、started 前（当前 `:3349`），在重试闭包外更新会话内存并冻结事件字段。写回上下文不等于 SQLite 已提交（§5.7）。

### 2.2 阶段判定公式

配置中的 `from_request` 是 1-based 的请求序号：

- 未饱和时，下一次序号 `k` 等于已提交数 `c` 加 1；
- 取满足 `phase.from_request <= k` 的、`from_request` 最大的阶段；
- 第 1 次请求必须落在首段（校验要求首段 `from_request == 1`）；
- 最后一段一直延续到会话结束。

```text
completed = 已计数的逻辑 LLM 请求数（从 0 开始）
next_request = MAX if completed >= MAX else completed + 1
phase = last phase where phase.from_request <= next_request
```

v1 统一 `MAX = 2_147_483_647`（`math.MaxInt32`）。先比较再加一；达到上限后序号与计数均饱和，继续命中末段，仍以独立的 `llm_request_id` 区分各次 dispatch。`from_request` 不得超过 MAX。

示例（“前 20 次用 A，第 21 次起用 B”）：

| 配置 | 请求 1..20 | 请求 21.. |
| --- | --- | --- |
| `from_request: 1` → A | A |  |
| `from_request: 21` → B |  | B |

> 不要写 `from_request: 20` 来表达“20 次之后”；那会让第 20 次请求就切到 B。文档和校验错误提示必须明确这一点。

### 2.3 会话计数生命周期

计数使用**会话级持久上下文**保存，键名建议为 `aicli.main_agent_request_count`，值结构：

```json
{"session_id":"session_20261227_xxx","completed":20}
```

| 事件 | 计数行为 | 说明 |
| --- | --- | --- |
| 新会话（新 session ID，含 `/new`、新开 `aicli chat`） | 从 0 开始 | 新会话没有该上下文键；即使 fork/复制了父上下文，也要靠 `session_id` 字段判定不继承 |
| 同会话 resume / load | 继续累计 | 读取已保存 `completed`；坏值按 0 并告警，fork 的 ID 不匹配按新会话处理 |
| 子会话 / fork 新 session ID | 从 0 开始 | 子 Agent 根本不接阶段配置；fork/分支即使复制了父 context，session ID 守卫会丢弃旧计数 |
| 同一会话内 compaction（自动/手动/语义压缩） | 保留 | 不使用 `historyguard.RequestProgress`（它会随压缩重置，见 §3.2） |
| turn 结束/下一 turn | 保留 | 不按 turn 重置 |
| `/clear`（当前会话清空历史） | **重置为 0** | 视为“新对话”语义；在 local `/clear` 与 `SessionManager.ClearHistory` 路径显式清除计数键（§5.7） |
| rewind / backtrack / checkpoint 恢复 | 保留 | 请求已真实发生，计数不应回退 |
| dispatch 后失败 | 已计入 | 继续按提交后的计数选阶段 |
| dispatch 前退出 | 不变 | 下次准备仍取同一 ordinal |

> 持久化说明：loop 通过既有 `historySessionContextWriter` 写会话上下文（与 `historyguard.RequestProgress` / prompt cache epoch 同一通道）。宿主在 turn 结束时保存 session metadata；进程在 turn 中途崩溃可能丢失该 turn 尚未落盘的计数（软一致性）。若要求崩溃级精确，可在后续增加逐请求持久化回调或 usage 账本对账（§10）。

---

## 3. 现有实现事实与复用点

> 以下均为当前工作区（2026-12-28）静态走查锚点；实施时以函数名为主，行号仅作定位参考。

### 3.1 已有可复用链路

| 事实 | 锚点 | 对本方案的用途 |
| --- | --- | --- |
| 每个请求动态从 `loop.config` 读取 provider/model/effort | `requestProvider()` / `requestModel()`：`backend/internal/agent/loop.go:569-591`；`requestPayload` 的 provider/model：`:3163-3176` | 三字段可由 per-run 配置驱动，但不会自动刷新模型关联状态（§5.3） |
| preflight / 上下文预算读取同一个 `loop.config` | `think()` 先构建 context budget 再调用 `enforcePromptPreflightWithTools`：`loop.go:2768-2866`；`preflight` 实现 `:7515` | 到 `think()` 入口时应已选定实际模型，只做幂等确认；更早的压缩决策也须使用同一目标 |
| 每 run 克隆 `LoopReActConfig` | `NewReActLoop`：`loop.go:446-456`；`MainAgentRouting` 深拷贝 `:455` | 新增 `MainAgentRequestPhases` 字段后同样需要深拷贝，保证 route 不污染宿主配置 |
| 主 Agent 现有动态 route 的落地范式 | `mainAgentRouteSnapshot.applyTo`：`backend/internal/agent/main_agent_route.go:110-118`；`beginTurnRoute/endTurnRoute`：`:258/:347`；`onStepBoundary`：`:388`；`applyPredictedDifficulty`：`:601` | 复用“快照整体写三字段 + run 结束还原”的结构；v1 与难度路由互斥，避免两套状态机互相覆盖 |
| 每个 run 的显式 route override | `chat.RunRouteOverride`：`backend/internal/chat/commands.go:67`；`cloneLoopConfigWithRouteOverride` / `cloneLoopConfigForRun`：`backend/internal/chat/actor.go:2974/3012` | 保留来源；`agent_chat_actor.go:167` 也会传入已解析的默认值，不能一律当成显式覆盖 |
| 会话上下文持久化 | `historySessionContextReader/Writer`：`loop.go:378-386`；`Session.SetContext/GetContext`：`backend/internal/chat/session.go:463/474`；`initRequestProgress` 用法：`loop.go:825-840` | 计数器沿用同一通道；`ProgressSession` 传入 loop（`loopRunOptions.ProgressSession`：`loop.go:350`，调用点 `:870`） |
| 主 Agent 配置与宿主接线 | `AICLIMainAgentConfig` / `AICLIMainAgentRoutingConfig`：`backend/internal/agentconfig/main_agent_routing.go:40-80`；`ValidateConfig`：`backend/internal/agentconfig/config.go:1715`；本地 `applyLocalChatMainAgentRouting`：`backend/cmd/aicli/commands/chat_actor_host.go:2761`（调用 `:1471`、`chat_actor_executor_deps.go:126`）；runtime API `applyAPISessionMainAgentRouting`：`backend/internal/api/runtimeapi/session_runtime_support.go:4820`（调用 `session_agent_build.go:238`） | 新配置字段沿用现有配置 sections、校验、快照和主/子会话隔离接线 |
| 配置快照克隆 | `cloneAICLIRoutingConfig`：`backend/internal/api/runtimeapi/handler.go:648`；主 Agent 分支 `:686-694`；`cloneMainAgentRoutingConfigForHandler`：`:763` | 必须把新字段纳入克隆，否则路由写入触发的快照重建会把阶段配置静默丢掉 |
| `/clear` 清理点 | local `applyStructuredClear`：`backend/cmd/aicli/commands/chat_command_unified_migration.go:36`；`SessionManager.ClearHistory`：`backend/internal/chat/manager.go:624`；HTTP `ClearSessionHistory`：`backend/internal/api/runtimeapi/handler.go:3979` | 无论开关状态，显式清空历史与删除已有计数键必须一起提交；不改变一般历史替换语义 |
| 事件契约封闭注册表 | `events/contract.go`；事件常量 `backend/internal/events/main_agent_routing.go`；observe 已知类型 `backend/internal/runtimeobserve/known_types.go` | 若新增事件类型必须同步登记；若复用 `main_agent.route_applied` 则需注意幂等键（§7.2） |
| TUI 命令与 actor 刷新（Phase 3） | `runtimeCommandRegistry`：`backend/cmd/aicli/commands/chat_runtime_command_registry.go:216+`；`refreshLocalRuntimeAfterSelection`：`chat_actor_host.go:1245`；`session_routing_handlers.go:434` 的 actor 失效范式 | 后续 `/request-phases` 开关命令按既有 `/routing` 模式做会话写入 + 下一 turn actor 重建 |

### 3.2 为什么不能直接复用现有计数/时机

| 候选机制 | 事实 | 结论 |
| --- | --- | --- |
| `historyguard.RequestProgress`（压缩进度计数器） | 按 `(provider, model)` 分桶（`backend/internal/historyguard/request_progress.go:17-80`），且压缩 `Reset` 时 `Count=0, Generation++`；`updateRequestProgress(true)` 会重置（`loop.go:842-852`、`:8043`） | ❌ 不能用作会话总请求数：换阶段 provider/model 后 `Get(new)` 从 0 开始，且 compaction 会清零 |
| `SessionMetadata.TotalTurns` | 实际被赋值为 canonical message count（`backend/internal/chat/sqlite_storage.go:1074`、`:1255` 等） | ❌ 不是用户 turn 数也不是 LLM 请求数 |
| `historyguard.CountUserTurnsSinceCompaction` | 只统计最近一次压缩后的 user 消息（`backend/internal/historyguard/active_turn.go:169`） | ❌ 压缩后失真，也不符合“请求按 LLM 请求”的口径 |
| 在 `onStepBoundary` 里统一处理 | `onStepBoundary` 有 `lastBoundaryStep == step` 去重（`main_agent_route.go:388-400`）；meta-only 上报与压缩恢复会 `step--` 复用同一个 step 号（`loop.go:1461`、`:2108-2115`） | ❌ 只能保证 step 粒度，不能保证“第 N+1 次逻辑请求精确切换”；须按 pending 请求准备、按 dispatch 提交 |
| 查询 `usage_requests` 分析库 | 属于宿主/分析库侧，异步汇聚，CLI 无账本场景不可用，且热路径查库引入耦合与延迟 | ❌ 不作为策略判定输入；可作为后续对账/审计源 |

### 3.3 需要避免的既有坑

1. **配置快照漏拷**：`cloneAICLIRoutingConfig` 手工拷贝 `AICLI.MainAgent.Routing`；新增 `RequestPhases` 漏拷会导致 runtime-server 热更新/路由写入后阶段配置消失（§5.6）。
2. **主会话内也有辅助 run**：`chat/actor.go:4124` 会在原 lead 会话执行 Team 最终摘要。只判断 `isBaseSession` 或 `DisableTools` 都不够。
3. **早于 `think()` 的压缩**：Actor `maybeAutoCompactSession` 在 `:4452` 先执行；Loop 又在 `:870` 绑定压缩进度、`:1297` 判断阈值、`:2071` 在工具后检查上下文。只改 `think()` 入口已太晚。
4. **参数记忆跨模型污染**：`loop.go:507-567` 读写 Loop 级不支持标记，`:2964` 附近还会影响并行工具参数；仅换三字段不能隔离。
5. **现有难度路由会改写基线**：`beginTurnRoute` 会应用 floor，`endTurnRoute` 无条件还原捕获值；不得先改道再捕获，或让两套 defer 交错覆盖。

---

## 4. 配置设计

### 4.1 YAML 结构

新增在 `aicli.main_agent` 下的独立配置节（与 `routing` 平级，不混入难度档位表）：

```yaml
aicli:
  main_agent:
    request_phases:
      enabled: true
      phases:
        # 请求 1..20：低成本/快速档
        - from_request: 1
          provider: openrouter
          model: qwen/qwen3-coder
          reasoning_effort: low
        # 第 21 次请求起：强模型/高推理档
        - from_request: 21
          provider: mdkj
          model: gpt-6.3-astra
          reasoning_effort: high
```

Go 结构（放在 `backend/internal/agentconfig/main_agent_request_phases.go`，由 `AICLIMainAgentConfig` 挂载）：

```go
type AICLIMainAgentConfig struct {
    Routing       *AICLIMainAgentRoutingConfig       `yaml:"routing" mapstructure:"routing"`
    RequestPhases *AICLIMainAgentRequestPhasesConfig `yaml:"request_phases" mapstructure:"request_phases"`
}

type AICLIMainAgentRequestPhasesConfig struct {
    Enabled bool                           `yaml:"enabled" mapstructure:"enabled"`
    Phases  []AICLIMainAgentRequestPhase   `yaml:"phases" mapstructure:"phases"`
}

type AICLIMainAgentRequestPhase struct {
    FromRequest     int    `yaml:"from_request" mapstructure:"from_request"`
    Provider        string `yaml:"provider" mapstructure:"provider"`
    Model           string `yaml:"model" mapstructure:"model"`
    ReasoningEffort string `yaml:"reasoning_effort" mapstructure:"reasoning_effort"`
}
```

### 4.2 字段语义

| 字段 | 必填 | 语义 |
| --- | --- | --- |
| `enabled` | 否（默认 false） | 全局开关；false 时不参与请求路由与计数；显式清空历史除外（INV-1） |
| `phases` | `enabled=true` 时必填 | 有序阶段列表，按 `from_request` 升序解释；首个阶段必须从请求 1 开始 |
| `from_request` | 是 | 该阶段生效的 **1-based 请求序号**；第 `k` 次逻辑请求匹配 `from_request <= k` 的最后一个阶段 |
| `provider` | 是 | 阶段 provider；必须非空（不做“省略则继承基线”的隐式推断，避免误配置） |
| `model` | 是 | 阶段 model；必须非空；与 provider 作为一对整体应用，防止跨 provider model 错配 |
| `reasoning_effort` | 否 | 阶段 effort；空值表示沿用本次运行捕获的 turn 基线 effort（即当前 `loop.config.ReasoningEffort`），非空值以 trim 后原样应用；能力兼容/不支持时的处理沿用现有 loop / provider 兼容路径 |

> 首版只接收 `provider` / `model` / `reasoning_effort` 三项；`max_tokens`、`temperature`、`thinking`、`candidates`、`availability` 等后续需要时再扩展（不影响 v1 schema 的解析）。

### 4.3 校验规则（fail-fast）

实现 `ValidateMainAgentRequestPhasesConfig(cfg)` 并从 `ValidateConfig` 调用（位置：`backend/internal/agentconfig/config.go:1715` 的主 Agent 校验分支附近）。规则：

1. `cfg == nil`：合法，返回 nil（关闭态）。
2. 只要 `phases` 非空，即使是 `enabled=false` 也做结构校验，避免配置写好但打开后才报错：
   - `len(phases) >= 1`（`enabled=false` 且 `phases` 为空允许）；
   - 每项 `1 <= from_request <= MAX`（§2.2）；
   - **第一项 `from_request == 1`**，后续 `from_request` 严格递增（拒绝重复和乱序；允许 `1 → 21 → 101`，每段自然延续到下一段起点前）；
   - `provider`、`model` 去空白后非空；
   - 未知字段由 YAML 解码层按现有策略处理；错误消息包含 `aicli.main_agent.request_phases.phases[i]` 路径。
3. `enabled=true` 时 `phases` 非空。
4. 与现有 `aicli.main_agent.routing` 的全局冲突：若 `aicli.main_agent.routing != nil && routing.Enabled && request_phases.Enabled`，返回配置错误（错误文本明确两者互斥）。workspace/session 层的运行时冲突在 loop 侧按 §5.4 处理（因为全局校验看不到会话覆盖）。
5. 校验错误消息给出示例：`前 20 次用 A、第 21 次起用 B` 应配置 `from_request: 1` 与 `from_request: 21`。

### 4.4 与现有配置面的关系

- **不新增写入口**：`request_phases` 只由配置文件提供，不写入 `AICLISessionRoutingOverride`。现有 `/routing` 和 API 仍只编辑难度路由；workspace/session 覆盖按 §5.4 仲裁，不是非法的配置层双开。
- **同一校验用于加载和写入**：从 `ValidateConfig` 抽出针对完整 `main_agent` 的组合校验。CLI `chat_routing_layers.go` 与 API `session_routing_handlers.go` 的单节校验只负责提前提示，不能代替共享写入点的最终校验。
- **写前校验必须在锁内**：`agentconfig/routing_config_write.go` 的 `UpdateAICLIRoutingSection` 在 `updateConfigFileDocument` 回调里重读目标文档、仅更新指定子键；对候选文档按加载顺序合并生效的用户/项目配置后校验（含删除后露出的继承值）。不依赖旧 handler/session 快照，不在锁内递归 reload 或二次取写锁。双开时回调返回含两条路径的错误，整个补丁均不落盘、不刷新快照、不触发 actor 失效；通过后才提交并刷新。覆盖同时修改 main/sub、仅改 sub、清除 routing 和跨层继承。
- **配置快照克隆与清除分支**：`cloneAICLIRoutingConfig`（`backend/internal/api/runtimeapi/handler.go:648`）在主 Agent 分支新增深拷贝 `RequestPhases`；同时检查 `syncAICLIRoutingSnapshot`（`session_routing_handlers.go:400`）在 `main == nil` 时目前会把整个 `next.AICLI.MainAgent = nil`，这会在清除 `routing` 时连带丢掉内存快照中的 `RequestPhases`（文件里由于 `upsertRoutingSection` 只删 `routing` 子键，仍保留兄弟键）。该分支必须改为仅清除 `MainAgent.Routing`，在 `RequestPhases` 仍存在时保留 `MainAgent` 节点。否则 `/routing` 写配置后的快照重建会把阶段配置从进程内快照冲掉，出现“文件有、运行时无”的假生效（INV-8）。
- **`LoopReActConfig` 字段**：新增 `MainAgentRequestPhases *agentconfig.AICLIMainAgentRequestPhasesConfig`（`yaml:"-"`），并在 `NewReActLoop` 中按 `MainAgentRouting` 同样方式深拷贝（`backend/internal/agent/loop.go:446-456`）。

---

## 5. 运行时设计

### 5.1 包与数据职责

建议拆成三层，避免把策略逻辑堆进 `loop.go`：

| 位置 | 职责 |
| --- | --- |
| `backend/internal/agentconfig/main_agent_request_phases.go` | 配置结构、校验、深拷贝 helper（`CloneMainAgentRequestPhasesConfig`） |
| `backend/internal/requestphase/`（新增小包） | 纯逻辑与持久化格式：`CounterKey`、`Counter{SessionID, Completed}`、`DecodeCounter(sessionID, raw)`、`MatchPhase(cfg, requestOrdinal) (index, phase, ok)`、`PhaseForCompleted(counter, cfg)` |
| `backend/internal/agent/main_agent_request_phase.go` | loop 运行态：读取/写回计数器、在请求边界解析并应用 route、生成审计载荷、run 结束恢复基线 |

依赖方向：`requestphase` 可 import `agentconfig`（配置结构）；`agent` import `requestphase` + `agentconfig`；`agentconfig` 不 import `requestphase`，避免循环依赖。

运行态结构（放在 loop 的私有 state 中）：

```go
type mainAgentRequestPhaseState struct {
    cfg             *agentconfig.AICLIMainAgentRequestPhasesConfig
    counter         requestphase.Counter      // 从会话上下文解码
    writer          historySessionContextWriter
    baseline        mainAgentRouteSnapshot    // run 开始时捕获，结束按原值还原
    baselineEffective mainAgentRouteSnapshot  // 走 requestProvider/requestModel 回退链后的有效基线，用于 route_changed
    skipReason      string                    // 非空：整次 run 跳过，不同于单次 fallback
    pending         *phaseDecision            // 已准备，尚未消费；nil 表示需重新准备
    lastCommitted   *phaseDecision            // 本 run 上一次 dispatch；nil 表示首次
}

type phaseDecision struct {
    ordinal, matchedIndex, fromRequest int    // 1-based
    appliedIndex int                          // 1-based；0 专指回退到基线
    actual mainAgentRouteSnapshot             // 本次选定的完整三字段（参数兼容降级前）
    fallbackReason string                     // 正常为空
}
```

### 5.2 初始化与生命周期

**每个 run 只有一套路由写者**。以下为拟新增的时序，函数名用于标明责任，不是现有接口。

1. **Actor 先仲裁**。`startSessionRun` 持有会话执行权后，在 `maybeAutoCompactSession` 前从本次克隆配置、原始路由来源和 `runMeta` 判定 §5.4/§5.6。关闭或范围外沿用原路径；整 run 跳过不读写阶段键，跳过原因只由 Loop 报一次。不得改写 `a.loopConfig`、`agent.config` 或会话手选值。
2. **捕获未改道基线**。在任何 floor/阶段应用之前保留 per-run 三字段原值 `baseline`（包括空值），并用 `mainAgentRouteEffectiveBaseline` 的回退链解析 `baselineEffective`，供审计和首次回退。Actor 预览用副本，不把预览结果当成 Loop 基线。
3. **验证计数载体**。必须有持久会话、非空且与 `ProgressSession.SessionID()` 一致的会话 ID、`historySessionContextReader` 和 `historySessionContextWriter`。误接而缺少任一能力时，整 run 跳过并报 `counter_unavailable`，不以每次从 0 开始的临时计数代替。解码按 §5.7；只读预览不写键、不发事件。
4. **传递首个决策**。Actor 与 Loop 共用选段、provider 解析和回退 helper。预览结果连同会话 ID、计数和配置快照经 run 私有参数传给 `historyCheckpointLoopConfig`/Loop；`run()` 在 `beginTurnRoute` 之前调用 `initRequestPhaseRouting`，核实身份与计数后复用首个 pending。无预览（如 resume 跳过预压缩）则自行准备；发现快照失效须丢弃并重新做目标模型的压缩检查，不可沿用旧预算。
5. **独占与还原**。阶段生效时注册 `defer endRequestPhaseRouting`，不进入难度路由的 begin/step/end；显式锁定也不得让难度 floor 先改道（§5.4）。阶段未接管时不注册会写回基线的阶段 defer。正常结束、错误、取消和提交前退出都要恢复原值，释放 pending、lastCommitted、writer 和模型私有状态，不能回滚已提交计数。

`initRequestProgress` 仍只处理压缩进度；它早于 `beginTurnRoute`，所以不能仅靠原初始化绑定一次目标（§5.3 B）。

### 5.3 请求边界：准备、绑定、压缩与提交

```text
Actor 只读预览首请求 → pre-turn 自动压缩（如适用）
Loop 每次准备新请求 → 绑定实际目标 → 检查压缩 → 构建上下文 / preflight
    ├─ 提交前退出：不消费 ordinal，不产生应用记录
    └─ Commit → started → Runtime（可多次 attempt）→ finished → 下一请求重新准备
```

#### A. Prepare：在相关压缩判断之前确定实际路由

- `prepareNextRequestRoute` 仅对已接管的 run 工作。若已有未消费的 pending，直接复用；否则按 §2.2 计算序号、`MatchPhase` 取命中阶段、§5.5 解析实际目标。三字段整体应用；空 effort 取本 run 基线，不继承上一阶段。已校验配置若仍匹配失败，作为配置错误在提交前终止，不沿用旧阶段。
- `run()` 每轮在取消/预算硬停止检查之后、`requestLimitReached` 和 `tryActiveTurnSemanticCompaction` 之前准备。**不以 step 去重**；工具续轮、mailbox、meta-only、恢复路径都须经过此入口。`think()` 起点仅幂等确认，发现目标不一致须返回准备/压缩路径，不能在预检前静默换模。
- 准备不更新 `lastCommitted`、不计数、不发应用或回退事件。压缩恢复但尚未提交时仍是同一个 ordinal；退出时丢弃未提交决策。

#### B. Bind：刷新实际模型关联状态

| 状态 | 首版约束 |
| --- | --- |
| 压缩进度 | 拆分 `initRequestProgress` 的会话读取与目标绑定。每次准备后按 `resolveContextBuildPromptBudget` 的 `ResolvedProvider/ResolvedModel` 从当前 `requestProgress` 取 `requestTarget`，同步 `roundLimit` 与 `roundByRequest`（含 0/false）。不得重读旧快照覆盖本轮进度；成功响应仍只推进实际桶，压缩仍只 reset 对应桶，均不触碰阶段总数。 |
| 模型能力与预算 | 按实际路由重算上下文窗口、输入预算、输出预留、工具 schema 开销及压缩阈值。只复用与目标、工具指纹和 epoch 匹配的用量锚点，不套用上一模型的 observed usage；不重置会话/turn 总预算。 |
| 参数兼容记忆 | 阶段 run 内按规范化 `(provider, model)` 分桶存放 `reasoningEffortUnsupported`、`thinkingUnsupported`、`temperatureUnsupported`、`parallelToolCallsUnsupported`。`applyRememberedProviderRequestDowngrades`、并行工具参数构建和 `downgradeUnsupportedProviderRequest` 读写同一桶。新桶全 false，A→B→A 恢复 A 的记忆；别名解析到同一目标或只改 effort 不换桶。重试不换桶，不复制已使用的原子对象，不污染非阶段 run。 |

#### C. Compact：首请求与续轮都检查目标模型

- **Actor pre-turn**：使用预览的实际目标计算 `CompactTriggerBudget` 的路由感知版本、能力、用量锚点、进度桶及 `compactruntime.Request`；保持 resume、待审批等既有跳过条件。Loop 从压缩完成后的最新进度绑定，不带回预览前的旧桶。独立手动压缩仍沿用原路由，所有辅助调用都不消费序号。
- **Loop 续轮**：阶段接管时将工具后 `loop.go:2071` 面向下一请求的压缩判断并入下轮准备后执行，保留待检查标记及必要的工具信息。首轮、工具后、实际模型变化或目标请求桶达限时都检查，不能只靠 `step == 1`；按目标重算工具成本，保留 mid-turn 与 pre-turn 的触发语义。无下一轮不为假想请求切换。关闭/跳过时保持旧时序。
- **压缩后**：按当前目标更新对应进度和预算，再做 `contextmgr.Build` 与 `enforcePromptPreflightWithTools`。既有压缩可更新历史投影和 epoch，单纯路由变化不得更新它们。

#### D. Commit：每次逻辑 dispatch 仅提交一次

`commitRequestPhaseDispatch` 仅在 §2.1 的唯一提交点执行，输入包含 `llm_request_id`，不挂到 `callModel()`、provider、事件订阅或 finished 回调。

```text
d = consume(pending)                    # 取出即置空，不能二次提交
previous = lastCommitted
counter.Completed = d.ordinal           # 准备时已作饱和保护，不再 +1
writer.SetContext(CounterKey, counter)  # 写当前 session，非逐请求刷盘
lastCommitted = d                       # 包括回退到基线（appliedIndex=0）
audit = freeze(llm_request_id, d, counter.Completed)
```

以 `previous` 和 `d` 比较是否发应用事件（§7.2），并将 `audit` 合入 started 与成功、失败两条 finished 路径。重试可在同一模型上降级参数或调整截断预算，不重新选段、不重复提交。Runtime 拒绝、失败、超时或取消均不回滚。

#### 序列示例

配置：`from_request: 1 → A(low)`，`from_request: 21 → B(high)`。

```text
turn 1, request 1: completed=0 -> ordinal=1 -> phase A -> dispatch -> completed=1
...
turn 1, request 20: completed=19 -> ordinal=20 -> phase A -> dispatch -> completed=20
turn 1, request 21: completed=20 -> ordinal=21 -> phase B -> dispatch -> completed=21
```

如果第 20/21 次发生在同一个 turn 的工具循环中，则第 21 次请求的压缩检查之前就应用 B，满足“允许 turn 中途切换”。如果是 meta-only 上报导致同一 step 号重复 `think()`，也按同样规则在下一个逻辑请求前切换。

### 5.4 优先级与覆盖规则

**先区分来源，再合并值**。`RunRouteOverride` 同时承载默认路由、显式路由和非路由执行选项。新增内部 `RouteOrigin`（`baseline` / `explicit`，不作为请求可写字段），由生产者在补默认值前确定；`Clone`、Submit、Continue/恢复和 `cloneLoopConfigForRun` 保留来源，在 per-run `LoopReActConfig` 投影为 `ExplicitRouteOverride`（`yaml:"-"`）。锁定只作用于本次 run，不把来源写进会话默认值。

| 输入证据 | 来源与行为 |
| --- | --- |
| Web/API 原始请求未指定三字段，或只有空白 | `baseline`。即使 profile、runtime、会话或默认 effort 解析后填满三字段，也允许阶段接管 |
| Web 自动填入目录默认或会话基线，携带 `route_intent=baseline` | `baseline`。保留原值用于基线，不以字段存在判断显式锁定 |
| 原始请求指定 provider、model、reasoning_effort 中任一非空值，且无基线标记 | `explicit`。即使等于默认值也锁定，未指定字段走既有基线补齐，不从阶段拼接 |
| Connector、任务执行策略等明确指定运行路由 | 由对应构造器标 `explicit`；Team 辅助运行优先按 §5.6 排除，不因有无路由改变分类 |
| 只传 MaxSteps、Thinking、DisableTools、DisableSkillRoute 或上下文选项 | 不锁定；选项照常传递。`/model`、`/provider`、`/reasoning_effort` 只更新基线，不自动关闭策略 |

**Web 请求契约（修订提案）**：`use-runtime-model-catalog.ts` 会自动选择并保存默认 provider/model，`agent-chat-turn/turn-bootstrap.ts:153-155` 又把已选三字段放进请求。因此仅检查 HTTP 原始非空值仍会误判。

- 拟在现有 `AgentChatRequest` 增加可选 `route_intent`，仅约定 `baseline` 表示随请求附带的基线。前端在选择来源处区分自动初始化、会话恢复和主动指定；仅当全是基线时附该标记。任一字段为本次显式指定则不附，显式选择与默认值相同也一样。缓存的值本身不能证明本次用户意图。
- 未携带标记的旧客户端仍按原始三字段判定，未知标记不解除显式锁定。标记只描述本次请求值的来历，不接受阶段定义、开关、计数或内部仲裁结果，不能解除宿主强制路由或 Team 隔离。新旧组合分别回归；关闭时服务端忽略标记，沿用原值和原执行路径，不向模型透传。
- `handler.go` 在 `resolveAgentProvider`、`resolveAgentModel`、`ResolveReasoningEffort` 之前保存原始意图，经 `agentChatActorRun` 传到 `agent_chat_actor.go`。不得以最终值非空、与默认值是否相等或是否创建 override 推断意图。无 override 走基线；内部旧调用方若传路由但未标来源，保守保留其覆盖并记录诊断，不允许 Web 默认解析走此兼容分支。

**仲裁仅用于 §5.6 允许且已启用阶段配置的 run**。全局双开在 §4 拒绝；以下冲突源于 workspace/session 覆盖。按顺序命中即止：

| 顺序 | 命中条件 | 本 run 的唯一行为 |
| --- | --- | --- |
| 1 | 显式路由 | 使用合并后的显式路由；阶段跳过 `explicit_route_override`。只在本次克隆上屏蔽 `MainAgentRouting`，早于难度工具暴露、`beginTurnRoute`、floor、预测和成本护栏，防止二次覆盖 |
| 2 | 生效的难度路由 | 既有难度状态机独占，阶段跳过 `difficulty_routing_active` |
| 3 | 计数载体异常 | 用基线，阶段跳过 `counter_unavailable` |
| 4 | 正常阶段策略 | 按 ordinal 决策，必要时按 §5.5 回退；未配置 effort 取基线 |

前三项均不读写阶段计数、不发阶段应用事件，仅报一次对应跳过原因。关闭/范围外不进入这张表，原有显式覆盖与难度路由的交互保持不变；RP3 会话开关不在首版仲裁中。

### 5.5 边界场景处理

**单次回退不等于整 run 跳过**。每个新 pending 都用 `ResolveProviderName` / `GetProvider` 检查命中阶段的 provider 注册与别名，不做健康探测。可用时 `appliedIndex=matchedIndex`；不可用时按下列顺序选取完整三字段，禁止把 B 的 model/effort 拼到 A 上：

1. 复用本 run 的 `lastCommitted.actual` 及其 `appliedIndex`，前提是该 provider 仍可解析。这里的“上次”是已提交的路由，不要求调用成功，不能用仅准备过的目标。
2. 没有可复用路由（包括跨 run、重建、resume）时用当前 `baselineEffective`，`appliedIndex=0`。不从计数猜测上个 run 实际用过的模型，不持久化上一条 route。基线也不可用时走原有错误链，是否计数只看是否越过 dispatch 边界。
3. 回退后若提交，正常计数并记 `provider_unavailable`；下一次仍按新 ordinal 选段并重查目标。若在提交后才报错，不在同一请求中切换 provider。没有候选链或额外重试。

例：同一 run，阈值 `1→A、3→B、5→C`，B 未注册，A/C 可用：

| ordinal | 命中阶段 | 实际路由（应用阶段） | 提交后 Completed |
| --- | --- | --- | --- |
| 1、2 | A | A（1） | 1、2 |
| 3、4 | B | A（1，回退） | 3、4 |
| 5 | C | C（3） | 5 |

若 B 在第 4 次准备前恢复，第 4 次即用 B；若第 4 次是新 run 且 B 仍不可用，改用该 run 的基线（0）。

| 场景 | 行为 |
| --- | --- |
| 阶段配置 model 能力不存在 / 不支持 reasoning effort | 不新增能力校验逻辑；沿用现有 LLM runtime / provider 兼容降级路径（`downgradeUnsupportedProviderRequest` 等）。若后续需要 preflight fail-fast，可复用 `llm.GetCapabilities`，列入后续增强 |
| `reasoning_effort` 为空 | 使用 baseline 的 `ReasoningEffort`；若 baseline 也为空则不写入额外 effort（与当前会话行为一致） |
| 同一 turn 内跨阈值 | 在下一请求相关压缩判断前生效；不中途修改正在执行的请求、工具或压缩调用 |
| 同一 `think()` 内 callModel 参数降级/截断升级重试 | 不重复计数、不改阶段；仍是同一次逻辑请求 |
| meta-only 难度上报 / reasoning-only / malformed 恢复后的重复 `think()` | 新 dispatch 重新选段并计数；step 号可相同。只做压缩恢复、未 dispatch 的 `think()` 不计 |
| 上下文构建/preflight 失败（未发出请求） | 不计数；保持当前 pending 的实际目标，未提交时不消费 ordinal |
| dispatch 后 provider 报错/超时/取消 | 已提交，不回滚；下次请求按新计数匹配阶段 |
| compaction（自动/手动/语义压缩） | 不重置计数；压缩触发的 LLM 调用不计数。压缩后上下文窗口变化由 preflight 按新 `loop.config` 能力重算 |
| 会话 resume / load | 读取会话上下文计数器继续累计；同一 session ID 不会重置 |
| 新会话 / fork 新 session ID | 上下文键缺失或 session ID 不匹配 → `Completed=0`（INV-2） |
| `/clear`（同会话清空历史） | 显式清空成功后删除 `CounterKey`，下一次适用请求 ordinal=1（§5.7） |
| rewind / backtrack | 不回退计数；逻辑请求已经提交 |
| 运行期 `request_phases` 配置被修改 | 配置在会话 actor 构建时烘焙进 `LoopReActConfig`（与 `MainAgentRouting` 同机制）；修改配置文件后需新会话/重启/actor 重建才生效；不会在已运行 loop 中热切换配置 |
| 多个 session 并行 | 各 session 上下文独立，计数与阶段互不影响；同一 session 由 actor/lease 串行 |
| loop 被复用（测试或 `RunReActWithConfig` 场景） | `endRequestPhaseRouting` defer 还原 baseline 并清空状态，避免 route 泄漏到下一次 run |

### 5.6 宿主接线

#### v1 入口与运行类型矩阵

先在宿主筛选 base session，再在 Actor 启动时筛选 run，最后按 §5.4 仲裁。表中的“不接入”表示不预览、不计数、不附加阶段事件或字段，也不改变原路由；禁止已接管的请求因改走另一入口而重复提交。

| 入口 / 运行类型 | v1 行为 |
| --- | --- |
| CLI/TUI、ACP 经 SessionActor 的持久主对话 | 接入，包括新提交、恢复和正常续轮 |
| Web/API `agentChatUsesSessionActor=true`、主会话 Submit / Continue | 接入，流式和非流式共用判定；继续同一逻辑运行时传递原始来源，独立新 run 不继承显式锁定 |
| `agentChatUsesSessionActor=false` 的独立 ReAct | **不接入**，即使有 session ID。覆盖 `handler.go:2802/3152` 两个 `buildAgentChatLoopConfig` 分支；不新建第二条计数写链 |
| 无持久会话、非 ReAct 直聊、CLI provider 直连、Skill 直接返回 | 不接入；无主 Loop dispatch 就不计数 |
| 主会话 Team lead 正常用户对话 | 接入；不得因仅有 Team 上下文或 TeamID/TaskID 展示信息就排除 |
| 子 Agent、Team worker、`hasBoundTeamTask(runMeta)`、`team.FinalSummaryRunSource` | 不接入；包括原 lead 上的最终摘要、独立摘要重试及恢复，不能靠 `DisableTools` 或非空模型猜测 |
| 其他后台辅助运行（压缩、标题、记忆等） | 不接入；按调用用途隔离，不凭主会话 ID 放行 |

Team 构造端保留 `runMeta.Source` 与绑定任务信息，`cloneLoopConfigForRun` 在私有副本上移除不适用的阶段配置；预压缩也走相同判定。不能只在第一次提交筛选，遗漏 Continue 或独立重试。

#### 本地 aicli（TUI / ACP）

- `buildLocalChatLoopConfig`（`backend/cmd/aicli/commands/chat_actor_host.go:2642`）之外，新增：
  - `localChatRequestPhasesConfig(session *ChatSession) *agentconfig.AICLIMainAgentRequestPhasesConfig`
  - `applyLocalChatRequestPhases(loopConfig *agent.LoopReActConfig, session *ChatSession, isBaseSession bool)`
- 接线调用点：
  - `chat_actor_host.go:1471` 的 `applyLocalChatMainAgentRouting` 之后；
  - `chat_actor_executor_deps.go:125-126` 同位置。
- 会话层门禁与 `MainAgentRouting` 相同，另须执行 run 层筛选：`!isBaseSession` 时不注入（INV-2）；`enabled=false` 时不注入。
- `ChatSession` 的配置来源为 `session.Config`（全局配置；v1 不读 session/workspace 阶段覆盖）；TUI 手选模型更新会话 baseline 不改变阶段配置。

#### runtime-server（API / Web）

- `Handler` 新增 `mainAgentRequestPhasesConfig()`：从 `h.aicliConfigSnapshot()` 读取 `AICLI.MainAgent.RequestPhases`；快照克隆 `cloneAICLIRoutingConfig` 记得带上新字段。
- `buildSessionLoopConfigFor`（`backend/internal/api/runtimeapi/session_agent_build.go:223-240`）在 `applyAPISessionMainAgentRouting` 之后调用 `applyAPISessionRequestPhases(loopConfig, phases, isBaseSessionContext(sessionCtx))`。
- 与 session routing 覆盖的交互：`h.resolveMainAgentRoutingForSession(...)` 可能因 session/workspace `/routing on` 得到启用中的难度路由；loop 初始化按 §5.4 检测并跳过阶段策略、发告警（不修改用户会话覆盖）。

#### 配置快照与失效

- 本地宿主的 `session.Config` 在会话 actor 构建时读取；runtime-server 的 `cloneAICLIRoutingConfig` 需保持新字段；
- 任何会话级开关（Phase 3）写会话上下文后，沿用现有 actor 失效机制（本地 `refreshLocalRuntimeAfterSelection`，API `invalidateSessionRoutingActor` 模式）使下一次 turn 重建 actor；turn 进行中不打断（A6 原则）。阶段阈值切换不需要 actor 重建，由 loop 内请求边界完成。

### 5.7 计数器持久化、格式与重置

**键与结构**：

- 上下文键建议 `requestphase.CounterKey = "aicli.main_agent_request_count"`；
- 值 `requestphase.Counter{SessionID string, Completed int}`，JSON 字段 `session_id` / `completed`；
- `DecodeCounter(sessionID, raw)` 兼容内存 struct 和持久化 map。缺键或有效 ID 不匹配（新会话/fork）→ 当前 ID、0，不改父会话；缺字段、负数、非整数或格式损坏 → 当前 ID、0 并报 `counter_decode_failed`；可识别的超上限整数钳制到 MAX。读时不修盘，下次 dispatch 再写。
- `writer.SetContext(CounterKey, counter)` 更新 live session，不逐请求刷盘。成功、失败、取消的保存路径都须携带最新 metadata；检查 checkpoint、宿主同步、rewind 不以旧快照覆盖该键。保存失败沿用宿主错误报告，不重发请求或回滚内存计数；进程重启只承诺恢复最后成功提交的值。

**显式清空历史是一笔操作，不是两次独立写入**：

1. `/clear`、`/cls`、ACP 和 HTTP `ClearSessionHistory` 的用户清空语义一致。无论策略开关，按 session 串行化清空与活动 run，忙时拒绝或等到可独占再执行。只有明确的清空操作才 `delete(Context, CounterKey)`；`SetContext(..., nil)` 会留键，禁止使用。不得在通用 `ReplaceHistory(nil)` 内无条件删除，因它也会调用 `Session.ClearHistory()`。
2. `SessionManager.ClearHistory` 不再为该操作先单独写元数据。SQLite 快路径在 `ClearMessages` 的同一事务内清理 canonical 消息、prompt 投影，读改写 `sessions.metadata_json` 的 `context`（真正删除含点号的完整键），保留既有 clear 的 SessionStart/hook、压缩进度等语义，不误删其他上下文键。lazy 包装转发相同契约；任一步失败回滚。
3. 无原子快路径时，在独立会话副本上完成历史与 context 修改，一次 `Update` 提交；不支持一致提交则返回错误，不退化为先删计数再删历史。本地 `applyStructuredClear` 同样以副本准备，复用持久会话清空边界，避免 `replaceRuntimeMessages` 和后续同步分别提交。成功后再发布内存状态、清理恢复信息与刷新展示。
4. 失败不发布半成品；提交结果不明或提交后内存刷新失败，先从存储重载再继续，不能用旧 Actor/CLI 快照写回已删除的键。验收同时检查 live session 和重开存储的历史、键是否存在及下一 ordinal。

---

## 6. 开关与 TUI 切换（Phase 3，首版不实现）

### 6.1 首版开关：配置文件 `enabled`

RP1/RP2（本方案首版交付）的唯一开关如下（仅展示开关位置；启用时必须同时提供 §4.1 的非空 `phases`）：

```yaml
aicli:
  main_agent:
    request_phases:
      enabled: true
```

- 默认 `false`；关闭时模型请求路径不变，显式清空仍执行 §5.7（INV-1）。
- 没有 TUI 编辑命令、没有 `/request-phases`、没有 workspace/session 覆盖文件字段、没有 HTTP 写接口。
- 这样满足“先只支持配置文件”，同时保留后续新增会话级开关的扩展面。

### 6.2 后续 `/request-phases` 会话级开关设计（Phase 3）

目标：让用户在不改配置、不重启进程的情况下，对**当前会话**切换是否使用阶段策略，用于解决与手选 `/model`、`/routing` 的优先级冲突。

**提议语法**：

```text
/request-phases                     # 等价 status
/request-phases status [--json]
/request-phases on                  # 本会话启用阶段策略（覆盖 config.enabled 的 false）
/request-phases off                 # 本会话禁用阶段策略（覆盖 config.enabled 的 true）
/request-phases reset               # 清除本会话覆盖，恢复继承配置文件
```

**会话覆盖存储**：

- 新会话上下文键 `aicli.request_phases_override`；
- 值结构：`{"enabled": true|false, "updated_at": "...", "updated_by": "aicli-tui"}`（沿用 session routing override 的版本化思路，但独立键，不修改既有 `AICLISessionRoutingOverride` 结构）；
- 有效开关解析：`sessionOverride.enabled`（存在时） > `config.aicli.main_agent.request_phases.enabled`（缺省）；
- `on` 的前提：
  1. 当前不是子会话（与 `/routing` 的 `chatRoutingSessionIsChildAgent` 同门禁，子会话只读拒绝）；
  2. 配置快照中存在非空的 `request_phases.phases`（`enabled` 可先为 false；没有阶段定义不能凭空开启）；
  3. 当前会话没有生效中的 `main_agent.routing` 难度路由（若通过 `/routing on` 打开，提示先 `/routing off`，避免双动态源）。
- `off`/`reset`：写入/清除会话覆盖后，阶段策略从**下一个 turn**起停用/恢复；当前 turn 不打断，turn 内的阶段阈值切换仍继续（用户可通过 `/request-phases status` 看到下一 turn 生效）。
- `off` 期间普通请求不写计数器；再次 `on` 时从已保存的会话计数续接，期间若显式清空历史则从 0 开始。
- `status` 至少显示：
  - 有效开关与来源（`session` / `config`）；
  - 已配置阶段数与当前 `completed` 计数、下一次请求将命中的 phase（若可读）；
  - 若被跳过：原因（`difficulty_routing_active` / `explicit_route_override` 等）。

**生效与 actor 刷新**：

- 本地宿主：写入会话 context 后调用 `syncRuntimeSessionFromChat`；若确实改变有效开关，调用 `refreshLocalRuntimeAfterSelection(session, true, "request_phase_write")`（`backend/cmd/aicli/commands/chat_actor_host.go:1245`）；turn 在途时按现有机制登记 pending rebuild，不中断在途 run。
- runtime-server：如需等价能力，按 `invalidateSessionRoutingActor`（`backend/internal/api/runtimeapi/session_routing_handlers.go:434`）的既有语义处理：下一 turn 生效，在途 turn 延迟重建。
- Busy policy：仿照 `/routing on|off`，忙时拒绝或延迟到回合结束后执行（按 `chat_busy_policy.go` / `chat_busy_prompt_exec.go` 的现有策略选型；不建议在回复生成中打断）。

**手工 route 命令与策略的交互**（Phase 3 文案要求）：

- 阶段策略有效期间，`/model`、`/provider`、`/reasoning_effort` 仍写入会话 baseline；当前请求 route 由阶段策略决定（见 §5.4 优先级）。
- 用户希望下个 turn 使用手选基线时，先 `/request-phases off`（或 `/request-phases reset` 且配置关闭），并确认没有更高优先级的路由。提示为 RP3 可选增强，不改变 `/model` 既有语义。

**TUI 接入点（实现清单）**：

| 面 | 位置 / 动作 |
| --- | --- |
| 命令注册与帮助 | `backend/cmd/aicli/commands/chat_runtime_command_registry.go` 新增 `/request-phases` 条目、variants、busy policy 与 notice |
| Slash 目录与补全 | `chat_slash_command_catalog.go`、`chat_slash_argument_completion.go`、`chat_slash_help.go` |
| 命令分派 | `chat_command_result.go` 新命令分支；`command.go` 若需 legacy 入口同步处理 |
| 命令解析/执行 | 新建 `chat_request_phases_command.go`（解析、会话读写、状态文案、错误提示） |
| 输出与测试 | `chat_command_output_category*.go`、`chat_busy_*_test.go`、命令单测与 actor 刷新测试 |
| 状态展示（可选） | `/status` 或 `/routing show` 的只读附加字段；共享同一解析函数，不在多处手拼 |

> 首版（RP1/RP2）不要预先加入空壳命令；等 RP3 时按上表一次性接全，避免“命令存在但语义未定”的中间态。

---

## 7. 可观测性与事件

### 7.1 请求级字段（主路径）

阶段策略生效时，在 `llm.request.started` 与 `llm.request.finished` 的 payload 中增加（只在生效时出现；关闭态不产生字节变化）：

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `request_phase_ordinal` | int | 本次 dispatch 的 1-based 会话序号，按 §2.2 饱和 |
| `request_phase_index` | int | 命中的阶段序号，1-based |
| `request_phase_from_request` | int | 命中阶段的 `from_request` 阈值 |
| `request_phase_applied_index` | int | 实际应用阶段，正常与命中一致；回退到基线显式为 0，不等于缺字段 |
| `request_phase_fallback_reason` | string | 仅回退时设 `provider_unavailable`；provider/model 用既有字段记录实际目标 |
| `request_phase_completed_after` | int | 本次计数后的 `completed`（= ordinal，用于审计一致性） |

`think()` 的 `requestPayload` 和失败、成功两个 `finishedPayload`（`loop.go:3349/3576/3747` 附近）分别合入 §5.3 D 的同一份不可变快照，靠 `llm_request_id` 关联。不把未应用目标写成实际 provider/model；`requested_reasoning_effort` 与构造请求时的 `reasoning_effort` 维持现有区分，后续 attempt 的变化由参数降级事件记录。阶段审计不是最终网络参数的证明。

### 7.2 路由切换事件

**复用** `main_agent.route_applied`（常量 `events.EventMainAgentRouteApplied = "main_agent.route_applied"`，`backend/internal/events/main_agent_routing.go:19`），在以下时机发出：

- 本 run 首次阶段 dispatch（含首次回退）；
- 相对 `lastCommitted`，命中阶段、实际阶段、实际三字段或回退原因发生变化时。仅 ordinal 改变不重复发；同阶段从回退恢复须发。`route_changed` 比较实际三字段与本 run 有效基线，不拿它判断是否跨段。

payload 至少包含（保持 `onMainAgentRouteApplied` 可消费的形状，`backend/internal/usageanalytics/ingest_routes.go:119`）：

```json
{
  "trace_id": "...",
  "step": 3,
  "reason": "request_phase",
  "source": "request_phase",
  "llm_request_id": "llm_req_...",
  "request_phase_ordinal": 21,
  "request_phase_index": 2,
  "request_phase_applied_index": 2,
  "request_phase_from_request": 21,
  "request_phase_completed_after": 21,
  "provider": "mdkj",
  "model": "gpt-6.3-astra",
  "reasoning_effort": "high",
  "difficulty": "",
  "difficulty_source": "",
  "candidates": [],
  "route_warnings": [],
  "route_changed": true,
  "baseline_provider": "openrouter",
  "baseline_model": "qwen/qwen3-coder",
  "input_tokens": 0,
  "output_tokens": 0
}
```

注意事项：

- `ingest_routes.go` 的 `routeRecord` / `routeEventID` 对阶段应用和回退 warning，在原自然键上仅当 `request_phase_ordinal > 0` 时追加 `request_phase_ordinal` 与 `llm_request_id`。同 step、同模型、只变 effort 不能合并；饱和后仍能区分不同请求，同一事件重复投递仍幂等。整 run 告警以 trace 和原因区分；不改既有难度、子 Agent 事件键。
- 阶段策略 v1 **不发** `main_agent.route_cleared`：现有 `route_cleared` 语义是难度路由 turn 结束还原证据（`endTurnRoute` 逻辑）；阶段策略的基线还原由 `endRequestPhaseRouting` 内部完成，不混用该事件的字段契约。若后续需要在 usage_routes 展示“run 结束恢复”，再单独扩展事件或复用字段并补测试。

**新增跳过/告警事件**：`main_agent.request_phase_skipped`（只在策略被跳过/降级时发，避免正常请求刷屏）。`reason` 闭集：

- `explicit_route_override`：run 级显式 `RunRouteOverride` 优先；
- `difficulty_routing_active`：解析后的 `main_agent.routing` 处于启用状态（全局双开已由配置校验拦截，运行时主要是 workspace/session 覆盖或测试直接构造）；
- `counter_unavailable`：异常接线导致没有可信的读写载体；与前两项一样整 run 跳过，只发一次，无请求序号；
- `provider_unavailable`：**单次回退**，每次回退 dispatch 发一次，包含 §7.1 快照、`llm_request_id`、目标 provider/model 和实际 provider/model；不是跳过计数；
- `counter_decode_failed`：坏值只告警一次，按 0 继续，不丢弃后续请求。

所有告警带 `source=request_phase`、trace 和具体 `reason`。关闭、范围外及正常 fork 不发；Actor 预览不重复发。

register 清单（遵循封闭注册表约束）：

1. 常量：`backend/internal/events/main_agent_routing.go`（或同目录新文件）；
2. 通道：`backend/internal/events/contract.go` 的 `runtimeEventContracts`，使用 `Channels: ChannelSessionStore`（与其它 `main_agent.*` 事件一致）；
3. 观测目录：`backend/internal/runtimeobserve/known_types.go`；
4. 分析消费（MVP 必须）：`usageanalytics/ingest.go` 的订阅列表与分派 switch 同步增加事件，`ingest_routes.go` 的 `mainAgentRouteWarningReason` 映射为 `request_phase_skipped`，原始原因留在 `record_json.reason`，可 replay。

### 7.3 分析落盘与查询口径

`usage_requests.record_json` 序列化的是 `CacheRequestRecord`，**不是事件 payload 透传**。必须显式贯通两条 collector 路径：

1. `cacheanalytics/types.go` 为 `CacheRequestRecord` 增加 §7.1 可选字段（`omitempty`）；实际阶段用可空整数等保留“基线 0”与“无阶段”的区别。`record_builder.go` 的 `TerminalRecordInput` / `BuildTerminalRecord` 统一归一化。
2. `cacheanalytics/collector.go`、`usageanalytics/ingest.go` 都在 started 保存 in-flight 阶段快照。按 `llm_request_id` 关联，finished 有完整字段则采用，否则取 started；缺 started 时允许从 finished 独立构建。不能拼接不同请求或拿当前会话计数回填。
3. 成功、失败及会话终止时未收到 finished 的 interrupted/orphan 均保留字段。特别覆盖 `cacheanalytics` 直接构造 orphan 记录和 `usageanalytics` 传 `Interrupted=true` 给 builder 两条路径。最终检查 `requestUpsertStatement` 写入后的真实 `record_json`。
4. `usage_routes` 中 `scope=main_agent, kind=applied, reason=request_phase` 记录首次与变化；`kind=warning, reason=request_phase_skipped` 记录跳过、回退或解码异常。回退时同步填写已有 `fallback_used` / `fallback_reason`，原始 payload 保留命中与实际阶段。请求量以 `usage_requests` 为准，不能按 route 行数统计。

v1 不新增 SQLite 专列、索引、查询接口或前端展示；只做兼容的可选 JSON 扩展，无阶段时不出现新字段。

---

## 8. 实施阶段与文件改动清单

阶段前缀统一用 `RP`（Request Phase），避免与已有 `MA-P*` / `SA-P*` 编号冲突。

### Phase RP1：配置、纯解析与配置写入互斥（不改变请求路由）

| 文件 | 改动 |
| --- | --- |
| `backend/internal/agentconfig/main_agent_request_phases.go`（新增） | `AICLIMainAgentRequestPhasesConfig` / `AICLIMainAgentRequestPhase`、`ValidateMainAgentRequestPhasesConfig`、`CloneMainAgentRequestPhasesConfig`、边界/语义注释 |
| `backend/internal/agentconfig/main_agent_routing.go` | `AICLIMainAgentConfig` 增加 `RequestPhases` 字段（不改现有 Routing 字段/默认值） |
| `backend/internal/agentconfig/config.go` | `ValidateConfig` 调用新校验；与 `main_agent.routing` 双开冲突报错 |
| `backend/internal/agentconfig/routing_config_write.go`、`config_file_write.go` | 在共享读改写锁内校验候选有效配置，失败不落盘；保留兄弟键和未触碰节 |
| `backend/cmd/aicli/commands/chat_routing_layers.go`、`backend/internal/api/runtimeapi/session_routing_handlers.go` | CLI/API 使用共享校验结果，传递冲突错误，提交前不更新内存或重建 actor |
| `backend/internal/api/runtimeapi/handler.go`、`session_routing_handlers.go` | `cloneAICLIRoutingConfig` 深拷贝阶段切片；**必须修改** `syncAICLIRoutingSnapshot` 的 `main == nil` 分支，仅清 `Routing`，有兄弟键时保留 `MainAgent` |
| `backend/internal/requestphase/`（新增包） | `CounterKey`、`Counter`、`DecodeCounter`、`MatchPhase`、`PhaseForCompleted`；纯逻辑无 IO |
| 测试 | `backend/internal/agentconfig/main_agent_request_phases_test.go`、`backend/internal/requestphase/requestphase_test.go` |

退出条件：§9.1 配置与纯解析、E2E-19、E2E-27 通过；加载、CLI/API 写入及清除行为一致。命令在 `backend/` 执行：`go test -count=1 ./internal/agentconfig ./internal/requestphase ./internal/api/runtimeapi ./cmd/aicli/commands`。

### Phase RP2：首版运行时与交付门禁

RP1 通过后按 A → F 推进。除 `frontend/` 开头的仓库相对路径外，下列路径相对 `backend/`，同一行省略重复目录。每段先验证本层行为；涉及后续接线或落盘的断言在 RP2-F 联验。A–E 不是可独立发布的功能版本。

#### RP2-A：请求状态机与唯一提交点

| 文件 | 改动 |
| --- | --- |
| `internal/agent/loop.go`、`main_agent_route.go` | 新增仅运行期的阶段配置与显式标记，`NewReActLoop` 深拷贝；基线捕获、互斥、准备与提交遵循 §5.2–§5.4，异常退出还原 |
| `internal/agent/main_agent_request_phase.go`（新增） | 决策与状态、首请求预览 helper、`prepareNextRequestRoute`、`commitRequestPhaseDispatch`；拆分命中、实际和回退，返回冻结审计快照 |
| `internal/agent/main_agent_request_phase_test.go`（新增） | 模拟上下文与 provider，覆盖重复准备、无提交退出、重试、计数饱和、回退恢复和 Loop 复用 |

退出条件：E2E-1、2、6、10、12、18 的序号、路由与还原断言通过；无阶段时不改变既有请求路径。

#### RP2-B：压缩、预算与参数兼容状态

| 文件 | 改动 |
| --- | --- |
| `internal/agent/loop.go`、`main_agent_request_phase.go` | 拆出压缩目标再绑定、路由感知的预算计算、工具后检查延至下次准备；隔离四种降级记忆的读取与写入 |
| `internal/chat/actor.go` | `maybeAutoCompactSession` 支持首请求目标与原有默认路径，进度、预算、锚点和压缩请求同源 |
| `internal/agent/request_progress_test.go`、`internal/chat/actor_compact_budget_test.go`、`actor_compact_trigger_test.go` | 同时观察旧桶与新桶、压缩重置、参数拒绝重试和实际模型输入；回归 `historyguard`、`llm` 既有契约 |

退出条件：E2E-3、4、15、16 的模型相关断言通过；压缩和参数降级均不能独立推进 ordinal。

#### RP2-C：宿主接线、来源与运行隔离

| 文件 | 改动 |
| --- | --- |
| `internal/chat/commands.go`、`actor.go` | `RunRouteOverride.RouteOrigin`、Clone/Submit/Continue，run 分类与独占仲裁，预览绑定至 `historyCheckpointLoopConfig`，显式锁定早于难度 floor |
| `cmd/aicli/commands/chat_actor_host.go`、`chat_actor_executor_deps.go` | 两条主会话 Actor 构建路径接入 `applyLocalChatRequestPhases`；核对 `chat_actor_registry.go`、`chat_schedule_executor.go`、`connector_host.go` 的来源 |
| `frontend/src/types/runtime/chat.ts`、`frontend/src/hooks/workspace/` 下 `use-runtime-model-catalog.ts`、`use-workspace-agent-chat-turn.ts`、`agent-chat-turn/use-reasoning-effort.ts`、`agent-chat-turn/turn-bootstrap.ts` | 保留选择来源并按 §5.4 构造实际请求；仅传递来源，不新增阶段设置 UI |
| `internal/api/runtimeapi/agent_chat_request.go`、`handler.go`、`agent_chat_actor.go`、`handler_executor.go`、`connector_host.go` | 解析可选来源，Web 原始意图与解析值分传；按 §5.6 回归 Actor 分流与 `agent_chat_loop.go` 独立执行，不给直连注入策略 |
| `internal/api/runtimeapi/session_agent_build.go`、`session_runtime_support.go` | `mainAgentRequestPhasesConfig` 与 `applyAPISessionRequestPhases` 接主会话，保留任务路由来源 |
| `internal/runtimehost/team_summary.go`、`session_context.go` 及相关测试 | 验证原 lead、独立摘要、绑定任务和恢复时的来源，不改变 Team 调度规则 |

退出条件：E2E-5、8、9、13、14、17、22 及入口矩阵的正反例通过；不能只测克隆后的布尔值。

#### RP2-D：持久化、恢复与显式清空

| 文件 | 改动 |
| --- | --- |
| `internal/chat/actor.go`、`session.go`、`manager.go` | 传播已提交计数，防止 checkpoint/旧快照覆盖；集中显式清空操作，保持普通替换、rewind 与 fork 语义 |
| `internal/chat/session_storage_factory.go`、`lazy_session_storage.go`、`sqlite_storage.go` | 明确原子清空契约、包装转发和事务删除；非快路径副本一次提交，故障注入验证回滚 |
| `cmd/aicli/commands/chat_command_unified_migration.go`、`chat_history.go`、`chat_session.go`、`internal/api/runtimeapi/handler.go` | 本地、ACP、HTTP 清空串行化与提交后刷新，失败时不得发布半清空状态 |

退出条件：E2E-7、20、21、24 通过；分别以 live session 和重新打开的 SQLite 为证据。

#### RP2-E：事件与分析库

| 文件 | 改动 |
| --- | --- |
| `internal/agent/loop.go`、`main_agent_request_phase.go` | 统一 started、两条 finished 及 route/告警字段，首次或变化才发 applied |
| `internal/events/main_agent_routing.go`、`contract.go`、`internal/runtimeobserve/known_types.go` | 注册告警常量、通道、类型及契约测试 |
| `internal/cacheanalytics/types.go`、`record_builder.go`、`collector.go` | 可选字段、in-flight 快照、终态归一化及 orphan 分支 |
| `internal/usageanalytics/ingest.go`、`ingest_routes.go` | 订阅与分派、终态记录构建、warning 和回退落盘、阶段路由幂等键；不新增专列 |

退出条件：E2E-23、25 通过，E2E-10、11、18 的事件与落盘断言齐全；旧事件幂等键不变。

#### RP2-F：跨宿主 E2E 与回归

- 新增 `internal/agent/main_agent_request_phase_e2e_test.go`；在 CLI、runtimeapi、chat、runtimehost、events、cacheanalytics 和 usageanalytics 包维护对应链路测试。不要用 Loop 单测代替实际宿主入口。
- 退出条件：§9.2 的 E2E-1 至 E2E-27、§9.3 回归全部完成，按 §9.4 留存可核对的请求、存储及事件证据。未完成前继续标记未验收，不提前实施 RP3/RP4。

### Phase RP3：TUI 会话开关命令（后续，不在首版范围）

| 文件 | 改动 |
| --- | --- |
| `backend/internal/agentconfig/`（可选） | 新增会话开关 override 结构/编解码（独立于 session routing override）或放 `requestphase` 包；解析有效 enabled = session override > config |
| `backend/cmd/aicli/commands/chat_request_phases_command.go`（新增） | `/request-phases [status\|on\|off\|reset]` 解析、状态投影、会话上下文读写、错误文案 |
| `chat_runtime_command_registry.go`、`chat_slash_command_catalog.go`、`chat_slash_argument_completion.go`、`chat_command_result.go`、`command.go`、`chat_busy_*` | 注册、补全、分派、忙时策略、输出类别 |
| `chat_actor_host.go` / `chat_actor_registry.go` | 会话覆盖写入后刷新语义：下一次 turn 重建 actor；在途 turn 延迟重建不打断 |
| runtime API（可选） | 会话读取接口展示有效开关/计数；写入接口待产品确认，暂不实现 |
| 测试 | 命令解析/状态、子会话拒写、busy 策略、actor 重建、开关优先级、`off` 后阶段不在下一 turn 生效、`on` 续接计数 |

### Phase RP4（后续可选）

- 阶段字段扩展到 `max_tokens` / `temperature` / `thinking`；
- 复用 `modelrouting` 的候选链与健康门禁；
- 会话/工作区级阶段定义覆盖与 `/routing` 面板联动；
- 持久计数与 `usage_requests` 对账/修复工具；
- 前端/runtime-server 状态展示。

---

## 9. 测试计划与验收标准

### 9.1 单元测试

**配置（`agentconfig`）**
- nil / disabled / enabled 空 phases / 首段不是 1 / 重复 `from_request` / 乱序 / `from_request<=0` / 空 provider / 空 model / 合法多阶段 / disabled 但 phases 非法仍报错；
- `aicli.main_agent.routing.enabled=true` 且 `request_phases.enabled=true` → 校验错误，错误包含两节路径；
- `reasoning_effort` 空白 trim；`CloneMainAgentRequestPhasesConfig` 深拷贝后修改副本不影响原对象。

**纯解析与计数（`requestphase`）**
- `MatchPhase`：ordinal=1 命首段；ordinal=20/21 边界；超过最后阈值仍命末段；单阶段；空/非法配置返回 ok=false；
- `DecodeCounter`：内存 struct 与 JSON map 两种形态；session ID 不一致 → 0；负值/非法 JSON → 0 不 panic；
- `1 → 21 → 101` 合法；`from_request > MAX` 拒绝。`Completed` 为 MAX−1、MAX、超限整数时下一 ordinal 均为 MAX，不溢出。缺键、fork、损坏计数按 §5.7 区分；预览不写入。

**运行态（`agent` / `chat`）**
- 覆盖缺 reader、缺 writer、无可信会话 ID、ID 与载体不一致；只能跳过，不能每个 turn 都从 1 重跑。与有效载体内存有 fork 旧值的情况分开验证。
- 重复 prepare 不提交；dispatch 消费 pending 一次；step 相同也可进入下一段。别名归一、同 provider 不同模型、不同 provider 同名模型分别验证桶隔离。

### 9.2 集成 / E2E（真实宿主链路 + mock provider）

参考 `backend/internal/agent/main_agent_routing_e2e_test.go`，阈值可缩为 2/3。模型侧用录制型 mock provider 在每个 attempt 入口深拷贝实际请求，避免降级后原地修改污染证据；宿主用真实 handler/Actor，持久化用临时 SQLite。按用例核对请求、事件、重载计数和分析库，不接受仅断言 `loop.config`。E2E-13 至 E2E-17 为 P0，其余新增项为 P1，均属首版必验。

| 用例 | 断言 |
| --- | --- |
| E2E-1 基本阶段切换（跨 turn） | 配置 `from_request:1→A`、`from_request:3→B`；发 5 次请求，provider/model/effort 依次为 A,A,B,B,B；第 3 次准备时 `completed=2`，started 时为 3 |
| E2E-2 turn 中途切换 | 同一 turn 用 tool call 循环发多次请求；第 2 次请求后跨过阈值，第 3 次请求在压缩判断前应用 B；不等待 turn 结束 |
| E2E-3 preflight 同源 | 阶段 B 为不同 model/context 能力；断言第 3 次请求的 preflight 预算/模型解析读取 B（参考 `TestMainAgentRoutingPreflightReadsLiveRoute` 的捕获方式） |
| E2E-4 compaction 不重置 | 连续请求间触发 active-turn/context 压缩；压缩前后的 `completed` 连续，压缩辅助 LLM 调用不计入；阶段不因压缩回到首段 |
| E2E-5 隔离 | 子会话（非 base session）/子 Agent 不接线阶段配置，route 不受策略影响；父会话计数不受子 Agent 请求影响 |
| E2E-6 计数时点 | transport、参数降级、截断升级重试只 +1；Runtime 校验拒绝（未触网）、错误、超时、取消在提交后仍 +1；Loop 校验、preflight、等待在提交前退出不计且无 applied |
| E2E-7 会话生命周期 | 持久化上下文后 resume 同 session 继续当前计数；新 session ID 从 0；fork 复制 context 但新 ID 从 0；`/clear` 清空后从 0；rewind/backtrack 不回退 |
| E2E-8 显式覆盖 | 显式路由锁定时不读写计数，只报一次 `explicit_route_override`；只传执行选项的 override 不阻止策略，执行选项仍生效 |
| E2E-9 难度路由冲突 | 运行期直接构造 `MainAgentRouting.Enabled=true` + 阶段配置：阶段跳过且发 `difficulty_routing_active` 跳过事件；请求仍按难度路由逻辑工作 |
| E2E-10 不可用 provider | 首段 provider 未注册：使用完整基线，提交计 1，应用阶段明确为 0，记录 `provider_unavailable`；若 preflight 拦截则无计数、无回退 dispatch 事件 |
| E2E-11 关闭零变化 | `enabled=false` 与无配置：正常请求不读写 `CounterKey`、无阶段事件或 JSON 字段；固定时钟与 ID 后请求序列、难度路由及压缩行为与旧路径一致 |
| E2E-12 run 结束还原 | 成功、失败、取消及 prepare 后提前退出均恢复基线（含空值）；复用 Loop 无 pending、writer 或降级记忆泄漏，宿主配置不变 |
| E2E-13 Web 默认路由 | 覆盖真实 `prepareAgentChatTurn` 自动填值并标 baseline、会话恢复，以及 API 省略三字段再由服务端补齐。流式与非流式 Actor 均按 A→B 切换；核对请求体、provider 和计数 |
| E2E-14 Web 显式单字段 | 分别主动指定 provider、model 或 effort（含与默认值相同），即使另两项自动填充也不得标 baseline；无标记旧客户端指定单字段同样锁定。整 run 不计数，下一独立普通 run 续接 |
| E2E-15 跨模型压缩状态 | A 大窗口、B 小窗口，预置不同桶与阈值；Actor 首轮、工具后、无工具续轮均按 B 的预算、roundLimit、roundByRequest 和进度处理。覆盖 request/turn 模式切换与阈值归零；压缩只重置目标桶 |
| E2E-16 参数降级隔离 | 分组让 A 拒绝 effort、thinking、temperature、并行工具；B 首次请求仍收到 `high` 及各自应有参数。切回 A 保留 A 的降级记忆，内部重试不多计 |
| E2E-17 三种来源同时存在 | 阶段开启 + workspace/session 难度覆盖 + 显式路由：只用显式目标，无 floor 改写或难度工具，无计数。去掉显式后难度独占；再关闭难度后阶段续接 |
| E2E-18 不可用中间阶段 | 按 §5.5 提交 5 次，实收 A,A,A,A,C，计数 1..5；第 3/4 次命中 2、应用 1，有回退原因。另测第 4 次恢复 B 和新 run 回退基线 |
| E2E-19 配置写入互斥 | CLI/API 在阶段开启时尝试配置层开启难度（含跨层继承、旧快照、main/sub 联合补丁）；报两节路径，文件字节、快照及 actor 均不变；workspace/session 合法覆盖可用 |
| E2E-20 关闭期间清空 | 已累计→关闭→显式 clear→重启用；CLI/ACP/HTTP 在内存与重载后均无该键，下一 ordinal=1。对照不 clear 则续接 |
| E2E-21 清空失败 | SQLite 删消息后、提交前注入失败；另测普通 Update 失败。原历史与计数同时保留。提交后刷新失败则重载已清状态，旧快照不得写回 |
| E2E-22 Team 辅助隔离 | 原 lead 最终摘要、独立重试、恢复和绑定任务即使没有显式模型也不接入；前后两次 lead 正常主对话序号连续 |
| E2E-23 分析库落盘 | 真实 collector 消费成功、失败、仅 started 后中断及回退事件；按请求 ID 查询 `usage_requests.record_json`，字段与快照一致（含基线 0）；`usage_routes` 的 applied 与 warning 可区分，关闭时无新增字段 |
| E2E-24 Actor 与进程恢复 | 分别在成功和已提交失败后完成保存，销毁 Actor、关闭并重新打开 SQLite，重建宿主后 Continue/新 turn 按下一 ordinal 选段；模拟保存失败只承诺最后已落盘值 |
| E2E-25 同 step 仅 effort 切换 | 两次 dispatch 的 trace、step、provider、model 相同，仅阶段 effort 变化；两条应用记录都入库，重放后仍两条，饱和序号也不碰撞 |
| E2E-26 跨阶段工具续轮 | A 发起真实工具调用，工具执行一次；B 实收匹配调用 ID 的工具结果并完成回复。检查历史顺序、无重复工具副作用、无额外 dispatch |
| E2E-27 兄弟键保护 | CLI/API 写入、只改 sub、清除 `main_agent.routing` 后，文件和 handler/CLI 快照均保留独立的 `request_phases` 副本；Actor 重建仍可读取 |

### 9.3 宿主接线与回归测试

- `cmd/aicli/commands`：
  - `applyLocalChatRequestPhases` 只在 `isBaseSession=true` 时写入 `loopConfig`；disabled 不写入；
  - `session.Config` 的 `request_phases` 修改后新建 actor 生效；
  - TUI 与 ACP 分别验证普通主会话切换、`/clear`/`/cls` 删除已有 `CounterKey`，不改变既有清理规则或误删无关 context；provider 直连不接管。
- `internal/api/runtimeapi`：
  - `cloneAICLIRoutingConfig` 克隆 `RequestPhases`（引用不共享、修改副本不影响原配置）；
  - `syncAICLIRoutingSnapshot` / routing 写入路径后 `request_phases` 仍在快照中（防快照丢失）；
  - 从原始 HTTP 请求走到 `buildSessionLoopConfigFor` 和真实 Actor，验证默认来源、显式单字段、主/子会话、Submit/Continue、流式/非流式；
  - 强制 `agentChatUsesSessionActor=false`，含有 session 的直连 ReAct、无 session 和非 ReAct；两个直连构建分支均不读写阶段键、不产生阶段记录。
- `internal/chat`、`internal/runtimehost`：验证 pre-turn 预览不提交、Team run 分类、同会话串行与多会话隔离、清空事务与旧快照防回写。
- `internal/events`、`internal/runtimeobserve`、`internal/cacheanalytics`、`internal/usageanalytics`：
  - `main_agent.request_phase_skipped` 在 contract 常量/注册表/known_types 三方一致；
  - `usage_routes` 同时保留应用和告警，`request_phase_ordinal` 与 `llm_request_id` 避免同 step 冲突；
  - live collector 与 `usage_requests.record_json` 对成功、失败、中断、缺 started 及重复投递给出一致的可选字段。
- `frontend/`：实施后执行 `npm test -- src/hooks/workspace` 与 `npm run build`；覆盖自动填值、主动指定、缓存恢复和序列化。E2E-13/14 须以真实请求构造器输出联验，不能只手写空字段的 HTTP fixture。
- RP2-F 后端回归命令（实施后在 `backend/` 执行，留存包名、测试名与失败详情；有既有失败时须提供同环境基线对照，不能把部分通过记为全部验收）：

```bash
go test -count=1 ./internal/agentconfig ./internal/requestphase ./internal/agent ./internal/chat
go test -count=1 ./internal/api/runtimeapi ./cmd/aicli/commands ./internal/runtimehost
go test -count=1 ./internal/historyguard ./internal/llm ./internal/chatcore
go test -count=1 ./internal/events ./internal/runtimeobserve ./internal/cacheanalytics ./internal/usageanalytics
```

### 9.4 验收标准（DoD）

- [ ] **RP1**：加载和锁内写前校验一致；双开不落盘，清除难度路由保留阶段兄弟键与深拷贝快照。
- [ ] **RP2-A**：按逻辑 dispatch 唯一提交，重试不重复、提交前失败不计、提交后失败和回退计入；turn 中途能跨段，退出还原。
- [ ] **RP2-B**：首轮与续轮的压缩桶、能力和 preflight 与实际模型一致；以 mock provider 实收参数证明四种降级记忆隔离。
- [ ] **RP2-C**：Web 默认值不锁定，显式覆盖与难度路由按 §5.4 排他；§5.6 各入口、Team 辅助运行和子会话正反例通过。
- [ ] **RP2-D**：重开 SQLite 后计数正确；新会话/fork/显式清空从 0 开始，压缩和 rewind 不回退；清空失败无半提交。
- [ ] **RP2-E**：事件契约、成功/失败/中断终态与 warning 实际落库，回退可追溯，重放幂等且不覆盖同 step 不同请求。
- [ ] **RP2-F**：E2E-1 至 E2E-27 各有对应测试和执行证据，§9.3 回归通过；nil/disabled 不读写阶段计数，不产生阶段事件、分析字段或模型请求差异。
- [ ] **范围**：配置文件唯一入口、默认关闭；无阶段命令、HTTP 写面板、候选链或额外请求账本，RP3/RP4 未提前交付。

---

## 10. 风险、边界与回滚

| 风险 / 边界 | 影响 | 缓解 |
| --- | --- | --- |
| **prompt cache 命中下降** | 切换 provider/model/effort 后前缀缓存可能失效，阶段边界产生额外成本 | 控制阶段数量；切换本身不改写历史、不推进 `prompt_cache_epoch`，但不保证不同 provider 的序列化前缀或缓存命中一致 |
| **计数持久化崩溃窗口** | turn 中途进程崩溃时，未落盘的部分请求计数可能丢失；恢复后阶段可能倒退 | 与 `RequestProgress`/prompt epoch 同级的 soft 一致性；如需精确可在后续实现逐请求持久化回调或 start 时用 `usage_requests` 对账 |
| **配置快照/actor 陈旧** | 配置文件修改后已在运行 actor 不自动生效；runtime-server 快照漏拷会静默失效 | 复用现有 actor 重建/失效机制；`cloneAICLIRoutingConfig` 深拷贝 `RequestPhases` 并加回归测试 |
| **模型能力/effort 不支持** | 新阶段模型不支持该 reasoning effort 或模型名错误 | 配置校验 provider/model 非空；运行期 provider 可解析性检查；其余沿用现有 provider 兼容降级；必要时后续接入 `llm.GetCapabilities` |
| **双动态源冲突** | 阶段策略与 `predict_task_difficulty` 同时改 route 造成振荡或不可预测 | 全局双开 fail-fast；运行时明确 `difficulty_routing_active` 跳过并告警；v1 不做混合编排 |
| **重复计数 / 漏计数** | runtime 内部重试导致提前切阶段，或 meta-only 续轮未计数 | 计数点固定为 `think()` 逻辑请求 dispatch；参数降级/截断升级在同一 `think` 内不重复；E2E-6 覆盖 |
| **同一步多次请求** | `step` 号复用，事件幂等键冲突 / 观测误判 | 计数器在 `think()` 内按请求递增；事件 payload 带 `request_phase_ordinal` 并纳入 routes 幂等 key；`usage_requests` 每请求有独立 `llm_request_id` |
| **手选模型被策略覆盖** | 用户执行 `/model` 后以为立即生效，但阶段策略仍接管 route | 首版文档写明只更新基线；RP3 再提供状态与 `/request-phases off`；后续可在 `/model` 输出提示（不改变既有语义） |
| **清空时历史与计数不一致** | 分次提交或旧快照覆盖导致错误续接 | §5.7 原子清空、提交后刷新，E2E-20/21 验证关闭态与失败回滚 |
| **入口差异** | 独立 ReAct 不计数，旧客户端若回填默认值但没有来源标记会被识别为显式 | 按 §5.6 明示支持范围；E2E-13/14 校验原始请求与最终请求，不根据默认值相等推断来源 |
| **大阈值/长会话溢出** | `completed` 极端增长溢出 | 按 §2.2 先比较后递增，饱和后保持末段，按请求 ID 区分事件 |
| **既有测试对 `LoopReActConfig` 的逐字段断言** | 新增字段/`ExplicitRouteOverride` 导致旧比较测试失败 | 按新增契约更新测试，不为了旧测试恢复旧行为；先跑 `chat`、`agent`、`runtimeapi` 相关包 |
| **回滚** | 需快速撤回功能 | 先将 `enabled` 设为 false 并重载配置、重建空闲 Actor；在途 run 完成后再切换。用 E2E-11 核对新请求无阶段字段、计数不再增长。降级旧二进制前移除新配置节，保留已有上下文键和审计记录，无需清历史或回滚表结构 |

---

## 11. 开放项（不阻塞 RP1/RP2 开工）

| 编号 | 待确认项 | 当前方案默认值 |
| --- | --- | --- |
| O1 | RP3 命令名与别名：`/request-phases` vs `/phases`；是否需要 `--json` | `/request-phases`，支持 `status`/`on`/`off`/`reset`，`status --json` 可选 |
| O2 | 后续是否扩展到非 Actor 的持久会话 ReAct | v1 不接入；扩展前须先明确会话独占与唯一写入点 |
| O3 | 后续是否增加崩溃级精确计数 | v1 仅恢复最后成功保存的上下文，不增设账本 |
| O4 | 运行期是否需要在 `provider_unavailable` 时自动选择候选/回退基线之外的健康路由 | v1 保持当前/基线并告警；候选链留给后续复用 `modelrouting` |
| O5 | 是否需要在 `usage_routes` 中显式记录 run 结束的阶段基线还原 | v1 不新增/不复用 `route_cleared`，仅内部还原；后续按审计需求再扩展 |

---

## 12. 一句话总结

首版仅通过 `aicli.main_agent.request_phases` 配置文件开关启用：持久主对话 Actor 先区分默认与显式路由，再按独立会话计数于压缩判断前确定下一请求的实际模型并绑定相关状态，在逻辑 dispatch 时只计一次，允许 turn 中途切换。
