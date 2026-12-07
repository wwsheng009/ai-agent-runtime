# Team 功能前端 UX 审查与改造方案

**审查日期**: 2026-12-02
**审查对象**: `frontend/src/components/workspace/runtime-teams/**`（68 个源文件）+ `frontend/src/api/runtime/team-*`
**审查范围**: 交互连续性、信息架构、输入负担、空状态引导、跨组件关联表达
**审查方式**: 源码逐文件定位 + 真实页面观察

> 本文只回答一个问题：**一个第一次打开 Team 面板的用户，能不能顺着界面把「定义 → 计划 → 运行」走通？**
> 结论是不能。下面把「为什么不能」拆成可验证的缺陷，再给出分阶段可落地的改造方案。

---

## 一、证据等级

| 标记 | 含义 |
|---|---|
| **[源码]** | 已定位到具体文件与行为 |
| **[实测]** | 真实页面观察 |
| **[推断]** | 依据现有代码结构推断的用户影响，未做用户测试 |

---

## 二、结论摘要

**一句话**：Team 前端不是「界面有问题」，而是**把后端的领域模型（Blueprint / Workflow / Plan / Profile / Run / Team）原样平铺成了 7 个同级标签页**，用户必须先在脑子里搭好后端的数据依赖图，才能在界面上找到正确的入口顺序。

| 编号 | 问题 | 严重度 | 证据 |
|---|---|---|---|
| P0-1 | 7 个标签页同级并列，**无分组、无顺序、无前置依赖提示**，用户不知道先做什么 | **P0** | [源码][实测] |
| P0-2 | 面板间**几乎没有互相导流**：68 个文件里跨面板跳转只有 1 处 | **P0** | [源码] |
| P0-3 | Plan 面板**只读**，`compileRuntimeTeamPlan` API 已实现但**没有任何 UI 调用**，用户无法在界面上生成 Plan | **P0** | [源码] |
| P0-4 | Blueprint 编辑器直接暴露 **5 个原始 JSON 文本框**（policy / preferences / skill_policy / tool_policy / output_contract） | **P0** | [源码] |
| P1-1 | Team Studio 单屏堆叠 **33 个字段**（成员 7 + 任务 12 + 设置 14），全部无分组折叠 | P1 | [源码] |
| P1-2 | Profile 编辑器 **27 个字段**平铺在 5 个 section，无渐进披露 | P1 | [源码] |
| P1-3 | 空状态只给出「暂无」，**不给下一步动作**；多数空状态无按钮 | P1 | [源码] |
| P1-4 | 运行监视区一次性渲染 6 个子面板（Plan/Budget/Artifacts/Gates/Attempts/Timeline），无优先级层次 | P1 | [源码] |
| P2-1 | Run 列表页没有「新建 Run」入口，只有 Studio 折叠区；不符合「先看列表再创建」的常规心智 | P2 | [源码] |
| P2-2 | 术语中英混排（`Workflows` / `Blueprint` / `角色 Profile` / `Team Definition`），同一概念多种叫法 | P2 | [源码] |
| P2-3 | 大量实现细节文案直接暴露给用户（如 `legacy_team_view`、`run_draft_create` 能力名、`Session ID 是快照声明`） | P2 | [源码] |

---

## 三、缺陷详述

### 3.1 P0-1：导航没有顺序，用户无法建立心智模型

`summary-section.tsx:93-102` 把 7 个视图硬编码成一组同级按钮：

```
teams / runs / dispatch / profiles / plans / workflows / blueprints
```

问题在于这 7 项的**语义关系完全不对称**，却被渲染成同等权重：

| 标签 | 实际角色 | 类别 |
|---|---|---|
| `blueprints` | 定义一个可复用的 Team 蓝图 | **定义期** |
| `workflows` | 定义编排阶段与 Gate | **定义期** |
| `profiles` | 定义单个角色的提示词与工具策略 | **定义期** |
| `plans` | 由 Blueprint 编译出的不可变计划 | **编译期** |
| `dispatch` | 把任务投给已有 Team（legacy 路径） | **执行期** |
| `runs` | 产品化 Run 的创建与监控 | **执行期** |
| `teams` | legacy Team 实例目录 | **结果** |

界面没有任何提示说明「Blueprint 是 Plan 的输入」「Profile 是 Blueprint 成员引用的目标」。用户在 `runs` 里看到空列表时，不会想到要先跳到 `blueprints` 建定义。

**真实表现**（[实测]）：打开 `?team_view=blueprints` 后，左侧目录为空，右侧提示「暂无可用的 Team Definition」，页面**没有任何「去创建 Profile / Workflow」的入口**，而 Blueprint 编辑器里的「Lead Profile」下拉框又恰恰依赖 Profile 已经存在。

### 3.2 P0-2：组件之间的相关性在前端不可见

在 68 个 tsx 文件中检索跨视图跳转：

```
grep -rn "team_view" --include=*.tsx .   →  仅 2 处命中
  runtime-team-details-panel/team-snapshot.tsx:257   （字符串比较，不是跳转）
  runtime-team-runs-view.tsx:57                      （唯一的真实跳转：选中 Run 后 set team_view=runs）
```

即：**整个 Team 前端只有一处面板间导航**。

具体断链：

| 断点 | 现状 | 用户感受 |
|---|---|---|
| Blueprint → Profile | 下拉框列出 Profile，但没有「新建 Profile」按钮 | 下拉是空的，只能自己去别的 tab 找 |
| Blueprint → Workflow | 同上 | 同上 |
| Blueprint → Plan | 保存发布后没有「用它编译 Plan」入口 | 不知道下一步该去哪 |
| Plan → Run | Plan 详情页没有「用此 Plan 起 Run」入口 | 需要手动切到 runs 再选 Plan 下拉 |
| Run → Blueprint | Run 详情不显示来源 Definition，无返回链接 | 出问题无法回溯定义 |
| Dispatch → Run | 两套并行，互不引用 | 不知道哪个才是正路 |

### 3.3 P0-3：Plan 面板只读，链路在中间断开

`api/runtime/team-product-plans.ts:33` 已经实现了 `compileRuntimeTeamPlan`（POST `/api/runtime/team-plans`），但全仓库检索调用方：

```
grep -rn "compileRuntimeTeamPlan" src/  →  仅 api/runtime/index.ts、teams.ts（re-export）
                                         组件层零调用
```

而 `team-plans-panel.tsx` 只导入了 4 个只读函数：

```ts
getRuntimeTeamPlan, getRuntimeTeamPlanRevision,
listRuntimeTeamPlanRevisions, listRuntimeTeamPlans
```

