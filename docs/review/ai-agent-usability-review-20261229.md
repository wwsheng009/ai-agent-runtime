# AI Agent 易用性审查：从第一次配置到任务恢复

2026-12-29 · 基线 `2b33d795` · Windows / Chrome（中文界面）· 只审查，未修改业务逻辑。

**建议先修两个问题：用户点停止后，能不能确定 Agent 真停了；首次发送失败后，能不能找回输入并继续。** 这两条路径里，用户根据页面信息采取下一步行动，可能与服务端的实际状态相反。优先级高于新增面板、命令或快捷入口。

## 审查结论与建议顺序

共 15 项发现（P0 两项、P1 九项、P2 四项）。正常的文字问答、回看历史和已有会话断流恢复有可用基础。主要困难出现在用户第一次配置、准备任务和处理异常时：界面给出的承诺与实际执行结果有差距。

| 顺序 | 用户需要回答的问题 | 先做什么 | 对应问题 |
|---|---|---|---|
| 发布前 | 任务还在运行吗？刚才的内容还在吗？ | 按回合确认停止结果；区分未受理、已受理和未知，保留可恢复的输入 | 01–02 |
| 紧接着 | 我同意了什么？任务会发给谁？ | 透传审批选择；统一 CLI 目标与鉴权结论，让诊断、禁工具模式符合用户选择 | 03–07 |
| 首次使用 | 我能选好项目，带着要求和截图直接开工吗？ | 保留目录入口与原文，解决首图阻塞和小屏遮挡 | 08–11 |
| 日常使用 | 哪个模型能用？哪里看结果？还要做什么？ | 标注模型来源，修复遮罩，优先展示实际产物，统一提示语言 | 12–15 |

## 走查范围与判断依据

- **正常路径**：用独立用户目录、临时工作区和端口运行本次构建的 `aicli`、`runtime-server` 和前端。通过本机模拟模型返回固定的流式回复。文字首发成功，服务端创建 1 个会话，刷新后可从会话地址恢复问答。该结果验证产品流程，不评价模型质量。
- **异常路径**：真实后端处理无效模板引用、附件上传、会话状态和历史；单独拦截浏览器的停止请求返回 503。审批用模拟运行时事件，检查浏览器实际提交的 JSON。CLI 的 401 和不支持工具的 400 由本地模型服务返回，直接记录该服务收到的请求。未使用真实模型账户。
- **布局**：Chrome 视口及元素命中测试，不等同于手机真机、软键盘或读屏器验收。未对真实用户做访谈；下列优先级基于后果和可恢复性，不是发生率统计。
- **分级**：P0 = 任务控制失真或首发失败后无法恢复，建议发布前解决；P1 = 阻断常用路径或操作承诺不兑现；P2 = 有替代路径但增加成本。每项的“验收”均为建议的修复目标，不是已通过的测试。

## P0：先保证任务可控、输入可恢复

### 01　停止请求失败，界面却已结束任务

**复现**：模型先输出一句话，8.5 秒后补一句。前端首发带 `resume_on_disconnect: true`。收到首段后用 `Ctrl+Enter` 停止，让 `POST …/runtime/commands` 的 `interrupt` 返回 503。

| 观察点 | 页面 | 同一 `turn_id` 的后端状态 |
|---|---|---|
| 停止前 | 流式输出中 | `active_turn` 存在，`detached: true` |
| 停止后约 0.5 秒、2.3 秒 | 主标记“已停止”，按钮恢复“发送”；英文副文案提到本地停止 | 两次查询仍为活动回合 |
| 约 9.5 秒 | 仍显示已停止及部分文本 | 回合自然结束，`history` 包含延时追加的内容 |

这证明本地停止接收不等于服务端停止。本次只生成文字，**没有证据表明停止后执行了工具或写入了文件**。

