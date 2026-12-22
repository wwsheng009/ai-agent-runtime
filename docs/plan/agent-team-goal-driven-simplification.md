# Agent 配置复用与目标驱动 Team 简化方案

> 状态：部分实施（后端主路径）；本文件同时记录本轮已交付能力与仍未完成的入口/验证边界。
> 当前实现基线：[Team 功能架构与实施状态](../architecture/team-architecture.md)。本文定义下一步简化方向，不覆盖基线中的现状说明。

## 1. 结论与范围

**先让带配置的 Agent 可直接调用，再让 Team 接收目标并协调这些 Agent；不要让用户先配置一套工作流系统。**

用户只需要理解：

- **Agent**：保存好的角色配置，包括 prompt、工具、技能、模型偏好和约束。
- **Team**：一个负责人、若干引用已有 Agent 的成员，以及协作说明。
- **Run**：将目标交给 Agent 或 Team 后产生的一次执行记录。这里是产品体验的统称，不要求普通 child session 改存到 `team_runs`。

两条最短使用路径：

```text
选择 Agent + 任务 → 创建独立执行会话 → 返回结果
选择 Team + 目标 → Lead 规划 → 用户批准 → 成员协作 → 返回团队结果
```

本方案简化的是角色配置、调用入口和认知职责，不是删除权限、任务账本、预算、审批或持久化。普通子 Agent 与 Team task 的身份、结果协议和生命周期仍然区分。

### 1.1 本轮优先做什么

1. Agent Definition 和 Team Profile 复用同一套配置解析、prompt 装配和执行策略应用逻辑。
2. 普通 Agent 调用可以明确选择已有角色；Team 成员引用同一角色，不再重复维护 prompt。
3. Team 默认按目标工作，由 Lead 规划和协调；Workflow、Plan Registry 等成为可选高级能力。
4. 复用现有 Product Run 草稿、Plan Edit/CAS、Preflight、Start freeze 和执行内核。

### 1.2 暂不做什么

- 不重写 Orchestrator、Session Actor、lease/fencing、mailbox 和任务结果落账机制。
- 不增加独立的 Composer → Planner → Lead 多层 Agent 链，也不新建第三套角色注册表。
- 不要求使用目标驱动模式的用户创建、发布 Workflow 或管理 Plan Registry。
- 不在第一版支持任意运行中改图、自动增权、跨 Team 调度和 Team-scoped Memory。
- 不删除既有 Workflow/Blueprint/Profile/Plan 表、API 或历史 Run。

## 2. 当前问题与源码事实

> 本节记录方案提出时的基线事实；已落地的后续实现与验证以 §11.1 为准。

“当前没有使用起来”是产品使用反馈，不等于执行内核不存在；也不能仅凭已有测试推断入口足够易用。

| 当前事实 | 证据 | 本方案处理 |
| --- | --- | --- |
| `subagent_spawn` 已有 `agent_type`，可引用 portable Agent Definition | `backend/internal/toolbroker/subagent_tool_definitions.go` | 不是从零增加配置能力，而是补齐统一目录、明确引用、装配一致性和可见诊断 |
| Agent Definition 已有角色正文、工具/技能、模型、权限、只读等字段 | `backend/internal/agentdef/definition.go`、`build.go`；`.agents/agents/` | 保留文件配置来源，统一成运行时配置投影 |
| Team Profile 也有 role prompt、工具/技能、模型、输出和上下文策略 | `backend/internal/team/teammate_profile.go`、`team_profile_registry.go` | 作为同一解析链的另一来源，不强迫用户再复制成 Agent 文件 |
| Team Blueprint 已有 Lead、members 和可选 Workflow 引用 | `backend/internal/team/team_blueprint.go` | 以现有 TeamDefinition 为存储基础，增加目标驱动准备路径，而非新造 Team 产品对象 |
| 成员任务已经通过 Session/AgentControl 执行，并注入 Team task 身份 | `backend/internal/team/teammate_runner.go` | 统一角色实例化逻辑，保留 Team 结果合同 |
| Run 草稿已有计划编辑、CAS 和启动快照冻结 | `backend/internal/team/product_resources.go`、`team_run_plan_sqlite.go` | 初始规划结果接入这里，不直接写 legacy Task |
| legacy `LeadPlanner.InitialPlan` 输出旧任务结构，并可能物化旧 Task | `backend/internal/team/lead_planner.go` | 可参考规划职责，但不能直接当作 Product Run planner 接线 |

