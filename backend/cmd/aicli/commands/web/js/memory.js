// 记忆页签：项目记忆概览、条目列表、项目摘要、抽取/整理路由配置与召回记录。
// 数据源：/web/api/memory（状态 + 摘要 + 配置 + 默认记录）、
//         /web/api/memory/records（过滤/分页记录），配置编辑复用「配置」页签。
// aicli micro web client 前端模块(无构建步骤,由 app.js 入口聚合)。

import { apiFetch, esc, showToast } from "./util.js";

var memoryLoaded = false;
var memoryLoadedSessionID = "";
var memoryCurrentSessionID = "";
var overviewSeq = 0;
var recordsSeq = 0;
var memoryRecordIndex = {};
var memoryCursorStack = [""];
var memoryPage = 1;
var memoryNextCursor = "";
var memoryFiltersBound = false;

var MEMORY_ROUTES = [
  { key: "generation", label: "自动抽取与窗口摘要", emptyProvider: "自动路由", emptyModel: "自动选择" },
  { key: "consolidation", label: "项目摘要", emptyProvider: "继承自动抽取", emptyModel: "继承自动抽取" },
  { key: "dreaming", label: "Dreaming 反思", emptyProvider: "继承整理/抽取", emptyModel: "继承整理/抽取" }
];

function memoryEl(id) { return document.getElementById(id); }

function memoryPanelActive() {
  var panel = memoryEl("tab-memory");
  return !!(panel && panel.classList.contains("active"));
}

function memoryAPI(path) {
  return apiFetch(path, { cache: "no-store" }).then(function (res) {
    return res.json().then(function (body) {
      return { status: res.status, body: body };
    }, function () {
      return { status: res.status, body: null };
    });
  });
}

function memoryErrorText(err) {
  var code = err && err.code ? String(err.code) : "unknown_error";
  var message = err && err.message ? String(err.message) : "";
  return code + (message ? " — " + message : "");
}

function shortMemoryTime(value) {
  var text = String(value || "").trim();
  if (!text) { return ""; }
  return text.replace("T", " ").replace("Z", "").slice(0, 19);
}

function memoryStatusBadge(status) {
  var value = String(status || "").trim();
  if (!value) { return ""; }
  return '<span class="memory-badge memory-badge-' + esc(value) + '">' + esc(value) + "</span>";
}

function memoryBadges(record) {
  var html = memoryStatusBadge(record && record.status);
  if (record && record.kind) {
    html += '<span class="memory-badge memory-badge-kind">' + esc(record.kind) + "</span>";
  }
  if (record && record.pinned) {
    html += '<span class="memory-badge memory-badge-pinned">固定</span>';
  }
  if (record && record.freshness_status && record.freshness_status !== "fresh") {
    html += '<span class="memory-badge memory-badge-stale">' + esc(record.freshness_status) + "</span>";
  }
  if (record && record.archived) {
    html += '<span class="memory-badge memory-badge-archived">已归档</span>';
  }
  return html;
}

// ---- 载入与刷新 ----

export function loadMemory(force) {
  var sessionChanged = memoryLoadedSessionID !== memoryCurrentSessionID;
  if (memoryLoaded && !force && !sessionChanged) { return; }
  ensureMemoryFiltersBound();
  memoryLoaded = true;
  refreshMemory();
}

export function refreshMemory() {
  memoryLoadedSessionID = memoryCurrentSessionID;
  resetMemoryPagination();
  loadMemoryOverview();
  loadMemoryRecords();
}

export function refreshMemoryIfActive() {
  if (!memoryPanelActive()) { return; }
  refreshMemory();
}

// 配置页签保存 memory.mode / 路由后调用：让下一次进入记忆页签重新拉取，
// 避免继续显示保存前的模式与配置。
export function invalidateMemory() {
  memoryLoaded = false;
}

