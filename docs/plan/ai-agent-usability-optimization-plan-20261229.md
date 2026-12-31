# AI Agent 易用性优化实施方案

日期：2026-12-29 · 代码基线：`2b33d795` · 状态：**统一设置已实现，待手机浏览器体验反馈与 U11 短屏复核**

依据：[AI Agent 易用性审查报告](../review/ai-agent-usability-review-20261229.md)。下文 `U01`–`U15` 与报告第 01–15 项一一对应。报告记录复现证据；本文决定改什么、按什么顺序交付、怎样验收。实现已落入当前工作区；发布清单仍以实际验收证据为准，未勾选项不是已发布能力。

## 1. 目标与范围

用户应当能在第一次提交前确认**项目、模型和权限**；在执行中知道**任务是否仍在运行、是否需要自己处理**；在失败后**找回输入而不重复执行**。先保证这三点，再精简界面。

- 覆盖 React 工作台、`runtime-server` 会话接口和 `aicli` 的登录、诊断、非交互执行。沿用现有命令、权限策略、会话、回合、运行时流和历史；不新增一套任务管理器。
- 不重写 CLI 渲染器，不重做主题和 Team 编排，不改变模型路由或审批策略来迁就 UI。反馈不是权限规则。停止不承诺撤销已经发生的文件修改。
- 追加范围（§7.5）：统一 Web 偏好、运行时配置和自动化任务的入口与面板布局，复用现有配置和任务 API，不合并各自的保存操作。
- 承接[前端 UI/UX 方案](frontend-ui-ux-optimization-plan-20261227.md)的移动端主操作、右栏和焦点约束，以及[跨端图片附件方案](web-image-attachment-cross-surface-plan.md)的上传校验。本文的首图、短屏高度、空计划是增量问题，不重复建设上传服务或右栏。

## 2. 分批交付与依赖

每一行是一个可独立评审的改动单元，包含业务改动、相应测试和必要的帮助文案。表内“先决条件”指合并顺序，不阻碍提前准备失败用例。每阶段必须通过该阶段的反例，不能只跑正常流程。

| 阶段 | 编号 / 优先级 | 主责 | 交付结果 | 先决条件 |
|---|---|---|---|---|
| A 可控与恢复 | U01 P0 | Web 运行时 + 会话 API | 停止有回执，不把本地断流当作取消 | 原始 503、409 用例 |
| A | U02 P0 | Web 输入与路由 + 会话 API | 首发拒绝可编辑、可刷新；重连不重发 | 与 U01 共用回合判定 |
| B 用户选择 | U03 P1 | Web 审批 + 会话 API | 审批范围、反馈和实际结果一致 | U01 待办收尾规则 |
| B | U04 P1 | CLI 配置 | 诊断与执行使用同一目标 | 独立 |
| B | U05 P1 | CLI 登录与诊断 | 区分写入、列表和实际调用，退出码可信 | U04 |
| B | U06 P1 | CLI 诊断 | 默认无工具，扩展检查显式选择 | U05、U07 |
| B | U07 P1 | CLI + 模型请求层 | 纯文本模式不发送工具字段 | 独立，先于 U06 |
| C 首次使用 | U08 P1 | Web 目录 + 会话 API | 空工作区也能登记并选择项目 | U02 |
| C | U09 P1 | Web 输入 | 快捷卡保留原文、支持撤销 | U02 |
| C | U10 P1 | Web 附件 + 会话 API | 首条图文只执行一次 | U01、U02、U08 |
| C | U11 P1 | Web 布局 | 短屏任务卡和输入区均可操作 | 与 U08–U10 联验 |
| D 日常体验 | U12 P2 | 模型目录 API + Web | 区分预置、配置和调用验证 | U04、U05 的术语 |
| D | U13 P2 | Web 输入 | 一次点击关闭未知命令提示 | 先修正菜单测试层级 |
| D | U14 P2 | Web 右栏 | 默认看到任务结果，不误入空计划 | U08 的目录空态 |
| D | U15 P2 | Web 国际化 | 状态、操作和读屏描述一致 | 各批随改随译，最后复核 |

**首批发布条件**：U01、U02 均通过模拟故障和真实运行时复核，才允许发布涉及停止、发送或恢复的改动。U04、U07 可与 A 并行；不要把无关页面或全量重构并入 P0 修复。

## 3. A：先保证任务可控、输入可恢复

**共同约束**：连接状态、本次提交是否受理、回合执行结果分别判断。`AbortSignal` 只说明本地请求结束，HTTP 200 只说明通道建立或命令返回。`turn_id` 用于关联，不能假设重复 POST 会被服务端去重。

**首批合并顺序**：

