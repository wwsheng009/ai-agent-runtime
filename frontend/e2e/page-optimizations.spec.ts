import { expect, test } from "./fixtures";
import { resetMockState, seedLanguage, seedProfiles } from "./support";

test.beforeEach(async ({ page, request }) => {
  await resetMockState(request);
  await seedLanguage(page, "en-US");
});

test("logs on a phone use explicit list/detail navigation and retain the selected row", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/logs?follow=off");
  const row = page.getByRole("button", { name: /provider call failed: upstream timeout/ });
  const back = page.getByRole("button", { name: "Back to log list", exact: true });
  await expect(row).toBeVisible();
  await expect(back).toBeHidden();
  await row.click();
  await expect(back).toBeVisible();
  await expect(back).toBeFocused();
  await expect(row).toBeHidden();
  await expect(page).toHaveURL(/cursor=41/);
  await back.click();
  await expect(row).toBeVisible();
  await expect(row).toBeFocused();
  await expect(back).toBeHidden();
  await expect(page).toHaveURL(/cursor=41/);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
});

test("logs preserve a split desktop view and keep focus visible across a breakpoint", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/logs?follow=off");
  const row = page.getByRole("button", { name: /provider call failed: upstream timeout/ });
  const back = page.getByRole("button", { name: "Back to log list", exact: true });
  await row.click();
  await expect(row).toBeVisible();
  await expect(back).toBeHidden();
  await row.focus();
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(row).toBeVisible();
  await row.click();
  await expect(back).toBeFocused();
  await page.setViewportSize({ width: 1440, height: 900 });
  await expect(row).toBeVisible();
  await expect(back).toBeHidden();
  expect(await page.evaluate(() => {
    const active = document.activeElement;
    return active !== document.body && active instanceof HTMLElement && active.getClientRects().length > 0;
  })).toBe(true);
});

