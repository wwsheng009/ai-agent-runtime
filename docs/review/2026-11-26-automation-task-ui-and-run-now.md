# 自动化任务（/automation）前端走查与「立即执行」能力改造报告

**日期**: 2026-11-26
**审查对象**: `http://localhost:5193/automation`（自动化任务独立页面）
**审查视角**: 真实使用者创建定时任务的完整路径
**改造范围**: 前端表单控件升级 + 后端「立即执行一次」能力 + 前端入口
**证据等级**: [实测] 浏览器复现 / [源码] 已定位到文件行 / [验证] 在宿主仓库真跑命令

> 本文包含两部分：① 以使用者身份走查得到的 P1–P9 问题清单与处置结论；
> ② 按用户要求新增的「立即执行」能力设计与验证证据。

---

## 一、走查路径

1. 进入 `/automation`，观察总览卡（全部任务 / 运行中 / 已暂停 / 需要关注）
2. 点「新建任务」，逐字段填写：目标类型、目标会话、名称、内容、时间规则、时区
3. 故意输入错误时间（`25:99`、`9:5`、空值）验证校验文案与定位
4. 提交（成功与失败各一次）
5. 回到列表核对：状态徽标、时间显示、下次运行、按钮可用性
6. 打开「运行日志」「自动化模板」两个页签

---

## 二、问题清单与处置

| 编号 | 问题 | 严重度 | 证据 | 处置 |
|---|---|---|---|---|
| P1 | 「本地时间」是纯 `text` 输入，用户不知道要写 `HH:MM:SS`，也无法用系统时间选择器 | **P0** | [实测] | **已修** |
| P2 | 越界（`25:99`）与格式错误（`9:5`）共用一句「格式不正确」，用户不知道错在哪 | P1 | [实测] | **已修** |
| P3 | 提交失败后不滚动、不聚焦到出错字段，长表单里用户看不到红字 | P1 | [实测] | **已修** |
| P4 | 前端允许 `9:30`，后端 `parseLocalTime` 要求零填充三段，必然 400 | **P0**（隐藏的提交失败） | [源码] `internal/schedule/timezone.go:30` | **已修** |
| P5 | 目标会话下拉 500+ 条、无搜索 | P1 | [实测] | **遗留**（见 §五） |
| P6 | `session` 模式下 `goal` 字段不校验 | — | [源码] `form-state-validation.ts` | **澄清为设计**，不改 |
| P7 | 卡片时间显示 `09:00:00.000`（带毫秒，噪声） | P2 | [实测] | **已修** |
| P8 | 只能「到点触发」，无法「现在就试一次」，调试定时任务必须等到明天 | P1（功能缺口） | [实测] | **已实现**（见 §三） |
| P9 | 「清理全部日志」按钮无二次确认 | P2 | [源码] | **遗留**（见 §五） |

### P1 / P2：时间输入控件

`rule-fields.tsx` 把 clock 字段改为原生 `type="time" step={1}`，浏览器提供时间选择器；
`form-state-validation.ts` 拆出两级判定：

```ts
const CLOCK_TIME_PATTERN = /^(?:[01]\d|2[0-3]):[0-5]\d(?::[0-5]\d)?$/;   // 合法值
const CLOCK_SHAPE_PATTERN = /^\d{1,2}:\d{1,2}(?::\d{1,2})?$/;            // 形状像时间
…
return CLOCK_SHAPE_PATTERN.test(trimmed) ? "clockRange" : "clock";
```

即：长得像时间但数值越界 → `validation.clockRange`（明确「小时 00–23、分秒 00–59」）；
形状都不对 → `validation.clock`。两条文案已分别写入 zh-CN / en-US。

### P3：失败后定位出错字段

`form-dialog.tsx` 用 `fieldErrorSignature` 生成错误签名，`useEffect` 在签名变化后
查 `[aria-invalid='true']` 并滚动 + 聚焦：

```ts
invalid.scrollIntoView?.({ block: "center", behavior: "smooth" });
invalid.focus?.({ preventScroll: true });
```

使用可选调用（`?.`）而非直接调用，因为 jsdom 未实现 `scrollIntoView`，
直接调用会让单测整片崩掉（本轮实际踩到）。

### P4：前后端时间格式统一

后端 `internal/schedule/timezone.go:30` 的 `parseLocalTime` 严格要求 3 段且每段长度 2
（`09:30:00`），因此前端在提交前统一补零补秒：

```ts
export function normalizeClockTime(raw: string): string | null { … }
```

`form-state.test.ts` 的期望值同步改为 `09:30:00`——这是**按后端契约修正测试**，
不是「改测试迁就实现」。

### P7：时间显示去噪

显示层走 `schedule-panel-shared.ts` 的 `formatScheduleClock`，把 `09:00:00.000`
裁成 `09:00:00`（[实测] 截图中卡片显示 `每天 · 09:00:00 · Asia/Shanghai`）。

### P6：澄清而非修改

`goal` 在 `session` 模式下不校验是**前后端一致的设计**：会话型任务的目标由原会话承载，
不需要单独的 goal；`form-state-validation.ts` 的判定条件 `targetKind !== "session"`
与后端校验口径一致。此处不改代码，避免引入「前端要求填、后端不接收」的新矛盾。