诊断：主要复杂度来自**角色配置重复、产品对象暴露过多、规划/委派职责不清**，不是“需要再补更多配置管理组件”。

注意：已有 `agent_type` 不足以证明所有宿主都完整加载了角色正文、工具、技能和模型。实施第一步须用 CLI/API 实际调用测试建立字段接线矩阵，缺失项按实测修复，不能先断言全部正常或全部缺失。

## 3. 目标架构：一种 Agent 配置，两种使用方式

```mermaid
flowchart TB
  Parent[当前 LLM Agent / 用户]
  Catalog[统一角色目录与解析\nAgent Definition / Team Profile]
  Direct[单项委派]
  Team[Team：Lead + 成员引用 + 协作说明]
  Lead[Team Lead\n理解目标 / 规划 / 审核 / 汇总]
  Draft[Run 草稿计划\n校验 / CAS / Preflight]
  Approval[用户明确批准 Start]
  Runtime[现有 Team Runtime\n任务账本 / 调度 / lease / budget]
  Workers[成员 Agent 独立会话\n同一配置装配链]
  Result[结构化结果 / 持久化总结\n父会话结果投递]

  Parent --> Direct --> Workers
  Parent --> Team --> Lead --> Draft --> Approval --> Runtime
  Catalog --> Direct
  Catalog --> Team
  Catalog --> Workers
  Runtime --> Workers
  Workers --> Runtime
  Runtime --> Lead
  Runtime --> Result --> Parent
```

图中的 Lead 是角色与认知职责，不是新执行器；规划、审核和汇总都运行在现有 LLM/Session 基础上。图中未画出的鉴权、隔离和持久化继续由 Runtime 负责。

### 3.1 两种调用的共同点与差异

| 内容 | 单独调用 Agent | 在 Team 中调用成员 |
| --- | --- | --- |
| 角色配置来源 | 统一角色引用 | 同一个统一角色引用 |
| 执行基础 | 现有 child/session actor | 同类 session actor，经 TeammateRunner 调用 |
| prompt | 角色配置 + 当前任务 | 角色配置 + Team 说明/目标 + 当前任务 + 有界协作上下文 |
| 权限 | 不超过调用方/宿主授权 | 再受 Team 限制，不能因入 Team 而增权 |
| 结果 | 沿普通 child 结果协议返回 | 带 task identity/fencing，按 Team outcome 协议落账 |
| 会话 | 每次新建或明确复用 | 每个成员绑定独立执行容器，按既有调度串行/并发规则工作 |

**共享配置与装配代码，不自动共享活跃会话、对话历史、权限批准或凭据。**

### 3.2 谁负责协调

- 简单委派：当前 Agent 直接协调子 Agent，无需升级为 Team。
- 整体交给 Team：当前 Agent 是委托方，指定的 Team Lead 是唯一认知协调者，父 Agent 不重复拆解并逐项派单。
- Lead 负责工作决策；Runtime 负责合法性检查、任务调度和事实状态。Lead 不能用一段总结宣告任务完成。
- Lead 不是无限常驻循环。它在规划、审核/集成任务、阻塞处理和终态总结等明确节点被调用；消息唤醒沿用现有机制，不新增第二套轮询协调器。

## 4. 统一 Agent 配置，不统一所有运行状态

### 4.1 角色引用与解析结果

增加一个明确的角色引用语义，名称暂用 `agent_ref`。方案提出时它不是 `subagent_spawn` 的已有参数；当前实现已在 `subagent_spawn` 支持显式 `agent_ref`（见 §11.1）。Team Blueprint 发布侧从未接通；2026-12-19 减法优化已删除 Blueprint `agent_ref` 半接入字段，Team 成员角色统一走已发布 Team Profile 引用。

```json
{
  "source": "team_profile",
  "key": "architecture-reviewer",
  "version": 1
}
```

- 来源区分 builtin、user/project Agent Definition、profile 中的 Agent、Team Profile，不能仅按同名字符串猜测来源。
- Team Profile 带 registry ID/key 与固定 revision；文件配置没有 registry revision 时，记录来源、规范化内容快照和 content hash，不伪造版本号。
- owner/workspace 来自可信会话；项目角色仅在 folder trust 和访问策略允许时发现、加载。
- 保留旧 `agent_type` 兼容入口，内部解析到同一结果；不能在未验证影响前改变旧调用语义。新显式 `agent_ref` 必须解析成功，否则返回明确错误，不能悄悄退化成 general。
- 列表、调用、Team 发布和预览应使用相同发现范围与身份边界，避免“看得到但实际加载的是另一个同名角色”。

