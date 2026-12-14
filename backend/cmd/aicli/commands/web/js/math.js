// KaTeX 数学公式渲染：懒加载 vendor/katex.min.js + katex.min.css，
// 把 Markdown 解析器输出的公式占位渲染为 HTML + MathML。
// aicli micro web client 前端模块(无构建步骤,由 app.js 入口聚合)。
//
// 约定：
//   - 流式气泡 #stream-msg 内保持原始 TeX 文本，不触发 KaTeX；权威快照落定后
//     再由本模块渲染，避免半条公式反复报错/跳动。
//   - KaTeX 以 trust=false 运行，不执行 \href / \includegraphics 等可信扩展；
//     非法公式由 throwOnError=false 渲染为可见错误，同时保留源码。
//   - 字体只 vendor woff2（现代浏览器均支持）；CSS/字体随 js/vendor/ 缓存。

var KATEX_VERSION = "0.18.10";
var KATEX_SCRIPT_URL = new URL(
  "./vendor/katex.min.js?v=" + KATEX_VERSION,
  import.meta.url,
).href;
var KATEX_CSS_URL = new URL(
  "./vendor/katex.min.css?v=" + KATEX_VERSION,
  import.meta.url,
).href;

var katexPromise = null;
var cssLoaded = false;
var renderSeq = 0;
var scanScheduled = false;
var initialized = false;

function raf(fn) {
  if (typeof window !== "undefined" && typeof window.requestAnimationFrame === "function") {
    window.requestAnimationFrame(fn);
    return;
  }
  setTimeout(fn, 16);
}

function ensureKatexCss() {
  if (cssLoaded) { return; }
  cssLoaded = true;
  var link = document.createElement("link");
  link.rel = "stylesheet";
  link.href = KATEX_CSS_URL;
  link.dataset.aicliKatexCss = "true";
  document.head.appendChild(link);
}

function getGlobalKatex() {
  var runtime = globalThis.katex;
  if (!runtime || typeof runtime.renderToString !== "function") {
    return null;
  }
  return runtime;
}

function loadKatex() {
  var existing = getGlobalKatex();
  if (existing) {
    ensureKatexCss();
    return Promise.resolve(existing);
  }
  if (katexPromise) { return katexPromise; }

  ensureKatexCss();
  katexPromise = new Promise(function (resolve, reject) {
    var script = document.createElement("script");
    script.async = true;
    script.dataset.aicliKatex = "true";
    script.src = KATEX_SCRIPT_URL;
    script.onload = function () {
      var runtime = getGlobalKatex();
      if (runtime) {
        resolve(runtime);
        return;
      }
      script.remove();
      reject(new Error("KaTeX 运行时未初始化"));
    };
    script.onerror = function () {
      script.remove();
      reject(new Error("KaTeX 运行时加载失败"));
    };
    document.head.appendChild(script);
  }).catch(function (error) {
    katexPromise = null;
    throw error;
  });
  return katexPromise;
}

function summarizeError(error) {
  var message = error && error.message ? String(error.message) : String(error || "未知错误");
  return message.replace(/\s+/g, " ").trim().slice(0, 600);
}

function renderOptions(displayMode) {
  return {
    displayMode: displayMode,
    throwOnError: false,
    strict: "ignore",
    trust: false,
    maxExpand: 1000,
    maxSize: 20,
    output: "htmlAndMathml",
  };
}

function setMathError(element, blockMode, message) {
  element.setAttribute("data-math-state", "error");
  element.setAttribute("data-math-error", "1");
  if (!blockMode) {
    element.setAttribute("title", "公式渲染失败：" + message);
    return;
  }
  var renderEl = element.querySelector(".math-render");
  if (renderEl) { renderEl.innerHTML = ""; }
  var errorEl = element.querySelector(".math-error");
  if (errorEl) {
    errorEl.textContent = "公式渲染失败：" + message;
    errorEl.hidden = false;
  }
}

function renderMathElement(element, displayMode, blockMode) {
  if (!element || !element.isConnected) { return; }
  if (element.getAttribute("data-math-state") !== "pending") { return; }

  var sourceEl = blockMode ? element.querySelector(".math-source") : null;
  var tex = blockMode
    ? (sourceEl ? sourceEl.textContent : "")
    : element.textContent;
  if (!tex || !tex.trim()) {
    setMathError(element, blockMode, "公式内容为空");
    return;
  }

  var token = String(++renderSeq);
  element.setAttribute("data-math-seq", token);
  element.setAttribute("data-math-state", "loading");

  loadKatex().then(function (katex) {
    if (!element.isConnected || element.getAttribute("data-math-seq") !== token) {
      return;
    }
    var html = katex.renderToString(tex, renderOptions(displayMode));
    if (!html) {
      throw new Error("KaTeX 未返回内容");
    }
    var hasError = html.indexOf("katex-error") !== -1;

    if (blockMode) {
      var renderEl = element.querySelector(".math-render");
      if (!renderEl) { return; }
      renderEl.innerHTML = html;
      var errorEl = element.querySelector(".math-error");
      if (errorEl) {
        if (hasError) {
          errorEl.textContent = "公式渲染失败，请检查 LaTeX 语法。";
          errorEl.hidden = false;
        } else {
          errorEl.hidden = true;
          errorEl.textContent = "";
        }
      }
    } else {
      element.innerHTML = html;
      if (hasError) {
        element.setAttribute("title", "公式渲染失败，请检查 LaTeX 语法。");
      } else {
        element.removeAttribute("title");
      }
    }
    element.removeAttribute("data-math-error");
    element.setAttribute("data-math-state", hasError ? "error" : "ready");
  }).catch(function (error) {
    if (!element.isConnected || element.getAttribute("data-math-seq") !== token) {
      return;
    }
    setMathError(element, blockMode, summarizeError(error));
  });
}

function scanForMath() {
  scanScheduled = false;
  var blocks = document.querySelectorAll(
    '[data-math-block][data-math-state="pending"]',
  );
  for (var i = 0; i < blocks.length; i++) {
    var block = blocks[i];
    if (block.closest && block.closest("#stream-msg")) { continue; }
    renderMathElement(block, true, true);
  }

  var inline = document.querySelectorAll(
    '[data-math-inline][data-math-state="pending"]',
  );
  for (var j = 0; j < inline.length; j++) {
    var span = inline[j];
    if (span.closest && span.closest("#stream-msg")) { continue; }
    renderMathElement(span, span.getAttribute("data-math-display") === "1", false);
  }
}

function scheduleScan() {
  if (scanScheduled) { return; }
  scanScheduled = true;
  raf(scanForMath);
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

export function initMath() {
  if (initialized) { return; }
  initialized = true;
  initDomObserver();
  scanForMath();
}