// 会话同步（sessions.js 拿到 current_session_id 时调用）。记忆条目本身是项目级，
// 但召回记录与摘要运行时属于当前会话；切换会话后按会话 id 判定是否过期。
export function syncMemorySession(sessionID) {
  var next = sessionID || "";
  if (next === memoryCurrentSessionID) { return; }
  memoryCurrentSessionID = next;
  if (!memoryLoaded) { return; }
  if (memoryLoadedSessionID === next) { return; }
  if (memoryPanelActive()) { refreshMemory(); }
}

// ---- 概览、摘要、配置、召回 ----

function loadMemoryOverview() {
  var seq = ++overviewSeq;
  memoryAPI("/web/api/memory").then(function (result) {
    if (seq !== overviewSeq) { return; }
    if (result.status !== 200) {
      renderMemoryOverviewError(result.body && result.body.error);
      return;
    }
    renderMemoryOverview(result.body || {});
  }).catch(function (err) {
    if (seq !== overviewSeq) { return; }
    renderMemoryOverviewError({ code: "network_error", message: String(err && err.message || err) });
  });
}

function renderMemoryOverviewError(err) {
  var statusEl = memoryEl("memory-status");
  if (statusEl) { statusEl.textContent = "记忆概览加载失败: " + memoryErrorText(err); }
  var modeEl = memoryEl("memory-mode");
  if (modeEl) { modeEl.textContent = "不可用"; modeEl.className = "memory-chip memory-chip-off"; }
  // A refresh may follow a session switch. Do not retain the last snapshot.
  var cards = memoryEl("memory-cards");
  if (cards) { cards.textContent = ""; }
  renderMemorySummary({ text: "项目摘要不可用" });
  renderMemoryRecall(null, true);
}

function renderMemoryOverview(payload) {
  var available = payload.available !== false;
  var mode = String(payload.mode || "off");
  var configMode = String(payload.config_mode || (payload.config && payload.config.mode) || "off");
  var modeMismatch = configMode !== mode;
  var status = payload.status || {};
  var summary = status.summary || {};
  var reason = String(payload.reason || "");

  var modeEl = memoryEl("memory-mode");
  if (modeEl) {
    modeEl.textContent = "运行 " + mode + (modeMismatch ? " · 配置 " + configMode : "");
    modeEl.className = "memory-chip " + (available ? "memory-chip-on" : "memory-chip-off");
    modeEl.title = modeMismatch
      ? "当前运行中的 memory runtime 模式为 " + mode + "，runtime.yaml 合并后的配置模式为 " + configMode
      : "当前运行模式与配置一致";
  }
  var workspaceEl = memoryEl("memory-workspace");
  if (workspaceEl) {
    var workspace = String(payload.workspace_path || "");
    workspaceEl.textContent = workspace ? "记忆目录: " + workspace : "";
    workspaceEl.title = workspace ? "当前项目记忆目录: " + workspace : "当前项目记忆目录";
  }

  var statusEl = memoryEl("memory-status");
  if (statusEl) {
    if (!available) {
      if (configMode !== "off") {
        statusEl.textContent = "当前运行中的 memory runtime 未启用（运行 mode=" + mode +
          "），但合并后的配置文件 mode=" + configMode +
          "。需要重启服务或新建会话使配置生效；「配置」页签已显示该配置值。";
        statusEl.className = "memory-status memory-status-warn";
      } else {
        statusEl.textContent = "记忆未启用（mode=" + mode + (reason ? " · " + reason : "") +
          "）。可在「配置」页签的 Memory 配置区块设置 memory.mode=off|shadow|on。";
        statusEl.className = "memory-status memory-status-off";
      }
    } else {
      var consolidation = payload.consolidation && payload.consolidation.enabled ? "on" : "off";
      var backend = status.search_backend ? " · 搜索 " + status.search_backend : "";
      var mismatch = modeMismatch
        ? " · 配置文件 mode=" + configMode + "（重启/新会话后生效）"
        : "";
      statusEl.textContent = "trigger=" + String(payload.trigger || "-") +
        " · consolidation=" + consolidation + backend +
        " · project_key=" + String(payload.project_key || "-") + mismatch;
      statusEl.className = "memory-status" + (modeMismatch ? " memory-status-warn" : "");
    }
  }

  var projectUnavailable = available && (!payload.status || status.fallback);
  renderMemoryCards(payload, projectUnavailable);
  renderMemorySummary(projectUnavailable ? { text: "项目摘要不可用" } : summary);
  renderMemoryConfig(payload.config || {}, payload.memory_config_path || "");
  renderMemoryRecall(projectUnavailable ? null : (payload.recall_traces || []), available);
}

