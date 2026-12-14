# 子 Agent 跨工作区权限与技能可见性修复计划（2026-12-13）

**状态：A–C 已实施并验证，D 部分实施，E 核心实施，F 部分实施。** 本文维护本问题的实施顺序、验收标准与结果。基线为 `7a9005e6` 加现场已有工作区改动，Windows amd64、Go 1.27.1。未完成项在 §6 明示，未勾选项不代表已发布能力。

**目标：** 在同一父策略、同一有效审批模式、没有显式角色约束时，省略 `agent_type` 和选择内置 `general` 应得到相同的路径决策。父级或用户明确限制了工作区时，两者都必须遵守。跨仓库派发必须能说明任务在哪执行、为何允许或拒绝。

## 1. 修复前证据

主会话 `session_20261212234716_an7TfTAm` 绑定 `chanlun`，任务目标为另一个仓库 `tdx/es-chan`。`baseline` 未指定角色，可以读写目标；`synthetic_fixture` 指定 `general`，同为 `bypass_permissions`、`isolation=none`，9 次工具调用中 7 次报 `policy:path outside sandbox allowlist`（3 次技能、4 次目标仓库），另 2 次为 `todos`。未进入代码测试阶段。历史记录用于定性，不认定仅凭角色名就能证明定义来源。

**独立复现：** 在 `internal/runtimehost` 用 Go 临时 overlay 直接选 `BuiltinDefinitions()`，排除项目覆盖。相同父策略、无静态沙箱、无已准入目录，固定 `bypass_permissions`，只改变角色与读取目标。调用 `Engine.Evaluate`，不执行工具、不连接模型，结果如下（附录可复跑）：

| `view` 目标 | 普通子 Agent：决策 / 阶段 / 新增准入数 | 内置 `general`：决策 / 阶段 / 新增准入数 | 修复后期望 |
|---|---|---|---|
| 外部项目文件 | `allow / external_dir / 1` | `deny / policy / 0` | 两者均与普通组一致 |
| 已登记只读技能根的 `skill.yaml` | `allow / readonly_auto / 0` | `deny / policy / 0` | 两者均与普通组一致 |

