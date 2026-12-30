// 对话区:消息气泡渲染、屏幕刷新、发送/停止按钮状态机、智能滚动与复制。
// aicli micro web client 前端模块(拆分自 app.js,无构建步骤,由 app.js 入口聚合)。

import { hasPendingApproval, hasPendingQuestion, sendQuestionAnswer } from "./approvals.js";
import { normalizeRenderMode, renderMessageBody } from "./markdown.js";
import { filterAllowsRole, filterQueryString, isFilterActive, setFilterChangeHandler, updateFilterMatchInfo } from "./msg-filter.js";
import { loadRuntimeMeta } from "./runtime.js";
import { currentSessionLabel, getInputHistory, getInputHistoryIdx, meshNodeSuffix, sendInput, setInputHistoryIdx } from "./sessions.js";
import { statusEl } from "./sse.js";
import { clearStreamMessage, getLiveStreamState, hideStreamMessage, isStreamActive, isStreamEnded } from "./stream.js";
import { closeShortcutHelpIfOpen, toggleShortcutHelp, toggleTheme } from "./ui.js";
import { applyTodoReplay } from "./todos.js";
import { apiFetch, esc, showToast } from "./util.js";

export var screenEl = document.getElementById("screen");
export var promptEl = document.getElementById("prompt");
var sendBtn = document.getElementById("send-btn");
export var sendStatusEl = document.getElementById("send-status");
var welcomeEl = document.getElementById("welcome");
var scrollBottomBtn = document.getElementById("scroll-bottom-btn");
var screenCopyBtn = document.getElementById("screen-copy-btn");
var conversationEl = document.getElementById("conversation");

var userScrolledAway = false;    // 用户上滚阅读历史：暂停自动跟随
// 本地乐观回显：已发送但尚未被服务端 screen 快照确认的 user prompt。
// 发送时立即以 pending 气泡追加到对话区；refreshScreen 收到服务端
// messages 后按内容去重确认（服务端已包含则移除，未包含则保留 pending）。
var localPendingPrompts = [];

// ---- 长会话窗口化渲染（懒加载更早消息）----
// 服务端 /web/api/screen?format=json 支持消息窗口（msg_limit/msg_before，绝对
// 索引，左闭右开）。首屏与实时刷新只取最新一页；用户上滚到顶部附近时按
// msg_before 游标向前逐页加载。这样 DOM 节点数、HTML 解析量与 JSON 体积都
// 不再随会话总 turn 数线性增长（长会话下 CPU/内存占用显著下降）。
var MSG_WINDOW_LIMIT = 40;        // 首屏 / 实时刷新：最新 N 条
var MSG_OLDER_PAGE_LIMIT = 40;    // 上滚一次加载的更早 N 条
var SCROLL_LOAD_THRESHOLD = 160;  // 距顶部多少像素触发加载更早消息
var loadedStart = 0;              // 已渲染窗口在服务端消息数组中的起始索引（左闭）
var loadedEnd = 0;                // 已渲染窗口的结束索引（右开）
var serverMessageTotal = 0;       // 服务端最近一次返回的消息总数
var loadingOlder = false;         // 更早消息请求进行中（防重入）
var olderExhausted = true;        // 已到达最早一条（loadedStart == 0）
var screenReqSeq = 0;             // refreshScreen 请求序号：丢弃过期响应
var filterGen = 0;                // 过滤条件代次：变化后作废在途的更早消息分页请求
var convLoadOlderEl = null;       // 顶部「加载更早消息…」指示行（懒创建）

// ---- 发送/停止按钮状态机 ----
// idle        就绪：按钮为「发送」，输入为空时禁用
// posting     POST 已发出，等待队列确认：按钮为「发送中…」禁用（脉冲）
// busy        turn 正在执行：按钮变为「停止」（可点击中断）
// interrupting 停止信号已发出，等待会话复位：按钮为「正在停止…」禁用
var uiState = "idle";
var uiResetTimer = null; // interrupting 超时保护

// setUI 切换状态机并刷新按钮外观与禁用态。
export function setUI(state, statusText) {
  if (state !== "interrupting") { clearTimeout(uiResetTimer); }
  uiState = state;
  if (statusText !== undefined) { sendStatusEl.textContent = statusText; }
  renderButton();
  updateTitle();
  if (state === "interrupting") {
    // 兜底：若 10s 内未收到 session_interrupted / turn_end 复位事件
    //（SSE 断线 / 事件丢失 / 与 turn_end 竞态），强制回到 idle，
    // 避免按钮永久卡在「正在停止…」。
    uiResetTimer = setTimeout(function () {
      if (uiState === "interrupting") { setUI("idle", "已停止"); }
    }, 10000);
  }
}

export function renderButton() {
  // 2026-10 起发送键是 ↑ 图标按钮：textContent 固定为图标（停止态 ■），状态文案写进
  // aria-label / title（读屏与悬停可见），颜色语义由 className 驱动（CSS 状态机）。
  switch (uiState) {
    case "posting":
      sendBtn.textContent = "↑";
      sendBtn.className = "sending-btn";
      sendBtn.disabled = true;
      setSendBtnLabel("发送中…");
      break;
    case "busy":
      sendBtn.textContent = "■";
      sendBtn.className = "stop-btn";
      sendBtn.disabled = false;
      setSendBtnLabel("停止");
      break;
    case "interrupting":
      sendBtn.textContent = "■";
      sendBtn.className = "stop-btn sending-btn";
      sendBtn.disabled = true;
      setSendBtnLabel("正在停止…");
      break;
    default: // idle
      sendBtn.textContent = "↑";
      sendBtn.className = "";
      sendBtn.disabled = !promptEl.value.trim();
      setSendBtnLabel("发送");
      break;
  }
}
// 图标按钮的可访问名 + 悬停提示：状态机每次重绘同步刷新（sendBtn 常驻，不判空）。
function setSendBtnLabel(text) {
  sendBtn.setAttribute("aria-label", text);
  sendBtn.title = text + (text === "发送" ? "（回车）" : "");
}
// ---- 结构化对话渲染（role-based 气泡） ----
var MSG_LABELS = {
  user: "你",
  assistant: "aicli",
  reasoning: "推理",
  tool: "工具",
  system: "系统",
  command: "命令",
  diagnostic: "诊断",
  runtime: "事件"
};

// 单条消息 HTML：label（角色）+ body（内容），支持 pending 态。
// index 为消息在服务端消息数组中的绝对索引（窗口化渲染用，写入 data-msg-index）：
// 带索引的行属于「服务端窗口」，上滚加载/增量替换据此定位；pending 行无索引。
// 所有角色都带单条复制图标（抬头行最右，见 messageCopyBtnHtml）：复制内容由
// domMessageText 从该行自己的正文容器提取，控件文字不会混入。
// assistant 行额外带 md|txt 渲染切换（抬头行）与两种正文容器：
//   .msg-text 始终保存转义后的原文（复制/切回 txt 的权威来源）；
//   .msg-md   默认渲染为 Markdown（DEFAULT_RENDER_MODE=md）并于行生成时同步渲染
//            （默认即显状态不可留空），切回 txt/再切 md 时由 applyMessageRenderMode
//             重新渲染（innerHTML 覆盖，反复切换不叠加）。

// assistant 消息的默认渲染方式：Markdown。
//   - 实时流式渲染（stream.js renderStream/renderMarkdown）已默认走 Markdown；
//   - 回放路径（finishStream 追加行 / 服务端 screen 快照 → serverMessagesHtml）
//     也通过 chatMsgRowHtml 走此默认，保证「打字机期间 = 停止后 = 快照回放」三者一致。
//   用户仍可逐条切回纯文本 txt；切换只影响该条消息（data-render-mode 驱动 CSS）。
export var DEFAULT_RENDER_MODE = "md";

function messageRenderToggleHtml() {
  var mdActive = DEFAULT_RENDER_MODE === "md";
  return '<div class="msg-render-toggle" role="group" aria-label="渲染方式">' +
    '<button class="render-mode-btn' + (mdActive ? " active" : "") + '" type="button" data-render-mode-set="md"' +
    ' aria-pressed="' + (mdActive ? "true" : "false") + '" title="Markdown 渲染">md</button>' +
    '<button class="render-mode-btn' + (mdActive ? "" : " active") + '" type="button" data-render-mode-set="txt"' +
    ' aria-pressed="' + (mdActive ? "false" : "true") + '" title="纯文本渲染">txt</button>' +
    '</div>';
}

// 单条消息复制图标（所有角色共用）：抬头行最右的 ⧉ 按钮。
// 只复制本条消息正文（domMessageText），不混入角色标签 / 控件 / 相邻消息。
function messageCopyBtnHtml() {
  return '<button class="msg-copy-btn" type="button" data-copy-msg="1"' +
    ' title="复制本条消息" aria-label="复制本条消息">⧉</button>';
}

// 统一抬头行：角色标签 + 右上角复制图标（assistant / tool 各自在标签后追加专属控件）。
function msgHeadHtml(labelHtml) {
  return '<div class="msg-head">' +
    '<div class="msg-label">' + labelHtml + '</div>' +
    messageCopyBtnHtml() +
    '</div>';
}

