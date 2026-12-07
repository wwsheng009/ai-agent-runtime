# Supervision 架构收敛实施文档

> **文档性质**：重构实施文档（不是又一份功能方案）。
> **唯一目标**：把 `backend/internal/supervision` 及其关联的 turn 生命周期，从"多真相 + 多路径 + 多开关"收敛到"单一真相 + 单一状态机 + 单一谓词"，并**在此过程中净删代码**。
> **适用对象**：本仓库所有后续涉及 subagent / team / 后台任务监督的改动。
> **生效方式**：本文档第 2 节的约束与第 5 节的门禁是**硬约束**，违反即视为不合格改动，与功能是否可用无关。

---

## 0. 文档定位与使用方式

本文档取代过去"发现缺口 → 写方案 → 加开关 → 加旁路"的演进方式。它回答三个问题：

1. **现在到底哪里有问题**（第 1 节，全部结论附可复现度量）
2. **正确形态是什么**（第 3 节，核心类型与不变量）
3. **怎么走过去，且保证不倒退**（第 4、5、6 节）

使用规则：

- 任何 PR 若触碰 `backend/internal/supervision`、`backend/internal/subagentbatch` 的 `turn_suspension*`/`parked_turn_state`、`backend/internal/team` 的任务状态、或两个宿主的 `supervision_*` / `chat_actor_*` 监督文件，**必须先引用本文档的某个 Phase 编号**，并附上该 PR 的删除清单。
- 没有删除清单的 PR，一律视为"补丁类操作"（第 2.1 节），不合入。
- 本文档自身也不允许被"增补章节"的方式修改；修改必须同时删掉一段等价长度的旧内容。

---

## 1. 诊断结论（可复现度量）

### 1.1 度量基线

数据采集于 2026-12-06，`git HEAD cdf89faf`，工作区含未提交改动（包内 32 个 dirty 路径）。

| 维度 | 实测值 | 采集方式 |
|---|---|---|
| 生产代码 | 51 文件 / 20,728 行 | `Get-ChildItem *.go` 排除 `_test.go` |
| 测试代码 | 78 文件 / 15,352 行 / 380 个 `Test*` | 同上 |
| 入库依赖面 | 126 文件 / 8 个包 / 270 个导出标识符 | 全仓 `supervision\.` 引用扫描 |
| `Store` 接口 | **51 个方法** | `store.go:17-184` |
| 接口总数 | 28 个 / 94 个方法 | 包内 `type ... interface` 扫描 |
| 宿主注入缝 | 33–40 处 | 4 setter + 16 函数字段 + 6 命名函数类型 + 11 接口字段 |
| 核心结构字段 | `ExecutionRun` 38、`SnapshotItem` 35、`Notification` 27、`WakePending` 22 | 导出字段计数 |
| 配置结构 | **13 个** `*Config/_Policy/_Limits/_Options`，同一概念在多处重复 | 包内类型扫描 |
| 状态词汇 | **67 套**（33 带类型 + 34 裸字符串常量块），≈260 个状态常量 | 跨 8 个包枚举，见附录 C |
| 词汇转换点 | **109 处**，涉及 91 个（源→目标）词汇对 | 见附录 B |
| 持久化 | 13 张表；全包仅 **10 处** `BeginTx` | `CREATE TABLE` / `BeginTx` 扫描 |
| 语义常量 | 12 个 sentinel error，对 32 个自由文本 reason 字符串（仅 `resume_admission.go`） | — |
| 兼容包袱 | 84 处 `legacy`、28 处 `unwired`、14 处 `byte-identical`；`TODO/FIXME` = **0** | 关键词统计 |
| 注释占比 | 25%（4,150 行注释 / 16,602 行代码） | 行分类统计 |

### 1.2 演进速率（git 实测，123 天 / 77 次提交）

| 月份 | 提交 | 增 | 删 | 净增 | 月末非测试 LOC |
|---|---|---|---|---|---|
| 2026-08 | 7 | 8,095 | 80 | +8,015 | 4,920 |
| 2026-09 | **43** | **20,430** | **631** | +19,799 | 14,570 |
| 2026-10 | 13 | 2,375 | 204 | +2,171 | 15,604 |
| 2026-11 | 13 | 8,551 | 582 | +7,969 | 20,330 |
| 2026-12 | 1 | 289 | 3 | +286 | 20,521 |
| **合计** | 77 | **39,740** | **1,500** | **+38,240** | — |

- **增删比 26:1**；删除仅占新增的 3.8%。
- 提交信息分类：fix 类 26 次（33.8%），feat 类 50 次（64.9%）。
- 同期 `docs/plan` 下相关方案 17 篇（2026-04-29 → 2026-11-11）。
- 6 个三态 `*bool` 开关**全部**在 2026-09-17 → 09-28 之间加入，之后未删任何一个。

### 1.3 六个结构性问题（每条附证据，详细分析见评审报告）

| # | 问题 | 关键证据 |
|---|---|---|
| A | **核心抽象缺位**：一个"被监督工作单元"被拆成 5 张表 / 6 个记录类型 / 4 个字符串前缀 | `TurnSuspension`(无状态字段) + `ExecutionRun` + `WakePending` + `ResumeClaim` + `Notification` + `ParkedTurnStateRecord`；前缀 `agent_session:`/`team:`/`job:`/裸 batch，13 个辅助函数、58 处引用 |
| B | **同一生命周期两套状态机并行，且无退出判据** | `parked_turn_state.go:11-14` 自述 "dual-written … becomes the read side only after the shadow-read comparison passes"；`parked_reconcile.go:43-58` 双写；`parked_turn_shadow.go` 只记日志；`settled_sweep.go:96-118` 索引回退 + 二次加载 |
| C | **唤醒→恢复无事务边界、无显式状态机** | `wake_consumer.go:109-369` 单函数 260 行、10 个一致性关注点、6 处手写回滚、2 个心跳 defer、3 层 fence；13 表仅 10 处 `BeginTx` |
| D | **阶梯/优先级不是类型** | `execution_supervisor.go:721-806` 用 `handled bool` 阻止落兜底；四档语义只在注释（piggyback/report/decide/fallback）；`autoExtendRun` 被 3 个入口调用 |
| E | **同一事实多个权威答案** | 4 套健康判定（阶梯 / `alerts.go:72` 独立阈值 / snapshot 汇总 / `metrics_readout.go` MisKill）；7 个 settlement 函数（`obligation_resolver.go:205-281`）；`team` 包 3 个终态谓词 |
| F | **宿主中立边界失效** | 约 15 对平行实现（progress check / wait feedback / resume results / parked resume / batch recovery / wake drain / admission / 义务投影）；`supervision_progress_check.go:13-15` 自述"把 CLI 的契约原样搬到 API 路径"；`chat_actor_host.go` 4,338 行 / 140 函数 |

### 1.4 一条已验证的现网缺陷（作为"必须现在动手"的理由）

`backend/internal/team/agent_task_registry.go`：

```go
// 行 1136：入口只接受 done|failed
if !isAgentControlTerminalTaskStatus(status) {   // 定义在 1916，缺 cancelled
    return nil, fmt.Errorf("unsupported terminal task status: %s", request.Status)
}
// 行 1154：18 行后，判断已存状态，接受 done|failed|cancelled
if IsTerminalTaskStatus(current.Status) {        // 定义在 types.go:61，含 cancelled
    if current.Status != status { return nil, fmt.Errorf("terminal task status cannot be changed") }
}
```