**结果**：Plan 面板是一个纯展示页。空状态显示「暂无可用的 Team Plan」，但界面上没有任何方式能产生一个 Plan。这是整条链路的关键断点——用户能建 Blueprint、能建 Run，但中间的 Plan 只能靠 API 手工创建。

### 3.4 P0-4：Blueprint 编辑器把 5 个 JSON 文本框直接摆在用户面前

`team-blueprint-editor-fields.tsx:315-336`：

```ts
const jsonFields = [
  { field: "policy",          label: "Policy JSON" },
  { field: "preferences",     label: "Preferences JSON" },
  { field: "skill_policy",    label: "Skill policy JSON" },
  { field: "tool_policy",     label: "Tool policy JSON" },
  { field: "output_contract", label: "Output contract JSON" },
];
```

渲染为 5 个并排的 `JsonField`（xl 两列布局），每个都是 `<Textarea>` 里显示 `JSON.stringify(value, null, 2)`。

配套文案（`sections.settingsDescription`）是：

> 「Optional structured settings remain intact when left unchanged; edit JSON only when needed.」

这句话本身就在承认：**这块区域用户不该碰**。但它占用了编辑器约 1/3 的可视面积，且位于「基本信息 / Lead Profile / 成员 / Workflow / 执行限制」之后的第 6 个区块——用户滚到这里时已经处理了 13 个字段，然后遇到 5 个 JSON 大框。

同样的 `JsonField` 模式还出现在 `team-blueprint-editor.tsx:76`（`jsonText`）、`runtime-team-run-plan-panel.tsx:202`（整份 Plan 用 JSON 编辑）。

### 3.5 P1-1：Team Studio 单屏 33 个字段

`team-studio-panel.tsx:440-477` 的渲染顺序：

```
goal 输入            (1)
+ 可选 Plan 绑定      (2 个 select)
+ MembersSection     (7 个字段/行)
+ TasksSection       (12 个字段/行)
+ DependenciesSection(3 个字段/行)
+ SettingsSection    (14 个字段)
= 单屏约 33 个输入控件
```

实测字段数：

```
team-studio-members-section.tsx     label={t(...)}  × 7
team-studio-tasks-section.tsx       label={t(...)}  × 12
team-studio-settings-section.tsx    label={t(...)}  × 14
```

其中 `SettingsSection` 的 14 个字段包括 `maxConcurrency`、`maxWriters`、`reasoningEffort`、`tokenBudget`、`toolCallBudget`、`wallTimeBudget`、`outputDetailLevel`——**这些全是高级调参项，绝大多数用户第一次创建时不该看到**。

而 Studio 的入口文案（`studio.quickStart`）却说这是「快速开始」：

> 「配置包含多个队友、任务和依赖边的快照草稿」

名字叫 Quick Start，实际是一个 33 字段的表单。

### 3.6 P1-2：Profile 编辑器 27 个字段

`team-profile-editor-sections.tsx` 有 27 处 `label={t(...)}`，分布在：

| Section | 字段数 | 内容 |
|---|---|---|
| basics | 3 | key、name、description |
| prompt | 4 | rolePrompt、responsibilities、expertise、decisionPolicy |
| behavior | 6 | approach、verbosity、autonomy、outputFormat、requiredSections |
| guardrails | 6 | selfReview、evidence、allowedTools、deniedTools、inheritTeamPolicy |
| routing | 8+ | skillMode、provider、model、preferredSkills、requiredSkills、reasoningEffort、includeTaskContext、includeTeamDigest、includeDependencyOutcomes、contextBudget |

5 个 section 顺序平铺，无「基础 / 高级」分层。实际上 `routing` section 的 10 个字段（provider、model、reasoningEffort、contextBudget 等）属于典型的「默认值即可」配置。

### 3.7 P1-3：空状态不给下一步

检索 `empty:` 文案共 14 条，绝大多数只是陈述「没有」：

| 位置 | 文案 | 有动作按钮？ |
|---|---|---|
| summary | 「暂无团队。切换到 `Dispatch` 创建可运行的团队。」 | 仅文字提示，无按钮 |
| profiles | 「工作区还没有 Profile。可以新建一个，或克隆内置模板。」 | 有（header 的 Plus） |
| plans | 「暂无可用的 Team Plan。」 | **无** |
| workflows | 「暂无可用的 Team Workflow。」 | 有（Plus） |
| blueprints | 「暂无可用的 Team Definition。」 | 有（Plus） |
| runs | 「暂无独立 Team Run。」 | 无（只有 Studio 折叠按钮） |

`plans` 和 `runs` 的空状态是死路——用户看到「没有」之后，界面上没有任何可点的下一步。

### 3.8 P1-4：运行监视区无优先级

`runtime-team-run-monitor.tsx:170-228` 顺序渲染：

```
RuntimeTeamRunPlanPanel
RuntimeTeamRunBudgetPanel
RuntimeTeamRunArtifactsPanel
RuntimeTeamRunGatesPanel
RuntimeTeamRunAttemptsPanel
RuntimeTeamRunTimeline
```

6 个面板等权堆叠，`runtime-team-run-monitor-sections.tsx` 有 48 处 `Panel` 引用。用户打开一个失败的 Run 时，第一眼看到的是 Plan 和 Budget，而真正需要的「为什么失败」在 Timeline 的最后。

对比实测的 Team 详情页：顶部横幅显示「1 个任务失败」，但下面的「概览 / 执行 / 诊断」三个折叠区默认全部收起，用户要自己点开才知道根因。

### 3.9 P2-1：Run 列表缺少显式「新建」入口

`runtime-team-run-list.tsx` 全文件只有 retry 和 select 两种交互，没有 create。创建能力藏在 `runtime-team-runs-view.tsx:156-166` 的一个折叠按钮里：

```tsx
<button onClick={() => setStudioOpen((open) => !open)}>
  {studioOpen ? "关闭 Studio" : "打开 Team Studio"}
</button>
```

按钮文案是「打开 Team Studio」，不是「新建 Run」。用户找不到。

### 3.10 P2-2 / P2-3：术语与内部实现泄漏

**中英混排**（`panels-teams-panels.ts:33-39`）：

```ts
teamsTab:     "团队"
runsTab:      "运行"
dispatchTab:  "调度"
profilesTab:  "角色 Profile"      ← 中英混
plansTab:     "计划"
workflowsTab: "Workflows"         ← 纯英文
blueprintsTab:"Blueprint"         ← 纯英文
```

同一概念多个叫法：`Team Definition`（catalog 标题）/ `Blueprint`（tab 名）/ `蓝图`（正文）三者指同一个东西。

**实现细节泄漏**：

