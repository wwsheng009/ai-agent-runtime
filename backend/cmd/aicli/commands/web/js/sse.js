// SSE 事件流:EventSource 连接、onSSEEvent 事件分发、状态行/日志/动态状态栏。
// aicli micro web client 前端模块(拆分自 app.js,无构建步骤,由 app.js 入口聚合)。

import { hideApproval, showApproval, showQuestion } from "./approvals.js";
import { clearPendingPrompts, getUiState, refreshScreen, setUI, updateTitle } from "./chat.js";
import { handleCacheSSEEvent } from "./cache.js";
import { createEventSequenceGuard } from "./event-sequence.js";
import { loadRuntimeMeta } from "./runtime.js";
import { loadStatusBar } from "./statusbar.js";
import { handleMeshStreamEvent, loadSessions, meshResumeSeq, notifySessionSwitchedCompleted, notifySharedStreamState } from "./sessions.js";
import { addStreamImage, appendStreamReasoning, appendStreamText, beginStream, convergeFinishedStreamText, endStream, isStreamActive, isTurnLive, renderStream, resetStreamContent, resetStreamState, setStreamReasoning, setStreamText, setStreamTool, startTypeTimer } from "./stream.js";
import { handleTodoSSEEvent } from "./todos.js";
import { isNetDegraded, onNetStateChange, webAuthToken } from "./util.js";

export var statusEl = document.getElementById("connection-status");
var turnEl = document.getElementById("turn-status");
var eventLogEl = document.getElementById("event-log");
var lastSequence = 0;

// ---- SSE 帧序号守卫（顺序保证 / 去重 / 丢帧对账） ----
//
// 服务端单连接内由唯一 writer goroutine 按 FIFO 分配 `_event.sequence`，
// 但队列满/判死是**静默丢帧**，EventSource 重连也不带 Last-Event-ID、
// 不重放。客户端因此自己守住三件事：
//   duplicate —— 重复投递/重放：丢弃，绝不重复渲染（重复行的直接来源之一）；
//   gap       —— 跳号（服务端丢帧）：立即重拉一次权威快照对账，把缺的内容补回来；
//   reset     —— connected 帧（新连接序号从 1 重新开始）复位基线。
var seqGuard = createEventSequenceGuard();
var STREAM_RESYNC_MIN_INTERVAL_MS = 800;
var lastStreamResyncAt = 0;

function logStreamSync(message) {
  logEvent("stream_sync", { detail: message });
}

// 丢帧后的权威对账：重拉当前窗口（chat.js 的窗口对账会把重复行收敛、
// 顺序按绝对索引排好）。keepStream 保留实时气泡 —— 增量不全由回合终态
// （assistant_message / turn_end / connected 看门狗）收口。
function resyncConversationAfterGap() {
  var now = Date.now();
  if (now - lastStreamResyncAt < STREAM_RESYNC_MIN_INTERVAL_MS) { return; }
  lastStreamResyncAt = now;
  // expandLiveTail：丢帧对账发生在回合中时，最新推理/工具块保持展开。
  refreshScreen(false, { keepStream: isStreamActive(), expandLiveTail: isTurnLive() });
}

function setStatus(text, connected) {
  statusEl.textContent = text;
  statusEl.className = connected ? "connected" : "disconnected";
  updateTitle();
}

function setTurn(text) { turnEl.textContent = text; }

function logEvent(name, data) {
  var line = document.createElement("div");
  var ts = data && data._event ? data._event.timestamp : "";
  line.className = "ev-line";
  var nameSpan = document.createElement("span");
  nameSpan.className = "ev-name";
  nameSpan.textContent = (ts ? "[" + ts + "] " : "") + name;
  var payload = document.createElement("span");
  payload.textContent = " " + JSON.stringify(data || {});
  line.appendChild(nameSpan);
  line.appendChild(payload);
  eventLogEl.appendChild(line);
  while (eventLogEl.childNodes.length > 200) { eventLogEl.removeChild(eventLogEl.firstChild); }
  eventLogEl.scrollTop = eventLogEl.scrollHeight;
  // 更新日志计数
  var countEl = document.getElementById("log-count");
  if (countEl) { countEl.textContent = eventLogEl.childNodes.length + " 条事件"; }
}

