// Mermaid 图表渲染：懒加载 vendor/mermaid.min.js，把落定后的 ```mermaid 围栏渲染为 SVG。
// aicli micro web client 前端模块(拆分自 app.js,无构建步骤,由 app.js 入口聚合)。
//
// 约定：
//   - 流式气泡 #stream-msg 内的 Mermaid 块只显示源码，不触发渲染；回合落定后
//     权威快照写入 #screen，再由本模块接管。
//   - 运行时按需加载，未出现图表时不下载 5.5MB 的 Mermaid UMD 资产。
//   - Mermaid 以 securityLevel=strict 运行；失败时回退显示源码，不让一条坏图
//     破坏整段对话渲染。

import { showToast } from "./util.js";

var MERMAID_VERSION = "12.4.1";
var MERMAID_SCRIPT_URL = new URL(
  "./vendor/mermaid.min.js?v=" + MERMAID_VERSION,
  import.meta.url,
).href;

var mermaidPromise = null;
var renderSeq = 0;
var viewportObserver = null;
var scanScheduled = false;
var themeScheduled = false;
var initialized = false;

function raf(fn) {
  if (typeof window !== "undefined" && typeof window.requestAnimationFrame === "function") {
    window.requestAnimationFrame(fn);
    return;
  }
  setTimeout(fn, 16);
}

function getGlobalMermaid() {
  var runtime = globalThis.mermaid;
  if (!runtime) { return null; }
  if (typeof runtime.initialize !== "function" || typeof runtime.render !== "function") {
    return null;
  }
  return runtime;
}

function loadMermaid() {
  var existing = getGlobalMermaid();
  if (existing) { return Promise.resolve(existing); }
  if (mermaidPromise) { return mermaidPromise; }

  mermaidPromise = new Promise(function (resolve, reject) {
    var script = document.createElement("script");
    script.async = true;
    script.dataset.aicliMermaid = "true";
    script.src = MERMAID_SCRIPT_URL;
    script.onload = function () {
      var runtime = getGlobalMermaid();
      if (runtime) {
        resolve(runtime);
        return;
      }
      script.remove();
      reject(new Error("Mermaid 运行时未初始化"));
    };
    script.onerror = function () {
      script.remove();
      reject(new Error("Mermaid 运行时加载失败"));
    };
    document.head.appendChild(script);
  }).catch(function (error) {
    // 允许下一次可见图表重试；失败脚本已从 DOM 移除。
    mermaidPromise = null;
    throw error;
  });
  return mermaidPromise;
}

function resolvedTheme() {
  var root = document.documentElement;
  if (root.classList.contains("light")) { return "light"; }
  if (root.classList.contains("dark")) { return "dark"; }
  try {
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches
      ? "dark"
      : "light";
  } catch (e) {
    return "dark";
  }
}

function buildConfig(theme) {
  var fontFamily = "";
  try {
    fontFamily = getComputedStyle(document.body).fontFamily || "";
  } catch (e) { /* ignore */ }
  return {
    startOnLoad: false,
    // strict 会清洗生成的 SVG/HTML 并禁用图内点击处理器；模型生成内容不能放宽。
    securityLevel: "strict",
    suppressErrorRendering: true,
    htmlLabels: false,
    logLevel: "fatal",
    maxEdges: 500,
    maxTextSize: 50000,
    theme: theme === "light" ? "neutral" : "dark",
    darkMode: theme === "dark",
    fontFamily: fontFamily || "monospace",
  };
}

function blockSource(block) {
  var sourceEl = block.querySelector(".mermaid-source");
  return sourceEl ? sourceEl.textContent : "";
}

function setLoading(block, theme) {
  block.setAttribute("data-mermaid-state", "loading");
  block.setAttribute("data-mermaid-theme", theme);
  block.classList.remove("show-source");
  var renderEl = block.querySelector(".mermaid-render");
  if (renderEl) {
    renderEl.innerHTML = '<div class="mermaid-loading">正在渲染图表…</div>';
  }
  var errorEl = block.querySelector(".mermaid-error");
  if (errorEl) {
    errorEl.hidden = true;
    errorEl.textContent = "";
  }
  var toggleBtn = block.querySelector("[data-mermaid-toggle-source]");
  if (toggleBtn) {
    toggleBtn.disabled = true;
    toggleBtn.textContent = "源码";
    toggleBtn.setAttribute("aria-pressed", "false");
  }
}