| 文案 | 位置 | 问题 |
|---|---|---|
| 「Runtime 兼容模式：legacy_team_view。」 | team-snapshot | 内部枚举 |
| 「此 Runtime 未声明 run_draft_create」 | studio.quickStartUnsupported | 能力名 |
| 「Session ID 和状态是快照声明，不是 worker 存活证明」 | studio.membersHint | 后端语义 |
| 「编辑 JSON 时才会修改」 | blueprint settings | 承认界面不该这么设计 |

---

## 四、改造方案

### 4.1 总体目标

把「7 个平级标签页 + 33 字段表单」改造为：

**一条主流程（3 步）+ 一个专家区（可折叠）+ 持续可用的运行入口**

```
┌─────────────────────────────────────────────────────────┐
│  [ 创建 Team ]  [ 运行记录 ]  [ 我的资产 ]   ← 3 个入口   │
└─────────────────────────────────────────────────────────┘
              ↓ 点「创建 Team」
┌─────────────────────────────────────────────────────────┐
│  ① 说清要做什么  →  ② 确认人员分工  →  ③ 检查并启动      │
│  ─────────────────────────────────────────────────────  │
│  进度条： ●──────○──────○                                │
│  每步只说一句话，默认值全部预填                            │
│  [上一步]                                    [下一步]     │
└─────────────────────────────────────────────────────────┘
```

### 4.2 P0 改造：三步创建向导（Wizard）

**目标**：把 Blueprint / Workflow / Profile / Plan / Run 这些后端概念，收敛成用户能理解的三步。

#### Step 1「说清要做什么」— 单一输入框

**替代**：Team Studio 的 goal + Plan 绑定 + 成员 + 任务 + 依赖 + 设置（33 字段）

**新界面**：

```
┌──────────────────────────────────────────────┐
│  你想让这个团队完成什么？                      │
│  ┌────────────────────────────────────────┐  │
│  │ 例如：把 SAP 用户主数据导出成离线表，   │  │
│  │ 并生成字段说明文档                      │  │
│  └────────────────────────────────────────┘  │
│                                              │
│  💡 AI 会根据这个目标自动拆分任务和分工        │
│                                              │
│              [ 让 AI 帮我拆解 → ]             │
└──────────────────────────────────────────────┘
```

**交互**：用户只写一段自然语言。点「拆解」后调用 AI 生成成员与任务草稿，回填到 Step 2。

**技术落点**：
- 复用现有 `createRuntimeTeamRunDraft`（`team-product-runs.ts:35`），`goal` 字段即此输入
- 若 AI 拆解能力未就绪（`docs/architecture/team-architecture.md` §6.2 标注 AI Team Composer 为 🟡 仅契约切片），则**降级为模板选择**：

```
┌──────────────────────────────────────────────┐
│  选一个最接近的场景（可稍后调整）              │
│  ○ 单人写作  ○ 分析+写作  ○ 实现+评审         │
│  ○ 调研+汇总  ○ 自定义                         │
└──────────────────────────────────────────────┘
```

模板即预置的 Blueprint 草稿，避免用户从零填 33 个字段。

#### Step 2「确认人员分工」— 卡片式，非表单

**替代**：MembersSection(7) + TasksSection(12) + DependenciesSection(3) 并列

**新界面**：每个成员一张卡片，任务挂在成员下，依赖用连线或缩进表达。

```
┌──────────────────────────────────────────────┐
│  ② 谁来做，各自做什么         [ + 加一个角色 ]│
│                                              │
│  ┌────────────────────────────────────────┐  │
│  │ 🧭 负责人  Lead                     ▾   │  │
│  │    统筹、最后汇总                        │  │
│  │    任务：整体协调                        │  │
│  └────────────────────────────────────────┘  │
│  ┌────────────────────────────────────────┐  │
│  │ ✍️ 写手  Writer                     ▾   │  │
│  │    任务：导出用户主数据                  │  │
│  │    依赖：等「负责人」先完成规划          │  │
│  └────────────────────────────────────────┘  │
│                                              │
│  [上一步]                        [下一步 →]   │
└──────────────────────────────────────────────┘
```

**关键设计取舍**：

| 原来暴露 | 改造后 | 理由 |
|---|---|---|
| Session ID 手填 | 自动分配，不显示 | 用户不关心会话 ID，`membersHint` 自己也说「不是 worker 存活证明」 |
| capabilities 手填 | 由角色模板决定 | 角色选「写手」就自动带 write 能力 |
| priority 数字 | 去掉，用顺序表达 | 卡片从上到下的顺序即优先级 |
| depends_on 手填 ID | 下拉选「等哪个角色完成」 | 用角色名而非 task_id |
| 14 个 settings 字段 | 全部移入「高级」折叠，用默认值 | 见 4.4 |

#### Step 3「检查并启动」— 预检结果可视化

**替代**：Studio 的 serverBoundary 一行免责声明 + 直接点「创建」

**新界面**：

```
┌──────────────────────────────────────────────┐
│  ③ 准备好了                                      │
│                                              │
│  ✅ 目标已填写                                │
│  ✅ 2 个角色，2 个任务                        │
│  ✅ 模型路由：mdkj / gpt-6.1-terra            │
│  ⚠️ 写手当前会话被占用，启动时会等待           │
│                                              │
│  预计消耗：≤ 50k token，≤ 10 分钟             │
│                                              │
│  [上一步]                        [ 启动 → ]   │
└──────────────────────────────────────────────┘
```

**技术落点**：
- 预检复用 `getRuntimeTeamRunPreflight`（`teams.ts:192`）
- 路由信息复用 `route_preview`（已在事件流里验证可用，见 `task.route.resolved`）
- 「启动」= `createRuntimeTeamRunDraft` + `startRuntimeTeamRun`（两者前端已实现）

#### 与现有代码的映射

| 向导步骤 | 复用的现有 API | 需要新建 |
|---|---|---|
| Step 1 输入 | `createRuntimeTeamRunDraft` | 无 |
| Step 1 AI 拆解 | — | 若后端未就绪，用本地模板常量 |
| Step 2 成员/任务 | draft 的 `config` 字段 | 卡片式编辑器组件（替代 3 个 Section） |
| Step 3 预检 | `getRuntimeTeamRunPreflight` | 结果可视化组件 |
| 启动 | `startRuntimeTeamRun` | 无 |

**保留**：`TeamStudioPanel` 不删除，降级为「高级模式」，供需要的用户直接编辑完整 draft config。

---

### 4.3 P0 改造：消灭 5 个 JSON 文本框

**问题重述**：`policy` / `preferences` / `skill_policy` / `tool_policy` / `output_contract` 五项，当前是 5 个 `Textarea`。