test("connector secondary actions are keyboard accessible without crowding a phone row", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const actionLabel = "Inspect connector configuration and its current synthetic routing details";
  await page.route("**/api/connectors**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    let payload: object = { items: [] };
    if (path.endsWith("/schema")) {
      payload = { version: "1", providers: [{
        provider: "fixture", label: "Fixture", modes: ["polling"], fields: [],
        actions: [{ key: "inspect", label: actionLabel, fields: [] }],
      }] };
    } else if (path === "/api/connectors") {
      payload = { items: [{
        id: "fixture-row", provider: "fixture", name: "UI regression connector", enabled: true,
        mode: "polling", settings: {}, secret_keys: [], policy: {},
      }] };
    }
    await route.fulfill({ json: payload });
  });
  await page.goto("/runtime/connectors");
  const settings = page.getByRole("dialog", { name: "Settings", exact: true });
  await expect(settings.getByRole("heading", { name: "Connectors", exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Disable", exact: true })).toBeVisible();
  const more = page.getByRole("button", { name: "More · UI regression connector", exact: true });
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await more.focus();
  await page.keyboard.press("Enter");
  await expect(more).toHaveAttribute("aria-expanded", "true");
  await expect(page.getByRole("button", { name: "Logs", exact: true })).toBeFocused();
  await expect(page.getByRole("button", { name: actionLabel, exact: true })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  await page.keyboard.press("Escape");
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await expect(more).toBeFocused();
  await more.click();
  await page.getByText("IM connectors", { exact: true }).first().click();
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await more.click();
  await settings.getByRole("button", { name: "Logs", exact: true }).click();
  const logs = page.getByRole("dialog", { name: "Connector logs" });
  const close = logs.locator("header").getByRole("button", { name: "Close", exact: true });
  await expect(close).toBeFocused();
  await close.click();
  await expect(logs).toBeHidden();
  await expect(more).toBeFocused();
});

test("workspace composer keeps primary actions visible on a phone and exposes the rail from More", async ({
  page,
}) => {
  await page.setViewportSize({ width: 375, height: 844 });
  await page.goto("/");

  const composer = page.locator("textarea.app-chat-input");
  await expect(composer).toHaveCount(1);
  await expect(composer).toBeVisible();

  const send = page.getByRole("button", {
    name: "Start conversation",
    exact: true,
  });
  await expect(send).toBeVisible();
  const sendBox = await send.boundingBox();
  expect(sendBox).not.toBeNull();
  expect((sendBox?.x ?? 0) + (sendBox?.width ?? 0)).toBeLessThanOrEqual(375);

  const backdrop = page.getByTestId("right-rail-overlay-backdrop");
  const more = page.getByRole("button", { name: "More actions" });
  const railMenuItem = page.getByRole("menuitem", { name: "Expand right panel" });
  const rail = page.getByRole("dialog", { name: "Right rail (overlay)" });
  const close = rail.getByRole("button", { name: "Collapse right panel" });
  await expect(backdrop).toHaveCount(0);
  for (const method of ["Escape", "backdrop", "close"]) {
    await more.click();
    await expect(railMenuItem).toBeFocused();
    await railMenuItem.click();
    await expect(backdrop).toBeVisible();
    await expect(close).toBeFocused();
    if (method === "Escape") {
      await rail.getByTestId("artifact-panel-more-trigger").click();
      await page.keyboard.press("Escape");
      await expect(rail.getByTestId("artifact-panel-more-trigger")).toBeFocused();
      await page.keyboard.press("Escape");
    } else if (method === "backdrop") {
      await backdrop.click({ position: { x: 8, y: 80 } });
    } else {
      await close.click();
    }
    await expect(rail).toBeHidden();
    await expect(more).toBeFocused();
  }
});

test("desktop More skips hidden items and the 288px rail keeps all tabs in view", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/");
  const more = page.getByTestId("topbar-more-trigger");
  await more.press("ArrowDown");
  await expect(page.getByRole("menuitem", { name: "Usage" })).toBeFocused();
  await page.keyboard.press("ArrowUp");
  await expect(page.getByRole("menuitem", { name: "Runtime" })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(more).toBeFocused();

  await page.getByTestId("artifact-panel-tab-artifacts").click();
  await expect(page.getByTestId("right-rail-resize-handle")).toHaveAttribute("aria-valuenow", "288");
  for (const id of ["tab-artifacts", "tab-files", "tab-git", "more-trigger"]) {
    const item = page.getByTestId(`artifact-panel-${id}`);
    await expect(item).toBeInViewport({ ratio: 1 });
    if (id !== "more-trigger") {
      expect(await item.locator("span").first().evaluate((label) => label.scrollWidth <= label.clientWidth)).toBe(true);
    }
  }
  await page.setViewportSize({ width: 375, height: 844 });
  await expect(page.getByTestId("right-rail-resize-handle")).toHaveCount(0);
  await page.setViewportSize({ width: 1440, height: 900 });
  await expect(page.getByTestId("artifact-panel-more-trigger")).toBeVisible();
});

test("config read failure blocks writes and offers a retry on a deep link", async ({ page }) => {
  await page.route("**/api/runtime/config/document", (route) =>
    route.fulfill({ status: 503, json: { error: "Config read failed" } }),
  );
  await page.goto("/runtime/config");
  await expect(page.getByText("Config unavailable", { exact: true })).toBeVisible();
  await expect(page.getByText("Synced", { exact: true })).toHaveCount(0);
  await expect(page.getByRole("alert").filter({ hasText: "Config read failed" })).toBeVisible();
  for (const name of ["Generate preview", "Save to file", "Restart runtime-server"]) {
    await expect(page.getByRole("button", { name, exact: true })).toBeDisabled();
  }
  await expect(page.getByRole("button", { name: "Reload", exact: true })).toBeEnabled();
});

test("settings traps keyboard focus and returns it to the trigger", async ({ page }) => {
  await page.goto("/workspace/chats/new");
  const trigger = page.getByRole("button", { name: "Settings", exact: true });
  await trigger.click();
  const dialog = page.getByRole("dialog", { name: /settings/i });
  await expect(dialog).toHaveAttribute("aria-modal", "true");
  const first = dialog.getByRole("button", { name: "Close settings" });
  await expect(first).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(dialog.locator(":focus")).toHaveCount(1);
  await expect(first).not.toBeFocused();
  await page.keyboard.press("Tab");
  await expect(first).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(trigger).toBeFocused();
});

test.describe("touch composer", () => {
  test.use({ hasTouch: true, reducedMotion: "reduce" });
  for (const locale of ["en-US", "zh-CN"]) {
    test(`${locale}: send and stop remain reachable on small phones`, async ({ page, request }) => {
      const zh = locale === "zh-CN";
      if (zh) {
        await seedLanguage(page, locale);
        const name = "profile-with-a-long-display-name";
        await seedProfiles(request, { profiles: [{ name }], defaultProfile: name });
      }
      await page.route("**/runtime/commands", (route) =>
        route.fulfill({ json: { ok: true, cancelled: true, channel: "active_turn" } }),
      );
      await page.setViewportSize({ width: 320, height: 720 });
      await page.goto("/");
      await expect(page.locator("[data-composer-profile-supported]")).toHaveAttribute(
        "data-composer-profile-supported", String(zh),
      );
      if (!zh) await expect(page.locator("[data-composer-profile-unsupported]")).toHaveCount(1);
      await page.locator("textarea.app-chat-input").fill("interrupt this stream");
      const send = page.getByRole("button", { name: zh ? "开始对话" : "Start conversation", exact: true });
      const stop = page.getByRole("button", { name: zh ? "停止响应" : "Stop response", exact: true });
      for (const button of [send, stop]) {
        await expect(button).toBeEnabled();
        for (const width of [430, 414, 390, 375, 320]) {
          await page.setViewportSize({ width, height: 720 });
          await expect(button).toBeInViewport({ ratio: 1 });
        }
        await button.tap();
        if (button === send) await expect(page.getByText(/Interruptible chunk 1/)).toBeVisible();
      }
      await expect(stop).toBeHidden();
    });
  }
});
