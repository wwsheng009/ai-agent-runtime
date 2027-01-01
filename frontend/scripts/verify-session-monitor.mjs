// Driven by TestSessionMonitorBrowser. No app server, user profile or model needed.
import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { resolve } from "node:path";
import { chromium, expect } from "@playwright/test";
import react from "@vitejs/plugin-react";
import tailwind from "@tailwindcss/vite";
import { createServer } from "vite";

const [target, sessionId, pagedId] = process.argv.slice(2);
assert.match(target, /^http:\/\/127\.0\.0\.1:\d+$/);
const server = await createServer({
  configFile: false, envFile: false, publicDir: false, appType: "custom",
  cacheDir: resolve(process.env.AICLI_MONITOR_TEST_DIR, "vite"),
  optimizeDeps: { entries: ["src/components/workspace/session-usage-panel.tsx", "src/i18n/index.ts"],
    include: ["react", "react-dom/client", "react/jsx-runtime", "react/jsx-dev-runtime"] },
  plugins: [react(), tailwind()], resolve: { alias: { "@": resolve("src") } },
  server: { host: "127.0.0.1", port: 0, hmr: false, watch: null,
    proxy: { "/api/runtime/analytics/sessions/": target } },
});

// Use the production fetchers, translations and styles, without loading unrelated
// workspace services. Micro Web runs separately from its embedded entry point.
const html = `<!doctype html><html><head><meta charset="UTF-8"></head>
<body><main id="panel" class="bg-background p-3"></main>
<script type="module">
import "/src/styles/globals.css";
import { createElement } from "react";
import { createRoot } from "react-dom/client";
import { initI18n, loadNamespaces } from "/src/i18n/index.ts";
import { getAnalyticsSessionUsage } from "/src/api/runtime/analytics.ts";
import { SessionMonitor } from "/src/components/workspace/session-usage-panel-monitor.tsx";
import { SessionUsagePanel } from "/src/components/workspace/session-usage-panel.tsx";
const root = createRoot(document.getElementById("panel"));
window.sidebar = id => root.render(createElement(SessionUsagePanel, {sessionId: id}));
window.show = async (id, locale, theme) => {
  document.documentElement.dataset.theme = theme;
  document.documentElement.dataset.reducedMotion = "true";
  const i18n = initI18n(locale);
  await loadNamespaces(locale, ["usageAnalytics"], i18n);
  const { session_metrics: metrics } = await getAnalyticsSessionUsage(id);
  root.render(createElement(SessionMonitor, {sessionId: id, metrics, expanded: true}));
  return metrics;
};
</script></body></html>`;

async function verifyEmbedded(page) {
  const errors = [];
  let current = sessionId;
  let statusReads = 0;
  page.on("pageerror", error => { errors.push(error.message); console.error(error.message); });
  await page.addInitScript(() => {
    window.EventSource = class extends EventTarget {
      constructor() { super(); window.events = this; }
      close() {}
    };
  });
  await page.route("**/*", async route => {
    const url = new URL(route.request().url());
    if (url.origin !== target) return route.abort();
    if (!url.pathname.startsWith("/web/api/")) return route.continue();
    if (url.pathname === "/web/api/sessions") {
      return route.fulfill({ json: { current_session_id: current, sessions: [] } });
    }
    if (url.pathname === "/web/api/config") {
      return route.fulfill({ json: { chat: {}, providers: [{
        name: "demo", protocol: "codex", enabled: true, default_model: "sample",
        supported_models: ["sample"], models: [{ name: "sample" }],
      }] } });
    }
    if (url.pathname === "/web/api/analysis/status") {
      if (current === sessionId) {
        statusReads++;
        return route.continue();
      }
      return route.fulfill({ json: { session_id: current, attached: true } });
    }
    return route.fulfill({ json: {} });
  });
  await page.goto(`${target}/web/`);
  await page.waitForFunction(id => document.querySelector("#about-session-id").textContent === id, sessionId);
  assert.equal(statusReads, 0);
  const status = page.waitForResponse(r => r.url().includes("/web/api/analysis/status"));
  await page.locator("#tab-analysis-btn").click();
  const { session_metrics: metrics, monitor_lines: lines } = await (await status).json();
  const embedded = page.locator("#analysis-monitor");
  const toggle = embedded.locator("summary");
  await toggle.click();
  await expect(embedded.locator("div")).toBeVisible();
  assert.equal(await embedded.locator("div").innerText(), lines.join("\n"));
  for (const part of ["修订 6", "3/95", "输入请求 #5", "轮次 #1（近期记录）· 发送 3", "重发完成 1/1", "重发自 #3", "HTTP 429"]) {
    assert.ok(lines.join("\n").includes(part), part);
  }
  await toggle.click();
  await expect(embedded.locator("div")).toBeHidden();
  await toggle.click();
  current = "without-snapshot";
  await page.evaluate(() => window.events.dispatchEvent(new MessageEvent("session_switched", { data: "{}" })));
  await expect(page.locator("#about-session-id")).toHaveText(current);
  await expect(embedded).not.toContainText("3/95");
  await expect(embedded).toBeVisible();
  await expect(embedded).toContainText("暂无上游会话快照");
  await expect(embedded).toContainText("模型编辑器");
  await page.locator("#analysis-scope-btn").click();
  await expect(embedded).toBeHidden();
  await expect(page.locator("#analysis-status")).toContainText("范围：全局");
  await page.locator("#analysis-scope-btn").click();
  await expect(embedded.locator("div")).toBeVisible();
  await page.locator("#tab-config-btn").click();
  await page.locator('#config-provider-list [data-action="edit"]').click();
  await page.locator('#cfg-model-list .cfg-model-open[title="sample"]').click();
  const editor = page.locator("#cfg-model-editor");
  await editor.locator('[data-action="budget-template"]').click();
  await expect(editor.locator("#cfg-policy-preview")).toContainText("新建上游会话");
  await editor.locator('[data-field="compact_session_strategy"]').selectOption("new_session");
  await editor.locator('[data-action="requirements-template"]').click();
  await expect(editor.locator('[data-field="min_history_assistant_messages"]')).toHaveValue("15");
  await expect(editor.locator("#cfg-policy-preview")).toHaveText(/75.*80.*90.*95/);
  assert.equal(statusReads, 1);
  assert.deepEqual(errors, []);
  console.log("PASS embedded analysis tab, session switch, missing snapshot, global scope and model editor presets");
  return metrics;
}

