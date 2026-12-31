import type { Page } from "@playwright/test";

import { expect, test } from "./fixtures";
import { resetMockState, seedSession, seedSessionHistory } from "./support";

// P1-8 e2e：直连 `/api/agent/chat` 流失败后，统一「连接状态」必须可见
// （顶栏 + 消息流尾），并给出与自动重连共用的手动重试入口；手动重试复用
// 会话运行时流入口（按本地 last seq 拉齐），不重发 chat 请求，因此不会
// 产生重复回合请求。

const composer = (page: Page) => page.locator(".app-chat-input");

test.beforeEach(async ({ page }) => {
  await resetMockState(page.request);
});

test("断网保留部分正文，不误报停止，联网后自动补齐同一回合", async ({ page, request }) => {
  const session = await seedSession(request);
  const prompt = "interrupt this stream";
  const turns: string[] = [];
  page.on("request", (req) => {
    if (req.url().endsWith("/api/agent/chat")) turns.push(req.postDataJSON().turn_id);
  });
  // Chromium 离线时仍可能读完已连接的本地套接字。只断开读端，保留应用自己的停止信号。
  await page.addInitScript(() => {
    const original = window.fetch.bind(window);
    window.fetch = (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      if (!url.endsWith("/api/agent/chat")) return original(input, init);
      const cut = new AbortController();
      window.addEventListener("offline", () => cut.abort(new TypeError("Connection lost")), { once: true });
      const signal = init?.signal ? AbortSignal.any([init.signal, cut.signal]) : cut.signal;
      return original(input, { ...init, signal });
    };
  });

  await page.goto(`/workspace/chats/${session}`);
  const answer = page.locator('[role="log"] [data-chat-flow-kind="assistant-step"][data-chat-flow-key*=":text:"]');
  await composer(page).fill(prompt);
  await composer(page).press("Control+Enter");
  await expect(answer).toContainText("Interruptible chunk 1.");
  await page.context().setOffline(true);
  const full = Array.from({ length: 100 }, (_, i) => `Interruptible chunk ${i + 1}. `).join("") + "Done.";
  try {
    await expect(page.locator('[data-connection-status="offline"]').first()).toBeVisible();
    await expect(page.locator("[data-stream-phase]")).toHaveCount(0);
    const prefix = (await answer.innerText()).trim();
    expect(prefix).toContain("Interruptible chunk 1.");
    expect(full.startsWith(prefix)).toBe(true);
    await expect(answer.getByRole("status")).toHaveCount(0);
    expect(turns).toHaveLength(1);
    expect(turns[0]).toBeTruthy();
    const metadata = { turn_id: turns[0] };
    await seedSessionHistory(request, session, [
      { role: "user", content: prompt, metadata },
      { role: "assistant", content: full, metadata },
    ]);
  } finally {
    await page.context().setOffline(false);
  }
  await expect(answer).toHaveText([full]);
  await expect(page.locator('[data-connection-status="online"]').first()).toBeVisible();
  await expect(answer.getByRole("status")).toHaveCount(0);
  expect(turns).toHaveLength(1);
});

test("服务端错误后合并历史，保留半截正文和告警，不误报用户停止", async ({ page, request }) => {
  const session = await seedSession(request);
  const prompt = "trigger the error case";
  const partial = "The capital of France is";
  let turnId = "";
  page.on("request", (req) => {
    if (req.url().endsWith("/api/agent/chat")) turnId = req.postDataJSON().turn_id;
  });
  await page.route(`**/api/runtime/sessions/${session}/history*`, async (route) => {
    if (!turnId || new URL(route.request().url()).searchParams.has("limit")) {
      return route.continue();
    }
    const metadata = { turn_id: turnId };
    await route.fulfill({ json: {
      session_id: session, count: 2, history: [
        { role: "user", content: prompt, metadata },
        { role: "assistant", content: partial, metadata: { ...metadata, message_id: "saved-partial" } },
      ],
    } });
  });
  await page.goto(`/workspace/sessions/${session}`);
  await composer(page).fill(prompt);
  await composer(page).press("Control+Enter");
  // 用持久化 id 确认历史已经合并，避免只测到合并前短暂出现的标记。
  const saved = page.getByRole("log").locator('[data-message-id="saved-partial"]');
  await expect(saved).toContainText(partial);
  await expect(saved.getByText("Stopped", { exact: true })).toHaveCount(0);
  await expect(saved.getByText("stream interrupted by test", { exact: true })).toBeVisible();
  await expect(page.getByRole("log").locator("[data-message-id]")).toHaveCount(2);
});