// 非流式期间需要重拉权威屏幕的事件（switch default 分支消费）。除回合/工具
// 终态外，还覆盖会改写 transcript / 上下文的事件：压缩（上下文变了）、
// checkpoint、回退/回溯（历史被重写）、上下文调和、邮箱投递。
var refreshKeys = {
  "turn_end": 1, "tool_end": 1, "session_end": 1, "session_interrupted": 1,
  "error": 1,
  "compact_start": 1, "compact_end": 1, "compact_skipped": 1, "compact_failed": 1,
  "checkpoint_created": 1,
  "rewind_end": 1, "backtrack_end": 1,
  "context_reconciled": 1, "mailbox_received": 1,
};

// 工具终态后的节流 transcript 刷新：长回合中完成/取消的工具单元格会写入
// 服务端权威 messages，但流式期间对话区默认不重绘（避免打断 stream 气泡），
// 用户会看到整轮停留在旧快照（线上表现为只显示 "• Running grep" +
// "Analyzing"）。这里在 tool_end 后去抖 + 最小间隔刷新对话区，并保留
// stream 气泡（keepStream），让工具过程在回合进行中可见。
var transcriptRefreshTimer = null;
var transcriptRefreshLast = 0;
var TRANSCRIPT_REFRESH_MIN_INTERVAL = 1200;
function scheduleTranscriptRefresh(immediate) {
  if (transcriptRefreshTimer) {
    if (!immediate) { return; }
    clearTimeout(transcriptRefreshTimer);
  }
  // 用户回显不等工具刷新节流窗口，同一批提交仍合并为一次请求。
  var wait = immediate ? 0 : Math.max(0, TRANSCRIPT_REFRESH_MIN_INTERVAL - (Date.now() - transcriptRefreshLast));
  transcriptRefreshTimer = setTimeout(function () {
    transcriptRefreshTimer = null;
    transcriptRefreshLast = Date.now();
    // keepStream 仅在流式仍活跃时生效；回合结束后走常规刷新路径。
    // expandLiveTail：回合进行中的工具/推理最新块保持展开（用户正跟随的内容
    // 不因节流刷新被折回）。
    refreshScreen(false, { keepStream: isStreamActive(), expandLiveTail: isTurnLive() });
  }, wait);
}

// ---- 动态状态栏（同步 aicli chat 底部活动状态行） ----
// dynamicStatus: { text, role, interruptible, startedAt }
// 由 SSE dynamic_status 事件驱动；时钟（"(1m 52s • esc to interrupt)"）由
// 前端基于 started_at 本地每秒推进，格式与 Go formatChatDynamicStatusElapsed
// 完全一致（Ns / Nm Ns / Nh Nm Ns）。
var dynamicStatus = null;

function fmtElapsed(ms) {
  var seconds = Math.max(0, Math.floor(ms / 1000));
  if (seconds < 60) { return seconds + "s"; }
  var minutes = Math.floor(seconds / 60);
  var rem = seconds % 60;
  if (minutes < 60) { return minutes + "m " + rem + "s"; }
  var hours = Math.floor(minutes / 60);
  return hours + "h " + (minutes % 60) + "m " + rem + "s";
}

function renderDynamicStatus() {
  var el = document.getElementById("dynamic-status");
  if (!el) { return; }
  if (!dynamicStatus || !dynamicStatus.text) {
    el.style.display = "none";
    el.textContent = "";
    return;
  }
  var text = dynamicStatus.text;
  if (dynamicStatus.startedAt) {
    var elapsed = fmtElapsed(Date.now() - dynamicStatus.startedAt);
    text = text + (dynamicStatus.interruptible ? " (" + elapsed + " • esc to interrupt)" : " (" + elapsed + ")");
  }
  el.textContent = text;
  el.className = "dynamic-status ds-" + (dynamicStatus.role || "info").toLowerCase();
  el.style.display = "flex";
}

