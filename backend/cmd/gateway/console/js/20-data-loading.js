// 20-data-loading.js
// gateway 控制台功能模块（gateway 控制台模块化，共享面见 console/js/runtime.js）。
// 共享面：S = 可变状态（原单文件闭包里的顶层 var），G = 函数注册表（原顶层 function）。
// 本模块只依赖 ./runtime.js，不 import 其它功能模块——模块求值顺序 = 入口 import 顺序，
// 与原单文件的顶层语句顺序一致。
import { S, G } from "./runtime.js?v=106";

Object.assign(G, {
  loadNodes: loadNodes,
  loadDevices: loadDevices,
  acceptSnapshot: acceptSnapshot,
  cancelSnapshot: cancelSnapshot,
});

  /* ─────────────────────── data loading ──────────────────────── */

  var pending = null;
  var lastSnapshot = "";

  function cancelSnapshot() {
    if (pending) { pending.abort(); pending = null; }
    S.el("snapshot-status").hidden = true;
    S.el("main").removeAttribute("aria-busy");
  }

  function acceptSnapshot(nodes) {
    cancelSnapshot();
    var initial = !S.authedState;
    lastSnapshot = new Date().toLocaleTimeString();
    S.lastNodes = nodes;
    if (initial) {
      G.setAuthed(true);
      G.applyRoute(true);
      // 原生通知也依赖生效策略，不只是在通知设置页。
      G.loadNotifyPolicy();
    }
    G.renderAll(nodes);
    G.flushPendingLocate();
    G.subscribeEvents();
    if (G.currentView() === "connectors" && S.connectorGatewaySettled) {
      G.refreshConnectorNodes(false);
    }
  }

  function loadNodes() {
    if (pending) { pending.abort(); }
    var job = new AbortController();
    pending = job;
    var timer = setTimeout(function () { job.abort(); }, 15000);
    var views = document.querySelector(".views");
    views.setAttribute("aria-busy", "true");
    S.el("snapshot-retry").hidden = true;
    S.el("snapshot-message").textContent = "正在连接网关…";
    if (!S.authedState) {
      S.el("login").hidden = true;
      S.el("snapshot-status").hidden = false;
    }
    function failed(reason) {
      if (pending !== job) { return; }
      S.el("snapshot-message").textContent = reason +
        (S.authedState ? "，保留上次快照（" + lastSnapshot + "）" : "，请稍后重试");
      S.el("snapshot-retry").hidden = false;
      S.el("snapshot-status").hidden = false;
    }
    return G.apiJSON("/api/nodes", { signal: job.signal }).then(function (r) {
      if (pending !== job) { return; }
      if (r.res.status === 401) { G.setAuthed(false); return; }
      if (!r.res.ok) { failed("网关暂不可用（HTTP " + r.res.status + "）"); return; }
      if (!r.body || !Array.isArray(r.body.nodes)) { failed("网关返回的节点数据无效"); return; }
      acceptSnapshot(r.body.nodes);
    }, function () {
      failed(job.signal.aborted ? "网关连接超时" : "无法连接网关，请检查网络");
    }).finally(function () {
      clearTimeout(timer);
      if (pending === job) { pending = null; views.removeAttribute("aria-busy"); }
    });
  }

  S.el("snapshot-retry").addEventListener("click", loadNodes);
  window.addEventListener("online", function () {
    if (!S.el("snapshot-retry").hidden && !S.el("snapshot-status").hidden) { loadNodes(); }
  });

  function loadDevices() {
    return G.apiJSON("/api/devices").then(function (r) {
      if (r.res.status === 401) { G.setAuthed(false); return; }
      if (!r.res.ok || !r.body) { throw new Error("HTTP " + r.res.status); }
      S.lastDevices = r.body.devices || [];
      G.renderDevices(S.lastDevices);
    }).catch(function () {
      G.notify("设备令牌读取失败，请重试", "error");
    });
  }