统一解析结果可沿用并扩展现有 `agentdef.Binding`，或增加一个轻量内部数据投影；不是独立服务或新 registry。必须完整保留：

| 配置部分 | 共同表示与要求 |
| --- | --- |
| 来源 | 类型、稳定 ID/key、版本或内容 hash、实际来源诊断 |
| prompt | role prompt、prompt mode，以及 Team Profile 的职责/专长/输出规范等结构化信息 |
| 工具/技能 | allow/deny、required/preferred、继承规则；缺少 required skill 时明确失败 |
| 路由 | 模型偏好和推理强度；由现有 route resolver 校验，记录实际选择和回退 |
| 执行限制 | read-only、sandbox、轮数/上下文限制；受父会话和 Runtime 上限约束 |

不要为了套用较窄的 Definition 结构而丢弃 Team Profile 的 review/output/context 字段；也不要把实际工具策略只写进 prompt。既有 Team prompt composer 负责可解释文本，不是权限授予器。

### 4.2 一条装配链

```text
解析明确的角色引用
  → 获得规范化角色配置及来源快照
  → 合并调用方限制与 Team 限制（只能收窄）
  → 装配角色 prompt / task context / 工具技能策略 / 模型路由
  → 用现有 Session 工厂创建执行容器
  → 记录实际加载来源与配置摘要
```

角色正文只注入一次。`promptMode=full` 只能影响角色片段，不得替换 Runtime 安全指令。工具和技能的有效集合受实际可用能力、父会话授权和各层限制共同约束；显式路由输入也不能绕过模型支持列表和运行时策略。

配置更新不能改变运行中的角色：单 Agent 在调用准入时捕获配置快照；Team 在发布/草稿准备中解析并固定成员配置，启动冻结后只读快照。权限被撤销时仍按实时安全策略拒绝，不能用旧快照恢复已撤销授权。

### 4.3 渐进复用，避免大迁移

1. 先使已有 Team Profile 可作为普通 Agent 角色调用，并让两条执行路径复用解析/装配逻辑。
2. 再支持 Team 选择已有文件 Agent Definition；来源快照进入版本化 Team/Run envelope。
3. 方案提出时 Blueprint 成员只有 `profile_ref`，不能声称已经支持任意 `agent_ref`。2026-12-19 减法优化决定不为 Blueprint 引入第二套角色引用：已删除未接通的 `agent_ref` schema、校验、序列化兼容分支和预留快照字段，成员继续只通过 `profile_ref` 引用已发布 Team Profile；普通子 Agent 仍保留 `subagent_spawn.agent_ref`。
4. 文件与 registry 是配置来源，运行快照是审计副本；不在每次调用时自动复制出一条可独立编辑的新 Profile。
5. 第一版保留两种存储格式，统一读和运行语义；后续只有存在明确维护收益时才讨论存储迁移。

## 5. Team 定义与调用入口简化

### 5.1 普通 Team 只需这几个输入

- 名称、用途。
- Lead Agent 引用。
- 成员 Agent 引用及稳定 member key。
- 团队协作说明，例如“并行审查，Lead 集成结论，有争议先交换证据”。
- 预算、最大并发等有安全默认值的限制。

Workflow 是可选项，Plan 是每次 Run 的执行产物，不是普通用户必须先创建的独立资源。版本、快照和 CAS 继续保留，由入口在内部处理。

建议区分两种明确模式：

| 模式（待实现契约） | 用途 | 计划来源 |
| --- | --- | --- |
| `goal_driven` | 将新目标交给有专业分工的团队 | Lead 基于本次目标生成 Run-scoped 初始计划 |
| `workflow` | 已有固定工序或门禁流程，需要重复执行 | 沿用确定性 Workflow 编译，AI 优化为可选操作 |

新简易入口默认 `goal_driven`；已有模板和历史 Run 保持原模式及行为，不能在升级后静默改为 LLM 规划。用户已有固定 Workflow 时，不为“使用 AI”而额外重复生成一次计划。

### 5.2 简化模型可见调用面

单 Agent 的目标体验：

```text
subagent_spawn(已有角色引用, 任务)
```

