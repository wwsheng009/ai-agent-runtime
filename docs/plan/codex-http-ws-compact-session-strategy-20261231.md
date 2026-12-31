# Codex 多轮请求对齐与压缩后会话策略优化方案

状态：待实施，2026-12-31。范围：Codex Responses 的 HTTP/SSE、WebSocket、AICLI 和 Runtime，配置覆盖 frontend 与 AICLI Micro Web Client。下文配置是提案，不是已发布选项。

## 1. 决策与证据

默认按 Codex 的方式**保留线程、切换上下文窗口**；需要彻底隔离历史时，按模型选择**新建上游会话**。两种策略都保留本地聊天记录、授权边界和任务归属。传输协议不能决定消息语义，不能用禁用 WebSocket 或伪装客户端来代替正确的历史重放。

| 观测样本 | 已证实 | 不能据此推出 |
|---|---|---|
| `session_20261231120032_8BDJiNpE` | 两次 custom 后重新握手；首业务帧带 ID，本地不同 ID 的模拟验证来源是新连接的预热 | 复用了压缩前的响应 ID |
| `session_20261231130245_1nJbbu6k` | 关闭预热，检查时 60 次请求成功，两次检查均 below_limit | 已复现压缩后的报错 |
| `magpie_codex` / `mdkj/gpt-6.1-sol` / xhigh，Codex CLI 0.180.0 与 `aicli-2x.exe` | 同一网关 HTTP SSE，三轮标记回忆、各自强制压缩后均答对，无 previous_response_id | 已确认“无法核实前置对话”的唯一根因 |

实测是客户端到网关边界，不是网关内部。Codex 样本在第四轮前生成摘要，仍带早先用户输入；AICLI 在第三轮前写交接文件并换身份，读文件后答对。两者机制不同，不能以答对推断输入等价。AICLI 首次试跑因交接写入审批失败，不计成功；业务 xhigh 不代表交接也用 xhigh，需独立核查 `compact_reasoning_effort`。

## 2. 模型配置契约

新增 `providers.items.<provider>.model_capabilities.<model>.compact_session_strategy`，Go 字段 `CompactSessionStrategy`，前后端共享枚举。它只决定**压缩成功后如何继续**；`auto_compact_mode` 仍决定如何生成压缩结果，阈值、轮数、推理强度和是否启用自动压缩不变。手动压缩、轮前、轮内、超限恢复共用同一解析器。

```yaml
providers:
  items:
    magpie_codex:
      model_capabilities:
        "mdkj/gpt-6.1-sol":
          auto_compact_mode: auto
          compact_session_strategy: codex
        "example-file-handoff":
          auto_compact_mode: custom
          compact_session_strategy: new_session
          auto_compact_prompt: "把目标、已验证证据和未完成事项写入 {{file}}"
          auto_compact_resume_prompt: "阅读 {{file}}，继续未完成事项"
```

- 仅 Codex 生效。显式模型值优先于 `*`，未设置默认 `codex`。空值表示继承，清除时移除 YAML 键，不将有效默认值反写为用户选择。拒绝未知枚举和非 Codex 新增值，错误指向完整字段路径。
- 旧配置迁移：升级前已有 `custom` 且没有任何显式策略时，保留原新会话行为。通过版本化、幂等迁移标为 `new_session`，首次保存前展示兼容来源；新建模型默认 `codex`。区分已迁移和主动清空，不靠每次读取 `custom` 永久推断。旧活动窗口按已提交策略恢复，修改配置从下次成功压缩生效。
- `auto/summary/deterministic` 均可使用任一策略。`custom` 继续校验写入和续接提示词；`codex + custom` 只改变交接载体，不换线程。`native` 的不透明结果不能跨线程重放：显式 `native + new_session` 在配置和运行时拒绝，`auto + new_session` 优先选可移植摘要并报告原因，禁止静默切换身份。

## 3. 压缩事务与两种恢复路径

| 行为 | `codex`（默认） | `new_session`（可选） |
|---|---|---|
| 上游身份 | 保留 Thread/Root、Session-Id 和基础缓存键；不再单纯因 epoch 追加会话后缀 | 创建并持久化一次新的 Thread/Root UUID，Session-Id 与缓存键同步切换，重建上游轮次关联 |
| 窗口 | 窗口号递增，更新 Window-Id 和 turn metadata | 新线程从窗口 0 开始，本地压缩代次仍递增 |
| 恢复输入 | 稳定指令、预算内的原始用户意图、摘要或合法原生块、未消费输入；最新任务只出现一次 | 稳定指令、可移植摘要或已验证文件的续接指令、未消费输入；不带旧 assistant、推理密文、旧工具引用或旧会话纠偏文本 |
| 本地记录 | 完整审计历史与模型窗口分开持久化 | 同左，不能新建本地聊天或丢失本地任务 |

1. 冻结旧窗口身份和历史版本，用旧身份生成摘要或写文件。校验预算、工具调用与结果配对、未消费输入、文件写入回执。交接文件作为资料读取，不自动提升权限。无法读取时报告失败，不宣称已继承。
2. 将替换历史、策略快照、上游线程及窗口号、进度和代次一次提交。取消、审批拒绝、并发版本冲突、保存失败均保留旧窗口，不提前清空可用连接状态；重试不得重复生成已提交身份。
3. 提交后废弃旧增量基线、路由令牌及相关预热。WS 握手身份或窗口变化时重连；两种模式首个业务请求均全量发送新窗口、不带 `previous_response_id`，不链接空预热响应。后续只在同连接代次、同窗口、完整输入输出前缀吻合时增量。HTTP 保持 `store=false`，不依赖服务端保存的历史。
4. 恢复、重启和再次压缩读取已提交身份；迟到的旧流不得覆盖新窗口。区分逻辑线程、缓存键和物理连接，保留既有账号、模型和工具路由隔离。

