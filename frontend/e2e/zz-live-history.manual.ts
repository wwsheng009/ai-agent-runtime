// Opt-in, one real request per pre-seeded local session. Never reset a backend.
// Set LIVE_BASE_URL, LIVE_PROVIDER and LIVE_MODEL. Seed LIVE_SESSION_40 or
// LIVE_SESSION_8 with the exact question/answer pairs asserted below.
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import type { Page } from "@playwright/test";

import { expect, test } from "./fixtures";
import { ARTIFACTS_DIR } from "./support";

const base = process.env.LIVE_BASE_URL?.replace(/\/$/, "");
const provider = process.env.LIVE_PROVIDER;
const model = process.env.LIVE_MODEL;
const effort = process.env.LIVE_EFFORT ?? "low";
const selector = '[role="log"] [data-chat-flow-kind="assistant-step"][data-chat-flow-key*=":text:"]';
const compact = (value: string) => value.replace(/\s+/g, "");

type Message = { role: string; content: string };
type Probe = {
  start: number;
  frames: { t: number; ms: number }[];
  tasks: { t: number; ms: number }[];
  growth: { t: number; length: number }[];
  prefixViolations: { t: number; from: number; to: number }[];
  visibleText: string;
  chunks: { t: number; length: number }[];
  status?: number;
  model?: string;
  end?: string;
  doneAt?: number;
  cutAt?: number;
  readError?: boolean;
  streamText: string;
};

declare global {
  interface Window {
    __historyProbe: Probe;
    __cutLiveStreams?: () => void;
  }
}

async function observe(page: Page, rounds: number) {
  await page.evaluate(({ selector, rounds }) => {
    const p: Probe = window.__historyProbe = {
      start: performance.now(), frames: [], tasks: [], growth: [], chunks: [], streamText: "",
      prefixViolations: [], visibleText: "",
    };
    const elapsed = () => Math.round(performance.now() - p.start);
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        p.tasks.push({ t: Math.round(entry.startTime - p.start), ms: Math.round(entry.duration) });
      }
    }).observe({ entryTypes: ["longtask"] });
    let previous = 0;
    const tick = (now: number) => {
      if (previous) p.frames.push({ t: Math.round(now - p.start), ms: Math.round(now - previous) });
      previous = now;
      const rows = Array.from(document.querySelectorAll(selector)).slice(rounds);
      const visible = rows.map((el) => el.textContent).join("").replace(/\s+/g, "");
      // A temporary "Stopped" suffix can disappear into a longer answer without
      // a length decrease. Each sampled string must extend the previous one.
      if (visible !== p.visibleText) {
        const t = elapsed();
        if (!visible.startsWith(p.visibleText)) {
          p.prefixViolations.push({ t, from: p.visibleText.length, to: visible.length });
        }
        p.growth.push({ t, length: visible.length });
        p.visibleText = visible;
      }
      requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);

    // Observe the real response without replacing it or pacing its chunks.
    const readChat = async (response: Response) => {
      p.status = response.status;
      const reader = response.body?.pipeThrough(new TextDecoderStream()).getReader();
      if (!reader) return;
      let buffer = "";
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buffer += value;
        const blocks = buffer.split(/\r?\n\r?\n/);
        buffer = blocks.pop() ?? "";
        for (const block of blocks) {
          const event = /^event:\s*(\S+)/m.exec(block)?.[1];
          const data = /^data: *(.*)$/m.exec(block)?.[1];
          if (!data || !event) continue;
          const payload = JSON.parse(data);
          if (event === "meta") p.model = payload.model;
          if (event === "chunk" && payload.type === "text" && payload.content) {
            p.streamText += payload.content;
            p.chunks.push({ t: elapsed(), length: payload.content.length });
          }
          if (event === "done" || event === "error") {
            p.end = event;
            p.doneAt = elapsed();
          }
        }
        // Cut only after processing the whole first network read. A round
        // trip to the test runner can outlast a burst of hundreds of deltas.
        if (window.__cutLiveStreams && p.chunks.length && !p.cutAt && !p.end) {
          p.cutAt = elapsed();
          window.__cutLiveStreams();
        }
      }
    };
    const original = window.fetch;
    window.fetch = async (...args) => {
      const response = await original(...args);
      if (new URL(response.url).pathname === "/api/agent/chat") {
        void readChat(response.clone()).catch(() => { p.readError = true; });
      }
      return response;
    };
  }, { selector, rounds });
}

function summarize(frames: Probe["frames"]) {
  const ms = frames.map((f) => f.ms).sort((a, b) => a - b);
  return {
    count: ms.length,
    p95: ms[Math.floor(ms.length * 0.95)] ?? null,
    max: ms.at(-1) ?? null,
    over100: ms.filter((n) => n > 100).length,
  };
}