function renderMemoryCards(payload, projectUnavailable) {
  var el = memoryEl("memory-cards");
  if (!el) { return; }
  if (payload.available === false) { el.textContent = ""; return; }
  var status = payload.status || {};
  var byStatus = status.by_status || {};
  var byFreshness = status.by_freshness || {};
  var extraction = status.extraction || {};
  var jobs = payload.jobs || {};
  var summary = status.summary || {};
  var cards = [
    { label: "记忆总数", value: status.total || 0 },
    { label: "活跃", value: byStatus.active || 0 },
    { label: "候选", value: byStatus.candidate || 0 },
    { label: "已固定", value: status.pinned_count || 0 },
    { label: "陈旧", value: byFreshness.stale || 0 },
    { label: "抽取待处理", value: extraction.pending_jobs || 0 },
    { label: "抽取死信", value: extraction.dead_letter_jobs || 0 },
    { label: "任务阻塞", value: jobs.blocked_jobs || 0 },
    { label: "摘要修订", value: summary.revision || 0 }
  ];
  el.innerHTML = projectUnavailable ? "" : cards.map(function (card) {
    return '<div class="memory-card"><div class="memory-card-value">' + esc(String(card.value)) +
      '</div><div class="memory-card-label">' + esc(card.label) + "</div></div>";
  }).join("");
  var backlog = payload.backlog || {};
  var receipts = backlog.receipts;
  var lines = [];
  if (projectUnavailable) {
    lines.push("项目记忆库不可用。请检查本工作区的存储配置和读取权限。");
  }
  if (!receipts) {
    lines.push("回执数据不可用。请检查本工作区的会话库是否已挂载。");
  } else {
    lines.push("回执 " + receipts.scanned + " 份（" + (receipts.complete ? "全量" : "部分") +
      "，上限 " + receipts.limit + "，先取最老待处理，再取最新已物化）");
    var states = receipts.by_state || {};
    lines.push("已捕获 " + (states.captured || 0) + " · 物化中 " + (states.materializing || 0) +
      " · 已延期 " + (states.deferred || 0) + " · 已物化 " + (states.materialized || 0));
    if (receipts.outcomes_available) {
      lines.push("到期 " + receipts.due + " · 未到期 " + receipts.not_due + " · 最长等待 " +
        receipts.oldest_wait_seconds + " 秒 · 策略排除 " + receipts.policy_excluded + " · 待核验 " + receipts.manual_review);
      lines.push("尚未建 Job " + receipts.no_job + "（延期 " + receipts.deferred_no_job +
        "） · 已建待确认 " + receipts.ack_pending + " · 抽取失败 " + receipts.failed +
        " · 零候选 " + receipts.zero_candidates + " · 有候选 " + receipts.with_candidates +
        " · 缺少输出回执 " + receipts.missing_output);
      if (receipts.materialization_p95_ms != null) {
        lines.push("物化延迟 p95：" + receipts.materialization_p95_ms + " 毫秒");
      }
    } else {
      lines.push("回执与项目任务关联不可用");
    }
    Object.keys(receipts.deferred_reasons || {}).forEach(function (key) {
      lines.push("延期原因：" + key + " × " + receipts.deferred_reasons[key]);
    });
  }
  if (backlog.promoted != null) { lines.push("项目留存晋升记录 " + backlog.promoted); }
  lines.push(backlog.jobs_available ? "Job 积压 " + backlog.scanned + "（按状态取最新，每种状态上限 " +
    backlog.limit + "，" + (backlog.jobs_complete ? "全量" : "部分") + "，不与回执相加）" : "Job 数据不可用");
  el.insertAdjacentHTML("beforeend", '<section class="memory-card memory-diagnostics" aria-label="记忆写入诊断">' +
    lines.map(function (line) { return "<div>" + esc(line) + "</div>"; }).join("") + "</section>");
}

