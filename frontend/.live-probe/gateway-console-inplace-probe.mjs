// node frontend/.live-probe/gateway-console-inplace-probe.mjs
// 从真实入口加载 ES Modules、CSS 和 SW；只模拟 API 与可控的 SSE 帧，不访问运行中的网关。
import { existsSync, readFileSync } from "node:fs";
import { createServer } from "node:http";
import { once } from "node:events";
import { chromium, expect } from "@playwright/test";

const root = new URL("../../backend/cmd/gateway/console/", import.meta.url);
const types = { html: "text/html", js: "text/javascript", css: "text/css",
  webmanifest: "application/manifest+json", png: "image/png", svg: "image/svg+xml" };
const server = createServer((req, res) => {
  const file = new URL(req.url, "http://localhost").pathname.slice(1) || "index.html";
  const mime = types[file.split(".").at(-1)];
  if (!mime || !/^(?:js\/)?[\w.-]+$/.test(file) || !existsSync(new URL(file, root))) {
    res.writeHead(404).end();
    return;
  }
  res.writeHead(200, { "Content-Type": mime });
  res.end(readFileSync(new URL(file, root)));
});

function mockGateway(mode) {
  const node = {
    node_id: "n1", name: "Node One", kind: "agent", routes: ["/web"],
    capabilities: ["screen", "events", "input"],
    sessions: [{
      session_id: "s1", title: "会话一", state: "idle", updated_at: new Date().toISOString(),
      status_tail: "line1\nline2", last_message: "**bold** 与 `code`", last_message_role: "assistant",
    }],
  };
  const mock = window.mock = { node, mode, feeds: [], calls: [], releases: [], prompts: [], aborted: [] };
  mock.policy = {
    global: { min_priority: "high", quiet_hours: ["22:00-07:00"] },
    sessions: { s1: { muted: true } },
  };
  mock.delayPolicy = mode === "slow-policy";
  window.EventSource = class extends EventTarget {
    constructor(url) {
      super();
      this.url = url;
      mock.feeds.push(this);
      if (url === "/api/events") mock.feed = this;
      queueMicrotask(() => this.dispatchEvent(new Event("open")));
    }
    close() { this.closed = true; }
    emit(type, payload) { this.dispatchEvent(new MessageEvent(type, { data: JSON.stringify(payload) })); }
  };
  mock.delta = session => mock.feed.emit("session", { node_id: node.node_id, session });
  window.fetch = async (url, opts = {}) => {
    const path = url.split("?")[0];
    mock.calls.push(path);
    if (path === "/api/nodes") {
      if (mock.mode === "offline") throw new TypeError("offline");
      if (mock.mode === "login") return Response.json({}, { status: 401 });
      return Response.json({ nodes: [node] });
    }
    if (path === "/api/auth/login") mock.mode = "ok";
    if (path === "/api/presence/release") mock.releases.push(JSON.parse(opts.body));
    if (path === "/api/notify/policy") {
      const policy = opts.method === "PUT" ? JSON.parse(opts.body) : mock.policy;
      const meta = { source: "file", kinds: [{ kind: "approval", label: "审批提醒" }] };
      if (mock.delayPolicy) {
        mock.delayPolicy = false;
        // 即使浏览器已取消请求也可主动送达，覆盖退出后才完成的回调。
        opts.signal?.addEventListener("abort", () => mock.aborted.push(path), { once: true });
        return new Promise(resolve => {
          mock.finishPolicy = (status = 200) => resolve(Response.json({ policy, meta }, { status }));
        });
      }
      return Response.json({ policy, meta });
    }
    if (path === "/api/notify/im") {
      const target = { id: "t1", label: "值班群", connector_id: "bot1", chat: "c1" };
      return Response.json({ config: { targets: [target] } });
    }
    if (path === "/api/connectors") {
      return Response.json({ items: [{ id: "bot1", name: "值班机器人", provider: "weixin" }] });
    }
    if (path === "/api/mounts") return Response.json({ mounts: [] });
    if (path === "/api/mounts/logs" || path === "/api/audit") {
      await new Promise((_, reject) => opts.signal.addEventListener("abort", () => {
        mock.aborted.push(path);
        reject(opts.signal.reason);
      }));
    }
    if (path.endsWith("/web/api/input")) {
      mock.prompts.push(JSON.parse(opts.body).prompt);
      await new Promise(resolve => { mock.ack = resolve; });
      return Response.json({ status: "queued" });
    }
    return Response.json({});
  };
}

