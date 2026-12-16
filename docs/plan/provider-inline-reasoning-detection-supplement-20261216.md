# Provider 内联思考内容识别补充方案（模型能力配置 + 双端配置 UI）

- 日期：2026-12-16
- 范围：`backend/internal/agentconfig`、`backend/internal/llm`（`providercompat`、`provider.go`、`gateway_client.go`）、`backend/internal/providerops`、`cmd/aicli/commands`（micro web client 模型编辑器）、`frontend`（Runtime Provider 模型能力面板）
- 关联文档：`docs/plan/provider-response-marker-stripping-plan.md`（字面量标记剥离）；本文补充的是**把混入正文的内联思考内容重新归类到 reasoning 通道**，不是删除字面量标记
- 背景会话：`E:\projects\tdx\es-chan` / `session_20261216094144_zv4kbYw2`
- 状态：方案落地（配置模型、解析归一化、两套配置 UI 与回归测试）

## 1. 背景与问题定位

### 1.1 现场证据

目标会话使用 `magpie` provider、OpenAI 兼容协议、模型 `fuhua-codex/deepseek-v4.1-flash-1214`。大多数响应正常使用 `delta.reasoning_content`，但部分响应把思考内容写进了 `delta.content`，导致运行时将其当作正文展示和持久化。

捕获 HTTP 响应中的典型形态：

| 捕获序号 | `content` 形态 | `reasoning_content` | 结果 |
|---|---|---|---|
| 23 | `<final answer>\n<thinking>...`，思考后直接接最终答案且未闭合 | 空 | 被当作最终正文保存，并作为 assistant `content` 回放 |
| 26 / 86 / 101 / 113 / 114 | `<thinking>...` 未闭合，后续带 `tool_calls` | 空 | 思考前缀被当作可见 assistant 正文 |
| 74 / 126 / 137 | `<analysis>...</analysis><summary>...</summary>` | 空 | 分析内容混入正文 |
| 91 / 129 | 截断视图中仅见 `<analysis>` 与 `</summary>`，完整响应与上同类 | 空 | 分析内容混入正文 |
| 12 | `@@\n\nWe have child mailbox reminder...`，无标签思考流 | 空 | 当前不做无标签猜测，作为已知限制 |

此外，首轮最终响应 23 被作为历史 assistant `content` 回放后，后续回合继续出现 `<thinking>` 正文字样，形成格式模仿的自强化链路。只修解析不改历史回放卫生，会延长污染。

### 1.2 现有解析链路缺口

- `internal/llm/adapter/openai.go` 只把 `delta.reasoning_content` / `delta.reasoning` 识别为推理内容；`content` 原样进入正文。
- `internal/llm/reasoning_helpers.go` 只识别 `reasoning_details`、`reasoning_content`、Codex `response_output_items` 等结构化字段。
- `provider.response_marker_rules`（`internal/agentconfig/marker_strip.go`）只删除字面量，不区分通道，无法把正文重新归入 reasoning。
- `deepSeekOpenAIAdapter.ReplayableOpenAIReasoningContent` 会对名称命中 DeepSeek 的模型补 `reasoning_content` 键；当历史 assistant `content` 本身混入 `<thinking>` 时，只补空键并不能阻止模型继续模仿污染格式。

### 1.3 目标

在不影响正常模型的前提下，通过**模型能力配置**显式开启“内联思考识别”，在响应归一化层完成：

1. 把配置的思考标签块从 `content` 路由到 reasoning 通道；
2. 保持 `tool_calls` 及参数完全不受影响；
3. 流式在 adapter 解析前完成，使 UI 实时显示为思考而不是正文；
4. 非流式在 assistant message 归一化时完成，使历史持久化与后续回放不再把思考当正文；
5. 对未闭合标签与 `<final answer>` 包装提供保守策略，优先避免吞掉最终答案；
6. 两套配置 UI 均可在模型级配置并保存这些字段。

## 2. 配置模型

### 2.1 `ModelCapabilitySpec` 新增 `inline_reasoning`

在 `internal/agentconfig/config.go` 的 `ModelCapabilitySpec` 增加：

