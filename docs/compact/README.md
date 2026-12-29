# Auto Compact 实施方案

## 目标

`ai-agent-runtime` 根据模型能力和会话历史决定何时压缩。前四种模式可配置到模型，`handoff` 仅用于手动命令和会话 API。

| 模式 | 名称 | 如何缩短上下文 |
| --- | --- | --- |
| `auto` | 自动选择 | 遵循模型配置和能力，原生接口不可用时尝试模型摘要 |
| `summary` | 模型摘要压缩 | 通过普通模型接口（Codex 的 `/responses`）请求摘要，客户端重建历史；不是离线运行 |
| `native` | 原生协议压缩 | 调用供应商的专用接口（Codex 的 `/responses/compact`），回放返回的压缩状态 |
| `deterministic` | 本地规则摘要 | 不请求模型，按规则提取要点并替换当前上下文 |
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
- `auto_compact_mode`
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
6. 如果 `auto_compact_ratio` 未配置或非法，默认使用 `0.9`。

也就是说，默认触发线是：

`max_context_tokens * 90%`

### 按计数触发

`auto_compact_round_limit` 是可选的模型级计数阈值。它和 token/比例阈值共用同一套压缩适配层；达到阈值后，在下一次模型请求前压缩，而不是在工具调用本身发生时压缩。

- `auto_compact_round_mode: turn`（省略时的默认值）：按压缩检查点之后的用户消息计数。工具调用、工具返回和压缩摘要不增加轮次。
- `auto_compact_round_mode: request`：按该 provider/model 在本会话中成功完成的模型请求计数。带工具的回合每次实际发给模型的请求各计一次；失败请求、工具调用本身和摘要请求不计入。
- 计数保存在会话上下文中，按 provider/model 分开维护，续接 SQLite 会话后继续生效；压缩成功后只重置对应模型的本地计数和 generation。
- 该计数由客户端维护，不代表上游 API 配额、账单或限流窗口。
- 计数阈值为 `0` 或未配置时关闭该触发器；它不影响 `auto_compact_ratio`、`auto_compact_token_limit` 或原生协议压缩能力。

### Prompt 预算与 context manager

自动压缩阈值和发送前的 prompt 预算使用同一组 provider/model capability 语义。ReAct 每次发起模型请求前，会先解析一个有效 prompt 预算，并把它传给 `contextmgr.Manager.Build()` 作为观测和后续 preflight 的预算来源。

当前实现里，普通 `contextmgr.Manager.Build()` 默认保留完整原始 history，不会因为 balanced profile 的 `MaxPromptTokens=12000`、`MaxMessages` 或 `KeepRecentMessages` 提前裁掉长会话目标。recent-window / ledger / summary 重组由 `BuildInput.EnablePromptCompaction` 显式打开；生产请求路径默认关闭这条 prompt-view compaction，避免在 session-level compact 前破坏 provider prompt cache 或导致 `ctx used` 从大到小抖动。

压缩 replacement 不只保留模型生成的 handoff prose。`active_goal`、`todo_state`、`fact_ledger`、`team` 等 durable world-state 会按 stage 保留最新快照：
- `summary`：pre-turn 放在 summary 之后；mid-turn 放在真实 user request 与 tool replay 之间
- `native`：对 provider 返回的 replacement 再 merge 同一份 durable 快照

若 mid-turn compact 后 active turn 中出现 compaction checkpoint 且仍缺少 `fact_ledger`，下一次 context build 允许 append-only rehydrate 权威 ledger；普通 ReAct tool replay 不会因此反复注入。workspace / recall 等瞬时投影仍不跨 compact 钉住，由下一轮按需重新构建。（ledger 自身的边界见下文「Fact ledger 的边界」。）

解析顺序：

1. 如果配置了 `context.maxPromptTokens`，它表示用户显式硬上限，优先级最高。
2. 否则如果模型 capability 配置了 `auto_compact_token_limit`，使用该值。
3. 否则如果模型 capability 配置了 `max_context_tokens`，按 `max_context_tokens * auto_compact_ratio` 计算。
4. 否则如果 provider 暴露了 `MaxContextTokens`，按 provider context limit 的默认比例 `0.9` 计算。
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

- **写入点只有一个**：替换 history 的压缩边界。`compactruntime` 的
  `saveSummaryCheckpoint` 在 checkpoint 落库成功后调用
  `contextmgr.Manager.PersistCompactionFacts`，把这段被销毁历史里的声明式内容交给账本。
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

两条压缩路径都在边界写入声明式残留：

- `summary`：`SummaryAdapter.saveSummaryCheckpoint` 落库成功后，整段被替换的 history 交给
  `PersistCompactionFacts`。
- `native`：provider 只回 projection，客户端看不到摘要正文。`NativeAdapter.Compact` 在
  `mergeDurableWorldState` 之后按消息身份做差集（`droppedCompactionInput`），只把
  **provider 删掉且没有被 durable 重钉回来**的那些轮次交给 `PersistCompactionFacts`。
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