for (const locale of ["en-US", "zh-CN"]) {
  test.describe(locale, () => {
    test.use({ locale });
    test("直连 chat 流失败可见断线状态，手动重试不产生重复请求", async ({ page }) => {
      await checkManualRetry(page, locale === "zh-CN");
    });
  });
}

async function checkManualRetry(page: Page, zh: boolean) {
  await seedSession(page.request);

  let chatRequests = 0;
  let streamRequests = 0;

  // 直连 chat 流：立即失败（模拟通道断开）。
  await page.route("**/api/agent/chat*", async (route) => {
    chatRequests += 1;
    await route.fulfill({
      status: 500,
      contentType: "application/json",
      body: JSON.stringify({ error: "agent chat stream offline" }),
    });
  });

  // 会话运行时流：保持健康（空流 + 等待重连），用于证明断线状态并非来自会话流。
  await page.route(
    "**/api/runtime/sessions/e2e-session-1/runtime/stream*",
    async (route) => {
      streamRequests += 1;
      await route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: "",
      });
    },
  );

  // 权威历史：断线窗口内一并失败。只断 chat、其余健康时，应用会**自动**用
  // 成功的权威历史收敛掉降级态（P1-4 断流收敛），离线徽标一帧即逝——手动重试
  // 入口在用户点得到之前就没了。真实断线（chat + history 同时不可用）才留得住
  // 这个窗口；恢复交给「重试」自带的历史探活来收口（见用例末尾断言）。
  let historyBroken = true;
  await page.route(
    "**/api/runtime/sessions/e2e-session-1/history*",
    async (route) => {
      if (historyBroken) {
        await route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({ error: "runtime backend offline" }),
        });
        return;
      }
      await route.continue();
    },
  );

  await page.goto("/workspace/chats/e2e-session-1");
  await expect(composer(page)).toBeVisible({ timeout: 30_000 });

  await composer(page).fill("recover direct chat");
  await composer(page).press("Control+Enter");

  // 直连 chat 失败 → 线程 transport=error → 统一连接状态收敛为 offline。
  const badge = page.locator('[data-connection-status="offline"]').first();
  await expect(badge).toBeVisible({ timeout: 20_000 });

  await expect(badge).toHaveRole("status");
  await expect(badge).toContainText(zh ? "连接中断" : "Disconnected");
  const retry = badge.getByRole("button", { name: zh ? "重试" : "Retry" });
  await expect(retry).toBeVisible();

  // 后台恢复：重试的历史探活应当成功，降级随之收敛回在线。
  historyBroken = false;
  const streamsBeforeRetry = streamRequests;
  await retry.click();

  // 手动重试走会话运行时流（本地 last seq 拉齐）→ 立即发起新的 stream 请求。
  await expect
    .poll(() => streamRequests, { timeout: 10_000 })
    .toBeGreaterThan(streamsBeforeRetry);
  // 且不重发直连 chat 请求：整场只应有一次 agent/chat 提交。
  expect(chatRequests).toBe(1);

  // 重试同时做一次权威历史探活（GET session history，不重发 chat）：探活成功即
  // 清除降级，顶栏收敛回在线、断线徽标消失——不必等下一条 chat 回合的 meta 事件，
  // 否则空闲会话上点「重试」看不出任何变化（按钮形同失效）。
  const online = page.locator('[data-connection-status="online"]').first();
  await expect(online).toBeVisible({ timeout: 15_000 });
  await expect(online).toContainText(zh ? "在线" : "Live");
  await expect(page.locator('[data-connection-status="offline"]')).toHaveCount(0);
  expect(chatRequests).toBe(1);
}
