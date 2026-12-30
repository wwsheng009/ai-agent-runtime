# AICLI 统一消息、跨协议切换与压缩窗口计数

**状态：2026-12-29，窗口计数、共享请求投影、跨协议缓存键和压缩提交主路径已实施，完整架构部分实现。** 切换协议只换请求投影；压缩提交在同一会话中开启新统计窗口，不结转旧统计。§1–6 描述目标契约与实现边界，§7 列出交付范围和剩余验收，§8 记录实施后的实测。使用配置见[压缩说明](../compact/README.md)。

## 1. 设计约束

- 用一份有序 `[]types.Message` 表达对话；各协议从这份数据独立生成请求。禁止以 A 的请求体为输入反向构造 B 的历史。
- 切换 A → B → A 时，不因选择 B 而改写 A 的历史、冻结前缀或原生回放数据。切回时尽量重现 A 的可缓存前缀，不承诺不同服务端共享 KV 缓存。
- 只显示当前模型选中的一个指标。沿用 `auto_compact_round_mode`、`auto_compact_round_limit`，不加显示开关。`request` 显示 `[3+29] 32/80 req`，`turn` 显示 `[3+29] 32/80 turn`。两例是格式示例，不表示同一份历史两项必然相等。
- 同一进度快照用于压缩判断、事件、恢复和状态栏。方括号两项与分子必须同单位、同窗口、相加等于分子。`turn` 的上限作用于用户消息数与助手消息数之和，不是单方上限，也不按一问一答配对。
- `turn_id` 是一次业务执行的关联标识，不是计数单位。`req` 计成功的逻辑模型请求，不计传输尝试。会话级压缩成功时，**所有模型**的旧请求计数和**所有路由**的旧窗口基线同时失效。

## 2. 统一消息与只读窗口

现有 [Message](../../backend/internal/types/message.go)、[消息身份](../../backend/internal/types/message_id.go)、[指令来源](../../backend/internal/types/instruction.go)、[上下文标记](../../backend/internal/types/context_scope.go) 足以作为基础。需要统一的是消息分类、关联和投影，不是再建一份可写的对话历史。

```text
输入 / 模型响应 / 工具结果 → 规范化写入 → 有序消息与检查点
                                           │
                             当前窗口 ConversationWindow
                              ├─ 消息索引 + 请求计数 → 进度快照 → 压缩判断 / TUI
                              └─ 请求视图（冻结前缀、工具、临时上下文）
                                     ↓ 目标路由、能力和预算
                                 协议映射 → 方言兼容 → 出站策略 → 传输
                                                               │
                  规范化写入 ← 统一响应 ← 流式聚合 / 非流式解码 ←─┘
```

**三份视图分工**：完整记录用于审计；当前窗口是已提交的替换历史加之后的消息；请求视图是一次调用所需的临时投影。工具结果截断、协议合并、增量发送都不得改变前两者。计数不读 UI 滚动记录、最终 JSON 或仅包含增量的 WS 帧。

### 2.1 先确定写入语义，再映射协议

[Runtime API](../../backend/internal/api/runtimeapi/handler.go) 在注入指令前拆出末尾连续的 `user` 消息，作为一次提交。全是用户消息时沿用会话历史；[Actor](../../backend/internal/chat/actor.go) 接收 `PromptPrefix` 与末条提问。直连回复以助手消息结尾的历史时，不重新提交旧问题。批内同文消息各有独立 ID，共用本次 `turn_id`。

下表是**写入契约，不是四个新 HTTP 端点**。现有 `normalizeMessages` 仍只读取字符串映射的 `role` 和 `content`，不支持外部批次携带完整多模态内容、工具链和可跨请求去重的提交 ID。

| 输入操作 | 身份和提交规则 | 计数后果 |
| --- | --- | --- |
| `AppendMessages` | 新增一批消息。用稳定提交 ID 和批内序号分配缺失的消息 ID，重试沿用；记录哪些真实用户消息还未被成功请求消费 | 按独立消息增量计 `turn`；尚不加 `req` |
| `ReplayMessages` | 引用已有 ID 和版本；相同 ID 内容冲突或引用不存在时拒绝并要求重新同步 | 不追加、不触发用户请求、不执行旧工具 |
| `ReplaceHistory` | 显式权威替换，须带预期窗口版本；单独标出本次新增的输入，不能把整段历史当作新提交 | 新窗口按实际消息重算，所有 `req` 归零 |
| `RestoreWindow` | 从同一存储快照加载窗口、请求桶和未消费输入；不是一次提交 | 恢复本代 `req`，重建 `turn`，不重复加数 |

已有 API 的完整历史和单条增量契约分别由入口适配，不靠数组长度或文本相等切换语义。无法识别的批量写入须明确操作或拒绝。旧记录缺 ID 时按稳定存储行身份迁移一次；若旧接口也没有幂等键，不能承诺跨次提交去重。外部输入不能自行声明可信的内部来源、已执行结果或原生回放权限。

### 2.2 单一窗口与派生索引

实现将职责拆开：[ConversationRole](../../backend/internal/types/context_scope.go) 识别对话角色，[ConversationWindow](../../backend/internal/historyguard/window.go) 维护用户数、助手数、行数和已见 ID，[RequestProgress](../../backend/internal/historyguard/request_progress.go) 保存窗口号、请求修订号、保留水位、模型桶和跨模型共享的[输入消费记录](../../backend/internal/historyguard/request_inputs.go)。消息正文仍归会话所有。以下是**完整目标的概念草图**，不是当前 Go 结构的字段表：

```go
type ConversationWindow struct {
    WindowID, Revision uint64
    Messages           []types.Message
    Boundary           CompactionBoundary // 摘要覆盖范围、保留尾部、触发水位
    Pending            []SubmissionRef    // 尚未消费的输入 ID，引用 Messages，不重复存正文
    Requests           map[ModelRef]RequestCount
    Users, Assistants  []int
    Context, Summaries []int
    Calls              []CallRef // 消息下标 + ToolCalls 内下标
    Results            []int
    Exchanges          []ExchangeRef // 调用与结果的对应关系
}
```

1. 先识别摘要、指令、环境、临时提醒等来源，再识别真实用户、助手和工具结果。新消息在创建处标记来源；旧记录用已有结构化标记，不能因用户粘贴了指令文本就改变其身份。
2. 一条用户消息含多个 `ContentParts` 仍是一条。三条独立用户消息即使同属一个 `turn_id` 也算三条。重放用稳定 `message_id` 去重；相同文本不同 ID 不合并。缺 ID 的旧数据按窗口中的独立记录处理，不凭文本猜身份。
3. `Tools[]` 是声明，`Message.ToolCalls[]` 才是调用。保留调用顺序和结果到达顺序，按调用批次与 `ToolCallID` 关联；同名并发不能按名称配对。工具调用数、结果数与两种进度独立。
4. 追加时只分析新增消息；加载、回退或替换时按窗口重建。状态栏读快照，不在每次刷新时复制历史或扫描日志。索引不参与协议序列化。
5. 快照不能与适配器共享可写引用。`Message.Clone()` 和 `types.CloneJSONMap` 递归隔离 JSON 形态的工具参数、元数据、原生块和工具 schema；内容块独立复制。测试在 B 的副本改写嵌套字段，验证源窗口和 A 投影均未变化。非 JSON 的运行时句柄不属于该复制契约。