**后果**：task 一旦被其它路径置为 `cancelled`，该 API 既不能改变它、也不能幂等重放它（1136 不接受 cancelled 作为目标状态，1154 又判定它是终态）。

同包内还有第三个谓词 `isAgentControlClosedTaskStatus`（1925），定义与 `IsTerminalTaskStatus` 相同，**0 个调用点**。

**这不是风格问题，是三个谓词分别由三个人在不同时间写下、13 处用 A、1 处用 B、1 个无人使用的结果。** 没有任何测试覆盖 `cancelled` 入口，因此它至今没被发现。

### 1.5 根因判定

> 系统只有加法，没有减法。每一次现场故障都被**正确**修复了，但修复产物是"再加一条路径"，从未删掉一条旧路径。

三条机制互相强化：

1. **兼容性被当成不可谈判的硬约束**（14 处 `byte-identical`）→ 无法改语义，只能加新语义 + 开关。
2. **没有人/工具对"这两个补丁是不是同一个概念"负责** → 4 套健康判定、7 个结算函数、2 套状态机都是这样长出来的。
3. **没有可执行的架构约束** → 依赖方向、状态单一来源、宿主不得重实现协议，全都没有写成测试，只能靠 review，而 review 在 4 万行增量面前必然失效。

---

## 2. 不可谈判的约束（先立规矩，再谈方案）

> 本节是全文档最重要的部分。**没有本节，第 4 节的任何方案都会在 6 个月内退化成第 1 节描述的样子。**

### 2.1 "补丁类操作"的可判定定义

以下 5 条任一命中，即为补丁类操作，CI 拒绝合入（判定方式见第 5.2 节）：

| 编号 | 判定条件 | 为什么禁止 |
|---|---|---|
| **P1** | 新增 `*bool` 字段、`Enabled` 字段、或任何"用于兼容旧行为"的开关 | 现有 6 个三态开关 `nil` 语义不一致，已无法从代码推断行为 |
| **P2** | 新增状态常量，但未在同一 PR 删除至少一个旧常量 | 状态词汇已 67 套；只增不减必然继续膨胀 |
| **P3** | 新增表 / 新增列，用来旁路既有状态机 | 这是 B 类问题的复制机制；当前已有 13 表 / 7 处内联状态集 |
| **P4** | 新增与既有函数语义重叠的 `XxxWithYyy` 变体（同前缀函数 ≥2 且差异只是可选参数） | 7 个 settlement 函数就是这样长出来的，且给出不同答案 |
| **P5** | 双写（同一事实同时写两处存储/两个状态机） | B 类问题的直接来源；迁移必须是一次性切换，不是永久双写 |

### 2.2 净删率门禁

每个 Phase 结束时统计该 Phase 涉及路径的 `deletions / insertions`：

| Phase | 允许的净删率下限 | 说明 |
|---|---|---|
| Phase 0 | 不要求 | 只装门禁，不改行为 |
| Phase 1 | ≥ 0.6 | 删矛盾、删死代码 |
| Phase 2 | ≥ 0.7 | 类型化替代前缀函数 |
| Phase 3 | **≥ 1.0** | 5 表合 1，必须净删 |
| Phase 4 | ≥ 0.5 | 拆函数，新增结构化代码但有删除 |
| Phase 5 | **≥ 1.5** | 合并两宿主，主要产物是删除 3,000–4,000 行 |
| Phase 6 | ≥ 1.0 | 健康判定合并 |

**全项目终局要求**：累计 `deletions / insertions ≥ 1.0`，即这次收敛的净结果是**代码变少**。若最终净增，视为收敛失败，不论功能是否更正确。

### 2.3 冻结清单（Phase 0 起立即生效，直至对应 Phase 解除）

| 冻结项 | 解除条件 |
|---|---|
| 新增 `supervision` 包的状态常量 | Phase 3 完成（届时只允许 canonical `TurnPhase`） |
| 新增数据库表 / 新增状态列 | Phase 3 完成 |
| 新增 `*Config` 结构 | Phase 6 完成（届时只允许一个 `Config` + 一个 `Policy`） |
| 两个宿主新增 `supervision_*.go` / `chat_actor_*supervision*.go` 文件 | Phase 5 完成 |
| `ProjectLifecycle` / `ScheduleWake` 增加新的必填参数 | Phase 4 完成 |
| 新增"自愈扫描循环"（ticker） | 永久（新增扫描必须先删除一个既有扫描） |

### 2.4 明确"不做"的事

以下做法看似稳妥，实际是 B/C 类问题的复制机制，**明确禁止**：

- ❌ 为迁移做"双写 + 影子比对 + 灰度开关"三件套。改为：**一次性 migration + 单写 + 失败则回滚版本**。
- ❌ 保留旧路径"以防万一"。改为：**旧路径在 Phase 结束当天删除**，删除日期写进 PR 描述。
- ❌ 加"兼容层"超过一个发布周期。兼容层必须带 `// DEADLINE: <version>` 注释，超期 CI 报警。
- ❌ 用注释解释顺序不变量。改为：**顺序由类型保证**（只有 `Submitting` 才能进 `Accepted`）。
- ❌ 用 `byte-identical` 作为新特性的默认约束。改为：**输出兼容性只在 Phase 内保证，跨 Phase 允许变更有记录的变化**。

---

## 3. 目标架构

### 3.1 三条不变量

| 不变量 | 内容 | 违反的判定 |
|---|---|---|
| **I-1 单一状态机** | 一个 turn 的生命周期只有 `TurnPhase` 一个状态机、一个 `Transition` 函数、一张表 | 出现第二个状态字段/表描述同一过程 |
| **I-2 单一身份** | 义务是 `Obligation{Kind, ID}` 类型，不是字符串前缀 | 出现 `strings.HasPrefix(obligationID, ...)` |
| **I-3 单一权威** | "是否终态 / 是否可恢复 / 是否健康"由唯一谓词表回答，其余全部是渲染 | 出现第二个 `IsTerminal*` / `Judge*` |

> **关键判断**：`ParkedTurnState`（`subagentbatch/parked_turn_state.go:15-24`，6 个状态：`parked/wake_ready/claimed/submitted/consumed/settled`）**已经就是正确的形状**。
> 本次收敛不是推翻它，而是**让它成为唯一**，并把 `TurnSuspension` 的 flag 位、`WakePending.DeliveryState`、`ResumeClaim.State`、三张表一起删掉。
> 这一点很重要：减少破坏面，也减少"再来一次重写"的诱惑。

### 3.2 核心类型

