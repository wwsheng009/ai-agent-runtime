# Codex Responses WebSocket 机制对齐方案

- 2026-12-28 的设计基线与验收矩阵保留原评审口径。2026-12-29 的增量回放和启动实测见 §4.3、§4.4 和 §7.1。真实上游的新版验收留待后续进行。
- 基线：本仓库 `8c4915222379` + 当前工作树（含未提交的身份、turn-state 和传输改动）；外部参考仓库 `codex` 的 `f8cc658d4616`。下文 `backend/` 相对本仓库，`codex-rs/` 相对参考仓库。
- 承接 [Codex 会话标识对齐计划](./codex-session-identity-alignment-plan-20261227.md) 的 DC-6、P2.1–P2.5 和 T16；保留已确认的 P0/P1 身份行为。本文的 M0–M5 是本次独立实施顺序。

## 1. 目标与验收口径

**同一运行时、同一线程、同一有效路由，一次握手可以服务多个工具步骤和多个 turn。** 一次响应结束只结束本次流，不主动关闭健康连接。空闲时仍能应答 Ping、感知关闭；连接失效后按需重建，不维持永久在线，不后台无限重拨。

**现状与改造顺序**：直连和 Gateway 现在按请求拨号，CLI 共享聊天另走 HTTP。先保证写入结果不明时所有入口都不会重复发送，再将连接生命周期从单次 Body 移到线程。先验证全量请求能复用连接，最后才引入增量和预热。

用一台支持连续请求的测试服务器验收。开启复用和自动续接，关闭预热；固定线程、路由、模型和工具声明，空闲时间小于回收阈值，依次发送：

| 时刻 | 线上应该看到什么 | 不能发生什么 |
|---|---|---|
| turn A 首次采样 | 1 次 Upgrade，1 条全量 `response.create`，完成为 R1，输出含工具调用 | 把 101 当作模型成功 |
| 同轮工具返回 | 原连接发送第 2 条 create；前缀成立时只带工具结果和 `previous_response_id=R1`，完成为 R2 | 重传 R1 已产生的调用，或重新握手 |
| 空闲后 turn B | 原连接第 3 条 create；符合条件可接 R2，使用 B 的 metadata，不带 A 的 turn-state | 因 turn ID 变化必然重拨，或让 A 的 token 跟随连接 |
| 服务端空闲关连接且客户端已观测到，下一次采样 | 第 2 次 Upgrade，全量 create，无自动续接 ID | 继续使用 R2 或主动循环保活重拨 |

前三步的硬指标是 **1 次握手、3 次业务 create、0 次 HTTP POST**；即使第 3 步因历史改写而必须发全量，也不应单凭差分失败重拨。连接复用、增量续接、失败后重放是三个独立决定。

范围仅为上游 `protocol: codex` 的 Responses 流式链路，包括内部以流式完成的聚合调用。普通非流式请求、`/responses/compact`、Realtime、入站 WS、非 Codex 协议不迁移；不改变历史格式、`store` 默认值、计费口径或 Agent 的模型选择规则。

## 2. 源码核查：哪些行为要对齐

### 2.1 codex-rs 的约束

| 参考行为 | 可复核位置与限定 |
|---|---|
| Provider 决定 WS 能力；当前有 fallback 则不用。内置 OpenAI 开启，不能外推到任意兼容端点 | `codex-rs/model-provider-info/src/lib.rs:619-630`、`codex-rs/core/src/client.rs:1602-1612` |
| `ModelClient` 持有会话缓存和 fallback；`new_session` 取走缓存，重建本轮路由状态；`Drop` 只归还仍有效的代次 | `codex-rs/core/src/client.rs:447-481,920-939,1927-1933`。不是按 API Key 全局共享的池 |
| `ResponsesConnectionKey` 比较 base URL、账号路由头和 auth revision；另查 `responses_headers`、runtime、适用的父路由、auth owner 和关闭状态 | `codex-rs/model-provider/src/workspace_routing.rs:87-103`、`codex-rs/core/src/client.rs:2213-2248`。`responses_headers` 是请求侧配置，不是把 101 响应头全部加入键 |
| Upgrade 使用 `OpenAI-Beta: responses_websockets=2026-02-06`，构造握手头时 `turn_state=None`；成功握手可返回本轮 token | `codex-rs/core/src/client.rs:190,1889-1917,2753-2764`、`codex-rs/codex-api/src/endpoint/responses_websocket.rs:946-975` |
| 属性等价、完整前缀成立且上一响应 ID 非空，才用增量；`OutputItemDone` 按序收集，`Completed` 发布结果 | `codex-rs/core/src/client.rs:531-624,2026-2090,2845-2855,3508-3544` |
| 426 是会话级 HTTP；可重试的常规失败走预算，要求 HTTP 或预算耗尽才尝试切换。冷却至少 5 分钟，且服从更晚的 Retry-After | `codex-rs/core/src/client.rs:195,2278-2289,3195-3209,3231-3242`、`codex-rs/core/src/responses_retry.rs:143-149,177-205`。不是每个错误都冷却 |
| 冷却到期在前台采样或前台压缩首个 attempt 检查，不在同一次重试中恢复；恢复时换代 | `codex-rs/core/src/hook_runtime/sampling.rs:67-77`、`codex-rs/core/src/client.rs:972-982` |
| 部分委托路径复制 Provider 能力约束与当前 fallback，而不是共享父连接或可变状态 | `codex-rs/core/src/client.rs:957-968`、`codex-rs/core/src/codex_delegate.rs:106-110`。本项目只在可信委托、同 Provider 实例和授权域时复制限制及原截止时间，父子后续独立恢复 |
| 同一 socket 串行使用，后台读处理 Ping/Pong；业务流等待事件有超时。默认建连 15s、流空闲 300s | `codex-rs/codex-api/src/endpoint/responses_websocket.rs:188-226,538-546,1186-1190`、`codex-rs/model-provider-info/src/lib.rs:75-80,575-586`。300s 不是两轮间的连接 TTL |
| 连接时限错误和前序响应不存在映射为可重试；“60 minutes”是服务端错误说明，不是本地定时断线策略 | `codex-rs/codex-api/src/endpoint/responses_websocket.rs:446-449,1072-1089` |
| 启动/恢复可后台预连接、预热；预热 create 用 `generate:false`，等待完成。参考实现有恢复历史分支 | `codex-rs/core/src/session/startup_prewarm.rs:270-284,462-496,525-562,579-595`、`codex-rs/core/src/client.rs:2846-2852,3062-3095` |

### 2.2 本项目的实际改造面

| 入口 | 当前行为与实施要求 |
|---|---|
| 直连 | `backend/internal/llm/provider.go:911-966,1525-1534,1606,2057-2098`：`ChatStream`、`callStreamingAggregate` 都走 `doStreamingRequest`；`Stream` 会把错误转为字符串。两条链都要交付结构化结果 |
| Gateway | `backend/internal/llm/gateway_client.go:364-389,821-865,905-907,1131-1179`、`backend/internal/llm/gateway_client.go:1280-1289,1328-1345,1443-1489`：以最终 `SelectedResource` 和 `gw_` 键为准。聚合包了 idle timeout，直接 `Stream` 未同样包装；HTTP 回退直接 `Do` |
| CLI 共享聊天 | `backend/cmd/aicli/commands/chat_provider_turn.go:30-43,114-142,238-247`、`backend/cmd/aicli/commands/chat_http.go:115-128`：冻结路由后独立 `sendHTTPRequest`，不是改 `ProviderWrapper` 就能覆盖 |
| 发送及桥接 | `backend/internal/llm/codex_websocket.go:23-63,76-158,221-305,321-333`：模型偏好选路，每次拨号；打开失败（含首写失败）都可能转 HTTP；pump 遇终态或 Close 关 socket；读错误可能仅表现为 EOF |
| 身份与粘性 | `backend/internal/llm/adapter/codex_identity.go:14-38,49-61,239-246`、`backend/internal/llm/codex_turn.go:17-50,62-80,109-156`：已有会话快照、三种身份模式、按轮捕获和过滤。沿用，不另建一套身份系统 |
| 请求与终态 | `backend/internal/llm/adapter/codex.go:150-177,1286-1320`、`backend/internal/llm/retry_policy.go:2212-2219`：全量 input，允许显式前序 ID；adapter 识别的终态多于 pump |
| 重试 | `backend/internal/llm/retry_policy.go:668-686`、`backend/internal/llm/runtime.go:836-886`、`backend/internal/llm/provider_retry.go:94-114`：当前瞬态错误可在已输出后重试；只改 WS 层仍可能重复生成 |