// localKind 非空表示这是**本地行**（数据-msg-local）：`stream` = 流式气泡的兜底落行，
// `pending` = 乐观回显。本地行没有服务端绝对索引，因此由 applyServerWindow 的
// 对账逻辑（内容覆盖判定 + 末尾排序）负责与权威窗口对齐。
export function chatMsgRowHtml(role, content, pending, index, localKind) {
  var label = MSG_LABELS[role] || "消息";
  var cls = "msg-row msg-" + role + (pending ? " msg-pending" : "");
  var idxAttr = (typeof index === "number" && index >= 0) ? ' data-msg-index="' + index + '"' : "";
  var localAttr = localKind ? ' data-msg-local="' + esc(localKind) + '"' : "";
  if (role === "assistant") {
    // 默认 Markdown（DEFAULT_RENDER_MODE=md）：data-render-mode 是渲染方式的唯一
    // 事实来源，CSS 按它在 .msg-text / .msg-md 之间切换显示，不靠内联样式或
    // hidden 属性。.msg-md 于行生成时同步渲染（默认即显，不可留空）；
    // .msg-text 始终保存转义原文，作为切回 txt / 复制的权威来源。
    var asstMode = DEFAULT_RENDER_MODE;
    var mdBody = asstMode === "md" ? renderMessageBody(content, "md") : "";
    return '<div class="' + cls + '"' + idxAttr + localAttr + ' data-render-mode="' + asstMode + '">' +
      '<div class="msg-head">' +
      '<div class="msg-label">' + esc(label) + '</div>' +
      messageRenderToggleHtml() +
      messageCopyBtnHtml() +
      '</div>' +
      '<div class="msg-body">' +
      '<div class="msg-text">' + esc(content) + '</div>' +
      '<div class="msg-md">' + mdBody + '</div>' +
      '</div>' +
      '</div>';
  }
  if (role === "reasoning") {
    // 推理过程：折叠面板（与流式渲染 #stream-msg .reasoning-block 视觉一致）。
    // 抬头行即 <summary>，复制图标绝对定位在行右上角（不放进 summary，
    // 避免点击复制时连带展开/收起面板）。
    return '<div class="' + cls + '"' + idxAttr + localAttr + '>' +
      messageCopyBtnHtml() +
      '<details class="reasoning-block">' +
      '<summary>' + esc(label) + '</summary>' +
      '<div class="reasoning-content">' + esc(content) + '</div>' +
      '</details>' +
      '</div>';
  }
  if (role === "tool") {
    // 工具输出：默认折叠（最多显示约 5 行）。
    // 展开/收起控件并入「工具」抬头行（文字 + ▼/▲ 图标），仅内容溢出时可用；
    // 完整文本始终渲染在 DOM 中（CSS 截断），会话复制可获取全文。
    return '<div class="' + cls + '"' + idxAttr + localAttr + '>' +
      '<div class="msg-head">' +
      '<div class="msg-label tool-toggle" data-tool-toggle="1" role="button" tabindex="0" aria-expanded="false">' +
      '<span class="tool-toggle-text">' + esc(label) + '</span>' +
      '<span class="tool-toggle-action">展开</span>' +
      '<span class="tool-toggle-icon" aria-hidden="true">▼</span>' +
      '</div>' +
      messageCopyBtnHtml() +
      '</div>' +
      '<div class="msg-body">' +
      '<div class="tool-output tool-collapsed" data-tool-output="1">' + esc(content) + '</div>' +
      '</div>' +
      '</div>';
  }
  return '<div class="' + cls + '"' + idxAttr + localAttr + '>' +
    msgHeadHtml(esc(label)) +
    '<div class="msg-body">' + esc(content) + '</div>' +
    '</div>';
}

// ---- assistant 消息渲染方式切换（md | txt）----

// 读取行的当前渲染方式：读 data-render-mode 属性（assistant 行默认为
// DEFAULT_RENDER_MODE=md）；非 assistant 行 / 缺属性一律归一为 text。
export function getMessageRenderMode(rowEl) {
  if (!rowEl || !rowEl.getAttribute) { return "text"; }
  return normalizeRenderMode(rowEl.getAttribute("data-render-mode"));
}

// 把渲染方式应用到单条 assistant 行：
//   - data-render-mode 驱动 CSS 在 .msg-text / .msg-md 间切换；
//   - 两个按钮同步 active / aria-pressed；
//   - 切到 md 时（re）渲染 Markdown 正文（innerHTML 覆盖，反复切换不叠加）；
//     默认 md 已于 chatMsgRowHtml 同步渲染，此处多次切回切入均以 .msg-text 原文
//     为输入、保证可复切换、不丢内容。
// 正文原文只从 .msg-text 取（渲染后的 .msg-md 不再作为输入，保证可反复切换）。
export function applyMessageRenderMode(rowEl, mode) {
  var next = normalizeRenderMode(mode);
  if (!rowEl || !rowEl.setAttribute) { return next; }
  rowEl.setAttribute("data-render-mode", next);
  var buttons = rowEl.querySelectorAll ? rowEl.querySelectorAll(".render-mode-btn") : [];
  for (var i = 0; i < buttons.length; i++) {
    var btn = buttons[i];
    var btnMode = (btn.getAttribute ? normalizeRenderMode(btn.getAttribute("data-render-mode-set")) : "text");
    var on = btnMode === next;
    if (btn.classList) { if (on) { btn.classList.add("active"); } else { btn.classList.remove("active"); } }
    if (btn.setAttribute) { btn.setAttribute("aria-pressed", on ? "true" : "false"); }
  }
  var mdEl = rowEl.querySelector ? rowEl.querySelector(".msg-md") : null;
  if (mdEl && next === "md") {
    var textEl = rowEl.querySelector ? rowEl.querySelector(".msg-text") : null;
    mdEl.innerHTML = renderMessageBody(textEl ? textEl.textContent : "", "md");
  }
  return next;
}

// md|txt 按钮点击入口（事件委托）：按钮 → 所属消息行 → 应用该按钮代表的渲染方式。
export function toggleMessageRenderMode(btnEl) {
  if (!btnEl || !btnEl.closest) { return "text"; }
  var rowEl = btnEl.closest(".msg-row");
  if (!rowEl) { return "text"; }
  var mode = btnEl.getAttribute ? btnEl.getAttribute("data-render-mode-set") : "text";
  return applyMessageRenderMode(rowEl, mode);
}

// 检测工具输出是否溢出折叠高度：溢出时保留折叠并启用抬头控件；
// 内容未溢出时直接展示全文，并隐藏抬头控件（tool-toggle-off，不可点击）。
// root 省略时扫描整个对话区；已测量过的行（tool-toggle-ready）跳过——窗口化
// 渲染下每次刷新只新增尾部若干行，避免每轮都全量重排/重测量。
export function refreshToolOutputToggles(root) {
  var scope = root || screenEl;
  if (!scope || !scope.querySelectorAll) { return; }
  var outputs = scope.querySelectorAll(".tool-output");
  if (!outputs.length) { return; }
  outputs.forEach(function (el) {
    var rowEl = el.closest ? el.closest(".msg-row") : null;
    if (!rowEl) { return; }
    if (rowEl.classList.contains("tool-toggle-ready")) { return; }
    var labelEl = rowEl.querySelector(".tool-toggle");
    if (!labelEl) { return; }
    if (el.scrollHeight > el.clientHeight) {
      labelEl.classList.remove("tool-toggle-off");
      labelEl.setAttribute("aria-expanded", "false");
    } else {
      labelEl.classList.add("tool-toggle-off");
      el.classList.remove("tool-collapsed");
      el.classList.add("tool-expanded");
      labelEl.setAttribute("aria-expanded", "true");
    }
    // 布局不可用时（面板隐藏 / 尚未排版：clientHeight 为 0）不打标记，
    // 下次刷新会重新测量，避免控件永久停在「未溢出」的错误状态。
    if (el.clientHeight > 0) { rowEl.classList.add("tool-toggle-ready"); }
  });
}

// 设置单条工具行的展开状态：抬头控件点击/键盘切换与活跃回合的自动展开共用。
// 抬头控件位于 .msg-head 内（不再是行的直接子节点），按 .msg-row 定位；
// 内容未溢出时控件被标记 tool-toggle-off（不可用），此时不改折叠态。
function setToolOutputExpanded(rowEl, expanded) {
  if (!rowEl) { return; }
  var labelEl = rowEl.querySelector ? rowEl.querySelector(".tool-toggle") : null;
  if (labelEl && labelEl.classList && labelEl.classList.contains("tool-toggle-off")) { return; }
  var output = rowEl.querySelector ? rowEl.querySelector(".tool-output") : null;
  if (!output) { return; }
  if (expanded) {
    output.classList.remove("tool-collapsed");
    output.classList.add("tool-expanded");
  } else {
    output.classList.remove("tool-expanded");
    output.classList.add("tool-collapsed");
  }
  if (!labelEl) { return; }
  var actionEl = labelEl.querySelector(".tool-toggle-action");
  var iconEl = labelEl.querySelector(".tool-toggle-icon");
  if (actionEl) { actionEl.textContent = expanded ? "收起" : "展开"; }
  if (iconEl) { iconEl.textContent = expanded ? "▲" : "▼"; }
  if (labelEl.setAttribute) { labelEl.setAttribute("aria-expanded", expanded ? "true" : "false"); }
}

// 切换单条工具行的展开/收起（抬头控件点击/键盘触发）。
function toggleToolOutput(labelEl) {
  if (!labelEl || labelEl.classList.contains("tool-toggle-off")) { return; }
  var rowEl = labelEl.closest ? labelEl.closest(".msg-row") : labelEl.parentNode;
  if (!rowEl) { return; }
  var output = rowEl.querySelector(".tool-output");
  if (!output) { return; }
  var expanded = output.classList.contains("tool-collapsed");
  setToolOutputExpanded(rowEl, expanded);
  // 用户意图：手动展开的块不参与自动折叠；手动收起则连自动标记一起清除
  // （用户想收起的块，下一轮活跃刷新按「最后一块总是展开」重新处理）。
  if (rowEl.setAttribute) {
    if (expanded) {
      setRowAttr(rowEl, USER_EXPANDED_ATTR, "1");
    } else {
      clearRowAttr(rowEl, USER_EXPANDED_ATTR);
      clearRowAttr(rowEl, AUTO_EXPANDED_ATTR);
    }
  }
  rememberUserExpanded(rowEl, expanded); // 账本：窗口重建后仍保持用户展开
}

// ---- 活跃回合的展开/折叠统一策略 ----
//
// 状态机（挂在行上的 data 属性，随窗口重建自然复位）：
//   data-auto-expanded：本块由「最后一块总是展开」策略展开——被更新的块与回合
//     结束时自动折回默认折叠态；
//   data-user-expanded：用户手动展开过——自动折叠永不回收（历史里手动展开的块
//     同理：自动路径只处理自己标记过的块，且只作用于当前回合的行）。
var AUTO_EXPANDED_ATTR = "data-auto-expanded";
var USER_EXPANDED_ATTR = "data-user-expanded";