## 3. 统一协议转换和双向映射

### 3.1 收敛入口

| 现有路径 | 进入协议适配器之前 | 保留的入口职责 |
| --- | --- | --- |
| [直连 Provider](../../backend/internal/llm/provider.go) | `convertRequest → buildProviderAdapterRequest → RequestView.Project` | 解析模型，优先使用 `runtimeRequest` 的原始历史和工具；旧 `ChatRequest` 仍支持协议消息 |
| [Gateway](../../backend/internal/llm/gateway_client.go) | 选路后 `buildProviderAdapterRequest → RequestView.Project` | 按实际资源构造目标和回放范围，保留路由级缓存键派生 |
| [CLI ChatCore](../../backend/cmd/aicli/commands/chat_provider_turn.go) | `ProviderTurnRequest → RequestView.Project` | 传入会话、工具权限、目标和输出预算，补齐 CLI 特有的传输设置 |

三个入口已复用[消息映射](../../backend/internal/llm/reasoning_helpers.go)和[请求组装](../../backend/internal/llm/provider_adapter_request.go)。`Project()` 对语义历史用 [IndexToolExchanges](../../backend/internal/historyguard/tool_exchanges.go) 按批次和调用 ID 配对，拒绝缺失、重复或无法关联的结果。旧协议映射仍走兼容清理。不可投影的图像、工具链和检查点通过 `adapter.RequestConfig.ProjectionError` 报错，尚无逐条 `MappingReport`。以下是完整流程的目标。

1. **解析目标**：得到本次调用实际使用的 provider、模型、协议、能力、兼容配置、工具权限及预算。映射后的模型决定计数模式。网关透明重试可重选物理端点，但不得把一个业务请求变成多次计数。
2. **准备请求**：在窗口快照上按顺序注入冻结上下文、临时指令，验证工具配对。输出只读 `RequestView`，包含消息、工具声明、模型参数和会话身份。预检与发送使用同一视图；换目标后重做适配与预算检查。
3. **投影**：`Project(RequestView, Target) → RequestConfig + MappingReport`。按目标完成角色、内容块、工具参数、原生回放和序列约束，兼容层处理端点特例。每次生成独立可变副本，不能修改源切片、嵌套 map 或另一协议的投影。
4. **发送**：适配器构造请求体，执行端点的最终规范化及[出站隐私策略](../../backend/internal/llm/outbound_privacy.go)。完整投影通过预算与前缀校验后，传输层才能选择全量或增量。不把内部统计、来源标签或调试字段插入提示词。
5. **归一响应**：流式先按输出索引及调用标识聚合，非流式直接解析；两者产出有序正文、调用、用量、结束原因及允许保存的原生回放资料。只在成功边界提交一次。工具按内部调用标识执行，回放历史不重新执行工具。

### 3.2 映射矩阵

| 内部语义 | OpenAI Chat | Codex / Responses | Anthropic | Gemini |
| --- | --- | --- | --- | --- |
| 会话指令 | `system` / `developer` | `instructions` 或指令消息 | 顶层 `system` | `systemInstruction` |
| 回合指令 | `system` | `developer` | `user` 文本块 | `user` 文本 part |
| 真实用户消息 | `user.content` | `message` 的 `input_text` / `input_image` | `user.content[]`，相邻同角色可合并 | `user.parts[]`，开头同角色可合并 |
| 助手正文 | `assistant` | `message.output_text` | `assistant` 的 `text` 块 | `model` 的 `text` part |
| 工具调用 | `tool_calls[]` | `function_call` / `custom_tool_call` | `tool_use` | `functionCall` |
| 工具结果 | `tool` + `tool_call_id` | 对应的 `*_call_output` + `call_id` | `user` 中的 `tool_result` | `user` 中的 `functionResponse` |

`MappingReport` 仅在本地记录 `message_id / call_id → 目标条目及块区间`、合并/拆分原因和降级结果。允许一对多、多对一，不从 wire 数组长度反推原消息数。例：三条用户消息合并成一条含三块的消息仍是 3 turn；一条图文消息拆成三块仍是 1 turn；两个工具结果合并成 `user` 仍是 0 turn 增量。

### 3.3 无损的边界

- **通用数据**：正文与有序图文块、函数名、结构化参数、原始自定义输入、结果及关联 ID 原样保留。派生纯文本不得和原始内容块重复发送。若曾裁剪或脱敏，不从旧副本恢复已移除内容到出站请求。
- **协议原生数据**：利用 [ReasoningBlock](../../backend/internal/types/reasoning.go) 等已有元数据，附来源范围及对应消息版本。Codex 原始输出项、Anthropic 签名、Gemini 原生 parts 只在可证明兼容的原路由回放；切到 B 不转发、不删除 A 的资料。原生回放和通用重建二选一，避免重复调用。
- **不可表达的数据**：按 `exact / portable / unsupported` 报告。可无歧义投影的文本、图片和工具链走通用路径；目标不能表示必要图片、原生压缩项、未闭合调用或必需签名时，在发出请求前阻止不安全切换，保留原路由，说明原因。不能悄悄丢任务、伪造工具结果或把私有块当普通文字。
- **工具映射**：目标需转换 ID 时同时维护调用和结果的可逆映射；无 ID 的协议用本批声明顺序和对应名称生成配对，无法唯一还原时拒绝猜配。活动工具批次须闭合后再换协议；新路由对后续可执行工具重新做权限校验。

### 3.4 在提交前决定检查点能否跨协议

| 表示 | 可回放范围 | 提交条件 |
| --- | --- | --- |
| `PortableCheckpoint` | 允许使用该会话数据、能表达保留消息的路由 | 有来源标记的通用摘要、保留消息 ID、未决输入和完整工具关联；在目标协议上可构造合法请求 |
| `NativeCheckpoint` | 验证通过的原协议、模型、账户及服务端范围 | 原生项绑定源窗口和覆盖边界。`compaction.encrypted_content` 不是通用正文，不得转发给不兼容的模型 |

[Native 实现](../../backend/internal/compactruntime/remote.go) 从压缩源历史生成确定性通用摘要，将正文与原生项放在同一条检查点上，不从密文推导摘要。`RequestView.Project` 仅在 Codex 且非空 [NativeReplayScope](../../backend/internal/llm/remote_compact.go) 一致时回放原生检查点；跨协议、账号或端点时仅投影可移植正文。无可移植正文则拒绝投影。