async function verify(page, base, metrics) {
  const errors = [], reads = [];
  page.on("pageerror", error => { errors.push(error.message); console.error(error.message); });
  await page.route("**/*", async route => {
    const url = new URL(route.request().url());
    if (url.origin !== base) return route.abort();
    if (url.pathname === "/" && !url.search) return route.fulfill({ contentType: "text/html", body: await server.transformIndexHtml("/", html) });
    if (url.pathname.startsWith("/api/")) reads.push(url);
    return route.continue();
  });
  await page.goto(base);
  await page.waitForFunction(() => typeof window.show === "function");
  const show = (id, locale, theme) => page.evaluate(args => window.show(...args), [id, locale, theme]);
  const panel = page.locator("#panel");
  const summary = text => panel.locator("summary").filter({ hasText: text });
  const fits = async () => {
    const overflow = await panel.evaluate(root => [root, ...root.querySelectorAll("*")]
      .filter(el => el.clientWidth && el.scrollWidth > el.clientWidth + 1)
      .map(el => [el.tagName, el.className, el.clientWidth, el.scrollWidth]));
    assert.deepEqual(overflow, []);
  };
  const themes = new Set();
  for (const [locale, theme, width] of [["zh-CN", "light", 375], ["en-US", "dark", 320]]) {
    const en = locale === "en-US";
    await page.setViewportSize({ width, height: 720 });
    assert.deepEqual(await show(sessionId, locale, theme), metrics);
    await expect(panel).toContainText(en ? "Revision 6" : "修订号 6");
    await expect(panel).toContainText("3/95");
    await expect(panel).toContainText(en ? "Message text 22 B" : "消息正文 22 B");
    await expect(panel).toContainText(en ? "3 B known" : "已知 3 B");
    themes.add(await panel.evaluate(el => getComputedStyle(el).backgroundColor));
    const largest = summary(en ? "Input #5" : "输入请求 #5");
    await largest.focus();
    await page.keyboard.press("Enter");
    await expect(panel.locator("ol")).toBeVisible();
    const top = await panel.locator("li").allTextContents();
    assert.deepEqual(top.map(t => t.match(/\d+/g)), [["3", "6"], ["5", "6"], ["1", "4"], ["2", "3"], ["4", "2"]]);
    const turn = summary(en ? "Turn #1" : "轮次 #1");
    await expect(turn).toContainText(en ? "Recent sends: 3" : "近期 3 次发送");
    await expect(turn).toContainText(en ? "Retries completed 1/1" : "重发完成 1/1");
    await expect(turn).toContainText(en ? "Latest #3 · HTTP 429" : "最近一次 #3 · HTTP 429");
    await turn.click();
    const rejected = summary(/^#3 /);
    await expect(rejected).toBeVisible();
    await expect(rejected).toHaveText(/^#3 .*429/);
    await expect(summary(en ? "Retry of #3" : "重发自 #3")).toHaveText(/^#5 /);
    await rejected.click();
    await fits();
    await page.setViewportSize({ width: 812, height: 375 });
    await fits();
    await rejected.click();
    await turn.click();
    await largest.click();
    await expect(rejected).toBeHidden();
    console.log(`PASS ${locale} ${theme} ${width}px + landscape, revision 6, Top 5, 429 and retry`);
  }
  assert.equal(themes.size, 2);
  assert.equal(reads.length, 2); // Two explicit detail loads.
  await page.setViewportSize({ width: 320, height: 720 });
  await show(pagedId, "en-US", "dark");
  const button = name => panel.getByRole("button", { name, exact: true });
  const next = button("Next page"), previous = button("Previous page");
  const verifyPage = async (archive, count) => {
    const turn = summary("Turn #1");
    await expect(turn).toBeVisible();
    await expect(turn).toContainText(archive ? "Archived sends across windows: 11" : "Recent sends: 11");
    await expect(turn).toContainText(`Sends on this page: ${count}`);
    await expect(turn).toContainText("No output 1");
    await expect(turn).toContainText("Retries completed 1/1");
    await expect(turn).toContainText("Latest #1 · HTTP 429");
    await expect(summary(/^#\d+ /)).toHaveCount(count);
    if (!await turn.evaluate(el => el.parentElement.open)) await turn.click();
    await expect(summary(count === 1 ? /^#1 .*HTTP 429/ : /^#3 .*Retry of #1/)).toBeVisible();
    await expect(summary(count === 1 ? /^#3 / : /^#1 /)).toHaveCount(0);
    await fits();
  };
  await expect(panel).toContainText("11/95");
  await verifyPage(false, 10);
  await next.click();
  await verifyPage(false, 1);
  await expect(next).toBeDisabled();
  await previous.click();
  await verifyPage(false, 10);
  assert.equal(reads.length, 3);
  await button("Archive and window trends").click();
  await expect(panel).toContainText("11/11");
  await verifyPage(true, 10);
  await next.click();
  await verifyPage(true, 1);
  await expect(next).toBeDisabled();
  await previous.click();
  await verifyPage(true, 10);
  await button("Back to recent sends").click();
  await verifyPage(false, 10);
  const detail = id => `/api/runtime/analytics/sessions/${id}`;
  assert.deepEqual(reads.map(u => u.pathname), [
    detail(sessionId), detail(sessionId), detail(pagedId),
    ...Array(3).fill(`${detail(pagedId)}/monitor-history`),
  ]);
  assert.deepEqual(reads.slice(3).map(u => u.searchParams.get("before")), [null, "3", null]);
  console.log("PASS 11-send turn across recent and archive pages, 3 detail + 3 archive requests");
  await page.evaluate(id => window.sidebar(id), sessionId);
  const sidebar = panel.getByTestId("session-usage-panel");
  await expect(sidebar).toContainText("3/95");
  await expect(sidebar.locator("a")).toHaveAttribute("href", `/usage/sessions/${sessionId}`);
  assert.deepEqual(reads.slice(6).map(u => u.pathname), [detail(sessionId)]);
  await page.route("**/api/runtime/analytics/sessions/without-snapshot", route =>
    route.fulfill({ json: { session: { session_id: "without-snapshot" } } }));
  await page.evaluate(() => window.sidebar("without-snapshot"));
  await expect(sidebar).toContainText("No upstream session snapshot");
  await expect(sidebar).toContainText("Auto compact");
  await expect(sidebar).not.toContainText("3/95");
  assert.deepEqual(errors, []);
  console.log("PASS React sidebar, full report link and missing snapshot");
}

let browser;
try {
  await server.listen();
  browser = await chromium.launch(existsSync(chromium.executablePath()) ? {} : { channel: "chrome" });
  const micro = await browser.newPage({ reducedMotion: "reduce", viewport: { width: 1280, height: 800 } });
  micro.setDefaultTimeout(15000);
  const metrics = await verifyEmbedded(micro);
  await micro.close();
  const page = await browser.newPage({ reducedMotion: "reduce", viewport: { width: 375, height: 720 } });
  page.setDefaultTimeout(15000);
  await verify(page, new URL(server.resolvedUrls.local[0]).origin, metrics);
} finally {
  await browser?.close();
  await server.close();
}