**改造分三层**：

#### 层 1：默认完全隐藏（覆盖 90% 场景）

5 个 JSON 全部归入编辑器底部的一个折叠区：

```
┌────────────────────────────────────────────┐
│ ▸ 高级策略设置（可选，通常无需修改）         │
└────────────────────────────────────────────┘
```

折叠标题明确告知「通常无需修改」，默认收起。

#### 层 2：展开后是表单，不是 JSON

针对每一项给出结构化控件。以 `output_contract` 为例，其结构是 `{ required_sections: string[] }`（已在 `team-profile-editor-sections.tsx:190` 有现成的 Tag 编辑器实现）：

```
必需章节：
  [ 背景 ×]  [ 方案 ×]  [ 风险 ×]  [ + 添加 ]
```

以 `tool_policy` 为例，`{ allowed: string[], denied: string[] }` → 两个多选列表，选项来自已注册工具清单。

#### 层 3：JSON 仅作为逃生舱

折叠区底部提供一个「查看/编辑原始 JSON」链接，点击才切换到 textarea，且带 schema 校验提示。

**落地建议**：先实现层 1（改动最小，收益最大）。层 2 按字段逐步替换，`team-blueprint-editor-field-primitives.tsx` 已有的 `TextField` / `ReferenceKeyField` 可作为基础。

**同时清理**：`runtime-team-run-plan-panel.tsx:202` 的整份 Plan JSON 编辑，应改为「可视化步骤列表 + 高级 JSON 折叠」。

---

### 4.4 P1 改造：渐进披露（Progressive Disclosure）

**原则**：第一屏只放「不填就不能跑」的字段，其余全部折叠。

#### Team Studio / 向导 Step 2 的字段分层

| 层级 | 字段 | 默认状态 |
|---|---|---|
| **必填（第一屏）** | goal、成员角色、每个成员的任务描述 | 可见 |
| **常用（折叠，默认收起）** | 依赖关系、交付物、读写路径 | 收起，标题显示已填数量 |
| **高级（折叠，默认收起）** | maxConcurrency、maxWriters、reasoningEffort、tokenBudget、toolCallBudget、wallTimeBudget、outputDetailLevel、执行模式、规划深度 | 收起 |

即 SettingsSection 的 **14 个字段全部移入「高级」**，第一屏看不到。

#### Profile 编辑器的字段分层

| Section | 当前 | 改造 |
|---|---|---|
| basics | 3 字段 | 保留可见 |
| prompt | 4 字段 | 保留可见（核心） |
| behavior | 6 字段 | 折叠「输出风格」，默认按角色模板预填 |
| guardrails | 6 字段 | 折叠「工具权限」，默认继承 Team 策略 |
| routing | 10 字段 | **整段折叠**，默认「自动路由」，仅专家展开 |

`routing` 段的 provider / model / reasoningEffort 尤其应默认隐藏——上一轮修复已经证明：这些值由团队级 `aicli.teams.routing` 按难度自动决定（`difficulty_level` 来源），单个 Profile 里手填会与团队策略冲突。

#### 运行监视区的层级重排

当前 6 面板等权。建议重排为：

```
┌──────────────────────────────────────────────┐
│  状态横幅（成功/失败/进行中 + 一句话原因）      │  ← 最重要，置顶
├──────────────────────────────────────────────┤
│  ④ 立即要看                                    │
│   · 失败原因 + 建议动作                        │
│   · 任务进度（3/5 完成）                       │
│   · 实时事件流（最新 5 条）                     │
├──────────────────────────────────────────────┤
│  ▸ 任务详情（Attempts）                        │
│  ▸ 产出物（Artifacts）                         │
│  ▸ 审查关口（Gates）                           │
│  ▸ 预算（Budget）                              │
│  ▸ 计划（Plan）                                │
└──────────────────────────────────────────────┘
```

即：**失败原因置顶，其余按「用户想知道什么」排序，而不是按后端模块排序**。

实测截图证据：当前 Team 详情页顶部横幅已显示「1 个任务失败」，但下方的「执行 1/1」「诊断 1 个阻塞项」都是默认收起的折叠区——用户看到「失败」却看不到「为什么」。

---

### 4.5 P0 改造：建立跨面板关联

这是最容易被忽略但影响最大的一项。**每个面板都要告诉用户「你从哪来、下一步去哪」**。

#### 面包屑 + 下一步按钮

在每个详情页顶部加一条上下文条：

```
蓝图「数据分析团队」 v3  ›  计划 rev2  ›  运行 trun_76db…

[ ← 返回蓝图 ]                    [ 用此计划新建运行 → ]
```

#### 各处导流的补点清单

| 位置 | 增加 | 实现要点 |
|---|---|---|
| Blueprint 编辑器的 Profile 下拉 | 末尾加「+ 新建 Profile」选项 | 点击弹出轻量创建弹窗，不跳转丢失进度 |
| Blueprint 编辑器的 Workflow 下拉 | 同上 | 同上 |
| Blueprint 保存成功后 | 提示条：「已保存 · [用它编译计划 →]」 | 调 `compileRuntimeTeamPlan`（已实现，未接 UI） |
| Plan 详情页 | 「[ 用此计划新建运行 → ]」 | 跳 runs 并预选该 plan（`team-studio-plan-binding.tsx` 已有 Plan 下拉逻辑可复用） |
| Run 详情页 | 顶部显示来源 Definition 名 + 版本，可点回 | 从 `run.definition_id` + `definition_version` 取 |
| Plan 空状态 | 「还没有计划 · [ 从蓝图创建 →]」 | 直接修 P0-3 |
| Run 空状态 | 「还没有运行 · [ 创建第一个 Team →]」 | 直接指向向导 |
| Dispatch 面板 | 顶部提示「这是 legacy 调度路径 · [ 改用 Run →]」 | 明确两条路径的关系 |

#### 特别说明：补齐 Plan 创建入口（P0-3）

`compileRuntimeTeamPlan` 已实现但零调用。最小改动：

1. 在 `team-plans-panel.tsx` 的 header 加「[ 从蓝图编译 ]」按钮
2. 弹窗选一个已发布的 Blueprint（复用 `ReferenceKeyField`）
3. 填写 goal，调用 `compileRuntimeTeamPlan`
4. 成功后在 Plan 目录里选中新建项

这一步打通后，Blueprint → Plan → Run 的链条才真正闭合。

---

### 4.6 P2 改造：文案与术语

#### 统一术语表