[响应归一化](../../backend/internal/llm/providercompat/response.go) 还给 Codex、Anthropic、Gemini 的原生推理块标记来源范围。投影到不同范围时从通用正文和调用重建，不改源历史。已知账号不接纳无范围的旧签名。此机制不保证摘要语义无损，也不把两边都无范围的旧推理块视作通过了账号核验。

自动模式下原生不可用可选通用路径；显式 `/compact native` 是严格请求，不静默改用其他模式。不能满足可移植约束时拒绝提交并保留旧窗口。对**已有**仅原生的窗口，切换前只能基于授权的完整源记录重新生成并验证，无法做到就说明阻塞原因，保留当前可用路由。可移植保证的是表示可用，不承诺摘要逐字无损、跨服务共享缓存或所有路由都能容纳相同输入。

## 4. 切换协议时保留什么缓存

### 4.1 分开五种状态

| 状态 | 所有者及边界 | A → B → A |
| --- | --- | --- |
| 语义历史与冻结内容 | 会话持有当前窗口、消息 ID、工作区和环境快照，按现有存储策略持久化 | B 读同一窗口；B 产生的新消息进入公共历史，不覆盖 A 的原生记录 |
| 本地请求前缀 | 按目标保存可重建的指令、工具选择、声明顺序、已验证前缀指纹与边界 | 暂停使用 A 而非删除它；B 独立生成。切回验证通过才复用，淘汰后可从窗口重建 |
| 服务端 Prompt Cache | 上游控制，客户端只能稳定内容前缀及受支持的缓存键 | B 首次可能冷启动；切回 A 时尽量保持原键和原前缀。命中以用量回报为准 |
| 传输续接状态 | 连接和业务回合所有，不属于持久历史 | 不跨端点搬运 `previous_response_id` 或回合令牌。没有有效基线就发送完整请求，不等同于丢失提示词缓存 |
| 压缩摘要候选缓存 | 只服务于同一源快照的压缩重试，不是已生效检查点 | 比对实际送摘要的有序输入、阶段、裁剪/保留策略、模板版本、记忆版本、隐私范围与生成路由能力；任一不符就重新生成 |

[CLI 前缀缓存](../../backend/cmd/aicli/commands/chat_prefix_cache.go) 归会话持有，最多 6 条路由，按工具选择的编码大小及前缀摘要估算合计不超过 2 MiB。会话、窗口或 epoch 变化时清除旧条目；账号池尚未选定账号时不复用。**缓存工具声明不等于授权**：[工具选择](../../backend/cmd/aicli/commands/chat_tool_surface_stability.go) 先取当前可见集合，版本或声明变化后重新选择，返回独立副本。

[CLI 切换预检](../../backend/cmd/aicli/commands/chat_model_switch.go) 在修改选择前对目标路由运行本地 `Project()`，失败保留原选择。它不发请求，也不保证实际目标的预算或服务端能力。[前缀比较](../../backend/internal/llm/request_prefix.go) 在方言与隐私策略生效后、WS 增量化前进行，比较完整出站项及静态字段的摘要。旧窗口、已淘汰条目和较早尝试的迟到回执不能覆盖新基线。

**如何读 Actor 的相邻请求比较**：[Actor 路径](../../backend/internal/agent/request_prefix.go)只保留上一次成功请求的摘要，不使用 CLI 的多路由缓存。失败请求可以比较，但不覆盖基线。撤回未消费的输入可推进 `prompt_cache_epoch`，重试仍比对上次成功请求；回退历史或提交压缩换窗后从 `cold` 开始。每轮重新选择记忆，只有本轮再次选中且正文相同的动态召回才沿用原来的用户消息位置。

在 HTTP 调试信息 `_request_debug` 或 `llm.request.finished` 中，先用 `prefix_previous_request_id` 确认比较对象，再读 `prefix_items / previous_items`（匹配的完整出站项数 / 上次总项数）。`layout_changed` 表示指令、工具等布局变化；`input_changed` 时，`prefix_first_changed_index` 和可选的 `prefix_first_changed_part` 从 0 计数。例如 Gemini 的 `0/3`、索引 `0`、part `4` 表示前四个 part 仍相同，但第一个 `contents` 项已不完整匹配。它不表示缓存读取为零；缓存用量只看上游回报。见[流式及非流式回归](../../backend/internal/chat/actor_request_prefix_test.go)。

### 4.2 身份与失效条件

```text
窗口身份   = (session_id, window_id)
路由范围   = (provider, resolved_model, protocol, endpoint, account_scope, dialect)
前缀版本   = (prompt_cache_epoch, 投影版本, 冻结指令指纹, 有序工具声明指纹, 出站策略版本)
本地条目   = 窗口身份 × 路由范围 × 前缀版本 → 已匹配边界、前缀摘要、工具快照
```

- `window_id` 标识已提交的语义窗口，`revision` 标识该窗口的修改次序；普通追加只推进 revision。`prompt_cache_epoch` 标识已发送前缀的改写，也可能因非压缩改写增加。两者不能互相代替。一次切换本身不递增任何代数。
- 上述组合是**本地隔离范围**，不能直接拼为出站键。复用现有 [会话 epoch 派生](../../backend/internal/agent/loop.go) 和 [Gateway 的路由、模型与最终工具声明作用域](../../backend/internal/llm/gateway_client.go)。保留直连与 Gateway 的既有键格式，不把普通追加、统计值、时间、请求 ID、整个历史摘要写入键。只有支持该字段的路径发送 `prompt_cache_key`。
- 比较目标适配、方言和出站策略生效后的**实际可缓存部分**，不是源消息数量。固定工具与内容块顺序，不重排历史。连续 `user` 合并可能改写最后一个已发送块，必须从最后一个未闭合分组重新投影并验证公共前缀；不能仅凭消息 ID 相同认定字节相同。
- 仅缓存可重建资料，按条目数和字节数双限额淘汰；清空、退出或权限撤销时释放对应状态。作用域使用内部不透明标识，不记录凭据、请求正文或私有回放块。恢复会话可以重建前缀，不恢复连接状态。
- [Codex 回合状态](../../backend/internal/llm/codex_turn.go) 仍限同一业务回合及原路由。[WS 增量](../../backend/internal/llm/codex_continuation.go) 继续检查连接代数、路由、epoch、请求属性、旧输入及服务端输出前缀，不把前缀摘要当作发送增量的充分条件。预算使用目标自己的 token 估算与有效用量锚点，不能沿用异模型锚点。

### 4.3 一次切换的时序

1. A 已发 `P_A + H_A`。固定本次请求的路由，到请求边界才切换，迟到的响应仍归 A。
2. 在副本上准备 B，核对工具链、上下文容量和兼容性。仅切换选择但没有请求时，不发送预热业务请求、不写历史、不改计数。准备失败保留 A；若确需压缩，按独立的压缩事务处理。
3. B 发 `P_B + H_B`，返回消息 `ΔB`，只将规范化结果及 B 自己的回放资料追加到窗口。
4. 切回 A 从当前窗口生成 `P_A + H_A + project_A(ΔB)`，不从 B 的 JSON 回译，不回滚到切换前的历史。如果只能复用部分前缀，按 A 的协议发送验证后的完整视图；不得为了命中缓存省略 B 的新增信息。
5. 若 B 已提交会话级压缩，A 只能使用新窗口；禁止恢复旧提示词、旧计数或旧增量基线。保留未变的静态指令和工具定义仍有价值。