Team 的目标体验：

```text
team_run_create(已选 Team, 目标)
  → 内部准备成员配置、Lead 计划和预检
  → 展示 Run 草稿及确认内容
team_run_start(run_id, expected_version)
  → 用户一次性批准后启动
team_run_status / team_wait
  → 观察任务、阻塞和最终结果
```

以上是目标交互，不是允许向当前工具传入未支持字段。优先扩展已有 create/prepare 链，必要的草稿计划修订操作只提供薄封装；不再创建一套平行的 `team_execute`、`team_spawn` 入口。

Profile/Workflow/Definition 的 list/read/create/update/publish 等管理工具保留给配置场景，不要求一次普通委派遍历整套工具。按明确操作上下文组织目录和工具可见性，不能依赖模型自行猜测隐藏参数。

“输入目标后内部准备”不代表隐式启动：准备可能调用 LLM 并产生费用，应明确展示；生成计划失败时保留可诊断草稿，不启动执行。Start 的显式批准仍不可被权限模式、模型参数或预先授权绕过。

## 6. Team Lead 规划与协调

### 6.1 规划就是 Lead 的一个阶段

不建设独立的 Product AI Planner 产品栈；保留必要的结构化规划适配器，将它视为 Lead 能力。

输入由服务端组装：本次目标、固定的团队成员配置及 member key、协作说明、路径边界、任务/预算上限，以及可选的用户补充背景。第一版不默认扫描整个仓库，也不注入全部父会话历史。

输出复用 `TeamPlanConfig`：任务、成员分配、依赖、交付物、验收条件、可选 Gate 与 limits；另外返回简短理由、待确认事项和服务端 findings。LLM 不输出运行 session、lease、fencing token、身份授权或“已批准/已启动”状态。

### 6.2 首版采用“先规划，后批准并冻结”

1. 创建目标驱动 Run 草稿，固定角色来源与目标；必须防止空草稿被当成有效的空任务图直接启动。
2. 使用 Lead 配置进行一次受限规划调用。此时还没有 active Team task：禁用执行工具/技能、不要求 `complete_task`，只返回提案；不假装成已启动的 worker。
3. 严格解析 JSON，并检查 DAG、成员、角色、路径、任务数、limits、门禁及 Lead 集成任务。模型不得削弱 Team 强制 Gate 或权限。
4. 提案先展示，不直接改执行状态。用户接受或编辑后通过现有 Run Plan Edit/CAS 写入；保存提案来源与最终应用内容之间的审计关联。
5. 对应 `base_run_version` 和角色快照发生变化时，拒绝过期应用并要求重新确认。应用/网络重放须可识别，不能靠读取最新版本后再次覆盖来“自动解决”冲突。
6. Preflight 后，用户明确批准 Start；冻结精确计划及成员配置，交给现有 executor。

第一版可将应用结果作为 Run-scoped override，复用 manual Plan Edit 语义，另外记录 AI provenance；不能冒充确定性 `compiled` 来源。若新增来源枚举，必须同步快照校验、预览、启动和迁移测试。

现有 `UpdateTeamRunPlan` 具备 CAS，但其请求目前没有完整的提案幂等/来源字段。实施时需补充最小审计与重放契约，不能把“已有 CAS”误称为所有这些条件都已满足。


### 6.3 启动后由 Lead 协调，Runtime 执行

- 初始计划包含成员工作项及必要的 Lead 审核/集成工作项。Lead 使用自己的固定角色配置工作；不能只给 worker 加角色 prompt，而让 Lead 仍退化成无配置的通用会话。
- Runtime 按依赖调度，成员用 `team_task_report` 回报结构化结果。Lead 通过任务上下文、依赖结果和 mailbox 获得有界上下文，不依赖父 Agent 逐项转述。
- 需要审核时，将审核作为显式任务或既有 Review Gate；需要返工时复用 bounded fix cycle。不能靠 Lead 在聊天中说“通过”替代门禁状态落账。
- 成员失败、blocked 或 handoff 必须保留真实状态及原因。原计划内可处理的工作由现有机制继续；涉及新增范围或任意改图时，首版转为可审核的新 draft attempt，重新经过校验和启动批准，不修改旧 execution snapshot。
- 现有 legacy 自动 replan 路径不能未经适配直接用于新模式；新增模式必须明确限制其可写范围，避免冻结计划之外生成未审计任务。
- 最终状态由 Runtime 根据任务、门禁和控制事件判定；Lead 负责总结，不决定数据库中的终态。总结失败、降级正文、任务失败分别显示，沿用现有 summary 与父会话持久化投递规则。
- 同一时刻不要让规划调用、集成任务和总结争用同一个 Lead session。沿用 session-aware 调度与准入；准备阶段的受限规划调用不继承执行会话的工具授权。

