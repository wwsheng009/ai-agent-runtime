# AICLI 与 Codex 消息发送初审（2026-12-31）

## 原生压缩 V2（真实网关，2026-12-31）

**`magpie_codex` / `mdkj/gpt-6.1-sol` 在本次标准布局、`high`、HTTP/SSE 下成功完成原生 V2 压缩和恢复。** AICLI 通过直连 Provider 访问本机网关。隔离构建使用 `request_profile: cli`、`identity_mode: full`、`use_responses_lite: false`、`remote_compaction: v2`、`supports_remote_compact: true` 和按请求计数的两轮阈值。三轮均用 `exec`、默认权限、`--disable-tools`、`--no-skills`，后两轮用 `resume --last`。未修改用户配置。

预检先在发送前拦截一次业务请求，确认路由、模型、强度和工具限制，另核对本机模型列表。真实组只有四次 `POST /v1/responses`，均为 `high`、HTTP 200 和成功的 SSE 终态；禁止 WS、V1、重试及摘要转发。以下耗时从本次传输开始算至客户端关闭响应流，不是整轮 CLI 耗时。

| 请求 | 耗时 | 与前次输入完整相等的前缀 | 结果 |
|---|---:|---:|---|
| 第一轮 | 1956 ms | — | 回答精确匹配 |
| 第二轮 | 1513 ms | 4/4 | 回答精确匹配 |
| 原生压缩 | 3878 ms | 6/6 | 输入末项为唯一触发项，不含第三个问题；完成项和终态均有一个检查点，客户端接受 |
| 第三轮恢复 | 2029 ms | 1/8 | 只回放一次相同的非空加密块，按顺序准确答出两个测试标记 |

四次会话、线程及缓存键稳定，仅恢复时切换窗口。这里的前缀只比较相邻两次输入，不等于缓存命中率。第二轮和压缩请求中的上一条 assistant 与前次输出并非整个对象完全相等：已检查字段中 `metadata` 有差异，`content`、`id`、`status` 和 `phase` 未见差异；未记录字段值，也不据此推断旧摘要样本。恢复答对不等于隔离证明信息只来自加密块。

本次只验证了这个路由及配置，不代表其他网关、真实 Lite、开启工具或 V1 专用接口可用。实测在下述工具省略修正之后、直连及内部网关共用请求收尾函数之前；收尾重构只做本地复验，没有重复真实请求。

## 原生压缩 V2（本地回归，2026-12-31）

直连和内部网关现均支持显式 `codex.remote_compaction: v2`，默认保留专用 V1 接口。`TestCompactV2HTTP` 在标准与 Lite 上验证自定义 Responses 路由、显式压缩推理强度、工具声明、缓存会话一致性及单次 HTTP 请求。`TestCompactV2Terminal` 覆盖终态快照、流内块、消息或空块、截断及冲突。`TestNativeV2Recovery` 覆盖待处理问题隔离、单次恢复、自动摘要回退、严格探测、禁用和取消。

合成 CLI 先复现 `--disable-tools` 下标准压缩错误带入 40 个冻结工具、Lite 新增工具前缀导致 0/6。修正后两种布局均为 4/4、6/6，且恢复时仅有一个检查点。`TestCompactV2GatewayOmitTools` 还复现并覆盖内部网关摘要重新补入工具控制字段的问题。在 `backend` 下运行 `go test -tags=integration ./cmd/aicli -run '^TestExecCodexCompactV2$' -count=1` 可用回环服务和临时配置独立复验 CLI，无需真实网关。下文为此前的对照记录。

## Assistant 原生回放字段对照（仅本地模拟，2026-12-31）

**`prevOutput=0/1` 表示前一个完整输出对象没有原样出现在下一次输入中，不能据此认定回答正文丢失。** 旧真实样本保留了消息类型、是否带 ID 和阶段，没有子字段差异。以下是独立的合成样本，不是对那两次 `0/1` 的事后归因。未重跑真实网关。

