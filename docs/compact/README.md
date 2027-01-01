# Auto Compact 实施方案

## 目标

`ai-agent-runtime` 根据模型能力和会话历史决定何时压缩。前五种模式可配置到模型，`handoff` 仅用于手动命令和会话 API。

| 模式 | 名称 | 如何缩短上下文 |
| --- | --- | --- |
| `auto` | 自动选择 | 遵循模型配置和能力，原生接口不可用时尝试模型摘要 |
| `summary` | 模型摘要压缩 | 通过普通模型接口（Codex 的 `/responses`）请求摘要，客户端重建历史；不是离线运行 |
| `native` | 原生协议压缩 | 调用供应商的专用接口（Codex 的 `/responses/compact`），回放返回的压缩状态 |
| `deterministic` | 本地规则摘要 | 不请求模型，按规则提取要点并替换当前上下文 |
| `custom` | 自定义文件交接 | 以普通对话生成交接文档，按续接提示词读取文件；Codex 是否保留线程和预算内的用户意图由 `compact_session_strategy` 决定 |
| `handoff` | 新会话交接文本 | 从可读对话生成纯文本，不请求模型、不替换历史、不新建会话 |

升级时请将 `auto_compact_mode`、命令和 API 中的旧值 `local` 改为 `summary`，`remote` 改为 `native`。能力开关 `supports_remote_compact` 的名称不变。

实现要点：
- 先落地 `pre-turn auto compact`；`mid-turn compact` 现已在 ReAct 循环中可用。
- 压缩结果会替换并持久化有界的 prompt projection；SQLite canonical transcript 采用追加写，不会因 compact 丢失压缩前原文。
- 压缩阈值按 `provider -> model_capabilities -> model` 解析，不再使用全局固定 token limit。
- 普通 prompt 组装不再默认执行 recent-window / ledger / summary 重组；只有显式 compact、达到阈值的 session compact 或发送前 preflight 压缩才允许缩短要发送的 prompt。
- `aicli` 状态栏里的 `ctx used` 表示最近一次 LLM API 响应确认的 active context 大小，由 provider usage 的 `total_tokens` / input+output 口径确认；普通请求只允许递增，只有 compact / reset / new / clear 允许降低。

## Codex 自动压缩机制分析

`codex` 的自动压缩可以拆成三层：

1. 触发层
   在真正发起下一次模型请求前判断是否需要压缩。
2. 适配层
   根据能力决定使用模型摘要压缩还是原生协议压缩。
3. 投影替换层
   产出 replacement history，并把 live prompt projection 替换成压缩后的历史。

它不是简单的“超过窗口就截断”，而是：

1. 把较早历史交给压缩实现生成 handoff summary。
2. 保留近期消息窗口。
3. 用“压缩摘要 + 近期原始消息”重建历史。
4. 持久化 replacement prompt projection，供后续回合继续使用；canonical transcript 继续保留完整追加历史。

这个结构值得直接借鉴，因为：

- 触发条件和实现方式解耦。
- 模型摘要压缩和原生协议压缩共用同一入口。
- session 语义清晰：继续对话和普通恢复加载压缩后的有界投影，审计、分页和导出读取 canonical transcript。

## 当前仓库的基础能力

当前仓库已经有三块可复用能力：

- `backend/internal/chat/session.go`
  已支持 `ReplaceHistory()`，能承载“压缩后替换历史”。
- `backend/internal/chat/actor.go`
  `SessionActor` 是最接近 Codex `pre-turn compact` 的统一入口。
- `backend/internal/contextmgr`
  已有 compaction summary、recent window、checkpoint 保存与复用能力。

但此前仍缺少两点：

- 没有统一 compact adapter/runtime。
- 没有按 provider/model capability 解析的自动触发阈值。

## 配置设计

### 核心原则

压缩 token limit 必须跟具体模型绑定，不能放在全局 `context` 配置下。

原因：

- 不同模型上下文窗口不同。
- 相同 provider 下不同模型的 context window 可能差异很大。
- 自动压缩的安全触发线必须基于具体模型能力，而不是运行时统一常数。

### 配置位置

压缩阈值配置放在：

`providers.items.<provider>.model_capabilities.<model>`

通过扩展 `ModelCapabilitySpec` 承载：

- `max_context_tokens`
- `auto_compact_ratio`
- `auto_compact_token_limit`
- `auto_compact_round_limit`
- `auto_compact_round_mode`
- `auto_compact_message_limit`（窗口消息数）
- `auto_compact_assistant_turn_limit`、`auto_compact_assistant_turn_reserve`（上游助手轮数）
- `auto_compact_call_limit`、`auto_compact_call_reserve`（上游发送次数）
- `session_requirements`（验收，不触发压缩）
- `auto_compact_mode`
- `compact_session_strategy`（仅 Codex）
- `supports_remote_compact`

示例：

```yaml
providers:
  items:
    openai-main:
      enabled: true
      protocol: codex
      default_model: gpt-5
      model_capabilities:
        gpt-5:
          max_context_tokens: 272000
          auto_compact_ratio: 0.9
          supports_remote_compact: true
          auto_compact_mode: native
        gpt-5-mini:
          supports_remote_compact: false
          auto_compact_mode: auto
          max_context_tokens: 128000
          auto_compact_token_limit: 100000
          auto_compact_round_limit: 20
          auto_compact_round_mode: request
        "*":
          auto_compact_mode: auto
          max_context_tokens: 128000
          auto_compact_ratio: 0.9
```