### 6.4 不改变的控制面

即使用户只输入“团队 + 目标”，以下机制仍必须存在于内部：可信身份与 workspace、folder trust、权限上限、角色快照、Plan 校验、CAS、用户批准、依赖调度、并发与路径冲突、lease/fencing、预算、取消、事件和结果持久化。

当前 `legacy Team` 仍是执行权威，Product Run 是快照与生命周期投影。本方案不同时推进执行权威迁移，不引入第二套任务真相或第二个调度循环。

## 7. 组件复用与最小增量

下表是代码职责映射，不要求每行新建一个包或服务。优先用现有模块内的小接口与纯函数完成。

| 责任 | 复用位置 | 最小增量 |
| --- | --- | --- |
| 角色发现、解析与运行配置 | `backend/internal/agentdef/`、Team Profile registry | 统一引用、Team Profile adapter、明确错误和来源快照；不新增第三个角色 registry |
| 单 Agent 角色调用 | `backend/internal/toolbroker/subagent_tool_definitions.go`、`broker.go` | 明确选择来源，传递完整配置；保持旧 `agent_type` 兼容 |
| Actor 与策略装配 | `backend/internal/runtimehost/assembly.go`、CLI/API 宿主接线 | 共用配置应用逻辑；对 prompt、skill、tool、route 建立字段级一致性测试 |
| Team 配置 | `backend/internal/team/team_blueprint.go`、现有 Definition 存储 | 简易表单投影与明确模式；必要的角色引用 schema 扩展 |
| 目标准备与 Lead 规划 | 现有 LLM runtime、Team plan 类型、Run create/plan edit 链 | 受限规划 adapter、严格解析、校验及来源审计；不直接调用 legacy planner 自动落任务 |
| 执行及结果 | Orchestrator、TeammateRunner、mailbox、gate、terminal reconciliation | 尽量零改内核；接收统一角色快照，验证新模式边界 |
| 使用入口 | 现有聊天工具、Team 界面与目录 | 角色选择、目标输入、准备进度、统一确认内容和结果展示；管理配置留高级入口 |

普通 child 继续使用 `subagent_*` 生命周期及结果通道，Team 成员继续使用 `team_*` 任务/协作通道。共用 Session 工厂和角色配置，不等于把两套身份和完成协议混合。

## 8. 一个完整使用例子

用户事先保存“架构审查员”“测试审查员”和“审查负责人”三个角色；Team 引用它们，无须再次复制 prompt。

**单独调用**：当前 Agent 把“检查错误分支覆盖”交给测试审查员。角色配置被明确解析并记录，独立会话执行，结果按普通 child 协议回到当前 Agent。

**团队调用**：用户说“让审查团队检查这次改动，重点关注接口一致性”。

1. 当前 Agent 选择 Team 并传递目标，不再自己维护三份成员 prompt 和逐项派单。
2. Lead 基于成员能力提出架构审查、测试审查及 Lead 集成计划，依赖和读写边界由服务端校验。
3. 用户看到目标、成员、计划摘要、模型选择和限制，确认计划并明确批准 Start。可在一个确认流程中编排草稿应用和启动，但仍是分开的 CAS 写入与一次性启动审批；冲突或拒绝时不得继续。
4. Runtime 创建成员执行会话、并行派发无冲突工作；Lead 集成任务在所需依赖满足后执行。
5. Runtime 持久化任务结果、门禁和总结，并把最终报告送回来源会话。失败时展示哪一环失败，而不是只返回“团队完成”。

用户无需手动管理 Workflow、Plan Registry、session ID、lease 或内部 Team 投影 ID；高级用户仍能查看计划和审计信息。

## 9. 分阶段实施与验收

按能交付的最短链路推进，不要求先完成所有引用格式、界面和规划扩展。