临时构建的 AICLI 用标准 `cli` 配置、隔离会话和回环 HTTP/SSE 执行三轮及一次摘要，四次 200、0 次 WS，三轮答案均匹配。第二次请求检查第一条回答；摘要请求还要确认第一条回答未变，再检查第二条。恢复请求已切换窗口，不要求重放摘要前的 assistant 历史。

| 合成输出及路由 | 回放对照 |
|---|---|
| 带合法原生 ID、`status`、`phase`、空 `annotations` 和 `logprobs` | 第二轮 `1/1`，完整相等；Go 用例也检查它在摘要请求中仍完整存在 |
| 在相同结构上增加网关归属、普通消息密文和元数据；默认回环路由 | 摘要 `0/1`，只差 `encrypted_content`、`internal_chat_message_metadata_passthrough`、`metadata`，正文及上述标准字段均一致 |
| 同类附加字段，Go 测试显式启用 `supports_internal_replay` | 保留消息密文和内部 `turn_id`、`create_time`，仍不回放 `content_token_count` 或外层 `metadata` |
| 没有原生 ID、带 `status` | 只差 `status`。旧真实样本有 ID，不能用此例解释 |

`canonicalizeCodexOutputItem` 校验原生 ID，按白名单保留状态和归属；`stripCodexInternalFields` 再按路由过滤内部字段。未为提高相等率放宽策略，也未改变权限提醒。记录器新增的 `assistantDiff` 按历史顺序对齐，只记允许的字段名，未知键归为 `other`，历史或数量不符分别报 `history`、`count`；不写字段值、正文或标识符。`[]` 表示已比较且完全一致，未检查时不写此字段。

可独立复验：在 `backend` 下运行 `go test ./internal/llm -run '^TestCodex(ReplayDiffOnlyReportsFieldNames|RequestProfileAssistantReplayHTTP)$' -count=1`。测试使用本地 Provider 和内存中的合成 SSE，检查下一轮与摘要实际 POST 的 assistant 项，不依赖临时记录器或用户配置。

## 可选 CLI 请求配置复验（2026-12-31）

**新构建的 AICLI 在同一本机网关上仅补跑一组 `summary`：四次 HTTP 200，SSE 均收完，0 次 WS 升级，三轮分别精确匹配 `OK1`、`OK2` 和 `JADE-4718,PINE-9254`。** 对照为下节已成功的 Codex CLI 0.180.0 脱敏样本，不是同时重跑。仍用 `magpie_codex`、`mdkj/gpt-6.1-sol`、`high`、`plan` 权限及两轮后摘要，临时 overlay 在配置加载时显式设 `use_responses_lite: false`、`codex.identity_mode: full`、`codex.request_profile: cli`。未改用户配置、未请求专用原生接口。

| 检查项 | 与 Codex 基线对照 |
|---|---|
| 四次请求体 | 每次的顶层键集合均一致。`POST /v1/responses`，标准 SSE，`stream=true`、`store=false`、`reasoning={effort:high,summary:auto}`、`include=[reasoning.encrypted_content]`；无 `instructions`、`previous_response_id`、`text` 和 `max_output_tokens` |
| 身份和窗口 | 四次会话、线程和缓存键稳定，`Session-Id` 均等于缓存键，仅恢复时换窗口；每次都有对应根轮次。业务、摘要、恢复的 `request_kind` 依次为 `turn`、`compaction`、`turn` |
| 工具 | 业务均 `auto`、并行，AICLI 59 项、Codex 2 项，宿主权限和工具不同；摘要均为空数组、`auto`、不并行，恢复后各自回到原工具集 |
| 消息 | 首轮均以两项 developer、环境、问题一开头。AICLI 第二项含团队目录。两端普通 user/developer 均带 ID，追加的摘要指令不带 ID。恢复时均按基础指令 → 问题一 → 会话上下文和环境 → 问题二 → 摘要 → 问题三排列；AICLI 还有权限提醒和 developer 引用 |
| 完整相等前缀 | AICLI 为 4/5、6/7、1/8；Codex 为 4/4、6/6、1/8。前两处差异从 AICLI 末尾的请求级提醒开始。该提醒未被提升成持久历史，也未为了分数而删除。不可据此推断缓存命中率 |
| 非认证头与元数据 | AICLI 未发送 `X-Codex-Beta-Features`、`X-Codex-Exclude`、`X-Codex-Exclude-Stream-Fields`；`client_metadata` 少安装标识，轮次元数据也没有另一客户端的沙箱、分析及运行时细节。未复制身份或遥测 |