function renderMemorySummary(summary) {
  var metaEl = memoryEl("memory-summary-meta");
  var textEl = memoryEl("memory-summary-text");
  var meta = [];
  if (summary.revision) { meta.push("rev " + summary.revision); }
  if (summary.status) { meta.push(String(summary.status)); }
  if (summary.freshness) { meta.push(String(summary.freshness)); }
  if (summary.generated_at) { meta.push(shortMemoryTime(summary.generated_at)); }
  if (summary.model) { meta.push("model " + summary.model); }
  if (summary.source_count) { meta.push(summary.source_count + " 个来源"); }
  if (summary.token_estimate) { meta.push("~" + summary.token_estimate + " tokens"); }
  if (metaEl) { metaEl.textContent = meta.join(" · "); }
  if (textEl) {
    textEl.textContent = summary.text || "（暂无项目摘要；consolidation 阶段生成后会显示在这里）";
  }
}

function renderMemoryConfig(config, path) {
  var pathEl = memoryEl("memory-config-path");
  if (pathEl) {
    pathEl.textContent = path;
    pathEl.title = path ? "记忆路由写入: " + path : "runtime.yaml";
  }
  var el = memoryEl("memory-config-routes");
  if (!el) { return; }
  var html = "";
  var mode = String(config.mode || "off").trim();
  var modeLabel = mode === "on" ? "抽取并注入" : (mode === "shadow" ? "抽取/观察，不注入" : "关闭");
  var toolsEnabled = !!(config.tools && config.tools.enabled);
  var toolsLabel = !toolsEnabled
    ? "关闭"
    : (mode === "on" ? "启用" : "已开启（mode≠on，不生效）");
  html += '<div class="memory-config-route">';
  html += '<div class="memory-config-route-title">Memory 模式</div>';
  html += '<div class="memory-config-row"><span>mode</span><code>' + esc(mode || "off") + "</code></div>";
  html += '<div class="memory-config-row"><span>tools.enabled</span><code>' + esc(toolsEnabled ? "true" : "false") + "</code></div>";
  html += '<div class="memory-config-row"><span>记忆工具</span><code>' + esc(toolsLabel) + "</code></div>";
  html += '<div class="memory-config-row"><span>说明</span><code>' + esc(modeLabel) + "</code></div>";
  html += "</div>";
  MEMORY_ROUTES.forEach(function (stage) {
    var route = config[stage.key] || {};
    var provider = String(route.provider || "").trim();
    var model = String(route.model || "").trim();
    var reasoning = String(route.reasoning_effort || "").trim();
    html += '<div class="memory-config-route">';
    html += '<div class="memory-config-route-title">' + esc(stage.label) + "</div>";
    html += '<div class="memory-config-row"><span>Provider</span><code>' +
      esc(provider || stage.emptyProvider) + "</code></div>";
    html += '<div class="memory-config-row"><span>Model</span><code>' +
      esc(model || stage.emptyModel) + "</code></div>";
    html += '<div class="memory-config-row"><span>Reasoning</span><code>' +
      esc(reasoning || "默认") + "</code></div>";
    html += "</div>";
  });
  el.innerHTML = html;
}