| 阶段 | 交付物 | 退出条件 |
| --- | --- | --- |
| P0：调用基线核实 | CLI/API 下现有 Agent Definition 与 Team Profile 的字段接线矩阵、最小调用用例 | 能明确列出 prompt/tool/skill/model 的真实加载行为与缺口，而不是仅看 schema |
| P1：配置角色直接调用 | 统一解析/装配；普通子 Agent 可明确引用已有 Team Profile，保留 Agent Definition | 单角色调用实际生效，错误来源明确，权限不扩大，CLI/API 一致 |
| P2：Team 成员复用 | 成员使用同一配置投影，按需加入文件 Agent 引用及快照兼容 | 同一个角色单独调用和 Team 调用具有相同角色配置，差异仅为 Team/task 上下文与限制 |
| P3：目标驱动闭环 | 简易 Team 定义、Lead 规划、草稿审核/CAS、启动批准、执行和最终结果 | 用户不管理 Workflow/Plan Registry，即可把目标交给 Team 并收到结果 |

P3 的技术顺序：先实现并测试 draft 的规划状态与禁止空计划启动，再接 Lead 提案、校验与应用，最后接入口。不能先把 capability 声明为 supported 再等待接线；Lead 规划失败时不会回退为未经确认的默认执行。

### 9.1 必须通过的验收场景

1. **角色生效**：使用可识别的测试角色 prompt，验证单 Agent 和 Team 成员都获得该角色；工具/技能、输出规范、模型与只读限制分别有实际断言。不能只断言配置字段已存入 session。
2. **引用明确**：同名文件角色与 Team Profile 不串用；不存在、未授权、失效 revision、必需技能缺失有明确错误，不默默创建 general。
3. **安全边界**：不可信项目配置不被加载；角色声明或调用覆盖不能扩大工具、路径及权限；prompt 不能替代策略执行。
4. **版本稳定**：准备后角色源变化不影响固定快照；草稿并发修改后旧提案应用失败；启动后的快照不被修改。
5. **无隐式执行**：准备可以调用受限 LLM，但不创建任务执行副作用；拒绝 Start 后 worker 不执行；未完成规划的 draft 不能启动。
6. **协调实际运行**：Lead 规划 → 两个成员任务 → Lead 集成/审核 → 终态与总结 → 父会话消费报告，在 CLI/API 真实入口走通；不能只手工插入任务或事件代替。
7. **失败可解释**：覆盖无效模型/路由、规划超时、坏 JSON、非法 DAG、worker blocked/failed、预算耗尽、取消及 summary failed。任务终态与总结状态分别断言；不得把 `team_wait` 超时当成执行失败。
8. **重放与兼容**：重复准备/应用/启动不会重复派单；网络响应丢失可恢复同一操作；旧 `agent_type`、固定 Workflow、旧 Run 快照、普通 child 结果通道不回归。

测试先使用 fake provider 和独立临时 SQLite 验证确定性行为，再在隔离存储上用实际可用模型跑最短链路。后端优先 `GOMAXPROCS=2`、`go test -p 1` 的 targeted tests；最后补入口真实模型与浏览器验证。真实 provider 成功不能代替权限和并发回归，单元测试通过也不能代替实际用户闭环。

### 9.2 发布与回退

- 新模式按 capability/功能开关暴露，保留既有 workflow 模式。能力取决于所需 store、角色解析与 LLM runtime 接线，不能仅凭存在 handler 就宣称可运行。
- 首轮不批量改写 Profile/Blueprint/Run，也不清理旧表。确需 schema 扩展时采用向后兼容的新增字段与快照版本策略，先做隔离迁移演练。
- 关闭新模式后停止创建新的 goal-driven Run；已经启动的 Run 仍由其快照和原执行内核完成或被用户取消，不能中途切换执行语义。
- 跟踪角色加载失败、准备耗时/费用、规划校验失败、审批到首次领取任务耗时、完成/阻塞率及父会话报告可达性。不要用模板数量或管理工具数量衡量是否“用起来”。

## 10. 决策摘要

1. 对用户收敛为 Agent、Team、Run；不要求简单任务理解全部内部对象。
2. 统一角色解析和执行装配，不新增角色 registry，不强行统一配置存储。
3. 普通 Agent 与 Team 成员复用角色配置，但保留独立会话、身份、结果协议与权限边界。
4. Team Lead 承担规划、协调、审核与总结；不另设一条独立 Composer/Planner/Lead 认知链。
5. 默认目标驱动，固定 Workflow 为可选模式；已有模板和历史运行保持兼容。
6. 初版规划在 draft 内完成，沿用 Plan Edit/CAS、Preflight 和明确批准后的 Start freeze；运行中不任意改图。
7. 保留现有执行权威、调度、预算、lease/fencing、审计和父会话投递，只增加必要适配。
8. 先交付“已有角色直接调用”，再交付“目标交给 Team”的真实最短链路。