顶层字段一致不代表内容或逐字节回放一致。新样本第二次业务请求与摘要请求中可见前次 assistant 消息，记录器按完整对象比较均为 `0/1`，仅凭脱敏记录不能定位不同的子字段。模拟 WS 工具续传在标准及 Lite 下均只发一项 `function_call_output`，不代表真实网关支持 WS。后续为 AICLI 内部网关单独补了缓存键测试：摘要线上工具列表为空，缓存隔离仍按会话工具集计算；真实样本使用直连 Provider。

V2 评估：现有 `supports_remote_compact` 布尔值没有区分专用接口和普通 Responses 内的 `compaction_trigger`。先保留原含义，不从 `cli`、`full` 或原生支持推断 V2。启用 V2 前需要独立声明协议能力、校验完整流式终态与可回放压缩块，并覆盖中断和单次回退，不能把普通文本答复视作原生成功。

## 真实网关复测：mdkj/gpt-6.1-sol · high（2026-12-31）

**同一网关、相同输入，两端三轮业务和一次摘要共 8 个请求均为 HTTP 200，压缩后均准确返回 `JADE-4718,PINE-9254`。** 这不代表请求相同。测试的是客户端到本地 Magpie 网关的 HTTP/SSE 边界，未观察网关向后端发出的请求。模型不支持 WS，本组禁用 WS，记录到 0 次升级。下方旧初审为不同配置的模拟结果，不可代替本组。

- 两端 `exec` 后恢复各自会话。Codex CLI 0.180.0 的现有 `magpie` 与 AICLI 的 `magpie_codex` 为同协议、主机、端口及基础路径，使用各自配置，回环记录器只转发指定路由；未导出认证值或请求正文。Codex 只读、关闭子代理和联网搜索。AICLI 用当前源码的临时 Go overlay 在配置加载阶段切换记录端口、禁用 WS 和自动标题，开启工具声明、关闭技能、权限 `plan`，设两轮请求后 `summary`、摘要 `high`。Codex 第三轮前把自动压缩阈值降至 13070。未改用户配置，未强制 Lite 或身份模式。
- 两轮输入分别提供一个标记，要求只回 `OK1`、`OK2`，第三轮不再提供标记。两端均答对三次；AICLI 首次流结束事件晚于客户端退出，以对应会话日志的最终回复交叉核对。未将记录器调试期间的零散请求并入本组。

| 业务请求 | Codex CLI | AICLI |
|---|---|---|
| HTTP 与公共字段 | `POST /v1/responses`，`Accept: text/event-stream`，`Content-Type: application/json`，`stream=true`，`store=false`，`tool_choice=auto` | 同左；两端均 `include=[reasoning.encrypted_content]`，不含 `previous_response_id` |
| `User-Agent` 首段 / `Accept-Encoding` | `codex_exec/0.180.0` / `zstd,gzip` | `aicli/dev` / `gzip` |
| 其他非认证头 | `Originator: codex_exec`、`Thread-Id`、`X-Client-Request-Id`、`X-Codex-Window-Id`、`X-Codex-Turn-Metadata`、`X-Codex-Beta-Features`、`X-Codex-Exclude`、`X-Codex-Exclude-Stream-Fields` | 未发左列各头；独有 `X-OpenAI-Internal-Codex-Responses-Lite: true` |
| 身份 | 有 `client_metadata`，含会话、线程、轮次、根轮次、来源、安装、窗口和 turn metadata；恢复时窗口变化 | 无 `client_metadata`。两端各自 `Session-Id` 与 `prompt_cache_key` 相同且四次不变 |
| 模型参数 | 标准，`reasoning={effort:high,summary:auto}`，无 `text` | Lite，`reasoning={effort:high,context:all_turns}`、`text.verbosity=low` |
| 工具 | 顶层 `tools`，允许并行 | 首项 `additional_tools`，不并行 |
| 第一次请求体字节 | 44591 | 95865（权限、工具与指令均不同，不能仅归因于 Lite） |
| 首轮 `input` | developer ×2、环境、问题一，均有 `id` | 工具、developer、团队目录、环境、问题一、附加 user 项，均无 `id` |
| 第 1→2 轮、第二轮→摘要的完整相等前缀 | 4/4、6/6 | 5/6、7/8，末尾附加 user 项未保留在原位置。另测默认权限首轮无该尾项，1→2 为 5/5 |
| 摘要请求 | `tools=[]`，`tool_choice=auto`，不并行；元数据 `request_kind=compaction` | 保留工具声明，`tool_choice=none`；两端摘要均实发 `high` |