function renderMemoryRecall(traces, available) {
  var countEl = memoryEl("memory-recall-count");
  var listEl = memoryEl("memory-recall-list");
  if (!listEl) { return; }
  if (traces === null) {
    if (countEl) { countEl.textContent = "不可用"; }
    listEl.innerHTML = '<div class="memory-empty">召回记录不可用，请检查项目记忆库后刷新。</div>';
    return;
  }
  if (!available) {
    if (countEl) { countEl.textContent = "未启用"; }
    listEl.innerHTML = '<div class="memory-empty">memory.mode=off 时不记录召回轨迹。</div>';
    return;
  }
  if (countEl) { countEl.textContent = traces.length ? traces.length + " 条" : "0 条"; }
  if (!traces.length) {
    listEl.innerHTML = '<div class="memory-empty">当前会话暂无召回记录（需开启 recall trace 且发生过记忆注入）。</div>';
    return;
  }
  var rows = traces.map(function (trace) {
    var injected = trace.injected ? "已注入" : "未注入";
    var selected = Array.isArray(trace.selected_ids) ? trace.selected_ids.length : 0;
    return '<div class="memory-recall-row">' +
      '<span class="memory-recall-time">' + esc(shortMemoryTime(trace.created_at) || "-") + "</span>" +
      '<span class="memory-recall-turn">' + esc(trace.turn_id || "-") + "</span>" +
      '<span class="memory-recall-counts">候选 ' + esc(String(trace.candidate_count || 0)) +
        " · 过滤 " + esc(String(trace.filtered_count || 0)) +
        " · 选中 " + esc(String(selected)) + "</span>" +
      '<span class="memory-recall-tokens">~' + esc(String(trace.token_estimate || 0)) +
        " / " + esc(String(trace.token_budget || 0)) + " tokens</span>" +
      '<span class="memory-recall-injected' + (trace.injected ? " is-injected" : "") + '">' +
        esc(injected) + "</span></div>";
  });
  listEl.innerHTML = rows.join("");
}

// ---- 记忆条目列表与分页 ----

function resetMemoryPagination() {
  memoryCursorStack = [""];
  memoryPage = 1;
  memoryNextCursor = "";
  updateMemoryPager();
}

function updateMemoryPager(pageCount) {
  var prev = memoryEl("memory-prev-btn");
  var next = memoryEl("memory-next-btn");
  var label = memoryEl("memory-page-label");
  if (prev) { prev.disabled = memoryPage <= 1; }
  if (next) { next.disabled = !memoryNextCursor; }
  if (label) {
    label.textContent = "第 " + memoryPage + " 页" +
      (typeof pageCount === "number" ? " · 本页 " + pageCount + " 条" : "");
  }
}

function memoryFilterParams() {
  var params = new URLSearchParams();
  var qEl = memoryEl("memory-filter-q");
  var statusEl = memoryEl("memory-filter-status");
  var kindEl = memoryEl("memory-filter-kind");
  var limitEl = memoryEl("memory-filter-limit");
  var q = qEl ? String(qEl.value || "").trim() : "";
  var status = statusEl ? String(statusEl.value || "").trim() : "";
  var kind = kindEl ? String(kindEl.value || "").trim() : "";
  var limit = limitEl ? parseInt(limitEl.value, 10) : 50;
  if (!limit || limit <= 0) { limit = 50; }
  if (q) { params.set("q", q); }
  if (status === "pinned") {
    params.set("pinned", "1");
  } else if (status) {
    params.set("status", status);
  }
  if (kind) { params.set("kind", kind); }
  params.set("limit", String(limit));
  var cursor = memoryCursorStack[memoryPage - 1] || "";
  if (cursor) { params.set("cursor", cursor); }
  return params;
}