## 11. 文档关系与本次交付边界

- [Team 当前架构](../architecture/team-architecture.md)：现状与执行机制的基线；本文不改变其已实现/未实现状态。
- [Team 产品方向架构](../architecture/team-product-direction-implementation-architecture.md)：历史目标设计；本文建议将其中 Product AI Planner 的实现职责收敛到 Lead，不将历史目标视为已实现。
- [Team 用户指南](../user-guide/team.md)：当前操作方式；新模式完成实现与验收后再同步新路径。

### 11.1 本轮实施状态

本轮已实现后端主路径、聊天工具与 Run 详情页的 Lead Plan 审核入口，并在隔离 SQLite 上用真实 `magpie/opencode-go/deepseek-v4.1-flash` 跑通 goal-driven Lead Plan 提案→CAS 应用→显式启动→执行→总结，同时补齐提案面板的浏览器 E2E；未执行数据迁移，也未提交 Git：

- 新增 `backend/internal/agentrole`：统一解析文件 Agent Definition 与已发布 Team Profile，输出 `agentdef.RoleSnapshot`。
- `subagent_spawn` 支持显式 `agent_ref`（`source/key/version`）；解析失败 fail-closed，旧 `agent_type` 仍兼容；解析后的角色快照随子会话持久化，并在 API/CLI actor 装配时应用 prompt、模型默认值和收窄工具策略。
- Team Profile 可通过 `team.TeamProfileToAgentDefinition` 投影为普通 Agent 配置；同一 Profile 的 prompt、工具策略、技能列表和模型偏好进入统一 Binding。
- `TeamBlueprint` 新增 `planning_mode`（`workflow` / `goal_driven`）；目标驱动 Blueprint 在创建 Run 草稿时冻结已发布成员 Profile，且禁止与 `workflow_ref` 混用。
- 新增 `LeadPlanProposal` 契约、严格解析与 Blueprint 校验；`runtimehost.LLMLeadPlanSession` 是 tool-free/skill-free 的 Lead 规划 adapter。
- 新增 `POST /api/runtime/team-runs/{id}/plan/propose`：只生成可审核提案，不修改 Run、不启动 Team；`team_plan` 能力在 LLM runtime 和 Plan editor 可用时声明 `planner_compile=supported`。
- 应用提案复用现有 Run Plan Edit/CAS；`PUT /api/runtime/team-runs/{id}/plan` 支持可选 `Idempotency-Key` 和 `proposal_hash`，保留 manual source 语义；目标驱动 Run 没有已应用 Plan 时 Start 返回 preflight blocker，且不会先 provision Session。
- 聊天工具 `team_run_plan_propose` 已接入 broker、`toolregistry` 与 policy taxonomy（归入编排工具，能力要求为只读 + `agent_management`）；API 与本地 `aicli` 宿主均注入只读 `TeamRunPlanProposer`。工具只返回提案、findings 与规划元数据，不修改 Run、不创建任务、不启动执行；应用仍需走现有 Plan Edit/CAS，Start 仍需用户显式批准。
- Run 详情的 Plan 面板已接入 Lead Plan 提案：仅对可编辑、未冻结的 `goal_driven` 草稿在 `planner_compile=supported` 时显示；提案经审核后通过 `PUT /api/runtime/team-runs/{id}/plan` 携带 `proposal_hash` 应用，版本冲突时刷新草稿且不自动重试覆盖。
- Team worker 会话在 provision 时写入 Run 快照投影的 `RoleSnapshot` 与 `role_prompt_external`；API/CLI actor 装配在旧 provisioner 未写入时也可从冻结的 Team Profile 补写快照。角色 prompt 由 Team 任务 composition 统一注入一次，actor 装配只应用模型默认值、工具策略和技能收窄，避免重复注入。
- 角色技能收窄已接入 API/CLI 子角色与 Team worker 装配：`skill.Registry.FilteredCopy` 生成不修改共享源表的本地副本，`skill.Router.CloneForRegistry` 保留路由设置并按新 registry 克隆语义路由，`skill.Executor.SetRegistry` 同步 hydration 与隐式调用索引；空 allowlist 维持继承。
- 新增并运行了 Agent Role、Team Profile 投影、Lead Plan 解析/校验、API 提案/应用、Start 冻结、角色 prompt 装配、技能收窄与前端提案面板的定向测试。
- 新增隔离真实 E2E harness `backend/scripts/team-goal-driven-live-e2e.go`，使用真实 `magpie/opencode-go/deepseek-v4.1-flash`（reasoning `high`）验证：提案 HTTP 200/`valid=true`/tool-free/skill-free/read-only、未应用计划时 Start 被 `team_tasks_empty` 阻断且 0 session、过期 CAS 409、带 `proposal_hash` 的 CAS 应用、preflight ready、显式 Start、3 个带冻结 RoleSnapshot 的 worker session、3/3 任务完成、最终 `done`+`summary_state=ready`+非 fallback 总结，以及 3 条任务路由均为 `magpie/opencode-go/deepseek-v4.1-flash/high`（无 fallback）。最终运行：Run `trun_6a30508e43b34d4f9bf78d84e7835d05`，提案 hash `53e4af08f027ef798dcd70d5253d4431135860dc678151799be0af0568087c2a`。
- 真实运行同时修复了三个边界：Plan task ID 与运行时投影 task ID 的提示/别名解析冲突（仅允许匹配当前 scoped task 的 Plan 别名，不可改投其他任务）；task-scoped worker 隐藏 `team_run_status`/`team_wait`；`prepareSessionAgentForRunPolicy` 不再扩大 role/agentdef 作用域会话的显式工具 allowlist。
- 新增浏览器 E2E（`frontend/e2e/runtime-teams.spec.ts`）：Playwright 拦截 Runtime API，覆盖 goal-driven 草稿的 Lead Plan 提案面板——填写 instruction 与 `magpie/opencode-go/deepseek-v4.1-flash/high` 模型设置、生成只读提案、显示 rationale/`ready to apply`、Apply 前 Start 禁用、Apply 请求携带 `expected_version + plan + proposal_hash`、应用后显示 applied notice 且 Start 解锁，并断言未触发 `/start`。`npm run build` 与 `npx playwright test e2e/runtime-teams.spec.ts --reporter=list` 6 项全部通过。
- 真实 Chat 多步冒烟 `backend/scripts/team-chat-live-e2e.go` 在 `magpie/opencode-go/deepseek-v4.1-flash`、reasoning `high`、`budget-tokens=120000`、`permission_mode=dont_ask` 下通过：真实 Chat 调用 `team_run_create` 后继续完成模型回合并返回最终文本，Run `trun_3ffa8f064bf7494d91bb76f7b5edf839` 为未启动草稿并带来源 session 归属；harness 增加 `--debug-llm` 诊断与响应尾部输出。默认 30,000 预算仍会在工具后的下一步被 prompt preflight 拒绝。

