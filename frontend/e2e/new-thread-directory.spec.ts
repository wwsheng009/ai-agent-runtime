import type { Page } from "@playwright/test";

import { expect, test } from "./fixtures";
import { resetMockState } from "./support";

const registry = "**/api/runtime/workspace-directories";
const directory = { id: "dir-new", path: "E:\\work\\new-project" };

async function register(page: Page) {
  await page.getByRole("button", { name: "Add directory", exact: true }).last().click();
  const dialog = page.getByRole("dialog", { name: "Add workspace directory" });
  await dialog.getByLabel("Directory path").fill(directory.path);
  await dialog.locator('button[type="submit"]').click();
  await expect(dialog).toHaveCount(0);
}

test.beforeEach(async ({ page }) => {
  await resetMockState(page.request);
});

test("取消添加目录后回到实际入口，草稿和工作目录不变", async ({ page }) => {
  await page.goto("/workspace/chats/new");
  const input = page.locator("textarea.app-chat-input");
  await input.fill("Keep this draft");
  const selection = page.getByLabel("workspace", { exact: true });
  const initial = await selection.inputValue();
  const triggers = page.getByRole("button", { name: "Add directory", exact: true });
  expect(await triggers.count()).toBeGreaterThanOrEqual(2);
  for (const trigger of [triggers.last(), triggers.first()]) {
    await trigger.click();
    const dialog = page.getByRole("dialog", { name: "Add workspace directory" });
    await expect(dialog.getByLabel("Directory path")).toBeFocused();
    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect(dialog).toHaveCount(0);
    await expect(trigger).toBeFocused();
    await expect(input).toHaveValue("Keep this draft");
    await expect(selection).toHaveValue(initial);
  }
});

test("registration refresh does not reuse an in-flight empty directory list", async ({ page }) => {
  let releaseInitial!: () => void;
  let releaseRefresh!: () => void;
  const initial = new Promise<void>((resolve) => { releaseInitial = resolve; });
  const refresh = new Promise<void>((resolve) => { releaseRefresh = resolve; });
  let reads = 0;
  await page.route(registry, async (route) => {
    if (route.request().method() === "POST") {
      return route.fulfill({ status: 201, json: { directory } });
    }
    if (++reads === 1) {
      await initial;
      return route.fulfill({ json: { directories: [], count: 0 } });
    }
    await refresh;
    return route.fulfill({ json: {
      directories: [{ ...directory, exists: true, name: "Revalidated" }], count: 1,
    } });
  });
  try {
    await page.goto("/workspace/chats/new");
    await expect.poll(() => reads).toBe(1);
    await register(page);
    await expect.poll(() => reads, { timeout: 4000 }).toBe(2);
    const selected = page.getByLabel("workspace", { exact: true }).locator("option:checked");
    await expect(selected).toHaveText(directory.path);
    releaseInitial();
    releaseRefresh();
    await expect(selected).toContainText("Revalidated");
  } finally {
    releaseInitial();
    releaseRefresh();
  }
});

test("an unavailable directory blocks submission without discarding the draft", async ({ page }) => {
  let registered = false;
  const posts: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST") posts.push(new URL(request.url()).pathname);
  });
  await page.route(registry, (route) => {
    if (route.request().method() === "POST") {
      registered = true;
      return route.fulfill({ json: { directory, existing: true } });
    }
    const directories = [{ ...directory, exists: !registered }];
    return route.fulfill({ json: { directories, count: 1 } });
  });
  await page.goto("/workspace/chats/new");
  const input = page.locator("textarea.app-chat-input");
  await input.fill("Keep this text");
  const select = page.getByLabel("workspace", { exact: true });
  await expect(select.locator("option")).toHaveCount(2);
  await register(page);
  await expect(select).toHaveAttribute("aria-invalid", "true");
  const send = page.getByRole("button", { name: "Start conversation" });
  await expect(send).toBeDisabled();
  await expect(send).toHaveAccessibleDescription("Directory unavailable — select again");
  await expect(send).toHaveAttribute("title", "Directory unavailable — select again");
  await input.press("Control+Enter");
  await expect(input).toHaveValue("Keep this text");
  await select.selectOption("");
  await expect(send).toBeEnabled();
  await expect(send).not.toHaveAttribute("aria-describedby");
  expect(posts).toEqual(["/api/runtime/workspace-directories"]);
});
