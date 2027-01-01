# LLM 内置工具分类与功能重叠分析

按 2026-12-28 工作区的[内置注册表](../../backend/internal/toolregistry/registry.go)统计，**93 个规范名，另有 28 个显式别名，分属 26 个别名族**。这里统计目录条目。一次请求实际发给模型的工具取决于宿主、配置、Profile 和当前任务。

- **改文本**保留 5 个注册名。完整授权时，本地模型请求只列 3 个入口。单文件或多文件文本替换用 `edit`，按上下文打补丁或增删、移动文件用 `apply_patch`，创建、覆盖或追加用 `write`。
- **模型入口按可用能力精简**。完整授权时，引用查询、作业搜索、子代理续派分别使用 `code_references`、`job_list`、`subagent_input`。旧入口仍可执行，单独授权时仍会列出。
- **数量主要集中在编排和记忆**。编排 48 项，记忆 19 项，共 67 项，约占 72%。要缩小某类会话的工具清单，先看该场景需要哪些能力，再评估单个工具能否合并。

## 1. 按任务查找工具

下表按 26 种用途整理，每个规范名只出现一次。任务分类用于选工具，与[注册表分组和策略类型](#4-策略分组与实际可见性)分开统计。

<!-- inventory:start -->

| 用途 | 数量 | 规范名 | 选用依据 |
| --- | ---: | --- | --- |
| 本地文件定位与阅读 | 4 | `list_dir`、`glob`、`grep`、`view` | 看目录树、按路径模式找文件、搜正文、按文件或区间读取。 |
| 文本与代码修改 | 5 | `edit`、`multiedit`、`apply_patch`、`write`、`append_write` | 单条替换、按文件分组批量替换、补丁、整文件写入、分块追加。 |
| 代码定位与阅读 | 3 | `code_search`、`code_navigate`、`code_inspect` | 搜符号候选、找定义或成员、读实现。 |
| 代码关系 | 2 | `code_references`、`code_callers` | 查各种引用或仅查调用点。 |
| 命令与 CLI | 2 | `shell`、`aicli_exec` | 执行系统命令，或用结构化参数启动本机 `aicli exec` 子进程。 |
| 网络搜索与取回 | 4 | `web_search`、`sourcegraph`、`fetch`、`download` | 搜网页、搜公共代码、读指定 URL 的内容、下载到文件。 |
| 工具发现 | 1 | `search_tool` | 在获准的工具目录中查找能力，需要宿主显式提供。 |
| 产物与图像 | 2 | `artifact_read`、`openai_image_generate` | 按归档 ID 分段读原始输出，或生成图片并保存。 |
| 记忆检索与概况 | 6 | `memory_search`、`memory_recent`、`memory_read`、`memory_session_context`、`memory_core_get`、`memory_stats` | 按条件搜、看近期记录、按 ID 核实、看会话证据、读已审核核心记忆、查统计。 |
| 记忆整理与审阅 | 4 | `memory_episodes`、`memory_patches`、`memory_patch_read`、`memory_dreams` | 查看任务完成记录、待审变更列表、单项变更证据、后台整理运行记录。 |
| 记忆解释与版本 | 3 | `memory_why`、`memory_why_not`、`memory_history` | 查单条来源和使用记录、解释查询的取舍、读修订历史。 |
| 记忆写入与治理 | 6 | `memory_add`、`memory_pin`、`memory_feedback`、`memory_correct`、`memory_forget`、`memory_rollback` | 新增、置顶或取消、反馈质量、修正、遗忘、恢复指定版本。 |
| 用户交互与待办 | 2 | `ask_user_question`、`todos` | 向用户询问信息，或维护多步骤任务的进度。 |
| 会话目标 | 2 | `get_goal`、`update_goal` | 读取目标，或报告完成和阻塞，均为内置控制工具。 |
| 计划模式 | 3 | `plan_enter`、`plan_review`、`plan_exit` | 进入受限写入模式、只读展示计划、提交退出决策。 |
| 后台作业执行与控制 | 4 | `job_start`、`job_input`、`job_cancel`、`job_control` | 启动作业、给交互进程写入、取消作业、暂停排队或恢复及重新排队。 |
| 后台作业查找与观察 | 4 | `job_list`、`job_search`、`job_output`、`job_monitor` | 按状态列举、按关键词找、读输出或等结束、设置一次性唤醒。 |
| 会话定时提醒 | 4 | `schedule_create`、`schedule_list`、`schedule_update`、`schedule_delete` | 维护当前会话的到期提醒。 |
| 子代理创建 | 2 | `subagent_spawn`、`subagent_spawn_batch` | 创建单个子会话，或批量派发独立任务。 |
| 子代理消息与续派 | 3 | `subagent_send`、`subagent_followup`、`subagent_input` | 只投递消息、请求新一轮、提供可中断输入。 |
| 子代理观察与收件 | 4 | `subagent_list`、`subagent_events`、`subagent_inspect_task`、`subagent_wait` | 列状态、查事件、查看持久任务结果、从父邮箱收取报告。 |
| 子代理待处理请求 | 2 | `subagent_approve`、`subagent_answer` | 按请求 ID 响应审批，或按问题 ID 作答。 |
| 子代理生命周期与工作树 | 4 | `subagent_close`、`subagent_resume`、`subagent_apply_worktree`、`subagent_discard_worktree` | 关闭或恢复子会话，与采用或丢弃隔离工作树的变更分开处理。 |
| 团队模板 | 7 | `team_list_templates`、`team_read_template`、`team_create_template`、`team_update_template`、`team_validate_template`、`team_publish_template`、`team_read_template_version` | 维护草稿、校验、发布，按版本读取不可变快照。 |
| 团队运行 | 5 | `team_run_create`、`team_run_plan_propose`、`team_run_start`、`team_run_status`、`team_wait` | 建草稿、提议计划、启动执行、取状态快照、等待事件。 |
| 团队成员协作 | 5 | `team_send`、`team_mailbox`、`team_task_spec`、`team_task_context`、`team_task_report` | 收发消息、读任务规格或扩展上下文、上报结构化结果。 |

<!-- inventory:end -->

## 2. 编辑文本到底选哪个

| 任务 | 入口与关键参数 | 输入范围 | 失败或重试时要注意什么 |
| --- | --- | --- | --- |
| 改一段已经确认的文本 | [`edit`](../../backend/internal/toolkit/tools/edit.go) · `file_path`、`old_string`、`new_string` | 单文件、一条替换规则 | 默认要求唯一命中。多处匹配可显式指定 `replace_all=true` 或 `replacement_count=N`，两者互斥。 |
| 在同一文件中按顺序做几条替换 | [`edit` 批量模式](../../backend/internal/toolkit/tools/multiedit.go) · `file_path`、`edits[]` | 每项必填 `old_string` 和 `new_string`，可选 `replace_all`。后项看到前项的结果 | 每项默认只改第一处。未命中会继续执行，已有改动可能落盘。检查 `partial_failure`、`failed_count`、`failed_items`。 |
| 在多个已有文件中替换文本 | [`edit` 多文件模式](../../backend/internal/toolkit/tools/multiedit_files.go) · 只传 `files[]` | 每个文件一组 `file_path` 和 `edits[]`，按文件、再按替换项顺序执行 | 参数或权限预检失败则整批不写。执行中允许部分成功，已写入的内容不回滚。 |
| 做有上下文的代码改动、增删或移动文件 | [`apply_patch`](../../backend/internal/toolkit/tools/apply_patch.go) · `input` 或自由格式补丁 | 多个文件、多个修改块 | 预先解析并检查操作，部分 I/O 失败路径会尝试回滚。跨文件没有严格事务保证，失败后复查实际差异。 |
| 新建或完整覆盖 | [`write`](../../backend/internal/toolkit/tools/write.go) · `file_path`、`content` | 省略 `mode` 或使用 `overwrite` 会创建或覆盖文件。仅新建用 `create` | 覆盖前可用 `expected_sha256` 校验版本。`create` 使用 `absent` 前置条件。已有内容相同视为重放，内容不同则拒绝。 |
| 生成长文件、续写末尾 | [`write` 追加模式](../../backend/internal/toolkit/tools/append_write.go) · `mode="append"`、`file_path`、`content` | 默认允许创建，设 `create_if_missing=false` 可要求文件已存在。可用 `ensure_trailing_newline=true` 补换行 | `expected_offset` 校验写前**字节数**并识别同块重放，未带偏移重试可能重复追加。追加不接受 `expected_sha256` 或 `truncate_first=true`。 |

文件为 `A A` 时，单条 `edit` 把 `A` 改成 `B` 会返回 `ambiguous_edit`，原文不变。下面的批量调用会依次得到 `B A`、未命中、`D A`，最终写入 `D A` 并报告 `partial_failure=true`。

```json
{"file_path":"sample.txt","edits":[{"old_string":"A","new_string":"B"},{"old_string":"Z","new_string":"C"},{"old_string":"B","new_string":"D"}]}
```

多文件替换仍调用 `edit`。例如，先把 `a.txt` 的第一个 `A` 改为 `B`，再把 `b.txt` 中所有 `X` 改为 `Y`：

```json
{
  "files": [
    {"file_path": "a.txt", "edits": [{"old_string": "A", "new_string": "B"}]},
    {"file_path": "b.txt", "edits": [{"old_string": "X", "new_string": "Y", "replace_all": true}]}
  ]
}
```

- `files` 与其他顶层参数互斥，一次 1–16 个文件，同一路径只列一次。每组 `edits` 至少一项，替换项不能带路径。每段 `old_string` 或 `new_string` 最多 64 KiB，整批新旧文本合计最多 128 KiB。
- 逐文件检查权限，需要审批时整批只问一次。`files` 的编辑授权仅本次有效；即使审批时把单文件请求改成多文件，也不会记住原路径或整个 `edit` 的授权。
- 这不是跨文件事务。若 `a.txt` 写入成功而 `b.txt` 不存在或未命中，结果会标记 `partial_failure=true`，`files_written=1`，`mutated_paths` 只列出 `a.txt` 的实际路径。全部失败时调用报错。
- `failed_count` 按替换项计数。文件不存在，或多次替换相互抵消而未写入时，该文件的所有替换项都计为失败；`failed_items` 可能只列一条文件级原因。
- 对照 `file_results` 和 `failed_items` 定位失败项。`files[1].edits[0]` 指第二个文件的第一条替换。重试前重读失败目标，只提交仍需执行的替换，不要原样重放整批。

分块写入时，首块和后续块分别调用一次 `write`。UTF-8 文本 `文` 占 3 字节，以下第二个调用原样重试仍只得到 `文章`。

```json
{"file_path":"sample.txt","mode":"create","content":"文"}
```

```json
{"file_path":"sample.txt","mode":"append","content":"章","expected_offset":3}
```

[入口合并](../../backend/internal/toolmutation/surface.go)要求两项都来自同一个本地 Manager，并通过策略和本轮白名单。`edit` 和 `multiedit` 同时获准才开放 `edits` 和 `files`；只授权 `edit` 时仅支持单条替换，直接调用 `multiedit` 仍只支持单文件。`edits` 与顶层单条替换参数互斥。[参数校验和分派](../../backend/internal/toolmutation/call.go)在写入前拒绝冲突请求。

`write` 单独授权时仅开放创建和覆盖。单独授权 `append_write` 仍保留原接口，`truncate_first=true` 仅用于旧追加入口。

**共用代码的边界**。两种替换都调用 [`MatchEditStrings`](../../backend/internal/toolcore/mutatecore/edit_match.go)，优先匹配原文，必要时兼容换行、缩进等差异。它们对歧义和失败的处理不同。`write`、`append_write`、`edit` 的核心在 [mutate.go](../../backend/internal/toolcore/mutatecore/mutate.go)，补丁预检和撤销逻辑在 [patch.go](../../backend/internal/toolcore/mutatecore/patch.go)。要复用替换代码，应保留这两套行为的测试。

**相邻能力**。`download` 把网络内容保存到文件，`subagent_apply_worktree` 合入隔离分支中的变更，`shell` 可以间接修改文件。三者的输入、审批和结果都与文本替换不同。`memory_correct` 修改记忆版本，`memory_patch_read` 只读记忆变更提案，均不编辑工作区文本。

## 3. 哪些功能可能重复

判断能否互换时，要同时看输入对象、默认行为、返回结构、是否改变状态和可用条件。[模型入口选择](../../backend/internal/agent/model_tool_choices.go)在权限和可见性过滤后执行，不移除执行器，也不折叠同名外部 MCP。

### 入口精简与保留条件

| 优先级 | 重合范围 | 已核实的差异和建议 |
| --- | --- | --- |
| 高 | `code_callers(symbol=X)` 等价于 `code_references(symbol=X, kind="call")` 的查询 | 两者把相同过滤条件传给 `runCodeRefsQuery`，返回中的工具标识不同。有完整关系索引时，可优先向模型介绍 `code_references`。若保留旧调用，转发时必须补上 `kind="call"`，单纯改名会扩大查询。 |
| 高 | `code_navigate(direction="refs")` 与不传 `kind` 的 `code_references` | 同一个查询函数。保留 `code_navigate` 的定义跳转和文件成员功能。仅有定义索引时可能只注册前者，不能假设后者始终存在。 |
| 较高 | `subagent_followup` 与 `subagent_input(interrupt=false)` | 两者都请求新一轮，前者返回消息回执，后者返回状态型回执。两者都可用时只列后者。普通续派省略 interrupt，确需中断时才传 true。 |
| 中 | `job_list` 与 `job_search` | 先按会话和状态筛选，再用 query 在最近 200 条中匹配命令、ID、工作目录，最后按 limit 截取。内存和 SQLite 均按创建时间倒序，同一时间按 ID 升序。旧搜索入口仍要求 query，最多返回 50 条。 |
| 中 | `view(symbol=…)` 与 `code_inspect` | 都可按符号读实现。`view` 还支持多文件和区间，`code_inspect` 提供索引来源、置信度和回退信息。普通读文件优先 `view`，需要判断定位质量再用 `code_inspect`。 |

代码依据见 [调用点](../../backend/internal/toolkit/tools/code_callers.go)、[引用查询](../../backend/internal/toolkit/tools/code_references.go)、[导航](../../backend/internal/toolkit/tools/code_navigate.go)、[符号阅读](../../backend/internal/toolkit/tools/code_inspect.go)、[消息派发](../../backend/internal/toolbroker/broker.go)、[CLI 收件](../../backend/cmd/aicli/commands/chat_actor_registry.go)、[服务端收件](../../backend/internal/api/runtimeapi/session_runtime_support.go)和[作业查询](../../backend/internal/toolbroker/job_list_tools.go)。用[测试索引](../../backend/internal/toolkit/tools/code_tools_test.go)的 `Alpha` 符号逐对比较，前两组各自的 `results` 字节一致。索引失效回退到 `grep` 时应检查 `source`，文本命中不保证是调用点。

### 看起来相近，建议保留边界

| 入口 | 关键区别 |
| --- | --- |
| `edit` / `multiedit` / `apply_patch` | 默认唯一匹配、允许部分成功、跨文件补丁分别对应不同失败处理。`edit` 的批量形式复用 `multiedit`，补丁保留独立入口。 |
| `write` / `append_write(truncate_first=true)` | 首块都能覆盖。前者校验原版本，后者为后续按字节续写设计。大文件可用一次 `write` 加多次普通追加。 |
| `list_dir` / `glob` / `grep` / `code_search` | 分别按目录层次、路径模式、正文、代码符号查找。即使都返回文件名，匹配对象也不同。 |
| `web_search` / `sourcegraph` / `fetch` / `download` | 搜网页与搜代码使用不同数据源。已知 URL 时，`fetch` 返回可读内容，`download` 会写入本地路径。 |
| `shell` / `job_start` / `aicli_exec` | `shell` 先等结果，支持后台作业的宿主可在超时后返回作业引用。`job_start` 主动在后台运行。`aicli_exec` 专门启动 CLI，默认关闭子进程工具，超时处理也不同。 |
| `job_output` / `job_monitor` / `artifact_read` / `view` | 读作业输出或等退出、安排一次唤醒、按 `art_…` 读归档、按路径读文件。保留 `shell` 和 `job_start` 时，应核对其结果依赖 `job_output`。 |
| `job_control` / `job_cancel` | 前者控制排队、恢复、放弃或重新入队，后者可终止运行中的作业。`pause` 不能暂停运行中的进程。 |
| `subagent_wait` / `subagent_events` / `subagent_inspect_task` / `subagent_list` | 等待并消费父邮箱报告、查看事件或只读预览、查持久结果、查清单。后三者不能代替消费终态报告。 |
| `team_task_spec` / `team_task_context` / `team_mailbox` | 扩展上下文包含同一份任务规格，还会读取依赖和邮箱。存在当前成员时默认包含邮箱并标记已读。只看规格用 `team_task_spec`，预览扩展内容可传 `mark_read=false`。 |
| `team_run_status` / `team_wait` / `subagent_wait` | 前者以 `run_id` 读快照，第二个按 `team_id` 等待团队事件，第三个消费普通子代理报告。团队与普通子代理的标识和完成条件不同。 |
| `memory_search` / `memory_recent` / `memory_read` / `memory_core_get` | 条件检索、最近活跃记录、单条证据、已审核核心记忆。`memory_read` 还记录使用事件。 |
| `memory_feedback` / `memory_correct` / `memory_rollback` / `memory_forget` | 反馈质量、产生修订、恢复历史版本、标记遗忘。对记录的影响和确认要求不同，不能用负反馈代替修正或遗忘。 |

团队、子代理与记忆的具体行为见 [Broker 执行分支](../../backend/internal/toolbroker/broker.go)、[子代理定义](../../backend/internal/toolbroker/subagent_tool_definitions.go)和[记忆定义](../../backend/internal/toolkit/tools/memory_tool_defs.go)。

### 已经按别名处理的重复名称

下表左边是规范名，右边是 `Entry.Aliases` 中的兼容拼写。每组只算一个工具。注册表还会归一化大小写、连字符和部分历史写法，这些额外写法没有计入 28 个显式别名。

| 家族 | 规范名 ← 兼容名 |
| --- | --- |
| 文件与命令 | `view` ← `read`，`list_dir` ← `ls`，`shell` ← `bash` / `execute_shell_command` |
| 图像 | `openai_image_generate` ← `image_generate` |
| 会话目标 | `get_goal` ← `read_goal` |
| 作业执行 | `job_start` ← `background_task`，`job_output` ← `task_output`，`job_input` ← `write_stdin` / `task_input` |
| 作业控制 | `job_cancel` ← `task_kill`，`job_monitor` ← `task_monitor`，`job_control` ← `task_control` |
| 子代理派发 | `subagent_spawn` ← `spawn_agent`，`subagent_spawn_batch` ← `spawn_subagents` |
| 子代理通信 | `subagent_send` ← `send_message`，`subagent_input` ← `send_input`，`subagent_followup` ← `followup_task` |
| 子代理观察 | `subagent_wait` ← `wait_agent`，`subagent_list` ← `list_agents`，`subagent_events` ← `read_agent_events`，`subagent_inspect_task` ← `inspect_task` |
| 子代理决策 | `subagent_approve` ← `resolve_agent_approval`，`subagent_answer` ← `answer_agent_question` |
| 子代理生命周期 | `subagent_close` ← `close_agent`，`subagent_resume` ← `resume_agent` |
| 子代理工作树 | `subagent_apply_worktree` ← `apply_agent_worktree`，`subagent_discard_worktree` ← `discard_agent_worktree` |

[工具构造表](../../backend/internal/tools/builtin_catalog.go)实际注册了三种 shell 拼写和两种查看拼写。[模型请求优化](../../backend/internal/agent/loop.go)会在同族同时可见时优先保留 `shell` 和 `view`。[Manager](../../backend/internal/tools/manager.go) 把 `ls` 和 `image_generate` 路由到规范实现，通常没有第二份定义。

另有两种容易误计的名字。`rg` 是命令行程序，工具名是 `grep`。`write_file`、`edit_file`、`str_replace`、`multi_edit`、`append_file`、`apply_diff` 等在[退役名称表](../../backend/internal/toolregistry/predicates.go)中只用于提示替代工具，不能据此认定它们仍可调用。

## 4. 策略分组与实际可见性

### 三种统计口径

| 来源 | 本次结果 | 适用问题 |
| --- | --- | --- |
| [`toolregistry.Entries()`](../../backend/internal/toolregistry/registry.go) | 93 个规范名，10 个分组，其中 8 个有条目 | 项目登记了哪些工具，目录如何分组？ |
| [`policy.KnownToolTaxonomyNames()`](../../backend/internal/policy/taxonomy.go) | 93 项，覆盖所有规范名 | 静态策略表把它归为什么行为？例如 `grep` 的组是 `read`，行为类型是 `search`。运行时还可用定义元数据判定。 |
| [`tool-schema-measure`](../../backend/cmd/tool-schema-measure/main.go) | 默认 Manager 21 项加空配置 Broker 9 项，共 30 个名称，按别名折叠后 27 项 | 这种装配方式下的原始定义有多大？含 `list_mcp_resources`，没有外连 MCP，也没有组装完整会话。 |

原始定义为 66869 字节，仅折叠 `bash`、`execute_shell_command`、`read` 后为 60202 字节，减少 6667 字节，约 10.0%。此命令只模拟别名折叠。

[本机 HTTP 请求测试](../../backend/internal/api/runtimeapi/session_model_tools_test.go)启用代码索引和会话服务后，完整请求共 47 个工具，`tools` 数组为 77041 字节。只统计文件修改工具的 JSON 对象，分开授权时的 5 项合计 6940 字节，合并后 3 项合计 4072 字节，减少 2868 字节（约 41.3%）。这组数字不包含数组括号和对象间逗号，也不代表整次请求的降幅。

### 注册表分组

| 策略组 | 规范名数 | 构成 |
| --- | ---: | --- |
| `read` | 15 | 4 个本地阅读定位、5 个代码索引、6 个记忆读取 |
| `edit` | 11 | **5 个文件编辑、6 个记忆写入** |
| `shell` | 2 | `shell`、`aicli_exec` |
| `webfetch` | 2 | `fetch`、`download` |
| `search` | 10 | 网页、公共代码、工具目录各 1 个，记忆查询 7 个 |
| `io` | 2 | 结果归档读取、图像生成 |
| `orchestration` | 48 | 用户提问 1、计划 3、后台作业 8、定时提醒 4、子代理 15、团队 17 |
| `control` | 3 | 待办 1、目标 2 |
| `mesh` | 0 | 注册表保留组 |
| `lsp` | 0 | 语言服务工具由 Manager 按条件加入 |

组目录给 `read`、`edit`、`shell`、`control` 标了保护位。[当前 Profile 结构](../../backend/internal/profile/spec.go)支持 `allowlist`、`denylist`、`read_only`、`disabled_capabilities` 和 `sandbox`，其中没有[设计草案](profile-tool-groups-design.md)中的 `disabled_groups`。组名不能直接当作能力域或组开关使用。

例如，要保留文件编辑和记忆读取，仅限制记忆写入，可把下面的条目合入已有拒绝名单。需要禁用全部记忆工具时可用 `memory_*`。如果目标是禁止工作区写入，还要考虑命令执行、下载和合入工作树等其他写入途径。具体语法见[工具策略与可见性](tool-policy-wildcards.md)。

```yaml
tools:
  denylist:
    - memory_add
    - memory_pin
    - memory_feedback
    - memory_correct
    - memory_forget
    - memory_rollback
```

### 登记和装配的差异

- **会话目标**。[目标能力](../../backend/internal/goal/capability.go)在 CLI 和 runtime-server 都使用 `surface_source=capability`、`tool_source=toolkit` 和 `control` 分组。旧名 `read_goal` 转到 `get_goal`。历史快照中的内置 `aicli_goal` 虚拟 MCP 标记在读取时修正。
- **同名 MCP 工具**。[Manager](../../backend/internal/tools/manager.go) 为与宿主目标、编排工具或其现役别名重名的外部工具分配带服务名的调用名。例如 `external` 提供的 `get_goal` 通过 `mcp__external__get_goal` 调用。只放行本地 `get_goal` 或 `read_goal` 时，不会一并放行该外部工具。配置外部工具白名单时，以实际目录里的调用名为准。
- **冻结的工具列表**。活跃轮次保留已有定义，收窄权限时同步移除批量或追加参数。轮次边界会检查旧版文件修改入口和 `job_list.query`，按实际可用能力升级。临时白名单只调整当前请求。审批恢复时重查原白名单、当前授权、执行器身份和改参后的目标路径。
- **批量派发**。`subagent_spawn_batch` 已补入静态策略表，仍受 `agent_management` 能力限制。
- **按配置出现的工具**。[记忆与图片构造条件](../../backend/internal/tools/builtin_catalog.go)要求启用相应配置。记忆需 `mode=on` 且启用工具，新增、修正、遗忘、回滚还有单独开关。代码索引按可用等级提供 0、3 或 5 项。[Broker](../../backend/internal/toolbroker/broker.go) 依赖宿主提供计划模式、调度器、团队存储、子会话等服务。[团队工具](../../backend/internal/toolbroker/team_tools.go)还按是否已有运行、是否为任务成员筛选。
- **模板白名单只筛选候选工具**。例如 default 模板允许全部 5 个文件编辑工具，记忆只列 `memory_search` 和 `memory_read`，也没有开放 `code_*`、`team_*` 和 `schedule_*`。实际会话还需要宿主提供实现并满足启用条件。

### 目录外的内置能力

下列入口由宿主、任务或协议单独提供。它们没有计入 93 项，也不应与每个外部 MCP 服务或 Skill 的动态工具相加得出一个固定会话总数。

| 来源 | 工具或类型 | 出现条件与用途 |
| --- | --- | --- |
| [Manager 元工具](../../backend/internal/tools/manager.go) | `list_mcp_resources` | 列举已连接 MCP 的资源，区别于查工具的 `search_tool`。纯远程独占 Manager 不提供这个本地入口。 |
| [LSP 桥接](../../backend/internal/tools/lsp_bridge.go) | `lsp_servers`、`lsp_diagnostics` | 启用桥接后查语言服务器状态，诊断工具还要单独启用。编辑结果已附诊断时通常无需重复查同一文件。 |
| [主代理路由](../../backend/internal/agent/main_agent_route.go)、[结构化交付](../../backend/internal/agent/subagent_handoff.go)、[目标迭代](../../backend/internal/agent/iterate_goal.go) | `predict_task_difficulty`、`submit_report`、`iterate_goal` | 分别用于路由难度提示、按任务指定的 `report_schema` 提交回执、启用后为同一目标串行创建新上下文迭代。`submit_report` 与团队任务的 `team_task_report` 作用域不同。 |
| [远程文件](../../backend/internal/remotetools/envd_tools.go)、[目录监视](../../backend/internal/remotetools/envd_process.go)、[终端](../../backend/internal/remotetools/envd_pty.go) | `mkdir`、`remove`、`move`、`host_metrics`、`watch_dir`、`pty_start`、`pty_write`、`pty_read`、`pty_resize`、`pty_close` | envd 后端的文件、主机和伪终端能力，随目标和策略变化。`pty_write` 与 `job_input` 都可发送输入，分别面向终端和交互作业。 |
| [原生图像生成](../../backend/internal/llm/codex_image_generation.go) | `image_generation` | 在支持且启用原生生成的 Codex 请求中，适配层会过滤本地图像工具，换用原生类型。它与兼容名 `image_generate` 含义不同。 |

远程工具还可能复用同名入口。以[远程写入](../../backend/internal/remotetools/mutation_tools.go)和[远程可选工具](../../backend/internal/remotetools/optional_tools.go)为例，`multiedit` 需要额外启用。判断是否重复时保留执行目标，不能把远端文件操作当成本地调用的别名。

## 5. 如何复核

在 `backend` 目录运行以下命令。第一条用[清单校验脚本](../../backend/scripts/tool_inventory_audit.go)检查第 1 节清单的规范名、唯一性、每行数量及覆盖范围，并列出显式别名数、分组数量和静态策略表的缺项。第二条把用途与注册表、策略表关联，方便在电子表格里筛选。第三条测量默认配置下的工具定义大小。

```powershell
go run ./scripts/tool_inventory_audit.go
go run ./scripts/tool_inventory_audit.go -csv | Set-Content -Encoding utf8 tool-inventory.csv
go run ./cmd/tool-schema-measure
```

CSV 中 `task` 取自本文，`registry_group`、`aliases`、`exposure` 和三个布尔标记取自注册表，`policy_kind` 取自静态策略表，缺项留空。标记只反映注册声明。例如 `openai_image_generate` 的 `write_like` 为 `false`，但[实现](../../backend/internal/toolkit/tools/openai_image_generate.go)会保存生成的图片。判断副作用要核对执行代码。

针对编辑行为、代码引用和目录的回归测试可分别运行。

```powershell
go test ./internal/toolregistry ./internal/toolcore/mutatecore ./internal/goal
go test ./internal/toolkit/tools -run '^Test(EditRejectsAmbiguous|EditReplacementCount|MultieditTool|AppendWriteTool|CodeCallersAndReferences)'
go test ./internal/tools ./internal/toolbroker ./internal/agent ./internal/api/runtimeapi -run '^Test(BuiltinRegistrationTable|RegistryKnowsEveryBroker|OptimizeModelToolSurface|ListBuiltinToolCatalog)'
go test -count=1 ./internal/toolmutation ./internal/agent ./internal/chat ./internal/api/runtimeapi ./cmd/aicli/commands -run '^Test(ProjectRequiresLiveSameHostPair|ResolveMutation|ModelToolChoices|ModelMutation|SessionActorMutation|SessionModelTool|FunctionCatalogMutation|GoalCapability)' -v
go test -count=1 ./internal/background ./internal/toolbroker -run '^Test(ListJobsFiltersAndPaginates|JobList)'
```

[请求集成测试](../../backend/internal/api/runtimeapi/session_model_tools_test.go)使用本机 HTTP 服务捕获序列化后的工具定义，在同一套 runtime-server 工具和 Agent 上切换完整授权、窄授权和同名 MCP。测试还会请求会话工具端点，检查旧快照的来源标记和原始数据是否保持正确。无需模型密钥。

运行中的服务可以对比 `GET /api/runtime/tools/catalog` 和 `GET /api/runtime/sessions/{id}/runtime/tools`。前者返回[注册表目录](../../backend/internal/api/runtimeapi/tool_catalog_handlers.go)，后者按[会话观测逻辑](../../backend/internal/api/runtimeapi/session_runtime_handlers.go)优先读取已冻结的工具列表，缺失时尝试重建候选目录，必要时回退。要确认某次具体请求，还需查看该次请求最终发送的工具定义。