```go
// 1) 义务：替代 4 个字符串前缀 + 13 个辅助函数
type ObligationKind uint8

const (
    ObligationBatch ObligationKind = iota + 1
    ObligationAgentSession
    ObligationTeam
    ObligationBackgroundJob
)

// 唯一的编码/解码入口；禁止在其它位置做前缀判断
func (k ObligationKind) Encode(id string) string
func ParseObligation(raw string) (Obligation, error)

type Obligation struct {
    Kind ObligationKind
    ID   string
}

// 2) 义务事实：由 resolver 提供，不允许调用方自己拼状态
type ObligationState struct {
    Obligation
    Phase     Phase      // canonical，见下
    Reason    ReasonCode // 类型化，不是自由文本
    UpdatedAt time.Time
}

// 3) 唯一状态机：一个 turn 的恢复生命周期
type TurnPhase uint8

const (
    PhaseParked TurnPhase = iota // 父 turn 已挂起，等待义务
    PhaseWakeReady               // 全部义务终态，可唤醒
    PhaseClaimed                 // 已被某个 worker 独占
    PhaseSubmitted               // 已提交给宿主（不可重放）
    PhaseConsumed                // 宿主已接受并消费
    PhaseSettled                 // 已结算，终态
)

// 唯一的转移入口。非法转移返回 typed error，不返回 nil。
func Transition(from TurnPhase, ev TurnEvent) (TurnPhase, error)

type TurnEvent uint8

const (
    EventObligationsSettled TurnEvent = iota + 1
    EventClaimAcquired
    EventClaimLost
    EventSubmitAccepted
    EventSubmitRejected
    EventConsumed
    EventSettled
    EventAbandoned
)
```

设计要点（每条都对应一个现存问题）：

| 设计点 | 解决的现存问题 |
|---|---|
| `TurnPhase` 只有 6 值，且是唯一状态 | 消除 67 套词汇中的 12 套（`ParkedTurnState` + `DeliveryState` + `ResumeClaimState` + `ParentTurnState` + … 的并集） |
| `Transition` 是唯一入口 | 消除 `parked_turn_state.go` 里 7 处内联 allowed-from SQL 集合 |
| `Obligation` 是类型 | 消除 13 个前缀函数、58 处分支、"第 5 种义务静默漏判"风险 |
| `ReasonCode` 是类型 | 消除 32 个自由文本 reason 字符串（它们现在直接进模型 prompt） |
| 无 `bool` 生命周期字段 | 消除 `ResultsConsumed` / `MarkerRepairRequired` / `TurnParked` 这类"用 bool 表示状态" |

### 3.3 存储布局：13 表 → 9 表（核心 5 表合 1）

**现状**：描述"一个 turn 的恢复过程"用了 5 张表

```
turn_suspensions            (subagentbatch)  挂起记录
parked_turn_states          (subagentbatch)  状态投影（双写）
supervision_wake_pending    (supervision)    唤醒队列
supervision_resume_claims   (supervision)    恢复占用
supervision_wake_delivered  (supervision)    投递台账
```

**目标**：1 张表

```sql
CREATE TABLE turn_lifecycle (
    session_id     TEXT NOT NULL,
    turn_id        TEXT NOT NULL,
    episode_id     TEXT NOT NULL,
    root_scope_id  TEXT NOT NULL,
    phase          TEXT NOT NULL,          -- TurnPhase，唯一状态
    epoch          INTEGER NOT NULL,       -- 替代 SettlementEpoch + 5 套幂等 key
    attempt        INTEGER NOT NULL DEFAULT 0,
    claimed_by     TEXT NOT NULL DEFAULT '',
    claimed_until  TEXT,                   -- 租约（含 renew）
    not_before     TEXT,                   -- 退避（替代 queue policy）
    reason_code    TEXT NOT NULL DEFAULT '',
    updated_at     TEXT NOT NULL,
    PRIMARY KEY (session_id, turn_id)
);
```

**保留的 4 张表**（各自是不同关注点，不合并）：

| 表 | 关注点 | 为什么不合并 |
|---|---|---|
| `supervision_lifecycle_notifications` | 给用户/父 agent 的事实收件箱（可见、可 ack/defer） | 与 turn 恢复不是同一生命周期 |
| `supervision_actions` | 用户下达的控制命令（可审计、可 CAS） | 命令与状态不同源 |
| `supervision_completion_outbox` | 完成投递队列（at-least-once 投递） | 投递语义独立 |
| `supervision_wake_claims` | 唤醒预算的滚动窗口计数 | 统计，不是状态 |

**删除的表**：`turn_suspensions`、`parked_turn_states`、`supervision_wake_pending`、`supervision_resume_claims`、`supervision_wake_delivered`（5 → 1）。

一次性 migration 步骤（禁止双写）：

1. 版本号写入 `schema_migrations`，`v_next` 读新表、写新表。
2. 迁移脚本一次性把 5 张表归并成 `turn_lifecycle`（含 `epoch` 从 `SettlementEpoch` + notify key 哈希反推）。
3. 迁移在同一事务内完成；失败则整体回滚，服务以旧版本启动。
4. **迁移 PR 同时删除 5 张表的 DDL 与全部读写代码**，不允许留 legacy 分支。

### 3.4 边界表：canonical 词汇 ⇄ 外部词汇

67 套词汇不可能一次消灭，但可以**收口到唯一入口**。规则：

> 每个外部词汇（`subagentbatch.BatchStatus`、`team.TaskStatus`、chat runtime status、LLM provider status…）只允许在**一个** adapter 函数里映射到 `Phase`/`ReasonCode`。该函数必须是该词汇的唯一消费者。

契约示例：

```go
// 每个外部词汇恰好一个：
func phaseFromBatchStatus(s subagentbatch.BatchStatus) (Phase, ReasonCode)
func phaseFromTeamTaskStatus(s team.TaskStatus) (Phase, ReasonCode)
func phaseFromChildSessionStatus(s string) (Phase, ReasonCode)
func phaseFromJobStatus(s string) (Phase, ReasonCode)
```

**验收判据**：全仓 `switch`/`==` 直接使用外部状态常量的位置，只允许出现在上述 4 个函数体内。这条可写成 AST 测试（第 5.1 节断言 A3）。

现状 109 个转换点，Phase 3 结束时目标 ≤ 8（4 个 adapter + 4 个反向渲染）。

### 3.5 与现状的映射（删除什么，保留什么）

| 现状 | 处置 |
|---|---|
| `TurnSuspension.ResultsConsumed/SettlementEpoch/ResultsRetryCount` | → `turn_lifecycle.phase/epoch/attempt`，字段删除 |
| `ParkedTurnStateRecord` + `ParkedTurnStateStore` | → `turn_lifecycle`（**保留其 6 状态语义**，成为唯一） |
| `parked_turn_shadow.go`（影子比对） | **整文件删除**（Phase 3） |
| `WakePending.DeliveryState`（3 值裸 string） | → `phase`，字段删除 |
| `ResumeClaim.State + RecoveryOutcome` | → `phase` + `reason_code`，表删除 |
| `WakeDelivered`（投递台账） | → `epoch` 幂等（同一 epoch 已消费即抑制），表删除 |
| `ObligationResolvers` 的 6 个 `TurnObligations*Settled*` 变体 | → `Settled(record, resolvers)` 单函数，其余删除 |
| `team` 的 3 个终态谓词 | → `IsTerminalTaskStatus` 唯一，其余删除（修 1.4 的死锁） |
| `ExecutionRun.Status` 16 值 | 保留（它描述的是**执行**而非 **turn 恢复**），但必须有一个 `phaseFromRunStatus` adapter |
| `Notification.SupervisionState` | 保留（面向用户的事实视图），但由 `Phase` 渲染得出 |

---

## 4. 分阶段实施

> 每个 Phase 的硬性要求：**有删除清单、有验收命令、有禁止事项、有回滚方式**。没有删除清单的 Phase 不允许开工。