验收拆开记录 `前缀匹配长度 / 重建原因`、`全量或增量 / 原因`、`cache_read_tokens / 是否有上报`。上游未报告不等价于 0。对照[既有切换观测（O5）](main-agent-dynamic-provider-model-switching-plan-20260921.md)，不把「键相同」写成「缓存命中」。

### 4.4 从普通请求到压缩的缓存身份

[普通请求与压缩共用的基础键](../../backend/internal/llm/session_context.go) 由 `PromptCacheKeyForEpoch` 生成。[压缩请求](../../backend/internal/compactruntime/runtime.go) 优先显式键，否则用会话 ID 与源 `Session.Epoch`。对应回归见 [Agent](../../backend/internal/agent/codex_identity_compact_test.go) 和 [CLI](../../backend/cmd/aicli/commands/chat_codex_identity_test.go)。以下只比较**派生前的基础键**：

| 操作 | 旧版未给压缩传键 | 实施后 |
| --- | --- | --- |
| 普通请求，epoch 4 | `s#prompt-cache-epoch-4` | `s#prompt-cache-epoch-4` |
| Native 尝试、同一次 Summary 降级 | `s` | `s#prompt-cache-epoch-4` |
| 提交前失败，继续原窗口 | `s#prompt-cache-epoch-4` | `s#prompt-cache-epoch-4` |
| 成功提交一次，下次发送 | `s#prompt-cache-epoch-5` | `s#prompt-cache-epoch-5` |

1. 冻结时传入源 `Session.Epoch` 或显式指定 `compactruntime.Request.PromptCacheKey`。`session_id` 始终是稳定的会话身份，不用键替换它。epoch 为 0 时沿用裸 ID；无会话则不合成共享键。
2. [Gateway](../../backend/internal/llm/gateway_client.go) 在支持的协议上按实际路由、模型和**最终工具声明**再派生一次，不把已派生的键当基础键重复处理。`tool_choice` 不参与该派生；Codex `Session-Id` 跟随最终键，不能据此反推统计窗口。
3. [Summary](../../backend/internal/compactruntime/local.go) 可保留授权的冻结工具声明并强制 `tool_choice=none`，禁用执行；[Native](../../backend/internal/compactruntime/remote.go) 的输入、指令和工具可能不同。绝不为追求同键补发不支持的字段。分别核对基础键、最终键、实际指令/工具/输入公共前缀及上游用量。
4. [ReAct](../../backend/internal/agent/loop.go) 临时裁剪改写已发送前缀时，使用本次运行内按基础键、provider、模型隔离的 `projection_…` 键，不借用将来提交的 epoch，也不重置进度。会话窗口替换则使所有旧路由条目不可达。

## 5. 两种计数，一个显示位置

[模型能力配置](../../backend/internal/agentconfig/config.go) 保持不变。先解析当前模型，再用 [SelectProgress](../../backend/internal/historyguard/window.go)`(window, item, mode, limit)` 生成 `{WindowID, Unit, Left, Right, Total, Limit, SplitKnown}`。事件的 `window_revision` 取自 `RequestProgress.Revision`。内部维护两个指标，对外只选一个。

| `auto_compact_round_mode` | 分子来源 | 方括号 | `auto_compact_round_limit: 80` |
| --- | --- | --- | --- |
| `request` | 当前窗口、当前 provider/model 的成功业务请求数 | 用户直接发起的请求 + 助手续请求 | `[3+29] 32/80 req` |
| `turn` 或省略 | 当前完整请求视图中的 `user` 消息与已提交助手消息的总数 | `user` 消息数量 + 助手消息数量 | `[2+12] 14/80 turn` |

`turn` 按上下文注入后、协议转换前的独立消息统计。例如 `AGENTS.md` 和环境信息合成一条 `user` 消息，用户提问是另一条。助手提交 12 条消息后合计 14 条，距离 80 条的压缩阈值还差 66 条。

```go
total := window.Users + window.Assistants
limitReached := limit > 0 && total >= limit && window.dialogueTurns() > progress.RetainedTurns
```

### 5.1 计数时点

- `request`：[BindRequest](../../backend/internal/historyguard/request_inputs.go) 绑定会话、模型桶基线及实际携带的未消费用户 ID。`CommitRequest` 只接受基线仍有效的成功回执，有新提交则左侧加一并消费这些 ID，否则右侧加一。工具续接中注入新用户输入也适用。开始事件只预显一次，不参与阈值判断；失败撤销预显，不消费提交。重试、流片段、工具执行、压缩摘要、标题及预热不独立计数。一次调用包含三条用户消息也是 1 req。
- `turn` 左侧：按当前请求中的 `role: user` 消息逐条计数，包含以此角色发送的会话上下文、临时提醒和压缩摘要。每次请求用本次绝对值替换上次读数，不累加重发的历史；提交助手消息时保留这次请求的读数。恢复时按窗口历史和已冻结的会话前缀重建，已有前缀不再补入，空会话不预加。
- `turn` 右侧：每条提交到窗口的助手消息计 1。纯文本、只有工具调用、正文加多个并行调用都按消息条数计。流式分片、推理块和调用参数增量不单独计数。工具续接产生另一条助手消息时，右侧再加 1。
- `system`、`developer`、工具结果和协议补位消息不计入 `turn`，即使适配器最终把它们包装成 `user`。注入的 `user` 消息不作为用户提交，不改变 `req` 来源或输入消费记录。
- 显示规则：`Left + Right == Total`；宽度不足或旧记录只有总数时只显示 `N/M req` 或 `N/M turn`，不猜拆分。上限为 0 或未配置则隐藏此段。不再有 `turn · req` 双指标，也不展示历史累计。

以下示例没有额外注入的 `user` 消息。表中并列仅用于对照，终端只显示所选列。

| 已提交的变化 | `turn` 模式 | `request` 模式 |
| --- | --- | --- |
| 一次提交 3 条用户消息，尚未请求模型 | `[3+0] 3/80 turn` | `[0+0] 0/80 req` |
| 首次请求成功，助手发出 1 条含 2 个工具调用的消息 | `[3+1] 4/80 turn` | `[1+0] 1/80 req` |
| 2 个工具结果写入窗口 | `[3+1] 4/80 turn` | `[1+0] 1/80 req` |
| 续请求成功，助手流式完成 1 条答复 | `[3+2] 5/80 turn` | `[1+1] 2/80 req` |