## 3. 设计：同一传输实现，四种生命周期

### 3.1 归属与隔离

在 `backend/internal/llm/` 内实现共享的 `CodexResponsesTransport`，由 `LLMRuntime` 或独立 CLI 宿主持有并显式注入。`ProviderWrapper`、`GatewayClient` 和 CLI 只负责提供**本次真实发送快照**及单次 HTTP 发送函数；不各写一份连接管理器，不使用进程级全局 map。

| 生命周期 | 持有内容 | 失效条件 |
|---|---|---|
| runtime / thread | 可信宿主作用域、ThreadID、线程实例代次、当前连接槽、各 `RouteIdentity` 的 fallback | 关闭线程、注销宿主、运行时退出；重开同名线程不继承旧实例 |
| Provider 路由策略 | 在线程内按 `RouteIdentity` 保存 `Enabled / Until / SessionHTTP` 及策略代次 | 临时冷却到期或该路由实例被显式替换；不会被逐轮换模型、换密钥、连接 LRU 淘汰提前解除 |
| socket | 不可变路由键、连接代次、握手能力、读写任务、上次成功的续接基线 | 重拨、路由失配、取消未排净、异常、淘汰、关闭开关、fallback |
| turn / attempt | 现有 `CodexTurnState` 按真实路由存首个有效 token；每次发送独立 full body、帧、输出收集器、重放判据 | 新 turn 重建 token 容器；attempt 结束销毁其临时数据。不得把 token 存入连接或基线 |

**连接键**在最终选路、URL、身份投影、额外头和代理合并之后冻结：宿主隔离域（含租户/工作区授权边界）+ 线程实例 + 实际 Provider/注册版本 + 协议 + 最终目标 URL（含 path 和影响路由的 query）+ 账号路由/密钥归属和修订 + 稳定请求头 + runtime/父路由亲和 + 代理、TLS、网络策略版本。模型、工具面及其他 Responses 请求属性不进入物理连接键；它们只参与 §4 的请求属性比较和增量资格判断。无可信修订号时以进程内不可逆凭证指纹比较，不记录原文或指纹。不能证明归属时禁止跨请求共享。

`RouteIdentity` 是连接、续接基线、`SessionHTTP`/`Until` 冷却、重连代次和 transport 指标的共同隔离键，至少包含：runtime/线程实例、Provider 注册代次、最终 `SelectedResource`/`KeyID`、账号路由与 auth revision、目标 URL、稳定请求头、父路由亲和、代理/TLS/网络策略版本。Gateway 不能只按 `ProviderResource` 保存状态；A 选中资源的 426 或冷却不得影响 B 选中资源。无法构造完整 `RouteIdentity` 时禁止共享、增量、预热和自动恢复。

- 身份取自 `LLMRequest.Session` / `ChatRequest.Session`，不从自由 metadata、`Session-Id`、`prompt_cache_key` 或 root 推断。`ThreadID` 区分父、子、fork；匿名调用不进共享缓存。`InternalCallContext` 保持隔离。见 `backend/internal/llm/session_context.go:24-36,104-116`。
- `Session-Id` 继续跟随最终 wire key，Gateway 先执行 `scopeGatewayPromptCacheKey`。比较实际发送的稳定头（含身份模式、窗口、会话路由头、静态扩展）；逐次 trace、turn ID、turn 元数据和 WS 随机握手字段不入键。自定义头不能证明为逐帧字段时按稳定头处理。仅支持握手逐轮更新身份的兼容端点应禁用复用。
- 一个线程实例保留**一个**可复用槽。A→B→A 改道时旧连接和基线不复活；同轮 A 的 token 仅在原路由、原授权和有效归属均匹配时可取回。auth owner 变更立即废弃旧 token，即使后来切回。Gateway 选出 B，不能把 A 的 426 或冷却传播给 B。
- 同一健康 socket 可以承载模型、工具面或其他非身份请求属性变化；变化只会使本次请求退回全量、禁止自动 `previous_response_id`，不应仅因属性变化重拨。若兼容端点明确要求按模型隔离，必须把该端点能力写入 Provider 路由配置并显式禁用复用，而不是隐式扩大连接键。
- 身份模式 `legacy / headers / full` 不因打开 WS 自动升级。新模式不在 Upgrade 请求中回传 `X-Codex-Turn-State`，保留协议 beta 头。101 响应、后续 metadata 事件、HTTP 2xx 可给**当前轮**设置 token；复用时不能重放上轮 101 的头。只在当轮 `response.create.client_metadata["x-codex-turn-state"]` 或同路由 HTTP 头注入。保留现有长度、字符、首值、重定向和诊断过滤校验。
- 现有 `codexTurnRoute.capture` 只接收 2xx；新实现应在确认 Upgrade 成功后单独调用 `captureToken`，不能直接传 101 期待生效，也不能污染留作诊断的原响应。扩展现有按轮路由键以识别账号头、授权归属和配置代次；调用方显式设置粘性头时不覆盖、不纳入共享槽。

### 3.2 借用、终态与归还

```text
最终选路 → 冻结完整请求 → 策略检查
  HTTP → 原始完整 body + 本轮路由头
  WS   → 可取消地获取线程槽 → 复查代次/策略/路由 → 命中 Idle 或新建连接
空槽 → Dialing → Idle → InFlight
  正常完成 → 终态 + adapter 校验通过 → Idle
  取消     → Draining → 确认排净后 Idle，否则 Retired
任一状态 → Retired：不再借出；废弃基线，停止读写，释放物理连接和计数
```

1. 全局锁只管理查找、容量和代次；不在锁内等待网络、回调或队列。同线程串行排队，不在一条连接上多路复用。不同线程可并行。取槽者携带线程、策略及连接代次；同一槽只有一个在途 create。
2. 每条连接只有一个常驻 reader 和一个串行化写通道。空闲也持续读，处理 Ping、Close、读失败。发出 create 前注册当前接收者；无归属的迟到数据、响应 ID 冲突、协议错序都使连接退役，不能转给下一请求。读已关闭时在写前重建；写后断开按 §5 判定。
3. 保留 WS → SSE → `CodexAdapter`，但分离 **连接、单次 Body、最终确认**。建议接口 `Open(attempt) → {Response, Finish(result)}`。终态写入后只结束本次 Pipe；读失败以 `CloseWithError` 和结构化原因交付。`Body.Close()` 可重复，不再固定关闭 socket，也不代表 adapter 成功。
4. 每个调用方在获取结果时立即注册兜底 abort，在 `HandleResponse`、工具/聚合校验后显式 `Finish`。只有终态完整、未取消、代次仍匹配且校验成功才提交基线并释放槽。先关 Body 再校验的现有路径也须支持；提前放弃关闭 Pipe 两端、解除阻塞、限时清理。终态、Close、ctx 取消、宿主关闭并发时只结算/释放一次。**不能等待服务端断线才结束本次流。**
5. 线程关闭时先禁止新借用、取消排队和预热，再限时清退；普通配置替换允许在途请求按原快照完成但禁止旧代归还，凭证撤销或宿主强制退出直接中止。关闭钩子接入 `backend/internal/api/runtimeapi/handler.go:950-967`、`backend/internal/chat/actor.go:542-576`、`backend/cmd/aicli/commands/chat_actor_host.go:342-361`、`backend/internal/bootstrap/manager.go:688-705`。区分 actor 暂停与真正销毁；同线程新实例不接受旧实例的回调。