function loadMemoryRecords() {
  var listEl = memoryEl("memory-list");
  var errorEl = memoryEl("memory-filter-error");
  if (!listEl) { return; }
  var seq = ++recordsSeq;
  if (errorEl) { errorEl.textContent = ""; }
  listEl.innerHTML = '<div class="memory-empty">加载中…</div>';
  updateMemoryPager();
  var params = memoryFilterParams();
  memoryAPI("/web/api/memory/records?" + params.toString()).then(function (result) {
    if (seq !== recordsSeq) { return; }
    if (result.status !== 200) {
      renderMemoryRecordsError(result.body && result.body.error);
      return;
    }
    renderMemoryRecords(result.body || {});
  }).catch(function (err) {
    if (seq !== recordsSeq) { return; }
    renderMemoryRecordsError({ code: "network_error", message: String(err && err.message || err) });
  });
}

function renderMemoryRecordsError(err) {
  var listEl = memoryEl("memory-list");
  var errorEl = memoryEl("memory-filter-error");
  var text = "记忆条目加载失败: " + memoryErrorText(err);
  if (errorEl) { errorEl.textContent = text; }
  if (listEl) { listEl.innerHTML = '<div class="memory-empty memory-error">' + esc(text) + "</div>"; }
}

function renderMemoryRecords(body) {
  var listEl = memoryEl("memory-list");
  var countEl = memoryEl("memory-count");
  var backendEl = memoryEl("memory-filter-backend");
  var items = Array.isArray(body.items) ? body.items : [];
  memoryRecordIndex = {};
  memoryNextCursor = body.next_cursor || "";
  if (countEl) { countEl.textContent = "本页 " + items.length + " 条"; }
  if (backendEl) {
    backendEl.textContent = body.search_backend ? "搜索: " + body.search_backend : "";
  }
  updateMemoryPager(items.length);
  if (!listEl) { return; }
  if (body.available === false) {
    var configMode = String(body.config_mode || "");
    if (configMode && configMode !== "off") {
      listEl.innerHTML = '<div class="memory-empty">当前运行中的 memory runtime 未启用（运行 mode=' +
        esc(String(body.mode || "off")) + "），合并后的配置为 " + esc(configMode) +
        "；重启服务或新建会话后这里会显示记忆条目。</div>";
    } else {
      listEl.innerHTML = '<div class="memory-empty">记忆未启用（mode=' + esc(String(body.mode || "off")) +
        "）。开启 memory.mode 后这里会显示当前项目的记忆条目。</div>";
    }
    return;
  }
  if (!items.length) {
    var statusEl = memoryEl("memory-filter-status");
    var selectedStatus = statusEl ? String(statusEl.value || "") : "";
    var hint = selectedStatus
      ? "当前筛选条件下没有记忆条目。"
      : "当前项目暂无活跃记忆；可将状态切换为「候选」查看待审核记忆，或在对话中触发记忆抽取。";
    listEl.innerHTML = '<div class="memory-empty">' + esc(hint) + "</div>";
    return;
  }
  var rows = [];
  for (var i = 0; i < items.length; i++) {
    memoryRecordIndex[items[i].id] = items[i];
    rows.push(renderMemoryRow(items[i]));
  }
  listEl.innerHTML = rows.join("");
  var nodes = listEl.querySelectorAll(".memory-row");
  for (var n = 0; n < nodes.length; n++) {
    nodes[n].addEventListener("click", function (event) {
      var id = event.currentTarget.getAttribute("data-memory-id");
      openMemoryDetail(memoryRecordIndex[id]);
    });
  }
}