function showError(block, error) {
  var message = error && error.message ? String(error.message) : String(error || "未知错误");
  message = message.replace(/\s+/g, " ").trim().slice(0, 600);
  var errorEl = block.querySelector(".mermaid-error");
  if (errorEl) {
    errorEl.textContent = "图表渲染失败：" + message;
    errorEl.hidden = false;
  }
  block.setAttribute("data-mermaid-state", "error");
  block.setAttribute("data-mermaid-error", "1");
  var toggleBtn = block.querySelector("[data-mermaid-toggle-source]");
  if (toggleBtn) {
    toggleBtn.disabled = true;
    toggleBtn.textContent = "源码";
    toggleBtn.setAttribute("aria-pressed", "false");
  }
}

function renderBlock(block) {
  if (!block || !block.isConnected) { return; }
  var state = block.getAttribute("data-mermaid-state");
  if (state !== "pending" && state !== "loading") { return; }

  var source = blockSource(block);
  if (!source.trim()) {
    showError(block, new Error("图表定义为空"));
    return;
  }

  var theme = resolvedTheme();
  var token = String(++renderSeq);
  block.setAttribute("data-mermaid-render-seq", token);
  setLoading(block, theme);

  loadMermaid().then(function (mermaid) {
    mermaid.initialize(buildConfig(theme));
    return mermaid.render("aicli-mermaid-" + token, source);
  }).then(function (result) {
    if (!block.isConnected || block.getAttribute("data-mermaid-render-seq") !== token) {
      return;
    }
    if (!result || typeof result.svg !== "string" || !result.svg) {
      throw new Error("Mermaid 未返回 SVG");
    }
    var renderEl = block.querySelector(".mermaid-render");
    if (!renderEl) { return; }
    renderEl.innerHTML = result.svg;
    var errorEl = block.querySelector(".mermaid-error");
    if (errorEl) {
      errorEl.hidden = true;
      errorEl.textContent = "";
    }
    block.removeAttribute("data-mermaid-error");
    block.setAttribute("data-mermaid-state", "ready");
    block.setAttribute("data-mermaid-theme", theme);
    var toggleBtn = block.querySelector("[data-mermaid-toggle-source]");
    if (toggleBtn) {
      toggleBtn.disabled = false;
      toggleBtn.textContent = "源码";
      toggleBtn.setAttribute("aria-pressed", "false");
    }
  }).catch(function (error) {
    if (!block.isConnected || block.getAttribute("data-mermaid-render-seq") !== token) {
      return;
    }
    showError(block, error);
  });
}

function resetBlock(block) {
  block.setAttribute("data-mermaid-state", "pending");
  block.removeAttribute("data-mermaid-error");
  block.classList.remove("show-source");
  var renderEl = block.querySelector(".mermaid-render");
  if (renderEl) {
    renderEl.innerHTML = '<div class="mermaid-loading">正在渲染图表…</div>';
  }
  var errorEl = block.querySelector(".mermaid-error");
  if (errorEl) {
    errorEl.hidden = true;
    errorEl.textContent = "";
  }
  var toggleBtn = block.querySelector("[data-mermaid-toggle-source]");
  if (toggleBtn) {
    toggleBtn.disabled = true;
    toggleBtn.textContent = "源码";
    toggleBtn.setAttribute("aria-pressed", "false");
  }
}

function scheduleBlock(block) {
  if (block.getAttribute("data-mermaid-observed") === "1") { return; }
  block.setAttribute("data-mermaid-observed", "1");
  if (viewportObserver) {
    viewportObserver.observe(block);
    return;
  }
  renderBlock(block);
}