// data 属性读写防御：行元素来自最小 DOM 桩（老验证脚本的桩只有 setAttribute）。
function setRowAttr(el, name, value) {
  if (el && el.setAttribute) { el.setAttribute(name, value); }
}
function clearRowAttr(el, name) {
  if (el && el.removeAttribute) { el.removeAttribute(name); }
}

// 用户展开意图账本（按服务端绝对索引）：窗口刷新会重建行元素，行上的 data 属性
// 会随元素丢失；把「用户手动展开过」记在索引上，重建后恢复展开——否则用户点开
// 的推理/工具块会被下一次任意刷新折回（自动折叠不回收用户展开的要求跨刷新失效）。
var userExpandedIndexes = {};

function rememberUserExpanded(rowEl, expanded) {
  var idx = (rowEl && rowEl.getAttribute) ? rowEl.getAttribute("data-msg-index") : null;
  if (idx == null) { return; }
  if (expanded) { userExpandedIndexes[idx] = 1; } else { delete userExpandedIndexes[idx]; }
}

function clearUserExpandedLedger() { userExpandedIndexes = {}; }

// 窗口重建后恢复用户展开的行（推理面板 / 工具输出）。
function restoreUserExpandedRows() {
  if (!screenEl || !screenEl.querySelectorAll) { return; }
  screenEl.querySelectorAll(".msg-row").forEach(function (row) {
    var idx = row.getAttribute ? row.getAttribute("data-msg-index") : null;
    if (idx == null || !userExpandedIndexes[idx]) { return; }
    setRowAttr(row, USER_EXPANDED_ATTR, "1");
    var details = row.querySelector(".reasoning-block");
    if (details) {
      if (!details.open) {
        details.open = true;
        if (details.setAttribute) { details.setAttribute("open", ""); }
      }
      return;
    }
    var output = row.querySelector(".tool-output");
    if (output && !output.classList.contains("tool-expanded")) { setToolOutputExpanded(row, true); }
  });
}

// 当前回合的行 = 最后一条用户消息之后（无用户行时视为整屏）。
function liveTurnRows() {
  if (!screenEl || !screenEl.querySelectorAll) { return []; }
  var rows = screenEl.querySelectorAll(".msg-row");
  if (!rows || !rows.length) { return []; }
  var boundary = 0;
  for (var i = 0; i < rows.length; i++) {
    if (rowRole(rows[i]) === "user") { boundary = i + 1; }
  }
  var out = [];
  for (var j = boundary; j < rows.length; j++) { out.push(rows[j]); }
  return out;
}

function markAutoExpanded(rowEl) {
  if (rowEl.getAttribute && !rowEl.getAttribute(USER_EXPANDED_ATTR)) {
    setRowAttr(rowEl, AUTO_EXPANDED_ATTR, "1");
  }
}

// 展开单块（推理面板 / 工具输出）；用户已接管的块只展开、不改自动标记。
function autoExpandRow(rowEl) {
  var details = rowEl.querySelector ? rowEl.querySelector(".reasoning-block") : null;
  if (details) {
    if (!details.open) {
      details.open = true; // 真实 DOM：open 属性随属性反射；测试桩读该属性
      if (details.setAttribute) { details.setAttribute("open", ""); }
    }
    markAutoExpanded(rowEl);
    return;
  }
  var output = rowEl.querySelector ? rowEl.querySelector(".tool-output") : null;
  if (!output) { return; }
  var labelEl = rowEl.querySelector(".tool-toggle");
  if (labelEl && labelEl.classList && labelEl.classList.contains("tool-toggle-off")) { return; }
  if (!output.classList.contains("tool-expanded")) { setToolOutputExpanded(rowEl, true); }
  markAutoExpanded(rowEl);
}

// 折叠单块：只回收「自动展开且用户没接管」的块；用户手动展开的保持展开。
function autoCollapseRow(rowEl) {
  if (!rowEl.getAttribute) { return; }
  if (rowEl.getAttribute(USER_EXPANDED_ATTR)) {
    clearRowAttr(rowEl, AUTO_EXPANDED_ATTR);
    return;
  }
  if (!rowEl.getAttribute(AUTO_EXPANDED_ATTR)) { return; }
  clearRowAttr(rowEl, AUTO_EXPANDED_ATTR);
  var details = rowEl.querySelector ? rowEl.querySelector(".reasoning-block") : null;
  if (details) {
    if (details.open) {
      details.open = false;
      if (details.removeAttribute) { details.removeAttribute("open"); }
    }
    return;
  }
  var output = rowEl.querySelector ? rowEl.querySelector(".tool-output") : null;
  if (output && output.classList.contains("tool-expanded")) { setToolOutputExpanded(rowEl, false); }
}

// 活跃回合刷新：最后一块（推理 / 工具）总是展开；被更新的自动展开块折回默认态。
// 仅由活跃回合的刷新路径调用（refreshScreen 的 expandLiveTail 选项），静态/历史
// 刷新不受影响。
export function expandLiveTailBlocks() {
  var rows = liveTurnRows();
  if (!rows.length) { return; }
  var lastReasoning = null;
  var lastTool = null;
  for (var i = 0; i < rows.length; i++) {
    var role = rowRole(rows[i]);
    if (role === "reasoning") { lastReasoning = rows[i]; }
    else if (role === "tool") { lastTool = rows[i]; }
  }
  for (var j = 0; j < rows.length; j++) {
    if (rows[j] === lastReasoning || rows[j] === lastTool) { continue; }
    autoCollapseRow(rows[j]);
  }
  if (lastReasoning) { autoExpandRow(lastReasoning); }
  if (lastTool) { autoExpandRow(lastTool); }
}

// 回合结束：本回合内自动展开的块折回默认折叠态（用户手动展开的不动）。
export function collapseLiveTailBlocks() {
  var rows = liveTurnRows();
  for (var i = 0; i < rows.length; i++) { autoCollapseRow(rows[i]); }
}

// 记录「用户手动展开了推理面板」：点击 summary 的原生切换发生在 click 默认动作
// 之后，延迟一拍读取切换后的状态（程序化 open 不经过本函数，不会被误记为用户）。
function noteReasoningUserToggle(detailsEl) {
  if (!detailsEl) { return; }
  setTimeout(function () {
    var rowEl = detailsEl.closest ? detailsEl.closest(".msg-row") : null;
    if (!rowEl || !rowEl.setAttribute) { return; }
    if (detailsEl.open) {
      setRowAttr(rowEl, USER_EXPANDED_ATTR, "1");
    } else {
      clearRowAttr(rowEl, USER_EXPANDED_ATTR);
      clearRowAttr(rowEl, AUTO_EXPANDED_ATTR);
    }
    rememberUserExpanded(rowEl, detailsEl.open);
  }, 0);
}

// ---- 服务端消息窗口渲染 ----

// 归一化服务端 message_window（缺字段/未分页时按「全量 = 一个窗口」处理）。
export function parseMessageWindow(win, fallbackLen) {
  var len = fallbackLen || 0;
  var out = { start: 0, end: len, total: len, hasMore: false };
  if (!win) { return out; }
  if (typeof win.total === "number" && win.total >= 0) { out.total = win.total; }
  if (typeof win.start === "number" && win.start >= 0) { out.start = win.start; }
  // end 缺失/非法时按「窗口长度 = 本次返回的消息条数」推算，避免 end < start 的空窗口。
  out.end = (typeof win.end === "number" && win.end >= out.start) ? win.end : (out.start + len);
  out.hasMore = (typeof win.has_more === "boolean") ? win.has_more : (out.start > 0);
  return out;
}

// 是否需要整体重建：首次渲染 / 窗口左移 / 窗口收缩（会话切换、上下文压缩、
// 分支回退）/ 新窗口与已渲染区间断开（中间消息缺失，增量会留下空洞）。
// 其余情况只替换尾部（增量 append），避免整块 DOM 重建。
export function shouldRebuildForWindow(prevStart, prevEnd, nextStart, nextEnd) {
  if (prevEnd <= prevStart) { return true; }
  if (nextStart < prevStart) { return true; }
  if (nextEnd < prevEnd) { return true; }
  if (nextStart > prevEnd) { return true; }
  return false;
}

// 服务端消息 → 行 HTML；startIdx 为窗口起始绝对索引（写入 data-msg-index）。
export function serverMessagesHtml(messages, startIdx) {
  var html = "";
  (messages || []).forEach(function (m, i) {
    var role = m.role || "assistant";
    var content = (m.content || "").replace(/\s+$/, "");
    html += chatMsgRowHtml(role, content, false, (startIdx || 0) + i);
  });
  return html;
}

// HTML 字符串 → DocumentFragment（insertBefore 需要节点，不能直接插字符串）。
function htmlToFragment(html) {
  var holder = document.createElement("div");
  holder.innerHTML = html;
  var frag = document.createDocumentFragment();
  while (holder.firstChild) { frag.appendChild(holder.firstChild); }
  return frag;
}

// 第一条 pending 气泡：服务端行必须插在它之前（保持「历史 → 最新 → 待确认」）。
function firstPendingRow() {
  if (!screenEl || !screenEl.querySelector) { return null; }
  return screenEl.querySelector(".msg-row.msg-pending");
}

// 移除绝对索引 >= startIdx 的服务端行（增量尾部替换；pending 行无索引不受影响）。
function removeServerRowsFrom(startIdx) {
  if (!screenEl || !screenEl.querySelectorAll) { return; }
  var rows = screenEl.querySelectorAll("[data-msg-index]");
  rows.forEach(function (el) {
    var idx = parseInt(el.getAttribute("data-msg-index"), 10);
    if (!isNaN(idx) && idx >= startIdx) { el.remove(); }
  });
}

// ---- 权威窗口对账（去重 / 排序）------------------------------------------
//
// 会话区有两条写入来源：服务端权威窗口（/web/api/screen）与本地兜底行
// （流式气泡落行、乐观回显）。两条来源没有共享游标，只靠"后到覆盖"必然产生
// 重复行与顺序漂移（实测：同一段助手文本渲染两行、各自带一个 ⧉ 复制按钮；
// 已发送的 user 气泡被钉在列表末尾）。这里把"对账"收敛到唯一入口：
//   dropLocalStreamRowsCoveredByWindow  本地兜底行被权威内容覆盖 → 移除
//   suppressRowsCoveredByLiveStream     流式期间权威尾部行让位给实时气泡
//   orderConversationRows               服务端行按绝对索引升序、本地行留末尾