因此 **`[0+10] 10/80 req` 本身不能判错**：若压缩发生在工具链中途，之前的用户提交已消费，新窗口只有 10 次续请求，显示正确。若本窗口有成功请求消费了用户提交，左侧至少为 1。排查时对齐 `window_id`、提交 ID、逻辑请求 ID 和成功事件，而不是从保留的用户原文补一笔。缺来源只显示总数。

### 5.2 窗口、压缩与恢复

1. **切换**：`turn` 跟随当前窗口内容；`request` 使用 `(session_id, window_id, resolved_provider, resolved_model)`，只切协议而逻辑模型未变不清零。物理重试端点不决定计数归属。切回同窗口的 A 恢复 A 的请求进度，不加 B 的次数。
2. **提交**：沿用[压缩检查点](../../backend/internal/agent/compaction_checkpoint.go)，将替换历史、保留水位、窗口代数、请求重置和缓存 epoch 一起提交。成功才发布新快照，失败、取消、跳过保持原值。临时缩短单次 prompt 不触发计数重置。`RequestProgress.Replaced` 丢弃所有模型的旧桶，不影响路由策略的独立计数器。
3. **重算**：丢弃旧统计，`req` 归零，`turn` 重新索引替换后的请求视图。例如 1 条会话前缀、1 条 `user` 摘要、1 条用户原文、1 条助手工具调用消息及配套结果，合计 `[3+1] 4/80 turn`。
4. **触发**：在下一次业务模型调用前检查所选指标，包括同一回合内的工具续接。用户或助手任一方都可能使合计达到或超过上限。若助手发起工具调用时达限，先收齐该批工具结果，再在续请求前压缩；不截断流式消息或拆散工具链。若本轮已经结束，等下一次请求前处理。
5. **防重复压缩**：阈值使用显示的合计数，`retained_turns` 仅记录保留的真实对话条数。没有新增用户提交或助手消息时，重新注入上下文、摘要、工具结果和重复事件都不会再次触发计数压缩。token 预算仍独立生效。[SinceCompaction](../../backend/internal/historyguard/active_turn.go) 仅用于区分检查点后新增内容，不代替整个窗口的消息索引。
6. **恢复**：进度事件携带会话、窗口、模型、修订号和绝对值；同代重复事件幂等，旧代事件不能覆盖新快照。在途状态仅绑定本代请求 ID，不持久化。恢复时从当前窗口重建两类消息索引，不能把旧版仅统计用户的数值当作合计。请求数只读当前窗口，忽略旧 `prior`，不扫描日志补历史。新会话、清空和分叉不继承父请求计数。

### 5.3 窗口生命周期

| 操作 | 窗口与消息 | 请求及缓存 |
| --- | --- | --- |
| 追加消息、提交成功请求 | 同窗口推进修订号，按 ID 增量索引 | 成功请求、助手消息和输入消费一起提交；后续工具失败不撤销前次成功 |
| 切协议、换模型、修改阈值 | 不替换窗口；重新选择显示快照 | 按逻辑模型选桶；目标路由单独验前缀 |
| 临时裁剪、`/compact handoff` | 不写回窗口、不重算 | 不重置计数；交接文本不安装检查点，临时裁剪不动其他路由 |
| 成功压缩、清空、回退、权威历史替换 | 推进窗口代数；分别索引替换历史、空集、选定边界以内的有效历史、权威输入 | 所有请求桶清空并隔离旧路由；回退不复活旧窗口 ID，排除被撤销的待消费输入 |
| 分叉 | 新会话从选定的合法消息边界建首个窗口，父会话不变 | 不复制父请求桶、待发送任务、键或连接；工具不重执行 |
| 恢复 | 读原窗口和修订号，重建索引 | 只取本代请求桶和可验证资料，不续接旧连接 |

## 6. 统一压缩事务

### 6.1 收敛所有入口

实现不另建第二个会话管理器。[compactruntime.MaybeCompact](../../backend/internal/compactruntime/runtime.go) 负责生成和校验候选，宿主负责提交，成功后才调用 `Result.PublishCommitted()`。**生成摘要并不代表窗口已经改变。**

| 入口 | 提交边界 | 计数与恢复 |
| --- | --- | --- |
| [Actor](../../backend/internal/chat/actor.go) 回合前、手动 `/compact` | [ApplyCompactHistory](../../backend/internal/chat/request_session.go) 同步替换历史、推进窗口和缓存 epoch | 保存失败时一起撤销，不再单独重置目标模型 |
| [ReAct](../../backend/internal/agent/loop.go) 回合前、工具续接、超限恢复 | [CompactionCheckpoint](../../backend/internal/agent/compaction_checkpoint.go) 传递待保存记录、投影、进度和 epoch | 持久提交成功后发布进度；仅改 prompt 不开启新统计窗口 |
| [ChatCore](../../backend/internal/chatcore/provider_loop.go) 与 [CLI](../../backend/cmd/aicli/commands/chat_core.go) | `StageHistoryCommit` 延迟到预检通过才执行 | 采用宿主返回的快照；未注册提交的内存循环自行 `Replaced`，两者互斥 |
| [Runtime API 直连](../../backend/internal/api/runtimeapi/handler.go) | `maybeAutoCompactSessionHistory` 只压缩已保存历史，预算含当前提问 | 压缩沿用 `ApplyCompactHistory`；业务回复用 `DirectReplySnapshot` 暂存消息与成功计数 |

Actor 回合前检查和手动 `/compact` 都用带冻结工作区、环境前缀的请求视图核对用量锚点。没有锚点时，若有前缀，`token_before` 仍计入前缀和工具；`token_before_includes_tools` 标明是否已含工具，不能重复相加。`replacement_token_limit` 是为工具和前缀预留空间后的历史预算。前缀不进摘要或替换历史，`token_after` 只统计替换历史，不能直接用两者之差推断节省的请求 token。见[预算回归](../../backend/internal/chat/actor_compact_trigger_test.go)。

### 6.2 每次业务发送前

1. **收集**：收齐已发工具批次的结果，接收队列、实时输入、恢复的待发送项，按 §2 幂等提交。待审批、待回答、未闭合工具链先等待；不在流中截断。
2. **判断**：按实际目标和冻结工具构造只读预检视图，用已提交的 `SelectProgress` 检查 `limit > 0 && total >= limit`，并独立检查完整投影的 token 预算。多原因只生成一个操作。若重选目标或输入修订变化，发送前重新预检。
3. **保护输入**：`Inputs.PendingStart` 从首条未消费消息起保护整个后缀，即使其中已有助手或工具消息。受保护内容不进摘要，按原顺序拼回一次；未消费 ID 缺失、重复、错序或正文、内容块、旧版图片引用改变则拒绝替换。只有 `Inputs == nil` 且宿主标记 `PendingInput` 时，才用 `pendingBatchStart` 按尾部角色推断。仅剩待处理输入时返回 `no_consumed_prefix`，待处理部分耗尽预算时返回 `pending_input_exceeds_budget`。
4. **完成预检**：安装成功后从新快照重建、复核预算；同一触发水位不得递归压缩。仅计数触发失败可保留原窗口并报告失败，硬预算不满足不得发送；上游拒绝历史时不靠改写重试。只有本次真正发送的输入才可被成功回执消费。