### Phase 0 — 装门禁（已落地）

**目标**：让"只加不减"在 CI 层面不可能。

**状态**：✅ 已完成（2026-12-06）。零生产行为改动。

#### 交付物

| 文件 | 作用 |
|---|---|
| `backend/internal/architecture/doc.go` | 不变量与棘轮模型的说明 |
| `backend/internal/architecture/corpus_test.go` | AST 扫描基础设施（8 个包） |
| `backend/internal/architecture/rules_test.go` | A1–A8 八条断言实现 |
| `backend/internal/architecture/gate_test.go` | 门禁判定、基线读写、债务登记渲染 |
| `backend/internal/architecture/arch_baseline.json` | 债务棘轮基线（只允许单调下降） |
| `docs/plan/supervision-debt-register.generated.md` | 自动生成的债务登记（勿手改） |
| `Makefile`（`arch-check` / `arch-baseline` / `arch-report` / `debt-ratio`） | 工程入口 |
| `scripts/debt-ratio.ps1` | 净删率门禁实现 |
| `.github/workflows/arch-invariants.yml` | CI 门禁：严格断言 + 生成物同步检查 + 净删率观测 |

#### 工程入口

CI 必过：

```bash
make arch-check
```

本机若未安装 `make`（本项目开发机常见），用等价命令：

| 用途 | 命令（在 `backend/` 下执行） |
|---|---|
| 门禁·严格（= CI） | `go test ./internal/architecture -run TestArchitectureInvariants -count=1 -v -args -arch-strict` |
| 门禁·宽松（本地裸跑） | `go test ./internal/architecture -run TestArchitectureInvariants -count=1` |
| 重建基线 | `go test ./internal/architecture -run TestArchitectureInvariants -count=1 -args -arch-update` |
| 生成债务登记 | `go test ./internal/architecture -run TestArchitectureInvariants -count=1 -args -arch-report` |
| 对已提交状态校验 | `ARCH_ROOT=<snapshot>/backend go test ./internal/architecture -run TestArchitectureInvariants -count=1 -args -arch-strict` |
| 净删率 | `pwsh scripts/debt-ratio.ps1 -Base origin/main -MinRatio 0.6` |

**宽松 vs 严格**（同一基线，语义一致）：

| 场景 | 债务增加时 | 理由 |
|---|---|---|
| 本地 `go test`（默认） | 告警，测试通过 | 本仓库实测同一时刻有 80+ 个未提交文件；默认严格会让开发者被他人未提交的在途改动阻断 |
| `make arch-check` / CI（`-arch-strict`） | 失败 | CI 检出总是干净的，判定确定 |
| 标 `Hard` 的项（A7 反向依赖宿主） | 恒失败 | 方向性错误没有"暂时容忍"的余地 |

#### 棘轮模型（为什么 Phase 0 可以零风险合入）

门禁不要求"立即消除债务"，而是**冻结债务**：

- 既有债务写入 `arch_baseline.json`，不阻塞开发；
- 任何让债务**增加**的改动立即失败，并定位到新增的文件/行；
- 删除债务后执行 `make arch-baseline` 收紧基线，基线只允许下降。

两种策略：`ratchet`（只减不增）、`freeze:N`（上限 N，用于冻结 A6 的开关数量）；标 `Hard` 的违规（A7 中"控制面反向依赖宿主"）无视基线，必须立即为 0。

#### 首次运行的实测基线（锚定已提交状态 `cdf89faf`）

| 规则 | 断言 | 策略 | 基线 | 主要来源 |
|---|---|---|---|---|
| A1 | 同一状态类型只能有一个终态谓词 | ratchet | **3** | `team.TaskStatus` 的 3 个谓词 |
| A2 | 义务身份不得用字符串前缀分派 | ratchet | 22 | `subagentbatch/turn_suspension.go` |
| A3 | 跨包状态比较必须收敛到 `phaseFrom*` | ratchet | 82 | `agent/subagent_batch_coordinator.go`(61)、`supervision/obligation_source.go`(18) |
| A4 | 健康/停滞判定必须单源 | ratchet | 8 | `execution_supervisor.go`(4)、`metrics_readout.go`(3)、`alerts.go`(1) |
| A5 | 状态列写入必须走唯一转移函数 | ratchet | 10 | `sqlite_store.go`、`parked_turn_state.go` |
| A6 | 禁止新增兼容开关 | `freeze:6` | 6 | `config.go` |
| A7 | 依赖方向 | ratchet | **6** | supervision 的 6 个文件 import `subagentbatch` |
| A8 | 不得存在无引用的未导出函数 | ratchet | 2 | 见下 |

> **基线必须锚定已提交状态，而不是工作区**。做法：`git archive HEAD backend` 导出快照，再用
> `ARCH_ROOT=<snapshot>/backend ... -arch-update` 生成。工作区常含他人未提交的在途改动，
> 直接扫工作区会把在途债务记成基线——这等于主动让基线变大，违反"基线只允许下降"。

#### 首次运行即发现的现网缺陷（成为 Phase 1 的直接输入）

1. **A1** 在 `team.TaskStatus` 上检出 3 个终态谓词：
   `IsTerminalTaskStatus`（`team/types.go:61`）、`isAgentControlTerminalTaskStatus`（`agent_task_registry.go:1916`）、`isAgentControlClosedTaskStatus`（`agent_task_registry.go:1925`）。
   前两者对 `cancelled` 给出**不同答案**，已在 `agent_task_registry.go:1136` / `:1154` 造成 `cancelled` 任务既不能改也不能重放的死锁（详见本文 1.4）。

2. **A8** 检出 `isAgentControlClosedTaskStatus` 为 0 调用点死代码，并额外发现 `team/sqlite_store.go:6663` 的 `resolveDSN` 同样无引用。

3. **A3 / A5 / A7 检出在途工作正在增加债务**（基线锚定 HEAD，工作区实测）：

   | 规则 | HEAD | 工作区 | 增量 | 主要新增来源 |
   |---|---|---|---|---|
   | A3 跨包状态比较 | 82 | 88~89 | +6~7 | `resume_admission.go`、`settled_turn_wake.go`、`parked_reconcile.go` |
   | A5 SQL 写状态列 | 10 | 16 | +6 | `subagentbatch/parked_turn_state.go`（3 处）、`supervision/sqlite_store.go`（3 处） |
   | A7 反向依赖存储包 | 6 | **11** | **+5** | 5 个**全新未提交文件**：`parked_reconcile.go`、`parked_turn_shadow.go`、`resume_cohort.go`、`resume_results.go`、`settled_sweep.go` |

   这正是本文 1.3-B 所述"两套状态机并行"的现场：`parked_turn_shadow.go`（影子比对）与
   `parked_turn_state` 的 SQL 状态写入，都是**在门禁装上之前**开始写的。
   门禁的价值就在于把这种"善意但增加复杂度"的改动从"没人看见"变成"提交前必须解释"。

#### 基线的提交纪律（重要）

- **基线与代码必须落在同一个提交里**。否则门禁会把"他人的在途改动"报成本次回归。
- 基线**锚定已提交状态**（用 `ARCH_ROOT` 对 HEAD 快照生成），不得用脏工作区生成——
  否则等于把在途债务写进基线，违反"只允许下降"。
