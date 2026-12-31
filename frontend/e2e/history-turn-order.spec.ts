import { expect, test } from "./fixtures";
import { resetMockState, seedSession } from "./support";

test("重试后历史只返回成功回合，旧错误仍排在重试提问之前", async ({ page, request }) => {
  await resetMockState(request);
  const session = await seedSession(request);
  const turns: string[] = [];
  await page.route("**/api/agent/chat", async (route) => {
    turns.push(route.request().postDataJSON().turn_id);
    if (turns.length > 1) return route.continue();
    const error = { turn_id: turns[0], error: "first request failed", status: "failed" };
    await route.fulfill({
      contentType: "text/event-stream",
      body: `event: error\ndata: ${JSON.stringify(error)}\n\n`,
    });
  });
  await page.route(`**/api/runtime/sessions/${session}/history*`, async (route) => {
    const history: Array<Record<string, unknown>> = [
      { role: "system", content: "Test system", metadata: { message_id: "sys" } },
    ];
    if (turns.length > 1) {
      const turn_id = turns[1];
      history.push(
        { role: "user", content: "pwd", metadata: { message_id: "retry", turn_id } },
        { role: "assistant", content: "Directory result", metadata: { message_id: "answer", turn_id } },
      );
    }
    await route.fulfill({ json: { session_id: session, count: history.length, history } });
  });

  await page.goto(`/workspace/sessions/${session}`);
  const rows = page.getByRole("log").locator("[data-message-id]");
  const input = page.locator(".app-chat-input");
  await expect(rows.first()).toHaveAttribute("data-message-id", "sys");
  await input.fill("pwd");
  await input.press("Control+Enter");
  await expect(rows.last()).toContainText("first request failed");
  await expect(page.locator('[data-connection-status="online"]').first()).toBeVisible();
  await expect(rows).toHaveCount(2);
  await input.fill("pwd");
  await expect(page.getByRole("button", { name: "Send", exact: true })).toBeEnabled();
  await input.press("Control+Enter");

  // 等待历史替换本地 id，避免只检查同步前的瞬时顺序。
  await expect(page.getByRole("log").locator('[data-message-id="answer"]')).toContainText("Directory result");
  expect(await rows.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-message-id")))).toEqual([
    "sys", `turn-${turns[0]}-assistant`, "retry", "answer",
  ]);
});