const browser = await chromium.launch(existsSync(chromium.executablePath())
  ? { channel: "chromium" } : { channel: "chrome" });
try {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  const origin = `http://127.0.0.1:${server.address().port}/`;
  async function check(name, route, run, mode = "ok", width = 1280) {
    const page = await browser.newPage({ viewport: { width, height: 800 } });
    page.setDefaultTimeout(6000);
    const errors = [];
    page.on("pageerror", err => { errors.push(err.message); console.error(err); });
    try {
      await page.addInitScript(mockGateway, mode);
      await page.goto(origin + "#" + route);
      await run(page, selector => page.locator(selector));
      expect(errors).toEqual([]);
      console.log("PASS", name);
    } catch (err) {
      console.error("FAIL", name, err.stack);
      process.exitCode = 1;
    } finally {
      await page.close();
    }
  }

  const first = '[data-draft-key="n1|s1"]';
  const second = '[data-draft-key="n1|s2"]';
  await check("模块启动、原位更新、分组、尾流与 Markdown", "sessions", async (page, $) => {
    await expect($(first)).toBeVisible();
    await expect($(first + " .s-last-text strong")).toHaveText("bold");
    await expect($(first + " .s-last-text code")).toHaveText("code");
    // 当前紧凑列表通过 CSS 收起旧尾流区；仅为滚动契约提供固定度量。
    await $(first).evaluate(card => {
      const tail = card.querySelector(".s-tail-body");
      Object.defineProperties(tail, {
        scrollHeight: { value: 500 }, clientHeight: { value: 100 },
        scrollTop: { value: 120, writable: true },
      });
      mock.card = card;
      mock.tail = tail;
      tail.dispatchEvent(new Event("scroll"));
      mock.delta({ ...mock.node.sessions[0], status_text: "Writing", status_tail: "line3" });
    });
    await expect($(first + " .s-tail-body p")).toHaveText("line3");
    await expect($(first + " .s-status-text")).toHaveText("Writing");
    await expect($(first + " [data-tail-follow]")).toHaveText("跳到底部");
    expect(await page.evaluate(() => mock.tail.scrollTop)).toBe(120);
    await $(first + " [data-tail-follow]").dispatchEvent("click");
    await page.evaluate(() => {
      mock.delta({ session_id: "s2", title: "会话二", attention: "approval" });
      mock.delta({ ...mock.node.sessions[0], status_tail: "line4" });
    });
    await expect($(".session-group " + second)).toBeVisible();
    await expect($("#chat-next-pending")).toBeVisible();
    await $("#md-toggle").click();
    await expect($(first + " .s-tail-body p")).toHaveCount(0);
    await expect($(first + " .s-tail-body")).toHaveText("line4");
    await $("#md-toggle").click();
    await expect($(first + " .s-tail-body p")).toHaveText("line4");
    expect(await $(first).evaluate(card => mock.card === card &&
      mock.tail === card.querySelector(".s-tail-body") && mock.tail.scrollTop === 500)).toBe(true);
  });

  await check("仪表盘跳转、输入法、草稿与连接释放", "dashboard", async (page, $) => {
    await expect($(".session-card")).toHaveCount(0);
    await $("#activity-feed button").click();
    await expect($("#chat-modal")).toBeVisible();
    await expect(page).toHaveURL(/#sessions$/);
    await page.evaluate(() => mock.delta({ session_id: "s2", title: "会话二" }));
    const input = $("#chat-input");
    await input.fill("第一条");
    await input.dispatchEvent("keydown", { key: "Enter", isComposing: true });
    expect(await page.evaluate(() => mock.prompts)).toEqual([]);
    await input.press("Enter");
    await input.fill("第二条");
    await $(second).click();
    await expect(input).toHaveValue("");
    await input.fill("另一个会话");
    await page.evaluate(() => mock.ack());
    await expect(input).toHaveValue("另一个会话");
    await $(first).click();
    await expect(input).toHaveValue("第二条");
    await $(first).click();
    expect(await page.evaluate(() => mock.prompts)).toEqual(["第一条"]);
    expect(await page.evaluate(() => mock.releases.map(r => r.session_id))).toEqual(["s1", "s2"]);
    expect(await page.evaluate(() => mock.feeds.filter(f => !f.closed).length)).toBe(2);
    await $("#logout").click();
    await expect($("#login")).toBeVisible();
    expect(await page.evaluate(() => mock.feeds.every(f => f.closed))).toBe(true);
    await page.evaluate(() => mock.feed.emit("nodes", { nodes: [] }));
    await expect($("#login")).toBeVisible();
  });

  await check("首次断网、重试、刷新失败保留快照、SSE 恢复与离线资源", "dashboard", async (page, $) => {
    await expect($("#snapshot-retry")).toBeVisible();
    await expect($("#login")).not.toBeVisible();
    await page.evaluate(() => { mock.mode = "ok"; });
    await $("#snapshot-retry").click();
    await expect($("#stat-online")).toHaveText("1");
    await page.evaluate(() => { mock.mode = "offline"; });
    await $("#refresh").click();
    await expect($("#snapshot-message")).toContainText("保留上次快照");
    await expect($("#stat-online")).toHaveText("1");
    await page.evaluate(() => {
      mock.mode = "ok";
      mock.feed.emit("error");
      mock.feed.emit("open");
    });
    await expect($("#snapshot-status")).toBeHidden();
    await expect($("#main")).not.toHaveAttribute("aria-busy", "true");
    expect(await page.evaluate(() => mock.feeds.length)).toBe(1);
    await page.waitForFunction(() => navigator.serviceWorker.controller);
    await page.context().setOffline(true);
    await page.reload();
    await expect($("#snapshot-retry")).toBeVisible();
    await expect($("#snapshot-status")).toHaveCSS("display", "flex");
  }, "offline");

  await check("登录后恢复日志视图、标签隔离、取消过期请求", "logs", async (page, $) => {
    await expect($("#login")).toBeVisible();
    expect(await page.evaluate(() => mock.calls)).toEqual(["/api/nodes"]);
    await $("#login-form button").click();
    await page.waitForFunction(() => mock.calls.includes("/api/mounts/logs"));
    await $('[data-logtab="audit"]').click();
    await expect($('[data-logtab="audit"]')).toHaveAttribute("aria-selected", "true");
    await $('.nav-item[data-view="sessions"]').click();
    await expect($(first)).toBeVisible();
    expect(await page.evaluate(() => mock.aborted)).toEqual(["/api/mounts/logs", "/api/audit"]);
    await $('[data-sfilter="running"]').click();
    await expect($('[data-logtab="audit"]')).toHaveAttribute("aria-pressed", "true");
    await expect($(".session-card")).toHaveCount(0);
  }, "login");

  await check("通知预取不画隐藏页，首次进入复用策略并保护草稿", "dashboard", async (page, $) => {
    await expect($("#stat-online")).toHaveText("1");
    await expect($("#notify-kinds input, .notify-session-row")).toHaveCount(0);
    expect(await page.evaluate(() => mock.calls.includes("/api/notify/im"))).toBe(false);
    await $('.nav-item[data-view="notifications"]').click();
    await expect($("#notify-policy-source")).toHaveText("策略文件");
    await expect($("#notify-global-enabled")).toBeChecked();
    await expect($("#notify-min-priority")).toHaveValue("high");
    await expect($("[data-quiet-start]")).toHaveValue("22:00");
    await expect($('.notify-session-row[data-session-id="s1"] input')).toBeChecked();
    await $("#notify-min-priority").selectOption("low");
    await $("#refresh").click();
    await expect($("#notify-dirty")).toHaveText("有未保存的修改");
    await expect($("#notify-min-priority")).toHaveValue("low");
    expect(await page.evaluate(() => mock.calls.filter(p => p === "/api/notify/policy").length)).toBe(1);
  });

  await check("直达通知页，策略晚于 Bot 配置返回", "notifications", async (page, $) => {
    await expect($("#notify-im-targets")).toContainText("值班群");
    await expect($("#notify-kinds input")).toHaveCount(0);
    expect(await page.evaluate(() => mock.calls.includes("/api/connectors"))).toBe(false);
    await $("#notify-im-targets").getByRole("button", { name: "配置", exact: true }).click();
    await expect($("#notify-im-connector")).toHaveValue("bot1");
    const approval = $('#notify-im-kinds input[data-notify-kind="approval"]');
    await approval.check();
    await page.evaluate(() => mock.finishPolicy());
    await expect($("#notify-kinds strong")).toHaveText("审批提醒");
    await expect($("#notify-im-kinds strong")).toHaveText("审批提醒");
    await expect(approval).toBeChecked();
    await $("#notify-im-cancel").click();
    await $("#notify-im-add").click();
    await expect($("#notify-im-connector")).toHaveValue("");
    await expect($("#notify-im-connector option")).toHaveCount(2);
    expect(await page.evaluate(() => mock.calls.filter(p => p.includes("/connectors")))).toEqual(["/api/connectors"]);
    await expect($("#notify-dirty")).toHaveText("所有修改已保存");
    expect(await page.evaluate(() => mock.calls.filter(p => p === "/api/notify/policy").length)).toBe(1);
  }, "slow-policy");

  await check("预取中进入通知页、失败重试、保存与当前登录过期", "dashboard", async (page, $) => {
    await page.waitForFunction(() => mock.finishPolicy);
    await $('.nav-item[data-view="notifications"]').click();
    await expect($("#notify-dirty")).toContainText("正在读取");
    await expect($("#notify-reset")).toBeDisabled();
    await page.evaluate(() => mock.finishPolicy(503));
    await expect($("#notify-dirty")).toContainText("刷新重试");
    await expect($("#notify-sec-global")).toBeHidden();
    await $("#refresh").click();
    await expect($("#notify-min-priority")).toHaveValue("high");
    await $("#notify-min-priority").selectOption("low");
    await $("#notify-save").click();
    await expect($("#toast-host")).toContainText("通知策略已保存");
    await expect($("#notify-save")).toBeDisabled();
    await expect($("#notify-min-priority")).toHaveValue("low");
    await page.evaluate(() => { mock.delayPolicy = true; mock.finishPolicy = null; });
    await $("#refresh").click();
    await page.waitForFunction(() => mock.finishPolicy);
    await page.evaluate(() => mock.finishPolicy(401));
    await expect($("#login")).toBeVisible();
    await expect($("#toast-host")).toHaveText(/登录已过期/);
  }, "slow-policy");

  await check("重新登录后忽略上次策略读取的迟到 401", "notifications", async (page, $) => {
    await page.waitForFunction(() => mock.finishPolicy);
    await $("#logout").click();
    await $("#login-form button").click();
    await expect($("#notify-policy-source")).toBeVisible();
    await page.evaluate(() => mock.finishPolicy(401));
    await expect($("#login")).toBeHidden();
    await expect($("#notify-min-priority")).toBeVisible();
    expect(await page.evaluate(() => mock.aborted)).toContain("/api/notify/policy");
  }, "slow-policy");

  await check("退出时释放通知表单，旧保存响应不能覆盖重新登录后的策略", "notifications", async (page, $) => {
    await expect($("#notify-policy-source")).toBeVisible();
    await $("#notify-min-priority").selectOption("low");
    await page.evaluate(() => { mock.delayPolicy = true; });
    await $("#notify-save").click();
    await page.waitForFunction(() => mock.finishPolicy);
    page.once("dialog", dialog => dialog.accept());
    await $("#logout").click();
    await expect($("#login")).toBeVisible();
    await expect($(".notify-session-row, .notify-im-row")).toHaveCount(0);
    await $("#login-form button").click();
    await expect($("#notify-min-priority")).toHaveValue("high");
    await page.evaluate(() => mock.finishPolicy());
    await expect($("#notify-min-priority")).toHaveValue("high");
    await expect($("#notify-status")).toBeHidden();
    await expect($("#toast-host")).not.toContainText("通知策略已保存");
    expect(await page.evaluate(() => mock.aborted)).toContain("/api/notify/policy");
  });

  await check("手机菜单焦点、显示设置、会话返回和跨断点布局", "sessions", async (page, $) => {
    await expect($(first)).toBeVisible();
    await expect($("#chat-modal")).toBeHidden();
    await expect($("#session-tools")).toBeHidden();
    await $("#session-options").click();
    await expect($("#session-sort")).toBeVisible();
    await expect($("#session-options")).toHaveAttribute("aria-expanded", "true");
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    await $("#nav-toggle").click();
    await expect($(".nav-item.active")).toBeFocused();
    await expect($(".workspace-main")).toHaveJSProperty("inert", true);
    await page.keyboard.press("Escape");
    await expect($("#nav-toggle")).toBeFocused();
    await expect($("#sidebar")).toHaveJSProperty("inert", true);
    await $(first).click();
    await expect($("#chat-back")).toBeVisible();
    await page.goBack();
    await expect($("#chat-modal")).toBeHidden();
    await $("#nav-toggle").click();
    await page.setViewportSize({ width: 1280, height: 800 });
    await expect($("#sidebar-scrim")).toBeHidden();
    await expect($("#sidebar")).toHaveJSProperty("inert", false);
    await expect($(".workspace-main")).toHaveJSProperty("inert", false);
  }, "ok", 375);

  await check("500 个会话：隐藏列表不渲染，切回后定位到最新数据", "tokens", async (page, $) => {
    await page.waitForFunction(() => mock.feed);
    await page.evaluate(() => {
      const sessions = Array.from({ length: 500 }, (_, i) => ({
        session_id: `s${i}`, title: `会话 ${i}`, state: "idle",
      }));
      mock.feed.emit("nodes", { nodes: [{ ...mock.node, sessions }] });
    });
    const measure = () => page.evaluate(() => {
      const start = performance.now();
      for (let i = 0; i < 20; i++) {
        mock.delta({ session_id: "s1", title: `新标题 ${i}`, attention: "question", busy: true });
      }
      return (performance.now() - start) / 20;
    });
    console.log(`500 sessions (tokens): ${(await measure()).toFixed(2)} ms/delta`);
    await expect($(".session-card")).toHaveCount(0);
    await expect($("#node-live-list .card")).toHaveCount(0);
    await expect($("#nav-badge-sessions")).toHaveText("1");
    await page.evaluate(() => { location.hash = "sessions?node=n1&session=s1"; });
    await expect($(".session-card")).toHaveCount(500);
    await expect($(first)).toBeFocused();
    await expect($(first)).toContainText("新标题 19");
    await expect($("#chat-modal")).toBeHidden();
    console.log(`500 sessions (visible): ${(await measure()).toFixed(2)} ms/delta`);
    await $("#session-filter").fill("no-match");
    await expect($(".session-card")).toHaveCount(0);
    await $('.nav-item[data-view="dashboard"]').click();
    await expect($("#stat-sessions")).toHaveText("1");
    await expect($("#inbox-list")).toContainText("新标题 19");
    await $('a[href="#sessions?running=1"]').click();
    await expect($(".session-card")).toHaveCount(1);
    await expect($("#session-filter")).toHaveValue("");
  });
} finally {
  await browser.close();
  server.close();
}