- 被扫描包存在未提交改动时，门禁会打印提示与文件名，帮助判断失败项归属。
- 基线变大即视为架构退化，与功能是否可用无关。

禁止事项：

- 不允许在本 Phase 修改任何生产行为。
- 不允许用 `//nolint` 或改基线来绕过断言。豁免必须写进基线并在 PR 描述中说明，且必须附删除 Phase。

验收：

```bash
make arch-check
(cd backend; go test ./internal/supervision/... ./internal/subagentbatch/... ./internal/team/...)
```

删除清单：无（本 Phase 只增测试；断言本身立刻暴露了 1.4 的缺陷，作为 Phase 1 输入）。

回滚：删除 `backend/internal/architecture/` 与 Makefile 的 4 个目标即可，无生产影响。

---

### Phase 1 — 删除矛盾（约 2 周）

**目标**：把已验证的"同一问题多个答案"收敛掉。这是**风险最低、收益最直接**的一步。

删除清单（必须全部完成）：

| 项 | 位置 | 动作 |
|---|---|---|
| `team` 三个终态谓词 | `agent_task_registry.go:1916`、`:1925` | 删除两个，全部改用 `IsTerminalTaskStatus`（`team/types.go:61`） |
| `cancelled` 死锁 | `agent_task_registry.go:1136` | 改用 `IsTerminalTaskStatus`，并补 `cancelled` 入口测试 |
| `TeamRun.status` 的 `"paused"` 字面量 | `team_run_lifecycle_sqlite.go:89,98,117` | 增加 `TeamRunStatusPaused` 常量并替换字面量；`132` 行的 `string(TeamStatusCanceled)` 改为专用常量 |
| `batchStatusForTaskStatus` 等价物 | `agent/subagent_batch_coordinator.go:3057`、`team/terminal_summary.go:43` | 二者语义重叠，合并为一个 |
| 4 套健康判定中的 2 套 | `alerts.go:72`、`metrics_readout.go`（MisKill） | 改为调用 supervisor 的 `Judge`（本 Phase 先只做 `alerts`） |
| `AlertConfig` 的独立阈值 | `alerts.go:40-66` | 删除，复用 `ExecutionSupervisorConfig` |

新增测试（必须）：

- `TestCancelledTaskReachesTerminalViaEveryEntryPoint`
- `TestSingleTerminalPredicate_PerEnum`（遍历所有 `*Terminal*` 函数，同一 enum 出现 ≥2 个即失败）

禁止事项：

- ❌ 不允许在本 Phase 引入 `TurnPhase`。本 Phase 只做"同概念去重"，不做抽象升级——避免一次性大改。
- ❌ 不允许为 `"paused"` 加一个 `parseStatus` 兼容函数；必须加常量。

验收：

```bash
make arch-check
(cd backend; go test ./internal/team/... ./internal/agent/... ./internal/supervision/...)
```

并确认 `git diff --shortstat` 的 `deletions/insertions ≥ 0.6`。

回滚：单文件 revert，无 schema 变化。

---

### Phase 2 — Obligation 类型化（约 3 周）

**目标**：消灭字符串前缀联合体（附录 B 中 58 处引用 / 13 个函数）。

步骤：

1. 新增 `Obligation{Kind, ID}` + `Encode/ParseObligation`，作为唯一编解码入口。
2. 全仓替换 13 个前缀辅助函数（`AgentSessionObligationID`、`IsTeamObligation`、`TeamIDFromObligation`、`BackgroundJobIDFromObligation`、`SubjectIDFromObligation` …）。
3. `TurnSuspension.ObligationIDs []string` 保持持久化格式不变（避免 schema 迁移），但**内存模型**改为 `[]Obligation`，编解码只在存储边界发生。
4. 删除 `HasChildResults` 里的前缀判断，改为 `obligation.Kind` 判断。

删除清单：

- 13 个前缀辅助函数：`Set` 见附录 B.3。
- `turn_suspension.go:305-315` 的 `HasChildResults` 前缀分支。
- `obligation_source.go` 中 3 处 `switch` 前缀分派。

禁止事项：

- ❌ 不允许同时保留 `[]string` 与 `[]Obligation` 两套 API（P5 双写）。存储边界转换即可，不暴露两个签名。
- ❌ 不允许新增第 5 种 `ObligationKind` 而不实现完整的 `Settled` 分支。CI 断言：每个 `Kind` 必须被 `Settled` 覆盖。

验收：

```bash
make arch-check    # 断言 A2: 全仓不得出现 strings.HasPrefix(*Obligation*)
(cd backend; go test ./internal/subagentbatch/... ./internal/supervision/...)
```

净删率 ≥ 0.7。

回滚：单 PR revert（无 schema 变化）。

---

### Phase 3 — 单一状态机 + 单表（约 5 周，本次收敛的核心）

**目标**：I-1 不变量落地。5 表合 1，删除 `parked_turn_shadow.go`。

步骤：

1. 建 `turn_lifecycle` 表 + migration `v_next`（第 3.3 节）。
2. 实现 `Transition(from, ev)`，用表驱动（`map[TurnPhase]map[TurnEvent]TurnPhase`），非法转移返回 typed error。
3. 全仓把 4 个状态字段的读写改为 `Transition`：
   - `ParkedTurnState` → `phase`
   - `WakePending.DeliveryState` → `phase`
   - `ResumeClaim.State` → `phase`
   - `TurnSuspension` 的 `ResultsConsumed/SettlementEpoch/ResultsRetryCount` → `epoch/attempt`
4. **删除双写**：`parked_reconcile.go:49-58` 的双写块与 `observeParkedTurnShadow` 调用一起删除。
5. 删除 5 张表的 DDL 与全部读写代码。

删除清单：

| 文件 | 动作 |
|---|---|
| `supervision/parked_turn_shadow.go` | **整个文件删除**（81 行） |
| `supervision/parked_reconcile.go:49-59` | 删除双写 + 影子块 |
| `subagentbatch/parked_turn_state.go` | 保留 `ParkedTurnState` 语义，迁到 `turn_lifecycle`，删 7 处内联 allowed-from 集合 |
| `supervision/wake_scheduler.go` `markerOnlyDrain` 分支 | 由 `phase` 判断替代（约 40 行） |
| `supervision/wake_consumer.go` `recoverStaleSubmittingWakes` | 由 `Transition(PhaseClaimed, EventClaimLost)` 替代 |
| 5 张表的 DDL | 删除 |

新增测试（必须）：

- `TestTransitionMatrixExhaustive`：遍历 6×8 = 48 格，每格断言允许/禁止。**这是唯一能保证状态机可维护的测试**。
- `TestNoShadowWrite`：CI 断言不得出现对旧 5 表的任何 SQL。

禁止事项：

- ❌ **禁止双写**。迁移是一次性 `UPDATE/INSERT ... SELECT`，在同一事务内完成。
- ❌ 禁止保留 `legacy` 分支。旧表在迁移后即刻删除 DDL。
- ❌ 禁止在 `Transition` 之外写 `phase` 列。CI 断言：`UPDATE turn_lifecycle SET phase` 只允许出现在 `Transition` 内。

验收：

```bash
make arch-check
(cd backend; go test ./internal/supervision/... ./internal/subagentbatch/...)
(cd backend; go test -run TestTransitionMatrixExhaustive -v ./internal/subagentbatch/)
```