### 3.3 资源预算（本项目建议值，非 Codex 默认）

| 项目 | 初始值与超限行为 |
|---|---|
| 每 runtime 物理连接 | 32 条，含正在建连、在途、空闲、排净中；满额先淘汰最久未用的空闲连接。无空闲则等待，禁止挤掉在途或绕过上限另拨 |
| 排队 | 每线程最多 8 个等待者，最多 15s，服从更早的 ctx 截止时间；满额/超时返回本地繁忙，不转 HTTP 并发撞同轮，不计上游失败 |
| 空闲回收 | 15min 无业务使用才回收，仅对 Idle 生效；Ping/Pong 不续租。与 300s 响应空闲、服务端连接上限、5min 冷却均无关 |
| 续接快照 | 每条最多 8MiB，每 runtime 合计 64MiB，按实际保留字节计，超出即放弃增量而非截断历史。线程策略随宿主线程销毁，空闲回收不能清掉 `SessionHTTP` |
| 关闭 | 单次取消 drain 建议 1s；宿主退出最多等 5s 后强制关闭。定时器统一可注入时钟，退出后无残留读写协程 |

## 4. 请求构造和增量续接

### 4.1 保留完整请求，按需生成 WS 副本

以 adapter 完成兼容处理、工具历史校验、Gateway 作用域及身份投影后的完整请求为唯一输入。不可变 `fullBody` 可重建本次 HTTP 请求；WS 只在副本设置 `type=response.create`、当次 metadata、自动续接及预热字段。沿用 `marshalProtocolRequestBody` 的数字精度和序列化约定。不能把增量、`generate:false`、beta 头或自动前序 ID 写回 HTTP 模板、历史或诊断请求体。

实施时必须定义唯一的 `CodexContinuationSnapshot`，不能让连接管理器从展示层 `types.Message` 或日志内容重新推断历史。快照至少保存不可变的 `fullInput`、`serverOutputItems`、请求属性快照、`responseID`、路由身份、epoch/generation 和实际保留字节数；其中 `serverOutputItems` 必须来自 adapter 的原始 Responses item（包括 item 类型、ID、`call_id`、参数、工具结果和加密 reasoning），不能只保存渲染后的文本、`ToolCall` 或 reasoning 摘要。当前 adapter 已将原始 item 保存在 `response_output_items`/`ReasoningBlock` 元数据中（`backend/internal/llm/adapter/codex.go:22`、`backend/internal/llm/adapter/codex.go:4226`、`backend/internal/llm/adapter/common.go:197`），M3 应把这一来源提升为明确的内部类型，并在快照提交时深拷贝、限额和清理敏感字段。

```text
base = 同线程、同连接代次、同窗口的上一次成功快照
prefix = base.fullInput ++ base.serverOutputItems
eligible = 自动续接已开启 && base 完整 && base.responseID 非空
           && 请求属性等价 && 当前完整 input 以 prefix 逐项开头
if eligible:
    ws.previous_response_id = base.responseID
    ws.input = current.fullInput[len(prefix):]   # 允许空数组，不发 null
else:
    ws.input = current.fullInput                 # 不自动附加前序 ID
```

- 对比 `model`、`instructions`、`tools`、`tool_choice`、`parallel_tool_calls`、`reasoning`、`store`、`stream`、`include`、`service_tier`、`prompt_cache_key`、缓存选项、`text` 及本项目扩展如 `max_output_tokens`。按结构而非 JSON 字节顺序比较，保持数组顺序、精确数值、缺失与空值语义。未知语义字段默认禁止增量。逐请求生成的 `client_metadata`、trace、turn-state、已知仅影响事件交付的 `stream_options` 不比较；自定义扩展不能借此绕过比较。
- 输入按 adapter 的真实重放表示对齐（`backend/internal/llm/adapter/codex.go:657-680,798-817`）。保留 item 类型、ID、内容、`call_id`、参数、工具结果及加密 reasoning；只忽略已证明不参与线上语义的内部字段。历史缩短、顺序变化、迟到结果改写已发项、无法确认输出对应、切换窗口或去掉 reasoning 时均发全量。非法工具轨迹继续本地拒绝，不把“全量”当成修复手段。
- `previous_response_id` 已由调用方显式提供时保留现有透传契约，隔离为单次调用，不读取或更新自动基线；不静默删 ID、拼接历史或改写 `store`。不能证明原始请求能独立重建时，拒绝自动换连接重放。

### 4.2 成功才提交

按原始 `response.output_item.done` 顺序收集服务端新增项，结合 `output_index`、item ID 和完成快照识别重复、缺口或冲突；不能把文本 delta 拼成伪输出。仅 `response.completed` 成功、响应 ID 非空、输出集合可证明完整且 §3.2 最终确认通过时，原子替换 `{properties, fullInput, serverOutputItems, responseID, epoch, generation}`。空输出需有完整性依据；缺 ID、兼容终态不充分、收集超预算时仍可交付成功，但清空基线。

**例**：第一步输入 `[U]`，R1 产生 `[call(c)]`；第二步完整输入 `[U, call(c), result(c)]`，只上传 `[result(c)]`。若 R2 输出 `[A]`，第三步比较的前缀是 `[U, call(c), result(c), A]`，不是 `[result(c), A]`。把 `result(c)` 改写后必须全量。压缩仅在 `ApplyCompactHistory` 的窗口提交成功后生效，不能因模型改道自行推进 epoch；失败回滚遵循现有历史事务。

### 4.3 流式输出与历史回放的兼容性修复（2026-12-29）

实测兼容端点会在有序发送 `response.output_item.done` 后将终态 `response.output` 置为空数组。参考 `codex-rs/core/src/client.rs` 的 `OutputItemDone`、`get_incremental_items` 与 `response_items_equal_ignoring_internal_metadata`，客户端现在保留已完成的输出项。终态省略 output 或返回空数组时，可使用连续、有序且与 added 和 delta 引用一致的 done 序列。非空终态快照与 done 冲突、显式 null、缺项、错序或响应失败均不建立基线。没有 done 时，仍要求终态给出可验证的快照。

比较时只消除已知的内部归属与空遥测字段差异，保留工具结果、调用参数、加密推理、正文、注释及未知扩展。比较副本不改变实际上传的后缀。测试见 [输出证据](../../backend/internal/llm/adapter/codex_output_evidence_test.go) 及 [续接与重拨](../../backend/internal/llm/codex_streamed_continuation_test.go)。

诊断沿用现有 transport 事件。查看 `attempt.transport_reason` 可区分路由变化、对端关闭、异常 EOF、空闲超时与容量回收。查看 `write_succeeded` 的 `has_previous_id` 和 `transport_reason` 可区分自动续接、显式前序 ID、无基线、属性改变和历史不匹配。终态输出校验未通过时，`completed.transport_reason` 标明原因。只记录本地原因码和布尔值。

### 4.4 在本机复核增量发送（2026-12-29）