仍未完成的部分：

- Team Blueprint 的 `agent_ref` 半接入字段已按 [Team 架构减法优化方案](./team-architecture-subtractive-simplification-plan-20261219.md) P0/P1 删除：不再接受成员 `agent_ref`，也不保留序列化兼容分支或预留快照字段；Team 成员角色只由已发布 Team Profile 引用。
- Team worker 的 tool/skill 收窄已通过 runtimehost 策略单测、API/CLI 角色装配定向测试（含 `role_prompt_external` 不重复注入 prompt）与真实 provider worker 请求工具面验证（仅见 `team_task_block/context/report/spec`）；本地聊天侧 `localTeamPlanProposer` 也已通过只读提案与不支持模型拒绝测试，路由校验与 API 同样经过 `RuntimeCatalog`。
- 未执行全量回归、生产部署或默认入口验证；现有真实 provider 验证只覆盖隔离 SQLite + API goal-driven harness，浏览器 E2E 使用 API mock，两者不能等同于生产完整用户闭环。
- Chat 真实多步冒烟已通过（`budget-tokens=120000`、`permission_mode=dont_ask`）；默认 30,000 预算仍会在工具后的下一步被 prompt preflight 拒绝，生产默认预算/交互审批路径仍需单独验证，不能用该 harness 结果替代浏览器或生产闭环。

以上新增内容已从“待实施”转为“后端、聊天工具与 Web 审核入口主路径已实现”，但整体产品闭环仍按 P1/P2/P3 的剩余角色引用与验证项继续收敛。