| 后端概念 | 统一中文 | 禁止出现 |
|---|---|---|
| Blueprint / Team Definition | **团队模板** | Blueprint、Team Definition、蓝图 |
| Workflow | **协作流程** | Workflows、工作流 |
| Profile | **角色** | 角色 Profile、Profile |
| Plan | **执行计划** | Team Plan、计划书 |
| Run | **运行** | Team Run、执行实例 |
| Team (legacy) | **团队实例** | Team、legacy team |
| Dispatch | **快速派单（兼容模式）** | Dispatch、调度 |

#### 隐藏实现细节

| 当前文案 | 改为 |
|---|---|
| 「Runtime 兼容模式：legacy_team_view。」 | 「这是旧版团队视图，仅可查看。」 |
| 「此 Runtime 未声明 run_draft_create，因此 Team Studio 已禁用。」 | 「当前服务不支持在此创建团队，请联系管理员。」 |
| 「Session ID 和状态是快照声明，不是 worker 存活证明。」 | 直接删除（改为自动分配，用户无需理解） |
| 「Optional structured settings remain intact when left unchanged; edit JSON only when needed.」 | 「高级设置，通常无需修改。」 |

---

## 五、分阶段实施计划

### Phase 1：止血（1-2 天，代码量小，收益最大）

| 任务 | 文件 | 工作量 |
|---|---|---|
| 5 个 JSON 框收进折叠区 | `team-blueprint-editor-fields.tsx:337-358` | 小 |
| Plan 面板加「从蓝图编译」入口 | `team-plans-panel.tsx` header + `compileRuntimeTeamPlan` | 小 |
| 空状态补动作按钮（plans / runs） | `panels-teams-panels.ts` 文案 + 面板 header | 小 |
| Studio 的 14 个 settings 字段折叠 | `team-studio-settings-section.tsx` | 小 |
| 各详情页加来源面包屑 | `runtime-team-run-monitor.tsx` 顶部 | 小 |

### Phase 2：链条打通（3-5 天）

| 任务 | 说明 |
|---|---|
| 补 8 处跨面板导流（见 4.5 清单） | 每处都是加一个按钮 + 一个 `setSearchParams` |
| 运行监视区按优先级重排 | 失败原因置顶，6 面板改折叠 |
| Profile 的 routing 段折叠 | `team-profile-editor-sections.tsx:270-380` |
| 统一术语表落地 | 改 2 个 i18n 文件 + 跑 `lint:i18n` |

### Phase 3：向导（1-2 周）

| 任务 | 说明 |
|---|---|
| 三步向导组件 | 新组件 `team-wizard/`，替换 runs 页的首屏 |
| 卡片式成员/任务编辑器 | 替代 MembersSection + TasksSection |
| 模板库（5 个预置场景） | 常量文件，作为 AI 拆解未就绪时的降级 |
| 预检结果可视化 | 复用 `getRuntimeTeamRunPreflight` |
| TeamStudioPanel 降级为「高级模式」 | 保留，入口收进向导 Step 3 的「手动配置」链接 |

### Phase 4：AI 化（依赖后端）

| 任务 | 前置条件 |
|---|---|
| 自然语言 → 成员/任务拆解 | `docs/architecture/team-architecture.md` §6.2 中 AI Team Composer 从 🟡 转 ✅ |
| 目标 → 自动选模板 | 同上 |
| 运行失败 → 建议修复动作 | 复用现有诊断能力（`toolresult/diagnostic.go`） |

---

## 六、验收标准

改造完成后，用一个**从没接触过 Team 功能**的用户做验收，要求在不看文档的情况下完成以下任务：

| 编号 | 任务 | 通过标准 |
|---|---|---|
| A1 | 创建一个包含 2 个角色的团队并跑起来 | 3 分钟内完成，全程不出现 JSON 文本框 |
| A2 | 找到上次运行失败的原因 | 打开运行详情 5 秒内看到失败原因，无需展开折叠区 |
| A3 | 修改一个已有团队模板并重新运行 | 不需要理解 Blueprint / Plan / Run 的区别 |
| A4 | 从空白工作区开始 | 空状态直接给出可点击的下一步 |

**量化指标**：

| 指标 | 当前 | 目标 |
|---|---|---|
| 创建流程可见输入控件数 | 33 | ≤ 5（第一屏） |
| 可见 JSON 文本框 | 5 + 1（Plan） | 0（默认折叠） |
| 跨面板导流点 | 1 | ≥ 9 |
| 断链空状态 | 2（plans / runs） | 0 |
| 中英混排标签 | 3 | 0 |

---

## 七、不改的部分（明确边界）

以下能力属于后端缺口，不在本次前端改造范围：

| 项 | 原因 |
|---|---|
| Team-scoped Memory | `docs/architecture/team-architecture.md` §6.2 标注 ⛔ 未实现 |
| Blueprint clone / compose 路由 | 同上标注为「明确 API 边界」 |
| AI Team Composer 完整能力 | 同上标注 🟡 仅契约切片，Phase 4 依赖它 |

前端可以在这些位置给出「即将支持」的明确提示，但不做假实现。

---

## 八、附：缺陷定位索引

| 编号 | 主文件:行 |
|---|---|
| P0-1 | `summary-section.tsx:93-102` |
| P0-2 | `runtime-team-runs-view.tsx:57`（全仓唯一跳转） |
| P0-3 | `team-plans-panel.tsx:9-14`、`team-product-plans.ts:33` |
| P0-4 | `team-blueprint-editor-fields.tsx:315-358` |
| P1-1 | `team-studio-panel.tsx:440-477` |
| P1-2 | `team-profile-editor-sections.tsx`（27 处 label） |
| P1-3 | `panels-teams-panels.ts:11,208,717` |
| P1-4 | `runtime-team-run-monitor.tsx:170-228` |
| P2-1 | `runtime-team-run-list.tsx`（无 create） |
| P2-2 | `panels-teams-panels.ts:33-39` |
| P2-3 | `panels-teams-panels.ts:547,578` |

---

## 八、实施进度记录

### 2026-12-03 · Phase 3-1 落地：三步创建向导

| 项 | 状态 | 说明 |
|---|---|---|
| 三步向导（目标 → 队友 → 任务） | 已完成 | `team-wizard/team-wizard-panel.tsx`，在 `TeamFormDialog` 弹出面板内运行 |
| 场景模板库（5 个预置场景） | 已完成 | `team-wizard/team-wizard-templates.ts`：需求实现 / 缺陷排查 / 代码评审 / 技术调研 / 迁移改造 |
| TeamStudioPanel 降级为「高级模式」 | 已完成 | runs 页首屏不再直出 33 字段表单；高级模式带向导已填的目标、队友、任务作为初始值 |
| 表单弹窗化统一 | 已完成 | Blueprint / Profile / Workflow / Studio / 向导 全部走 `TeamFormDialog` |
| 运行草稿请求单一构造入口 | 已完成 | `team-studio/team-studio-draft-request.ts`，Studio 与向导共用，避免字段漂移 |