在仓库根目录运行下面的 PowerShell 命令。第一行只读查询本机调试状态，第二行使用该会话的 HTTP 诊断目录。也可以直接把留存目录传给[检查脚本](../../backend/scripts/codex_ws_report.py)。脚本只读本地文件，不调用模型，不输出请求正文、端点、令牌、原始 ID 或工具参数。

```powershell
$status = Invoke-RestMethod -Uri 'http://127.0.0.1:55120/debug/chat/status' -TimeoutSec 4
python -B backend/scripts/codex_ws_report.py $status.files.http_artifact_dir
```

- `upgrades` 统计可见的成功握手。`prewarm_writes`、`compact_writes`、`thread_title_writes` 与 `business_writes` 分开计算。通过本地尝试编号关联请求和传输事件，无法关联的写入保留为 `unknown`。同一次尝试出现拒绝和恢复时，保留两次写入与各自的终态。
- 只在观察到 `incremental` 事件、`write_succeeded.transport_reason=incremental` 和 `has_previous_id=true` 三项时计入 `business_incremental_writes`。同时检查 `terminal` 判断服务端是否完成。显式前序 ID 单列为 `explicit`。新版写入明确记录 true 或 false，旧版缺字段时报告为 null。
- 对照 `epoch`、`dial`、`reason`、`template_bytes`、`frame_bytes`。工具和指令仍会随增量请求发送。上传量应以序列化后、压缩前的消息字节为准，不能据此推算 token 费用。`http_selected` 只计明确选择 HTTP 的事件。通用请求模板中的 POST 和响应包装的 200 不能证明发生了回退。
- 报告只覆盖当前留存窗口（最多 256 个文件、64 MiB）。旧版本可能没有启动握手事件。长会话重新打开时按完整数字前缀继续编号，包括超过 999 的记录。

**本地回放结果**。选取同一窗口的 9 条完整业务请求与响应（诊断序号 1430 至 1525），使用本机模拟服务逐帧返回已留存的流式事件，由实际 WebSocket 发送路径和 Codex 适配器解析并提交基线。三组均关闭预热，服务端各收到 9 条 create、0 次 POST。未向真实上游发送样本。

| 本地条件 | 握手 | 自动增量写入 | 业务消息总字节 |
|---|---:|---:|---:|
| 第 2 步前断开，禁用增量 | 2 | 0 | 1,448,017 |
| 第 2 步前断开，启用增量 | 2 | 7 | 778,527 |
| 同一连接连续发送，启用增量 | 1 | 8 | 744,684 |

相同断开条件下上传量下降 46.2%。重拨后的第 2 步全量发送 22 项，第 3 步从 24 项缩为 1 项。断开是回放时主动模拟的，旧日志无法说明真实第 2 步为何重拨。另在容量为 2、时钟读数相同的测试中复现过错误淘汰，现按归还顺序选择最久未使用的空闲连接。见[回归测试](../../backend/internal/llm/codex_lifecycle_test.go)。

## 5. 失败、回退与重放权限

### 5.1 先判断能否重发，再决定走什么协议

`tryWebSocket` 不再以 `nil` 同时表达所有错误。M1 必须输出结构化 `AttemptOutcome`：发送阶段、是否收到任意文本帧、是否已开始响应/产生业务输出、终态、受控错误码、HTTP status、close code、Retry-After 截止、连接处置、后续传输策略及 `ReplaySafety`（`Allowed`、`NotStartedOnly`、`WriteUnknown`、`BusinessOutput`、`Cancelled`、`Terminal`）。**切换后续传输不等于允许重放本次请求。** `WriteUnknown`、`BusinessOutput`、`Cancelled` 和 `Terminal` 必须以不可丢失的进程内错误类型向上传递，不能退化为字符串后再由外层猜测。

| 发送证据 | 本次是否可自动换路/重试 |
|---|---|
| 尚未尝试写业务数据，或确定没有开始发送 | 仅可恢复错误且预算允许；验证错误、取消、授权拒绝除外 |
| 已收到可归属本次、明确表示未执行的协议拒绝 | 仅允许下表列出的恢复动作；确认无已开始执行或输出的相反证据 |
| 可能已写入、写结果未知、只有 `response.created` 后断开、等待首帧超时 | 不自动重放。无可见文本不等于服务端未执行 |
| 已输出文本/推理/工具事件、已完成、用户取消 | 不自动重放、不重新执行工具；已获 usage 仅结算一次 |

### 5.2 状态转换与错误分类

| 事件 | 下一步与策略 |
|---|---|
| 同一 `RouteIdentity` 握手返回 HTTP 426 | 进入 `SessionHTTP`，清掉连接及基线；本次未发 create，直接走同路由 HTTP。该路由余下会话不再探测，不能由 5min 定时器恢复 |
| 网络建连失败、握手超时、可重试 5xx | 先用同一个业务预算按已有退避重试 WS；达到 WS 上限才进 `Until`。只在尚有安全的 HTTP 机会时改发全量 |
| 401、403、429 | 401 交已有凭证更新/重选机制，只有确实取得有效新凭证且允许重试才重拨；403/策略拒绝终止。429 按配额和限流分类，遵守服务端等待，不用换协议绕开限流 |
| `websocket_connection_limit_reached` | 旧连接退役；明确拒绝且预算允许时重拨一次，全量；仅空闲时关闭则等下次请求。不当成 426 |
| `previous_response_not_found` | 自动续接链失效，清基线并重拨；只有明确拒绝、可重建完整请求才允许一次全量恢复。禁止携带相同旧 ID 循环，显式透传不改写 |
| 发送前已超握手上限；或服务端在**任何文本帧之前**以 1009 明确拒收本条超大消息 | `WebsocketMessageTooLarge`，跳过普通 WS 重试，进入 `Until`，允许时全量 HTTP。已收到 metadata/created 等文本后再 1009、本地读上限或模糊 EOF 均不算明确拒收 |
| 首写异常、半开、中途关闭、终态前读超时 | 废弃连接和基线，按 §5.1 决定当前请求；执行状态不明则返回明确错误，不能把 EOF 包装成成功或自动 POST |
| 请求格式、历史拒绝、无效工具、内容策略、主动取消 | 终止本次，不设置能力降级，不吃重试预算循环；失败不提交基线 |

`Enabled → Until(deadline)` 时清连接和基线；`deadline=max(now+5min, Retry-After 的绝对截止)`。HTTP 可在满足 Retry-After 后恢复，即使 WS 仍处于 5min 本地冷却；Retry-After=2min 时 2min 恢复 HTTP、5min 恢复 WS，Retry-After=8min 时 8min 前两者都不恢复。若 ctx/总预算不足则停止。`Until` 期间只发 HTTP；到期后在下一逻辑采样首次 attempt 进入 `Enabled`，增加代次，首次全量重拨。旧预热/旧连接回调不能归还、重启或延长冷却；同一仍有效的 `RouteIdentity` 迟到的 426 优先于临时冷却，被替换的路由不能污染新路由。

参考分支：`codex-rs/protocol/src/error.rs:515-529,585`、`codex-rs/codex-api/src/endpoint/responses_websocket.rs:1242-1246,1388-1398`。项目有意更保守：不照搬可选无限重试或切传输后重置全部业务预算；不因任意 WS 错误自动改用 HTTP。

### 5.3 避免外层再次发送