### 6.3 完整事务目标与实现边界

下图是事务目标。当前 `operation_id` 用于提交后任务去重，不是所有压缩入口都可查询的通用提交回执。

```text
Evaluate → Prepare(source, operation_id) → Compact → Validate → Commit → Publish
                  └─────────────── 事务外 ───────────────┘       │         │
                                  失败：丢弃候选，不改源窗口 ←─┘         └─ 按提交记录重放
```

- **Prepare / Compact**：冻结 `(session_id, window_id, revision)`、输入边界、投影/授权版本、路由、基础键、工具和预算。同一源版本的并发触发合并或串行重评；网络调用不占数据库写锁。Native、Summary、Deterministic 共享操作 ID 和源快照；按策略允许的降级只换候选，不提前推进代数。
- **Validate**：检查结果非空、摘要完整、覆盖区间和保留 ID 不重不漏、未消费输入逐项不变、工具链闭合、可移植性及当前授权。用最终目标的完整投影复算预算；超限恢复必须确有缩减且满足发送预算。显式手动/计数压缩也不允许安装不可发送的候选。
- **Commit**：以操作 ID 幂等；在一个写事务内对源版本做条件更新（CAS），补齐尚未保存的原始记录，写替换投影、边界、待消费输入、检查点引用、新窗口号、空请求桶、缓存代数和待发布任务。原始记录不追加摘要副本。版本冲突、权限变化或输入新增则拒绝候选，重读重评；绝不覆盖并发追加。无存储宿主也要在同一临界区换完整快照，不能声称已持久化。
- **Publish**：只用提交回执更新内存、发布绝对值和完成事件。提交前取消、跳过或落库失败保留原窗口；提交后断线、客户端取消或发布失败不回滚，重连按操作 ID 读已提交版本并补发。若提交结果未知，先查回执再决定是否重试。不能回滚已发生的上游费用。

**当前实现**：[Runtime](../../backend/internal/compactruntime/runtime.go) 在切出待处理后缀、选择降级路径之前确定操作 ID。未显式提供时按源请求派生；若元数据不能 JSON 序列化则使用随机 ID，不承诺重新生成同一个 ID。候选提交后通过 `sync.OnceFunc` 发起一次限时 30 秒的同步发布。SQLite 宿主把适用的两类任务与窗口替换写入同一事务，提交失败则一起回滚：

- **检查点与事实**：[Summary](../../backend/internal/compactruntime/local.go) 准备检查点和事实，[Native](../../backend/internal/compactruntime/remote.go) 准备事实。有持久目标时写入 [session_compact_ledger_outbox](../../backend/internal/chat/compact_ledger_outbox.go)。提交后从队列交付，成功才删除；进程退出后，下次使用匹配的会话、用户、会话代数及目标存储时重试。检查点只接受同 ID 同载荷的重放，事实按来源去重。不是后台无条件扫描全部会话。
- **项目记忆刷新**：配置启用且非 `deterministic` 模式时，写入 [session_compact_refresh_outbox](../../backend/internal/chat/compact_refresh_outbox.go)。[记忆运行时](../../backend/internal/memoryruntime/compact_refresh.go) 按操作 ID 确保持久任务存在，再确认会话侧队列。同步发布与[启动及定期维护](../../backend/internal/memoryassembly/maintenance.go) 共用租约和结果回执。失败可重试，不能据此承诺上游服务只收到一次请求。

无持久存储的宿主没有跨进程保证。以上任务也不重放所有 UI 事件。摘要复用另行校验实例、源输入、基础键、阶段、工具、保留策略、预算及项目记忆修订；实例重建后不命中。

### 6.4 读写一致性与旧数据

- [SQLite](../../backend/internal/chat/sqlite_storage.go) 的 `Load` 在同一只读事务中读元数据、提示投影与修复所需的原始消息。`updateSessionTx` 检查历史修订和会话代数，携带 `writeSource` 时还检查源窗口、进度修订、缓存 epoch 和输入消费记录。压缩的首次保存和后续更新都对比原始批次与最终替换历史，避免通过预检后再修改待处理输入。清空、回退或撤回失败批次会阻止旧快照反写；仅撤回失败批次不清空此前成功请求。
- `compact_request_progress` 保存 `session_id`、`window_id`、`revision`、`retained_turns`、模型桶和 `input_consumption`。输入 ID 缺失表示未知，`false` 表示尚未消费，`true` 表示已消费。压缩只保留仍在窗口内的输入记录。`revision` 是请求进度修订，不等同于 `HistoryRevision`。旧数据仅有一个模型桶时可沿用其代数；旧多桶存在非零独立代数时保留最高代数、舍弃歧义桶。拆分之和不等于总数则 `SplitKnown=false`。不读取旧 `prior` 或扫描日志，`turn` 从实际窗口重建。
- [TUI](../../backend/cmd/aicli/commands/chat_request_progress.go) 校验会话、窗口、修订号与兼容代数字段；不同模型按各自绝对值更新，拒绝旧版单模型代数重置整个会话。未带版本的总数只可补初始无版本快照。临时预显按请求 ID 清理；失败事件带原进度，不计作成功。

## 7. 实施范围与验收

### 7.1 交付清单

| 范围 | 已实现及回归入口 | 剩余工作 |
| --- | --- | --- |
| 进度 | [ChatCore 并行工具达限](../../backend/internal/chatcore/request_progress_test.go)、[ReAct 重建循环与续接](../../backend/internal/agent/request_progress_test.go)、[TUI 宽度、预显与版本](../../backend/cmd/aicli/commands/chat_request_progress_test.go)、[输入绑定与重复完成](../../backend/internal/historyguard/request_inputs_test.go) | 旧数据缺少来源时只展示总数，不推断拆分 |
| 输入与存储 | [API 批量输入与直连续接](../../backend/internal/api/runtimeapi/handler_test.go)、[SQLite 消费记录、失败撤回、并发写入及清空](../../backend/internal/chat/request_progress_test.go) | §2 对外多模态批量写入、显式重放与跨请求幂等；窗口索引去重不等于所有入口都拒绝同 ID 异内容 |
| 投影 | [图文顺序、工具配对与拒绝](../../backend/internal/llm/provider_adapter_request_test.go)、[原生检查点隔离](../../backend/internal/llm/remote_compact_test.go)、[切换失败保留原选择](../../backend/cmd/aicli/commands/chat_model_switch_test.go)、[HTTP 矩阵](../../backend/cmd/aicli/commands/chat_request_matrix_test.go) | 逐块映射报告；真实 Gateway、WebSocket 和 Native 压缩仍未验收 |
| 缓存 | 统一基础键；[CLI 多路由、有界淘汰、账号与工具 schema 变化、迟到回执](../../backend/cmd/aicli/commands/chat_prefix_cache_test.go)；§8 比较直连 A → B → A 的出站前缀 | 24 个单次调用组合不等于所有协议对的往返和改写组合 |
| 压缩 | [候选、降级和预算](../../backend/internal/compactruntime/runtime_test.go)、[三次跨入口压缩与 SQLite 恢复](../../backend/internal/chat/actor_compaction_checkpoint_test.go)、[检查点及事实重试](../../backend/internal/chat/compact_ledger_outbox_test.go)、[记忆刷新恢复](../../backend/internal/memoryruntime/compact_refresh_test.go) | 尚无可按操作 ID 查询的通用窗口提交回执，不能保证断线后重放全部完成事件 |