// 正文归一化：只用于同一内容的跨来源比对（服务端 transcript ↔ 本地累积）。
// 行尾空白 / CRLF 差异不构成"两条消息"。
function normalizeMessageText(text) {
  return String(text == null ? "" : text)
    .replace(/\r\n?/g, "\n")
    .replace(/[ \t]+$/gm, "")
    .trim();
}

// 行角色：从 msg-<role> 类名读取（行内没有独立的 data-role）。
// 注意类名里还有 msg-row / msg-pending，必须排除，否则每行都会被判成 "row"。
function rowRole(rowEl) {
  var cls = (rowEl && rowEl.getAttribute) ? String(rowEl.getAttribute("class") || "") : "";
  var parts = cls.split(/\s+/);
  for (var i = 0; i < parts.length; i++) {
    var m = /^msg-([a-z][a-z-]*)$/.exec(parts[i]);
    if (m && m[1] !== "row" && m[1] !== "pending") { return m[1]; }
  }
  return "assistant";
}

// 本地流式兜底行被权威窗口覆盖时移除：
//   ① 精确覆盖：窗口里有同角色 + 归一化文本相同的消息（多重集计数，一一消费）；
//   ② 前缀覆盖（仅每个角色的最后一条兜底行）：窗口里的同角色消息以它开头
//      —— 断线/丢帧导致本地只攒了一部分，权威版本更完整，本地行必须让位。
// 过滤激活时窗口是"匹配子集"而非权威全集，跳过对账以免误删。
function dropLocalStreamRowsCoveredByWindow(messages) {
  if (!screenEl || !screenEl.querySelectorAll || isFilterActive()) { return; }
  var bundles = {};
  (messages || []).forEach(function (m) {
    var key = String(m.role || "assistant") + "\u0000" + normalizeMessageText(m.content);
    bundles[key] = (bundles[key] || 0) + 1;
  });
  var leftover = [];
  screenEl.querySelectorAll('[data-msg-local="stream"]').forEach(function (row) {
    var key = rowRole(row) + "\u0000" + normalizeMessageText(domMessageText(row));
    if (bundles[key] > 0) {
      bundles[key] -= 1;
      row.remove();
      return;
    }
    leftover.push(row);
  });
  // 前缀覆盖只作用于每个角色的最后一条本地兜底行，避免误伤更早的历史兜底。
  var lastByRole = {};
  leftover.forEach(function (row) { lastByRole[rowRole(row)] = row; });
  Object.keys(lastByRole).forEach(function (role) {
    var row = lastByRole[role];
    var text = normalizeMessageText(domMessageText(row));
    if (text.length < 4) { return; }
    var covered = (messages || []).some(function (m) {
      if (String(m.role || "assistant") !== role) { return false; }
      var full = normalizeMessageText(m.content);
      return full.length > text.length && full.indexOf(text) === 0;
    });
    if (covered) { row.remove(); }
  });
}

// 流式期间：权威窗口里"与实时气泡同源"的尾部行让位给气泡，保证同一段内容
// 只由一个承载者渲染（回合结束后 finishStream 收掉气泡，refreshScreen 再由
// 权威行接管）。steer 可能在流式正文后插入 user，之前的行只对明确仍在
// 流式更新的消息做去重，避免误删内容相同的历史回复。
function suppressRowsCoveredByLiveStream(messages, w) {
  if (!screenEl || !screenEl.querySelectorAll || !w) { return; }
  var live = getLiveStreamState();
  if (!live || !live.active) { return; }
  var liveText = normalizeMessageText(live.text);
  var liveReasoning = normalizeMessageText(live.reasoning);
  var lastUserIndex = -1;
  (messages || []).forEach(function (m, i) {
    if ((m.role || "") === "user") { lastUserIndex = i; }
  });
  screenEl.querySelectorAll("[data-msg-index]").forEach(function (row) {
    var idx = parseInt(row.getAttribute("data-msg-index"), 10);
    if (isNaN(idx)) { return; }
    var rel = idx - w.start;
    var streaming = messages[rel] && messages[rel].streaming;
    if (rel <= lastUserIndex && !streaming) { return; }
    var role = rowRole(row);
    var accumulated = role === "reasoning" ? liveReasoning : (role === "assistant" ? liveText : "");
    if (!accumulated) { return; }
    var text = normalizeMessageText(domMessageText(row));
    // /screen 与 SSE 并行：仅明确仍在更新的行允许快照领先气泡。
    if (text && (accumulated.indexOf(text) === 0 || (streaming && text.indexOf(accumulated) === 0))) {
      row.remove();
    }
  });
}

// 服务端行按绝对索引升序排列，本地行（兜底/乐观回显）保持原本相对顺序并留在末尾。
// 增量插入只保证"新窗口整体插在 pending 之前"，窗口重叠/本地行夹在中间时仍可能
// 顺序漂移；这里做一次幂等的收敛（已有序时零操作）。
function orderConversationRows() {
  if (!screenEl || !screenEl.querySelectorAll || !screenEl.insertBefore) { return; }
  var rows = screenEl.querySelectorAll(".msg-row");
  if (rows.length < 2) { return; }
  var indexed = [];
  var locals = [];
  rows.forEach(function (row) {
    if (row.getAttribute("data-msg-index") != null) { indexed.push(row); } else { locals.push(row); }
  });
  indexed.sort(function (a, b) {
    return parseInt(a.getAttribute("data-msg-index"), 10) - parseInt(b.getAttribute("data-msg-index"), 10);
  });
  var ordered = indexed.concat(locals);
  var same = ordered.every(function (row, i) { return row === rows[i]; });
  if (same) { return; }
  var anchor = rows[0];
  var frag = document.createDocumentFragment();
  ordered.forEach(function (row) { frag.appendChild(row); });
  screenEl.insertBefore(frag, anchor);
}

// 待确认回显的文本匹配：服务端可能对内容做规范化（命令展开、附加前缀），
// 精确相等之外允许"一方以另一方开头 / 服务端文本包含本地文本"的宽松判定。
function pendingTextMatches(serverText, pendingText) {
  var server = normalizeMessageText(serverText);
  var pending = normalizeMessageText(pendingText);
  if (!server || !pending) { return false; }
  if (server === pending) { return true; }
  if (server.indexOf(pending) === 0 || pending.indexOf(server) === 0) { return true; }
  return pending.length >= 4 && server.indexOf(pending) >= 0;
}

// 未确认的本地 prompt → pending 气泡。释放条件（按优先级）：
//   ① 窗口里存在绝对索引 >= 发送基线、且文本匹配的 user 消息（服务端已落库）；
//   ② FIFO 兜底：窗口里出现"发送基线之后的新 user 行"而文本不匹配（服务端做了
//      规范化/改写）—— 服务端是权威，最早的待确认回显让位，绝不允许它一直钉在
//      列表末尾（历史顺序错乱的直接来源）。
// 过滤把「用户消息」排除在外时不渲染本地乐观回显（队列保留，清过滤后重现）。
function latestServerUserAnchor() {
  var anchor = { index: -1, text: "", hasOutcomeAfter: false };
  if (!screenEl || !screenEl.querySelectorAll) { return anchor; }
  screenEl.querySelectorAll("[data-msg-index]").forEach(function (row) {
    var index = parseInt(row.getAttribute("data-msg-index"), 10);
    if (isNaN(index) || rowRole(row) !== "user") { return; }
    // 不依赖 DOM 顺序：窗口对账后虽然已排序，但发送瞬间仍可能处于
    // orderConversationRows 之前的中间态。取最大绝对索引作为锚点。
    if (index >= anchor.index) {
      anchor.index = index;
      anchor.text = domMessageText(row);
    }
  });
  if (anchor.index < 0) { return anchor; }
  screenEl.querySelectorAll("[data-msg-index]").forEach(function (row) {
    var index = parseInt(row.getAttribute("data-msg-index"), 10);
    if (isNaN(index) || index <= anchor.index) { return; }
    // system 只是会话/回合边界，不代表上一轮已经产出结果；assistant /
    // reasoning / tool 等才是"该 user 回合已完成"的证据。
    if (rowRole(row) !== "system") { anchor.hasOutcomeAfter = true; }
  });
  return anchor;
}

// pending 的发送基线不能取 serverMessageTotal：全新会话首帧可能只有一条
// canonical system/environment 消息（total=1），而首条 user 在 live Scene
// 接管后落在绝对索引 0。旧的 `index >= total` 会永远不成立，pending 与权威
// user 行同时留在 DOM，用户看到首条 prompt 重复。
//
// 正确锚点是最新一条服务端 user：正常新回合取 index+1；上一轮 user 尚无
// assistant/reasoning/tool 结果且文本相同（失败后重试）时取 index 本身，
// 让重试复用同一条待完成回合的权威行。
function pendingPromptBaseline(text) {
  var anchor = latestServerUserAnchor();
  if (anchor.index < 0) { return 0; }
  if (!anchor.hasOutcomeAfter && pendingTextMatches(anchor.text, text)) {
    return anchor.index;
  }
  return anchor.index + 1;
}