- 每个逻辑采样只有一个重试决策者。直连 Stream 由 `openStreamWithRetry` / `forwardStreamWithRetry` 管理，直连 aggregate 由 `callStreamingAggregate` 管理，Gateway Call 由 `GatewayClient.Call` 管理；Gateway Stream 经 Runtime 时交给 Runtime，独立调用没有外层时由共享执行器驱动。CLI 复用同一判据，不能再套一层无条件的 `sendHTTPRequest` 重试。切换动作必须在向调用方发布最终错误前完成，已交付部分输出后禁止在 Body 内偷偷替换流。
- 统一传递一个请求级预算（含截止时间、已尝试数、WS 子上限、已做过的单次恢复及 HTTP 切换标志）。同一次 attempt 的 426 或发送前大小检查可直接选择 HTTP，不额外消耗一次业务发送；已上行的拒绝恢复占下一次机会。常规 WS 上限取 Codex 默认 5 次重试与现有剩余预算的较小值，允许降级时预留一次 HTTP；无重试额度不凭空增加。HTTP 失败后同一逻辑请求不再切回 WS。Gateway 重新选路仍重建目标的完整快照，不盲目复用 A 的 body。
- 保留 `error` 类型链；给 `StreamChunk` 增加仅进程内使用、禁止 JSON/YAML 序列化的 `AttemptOutcome`/`ReplaySafety` 失败信息，解决当前 `err.Error()` → `fmt.Errorf` 丢型。该标记必须贯穿 `ProviderWrapper` 的 `Call`/`Stream`/`ChatStream`、`GatewayClient` 的 Call/Stream、`LLMRuntime.openStreamWithRetry`/`forwardStreamWithRetry`、CLI 的 `sendHTTPRequest`/共享聊天以及更外层 Agent 重试；所有层在通用文本匹配、资源重选或 retry policy 前先检查不可重放标记。不要全局修改非 WS 的 partial-output 策略。W08 必须在真实入口统计最终上游 create/POST、工具执行和 usage 结算次数，不能只检查桥接层返回值。
- `LLMRuntime.Call` 自身也有 attempt 循环（`backend/internal/llm/runtime.go:623-667`）。若内层已经消费本次预算，外层只能透传结果，不能按交接、空回复、文本匹配等逻辑再开一轮。`backend/internal/llm/retry_executor.go:25-44` 的 `prepareRetry` 不是唯一出口；直接返回和流式通道都要验证。

## 6. 协议与连接健康

### 6.1 事件归属和终态

当前 `handleCodexStreamResponse` 处理一条 JSON 事件后继续扫描（`backend/internal/llm/adapter/codex.go:1165-1215`）。不能只在 adapter 加终态：如果桥接层还在读长连接，调用方仍会等不到 EOF。将终态表放在 adapter 与传输层可共用的位置，区分“停止本次读取”“业务成功”“可续接”。

| 输入 | 处理 | 连接与基线 |
|---|---|---|
| `response.created`、各类 delta、`response.output_item.done` | 绑定响应 ID、标记已执行/已输出，按序向本次 adapter 交付 | 不提前归还或提交；不要把 item ID 当作 response ID |
| `response.completed` | 先保存最终 usage，再交付终态、结束本次 Body | 正常完成按 §3.2、§4.2；中断标志不能当成功基线 |
| `done`、`response.done` | 按现有兼容终态结束，无需等服务端关连接 | 默认不建基线；无可靠响应边界时退役 |
| `response.failed`、`response.incomplete`、`response.cancelled`、`response.canceled` | 交付快照、失败/截断/取消语义与已有 usage，结束本次 Body | 不提交，首版退役；不能把不完整工具调用当可执行结果 |
| `error` | 先解析 `status`/`status_code`、`error.code`、`error.headers` 和顶层 `headers` 中的合法 Retry-After，按 §5 分类 | 常规错误立即结束并退役，不无限等待后续事件 |
| `codex.response.metadata`、`response.metadata`、`codex.rate_limits` | 先提取并清除粘性 token，再向已有模型刷新、限流、诊断路径交付允许的字段 | 非终态；不能单凭限流快照重试 |
| 二进制、非法 JSON、类型含换行、ID 冲突、终态前 EOF | 结构化协议/传输错误，关闭 Pipe 并唤醒等待者 | 退役；未知但可解析的扩展事件不冒充完成 |

每个合法 JSON 文本消息在去除敏感字段后用 `json.Compact` 等方式转换为一条合法 SSE 帧；不能把格式化 JSON 原样拼到单行 `data:`，也不能把控制帧当业务事件。WS v2 要求 JSON 事件；裸 `[DONE]` 仍只按 HTTP SSE 兼容处理。

**限定 advisory 范围**：参考端不是把所有 `error` 都延迟。仅特定带恢复上下文的策略错误有最长 3s 的有界等待，且要求匹配失败响应（`codex-rs/codex-api/src/sse/cyber_refusal.rs:25-33,108-141`、`codex-rs/codex-api/src/endpoint/responses_websocket.rs:1032-1089,1243-1265,1307-1327,1375-1398`）。本项目不引入新的策略恢复路径；未实现同等校验前按终止失败处理，不通过换协议绕过策略。

### 6.2 取消和排净

参考 `codex-rs/codex-api/src/common.rs:567-585`、`codex-rs/codex-api/src/endpoint/responses_websocket.rs:642-660,701-743,1161-1206,1274-1301,1384-1416`、`codex-rs/core/src/session/turn.rs:4242-4248`。**Drain 和 Cancel 不是同一种操作**：主动要求提前收尾且继续消费的 Drain 不要求 ack；放弃已发请求的 Cancel 才验证 ack。不是每个 ctx 取消都能成功发送中断。

1. 排队或尚未开始写入时取消：撤销等待或命令，不发 create/interrupt。写到一半、写结果不明或 deadline 到期：关闭该连接，绝不在半条消息中插入另一个数据消息。
2. create 已完整写出：由传输层接管清理，停止交付文本和工具，解除 Pipe 及回调阻塞。用独立、受宿主关闭约束的清理 deadline（Cancel 总计 1s，不续期），继续读本次 ID；没有 ID 不猜测、不使用上一响应 ID。
3. 已得到 `response.created` 的 ID 且仍在生成，串行发送一次 `{"type":"response.interrupt","response_id":"R1","mode":"discard_partial_items"}`。Cancel 发出后须收到同 ID 的 `response.interrupt.accepted` **和**对应终态事件（`response.completed`、`response.cancelled` 或 `response.canceled`；`response.failed`/`response.incomplete` 只作为失败终态，不能当作成功排净），顺序不限。仅 ack 或仅终态都不足以归还；`response.interrupt.failed`、错 ID、重复 ack、超时或消费方已使流脱离管理则退役。若完成先于发送中断，不再补发，也不等待不存在的 ack。
4. 清理任务负责回收迟到的 completion/usage，按 attempt 只结算一次。取消结果不转成功，不交付新工具、不更新增量基线。只有边界明确、清理成功且代次仍有效才可再次借用物理连接；做不到就关连接。不承诺上游一定停止计费。

### 6.3 超时、网络与大消息

