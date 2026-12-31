import { expect, test } from "./fixtures";
import { resetMockState, seedSession, seedSessionHistory } from "./support";

test("a deep link renders history even when the session directory arrives last", async ({ page }) => {
  await resetMockState(page.request);
  const id = await seedSession(page.request, { id: "early-history", title: "Directory title" });
  await seedSessionHistory(page.request, id, [
    { role: "user", content: "Show the result" },
    { role: "assistant", content: "First history response" },
  ]);
  let release!: () => void;
  const directory = new Promise<void>((resolve) => { release = resolve; });
  await page.route(/\/api\/runtime\/sessions(?:\?|$)/, async (route) => {
    await directory;
    await route.continue();
  });
  let historyReads = 0;
  page.on("request", (req) => {
    const url = new URL(req.url());
    // Trajectory fallback reads its own paginated window.
    if (url.pathname.endsWith(`/${id}/history`) && !url.searchParams.has("limit")) historyReads++;
  });
  const log = page.getByRole("log");
  try {
    await page.goto(`/workspace/sessions/${id}`);
    await expect(log).toContainText("First history response");
  } finally {
    release();
  }
  await expect(page.getByRole("button", { name: /Directory title/ }).first()).toBeVisible();
  await expect(log.locator("[data-message-id]")).toHaveCount(2);
  await expect(log).toContainText("First history response");
  expect(historyReads).toBe(1);
});

test("editing the composer keeps settled Markdown nodes mounted", async ({ page }) => {
  await resetMockState(page.request);
  await page.goto("/workspace");
  const input = page.locator(".app-chat-input");
  await input.fill("capital check");
  await input.press("Control+Enter");
  await expect(page.getByText("The capital of France is Paris.").first()).toBeVisible();

  await seedSessionHistory(page.request, "e2e-session-1", [
    { role: "user", content: "What should stay mounted?" },
    { role: "assistant", content: "Keep **this paragraph** mounted." },
  ]);
  await page.reload();
  const paragraph = page.getByRole("log").locator(".app-chat-copy p").filter({
    hasText: "Keep this paragraph mounted.",
  });
  await expect(paragraph).toBeVisible();
  const original = await paragraph.evaluateHandle((node) => node);
  try {
    await input.fill("A new draft");
    await expect(input).toHaveValue("A new draft");
    await input.press("End");
    await input.press("x");
    await expect(input).toHaveValue("A new draftx");
    await expect(paragraph).toBeVisible();
    expect(await paragraph.evaluate((node, previous) => node === previous, original)).toBe(true);
  } finally {
    await original.dispose();
  }
});

test("history opens the selected evidence after switching sessions", async ({ page }) => {
  await resetMockState(page.request);
  for (const id of ["proof-one", "proof-two"]) {
    await seedSession(page.request, { id });
    await seedSessionHistory(page.request, id, [
      { role: "user", content: "Show the results" },
      {
        role: "assistant",
        content: `Results for **${id}**`,
        metadata: {
          workspace_related_artifacts: [
            { name: "summary.json", content: { summary: id } },
            { name: "details.json", content: { result: `verified-${id}` } },
          ],
        },
      },
    ]);
  }
  await page.goto("/workspace/sessions/proof-one");
  const log = page.getByRole("log");
  const dialog = page.getByRole("dialog", { name: "details.json" });
  for (const id of ["proof-one", "proof-two"]) {
    if (id === "proof-two") {
      await page.getByRole("button", { name: /proof-two/ }).click();
    }
    await expect(log).toContainText(`Results for ${id}`);
    await log.getByRole("button", { name: /Related evidence.*Evidence: 2 · collapsed/ }).click();
    await log.getByRole("button", { name: /details\.json/ }).click();
    await expect(dialog).toContainText(`verified-${id}`);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
  }
});

test("conversation, dock and composer share the main column width across resizes", async ({ page }) => {
  await resetMockState(page.request);
  await seedSession(page.request, { id: "width-test" });
  await seedSessionHistory(page.request, "width-test", [
    { role: "user", content: "Check the column" },
    { role: "assistant", content: "Ready" },
  ]);
  await page.goto("/workspace/sessions/width-test");
  const log = page.getByRole("log");
  await expect(log).toContainText("Ready");
  const widthError = () =>
    log.evaluate((timeline) => {
      const main = document.querySelector("#workspace-preview")!;
      const composer = main.querySelector(".app-chat-input")!
        .closest('[class*="--app-chat-content-width-composer"]')!;
      const dock = main.querySelector('[class*="--app-chat-content-width-dock"]')!;
      const expected = Math.max(680, Math.min(main.getBoundingClientRect().width * 0.64, 920));
      return Math.max(
        Math.abs(parseFloat(getComputedStyle(timeline).maxWidth) - expected),
        Math.abs(parseFloat(getComputedStyle(dock).maxWidth) - (expected - 32)),
        Math.abs(parseFloat(getComputedStyle(composer).maxWidth) - (expected + 32)),
      );
    });
  for (const width of [375, 1280, 2560, 1180, 1740]) {
    await page.setViewportSize({ width, height: 900 });
    await expect.poll(widthError).toBeLessThan(1);
  }

  // Resize the sidebar without a window resize event.
  const mainWidth = () => page.locator("#workspace-preview").evaluate((node) => node.clientWidth);
  const before = await mainWidth();
  await page.getByTestId("left-sidebar-resize-handle").press("End");
  await expect.poll(mainWidth).toBeLessThan(before);
  await expect.poll(widthError).toBeLessThan(1);
});