验收对照（本机 5193 + 后端 8101 实机验证）：

- 首屏输入控件：33 → 4（目标文本域 + 5 张场景卡 + 2 个入口按钮），全程无 JSON 文本框。
- 向导 3 步可前进/后退且目标不丢失；未填目标时「下一步」被拦截并给出中文提示。
- 第 3 步确认后创建成功，草稿运行 `trun_40d2a06490b24b...` 直接出现在运行目录并被选中（验证后已删除）。
- 「改用完整表单（高级模式）」把向导已填的「高级模式承接验证：检查迁移清单」与队友「评审者」带入 Studio 弹层，上下文不丢。

门禁（`frontend/`）：`tsc -b` 0；`vitest run runtime-teams + workspace-sidebar` 57 文件 / 297 用例全通过；`verify-frontend-i18n` scanned=1223 violations=0；`verify-max-lines` 0 个 >500 非空行。

### Phase 3 剩余项（未开始）

- 卡片式成员/任务编辑器（在向导第 2/3 步内直接增删改任务）。
- 预检结果可视化（创建后即时调用 `getRuntimeTeamRunPreflight` 并展示）。
- Phase 4：自然语言 → 成员/任务自动拆解（依赖后端 AI Team Composer）。

### 2026-12-03 · Phase 3-2 落地：卡片式任务编辑

| 项 | 状态 | 说明 |
|---|---|---|
| 卡片式任务编辑器 | 已完成 | `team-wizard/team-wizard-task-cards.tsx`：第 3 步每张卡可改标题、换负责人、删除，底部「添加任务」 |
| 卡片式队友编辑器 | 已完成（抽取） | `team-wizard/team-wizard-member-cards.tsx`，与任务卡同风格；移除队友会自动清空其任务负责人 |
| 依赖自动串联 | 已完成 | `buildSequentialDependencies`：任务顺序即执行顺序，增删后依赖重算，无需手填依赖边 |
| 第 3 步从「只读确认」升级为「就地编辑」 | 已完成 | 保留目标与「队友 N 位 · 任务 M 个」摘要，减少在向导与高级模式之间来回跳 |

实机验证（5193 + 8101）：把第 1 个任务标题改为「梳理需求边界（已编辑）」并新增一个任务后创建，服务端快照为
`task-1:梳理需求边界（已编辑）:member-1 / task-2:实现变更:member-2 / task-3:新任务:member-1`，
依赖 `task-2←task-1`、`task-3←task-2`（验证后草稿已删除）。

门禁：`tsc -b` 0；`vitest run team-wizard + team-studio` 4 文件 / 19 用例通过；i18n scanned=1225 violations=0；max-lines 0 超行（`team-wizard-panel.tsx` 449 非空行）。

### 2026-12-03 · Phase 3-3 落地：七标签并列 → 三段主线

问题：首屏把 7 个视图（团队旧版/运行/快速派单/角色/执行计划/协作流程/团队模板）平铺成同权按钮，
用户既不知道「先定义什么」，也看不出「角色 → 流程 → 模板 → 计划 → 运行」的因果链。

改造：新增 `runtime-teams/team-stage-nav.tsx`，用三段式阶段卡替换原 7 个并列按钮。

| 项 | 状态 | 说明 |
|---|---|---|
| 三段阶段卡 | 已完成 | ① 定义能力（角色/协作流程/团队模板）→ ② 生成计划 → ③ 创建并运行，每段带一句「这段在做什么」 |
| 子视图渐进披露 | 已完成 | 只渲染当前阶段的子视图 chip，其余阶段的 tab 不再抢占首屏 |
| 「下一步」推进按钮 | 已完成 | 定义 → 执行计划、计划 → 运行；终点阶段不显示，避免无意义跳转 |
| 低频/遗留入口收敛 | 已完成 | 快速派单、旧版团队记录收进「更多」折叠区，默认关闭；`team_view=dispatch|teams` 深链仍可直接落位 |
| 已完成的阶段弱高亮 | 已完成 | 位于当前阶段之前的阶段用 teal 边框标记「已走过」 |
| 首屏噪声清理 | 已完成 | 移除摘要条里无信息量的 `TEAMRUN_TRUN_...` 截断 ID 徽标；刷新按钮改为固定尺寸并顶部对齐 |

兼容性：URL 参数 `team_view` 的 7 个取值全部保留，深链与既有导流点（`openRunFromPlan`、发布后跳计划等）不受影响。

门禁：`tsc -b` 0；`vitest run runtime-teams + workspace-sidebar` 58 文件 / 298 用例通过（新增 `team-stage-nav.test.tsx` 4 例）；
i18n scanned=1226 violations=0；max-lines 0 个 >500 非空行。

配套文档：新增 `docs/user-guide/team.md`（团队功能使用手册：概念关系、主线三步、五分钟上手、监控面板、FAQ）。

### 2026-12-03 · 角色表单字段分级与控件降负担

用户反馈：「在创建角色时，为什么那么多的输入选项，而且很多是输入框，哪些是必要的，哪些是可选的，哪些是可以优化使用选项列表」。

#### 1. 根因（不是随手多写字段）

| 现象 | 真实原因 |
|---|---|
| 24 个字段平铺、视觉权重相同 | 编辑器按后端 `RuntimeTeammateProfile` 结构逐字段铺开，没有「必填/可选」分层 |
| `approach / verbosity / autonomy / reasoning_effort` 原本都是自由文本框 | 后端 `backend/internal/team/teammate_profile.go` 对这四个字段只做 `TrimSpace` + 长度 ≤32 校验，**没有枚举**，前端无法合法地做成纯下拉 |
| `responsibilities / expertise / decision_policy / required_sections / allowlist / denylist / preferred / required` 原本是「一行逗号分隔」文本域 | 后端是 `[]string`，前端图省事用了文本域 + 逗号约定，用户既要记分隔符又要防重复 |
| `provider / model` 只能手打 | 前端没接入运行时模型目录，用户需要背 provider 名与模型名 |

#### 2. 字段分级（当前实现）

**必填 2 项**（唯一阻塞提交的字段）：

| 字段 | 控件 | 校验 |
|---|---|---|
| `profile_key` | 文本框（仅新建可改） | 非空，创建后不可变 |
| `name` | 文本框 | 非空 |

**可选 22 项**，按「新手是否需要看见」分为四段，默认只展开「基本信息」：