- **建连**：从最终 Provider 的 HTTP 出站策略生成 WS Dialer。当前仅传 proxy 和 timeout，且无代理的分支直接返回 nil（`backend/internal/pkg/httpclient/websocket.go:32-90`、`backend/internal/pkg/httpclient/proxy.go:19-70`、`backend/internal/pkg/httpclient/provider.go:30-55`）。统一显式代理、环境代理、NO_PROXY、SOCKS5、DNS/双栈回落、TCP keepalive、TLS 校验与网络约束；WS/WSS 代理匹配按 HTTP/HTTPS 等价 URL 测试。无法保持相同出站约束时不尝试直连。建连总限默认 15s，受更早的 ctx 截止；建连 ctx 不作为缓存连接的生命周期。
- **写与读**：首写前就注册取消，写者设置有界 deadline，覆盖排队、全部分片及最终 flush。参考端写入使用流空闲预算（`codex-rs/codex-api/src/endpoint/responses_websocket.rs:372-390`）。业务流在等待下一事件时默认 300s，优先使用有效的正值覆盖；Ping/Pong 不续期，成功归还后取消本次 watchdog。常驻 reader 自己管理读截止或由单独 watchdog 退役连接，不能跨协程并发操作 Gorilla 的读方法，不能在读写超时后继续复用。每次超时回调校验 attempt 与连接代次。
- **反压**：reader 与 SSE Pipe 之间用有界队列（按事件数和字节双限），慢消费者不能无限占用内存或卡死控制帧。满队列限时退出并返回不可重放错误，不丢帧后假装成功。持续读取以便应答 Ping，控制写有截止；不要求周期性主动 Ping。HTTP 回退补齐响应头超时和 `GatewayClient.Stream` 的 `wrapStreamIdleTimeout`，WS 只保留一个业务空闲计时器，避免 HTTP 包装器误杀已归还连接。非 WS 原有 `<=0` 语义不变。
- **消息上限**：101 中解析 `x-codex-websocket-max-message-bytes` 为该连接的可选非负整数；缺失/非法按未知处理。对最终序列化、压缩前的 UTF-8 字节数做 `>` 检查，等于上限可发，超限执行 §5.2。入站另设硬限（建议单消息 32MiB，含解压后；按实际图像/工具事件压测校准），不能把服务端的上传限制当作下载限制。
- **分片与压缩**：参考端按 1MiB 分片、协商 permessage-deflate（`codex-rs/codex-api/src/endpoint/responses_websocket.rs:128-150,946-983`）。本项目使用 Gorilla v1.5.3（`backend/go.mod:13`），建议单个 `NextWriter(TextMessage)` 分块写、检查 `Close` 错误；目标是**一条逻辑消息**，不是多次 `WriteMessage`。写入块大小不等于实际帧大小，必须用帧级测试验证 continuation、FIN、压缩前后重组及控制帧穿插；不声称现有 `WriteMessage` 必然只发一个帧。若库不能满足目标，记录偏差后再评估替换。压缩仅在双方协商成功时使用，不支持时按原文传输。
- **握手提示**：解析 `openai-model`、`x-models-etag`、`x-reasoning-included`，仅作模型/目录/推理能力提示，不覆盖已选路由；不将整份 101 伪装为每个请求的 HTTP 响应。`x-codex-exclude`、`x-codex-exclude-stream-fields` 属于可选减量优化（`codex-rs/core/src/client.rs:3317-3351`），先验证服务端兼容性及 usage、reasoning、工具轨迹完整性，不在首版强制启用。

## 7. 预连接、预热与首个 turn

| 模式 | 线上行为 | 首个业务请求 |
|---|---|---|
| `off` | 启动时不访问上游 | 首次按需拨号，全量 |
| `connect` | 只做 Upgrade，不发 create | 复用健康连接，全量 |
| `prewarm` | Upgrade 后最多一条 `generate:false` 的 `response.create`，读到 `response.completed` | 只有满足 §4 全部条件才引用预热 ID，否则同连接全量 |

1. 候选入口为 `backend/internal/chat/actor.go:529-541,5122-5158`、`backend/cmd/aicli/commands/chat_actor_host.go:1393-1408`：线程启动/恢复且真实授权、路由和身份已确定后异步调度。不能为预热擅自创建业务 turn、触发工具执行、穿透授权或为 Gateway 预选/轮询多份资源。路由未定、无可信宿主、内部旁路、冷却中或容量不足就跳过。预热不能主动结束冷却。
2. 参考端恢复场景可能上传历史；**本项目首版不做历史预上传**，遵守 P2.2。预热只能用空 `input`、已允许的静态属性；不得发送用户消息、历史、附件、动态工作区内容、工具结果或凭证模板值作为 prompt。不具备安全且可复用的静态请求时仅 `connect`。预热独立标记 `request_kind=prewarm`，不伪造业务 turn ID，不改变 `legacy/headers` 的身份投影；无法按契约标记时仅预连接。
3. 同线程同路由最多一个后台任务，服从 §3 的容量与代次。前台先到且未发预热帧则接管连接、跳过预热；已发则等待完成，等待不超过剩余排队预算，超时取消预热并退役，不能在旧 socket 上并发发业务帧。归还前清掉预热专用 token；预热不产生本项目的业务消息、工具、计费记录或成功采样计数，单独记录耗时和结果。**不把“本地不记账”解释为上游不计费**；是否产生上游费用必须以兼容端点契约和实测 usage 为准。
4. 启动预热只做一次，不走 HTTP 模拟预热。426、明确超限分别进入 §5 的会话回退、临时冷却；其他失败丢弃不可信连接，首个业务请求仍可走正常决策。旧任务在租用、握手后、发帧前、提交时均核对代次；配置替换、退出或并发降级后不得重新填槽。参考回归：`codex-rs/core/src/client_tests.rs:1836-2065`。

### 7.1 交互式 CLI 启动验收（2026-12-29）

实际入口为 `chat_setup.go` 的 `prepareChatCapabilitiesAsync`。启动时用 `sharedRequestSession` 获取线程及历史改写代次；首屏后本地运行时发现完成，调用 `LLMRuntime.StartCodexPrewarm`。只对已确定的直连根线程尝试，沿用业务请求的 `prompt_cache_key` 和适配器生成的 `Session-Id`，不创建 turn。修复前预热漏传缓存键，首轮会再次握手，426 回退也无法命中。

前台排队时，若后台还未写入预热帧，就交还已升级的连接；握手或预热迟迟不完成时，宽限期取 100 ms 与剩余排队预算的 1/4 中较小者。取消会中断正在等 Upgrade 响应的网络读取，不向未排净的连接写业务帧。

后台预热使用独立的本地尝试编号，记录带 `transport_prewarm=true` 的握手和写入事件，不创建业务请求或 turn。启动时固定原会话的日志路径，切换会话后丢弃迟到的预热事件。隔离 CLI 实测中，§4.4 脚本与模拟服务端均记录到 1 次握手、1 条预热、3 条业务写入、2 条自动增量。首条业务写入因预热未携带工具和指令而显示 `properties_changed`，仍复用原连接。

Windows 隔离目录，真实 `aicli chat --stream` 进程，回环模拟服务，先观察握手和空帧再写 stdin。每组 3 条业务消息：

| 场景 | Upgrade 总数 | 预热帧 | 业务 WS / POST | 带前序 ID 的业务轮次 |
|---|---:|---:|---:|---|
| 默认、仅模型声明 WS、显式预热并启用工具（各一组） | 1 | 1 | 3 / 0 | 2、3 |
| `connect` / `off`（分别在首条输入前 / 后握手） | 1 | 0 | 3 / 0 | 2、3 |
| 启动握手返回 426 | 1 | 0 | 0 / 3 | 无 |
| 首轮后断线 | 2 | 1 | 3 / 0 | 3（第 2 轮全量恢复） |

在 `backend` 下复测：`go test -tags=integration -count=3 ./cmd/aicli -run '^TestChatCodexPrewarmBeforeInput$'` 覆盖默认启动、首轮复用和两轮增量；`go test -race -count=3 ./internal/llm -run '^TestResponses(BeforeInput|Startup)'` 覆盖握手抢占、无响应、回退和代次失效。均通过。未测真实上游延迟或计费。

## 8. 配置、兼容和回滚

### 8.1 配置与默认值