function onSSEEvent(eventName, data) {
  logEvent(eventName, data);
  var seq = (data && data._event && data._event.sequence) || 0;
  if (eventName === "connected") {
    // 新连接：服务端序号从 1 重新开始，先复位基线再处理本帧（否则整条新流
    // 都会被判成重复帧而全部丢弃）。
    seqGuard.reset(seq);
  } else {
    var verdict = seqGuard.accept(seq);
    if (verdict === "duplicate") {
      logStreamSync("丢弃重复帧 " + eventName + " seq=" + seq);
      return;
    }
    if (verdict === "gap") {
      logStreamSync("检测到丢帧（seq 跳号至 " + seq + "）：重拉权威快照对账");
      resyncConversationAfterGap();
    }
  }
  lastSequence = seqGuard.lastSeen() || lastSequence;

  // 任务列表浮动面板（composer 上沿，js/todos.js）：
  //   - tool_end 带 todo_snapshot（仅 todos 工具）→ 实时全量替换；
  //   - 会话开始/结束/切换 → 清空并隐藏，等新会话的事件或 /web/api/screen 回放。
  // 放在 switch 之前：面板更新与下方分支（流式渲染、对话区刷新）互不依赖。
  handleTodoSSEEvent(eventName, data);

  switch (eventName) {
    case "connected":
      setStatus(data.session_active ? "已连接" : "已连接(无会话)", true);
      setTurn(data.session_busy ? "忙碌 turn=" + (data.turn_id || "?") : "就绪");
      dynamicStatus = null; // 重连后等待下一次状态事件，避免显示陈旧状态
      renderDynamicStatus();
      if (data.pending_approval) { showApproval(data.pending_approval); }
      if (data.pending_question) { showQuestion(data.pending_question); }
      if (data.session_busy) {
        // 断线重连：本地已在同一回合的流式累积上时不重置气泡（重置会把已渲染
        // 文本丢掉并从半截重新累积，收尾时与权威行各渲染一次）。
        if (!isStreamActive()) { beginStream(); }
        // 运行态只由顶栏 #turn-status 呈现（#send-status 只承载发送/排队/
        // 停止等瞬态提示），避免同一执行状态在顶栏重复出现两次。
        setUI("busy", "");
      } else {
        // 断线期间回合已结束（丢帧会让 turn_end 永远不来）：connected 是权威
        // 终态，按回合收口，避免气泡永久停在"输出中"。
        if (isStreamActive()) { endStream(); }
        refreshScreen();
        // 若正在等待自己刚发送的 prompt 的 turn_start，保持 posting
        if (getUiState() !== "posting") { setUI("idle", ""); }
      }
      loadSessions(); // 重连后刷新会话列表
      loadStatusBar(); // 重连后刷新底部状态栏
      break;
    case "screen_refresh":
      if (!isStreamActive()) {
        refreshScreen();
      } else if (data._event && data._event.source_event === "aicli.chat.user_submitted") {
        // Ctrl+G / /queue steer 不会启动新回合。合并同批通知，保留实时气泡，
        // 由权威窗口接管 Web 排队回显并补上从终端提交的用户消息。
        scheduleTranscriptRefresh(true);
      }
      break;
    case "turn_start":
      // 顶栏不再附带 provider/model（当前配置见浮动 composer 面板的配置栏 / 状态栏）。
      setTurn("处理中");
      setUI("busy", "");
      beginStream();
      break;
    case "reasoning_delta":
      if (isStreamActive() && (data.content || data.text)) {
        appendStreamReasoning(data.content || data.text);
        startTypeTimer(); // 打字机定时器逐段揭示
      }
      break;
    case "assistant_delta":
      if (isStreamActive() && data.text) {
        appendStreamText(data.text);
        startTypeTimer(); // 打字机定时器逐字揭示
      }
      break;
    case "assistant_message":
      if (isStreamActive()) {
        setStreamText(data.content);
        startTypeTimer();
      } else if (data.content) {
        // 迟到终稿：turn_end 已让打字机排空并收尾（finishStream 把气泡落成
        // 本地兜底行）时，用权威全文收敛本地行，再拉一次权威快照——
        // finishStream 那次刷新可能早于终稿落库，只靠它会让最后一段永远缺失。
        convergeFinishedStreamText(data.content);
        refreshScreen();
      }
      break;
    case "assistant_stream_reset":
      if (isStreamActive()) {
        resetStreamContent();
      }
      break;
    case "tool_start":
      if (isStreamActive()) {
        setStreamTool("[工具: " + (data.tool_name || "?") + " 执行中…]");
        renderStream();
      }
      break;
    case "tool_end":
      if (isStreamActive()) {
        setStreamTool("[工具: " + (data.tool_name || "?") + " 完成]");
        renderStream();
        // 流式期间用节流快照刷新对话区，但保留 stream 气泡（keepStream）。
        scheduleTranscriptRefresh();
      } else {
        // 工具刚完成 = 回合仍在进行（结果还要回传模型）：该工具行是当前最后
        // 一块，按统一策略展开；被更新的块与回合结束时自动折叠回收。
        refreshScreen(false, { expandLiveTail: true });
      }
      break;
    case "assistant_image_progress":
      // 图像生成进度：提取可预览的 URL/base64 并渲染到流式消息中。
      if (isStreamActive() && data) {
        var img = data.image || data;
        var src = (img && typeof img === "object") ? (img.url || img.b64_data || img.data || "") : "";
        if (src && addStreamImage(src)) {
          renderStream();
        }
      }
      break;
    case "turn_end":
      // 请求边界权威快照：llm.request.finished 携带本次响应的
      // assistant_snapshot / reasoning_snapshot（见 internal/agent/loop.go）。
      // 服务端 SSE 队列满时增量是静默丢帧，丢失的部分只有靠全文快照整段
      // 收敛才能补齐——与 TUI 渲染器（ui/render/encoding 的
      // assistantSnapshotKey / reasoningSnapshotKey）同语义；否则 web 端会在
      // 增量丢失后永久截断（TUI 完整、web 少最后一段）。
      if (isStreamActive()) {
        if (data.reasoning_snapshot) { setStreamReasoning(data.reasoning_snapshot); }
        if (data.assistant_snapshot) { setStreamText(data.assistant_snapshot); }
        startTypeTimer();
      }
      setTurn("就绪");
      setUI("idle", "");
      endStream();
      loadStatusBar(); // 回合结束后刷新上下文/balance 状态
      break;
    case "heartbeat":
      // 尾部丢帧自愈：turn_end 被服务端队列静默丢弃时，其后可能不再有任何帧
      // 触发序号守卫的 gap 判定，气泡会永久停在「输出中」；heartbeat（无事件
      // 30s 后的低频合成帧）带权威 session_busy，是最后的收口信号。
      if (data && data.session_busy === false && isStreamActive()) {
        endStream();
        refreshScreen();
      }
      break;
    case "approval_requested":
      showApproval(data);
      break;
    case "approval_resolved":
      hideApproval();
      if (!isStreamActive()) { refreshScreen(); }
      break;
    case "question_asked":
      showQuestion(data);
      break;
    case "question_answered":
      hideApproval();
      break;
    case "session_interrupted":
      setUI("idle", "已停止");
      setTurn("就绪");
      loadSessions();
      endStream();
      refreshScreen();
      break;
    case "session_title_updated":
      // 标题独立于回合，不能重置正在输出的消息或切换 UI 状态。
      loadSessions();
      break;
    case "session_start":
    case "session_end":
    case "session_switched":
      // 会话切换/结束：复位按钮、刷新会话列表与屏幕
      setUI("idle", "");
      dynamicStatus = null;
      renderDynamicStatus();
      clearPendingPrompts(); // 旧会话的本地回显不带到新会话
      loadSessions();
      loadStatusBar(); // 会话切换后刷新状态栏
      // 会话切换/结束：丢弃本回合的流式累积（不是"等打字机揭示完"——那段内容
      // 属于旧会话，落行会把旧会话的文本串进新会话的对话区）。
      resetStreamState();
      refreshScreen(true);
      // session_switched 由服务端按会话身份变化合成（P2 ④：/resume、/new、/load
      // 不产生 turn，运行时不会发布 session_start/end）：额外恢复切换期间禁用的
      // 入口，并清掉 sessions.js 的断连兜底定时器。
      if (eventName === "session_switched") { notifySessionSwitchedCompleted(); }
      break;
    case "dynamic_status":
      // 动态状态栏：active=false 或空文本时清除；active=true 时显示并
      // 以 started_at 为基准本地推进时钟（服务端只在状态变化时推送一次）。
      var wasCompacting = !!(dynamicStatus && typeof dynamicStatus.text === "string" &&
        dynamicStatus.text.indexOf("Compacting context") >= 0);
      if (data && data.active && data.text) {
        dynamicStatus = {
          text: data.text,
          role: data.role || "info",
          interruptible: !!data.interruptible,
          startedAt: data.started_at ? new Date(data.started_at).getTime() : 0
        };
      } else {
        dynamicStatus = null;
      }
      renderDynamicStatus();
      // /compact 是命令而不是 turn，end 时不会触发 turn_end/session_end。
      // 压缩结束的动态状态退场就是权威 token 快照已写回的信号，立即重拉
      // /web/api/statusbar，让底部 Context 比例/窗口/token 同步到新值。
      if (!dynamicStatus && wasCompacting) { loadStatusBar(); }
      break;
    case "model_changed":
      // TUI 侧 /model、/reasoning_effort 或 /login 切换落地（aicli.chat.
      // model_selection_changed）：重新拉取权威 runtime 状态刷新底部栏。
      // web 自己切换期间 cfgUiDirty 会防止本处刷新覆盖用户正在确认的值。
      loadRuntimeMeta();
      loadStatusBar();
      break;
    case "cache_request_finished":
      // LLM 缓存请求记录终态（cache.analytics.v1）：缓存页签防抖增量刷新。
      handleCacheSSEEvent();
      break;
    case "error":
      setUI("idle", "发生错误");
      refreshScreen();
      break;
    default:
      if (refreshKeys[eventName] && !isStreamActive()) { refreshScreen(); }
  }
}