function renderMemoryRow(record) {
  var title = String(record.title || "").trim();
  var text = String(record.text || "").trim();
  var tags = Array.isArray(record.tags) ? record.tags : [];
  var meta = [];
  if (record.updated_at) { meta.push(shortMemoryTime(record.updated_at)); }
  if (record.source_kind) { meta.push(record.source_kind); }
  if (record.confidence) { meta.push("confidence " + Number(record.confidence).toFixed(2)); }
  if (record.revision) { meta.push("rev " + record.revision); }
  if (record.use_count) { meta.push("used " + record.use_count); }
  var tagHtml = tags.map(function (tag) {
    return '<span class="memory-tag">' + esc(tag) + "</span>";
  }).join("");
  return '<button class="memory-row" type="button" data-memory-id="' + esc(record.id) + '">' +
    '<span class="memory-row-head">' +
      '<span class="memory-badges">' + memoryBadges(record) + "</span>" +
      '<span class="memory-row-time">' + esc(shortMemoryTime(record.updated_at)) + "</span>" +
    "</span>" +
    (title ? '<span class="memory-row-title">' + esc(title) + "</span>" : "") +
    '<span class="memory-row-text">' + esc(text || "（空内容）") + "</span>" +
    (tagHtml ? '<span class="memory-tags">' + tagHtml + "</span>" : "") +
    (meta.length ? '<span class="memory-row-meta">' + esc(meta.join(" · ")) + "</span>" : "") +
    "</button>";
}

// ---- 详情弹层 ----

function openMemoryDetail(record) {
  if (!record) { return; }
  var overlay = memoryEl("memory-detail-overlay");
  var titleEl = memoryEl("memory-detail-title");
  var badgesEl = memoryEl("memory-detail-badges");
  var bodyEl = memoryEl("memory-detail-body");
  if (!overlay || !bodyEl) { return; }
  if (titleEl) {
    titleEl.textContent = record.title || ("记忆 " + String(record.id || "").slice(0, 12));
  }
  if (badgesEl) { badgesEl.innerHTML = memoryBadges(record); }

  var metaRows = [];
  function add(label, value) {
    var text = String(value === null || value === undefined ? "" : value).trim();
    if (!text) { return; }
    metaRows.push('<div class="memory-detail-field"><span>' + esc(label) +
      '</span><code>' + esc(text) + "</code></div>");
  }
  add("ID", record.id);
  add("Kind", record.kind);
  add("Status", record.status);
  add("Freshness", record.freshness_status);
  add("Project", record.project_key);
  add("Scope", [record.scope_kind, record.scope_key].filter(Boolean).join(" / "));
  add("Confidence", record.confidence ? Number(record.confidence).toFixed(2) : "");
  add("Sensitivity", record.sensitivity);
  add("Retention", record.retention_class);
  add("Source kind", record.source_kind);
  add("Source session", record.source_session_id);
  add("Source turn", record.source_turn_id);
  add("Trust", [record.trust_level, record.trust_reason].filter(Boolean).join(" · "));
  add("Feedback", record.feedback_score ? String(record.feedback_score) : "");
  add("Revision", record.revision);
  add("Created", shortMemoryTime(record.created_at));
  add("Updated", shortMemoryTime(record.updated_at));
  add("Last used", shortMemoryTime(record.last_used_at));
  add("Use count", record.use_count);
  add("Valid from", shortMemoryTime(record.valid_from));
  add("Valid until", shortMemoryTime(record.valid_until));
  add("Stale reason", record.stale_reason);
  add("Archived", record.archived ? "yes" : "");

  var html = '<div class="memory-detail-grid">' + metaRows.join("") + "</div>";
  if (record.summary) {
    html += '<section class="memory-detail-section"><div class="memory-detail-section-title">摘要</div>' +
      '<pre class="memory-detail-pre">' + esc(record.summary) + "</pre></section>";
  }
  html += '<section class="memory-detail-section"><div class="memory-detail-section-title">内容</div>' +
    '<pre class="memory-detail-pre memory-detail-text">' + esc(record.text || "") + "</pre></section>";
  if (Array.isArray(record.source_refs) && record.source_refs.length) {
    html += '<section class="memory-detail-section"><div class="memory-detail-section-title">来源引用</div>' +
      '<ul class="memory-detail-refs">' + record.source_refs.map(function (ref) {
        return "<li><code>" + esc(ref) + "</code></li>";
      }).join("") + "</ul></section>";
  }
  bodyEl.innerHTML = html;
  overlay.classList.add("active");
}