净删率 **≥ 1.0**（这是硬线：本 Phase 必须净删）。

回滚：DB 备份 + 二进制回退到上一版本（migration 前有 `sqlite_backup`）。

---

### Phase 4 — 唤醒/恢复的工作单元化（约 4 周）

**目标**：把 `MaybeWakeParent` 的 260 行线性函数拆成可独立重入的步骤，并建立事务边界。

目标形态（替代 `wake_consumer.go:109-369`）：

```go
func (c *WakeConsumer) MaybeWakeParent(ctx, parent, team, root string) error {
    // 3 个独立、幂等、可重入的步骤，每步失败可安全重试
    n, err := c.claimReady(ctx, parent, team, root)   // Phase: WakeReady → Claimed
    if err != nil || n == 0 { return err }
    if err := c.submit(ctx, parent, root); err != nil { return err } // Claimed → Submitted
    return c.finalize(ctx, parent, root)              // Submitted → Consumed → Settled
}
```

硬要求：

| 要求 | 替代的现状 |
|---|---|
| `claimReady` 内的"claim + 写 `phase`"在**一个事务**里 | 现状 2 次独立写 + 手写回滚 |
| `submit` 用 `AcceptedDeliveryError` 表达边界，不再靠注释顺序 | 现状 `MarkWakeDeliverySubmitting` 必须在宿主调用前，靠注释 |
| `finalize` 在一次事务内完成"消费 + phase 推进" | 现状 `CommitWakeConsumptionOwned` 已经是好的雏形，沿用它 |
| 5 套幂等身份 → 1 套（`epoch`） | `IdempotencyKey`/`DedupKey`/`NotifyKey`/`ClaimKey`/`settlementNotifyKey` |

删除清单：

- `wake_consumer.go:109-369` 的 260 行拆解后删除原函数（保留 3 个新函数，净删约 100 行）。
- `DeriveNotifyKey` / `DeriveResumeClaimKey` / `settlementNotifyKey` / `wakeBudgetKey` 中的 3 个（保留 `epoch` 机制）。
- `handleDeliveryError` 的 6 个手写回滚分支（由事务替代）。

禁止事项：

- ❌ 不允许在 `submit` 里增加"再检查一次"的防御分支。**语义位置由 `Phase` 保证，不由检查保证。**
- ❌ 不允许新增 `OnXxxError` 回调。错误分派必须收敛到 `AcceptedDeliveryError` 一种。

验收：

- `wake_consumer_test.go` 全部用例保持绿色（现有 14 个用例是行为契约）。
- 新增 `TestSubmitIsIdempotentAcrossCrashes`：在每步之间注入崩溃，重启后不得重复提交。
- 净删率 ≥ 0.5。

---

### Phase 5 — 宿主收窄（约 5 周）

**目标**：把 15 对平行实现合并为 1 套协议层，宿主只剩 IO。

划分原则：

| 层 | 归属 | 内容 |
|---|---|---|
| 协议层 | `backend/internal/supervision` | 进度巡查策略、等待反馈策略、恢复结果装配、挂起恢复、批次恢复、准入 |
| IO 适配层 | 各宿主 | `Deliver(prompt)`、`Present(event)`、`Clock()`、`SessionLookup(id)` |

删除清单（目标 3,000–4,000 行）：

| 宿主 | 删除文件 | 保留 |
|---|---|---|
| aicli | `chat_actor_progress_check.go`(260)、`chat_actor_wait_feedback.go`(92)、`chat_actor_resume_results.go`(72)、`chat_actor_parked_batch_resume.go`(42)、`chat_actor_reconcile.go`(333)、`chat_actor_wake_dispatch.go`(374) | 只保留 IO 适配 |
| runtimeapi | `supervision_progress_check.go`(482)、`supervision_wait_feedback_sweep.go`(211)、`supervision_resume_results.go`(80)、`supervision_batch_parked_resume.go`(38)、`supervision_batch_recovery.go`(332)、`supervision_wake_drain.go`(463) | 只保留 IO 适配 |

**判定标准**：合并后的协议层每个能力**只有一个实现**；两宿主同名能力若仍有差异，差异必须写成协议层的参数（如 `MultiSession bool`），不得各写一份。

禁止事项：

- ❌ 不允许"先抄一份到协议层，宿主保留旧实现"（这又是 P5 双写）。必须**同一 PR 删除宿主实现**。
- ❌ 不允许增加 `HostKind` 枚举分支。行为差异通过参数表达，不通过宿主类型判断。

验收：

- 两个宿主的端到端测试套件共用同一组协议用例（`backend/internal/supervision/protocol_test.go`）。
- `chat_actor_host.go` 行数下降 ≥ 800。
- 净删率 **≥ 1.5**。

---

### Phase 6 — 健康判定单源（约 3 周）

**目标**：I-3 不变量落地。"这个子 agent 是不是卡住了"只有一个答案。

目标：

```go
// 唯一的健康判定
type Verdict struct {
    Phase    Phase
    Health   Health   // healthy | stalled | orphan_suspected | timed_out
    Reason   ReasonCode
    Deadline time.Time
}
func Judge(run ExecutionRun, now time.Time, p Policy) Verdict
```

四个消费者全部改为**渲染** `Verdict`：

| 消费者 | 现状 | 目标 |
|---|---|---|
| `ExecutionSupervisor` 阶梯 | 直接判定 + 变更 | 调 `Judge`，按 `Health` 分派 |
| `alerts.EvaluateAlerts` | 独立阈值 | 渲染 `Judge` 结果 |
| `BuildSnapshot` 汇总 | 宿主 provider 自定义 | 渲染 `Judge` 结果 |
| `metrics_readout` MisKill | 独立判定 | 渲染 `Judge` 结果（历史数据用同一 `Judge` 回放） |

删除清单：

- `AlertConfig`（`alerts.go:40-66`）。
- `RuntimeCancelMetricsOptions` 中的健康相关阈值（`metrics_readout.go`）。
- 13 个配置结构合并为 2 个（`Config` + `Policy`）。

禁止事项：

- ❌ 不允许 `Judge` 内再分宿主分支。
- ❌ 不允许保留"某宿主阈值不同"的实现；差异必须通过 `Policy` 注入。

验收：净删率 ≥ 1.0；配置结构数 ≤ 2；`arch-check` 断言 A4 通过。

---

## 5. 防倒退机制

### 5.1 架构断言测试（Phase 0 已交付）

实现位于 `backend/internal/architecture/`（`corpus_test.go` 扫描基础设施、`rules_test.go` 断言、`gate_test.go` 棘轮门禁），
用 `go/ast` + `go/parser` 扫描 8 个包，不依赖任何外部工具或 linter。