---

## 三、「立即执行」（P8）能力设计与实现

### 3.1 语义红线

「立即执行」是**不改变排期的一次手动触发**：

- 不推进 `Record.ScheduledAt`、不改 `Status`、不写 `DeliveryReceipt`；
- **绝不调用 `commit()`**——`commit()` 会推进下一次 occurrence，是这条能力的红线；
- 不 claim 租约、不做 misfire 判定、不做交付账本去重（手动执行必须每次真实发生）。

以上语义以注释形式写在 `backend/internal/schedule/run_now.go` 文件头，并由单测守住。

### 3.2 后端

| 位置 | 内容 |
|---|---|
| `internal/schedule/run_now.go`（新增 298 行） | `NowRunStatus`(started/running/rejected)、`NowRunResult`、`NowRunner` 接口、`Service.SetNowRunner/SetLogf`、`Service.RunNow`、`beginManualRun/endManualRun`、`RenderRunNowFraming`、`renderPlanSteps`、`RunTaskNow` |
| `internal/schedule/service.go` | 新增 `nowMu` / `nowRunner` / `logf`（仅保护执行入口）与 `manualRunMu` / `manualRuns`（并发护栏），两组锁分离 |
| `internal/schedulehost/leader.go:430` | `Leader.ensureDriving` 任期内注册 `SetNowRunner(rt)`；`stopDriving`（L456）置 `nil` |
| `internal/api/runtimeapi/schedule_handlers.go:433` | `RunNowScheduleTask`，错误映射 200/400/404/409/503 |
| `internal/api/runtimeapi/handler.go:1211` | `POST /api/runtime/schedule/run-now` |
| `internal/schedule/run_now_test.go`（新增 227 行） | 6 个用例 |

三个设计要点：

1. **异步受理**：`RunNow` 校验通过后起后台 goroutine 执行（上限 `embeddedTurnTimeout`
   = 10m），HTTP 立即返回 `status:"started"`。作业体可能跑几分钟，远超控制面
   30s 写超时，同步等待必然超时。
2. **能力由领导者声明**：只有真正持有 `HeadlessExecutor` 的运行时才注册 `NowRunner`。
   drain-only 宿主运行时不注册，接口如实返回 `headless_executor_unavailable`（503），
   而不是静默失败让用户以为跑了。
3. **并发护栏**：`beginManualRun` 用 map 标记在跑任务，重复点击返回
   `status:"running"` + `invalid_state`（409），避免重复产出与重复历史。

### 3.3 前端

| 位置 | 内容 |
|---|---|
| `api/runtime/schedule.ts:346` | `runScheduleTaskNow` → `POST /schedule/run-now` |
| `hooks/workspace/use-schedule-tasks.ts:354` | `runNowTask`：失败分支回传 `code`，由调用方本地化 |
| `schedule-panel/use-run-now.ts`（新增） | `useRunNow`：错误码 → 白名单文案 |
| `schedule-panel/schedule-error-keys.ts`（新增） | `scheduleInputErrorKeys` |
| `schedule-panel/task-row.tsx` | 「立即执行」按钮（`ZapIcon`），busy 时转圈 + 「执行中…」 |
| `i18n/.../panels-schedule.ts` | `runNow` / `runNowHint` / `runNowStarted` / `runNowFailed` / `runNowErrorCode.*` |

两个交互决策：

- **成功文案是「已开始立即执行」而非「已执行完成」**：执行在后台，结果落在运行日志；
  文案同时说明「原排期不变」，避免用户误以为下次运行时间被消耗。
- **已结束（`inactive`）任务的按钮禁用**，tooltip 提示「任务已结束，请先『启用』再执行」。
  终态任务的执行结果无处归属，也不该被一次手动触发拉回。

### 3.4 一个值得记录的坑：动态 i18n 键

`i18n/fallback.ts` 的 `createMissingKeyHandler` 在**键缺失时原样返回 key 文本，且忽略
`defaultValue`**。早期用模板拼 `panels.schedule.runNowErrorCode.${code}`，后端返回
`request_failed` 时用户界面上直接出现 `panels.schedule.runNowErrorCode.request_failed`。
现在改为显式白名单查表（`runNowErrorKeys`），未知码回落到通用失败文案。

---

## 四、验证结果（全部在宿主仓库真实执行）

仓库根：`E:/projects/ai/ai-agent-runtime`（Go 1.27.1 windows/amd64，Node/vitest 4.1.2）

| 命令 | 结果 |
|---|---|
| `go build ./internal/schedule/... ./internal/schedulehost/... ./internal/api/runtimeapi/...` | **EXIT=0** |
| `go build -o /tmp/rs-check.exe ./cmd/runtime-server` | **EXIT=0**（二进制 73,930,240 B） |
| `go test ./internal/schedule/... ./internal/schedulehost/...` | **ok** ×2 |
| `go test ./internal/api/runtimeapi/ -run Schedule` | **ok** |
| `go test ./internal/schedule/ -run "TestRunNow\|TestRenderRunNow" -v` | **6/6 PASS** |
| `npx tsc -b --force` | **EXIT=0** |
| `npx vitest run src/components/workspace/schedule-panel-shared.test.ts src/components/workspace/schedule-panel` | **5 files / 46 tests PASS** |
| `node scripts/verify-frontend-i18n.ts` | **OK**（scanned=1133, violations=0） |
| `node scripts/verify-no-backups.mjs` | **OK** |
| `node scripts/verify-max-lines.mjs` | 本次改动文件均 ≤500（`panel.tsx` = 487）；仍报 3 个**既有无关**超限文件 |

