import type { Page } from "@playwright/test";

import { expect, test } from "./fixtures";
import { resetMockState, seedSession, seedSessionHistory } from "./support";

const sessionId = "e2e-session-1";
const textRow = '[data-chat-flow-kind="assistant-step"][data-chat-flow-key*=":text:"]';
const streamingText = (page: Page) => page.locator('article[aria-busy="true"]').locator(textRow);

// Hold the first runtime connection until the target row has been claimed.
// A reconnect must not replay this frame.
async function queueDelta(page: Page, delta: string, turnId?: string) {
  let release!: () => void;
  const ready = new Promise<void>((resolve) => { release = resolve; });
  let delivered = false;
  await page.route(`**/api/runtime/sessions/${sessionId}/runtime/stream*`, async (route) => {
    await ready;
    const event = {
      type: "assistant_delta", session_id: sessionId, turn_id: turnId,
      payload: { turn_id: turnId, delta, stream_id: "s1", sequence: 1, seq: 101 },
      timestamp: "2026-08-30T00:00:00Z",
    };
    const body = delivered ? "" : `event: runtime_event\ndata: ${JSON.stringify(event)}\n\n`;
    delivered = true;
    await route.fulfill({ contentType: "text/event-stream", body });
  });
  return release;
}

test.beforeEach(async ({ page }) => {
  await resetMockState(page.request);
  await seedSession(page.request);
});

test("直连 chat 逐步显示正文，runtime 镜像不重复写入，全文替换后只留一份", async ({ page }) => {
  const release = await queueDelta(page, "final-");
  await page.goto(`/workspace/chats/${sessionId}`);
  const input = page.locator(".app-chat-input");
  await input.fill("live prefix");
  await input.press("Control+Enter");
  // The mock server sends a real prefix chunk and later a mode=replace snapshot.
  await expect(streamingText(page)).toHaveText("final-");
  const response = page.waitForResponse((r) => r.url().includes("/runtime/stream") && r.ok());
  release();
  await response;
  await expect(streamingText(page)).toHaveText("final-");
  await expect(page.locator('[role="log"]').locator(textRow)).toHaveText(["final-answer"]);
  await expect(streamingText(page)).toHaveCount(0);
});

test("续传时 runtime 增量实时写入半截答复，回合结束后与历史对齐", async ({ page }) => {
  const turnId = "resumed-turn";
  const prompt = { role: "user", content: "show streaming" };
  await seedSessionHistory(page.request, sessionId, [prompt, { role: "assistant", content: "final" }]);
  let running = true;
  await page.route(`**/api/runtime/sessions/${sessionId}/runtime`, (route) => route.fulfill({
    json: {
      session_id: sessionId, state: null,
      active_turn: running ? { session_id: sessionId, turn_id: turnId, detached: true, source: "agent_chat_stream" } : null,
    },
  }));
  const release = await queueDelta(page, "-", turnId);
  await page.goto(`/workspace/chats/${sessionId}`);
  await expect(streamingText(page)).toHaveText("final");
  release();
  await expect(streamingText(page)).toHaveText("final-");
  await seedSessionHistory(page.request, sessionId, [prompt, { role: "assistant", content: "final-answer" }]);
  running = false;
  await expect(streamingText(page)).toHaveCount(0);
  await expect(page.locator('[role="log"]').locator(textRow)).toHaveText(["final-answer"]);
});