两端恢复时都按问题一 → 会话上下文和环境 → 问题二 → 摘要 → 问题三排列，没有原始 assistant 回答。AICLI 之后另有 user 和 developer 项。成功组的 SQLite `session_prompt_messages` 中，问题三之后的 developer 项标记为 `metadata.context_stage=fact_ledger`。这是宿主追加的事实账本，即使引用问题一也不是第二次提交。此归因仅适用于有该元数据的样本，不按正文推断其他请求。`TestCompactSessionFactLedgerKeepsDeveloperRole` 覆盖 Lite 与标准模式中引用和问题同文的情况。两端缓存用量仅为网关上报，不从前缀比率推导命中率。

### 独立原生接口补测：未通过

**第一次。** AICLI 默认权限、`auto` 优先原生，前两轮 200；第三轮记录 `remote_compact_failed`。回退摘要和后续 `/v1/responses` 均为 502，最终 `UPSTREAM_UNAVAILABLE`。记录器在保存后才观测到 `/v1/responses/compact` 的 502，不能据此认定客户端收到了该状态码。专用接口样本没有 `reasoning.effort`，不能标为 high；业务和模型摘要均为 high。此组不计入双客户端摘要对照。

**第二次（只补一组）。** 记录器改为接收请求即编号，客户端断开后仍收完上游响应再保存脱敏结果。预检本机网关 `/v1/models` 返回 200 且列出目标模型；未更换模型、权限或协议，0 次 WS 升级。共收到 5 次请求，只有前 3 次转发到网关。

| 接收顺序 | 请求 | 结果 |
|---|---|---|
| 1、2 | 两轮 `/v1/responses`，均为 high | 200，完整 SSE，分别精确返回 `OK1`、`OK2`。第二轮保留 5/5 前缀 |
| 3 | `/v1/responses/compact`，无 `reasoning` | 客户端在 60.001 秒断开，记录器在 63.118 秒才收到网关 502 响应头，63.119 秒收完。客户端日志为 `request_failed`，无 HTTP 状态码 |
| 4、5 | 回退摘要、恢复请求 | 为避免继续请求异常上游，记录器本地返回 422，**不是网关返回**。会话事件为 `remote_compact_failed`，检查点标记 `deterministic_fallback`，第三轮未完成 |

第 3 次请求的 `input` 为环境 → 问题一 → 回答一 → 问题二 → 回答二，不含问题三；与第二轮的完整相等前缀为 0/7。`instructions` 在顶层，工具为空，不并行，沿用 `Session-Id` 和缓存键。没有得到可回放的原生结果，不能把规则兜底当成原生成功。

断开时间与 `backend/internal/llm/retry_config_adapter.go` 中默认的 60 秒响应头等待上限一致；它独立于本次 `--request-timeout 85s`。隔离模拟将 `providers.http_timeout.response_header_timeout` 设成 `350ms`，实测 351 毫秒断开、约 1.8 秒后收到模拟 502。`TestMaybeCompactCodexModeRoutingOnWire/native_header_timeout` 另外验证：若普通接口仍可用，原生等头超时后 `auto` 只请求一次模型摘要并采用返回结果。**这解释了客户端与记录器的时间差，不能解释网关为什么返回 502。** 没有证据表明延长超时、改变头或切换协议能解决问题。当前该路由已验证可用的是 `summary`。