// eventsURL：本页唯一的 SSE 地址（单连接契约，Web 子方案 §5.6）。
//
// `?mesh=1` 让服务端把网格扇入帧并入这条流：过去每页要开两条常驻 SSE
// （/web/api/events + /web/api/mesh/events），HTTP/1.1 下浏览器单 host 只有约
// 6 条并发连接，两个标签页就能占满连接池，之后所有 /web/api/* 请求永久排队
// ——页面既不报错也不恢复。合并后每页只占一条连接。
//
// `since_seq` 是网格帧的续传游标（对主事件流无副作用：它不重放历史）；
// EventSource 无法设置请求头，非回环模式只能把写令牌追加到查询参数
// （回环模式 GET/SSE 无需令牌；取值顺序见 util.js::webAuthToken）。
function eventsURL() {
  var url = "/web/api/events?mesh=1";
  var since = meshResumeSeq();
  if (since > 0) { url += "&since_seq=" + since; }
  var token = webAuthToken();
  if (token) { url += "&token=" + encodeURIComponent(token); }
  return url;
}

function openEventSource() {
  setStatus("连接中…", false);
  var es = new EventSource(eventsURL());
  es.onopen = function () {
    setStatus("已连接", true);
    // 通知 sessions.js：合并流已建立，网格帧进入 mesh.ready 宽限期。
    notifySharedStreamState(true);
  };
  es.onerror = function () {
    setStatus("已断开，重连中…", false);
    // 主 SSE 断开 = 网格帧随之中断：sessions.js 据此退回 10s 轮询兜底（§5.6）。
    notifySharedStreamState(false);
    es.close();
    setTimeout(openEventSource, 2000);
  };
  es.onmessage = function (e) {
    var data = {};
    try { data = JSON.parse(e.data); } catch (err) { /* ignore */ }
    onSSEEvent("message", data);
  };
  // 注意：这里必须覆盖服务端会发送的全部事件名（chatWebSSEMappings + 合成事件
  // connected/heartbeat/screen_refresh/session_switched/error）。EventSource 只把
  // 命名事件派发给显式注册的监听器：漏注册 = 该帧被浏览器静默丢弃、switch 分支
  // 永远不可达（assistant_message 终稿曾因此整帧丢失：TUI 完整、web 缺最后一段）。
  // 同集约束由 Go 资产测试 TestChatWebSSEAsset_RegistersConsumedEventListeners
  // 按映射表逐项守住，新增服务端事件时这里必须同步。
  ["connected", "heartbeat", "screen_refresh", "session_switched", "error",
   "session_start", "session_end", "session_interrupted", "session_title_updated",
   "turn_start", "turn_delta", "turn_end",
   "assistant_delta", "assistant_message", "assistant_stream_reset", "assistant_image_progress", "reasoning_delta",
   "tool_start", "tool_end", "approval_requested", "approval_resolved",
   "question_asked", "question_answered",
   "checkpoint_created",
   "compact_start", "compact_end", "compact_skipped", "compact_failed",
   "rewind_start", "rewind_end", "backtrack_start", "backtrack_end",
   "job_started", "job_output", "job_finished", "job_cancelled",
   "job_terminal_opened", "job_terminal_closed", "job_terminal_resized",
   "job_interactive_not_recoverable",
   "mailbox_received", "context_reconciled",
   "dynamic_status", "model_changed", "cache_request_finished"].forEach(function (name) {
    es.addEventListener(name, function (e) {
      var data = {};
      try { data = JSON.parse(e.data); } catch (err) { /* ignore */ }
      onSSEEvent(name, data);
    });
  });
  // 网格帧（合并流）：帧类型与独立端点逐字一致，处理逻辑统一在 sessions.js
  // （续传游标 meshLastSeq、退避重连、200ms 合并刷新、10s 轮询兜底）。
  // mesh.unavailable 表示服务端未提供网格（--mesh=false / 扇入客户端超限），
  // 前端只降级不报错（§4.7）。
  // 同集约束：必须覆盖 mesh.Frame* 全部帧类型 + 服务端合成的 mesh.unavailable
  // 降级帧（见 web_handlers.go），由 Go 资产测试
  // TestChatWebSSEAsset_RegistersMeshFrameListeners 逐项守住。
  ["mesh.ready", "mesh.unavailable", "mesh.peer.joined", "mesh.peer.left",
   "mesh.peer.updated", "mesh.session.changed", "mesh.call.invoked", "mesh.call.completed",
   "mesh.peer.event", "mesh.lagged"].forEach(function (name) {
    es.addEventListener(name, function (e) {
      var data = {};
      try { data = JSON.parse(e.data); } catch (err) { /* ignore */ }
      handleMeshStreamEvent(name, data, e.lastEventId);
    });
  });
}