function renderPendingPrompts(messages, w) {
  if (!screenEl) { return; }
  var startIdx = (w && typeof w.start === "number") ? w.start : 0;
  var userRows = [];
  (messages || []).forEach(function (m, i) {
    if ((m.role || "") === "user") {
      userRows.push({ index: startIdx + i, text: m.content || "" });
    }
  });
  var used = {};
  var remaining = [];
  localPendingPrompts.forEach(function (entry) {
    var text = (entry && typeof entry === "object") ? entry.text : entry;
    var baseline = (entry && typeof entry === "object" && typeof entry.baseline === "number") ? entry.baseline : 0;
    var matched = -1;
    for (var i = 0; i < userRows.length; i++) {
      if (used[i] || userRows[i].index < baseline) { continue; }
      if (pendingTextMatches(userRows[i].text, text)) { matched = i; break; }
    }
    if (matched < 0) {
      for (var j = 0; j < userRows.length; j++) {
        if (used[j] || userRows[j].index < baseline) { continue; }
        if (pendingTextMatches(userRows[j].text, text)) { continue; } // 已被别的 entry 认领
        matched = j;
        break;
      }
    }
    if (matched >= 0) { used[matched] = true; return; }
    remaining.push({ text: text, baseline: baseline });
  });
  localPendingPrompts = remaining;
  var stale = screenEl.querySelectorAll(".msg-row.msg-pending");
  stale.forEach(function (el) { el.remove(); });
  if (!localPendingPrompts.length) { return; }
  if (!filterAllowsRole("user")) { return; }
  // 首条消息时先清除占位符 "(empty)"，避免气泡混在占位文本后。
  if (screenEl.textContent === "(empty)" && !screenEl.querySelector(".msg-row")) {
    screenEl.innerHTML = "";
  }
  localPendingPrompts.forEach(function (entry) {
    screenEl.insertAdjacentHTML("beforeend", chatMsgRowHtml("user", entry.text, true, undefined, "pending"));
  });
}

// 本地兜底行（流式气泡落行）插入到 pending 回显之前：回合输出属于历史，
// 待确认的输入永远在列表末尾。
export function appendLocalConversationRow(role, content, localKind) {
  if (!screenEl || !content) { return; }
  if (screenEl.textContent === "(empty)" && !screenEl.querySelector(".msg-row")) {
    screenEl.innerHTML = "";
  }
  // 先追加再前移到 pending 之前：只需 insertAdjacentHTML + insertBefore 两个
  // DOM 能力（与既有工具行/回显路径一致），不引入 DocumentFragment 依赖。
  screenEl.insertAdjacentHTML("beforeend", chatMsgRowHtml(role, content, false, undefined, localKind || "stream"));
  var rows = screenEl.querySelectorAll(".msg-row");
  var newRow = rows.length ? rows[rows.length - 1] : null;
  var pendingRow = firstPendingRow();
  if (newRow && pendingRow && newRow !== pendingRow) {
    screenEl.insertBefore(newRow, pendingRow);
  }
}

// 替换同角色的本地行（迟到终稿收敛用，见 stream.js::convergeFinishedStreamText）：
// 先移除旧的本地承载行再按既有顺序规则插入新行，保证同一段内容只有一个本地
// 承载者。随后 refreshScreen 的权威窗口对账会按内容覆盖判定决定去留。
export function replaceLocalConversationRow(role, content, localKind) {
  if (!screenEl || !content) { return; }
  var kind = localKind || "stream";
  var stale = screenEl.querySelectorAll('[data-msg-local="' + kind + '"]');
  stale.forEach(function (el) {
    if (rowRole(el) === role) { el.remove(); }
  });
  appendLocalConversationRow(role, content, kind);
}

// 供 stream.js 记录基线：本地兜底行 / 乐观回显生成时的服务端窗口右边界。
export function getServerWindowState() {
  return { start: loadedStart, end: loadedEnd, total: serverMessageTotal };
}

// 重置窗口状态（会话切换 / 回退到纯文本快照时）。
function resetConversationWindow() {
  loadedStart = 0;
  loadedEnd = 0;
  serverMessageTotal = 0;
  olderExhausted = true;
  loadingOlder = false;
  syncOlderHint();
}

// 空对话区占位文案：过滤激活时说清是「没有匹配」而不是「没有消息」。
function emptyScreenText() {
  return isFilterActive() ? "没有匹配的消息（已过滤）" : "(empty)";
}

// 过滤条件变化（msg-filter.js 回调）：必须整块重建对话区 —— 过滤改变了索引
// 语义（同一 index 指向不同消息），走增量尾部替换会把未过滤的旧行留在列表里；
// 同时作废在途的更早消息分页请求（游标属于旧条件），并按新条件重取最新一页。
function onFilterChange() {
  filterGen++;
  screenReqSeq++;
  resetConversationWindow();
  userScrolledAway = false; // 新结果集从最新处开始
  // keepStream：过滤切换不该掐掉正在显示的流式气泡（它由流式路径自行维护）。
  refreshScreen(false, { keepStream: isStreamActive() });
}

// 应用服务端窗口：需要时整体重建，否则只替换尾部新增/变更部分。
function applyServerWindow(messages, win) {
  if (!screenEl) { return; }
  var w = parseMessageWindow(win, (messages || []).length);
  // 过滤激活时 message_window.total 是「匹配条数」，unfiltered_total 是过滤前
  // 总数（见后端 buildChatWebScreenSnapshotForFilter）；未过滤时两者一致。
  var unfilteredTotal = (win && typeof win.unfiltered_total === "number") ? win.unfiltered_total : w.total;
  updateFilterMatchInfo(w.total, unfilteredTotal);
  if (shouldRebuildForWindow(loadedStart, loadedEnd, w.start, w.end)) {
    screenEl.innerHTML = serverMessagesHtml(messages, w.start) || emptyScreenText();
    loadedStart = w.start;
    loadedEnd = w.end;
  } else {
    // 增量尾部替换：窗口右移时保留已渲染的更早部分（用户上滚加载过的内容
    // 不能因实时刷新丢失），因此渲染范围取并集 —— 否则游标前移后再上滚会
    // 把已存在的旧消息重复插入。
    removeServerRowsFrom(w.start);
    screenEl.insertBefore(htmlToFragment(serverMessagesHtml(messages, w.start)), firstPendingRow());
    loadedStart = Math.min(loadedStart, w.start);
    loadedEnd = Math.max(loadedEnd, w.end);
  }
  serverMessageTotal = w.total;
  olderExhausted = loadedStart <= 0;
  syncOlderHint();
  // 权威窗口落地后的统一对账（顺序 + 去重）：
  //   ① 本地流式兜底行被窗口内容覆盖 → 移除（否则与权威行各渲染一次）；
  //   ② 流式期间的权威尾部行让位给实时气泡（同一段内容只由一个承载者渲染）；
  //   ③ 服务端行按绝对索引升序、本地行留末尾；
  //   ④ 待确认回显按发送基线 + 文本匹配释放，不再永久钉在列表末尾。
  dropLocalStreamRowsCoveredByWindow(messages);
  suppressRowsCoveredByLiveStream(messages, w);
  orderConversationRows();
  renderPendingPrompts(messages, w);
  refreshToolOutputToggles();
  // 窗口重建会丢掉行上的用户展开标记：按索引账本恢复（自动折叠只回收自动
  // 展开的块，用户点开的内容不因刷新折回）。
  restoreUserExpandedRows();
}

// 过滤下 0 命中：服务端返回空 messages（text 随之为空），显式给出「没有匹配」
// 并同步计数，而不是把对话区清成空白。
function applyFilterEmptyResult(win) {
  var w = parseMessageWindow(win, 0);
  var unfilteredTotal = (win && typeof win.unfiltered_total === "number") ? win.unfiltered_total : w.total;
  updateFilterMatchInfo(w.total, unfilteredTotal);
  if (screenEl) { screenEl.textContent = emptyScreenText(); }
  resetConversationWindow();
}

// 顶部提示行：请求进行中显示「加载更早消息…」；空闲但仍存在更早消息时提示
// 「上滚加载更早消息」（否则用户不知道上方还有历史）；已到最早一条时移除。
function updateOlderHint(mode) { // mode: "loading" | "idle" | "none"
  if (!screenEl || !screenEl.insertBefore) { return; }
  if (mode === "none") {
    if (convLoadOlderEl && convLoadOlderEl.parentNode) {
      convLoadOlderEl.parentNode.removeChild(convLoadOlderEl);
    }
    return;
  }
  if (!convLoadOlderEl) {
    convLoadOlderEl = document.createElement("div");
    convLoadOlderEl.className = "conv-load-older";
  }
  convLoadOlderEl.textContent = (mode === "loading") ? "加载更早消息…" : "↑ 上滚加载更早消息";
  if (!convLoadOlderEl.parentNode) {
    screenEl.insertBefore(convLoadOlderEl, screenEl.firstChild);
  }
}

// 依据窗口状态刷新顶部提示行（每次窗口变化后调用）。
function syncOlderHint() {
  if (loadingOlder) { updateOlderHint("loading"); }
  else if (!olderExhausted && loadedStart > 0) { updateOlderHint("idle"); }
  else { updateOlderHint("none"); }
}

// 更早一页插到窗口前部（指示行之后、已有服务端/pending 行之前）。
function insertOlderRows(messages, startIdx) {
  if (!screenEl) { return; }
  var anchor = null;
  if (screenEl.querySelector) {
    anchor = screenEl.querySelector("[data-msg-index]") || firstPendingRow();
  }
  if (!anchor && screenEl.textContent === "(empty)") { screenEl.innerHTML = ""; }
  screenEl.insertBefore(htmlToFragment(serverMessagesHtml(messages, startIdx)), anchor);
}

