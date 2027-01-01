# AICLI 会话分析、最低要求与上游预算自动轮转实施方案

状态（2027-01-01）：**真实模型低阈值轮转通过，尚未核对供应商配额**。第 8、9、12 节记录客户端实测证据及缺口，其余各节保留设计目标，不代表已经发布。配置见[可选示例](../../backend/docs/config/examples/codex-session-budget.yaml)、[继承与校验](../config/aicli-config-load-save.md#模型级上游预算和最低要求)和[轮转说明](../compact/README.md#上游预算与验收)。

**阅读导航**：第 1–5 节解决「还能否继续发送、何时安全轮转」；第 6–9 节给出预算界面与实施验收；第 10–12 节补充「独立会话是否符合最低要求、消耗在哪里、如何持续监控」。最低要求是独立会话的验收条件，不是发送首条请求的前置条件，也不能覆盖最高限制。

## 1. 目标与现状

本方案按需求给出的上游限制设计可选模板：每个上游会话最多 **80 轮助手生成、95 次实际发送**，不是所有模型的默认值。工具执行本身不计次，回传给模型按实际发送计次，重发另计。目标是在同一个本地聊天中连续完成任务，不向同一上游会话提交第 81 轮助手生成或第 96 次计入配额的调用。

将当前互斥的计数选择改为**消息数、助手轮数、累计调用次数**三个独立维度，任一命中即处理。Token 阈值和旧版成功请求计数继续可用。普通压缩解决上下文长度问题；上游预算不足时必须完成新会话交接，不能把缩短历史当作额度恢复。

本方案延续 [AICLI 请求进度方案](aicli-request-progress-20261229.md)、[Codex 压缩后会话策略](codex-http-ws-compact-session-strategy-20261231.md) 与[压缩机制说明](../compact/README.md)。

| 已有机制 | 代码依据 | 对新需求的影响 |
| --- | --- | --- |
| `auto_compact_round_mode: turn` | [RequestProgress.LimitReached](../../backend/internal/historyguard/window.go) | 在发送前统计当前输入中的 user + assistant，含以 user 注入的上下文；不是助手轮数。保留水位防止刚压缩又因相同历史触发。 |
| `auto_compact_round_mode: request` | [CommitRequest](../../backend/internal/historyguard/request_inputs.go) | 只提交当前窗口、当前 provider/model 的成功业务请求。失败和重发不会逐次累计。 |
| `AssistantRequests` | [RequestBinding.Source](../../backend/internal/historyguard/request_inputs.go) | 表示未携带新用户提交的续请求。第一条回复由用户提交触发，也是一轮助手输出，但不属于这个字段。 |
| `NextWindow` / `Replaced` | [RequestProgress](../../backend/internal/historyguard/request_progress.go) | 提交压缩后旧模型桶失效。若保留上游线程，原线程已消耗的额度不能随之清零。 |
| `codex` / `new_session` | [stageCompactSession](../../backend/internal/compactruntime/session_strategy.go)、[HandoffSession](../../backend/internal/llm/session_context.go) | 前者保留线程、推进窗口；后者切换上游线程与缓存身份。复用已存在的交接能力，不新建本地聊天。 |

例：旧线程已调用 70 次，因 Token 达标在原线程压缩。此后窗口成功请求数可以是 0，但上游只剩 25 次。若再按新窗口的 95 次计算，将错过硬上限。

## 2. 计数契约

### 2.1 以实际模型发送为累计调用单位

`累计调用次数 = ModelAttempts`。`ToolContinuations`、`RetryAttempts`、`CompactAttempts` 是发送尝试的分类，彼此可能重叠，不再加到总数上。`ToolExecutions` 仅作工具诊断，不扣额度，不能用工具批次长度预测本次调用增量。

| 事件 | 累计调用增量 | 助手轮数处理 |
| --- | ---: | --- |
| 用户提交、上下文注入、历史重放准备 | 0 | 0 |
| 首次向模型发送业务请求 | +1 | 发送前预占 1 轮；产生助手输出后确认 |
| 一次助手回复包含文本、推理和多个工具调用 | 0 | 合计 1 轮；只有工具调用而无文本也算 1 轮 |
| 本地执行一个或多个工具，含失败、重试、审批、并行执行 | 0 | 0 |
| 收齐 N 个结果后合并发送一次模型续请求 | +1 | 和普通业务请求相同 |
| 工具结果分 K 次实际发给模型 | +K | 每次独立生成分别核算 |
| HTTP 重试、WS 业务帧重发、已发送 WS 后回退 HTTP、整轮重试 | 每次实际发送 +1 | 每次重新预占；不重复确认同一次输出 |
| 仅握手失败后改用 HTTP | 仅 HTTP +1 | 握手不产生助手轮 |
| 计划重试、等待退避、取消未发请求、流式 delta、重复完成通知 | 0 | 不新增轮次 |
| 旧线程的远程摘要、原生压缩和降级请求 | 每次实际发送保守 +1 | 可能生成助手输出时预占；本地确定性压缩两项均为 0 |

**示例**：用户提出任务，第一次模型回复要求并行读两个文件；结果合并后第二次模型回复要求修改文件；修改完成后的第三次发送在产生输出前失败，第四次重发成功并给出最终答复。共 3 次工具执行、3 轮助手输出、3 次成功业务请求、**4 次累计调用**。其中只有两次逻辑上的工具续请求，后一次实际发送了两次。不把 3 个工具另加到 4 次发送上。

### 2.2 助手轮与可观测边界

- 助手轮指一次生成的助手回复，不是用户提交次数、Agent 步数、流片段数、当前窗口 assistant 行数或 `AssistantRequests`。同一输出按稳定生成标识去重，跨 HTTP/WS 统一处理。
- 能证明未产生助手输出时释放该轮预占，已发请求仍计调用。已有部分输出再失败或状态不明时，保守保留该轮占用并标注不确定，不因重试或错误回滚已消费额度。
- 请求预热若实际发出 `response.create`，在未证实上游豁免前按同线程一次发送预占；纯连接预热不计。控制帧、心跳不算模型请求。
- 这是本项目选定的工具计次规则，尚不是对上游内部计数器的实测结论。上线前对照上游回执核对部分输出、预热、压缩请求及网关内部重试。网关若可独立重发，应在最终发送端执行同一预算或设置可验证的转发次数上界；仅事后回执不足以阻止越界。无法确定上界时必须标明客户端可观测范围，不能宣称上游硬限制已得到保证。

## 3. 模型配置与兼容

配置落在 `providers.items.<provider>.model_capabilities.<model>`。下面是针对该上游的可选模板，不把 80/95 硬编码为所有模型的默认值。示例使用本地确定性压缩，改用 `custom` 文件交接时必须同时设置有效的写入和续接提示词。

```yaml
providers:
  items:
    example_codex:
      model_capabilities:
        "*":
          max_context_tokens: 250000
          auto_compact_ratio: 0.8
          auto_compact_token_limit: 200000
          auto_compact_message_limit: 0
          auto_compact_assistant_turn_limit: 80
          auto_compact_assistant_turn_reserve: 5
          auto_compact_call_limit: 95
          auto_compact_call_reserve: 5
          auto_compact_mode: deterministic
          compact_session_strategy: new_session
```

| 新增字段 | 作用域 | 示例含义 |
| --- | --- | --- |
| `auto_compact_message_limit` | 当前压缩窗口 | 0 关闭；正数沿用 `turn` 的发送前消息投影和保留水位 |
| `auto_compact_assistant_turn_limit` | 上游会话 | 80 轮硬上限 |
| `auto_compact_assistant_turn_reserve` | 上游会话 | 预留 5 轮，已用 75 轮后启动交接 |
| `auto_compact_call_limit` | 上游会话 | 95 次实际模型发送硬上限 |
| `auto_compact_call_reserve` | 上游会话 | 预留 5 次，已用 90 次后启动交接 |

1. **继承与关闭**：新字段按模型显式值、`*`、缺省 0 解析。空白表示继承，显式 0 表示关闭对应限制或不预留。使用可选整型区分缺省和 0，不能沿用丢弃 0 的 YAML 写法。JSON 更新区分未提交、清除覆盖和设置为 0。模板中的 5 是建议初值，不是完成交接的保证。
2. **校验**：只接受非负整数。硬上限启用时要求 `0 ≤ reserve < limit`；关闭上限时对应预留不生效。校验继承后的有效组合，失败返回完整模型字段路径。保留既有 Token 解析优先级：显式 token 阈值优先于比例推导值。
3. **旧配置**：未配置新字段的模型保持原行为。旧 `turn + limit` 在未指定新消息阈值时继续生效，不重复判断；旧 `request + limit` 仍是窗口成功业务请求阈值，可与新维度并存。不得静默改成累计调用上限。仅编辑无关字段时不迁移旧键。
4. **策略**：本期自动换线程复用 Codex `new_session`。开启任一上游硬限制时，要求有效策略为 `new_session`；界面提示用户显式切换，不静默修改。拒绝不支持该策略的协议和显式 `native + new_session`。`auto` 按既有规则使用可移植摘要。旧配置仅启用窗口压缩时仍可保留线程。
5. **热更新**：模型卡刷新、别名解析、直连和网关使用同一有效配置。降低上限后在下一次发送前立即重算，不能清零历史用量；提升上限或更换模型也不重置同一线程计数。

## 4. 状态、持久化与恢复

保留 `RequestProgress` 负责窗口、成功请求和用户输入消费。新增独立的 `UpstreamSessionProgress`，按实际上游会话身份及其提供商作用域维护，绑定本地会话，但不按当前模型名或 `WindowID` 重新开户。多个执行入口访问同一线程时共享预算。

| 状态 | 用途 |
| --- | --- |
| `UpstreamThreadID`、`Generation`、`Revision` | 标识当前上游线程、轮转代次、单调修订号，拒绝旧代迟到的写入 |
| `AssistantTurns`、`ModelAttempts` | 已确认用量，独立于窗口大小和成功请求数 |
| `ToolContinuations`、`RetryAttempts`、`CompactAttempts` | 诊断分类，不参与二次求和 |
| 在途预占、尝试 ID、生成 ID、计数可信度 | 并发准入、幂等结算、断电恢复和未知用量处理 |

- 在会话所有者锁或存储版本检查下原子预占，持久化成功才允许发送。每次实际重发有新的尝试 ID，同一次发送穿过多层封装只结算一次。已发送的尝试由预占转为已用，不能同时计入两者。能够证明从未发送才释放调用预占。
- SQLite 与文件存储均需覆盖恢复。进程在发送后、收到结果前退出时，未结算且无法证明未发的尝试保守占用。已完成记录可按代次和可靠水位收敛，不能靠事件回放累加。
- 恢复旧会话若只能读到成功请求数，不能据此推导重试次数。标记「未知」，启用硬限制时需从可靠回执恢复，或先用无需旧线程请求的方式交接；无法安全交接则暂停并提示。
- 保留线程压缩只更新窗口；新线程及检查点成功提交后才创建新预算。失败回滚替换历史，但不撤销交接中已发生的旧线程调用。`/resume`、重启、重连和同线程切模型均恢复原预算；`/new` 确认新身份后建立新预算。

## 5. 轮转与发送前检查

### 5.1 两个检查点

统一在 `historyguard` 计算 `CompactDecision`，返回动作、主要原因、全部命中原因和各维度的已用、预占、上限、剩余。各入口不得自行复制计数公式。

1. **逻辑请求前决定是否交接**：在用户请求、工具续请求、目标自动继续及错误恢复前，对所有已启用维度做 OR 判断。上游任一维度 `已用 + 在途预占 ≥ 上限 − 预留` 时优先轮转；否则按消息数、旧成功请求数、Token 预算决定是否普通压缩。多项同时满足时只提交一个检查点。
2. **实际发送前决定是否放行**：每次发送，包括内部重试、回退和生成摘要，均需对所有已启用的硬限制原子检查 `已用 + 在途预占 + 本次增量 ≤ 上限`。等于上限的最后一次在硬限制内，但预留部分只用于交接。若普通业务重试触及软阈值，则停止重试并将轮转需求返回会话所有者，不在传输层递归压缩。

建议原因按硬限制、上游软阈值、普通窗口阈值依次排序。新增 `session_call_limit`、`session_assistant_turn_limit`，保留旧 `user_turn_limit`、`request_round_limit` 和 Token 原因。预算阻断错误不可被普通重试策略重新发送。

### 5.2 工具边界与交接事务

1. 工具批次按现有权限和执行规则完成，保存配对结果及副作用回执。**不按工具数预占模型调用**。在下一次真实发送前检查预算；合并结果只申请一次发送。若工具内部另发同线程模型请求，该发送同样走准入。
2. 同一代次只允许一个轮转事务。暂停新的普通发送，等待在途请求结算，冻结旧线程与历史版本。预留额度内可执行 `summary` 或 `custom` 交接，交接请求本身不再触发软阈值，但不得突破硬上限。
3. 额度不足、交接失败或结果不完整时，允许使用符合策略的本地 `deterministic` 交接。无法保留未处理输入、工具结果或任务状态时安全暂停，不绕过审批，不重放已执行工具，不无限重试。普通窗口压缩失败可沿用原行为，但后续发送仍须经过硬限制检查。
4. 一次提交替换历史、交接凭证、新线程和缓存身份、窗口进度与新预算代次。提交失败时保留旧身份和已消耗额度。成功后断开旧响应关联，新线程首帧不引用旧 `previous_response_id`，未消费的用户输入只发送一次。本地会话、审计记录和权限保持不变。
5. 发送前重新读取已提交的代次，防止等待中的旧请求写回新线程。重放安全性沿用原协议约束，不能把换会话当成重放已产生副作用操作的许可。

## 6. 两套编辑器与运行时展示

在 [frontend 模型编辑器](../../frontend/src/components/workspace/settings/runtime-provider-domain-editor/provider-model-compact-fields.tsx) 和 [Micro Web 模型编辑器](../../backend/cmd/aicli/commands/web/js/provider-editor.js) 同步替换原互斥下拉框，保存同一份配置契约。

| 区域 | 展示与交互 |
| --- | --- |
| 上下文限制 | Token 比例、Token 阈值、消息数。说明消息数包含 user 和 assistant，不等同于助手轮数。 |
| 上游会话限制 | 助手轮数上限、预留轮数、累计调用上限、预留次数。实时算出「75 轮或 90 次时启动交接，硬上限 80 轮 / 95 次」。 |
| 计次提示 | 「工具执行不扣次数。多个工具结果合并发给模型算 1 次，分开发送分别计次，实际重发另计。」 |
| 交接方式 | 压缩模式、压缩后会话、提示词、策略冲突提示；不支持自动轮转的协议明确标注限制。 |
| 高级兼容 | 展示原成功业务请求阈值与来源。空白、0、显式值和通配符继承可区分，切模型、刷新和再次保存不得丢失。 |

模型卡片展示配置摘要，例如「助手上限 80 轮 · 调用上限 95 次 · 新会话」。CLI、Micro Web 与 frontend 的运行状态消费后端同一绝对快照，不通过数消息或事件条数自行推算。示例：

```text
上下文 126K/250K · 消息 62 · 助手 68/80 · 调用 84/95
第 3 代上游会话 · 距提前交接还有 7 轮或 6 次调用
```

`/status` 展示已用、预占、剩余、重发、工具续请求、压缩尝试、观测范围和可信度。未知显示「未知」，不显示 0。轮转完成事件保留触发时的旧代次、用量与原因，并同时发布新代次快照；失败显示原因和可继续操作，不把失败报告为已切换。

## 7. 分阶段实施清单

以下代码路径相对于仓库根目录。每阶段先增加对应测试，复用现有 `historyguard`、压缩事务和会话存储，不引入第二套历史系统。

| 阶段 | 主要改动位置 | 交付与退出条件 |
| --- | --- | --- |
| P1 配置契约 | `backend/internal/agentconfig/`、`modelcard/`、`providerops/`、`llm/model_capability.go`；`backend/cmd/aicli/commands/web_config_handlers.go`、`chat_config_refresh.go` | 模型卡读写、合并、继承、校验和热更新统一；旧 YAML 原样工作，显式 0 可往返。 |
| P2 计数与持久化 | `backend/internal/historyguard/` 新增 `session_progress.go`、`session_budget.go`、`compact_decision.go` 及测试；`backend/internal/chat/` 的 `request_session.go`、SQLite 和文件存储 | 同线程跨窗口累计，预占可恢复、重复事件幂等、并发不会超发。 |
| P3 请求与轮转 | [Agent 循环](../../backend/internal/agent/loop.go)、[共享工具循环](../../backend/internal/chatcore/provider_loop.go)、[Actor](../../backend/internal/chat/actor.go)、[Runtime API](../../backend/internal/api/runtimeapi/handler.go)、[CLI](../../backend/cmd/aicli/commands/chat_core.go)、`backend/internal/compactruntime/` | 所有业务入口使用同一决策，工具续请求不漏检，交接提交和计数切代一致。 |
| P3 传输准入 | `backend/internal/llm/` 下的 `provider.go`、`gateway_client.go`、`codex_websocket.go`、`codex_policy.go`、`remote_compact.go`；CLI `chat_http.go`、`chat_turn_auto_retry.go` | HTTP、WS、网关、重发和降级各在实际发送边界扣一次。不能只在 `retry_executor.go` 发出重试通知时计数。 |
| P4 双端配置与状态 | `frontend/src/components/workspace/settings/runtime-provider-domain-editor/`、`frontend/src/types/runtime/provider-ops.ts`、中英文词条；Micro Web `provider-editor.js`；CLI `chat_request_progress.go`、`chat_status.go` | 两端配置互通，模型切换、保存与刷新一致，状态栏和详情区分窗口与上游代次。 |
| P5 集成与上线 | Go 模拟上游、frontend Vitest、`backend/scripts/verify-micro-web-model-editor.mjs`、`docs/compact/README.md`、`docs/config/aicli-config-load-save.md` | 通过下述矩阵，更新用户文档和配置模板，记录实测口径与适用范围。 |

## 8. 验收矩阵

`scope=client_sends` 统计客户端可观测的发送，`pending` 已包含在已用量中，不能再加一次。以下分列真实模型、模拟 HTTP/WS 和隔离浏览器结果。

**真实模型低阈值轮转：通过。** [TestSessionBudgetLive](../../backend/internal/llm/session_budget_live_test.go) 通过本机 `magpie_codex` 网关执行 `SessionActor → ReAct → Codex HTTP/SSE → 临时 SQLite`。传输层逐次核对 `mdkj/gpt-6.1-sol`、`high`、流式请求和唯一只读工具 `get_stock`。两次独立授权的成功样本分别发送 4 次，均为 Responses Lite、HTTP 200，请求体长度与账本逐条相等，每组各 5,744 B。客户端重试、远程压缩和每次提交结束时的未结算预占均为 0。

| 独立提交与答案 | 本次请求体字节 | 当代验收与轮转 |
| --- | --- | --- |
| 查询库存 → 437 | 1,000 + 1,346 | 初始配置为助手 80 轮、发送 95 次，各预留 5。只执行一次查询，下一次发送回传匹配结果；交互 1/2、有效助手历史 1/15，指令、工具声明、成功配对通过，合计 3/5 `unmet`。 |
| 扣除 39 → 398 | 1,728 | 仅在内存里将发送上限、预留、最低历史改为 4、1、2。沿用第 1 代账本，累计发送 3 次，交互 2/2、历史 2/2，5/5 `met`；已到发送交接线，助手轮未触线。 |
| 再预留 17 → 381 | 1,670 | 仅因 `session_call_limit` 轮转一次，保留旧代 5/5。第 4 次发送换 Session-Id，无旧 `previous_response_id`，待发标记仅出现一次。第 2 代发送 1 次、交互 1 次、历史和配对均为 0，2/5 `unmet`；本地累计 4 次发送、3 次交互、1 组配对。 |

**第二次授权的逐请求核对（2027-01-01 07:54 UTC）**：下表只含这一次运行。`#` 是预占时的账本修订号；结算与换代也推进修订号，编号跳跃不表示丢失请求。轮次以该轮首个发送编号表示。耗时为预占到结算的毫秒数，不是首字延迟。每次输入均有有效系统指令、1 项有效工具声明。

| 发送顺序 / 编号 | 代 / 窗口 / 轮次 | 操作 | 请求体 B | 耗时 ms | 输入 / 输出 Token | 缓存读取 | 交互、历史、配对 | 五项验收 |
| --- | --- | --- | ---: | ---: | ---: | ---: | --- | --- |
| 1 / #1 | 1 / 0 / #1 | 查询库存，模型提出调用 | 1,000 | 2,441 | 4,302 / 14 | 0 | 1/2、0/15、0/1 | 2/5 未达标 |
| 2 / #3 | 1 / 0 / #1 | 回传工具结果 → 437 | 1,346 | 2,475 | 4,332 / 5 | 4,299 | 1/2、1/15、1/1 | 3/5 未达标 |
| 3 / #5 | 1 / 0 / #5 | 扣除 39 → 398 | 1,728 | 3,225 | 4,364 / 24 | 4,329 | 2/2、2/2、1/1 | 5/5 低阈值达标 |
| 4 / #8 | 2 / 1 / #8 | 换代后再预留 17 → 381 | 1,670 | 3,630 | 4,439 / 26 | 0 | 1/2、0/2、0/1 | 2/5 未达标 |

- **回传与耗时**：首轮 2 次发送共 2,346 B、4,916 ms。`get_stock` 实际执行一次，结果 13 B，耗时记录为 0 ms（毫秒精度）。#3 的调用与回传匹配，是工具续请求，不是重发；#5 输入仍含这组配对，没有再次执行。4 次发送耗时之和为 11,771 ms。
- **用量与缓存**：4 次用量来源均为 `provider_reported`，缓存上报覆盖 4/4，#1 和 #8 为明确零。第 1 代共 4,074 B、输入/输出 12,998/43，加权缓存读取 8,628/12,998（66.38%）；第 2 代仅 #8。跨代合计输入/输出 17,437/69，缓存读取 8,628/17,437（49.48%），不重复加到输入。#8 比 #5 少 58 B，但输入多 75 Token、耗时多 405 ms；单次前后对照不能证明缓存或延迟变化由换代引起。
- **[归档对账](../../backend/internal/llm/session_budget_monitor_live_test.go)**：临时分析库排空写入后只读重开。最终修订 9，按代每页 1 条，分别读 3 页和 1 页。窗口汇总、请求明细、验收快照、近期轮次与归档一致，无发送或回执缺口。#1 和 #3 所在两页均汇总该轮 2 次发送，只有 #3 页含工具回执。分析库 4 个串行步骤的输入、输出和缓存读取与账本一致。

**本地模拟与存储测试**：

| 场景 | 本地观察 | 证据与限制 |
| --- | --- | --- |
| 5 次并行执行，合并回传 | WS 2 帧、助手 2 轮、续请求 1 次。增量帧只含 5 个结果，SQLite 快照记录 5 次执行、5 组成功配对、1 条有效助手历史。 | [TestSessionBudgetToolBatches](../../backend/internal/chat/session_budget_tools_test.go) 使用 ReAct 循环和测试工具，所有调用启动后才放行完成。 |
| 5 次执行分两批，第二次续请求遇到 HTTP 429 | 2 + 3 次执行，4 次发送、3 轮助手、2 次续请求、1 次重发、2 条有效助手历史；无输出的发送不占助手轮，重发不重复执行或配对。 | 同一测试的 `split_http_retry`。普通工具结果和审批恢复共用执行回执处理。 |
| 软阈值和 `new_session` | 预置 15 次无输出结算，再发 75 个 WS 业务帧，达到 75/90。模拟 SQLite 更新失败仍保留旧线程且禁止补发；成功后只换一次，保留两个原因。第 76 帧切换 Session-Id、不带旧响应 ID，待发输入只出现一次；新代 1 次，本地累计 91 次。 | [TestSessionBudgetActorRotation](../../backend/internal/chat/session_budget_checkpoint_test.go)，不是向上游实发 91 次。 |
| 零预留和硬上限 | 直连和模拟网关分别核对 WS 80 轮、HTTP 95 次（后者关闭助手限制）；即使仅 1 次交互、尚未达标，下一次也不出网。另以 3 次上限、预留 1 验证业务重试止于 2，压缩最多再发 1 次。 | [TestSessionBudgetWireLimits、TestSessionBudgetRetryStopsAtReserve](../../backend/internal/llm/session_budget_test.go) |
| WS 回退和整轮重试 | 426 握手拒绝不扣发送；发帧后收到 1009 再回退，计 WS + HTTP 共 2 次。CLI 空回复后重试共 2 帧、1 次交互；手动再发相同文本计新交互，旧轮次重试被拒。 | [TestSessionBudgetWebSocketFallback](../../backend/internal/llm/session_budget_test.go)、[TestSendMessageSessionBudgetTurnRetry](../../backend/cmd/aicli/commands/chat_session_budget_retry_test.go) |
| 并发和恢复 | 8 个发送争最后 1 份额度，仅 1 个获准；重复结算不重复记账。同线程换窗口保留用量，旧窗口和未提交的新线程不能发送。文件和 SQLite 重开后未结算预占仍阻止越界。 | [并发准入](../../backend/internal/historyguard/session_budget_test.go)、[检查点](../../backend/internal/chat/session_budget_checkpoint_test.go)、[存储重开](../../backend/internal/chat/session_budget_test.go) |
| 请求已送达，进程在结算前退出 | 子进程内的回环 HTTP 服务读完 POST 请求体后立即 `os.Exit(23)`，未回包、未正常关闭存储。父进程重开文件和 SQLite，均仅见 1 条 `pending`，助手和发送各占 1、成功 0；两项上限均为 1 时，拦截再次发送。 | [TestSessionBudgetSurvivesProcessExit](../../backend/internal/chat/session_budget_test.go) 验证进程异常退出，不覆盖断电或持久化写入中断。 |
| 主子共用策略，主会话交接 | 两个 Actor 使用同一模型，发送上限 2、预留 1。主子各发 1 次，主会话再提交时换线程。共 3 帧；新帧含主任务、不含子任务，无旧 `previous_response_id`，待发输入仅出现 1 次。 | [TestSessionBudgetParentChildHandoff](../../backend/cmd/aicli/commands/chat_session_budget_lineage_test.go) 使用模拟 WS 和临时 SQLite。独立验收、根成本和归档故障见第 12 节。 |
| 自定义交接写入被拒 | 写入回调返回只读错误时，交接失败，不生成替换结果，原历史不变。 | [TestCustomHandoffFailurePreservesSource](../../backend/internal/compactruntime/handoff_test.go) 的 `denied` 分支；另测缺少写入回调、内容无效和替换空间不足。 |
| 两端编辑、刷新、继承与旧配置 | 校验有效组合，区分继承、清除和显式 `0`/`false`，保留旧 `turn`/`request` 语义。默认卡 `*` 和支持规则不作为模型 ID 探测。 | [YAML](../../backend/internal/agentconfig/session_policy_test.go)、[探测](../../backend/internal/providerops/concrete_models_test.go)、[React](../../frontend/src/components/workspace/settings/runtime-provider-domain-editor/session-policy.test.tsx)、[Micro Web](../../backend/scripts/verify-micro-web-model-editor.mjs) |

**浏览器交叉保存（临时处理器）：通过。** Tabbit 两个标签页通过实际配置处理器读写同一份隔离的 `config.yaml`，只配置 `budget_lab`，未改现场配置。

1. React 在 `test-main` 将 `auto_compact_call_reserve` 和 `require_system_instruction` 设为 `0`、`false`。保存后显示已同步、8 项热应用；Micro Web 刷新后读到这两项覆盖。
2. Micro Web 清空两项并保存（POST 200，提示已保存）。React 刷新后显示继承 `5`、系统指令「必须有」，交接线恢复为助手 75 轮或发送 90 次。
3. 初始及两次保存后，配置中的覆盖值依次为 `null/null → 0/false → null/null`，CLI 与 runtime 注册表的有效策略均与配置一致。`test-main` 的 `request:31`、`test-small` 的 `turn:37` 及后者的工具声明要求 `false`、最低配对数 `0` 均保留。

回读时临时 `/lab` 接口主动调用 `PollOnce()` 和 CLI 空闲刷新。未验证定时轮询或完整聊天服务；临时服务未挂载的无关接口有 404。

**完整进程交叉保存（2027-01-01）：通过。** [浏览器脚本](../../frontend/e2e/session-policy-smoke.mjs)启动 `runtime-server serve` 和 `aicli chat --headless`（本地兼容模式），确认两端指向同一份临时配置。使用 React 生产构建和 CLI 内嵌的 Micro Web，不调用 `/lab`。重新构建后复跑通过，回环 Provider 收到 **0 次请求**。

1. Micro Web 新会话的「分析」页显示无快照提示和配置路径；切至全局后隐藏单会话预算。
2. React 在 `budget_lab/test-main` 写入 `0`、`false`（PUT 200，界面提示写回临时文件）。Micro Web 刷新后读到两项覆盖，两端均显示助手 75 轮或调用 95 次交接。
3. Micro Web 清空两项并保存（POST 200，界面提示已保存）。React 重开后，两项均继承 `*` 的 `5`、系统指令「必须有」，交接线恢复为 75 轮或 90 次。
4. 初始及两次保存后分别回读 Runtime 配置文档。`test-main` 两项依次为未设置 → `0/false` → 未设置；`*` 的五项最低要求、两张旧卡的 `request:31`、`turn:37` 和 `test-small` 的工具要求 `false/0` 保持不变。

这里验证的是保存、页面刷新和配置回读，未测定时热更新、下一次真实发送或现场部署。

**三端监控与跨页轮次：隔离联调通过。** [Go 测试](../../backend/cmd/aicli/commands/session_monitor_browser_test.go)复用 [CLI 断言](../../backend/cmd/aicli/commands/session_monitor_test.go)，在临时 SQLite 中模拟发送和结算。[浏览器脚本](../../frontend/scripts/verify-session-monitor.mjs)通过回环 HTTP 访问实际的 Micro Web 状态、Runtime 用量和归档处理器。会话切换、无快照响应、模型编辑器数据及无关聚合接口使用模拟数据；不启动完整应用，不调用上游。

| 验证范围 | 观察结果 |
| --- | --- |
| 同一快照 | 修订 6，调用 3/95。轮次 `#1`：`#1` 成功 → `#3` HTTP 429 无输出 → `#5` 重发自 `#3` 并完成。最近成功输入 `#5` 正文 22 B；按正文字节降序，Top 5 的输入位置依次为 `#3、#5、#1、#2、#4`，对应 `6、6、4、3、2 B`。位置不是发送编号。 |
| 展示和交互 | CLI 以 52、74 列内容宽度换行后保留全部监控行；内嵌 Web 展开内容与状态接口一致。React 与内嵌 Web 的 `session_metrics` 相同。React 中文亮色 375px、英文暗色 320px 及横屏 812×375 下检查展开、折叠和横向溢出，支持用 Enter 展开 Top 5。 |
| 另一会话的 11 次发送 | 近期和归档均按 10 + 1 分页。两页都显示该轮 11 次发送、无输出 1、重发完成 1/1、最近异常 `#1` HTTP 429；明细只显示本页记录。第一页可见 `#3` 重发自 `#1`，第二页才显示 `#1` 原记录。 |
| 两个会话的监控请求 | 侧栏测试前，状态 1 次、详情 3 次、归档 3 次。近期翻页不发请求；归档首屏、下一页、上一页的 `before` 依次为未传、`3`、未传。侧栏另请求详情 1 次，完整用量链接指向对应会话。此计数不含静态资源及桩请求。 |
| 切换至无快照会话 | 模拟 Micro Web 会话切换事件和无快照响应，React 侧栏切换会话 ID。两端均不再显示旧值 `3/95`，改为无快照提示和模型配置指引。 |

## 9. 验证基线与发布

**改造前回归基线**：Go 定向测试覆盖窗口、工具续请求、存储恢复、模型卡、HTTP/WS 重试回退及交接；frontend 模型编辑相关 3 个文件、43 项通过，Micro Web 脚本返回 `ALL PASS`。这些结果不作为新增功能的验收依据。

**改造后本地复跑（2027-01-01）**：

- **Go**：增加跨页汇总前、后分别运行下列 13 个包，均通过（退出码 0）。原有 6 组定向测试各跑 3 次通过，覆盖五项验收、工具批次与审批、WS 回退、硬限制、交接失败、图片计量与展示、主子交接和归档故障、存储恢复及 TurnGate。早期 `session_strategy_test.go` 有并行修改，另以 `go test ./internal/compactruntime -count=1` 复跑通过。
- **归档补测**：跨页汇总后 `usageanalytics` 的 8 个 `TestMonitor*` 通过。再增加近期截断与未结算用例后，9 个用例各跑 3 次通过，另复跑该包全部测试通过。此项不计入原有 6 组。
- **TurnGate 历史失败**：临时审查用例 `TestReviewJobBudget`、`TestReviewActorUnreadJob` 曾失败，本轮不包含已移除的临时文件。正式用例 [TestMailboxJobRecoveryBoundaries](../../backend/internal/agent/mailbox_job_gate_test.go) 的 `preflight_before_reminder`、`page_over_budget` 也曾失败。其间存在并行修改，首次失败原因未确认。本轮该测试和 [TestMailboxAcknowledgedJobWithoutOutputDoesNotFinalize](../../backend/internal/chat/actor_mailbox_test.go) 均连续 3 次通过；不能归因于图片改动，也不等于原临时用例已复验。
- **跨页汇总前**：Micro Web 编辑器脚本返回 `ALL PASS`。早期 [ImageSummary](../../frontend/src/components/workspace/session-usage-panel-monitor.tsx) 两处 TS2322 修复后，类型检查和 272 项测试通过。加入三端监控断言后，Vitest 33 个文件、276 项通过，国际化和行数检查通过，但 `monitor.turnPage` 插值触发 TS2345，构建退出码 2，未进入 Vite。
- **跨页汇总后**：区分近期、归档和本页计数，更新双语词条并以字符串插值。Vitest 33 个文件、279 项通过（监控 11 项、归档 4 项），国际化 0 违规、行数 0 超限，`tsc -b` 和 Vite 生产构建均通过。仍有 `lsp-observability-panel.test.tsx` 的 React `act(...)` 环境警告、词典动态导入未拆包及部分压缩后分块超过 500 kB 的警告。
- **隔离浏览器**：改动前已验证近期和归档翻页。改动后加强了两页摘要、明细可见性和请求路径断言，`TestSessionMonitorBrowser` 再次通过，结果见第 8 节。两次均未使用真实网关额度。

**真实模型验证记录（2027-01-01 UTC）**：各次运行使用独立临时库，不合并计数，以下用量不是供应商账单。

- **首次授权**：首次加载实际配置时，测试只识别顶层工具，转发前拒绝了 Lite 请求。临时账本已有 1 次尝试，但 `wire=[]`、`http=[]`，没有向网关发送。按相同模型 ID 离线复现并修复后，使用新库完成 4 次发送，`TestSessionBudgetLive` 通过（11.78 秒）。输入 17,437、输出 62、缓存读取 8,628 Token。
- **第二次实测前的离线预演**：发现模拟响应缺少 `usage` 时，分析步骤可标为 `local_estimate`，账本仍有输入估算值。改用步骤的 `usage_source` 区分来源，不从 `UsageReported` 推断上游是否上报。普通和 Lite 场景、第五次转发拦截测试各连续通过 3 次；两种场景缓存读取依次为未上报、明确 0、1、未上报，覆盖 2/4，命中率 1/4。
- **第二次授权实测**：[传输包装器](../../backend/internal/llm/session_budget_transport_live_test.go)读取预占编号，关联 HTTP 结果和 SQLite 记录。只运行一次 `TestSessionBudgetLive`，`--- PASS`（12.13 秒，退出码 0），无跳过，4 条 `wire`、4 次 HTTP 200。输入 17,437、输出 69、缓存读取 8,628 Token。逐次耗时、两代验收与跨页核对见第 8 节。

从仓库根目录使用 Bash 复跑自动化检查（不含真实模型及浏览器演练）。`TestSessionBudgetOffline` 使用回环模拟服务，不读取现场配置：

```bash
(
  set -e
  cd backend
  go test ./internal/historyguard ./internal/agentconfig ./internal/modelcard ./internal/providerops \
    ./internal/modelrouting ./internal/usageanalytics ./internal/chatcore ./internal/agent ./internal/chat \
    ./internal/compactruntime ./internal/llm ./internal/api/runtimeapi ./cmd/aicli/commands -count=1 -timeout=16m
  # 原有 6 组定向测试
  go test ./internal/historyguard ./internal/chat ./internal/llm ./internal/compactruntime \
    -run '^Test(SessionBudget(FiveChecks|WireEvidence|ToolBatches|ApprovalRecovery|WebSocketFallback|WireLimits)|CustomHandoffFailurePreservesSource)$' -count=3
  go test -count=3 ./internal/historyguard -run '^TestSessionBudget(AttachmentBytes|WireEvidence|LiteDeclarations)$'
  go test -tags=live_budget ./internal/llm -run '^TestSessionBudgetOffline$' -count=3
  go test -count=3 ./cmd/aicli/commands -run '^Test(SessionMonitor(CLIAndWeb|Attachments)|SessionBudgetParentChildHandoff)$'
  go test -count=3 ./internal/chat -run '^TestSessionBudgetSurvives(ProcessExit|Reopen)$'
  go test -count=3 ./internal/agent ./internal/chat -run '^TestMailbox(JobRecoveryBoundaries|AcknowledgedJobWithoutOutputDoesNotFinalize)$'
  # 跨页汇总及归档补测
  go test ./internal/usageanalytics -run '^TestMonitor' -count=3 -v
  node scripts/verify-micro-web-model-editor.mjs
  cd ../frontend
  node node_modules/vitest/vitest.mjs run session-usage runtime-model provider-ops \
    runtime-provider-domain-editor usage-analytics src/api/runtime/analytics.test.ts
  npm run lint:i18n
  npm run verify:lines
  npm run build -- --logLevel warn
)
```

隔离浏览器联调另跑（需要前端依赖及 Playwright Chromium 或本机 Chrome）。Windows 下 Node 继承测试覆盖 `HOME` 和 `USERPROFILE` 之前的环境，浏览器使用一次性数据目录，数据库仍在临时目录：

```bash
(cd backend && go test -tags=monitor_browser ./cmd/aicli/commands -run '^TestSessionMonitorBrowser$' -count=1 -v)
```

完整进程交叉保存也可离线复跑。从仓库根目录用 Bash 执行，`TMP` 和 `TEMP` 指向本次构建目录，避免 Windows 下临时用户目录不可写。脚本等待两个进程退出再删除测试配置，退出时只移除本次新建的目录：

```bash
(
  set -e
  mkdir -p .tmp
  d=$(mktemp -d "$PWD/.tmp/budget-cross-XXXXXX")
  trap 'rm -rf -- "$d"' EXIT
  (cd backend && go build -o "$d/" ./cmd/runtime-server ./cmd/aicli)
  (cd frontend && npm run build -- --outDir "$d/dist" --logLevel warn &&
    TMP="$d" TEMP="$d" node e2e/session-policy-smoke.mjs "$d" "$d/dist")
)
```

**真实复跑需单独授权，可能计费。** 两次授权各 4 次发送均已用完。仅在获新授权后从 `backend` 执行下列命令；测试只读用户配置，限制单进程最多转发 4 次，跨进程不共享上限。未指定环境变量的 `SKIP` 不是通过。失败时先核查 `wire`、HTTP 状态和临时账本，勿自动重跑。

```bash
AICLI_BUDGET_LIVE_PROVIDER=magpie_codex AICLI_BUDGET_LIVE_MODEL=mdkj/gpt-6.1-sol \
  go test -tags=live_budget ./internal/llm -run '^TestSessionBudgetLive$' -count=1 -v -timeout=3m
```

**发布前**：80/95 是可选模型模板，不是全局默认值；启用上游硬限制要求 Codex + `new_session`。第 8 节真实样本仅验证客户端低阈值交接，未在真实线程累计 15 条历史或触及 80/95 上限。网关内部重发、预热、部分输出、压缩和计费须另用获授权的上游回执核对，不能把客户端计数或本地达标结果当成上游保证。

先在测试模型上对比发送明细、预算快照和上游回执，再按模型启用 80/95 模板。若发生异常，暂停受影响线程的自动继续，保留原计数与回执，回退配置后不得把旧线程视为零用量。只有配额口径、存储恢复、失败降级及两端配置均通过验收后，才扩大启用范围。

## 10. 独立会话最低要求与任务分流

### 10.1 先分流，后验收

单轮问答、只查一行、不需要工具的短任务默认留在主会话，不自动创建独立会话或为此派发子代理。已有主会话可以自然完成短任务。长任务启动时无法预知最终轮数，运行中只显示实际进度；在自然完成、手动结束或交接前记录验收快照。用户主动停止和主动新建会话不受最低条件阻挡。

最低要求全部满足才达标（AND），最高限制任一命中即处理（OR）。即使助手历史只有 12 条，当累计调用达到 95 次也必须停止向旧线程发送，记录「预算耗尽，最低要求未满足」，按第 5 节安全交接或暂停。不得自动生成用户回复、拆分助手输出、空转工具、重放历史或延长任务以凑数。不把达到最低要求本身当作轮转信号。

建议将以下模板放在模型卡独立子项 `session_requirements`，与自动压缩阈值分组。未配置时只展示观测数据、不追溯判定旧会话失败。新项按第 3 节逐字段继承，显式 `false`、`0` 可覆盖继承值。保存规则版本与生效快照，后续改配置不改写历史验收结果。

```yaml
session_requirements:
  min_user_interactions: 2
  min_history_assistant_messages: 15
  require_system_instruction: true
  require_valid_tool_definition: true
  min_paired_tool_calls: 1
```

### 10.2 五项证据必须属于同一会话

默认验收单个上游线程，在一次已确认的业务请求边界冻结证据。用户交互和真实执行回执来自本线程累计记录，历史消息、指令、声明及调用与结果的可见性来自该次有效的完整请求视图。会话结束展示最后一次业务请求快照；轮转前另存旧代快照。若上游采用逐请求验收，直接查对应请求，不跨多个快照拼接各项最大值。将来如上游明确按本地完整历史验收，应另设口径并用样本验证，不悄悄替换当前定义。

| 条件 | 建议的可复核判定 | 必须排除或单列 |
| --- | --- | --- |
| 用户交互 ≥ 2 轮 | 按真实用户提交批次 ID 去重，已消费的两次独立提交才是两轮。一次提交含三条 user 消息，显示「消息 3、交互 1」。 | 注入上下文、摘要、自动继续、工具结果、重试、未发送草稿、历史导入均不增加交互；来源不明标未知。 |
| 有效历史助手消息 ≥ 15 条 | 统计该次业务输入里由模型生成、已完成、有效且按稳定消息 ID 去重的 assistant 历史。非空正文计 1；纯工具调用消息有有效调用和配对时整条计 1，多个调用不拆条。 | 当前回复在下一次作为历史实际送达前不计；排除空白、纯推理片段、失败半截、重复回放、系统生成摘要。另列纯工具消息数，便于校准。 |
| 有系统指令 | 在协议映射后的有效完整请求中确认非空、受信任的系统指令，包括协议等价的 `instructions` 或受信任的 developer 指令。 | 不以本地存在指令文件、普通用户文本或工具输出冒充指令作为证据。 |
| 有有效工具声明 | 最终随请求生效的工具至少一项；按协议校验名称或类型、参数结构、启用状态及权限。 | 不以工具注册表总数、已禁用、被裁剪或格式无效的声明代替。 |
| 有真实调用及配对结果 ≥ 1 组 | 按线程、调用 ID 和执行回执关联，核对调用时有有效声明、确实执行、结果对应唯一调用并已回传模型。 | 仅模型提出调用、审批拒绝、模拟回放、仅本地完成、孤立结果均不达标；失败但有真实回执和对应错误结果单列为失败配对，不冒充成功。 |

**边界示例**：已生成 15 轮助手回复，但最后一条尚未进入下一次请求，此时可能只有 14 条有效历史。工具执行 5 次不等于 5 次续请求，用户发了 2 条消息也不一定交互了 2 轮。三个数字均不可互相推算。

每项返回实际值、要求值、状态、缺口、证据来源和原因码。可确认缺项时为「未满足」；缺失回执、旧库无提交 ID 或无法重建 WS 完整视图时为「未知」，不按 0 处理。汇总优先报告确定未满足项，其次未知，全部通过才显示「已满足」。运行中只提示进度；主会话短任务标「不适用」，不纳入独立会话不达标率。

## 11. 会话分析与监控指标

### 11.1 复用现有能力，补齐证据

| 已有基础 | 可直接复用 | 缺口与改造 |
| --- | --- | --- |
| [SessionRollup / SessionUsageDetail](../../backend/internal/usageanalytics/contracts.go) | 请求、响应、轮次、工具、失败恢复、子代理、Token、首字延迟、采集质量 | 既有父会话汇总可包含子会话。增加「仅本会话」和「含子会话」标识；单线程验收不读取合并值。 |
| [请求与缓存查询](../../backend/internal/usageanalytics/request_query.go) | 输入输出、缓存读取和创建、上报状态分布、请求过滤 | 保留原平均命中率，另给 Token 加权命中率与上报覆盖率。现有请求记录不等于实际发送尝试。 |
| [SentWindow / CodexInput](../../backend/internal/historyguard/window.go)、[RequestPrefix](../../backend/internal/llm/request_prefix.go) | 最近一次逻辑输入角色计数、完整输入项、WS 增量字节、前缀诊断 | 无法直接反推一生累计唯一消息数。补真实来源、历史有效性、声明、配对和分层字节统计。 |
| [分析采集](../../backend/internal/usageanalytics/ingest.go)、[工具统计](../../backend/internal/usageanalytics/ingest_v2.go) | 已有事件采集、请求终态去重、工具和失败统计 | 将提交、生成、执行回执、配对结果、实际发送关联起来；不能通过工具总数减结果总数推算缺失配对。 |
| [会话分析运行手册](session-analytics-runbook.md) | `aicli stats sessions`、`stats session <id>`、`stats doctor` | 扩展现有只读查询与 JSON 输出；不让诊断命令写入生产会话或触发上游请求。 |

### 11.2 明确每个数字统计的范围

界面固定显示范围：**本地会话自身累计**（跨轮转、不含子会话）、**当前上游线程**（限制和验收）、**当前压缩窗口**（上下文）、**单次请求**（完整输入与实际发送）。另可选择含子会话的任务总成本。时间筛选只作用于分析视图，不能缩小预算计数或改变验收结果。重置窗口不得删除累计趋势。

| 指标组 | 展示值与算法 | 支持排查的问题 |
| --- | --- | --- |
| 用户与助手 | 真实用户消息、提交批次、已完成交互、注入消息、已生成助手轮、有效历史助手消息、纯工具助手消息、失败或中断轮 | 为什么消息很多却不足 2 次交互或 15 条有效历史？ |
| 工具 | 有效声明数、提出调用数、实际执行数、成功/失败/拒绝、结果已回传、有效配对、待回传、缺结果、孤立结果、重复 ID；按工具名列次数、耗时、结果字节和 Top N | 哪个工具最耗时、返回量最大？失败与未配对是否混淆？ |
| 模型与传输 | 逻辑业务请求、成功/失败、实际发送、重发、工具续请求、压缩请求、WS 回退次数、在途、首字延迟、总耗时 | 一次用户交互触发多少发送？哪一轮开始反复重试？ |
| Token 与缓存 | 输入、输出、推理、缓存读/写、未缓存输入、上报覆盖率、命中/确认未命中/明确零/未上报/异常，按模型、线程和压缩前后展示 | 缓存降低是前缀改变、切线程还是上游未上报？ |
| 消息大小 | 按角色统计唯一消息条数、UTF-8 正文字节总量/均值/最大值、工具结果原始与截断后字节、附件数量与可知大小，列出最大消息的时间和定位 ID | 哪条消息或哪个工具结果挤占了上下文？ |
| 请求大小 | 每次完整逻辑输入字节、协议序列化完整体字节、实际 HTTP 请求体或 WS 帧载荷字节、响应体字节、上下文 Token 占用及峰值 | 历史重放放大了多少请求量？WS 增量发送节省了多少载荷？ |
| 轮转与质量 | 交接次数、原因、旧代用量、压缩前后 Token、恢复结果、达标项、缺口、未知项、丢失事件、最后采集时间 | 是正常完成、被迫交接，还是采集缺口导致无法判定？ |

**聚合约束**：

- 唯一内容按消息 ID 与版本去重，修改替换按差额更新。每次发送的请求体按尝试累计，允许重复历史；两个口径不相加。字节按编码后长度计算，不套用字符数或 Token 估算。WS 增量帧与完整投影分别记账，同一请求不能加总两者。流式只累加实际片段一次，不再叠加最终拼装文本。
- 缓存加权命中率 = 有可比上报样本的缓存读取 Token 之和 / 同批样本归一化输入 Token 之和。先按供应商口径归一化，避免缓存 Token 已含在输入中又重复相加。覆盖率 = 有明确缓存上报的请求 / 可统计请求。缺失与明确 0 分开，分母为 0 显示「—」。前缀相似度不是供应商缓存命中率。
- 按线程内的 `turn_id`、逻辑请求 ID、尝试 ID、生成 ID、消息 ID、工具调用与执行 ID 关联。回执迟到允许修正，重复事件幂等；结果尚在执行或等待发送显示「待配对」，终态后才标缺失。声明与结果不能跨线程拼接。缺字段、采集关闭、截断或保留期清理应标记具体覆盖缺口。

### 11.3 数据通路与界面

1. **采集**：用户提交时保存批次来源；协议映射后、WS 增量化前冻结完整有效输入特征；在发送和响应边界记录字节与尝试状态；工具完成拿真实回执，在包含配对结果的请求送达后标记已回传。快照只保留必要计数、受控关联 ID、标志和原因，不新增原始指令、提示词、工具参数、结果正文、密钥或附件副本。
2. **存储**：上游硬限制只读写第 4 节权威预算；分析库异步接收已提交事实，不反向控制发送。按会话、线程代次、窗口、请求建立索引和增量汇总，保留检查点及验收快照。会话列表批量读摘要，不遍历转录或逐行发请求。旧库按可证实信息回填，保留 `partial_reasons`，不可补造精确配对或发送次数。
3. **接口**：在现有用量详情加可选 `session_metrics`、`requirements`、`budget`，统一返回统计范围、代次、修订号、更新时间与覆盖度。列表只返回精简摘要，按需分页查询轮次、请求及工具配对明细。继承现有租户、项目与会话可见性边界。断线后按版本补取快照，忽略迟到旧版本。
4. **frontend**：在[会话用量侧栏](../../frontend/src/components/workspace/session-usage-panel.tsx)展示上下限、用户/助手/请求/工具摘要及缺项；[会话详情](../../frontend/src/pages/usage-analytics/sessions.tsx)增加按代次和轮次展开的时间线、工具配对表、缓存和大小趋势。列表支持筛选「缺配对、接近上限、未达标、数据不完整」。
5. **Micro Web 与 CLI**：复用[分析页签](../../backend/cmd/aicli/commands/web_analysis_handlers.go)与[缓存页签](../../backend/cmd/aicli/commands/web_cache_handlers.go)，新增当前会话概览和明细跳转。`/status` 显示当前代次，`stats session <id>` 输出完整分层摘要。两个模型编辑器同步提供最低要求模板和各项说明；不新增相互冲突的第三套计算逻辑。

示例仅示意展示，不是线上会话实测。顶部的条件检查和底部消耗统计分开展示，避免把最低要求误读成剩余额度：

```text
当前上游会话 · 第 2 代 · 不含子会话                  运行中
最低要求  4/5 项已满足  ·  上次发送的有效历史助手消息还差 1 条
用户交互  2/2   历史助手  14/15   系统指令 有   有效声明 8   配对 6/1
最高限制  助手已用 15/80   累计调用 17/95   下一触发线 75 轮或 90 次
消息      用户 3 条（2 次提交） · 助手 15 条 · 工具结果 6 条
请求      逻辑 15 次 · 实际发送 17 次（含重发 2 次）
工具      执行 6 次 · 已配对 6 组 · 合并续请求 4 次 · 缺失 0
缓存      读取 12k / 已上报输入 20k = 60% · 覆盖 12/15 个可统计请求
大小      唯一正文 48 KiB · 最大工具结果 16 KiB · 累计发送载荷 310 KiB
```

## 12. 监控实施顺序与新增验收

以下只记录**本地规则判定**。通过指对应断言已验证；部分覆盖列出未验证的组合，不表示第 11 节全部指标已交付。

| 阶段 | 本地证据 | 尚未覆盖 |
| --- | --- | --- |
| P1 契约 | **通过**：[模型卡](../../backend/internal/agentconfig/session_policy_test.go)与两端编辑器验证继承、显式关闭和冲突校验；历史要求须为下一次请求留出空间。第 8 节交叉保存后，两套注册表回读一致。 | 完整聊天服务中的定时轮询和生效时机。 |
| P2 证据 | **部分覆盖**：[五项检查、请求投影和图片](../../backend/internal/historyguard/session_evidence_test.go)、[执行与回传](../../backend/internal/chat/session_budget_tools_test.go)、[审批恢复](../../backend/internal/chat/session_budget_approval_test.go)覆盖下表的正反例。 | 全量重算与增量统计的全面比对、其他协议和非图片附件。 |
| P3 汇总 | **部分覆盖**：[归档写入](../../backend/internal/usageanalytics/monitor_writer_test.go)覆盖重开、重复事件、未结算记录与清理后防回填；[查询](../../backend/internal/usageanalytics/monitor_history_test.go)覆盖跨页、跨窗口、近期截断及归档缺口。[主子交接](../../backend/cmd/aicli/commands/chat_session_budget_lineage_test.go)验证归档写失败时预算和成本仍独立生效。 | 故障只注入尝试明细表，不代表整个分析库不可用时的行为。 |
| P4 展示 | **部分覆盖**：第 8 节三端读取同一临时快照，并核对浏览器监控请求量。三端分别测试图片未采集、零张、大小全未知、部分已知和全部已知。[React 摘要](../../frontend/src/components/workspace/session-usage-panel-monitor.test.tsx)覆盖中英文及旧版响应，[归档页](../../frontend/src/components/workspace/session-usage-panel-archive.test.tsx)覆盖按窗口分页、缺口提示和忽略迟到响应。[筛选](../../backend/internal/usageanalytics/monitor_filter_test.go)先于分页，[规模测试](../../backend/internal/usageanalytics/monitor_scale_test.go)覆盖 10,001 个会话与单会话 10,000 条归档记录。 | 完整应用的现场联调、完整失败归因和保留范围以外的时间线。 |
| P5 上游核对 | **部分覆盖**：第 8 节两组真实样本均验证工具回传、低阈值交接和新旧代独立验收。第二组按发送编号核对 HTTP 与预算账本，并对比分析步骤、近期轮次和每页 1 条的两代归档。 | 未获供应商侧计数回执；15 条历史、80/95 上限、网关内部行为和计费仍待核对。 |

| 固定输入或操作 | 状态 | 观察与限制 |
| --- | --- | --- |
| 同批提交两条用户消息 | 部分覆盖 | `TestSessionBudgetFiveChecks` 得到消息 2、交互 1，未达标。未组合验证环境注入、自动继续及主会话短任务不告警。可靠的短任务分流仍待完成，不能仅凭单轮自动豁免。 |
| 第二次交互，助手历史从 14 条增至 15 条 | 通过 | 固定输入先得 14/15，加入一条有效历史后通过。检查的是输入而非生成总数，后一次发送由测试显式驱动。 |
| 五项齐全，再移除证据 | 通过 | 同一快照 5/5。空白指令不算系统指令，空白名的 `custom` 和缺参数结构的 `function` 不算有效声明。移除回传结果后，累计配对仍为 5，本次配对为 0；仅有不可重建的增量视图时为 `unknown`。 |
| 同一轮的助手历史 | 通过 | 修复前，请求视图重建助手消息丢失稳定 ID，两类工具批次都显示 0 条且状态未知。[ReAct 循环](../../backend/internal/agent/loop.go)改为克隆已授予身份的助手行后，5 次调用合并回传计 1 条，分两批并重试计 2 条。 |
| Responses Lite 工具声明 | 通过 | [TestSessionBudgetLiteDeclarations](../../backend/internal/historyguard/session_evidence_test.go) 验证首项 `developer` 的 `additional_tools` 中 `functions` 成员与顶层工具使用相同校验。忽略用户伪声明、非前缀项、其他命名空间及无效成员；声明本身不算系统指令。修复前离线复现执行 1 次却记录 0 组配对，修复后离线和真实样本均为 1 组。 |
| 并行、乱序、重复结算与审批 | 通过 | 第 8 节模拟 5 次并行执行、5 组配对、1 次续请求。另用倒序结果和重复结算验证不重计。审批拒绝不计执行，执行失败不计成功配对，成功计 1 组，中断缺回执为未知。 |
| 主子独立验收、主会话换代 | 通过 | 最低交互数为 2。主会话两代和子会话各 1 次交互、各 1 次发送，均为 `unmet`。主会话自身累计 2 次请求；根成本含子会话共 3 次请求、9 Token，当前线程预算只计 1 次。 |
| 尝试归档写失败后恢复 | 通过 | SQLite 触发器拒绝向 `usage_monitor_attempts` 插入，主子仍按预算发送，归档均标 `attempt_gap`。撤销故障后，主会话下一次事件补齐两代明细，各 1 条；没有后续发送的子会话仍有缺口。 |
| 仅 1 次交互即达硬上限 | 通过 | 第 8 节两条边界分别验证：本地快照显示 `unmet`，模拟上游未收到第 96 次调用或第 81 轮请求。 |
| 一轮跨三页、两个窗口 | 通过 | `TestMonitorTurnSummaryAcrossPages` 每页只取 1 条，三页均统计 3 次发送、无输出 1、不确定 1、工具失败 1、重发完成 1/1、传输异常 2，最近为 `#5` WS 关闭 1009。筛选窗口后仍统计 3 次；清理后只余 1 次，标记 `attempt_gap`。 |
| 近期截断与归档结算 | 通过 | `TestMonitorTurnRecentTailAndPendingArchive` 中，`#5` 未结算时近期计 3 次，归档计 2 次、预占 1 次，无缺口。模拟近期移除 `#1` 并结算 `#5` 后，近期计 2 次、无异常；归档计 3 次，保留 `#1` HTTP 429，重发只计一次。 |
| 缓存读 90/输入 100、明确 0/输入 900、未上报 | 通过 | 窗口汇总与 React 分别验证加权命中率 90/1,000 = 9%，覆盖 2/3，未上报样本不计入命中率分母。 |
| `你a` 重放 3 次与 WS 增量 | 通过 | `TestSessionBudgetWireEvidence` 中正文仍为 4 B，载荷按三次序列化长度累计。WS 单独验证只累计帧字节，不叠加完整投影。 |
| 图片快照与累计发送载荷 | 通过 | `TestSessionBudgetAttachmentBytes` 对最近成功业务输入按稳定消息 ID 取首条，重放 3 次仍为正文 4 B、图片 4 张（已知 6 B，另 2 张大小未知）。测试指定每次载荷 321 B，累计 963 B，不与正文或图片字节相加。换窗清空快照，不清本地累计。 |
| 缺数据、重开和访问隔离 | 通过 | 归档重开不重复记账，清理后标明缺口；[旧库只读与批量读取](../../backend/internal/chat/session_monitor_test.go)不补造预算记录。[Runtime API](../../backend/internal/api/runtimeapi/analytics_monitor_test.go)隔离租户、项目、工作区和用户，拒绝过期归档标识；测试快照不含样本原文。 |

**轮次汇总边界**：[近期摘要](../../backend/internal/historyguard/session_progress.go)按轮次首个观测发送编号 `turn_ref` 分组，发送与工具回执各最多保留最近 128 条。[归档查询](../../backend/internal/usageanalytics/monitor_history.go)在同一读事务内，仅对本页涉及的轮次汇总同一会话、账本、供应商和代次下仍保留的已结算发送。窗口筛选和游标限制明细，不截断轮次汇总。旧后端缺汇总时只标本页计数，无轮次关联的发送单列。重发完成不代表整轮已恢复，明细缺口也不证明工具失败。

**图片计量边界**：[计量逻辑](../../backend/internal/historyguard/session_evidence.go)只流式解码内联 Base64 以统计大小，不读取本地路径、不下载 URL、不在预算账本保存附件内容。无稳定 ID 的消息不猜测去重。失败、无输出、预热和压缩不替换最近成功业务输入的图片快照；旧账本缺少该字段表示未采集，不是零张。

**补充验证基线**：改造前已运行 `backend/internal/usageanalytics` 9 项定向测试，涵盖父子汇总、轮次推导、终态幂等、工具失败、缓存未知值和统计查询计划；frontend 的 `use-session-usage`、`session-usage-panel`、`session-usage-panel-shared` 三个测试文件共 19 项通过。这些只证明已有能力，不代表第 10–12 节功能已上线。