| 断言 | 实现口径 | 策略 | 首测基线 | 暴露的现存问题 |
|---|---|---|---|---|
| **A1 单一终态谓词** | 同一**命名类型**上，`bool` 返回且名字含 terminal/closed/finished/settled 的谓词数 ≤ 1；`string` 参数者只登记不门禁 | ratchet | 3 | `team.TaskStatus` 的 3 个谓词（1.4） |
| **A2 无义务前缀判断** | `strings.HasPrefix/TrimPrefix` 的第二参为义务标签字面量或 `*ObligationPrefix` 标识符；另计义务标签 helper 家族 | ratchet | 22 | 义务身份被编码成字符串 |
| **A3 外部词汇唯一 adapter** | 跨包状态常量的 `==`/`!=` 与 `case` 只允许出现在 `phaseFrom*`/`PhaseFrom*` 函数体内 | ratchet | 87 | 109 个转换点 |
| **A4 单一健康判定** | `Judge`/`runHealthy`/`progressStalled`/`EvaluateAlerts`/`MisKill*`/`ComputeRuntimeCancelMetrics*`/`evaluateRunLadder`/`watchdogForceTerminal` 的定义数 | ratchet | 8 | 4 套健康判定 |
| **A5 单一状态写入口** | SQL 字面量中出现 `SET (status\|state\|delivery_state\|phase) =` 的位置 | ratchet | 16 | 内联 allowed-from 集合 |
| **A6 禁止新增兼容开关** | `*Config` 结构上的 `*bool` 字段**去重后的名字数** ≤ 6 | `freeze:6` | 6 | 6 个三态开关，nil 语义不一致 |
| **A7 依赖方向** | `supervision` import 宿主/上层包 → **Hard（必须为 0）**；import `subagentbatch` 的文件数 → ratchet | ratchet + Hard | 11 | 控制面反向依赖存储包 |
| **A8 无死代码** | 目录内非测试文件中、无接收者、未导出、且标识符出现次数 ≤ 1 的函数 | ratchet | 2 | `isAgentControlClosedTaskStatus` |

> A8 的原始设计是"兼容层必须有 `// DEADLINE:`"，但在 Phase 0 实测中发现**能直接检出重复谓词死代码**的规则收益更高，故改为未被引用的未导出函数检测。`// DEADLINE:` 约定保留在 2.4 节作为人工纪律。

### 5.2 CI 门禁

已接入：`.github/workflows/arch-invariants.yml`（仅在监督相关路径变化时触发）。

```yaml
# 必须 3 条全绿
- go test ./internal/architecture -run TestArchitectureInvariants -count=1 -v -args -arch-strict
#   ↑ 5.1 的 A1–A8，严格模式：债务增加即失败
- make arch-report && git diff --exit-code docs/plan/supervision-debt-register.generated.md
#   ↑ 债务登记必须与代码同步，否则 reviewer 在 diff 里看不到债务变化
#     与仓库既有契约生成物（make contract）遵循同一约定：生成物不得手改
- (cd backend; go test ./internal/supervision/... ./internal/subagentbatch/... ./internal/team/... -race)
#   ↑ 现有行为契约不得回退
```

净删率（`debt-ratio`）在 CI 中只做**观测**（`continue-on-error`），因为它是 Phase 级约束
而不是每个 PR 的硬门禁；Phase 验收时由人按 2.2 节判定。

尚未机器化（随对应 Phase 落地）：`make frozen-check`（2.3 冻结清单）、`make migration-idempotent`（Phase 3 起）。

`make debt-ratio` 由 `scripts/debt-ratio.ps1` 实现（与 `package-server` 同一约定，避免 Makefile 内联引号问题）：

```powershell
# 区间内 deletions/insertions
pwsh scripts/debt-ratio.ps1 -Base origin/main -MinRatio 0.6 -Path backend
# 单 Phase 收敛时可缩小范围
pwsh scripts/debt-ratio.ps1 -Base origin/main -MinRatio 1.0 -Path backend/internal/subagentbatch
```

实测示例（2026-12-06，最近 5 个提交，`backend/internal/supervision`）：

```text
新增行: 289   删除行: 3   删除/新增 = 0.01   要求 >= 0.6   → FAIL
```

这正是需要被门禁拦住的那种改动。

### 5.3 Review checklist（贴在 PR 模板）

```
[ ] 本 PR 对应 Phase ___，已附删除清单
[ ] 净删率 ___（要求 ___）
[ ] 未新增状态常量 / 未新增表 / 未新增配置结构（或已删除等量旧物）
[ ] 未新增 *bool 兼容开关
[ ] 未双写
[ ] 未新增自愈扫描 ticker
[ ] 若改动状态机：Transition 矩阵测试已更新
[ ] 若删除旧路径：删除日期与验证方式已记录
[ ] 没有用注释解释本应由类型保证的顺序
```

### 5.4 度量看板（月度复盘）

每月采集并公示，趋势恶化即暂停新功能开发：

| 指标 | 当前值 | 目标 |
|---|---|---|
| 非测试 LOC | 20,521 | 终局 < 15,000 |
| 状态常量数 | ≈260 | Phase 3 后 < 120 |
| 词汇转换点 | 109 | Phase 3 后 ≤ 8 |
| 配置结构数 | 13 | Phase 6 后 ≤ 2 |
| 表数 | 13 | Phase 3 后 9 |
| `legacy` 出现次数 | 84 | 单调下降 |
| 增删比（滚动 30 天） | 26:1 | 终局 ≥ 1:1 |
| 架构断言数 | 0 | Phase 0 后 8 |

---

## 6. AI 辅助开发下的减法纪律

> 本节的目的是回答"为什么会变成现在这样"，并给出可执行的对策。**不是批评工具，是补齐流程缺口。**

根因：模型每次只看到一个局部 diff，**没有"这个改动让哪个不变式变多"的成本函数**；仓库也**没有把不变式写成可执行断言**。于是复杂度增长唯一的阻力是人，人不在环路里，增长就是单调的。

### 6.1 任务模板（强制）

每个交给 AI/人的任务必须包含三段，缺一段不允许开工：

```markdown
## 上下文
本任务属于 <Phase N>，遵循 docs/plan/supervision-architecture-convergence-plan-20261206.md

## 目标状态
<单一状态机 / 单一谓词 / 单表> 的具体形态

## 删除清单（必填，不可为空）
- 文件:行 —— 删除什么 —— 为什么可以删
- ...

## 验收
- make arch-check 通过
- 净删率 ≥ X
- <具体测试名>
```

### 6.2 必须拒绝的 PR 形态

| PR 形态 | 判定 | 处理 |
|---|---|---|
| 只新增文件、无删除 | P1–P5 | 拒绝，要求补删除清单 |
| 新增 `XxxWithYyy` 变体 | P4 | 拒绝，改为参数或改既有函数 |
| 新增 `*bool` 开关 + 默认关闭 | P1 | 拒绝 |
| 新增表/列 + 双写 | P3/P5 | 拒绝 |
| 修复 bug 但只在一条路径上加判断 | 本次的 1.4 缺陷成因 | 要求评估另一条路径，或统一谓词 |
| 注释解释"这里顺序很重要" | 2.4 | 要求用类型保证顺序 |

### 6.3 反模式 vs 正确做法（用本仓库真实代码）