## 补充回环测试（非真实网关）

- Codex 显式 `capabilities.remote_compaction="v2"` 在普通 `/responses` 追加 `compaction_trigger`，Lite/标准前缀 7/7、6/6。AICLI 仍使用独立 `/responses/compact`，没有启用 V2。修正前该接口遗漏团队和环境；修正后团队并入 `instructions`、环境在首条 user，两轮已消费问答随即发送，第三轮只在恢复时发送。标准前缀 4/4，Lite 因专用接口格式不同仍为 0/7。两端都只回放一次原生块，保留线程、会话和缓存键，更新窗口。
- 模拟 WS 服务只验证传输，不代表目标模型支持 WS。两端 Lite 和标准均实际执行无副作用的本地工具（Codex `clock.sleep`、AICLI `glob` 查找临时标记文件），同一连接预热、业务、续传共三帧，第三帧仅一项同 `call_id` 的 `function_call_output`，引用业务响应。Lite 均引用空预热 ID；标准 Codex 预热含 developer，AICLI 预热不发指令或工具，属性变化后只复用连接，不链接预热 ID。

## 原初审基线（模拟服务）

**实施后复测（2026-12-31）：** 以下为修改前基线。新构建的 AICLI 以相同本地模拟服务重测，Lite 继承 `codex` 策略时摘要前缀由 2/7 变为 7/7，恢复次序与表中 Codex 一致。Lite 和标准 `new_session` 均更换上游身份及缓存键，恢复请求没有前两轮原始问答，包含一次摘要与一次第三轮输入。标准模式基础指令位置与输入项 ID 不在此次改动范围内。

**结论：普通 Lite 对话已能完整追加历史、原样回放受测模型消息；标准模式的指令位置、压缩请求的上下文和恢复顺序仍有差异。** 前缀稳定不代表两个客户端发送了相同的内容，也没有证据证明这些差异导致特定网关拒绝请求。

## 实测范围与判定

- 本地 `main@42ad6067` 加当时工作区未提交改动，在 `backend` 直接 `go build -o <临时路径>/aicli.exe ./cmd/aicli`。对端为已安装的 `codex-cli 0.180.0`；另读本机 Codex 源码 `8eb11e410d`，没有将安装包认定为该提交的构建。
- 两端分别使用空白隔离目录、临时配置和同一回环模拟 Responses 服务。用 `exec`、`exec resume --last`，模型名 `mdkj/gpt-6.1-sol`，`xhigh`，流式、声明工具。AICLI 关闭自动标题；Codex 首轮关闭子代理。工具清单、指令正文不是同一套。未调用外部模型、未测试真实网关缓存命中。
- 普通请求连续三轮，输入依次为三个不同的标记。服务返回 `response.created`、消息增量、`output_item.done` 和 `response.completed`，每次返回带独立 `id`、`status=completed`、`phase=final_answer`、`annotations=[]` 和 `logprobs=[]` 的文本消息。比较解析后的 JSON，忽略对象键顺序，不忽略数组顺序、空数组和缺失字段。
- 下表分数是**同一客户端**连续请求的 `input` 从第 1 项开始完全相等的项数 / 前次总项数，不是跨客户端相似度或缓存命中率。AICLI 显式模式使用 `identity_mode: full`；缺省行不指定身份模式及 Lite 开关。Codex 标准组在临时模型目录将对应模型卡 `use_responses_lite` 设为 `false`，摘要选 `auto`，其余组按实际发出的协议判定。

| HTTP/SSE 普通对话 | 第 1→2 轮 | 第 2→3 轮 | 模型文本消息逐字段回放 | 基础指令 |
|---|---:|---:|---|---|
| Codex Lite | 5/5 | 7/7 | 是 | `input` 内 developer |
| AICLI 缺省（本样本为 Lite） | 5/5 | 7/7 | 是 | `input` 内 developer |
| AICLI Lite + full | 5/5 | 7/7 | 是 | `input` 内 developer |
| Codex 标准 | 4/4 | 6/6 | 是 | `input` 内 developer |
| AICLI 标准 + full | 2/2 | 4/4 | 是 | 顶层 `instructions`，本样本三轮不变 |