### 7.2 完整验收标准

以下是目标矩阵，不能把单一适配器测试、单一存储测试或 §8 的两条实测路由外推到整行。

| 验收场景 | 必须观察到的结果 |
| --- | --- |
| 四协议 × 三入口，3 条用户消息，其中一条有图文；一条助手消息发出两个同名并行调用，结果倒序 | `[3+1] 4/80 turn`、2 次调用、2 条结果；关联正确，`system` 指令不计数。投影前后原始历史逐项相等 |
| Codex 请求含会话前缀和提问两条 `user` 消息，助手已提交 12 条消息 | `[2+12] 14/80 turn`；重复事件、工具续接和恢复历史不重复计算前缀 |
| `[3+76] 79/80 turn` 时提交 1 条仅含并行工具调用的助手消息 | `[3+77] 80/80 turn`；工具结果不增加分子，下一次续请求前触发一次压缩，不等待新用户输入 |
| `[3+76] 79/80 turn` 时批量或实时追加 2 条新用户消息 | `[5+76] 81/80 turn`；发送前触发，两条新消息原样保留且各发送一次，首次成功只加 1 个用户请求 |
| 同文不同 ID、同 ID 重放、同 ID 内容冲突、完整历史替换 | 分别追加、幂等、拒绝、重建窗口；不是按数组长度推断 |
| 首次失败后重试、同请求多条助手消息、工具执行失败、重复完成事件 | 只消费一次提交；按消息数增加 `turn`，只计一次成功 `req`；参数分片不计数 |
| 每对协议 A → B → A；B 未追加 / 正常追加 / 修改最后一组的合并形式 | 无追加时 A 的可缓存部分及键不变；有追加时保留可验证公共前缀并包含全部新增信息；不能增量就全量。B 无 A 的私有块 |
| 账户、端点、权限、工具 schema 或隐私策略改变 | 不接受旧范围内的缓存与续接状态；已撤回的工具不可用。仅改变状态栏模式不改请求前缀 |
| A → B 压缩 → A；压缩取消、落库失败、重复完成事件、旧请求迟到、SQLite 恢复 | 成功后仅新窗口生效；失败保持旧窗口。无跨代累计、回退或重复触发 |
| `request` / `turn` 动态切换，宽窄终端、上限 0、旧数据缺来源 | 只出现一个单位；完整拆分之和等于分子；阈值判断与已提交数一致 |
| 连续三次有效压缩，含回合前、工具续接和手动入口 | 每次仅推进一个窗口，所有模型旧桶失效。只有一条 `user` 摘要且无其他注入时为 1 turn、0 req；无重复摘要和原地压缩循环 |
| Native 不可用 → Summary；显式 Native 失败；旧原生检查点换协议 | 自动降级同源基础键、最多提交一次；严格模式失败不改状态；无通用表示不得丢弃原生项继续发送 |
| 压缩期间新输入、落库失败后重试、记忆刷新失败 | 过期提交失败，不丢输入；失败候选不生效，策略变化不复用；成功后检查点、事实与刷新效果不重复 |
| SQLite 并发恢复、提交后断线、旧自动保存迟到 | 只读到完整旧版或新版；重连恢复新版，原始记录不重复，旧保存无法反写 |
| 清空快速路径、回退、分叉、`handoff`、单路由临时改写 | 按 §5.3 验证持久化再加载；父会话与无关路由不受影响，旧事件无法复活统计 |

## 8. 实施后验证记录

2026-12-29，工作区基于 `d223ce7f`。**双模型实测通过，8 次 HTTP 200，`TestRequestWindowLive` 用时 22.76 秒。** 计数来自 ChatCore 进度回调和 `IndexWindow`，不是 TUI 截图。下表是同一次运行的观测值，不是固定用量或性能承诺。

> §8.2–8.3 保留当时的读数，当时 `turn` 不计 `user` 摘要。按现行 §5，每个含一条 `user` 摘要的窗口左侧多 1 条，`req` 不变。当前 Codex 请求与状态栏的对照测试见 [`TestChatRequestProgressProjectedUsers`](../../backend/cmd/aicli/commands/chat_request_progress_test.go)。

### 8.1 真实路由与测试边界

| 代号 | provider | 请求体 `model` | 实际协议 |
| --- | --- | --- | --- |
| A | `mdkj` | `gpt-6.1-sol` | Codex，流式 HTTP |
| B | `magpie` | `opencode-go/deepseek-v4.1-flash` | OpenAI Chat `/chat/completions`，每次均核对 `reasoning_effort=max` |

[真实路由测试](../../backend/internal/chatcore/request_window_live_test.go) 从配置读取两条直连路由，`chatcore.ExecuteToolLoop` 共享内存历史和请求进度，通过 `HistoryCompactor` 调用 `compactruntime.MaybeCompact`。使用合成消息，禁用自动标题、WebSocket 和重试，不修改用户配置或持久会话。阈值只在测试内覆盖。测试宿主用 `4 + window_id` 模拟基础键代数；摘要只传源 `Session.Epoch`，不传显式键。HTTP 调试回调要求请求体完整且能解析，逐包核对协议和模型。

在 `backend` 执行以下命令，需已配置两条路由且会产生真实 API 费用。默认 `go test` 不运行此用例。

```sh
go test -tags request_window_live ./internal/chatcore -count=1 -run '^TestRequestWindowLive$' -v -timeout=5m
```

### 8.2 跨协议往返与一次模型摘要

设 `request` 上限为 2，预置两条含不同标记的真实用户角色消息，再追加第 3 条提问。B1 引入第三个标记，A2 读回它。A3 发送前，A 已满 2 次，触发 `request_round_limit`，以 `pre_turn`、`KeepRecentMessages=1` 生成摘要。核对 `summary_source=provider`，非本地降级。A3 从摘要读回第一、第三个标记，切回 B2 后仍能回答第二个标记。**5 次业务回答精确匹配，连同摘要共 6 次 HTTP 200**。