**定位**：[停止入口](../../frontend/src/hooks/workspace/stop-responding.ts#L14) 不等回执便中止本地流；[请求封装](../../frontend/src/api/runtime/session-turn-control.ts#L94) 把失败转为 `null`；[流收尾](../../frontend/src/hooks/workspace/use-workspace-agent-chat-turn.ts#L421) 将本地中止记为停止。

**建议与验收**：允许立即停止本地展示，但先显示“正在停止”。503、超时或未收到回执时显示“已停止接收，任务可能仍在运行”，可重试停止、查看最新进度。按原回合 ID 核对状态及历史；自然完成显示完成，确认取消才显示已停止。补测 409 换回合、重复点击、刷新和侧栏停止，不能误停下一轮。

### 02　首次发送被拒，点“重试”无效，刷新后空白

**复现**：在新聊天输入任务，确认本地草稿已保存。测试时将首个 `/api/agent/chat` 请求的 `team_ref` 改成不存在的模板，真实后端返回 400 `VALIDATION_FAILED`，未创建会话。页面显示“连接中断”，原文暂时留在消息气泡内，但输入框、草稿存储已空。点顶栏“重试”后聊天 POST 总数仍为 1，未产生新的 API 请求。刷新 `/workspace/chats/thread-…` 后等待 6 秒，页面根节点仍无子元素；回首页能打开新聊天，但原文不在。

**定位**：[提交时先清空并跳本地路由](../../frontend/src/hooks/workspace/use-workspace-agent-chat-turn.ts#L321)；[重试只重连及探活历史](../../frontend/src/pages/workspace-page/use-workspace-page-runtime.ts#L81)；[无选中线程时页面返回空](../../frontend/src/pages/workspace-page/workspace-page-view.tsx#L128)。

**建议与验收**：区分三种情况。明确未受理时，保留可编辑原稿，指出要修正的字段，提供“修改后发送”；已受理但断流时显示“重新连接”，不重复执行；是否受理未知时先核对原回合。未落库的本地链接刷新后回到可编辑草稿或明确的恢复页。验证刷新、返回、连续点击，且失败恢复不覆盖用户刚输入的新内容。

## P1：让用户的选择真正生效

### 03　主会话审批只传了同意或拒绝，没传用户补充的条件

在主会话模拟 `approval_requested`，勾选“记住此授权 → 仅本会话”，输入“只运行单元测试”并批准；另一次填写“仅检查命名，不要运行测试”再拒绝。捕获的两个请求分别只有：

```jsonl
{"type":"approve_tool","request_id":"approve","allow":true}
{"type":"approve_tool","request_id":"deny","allow":false}
```

批准缺 `remember_scope`，两次均缺 `feedback`。**拒绝不应记忆授权，批准或拒绝本身没有颠倒。** 这是主会话界面转发问题，不推及所有客户端。

**定位**：[控件传出第三个参数](../../frontend/src/components/workspace/pending-interaction-bar.tsx#L246)，[工作台类型](../../frontend/src/components/workspace/workspace-shell/types.ts#L168) 和 [停靠栏转发](../../frontend/src/components/workspace/workspace-shell/session-interaction-dock.tsx#L73) 只保留两个。[发送层](../../frontend/src/api/runtime/session-interaction-commands.ts#L63) 与 [服务端](../../backend/internal/api/runtimeapi/session_runtime_handlers.go#L1241) 已支持两字段。

**建议与验收**：透传既有选项，不新增协议。对仅本次、会话、项目、拒绝分别断言请求内容；有说明则带反馈，拒绝不带记忆范围。再验证下一次匹配请求和跨会话行为；说明文案区分“转达给模型”与“强制执行限制”。

### 04　新用户按指引先诊断再执行，得到两个不同的默认服务商结论

空用户目录下 `doctor provider` 报未指定默认服务商；`exec` 却选了预置的 `opencode.ai`，提示无默认模型、建议在会话内用 `/model`，随后尝试连接。测试代理已阻断该外部连接。另用启用了本地服务商、未设默认值的配置，诊断仍报错，`exec` 则实际请求了本地服务。

**定位**：[诊断直接读默认值](../../backend/cmd/aicli/commands/provider_context.go#L101)；[`exec` 复用聊天初始化](../../backend/cmd/aicli/commands/exec_run.go#L293)，[偏好解析](../../backend/cmd/aicli/commands/chat_preferences.go#L126) 最终会选排序首项。

**建议与验收**：共享无交互模式的服务商和模型解析，显示选择来源。没有明确目标时先给出配置指引，不向未选择的预置站点发送任务。空配置、单项、多项、工作区偏好和显式指定五类用例中，诊断与执行目标一致；`exec` 不要求用户进入会话纠错。

### 05　模型列表能读取，被误解为登录成功、可以执行任务

本地 `/v1/models` 返回 200，所有补全探测返回 401。普通 `login` 和 `--dry-run` 都以 0 退出，先打印“Provider 登录成功”，下方才显示 `unknown` 和探测警告。显式配置默认服务商后，同样的 401 下，`doctor provider` 把 `test-direct` 标为 `[PASS]`，另四项 `[FAIL]`，整体仍退出 0。用户和依赖退出码的脚本都可能继续执行。

**定位**：[登录标题与警告](../../backend/cmd/aicli/commands/login.go#L136)；[直接测试把 HTTP 状态作为结果数据](../../backend/cmd/aicli/commands/test.go#L134)；[诊断按子进程退出状态标 PASS](../../backend/cmd/aicli/commands/doctor.go#L319)，[输出报告后返回](../../backend/cmd/aicli/commands/doctor.go#L148)。

**建议与验收**：分别报告“配置是否写入 / 模型列表是否可读 / 指定模型能否调用”。401 明示鉴权失败和核对入口；跳过验证、限流、超时不冒充通过。必要调用全部失败时诊断非零退出，终端和 JSON 一致。保留“只保存配置”能力，区分未验证和已验证。

### 06　命令帮助称“连通性检查”，实际默认包含允许工具调用的用例

[`exec` 帮助](../../backend/cmd/aicli/commands/exec.go#L23) 推荐 `doctor provider`。本地服务实收 5 次调用，其中 2 次 `tool_choice: auto`；[默认开关](../../backend/cmd/aicli/commands/doctor.go#L161) 和 [用例组装](../../backend/cmd/aicli/commands/doctor.go#L288) 包含 `chat-with-tools` 和 `exec-yolo`。这不是单次轻量探测；本次模拟服务未要求执行任何工具。

**建议与验收**：首次诊断默认只做必要的无工具测试，完整矩阵复用已有显式开关；启用前提示请求次数、可能费用和执行范围。用本机接收端断言默认不包含允许工具执行的请求。

### 07　用户要求“纯文本”，仍无法接入不接受工具字段的模型

本地服务仅在收到非空 `tools` 时返回 400，普通文本请求成功。对照项 `test-direct` 通过。`exec --disable-tools` 与诊断中的两项禁工具用例均失败，这三个失败请求都带有 40 个工具定义和 `tool_choice: none`。**这是协议兼容问题，不能据此断定工具被执行。**

**定位**：[参数说明](../../backend/cmd/aicli/commands/exec_common_flags.go#L57) 和 [使用示例](../aicli/exec.md#L478) 承诺不暴露工具；[执行循环](../../backend/internal/agent/loop.go#L3010) 为复用缓存保留定义。

**建议与验收**：显式要求不暴露工具时，发送真正的纯文本请求；与内部“保留定义但禁止执行”区分。向拒绝工具相关字段的模拟服务发送，断言首次请求不带工具相关字段、正常得到答复，普通工具模式仍可用。

### 08　新用户想先选项目，却要先聊一次才看到“添加目录”

在 1366×768 的全新工作区，`sessions` 和 `workspace-directories` 均返回 200、数量均为 0。等加载完成，“添加目录”按钮数为 0。打开“输入菜单 → 工作区”，只能看到“不选择工作区 / 使用运行时默认目录”和“暂无已注册工作区”。此时首页已经提供“分析项目”“实现需求”，右栏显示 `runtime cwd`。发送第一条文字，聊天请求未指定目录，生成一个“未绑定目录”会话，按钮数才变成 1。用户还没选项目就得决定是否执行任务。

**定位**：[侧栏显示条件](../../frontend/src/components/workspace/workspace-sidebar.tsx#L226) 将空集合视为不需要目录区，[段头的添加按钮](../../frontend/src/components/workspace/workspace-sidebar/directories-section.tsx#L223) 随之隐藏。[输入菜单的目录选项](../../frontend/src/lib/composer-menu-groups.ts#L83) 只有清除和已有目录，不负责登记。

**建议与验收**：空状态保留“选择项目 / 添加目录”，复用已有登记流程。输入区直示本次工作的实际目录或明确“未绑定”，支持只聊天。以两个列表都为空、接口成功为前提，不先发消息即可添加并选择目录；首次发送后检查会话绑定路径，刷新仍一致。

### 09　点击“审查代码”会覆盖已经写好的限制条件

先输入“只分析，不要改代码。”，再点“审查代码”。输入框及本地新聊天草稿均变成整段预设文本，原限制消失。另用逐键输入 `Audit only. Do not write files.` 复测，按 `Ctrl+Z` 和刷新都没有找回原文。卡片不会直接发送，但用户按原计划继续提交时，任务内容已经改变。

**定位**：[建议卡点击直接替换整个草稿](../../frontend/src/components/workspace/workspace-shell/new-thread-placeholder.tsx#L47)。

**建议与验收**：空草稿一键填入；非空时默认保留原文并插入模板，或先让用户选“追加 / 替换”。替换可撤销。覆盖中文、多行、连续点两张卡、撤销和刷新；确认用户原始约束仍在，且不自动提交。

### 10　首条消息带截图，上传成功后才知道不能发送

新聊天输入“请解释截图中的错误。”，经文件输入控件选择 40×40 PNG。`/api/runtime/uploads` 返回 200，页面提示“1 个附件已上传，将随消息发送”。按 `Ctrl+Enter` 后却提示“新会话需先发送一条文字消息创建会话”，先前的成功提示仍在。**文字和图片仍在输入区，未发聊天请求，会话数为 0**。保持图片、只改文字再次发送，仍被拦截。

**定位**：[附件就绪提示](../../frontend/src/components/workspace/composer-status-row.tsx#L77) 与 [提交按钮可用条件](../../frontend/src/components/workspace/message-composer.tsx#L97) 未考虑会话是否存在；[图片发送](../../frontend/src/hooks/workspace/composer/use-composer-image-submit.ts#L90) 要求已持久化会话。

**建议与验收**：首选用户点发送时创建并绑定会话，再发送原文与附件，不产生额外的占位提问。若暂不支持，在选图前说明限制并提供“先创建会话”，不要上传后承诺能发。选取、粘贴、拖入均验证；首次提交只执行一次，建会话或发送失败可原样恢复。

### 11　小屏新聊天页最后一张任务卡被输入框盖住

| Chrome 视口（CSS px） | 实测 |
|---|---|
| 390×844 | 四张卡中心均命中卡片；“制定计划”底边 y=546，输入框从 566 开始 |
| 375×667 | “制定计划”占 y≈349–437，输入框占 349–461。卡片中轴上 10%、50%、90% 三处均命中 `TEXTAREA`，Playwright 试点击超时 |
| 320×568 | 标题在视口上方，“制定计划”中心未命中卡片 |
| 390×480 | 模拟可视高度进一步缩小，“审查代码”和“制定计划”中心均未命中 |

375×667 下实际输入文字、点击“开始对话”并获取回复成功。问题是**快捷任务不可达**，并非手机无法对话。

**定位**：[外层隐藏溢出](../../frontend/src/components/workspace/workspace-shell/main-section.tsx#L219)，[建议区与输入区布局](../../frontend/src/components/workspace/workspace-shell/main-section.tsx#L300) 在小高度下压缩建议区；[四张单列卡片](../../frontend/src/components/workspace/workspace-shell/new-thread-placeholder.tsx#L39) 仍各有最小高度。

**建议与验收**：优先保证输入框、发送和停止可用；建议区单独滚动，小高度下收起说明并取消垂直居中。以上尺寸逐张滚入视口再真实点击，确认填入对应任务；另用真机验证软键盘弹出、收起及长文本状态。

## P2：减少选错、重复点击和无关信息

### 12　模型选择器没有区分预置名称与当前服务商提供的模型

本机 OpenAI 兼容服务的模型列表只声明 `ux-model`。配置默认模型为它，不写 `supported_models` 时，`GET /api/runtime/models` 中 **`local-ux` 这一项**的 `model_count` 为 7。界面里 `gpt-4o`、`o1` 等六项和默认模型均可选，没有来源说明。对照组显式设 `supported_models: ["ux-model"]`，同一服务商变为 1 项。这里比较的是该服务商的列表，不是全局总数，也未认定六个模型一定调用失败。

**定位**：[协议预置列表](../../backend/internal/llm/provider.go#L1127) 与 [模型别名收集](../../backend/internal/bootstrap/manager.go#L513)。

**建议与验收**：默认展示配置和服务商报告的模型；如需保留预置项，单列为“示例，未验证”。允许手填模型名；只有真实调用验证过的标为可调用。以上两种配置、无法列模型及只有自定义别名时，用户均可看出选择依据。

### 13　未知命令的“关闭提示”要点两次

中文界面逐键输入 `/nope`，按 Enter，看到“关闭提示”。按钮中心 `elementFromPoint` 命中菜单遮罩，按 `Ctrl+Enter` 后仍然如此。用鼠标在按钮中心第一次点击，只关闭菜单，第二次才关闭提示。原文保留，未发出聊天请求，改回普通文字后发送按钮可用。没有误执行命令。

**定位**：[无候选时设置提示](../../frontend/src/hooks/workspace/composer/use-composer-menu-keyboard.ts#L153)，[关闭按钮](../../frontend/src/components/workspace/message-composer.tsx#L278) 被 [全屏遮罩](../../frontend/src/components/workspace/message-composer.tsx#L503) 拦截。

**建议与验收**：报错时收起无候选菜单，或让提示与菜单位于同一交互层。一次点击关闭提示并将焦点还给输入框，保留原文；按 Esc、回车或组合键均不能把无效命令当普通任务发送。

### 14　普通问答的右栏先展示运行记录，刷新后却打开空计划

桌面端，在非 Git 临时目录里只发文字，模拟模型只回文字、没有产出文件。初始右栏为“文件”，含 `fatal: not a git repository`；收到回答后选中“条目 7”，列出会话历史、SSE 响应等 JSON。刷新同一会话，聊天内容仍在，右栏却选中“计划”，显示 `INACTIVE`、无内容和不可用的决策控件。用户需要自行判断这些是否是任务结果、是否还要审批。

**定位**：[默认页签和自动切换](../../frontend/src/components/workspace/artifact-panel.tsx#L54) 在已有会话、条目未到达时先选计划；[计划空态](../../frontend/src/components/workspace/artifact-panel-plan-surface.tsx#L196)；[目录探测原始错误](../../frontend/src/components/workspace/file-browser/scope-header.tsx#L306)。

**建议与验收**：没有活动计划就不自动打开计划。默认保留用户选择；无选择时优先显示待处理事项和实际文件，纯运行记录放在可展开的“执行详情”。非 Git 目录提示“当前目录未使用 Git，仍可浏览文件”，原始输出可按需展开。验证纯聊天、生成文件、活动计划三类会话在刷新前后的页签、待办和产物一致。

### 15　中文界面的关键状态仍需要读英文

实测“已停止”后的限定词 `locally` 只出现在英文说明里；“相关证据”下显示 `5 related evidence items hidden`，辅助说明也为英文；刷新后计划空态是 `No plan content is available for this session.`。这些都是产品产生的提示，不是模型原文。

**定位**：[本地停止说明](../../frontend/src/lib/thread-state/events.ts#L123)、[证据数量和展开状态](../../frontend/src/components/workspace/message-rich-content.tsx#L305)、[空计划](../../frontend/src/components/workspace/artifact-panel-plan-surface.tsx#L198)。

**建议与验收**：优先将决定下一步行动的状态、原因与操作一起本地化，包括无障碍名称和描述。中英文各验一次：仅看主提示就能判断是否停下、是否要操作；证据计数、展开与折叠状态一致。原始日志、命令名与模型输出保持原样。第 01 项不能只靠翻译解决。

## 测试结果：哪些是产品问题，哪些是测试过时

在隔离构建产物上，用 Chrome 和仓库的模拟运行时执行以下 5 个 Playwright 文件（1 个 worker），**原始用例 28 项，24 通过，4 失败**。在临时副本里按现有按钮名称、菜单层级和模拟响应调整测试，单独复测这 4 项，**3 通过，1 仍失败**。仓库原测试未改，两轮结果分开记录。

| 文件（`frontend/e2e/`） | 首轮通过 / 总数 | 验证到的行为和边界 |
|---|---:|---|
| [workspace-chat](../../frontend/e2e/workspace-chat.spec.ts#L345) | 10 / 10 | 流式输出、工具卡、滚动位置、停止及刷新后停止。G8b 模拟取消成功，不能证明 503 后也已停止 |
| [connection-recovery](../../frontend/e2e/connection-recovery.spec.ts#L98) | 3 / 3 | 已有会话断线恢复、重试不重复提交。未覆盖首发被拒、尚无会话的情况 |
| [pending-interaction](../../frontend/e2e/pending-interaction.spec.ts#L83) | 4 / 4 | 拒绝、回答、交互结束和刷新恢复。未勾记忆范围或填写反馈，不能覆盖第 03 项 |
| [composer-input](../../frontend/e2e/composer-input.spec.ts#L120) | 5 / 8 | 草稿切换、长文、粘贴、拖入和重复附件通过。失败的是回焦、附件阻止发送和命令菜单 |
| [sidebar-directory-register](../../frontend/e2e/sidebar-directory-register.spec.ts#L237) | 2 / 3 | 登记、失败提示通过；组合操作的 URL 预期不同。测试预置了会话，不覆盖全空工作区 |

### 4 个失败用例的复核

1. **P1-4c、P1-4d/S5：旧按钮名称。** 两处都找不到 `Start new thread`。改用[现行名称](../../frontend/src/i18n/resources/en-US/workspace/base.ts#L371) `Start conversation` 后两项通过。附件用例验证的是被拒的 `notes.txt` 会阻止发送，和第 10 项的有效 PNG 是两条路径。
2. **目录登记并建会话：模拟 ID 假设失效。** 路径和 `directory_id` 的断言已经通过。[新建逻辑](../../frontend/src/hooks/workspace/use-workspace-session-actions.ts#L100) 刻意不传标题，[模拟服务](../../frontend/e2e/mock-server.mjs#L1978) 无标题时返回 `e2e-session-1`，而用例写死 `e2e-fork-N`。改为核对返回 ID 非空、区别于两个原会话，且跳转目标为该 ID 后通过。建议模拟服务为每次新建生成唯一 ID，并保存目录归属；不要为满足测试而恢复自动传标题。
3. **P1-4h：旧菜单层级掩盖了真实交互问题。** 根菜单现在先展示[操作分组](../../frontend/src/lib/composer-menu.ts#L85)，进入后才出现[附件项](../../frontend/src/components/workspace/composer-menu.tsx#L211)。按新层级操作并更新按钮名称后，直到点击“关闭提示”才失败，错误明确为遮罩拦截。换真实后端复核见第 13 项。不要用强制点击跳过该问题。

**建议增加的发布检查**：保留已有会话断线不重发、审批刷新恢复、流式阅读位置不跳动等通过项。优先补三组反例：停止请求失败时同时断言页面状态与服务端历史；未受理的首发刷新后可编辑且不会重复执行；审批从用户勾选一路验证到请求字段及服务端的下一次行为。三组都要断言用户看到的结果，不能只断言已调用接口。