### 解析规则

当前实现采用下面的解析顺序：

1. 解析当前会话实际使用的 provider / model。
2. 在 `model_capabilities` 中优先匹配精确模型名。
3. 精确模型不存在时回退到 `*`。
4. 如果配置了 `auto_compact_token_limit`，直接使用它。
5. 否则如果配置了 `max_context_tokens`，按 `max_context_tokens * auto_compact_ratio` 计算。
6. 如果 `auto_compact_ratio` 未配置或不在 `(0, 1)` 内，[compactruntime](../../backend/internal/compactruntime/runtime.go) 默认使用 `0.8`。上例中的 `0.9` 是显式配置。

也就是说，默认触发线是：

`floor(max_context_tokens * 80%)`。若实际输入预算更低，触发线还会下调。

### 按计数触发

`auto_compact_round_limit` 是模型级阈值。达到上限后，在**下一次业务请求前**判断压缩；若助手发出工具调用，先收齐这一批结果，再检查续请求。上限为 `0` 或未配置时关闭计数触发并隐藏该段进度，不影响 token 阈值。

| `auto_compact_round_mode` | 当前窗口的计数单位 | 示例（上限 80） |
| --- | --- | --- |
| `turn`（默认） | 同一次模型输入中的 `user` 消息数 + `assistant` 消息数。以 `user` 发送的上下文和摘要也计入。仅含工具调用的助手消息算 1 条；工具结果不计 | `[3+1] 4/80 turn` |
| `request` | 当前 provider/model 成功完成的业务请求数。传输重试、流片段、失败调用和内部摘要不另计。括号仍表示消息数 | `[3+1] msg 2/80 req` |

例如一次提交 2 条提问，再注入 1 条包含 `AGENTS.md` 和环境信息的 `user` 消息。助手用一条消息调用两个工具，收到结果后发出第二次请求，即为表中两种读数。第二次请求生成的回复尚未作为输入发出，不增加右侧数字。本地追加的待发消息也不计。空间不足时只显示总数。

状态栏读取最近一次业务请求的输入快照，不把历次请求相加。相同上下文随工具续请求重发仍只算 1 条；同一消息中的多个内容块也只算 1 条。`system`、`developer` 消息及仅因协议转换而包装成 `user` 的工具结果不计。压缩触发判断则在发送前检查即将发送的窗口。

Codex 用户可以用 `/status` 查看当前窗口、当前模型最近一次成功请求的明细，即使未配置轮数上限也可查看。`Logical history` 是协议转换前的消息数；`Full input` 是转换后的完整输入，工具调用、工具结果和推理项分别计数。账本、团队摘要和知识检索等宿主资料标为参考输入，不算助手正文或新的用户提交。WebSocket 增量帧的项数和字节数单列，不与完整输入相加。底栏只显示简要进度。

切换模型时读取该模型的计数和快照。**会话压缩提交**后所有模型的旧计数一起失效，首次发送前显示 `0/80 turn`，不把刚生成的摘要当成已发送消息。仅重新注入上下文或摘要不会再次触发压缩。SQLite 恢复读取当前窗口，旧记录只有请求次数而缺少输入快照时显示 `-/80 turn`，不按本地转录推算。

### 上游预算与验收

**先区分窗口、线程和本地聊天。** 窗口阈值解决输入过长的问题。保留同一上游线程时，压缩、恢复和切换模型不退还已用额度。只有检查点成功提交且上游线程身份改变，才开启新一代预算和验收；本地聊天的自身累计仍保留。主、子会话使用相同的模型策略，但不共享线程额度或验收证据。