`run_now_test.go` 的 6 个用例覆盖：无执行器时拒绝、不改 `ScheduledAt`/`Status`（红线）、
并发手动执行返回 `running` 且执行器只被调 1 次、未知任务 `not_found`、执行失败只落日志
不回吐、`RenderRunNowFraming` 含 `trigger:"run_now"` 与 `schedule_moved:"false"`。

### 4.1 编译期抓到的真实缺陷（说明为何必须以编译为准）

本轮首次 `go build` 就抓到真问题，此前仅跑 `gofmt` 曾误判为「代码无误」：

```
internal/schedule/run_now.go:182:31: cannot use rec.Plan (variable of type []string)
as string value in argument to strings.TrimSpace
```

`Record.Plan` 是 `[]string`。修复方式是新写 `renderPlanSteps(plan []string)`（跳过空白项、
换行连接）。同理 `tsc -b` 也抓到 3 个纯语法检查看不出的强类型 i18n 错误。**结论：
本仓库的前端类型检查与后端编译都是必跑项，不能以格式化通过代替。**

---

## 五、遗留问题

### P8 端到端未在运行实例上验证（阻塞项，需宿主重启后端）

当前监听 `127.0.0.1:8101` 的 `runtime-server.exe` **早于本次改动**，实测：

```
POST /api/runtime/schedule/run-now   -> 404 page not found
GET  /api/runtime/schedule/list      -> 200 {"count":0,"tasks":[]}   （旧路由正常）
GET  /healthz                        -> 200
```

即新路由未部署，前端表现为「立即执行失败」的通用文案。代码与本机编译均已通过，
**仅缺重新构建并重启进程**：

```bash
cd backend && go build -o runtime-server.exe ./cmd/runtime-server   # 需先停止正在运行的实例
```

重启后验收标准：

1. `POST /api/runtime/schedule/run-now` 返回 200 且 `status:"started"`；
2. 「运行日志」页签新增一条 `manual-run:*` 记录；
3. 任务的「下次运行」时间与状态**保持不变**（这是红线）；
4. 连续两次点击，第二次返回 409 `invalid_state`。

### P5：目标会话下拉无搜索

`use-context-field-options.ts` 一次拉全量会话，500+ 条时可选项不可用。建议加
combobox 服务端搜索（`/sessions/list?keyword=`），或前端虚拟滚动 + 本地过滤。
未做：需要改会话列表接口的查询语义，超出本次「控件与立即执行」范围。

### P9：「清理全部日志」无二次确认

破坏性操作缺确认步骤，建议复用任务删除的确认交互。未做：属独立的交互整理项。

---

## 六、改动文件清单

新增（4）：

```
backend/internal/schedule/run_now.go                                     298 行
backend/internal/schedule/run_now_test.go                                 227 行
frontend/src/components/workspace/schedule-panel/use-run-now.ts            58 行
frontend/src/components/workspace/schedule-panel/schedule-error-keys.ts     17 行
```

修改（18，+440 / −27）：

```
backend/internal/schedule/service.go                      +9
backend/internal/schedulehost/leader.go                   +11/-1
backend/internal/api/runtimeapi/schedule_handlers.go      +50
backend/internal/api/runtimeapi/handler.go                +46
frontend/src/api/runtime/schedule.ts                      +45
frontend/src/hooks/workspace/use-schedule-tasks.ts        +53
frontend/src/components/workspace/schedule-panel/panel.tsx            +27/-1
frontend/src/components/workspace/schedule-panel/task-row.tsx         +39
frontend/src/components/workspace/schedule-panel/rule-fields.tsx      +19/-3
frontend/src/components/workspace/schedule-panel/form-dialog.tsx      +27
frontend/src/components/workspace/schedule-panel/form-state-validation.ts +43
frontend/src/components/workspace/schedule-panel/form-state-create.ts +13
frontend/src/components/workspace/schedule-panel/form-state.test.ts   +4/-4
frontend/src/components/workspace/schedule-panel/panel-test-support.ts +2
frontend/src/components/workspace/schedule-panel-shared.ts            +25
frontend/src/components/workspace/schedule-panel-shared.test.ts       +16
frontend/src/i18n/resources/{zh-CN,en-US}/workspace/panels-schedule.ts +19 each
```

未修改（已确认）：`executor_scheduleexec.go`、`backend/cmd/runtime-server/schedule_driver.go`。

> 注：`git status` 中 `runtimeapi` 下另有 `memory_*`、`team_*` 等改动，与本次改造无关，
> 属仓库中既有的其他未提交工作，未触碰。