两项拒绝都发生在[静态策略检查](../../backend/internal/policy/engine.go#L356)，早于[外部目录准入](../../backend/internal/policy/external_dirs.go#L27)。这解释了为什么改变审批模式或重试没有用。技能组人为登记了只读根，用于隔离静态策略的影响，不代表已证明历史宿主登记过该根。

**排除范围：** 不重新派发、恢复或修改 `synthetic_fixture`，不对 `es-chan`、用户配置、现场数据库执行写入。`closed` 与 `queued` 并存、通知版本冲突、父回合挂起属于独立监督问题，不通过调整重试、超时或 ACK 修复路径拒绝。

## 2. 实施顺序与交付条件

| 顺序 | 优先级 | 交付单元 | 依赖 | 合入条件（见 §4） |
|---|---|---|---|---|
| [x] A | P0 | 将反例固化为正式测试，记录定义来源 | 无 | T1 修复前稳定复现；保留 T2–T4 对照 |
| [x] B | P0 | 先确保子策略只能收窄，再消除内置 `general` 的隐式路径限制 | A | T1–T4 通过；两宿主结果相同 |
| [x] C | P0 | 轻量子任务显式绑定已授权工作区 | B | T5–T7 通过；不支持的组合明确拒绝 |
| [ ] D | P1 | 统一 Profile 与 AgentDefinition 的沙箱解析及模板迁移 | B；与 C 联验 | 只读预览与新装 `default` 模板已落地；统一解析未启用，T8 未完成 |
| [ ] E | P1 | 技能目录与子 Agent 实际可读范围一致 | B | 目录过滤与只读预检已实施；T9 端到端未完成 |
| [ ] F | P1 | 派发前提示、派发回执、运行状态及拒绝原因一致 | B–E | T10 通过；文档与实际输出一致 |

首个可独立评审的修复为 **A → B**，不捆绑新参数和 Profile 迁移。C、D、E 可在 B 后分别开发，涉及同一宿主装配点的改动串行集成。每单元记录提交、命令、实际结果和未覆盖项后再勾选。

## 3. 具体改动

### A–B · 内置默认与显式约束分开处理

1. 先把附录四组对照移入 `internal/runtimehost` 正式测试；再扩展 [CLI 构造测试](../../backend/cmd/aicli/commands/chat_child_permission_construction_test.go) 与 [API 构造测试](../../backend/internal/api/runtimeapi/session_child_permission_construction_test.go)，覆盖角色发现、路由、保存、加载和执行前的实际策略。隔离测试 HOME、项目与 Profile，断言命中来源，不能只检查 `permission_mode` 字段。
2. 从父会话**有效**策略派生副本，未指定角色、显式角色、嵌套子会话和恢复均走同一约束。复用 [DeriveChildForTask](../../backend/internal/policy/tool_policy.go#L685)；核查 [ApplyChildAgentdefToolPolicy](../../backend/internal/runtimehost/assembly.go#L318) 调用的[沙箱物化](../../backend/internal/profileinput/inputs.go#L262)会重新赋值的问题。先把父约束固定在原来的根，角色约束按子工作区解析，两层都允许才可执行，不能把父 `workspace` 重新解释到新目录。保留父禁用工具、能力、只读、`shell=false`、网络、命令、环境和路径限制。空交集不是无限制；无法无损合并时保留分层校验，否则拒绝启动并指出冲突来源。
3. 只移除 [内置 `general`](../../backend/internal/agentdef/builtin.go#L57) 的默认 `workspace`，不改 `plan`、`explore`、普通子会话 `completion_requirement=none` 或[审批模式继承](../../backend/internal/toolbroker/spawn_agent_permission.go#L87)。不按角色名跳过校验，不修改 `bypass_permissions` 的优先级。已存在的受限子会话不能因升级或恢复而自动放宽；不能确认原边界时保守保留旧约束，并提示新建任务。
4. 按[发现顺序](../../backend/internal/agentdef/discover.go#L68)保留用户、项目、Profile 同名覆盖。**本仓库的 [general.md](../../.agents/agents/general.md) 显式声明了 `workspace`，按项目约束保留**；在这里直接跑同名角色不等于验证内置角色。若项目维护者要采用新默认，单独评审删除该声明，不批量重写已有配置。

### C · 显式绑定任务工作区

首版只给 `subagent_spawn` 增加可选 `workspace_path`。例如父工作区 A 要处理兄弟仓库 B，目标是经宿主确认后在 B 解析相对路径，不是把 A、B 的目录授权合并。任务文本里的路径不参与绑定。

| 输入 | 宿主行为 |
|---|---|
| 省略 | 保持现有父工作区继承及 `isolation=worktree` 流程；不改变旧客户端语义 |
| 指定绝对目录 B，`isolation=none` | 规范化并校验真实目录，先按父级原始边界与目录准入规则判定，再按 B 的信任状态及更严限制解析任务。外部目录需已有有效授权或完成当前模式要求的授权；`dont_ask` 不得放行未准入目录。目录准入不等于信任 B 的项目配置 |
| 空白、相对路径、目录不存在、身份无法验证、权限不足或显式绑定叠加 `worktree` | 返回结构化原因，不创建可运行的子任务，不回落到 A 或进程 cwd。首版不支持的组合在参数校验时报错 |

- [Broker](../../backend/internal/toolbroker/broker.go) 同步有/无 TeamStore 两处 schema、参数白名单、[类型检查](../../backend/internal/toolbroker/spawn_agent_arg_types.go)与 [SpawnAgentArgs](../../backend/internal/toolbroker/types.go#L502)。直接调用宿主也须校验，不依赖模型遵循提示。批任务首版不接受新参数，保持已有行为；不得静默忽略绑定要求。
- [CLI Spawn](../../backend/cmd/aicli/commands/chat_actor_registry.go#L720) 和 [API Spawn](../../backend/internal/api/runtimeapi/session_runtime_support.go#L530) 共用判定。在记录任务、创建执行实例之前完成授权；预检不授予权限。保留父根出处、请求根、最终根，确保 `workspace_path`、工具路径锚点、shell 默认 cwd、角色发现及恢复一致。恢复时重新验证目录身份与当前限制，不复用已失效的判定。
- `allowed_roots` 仍归各会话所有，即使 fork 历史也不复制；不得通过 `additional_directories` 等别名带入。新绑定只决定任务根，不代表授予额外写权限。批任务 [write_paths](../../backend/internal/agent/scheduler.go) 用于写者调度，**不能作为只允许写 `examples/market.json` 的保证**。如需单文件硬限制，另行实现覆盖全部写通道的策略，否则不接受该保证。

### D · Profile 的解析与迁移

- [Profile Resolver](../../backend/internal/profile/resolver.go#L82) 当前按 `tools` 层合并，[CLI Profile](../../backend/cmd/aicli/commands/chat_profile.go#L239) 另取审批模式，而 [BuildBinding](../../backend/internal/agentdef/build.go#L147) 还解析顶层 `sandbox`。把角色层的解析收敛到同一份规范化结果；主 Profile、`--agent`、子会话、Runtime API 和实际使用该定义的 Team 成员用同一组输入比较，保留各宿主的信任检查和 Team 自己的执行约束。
- 支持的工具策略层照旧解析；`agents/<id>/agent.yaml` 顶层 `sandbox` 是附加约束，和已解析的 `tools.sandbox` 同时存在时取共同允许范围。`off` 仅表示本层不加限制。无效配置或缺根导致请求的边界无法实施时明确报错，不能只记录告警后继续。不要把 [Profile 配置合并](../../backend/internal/profile/merge.go#L155) 的列表拼接直接用于父子权限交集。
- 先做只读迁移预览，列出新旧差异、来源和受影响命令。`default`、`coding`、`docs`、`minimal`、`full`、`review` 六套模板均有顶层声明（[示例](../../backend/internal/profile/templates/default/agents/default/agent.yaml)）。建议新建通用 `default` 不再附加隐式工作区约束，其余模板保留显式限制并逐项验证。**不得按文件名猜测已安装配置是否由用户修改**：保留现有声明，升级前提示其生效范围；迁移策略未评审前不切换解析。显式 `workspace` 生效后，跨仓库任务被拒绝是正确结果，不能承诺所有旧配置都会放行。

### E · 让可见技能确实可用

在获得子会话最终策略后，按会话过滤[技能目录](../../backend/internal/skill/catalog_render.go)，覆盖 [CLI 常驻提示](../../backend/cmd/aicli/commands/chat_skill_turn.go#L384)、[API 注入](../../backend/internal/api/runtimeapi/handler.go#L9642)、后备目录及恢复后的提示。校验说明文件、必要伴随文件与所需工具；没有 `prompt.md` 的合法单文件技能也应正常工作。只读根只豁免相应读取的外部目录审批，不覆盖显式沙箱，不产生写权限。不可用或无法判断时不宣称可用，不提示强制读取；不扩大用户主目录访问、不改全局注册表。目录预检不发起审批、不写准入记录，执行时仍走真实策略。

### F · 让父 Agent 在派发前能判断，派发后能核对

- 扩展[角色摘要](../../backend/internal/agentdef/modelview.go)与[批任务目录](../../backend/internal/agent/agentdef_bridge.go)，轻量 spawn 也展示同源信息。区分声明来源、角色沙箱、继承约束与只读状态；未确定目标根时显示“待绑定”，不把默认值当最终权限。
- [AgentStatusResult](../../backend/internal/toolbroker/types.go#L610) 已有 `workspace_path`、`effective_permission_mode`、`read_only`、`shell_disabled`。复用这些字段，补充 `effective_sandbox`、`external_directory_policy` 和定义来源。回执、状态查询、子提示使用同一执行策略生成摘要，不回显无关目录清单。
- 以结构化原因区分 `policy` 静态拒绝、外部目录待审批和工具执行失败。对确定性拒绝返回 `retryable=false` 及下一步（核对目标工作区或请用户确认显式限制），不得引导原样重试。同步更新 [Agents](../aicli/agents.md)、[Profiles](../aicli/profiles.md) 和 [Permissions](../aicli/permissions.md) 使用说明。

## 4. 验收矩阵

所有案例使用临时工作区 A、兄弟仓库 B、独立技能根 S 和隔离存储。对涉及宿主的案例同时验证 CLI 与 Runtime API；不复用用户 HOME 下的定义、授权或实际仓库。断言决策阶段、审批次数、准入变化、实际读写落点和父策略未变，不只比较错误文本。

| ID | 用例 | 必须观测到的结果 |
|---|---|---|
| T1 | 无角色与内置 `general`，同一模式访问 B 和 S | §1 四组全绿；再覆盖 `list_dir`、`view` 批量输入、shell 的 `workdir`、临时文件写入及 `apply_patch` |
| T2 | 未准入的 B，无其他规则或豁免 | `default` 走审批，同意后仅当前会话准入，拒绝不写入；`dont_ask` 拒绝；`bypass_permissions` 按既有规则自动准入。目录准入不免除独立的工具限制 |
| T3 | 父限 A、角色限 B、目录不相交；用户/项目同名 `general` 限 A | 子策略不扩大父边界，显式约束在 bypass 下仍生效；拒绝时无新增准入，空交集或物化失败不退化为放行 |
| T4 | `read_only`、`shell=false`、禁用工具、`explore`、`plan`、嵌套及 fork | 禁止写入或工具仍被阻止，计划写入范围不变；父准入不泄漏，父状态不被子修改，旧受限会话重建不放宽 |
| T5 | 省略根、绑定已授权 B、保存再恢复 | 省略仍为 A；显式 B 时状态、相对文件、cwd 一致为 B，A 的同名文件不变；父审批记录不被复制 |
| T6 | 未授权、信任状态变化、Windows 大小写和目录边界、链接或目录替换 | 依据实际目录身份判断；原边界不允许时拒绝或阻止恢复，不留下错误工作区的可运行子会话 |
| T7 | 老客户端、旧 worktree、显式根加 worktree、批任务传新参数 | 旧行为保持；不支持的组合明确失败。两处 schema、参数审计和宿主验证一致 |
| T8 | 新旧模板、顶层声明、工具策略、两者冲突、未知模式、根缺失 | 等价输入在各入口决策一致；迁移差异可查，不静默忽略显式限制，不改用户配置 |
| T9 | 可读 S、沙箱拒绝 S、缺所需工具、会话切换、目录刷新 | 可见技能的说明可读；不可用项不进入强制指令。无额外授权，技能只读豁免不适用于写入 |
| T10 | 派发入口、成功回执、拒绝回执、重建后查询 | 声明与有效值可区分，受限来源可追踪；静态拒绝不被记录为测试失败或引发自动重试 |

## 5. 验证、发布与回退

**已执行的基线**（`backend/` 下的 Bash，`-vet=off` 只用于本轮定向验证）：5 个包共 13 项既有测试通过，退出码 0。它们验证了发现优先级、`explore`、准入与继承等既有行为，**不能证明 `general` 已修复**。附录中的独立探针按目标行为断言，修复前 2 通过、2 失败，退出码 1。未做全仓或真实模型端到端验证。

```bash
export GOMAXPROCS=2 GOMEMLIMIT=900MiB
cases='TestBuiltinExploreReadOnlyWithoutSandboxJail|TestDiscoverPriorityLaterOverridesEarlier|TestToolExecutionPolicy_DeriveChild_PreservesSandboxAndIntersectsAllowlist'
cases+='|TestExternalDirGate(BypassAdmitsSilently|DontAskDeniesOutsidePath|AsksAndAdmitsOutsidePath|ReadOnlyRootsExemptReadsOnly|CoversShellCwd)|TestApplyChildAgentdefToolPolicySharesNarrowingRules'
cases+='|TestLocalActorRegistrySpawn_InheritsParentWorkspacePath|TestSessionAgentControllerSpawn_InheritsParentWorkspacePath|TestApplyLocalChildAgentdefToolPolicy_NeverWidensParentProfilePolicy|TestApplyAPIChildAgentdefToolPolicy_NeverWidensParentProfileAllowlist'
go test -p 1 -vet=off -count=1 -v -run "^($cases)$" ./internal/agentdef ./internal/policy ./internal/runtimehost ./cmd/aicli/commands ./internal/api/runtimeapi
```

**实施后必跑**（以下未执行）：先跑对应 T 编号的正式用例及上述基线，再运行相关包。CI 覆盖 Windows 与 Linux，核对真实执行路径和配置升级前后差异。保留失败输出及同条件旧版本对照，不以筛选通过代替整包结果。

```bash
go test -p 1 -count=1 ./internal/agentdef ./internal/policy ./internal/executor ./internal/runtimehost ./internal/profile ./internal/profileinput ./internal/skill
go test -p 1 -count=1 ./internal/toolbroker ./internal/agent ./internal/subagentbatch ./cmd/aicli/commands ./internal/api/runtimeapi
go test -p 1 ./internal/architecture -run '^TestArchitectureInvariants$' -count=1 -v -args -arch-strict
```

**阻断与回退：** 新增越权、工作目录错绑、无提示的配置收紧、CLI/API 决策不同或不可读技能仍被强制使用，均阻断对应发布。B 的默认值变更与约束合并分开提交，必要时先恢复旧内置默认，不撤销父边界保护。C 出错时停止接受新绑定，已绑定任务无法安全恢复则暂停，禁止改投父目录。D 独立发布；回退时保留已生效的显式限制，无法保证等效时拒绝加载并提示人工核对，不覆盖配置。E/F 回退时隐藏不确定能力，不改变执行决策。不改历史任务结果或数据库。

## 6. 实施记录（2026-12-13）

### A–B · 策略分层与回归

- [x] `internal/runtimehost/child_workspace_policy_test.go` 固化四组对照，并覆盖项目、用户同名覆盖与只读技能根。
- [x] `internal/runtimehost` 新增 `TestChildSandboxConstraintsIntersectWithoutWidening`，验证父沙箱与角色沙箱按独立层共同允许，空交集不放行，父策略未被改写。
- [x] 内置 `general` 移除默认 `workspace` 约束。本仓库 `.agents/agents/general.md` 未改动，项目同名角色仍按显式 `workspace` 拒绝越界。
- [x] CLI 与 API 子权限构造测试覆盖内置 `general` 访问独立工作区，要求 `external_dir` 阶段与零审批，并恢复其他角色对非空策略的断言。
- [x] API 宿主不再把会话 `workspace_path` 无条件物化为静态沙箱。只有显式沙箱配置或只读执行需要时才创建沙箱，工作区作为附加允许路径。否则外部目录会在静态检查阶段被拒绝，永远到不了 `external_dir` 门，CLI/API 对同一父策略也会得到不同结果。
- [x] API 子权限构造测试隔离 `HOME`/`USERPROFILE`，避免用户真实的 `~/.aicli/agents/general.md` 改变用例结论。
- [x] 新增 `SessionActor.ToolExecutionPolicy` 只读访问器。CLI/API 的 spawn 绑定预检与技能目录可见性优先复用父 actor 正在执行的同一策略对象，只有在父 actor 不存在时才回退到基会话/profile 策略，不再重建第二套边界。
- [x] 新增回归：`internal/chat` 访问器返回同一策略对象；CLI 目录可见性优先 live actor 策略；API spawn 在 live 父策略只允许父工作区时拒绝外部绑定。
- [x] 移除 CLI/API preflight 中的 probe agent、agentdef 重建与 profile 二次解析。无 live actor 时 CLI 直接使用 `BaseSession.ToolPolicy`，API 不再伪造边界，交由执行期同一策略兜底。

### C · 显式工作区绑定

- [x] `toolbroker` 两处 `subagent_spawn` schema、参数白名单、类型校验与 `SpawnAgentArgs.WorkspacePath` 就绪；空值、相对路径与 `isolation=worktree` 组合在参数层拒绝。
- [x] 新增 `internal/runtimehost/child_workspace_binding.go`，CLI 与 API 共用同一验证顺序：真实目录身份、全部父沙箱层、工作区与父准入根、按模式解析的目录准入。拒绝发生在创建或持久化子会话之前。
- [x] 新增 `internal/policy/external_dirs.go` 的 `EvaluateDirectoryAdmission`，目录准入不再借用工具 allowlist，`bypass` 自动准入、`dont_ask` 拒绝、`default` 走现有审批或 headless deny。
- [x] CLI 与 API Spawn 在子会话上写入显式 `workspace_path`，仅把本次新准入写入子会话自身 `allowed_roots`；父会话准入不复制，父工作区出处仍记录在 `parent_workspace_path`。
- [x] 批任务在 `decodeSubagentTasks` 中拒绝顶层与任务级 `workspace_path`，返回 `only supported by subagent_spawn`，不静默丢弃绑定意图。
- [x] 回归通过：
  - `internal/runtimehost` 绑定/策略定向测试 9 项，退出码 0。
  - CLI `TestLocalActorRegistrySpawn_*ExplicitWorkspace*` 4 项，退出码 0。
  - API `TestSessionAgentControllerSpawn_*ExplicitWorkspace*` 4 项，退出码 0。
  - `internal/api/runtimeapi` 子权限构造测试 7 个子用例，退出码 0。
  - `internal/api/runtimeapi` 全包 128.8 秒通过（含 live 父策略绑定拒绝用例）。
  - `cmd/aicli/commands` 全包 217.2 秒通过（含 live actor 策略优先级用例）。
  - 策略继承简化后，`internal/api/runtimeapi` 全包再次通过（114.6s）；CLI 的 spawn/catalog 定向用例通过。CLI 全包当前被仓库内未完成的 `agentmailbox` 迁移阻断（`agentmailbox.NewRelay` 等未定义），该迁移不属于本任务，未改动其实现。
  - `internal/agent` 批任务解码 3 项，退出码 0。
  - CLI 子权限构造定向测试，退出码 0。
  - 整包回归通过：`internal/policy`、`internal/runtimehost`、`internal/agentdef`、`internal/executor`、`internal/profileinput`、`internal/skill`、`internal/profile`、`internal/toolbroker`、`internal/subagentbatch`、`cmd/aicli/commands`（208.6s）、`internal/api/runtimeapi`（96.7s）。
  - 架构约束测试 `TestArchitectureInvariants -arch-strict` 通过（9 条规则，退出码 0）。
  - `internal/agent` 整包仍有 1 项独立失败 `TestSettleParkedTurnOnRunEndKeepsDeliveryBudgetForResumes`，单独重跑仍失败，与本任务改动无关，未修改该路径。

### E · 技能目录可见性（核心已实施）

- [x] 新增 `internal/skill/catalog_visibility.go`。只读预检说明文件、目录范围（工作区、会话准入根、只读根）、全部静态沙箱层与 `view` 工具可用性；不发起审批，不写准入记录。
- [x] CLI `buildSkillCatalogText` 与 API `buildSkillCatalogMessages` 在渲染前过滤。不可用条目不会进入常驻目录或“How to use skills”强制块。
- [x] 单文件 `SKILL.md`、无路径的程序化注册条目和 `disable-model-invocation` 语义保持不变。
- [x] 新增 `internal/skill` 过滤测试 7 项、API catalog 可见性 2 项、CLI 选项派生 3 项，退出码 0。
- [x] 整包回归通过：`internal/skill`、`internal/api/runtimeapi`（95.8s）、`cmd/aicli/commands`（195.7s）、架构约束 9 条规则。
- [ ] 会话切换与目录刷新依赖每回合重新构建目录，未做专门端到端测试。T9 的“目录刷新”与“缺所需工具”仍只有组件级覆盖。

### F · 状态快照与恢复边界（部分实施）

- [x] CLI/API `AgentStatusResult` 现在填充 `workspace_path`、`effective_sandbox`（worktree/workspace）、`external_directory_policy`（bypass/ask/deny）与 `agent_definition_source`。定义为空或无法解析时留空，不伪造来源。
- [x] 新增 `runtimehost.ValidateBoundWorkspaceForResume`。显式或 worktree 绑定目录缺失、或被替换为普通文件时拒绝重建 actor，不再回退到父目录或进程 cwd；继承绑定保持既有容错。
- [x] 接入 `runtimehost.BuildSessionActor`（CLI/API 共用）与 CLI legacy actor 构建路径。
- [x] 定向测试通过：恢复校验 7 个子用例、CLI/API 状态快照各 1 项。
- [x] 回归通过：`internal/runtimehost`、`internal/skill`、`internal/api/runtimeapi`（100.2s）、`cmd/aicli/commands`（196.0s）、架构约束 9 条规则。
- [x] 角色摘要现在显示声明的 `sandbox=<tier>`。派发回执在路由信息之外追加 `workspace=`、`sandbox=`、`external=`、`source=`，与状态快照字段同源。
- [x] `ToolExecutionPolicy` 派发回执测试 3 项、角色摘要测试 1 项通过。
- [x] 工作区绑定拒绝现在带 `stage=policy` / `stage=external_dir` 与 `retryable=false`；恢复路径的确定性拒绝同样标记。模型可直接区分静态边界、目录准入与重绑定指引。
- [x] broker 将绑定拒绝归类为 `AGENT_PERMISSION`，并在错误上下文写入机器可读的 `retryable=false`、`stage` 与 `next_action`；无效路径形状仍归类为 `TOOL_INVALID_ARGS`。
- [x] 绑定拒绝定向测试 10 项、broker 分类测试 3 项通过，已断言 `stage`、`next_action` 与 `retryable=false`。
- [x] `internal/toolbroker` 与 `internal/runtimehost` 整包回归通过；`internal/agent` 工具错误元数据转发测试覆盖新增上下文字段。

### D · 只读迁移预览（部分）

- [x] `internal/profile/sandbox_migration_preview.go` 与测试落地，报告声明来源并明确候选解析未启用。
- [x] 新装 `default` 模板移除顶层 `sandbox: workspace`，其余五套模板保留。
- [x] `/profile migration-preview` 入口可用。
- [ ] 统一 Resolver、CLI/API/Team 执行一致性与 T8 全套未实施。迁移预览报告的受影响命令清单与候选语义描述仍需补全。

### 剩余风险与未覆盖项

- [ ] E 的 T9 端到端部分尚未完成。目录刷新、缺所需工具与会话切换只做了组件级验证。
- [ ] F 已覆盖状态字段、角色摘要、派发回执与机器可读拒绝上下文。Team 成员摘要与完整派发入口的 T10 组合验收仍未执行。
- [x] 恢复路径已阻止显式或 worktree 绑定目录缺失/被替换后的 actor 重建。T6 的信任状态变化（工作区仍存在但信任级别改变）仍未覆盖。
- [x] 计划 §5 的全量包回归与架构约束测试已运行。`internal/agent` 的 1 项独立失败已单独复现并记录，其余包通过。
- [ ] 目录准入的交互审批目前只有 `bypass` 自动准入与既有 `AskHandler` 接缝；CLI/API Spawn 未注入交互审批器，`default` 模式下未预先准入的外部目录会被结构化拒绝，并提示先 `/add-dir`。

## 附录：最小复现（仅在正式回归入库前使用）

将下方 Go 代码保存到仓库外的 `probe_test.go`，通过 Go `-overlay` 映射到 `backend/internal/runtimehost/workspace_plan_baseline_20261213_test.go`（虚拟新文件）。在 `backend/` 运行 `go test -p 1 -vet=off -overlay=映射文件绝对路径 -count=1 -v -run '^TestDocWorkspacePolicyComparison$' ./internal/runtimehost`。映射文件格式为 `{"Replace":{"虚拟文件绝对路径":"probe_test.go 的绝对路径"}}`。A 合入后由正式测试取代此附录。

两个必要条件：`ExternalDirTempRoots` 必须与测试目标分离，避免系统临时目录豁免；传入 `ToolInfo`，让[静态检查](../../backend/internal/policy/engine.go#L725)覆盖实际路径。该探针只测策略决策，不读写目标文件。

```go
package runtimehost

import (
    "context"
    "path/filepath"
    "testing"

    "github.com/wwsheng009/ai-agent-runtime/internal/agent"
    "github.com/wwsheng009/ai-agent-runtime/internal/agentdef"
    "github.com/wwsheng009/ai-agent-runtime/internal/policy"
    "github.com/wwsheng009/ai-agent-runtime/internal/skill"
    "github.com/wwsheng009/ai-agent-runtime/internal/toolctx"
)

func TestDocWorkspacePolicyComparison(t *testing.T) {
    root, sibling := t.TempDir(), t.TempDir()
    var builtin *agentdef.Definition
    for _, d := range agentdef.BuiltinDefinitions() {
        if d.Name == "general" { builtin = d }
    }
    if builtin == nil { t.Fatal("missing builtin") }
    for _, tc := range []struct {
        name string
        role *agentdef.Definition
        skillRead bool
    }{
        {"plain", nil, false}, {"general", builtin, false},
        {"plain-skill", nil, true}, {"general-skill", builtin, true},
    } {
        t.Run(tc.name, func(t *testing.T) {
            a := agent.NewAgent(&agent.Config{Name:"child", Provider:"test", Model:"test"}, nil)
            a.SetToolExecutionPolicy(agent.NewToolExecutionPolicy(nil, false))
            if tc.role != nil {
                binding, err := agentdef.BuildBinding(tc.role)
                if err != nil { t.Fatal(err) }
                _, err = ApplyChildAgentdefToolPolicy(a, binding, tc.role.Name, root, root)
                if err != nil { t.Fatal(err) }
            }
            hits := 0
            e := &policy.Engine{
                Mode: policy.ModeBypassPermissions, Policy: a.GetToolExecutionPolicy(),
                ExternalDirTempRoots: []string{t.TempDir()},
                ApproveExternalDir: func(dirs []string) { hits += len(dirs) },
            }
            name := "example.txt"
            if tc.skillRead {
                e.ExternalReadOnlyRoots = []string{sibling}
                name = "skill.yaml"
            }
            ctx := toolctx.WithWorkspaceRoot(context.Background(), root)
            d, err := e.Evaluate(ctx, policy.EvalRequest{
                ToolName: "view",
                ToolInfo: &skill.ToolInfo{Name:"view", MCPTrustLevel:"local", ExecutionMode:"local_mcp"},
                Args: map[string]interface{}{"file_path":filepath.Join(sibling, name)},
            })
            if err != nil { t.Fatal(err) }
            t.Logf("decision=%v stage=%v admissions=%d reason=%v", d.Type, d.Stage, hits, d.Reason)
            if d.Type != policy.DecisionAllow { t.Error("expected same read access as plain child") }
        })
    }
}
```