沿用 `providers.items.<name>.codex`，用可空布尔值区分“未声明”和“明确禁止”。以下示例为显式覆盖，界面位置和缺省行为见[配置说明](../config/aicli-config-load-save.md#codex-websocket)。

```yaml
providers:
  items:
    my_provider:
      protocol: codex
      codex:
        supports_websockets: true
        websocket:
          reuse: true
          incremental: true
          startup: connect
          connect_timeout: 15s
          stream_idle_timeout: 300s
          compression: true
```

先判断是否 Codex Responses 流式，再按**最终选中**的 Provider 和合并后的模型能力决定资格，最后检查 §5 状态。目标是让显式支持的 Provider 无须在每张模型卡重复声明，同时保留已有的模型级禁用能力。

| `codex.supports_websockets` | 模型 `prefer_websockets` | 决策（不在 fallback 时） |
|---|---|---|
| `false` | 任意 | 所有入口仅 HTTP，包括启动任务 |
| `true` | `false` | 该模型仅 HTTP，作为本项目兼容例外 |
| `true` | `true` 或未声明 | 符合 WS 条件，支持直连、Gateway 与 CLI |
| 未声明 | `true` | 保留直连、Gateway 现有 WS 资格；独立 CLI 仍走 HTTP，不静默开通新入口 |
| 未声明 | `false` 或未声明 | HTTP，不因 Provider 名称或域名猜测能力 |

- 选中 WS 后，缺省使用同会话复用、增量传输和 `startup=prewarm`，`compression` 仍默认关闭。符合 §7.1 的交互式会话在输入前异步尝试，其他入口在首轮确定业务路由后按需处理。只有 `full` 会将允许的会话身份字段加入预热帧的 `client_metadata`，其他模式仅在该字段中标记 `request_kind=prewarm`。
- `reuse=false` 为单次 WS，隐式增量和预热随之关闭。显式冲突在保存或加载时拒绝。无可信线程归属时至多单次 WS，禁用预热、共享状态和自动续接。默认值由运行时计算，旧配置无需迁移。
- WS 能力、复用、增量和启动模式分开灰度。`supports_websockets=false` 为最高优先级紧急关闭，即使保留子配置也不得拨号。热更新先对旧代禁止借用、清缓存并取消预热，再按 §3.2 收尾；重新启用不能复活旧连接、旧 token 或基线。回退到单次模式时一并关闭启动和增量。**回滚不重放在途请求**。
- 配置贯通：`backend/internal/agentconfig/config.go:263-266,313-318,370-398` 的 `CodexConfig.Validate` 不能因 `identity_mode` 为空提前跳过新配置；`backend/internal/agentconfig/provider_persistence.go:123-136,491-496` 与 `backend/internal/modelcard/merge.go:119-122` 保持三态。验证 `backend/internal/runtimeserver/provider_config_runtime.go:43-49`、`backend/internal/llm/balancer.go:34`、CLI 路由冻结以及配置编辑器保存、清空、重载与无关字段往返。首版即使不加 UI，也不能因旧编辑器保存丢失配置。
- `backend/configs/model_cards.yaml:167,214,260,978` 是当前静态卡的 4 处显式开启，不代表生效配置只有这 4 个模型。`backend/configs/config.yaml:1335-1361` 的顶层 `websocket.responses` 未接入该 Go 发送路径；不要把其中的 `affinity_ttl`、连接池或首事件重试选项当成实现，也不在本次删除或复用该块。

### 8.2 可观测性与放量条件

沿用 `backend/internal/llm/codex_websocket.go:162-181` 的 transport 事件，区分 Upgrade 成功、复用命中、首写成功、首业务事件、正常完成、取消和失败。复用命中不伪造新的 101；HTTP 回退成功不统计为 WS 成功。Gateway 只对实际选中资源记录本次结果，本地排队失败和预热不记作业务上游失败。

- 计数：实际握手、业务 create、预热 create、HTTP POST、复用命中、增量命中/跳过原因、重连、回退/恢复、取消确认/退役、阻止重放。耗时：排队、握手、首事件、排净。容量：在途/空闲/排净连接、快照字节。比较相同模型和负载下的首事件延迟、上传字节和失败率，不把上传节省推算为 token 计费节省。
- 只允许低基数原因码、协议、入口、状态码和聚合数字；不得在新增事件、错误字符串、指标标签、分析重放或诊断预览中暴露原始 header/body、代理地址、URL query、凭证/指纹、turn-state、response ID 或工具参数。用哨兵值做正反向测试，包含握手失败、流错误和 HTTP 回退。
- 每次仅对指定 Provider 放量，先观察全量复用，再开增量，最后开预热/压缩。出现跨线程串流、重复业务发起、重复工具执行、凭证泄露、退出后连接泄漏任一项立即禁用 WS；若仅差分命中低或预热无收益，单独关闭对应功能。恢复前必须有失败复现与回归用例。

## 9. 实施顺序与验收

按可单独验收、回滚的能力拆成两个**串行**任务。两份交接均为待实施说明，不是完成记录；阶段编号和验收编号仍以本节为准。

| 实现任务 | 接手文档 | 交付边界 |
|---|---|---|
| 1 · 安全发送与全量复用（M0–M2） | `HANDOFF-02.md`（临时交接单，已移出仓库） | 先在单次模式通过 W08 再改连接归属；关闭增量、预热时，五条路径分别达到 1 次握手、3 条全量 create、0 次 POST。 |
| 2 · 增量续接、启动优化与放量验证（M3–M5） | `HANDOFF-03.md`（临时交接单，已移出仓库；M3–M5 验收记录见 [20261228-m5-responses-websocket.md](../agent-memory/evidence/20261228-m5-responses-websocket.md)） | 先复验任务 1，再比较增量开关两组的帧内容和请求计数；最后验证预热、回滚并收齐 W01–W15 证据。未获批准不改变默认值。 |

### 9.1 按可独立回滚的改动拆分

| 阶段 | 交付与依赖 | 合入条件 |
|---|---|---|
| M0 固定基线 | 建立可在一条连接上循环读多次 create 的本地测试服务器、假时钟、带阶段的故障注入和计数器。先锁定单次模式、身份和 HTTP 行为 | W01、W02 的旧模式基线；新模式的用例能暴露现状差距 |
| M1 统一尝试结果 | 完成 §5 的重放门禁和预算、§6 的终态/错误/超时/大消息处理、§8 配置与状态；仍按次拨号。先打通直连和 Gateway，再接 CLI，不允许入口各自判定能否重放。必须落地 `AttemptOutcome`/`ReplaySafety` 的 typed error 贯通，不得让 `StreamChunk.Error`、CLI `sendHTTPRequest` 或 Runtime 外层把不可重放结果重新变成普通字符串错误 | W05–W10、W12 的单次模式部分；W08 必须验证真实直连、Gateway、CLI 和 Runtime 外层均不重复发送，确认所有上层不重复发送后才能做 M2 |
| M2 会话槽 | 按 §3 引入宿主注入、代次、排队、常驻读写、Finish、Cancel/drain、关闭钩子和资源回收；只发全量，禁止预热和自动续接 | W01–W03、W09–W11、W13，三次业务请求只握手一次，模拟取消后无串流 |
| M3 增量 | 按 §4 保存完整成功基线，验证工具历史、窗口、metadata 和前序 ID 失效恢复，保留独立关闭开关 | W01、W04、W05；断线后不能在新连接上发送自动 ID |
| M4 启动优化 | 按 §7 先接 `connect`，再验证 `prewarm`；分开测试 foreground 与启动任务竞争 | W06、W11、W14；预热失败不增加业务发起次数 |
| M5 验证与放量 | 五条发送路径、配置往返、代理、帧级互操作、竞态、压力、真实兼容端点小流量验证；按 §8.2 逐项开放 | W01–W15 全部有证据；未支持的可选功能保留关闭并记录偏差，不带已知数据隔离或重放问题发布 |

### 9.2 验收矩阵（待实施，不是本次测试通过清单）

计数来自服务端实际收到的 Upgrade、完整 create 与 POST，并分别记录连接号、请求序号、工具执行数和 usage 结算数。写失败另由可控 writer 注入已写字节与 flush 结果。先测封装层，再通过直连 Stream / aggregate、Gateway Stream / aggregate、CLI 共享聊天五条生产路径复测核心用例；包括真实 Runtime 外层重试，不能只测 `openCodexWebSocketResponse`。

| 编号 | 场景 | 必须观察到的结果 |
|---|---|---|
| W01 | §1 的两轮三步，关闭预热；再单关增量 | 两组均为 1 次 Upgrade、3 条 create、0 次 POST；仅开启增量且满足前缀的一组带前序 ID |
| W02 | 原 P1 单次模式、新模式同轮重拨、新 turn、HTTP 回退 | 单次模式保留第二次握手粘性；新模式 Upgrade 不回送 token，同轮仅帧/HTTP 头携带，下轮无旧值；beta 不进 HTTP |
| W03 | 同 root 的父子、fork、同名重开、跨 runtime；A→B→A、授权修订、稳定头/代理变化 | 不共享连接、不复活旧基线；委托子线程复制限制后独立恢复；仅逐轮 metadata 改变可复用；Gateway 以最终路由和 `gw_` 键为准 |
| W04 | 连续多步、空后缀、模型/工具/请求属性变化、历史缩短、迟到工具结果、剥离 reasoning、压缩提交/回滚、显式前序 ID | 仅请求属性变化仍复用健康 socket但退回全量；不合格全量且不带自动 ID；非法轨迹零请求；显式 ID 不污染自动基线 |
| W05 | `previous_response_not_found`、`websocket_connection_limit_reached`、空闲断线 | 仅收到明确未执行拒绝才允许一次新连接全量恢复；重复拒绝不循环；空闲断线下次才重拨 |
| W06 | A 返回 426，连续两次业务；B 正常；临时降级分别测无 Retry-After、2min 和 8min | A 只有 1 次 Upgrade、2 次 POST，过 5min 仍 HTTP；B 不受影响。临时降级在 2min 时允许 HTTP 但仍禁 WS，5min 才恢复 WS；8min 时 HTTP 和 WS 均不得提前恢复；恢复只发生在到期后的新采样，不由迟到预热恢复 |
| W07 | 401、403、429、5xx；切换协议后 HTTP 也失败 | 仅有效新授权可恢复 401；策略拒绝不重试，限流不提前；可重试失败受一个预算约束，无 WS/HTTP 循环 |
| W08 | 写结果未知、已发无首帧、仅 created、输出文本/工具后 EOF、终态后 adapter 拒绝，覆盖直连/Gateway/CLI/Runtime 外层 | 每个已发用例最多 1 条业务 create、0 次自动 POST，所有外层均不重试；不重复执行工具或结算，并验证不可重放类型没有在任一层降级成普通字符串错误 |
| W09 | §6.1 全部终态后服务器保持连接；乱序、二进制、格式化 JSON、错误头 | 及时结束本次流；合法 JSON 语义不变；错误不伪装成功；失败或不完整响应不建基线 |
| W10 | 写前/上传中/收到 ID 后取消；ack 与 `completed/cancelled/canceled` 终态两种顺序、`failed/incomplete`、错 ID、缺失、拒绝、消费方提前 Close | 未发不补发；可中断时最多 1 条 interrupt；同 ID ack 与明确终态齐全才可复用已中断连接，失败终态不当作成功；超时退役；迟到 usage 至多一次 |
| W11 | 同线程竞争、等待取消、不同线程并行、慢消费者、空闲 Ping、LRU/TTL、热重载、退出 | 单槽最大在途数 1；无交叉帧和悬挂等待；空闲 Ping 有 Pong，业务计时器不误关下一轮；退出后连接、任务和字节计数归零 |
| W12 | 大小为上限 −1/相等/+1、1MiB 边界跨多字节字符、压缩协商/拒绝、1009、本地读超限 | 一条消息可完整重组；超握手上限零 WS 写入；仅首文本之前明确拒收的 1009 可按预算转 HTTP，回退 body 与完整模板一致 |
| W13 | 有/无环境代理、NO_PROXY、显式代理、DNS 双栈、TLS 错误、写阻塞、无事件、仅心跳 | 与 HTTP 同等出站约束；各超时独立，心跳不延长业务等待；网络约束失败不得绕行 |
| W14 | 三种启动模式、恢复历史、前台抢占、冷却并发、过期任务迟到成功或 426 | 无预热用户输入；成功时最多 1 次 Upgrade、1 条预热 create、1 条首业务 create；无旧代回填或预热业务 usage |
| W15 | §8 三态组合、保存/清空/重载、回滚、诊断哨兵、非 Codex/非流式/compact | 以最终配置为准；关停后不再拨号；敏感哨兵不外泄；非目标链路不改协议、不改变重试 |

保留 `backend/internal/llm/codex_turn_test.go:142-188` 的单次模式断言。该测试服务每连接只读一条后主动关闭，**不能只把断言 2 改成 1**。另建多请求 fixture；扩展 `backend/internal/llm/codex_websocket_test.go:155-206,327-400` 现有当次回退、生命周期和无假成功测试。W01–W15 共同覆盖身份计划 T16。

## 10. 本次核查记录（2026-12-28）

- **源码与文档**：对照两侧工作树复核连接归属、预热、差分、取消、回退与实际入口。校验正文 68 处源码/配置引用涉及的 43 个文件、126 个行号或区间，以及相对链接、Markdown 表格、代码围栏和 YAML 示例语法。示例可解析不表示现版本已支持这些配置项。
- **现状基线**：在 `backend/` 下执行以下定向测试，按 JSON 事件统计，5 个包共 **38 个顶层测试通过**，无失败或跳过：`internal/llm` 16、`internal/llm/adapter` 2、`internal/runtimeserver` 4、`cmd/aicli/commands` 8、`internal/api/runtimeapi` 8。覆盖现有按次握手、当次回退、turn 隔离、原生历史、配置往返、重载和 CLI/API 身份链路。

```bash
GOMAXPROCS=2 go test -p 1 ./internal/llm ./internal/llm/adapter \
  ./internal/runtimeserver ./cmd/aicli/commands ./internal/api/runtimeapi \
  -run 'Web[Ss]ocket|CodexTurn|CodexIdentity|CodexNativeHistory|SharedChatCodex' -count=1 -json
```

- **本次评审修订**：将 `RouteIdentity` 提升为连接、基线、冷却和指标的共同隔离键；明确模型/工具属性变化不应强制健康 socket 重拨；补充 `CodexContinuationSnapshot` 原始 Responses item 契约；将 `ReplaySafety` typed error 贯通直连、Gateway、Runtime 和 CLI；明确取消终态集合、预热计费边界及 Retry-After=2/8min 的 HTTP/WS 分离时间线。
- **仍待评审**：§3.3 的连接/内存上限与 15min 空闲回收、§5 的保守重放边界、§7 不上传恢复历史、§8 的模型否决权和分阶段默认值，均为本项目选择，不是 codex-rs 的默认承诺。
- **未验证**：本次只交付方案，未修改运行时代码，未执行 W01–W15 新机制验收、全量回归、竞态/压力测试或真实上游联调。实施后应在支持 `-race` 的环境重复并发、取消、关闭与热更新场景，再用获准的兼容端点核对握手、帧边界、续接及中断协议。现有测试通过不能证明长连接已实现。