在两个模型编辑器中，进入「配置策略 → 压缩条件 → 上游会话限额（Codex）」设置上限和预留。[模型策略示例](../../backend/docs/config/examples/codex-session-budget.yaml)设置助手上限 80 轮、调用上限 95 次，各预留 5。**不是全局默认值**。启用上游硬上限需使用 Codex `new_session`；具体约束见[配置与继承](../config/aicli-config-load-save.md#模型级上游预算和最低要求)。

1. 发送业务请求前，任一维度达到交接线（例：75 轮或 90 次）就准备交接。两者同时命中也只需一次交接。窗口消息、成功请求数和 Token 阈值可以更早触发压缩，使用同一套「压缩方式」：设为 `new_session` 时，先命中窗口条件也会在压缩提交后更换上游线程。`auto_compact_message_limit` 显式设置时替代旧 `turn` 阈值，`0` 表示关闭这一项。
2. 每次实际 HTTP 发送或 WS 业务帧写出前预占额度。工具执行不扣发送次数；五个结果一起回传算一次，分两次回传算两次。自动重跑复用用户提交身份，但重发仍扣一次。仅握手不计，实际发送的预热和远程压缩请求保守计入；本地 `deterministic` 不发送摘要请求。
3. 预留只供交接使用，不保证足够。硬上限不允许越过；状态不明的发送保守占用额度。旧会话用量未知、交接写入失败或仍有未结算发送时，不得把旧线程当成新线程补发。可先检查 `/status` 中的上游代次、剩余量和阻断原因。

最低要求只检查已启用的条件，全部满足才达标。交互按真实提交批次去重；有效历史看最近一次已确认业务请求的输入，不算刚生成但尚未送回的回复。工具配对要求本线程有声明、调用、成功执行回执和匹配的回传。拒绝不算执行，失败不算成功配对，历史重放不重复累计；证据缺失与明确未满足分开显示。**不为达标额外发送，也不因未达标推迟交接。**

这些数字是本地在可观测发送边界的判断。外部网关内部的额外重发及供应商对预热、部分输出和压缩的计费，仍需用真实上游回执核对。

### Prompt 预算与 context manager

自动压缩阈值和发送前的 prompt 预算使用同一组 provider/model capability 语义。ReAct 每次发起模型请求前，会先解析一个有效 prompt 预算，并把它传给 `contextmgr.Manager.Build()` 作为观测和后续 preflight 的预算来源。

当前实现里，普通 `contextmgr.Manager.Build()` 默认保留完整原始 history，不会因为 balanced profile 的 `MaxPromptTokens=12000`、`MaxMessages` 或 `KeepRecentMessages` 提前裁掉长会话目标。recent-window / ledger / summary 重组由 `BuildInput.EnablePromptCompaction` 显式打开；生产请求路径默认关闭这条 prompt-view compaction，避免在 session-level compact 前破坏 provider prompt cache 或导致 `ctx used` 从大到小抖动。

压缩 replacement 不只保留模型生成的 handoff prose。`active_goal`、`todo_state`、`fact_ledger`、`team` 等 durable world-state 会按 stage 保留最新快照：
- `summary`：回合前和回合中都放在摘要之后、工具回放之前。
- `native`：只接收检查点，不重放服务端回显的旧提问或旧回答。系统消息和持久快照取自本地。同一作用域使用原生检查点，不额外发送一份文本摘要。

若 mid-turn compact 后 active turn 中出现 compaction checkpoint 且仍缺少 `fact_ledger`，下一次 context build 允许 append-only rehydrate 权威 ledger；普通 ReAct tool replay 不会因此反复注入。workspace / recall 等瞬时投影仍不跨 compact 钉住，由下一轮按需重新构建。（ledger 自身的边界见下文「Fact ledger 的边界」。）

解析顺序：

1. 如果配置了 `context.maxPromptTokens`，它表示用户显式硬上限，优先级最高。
2. 否则如果模型 capability 配置了 `auto_compact_token_limit`，使用该值。
3. 否则如果模型 capability 配置了 `max_context_tokens`，按 `max_context_tokens * auto_compact_ratio` 计算。
4. 否则如果 provider 暴露了 `MaxContextTokens`，[ReAct 预检](../../backend/internal/agent/loop.go) 按 provider context limit 的默认比例 `0.8` 计算。
5. 最后才使用 `context.fallbackMaxPromptTokens`；如果该配置为空，则使用内置默认 `32000`。

Provider 未返回 usage 时的兜底估算使用 `internal/tokenestimate`：按字符类别（ASCII 词、数字、符号串、空白、CJK/假名/谚文、西里尔、其它文字、emoji）分别定价，常量对齐 tiktoken `cl100k_base`/`o200k_base` 与 Anthropic tokenizer 的实测比例（校准语料平均相对误差约 12–14%）；消息框架按 OpenAI cookbook 公式（每条 3 + name 1 + 回复引导 3）。provider 返回的 `prompt_tokens`/`input_tokens` 始终优先，估算只用于缺失时的门禁与快照。

`context.profile` 仍然控制组织策略，例如 recall 数量、observation 数量和 ledger/summary 策略；但 recent-window / ledger / summary 对原始 history 的重组只在显式允许 prompt compaction 时生效。它不再单独把已知大上下文模型的 prompt 预算压到 12k，也不在普通请求里缩短历史。需要主动限制请求大小时，应配置 `context.maxPromptTokens`，并依赖 preflight / session compact 在发送前处理。

在实际加载的运行配置中设置兜底预算，例如用户层 `~/.aicli/runtime.yaml`。配置选择见[操作手册](../user-guide/README.md#33-配置搜索路径)。

```yaml
context:
  fallbackMaxPromptTokens: 32000
```

### Fact ledger 的边界（2026-10-28 收敛）

fact ledger 是**压缩之后的残留声明层**，不是第二份 transcript：

- **只在替换历史提交后写账本**：`compactruntime` 通过
  `contextmgr.Manager.PrepareCompactionLedger` 准备检查点和事实。
  宿主提交新窗口后才调用 `Result.PublishCommitted()`；丢弃候选不会发布这些内容。
  工具调用不再写入账本——工具执行属于过程产物：压缩前它原样在 tool result 里，
  压缩后其结论由 summary 承载（模型摘要 prompt 已要求 decisions / constraints /
  critical references / pitfalls / remaining work），超大原文由 artifact 归档 +
  `artifact_read` 按需取回，重复读由工具层 file-read ledger 拦截。
- **只存声明式 kind**：`constraint`、`decision`、`remaining_work`、`open_question`、
  `failure`、`goal`、`completed_action`。`execution`/`test_result`/`state_change`/
  `runtime`/`workspace` 在读取侧过滤，因此旧版本留下的历史行无需迁移即不再注入。
  kind 过滤已**下推到存储**（`artifact.Store.LoadMemoryEntriesByContentKind`，用
  `json_extract` 谓词），因此读窗口按"匹配行数"计——实测被 387 行过程产物压在最底部的
  声明式事实现在可以被读到。
- **只采集用户断言**：agent 自己的叙述（它做的决策、踩的坑、进度复述）本就是压缩摘要
  被要求承载的内容，再存一遍等于把模型自己的话换个标签还给它（实测出现过
  `- [rule] assistant requires: Let me do final due-diligence...`）。
  旧 writer 已经写进去的行由读侧三道兜底拦掉：`narratedFactSubject`（Subject 是发言角色）、
  `selfIngestedFactValue`（内容本身就是账本/检查点渲染，账本在吃自己）、
  以及对 `failure` 行复用的 `reportsACleanResult`（"848 passed / 0 failed" 曾被词汇
  启发式判成 pitfall）。
- **只在跨过压缩边界后注入**：`transcriptHasCompactionBoundary` 或本轮处于压缩压力。
  此前实现无条件注入，而本文件同时声明生产请求路径默认关闭 prompt-view
  compaction——即账本在它声称的理由从未成立的路径上每轮都发；本次修正使代码与文档一致。
- **增量下发**：transcript 中仍存在的 `fact_ledger` 消息已宣告过的 fact id 会被跳过
  （`announcedFactIDs`），携带它的那条消息自身被压缩掉后才重新宣告。

同一候选的发布回调只执行一次。配置持久化账本时，SQLite 会话存储将待交付内容与新窗口写入同一事务。
如果进程在交付完成前退出，[账本队列](../../backend/internal/chat/compact_ledger_outbox.go)会在下次使用同一会话时核对用户、会话代数和目标存储，匹配后重试，成功才删除记录。
内存存储不提供跨进程恢复。项目记忆刷新使用[独立队列](../../backend/internal/chat/compact_refresh_outbox.go)。

- `summary`：新建摘要检查点时，从参与摘要的非系统消息中提取事实。交付时先保存检查点，再追加事实。
- `native`：provider 只回 projection，客户端看不到摘要正文。`NativeAdapter.Compact` 在
  `mergeDurableWorldState` 之后按消息身份做差集（`droppedCompactionInput`），只把
  **provider 删掉且没有被 durable 重钉回来**的那些轮次交给 `PrepareCompactionLedger`。
  provider 保留的轮次不记账（它仍然可见，记账就是重复）；同一边界重复触发也不会堆副本
  （FactID 由 entry SourceHash 稳定派生，落库 `ON CONFLICT DO NOTHING`）。
  回归：`TestMaybeCompactRemoteRecordsDeclarativeResidueOfDroppedTurns`、
  `TestMaybeCompactRemoteFactResidueIsIdempotent`、
  `TestMaybeCompactRemoteRecordsNothingWhenProviderKeepsTurns`。

仍未接通：账本存储仍是 append-only、无 TTL。本次只切断新的过程产物写入并在读取侧过滤，
存量行清理需要单独的修剪任务。

> 以上“未接通/未做”项均为**有意停止投入**，不是遗漏。决策依据、实测产出量
> （≤1 条声明式事实 / 压缩会话）与重启条件见
> [docs/agent-memory/11-fact-ledger-convergence-decision.md](../agent-memory/11-fact-ledger-convergence-decision.md)。
> 复测配方在该文件第 7 节，勿重新推导。

另有一处**既有**缺口（非本次改动引入）：`cmd/aicli/commands/chat_core.go` 的 shared-chat 路径以
`compactruntime.New(llmRuntime, nil)` 构造适配器，而 `summaryCheckpointStore(nil)` 返回 nil，
因此该路径在改动前就不会持久化 summary checkpoint，改动后也不会写入声明式事实——它一直是
"无持久化"状态，行为未变。actor / runtimeapi / agent loop 三条主路径都传入非 nil manager，
声明式事实正常写入。

### 模式解析规则

压缩模式也按 model capability 解析，但它和 token trigger line 是两件事。

Codex 协议不代表站点支持 `/responses/compact`。在模型编辑器的「自动压缩 → 原生压缩接口」中，或在 `providers.items.<provider>.model_capabilities.<model>` 下配置 `supports_remote_compact`：

| 开关 | 自动选择 | 手动 `/compact native` |
| --- | --- | --- |
| 省略（继承） | 可从模型卡补入；没有能力声明时默认 `summary`，已有 `auto_compact_mode: native` 仍可尝试原生接口 | 可尝试 |
| `true`（启用） | 模型策略为 `auto` 时优先尝试 `native` | 可尝试 |
| `false`（关闭） | 跳过原生接口，即使模型策略是 `native` 也改用 `summary`；刷新模型卡保留关闭设置 | 不发请求，返回 `remote_compact_disabled` |

`auto_compact_mode` 选择策略，`supports_remote_compact` 控制能否使用原生接口。自动触发或 `/compact auto` 时，模型策略指定 `summary`、`deterministic` 或 `custom` 就直接采用该策略，不因开关开启而改用原生接口。显式 `/compact native` 只测试原生路径，不自动降级。

### 压缩后会话（仅 Codex）

两个模型编辑器的“压缩后会话”与“自动压缩模式”分别控制**成功后如何续接**和**如何生成检查点**。手动、轮前、轮内及超限恢复共用这一策略。改变配置只影响下次成功提交；失败不会提前切换身份。本地聊天记录、任务和工具权限不变。

| `compact_session_strategy` | 上游行为 | 恢复内容 |
| --- | --- | --- |
| `codex`（默认） | 保留线程、根线程和基础缓存键，推进窗口号 | 预算内的原始用户意图、检查点、可用的配对工具记录和未处理输入 |
| `new_session` | 新建上游线程，窗口从 0 开始 | 稳定指令、当前环境、可移植摘要或文件续接提示、未处理输入；不重放已处理的用户问题、旧工具调用和旧助手消息 |

例如前两轮已完成、第三轮尚未发送：默认 `codex` 在生成模型摘要时带上当前会话的稳定指令和环境，恢复时把会话上下文放在最后一条预算内保留的原始问题前（没有保留问题时放在检查点前）。`new_session` 不插入第一、第二轮问答，第三轮仍发送一次。摘要本身可能概括旧问题；若不希望摘要正文进入新会话，请选择 `custom` 文件交接配合 `new_session`，用续接提示指定按需读取的文件。文件交接也可配合 `codex` 沿用线程。

直连和网关都先查请求模型名（含别名），再查 `*`；两者都没有能力卡时才回退到映射目标。模型卡未指定会话策略时继承 `*`，默认使用 `codex`。选择“继承”移除模型字段。旧版已有 `custom` 且无显式策略时保留新会话行为；编辑器首次保存后记录 `compact_session_version: 1`，再清空时不会重复迁移。手写新配置可直接标注版本或显式指定策略。

`new_session` 不可与 `native` 同用。选择 `auto` 时如原本会调用原生接口，改用模型摘要，原因是 `new_session_requires_portable_summary`。HTTP 使用无状态重放；WS 压缩后首帧发送完整窗口，不链接旧响应或预热响应。后续增量仍须验证连接、窗口和前缀。

### 自定义文件交接（`custom`）

在 `aicli` 微型 Web 或 `frontend` 的提供商设置中选择具体模型，设置“自动压缩模式 → 自定义文件交接”。两段提示词均为空时，选择该模式会填入可编辑的默认值；切换模式不会覆盖已填写的提示词。保存时两段均须非空。中文默认值如下：

```yaml
providers:
  items:
    my-provider:
      protocol: codex
      compact_session_version: 1
      model_capabilities:
        my-model:
          auto_compact_mode: custom
          compact_session_strategy: new_session
          auto_compact_ratio: 0.75
          auto_compact_prompt: 请将当前会话的交接文档保存到工作区根目录下的 ./.tmp/{{file}}，简要说明任务目标、已完成工作、未完成事项、关键注意事项及下一步操作。
          auto_compact_resume_prompt: 阅读工作区根目录下的 ./.tmp/{{file}}，了解之前的工作进度，继续执行未完成的任务。
```

**默认目录**：两段提示词都使用工作区根目录下的 `./.tmp/{{file}}`，不是系统临时目录。目录由提示词约定，运行时不强制指定。请在同一工作区续接，并将文件保留到读取完成。

**自动文件名**：`{{file}}` 只代表文件名，不含目录。任一提示词中出现 `{{file}}` 时，运行时用同一个 `HANDOFF-<UUID>.md` 替换两段中的所有占位符，并在 `write` 工具说明中提供文件名。模型按提示指定写入目录，工具按生成的文件名新建文件，不覆盖旧文件。运行时不再把模型回复直接保存到工作区根目录。

**自定义目录**：在两段提示词中写明同一路径。例如将默认的 `.tmp` 改为 `tmp`：

```yaml
auto_compact_prompt: 请将目标、进度和下一步写入 ./tmp/{{file}}。
auto_compact_resume_prompt: 阅读 ./tmp/{{file}}，继续执行。
```

**固定路径**：两段都不含 `{{file}}` 时，原样发送提示词，不解析自然语言路径，不额外生成 `HANDOFF-*.md`。例如：

```yaml
auto_compact_prompt: 请将目标、进度和下一步写入 notes/next.md。
auto_compact_resume_prompt: 读取 notes/next.md，继续执行。
```

**写入权限**：交接提示词无需指定工具。运行时要求模型调用一次宿主的本地 `write` 工具写入完整文档，并遵循工具权限、审批和工作区限制。仅允许 `apply_patch` 不够。获准写入时可创建缺少的父目录。固定路径可能覆盖同名文件，请使用专用路径。

只有收到与正文匹配的成功回执后才续接；工具不可用、拒绝授权、只回复文本、生成的文件名不匹配或请求多个工具时，均不替换历史。已保存的提示词不会自动更新；若旧提示词要求“只输出正文”，请改为要求将交接文档写入指定路径。

- 沿用比例、token 或轮次阈值。请为交接请求预留上下文和输出空间。可用 `/compact custom` 提前触发，也可用 `/compact auto` 采用当前模型策略。
- 本地仍在同一聊天记录中，保留系统指令和待处理输入。上例新建上游会话；要保留原 Codex 线程则设为 `codex`。模型按第二段提示词调用文件读取工具，需要可读写工作区和可用的读取工具。写入成功不等于已读取。
- 空输出、输出截断、写入失败等不会用摘要或半截文档替换历史。交接文档可能含敏感信息，请审阅后自行归档、清理或将 `HANDOFF-*.md` 加入项目忽略规则。

### 失败时如何继续

- 自动选择了 `native`，但接口不支持、请求失败，或 HTTP 200 正文包含普通错误、没有可回放结果：改用 `summary`。回合前事件记录 `fallback_from_mode: native`，回合中回退事件记录 `from_mode: native` 和 `to_mode: summary`。
- `summary` 先尝试复用摘要检查点，必要时请求普通模型接口。普通失败、空摘要或摘要被截断时，使用本地规则摘要，`usage_source` 为 `deterministic_fallback`。取消操作不会触发下一次请求。
- 上游明确要求新开会话，或返回 `invalid_vault_reference`：停止回放这段历史，不执行替换。自动流程返回错误；手动压缩有可读对话时返回交接文本。仅提示“不支持上下文压缩”而未要求新会话，不属于这一类。
- `deterministic` 可能保留近期完整工具调用及结果，不能用来修复失效的历史引用。需要新会话时用 `handoff`，检查文本后再复制。

`context.compactionMode` 仅表示 context manager 的摘要/ledger 策略，不选择上述压缩方式。

### `context` 配置的职责

`runtime config` 下的 `context` 配置仍然保留，但职责变为：

- `keepRecentMessages`（compact 后保留窗口或显式 prompt compaction 窗口）
- `maxMessages`（仅显式 prompt compaction / trim 路径使用）
- `compactionMode`
- `recall / observation` 等上下文治理参数

它不再负责 auto compact 的 token trigger line。

`context.keepRecentMessages` 不会让普通请求自动丢弃旧 history；它限制摘要后可回放的近期工具消息数量，或显式开启 prompt compaction 时的 recent-window 大小，不用于保留已消费的用户原文。

## 压缩实现

### 1. `backend/internal/compactruntime`

- 根据 provider/model capability 解析自动压缩阈值。
- 判断当前 session 是否达到压缩线。
- 调用 `SummaryAdapter` 或 `NativeAdapter` 生成 replacement history。
- 按 `Inputs` 中的消息 ID 找到首条未消费输入，保护从该条开始的整个后缀，包括后续助手消息和工具结果。仅当 `Inputs == nil` 且 `PendingInput` 开启时，才按尾部角色推断末批输入。受保护的消息不进摘要，替换时按原顺序拼回并复核总预算；无可压缩前缀时跳过。
- 输出候选而非提交回执。宿主先安装并保存新窗口，再发布检查点、事实和记忆刷新；取消或落库失败不发布。

### 2. 模型摘要压缩（`summary`）

1. 保留所有 system 消息。
2. 优先复用已有 checkpoint，否则通过当前模型的普通接口请求摘要，失败时用规则摘要兜底。
3. 根据剩余预算保留关键状态和近期完整工具调用及结果。
4. 构造 replacement history：
   - system 消息
   - 一条 `user` 摘要，替代已消费的对话，不再附加旧用户消息
   - 持久状态和完整工具调用及结果
   - 压缩前隔离的未消费输入后缀（如有）
5. 成功后由调用方替换并持久化模型可见历史。完整转录仍可用于历史查看。

模型摘要请求约束：

- 若调用方提供了当前 turn 的冻结 tool surface，会保留同一套 `tools`，并设置 `tool_choice=none`，避免 compact 执行工具，同时尽量复用 chat 的 tools 前缀 cache。
- 没有 tools 时仍禁用 tools。
- `max_tokens` 只在 `model_capabilities.<model>.max_tokens` 显式配置时继承并下发；未显式配置时不主动注入，由 provider 使用自身默认值（请求 metadata 标记 `omit_max_tokens`）。显式值仍受上下文窗口和 replacement 预算约束。
- provider 返回 `finish_reason=length` / `max_tokens` / `max_output_tokens*` 时视为摘要被截断，走 deterministic fallback，不把半截摘要替换进历史。
- `temperature=0`。
- metadata 带 `internal_operation=compact`。
- 压缩准备及降级使用源窗口身份。未记录策略的旧窗口沿用原基础键（显式 `PromptCacheKey` 或由 ID 和 epoch 派生）。Codex 提交后按检查点恢复基础键，不再仅因本地代次推进而更换键；账号和工具路由隔离仍生效。
- 这次请求不会写成用户可见会话回合。

#### 本地规则摘要（`deterministic`）

显式选择 `deterministic`、模型摘要失败后的本地兜底和 context manager 的历史窗口摘要都使用 `contextmgr.BuildRuleSummary`。前两者生成可替换的历史；`handoff` 只生成交接文本，不回放工具或写检查点。

- **目标与约束**：单独保留最早的实质请求，去重近期请求。`继续` 等简短确认不会成为初始目标。后台邮箱、监督提醒和瞬时注入不算用户请求；提醒前后的用户正文仍可保留。
- **任务与决定**：优先采用最近一次有效的工具 `todos` 快照（包括显式空列表），其次使用最新 `todo_state`，再参考对话中的下一步。区分进行中、待处理、阻塞和已完成，不再回放已被结构化快照取代的 `todo_state`。
- **执行证据**：区分文件引用和实际修改。命令按退出码、执行错误和任务状态分类；后台任务的 `completed` 本身不代表退出码为零，等待超时转后台也不等于执行失败。相同命令或任务的新结果会更新验证与失败列表。
- **连续压缩**：按栏目合并已有规则摘要，保留目标、决定、任务、修改文件和验证结果，不递归嵌套旧摘要头、报错和工具输出。无固定结构的模型摘要只保留有长度限制的文本片段。规则只能识别明确的标记和文字，不能恢复旧摘要已经丢失的内容。
- **预算**：提供 `ReplacementTokenLimit` 时，用调用方的 token 计数器核对完整替换历史。先为未消费输入和系统消息预留预算，分档缩短摘要，工具调用及结果整组取舍。仍放不下则跳过替换，不写入超预算检查点。非强制的 token 触发还要求本地替换比原历史更短。

### 3. checkpoint 复用

继续使用 artifact checkpoint 的 `history_window_summary_segment`，通过 `summary_version`、`summary_scope` 和包含工具参数及元数据的历史指纹判断是否可复用。旧版本摘要仍可作为历史文本读取，但不作为新版缓存命中。

`runtime` 和 `window` 的检查点分开使用。模型摘要只复用来源为 `provider`、历史范围和项目记忆版本均匹配的运行时检查点。还要匹配 `request_scope`，包含运行时实例、基础键、阶段、保留数量、预算、路由能力、历史和工具。实例重建后保守地不复用。本地规则结果不会阻止下一次模型摘要尝试。

### 4. replacement history 形状

当前项目使用原生 `types.Message`，不照搬 Codex 的内部 item 形状。

`summary` 在回合前和回合中生成的 replacement history 示意：

```text
system prompt(s)
user: Compacted context from earlier turns: ...
durable context
complete assistant/tool exchanges (optional)
pending input suffix (optional)
```

compaction message 的 metadata 包含：

- `context_stage=compaction`
- `compact_mode=summary`
- `summary_source=provider`（模型摘要）、`deterministic_fallback`（本地兜底）或 `deterministic`（显式本地模式，此时 `compact_mode=deterministic`）
- `summary_version=rules-v2`
- `compact_phase=pre_turn` 或 `mid_turn`
- `checkpoint_id`
- `segment_start`
- `segment_end`

## 接入点

### 1. SessionActor

入口：

`backend/internal/chat/actor.go`

位置：

- `startSessionRun()` 中，在真正进入 `runLoop()` / `continueLoop()` 之前。

当前实现行为：

- `resume` 场景直接跳过。
- 有 `PendingTool / PendingApproval / PendingQuestion` 时跳过。
- 压缩成功后先持久化，再继续运行本轮。
- 持久化失败时回滚到原历史，不污染当前会话对象。

### 2. `agent_chat` 的 session 路径

入口：

`backend/internal/api/runtimeapi/handler.go`

位置：

- 解析完 provider/model、创建 agent 后
- 生成 `historyForAgent` 之前

直调路径在指定会话且 `messages` 全部为用户消息时，读取会话历史做自动压缩。预检计入整批新输入，压缩只处理旧历史，随后按新窗口重建请求。HTTP 入口拒绝空 `messages`。包含助手消息的完整历史不走这条会话自动压缩路径；若末条是助手消息，直连回复按续请求记，不重新写入上一条用户问题。

### 3. 本地 aicli actor host

本地 `aicli` actor host 之前没有把 runtime context 选项合并进 agent options。

当前实现已补齐：

- `context.keepRecentMessages`
- `context.maxPromptTokens`
- `context.fallbackMaxPromptTokens`
- `context.profile`
- `context.compactionMode`
- 其他 context 相关覆盖项

这样本地 actor 路径也能使用同样的 recent window 规则。

## 运行时事件

新增 session 级事件：

- `session_compact_started`
- `session_compact_completed`
- `session_compact_skipped`
- `session_compact_failed`

关键字段：

- `session_id`
- `phase`
- `mode`
- `reason`
- `token_before`
- `token_after`
- `trigger_token_limit`
- `max_context_tokens`
- `provider`
- `model`
- `compacted_messages`
- `checkpoint_id`
- `checkpoint_ids`
- 会话压缩完成：`window_id`、`window_revision`、`retained_turns`、`compact_request_generation` 和本代请求总数及拆分。不要把标题沿袭字段 `compact_generation` 当作请求窗口号。

## 触发方式

当前支持两类触发：

### 1. 自动触发

自动压缩可以发生在回合前（`pre-turn`）或 ReAct 回合中（`mid-turn`）。

触发条件：

- 先按 `provider -> model_capabilities -> model` 解析当前模型的压缩阈值
- 默认阈值为 `floor(max_context_tokens * 0.8)`
- 如果配置了 `auto_compact_token_limit`，则优先使用显式值
- 当历史 token 超过阈值，或达到配置的计数阈值时，自动执行 compact

### 2. `aicli` 手动触发

`aicli chat` 中已增加：

```text
/compact [auto|summary|native|deterministic|custom|handoff]
```

支持：

- `/compact` 或 `/compact auto`
  - 默认按 `auto` 模式解析，优先遵循模型 capability 的配置
- `/compact summary`
  - 使用普通模型接口生成摘要，不要求供应商支持原生压缩
- `/compact native`
  - 只尝试原生协议压缩，不支持时报告原因
- `/compact deterministic`
  - 使用本地规则摘要替换当前上下文，不调用模型
- `/compact custom`
  - 使用当前模型的交接与续接提示词写入工作区文件，Codex 按压缩后会话策略继续
- `/compact handoff`
  - 只生成供新会话使用的纯文本；Web 上下文面板可直接复制，不改变用量或压缩计数

手动触发会绕过“是否超过阈值”的判断，直接执行压缩；但仍然保留 provider/model capability 解析，以及 pending tool / approval / question 等安全跳过条件。

会话 API 使用相同的模式，例如 `POST /api/runtime/sessions/{id}/runtime/commands`，请求体为 `{"type":"compact","mode":"summary"}`。省略 `mode` 等同于 `auto`，非法模式返回 HTTP 400。交接文本在响应顶层的 `handoff_text` 中，此时 `result` 为 `null`，表示没有替换历史。没有可读对话时，显式 `handoff` 返回 `status.reason: no_readable_history`。

## Codex 原生协议压缩（`native`）

- `llm.ProviderWrapper` 和 `llm.GatewayClient` 都支持 `POST /v1/responses/compact`
- `codex` 策略在原生请求中也注入冻结的会话指令和工作区环境，不把请求前缀写入替换历史。该接口沿用独立请求格式，不等同于普通 `/responses` 中的 `compaction_trigger`。回显的分段环境文本不能充当新摘要。
- 供应商返回的 `compaction` item 持久化为可回放的 assistant message，标记 `compact_mode=native`
- 同一条检查点保存原生项与从源历史生成的规则摘要。请求投影只选其一，不从密文提取正文。
- 只有 Codex 且回放范围匹配时才通过 `reasoning_details.metadata.response_output_items` 回放原生压缩项。不同账户、模型、端点或协议使用通用摘要；旧记录缺少可用表示时拒绝投影，不把占位文本当摘要。

## 已验证范围

已补测试覆盖：

- 精确模型 capability 命中
- wildcard fallback
- 显式 `auto_compact_token_limit`
- 默认 `80%` 比例
- summary checkpoint 复用
- `SessionActor` 历史替换
- pending 状态跳过
- `agent_chat` session 路径压缩
- provider config 中 model capability 透传
- context manager Build 阶段使用同一有效 prompt 预算做观测，普通 Build 默认保留完整 history，不再被 balanced profile 默认 12k、MaxMessages 或 recent-window 提前裁剪
- 显式 `EnablePromptCompaction` 时仍保留 ledger / summary / recent-window 能力，默认关闭时不会发出 `context.compact.*` 事件
- `aicli` `ctx used` 普通 provider usage 更新单调递增，`session_compact_completed` / `/compact` 才允许降低为 compact 后的 `token_after`
- `context.fallbackMaxPromptTokens` 只在无法解析 capability/provider context limit 时作为兜底预算
- Codex 原生压缩接口路径构造
- 远端 `compaction` item 的持久化与回放
- gateway 路径下的原生协议压缩
- `native` 和 `summary` 使用同一基础键选择逻辑；Gateway 在支持的协议上还会根据实际路由、模型与最终工具声明派生出站键。同键不代表指令、工具和输入前缀相同，更不保证上游命中；应单独检查缓存读取用量是否有上报
- `summary` 在调用方提供冻结 tool surface 时会保留同一套 `tools`，并设置 `tool_choice=none`，避免 compact 执行工具，同时尽量复用 chat 的 tools 前缀 cache

建议验证命令：

```powershell
# 从仓库根目录执行
Set-Location backend
go test ./internal/llm ./internal/compactruntime ./internal/chat ./internal/api/runtimeapi ./internal/runtimeserver ./internal/bootstrap ./cmd/aicli/commands
```

## 后续建议

1. 其他 provider 的 `RemoteCompactor`
   沿用同一条 replacement history 安装链路接入真实 compact endpoint。
2. model downshift compact
   当后续回合切换到更小 context 模型时，提前压缩旧历史。
3. mid-turn compact 与 pending tool / approval / question 恢复语义的更细边界
   当前实现已可运行，但跨 resume / 恢复路径仍可继续打磨。

## 结论

- 触发阈值按具体模型能力解析。
- 默认阈值是 `floor(max_context_tokens * 0.8)`。
- `context` 只负责保留窗口等上下文治理参数；普通 prompt Build 不会默认 recent-window 裁剪历史。
- `summary` 和 `native` 都只替换持久化 prompt projection，不覆盖 SQLite canonical transcript。
- prompt-only preflight 压缩只修改当次发送给模型的 prompt view；只有 session-level compact 成功后才替换并持久化 session history。
- `aicli` `ctx used` 是最近一次 LLM API 响应确认的 active context 观察值，由 provider usage 的 `total_tokens` / input+output 口径确认。普通请求路径不提前显示本地预估，也不会因 provider 返回较小值而回落；本地预估只在请求失败或 usage 无法解析时作为兜底。