function scanForMermaidBlocks() {
  scanScheduled = false;
  var blocks = document.querySelectorAll(
    '[data-mermaid-block][data-mermaid-state="pending"]',
  );
  for (var i = 0; i < blocks.length; i++) {
    var block = blocks[i];
    // 流式气泡每 tick 重建；未落定内容只显示源码，不触发解析/布局。
    if (block.closest && block.closest("#stream-msg")) { continue; }
    scheduleBlock(block);
  }
}

function scheduleScan() {
  if (scanScheduled) { return; }
  scanScheduled = true;
  raf(scanForMermaidBlocks);
}

function rerenderForTheme() {
  themeScheduled = false;
  var theme = resolvedTheme();
  var blocks = document.querySelectorAll("[data-mermaid-block]");
  for (var i = 0; i < blocks.length; i++) {
    var block = blocks[i];
    var state = block.getAttribute("data-mermaid-state");
    if (state !== "ready" && state !== "loading") { continue; }
    if (state === "ready" && block.getAttribute("data-mermaid-theme") === theme) {
      continue;
    }
    resetBlock(block);
    renderBlock(block);
  }
}

function scheduleThemeRefresh() {
  if (themeScheduled) { return; }
  themeScheduled = true;
  raf(rerenderForTheme);
}

function copyText(text) {
  function fallback() {
    var area = document.createElement("textarea");
    area.value = text;
    area.setAttribute("readonly", "");
    area.style.position = "fixed";
    area.style.top = "-1000px";
    document.body.appendChild(area);
    area.select();
    var ok = false;
    try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
    area.remove();
    showToast(ok ? "图表源码已复制" : "复制失败", ok ? "ok" : "err");
  }

  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(text).then(function () {
      showToast("图表源码已复制");
    }, fallback);
    return;
  }
  fallback();
}

function toggleSource(button) {
  var block = button.closest ? button.closest("[data-mermaid-block]") : null;
  if (!block) { return; }
  var show = !block.classList.contains("show-source");
  block.classList.toggle("show-source", show);
  button.textContent = show ? "图表" : "源码";
  button.setAttribute("aria-pressed", show ? "true" : "false");
}

function onDocumentClick(event) {
  var target = event.target;
  if (!target || !target.closest) { return; }
  var copyBtn = target.closest("[data-mermaid-copy]");
  if (copyBtn) {
    var block = copyBtn.closest("[data-mermaid-block]");
    if (block) {
      event.preventDefault();
      copyText(blockSource(block));
    }
    return;
  }
  var toggleBtn = target.closest("[data-mermaid-toggle-source]");
  if (toggleBtn && !toggleBtn.disabled) {
    event.preventDefault();
    toggleSource(toggleBtn);
  }
}

function initViewportObserver() {
  if (typeof IntersectionObserver !== "function") { return; }
  viewportObserver = new IntersectionObserver(function (entries) {
    entries.forEach(function (entry) {
      if (!entry.isIntersecting) { return; }
      viewportObserver.unobserve(entry.target);
      renderBlock(entry.target);
    });
  }, { rootMargin: "200px 0px" });
}

function initDomObserver() {
  if (typeof MutationObserver !== "function" || !document.body) { return; }
  var observer = new MutationObserver(function (mutations) {
    for (var i = 0; i < mutations.length; i++) {
      var target = mutations[i].target;
      if (target && target.closest && target.closest("#stream-msg")) { continue; }
      scheduleScan();
      return;
    }
  });
  observer.observe(document.body, { childList: true, subtree: true });
}

function initThemeObserver() {
  if (typeof MutationObserver === "function") {
    var observer = new MutationObserver(scheduleThemeRefresh);
    observer.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["class"],
    });
  }
  if (window.matchMedia) {
    var query = window.matchMedia("(prefers-color-scheme: dark)");
    if (query.addEventListener) {
      query.addEventListener("change", scheduleThemeRefresh);
    } else if (query.addListener) {
      query.addListener(scheduleThemeRefresh);
    }
  }
}

export function initMermaid() {
  if (initialized) { return; }
  initialized = true;
  initViewportObserver();
  initThemeObserver();
  initDomObserver();
  document.addEventListener("click", onDocumentClick);
  scanForMermaidBlocks();
}