// 上滚加载更早一页：以 loadedStart 为游标（msg_before），返回后前插并补偿
// scrollTop（插入前后 scrollHeight 差值），保持用户当前阅读位置不跳动。
export function loadOlderMessages() {
  if (!screenEl || loadingOlder || olderExhausted || loadedStart <= 0) { return; }
  loadingOlder = true;
  syncOlderHint();
  var cursor = loadedStart;
  var gen = filterGen; // 过滤条件代次：返回时若已变化，本页作废（游标属于旧条件）
  var url = "/web/api/screen?format=json&msg_limit=" + MSG_OLDER_PAGE_LIMIT +
    "&msg_before=" + cursor + filterQueryString();
  // 带超时（util.js::apiFetch）：连接池被常驻流占满时，上滚分页请求会永久排队，
  // 表现为「一直转圈、没有新内容也没有错误」。
  apiFetch(url, { cache: "no-store" })
    .then(function (res) { return res.ok ? res.json() : null; })
    .then(function (data) {
      if (gen !== filterGen) { loadingOlder = false; return; }
      loadingOlder = false;
      if (!data || !data.available || !Array.isArray(data.messages) || !data.messages.length) {
        olderExhausted = true; // 无更早内容（会话被压缩/清空）：停止继续请求
        syncOlderHint();
        return;
      }
      var w = parseMessageWindow(data.message_window, data.messages.length);
      // 只接受「严格更早、且与已渲染区间相邻」的一页：
      //   w.start >= cursor → 没有更早内容（游标未前进）
      //   w.end !== cursor  → 与已渲染区间重叠（会重复）或断开（会话被压缩/重写）
      // 异常情况一律停止继续上滚，交给下一次 refreshScreen 整体重建。
      if (w.start >= cursor || w.end !== cursor) {
        olderExhausted = true;
        syncOlderHint();
        return;
      }
      var prevTop = conversationEl ? conversationEl.scrollTop : 0;
      var prevHeight = conversationEl ? conversationEl.scrollHeight : 0;
      insertOlderRows(data.messages, w.start);
      loadedStart = w.start;
      if (w.total > 0) { serverMessageTotal = w.total; }
      olderExhausted = w.start <= 0;
      syncOlderHint();
      if (conversationEl) {
        // 前插内容把下方内容整体下移：补偿等量 scrollTop，视野停留在原处。
        conversationEl.scrollTop = prevTop + (conversationEl.scrollHeight - prevHeight);
      }
      refreshToolOutputToggles();
      updateScrollBtn();
      maybeFillViewport(); // 一页仍不足一屏时继续向上取
    })
    .catch(function (err) {
      loadingOlder = false;
      syncOlderHint();
      console.error("older messages fetch failed:", err);
    });
}

// 上滚接近顶部（阈值内）时自动加载更早消息。
function maybeLoadOlderOnScroll() {
  if (!conversationEl) { return; }
  if (conversationEl.scrollTop > SCROLL_LOAD_THRESHOLD) { return; }
  loadOlderMessages();
}

// 窗口内容不足一屏时（无滚动条，用户无法上滚触发加载）继续向上取，
// 直到填满视口或取完最早一条。
function maybeFillViewport() {
  if (!conversationEl || loadingOlder || olderExhausted || loadedStart <= 0) { return; }
  if (conversationEl.scrollHeight <= conversationEl.clientHeight + 8) {
    loadOlderMessages();
  }
}

// ---- 消息复制（整会话 / 单条）----

// 单条消息的正文容器（按角色优先级）：推理 → .reasoning-content；工具 →
// .tool-output（排除抬头 toggle 控件文字）；assistant → .msg-text（原文，
// 切到 md 后 .msg-md 里的代码块「复制」按钮文字不得混进复制结果）；
// 其余 → .msg-body。抬头行（.msg-head）在正文容器之外，角色标签与复制图标
// 天然不入正文，因此单条复制与会话复制共用同一套提取规则。
function messageBodyEl(rowEl) {
  if (!rowEl || !rowEl.querySelector) { return null; }
  return rowEl.querySelector(".reasoning-content")
    || rowEl.querySelector(".tool-output")
    || rowEl.querySelector(".msg-text")
    || rowEl.querySelector(".msg-body");
}

// 单条消息正文文本（单条复制按钮用）：只取本条消息自己的正文容器，
// 不含角色标签、控件文字与相邻消息。推理不加 "[推理] " 前缀——那是
// 整会话复制的语义标注，单条复制保持原文。
export function domMessageText(rowEl) {
  var el = messageBodyEl(rowEl);
  return el ? (el.textContent || "") : "";
}

// 已渲染行 → 文本（按 DOM 顺序 = 对话时序）：整会话复制用。
// 推理内容加 [推理] 前缀保留语义，其余按各自正文容器收集。
function domConversationText() {
  var rows = screenEl.querySelectorAll(".msg-row");
  if (!rows.length) { return screenEl.textContent || ""; }
  var parts = [];
  rows.forEach(function (row) {
    var el = messageBodyEl(row);
    if (!el) { return; }
    var text = el.textContent || "";
    parts.push(row.querySelector(".reasoning-content") ? "[推理] " + text : text);
  });
  return parts.join("\n\n");
}

// 本地窗口是否只覆盖会话的一部分（长会话首屏 / 未一直上滚到最早一条）。
function isWindowPartial() {
  if (loadedStart > 0) { return true; }
  return serverMessageTotal > 0 && loadedEnd < serverMessageTotal;
}

// 复制用文本：窗口完整时按 DOM 收集（保留 [推理] 前缀等既有格式）；
// 窗口只覆盖一部分时改取服务端完整 transcript（不传窗口参数 = 全量），
// 否则「复制」在长会话下只会复制到已加载的一页。取回前仍以 DOM 文本兜底。
function copyConversationText(done) {
  if (!isWindowPartial()) { done(domConversationText()); return; }
  // 过滤激活时同样带上条件：复制的是「当前看到的消息集合」，不是未过滤全量。
  // msg_limit=all 显式请求完整 transcript（服务端缺省已按
  // chatWebMessageWindowDefaultLimit 截断，见 HandleChatWebAPIScreen）；
  // 全量响应可能很大，超时放宽到 60s。
  apiFetch("/web/api/screen?format=json&msg_limit=all" + filterQueryString(), { cache: "no-store" }, 60000)
    .then(function (res) { return res.ok ? res.json() : null; })
    .then(function (data) {
      var full = (data && typeof data.text === "string") ? data.text : "";
      done(full || domConversationText());
    })
    .catch(function () { done(domConversationText()); });
}

// 写剪贴板 + toast 反馈；okMessage 省略时用会话复制的提示语。
// 整会话复制、单条消息复制与流式气泡复制（stream.js）共用。
export function copyTextToClipboard(text, okMessage) {
  if (!text) { showToast("没有可复制的内容", "error"); return; }
  if (!navigator.clipboard) { showToast("复制失败", "error"); return; }
  navigator.clipboard.writeText(text).then(function () {
    showToast(okMessage || "会话内容已复制", "ok");
  }).catch(function () {
    showToast("复制失败", "error");
  });
}

// 整会话复制：窗口占位符 / 空文本静默忽略，不弹错误提示。
function writeClipboardText(text) {
  if (!text || text === "(empty)") { return; }
  copyTextToClipboard(text);
}

// 单条消息复制（事件委托入口）：按钮 → 所属消息行 → 该行正文。
// 复制成功后图标短暂变 ✓（与代码块复制按钮同款反馈）；空内容只弹 toast。
function copyRowMessage(btnEl) {
  var rowEl = (btnEl && btnEl.closest) ? btnEl.closest(".msg-row") : null;
  var text = domMessageText(rowEl);
  if (!text) { showToast("没有可复制的内容", "error"); return; }
  copyTextToClipboard(text, "本条消息已复制");
  if (btnEl.classList) {
    var old = btnEl.textContent;
    btnEl.textContent = "✓";
    setTimeout(function () { btnEl.textContent = old; }, 1200);
  }
}

// 立即追加一条本地 user pending 气泡（乐观回显，不等服务端回合）。
function appendPendingUserPrompt(text) {
  if (!text) { return; }
  // 发送基线 = 最新一条服务端 user 的绝对索引（见 pendingPromptBaseline）：
  // 只有索引 >= 基线的 user 行才可能是这条 prompt 的落地结果，避免误把历史
  // 里的同文本消息当成确认；同时不受首帧 system-only 消息抬高 total 的影响。
  localPendingPrompts.push({ text: text, baseline: pendingPromptBaseline(text) });
  // 过滤排除用户消息时不追加乐观回显（与 renderPendingPrompts 同口径）。
  if (screenEl && filterAllowsRole("user")) {
    // 首个消息时先清除占位符 "(empty)"，避免气泡混在占位文本后。
    if (screenEl.textContent === "(empty)" && !screenEl.querySelector(".msg-row")) {
      screenEl.innerHTML = "";
    }
    screenEl.insertAdjacentHTML("beforeend", chatMsgRowHtml("user", text, true, undefined, "pending"));
  }
  scrollToBottom(true);
}

// 发送失败时移除本地 pending 气泡（释放乐观回显）。
export function dropPendingUserPrompt(text) {
  if (!text) { return; }
  localPendingPrompts = localPendingPrompts.filter(function (entry) {
    return (entry && typeof entry === "object") ? entry.text !== text : entry !== text;
  });
  if (screenEl) {
    var pendingRows = screenEl.querySelectorAll(".msg-row.msg-pending");
    pendingRows.forEach(function (el) {
      var bodyEl = el.querySelector(".msg-body");
      if (bodyEl && bodyEl.textContent.trim() === text) {
        el.remove();
      }
    });
  }
}