| 分区（可折叠） | 字段 | 控件 | 默认展开 |
|---|---|---|---|
| 角色提示词与专业能力 | `role_prompt` | 文本域 | 否 |
| | `responsibilities` / `expertise` / `decision_policy` | 标签片（Token） | 否 |
| 输出与工作风格 | `working_style.approach` / `verbosity` / `autonomy` | **可选项可手输**（Combo + 预设建议） | 否 |
| | `output_contract.format` | 下拉（markdown/json/text，后端有枚举） | 否 |
| | `output_contract.required_sections` | 标签片 | 否 |
| 审查与工具护栏 | `self_review_required` / `evidence_required` / `inherit_team_policy` | 开关 | 否 |
| | `tool_policy.allowlist` / `denylist` | 标签片 | 否 |
| 技能、模型与上下文 | `skill_policy.mode` | 下拉 | 否（带「通常不需要改这里」提示） |
| | `model_preference.provider` | Combo（建议来自运行时模型目录，实测 60 个 provider） | 否 |
| | `model_preference.model` | Combo（建议随 provider 联动，`mdkj` → 7 个模型含 `gpt-6.1-terra`） | 否 |
| | `model_preference.reasoning_effort` | Combo（minimal/low/medium/high/max） | 否 |
| | `skill_policy.preferred` / `required` | 标签片 | 否 |
| | `context_policy.*`（3 个开关 + 预算数字） | 开关 / 数字框 | 否 |

#### 3. 控件降负担改造清单

| 改造 | 数量 | 实现 |
|---|---|---|
| 自由文本 → 带建议的可选项（仍可自由输入） | 5（approach / verbosity / autonomy / provider / model / reasoning_effort 中的文本类共 6 个，其中 provider/model 走目录） | `team-profile-form-fields-extra.tsx` 的 `TeamProfileComboField`，原生 `input + datalist`，不引入额外状态 |
| 逗号文本域 → 标签片 | 8 | `TeamProfileTokensField`：回车/失焦提交、`×` 删除、粘贴按 `,，、;；换行` 拆分、自动去重 |
| 分区折叠（渐进披露） | 4 个分区 | `TeamProfileSection collapsible`，新建时全部收起 |
| 必填/可选标识 | 2 个徽标 | 「必填 2 项」/「可选」，让用户一眼看到提交门槛 |
| 拆分文件以满足 500 行限制 | 1 → 2 | `team-profile-editor-sections.tsx`（基本信息 + 提示词）与 `team-profile-editor-sections-advanced.tsx` |

#### 4. 实机验证（5193 + 8101）

- 新建角色弹层：标题下「草稿 / 版本 0」，第一段标题为「基本信息 必填 2 项」，`角色 key`、`名称` 带 `required`，`描述` 无必填标记；其余四段均为 `expanded=false` 的折叠区。
- 展开「输出与工作风格」：`工作方式`、`详细程度`、`自主程度` 渲染为 combobox（带建议下拉），`必需输出章节` 提示「回车添加一条，点 × 删除。」
- 展开「技能、模型与上下文」：`首选 provider` 为 combobox；填入 `mdkj` 后 `首选模型` 出现下拉箭头（模型建议随 provider 联动）。临时插桩实测同一渲染帧内 `providers=60`、`sel="mdkj"`、`models=7`，插桩已移除。
- 未创建任何角色（验证过程只改草稿状态，未提交）。

门禁：`tsc -b` 0；`verify-max-lines` 0 个 >500 非空行（advanced 文件 375 非空行）；`verify-frontend-i18n` scanned=1229 violations=0；`vitest run runtime-teams + workspace-sidebar` 59 文件 / 302 用例通过（新增 `team-profile-form-fields-extra.test.tsx` 4 例）。

#### 5. 仍存在的边界（未在此轮处理）

- 后端对 `approach/verbosity/autonomy/reasoning_effort` 仍无枚举约束：前端给了建议值，但不阻止用户输入任意字符串；若要真正「只能选」，需后端先给出枚举或白名单。
- `model` 建议依赖用户先选 provider；provider 留空时该字段仍为纯文本框（符合「留空即继承默认」的语义，但无法给出 616 个模型的候选）。
- 提示词内容质量（`role_prompt` 是否写得好）目前没有任何前端引导，下一轮可考虑「按角色类型生成/校验提示词」。

### 第 15 轮：预检文案本地化 + 向导自动分配运行时会话（2026-12-03）

#### 1. 问题（第 14 轮端到端实操暴露）

- 向导产出的团队草稿里 `members[].session_id` 全为空，服务端预检必然出现 3 个阻塞项（`teammate_session_missing`、`task_assignee_session_missing` ×2），`启动运行` 永久禁用，用户无法从向导走到真实执行。
- 预检发现的 `message` / `remediation` 直接渲染服务端英文原文，中文界面里出现英文句子与英文 `severity`。

#### 2. 修复

| 问题 | 修复 | 文件 |
|---|---|---|
| 预检文案硬编码英文 | 新增统一取词模块：`knownPreflightCodes`（43 个 code）+ `preflightFindingText()` + `preflightSeverityLabel()`；已知 code 走 `panels.teamsPanels.details.preflight.codes.<code>.{message,remediation}`，未收录 code 回退服务端原文 | `runtime-team-details-panel/preflight-findings-text.ts`（新增） |
| 4 处渲染点各自拼字符串 | 统一改用上面的模块（详情面板分组、运行监控摘要的「首个阻塞项」、纠偏横幅的下一步、弹层内逐条发现） | `preflight-section.tsx`、`runtime-team-run-preflight-findings.tsx`、`runtime-team-run-monitor-sections.tsx`、`verdict-banner.tsx` |
| 缺文案 | zh-CN / en-US 同步补齐 43 个 code × `message`/`remediation` 与 `severity.{blocker,warning,info}` | `i18n/resources/{zh-CN,en-US}/workspace/panels-teams-panels.ts` |
| 向导不创建运行时会话 | 创建草稿前 `provisionMemberSessions()`：对 `session_id` 为空的队友逐个 `createRuntimeSession({ title: "<目标前 40 字> · <队友名>", user_id: "team-wizard-<stamp>-<n>" })` 并回写；失败则中止并提示 `sessionProvisionFailed`；第 2/3 步补「会话由系统分配」说明 | `team-wizard/team-wizard-panel.tsx` |

#### 3. 实机验证（5193 + 8101，2026-12-03 22:52）

