import { expect, test } from "./fixtures";
import { resetMockState, seedLanguage } from "./support";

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
  // The preview server does not inject the runtime server's base tag for deep URLs.
  // Enter through the root and use client-side navigation, as the workspace does.
  await page.goto("/");
  await expect(page.locator("textarea.app-chat-input")).toBeVisible();
  await page.evaluate(() => {
    window.history.pushState(null, "", "/runtime/connectors");
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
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
});