```go
type InlineReasoningConfig struct {
    Mode           string   `yaml:"mode,omitempty" mapstructure:"mode" json:"mode,omitempty"`
    Tags           []string `yaml:"tags,omitempty" mapstructure:"tags" json:"tags,omitempty"`
    AnswerTags     []string `yaml:"answer_tags,omitempty" mapstructure:"answer_tags" json:"answer_tags,omitempty"`
    UnclosedPolicy string   `yaml:"unclosed_policy,omitempty" mapstructure:"unclosed_policy" json:"unclosed_policy,omitempty"`
}

type ModelCapabilitySpec struct {
    // ...
    InlineReasoning *InlineReasoningConfig `yaml:"inline_reasoning,omitempty" mapstructure:"inline_reasoning" json:"inline_reasoning,omitempty"`
}
```

配置位于 `providers.items.<provider>.model_capabilities.<model>.inline_reasoning`。模型卡（`model_cards.yaml`）与 provider 能力合并沿用现有 `ModelCapabilitySpec` 合并链路。

### 2.2 字段语义

#### `mode`

| 值 | 语义 |
|---|---|
| `off` / 空 | 关闭（默认）；保持当前行为 |
| `tags` | 仅使用显式配置的 `tags` / `answer_tags`，不注入内置标签 |
| `auto` | 内置默认标签集 ∪ 显式配置标签；推荐用于已知会输出内联标签的模型 |

内置默认值：

- 默认思考标签：`analysis`、`thinking`、`think`、`reasoning`
- 默认答案包装标签：`final answer`、`summary`

标签名大小写不敏感；配置值允许省略尖括号（`thinking` 与 `<thinking>` 等价），保存前规范化为小写去重列表。

#### `unclosed_policy`

只对“已进入思考标签但流结束仍未看到闭合标签”的块生效：

| 值 | 语义 | 说明 |
|---|---|---|
| `keep` | 未闭合思考块保留为正文；只有闭合的思考块进入 reasoning | 最保守，可能泄漏思考前缀，但不会吞正文 |
| `tool_calls` | 有 `tool_calls` 的响应把未闭合思考块归为 reasoning；无工具调用时保留为正文 | **开启时的默认策略**；覆盖 26/86/101/113/114，同时保护 23 这类最终答案 |
| `always` | 未闭合思考块一律归为 reasoning | 最激进，可能把混在未闭合块里的最终答案隐藏，仅在确认模型格式稳定后使用 |

### 2.3 推荐配置

```yaml
providers:
  items:
    magpie:
      model_capabilities:
        "fuhua-codex/deepseek-v4.1-flash-1214":
          reasoning_model: true
          inline_reasoning:
            mode: auto
            unclosed_policy: tool_calls
```

`tags` / `answer_tags` 留空时使用内置默认；需要精确控制时显式列出，例如：

```yaml
inline_reasoning:
  mode: tags
  tags: ["analysis", "thinking"]
  answer_tags: ["final answer", "summary"]
  unclosed_policy: tool_calls
```

## 3. 运行时判定与状态机

### 3.1 生效前提

内联识别只在以下条件同时成立时运行：

1. 当前生效模型（应用 `model_mappings` 后）解析到启用的 `inline_reasoning` 配置；
2. 当前响应没有非空的结构化 reasoning（`reasoning_content` / `reasoning` / `reasoning_details` 等）；已有结构化 reasoning 时不重复搬运正文；
3. 内容开头的控制标签属于生效标签集合（`auto` 内置 ∪ 配置，`tags` 仅配置）。

仅识别**消息开头（忽略前导空白后）的控制标签**；一旦进入普通正文，不再在正文中扫描标签，避免用户正文/代码块里讨论 `<thinking>` 时被误判。

### 3.2 标签形态处理

1. **闭合思考块**
   `<analysis>...</analysis>` / `<thinking>...</thinking>`：标签内文本归入 reasoning，闭合标签之后的文本回到正文。支持多个连续块，例如 `<analysis>...</analysis><summary>...</summary>`。