`auto_compact_mode` 选择策略，`supports_remote_compact` 控制能否使用原生接口。自动触发或 `/compact auto` 时，模型策略指定 `summary` 或 `deterministic` 就直接采用该策略，不因开关开启而改用原生接口。显式 `/compact native` 只测试原生路径，不自动降级。

### 失败时如何继续

- 自动选择了 `native`，但接口不支持、请求失败，或 HTTP 200 正文包含普通错误、没有可回放结果：改用 `summary`。回合前事件记录 `fallback_from_mode: native`，回合中回退事件记录 `from_mode: native` 和 `to_mode: summary`。
- `summary` 先尝试复用摘要检查点，必要时请求普通模型接口。普通失败、空摘要或摘要被截断时，使用本地规则摘要，`usage_source` 为 `deterministic_fallback`。取消操作不会触发下一次请求。
- 上游明确要求新开会话，或返回 `invalid_vault_reference`：停止回放这段历史，不执行替换。自动流程返回错误；手动压缩有可读对话时返回交接文本。仅提示“不支持上下文压缩”而未要求新会话，不属于这一类。
- `deterministic` 会保留部分近期原始消息，不能用来修复失效的历史引用。需要新会话时用 `handoff`，检查文本后再复制。

`context.compactionMode` 仅表示 context manager 的摘要/ledger 策略，不选择上述压缩方式。

### `context` 配置的职责

`runtime config` 下的 `context` 配置仍然保留，但职责变为：

- `keepRecentMessages`（compact 后保留窗口或显式 prompt compaction 窗口）
- `maxMessages`（仅显式 prompt compaction / trim 路径使用）
- `compactionMode`
- `recall / observation` 等上下文治理参数

它不再负责 auto compact 的 token trigger line。

当前正式语义里，`context.keepRecentMessages` 不会让普通请求自动丢弃旧 history；它只影响“压缩后保留多少近期原始消息”或显式开启 prompt compaction 时的 recent-window 大小。

## 压缩实现

### 1. `backend/internal/compactruntime`

- 根据 provider/model capability 解析自动压缩阈值。
- 判断当前 session 是否达到压缩线。
- 调用 `SummaryAdapter` 或 `NativeAdapter` 生成 replacement history。
- 输出压缩结果给调用方，由调用方决定何时安装到 session。

### 2. 模型摘要压缩（`summary`）

1. 保留所有 system 消息。
2. 优先复用已有 checkpoint，否则通过当前模型的普通接口请求摘要，失败时用规则摘要兜底。
3. 根据剩余预算保留关键状态和近期原始消息。
4. 构造 replacement history：
   - system 消息
   - 一条 compaction summary
   - 近期原始消息
5. 成功后由调用方替换并持久化 session history。

模型摘要请求约束：

- 若调用方提供了当前 turn 的冻结 tool surface，会保留同一套 `tools`，并设置 `tool_choice=none`，避免 compact 执行工具，同时尽量复用 chat 的 tools 前缀 cache。
- 没有 tools 时仍禁用 tools。
- `max_tokens` 只在 `model_capabilities.<model>.max_tokens` 显式配置时继承并下发；未显式配置时不主动注入，由 provider 使用自身默认值（请求 metadata 标记 `omit_max_tokens`）。显式值仍受上下文窗口和 replacement 预算约束。
- provider 返回 `finish_reason=length` / `max_tokens` / `max_output_tokens*` 时视为摘要被截断，走 deterministic fallback，不把半截摘要替换进历史。
- `temperature=0`。
- metadata 带 `internal_operation=compact`。
- 与 chat 使用相同的 `session_id` / `prompt_cache_key`。
- 这次请求不会写成用户可见会话回合。

#### 本地规则摘要（`deterministic`）

显式选择 `deterministic`、模型摘要失败后的本地兜底和 context manager 的历史窗口摘要都使用 `contextmgr.BuildRuleSummary`。前两者生成可替换的历史；`handoff` 只生成交接文本，不回放工具或写检查点。

- **目标与约束**：单独保留最早的实质请求，去重近期请求。`继续` 等简短确认不会成为初始目标。后台邮箱、监督提醒和瞬时注入不算用户请求；提醒前后的用户正文仍可保留。
- **任务与决定**：优先采用最近一次有效的工具 `todos` 快照（包括显式空列表），其次使用最新 `todo_state`，再参考对话中的下一步。区分进行中、待处理、阻塞和已完成，不再回放已被结构化快照取代的 `todo_state`。
- **执行证据**：区分文件引用和实际修改。命令按退出码、执行错误和任务状态分类；后台任务的 `completed` 本身不代表退出码为零，等待超时转后台也不等于执行失败。相同命令或任务的新结果会更新验证与失败列表。
- **连续压缩**：按栏目合并已有规则摘要，保留目标、决定、任务、修改文件和验证结果，不递归嵌套旧摘要头、报错和工具输出。无固定结构的模型摘要只保留有长度限制的文本片段。规则只能识别明确的标记和文字，不能恢复旧摘要已经丢失的内容。
- **预算**：提供 `ReplacementTokenLimit` 时，用调用方的 token 计数器核对完整替换历史。优先保留系统消息和最新真实用户请求，分档缩短摘要，工具调用及结果整组取舍。仍放不下则返回 `replacement_budget_exceeded`，不替换历史、不写入超预算检查点。非强制的 token 触发还要求本地替换比原历史更短。

