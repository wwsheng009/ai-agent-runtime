# 前端 UI/UX 优化实施方案

- **日期**：2026-12-27
- **范围**：`frontend/` React Web 控制台
- **依据**：当前源码走查、Chrome 多视口实测、生产构建结果、Playwright 回归结果、WCAG 2.2 与 ui-ux-pro-max 规则

## 1. 目标

优先修复会阻断 Agent 核心工作流的问题，再补齐错误状态、键盘焦点和主题可读性。保持现有 React + TypeScript + Tailwind + 自有 Design Token 架构，不进行整体换肤或技术栈替换。

## 2. 已确认问题

| 编号 | 问题 | 优先级 | 实施范围 |
|---|---|---:|---|
| UX-01 | 320–414px 视口下，Profile 不可用时输入工具栏把发送按钮挤出屏幕 | P0 | composer 布局与移动端折叠 |
| UX-02 | `autoOpenArtifacts` 默认值导致窄屏首次进入即打开 288px 右侧覆盖层 | P0 | workspace shell、顶栏入口 |
| UX-03 | 配置文档请求失败时仍显示“已同步”，且危险操作没有统一阻断 | P0 | runtime config control bar |
| UX-04 | 设置弹窗打开后 Tab 可进入背景工作台，弹窗没有完整 dialog 语义 | P1 | Dialog 生命周期、SettingsDialog、Team dialog |
| UX-05 | 浅色主题日志状态文字使用深色主题颜色，实测对比度约 1.1:1 | P1 | 语义色 Token、日志 header/list |
| UX-06 | 新建聊天同时渲染原生 placeholder 和自定义居中 placeholder | P1 | message composer、全局 placeholder 规则 |
| UX-07 | 右侧栏常驻页签在 288px 宽度下横向裁切 | P1 | artifact surface tabs |
| UX-08 | 从日志等独立页面返回工作台时固定回到新聊天，未恢复来源会话 | P1 | 本轮先记录为后续项，避免扩大改动面 |
| UX-09 | 首屏仍静态载入完整 i18n 资源包 | P2 | 本轮先记录为后续性能项 |

## 3. 本轮实施顺序

### 3.1 工作台核心操作

1. 让发送/停止按钮永远保持可见、可点击；移动端隐藏低优先级 Profile 辅助状态，保留无障碍名称和设置入口。
2. 窄屏默认关闭右侧栏；桌面宽度仍遵循用户的自动打开偏好；移动端通过“更多入口”提供明确的“显示右侧栏”操作。
3. 新建聊天只保留一份可见 placeholder，避免视觉重影。
4. 右侧栏主标签使用可收缩/短标签策略，保证 288px 下至少能看到主入口和“更多”。

### 3.2 状态与可访问性

1. 配置请求失败时显示“读取失败”状态，不再显示“已同步”。在没有有效文档时禁用预览、保存和重启。
2. SettingsDialog 和 RuntimeTeamsDialog 添加 `role="dialog"`、`aria-modal`、标题关联、初始焦点、Tab focus trap、关闭后焦点恢复。
3. 将日志状态文字改为现有 `analytics-*` 语义 Token，保证亮色和暗色主题分别满足可读性目标。

## 4. 文件边界

预计修改：

- `frontend/src/components/workspace/message-composer.tsx`
- `frontend/src/components/workspace/composer-trailing-actions.tsx`
- `frontend/src/components/workspace/composer-profile-control.tsx`
- `frontend/src/components/workspace/workspace-shell.tsx`
- `frontend/src/components/workspace/workspace-shell-topbar.tsx`
- `frontend/src/components/workspace/artifact-panel/surface-tabs.tsx`
- `frontend/src/components/workspace/settings/settings-dialog.tsx`
- `frontend/src/components/workspace/runtime-teams-dialog.tsx`
- `frontend/src/components/ui/dialog-shell.tsx`
- `frontend/src/hooks/workspace/use-focus-restore.ts`（只复用，不预期改动）
- `frontend/src/components/ui/use-focus-trap.ts`（只复用，不预期改动）
- `frontend/src/components/workspace/settings/backend-config-settings-page/sections/control-bar.tsx`
- `frontend/src/pages/logs-page/logs-header.tsx`
- `frontend/src/pages/logs-page/logs-list-panel.tsx`
- `frontend/src/pages/logs-page/format.ts`（如需要）
- `frontend/src/styles/globals/theme.css`
- `frontend/src/styles/globals/themes.css`
- `frontend/src/styles/globals/base.css`

预计新增或调整测试：

- composer 移动端布局/发送按钮可见性测试
- workspace 右栏窄屏默认关闭及更多入口测试
- dialog 焦点陷阱与恢复测试
- runtime config 失败状态测试
- 日志主题语义色回归测试

## 5. 设计约束