2. **答案包装标签**
   `<final answer>...</final answer>` / `<summary>...</summary>`：包装标签本身从输出中剥离，内部文本按正文处理。包装内若仍嵌套 `<thinking>` 等思考标签，继续按 `unclosed_policy` 判定：默认 `tool_calls` 在无工具调用时把未闭合块回落为正文，避免吞掉最终答案；只有 `always` 才会把未闭合嵌套块整体归为思考。

3. **未闭合思考块**
   根据 `unclosed_policy`：
   - `always`：进入标签后立即按 reasoning 输出，直到流结束；
   - `keep`：标签内文本先按待定缓冲，看到闭合标签才提交为 reasoning；流结束仍无闭合则作为正文输出；
   - `tool_calls`：先按待定缓冲，看到闭合标签或 `tool_calls` 增量即提交为 reasoning；流结束仍无闭合且无工具调用则作为正文输出。

4. **无标签内容**
   不做启发式猜测，原样保留。响应 12 的 `@@...` 思考流属于 v1 明确不处理的已知限制；后续若需覆盖，单独引入显式可选的保守启发式模式，默认保持关闭，避免误伤正常文本。

### 3.3 流式处理

- 在 `providercompat` 的 SSE 归一化链路加入每流独立的 `inlineReasoningNormalizer`，状态按 choice index 维护。
- 处理顺序：先做现有 `response_marker_rules` 字面量剥离，再做内联思考分流，最后执行各 providercompat adapter 的 chunk 归一化。
- 标签可能跨 SSE chunk 拆分，状态机保留有限尾部缓冲（最长标签长度）判定 `<...>` / `</...>`。
- 一个输入 chunk 可能同时包含思考段与正文段：允许归一化器输出多个 chunk，按顺序写入独立 SSE 事件；必要时把 `tool_calls` 保留在最后一个 chunk。
- 在 `[DONE]`、`finish_reason` 或流 EOF 时冲刷待定缓冲，确保 `tool_calls` 策略得到确定结论。
- 当前 `NormalizeStreamReadCloser` 在无匹配兼容 adapter 时直接 passthrough；启用 `inline_reasoning` 后即使 adapter 集合为空也必须进入流式归一化器。
- 归一化在 adapter `parseChunk` 之前把内容拆成 `delta.reasoning_content` 与 `delta.content`，于是现有 `OnReasoning` / `OnText` 回调自动正确分流。

### 3.4 非流式处理

在 `providercompat.Chain.NormalizeAssistantMessage` 中调用同一个纯文本状态机：

- 输入 `message.content` 与是否存在 `tool_calls`；
- 输出清理后的 `content`，以及提取出的 reasoning 文本；
- 若提取到 reasoning 且消息尚无结构化 reasoning，则写入 `reasoning_content`；
- 已有结构化 reasoning 时跳过，避免重复。

### 3.5 与历史回放的关系

- 新响应被正确分流后，assistant 正文不再包含 `<thinking>` / `<analysis>`，后续请求不会再把思考当正文回放。
- reasoning 回放继续由既有 `replay_reasoning_content` 契约控制（显式声明优先于 DeepSeek 名称启发式），本方案不改变该契约。
- 已被污染的历史消息不在加载时自动改写；如需继续旧会话，可后续增加一次显式历史修复/清理操作，或开启新会话。

## 4. 配置投影与读写链路

新增能力字段必须同步到以下位置，否则在 UI 保存/获取模型列表/id 刷新时会被静默丢弃：

1. `agentconfig.ModelCapabilitySpec` 与相关归一化/克隆工具；
2. `modelcard/merge.go` 的补空合并、字段名列表、语义相等比较、空值判断；
3. `agentconfig/provider_persistence.go` 的 YAML 序列化与空条目判断；
4. `llm.CloneModelCapabilitySpec` / `providercompat.cloneCapabilitySpec`；
5. `providerops.ChatWebConfigModel`、`providerops.ModelCapabilityView`、`providerops.ModelCapabilityIsEmpty`、`providerops.ModelMetadata` 与 `MatchMetadata` 投影；
6. `cmd/aicli/commands/web_config_handlers.go` 的 `chatWebModelCapabilityUpdate` 与 `mergeModelCapabilityUpdates`；
7. `frontend/src/types/runtime/provider-ops.ts`（以及 `RuntimeModelCapabilitySpec` 如需只读消费）；
8. `frontend/src/components/workspace/settings/runtime-provider-domain-editor/model-capability-draft.ts`；
9. `backend/cmd/aicli/commands/web/js/provider-editor.js` 的草稿、回显、元数据合并、空判断、摘要、面板渲染与保存载荷。

