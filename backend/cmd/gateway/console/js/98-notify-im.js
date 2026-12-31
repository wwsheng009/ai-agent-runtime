// 98-notify-im.js
// gateway 控制台功能模块（gateway 控制台模块化，共享面见 console/js/runtime.js）。
// 共享面：S = 可变状态（原单文件闭包里的顶层 var），G = 函数注册表（原顶层 function）。
// 本模块只依赖 ./runtime.js，不 import 其它功能模块——模块求值顺序 = 入口 import 顺序，
// 与原单文件的顶层语句顺序一致。
import { S, G } from "./runtime.js?v=106";

Object.assign(G, {
  installHintDismissed: installHintDismissed,
  renderInstallHint: renderInstallHint,
  ensureNotifyDraft: ensureNotifyDraft,
  notifyIMRequest: notifyIMRequest,
  clearNotifyIM: clearNotifyIM,
  notifyIMShowError: notifyIMShowError,
  notifyIMEmptyConfig: notifyIMEmptyConfig,
  notifyIMTargets: notifyIMTargets,
  notifyIMScopeValuesField: notifyIMScopeValuesField,
  populateNotifyIMNodes: populateNotifyIMNodes,
  notifyKindLabel: notifyKindLabel,
  notifyIMCollectKinds: notifyIMCollectKinds,
  notifyIMSyncKindsHint: notifyIMSyncKindsHint,
  notifyIMClearKinds: notifyIMClearKinds,
  renderNotifyIMKinds: renderNotifyIMKinds,
  notifyIMSourceField: notifyIMSourceField,
  renderNotifyIMTargets: renderNotifyIMTargets,
  loadNotifyIM: loadNotifyIM,
  setNotifyIMKindsSelection: setNotifyIMKindsSelection,
  notifyIMEditorReset: notifyIMEditorReset,
  closeNotifyIMEditor: closeNotifyIMEditor,
  openNotifyIMEditor: openNotifyIMEditor,
  buildNotifyIMTargetFromEditor: buildNotifyIMTargetFromEditor,
  applyNotifyIMEditor: applyNotifyIMEditor,
  saveNotifyIM: saveNotifyIM,
});

  /* ─────────────────────── PWA install hint ─────────────────── */

  S.deferredInstall = null;

  window.addEventListener("beforeinstallprompt", function (event) {
    // Android/Chrome: keep the prompt for an explicit "安装" click instead of
    // letting the mini-infobar disappear without teaching the user why.
    event.preventDefault();
    S.deferredInstall = event;
    renderInstallHint();
  });

  function installHintDismissed() {
    try { return localStorage.getItem("aicli-gw-install-hint-dismissed") === "1"; } catch (e) { return false; }
  }

  function renderInstallHint() {
    var hint = S.el("install-hint");
    if (!hint) { return; }
    if (!S.authedState || installHintDismissed()) { hint.hidden = true; return; }
    var action = S.el("install-hint-action");
    if (S.deferredInstall) {
      S.el("install-hint-text").textContent = "安装到主屏幕后可像 App 一样打开，并在后台收到通知提醒。";
      action.hidden = false;
      hint.hidden = false;
      return;
    }
    if (G.isIOSDevice() && !G.isStandalone()) {
      S.el("install-hint-text").textContent = "iPhone/iPad 需先安装：Safari 分享 → 添加到主屏幕，再从桌面图标打开，后台通知才会生效。";
      action.hidden = true;
      hint.hidden = false;
      return;
    }
    hint.hidden = true;
  }

  S.el("install-hint-dismiss").addEventListener("click", function () {
    S.el("install-hint").hidden = true;
    try { localStorage.setItem("aicli-gw-install-hint-dismissed", "1"); } catch (e) { /* storage unavailable */ }
  });
  S.el("install-hint-action").addEventListener("click", function () {
    var ev = S.deferredInstall;
    S.deferredInstall = null;
    S.el("install-hint").hidden = true;
    if (ev && ev.prompt) { ev.prompt(); }
  });

  /* ─────────────────── 通知设置页交互 ───────────────────────── */

  function ensureNotifyDraft() {
    S.notifyPolicyDraft = S.notifyPolicyDraft || { version: 1, global: {}, sessions: {}, channels: {} };
    S.notifyPolicyDraft.global = S.notifyPolicyDraft.global || {};
    return S.notifyPolicyDraft;
  }

  S.notifyEnabledInput = S.el("notify-global-enabled");
  if (S.notifyEnabledInput) {
    S.notifyEnabledInput.addEventListener("change", function () {
      ensureNotifyDraft().global.muted = !S.notifyEnabledInput.checked;
      G.notifyRefreshDirty();
    });
  }
  S.notifyMinInput = S.el("notify-min-priority");
  if (S.notifyMinInput) {
    S.notifyMinInput.addEventListener("change", function () {
      ensureNotifyDraft().global.min_priority = S.notifyMinInput.value;
      G.renderNotifyPriorityHint();
      G.notifyRefreshDirty();
    });
  }
  // 「已完成」附带助手回复（docs/gateway/08 §5.1）：开关与长度上限都写回草稿，
  // 保存时统一校验（notifyCollectCompletedContent）。
  var notifyCompletedInclude = S.el("notify-completed-include-last-message");
  var notifyCompletedMax = S.el("notify-completed-max-chars");
  var onNotifyCompletedChange = function () { G.notifyCollectCompletedContent(true); };
  if (notifyCompletedInclude) { notifyCompletedInclude.addEventListener("change", onNotifyCompletedChange); }
  if (notifyCompletedMax) { notifyCompletedMax.addEventListener("change", onNotifyCompletedChange); }
  S.notifyQuietAdd = S.el("notify-quiet-add");
  if (S.notifyQuietAdd) {
    S.notifyQuietAdd.addEventListener("click", function () {
      S.notifyQuietTouched = true;
      var first = G.notifyAppendQuietRow({ start: "", end: "" });
      if (first) { first.focus(); }
      G.notifyCollectQuietRows(true);
    });
  }
  S.notifySessionSearch = S.el("notify-session-search");
  if (S.notifySessionSearch) {
    S.notifySessionSearch.addEventListener("input", function () {
      S.notifySessionQuery = S.notifySessionSearch.value || "";
      G.renderNotifyPolicySessions();
    });
  }
  S.notifySessionOnly = S.el("notify-session-only-custom");
  if (S.notifySessionOnly) {
    S.notifySessionOnly.addEventListener("change", function () {
      S.notifySessionOnlyCustom = S.notifySessionOnly.checked;
      G.renderNotifyPolicySessions();
    });
  }
  S.notifySaveBtn = S.el("notify-save");
  if (S.notifySaveBtn) { S.notifySaveBtn.addEventListener("click", G.saveNotifyPolicy); }
  S.notifyResetBtn = S.el("notify-reset");
  if (S.notifyResetBtn) { S.notifyResetBtn.addEventListener("click", G.resetNotifyPolicyDraft); }
  S.notifyTestBtn = S.el("notify-test");
  if (S.notifyTestBtn) {
    S.notifyTestBtn.addEventListener("click", function () {
      var sidebarTest = S.el("push-test");
      if (!sidebarTest) { return; }
      S.notifyTestBtn.disabled = true;
      sidebarTest.click();
      setTimeout(function () { S.notifyTestBtn.disabled = false; }, 1500);
    });
  }
  G.notifyRefreshDirty();

  /* ── 分区锚点（通知设置页）───────────────────────────────────────────
     页面纵向可达 5–6 屏，三个分区之间只能靠滚动。这里用 button + 手动
     scrollIntoView，避免改用 <a href="#..."> 把路由 hash 从 #notifications
     冲掉；滚动时用 IntersectionObserver 高亮当前分区。 */
  (function bindNotifyAnchors() {
    var host = S.el("notify-anchors");
    if (!host) { return; }
    var anchorBtns = Array.prototype.slice.call(host.querySelectorAll(".notify-anchor"));
    if (!anchorBtns.length) { return; }

    function setActive(id) {
      anchorBtns.forEach(function (b) {
        b.classList.toggle("is-active", b.getAttribute("data-anchor") === id);
      });
    }

    anchorBtns.forEach(function (btn) {
      btn.addEventListener("click", function () {
        var target = S.el(btn.getAttribute("data-anchor"));
        if (!target) { return; }
        setActive(btn.getAttribute("data-anchor"));
        target.scrollIntoView({ behavior: "smooth", block: "start" });
      });
    });

    if (typeof IntersectionObserver !== "function") { return; }
    var spy = new IntersectionObserver(function (entries) {
      var best = null;
      entries.forEach(function (entry) {
        if (!entry.isIntersecting) { return; }
        if (!best || entry.intersectionRatio > best.intersectionRatio) { best = entry; }
      });
      if (best) { setActive(best.target.id); }
    }, { rootMargin: "-72px 0px -60% 0px", threshold: [0, 0.25, 0.5, 1] });

    ["notify-sec-global", "notify-sec-bots", "notify-sec-sessions"].forEach(function (id) {
      var sec = S.el(id);
      if (sec) { spy.observe(sec); }
    });
  })();

  /* ── Bot 通道（网关自持 IM 目标，docs/gateway/18 §6.1）─────────────
     与上方通知策略是两份独立配置：策略决定"发不发"，Bot 目标决定"发到
     哪个 IM 会话"。未配置目标时后端不注册通道，行为与以往一致。 */

  function newNotifyIMState() {
    return { config: null, meta: null, busy: false, health: {}, connectorOptions: null };
  }
  S.notifyIMState = newNotifyIMState();

  function clearNotifyIM() {
    S.notifyIMState = newNotifyIMState();
    closeNotifyIMEditor();
    S.el("notify-im-editor-title").textContent = "配置 Bot 目标";
    S.el("notify-im-connector").replaceChildren();
    S.el("notify-im-node").replaceChildren();
    S.el("notify-im-kinds").replaceChildren();
    S.notifyIMKindsSignature = "";
    notifyIMShowError("");
    renderNotifyIMTargets();
  }

  function notifyIMRequest(path, options) {
    var opts = Object.assign({ signal: S.notifyRequests.signal }, options);
    // 走 api() 而不是裸 fetch：IM 目标读写同样受 owner 会话保护，过期时也要
    // 回到登录页，而不是把 401 当成"配置读取失败"。
    return G.api(path, opts).then(function (resp) {
      return resp.text().then(function (text) {
        var data = null;
        if (text) {
          try { data = JSON.parse(text); } catch (e) { data = null; }
        }
        if (!resp.ok) {
          var msg = (data && (data.error || data.message)) || ("HTTP " + resp.status);
          throw new Error(msg);
        }
        return data;
      });
    });
  }

  function notifyIMShowError(msg) {
    var box = S.el("notify-im-error");
    if (!box) { return; }
    if (!msg) {
      box.hidden = true;
      box.textContent = "";
      return;
    }
    box.hidden = false;
    box.textContent = msg;
  }

  function notifyIMEmptyConfig() {
    return { version: 1, targets: [] };
  }

  function notifyIMTargets() {
    if (!S.notifyIMState.config || !S.notifyIMState.config.targets) { return []; }
    return S.notifyIMState.config.targets;
  }

  function notifyIMScopeValuesField() {
    var scope = S.el("notify-im-scope");
    var field = S.el("notify-im-scope-values-field");
    if (!scope || !field) { return; }
    field.hidden = scope.value === "all";
  }

  // populateNotifyIMNodes 把在线节点填进「节点 Bot」下拉（离线快照不进入）。
  function populateNotifyIMNodes() {
    var sel = S.el("notify-im-node");
    if (!sel) { return; }
    var current = sel.value;
    sel.innerHTML = "";
    var nodes = (S.lastNodes || []).filter(function (n) { return n && !n.stale && n.node_id; });
    nodes.forEach(function (n) {
      var opt = document.createElement("option");
      opt.value = n.node_id;
      opt.textContent = (G.nodeDisplayName(n) || n.node_id) + " · " + (n.kind || "agent");
      sel.appendChild(opt);
    });
    if (!nodes.length) {
      var none = document.createElement("option");
      none.value = "";
      none.textContent = "（暂无在线节点）";
      sel.appendChild(none);
    } else if (current) {
      sel.value = current;
    }
  }

  // IM 目标的事件类型：多选复选框，值域与「哪些消息触发通知」同源
  // （/api/notify/policy 的 meta.kinds），不再要求用户手写逗号分隔字符串。
  S.notifyIMKindsSignature = "";

  function notifyKindLabel(kind) {
    var want = G.notifyNormalizeKind(kind);
    var specs = G.notifyPolicyKindsMeta();
    for (var i = 0; i < specs.length; i++) {
      if (G.notifyNormalizeKind(specs[i].kind) === want) { return specs[i].label; }
    }
    return kind;
  }

  function notifyIMCollectKinds() {
    var out = [];
    var host = S.el("notify-im-kinds");
    if (!host) { return out; }
    host.querySelectorAll("input[data-notify-kind]").forEach(function (input) {
      if (input.checked) { out.push(input.getAttribute("data-notify-kind")); }
    });
    return out;
  }

  function notifyIMSyncKindsHint() {
    var hint = S.el("notify-im-kinds-hint");
    if (!hint) { return; }
    var source = S.el("notify-im-source");
    var isNode = !!source && source.value === "node";
    var picked = notifyIMCollectKinds();
    if (picked.length) {
      hint.textContent = "已选：" + picked.map(notifyKindLabel).join("、") + "。";
      return;
    }
    // 空选的语义由后端决定：网关 Bot = 全部事件；节点 Bot = 只发节点本地
    // hook 不发的那两类（避免 approval/question/completed 重复）。
    hint.textContent = isNode
      ? "未勾选 = 节点 Bot 默认只发「出错 / 等待中」（避免与节点本地通知重复）。"
      : "未勾选 = 全部事件。";
  }

  function notifyIMClearKinds() {
    var host = S.el("notify-im-kinds");
    if (host) {
      host.querySelectorAll("input[data-notify-kind]").forEach(function (input) {
        input.checked = false;
      });
    }
    notifyIMSyncKindsHint();
  }

  // renderNotifyIMKinds 按当前 kinds 元数据补齐复选框；元数据不变时只刷新说明，
  // 不会清掉用户已勾选的项（切换来源、重新打开页面都安全）。
  function renderNotifyIMKinds() {
    var host = S.el("notify-im-kinds");
    if (!host) { return; }
    var specs = G.notifyPolicyKindsMeta();
    var signature = JSON.stringify(specs.map(function (spec) { return [spec.kind, spec.label]; }));
    if (signature !== S.notifyIMKindsSignature) {
      // 策略可能晚于 Bot 目标到达，用服务端标签替换默认值时保留已选事件。
      var picked = notifyIMCollectKinds();
      host.textContent = "";
      specs.forEach(function (spec) {
        var label = document.createElement("label");
        label.className = "notify-kind";
        var input = document.createElement("input");
        input.type = "checkbox";
        input.setAttribute("data-notify-kind", spec.kind);
        input.checked = picked.indexOf(spec.kind) !== -1;
        input.addEventListener("change", notifyIMSyncKindsHint);
        var copy = document.createElement("span");
        copy.className = "notify-kind-copy";
        var title = document.createElement("strong");
        title.textContent = spec.label;
        copy.appendChild(title);
        label.appendChild(input);
        label.appendChild(copy);
        host.appendChild(label);
      });
      S.notifyIMKindsSignature = signature;
    }
    notifyIMSyncKindsHint();
  }

  // notifyIMSourceField 切换「网关 Bot / 节点 Bot」的可见字段与说明。
  function notifyIMSourceField() {
    var source = S.el("notify-im-source");
    if (!source) { return; }
    var isNode = source.value === "node";
    var conn = S.el("notify-im-gateway-connector-field");
    var chat = S.el("notify-im-gateway-chat-field");
    var node = S.el("notify-im-node-field");
    if (conn) { conn.hidden = isNode; }
    if (chat) { chat.hidden = isNode; }
    if (node) { node.hidden = !isNode; }
    if (S.authedState) { renderNotifyIMKinds(); }
    var hint = S.el("notify-im-source-hint");
    if (hint) {
      hint.textContent = isNode
        ? "节点 Bot（兼容旧部署）：委托目标节点，用该节点自己的 bot 按本地绑定发送；通知依赖节点在线与节点策略。QQ/微信建议改用连接器页的「复制到网关」。测试需要 scope=sessions 且至少一个会话。"
        : "网关 Bot：由本网关连接器直接发到指定 chat；密钥只在本网关。";
    }
    if (isNode) { populateNotifyIMNodes(); }
  }

  function renderNotifyIMTargets() {
    var host = S.el("notify-im-targets");
    if (!host) { return; }
    // 保留输入焦点：整表重建会打断正在编辑的表单，因此只在渲染后恢复。
    host.textContent = "";
    var targets = notifyIMTargets();
    var empty = S.el("notify-im-empty");
    if (empty) {
      // 配置还没拉回来时别显示"尚未配置"（会误导成"我的目标丢了"）。
      empty.hidden = targets.length > 0 || !S.notifyIMState.config;
    }
    var count = S.el("notify-im-count");
    if (count) {
      count.hidden = targets.length === 0;
      count.textContent = targets.length + " 个目标";
    }
    targets.forEach(function (target, index) {
      var row = document.createElement("div");
      row.className = "notify-im-row";
      row.setAttribute("data-connector-id", target.connector_id || "");

      var main = document.createElement("div");
      main.className = "notify-im-main";

      var title = document.createElement("div");
      title.className = "notify-im-title";
      title.textContent = target.label || target.id;
      main.appendChild(title);

      var sub = document.createElement("div");
      sub.className = "notify-im-sub";
      var scopeText = target.scope === "nodes"
        ? "指定节点：" + (target.nodes || []).join(", ")
        : target.scope === "sessions"
          ? "指定会话：" + (target.sessions || []).join(", ")
          : "全部节点";
      var source = (target.source || "gateway").toLowerCase();
      var kindText = Array.isArray(target.kinds) && target.kinds.length
        ? " · " + target.kinds.map(notifyKindLabel).join("、")
        : "";
      if (source === "node") {
        sub.textContent = "节点 " + (target.node_id || "?") + " → 该节点本地 bot" + kindText + " · " + scopeText;
      } else {
        sub.textContent = "网关 " + (target.connector_id || "?") + " → " + (target.chat || "?") + kindText + " · " + scopeText;
      }
      main.appendChild(sub);

      // 最近一次出站失败（GET /api/notify/im/health）：把"这条为什么没发出去"显示在
      // 目标行上，不必去翻网关日志（例如微信缺 context_token / 源节点离线）。
      var healthMsg = (S.notifyIMState.health || {})[target.connector_id || ""];
      if (healthMsg) {
        var health = document.createElement("div");
        health.className = "notify-im-health";
        health.textContent = "最近发送失败：" + healthMsg;
        main.appendChild(health);
      }
      row.appendChild(main);

      var tools = document.createElement("div");
      tools.className = "toolbar";

      var enabled = document.createElement("label");
      enabled.className = "check-line";
      var box = document.createElement("input");
      box.type = "checkbox";
      // 缺省视为启用（与后端 enabled==null → true 一致）。
      box.checked = target.enabled !== false;
      box.addEventListener("change", function () {
        target.enabled = box.checked;
      });
      enabled.appendChild(box);
      enabled.appendChild(document.createTextNode(" 启用"));
      tools.appendChild(enabled);

      // 「配置」打开该目标自己的配置面（来源/连接/范围/事件类型）。
      var configBtn = document.createElement("button");
      configBtn.type = "button";
      configBtn.className = "btn ghost sm";
      configBtn.textContent = "配置";
      configBtn.addEventListener("click", function () { openNotifyIMEditor(target); });
      tools.appendChild(configBtn);

      var testBtn = document.createElement("button");
      testBtn.type = "button";
      testBtn.className = "btn ghost sm";
      testBtn.textContent = "测试";
      testBtn.addEventListener("click", function () {
        var state = S.notifyIMState;
        if (state.busy) { return; }
        state.busy = true;
        testBtn.disabled = true;
        notifyIMShowError("");
        notifyIMRequest("/api/notify/im/test", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          // 带上完整 target：草稿（尚未保存）也能直接测试。
          body: JSON.stringify({ target_id: target.id, target: target })
        }).then(function () {
          if (state !== S.notifyIMState) { return; }
          G.notify("已发送测试消息：" + (target.label || target.id), "ok");
        }).catch(function (err) {
          if (state !== S.notifyIMState) { return; }
          notifyIMShowError("测试失败：" + err.message);
        }).then(function () {
          state.busy = false;
          testBtn.disabled = false;
        });
      });
      tools.appendChild(testBtn);

      var delBtn = document.createElement("button");
      delBtn.type = "button";
      delBtn.className = "btn ghost sm";
      delBtn.textContent = "移除";
      delBtn.addEventListener("click", function () {
        S.notifyIMState.config.targets.splice(index, 1);
        renderNotifyIMTargets();
      });
      tools.appendChild(delBtn);

      row.appendChild(tools);
      host.appendChild(row);
    });
  }

  function loadNotifyIM() {
    // 未登录时不发这个请求：boot 阶段（登录前）调用会拿到 401，并把
    // 「加载 Bot 通道配置失败：HTTP 401」永久留在「已配置目标」区——登录后也不会
    // 自动重来，看起来像"配置坏了"。改为进「通知设置」页 / 登录后再拉（见
    // applyRoute 与 refreshCurrentView）。
    if (!S.authedState) { return Promise.resolve(); }
    var state = S.notifyIMState;
    return notifyIMRequest("/api/notify/im").then(function (data) {
      if (state !== S.notifyIMState) { return; }
      state.config = (data && data.config) || notifyIMEmptyConfig();
      if (!state.config.targets) { state.config.targets = []; }
      state.meta = (data && data.meta) || null;
      state.connectorOptions = null;
      notifyIMShowError(data && data.warning ? ("配置未生效：" + data.warning) : "");
      populateNotifyIMNodes();
      // 配置从网关重载后，编辑器里可能还停在一个已被替换/删除的目标上：收起它。
      closeNotifyIMEditor();
      renderNotifyIMTargets();
      return loadNotifyIMHealth();
    }).catch(function (err) {
      if (state !== S.notifyIMState) { return; }
      // 会话过期的 401 已由 api() 统一送回登录页，这里不再重复展示原始报错。
      var msg = String((err && err.message) || "");
      notifyIMShowError(/401/.test(msg) ? "" : ("加载 Bot 通道配置失败：" + msg));
    });
  }

  // loadNotifyIMHealth 拉取各网关连接器**最近一次出站失败**
  // （GET /api/notify/im/health），把"这条为什么没发出去"直接显示在目标行上——
  // 否则用户只能去翻 journalctl（例如微信缺 context_token）。
  function loadNotifyIMHealth() {
    var state = S.notifyIMState;
    return notifyIMRequest("/api/notify/im/health").then(function (h) {
      if (state !== S.notifyIMState) { return; }
      state.health = (h && h.errors) || {};
      renderNotifyIMTargets();
    }).catch(function () {
      state.health = {};
    });
  }

  // ── Bot 目标编辑器 ────────────────────────────────────────────
  // 全局「哪些消息触发通知」与单个目标的收件范围是两个层级：这里只编辑「这一个
  // 目标」的来源/连接/范围/事件类型，不把 per-chat 的 kinds 混进全局设置面。
  S.notifyIMEditingId = null;

  function setNotifyIMKindsSelection(kinds) {
    var host = S.el("notify-im-kinds");
    if (!host) { return; }
    var want = {};
    (kinds || []).forEach(function (kind) { want[G.notifyNormalizeKind(kind)] = true; });
    host.querySelectorAll("input[data-notify-kind]").forEach(function (input) {
      input.checked = !!want[G.notifyNormalizeKind(input.getAttribute("data-notify-kind"))];
    });
    notifyIMSyncKindsHint();
  }

  function notifyIMEditorReset() {
    var source = S.el("notify-im-source");
    if (source) { source.value = "gateway"; }
    var connector = S.el("notify-im-connector");
    if (connector) { connector.value = ""; }
    var chat = S.el("notify-im-chat");
    if (chat) { chat.value = ""; }
    var node = S.el("notify-im-node");
    if (node) { node.value = ""; }
    var label = S.el("notify-im-label");
    if (label) { label.value = ""; }
    var scope = S.el("notify-im-scope");
    if (scope) { scope.value = "all"; }
    var values = S.el("notify-im-scope-values");
    if (values) { values.value = ""; }
    notifyIMClearKinds();
    notifyIMScopeValuesField();
    notifyIMSourceField();
  }

  function closeNotifyIMEditor() {
    var box = S.el("notify-im-editor");
    if (box) { box.hidden = true; }
    S.notifyIMEditingId = null;
    notifyIMEditorReset();
  }

  // 目标只能使用网关自身的连接器。打开编辑器才读取下拉框，避免加载整张
  // 连接器管理页及其节点、绑定和 schema；同一次配置载入期间复用选项。
  function ensureGatewayConnectorOptions() {
    var state = S.notifyIMState;
    if (state.connectorOptions) { return state.connectorOptions; }
    var sel = S.el("notify-im-connector");
    sel.disabled = true;
    sel.replaceChildren(new Option("正在读取连接器…", ""));
    var pending = notifyIMRequest("/api/connectors").then(function (data) {
      if (state !== S.notifyIMState || state.connectorOptions !== pending) { return; }
      if (!data || !Array.isArray(data.items)) { throw new Error("未返回连接器列表"); }
      sel.replaceChildren(new Option("选择网关连接器", ""));
      data.items.forEach(function (item) {
        if (!item || !item.id) { return; }
        var label = (item.name || item.id) + "（" + item.provider + "）" +
          (item.runtime_mode === "outbound" ? " · 副本" : "");
        sel.add(new Option(label, item.id));
      });
      sel.disabled = false;
    }).catch(function (err) {
      if (state !== S.notifyIMState || state.connectorOptions !== pending) { return; }
      state.connectorOptions = null;
      sel.replaceChildren(new Option("连接器读取失败，请重新打开编辑器", ""));
      if (!S.el("notify-im-editor").hidden) { notifyIMShowError("连接器读取失败：" + err.message); }
    });
    state.connectorOptions = pending;
    return pending;
  }

  function openNotifyIMEditor(target) {
    var box = S.el("notify-im-editor");
    if (!box) { return; }
    S.notifyIMEditingId = target ? target.id : null;
    notifyIMEditorReset();
    var options = ensureGatewayConnectorOptions();
    var title = S.el("notify-im-editor-title");
    if (title) {
      title.textContent = target ? ("配置目标：" + (target.label || target.id)) : "添加 Bot 目标";
    }
    var mode = S.el("notify-im-editor-mode");
    if (mode) {
      mode.textContent = target ? "编辑" : "新增";
      mode.hidden = false;
    }
    if (target) {
      var isNode = (target.source || "gateway").toLowerCase() === "node";
      var source = S.el("notify-im-source");
      if (source) { source.value = isNode ? "node" : "gateway"; }
      notifyIMSourceField();
      if (isNode) {
        populateNotifyIMNodes();
        var node = S.el("notify-im-node");
        if (node) { node.value = target.node_id || ""; }
      } else {
        var chat = S.el("notify-im-chat");
        if (chat) { chat.value = target.chat || ""; }
        // 连接器下拉是懒加载的：选项到齐后再回填，避免编辑时被清空。
        options.then(function () {
          if (S.notifyIMState.connectorOptions !== options || S.notifyIMEditingId !== target.id) { return; }
          S.el("notify-im-connector").value = target.connector_id || "";
        });
      }
      var label = S.el("notify-im-label");
      if (label) { label.value = target.label || ""; }
      var scope = S.el("notify-im-scope");
      if (scope) { scope.value = target.scope || "all"; }
      notifyIMScopeValuesField();
      var values = S.el("notify-im-scope-values");
      if (values) {
        var list = target.scope === "nodes" ? (target.nodes || [])
          : target.scope === "sessions" ? (target.sessions || []) : [];
        values.value = list.join(", ");
      }
      setNotifyIMKindsSelection(target.kinds);
    }
    box.hidden = false;
    notifyIMShowError("");
    if (box.scrollIntoView) { box.scrollIntoView({ block: "nearest" }); }
  }

  // buildNotifyIMTargetFromEditor 读取编辑器字段并校验；失败返回 null（错误已
  // 显示）。空选事件类型 = 该来源的默认语义（网关=全部，节点=error/waiting）。
  function buildNotifyIMTargetFromEditor() {
    var sourceEl = S.el("notify-im-source");
    var connector = S.el("notify-im-connector");
    var chat = S.el("notify-im-chat");
    var node = S.el("notify-im-node");
    var label = S.el("notify-im-label");
    var scope = S.el("notify-im-scope");
    var values = S.el("notify-im-scope-values");
    if (!sourceEl || !scope) { return null; }
    var source = sourceEl.value === "node" ? "node" : "gateway";
    var scopeValue = scope.value || "all";
    var target = {
      source: source,
      label: (label && label.value ? label.value.trim() : ""),
      scope: scopeValue,
    };
    if (source === "node") {
      var nodeID = (node && node.value ? node.value.trim() : "");
      if (!nodeID) {
        notifyIMShowError("请选择目标节点（节点 Bot 需要在线节点 ID）。");
        return null;
      }
      target.node_id = nodeID;
    } else {
      var connectorID = (connector && connector.value ? connector.value.trim() : "");
      var chatID = (chat && chat.value ? chat.value.trim() : "");
      if (!connectorID || !chatID) {
        notifyIMShowError("连接器 ID 与会话 ID 都是必填项。");
        return null;
      }
      target.connector_id = connectorID;
      target.chat = chatID;
    }
    var kinds = notifyIMCollectKinds();
    if (kinds.length) { target.kinds = kinds; }
    if (scopeValue !== "all") {
      var list = (values && values.value ? values.value : "")
        .split(",").map(function (s) { return s.trim(); })
        .filter(function (s) { return s !== ""; });
      if (list.length === 0) {
        notifyIMShowError("选择「指定节点 / 会话」时必须填写范围明细。");
        return null;
      }
      if (scopeValue === "nodes") { target.nodes = list; } else { target.sessions = list; }
    }
    notifyIMShowError("");
    return target;
  }

  // applyNotifyIMEditor 把编辑器写回目标列表；网关配置仍需「保存到网关」提交。
  function applyNotifyIMEditor() {
    var built = buildNotifyIMTargetFromEditor();
    if (!built) { return; }
    var list = notifyIMTargets();
    if (S.notifyIMEditingId != null) {
      for (var i = 0; i < list.length; i++) {
        if (list[i].id === S.notifyIMEditingId) {
          built.id = S.notifyIMEditingId;
          // 启用开关是列表上的快捷操作，编辑保存不能把它复位。
          built.enabled = list[i].enabled !== false;
          list[i] = built;
          break;
        }
      }
    } else {
      built.id = "t-" + Date.now().toString(36);
      list.push(built);
    }
    closeNotifyIMEditor();
    renderNotifyIMTargets();
  }

  function saveNotifyIM() {
    var state = S.notifyIMState;
    if (state.busy) { return; }
    state.busy = true;
    notifyIMShowError("");
    var payload = { version: 1, targets: notifyIMTargets() };
    notifyIMRequest("/api/notify/im", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    }).then(function (data) {
      if (state !== S.notifyIMState) { return; }
      state.config = (data && data.config) || payload;
      if (!state.config.targets) { state.config.targets = []; }
      renderNotifyIMTargets();
      G.notify("Bot 通道配置已保存", "ok");
    }).catch(function (err) {
      if (state !== S.notifyIMState) { return; }
      notifyIMShowError("保存失败：" + err.message);
    }).then(function () {
      state.busy = false;
    });
  }

  S.notifyIMAddBtn = S.el("notify-im-add");
  if (S.notifyIMAddBtn) { S.notifyIMAddBtn.addEventListener("click", function () { openNotifyIMEditor(null); }); }
  S.notifyIMApplyBtn = S.el("notify-im-apply");
  if (S.notifyIMApplyBtn) { S.notifyIMApplyBtn.addEventListener("click", applyNotifyIMEditor); }
  S.notifyIMCancelBtn = S.el("notify-im-cancel");
  if (S.notifyIMCancelBtn) { S.notifyIMCancelBtn.addEventListener("click", closeNotifyIMEditor); }
  S.notifyIMSaveBtn = S.el("notify-im-save");
  if (S.notifyIMSaveBtn) { S.notifyIMSaveBtn.addEventListener("click", saveNotifyIM); }
  S.notifyIMReloadBtn = S.el("notify-im-reload");
  if (S.notifyIMReloadBtn) { S.notifyIMReloadBtn.addEventListener("click", loadNotifyIM); }
  S.notifyIMScopeSelect = S.el("notify-im-scope");
  if (S.notifyIMScopeSelect) { S.notifyIMScopeSelect.addEventListener("change", notifyIMScopeValuesField); }
  S.notifyIMSourceSelect = S.el("notify-im-source");
  if (S.notifyIMSourceSelect) { S.notifyIMSourceSelect.addEventListener("change", notifyIMSourceField); }
  // 登录前不主动拉 /api/notify/im（会 401 并把错误留在页面上）；改由
  // applyRoute（进「通知设置」页）与 refreshCurrentView 触发，见 loadNotifyIM 的守卫。