- 旧草稿 `trun_5f4f60f3…`：预检摘要已显示中文「首个阻塞项：该任务的负责人没有运行时会话。」，逐条发现与 severity 同为中文。
- 向导三步（目标「验证向导修复：分工统计 runtime-teams 组件目录的文件数量，输出 3 行结论」→ 模板「实现一个需求」→ 队友 2 / 任务 2）→ 创建成功：`trun_243f542820e24c0eba00adaf16107187`，`DRAFT` v1。
- 新草稿快照与预检：
  - `0 个阻塞项，0 个警告，0 条信息`，结论文案「可以启动」「服务端未返回预检问题。」
  - 任务 1 → `session_20261203225258_q9tk8f4e`，任务 2 → `session_20261203225258_valuWLSn`（会话已绑定）
  - 路由预览 `RESOLVED`：provider `mdkj` / model `gpt-6.1-terra`，来源 `difficulty_level`
  - `启动运行` 按钮可用（旧草稿为 disabled）
- 未点击启动：真实运行会消耗模型额度并长时间占用，本轮只验证到「可启动」。

#### 4. 测试与门禁

- 3 个测试的 `t` mock 补齐 i18next `defaultValue` 语义（第二参数为字符串时直接返回），断言仍校验服务端原文兜底；向导测试新增 `createRuntimeSession` mock，并断言 `config.members[].session_id` 非空。
- `tsc -b` 0；`verify-max-lines` 0 个 >500 非空行（1803 文件）；`verify-frontend-i18n` scanned=1230 violations=0；`vitest run runtime-teams + workspace-sidebar` 59 文件 / 302 用例通过。

#### 5. 清理与后续

- 已删除验证草稿 `trun_5f4f60f3…`、`trun_243f5428…`（`DELETE /api/runtime/team-runs/{id}` → 200 / `deleted:true`）与全部 `*.bak-*`、`tmp/patch-*.mjs`、`frontend/*.tmp.json` 残留。
- 仍未做：真实启动一次团队运行（会消耗额度）；向导的会话标题策略（当前取目标前 40 字 + 队友名）尚未在长目标下验证截断表现。

---

### 第 16 轮：顺序执行（依赖串行）实测与调度缺陷修复（2026-12-04）

#### 1. 问题现象

两任务串联的真实运行（`goal=顺序验证：先列目录，再汇总`，`execution.mode=sequential`，2 名队友/2 个任务/1 条依赖边）：

- 任务 1（列目录）正常执行完成，摘要为真实工作区内容，路由 `mdkj / gpt-6.1-terra`。
- 任务 2（汇总）在任务 1 完成的同一毫秒被提升为 `ready`（事件 seq 1–8），**但此后 30 分钟以上没有被领取**：`status=ready`、`attempt=0`、无 `task.started`；队友均为 `idle`；运行长期停在 `active / running`，界面显示「总结 等待中」。

结论：依赖门禁本身正确，问题在「谁可以被调度」。

#### 2. 根因（数据库与代码双向印证）

1. `teams.max_teammates` 被 `preferences.execution.max_concurrency=1` 收窄为 1，而名册里有 2 名队友（`backend/internal/team/team_effective_settings.go` 的 `ApplyTeamRunEffectiveSettingsLimits`，语义是「并发」，却写进了本来是「名册容量」的字段）。
2. `Orchestrator.ClaimReadyTasks` 用 `idle = idle[:available]` **按名册顺序**截断空闲队友，只保留排在前面的队友，把固定指派（pinned）给后面队友的就绪任务永久排除在候选之外，认领条件恒不成立。

即：把「并发上限」当成了「谁有资格干活」。顺序执行时队友数 > 并发上限，必然出现「后面的环节永远轮不到」。

#### 3. 修复

- `backend/internal/team/orchestrator.go` `ClaimReadyTasks`：删除按名册顺序截断空闲队友的写法；改为并发槽位计数 `claimSlots = maxTeammates - activeCount`，固定指派循环与自动分配循环都按槽位收敛。并发上限仍然生效，但不再决定「谁能被选中」。
- `backend/internal/api/runtimeapi/team_lifecycle.go` 新增 `Handler.ResumeTeamLoops()`，并在 `backend/cmd/runtime-server/main.go` 创建 handler 后调用：**重启后自动把仍处于 active 的团队运行重新拉进调度循环**。修复前，重启后的活跃运行不会自行续跑，要等到某个无关 API 触发 `SyncLoops`（例如暂停/恢复）才会动，表现为「活着但不跑」。

#### 4. 回归测试

- 新增 `TestOrchestratorClaimReadyTasksClaimsPinnedTaskBeyondRosterCapacity`：`max_teammates=1`、两名空闲队友、就绪任务固定指派给「第二个」队友 → 必须被认领；随后在并发槽位用尽时，另一个就绪任务不得被同时认领。
- `go test ./internal/team` 全量通过（14.6s）；`go test ./internal/teamsupervisor` 通过；`go test ./internal/api/runtimeapi -run 'TestTeamOrchestrator|TestTeamRun'` 通过。

#### 5. 实机验证（5193 + 8101）

- 用修复后的二进制重启后端，对**同一个之前卡住的运行** `trun_ed1e2f93feb34bf8bf242d08e1839b8c` 执行暂停→恢复（触发循环重新拉起）。
- 恢复后事件序列：`team.run.paused(9) → team.run.resumed(10) → task.started(11) → task.route.resolved(12) → task.dispatch.requested(13) → task.dispatch.started(14) → task.completed(15) → task.dispatch.completed(16) → team.completed(17) → team.summary(18)`。
- 任务 2 由 `mate_a4cb66cdf236e0fcda27ff20e03f74d8` 认领，`elapsed_ms=10306`、`steps=2`、`route=mdkj / gpt-6.1-terra`，摘要「上一步列出的根目录前 3 个条目是：.aicli/、.tmp/、aicli-2x.exe。」，团队总结按序列出两条 `[done]` 任务。
- 运行终态 `done / terminal`，界面「顺序验证：先列目录，再汇总」显示 **已完成 / 已结束 / 总结就绪**，活跃运行数归 0。
- 重启自动续跑验证：重启后 10 秒内，7 个历史 active 团队的所有者租约心跳全部由新进程接管（无需任何 API 调用）。

#### 6. 未覆盖 / 后续

- 未验证并行模式（`parallel`）、更长串联链（≥3 环）、任务失败后对下游的阻塞传导（`ReconcileFailedTaskDependencies` 只做了代码审查）。
- 语义遗留：`max_teammates` 同时承担「名册容量」和「并发上限」两种含义，建议后续拆成 `max_members` 与 `max_concurrency` 两个字段，并把预检提示从「活跃队友超限」改为「并发上限小于队友数，串行执行时可以调大」。
- 探针运行 `trun_ed1e2f93…` 已完成、无法删除（产品约束：仅草稿可删），会留在运行列表里。