## 5. 两套配置 UI

### 5.1 frontend（Runtime Settings → Providers → 模型配置）

在单模型详情面板（`provider-model-detail-panel.tsx`）增加“内联思考识别”配置区：

- 模式：`未启用` / `自动（内置标签 + 自定义）` / `仅配置标签`
- 思考标签：逗号/空白分隔文本，例如 `analysis, thinking`
- 答案包装标签：例如 `final answer, summary`
- 未闭合策略：`保留正文` / `工具调用时归为思考`（默认） / `始终归为思考`
- 说明：仅在模型未返回结构化 `reasoning_content` 时生效；留空/关闭即不改变现有行为。

草稿读写规则：

- 空/`off` 草稿不写 `inline_reasoning` 节点；
- `mode: auto/tags` 且字段非空时写入 `inline_reasoning`；
- 未知扩展字段继续走 `extraFields` 原样回显保存；
- 模型列表摘要可显示 `内联思考` chip。

### 5.2 aicli micro web client（配置弹窗 → 模型编辑器）

在 `web/js/provider-editor.js` 的模型能力面板增加同一组控件：

- `inline_reasoning.mode` 下拉框
- `inline_reasoning.tags` 文本输入
- `inline_reasoning.answer_tags` 文本输入
- `inline_reasoning.unclosed_policy` 下拉框
- 草稿往返、从 `/web/api/config` 快照与 `fetch-models` 元数据回显、保存到 `POST /web/api/config/providers` 的 `model_capabilities.<model>.inline_reasoning` 字段；
- `modelSummaryChips` 显示内联思考状态；空草稿不写入。

## 6. 风险与边界

1. **误判正文**：只在消息开头识别控制标签，且默认关闭、需模型级显式启用；正文中出现的 `<analysis>` 等不处理。
2. **未闭合标签吞正文**：默认 `tool_calls` 策略只在存在工具调用时把未闭合块归为 reasoning；纯最终答案保留为正文。
3. **流式延迟**：`keep` / `tool_calls` 对未闭合块需等待闭合、工具调用或 EOF 才能确定，流式期间思考段可能延迟显示；`always` 立即输出但风险更高。
4. **多块/标签跨 chunk**：状态机保留标签尾部缓冲并支持一个输入事件拆出多个输出事件。
5. **无标签思考**：v1 不识别，避免引入语言启发式误判；如需处理可在后续配置中单独新增显式策略。
6. **历史污染**：新配置只治新响应；旧会话已落盘的 `<thinking>` 正文仍会继续回放，需要新会话或后续显式修复。

## 7. 验证清单

- 后端配置序列化/合并/克隆：`inline_reasoning` 在各层不丢失，空配置不生成噪音节点；`ModelCapabilityView` / `ModelMetadata` 完整投影。
- 流式状态机单测：
  - 闭合 `<analysis>...</analysis><summary>...</summary>`（analysis→reasoning，summary→content，包装标签剥离）；
  - 跨 chunk 拆分的开启/闭合标签；
  - 未闭合 `<thinking>` + `tool_calls` 在 `tool_calls` 策略下归 reasoning，工具调用参数不变；
  - 未闭合 `<thinking>` 无工具调用在 `tool_calls` 策略下保留正文；
  - `<final answer>` 包装完整正文；
  - 已有 `reasoning_content` 时不重复搬运；
  - 正文中出现标签字面量不误判；
  - `mode: off` 行为完全不变。
- 非流式 `NormalizeAssistantMessage` 同上。
- `providerops` 视图与 `web_config_handlers` 合并/清空测试。
- frontend Vitest：`model-capability-draft` 往返/清空/合并、详情面板字段渲染。
- micro web：`node backend/scripts/verify-micro-web-model-editor.mjs` 回显/编辑/保存全链路。
