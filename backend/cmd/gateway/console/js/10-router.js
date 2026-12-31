// 10-router.js
// gateway 控制台功能模块（gateway 控制台模块化，共享面见 console/js/runtime.js）。
// 共享面：S = 可变状态（原单文件闭包里的顶层 var），G = 函数注册表（原顶层 function）。
// 本模块只依赖 ./runtime.js，不 import 其它功能模块——模块求值顺序 = 入口 import 顺序，
// 与原单文件的顶层语句顺序一致。
import { S, G } from "./runtime.js?v=106";

Object.assign(G, {
  currentView: currentView,
  applyRoute: applyRoute,
  navigate: navigate,
  openGatewayDeepLink: openGatewayDeepLink,
  refreshCurrentView: refreshCurrentView,
  closeSidebar: closeSidebar,
});

  /* ─────────────────────── hash router ───────────────────────── */

  S.VIEW_TITLES = {
    dashboard: "仪表盘",
    sessions: "会话",
    nodes: "节点",
    mcp: "MCP 服务",
    logs: "日志",
    tokens: "设备令牌",
    connectors: "连接器",
    notifications: "通知设置",
  };
  S.notifyLastView = "";

  function currentView() {
    var h = (window.location.hash || "#dashboard").replace(/^#\/?/, "");
    var name = h.split("?")[0];
    return S.VIEW_TITLES[name] ? name : "dashboard";
  }

  function applyRoute(initialSnapshot) {
    if (!S.authedState) { return; }
    var view = currentView();
    document.querySelectorAll(".view").forEach(function (sec) {
      if (sec.id === "login") { return; }
      sec.hidden = sec.getAttribute("data-view") !== view;
    });
    document.querySelectorAll(".nav-item").forEach(function (a) {
      var active = a.getAttribute("data-view") === view;
      a.classList.toggle("active", active);
      if (active) { a.setAttribute("aria-current", "page"); }
      else { a.removeAttribute("aria-current"); }
    });
    var titleEl = S.el("view-title");
    if (titleEl) { titleEl.textContent = S.VIEW_TITLES[view] || "aicli-gateway"; }
    // Connectors are a lazy view: only hit /api/connectors when the tab is open
    // (the management plane may legitimately be unwired → 403/503 page state).
    if (view === "connectors") { G.loadConnectors(false); }
    // MCP 挂载同为惰性视图：只有打开时才读 /api/mounts，避免登录后多一次请求。
    if (view === "mcp") { G.loadMounts(); }
    if (view === "tokens") { G.loadDevices(); }
    // 日志视图同样是惰性的：进入时拉一次，离开时停掉轮询。
    if (view === "logs") { G.initLogsView(); } else { G.leaveLogs(); }
    // 原生通知会预取生效策略。进入设置页才创建草稿、渲染表单并读取 Bot 目标。
    if (view === "notifications") {
      if (S.notifyPolicyLoaded || S.notifyPolicyLoading) { G.renderNotifyPolicy(); }
      else { G.loadNotifyPolicy(); }
      G.loadNotifyIM();
    }
    // 微信式会话壳只在「会话」视图生效：body.im-mode 打开整页固定高度，
    // 让左右两栏各自滚动（而不是整页滚动）。
    document.body.classList.toggle("im-mode", view === "sessions");
    if (view !== "sessions" && G.imChatIsOpen()) {
      // 离开会话视图就收起会话流并断开 SSE；这里不能 history.back()，
      // 否则会把用户刚点的导航又弹回去。
      S.imSuppressHistoryBack = true;
      G.closeSessionChat();
      S.imSuppressHistoryBack = false;
    }
    closeSidebar();
    S.notifyLastView = view;
    // 首次加载由 acceptSnapshot 统一渲染。之后路由切换必须用最新状态补画，
    // 包括只更改 hash 参数而视图名未变的情况。
    if (!initialSnapshot) {
      // 通知表单已包含会话覆盖列表，无需在同一帧再次建表。
      if (view !== "notifications") { G.renderCurrentData(S.lastNodes); }
      G.flushPendingLocate();
    }
  }

  window.addEventListener("hashchange", function () {
    if (S.notifyLastView === "notifications" && currentView() !== "notifications" &&
        G.notifyPolicyIsDirty()) {
      var leave = true;
      try {
        leave = window.confirm("通知设置有未保存的修改，离开后会丢失。确定离开吗？");
      } catch (e) { /* headless/jsdom: fail open, the draft remains recoverable */ }
      if (!leave) {
        try { history.replaceState(null, "", "#notifications"); } catch (e2) { window.location.hash = "notifications"; }
        return;
      }
      G.notifyDiscardPolicyDraft();
    }
    G.applyHashParams();
    applyRoute();
  });
  window.addEventListener("beforeunload", function (event) {
    if (!G.notifyPolicyIsDirty()) { return; }
    event.preventDefault();
    event.returnValue = "";
  });

  function navigate(view, params) {
    window.location.hash = view + (params ? "?" + params : "");
  }

  // 通知点击落地：service worker 聚焦已有控制台页面后把目标 URL postMessage
  // 过来。同源 hash 深链就地导航，避免整页重载（并保留登录态与草稿）。
  function openGatewayDeepLink(raw) {
    var u;
    try { u = new URL(raw, location.origin); } catch (e) { return; }
    if (u.origin !== location.origin) { return; }
    var hash = u.hash || "";
    if (!hash) { return; }
    try { history.replaceState(null, "", hash); } catch (e) { window.location.hash = hash.replace(/^#/, ""); }
    G.applyHashParams();
    applyRoute();
  }

  // UX-07: 顶栏刷新是唯一的手动刷新入口，只刷新当前视图。
  function refreshCurrentView() {
    var view = currentView();
    if (view === "tokens") { return G.loadDevices(); }
    if (view === "connectors") {
      G.connectorNotice("");
      return G.loadConnectors(true).then(function () { return G.loadConnectorBindings(); });
    }
    if (view === "mcp") { return G.loadMounts(); }
    if (view === "logs") { return G.refreshLogs(); }
    if (view === "notifications") {
      if (G.notifyPolicyIsDirty()) {
        G.notify("通知设置还有未保存的修改，先保存或放弃再刷新", "error");
        return Promise.resolve();
      }
      return Promise.all([G.loadNotifyPolicy(true), G.loadNotifyIM()]);
    }
    return G.loadNodes();
  }

  function closeSidebar() {
    var sidebar = S.el("sidebar");
    var wasOpen = sidebar.classList.contains("open");
    sidebar.classList.remove("open");
    sidebar.inert = G.isMobileViewport();
    document.querySelector(".workspace-main").inert = false;
    S.el("sidebar-scrim").hidden = true;
    S.el("nav-toggle").setAttribute("aria-expanded", "false");
    if (wasOpen && sidebar.inert) { S.el("nav-toggle").focus(); }
  }