1. 先把 503 后自然完成、409 后新回合继续、首发 400 后刷新三个反例加入第 7 节的浏览器测试。分别记录当前失败断言，保留正常停止和断流续传对照组。
2. 补齐服务端可判定的错误字段，先测新旧响应，再接入 Web。前端沿用[回合注册表的键迁移](../../frontend/src/hooks/workspace/agent-chat-turn/session-turn-registry.ts#L115)，将“提交结果待确认”和“停止待确认”绑定到同一个发起回合。
3. 分别接入停止入口、草稿与路由。合并前交叉验证：首发还没拿到会话 ID 就点停止，随后若 400 拒绝，应恢复原稿、清除停止意图、发出 **0 次**中断；若收到对应回合身份，只中断它 **1 次**。切到其他会话不改变这两条结论。

### U01　停止按钮、快捷键和侧栏共用一套结果判断

改动入口：[本地停止](../../frontend/src/hooks/workspace/stop-responding.ts)、[停止与待办](../../frontend/src/hooks/workspace/use-stop-responding.ts)、[续传](../../frontend/src/hooks/workspace/use-workspace-live.ts)、[后台会话](../../frontend/src/hooks/workspace/use-workspace-multi-session-runtime.ts)。复用[中断客户端](../../frontend/src/api/runtime/session-turn-control.ts)与[服务端中断契约](../../backend/internal/api/runtimeapi/session_runtime_handlers.go#L1485)。

1. 将点击时的会话、目标回合和请求序号固定下来。按钮、Esc、响应中的 `Ctrl+Enter`、侧栏对同一回合只发一次在途 `interrupt`。使用保留 HTTP 状态及 `reason` 的 `interruptSessionTurn`；不要再用返回 `null` 的封装判断成功。中断请求与聊天流使用不同的取消信号。
2. 立即显示“正在停止”，允许继续编辑草稿。优先保留流等待结果，用户停止接收时保留部分正文。把待确认状态与本地流的生命周期分开存放；[流收尾](../../frontend/src/hooks/workspace/use-workspace-agent-chat-turn.ts#L421)释放资源时不得直接写 `stopped`、清除审批或提前开放同会话发送。其他会话不受影响。
3. 首轮尚无会话 ID 时保留停止意图，等待同一次发送的 `meta` 或运行时身份后再定向停止。缺少可核对的回合身份时只查状态，不发无目标的中断。换会话、刷新或旧请求迟到时，按原键更新，不能把旧停止意图移给新回合。

| 服务端证据 | 界面及允许操作 |
|---|---|
| `cancelled` 或 `already_cancelled`，目标一致 | 同一次停止处理；后者即使 `cancelled:false` 也不报错。仍在收尾时保持“正在停止”，终态确认后才标“已停止”并清理该回合待办 |
| `no_active_turn`、`not_cancelable`、响应缺少必要信息 | 查询目标会话的 `/runtime`、事件及 `/history`；自然完成按完成展示，不能由“空闲”推出“已停止” |
| 409、返回了不同的回合 | 先刷新，区分租约冲突和回合已切换。禁止将旧请求改为不带 `turn_id` 重试 |
| 503、离线、超时 | “停止未确认，任务可能仍在运行”；若已断开，注明“已停止接收”。提供“查看进度”和“重试停止”，重试前再次校验原回合 |

**判定细节**：

- [回执序列化](../../backend/internal/api/runtimeapi/session_runtime_handlers.go#L1575)仅在有身份时返回 `turn_id`；`session_actor` 分支可能只回报取消动作。缺 ID 不伪造匹配。当前[回合冲突](../../backend/internal/api/runtimeapi/session_runtime_handlers.go#L1048)返回 409 `VALIDATION_FAILED`，不能依赖响应里一定有 `turn_mismatch`。
- [直连错误帧](../../backend/internal/api/runtimeapi/handler.go#L2832)带匹配的 `turn_id` 和 `cancel_source: user_interrupt` 时，可确认用户中断。其他通道核对同一回合的终态事件。不能将[通用错误路径](../../frontend/src/hooks/workspace/agent-chat-turn/stream-handlers.ts#L247)或流结束一律显示为用户停止。终态先到时丢弃迟到的命令结果，不回退到“正在停止”。
- 复用现有事件流，收尾期间最多补查 3 次（建议间隔 0.5、1.5、3 秒，尊重服务端更长的重试提示）。仍未知时保留手动刷新和状态说明，不循环发命令。没有本地请求的刷新续传也适用。挂起任务的放弃操作保留独立语义，不与运行中回合取消混用。

**验收**：本地模型首段后延迟 8.5 秒追加内容，仅拦截停止返回 503；页面不能出现已停止，最终应显示完整结果且与历史一致。另测正常停止、重复点击、跨会话、首段前停止、刷新续传、409 换回合、审批中停止失败。每例同时检查文案、可用操作、目标 ID、请求数和服务端最终状态。

### U02　按受理情况恢复首次输入

[聊天入口](../../backend/internal/api/runtimeapi/handler.go#L2073)在开流前校验模板、在开流后才获取会话。`200`、`: open`、心跳不能证明已受理。[SSE 客户端](../../frontend/src/api/runtime/sse.ts#L432)已将非 2xx 响应封装为 `RuntimeApiError`，在[发送异常处理](../../frontend/src/hooks/workspace/use-workspace-agent-chat-turn.ts#L403)转成文本之前分类；[meta 处理](../../frontend/src/hooks/workspace/agent-chat-turn/stream-handlers-content.ts#L95)只负责关联身份。

**兼容契约**：消息、模板和权限模式校验均可能返回 400 `VALIDATION_FAILED`。[开流前拒绝](../../backend/internal/api/runtimeapi/handler.go#L2066)返回 `context.accepted: false` 和 `context.field`（如 `team_ref`），不回传用户输入或模板内容。新前端连旧服务端时，对已知聊天端点开流前的 400 校验错误恢复原稿，缺少字段则提示“任务未提交，请检查输入和选项”，不猜是模板错误。不要把这条规则套用到流内错误帧或其他端点。

| 情况 | 用户看到什么 | 客户端处理 |
|---|---|---|
| 明确未受理，如开流前返回 400 `VALIDATION_FAILED` 的无效 `team_ref` | “任务未提交，请重新选择团队模板”及“修改后发送” | 恢复原文及可纠正的选择，移除该次乐观占位；用户修正并主动提交才生成新回合 |
| 已收到匹配回合的执行证据，随后断流 | “连接中断，重新连接” | 按会话和游标续传、核对历史；[重连入口](../../frontend/src/pages/workspace-page/use-workspace-page-runtime.ts#L94)不得重发聊天 POST |
| 请求超时、开流后无明确结果、身份未返回 | “提交结果待确认”，可查看会话、复制原文 | 有身份先查活动回合与历史，无身份允许查看最近会话；不猜测归属、不自动重发。另行提交须提示可能重复 |

**落地步骤**：

1. 在[草稿控制器](../../frontend/src/hooks/workspace/composer/use-composer-draft.ts)区分“发送快照”和“下一条草稿”。按用户、工作区、发起线程和提交标识保存**编辑框原文**，不拿裁剪或命令展开后的提示替代。沿用[普通草稿键](../../frontend/src/lib/composer-draft.ts#L25)；发送快照单独保存在 `sessionStorage`，默认 30 分钟过期，成功核实、主动丢弃、身份切换或过期即清理。只存必要文本和选择引用，不存凭据、授权确认、附件字节或整个请求。存储不可用时保留内存副本并提示刷新风险。
2. 在[提交入口](../../frontend/src/hooks/workspace/use-workspace-agent-chat-turn.ts#L167)同步锁定当次发送，覆盖 `new` 变为临时线程之前的双击窗口。清空输入后记下草稿版本，拒绝时仅在目标和版本均未变化时回填，否则提供“恢复上一条 / 复制”。临时线程升级为会话时同步迁移草稿和[回合注册表](../../frontend/src/hooks/workspace/agent-chat-turn/session-turn-registry.ts)的归属；迟到结果不能清掉新草稿。
3. [路由选择](../../frontend/src/hooks/workspace/use-workspace-thread-selection.ts#L328)与[工作台视图](../../frontend/src/pages/workspace-page/workspace-page-view.tsx#L251)区分加载中、可恢复的本地线程、无记录和服务端深链。失效本地链接显示恢复页或替换为 `/workspace/chats/new` 并说明原因，不能空白或自动选中无关会话。`/workspace/sessions/:id` 保持等待指定会话，不抢跳。

**验收**：复现无效模板，服务端会话数仍为 0；刷新、返回后原文可编辑。未主动重发前聊天 POST 总数为 1，修正后双击发送只新增 1 次，最终仅有 1 个成功回合。另测旧错误体、权限模式校验失败、开流后报错、断网、已有会话重连、等待中输入新草稿、换用户、过期和存储被禁用。

## 4. B：让授权、执行目标和诊断结果可信

### U03　主会话完整提交审批选择

沿[审批控件](../../frontend/src/components/workspace/pending-interaction-bar.tsx#L246) → [工作台类型](../../frontend/src/components/workspace/workspace-shell/types.ts#L168) → [停靠栏](../../frontend/src/components/workspace/workspace-shell/session-interaction-dock.tsx#L73) → [待办处理](../../frontend/src/hooks/workspace/use-pending-interactions.ts#L129)复用同一个带可选第三参数的回调类型。已有[序列化逻辑](../../frontend/src/api/runtime/session-interaction-commands.ts#L63)和[服务端接口](../../backend/internal/api/runtimeapi/session_runtime_handlers.go#L1231)支持这些字段，无须新增端点。

| 用户选择 | `allow` | `remember_scope` | `feedback` |
|---|---|---|---|
| 仅本次批准 | true | 省略 | 非空才传 |
| 本会话 / 本项目批准 | true | `session` / `project` | 非空才传 |
| 拒绝，即使之前勾选记忆 | false | 省略 | 非空才传 |

提交中防双击；失败保留选择和说明。将[按按钮选择直接标记完成](../../frontend/src/hooks/workspace/use-pending-interactions.ts#L156)改为核对[服务端处理结果](../../backend/internal/api/runtimeapi/session_runtime_handlers.go#L1263)。按 `resolved`、`allowed`、`resolution`、`resumed` 区分“未生效”“已拒绝”“已批准，等待继续”等结果，不把“决定已记录”说成“工具已执行”。旧服务端只返回 `ok` 时等待事件或刷新核对。说明反馈的传递范围，不承诺它会强制约束工具参数。

**验收**：从主会话实际点击并检查完整请求体；以允许记忆的无副作用工具验证下次匹配请求、本项目另会话、不同项目和拒绝后行为。覆盖超时重试、审批前回合已取消、刷新后待办恢复；子代理原有审批流程不变。

### U04　非交互命令共享一次目标解析

以[聊天偏好](../../backend/cmd/aicli/commands/chat_preferences.go#L96)和[服务商解析](../../backend/cmd/aicli/commands/provider_context.go#L95)为基础，给 `exec`、`doctor provider` 和其测试子命令传递确定的服务商、用户请求模型、映射后模型与来源。优先级为显式参数 → 明确恢复的会话（适用时）→ 工作区偏好 → `aicli.chat` 偏好 → `providers.default_provider` 与该服务商默认模型。显式指定无效时直接报错，不换服务商；模型别名只映射一次。

**决策**：未指定目标时不再按排序首项猜测。即便只启用一项，若无法确认是用户选择的默认项，也仅推荐该项，提示现有 `--provider`、`--model` 或 `login --set-default`。交互式聊天保留选择器。非交互命令不要求用户进会话运行 `/model`。

**验收**：空配置、仅预置、单项无默认、多项无默认、配置默认、工作区覆盖、显式指定、禁用目标和别名分别比对诊断与执行结果。无明确目标时两者均非零退出且模型请求数为 0；成功时以本地接收端核对实际目标。帮助与迁移说明提示原先依赖隐式首项的脚本补齐选择。

### U05　区分配置写入、列表读取和调用验证

[登录流程](../../backend/cmd/aicli/commands/provider_login.go#L335)保留分协议探测证据，在选择实际目标后、写入前判定验证结果。同步[登录展示](../../backend/cmd/aicli/commands/login.go#L128)、[直接测试](../../backend/cmd/aicli/commands/test.go#L134)和[诊断汇总](../../backend/cmd/aicli/commands/doctor.go#L148)。不要从警告字符串推断成功，也不要以某个备选协议失败否定已验证的目标。

| 证据 | 展示、写入与退出规则 |
|---|---|
| 指定目标实际返回有效模型响应 | 调用已验证；按原流程保存。`--dry-run` 只报告验证结果，不写配置、认证存储和模型卡 |
| 列表 200，目标所有适用调用均 401/403 | 分别提示鉴权失败或权限不足；普通登录及 dry-run 非零，不覆盖可用配置；`test-direct` 不得 PASS |
| 限流、超时、服务错误或无效成功体 | 显示具体原因和下一步；必要调用失败非零，不冒充已验证或误报凭据错误 |
| 仅有列表、已知卡片未探测或主动 `--skip-model-probe` | 标明“调用未验证”，不自动发起额外付费请求。仅保存/列表校验按实际操作结果退出，不能称“调用成功” |

文本和 JSON 共用同一结果，保留既有字段，增量表达是否写入、列表状态、目标验证状态和失败类别。`test` 输出诊断后对 HTTP 或业务错误返回非零；`doctor provider` 先输出完整分项，再以任一已选必测项失败判非零。JSON stdout 只输出一个可解析结果，不重复打印错误对象，不泄露凭据。

**验收**：本地服务按表返回响应，分别检查终端、JSON、真实子进程退出码及写入前后文件。补测一个协议失败而最终目标成功、用户取消和模型明确不存在。更新[将 401 当未知警告的旧断言](../../backend/cmd/aicli/commands/provider_login_probe_test.go#L142)，保留取消不写入的保护。

### U06　默认诊断不执行工具用例

将[两个开关](../../backend/cmd/aicli/commands/doctor.go#L161)默认值设为 `false`。默认保留 `test-direct`、`exec-disable-tools`、`chat-disable-tools` 三条无工具路径，分别验证直连、脚本和聊天；`--include-tool-chat`、`--include-yolo` 各只增加对应一项。执行前说明选中的用例数、实际请求可能因重试增加、费用及执行权限；默认消息改为无需查询环境的固定短答。JSON 模式提示走 stderr。

**验收**：两开关四种组合的计划用例数为 3/4/4/5；无重试、单轮本地服务记录默认三个请求均无工具字段，未调用工具。保留[显式全开矩阵](../../backend/cmd/aicli/commands/doctor_test.go#L13)，同步 `exec` 指引和 `doctor provider --help`。

### U07　明确区分“不暴露工具”和“禁止执行”

在[命令解析](../../backend/cmd/aicli/commands/exec_run.go#L187)保留输入意图，传到[执行循环](../../backend/internal/agent/loop.go#L3010)和[请求投影](../../backend/internal/llm/provider_adapter_request.go#L91)。CLI 显式 `--disable-tools`、默认禁工具的 headless `exec` 与诊断禁工具分支，均不注入工具/技能定义，首包及重试包不带 `tools`、`tool_choice`、`functions` 等协议对应字段，同时禁止本地执行。不得靠收到 400 后重试来补救。

**兼容与验收**：不要全局改变 `MetadataKeyDisableTools`；内部只禁执行时保留冻结定义与缓存前缀，保留[跨协议不变性测试](../../backend/internal/llm/provider_adapter_request_test.go#L328)。本地服务遇工具字段即拒绝，检查完整实收请求，纯文本首包成功；正常工具模式仍有定义、受原权限约束，模式切换不污染同一会话后续请求。更新[执行说明](../aicli/exec.md#L478)。

## 5. C：让新用户不必先发一条占位消息

### U08　先选工作目录，再开始任务

在[侧栏显示条件](../../frontend/src/components/workspace/workspace-sidebar.tsx#L226)中分开“可添加目录”和“已有目录列表”。两个列表都为空时仍提供“添加目录”。新聊天输入区显示“运行时默认目录（未绑定）”或已选项目及可展开的完整路径；[输入菜单](../../frontend/src/lib/composer-menu-groups.ts#L83)复用同一登记弹窗。允许不绑定直接聊天。

登记后选中新目录，不主动发送、不强制建会话。首条文字沿用[首轮请求](../../frontend/src/hooks/workspace/agent-chat-turn/turn-bootstrap.ts#L125)的 `workspace_path`，核对[后端保存的目录](../../backend/internal/api/runtimeapi/handler.go#L2298)。已有绑定不被新聊天的选择覆盖。加载、空数据和失败分开展示；已选目录失效时保留输入并要求重选，不能静默切回默认目录。

**验收**：零目录、零会话、两接口 200，桌面和手机均能从首页登记目录。检查登记前后聊天请求数为 0，首次发送和刷新后目录一致。另测重复登记、路径不可用、服务错误、纯聊天和切换已绑定会话。

### U09　快捷任务只填入，不丢失用户原文

调整[建议卡](../../frontend/src/components/workspace/workspace-shell/new-thread-placeholder.tsx#L47)与宿主回调：空输入按原样填入；非空默认在末尾换行追加，保留已有文本和附件，提供“撤销插入”。记录本次修改前后的草稿版本，后续编辑后不能用陈旧快照覆盖新文字。操作后回焦，绝不自动提交。

**验收**：输入“只分析，不要改代码。”，连续点两张卡，撤销最后一次插入，刷新后原文和第一张卡仍在。验证多行、切会话及新输入后再撤销；期间无聊天请求。

### U10　首条图文复用已有会话命令通道

**选型**：不把 `images` 塞入当前只处理文字的 `/api/agent/chat`。图片上传仍用 `/api/runtime/uploads`，上传成功显示“已上传，待发送”。有文字且所有附件就绪后，点击发送才执行下列步骤：

1. [发送入口](../../frontend/src/hooks/workspace/composer/use-composer-image-submit.ts#L90)先锁定本次草稿、图片引用、目录及选择。已有会话直接复用；无会话则仅调用一次[创建接口](../../frontend/src/api/runtime/sessions.ts#L43)，传用户及已选 `directory_id` 或 `workspace_path`，不造标题和占位消息。服务端把[目录校验](../../backend/internal/api/runtimeapi/handler.go#L3447)前移到创建前，避免无效目录留下空会话。
2. 保存返回的 `session.id`，把同一份草稿、附件和发送锁迁到该会话，跳转规范地址。只有本次创建的会话才初始化用户显式选择的 [Profile](../../frontend/src/api/runtime/profiles/session-switch.ts#L130)、[会话路由](../../frontend/src/api/runtime/session-routing.ts#L173)及[权限模式](../../frontend/src/api/runtime/sessions.ts#L419)，不改全局配置，不跳过权限确认。接口不支持某项显式选择时先提示并阻止发送，不能换模型或扩大权限。
3. 经[会话命令](../../frontend/src/api/runtime/session-prompt.ts#L94)只发一次 `submit_prompt`，携带原文字、已校验的图片引用和本轮 `team_ref`。初始化期间取消则不再发送；开始执行后停止走 U01，不能把本地生成的图片请求 ID 当成服务端回合 ID。

| 异常或响应 | 处理 |
|---|---|
| 建会话失败、响应丢失 | 保留原稿；结果未知先查列表，不盲目再建。已拿到 ID 后初始化失败，只重试失败步骤 |
| 400 图片全被拒绝 | 保留原文、提示重选图片，不降级纯文字，不重复建会话 |
| `202 pending`、网络中断 | [服务端可能仍执行或正等审批](../../backend/internal/api/runtimeapi/session_runtime_handlers.go#L1198)。[命令受理后](../../frontend/src/hooks/workspace/agent-chat-turn/image-prompt-turn.ts#L132)按服务端 `turn_id` 跟踪 actor 的 `state.current_turn_id`，不能只看直连 `active_turn`。结果未知时查询状态和历史，不回滚为“未执行”，不自动重发 |
| 成功或部分图片被跳过 | 以结果、`attached_images` 和 `image_notes` 告知实际使用情况；确认后仅清理本次附件。刷新后若引用已失效，保留文字并提醒重新选择 |

**验收**：全空工作区选目录、输入问题、加 PNG、双击发送，计数为 1 次创建、1 次图文提交、0 次占位聊天。核对模型实际收到图片、预期模型和目录、历史仅有一轮用户提问。覆盖粘贴、拖入、选取、多图部分拒绝、已建会话、断网、202 后完成与 202 后审批。

### U11　按可用高度安排任务卡和输入区

[新聊天主区域](../../frontend/src/components/workspace/workspace-shell/main-section.tsx#L219)给输入区、待办和发送/停止按钮预留真实高度。建议区独立纵向滚动，高度不足时顶部对齐、收起图标和说明；长文本或软键盘弹出时允许折叠建议区，不能让透明卡片留在焦点序列。保留移动端右栏默认关闭。

**验收**：320×568、375×667、390×480、390×844 和桌面 1366×768，分别检查空输入、长文本、有图片和审批状态。四张卡逐一滚入视口，中心命中自身或子元素，真实点击后内容正确、焦点回到输入框。另用手机实测触控、滚动及旋转，检查发送和停止按钮是否容易找到，模拟视口通过不能替代真机结果。

## 6. D：把用户需要判断的信息放在前面

### U12　模型来源与调用验证分开

[协议默认列表](../../backend/internal/llm/provider.go#L1127)经[别名收集](../../backend/internal/bootstrap/manager.go#L513)后会混入目录。保留路由别名，在[模型快照](../../backend/internal/api/runtimeapi/handler.go#L9454)按服务商增加可选 `model_sources` 映射，同步[前端类型](../../frontend/src/types/runtime/chat.ts#L86)及[模型选择](../../frontend/src/hooks/workspace/use-runtime-model-catalog.ts#L168)。旧服务端可以不返回此字段。

- 保留 `models` 和 `model_count` 的既有语义。默认列表优先显示用户配置、映射和有实际发现证据的模型；仅协议预置项折叠为“示例，未验证”，不自动选中。手动输入仍须绑定明确服务商。
- 旧服务端缺字段时标“来源未知”，不根据名字猜来源、切换到其他同名服务商或标“已验证”。不为展示列表自动探测；只有同一服务商、配置和模型有成功调用证据时才能展示验证结果。

**验收**：服务商只声明 `ux-model`，未填 `supported_models` 时默认区只有实际配置的模型，六个示例不混入；显式单项列表、别名重叠、旧响应、无列表权限和已存选择失效均可解释、可纠正。

### U13　一次操作关闭命令错误

[无匹配命令时](../../frontend/src/hooks/workspace/composer/use-composer-menu-keyboard.ts#L153)关闭候选菜单和[遮罩](../../frontend/src/components/workspace/message-composer.tsx#L503)，提示独立保留；按相同输入不立即重开菜单，点击“关闭提示”后焦点返回输入框。菜单是否打开不改变斜杠命令的提交判定。

**验收**：逐键输入 `/nope`，Enter 与 `Ctrl+Enter` 均不发聊天；一次正常点击就能关闭提示，原文仍在。Esc、上下键、Tab、附件二级菜单及恢复普通输入均正常。不用强制点击绕过遮罩。

### U14　右栏先呈现可处理的事项和成果

在[产物面板](../../frontend/src/components/workspace/artifact-panel.tsx#L54)区分用户选中、数据加载中和自动选择。保留本会话仍有效的手选页签；否则依次考虑待决的活动计划、实际文件变更/产物、文件浏览。待审批仍由原待办区呈现。无活动计划不自动显示空计划或决策按钮；运行时 JSON、事件和请求放在可展开的“执行详情”，保持可查。非 Git 目录[探测提示](../../frontend/src/components/workspace/file-browser/scope-header.tsx#L306)改成可继续浏览的说明，真正的读取故障仍显示原因及重试。

**验收**：纯聊天、只有运行记录、有文件变更、活动计划四组分别测试刷新及延迟加载，不因先到的空数据抢切页签。用户能找到执行详情；窄屏不自动打开遮挡对话的抽屉。

### U15　状态、操作与辅助说明同语言

优先将[停止提示](../../frontend/src/lib/thread-state/events.ts#L123)、[证据计数和展开状态](../../frontend/src/components/workspace/message-rich-content.tsx#L305)、[计划空态](../../frontend/src/components/workspace/artifact-panel-plan-surface.tsx#L196)移入工作台现有中英文资源。状态层保留语义和参数，渲染时翻译，不重写历史、模型回复或原始日志。

**验收**：`zh-CN` 与 `en-US` 分别验证停止未确认、重连、附件失败、审批、空计划和证据数量 0/1/多条。核对可见文案、无障碍名称、描述和状态播报，不只查翻译键存在。停止与发送错误文案随 A 批交付，不等到 D 批。

## 7. 验证与交付

### 7.1 改造前基线

| 取证时点 | 范围 | 结果及解释 |
|---|---|---|
| 审查时 | Playwright：聊天、恢复、待办、输入框、目录注册 | 24/28。临时副本适配后单独复测 4 项，3 通过、1 项遮罩缺陷；仓库原用例尚未修复 |
| 编写方案时 | Vitest：会话中断、会话 API、图片命令、草稿、带图提交、续传和停靠栏 | 7 个文件，52/52。包含“无会话拒绝发图”等旧预期，不等于新目标通过 |
| 编写方案时 | Go：CLI 诊断、默认工具开关、登录探测；运行时取消、断流、模型、目录绑定和模板身份校验 | 2 个包，19 个顶层用例全部通过；只验证既有行为，不代表故障修复 |

**新增的 P0 故障复测**：基线源码独立构建，Chrome、`en-US`、1366×768。本地模拟服务，每例重置状态并从 `/workspace/chats/new` 开始。以下是临时浏览器探测结果，**不计入**原 28 项，也不替代真实后端验收。

| 编号 | 注入条件 | 实测行为 | 修复后必须断言 |
|---|---|---|---|
| U01-503 | [延迟流](../../frontend/e2e/mock-server.mjs#L718)收到第 3 段后按 `Ctrl+Enter`，中断返回 503 | 聊天与定向中断各 1 次，ID 匹配；1.5 秒后显示 `Stopped`，未见第 12 段 | 不报已停止；继续接收后续内容，未主动重试不再发送中断 |
| U01-409 | 同样操作，中断返回 409 `VALIDATION_FAILED`，后续 `/runtime` 预置另一回合 | 首次中断目标正确；1.5 秒内未请求该快照，仍显示 `Stopped` | 重新查询快照，不向新回合或空目标投递中断；不能凭 409 宣告旧回合已取消 |
| U02-400 | 聊天 POST 直接返回模板校验错误，旧响应无 `context.field` | 仅 1 次 POST；1.6 秒后原文未回填，刷新临时线程地址 6 秒后输入框数量为 0 | 刷新前后可编辑原文，提示修正而不是断线重连，未主动重发时仍只有 1 次 POST |

以上时间是采样点，不是性能阈值。正式用例等待响应、下一段正文、快照和页面就绪，不用固定休眠。409 探测只说明当时没有查到新快照，不说明新回合被取消。模拟流会随客户端断开而停止写入，服务端继续执行的证据见审查报告第 01 项。

### 7.2 测试改造

1. 单独修复[旧发送按钮选择器和菜单层级](../../frontend/e2e/composer-input.spec.ts#L120)：按现行可访问名称 `Start conversation` 找按钮，先进入“操作”再断言附件。保留 U13 单击关闭的失败复现，不加重复点击或 `force`。
2. [目录用例](../../frontend/e2e/sidebar-directory-register.spec.ts#L237)取创建响应 ID，验证是新会话、URL 一致、刷新仍绑定目录。[模拟服务](../../frontend/e2e/mock-server.mjs#L1978)对目录新建分配独立 ID 并保存归属，普通聊天原有固定种子不变。不得恢复由目录名自动填标题的旧行为。
3. [聊天用例 G8b](../../frontend/e2e/workspace-chat.spec.ts#L351)的模拟成功回执补上原 `turn_id`，再发同回合取消终态；另测只收到回执、终态先到、503、409。[刷新停止 G8c](../../frontend/e2e/workspace-chat.spec.ts#L382)除检查按钮外，核对终态和部分正文。普通流错误须保留告警，不借用用户取消的标记。
4. [恢复用例](../../frontend/e2e/connection-recovery.spec.ts#L98)分别覆盖“未受理”和“已有会话断流”；[待办用例](../../frontend/e2e/pending-interaction.spec.ts#L83)实际填写反馈并勾选范围；[移动布局用例](../../frontend/e2e/page-optimizations.spec.ts#L95)增加短屏可点击性。
5. 随业务改动迁移[带图拒绝及 pending 回滚断言](../../frontend/src/hooks/workspace/composer/use-composer-image-submit.test.tsx#L217)。保留无有效 ID 不直接提交、失败不丢图等保护。[中断测试](../../frontend/src/api/runtime/session-turn-control.test.ts#L125)区分允许忽略失败的旧封装与用户主动停止，后者必须区分失败原因。

### 7.3 验证命令与证据

以下为本次实跑的定向基线命令（各代码块从仓库根目录开始）。实施时同批加入新增用例；定向筛选不能代替发布回归。

```bash
cd frontend
npm test -- src/api/runtime/session-turn-control.test.ts src/api/runtime/sessions.test.ts src/api/runtime/session-prompt.test.ts src/hooks/workspace/composer/use-composer-draft.test.tsx src/hooks/workspace/composer/use-composer-image-submit.test.tsx src/hooks/workspace/use-workspace-live.test.tsx src/components/workspace/workspace-shell/session-interaction-dock.test.tsx
```

```bash
cd backend
go test ./cmd/aicli/commands ./internal/api/runtimeapi -run 'Test(DoctorProviderCasesUseExplicitConfigAndModes|ParseExecOptions_DefaultsDisableToolsForHeadlessSafety|RunProviderLogin_ProbeUnknownAndRejection|AgentChat_EnableReAct_DisableToolsKeepsRequestSurface|NonStreamActiveTurnIsRegisteredAndCancelable|CreateSessionBind|GetRuntimeModels_|ActiveTurnRegistry_BeginReleaseSemantics|GetSessionRuntimeState_ExposesActiveTurn|AgentChat_ResumeOnDisconnect_ContinuesAfterClientAbort|AgentChat_WithoutResumeOnDisconnect_CancelsOnClientAbort|AgentChatErrorStatusMapsCancellation|WriteAgentChatExecutionErrorMarksCancelledTurn|AvailableTeamDirectoryForAgentChatUsesTrustedWorkspaceIdentity)' -count=1 -v
```

**实施后必跑**：以下命令从含本次修改的**独立副本**根目录开始，避免覆盖正在使用的 `frontend/dist`。浏览器测试按[项目配置](../../frontend/playwright.config.ts#L65)使用本机 Chrome、单个 worker 和独立端口，必须先构建前端。全量运行包含新增的 `turn-control`、`new-thread-directory`，不再只筛选原有 6 个文件。

```bash
cd frontend
NODE_OPTIONS=--max-old-space-size=4096 npm run build
NODE_OPTIONS=--max-old-space-size=4096 npm run lint
npm test -- --maxWorkers=3
npm run test:e2e
```

```bash
cd backend
GOMAXPROCS=4 go test -p 1 -timeout 15m -count=1 -v ./cmd/aicli/commands ./internal/api/runtimeapi ./internal/agent ./internal/llm ./internal/bootstrap
```

**真实链路复核**：独立临时用户目录、工作区、配置和端口，使用本次构建的 CLI、运行时与 Web，模型仅连接本地可控服务。分别返回延迟流、401、429、超时以及拒绝工具字段的 400。模拟运行时验证交互，真实运行时核对状态、历史和审批效果，CLI 用实际子进程验证退出码。不要连接日常运行实例或真实模型账号。

Windows Bash 复测示例（独立副本已构建 Web；二进制另放临时目录）：

```bash
bin=$(mktemp -d) &&
(cd backend && go build -o "$bin/aicli.exe" ./cmd/aicli &&
  go build -o "$bin/runtime-server.exe" ./cmd/runtime-server) &&
(cd frontend && node e2e/usability-smoke.mjs "$bin" dist)
```

每个改动记录：编号、提交、命令、通过/失败数、关键页面或请求证据、遗留风险。证据仅保留脱敏后的 ID、状态、次数和必要字段，不能记录凭据、完整用户提示或附件。原有失败单列对照；新增失败、跳过关键场景或真机未测均不能标为对应项验收通过。

### 7.4 本次实施记录（2026-12-30）

审查基线 `2b33d795`；复核对象为 `5df72b25` 上的未提交工作区，不是已发布版本。`frontend/.artifacts/usability-jsm8ac` 是本次隔离构建目录，未替换原 `frontend/dist`。[联合验证脚本](../../frontend/e2e/usability-smoke.mjs)启动真实 `aicli`、`runtime-server` 和 Chrome，模型响应由本地服务控制；临时用户、项目、配置和端口与日常运行实例隔离。

| 编号 | 实测证据 | 结论 |
|---|---|---|
| U01 | [双语 503/409](../../frontend/e2e/turn-control.spec.ts) 核对目标与请求数。真实流拦截中断为 503 后，8.5 秒追加正文在页面和历史均可见；正常取消后空闲。首段前连续停止，拒绝发 0 次中断、受理仅 1 次。 | 通过 |
| U02 | 真实无效模板 400 后会话数不增，刷新仍可编辑；成功执行后丢掉整个响应，刷新和恢复只回填文字，历史仍仅一轮。[断流恢复](../../frontend/e2e/connection-recovery.spec.ts)保留部分正文和错误，不重发。 | 通过 |
| U03 | 7 轮文字工具请求对照服务端决定、反馈和临时标记文件：项目记忆跨会话但不跨项目，会话记忆不跨会话；单次批准不续用，拒绝不写文件。另见 U10 图文审批。 | 通过 |
| U04 | 单服务商无默认时 `doctor provider`、`exec` 分别退出 1、2，模型请求均为 0；设置默认后两者命中同一模型。[诊断与非交互启动对照](../../backend/cmd/aicli/commands/provider_context_test.go) 11 例覆盖空配置、无模型、单项和多项无默认、偏好优先级、切换服务商、别名只映射一次、禁用及未知服务商。 | 通过 |
| U05 | 列表 200 不掩盖调用 401/403/429/503，失败不改配置；跳过探测和验证成功的 dry-run 均未写入，文本与 JSON 区分调用状态。`test` 限流、超时均非零退出。 | 通过 |
| U06 | [四种开关组合](../../backend/cmd/aicli/commands/doctor_test.go)为 3/4/4/5 项；默认实际 3 次无工具请求。401 时文本与 JSON 各报告 3 项失败并非零退出。 | 通过 |
| U07 | 接收端遇工具字段即拒绝；默认 `exec` 首次请求即成功，诊断三条路径均无工具字段。[四协议请求体测试](../../backend/internal/llm/provider_adapter_request_test.go)对 OpenAI、Codex、Anthropic、Gemini 连续构造两次纯文本请求，检查工具定义、选择及并行选项均缺席；切回工具模式仍有原定义。仅禁止执行时仍保留冻结前缀。 | 通过 |
| U08 | 空列表登记目录不建会话、不发送；首图、刷新、继续对话的会话 ID 与绑定目录一致。[目录回归](../../frontend/e2e/new-thread-directory.spec.ts)覆盖延迟列表和失效选择，保留原稿并阻止误发。 | 通过 |
| U09 | 5 种视口逐一点击 4 张卡，撤销最后一次后刷新保留原文及首次插入；带附件的中文多行草稿用 Enter/空格插入，撤销保留缩进，继续编辑后旧撤销失效，无自动发送。 | 浏览器通过 |
| U10 | 真实首图 202 后按 actor 回合核对终态，模型仅收到 1 次带图请求，模拟旋转刷新可继续；创建回执丢失不重复建会话。另测双击仅 1 次创建、1 次 `submit_prompt`、0 次占位聊天；待审批刷新后仍向 `state.current_turn_id` 发 1 次中断，503 不误报已停止，批准 1 次后同一回合完成。 | 通过 |
| U11 | 复现 320×568 带图插入后发送按钮被裁 6 px，375×667 长图文输入区溢出 137 px。修正缩短草稿时的高度测量与窄屏上限；320×568、375×667、390×480、390×844 长图文输入框和发送按钮均完整可见，另测 390×480 触控审批。 | **模拟通过，待真机** |
| U12 | 真实目录 1 个配置模型、6 个折叠示例；移除 `model_sources` 模拟旧响应后显示来源未知，打开菜单无模型调用。 | 通过 |
| U13 | [输入菜单](../../frontend/e2e/composer-input.spec.ts)逐键输入未知命令，Enter 和 Ctrl+Enter 均不发聊天，遮罩消失，单击关闭后原文、焦点保留。 | 通过 |
| U14 | [右栏回归](../../frontend/src/components/workspace/artifact-panel.test.tsx)覆盖运行记录、延迟产物与计划、手选文件页。计划加载中不报空，确认无计划后不提供决策；非 Git 目录可浏览。 | 通过 |
| U15 | 两种语言检查停止、重连、附件上传失败、审批、计划空态及状态标签；[证据组件](../../frontend/src/components/workspace/message-rich-content.test.tsx)验证 0 条隐藏、1/2 条展开与折叠的可见计数及读屏描述一致。 | 通过 |

**回归汇总**（重复运行不累加；模拟服务、真实运行时与真机分开统计）：

| 检查 | 结果 |
|---|---|
| 隔离构建与 Vitest | 拆分后 `npm run build` 通过；`npm test -- --maxWorkers=3` 489 个文件，3903/3903 通过。模型编辑器与挂起事件定向 94/94 通过，未重复计入。 |
| 浏览器 E2E | 隔离构建、模拟服务、Chrome 单 worker、无重试，`npm run test:e2e` 164/164 通过。[G6](../../frontend/e2e/workspace-chat.spec.ts#L312) 之前因模拟流先结束而找不到状态条，改为读完 `aria-live` 再放行回复；定向 3/3，拆分前后两次全量均通过。 |
| 真实运行时联合验证 | 用新编译的 CLI、服务端及拆分后的 Web 运行 `node e2e/usability-smoke.mjs` 通过；17 次顶层 CLI 子进程调用，8 轮审批场景（含记忆复用和首图），均使用本地模拟模型。 |
| Go 定向 | U04/U07 两个包共 4 个顶层测试通过：11 个目标选择场景，4 种协议各验证纯文本、仅禁执行和冻结定义顺序。 |
| Go 5 包回归 | 同一次隔离用户目录串行运行退出 0，顶层测试 **6650 通过、10 跳过、0 失败**。通过数：`commands` 4130、`runtimeapi` 1115、`agent` 840、`llm` 542、`bootstrap` 23。跳过均在 `commands`：辅助进程 1、可选在线场景 5、长跑 1、外部回放/采样/转储 3。 |
| 静态检查 | 默认约 2 GiB 堆的 ESLint 曾内存不足；`NODE_OPTIONS=--max-old-space-size=4096 npm run lint` 退出 0。ESLint 通过；国际化 1195、备份 1916、行数 1779、消息样式 45 个文件，均为 0 违规。 |

**Go 波动记录**：首次并行回归 6649 通过、10 跳过、1 失败（`TestSpike3ColdBackfillAndVirtualPagerMeasurement`）。定向 3 次冷页回填 p95 分别为 17.20、575.91、77.82 ms，后两次超出 50 ms。第一轮串行回归该项为 16.76 ms，但 `runtimeapi` 触及 15 分钟超时，`TestHeaderGuardExhaustionIsExplicitNotSilent` 失败，后者定向 10/10 通过。最终串行回归冷页 p95 为 8.69 ms，`runtimeapi` 用时 154.429 秒。未放宽阈值或跳过失败项；此前超时与偶发失败根因未确定，若再现需保留失败断言及超时栈。

**行数门禁**：拆分前 4 个文件均与审查基线 `2b33d795` 一致，曾导致 lint 退出 1。保留原有导出和测试，不改 500 非空行阈值、不加豁免。

| 原文件 | 拆分前 → 后（非空行） | 提取内容（非空行） |
|---|---:|---|
| [provider-model-detail-panel.tsx](../../frontend/src/components/workspace/settings/runtime-provider-domain-editor/provider-model-detail-panel.tsx) | 738 → 400 | 传输字段 207、压缩字段 169 |
| [model-capability-draft.ts](../../frontend/src/components/workspace/settings/runtime-provider-domain-editor/model-capability-draft.ts) | 665 → 325 | 草稿类型、字段读取和校验 352 |
| [parked-turn/events.ts](../../frontend/src/lib/parked-turn/events.ts) | 587 → 495 | 事件载荷读取 100 |
| [model-capability-draft.test.ts](../../frontend/src/components/workspace/settings/runtime-provider-domain-editor/model-capability-draft.test.ts) | 524 → 440 | 草稿合并测试 91 |

### 7.5 统一设置面板（2026-12-30 增量）

**目标**：不用判断一项设置属于前端还是后端。用户从当前会话打开一个大面板，能找到要改的项、辨认保存范围，退出后继续原任务。

| 场景 | 实现与验收依据 |
|---|---|
| 找到设置 | [六组菜单](../../frontend/src/components/workspace/settings/settings-sections.ts)共 32 项，支持旧入口名、常用词和分组搜索。桌面左侧导航、右侧内容分别滚动；窄屏全屏切换菜单与内容。 |
| 切换与返回 | [设置窗口](../../frontend/src/components/workspace/settings/settings-dialog.tsx)切换分区时定位新标题、内容回到开头；收起菜单保留搜索词，选中结果清空搜索。转屏时保留正在操作的一侧。旧地址通过[路由映射](../../frontend/src/lib/workspace-route.ts)定位同一面板。 |
| 保存与取消 | 即时偏好、文件草稿、联网搜索和独立提交的操作分开处理。文件与搜索草稿跨分区保留；关闭和后退可取消。任务保留所选页签，连接器子窗口逐层返回；关闭设置恢复原会话、聊天草稿和入口焦点。 |
| 读清长内容 | [中英文回归](../../frontend/e2e/unified-settings.spec.ts)检查 320×568 下的字体卡片边界、Shell 长路径、“脚本传递”说明和选中后的焦点。卡片和路径允许换行，选项短名与说明分开排版。 |

**验证结果**（在 `frontend` 下执行，不与 §7.4 的历史结果相加）：

| 检查 | 结果 |
|---|---|
| 构建与单元测试 | `npm run build` 通过；`npm test -- --maxWorkers=3 --reporter=dot --silent=passed-only` 通过 **489 个文件、3908/3908**，耗时 415.67 秒。 |
| 静态检查 | `NODE_OPTIONS=--max-old-space-size=4096 npm run lint` 退出 0。ESLint 通过；国际化、备份残留、行数和消息样式分别扫描 1196、1918、1780、45 个文件，均为 0 违规。 |
| 浏览器回归 | **39/39** 通过，覆盖统一设置、SPA 跳转、页面交互、Profiles 编辑与生命周期、技能市场。新增桌面全菜单用例：1440×900 下弹窗宽高均超过视口的 80%，左侧菜单与右侧内容并排，逐项核对选中项、标题和焦点。 |
| Tabbit 隔离预览 | 中文界面在 1482×766 桌面、375×667 和 320×568 模拟视口分别切换全部 32 项。选中项与标题一致，焦点落到标题，内容区回到顶部，横向溢出均为 **0 px**。关闭后回到原聊天，草稿与入口焦点保留。 |

桌面实测菜单宽约 256 px、内容区宽约 1179 px；320 px 下 `stdin` 和 `argv` 的说明可完整阅读。以上验证不代表所有配置均已提交测试，也不代替[手机真机体验 S01–S08](./u11-browser-test-prompts.md)。

## 8. 发布与回退清单

**结论：暂不发布。** 仍缺统一设置和 U11 短屏的手机浏览器体验记录。勾选表示对应验收证据已就绪，不表示已部署。

- [x] **A（U01–U02）**：已核对自然完成、取消、失败、结果未知；模拟故障与真实运行时均未误停新回合或自动重发。若误停、重复执行或原稿丢失，立即阻断；保留恢复记录读取能力，必要时只停止本地接收并提示查状态。
- [x] **B（U03–U07）**：审批范围、反馈、文本与 JSON 报告、退出码已核对。发布说明：无默认时不猜测服务商；`doctor provider` 默认三项无工具调用，任一失败非零退出；`test` 调用失败也非零退出。见[脚本迁移](../aicli/exec.md)和[诊断选项](../aicli/faq.md#9-doctor-相关怎么用)。若审批异常，限制为明确的单次决定，不补记授权；若目标或工具异常，阻止该路径，不静默切换。
- [ ] **C（U08–U11）**：零目录登记、快捷卡撤销、首条图文、刷新及继续会话已通过；U11 缺真机记录。若自动建会话回归，上传前说明限制并提供显式创建入口，保留已建会话和草稿，不以降级代替验收。
- [x] **D（U12–U15）**：新旧模型目录响应、中英文、键盘和模拟窄屏已核对。先发布兼容服务端，再发前端；回退展示时保留旧字段、用户选择和原始执行记录。
- [x] **文档**：第 7.4 节逐项列出证据；已更新[用户帮助与限制](../user-guide/README.md#52-会话管理)、[首次配置](../aicli/quickstart.md)。
- [x] **自动化门禁**：已拆分 4 个基线超长文件；lint、隔离构建、Vitest、全量 E2E、真实运行时联合验证和 Go 5 包回归通过。跳过项和前序波动见第 7.4 节。

- [ ] **统一设置（S01–S08）**：见 §7.5 和[使用指南](../user-guide/README.md#统一设置面板)。若误关多层窗口、丢草稿或主要操作不可达，阻断发布，修复后复测原路径及旧入口。

**真机补验**（尚未执行）：复制[浏览器测试提示词和反馈单](./u11-browser-test-prompts.md)，在隔离环境操作。本轮关注操作路径、布局、焦点落点和返回逻辑，不评估键盘或输入法。

1. 先走 S01–S08，不发送、不保存、不执行任务。记录第一反应、实际路径、误点及每次返回的落点。分别记录桌面、模拟视口和真机结果。
2. U11 另做 M01–M07、M12：长图文滚动、撤销、缩回、旋转和从设置返回原稿。仅在获准且具备相应条件时做 M08–M11；未触发的场景不记通过。