// refreshScreen 以服务端权威快照重建对话区。options.keepStream=true 用于
// 流式进行中的节流刷新（见 sse.js 的 tool_end）：只更新对话区，不隐藏
// 正在显示的流式气泡（hideStreamMessage 会终止实时渲染视图）。
// 返回本次快照请求的 Promise：启动序列据此把「会话列表」排在当前会话信息之后
// 再异步拉起（见 app.js 的启动加载次序与 sessions.js 的 hold/releaseSessionsLoad）。
export function refreshScreen(forceClear, options) {
  var keepStream = !!(options && options.keepStream);
  // 活跃回合：窗口落地后把最后一块推理/工具展开、被更新的自动展开块折回
  // （见 expandLiveTailBlocks）；回合结束的收尾刷新用 collapseLiveTail 把
  // 本回合自动展开的块折叠回默认态（用户手动展开的不动）。
  var expandLiveTail = !!(options && options.expandLiveTail);
  var collapseLiveTail = !!(options && options.collapseLiveTail);
  // 会话切换/新建（forceClear）：旧会话的用户展开意图不带进新会话。
  if (forceClear) { clearUserExpandedLedger(); }
  var seq = ++screenReqSeq;
  // 只取最新一页（msg_limit）；更早的消息由上滚懒加载（loadOlderMessages）。
  // 过滤条件（roles/q）交给服务端：前端只持有最新一页，客户端过滤会漏掉未加载
  // 的更早消息，也拿不到「匹配 N / 共 M 条」的准确计数（= 搜索结果分页语义）。
  // 带超时（util.js::apiFetch）：这是页面最高频的请求（秒级刷新 + 每个事件触发的
  // 节流刷新）。连接池被占满时它会永久排队，页面就停在旧快照上且没有任何提示；
  // 超时后计入降级状态，sse.js 显示横幅并转入轮询重试（§4.7）。
  return apiFetch("/web/api/screen?format=json&msg_limit=" + MSG_WINDOW_LIMIT + filterQueryString(), { cache: "no-store" })
    .then(function (res) { return res.ok ? res.json() : null; })
    .then(function (data) {
      if (seq !== screenReqSeq) { return; } // 过期响应（会话已切换/已有更新请求）丢弃
      // 任务列表回放通道（js/todos.js）：screen 快照自带会话级 todo_snapshot，
      // 刷新页面 / 会话切换后据此恢复面板；无字段或已有实时快照时不覆盖。
      applyTodoReplay(data && data.todo_snapshot);
      loadRuntimeMeta(); // 会话切换/命令执行后同步 provider/model/reasoning 权威值
      if (!data || !data.available) {
        // 无可用屏幕快照（无 surface / 空帧）：保留 screenEl 已有内容
        // （finishStream 已写入流式累积文本），不覆盖为 "(empty)"。
        // 会话切换（新建/恢复）后旧会话内容不应残留：forceClear 时清空。
        if (forceClear) {
          screenEl.textContent = "";
          resetConversationWindow();
          userScrolledAway = false; // 新会话：从最新处开始
          hideStreamMessage();
        }
        scrollToBottom(forceClear);
        updateWelcome();
        return;
      }
      // 结构化消息可用（推荐路径）：角色气泡渲染；否则回退纯文本快照。
      if (Array.isArray(data.messages) && data.messages.length > 0) {
        applyServerWindow(data.messages, data.message_window);
      } else if (isFilterActive()) {
        applyFilterEmptyResult(data.message_window);
      } else {
        screenEl.textContent = data.text || "";
        resetConversationWindow();
      }
      // 放在窗口对账（含 refreshToolOutputToggles 的溢出测量）之后：先让控件
      // 判定生效，再展开/折叠，避免刚展开就被折叠态覆盖。
      if (collapseLiveTail) { collapseLiveTailBlocks(); }
      else if (expandLiveTail) { expandLiveTailBlocks(); }
      if (!keepStream) {
        hideStreamMessage();
      }
      // 尊重用户滚动位置：若用户上滚阅读历史，不强制拉底（G3）；
      // 会话切换（forceClear）后强制回到最新。
      scrollToBottom(forceClear);
      updateWelcome();
      maybeFillViewport(); // 窗口不足一屏时继续向上补，直到可滚动或取完
    })
    .catch(function (err) {
      // 网络错误：保留现有内容，不覆盖。
      console.error("screen fetch failed:", err);
    });
}

function scrollToBottom(force) {
  // force=true 强制滚底；否则尊重用户滚动位置（上滚阅读历史时不打扰）。
  if (!force && userScrolledAway) { return; }
  var conv = document.getElementById("conversation");
  if (conv) { conv.scrollTop = conv.scrollHeight; }
}

// ---- textarea 自动增高 ----
export function autoGrow() {
  if (!promptEl) { return; }
  // 空输入不留内联高度，交回 CSS 的 min-height：占位提示在窄屏会折行，
  // 照 scrollHeight 记账会把空输入框撑成两行（发送后清空输入同样走这里）。
  if (!promptEl.value) {
    promptEl.style.height = "";
    updateScrollBtn();
    return;
  }
  promptEl.style.height = "auto";
  promptEl.style.height = Math.min(promptEl.scrollHeight, 160) + "px";
  updateScrollBtn();
}

// ---- 页面标题反映运行状态与当前会话 ----
// 组成：[状态前缀][<会话标题> · ]aicli micro web client[ · <工作区> · <节点短 id>]。
// 会话标题打头：多窗口并排时标签页先回答「这是哪个会话」，再看节点归属；
// 超长标题截断，避免把节点后缀挤出标签页可视区（悬停看全值仍是顶栏的职责）。
// 会话未就绪（sessions 未返回）或未选择时不加该段，标题退回产品名 + 节点后缀。
var TITLE_SESSION_MAX = 40;
export function updateTitle() {
  var prefix = "";
  if (uiState === "busy") { prefix = "● "; }
  else if (uiState === "posting") { prefix = "… "; }
  else if (uiState === "interrupting") { prefix = "… "; }
  else if (statusEl && statusEl.classList.contains("disconnected")) { prefix = "✗ "; }
  var label = currentSessionLabel();
  if (label.length > TITLE_SESSION_MAX) { label = label.slice(0, TITLE_SESSION_MAX - 1) + "…"; }
  var sessionPart = label ? label + " · " : "";
  // 节点后缀（P2 ⑤ / §7.3）：网格可用时拼「· <工作区> · <节点短 id>」，
  // 多窗口并排时能直接分辨窗口归属；网格关闭时 meshNodeSuffix() 为空串。
  document.title = prefix + sessionPart + "aicli micro web client" + meshNodeSuffix();
}

// ---- 欢迎页显示/隐藏 ----
function updateWelcome() {
  if (!welcomeEl) { return; }
  var screenText = (screenEl.textContent || "").trim();
  var show = !isStreamActive() && !isStreamEnded() &&
    (screenText === "" || screenText === "(empty)");
  welcomeEl.style.display = show ? "block" : "none";
  if (screenCopyBtn) {
    screenCopyBtn.style.display = (screenText && screenText !== "(empty)") ? "inline-block" : "none";
  }
}

// ---- 浮动回底按钮显示/隐藏 ----
function updateScrollBtn() {
  if (!scrollBottomBtn || !conversationEl) { return; }
  scrollBottomBtn.style.display = userScrolledAway ? "inline-block" : "none";
  positionScrollBtn();
}

// 锚定到信息流可视区右下角：以信息流下沿为基准反推它与 #tab-main 下沿的距离。
// 输入区 / 配置栏 / 动态状态条住在 #tab-main 底部的 composer 面板里（见 js/composer.js），
// 面板参与常规流、占住对话页底部，信息流（#conversation，flex:1 + overflow:auto）因此
// 天然止于面板上沿——按钮贴信息流下沿即可，不需要再按浮层重叠躲让。
// 面板折叠 / 展开 / 拖动 / 复位都会改变信息流高度：initChat 里的 ResizeObserver 观察了
// #conversation 与面板内的几个子块，尺寸一变就重算（这里只挪按钮自身，不改任何行的布局）。
function positionScrollBtn() {
  if (!scrollBottomBtn || !conversationEl) { return; }
  var panel = document.getElementById("tab-main");
  if (!panel) { return; }
  // 对话页签未激活时几何全为 0，跳过以免写入错误位置；切回后由 ResizeObserver
  // （#conversation 从 0 尺寸恢复）或下一次 updateScrollBtn 重新锚定。
  if (!panel.clientHeight) { return; }
  var streamBottom = (conversationEl.offsetTop || 0) + (conversationEl.offsetHeight || 0);
  var below = (panel.clientHeight || 0) - streamBottom;
  scrollBottomBtn.style.bottom = Math.max(0, below) + 12 + "px";
}

// ---- 跨模块状态访问接口(拆分引入) ----
export function getUiState() { return uiState; }
export function clearPendingPrompts() { localPendingPrompts = []; }
export function getUserScrolledAway() { return userScrolledAway; }

// escOverlayOwnsKey 判定当前是否有浮层/菜单正在接管 Esc：有则全局 Esc=中断让位。
// 微客户端没有统一的浮层注册中心，这里用两类事实判定：
//   - 命名约定：所有对话框容器 id 以 "-overlay" 结尾（approval / session-switch /
//     session-conflict / skill-detail / connectors / git-diff / mcp-tools /
//     analysis-detail / config-editor / config-import / schedule-form）；
//   - 状态类/属性：顶栏菜单 .menu-root.open、页签菜单 .tab-menu:not([hidden])、
//     配置面板 #cfg-bar.cfg-open、配置下拉 popup（可见性用 getClientRects 判定，
//     兼容 .active 类与内联 display 两种显隐方式）。
function escOverlayOwnsKey() {
  if (document.querySelector("#menu-bar .menu-root.open")) { return true; }
  if (document.querySelector(".tab-menu:not([hidden])")) { return true; }
  if (document.querySelector("#cfg-bar.cfg-open")) { return true; }
  var overlays = document.querySelectorAll(
    '[id$="-overlay"], .cfg-model-popup, .cfg-combo-popup, .connector-combo-popup');
  for (var i = 0; i < overlays.length; i++) {
    var el = overlays[i];
    if (el && typeof el.getClientRects === "function" && el.getClientRects().length > 0) {
      return true;
    }
  }
  return false;
}

// onGlobalEscapeInterrupt 是 #prompt 之外的 Esc 兜底：焦点在停止/发送等按钮或
// 页面其它位置时，运行中按 Esc 仍等价于点击「停止」。helpers 顺序即优先级：
// 快捷键帮助面板 → 浮层/菜单 → 运行中中断。
function onGlobalEscapeInterrupt(e) {
  if (!e || e.key !== "Escape") { return; }
  if (e.defaultPrevented) { return; }
  if (e.metaKey || e.ctrlKey || e.altKey) { return; }
  var target = e.target;
  if (target && target.tagName === "SELECT") { return; }
  if (closeShortcutHelpIfOpen()) { return; }
  if (escOverlayOwnsKey()) { return; }
  if (uiState !== "busy") { return; }
  e.preventDefault();
  sendInput({ type: "interrupt" });
}

