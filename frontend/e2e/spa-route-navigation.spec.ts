import { expect, test } from "./fixtures";
import { resetMockState, seedSession } from "./support";

// 日志和用量切页，配置与自动化在原工作台上打开设置窗口；都不能整页刷新。
//
// 修复前的失败形态：<Routes> 在同一位置复用 RetryableLazyRoute 实例（props 变、
// state 不变），lazy 组件身份仍来自上一条路由 → URL 变了但页面没变（假跳转），
// 目标页 chunk 也永远不会被请求。
//
// 现有 spec 全部用 page.goto 直达，覆盖不到「站内点击」这条路径，所以单独补一份。

/** 文档加载计数：SPA 跳转不增加，整页刷新（新 document）会 +1。 */
const SPA_LOADS_KEY = "e2e.spaDocumentLoads";

const TARGETS = [
  {
    label: "Logs",
    href: "/logs",
    expectText: "runtime-server listening on 0.0.0.0:8101",
  },
  { label: "Usage", href: "/usage", expectText: "Session & global usage" },
] as const;

test.beforeEach(async ({ page }) => {
  await resetMockState(page.request);
  await page.addInitScript((key) => {
    const loads = Number(window.sessionStorage.getItem(key) ?? "0") + 1;
    window.sessionStorage.setItem(key, String(loads));
  }, SPA_LOADS_KEY);
});

test("已有会话跨日志、用量和配置后返回原会话与草稿", async ({ page }) => {
  const id = await seedSession(page.request, { id: "return-origin", title: "Origin" });
  const path = `/workspace/sessions/${id}`;
  await page.goto(path);
  const input = page.locator("textarea.app-chat-input");
  await input.fill("Unsent in origin");
  const back = page.getByRole("link", { name: "Back to workspace", exact: true });
  for (const href of ["/logs", "/usage"]) {
    await page.locator(`header a[href="${href}"]:visible`).first().click();
    await expect(page).toHaveURL((url) => url.pathname === href);
    await expect(back).toHaveAttribute("href", path);
  }
  await page.locator('header a[href="/runtime/config"]:visible').click();
  const settings = page.getByRole("dialog", { name: "Settings", exact: true });
  const close = settings.getByRole("button", { name: "Close settings" });
  await expect(settings.getByRole("heading", { name: "Provider config" })).toBeVisible();
  await close.click();
  await expect(page).toHaveURL((url) => url.pathname === path);
  await expect(input).toHaveValue("Unsent in origin");

  await page.getByTestId("topbar-automation").click();
  await expect(page).toHaveURL((url) => url.pathname === "/automation");
  await settings.getByRole("tab", { name: "Templates" }).click();
  await expect(page).toHaveURL(/\/automation\?view=templates$/);
  await close.click();
  await expect(page).toHaveURL((url) => url.pathname === path);
  await expect(page.getByTestId("topbar-automation")).toBeFocused();
  await expect(input).toHaveValue("Unsent in origin");
  expect(await page.evaluate(key => sessionStorage.getItem(key), SPA_LOADS_KEY)).toBe("1");

  // 新文档直接打开独立页，不应沿用之前的来源。
  await page.goto("/usage");
  await expect(back).toHaveAttribute("href", "/workspace/chats/new");
});

test("窄屏从更多入口查看日志，返回同一会话且保留草稿", async ({ page }) => {
  const id = await seedSession(page.request, { id: "narrow-logs", title: "Origin" });
  const path = `/workspace/sessions/${id}`;
  await page.setViewportSize({ width: 640, height: 568 });
  await page.goto(path);
  const input = page.locator("textarea.app-chat-input");
  await input.fill("Keep this draft");
  const more = page.getByTestId("topbar-more-trigger");
  const direct = page.getByRole("link", { name: "Logs", exact: true });
  const logs = page.getByRole("menuitem", { name: "Logs", exact: true });
  await more.click();
  await expect(direct).toBeVisible();
  await expect(logs).toBeHidden();
  await more.click();

  await page.setViewportSize({ width: 320, height: 568 });
  await more.click();
  await expect(direct).toBeHidden();
  await expect(logs).toBeInViewport({ ratio: 1 });
  await logs.click();
  await expect(page).toHaveURL((url) => url.pathname === "/logs");
  await expect(page.getByText(TARGETS[0].expectText).first()).toBeVisible();
  await page.getByRole("link", { name: "Back to workspace", exact: true }).click();
  await expect(page).toHaveURL((url) => url.pathname === path);
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await expect(input).toHaveValue("Keep this draft");
});