for (const rounds of [40, 8]) {
  const id = process.env[`LIVE_SESSION_${rounds}`];
  const reconnect = rounds === 8;
  test(`live history: ${rounds} rounds, ${reconnect ? "reconnect" : "stream"}`, async ({ page }) => {
    test.skip(!base || !id || !provider || !model, "Requires an isolated live server and synthetic session");
    test.setTimeout(150_000);
    expect(new URL(base!).hostname).toBe("127.0.0.1");
    expect(id).toMatch(/^session_\w+$/);
    const endpoint = `${base}/api/runtime/sessions/${id}`;
    async function history(): Promise<Message[]> {
      const response = await page.request.get(`${endpoint}/history?limit=1000`);
      expect(response.ok()).toBe(true);
      const result = await response.json();
      expect(result.has_more).toBe(false);
      return result.history.map(({ role, content }: Message) => ({ role, content }));
    }
    const before = await history();
    expect(before).toHaveLength(rounds * 2);
    for (let i = 0; i < rounds; i++) {
      expect(before[2 * i]).toEqual({
        role: "user", content: reconnect ? `Question ${i}: reconnect window probe?` :
          `Question ${i}: how is the session event window bounded?`,
      });
      expect(before[2 * i + 1]).toEqual({
        role: "assistant", content: reconnect ?
          `Answer ${i}: the window is tail-first and converges after reconnect.\n\n- keeps the tail warm\n- drops nothing silently\n` :
          `Answer ${i}: the window is bounded and tail-first.\n\n` +
          "```ts\nconst window = pickTail(events, size);\n```\n\n" +
          "- merges deltas by sequence\n- keeps the tail warm\n- drops nothing silently\n",
      });
    }
    const prompt = "只输出 36 行简短的中文自然观察，每行依次以两位编号 B01 到 B36 开头，每行约 16 字，最后另起一行写 FINISH。不要使用 Markdown，不要调用工具。";
    let submissions = 0;
    let streams = 0;
    let brokenChat = false;
    page.on("requestfailed", (req) => {
      if (req.url().endsWith("/api/agent/chat")) brokenChat = true;
    });
    page.on("response", (response) => {
      if (response.url().startsWith(`${endpoint}/runtime/stream`) && response.ok()) streams++;
    });
    await page.route("**/api/agent/chat*", async (route) => {
      const body = route.request().postDataJSON();
      if (++submissions !== 1 || body.session_id !== id || !body.resume_on_disconnect ||
          body.messages.length !== 1 || body.messages[0].content !== prompt) {
        await route.abort();
        return;
      }
      await route.continue({ postData: JSON.stringify({
        ...body, provider, model, reasoning_effort: effort, enable_react: true,
      }) });
    });
    if (reconnect) {
      // Chromium can drain already-open loopback sockets while offline.
      // Disconnect the two active readers as well. Subsequent fetches use
      // the browser network and the application's own retry policy.
      await page.addInitScript(() => {
        const fetch = window.fetch.bind(window);
        const cut = new AbortController();
        window.__cutLiveStreams = () => cut.abort(new TypeError("Network connection lost"));
        window.fetch = (input, init) => {
          const url = input instanceof Request ? input.url : String(input);
          if (cut.signal.aborted || !/\/(agent\/chat|runtime\/stream)(\?|$)/.test(url)) {
            return fetch(input, init);
          }
          const signal = init?.signal ?? (input instanceof Request ? input.signal : null);
          return fetch(input, {
            ...init, signal: signal ? AbortSignal.any([signal, cut.signal]) : cut.signal,
          });
        };
      });
    }
    await page.goto(`${base}/workspace/chats/${id}`);
    const rows = page.locator('[role="log"] [data-message-id]');
    const text = page.locator(selector);
    const online = page.locator('[data-connection-status="online"]').first();
    await expect(rows).toHaveCount(2 * rounds);
    await expect(text).toHaveCount(rounds);
    await expect(text.last()).toContainText(`Answer ${rounds - 1}:`);
    await expect(online).toBeVisible();
    const input = page.locator(".app-chat-input");
    await input.fill(prompt);
    await observe(page, rounds);
    await input.press("Control+Enter");
    const mark = () => page.evaluate(() => Math.round(performance.now() - window.__historyProbe.start));
    let offlineAt = 0;
    let restoredAt = 0;
    let onlineAt = 0;
    let streamsBefore = 0;
    let offlineBadge = false;

    if (reconnect) {
      await page.waitForFunction(() => window.__historyProbe.chunks.length > 0 ||
        !!window.__historyProbe.end, null, { polling: 10, timeout: 90_000 });
      streamsBefore = streams;
      offlineAt = await page.evaluate(() => window.__historyProbe.cutAt ?? 0);
      await page.context().setOffline(true);
      try {
        offlineBadge = await page.locator('[data-connection-status="offline"], [data-connection-status="reconnecting"]')
          .first().waitFor({ state: "visible", timeout: 6000 }).then(() => true, () => false);
        await page.waitForTimeout(800);
      } finally {
        restoredAt = await mark();
        await page.context().setOffline(false);
      }
      if (await online.waitFor({ state: "visible", timeout: 25_000 }).then(() => true, () => false)) {
        onlineAt = await mark();
      }
    } else {
      await page.waitForFunction(() => !!window.__historyProbe.end, null, { timeout: 90_000 });
    }

    const visible = () => text.evaluateAll((els, n) =>
      els.slice(n).map((el) => el.textContent).join("").replace(/\s+/g, ""), rounds);
    const settled = await page.waitForFunction(({ selector, rounds }) =>
      Array.from(document.querySelectorAll(selector)).slice(rounds).some((el) => el.textContent?.includes("FINISH")),
      { selector, rounds }, { timeout: 30_000 }).then(() => true, () => false);
    await page.waitForTimeout(1500);
    const { streamText, visibleText, ...probe } = await page.evaluate(() => window.__historyProbe);
    const after = (await history()).filter((item) => item.role !== "system");
    const answer = after.at(-1)?.content ?? "";
    const current = await visible();
    const count = await text.count();
    const firstChunk = probe.chunks[0]?.t;
    const lastGrowth = probe.growth.at(-1)?.t ?? 0;
    const decreases = probe.growth.filter((item, i, all) => i > 0 && item.length < all[i - 1].length);
    const summary = {
      rounds, provider, model: probe.model, effort, submissions, status: probe.status, end: probe.end,
      firstChunk, lastChunk: probe.chunks.at(-1)?.t, chunks: probe.chunks.length,
      growthSteps: probe.growth.length, decreases, lastGrowth, longTasks: probe.tasks.length,
      prefixViolations: probe.prefixViolations, lastFrameMatches: visibleText === current,
      frames: summarize(probe.frames),
      bodyFrames: summarize(probe.frames.filter((f) => f.t >= firstChunk && f.t <= lastGrowth)),
      reconnect: reconnect ? { offlineAt, offlineBadge, restoredAt, onlineAt, streamsBefore, streams,
        brokenChat, readError: probe.readError, recoveryMs: onlineAt ? onlineAt - restoredAt : null,
        frames: summarize(probe.frames.filter((f) => f.t >= offlineAt && f.t <= onlineAt)) } : null,
      before: before.length, after: after.length, textRows: count, answerChars: answer.length,
      visibleChars: current.length, settled, matchesHistory: current === compact(answer),
      matchesStream: streamText === answer, matchesPrefix: answer.startsWith(streamText),
    };
    const dir = join(ARTIFACTS_DIR, "perf");
    mkdirSync(dir, { recursive: true });
    const report = join(dir, `live-history-${rounds}-${Date.now()}.json`);
    writeFileSync(report, JSON.stringify({ summary, probe }, null, 2));
    console.log("[live-history]", JSON.stringify(summary));
    expect(submissions).toBe(1);
    expect(probe.status).toBe(200);
    expect(probe.model).toBe(model);
    expect(probe.chunks.length).toBeGreaterThan(0);
    expect(after.slice(0, before.length)).toEqual(before);
    expect(after.slice(before.length)).toEqual([{ role: "user", content: prompt }, { role: "assistant", content: answer }]);
    expect(answer.match(/B\d\d/g)).toEqual(Array.from({ length: 36 }, (_, i) => `B${String(i + 1).padStart(2, "0")}`));
    expect(answer.trim().endsWith("FINISH")).toBe(true);
    expect(count).toBe(rounds + 1);
    expect(current).toBe(compact(answer));
    expect(visibleText).toBe(current);
    expect(probe.growth.some((e) => e.length > 0 && e.length < current.length)).toBe(true);
    expect(decreases).toEqual([]);
    expect(probe.prefixViolations).toEqual([]);
    await expect(text.last().locator('[role="status"]')).toHaveCount(0);
    if (reconnect) {
      // Reload also opens a runtime stream and aborts existing readers.
      // Only count the automatic recovery observed in the original page.
      expect(streamsBefore).toBeGreaterThan(0);
      expect(streams).toBeGreaterThan(streamsBefore);
      expect(brokenChat || probe.readError).toBe(true);
    }
    await page.reload();
    await expect(text).toHaveCount(rounds + 1);
    await expect.poll(visible).toBe(compact(answer));
    expect(submissions).toBe(1);
    writeFileSync(report, JSON.stringify({ summary, probe, refresh: {
      matchesHistory: true, textRows: await text.count(), submissions,
    } }, null, 2));
    if (reconnect) {
      expect(offlineAt).toBeGreaterThan(0);
      expect(offlineBadge).toBe(true);
      expect(onlineAt).toBeGreaterThan(restoredAt);
      expect(streamText.length).toBeLessThan(answer.length);
      expect(summary.matchesPrefix).toBe(true);
      expect(summary.reconnect?.frames.p95).toBeLessThanOrEqual(20);
    } else {
      expect(probe.end).toBe("done");
      expect(summary.matchesStream).toBe(true);
      expect(summary.bodyFrames.p95).toBeLessThanOrEqual(20);
    }
    expect(summary.frames.p95).toBeLessThanOrEqual(20);
  });
}