## 优先核查的两处差异

**1. 压缩时的输入和恢复位置。** 两端 Lite 均在第三轮前生成摘要。AICLI 用 `auto_compact_mode: summary`、`auto_compact_round_limit: 2`、`auto_compact_round_mode: request`、`compact_session_strategy: codex`。Codex 第三轮前把 `model_auto_compact_token_limit` 调到 11000，模拟使用量约 12000。两次独立试跑均观察到相同结构：

| 阶段 | Codex | AICLI |
|---|---|---|
| 生成摘要，相对第二轮业务请求 | 7/7，保留前缀并追加回答和摘要请求 | 2/7，未带团队目录和环境项，仍有两组问答及摘要请求 |
| 恢复，略去最前面的工具声明和基础指令 | 用户 1 → 开发者上下文 → 环境 → 用户 2 → 摘要 → 用户 3 | 团队目录 → 环境 → 用户 1 → 用户 2 → 摘要 → 用户 3 |

两边都保持了各自的 `Session-Id`、`Thread-Id`、`prompt_cache_key`，更新窗口；摘要以 user 项发送，原始问题各出现一次，未观察到伪装为 assistant 的纠偏消息。**2/7 不是丢失五条对话**，而是第 3 项起顺序变化。应先确认是否需要在摘要请求保留影响任务判断的稳定上下文，不能无条件复制临时或不可信资料。入口：`backend/internal/compactruntime/local.go:52`、`backend/internal/compactruntime/session_strategy.go:87`，参照 `codex-rs/core/src/compact.rs:714`。

**2. 标准模式并非相同的消息布局。** AICLI 合并前导 system/developer；Codex 仍发送两个 developer 项。两边工具都在顶层且 `parallel_tool_calls=true`。本样本 AICLI 还发出 `max_output_tokens=32000`，未发 `text.verbosity`；Codex 未带此上限，发送 `text.verbosity=low`。这些参数随模型卡和配置而异。入口：`backend/internal/llm/adapter/codex.go:149`、`backend/internal/llm/adapter/codex.go:644`，参照 `codex-rs/core/src/client.rs:1470`。不能仅靠 `identity_mode: full` 改变指令位置。

## 其他差异及通过项

- Lite 两端都按 `additional_tools → developer → developer → 环境 user → 真实 user` 开头，`parallel_tool_calls=false`、`reasoning.context=all_turns`、`text.verbosity=low`。AICLI 已把 `available_teams` 移至前部，普通轮未再出现尾部漂移，见 `backend/cmd/aicli/commands/chat_team_directory.go:45`。两端第二个 developer 项的内容和分段不同。
- Codex 为受测普通 user、developer、additional_tools 生成 `id`，AICLI 没有；不是指 assistant 的原生 ID 丢失。AICLI 缺省组不发 `client_metadata`；full 恢复主要身份字段，但本样本仍少 `root_turn_id`、安装标识等。见 `backend/internal/llm/adapter/codex_identity.go:88`。不应复制另一客户端的身份或遥测值。
- 工具异常路径：模拟 `reasoning → assistant(commentary) → function_call`，指定未注册工具，避免真实副作用。HTTP 两端续发时均保持顺序并追加同 `call_id` 的 `function_call_output`，下轮均保留 9/9，commentary 原样回放。Codex 的空 reasoning 正文为 `content:null`，AICLI 省略。此项未测试成功执行、并行调用和多媒体结果。
- WebSocket Lite：每端单次执行都在同一连接观察到三帧 `response.create`：空预热 `generate=false` → 引用预热 ID 的 5 项首请求 → 引用业务响应 ID 且只含 1 个 `function_call_output` 的续传。帧元数据不完全相同。未覆盖跨进程连接、断线、压缩后首帧和真实上游行为。

下一步优先建立标准模式、摘要请求和恢复顺序的固定样本回归，再决定兼容开关；保留客户端自身权限、工具和身份。本文只报告发送结构，不评价摘要质量或模型记忆能力。