// ---- 降级模式（请求超时 + 轮询兜底，§4.7）----
//
// 触发：util.js 的降级状态机连续两次网络层失败（超时/断网）后置位。此时页面
// 可能连一条请求都发不出去（浏览器连接池被常驻流占满），表现为「什么都没反应」。
// 处理：显示常驻横幅如实告知 + 每 5s 用带超时的轻量 GET 重试（screen / sessions /
// statusbar），任一请求成功即自动退出降级并刷新界面——不需要用户手动刷新页面。
var DEGRADED_POLL_INTERVAL_MS = 5000;
var degradedBannerEl = null;
var degradedPollTimer = null;

function renderDegradedBanner(active, reason) {
  if (!active) {
    if (degradedBannerEl && degradedBannerEl.parentNode) {
      degradedBannerEl.parentNode.removeChild(degradedBannerEl);
    }
    degradedBannerEl = null;
    return;
  }
  if (!degradedBannerEl) {
    degradedBannerEl = document.createElement("div");
    degradedBannerEl.id = "net-degraded-banner";
    degradedBannerEl.style.cssText =
      "position:fixed;top:0;left:0;right:0;z-index:9999;padding:6px 12px;" +
      "background:#7a4b00;color:#ffe9c4;font-size:12px;text-align:center;";
    document.body.appendChild(degradedBannerEl);
  }
  degradedBannerEl.textContent = "⚠ 连接异常：" + (reason || "请求超时") +
    "。已切换为降级轮询，连接恢复后自动刷新。";
}

