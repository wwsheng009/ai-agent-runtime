# Skill Runtime 中 AI 调用 Skill 的机制

## 问题定义

本文对照两个宿主中的技能调用路径。

1. `aicli chat` 可将已加载的技能注册为函数，按本轮输入和策略筛选。
2. `POST /api/agent/chat` 支持显式暴露技能的 ReAct 回合，也可以按运行配置进入路由与编排。

如果只看 `skill.yaml`，会很容易产生两个疑问：

- AI 是怎么知道某个 skill 存在的
- `prompt` 是在哪里真正被用到的

这篇文档专门回答这两个问题。

## 先给结论

### 1. 在 `aicli chat` 中

模型不是直接读取 `skill.yaml`。

它感知 skill 的方式是：

- runtime 先加载 skills
- 每个 skill 被包装成一个 `skill__*` function
- function schema 被放进本轮模型请求
- 模型从这些 schema 中选择要不要发起 tool/function call

因此，模型看到的是：

- function `name`
- function `description`
- function `parameters`

而不是 manifest 文件本身。

### 2. 在 `POST /api/agent/chat` 中

请求的 `expose_skills` 非空时，[AgentChat](../../backend/internal/api/runtimeapi/handler.go) 会启用 ReAct。处理器将技能说明和可用程序加入模型上下文，由模型决定下一步。实际调用仍受权限和工具可见性约束。

未走 ReAct 的请求可进入后端编排。此时运行时可以按路由结果直接执行技能，也可以按规划策略或模型回退路径处理请求。

## Skill 元数据分别被谁使用

`skill.yaml` 中的字段，不是都给模型看的。

### 路由阶段使用

- `triggers`

主要作用：

- keyword route
- pattern route
- embedding route

这些字段主要给 `Router` 用，不会原样发送给模型。

### 模型感知阶段使用

- `name`
- `description`
- `category`
- `capabilities`
- `tags`
- `tools`

这些字段会被拼进 `SkillFunction.Description()`，用于生成 function/tool schema，发送给模型。

### 执行阶段使用

- `systemPrompt`
- `userPrompt`
- 可选 companion `prompt.md`
- `workflow`
- `workflow.steps[].args`

这些字段主要由 `Executor` 在真正执行 skill 时消费。

## 链路一：`aicli chat` 如何让模型感知并调用 skill

这是当前最直接的“AI 主动调用 skill”机制。

### 整体链路

```text
user prompt
-> analyze skill exposure
-> select candidate skills
-> build function schemas
-> send schemas to model
-> model returns tool_call(skill__xxx, args)
-> FunctionRegistry.ExecuteFunction
-> SkillFunction.Execute
-> skill.Executor.Execute
-> workflow / MCP / LLM
```

## 1. skill 被注册成 function

`aicli chat` 启动时会初始化 `FunctionRegistry`，然后调用 `initSkillFunctions()`。

这一阶段会：

- 加载 skills runtime
- 遍历当前 registry 中的 skill
- 把每个 skill 注册成一个 `SkillFunction`

对应代码：

- `cmd/aicli/commands/chat.go`
- `cmd/aicli/commands/skills_integration.go`

结果是：

- `skill_runtime_smoke` 对应 `skill__skill_runtime_smoke`
- `fetch_url_content` 对应 `skill__fetch_url_content`

目录中已注册的函数，仍可能因本轮路由、权限或文本技能提及设置而不向模型展示。

## 2. 本轮 prompt 决定暴露哪些 skill

并不是每轮都把所有 skill schema 全量发给模型。

当前机制是 route-first：

- 先分析当前 prompt
- 用 `Router.Route()` 选出候选 skill
- 再按 `skills-top-k`、`skills-mode` 决定最终暴露哪些 skills

这一步里，`prompt` 的第一层用途出现了：

- `prompt` 用来做 route
- `triggers` 在这里参与 keyword / pattern / embedding 匹配

因此：

- `prompt` 先被用来“选 skill”
- 还没有真正进入 skill 执行

## 3. skill 被翻译成 function schema 发给模型

`SkillFunction` 会暴露三件事：

- `Name()`
- `Description()`
- `Parameters()`

其中：

- `Description()` 会把 skill 的 `name / description / category / capabilities / tags / tools` 组织成自然语言描述
- `Parameters()` 会暴露统一 schema：
  - `prompt`
  - `context`
  - `options`

然后 `buildRequestFunctionSchemas()` 会把这些 schema 交给协议适配 builder：

- OpenAI / Gemini
- Anthropic
- Codex

最后被放进模型请求中的 `tools` / `functions` 字段。

这就是模型“知道 skill 存在”的根本原因：

- 不是读 manifest
- 而是读 runtime 暴露出来的 function schema

## 4. 模型返回 tool call

当模型认为某个 skill 合适时，会返回：

- `tool_calls`
- 或协议对应的 function call 结构

`aicli` 收到响应后：

- 提取 `tool_calls`
- 转成内部 `functions.ToolCall`
- 交给 `FunctionRegistry.ExecuteFunction()`

此时才真正进入 skill 执行。

## 5. `SkillFunction.Execute()` 如何使用 `prompt`

这一步里，`prompt` 的第二层用途出现了。

`SkillFunction.Execute()` 会：

- 从 tool call 参数里取出 `prompt`
- 构造 `types.Request`
- 把 `context / options / history / metadata` 一起放进去
- 再调用 `Executor.Execute()`

因此，在 `aicli` 模式下：

- 第一次 `prompt` 用于 route 和暴露控制
- 第二次 `prompt` 作为 skill 执行参数真正传入 runtime

## 6. `Executor` 如何消费 `prompt`