| 反模式（现状） | 正确做法 |
|---|---|
| `// 双写：legacy 表仍是唯一投递路径，这里只记录状态`（`parked_reconcile.go:51`） | 一次性迁移 + 单写 + 删旧表 |
| `// 这个顺序很重要：必须在宿主接受之前写围栏`（`wake_consumer.go:278`） | `Transition(PhaseClaimed, EventSubmitAccepted)` 只允许从 `Submitted` 进入，顺序由类型保证 |
| `if !isAgentControlTerminalTaskStatus(...)` + 18 行后 `if IsTerminalTaskStatus(...)` | 单一 `IsTerminalTaskStatus` |
| `TurnObligationsSettledWithResolvers` / `...WithTeams` / `...AllTerminal...` | `Settled(record, resolvers)` |
| `TurnSuspension.ResultsConsumed bool` + `SettlementEpoch int` | `phase TurnPhase` + `epoch int` |
| `WakePending.DeliveryState string`（""/submitting/accepted） | `phase TurnPhase` |
| `agent_session:` / `team:` / `job:` 前缀 | `Obligation{Kind, ID}` |
| 32 个自由文本 `Reason` 直接进 prompt | `ReasonCode` + 一个 `Render(code) string` |

---

## 7. 风险与回滚

| 风险 | 缓解 | 回滚 |
|---|---|---|
| Phase 3 的数据迁移出错 | 迁移前 `sqlite_backup`；迁移在单事务内；`make migration-idempotent` | 恢复备份 + 回退二进制 |
| 两宿主合并导致行为差异 | 先用"协议用例"覆盖两宿主的现状差异，再合并；差异写成参数 | 单 PR revert |
| 状态机矩阵覆盖不全 | `TestTransitionMatrixExhaustive` 穷举 48 格 | — |
| 收敛期功能需求插入 | Phase 期间冻结新功能；例外需第 2.1 节的豁免流程 | — |
| 净删率门禁阻塞合理改动 | 门禁按 Phase 计算，不是按单 PR；Phase 内允许个别 PR 净增 | — |

**整体回滚策略**：每个 Phase 独立可回滚；Phase 3 之后不再支持回退到 Phase 2 的状态（因为表已删除），因此 Phase 3 必须在一个发布周期内完成迁移与验证。

---

## 8. 附录

### 附录 A：度量方法的可复现命令

```powershell
# 规模
Get-ChildItem backend\internal\supervision -File -Filter *.go |
  Where-Object { $_.Name -notlike '*_test.go' } |
  ForEach-Object { (Get-Content $_.FullName | Measure-Object -Line).Lines } |
  Measure-Object -Sum

# 增删比
git log --numstat --format='' -- backend/internal/supervision |
  ForEach-Object { $p = $_ -split "`t"; if ($p.Count -ge 2) { [pscustomobject]@{a=[int]$p[0];d=[int]$p[1]} } } |
  Measure-Object -Property a,d -Sum

# 状态词汇（示例：某 enum 的值数量）
(Select-String -Path backend\internal\supervision\types.go -Pattern '^\s+Supervision\w+\s+SupervisionState\s*=').Count

# 表数量
Select-String -Path (Get-ChildItem backend\internal\supervision,backend\internal\subagentbatch -Recurse -File -Filter *.go) `
  -Pattern 'CREATE TABLE IF NOT EXISTS ([a-z_]+)' -AllMatches |
  ForEach-Object { $_.Matches } | ForEach-Object { $_.Groups[1].Value } | Sort-Object -Unique

# 事务边界
(Select-String -Path (Get-ChildItem backend\internal\supervision -Recurse -File -Filter *.go) -Pattern 'BeginTx').Count

# 兼容包袱
foreach ($t in 'legacy','unwired','byte-identical','TODO','FIXME') {
  "{0}: {1}" -f $t, (Select-String -Path (Get-ChildItem backend\internal\supervision -File -Filter *.go) -Pattern $t -AllMatches).Count
}
```

### 附录 B：登记表模板

**B.1 状态词汇登记**（67 行）

| 词汇 | 类型 | 定义位置 | 值数 | canonical 映射 | 收敛 Phase |
|---|---|---|---|---|---|
| `SupervisionState` | 命名 | `supervision/types.go:74` | 12 | 渲染自 `Phase` | 3 |
| `RunStatus` | 裸常量 | `supervision/execution_run.go:22` | 16+1 | `phaseFromRunStatus` | 2 |
| `BatchStatus` | 命名 | `subagentbatch/types.go:79` | 9 | `phaseFromBatchStatus` | 2 |
| `TaskStatus`(batch) | 命名 | `subagentbatch/types.go:109` | 10 | `phaseFromBatchStatus` | 2 |
| `ParkedTurnState` | 命名 | `subagentbatch/parked_turn_state.go:15` | 6 | **即 canonical** | 3 |
| `team.TaskStatus` | 命名 | `team/types.go:42` | 8 | `phaseFromTeamTaskStatus` | 1 |
| … | | | | | |

**B.2 转换点登记**（109 行）

| # | 位置 | 源词汇 | 目标词汇 | 收敛到 | Phase |
|---|---|---|---|---|---|
| 1 | `supervision/projection.go:186` | child session status | SupervisionState+Severity | `phaseFromChildSessionStatus` | 2 |
| 2 | `supervision/projection.go:140` | SupervisionState | WakeEventKind | 删除（Phase 渲染） | 3 |
| … | | | | | |

**B.3 义务前缀函数删除清单**（13 个）

`AgentSessionObligationPrefix`、`AgentSessionObligationID`、`IsAgentSessionObligation`、`AgentSessionIDFromObligation`、`ObligationAgentSessionIDs`、`TeamObligationPrefix`、`TeamObligationID`、`IsTeamObligation`、`TeamIDFromObligation`、`ObligationTeamIDs`、`BackgroundJobObligationPrefix`、`BackgroundJobObligationID`、`IsBackgroundJobObligation`、`BackgroundJobIDFromObligation`、`ObligationBackgroundJobIDs`、`SubjectIDFromObligation` → 全部由 `Obligation` 类型替代。

### 附录 C：canonical 术语表

| 术语 | 含义 | 不是 |
|---|---|---|
| **Obligation（义务）** | 父 turn 派发出去、必须先有终态才能让父 turn 结束的一个工作单元 | 不是 batch / task / session 本身，是"被等待"这一关系 |
| **TurnPhase（turn 阶段）** | 一个已挂起父 turn 的恢复生命周期状态（6 值） | 不是执行状态（`RunStatus`），不是投递状态 |
| **Phase** | 义务的终态事实（供渲染用） | 不是 `TurnPhase`（前者描述义务，后者描述 turn 的恢复） |
| **ReasonCode** | 类型化的原因，渲染后才是人可读文本 | 不是自由文本 `Reason string` |
| **Verdict（判定）** | 唯一的健康判定输出 | 不是告警、不是指标、不是快照字段（后三者是渲染） |
| **Epoch（纪元）** | 幂等身份的唯一来源 | 不是 `NotifyKey`/`ClaimKey`/`DedupKey`（已删除） |

---

## 9. 一页纸摘要（贴在团队看板）

1. **这次收敛的唯一产物应该是"代码变少"**。累计净删率 < 1.0 即失败。
2. **五条禁令**：不加兼容开关、不新增状态常量（除非删旧）、不新增表、不新增 `WithXxx` 变体、不双写。
3. **三处必须是唯一的**：状态机、义务身份、健康判定。
4. **`ParkedTurnState` 的 6 状态是对的**——让它成为唯一，而不是再造一个。
5. **先做 Phase 0 + Phase 1**：一周内装上门禁、两周内修掉 `cancelled` 死锁这类已验证缺陷。
6. **每个 PR 必须能回答**：我删了什么？如果答不出，这个 PR 就是把架构推回第 1 节的那种改动。