## 4. 请求对齐优先级

- P0 消息来源：`backend/internal/contextreconcile/reconcile.go:97` 的 correction 和 `backend/internal/contextmgr/manager.go:1141` 的 recall 不应假冒模型回答。内部运行状态优先不发送；必要事实按来源标记为上下文，外部资料不提升为开发者指令。只重放真实 assistant 输出。旧记录按本地元数据过滤，不按正文猜测。实测换线程后曾发送带旧本地 ID 的合成 assistant。
- P0 前缀：`backend/cmd/aicli/commands/chat_team_directory.go` 将 HTTP 的 `available_teams` 也放入稳定指令区。实测第 2→3 轮相同前缀 Lite 6/7、标准 4/5、Codex 9/9。目录未变应完整追加，目录变化应显式失效，不把动态消息移到每轮末尾。
- P1 身份与格式：`backend/internal/llm/adapter/codex_identity.go`、`codex.go`、`codex_output_evidence.go`。对齐 SSE Accept、Thread/Window/Turn 与 `client_metadata` 一致性；保留真实客户端来源和授权，禁止复制其他客户端令牌。实测 `identity_mode: full` 与模型 `use_responses_lite: false` 可补齐主要身份头并改用顶层 tools、summary=auto，仍不能解决前缀变化。保留明确的 Lite 兼容选项，独立灰度，不与压缩开关绑定。核查真实输出 id、phase、status、空 logprobs 与 metadata 映射，区分语义等价和逐字段一致。
- P1 实施入口：`backend/internal/compactruntime/runtime.go`、`handoff.go` 不再由 custom 无条件分配新线程；`backend/internal/llm/session_context.go`、`backend/internal/agent/compaction_checkpoint.go`、`backend/internal/chat/request_session.go` 统一身份解析和落盘；`codex_continuation.go`、`codex_policy.go` 管理窗口边界。

## 5. 设置界面与持久化

两个前端均在模型编辑器“自动压缩模式”旁新增“压缩后会话”选择器：继承（显示有效值和来源）、沿用会话（Codex 默认）、新建上游会话。说明新会话不会删除本地记录，只依赖交接资料。非 Codex 隐藏；不兼容组合显示原因并阻止保存，不静默改选。不因切换策略清空 custom 模板。

| 层 | 改造点 |
|---|---|
| 后端 | `backend/internal/agentconfig/config.go`、`provider_persistence.go`、模型配置 API 和有效能力合并。覆盖读取、校验、稀疏更新、清除、仅含该字段的模型节点、刷新保留、热加载；返回配置值和有效来源，旧客户端漏传不清空。 |
| frontend | `frontend/src/types/runtime/provider-ops.ts`，`runtime-provider-domain-editor/` 下 `model-capability-fields.ts`、`model-capability-draft.ts`、`provider-model-compact-fields.tsx`、`model-capability-summary.ts`，联动表单工具、模型列表、脏值、重置、保存和中英文文案。 |
| AICLI Micro Web Client | `backend/cmd/aicli/commands/web/js/provider-editor.js` 同步选项、空草稿、已有模型回填、刷新合并、摘要、字段绑定、校验和保存载荷；验证嵌入式页面重新构建后可用。 |

## 6. 验收与上线

1. Go 表驱动：模型覆盖、通配继承、清除、旧 custom 迁移两次、无效组合；用模拟上游记录真实 HTTP 请求和 WS 握手及帧，覆盖两策略、预热开关、连续两次压缩、重启恢复、提交失败与迟到响应。断言无旧 ID、无合成 assistant、无孤立工具结果、无用户输入重复或丢失。
2. 双端往返：frontend 设置新会话→微型客户端重载并切回默认→frontend 清除继承→重启验证；检查模型刷新、切换模型、只改其他字段和旧客户端更新均不丢值。检查移动端、键盘和中英文提示。
3. 真机回归：同一网关、模型和 xhigh，固定工具权限，分别测普通三轮和第三轮前强制压缩。前两轮各提供一个随机标记，仅回复确认；第三轮不泄露答案，按顺序回忆。另测轮内工具后压缩。记录交接实际强度、压缩完成事件、文件读取结果和上游响应；未触发、审批失败、降级必须分开统计。另选明确支持 WS 的模型测 WS，不将 HTTP 结果外推。
4. 仅记录脱敏请求关联号、策略来源、窗口代次、历史项类型及前缀长度、连接是否新建、前置 ID 是否存在及来源、错误层和错误码。不保存密钥、原文或推理密文。出现目标提示时区分网关错误、模型文本和本地渲染，按时间关联。未复现不宣称根因已修复。
5. 先落观测与测试，再改消息投影、双策略和持久化，最后同步两个设置端。按模型灰度；回退仅影响下次压缩，不将现有窗口重新绑定旧线程。同步 `docs/compact/README.md` 与模型配置示例。