function closeMemoryDetail() {
  var overlay = memoryEl("memory-detail-overlay");
  if (overlay) { overlay.classList.remove("active"); }
}

// ---- 交互绑定 ----

function applyMemoryFilters() {
  resetMemoryPagination();
  loadMemoryRecords();
}

function resetMemoryFilters() {
  var qEl = memoryEl("memory-filter-q");
  var statusEl = memoryEl("memory-filter-status");
  var kindEl = memoryEl("memory-filter-kind");
  var limitEl = memoryEl("memory-filter-limit");
  if (qEl) { qEl.value = ""; }
  if (statusEl) { statusEl.value = ""; }
  if (kindEl) { kindEl.value = ""; }
  if (limitEl) { limitEl.value = "50"; }
  applyMemoryFilters();
}

function ensureMemoryFiltersBound() {
  if (memoryFiltersBound) { return; }
  memoryFiltersBound = true;
  var applyBtn = memoryEl("memory-filter-apply-btn");
  var resetBtn = memoryEl("memory-filter-reset-btn");
  var statusEl = memoryEl("memory-filter-status");
  var limitEl = memoryEl("memory-filter-limit");
  var qEl = memoryEl("memory-filter-q");
  var kindEl = memoryEl("memory-filter-kind");
  if (applyBtn) { applyBtn.addEventListener("click", applyMemoryFilters); }
  if (resetBtn) { resetBtn.addEventListener("click", resetMemoryFilters); }
  if (statusEl) { statusEl.addEventListener("change", applyMemoryFilters); }
  if (limitEl) { limitEl.addEventListener("change", applyMemoryFilters); }
  [qEl, kindEl].forEach(function (input) {
    if (!input) { return; }
    input.addEventListener("keydown", function (event) {
      if (event.key === "Enter") {
        event.preventDefault();
        applyMemoryFilters();
      }
    });
  });
  var prevBtn = memoryEl("memory-prev-btn");
  var nextBtn = memoryEl("memory-next-btn");
  if (prevBtn) {
    prevBtn.addEventListener("click", function () {
      if (memoryPage <= 1) { return; }
      memoryPage--;
      loadMemoryRecords();
    });
  }
  if (nextBtn) {
    nextBtn.addEventListener("click", function () {
      if (!memoryNextCursor) { return; }
      if (memoryCursorStack.length > memoryPage) {
        memoryCursorStack[memoryPage] = memoryNextCursor;
      } else {
        memoryCursorStack.push(memoryNextCursor);
      }
      memoryPage++;
      loadMemoryRecords();
    });
  }
}

function openMemoryConfig() {
  var tabBtn = memoryEl("tab-config-btn");
  if (tabBtn) { tabBtn.click(); }
  setTimeout(function () {
    var section = memoryEl("config-memory-section");
    if (section && section.scrollIntoView) {
      section.scrollIntoView({ block: "start", behavior: "smooth" });
    }
    showToast("已切换到配置页签的 Memory Provider 区块");
  }, 180);
}

export function initMemory() {
  ensureMemoryFiltersBound();
  var refreshBtn = memoryEl("memory-refresh-btn");
  if (refreshBtn) {
    refreshBtn.addEventListener("click", function () { refreshMemory(); });
  }
  var configBtn = memoryEl("memory-config-edit-btn");
  if (configBtn) { configBtn.addEventListener("click", openMemoryConfig); }

  var overlay = memoryEl("memory-detail-overlay");
  if (overlay && overlay.parentNode !== document.body) {
    document.body.appendChild(overlay);
  }
  var closeBtn = memoryEl("memory-detail-close");
  if (closeBtn) { closeBtn.addEventListener("click", closeMemoryDetail); }
  if (overlay) {
    overlay.addEventListener("click", function (event) {
      if (event.target === overlay) { closeMemoryDetail(); }
    });
  }
  document.addEventListener("keydown", function (event) {
    if (event.key === "Escape") { closeMemoryDetail(); }
  });
}