export function initChat() {
  // 过滤条件变化 → 整块重建对话区（msg-filter.js 只维护面板状态与条件）
  setFilterChangeHandler(onFilterChange);

  // ---- 全局 Esc = 中断（运行中，任意焦点） ----
  // 旧实现只把 Escape 绑在 #prompt 上：点击「停止/发送/配置/附件」等按钮后焦点
  // 移出输入框，Esc 完全无效（2026-10-18 入口审计 R2，
  // docs/plan/esc-interrupt-entrypoint-audit-20261018.md）。这里补 document 级
  // bubble 兜底，并让位给浮层/菜单/快捷键面板自己的 Esc 语义：
  //   - #prompt 处理器先于本监听执行并 preventDefault（defaultPrevented 短路）；
  //   - 会话切换/冲突弹窗在 document capture 阶段 stopPropagation，事件到不了这里；
  //   - 其余浮层用统一可见性判定让位（*-overlay / 顶栏菜单 / 页签菜单 / 配置面板）。
  if (document && typeof document.addEventListener === "function") {
    document.addEventListener("keydown", onGlobalEscapeInterrupt);
  }

  // 窄屏换短占位提示：桌面文案（含 Shift+Enter）在手机上既无意义，又会在 16px 字号下
  // 折成两行把输入框挤高。跟随视口宽度（旋屏）切换，桌面文案取自 HTML，避免两处漂移。
  if (promptEl && window.matchMedia) {
    var narrowScreen = window.matchMedia("(max-width: 767px)");
    var desktopHint = promptEl.placeholder;
    var syncPromptHint = function () {
      promptEl.placeholder = narrowScreen.matches ? "输入消息，回车发送…" : desktopHint;
    };
    syncPromptHint();
    if (narrowScreen.addEventListener) { narrowScreen.addEventListener("change", syncPromptHint); }
  }

  sendBtn.addEventListener("click", function () {
    // 状态机 dispatch
    if (uiState === "busy") {
      // 执行中：按钮变为「停止」→ 发中断信号
      sendInput({ type: "interrupt" });
      return;
    }
    if (uiState === "posting" || uiState === "interrupting") {
      return; // 等待中，不重复触发
    }
    // idle 状态
    var text = promptEl.value.trim();
    if (!text) { return; }
    if (hasPendingQuestion()) {
      if (!text) { sendStatusEl.textContent = "请输入回答"; return; }
      sendQuestionAnswer(text);
      promptEl.value = "";
      autoGrow();
      return;
    }
    if (hasPendingApproval()) {
      sendStatusEl.textContent = "请使用允许/拒绝按钮";
      return;
    }
    setUI("posting", "发送中…");
    appendPendingUserPrompt(text); // 乐观回显：立即显示用户气泡（发送中态）
    sendInput({ prompt: text });
  });

  promptEl.addEventListener("input", function () {
    autoGrow();
    if (uiState === "idle") { renderButton(); }
  });

  promptEl.addEventListener("keydown", function (e) {
    if (e.key === "ArrowUp" && !e.altKey) {
      // 输入历史：仅当光标位于首行（向上）时才浏览历史，
      // 否则让默认行为移动光标到上一行（多行输入场景）。
      if (uiState === "posting" || uiState === "interrupting") { return; }
      if (promptEl.selectionStart > 0) { return; }
      if (!getInputHistory().length) { return; }
      e.preventDefault();
      if (getInputHistoryIdx() === -1) { setInputHistoryIdx(getInputHistory().length - 1); }
      else if (getInputHistoryIdx() > 0) { setInputHistoryIdx(getInputHistoryIdx() - 1); }
      promptEl.value = getInputHistory()[getInputHistoryIdx()];
      autoGrow();
      return;
    }
    if (e.key === "ArrowDown" && !e.altKey) {
      // 仅当光标位于末行（向下）时才浏览历史
      if (uiState === "posting" || uiState === "interrupting") { return; }
      if (promptEl.selectionStart < promptEl.value.length) { return; }
      if (getInputHistoryIdx() === -1) { return; }
      e.preventDefault();
      if (getInputHistoryIdx() < getInputHistory().length - 1) { setInputHistoryIdx(getInputHistoryIdx() + 1); promptEl.value = getInputHistory()[getInputHistoryIdx()]; }
      else { setInputHistoryIdx(-1); promptEl.value = ""; }
      autoGrow();
      return;
    }
    if (e.key === "Escape") {
      // Esc：若快捷键帮助面板打开则先关闭它
      if (closeShortcutHelpIfOpen()) {
        // 声明本次 Esc 已被消费：document 级兜底（onGlobalEscapeInterrupt）
        // 依据 defaultPrevented 短路，避免「关帮助面板」同时触发中断。
        e.preventDefault();
        return;
      }
      // Esc：执行中触发中断（与「停止」按钮同路径）
      if (uiState === "busy") {
        e.preventDefault();
        sendInput({ type: "interrupt" });
      }
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key === "/") {
      // Ctrl+/：显示/隐藏快捷键帮助面板
      e.preventDefault();
      toggleShortcutHelp();
      return;
    }
    if ((e.ctrlKey || e.metaKey) && (e.key === "l" || e.key === "L")) {
      // Ctrl+L：切换深色/浅色主题
      e.preventDefault();
      toggleTheme();
      return;
    }
    if ((e.ctrlKey || e.metaKey) && (e.key === "k" || e.key === "K")) {
      // Ctrl+K：清空当前对话视图（仅清除本地屏幕显示，不影响会话历史）
      e.preventDefault();
      screenEl.textContent = "";
      localPendingPrompts = [];
      resetConversationWindow();
      userScrolledAway = false;
      clearStreamMessage();
      updateWelcome();
      scrollToBottom(true);
      return;
    }
    if (e.key !== "Enter" || e.shiftKey) { return; } // Shift+Enter: 换行（textarea 默认）
    if (e.isComposing || e.keyCode === 229) { return; } // IME 组合输入确认：不触发发送
    if (uiState === "posting" || uiState === "interrupting") { return; }
    if (uiState === "busy") {
      // 执行中：Enter 排队下一条消息（不中断当前任务）；按钮点击才触发停止。
      var text = promptEl.value.trim();
      if (!text) { return; }
      if (hasPendingQuestion()) {
        sendQuestionAnswer(text);
        promptEl.value = "";
        autoGrow();
        return;
      }
      if (hasPendingApproval()) {
        sendStatusEl.textContent = "请使用允许/拒绝按钮";
        return;
      }
      appendPendingUserPrompt(text); // 排队期间同样先回显用户气泡
      sendInput({ prompt: text });
      return;
    }
    sendBtn.click();
  });

  // ---- 智能滚动：用户手动上滚时暂停自动跟随 ----
  if (conversationEl) {
    conversationEl.addEventListener("scroll", function () {
      var atBottom = conversationEl.scrollHeight - conversationEl.scrollTop - conversationEl.clientHeight < 40;
      userScrolledAway = !atBottom;
      updateScrollBtn();
      maybeLoadOlderOnScroll(); // 上滚接近顶部：懒加载更早消息
    });
    // ---- 单条消息复制（所有角色抬头行的 ⧉ 图标，真实 <button> 自带键盘激活）----
    // ---- 工具输出展开/收起（「工具」抬头行控件，事件委托 + 键盘可达）----
    // ---- assistant 消息 md|txt 渲染切换（右上角控件，真实 <button> 自带键盘激活）----
    conversationEl.addEventListener("click", function (e) {
      var copyBtn = (e.target && e.target.closest) ? e.target.closest(".msg-copy-btn") : null;
      if (copyBtn) { copyRowMessage(copyBtn); return; }
      var modeBtn = (e.target && e.target.closest) ? e.target.closest("[data-render-mode-set]") : null;
      if (modeBtn) { toggleMessageRenderMode(modeBtn); return; }
      var labelEl = (e.target && e.target.closest) ? e.target.closest(".tool-toggle") : null;
      if (labelEl) { toggleToolOutput(labelEl); }
      // 推理面板 summary：用户原生展开/收起（不拦截默认行为）→ 记录用户意图，
      // 自动折叠永不回收用户手动展开的块。
      var detailsEl = (e.target && e.target.closest) ? e.target.closest(".reasoning-block") : null;
      if (detailsEl && e.target.tagName === "SUMMARY") { noteReasoningUserToggle(detailsEl); }
    });
    conversationEl.addEventListener("keydown", function (e) {
      if (e.key !== "Enter" && e.key !== " " && e.key !== "Spacebar") { return; }
      var labelEl = (e.target && e.target.closest) ? e.target.closest(".tool-toggle") : null;
      if (!labelEl) { return; }
      if (e.preventDefault) { e.preventDefault(); }
      toggleToolOutput(labelEl);
    });
  }
  // 浮动回底按钮
  if (scrollBottomBtn) {
    scrollBottomBtn.addEventListener("click", function () {
      userScrolledAway = false;
      scrollToBottom(true);
      updateScrollBtn();
    });
  }
  // 信息流右下角锚定：面板折叠 / 展开 / 拖动 / 复位都会改变信息流高度，多行输入增高 /
  // 窄屏配置栏换行 / 动态状态条显隐也会挪动信息流下沿——必须重算，否则「最新」按钮会
  // 离开信息流右下角（或落进 composer 面板里被盖住）。#conversation 是高度变化的直接
  // 承受者（flex:1），面板内的几个子块则负责「面板自身变高」这一类变化。
  window.addEventListener("resize", positionScrollBtn);
  if (typeof ResizeObserver === "function") {
    var bottomObserver = new ResizeObserver(function () { positionScrollBtn(); });
    if (conversationEl) { bottomObserver.observe(conversationEl); }
    ["dynamic-status", "input-row", "cfg-bar"].forEach(function (id) {
      var el = document.getElementById(id);
      if (el) { bottomObserver.observe(el); }
    });
  }
  updateScrollBtn();
  // 会话复制按钮
  if (screenCopyBtn) {
    screenCopyBtn.addEventListener("click", function () {
      // 窗口只覆盖一部分时先取回完整 transcript（见 copyConversationText）。
      copyConversationText(writeClipboardText);
    });
  }
  // 欢迎页示例按钮
  if (welcomeEl) {
    welcomeEl.addEventListener("click", function (e) {
      var chip = e.target.closest(".welcome-chip");
      if (!chip) { return; }
      var text = chip.getAttribute("data-prompt") || "";
      if (!text) { return; }
      promptEl.value = text;
      autoGrow();
      promptEl.focus();
      // 程序赋值不触发 input 事件，需手动刷新按钮可用态
      if (uiState === "idle") { renderButton(); }
      // 自动发送（若当前 idle）
      if (uiState === "idle") {
        sendBtn.click();
      }
    });
  }
}