// startDegradedPolling：降级期间的轮询重试。只发 3 个轻量 GET（都带 12s 超时），
// 避免在连接池已满时进一步堆请求。
function startDegradedPolling() {
  if (degradedPollTimer) { return; }
  degradedPollTimer = setInterval(function () {
    if (!isNetDegraded()) { stopDegradedPolling(); return; }
    refreshScreen();
    loadSessions();
    loadStatusBar();
  }, DEGRADED_POLL_INTERVAL_MS);
}

function stopDegradedPolling() {
  if (degradedPollTimer) { clearInterval(degradedPollTimer); degradedPollTimer = null; }
}

export function initSSE() {
  var logClearBtn = document.getElementById("log-clear-btn");
  if (logClearBtn) {
    logClearBtn.addEventListener("click", function () {
      eventLogEl.innerHTML = "";
      var countEl = document.getElementById("log-count");
      if (countEl) { countEl.textContent = "0 条事件"; }
    });
  }

  openEventSource();
  // 降级状态订阅（§4.7）：连续网络层失败 → 横幅 + 轮询重试；恢复 → 收起横幅。
  onNetStateChange(function (degraded, reason) {
    renderDegradedBanner(degraded, reason);
    if (degraded) {
      startDegradedPolling();
    } else {
      stopDegradedPolling();
    }
  });
  // 动态状态栏时钟:本地每秒推进 (N • esc to interrupt) 后缀;
  // 无活动状态时渲染函数直接置空,成本可忽略。
  setInterval(function () {
    if (dynamicStatus) { renderDynamicStatus(); }
  }, 1000);
}