### 3. checkpoint 复用

继续使用 artifact checkpoint 的 `history_window_summary_segment`，通过 `summary_version`、`summary_scope` 和包含工具参数及元数据的历史指纹判断是否可复用。旧版本摘要仍可作为历史文本读取，但不作为新版缓存命中。

`runtime` 和 `window` 的检查点分开使用。模型摘要只复用来源为 `provider`、历史范围和项目记忆版本均匹配的运行时检查点。本地规则结果不会阻止下一次模型摘要尝试。

### 4. replacement history 形状

当前项目使用原生 `types.Message`，不照搬 Codex 的内部 item 形状。

`summary` 在回合前生成的 replacement history 示意：

```text
system prompt(s)
user: Compacted context from earlier turns: ...
durable context
recent raw messages
```

compaction message 的 metadata 包含：

- `context_stage=compaction`
- `compact_mode=summary`
- `summary_source=provider`（模型摘要）、`deterministic_fallback`（本地兜底）或 `deterministic`（显式本地模式，此时 `compact_mode=deterministic`）
- `summary_version=rules-v2`
- `compact_phase=pre_turn`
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

当前实现只在真正使用 session history 的请求里触发：

- `session_id + 单条 user message`
- `session_id + 空 messages`

这样可以保证：

- `SessionActor` 路径和 `agent_chat` 直调路径看到同一份 replacement history。
- 不会对“客户端自己上传完整 messages 数组”的请求错误修改 session。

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

## 触发方式

当前支持两类触发：

### 1. 自动触发

自动压缩可以发生在回合前（`pre-turn`）或 ReAct 回合中（`mid-turn`）。

触发条件：

- 先按 `provider -> model_capabilities -> model` 解析当前模型的压缩阈值
- 默认阈值为 `max_context_tokens * 0.9`
- 如果配置了 `auto_compact_token_limit`，则优先使用显式值
- 当历史 token 超过阈值，或达到配置的计数阈值时，自动执行 compact

### 2. `aicli` 手动触发

`aicli chat` 中已增加：

```text
/compact [auto|summary|native|deterministic|handoff]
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
- `/compact handoff`
  - 只生成供新会话使用的纯文本；Web 上下文面板可直接复制，不改变用量或压缩计数

手动触发会绕过“是否超过阈值”的判断，直接执行压缩；但仍然保留 provider/model capability 解析，以及 pending tool / approval / question 等安全跳过条件。

会话 API 使用相同的模式，例如 `POST /api/runtime/sessions/{id}/runtime/commands`，请求体为 `{"type":"compact","mode":"summary"}`。省略 `mode` 等同于 `auto`，非法模式返回 HTTP 400。交接文本在响应顶层的 `handoff_text` 中，此时 `result` 为 `null`，表示没有替换历史。没有可读对话时，显式 `handoff` 返回 `status.reason: no_readable_history`。

## Codex 原生协议压缩（`native`）

- `llm.ProviderWrapper` 和 `llm.GatewayClient` 都支持 `POST /v1/responses/compact`
- 供应商返回的 `compaction` item 持久化为可回放的 assistant message，标记 `compact_mode=native`
- 后续 Codex 请求会通过 `reasoning_details.metadata.response_output_items` 自动回放 opaque compaction state

## 已验证范围

已补测试覆盖：

- 精确模型 capability 命中
- wildcard fallback
- 显式 `auto_compact_token_limit`
- 默认 `90%` 比例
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
- `native` 和 `summary` 请求都会携带与 chat 相同的 `session_id` / `prompt_cache_key`，避免 compact 请求切到另一条 cache 路由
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
- 默认阈值是 `max_context_tokens * 0.9`。
- `context` 只负责保留窗口等上下文治理参数；普通 prompt Build 不会默认 recent-window 裁剪历史。
- `summary` 和 `native` 都只替换持久化 prompt projection，不覆盖 SQLite canonical transcript。
- prompt-only preflight 压缩只修改当次发送给模型的 prompt view；只有 session-level compact 成功后才替换并持久化 session history。
- `aicli` `ctx used` 是最近一次 LLM API 响应确认的 active context 观察值，由 provider usage 的 `total_tokens` / input+output 口径确认。普通请求路径不提前显示本地预估，也不会因 provider 返回较小值而回落；本地预估只在请求失败或 usage 无法解析时作为兜底。
