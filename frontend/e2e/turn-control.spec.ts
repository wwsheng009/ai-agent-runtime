import { expect, test } from "./fixtures";
import { resetMockState } from "./support";

test.beforeEach(async ({ page }) => {
  await resetMockState(page.request);
  await page.goto("/workspace/chats/new");
});

for (const locale of ["en-US", "zh-CN"]) {
  test.describe(locale, () => {
    test.use({ locale });
    for (const status of [503, 409]) interruptCase(status, locale === "zh-CN");
  });
}

function interruptCase(status: number, zh: boolean) {
  test(`interrupt ${status}: no false stopped marker or blind retry`, async ({ page }) => {
    const input = page.locator("textarea.app-chat-input");
    const ids: string[] = [];
    let snapshots = 0;
    await page.route("**/runtime/commands", (route) => {
      ids.push(route.request().postDataJSON().turn_id);
      return route.fulfill({ status, json: {
        code: status === 409 ? "VALIDATION_FAILED" : "CONFIG_INVALID",
      } });
    });
    await page.route("**/sessions/e2e-session-1/runtime", (route) => {
      if (!ids.length) return route.continue();
      snapshots++;
      return route.fulfill({ json: {
        session_id: "e2e-session-1", state: null, active_turn: {
          session_id: "e2e-session-1", turn_id: status === 409 ? "other" : ids[0],
          source: "agent_chat_stream", detached: true,
        },
      } });
    });
    await input.fill("interrupt this stream");
    const posted = page.waitForRequest("**/api/agent/chat");
    await input.press("Control+Enter");
    const turnId = (await posted).postDataJSON().turn_id;
    await expect(page.getByText(/Interruptible chunk 3\./).first()).toBeVisible();
    await input.press("Control+Enter");
    const notice = page.getByRole("status").filter({ hasText: zh ? "停止未确认" : "Stop not confirmed" });
    const stopped = page.getByText(zh ? "已停止" : "Stopped", { exact: true });
    await expect(notice).toBeVisible({ timeout: 4000 });
    await expect(stopped).toHaveCount(0);
    await expect.poll(() => snapshots).toBeGreaterThan(0);
    await expect(notice.getByRole("button", { name: zh ? "查看进度" : "Check progress" })).toBeVisible();
    const retry = notice.getByRole("button", { name: zh ? "重试停止" : "Retry stop" });
    await expect(page.getByText(/Interruptible chunk 20\./).first()).toBeVisible();
    if (status === 409) {
      await expect(retry).toHaveCount(0);
    } else {
      await expect(retry).toBeVisible();
      await expect(page.getByText(/Interruptible chunk 100\./).first()).toBeVisible();
      await expect(stopped).toHaveCount(0);
    }
    expect(ids).toEqual([turnId]);
  });
}

test("rejected first prompt stays editable across reload; correction sends only once", async ({ page }) => {
  const input = page.locator("textarea.app-chat-input");
  const prompt = "Keep this draft.\n  Preserve spacing.";
  const prompts: string[] = [];
  await page.route("**/api/agent/chat", (route) => {
    prompts.push(route.request().postDataJSON().messages[0].content);
    if (prompts.length > 1) return route.continue();
    return route.fulfill({ status: 400, json: {
      code: "VALIDATION_FAILED", context: { accepted: false, field: "team_ref" },
    } });
  });
  await input.fill(prompt);
  await input.press("Control+Enter");
  await expect(page.getByText(/Task not submitted.*team template/)).toBeVisible({ timeout: 5000 });
  await expect(input).toHaveValue(prompt);
  await page.reload();
  await expect(input).toHaveValue(prompt);
  expect(prompts).toEqual([prompt]);
  await input.fill("capital of france");
  await input.press("Control+Enter");
  await expect(page.getByText("The capital of France is Paris.")).toBeVisible();
  expect(prompts).toEqual([prompt, "capital of france"]);
  await expect(page.getByText(/Task not submitted/)).toHaveCount(0);
});