### 默认 LLM skill

如果 skill 没有 workflow，而是走默认 LLM 模式：

- 如果 skill 目录下存在 `prompt.md`，runtime 会先尝试把它装载进 skill prompt
- 当 `prompt.md` 使用 `System` / `User` 分段时，会映射到 `systemPrompt / userPrompt`
- 如果 `prompt.md` 没有显式分段，当前默认整体作为 `SystemPrompt`
- `systemPrompt` 会进入 system message
- `userPrompt` 如果定义了，优先使用它
- 否则使用 `req.Prompt`

这意味着：

- skill 可以固定自己的 user prompt
- 也可以直接使用调用时传入的 prompt

### workflow skill

如果 skill 是 workflow skill，则不会简单把 prompt 直接拼进去，而是通过模板替换使用。

当前支持：

- `{{prompt}}`
- `{{context.*}}`
- `{{options.*}}`
- `{{metadata.*}}`
- `{{results.*}}`

以 [fetch_url_content](../../.agents/skills/fetch_url_content/skill.yaml) 的工作流片段为例，调用方传入完整 HTTP(S) URL。执行环境需要提供 `fetch` 工具并允许网络访问。

```yaml
workflow:
  steps:
    - id: fetch_content
      name: Fetch URL content
      tool: fetch
      args:
        url: "{{prompt}}"
        format: "text"
        timeout: 30
```

这里 `prompt` 的值会填入 `fetch` 的 `url` 参数。

所以你如果只看 manifest 里没有直接出现具体 prompt 内容，这是正常的：

- prompt 是运行时注入的
- 不会预先写死在 skill 文件里

## 链路二：HTTP Agent Chat

### 请求与上下文

`POST /api/agent/chat` 解析会话、历史、工作区和使用范围。要区分模型选择和后端编排，先检查请求的 `enable_react`、`expose_skills`、`skill_args`，再查看实际工具事件或编排结果。

### 显式暴露与 ReAct

当 `expose_skills` 非空时，处理器设置 `EnableReAct=true`。具备 LLM 运行时的 ReAct 分支调用 `buildSkillExposureMessages`，使用技能名、可见性、工作区和参数构造上下文。显式点名只说明请求了该技能，是否调用程序要看后续工具记录。流式和非流式分支均有这一步。

### 路由与编排

[Orchestrate](../../backend/internal/agent/orchestrator.go) 根据请求和规划策略选择路径。进入 [runWithPreparedRoutes](../../backend/internal/agent/agent.go) 时，运行时可选择最佳候选交给 `executeSkillMode`。返回的 `agent_route` 表示采用了 Agent 路由结果。若进入 `llm_fallback`，模型处理的是回退请求。技能内部也可以调用模型。

### 如何验证

| 观察到的证据 | 能说明什么 |
| --- | --- |
| `GET /api/runtime/skills` 列出了技能 | 服务已加载该技能 |
| 候选列表中出现技能 | 路由器认为它相关 |
| 本轮暴露了函数或注入了技能说明 | 模型可以看到相应信息 |
| 执行结果或工具记录包含该次调用 | 可以进一步核对执行状态、输出和权限错误 |

各字段见 [JSON 结果契约](skills_api_result_contract.md)和 [SSE 契约](skills_api_stream_contract.md)。

## 为什么你会觉得“没看到 prompt 被使用”

这是因为 `prompt` 分散在多个阶段使用，不会只在一个地方出现。

### 阶段 1：候选 skill 筛选

- 用于 route
- 这里读的是 `triggers`

### 阶段 2：function 参数

- 模型发起 `skill__xxx(prompt=...)`
- 这里 prompt 是调用参数

### 阶段 3：Executor 执行

- 普通 LLM skill：进入 `userPrompt / req.Prompt`
- workflow skill：进入 `{{prompt}}` 模板替换

所以如果只盯着 manifest 文件，会误以为 prompt 没有被用。
实际上 prompt 是在运行时被分阶段消费的。

## 当前机制的局限

### 1. 宿主的技能暴露策略

CLI 的函数目录、交互式文本提及和 HTTP 的显式暴露采用不同的输入与筛选规则。排查时应使用同一宿主、会话和请求的证据。

### 2. `trigger` 和 function description 是两套信号

当前设计里：

- `trigger` 给路由器
- `description/schema` 给模型

这两套信号还没有完全统一成单一的“面向 AI 的能力描述”。

### 3. 函数描述与技能正文

普通函数描述包含名称、说明和参数。文本提及或显式暴露还可以将技能正文加入上下文。

因此 skill 的可发现性强弱，很大程度上取决于：

- route 是否先把它暴露出来
- description 是否足够清晰
- `skills-top-k` / `skills-mode` 是否合适

### 4. `permissions` 已开始影响实际执行

当前 runtime 已不再把 `skill.permissions` 仅当作静态元数据：

- `Executor` 会在真正执行前检查请求是否带有所需权限
- `aicli` 作为本地可信宿主，默认以通配权限运行
- `skills API` 可通过受信请求或显式权限 header 透传权限集合

因此现在的状态是：

- `permissions` 已经进入执行链
- 但更细粒度的 sandbox / policy 仍然可以继续增强

## 建议阅读

- [CLI 使用与调试](aicli_skills_usage.md)
- [运行架构](current_architecture.md)
- [Skill Runtime 索引](README.md)

如果要继续收口这套机制，后续最自然的方向是：

- 把 `route signal` 和 `AI-visible descriptor` 统一成一套 capability 模型
- 让 `aicli` 和 `AgentChat` 在“技能可见性”上共享更多语义，而不是只共享 runtime 内核