| 顺序 | 出站键 | 相对本路由首包的公共输入项 | 上游报告缓存读取 / 输入 tokens |
| --- | --- | --- | --- |
| A1 | epoch 4 | 基准 `input` 3 项 | 3968 / 4199 |
| B1 | epoch 4 | 基准 `messages` 5 项 | 0 / 93 |
| A2 | epoch 4 | 3 / 3 | 4196 / 4261 |
| A 摘要 | epoch 4 | 3 / 3 | 测试未记录摘要用量，不按 0 处理 |
| A3 | epoch 5 | 0 / 3 | 0 / 758 |
| B2 | epoch 5 | 0 / 5 | 0 / 125 |

公共项按完整出站 JSON 数组从头逐项比较，非 token 数；A2 与 A1 的 `instructions`、`tools` 字段也相等。待处理问题在摘要请求中出现 0 次，在 A3 请求中恰好出现 1 次。表中五个业务请求均有缓存用量上报。A2 有读取证据，但无法将命中归因于某一条历史；不能据此推断跨供应商共享缓存、摘要命中或 Gateway 的最终键一致。

| 观察点 | 窗口 | 当前路由用户请求 + 续请求 | 全窗口用户 + 助手 |
| --- | --- | --- | --- |
| A1 完成 | 0 | `1+0` | `3+1` |
| B1 完成 | 0 | `1+0` | `4+2` |
| A2 完成 | 0 | `2+0` | `5+3` |
| 摘要提交、发 A3 前 | 1 | A、B 均为 `0+0` | `1+0`，仅保留待处理问题 |
| A3 完成 | 1 | `1+0` | `1+1` |
| B2 完成 | 1 | `1+0` | `2+2` |

### 8.3 工具续接中途压缩

独立内存会话，B 的 `request` 上限设为 1。模型发出一次 `fixture_color` 调用；工具结果写入后触发 `mid_turn` 本地 `deterministic` 压缩，续请求准确返回 `LIME-57`，工具执行次数为 1。两次 HTTP 200，出站键从裸会话 ID 变为 epoch 1，缓存读取 / 输入 tokens 分别为 0 / 291 和 0 / 430。

进度回调实测 `窗口:用户请求+续请求` 为 `0:1+0 → 1:0+0 → 1:0+1`。新窗口只有助手续请求，按 §5 显示 `[0+1] 1/1 req`；`IndexWindow` 得到 1 用户、2 助手，共 3 turn，不含工具结果。旧窗口成功的用户请求不累加到新窗口。

### 8.4 本地回归

最终复测：**19 个 Go 包的 `-short` 联合回归全部通过**（退出码 0），AICLI、Runtime Server 和 Runtime API 构建成功。在 `backend` 执行，不需要打开真实路由测试标签：

```sh
go test -short -count=1 -timeout=900s ./cmd/aicli/commands ./internal/api/runtimeapi \
  ./internal/chat ./internal/agent ./internal/llm ./internal/chatcore \
  ./internal/historyguard ./internal/types ./internal/compactruntime ./internal/contextmgr \
  ./internal/llm/adapter ./internal/llm/providercompat ./internal/agentconfig \
  ./internal/memoryassembly ./internal/memoryruntime ./internal/runtimeserver \
  ./internal/runtimehost ./internal/sessionmeta ./cmd/aicli/ui/render/encoding
go build ./cmd/aicli ./cmd/runtime-server ./internal/api/runtimeapi
```

重点验证：

- SQLite 首次保存拒绝待处理输入正文被改写，更新时拒绝同文消息错序、图片引用丢失及已消费输入重新激活。失败后重新加载，历史和进度保持原值。
- 同一会话依次完成回合前、工具续接中、手动三次压缩。每次从 SQLite 重载，窗口和缓存 epoch 同步推进到 1、2、3，所有模型的旧请求桶均清空，保留消息水位与实际窗口一致。
- 检查点和事实写入覆盖进程退出后恢复、事务回滚和部分交付重试；项目记忆刷新另测持久任务恢复。
- 缺少范围的 Native 检查点拒绝回放；待处理批次中的提醒和指令不计入对话；第 80 条对话消息发出两个并行工具调用时仍保留完整工具链。
- [WebSocket 取消测试](../../backend/internal/llm/codex_lifecycle_test.go) 等客户端读到带 ID 的 `response.created` 后再取消，不以服务端写完作为同步点。专项连续 10 轮通过。

§8.1–8.3 的真实请求覆盖直连 HTTP、模型摘要和工具中途规则压缩，不覆盖真实 Gateway、WebSocket 或 Native 压缩。SQLite 一致性和 TUI 显示由本地测试独立验证。

### 8.5 本地 HTTP 协议矩阵

在 `backend` 执行 `go test ./cmd/aicli/commands -run '^TestRequestWindowHTTPMatrix$' -count=1`，四协议 × 直连/Gateway/CLI × 流式/非流式的 24 个组合全部通过。矩阵同时核对：

- `OpenAI`/`Codex` 的直连与 CLI 基础缓存键，以及 Gateway 按 provider、模型和最终工具面派生的 `gw_` 键；
- Gemini 的 `generateContent`/`streamGenerateContent?alt=sse` 端点；
- 3 条用户消息、1 条含图文消息、2 个同名并行调用及倒序结果的关联；
- 指令不计入窗口，源历史和工具声明在请求后保持不变。

### 8.6 Actor 跨轮前缀排查

修复前的一份 Gemini HTTP 存档中，按请求序号相邻、同路由、跨 `logical_turn_id`、两次均为 Actor 且 HTTP 200 筛得 11 对。按 §4 的顺序先看静态字段，再看输入，不重复计数：

| 请求序号 | 分类 | 证据 |
| --- | --- | --- |
| 31→32、54→55、60→61、72→73、85→86 | `layout_changed` | 团队目录从 `systemInstruction` 移入用户输入；除 31→32 还有其他指令变化外，其余四对去掉目录后系统指令一致 |
| 10→11、12→13、16→17、18→19、88→89、91→92 | `input_changed` | 系统指令不变，团队目录移到后续用户消息，原输入不再是完整前缀 |

54→55 和 91→92 只保留请求首尾。前者可从尾段解析完整系统指令；后者按 `body_bytes` 对齐尾段，偏移 212198 处旧请求继续追加目录 part，新请求已结束该 `parts` 数组。能确认变化，但无法断言被省略的中段是否更早变化。

新请求先用 `_request_debug.prefix_previous_request_id` 核对实际比较对象，失败请求不会取代最近一次成功请求。再读 `prefix_reason`；若为 `input_changed`，用 `prefix_first_changed_index` 和可选的 `prefix_first_changed_part` 定位（下标从 0 开始）。这些字段在截断存档前根据完整出站数据计算，[截断回归](../../backend/internal/llm/request_body_marshal_test.go) 覆盖两份存档首尾完全相同、仅中间 part 不同的情况。

[本地 Actor 回归](../../backend/internal/chat/actor_request_prefix_test.go) 同时覆盖流式和非流式：目录不变时只在系统指令中出现一次；目录更新时报告布局变化，再次沿用时保留前缀。压缩提交后的首个请求和回退后的首个请求均不与旧窗口比较。