for (const missing of [false, true]) {
  test(`自动化新建任务：目录${missing ? "字段缺失" : "列表为空"}时可手填、取消并返回`, async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 568 });
    await page.goto("/workspace/chats/new");
    const input = page.locator("textarea.app-chat-input");
    await input.fill("Draft before automation");
    await page.getByTestId("topbar-automation").click();
    const settings = page.getByRole("dialog", { name: "Settings", exact: true });
    const create = settings.getByRole("navigation", { name: "Automation tasks" })
      .getByRole("button", { name: "New task", exact: true });
    await expect(create).toBeVisible();
    const registry = "**/api/runtime/workspace-directories";
    if (missing) {
      await page.route(registry, (route) => route.fulfill({ json: {} }));
    }
    const [response] = await Promise.all([page.waitForResponse(registry), create.click()]);
    if (!missing) expect(await response.json()).toMatchObject({ directories: [], count: 0 });
    const dialog = page.getByRole("dialog", { name: "New task" });
    await expect(dialog.getByRole("textbox", { name: "Task name" })).toBeFocused();
    const cancel = dialog.getByRole("button", { name: "Cancel", exact: true });
    await expect(cancel).toBeInViewport({ ratio: 1 });
    await dialog.getByText("Workspace", { exact: true }).click();
    const warning = dialog.getByText("Could not load workspaces. Enter a path manually.");
    if (missing) await expect(warning).toBeVisible();
    else await expect(warning).toBeHidden();
    await dialog.getByRole("textbox", { name: /Target workspace/ }).fill("E:/projects/demo");
    await cancel.click();
    await expect(dialog).toBeHidden();
    await expect(create).toBeFocused();
    await settings.getByRole("button", { name: "Close settings" }).click();
    await expect(settings).toBeHidden();
    await expect(input).toHaveValue("Draft before automation");
  });
}

test("更多 → Runtime 在当前工作台打开设置，关闭后焦点返回更多", async ({ page }) => {
  await page.goto("/workspace");
  const more = page.getByTestId("topbar-more-trigger");
  await more.click();
  await page.getByRole("menuitem", { name: "Runtime settings", exact: true }).click();
  await expect(page).toHaveURL(/\/runtime\/config$/);
  const settings = page.getByRole("dialog", { name: "Settings", exact: true });
  await expect(settings.getByRole("heading", { name: "Provider config" })).toBeVisible();
  await expect(page.locator("textarea.app-chat-input")).toHaveCount(1);
  await settings.getByRole("button", { name: "Close settings" }).click();
  await expect(more).toBeFocused();
  await expect(page).toHaveURL(/\/workspace\/chats\/new$/);
  expect(await page.evaluate(key => sessionStorage.getItem(key), SPA_LOADS_KEY)).toBe("1");
});

for (const target of TARGETS) {
  test(`点击顶栏 ${target.label} 入口 → ${target.href} 真实切页`, async ({
    page,
  }) => {
    await page.goto("/workspace");

    if (target.label !== "Logs") await page.getByTestId("topbar-more-trigger").click();
    const entry = page.locator(`a[href="${target.href}"]`).first();
    await expect(entry).toBeVisible({ timeout: 30_000 });
    await entry.click();

    // 只看 pathname：/logs 等页面会自行追加 query（如 ?cursor=42）。
    await expect(page).toHaveURL((url) => url.pathname === target.href);
    // 目标页自带的「返回工作台」入口 = 内容确实换了，而不是 URL 变了页面没变。
    await expect(
      page.getByRole("link", { name: "Back to workspace" }).first(),
    ).toBeVisible({ timeout: 30_000 });
    // 页面正文（真数据 / 真标题），比「外壳换没换」更硬的判据。
    await expect(page.getByText(target.expectText).first()).toBeVisible({
      timeout: 30_000,
    });
    // 工作台外壳已卸载。
    await expect(page.locator(".app-chat-input")).toHaveCount(0);
    await expect(page.getByRole("link", { name: "Back to workspace" }).first())
      .toHaveAttribute("href", "/workspace/chats/new");
    // 没有退化成整页刷新。
    expect(
      await page.evaluate(
        (key) => window.sessionStorage.getItem(key),
        SPA_LOADS_KEY,
      ),
    ).toBe("1");
  });
}