for (const mode of ["one creation and one command", "restore rejected image and retry in same session", "pending actor syncs history"] as const) {
  test(`first image prompt: ${mode}`, async ({ page }) => {
    const reject = mode === "restore rejected image and retry in same session";
    const pending = mode === "pending actor syncs history";
    const input = page.locator("textarea.app-chat-input");
    const posts: string[] = [];
    const prompts: unknown[] = [];
    let finished = false;
    if (pending) {
      await page.setViewportSize({ width: 320, height: 568 });
      await page.route("**/sessions/*/runtime", (route) => {
        const session_id = new URL(route.request().url()).pathname.split("/").at(-2);
        return route.fulfill({ json: { active_turn: null, state: {
          session_id, ...(finished ? { status: "idle", finalized_turn_id: "actor-1" } :
            { status: "running", current_turn_id: "actor-1" }),
        } } });
      });
      await page.route("**/sessions/*/history**", (route) => {
        const session_id = new URL(route.request().url()).pathname.split("/").at(-2);
        return route.fulfill({ json: { session_id, history: finished ? [
          { role: "user", content: "describe this png" },
          { role: "assistant", content: "mock answer for: describe this png" },
        ] : [] } });
      });
    }
    page.on("request", (request) => {
      if (request.method() !== "POST") return;
      const path = new URL(request.url()).pathname;
      if (["/api/agent/chat", "/api/runtime/sessions"].includes(path)) posts.push(path);
    });
    await page.route("**/runtime/commands", (route) => {
      const body = route.request().postDataJSON();
      if (body.type !== "submit_prompt") return route.continue();
      prompts.push(body);
      if (pending) return route.fulfill({ status: 202, json: {
        ok: true, pending: true, turn_id: "actor-1", attached_images: 1,
      } });
      if (reject && prompts.length === 1) {
        return route.fulfill({ status: 400, json: { code: "VALIDATION_FAILED", error: "images rejected" } });
      }
      return route.continue();
    });
    await input.fill("describe this png");
    const uploaded = page.waitForResponse("**/api/runtime/uploads");
    await page.locator("input[data-composer-file-input]").setInputFiles({
      name: "pixel.png", mimeType: "image/png",
      buffer: Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGNgZGIGAAAOAAfXb+R4AAAAAElFTkSuQmCC", "base64"),
    });
    expect((await uploaded).ok()).toBe(true);
    await expect(page.getByText(/uploaded, ready to send/i).first()).toBeVisible();
    expect(posts).toEqual([]);
    const send = page.getByRole("button", { name: "Start conversation" });
    if (pending) {
      await expect(send).toBeInViewport({ ratio: 0.95 });
      await send.click();
    } else await input.press("Control+Enter");
    await expect(page).toHaveURL(/\/workspace\/sessions\/e2e-/);
    if (reject) {
      await expect(input).toHaveValue("describe this png");
      await expect(page.getByText(/uploaded, ready to send/i).first()).toBeVisible();
      await input.press("Control+Enter");
    }
    const waiting = page.getByText(/Waiting for the session result or approval/);
    if (pending) {
      await expect(waiting).toBeVisible();
      finished = true;
    }
    await expect(page.getByText(/mock answer for: describe this png/).first()).toBeVisible({ timeout: 12000 });
    await expect(waiting).toHaveCount(0);
    if (reject) {
      const sessionUrl = page.url();
      await page.reload();
      const log = page.getByRole("log");
      await expect(log.getByText("describe this png", { exact: true })).toHaveCount(1);
      await expect(log.getByText("mock answer for: describe this png", { exact: true })).toBeVisible();
      await expect(page).toHaveURL(sessionUrl);
    }
    expect(posts).toEqual(["/api/runtime/sessions"]);
    expect(prompts).toHaveLength(reject ? 2 : 1);
    for (const body of prompts) expect(body).toMatchObject({
      images: ["/mock/uploads/pixel.png"], prompt: "describe this png",
    });
  });
}

test("suggestions are clickable on short screens; undo preserves the previous draft", async ({ page }) => {
  let sent = 0;
  page.on("request", (req) => { if (req.url().endsWith("/api/agent/chat")) sent++; });
  const input = page.locator("textarea.app-chat-input");
  const original = "只分析，不要改代码。";
  let first = "";
  for (const [width, height] of [[320, 568], [375, 667], [390, 480], [390, 844], [1366, 768]]) {
    await page.setViewportSize({ width, height });
    await input.fill(original);
    for (const title of ["Analyze project", "Implement a change", "Review code", "Create a plan"]) {
      const card = page.getByRole("button", { name: new RegExp(`^${title}`) });
      await card.evaluate((button) => button.scrollIntoView({ block: "center" }));
      await expect.poll(() => card.evaluate((button) => {
        const box = button.getBoundingClientRect();
        return button.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2));
      })).toBe(true);
      await card.click();
      await expect(input).toBeFocused();
      await expect(input).toBeInViewport();
      if (title === "Analyze project") {
        first = await input.inputValue();
        expect(first.startsWith(`${original}\nAnalyze`)).toBe(true);
      } else {
        expect((await input.inputValue()).startsWith(`${first}\n`)).toBe(true);
        await page.getByRole("button", { name: "Undo insertion" }).click();
        await expect(input).toHaveValue(first);
      }
    }
  }
  await page.reload();
  await expect(input).toHaveValue(first);
  expect(sent).toBe(0);
});