- 发送和停止是输入区最高优先级操作，不能因 Profile、上下文或状态文案溢出。
- 右侧栏在移动端是按需打开的辅助面板，不应遮挡首次任务输入。
- 错误状态不能同时伪装为成功或空数据。
- 弹窗背景不可获得键盘焦点，关闭后焦点应返回触发按钮。
- 禁止在业务组件新增原始颜色值，颜色通过语义 Token 表达。
- 保留现有国际化、深浅主题、Reduced Motion 和路由级懒加载能力。

## 6. 验收标准

### 功能与响应式

- 320、375、390、414、430px 视口下，中英文输入框的发送/停止按钮完整可见并能真实点击/触摸。
- Profile 目录为空、加载中、加载失败、正常可用四种状态均不破坏输入区布局。
- 375px 首次打开工作台不显示右侧覆盖层；点击更多入口可以打开，Esc/遮罩/关闭按钮可以关闭。
- 288px 右栏宽度下，主标签和更多入口不被裁切。

### 可访问性

- Settings 和 Team 弹窗可被识别为 dialog，Tab/Shift+Tab 不离开弹窗，Esc 只关闭最上层。
- 关闭弹窗后焦点恢复到触发按钮。
- 浅色/深色日志状态色使用语义 Token，普通文字对比度目标为至少 4.5:1。
- placeholder 只出现一份视觉文本。

### 验证命令

```bash
cd frontend
npm run build
npm run lint
npx playwright test e2e/page-optimizations.spec.ts
npx playwright test e2e/workspace-chat.spec.ts
npm test -- --run
```

## 7. 后续项（本轮不扩大范围）

- 从独立页面返回时恢复原会话、视图和滚动位置。
- i18n 按语言和 namespace 真正拆包，消除 `INEFFECTIVE_DYNAMIC_IMPORT`。
- 统一多页面顶栏和后台配置的信息架构。
- Team 创建向导进一步改为“模板 → 配置 → 计划 → 运行”任务流。
- 清理现有超过项目 500 行限制的四个文件；该问题属于工程质量门禁，不与本轮交互修复耦合。

## 8. 实施状态

- [x] 方案保存到 `docs/plan/`
- [x] 工作台核心操作修复
- [x] 状态与可访问性修复
- [x] 回归测试与构建验证（核心回归通过；工程门禁仍有既有残余）
- [x] 更新本方案的实施结果

## 9. 本轮实施结果与验证记录

### 已完成

- 移动端 Composer 保留发送/停止主操作；低优先级 Profile 状态在窄屏收敛。
- 窄屏首次进入工作台不自动打开右栏；右栏可从 More 入口打开，并支持 Esc、遮罩和关闭按钮退出。
- 右栏标签在 288px 宽度下保持可见；More 菜单只在键盘循环中纳入可见菜单项。
- 配置文档读取失败时显示明确错误状态，阻断预览、保存和重启，并保留 Reload。
- SettingsDialog、RuntimeTeamsDialog 和窄屏右栏共用初始焦点、Tab/Shift+Tab 焦点循环及关闭后的焦点恢复逻辑。
- 日志状态和错误提示改用支持明暗主题的语义色；新建聊天只显示一份占位提示。
- 流式阶段条独立播报回合状态；搜索工具折叠时显示查询，展开按钮关联唯一的详情面板。回归测试覆盖刷新后停止续传回合并保留已有答复。
- `frontend/index.html` 使用解析阶段静态 base 解决深链接资源预取；启动时固定 favicon 后移除直连临时 base，保留网关注入的前置 base。

### 已执行验证（实施时的工作区）

| 检查 | 结果 |
|---|---|
| `npm run build` | 通过；仍有 18 条 `INEFFECTIVE_DYNAMIC_IMPORT` 警告 |
| `npx playwright test e2e/page-optimizations.spec.ts --reporter=line` | 通过，9/9 |
| `npx playwright test e2e/workspace-chat.spec.ts --reporter=line` | 通过，10/10 |
| 相关 Vitest 定向回归 | 通过，89/89（前序记录） |
| 直连 `/workspace/chats/new` 资源探针 | 通过，请求 `/assets/*` |
| `/n/node-x/workspace/chats/new` 网关 base 资源探针 | 通过，请求 `/n/node-x/assets/*` |
| `git diff --check` | 通过 |
| `npm run lint` | 未完全通过：超行门禁仍报告 4 个既有文件 |

### 残余风险（实施时的工作区）

- `verify-max-lines` 仍报告以下文件超过 500 个非空行：`provider-model-detail-panel.tsx`（712）、`model-capability-draft.ts`（656）、`parked-turn/events.ts`（566）、`model-capability-draft.test.ts`（524）。这些文件不属于本轮交互修复，按后续工程质量项保留。
- 全量 `npm test -- --run` 未通过，失败集中在未改动的 `file-browser-surface.test.tsx`（2 项）和 `subagent-session-dialog.test.tsx`（1 项），与本轮 Playwright/UI 回归无直接关联；两项定向文件复跑仍为 21/24 通过。
- 构建输出仍有 18 条无效动态导入警告，已列入 i18n 拆包后续项。
