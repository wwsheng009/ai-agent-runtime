import { expect, test } from "./fixtures";
import { resetMockState, seedLanguage, seedRuntimeModels } from "./support";

test.beforeEach(async ({ page, request, locale }) => {
  await resetMockState(request);
  await seedLanguage(page, locale ?? "en-US");
});

for (const locale of ["zh-CN", "en-US"]) {
  test.describe(locale, () => {
    test.use({ locale });

    test("320px：代码字体预览、Shell 字段和选项说明不横向溢出", async ({ page }) => {
      const zh = locale === "zh-CN";
      const path = "C:\\tools\\runtime-shell-installation\\usr\\bin\\bash.exe";
      const candidatePath = "C:\\tools\\runtime-shell-installation\\bin\\sh.exe";
      await page.route("**/api/runtime/config/shell{,?*}", route => route.fulfill({ json: {
        effective: { id: "git-bash", path, dialect: "bash", source: "auto" },
        candidates: [{ id: "sh", path: candidatePath, status: "pass", probe_ms: 2 }],
      } }));
      await page.setViewportSize({ width: 320, height: 568 });
      await page.goto("/settings");
      const appearance = page.getByRole("region", { name: zh ? "外观" : "Appearance" });
      const font = appearance.getByRole("button", { name: /JetBrains stack/ });
      await expect(font).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      // 内层网格可能先占掉右侧留白，单看整个页面的滚动宽度会漏报。
      expect.soft(await font.evaluate(card => {
        const region = card.closest('[role="region"]')!;
        const right = region.getBoundingClientRect().right - parseFloat(getComputedStyle(region).paddingRight);
        return card.getBoundingClientRect().right - right;
      }), "字体卡片右边界").toBeLessThanOrEqual(1);
      expect.soft(await appearance.evaluate(r => r.scrollWidth - r.clientWidth)).toBeLessThanOrEqual(1);

      await page.getByRole("button", { name: zh ? "设置菜单" : "Settings menu" }).click();
      const name = zh ? "Shell 执行环境" : "Shell environment";
      await page.getByRole("navigation").getByRole("button", { name }).click();
      const shell = page.getByRole("region", { name });
      await expect(shell.getByText(path, { exact: false })).toBeVisible();
      const candidate = shell.getByText(candidatePath, { exact: true });
      expect(await candidate.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1);
      expect.soft(await shell.evaluate(r => r.scrollWidth - r.clientWidth), name).toBeLessThanOrEqual(1);
      const field = zh ? "脚本传递" : "Script delivery";
      const delivery = shell.getByRole("button", { name: field });
      await delivery.click();
      const options = page.getByRole("listbox", { name: field });
      await expect(options).toBeInViewport({ ratio: 1 });
      await expect(options).toContainText(zh ? "标准输入" : "standard input");
      await expect(options).toContainText(zh ? "命令行参数" : "command-line arguments");
      expect.soft(await options.locator("span").evaluateAll(spans =>
        spans.filter(s => s.scrollWidth > s.clientWidth + 1).map(s => s.textContent),
      )).toEqual([]);
      await options.getByRole("option", { name: /^argv/ }).click();
      await expect(delivery).toContainText("argv");
      await expect(delivery).toBeFocused();
      await expect(delivery).toBeInViewport({ ratio: 1 });
    });

    test("按原入口名称和常用说法搜索设置，选中后回到完整菜单", async ({ page }) => {
      await page.goto("/settings");
      const zh = locale === "zh-CN";
      const menu = page.getByRole("navigation", { name: zh ? "设置菜单" : "Settings menu" });
      const search = menu.getByRole("searchbox");
      const providers = zh ? "Provider 配置" : "Provider config";
      const tasks = zh ? "自动化任务" : "Automation tasks";
      for (const [query, label] of [
        [zh ? "前端设置" : "Frontend settings", zh ? "外观" : "Appearance"],
        [zh ? "运行时配置" : "Runtime settings", providers],
        [zh ? "后端配置" : "Backend config", providers],
        [zh ? "模型供应商" : "Model provider", providers],
        [zh ? "provider配置" : "provider-config", providers],
        [zh ? "任务设置" : "Task settings", tasks],
        [zh ? "定时任务" : "Scheduled tasks", tasks],
      ]) {
        await search.fill(query);
        await expect(menu.getByRole("button", { name: label, exact: true }), query).toBeVisible();
        await expect(search).toBeFocused();
      }
      await menu.getByRole("button", { name: tasks }).click();
      await expect(page.getByRole("heading", { name: tasks, level: 3, exact: true })).toBeFocused();
      await expect(search).toHaveValue("");
      const providerItem = menu.getByRole("button", { name: providers, exact: true });
      await expect(providerItem).toBeVisible();

      // 从右侧快捷入口切换时，左侧不应仍只显示上次搜索的结果。
      await menu.getByRole("button", { name: zh ? "聊天默认值" : "Chat defaults" }).click();
      await search.fill(zh ? "通知" : "Notifications");
      await expect(providerItem).toBeHidden();
      await page.getByRole("button", { name: zh ? "管理 Provider 列表" : "Manage Provider list" }).click();
      await expect(search).toHaveValue("");
      await expect(providerItem).toHaveAttribute("aria-current", "page");
      await expect(providerItem).toBeInViewport();
      await expect(page.getByRole("heading", { name: providers, level: 3, exact: true })).toBeFocused();
    });
  });
}

test("桌面大面板：左侧全部菜单逐项切换，右侧标题、选中项和焦点一致", async ({ page }) => {
  const viewport = { width: 1440, height: 900 };
  await page.setViewportSize(viewport);
  await page.goto("/settings");
  const panel = page.getByRole("dialog", { name: "Settings", exact: true });
  const menu = panel.getByRole("navigation", { name: "Settings menu" });
  const items = menu.getByRole("button");
  await expect(items).toHaveCount(32);
  const bounds = (await panel.boundingBox())!;
  expect(bounds.width).toBeGreaterThan(viewport.width * 0.8);
  expect(bounds.height).toBeGreaterThan(viewport.height * 0.8);
  const left = (await menu.boundingBox())!;
  const right = (await panel.getByRole("region", { name: "Appearance", exact: true }).boundingBox())!;
  expect(left.x + left.width).toBeLessThanOrEqual(right.x + 1);
  expect(Math.abs(left.y - right.y)).toBeLessThanOrEqual(1);
  expect(right.width).toBeGreaterThan(left.width);

  // 首项已选中，最后再点它，保证每一步都是一次真正的切换。
  const buttons = await items.all();
  for (const item of [...buttons.slice(1), buttons[0]]) {
    await item.click();
    await expect(item).toHaveAttribute("aria-current", "page");
    const heading = panel.getByRole("heading", { level: 3 }).first();
    await expect(heading).toBeFocused();
    const name = await heading.innerText();
    await expect(item).toHaveAccessibleName(name);
    await expect(panel.getByRole("region", { name, exact: true })).toBeInViewport();
  }
});

test("同一面板保留文件草稿；浏览器后退可取消，确认丢弃只关闭设置", async ({ page }) => {
  const reads: string[] = [];
  const raw = "providers: []";
  await page.route("**/api/runtime/config/document", route => {
    reads.push(route.request().method());
    return route.fulfill({ json: { document: {
      path: "test.yaml", format: "yaml", raw, parsed: { providers: [] }, size_bytes: raw.length,
    } } });
  });
  await page.goto("/workspace/chats/new");
  const input = page.locator("textarea.app-chat-input");
  await input.fill("Unsent message");
  const trigger = page.getByRole("button", { name: "Settings", exact: true });
  await trigger.click();
  const panel = page.getByRole("dialog", { name: "Settings", exact: true });
  const menu = panel.getByRole("navigation", { name: "Settings menu" });
  await expect(menu.getByRole("button", { name: "Appearance" })).toHaveAttribute("aria-current", "page");
  expect(reads).toEqual([]);

  await menu.getByRole("button", { name: "Raw YAML" }).click();
  const source = panel.getByRole("region", { name: "Raw YAML" }).getByRole("textbox");
  await expect(source).toHaveValue(raw);
  const draft = `${raw}\n# draft`;
  await source.fill(draft);
  await menu.getByRole("button", { name: "Automation tasks" }).click();
  await panel.getByRole("tab", { name: "Templates" }).click();
  await menu.getByRole("button", { name: "Appearance" }).click();
  await expect(panel.getByRole("region", { name: "Appearance" })).toBeVisible();
  await menu.getByRole("button", { name: "Automation tasks" }).click();
  await expect(panel.getByRole("tab", { name: "Templates" })).toHaveAttribute("aria-selected", "true");
  await expect(page).toHaveURL(/\/settings$/);

  const confirm = page.waitForEvent("dialog");
  await page.evaluate(() => history.back());
  const notice = await confirm;
  expect(notice.message()).toContain("unsaved changes");
  await notice.dismiss();
  await expect(page).toHaveURL(/\/settings$/);
  await panel.getByRole("button", { name: "Return to unsaved changes" }).click();
  await expect(source).toHaveValue(draft);
  expect(reads).toEqual(["GET"]);
  page.once("dialog", dialog => dialog.accept());
  await panel.getByRole("button", { name: "Close settings" }).click();
  await expect(panel).toBeHidden();
  await expect(page).toHaveURL(/\/workspace\/chats\/new$/);
  await expect(trigger).toBeFocused();
  await expect(input).toHaveValue("Unsent message");
});

test("从模板或运行日志新建任务：取消留在原页签，创建成功才打开列表", async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 667 });
  await page.route("**/api/runtime/schedule/templates", route => route.fulfill({ json: { templates: [{
    id: "daily", title: "Review report", task_title: "Check status", prompt: "Review progress",
    target_kind: "headless", goal: "Summary", kind: "after", amount: "10",
  }] } }));
  const created: string[] = [];
  await page.route("**/api/runtime/schedule/create", route => {
    created.push(route.request().postDataJSON().title);
    return route.fulfill({ json: { record: { id: "mock-task" } } });
  });
  await page.goto("/runtime/schedule?view=templates");
  const panel = page.getByRole("dialog", { name: "Settings", exact: true });
  const form = page.getByRole("dialog", { name: "New task", exact: true });
  const title = form.getByRole("textbox", { name: "Task name" });
  const useTemplate = panel.getByRole("button", { name: "Use this template" });
  await useTemplate.click();
  await expect(title).toBeFocused();
  await expect(title).toHaveValue("Check status");
  await title.fill("Discard this change");
  await form.getByRole("button", { name: "Cancel" }).click();
  await expect(panel.getByRole("tab", { name: "Templates" })).toHaveAttribute("aria-selected", "true");
  await expect(page).toHaveURL(/\/runtime\/schedule\?view=templates$/);
  await expect(useTemplate).toBeFocused();
  await expect(useTemplate).toBeInViewport();

  const runs = panel.getByRole("tab", { name: "Run logs" });
  await runs.click();
  const add = panel.getByRole("button", { name: "New task", exact: true });
  await add.click();
  await expect(title).toHaveValue("");
  await form.getByRole("button", { name: "Close new task dialog" }).click();
  await expect(runs).toHaveAttribute("aria-selected", "true");
  await expect(add).toBeFocused();
  expect(created).toEqual([]);

  await panel.getByRole("tab", { name: "Templates" }).click();
  await useTemplate.click();
  await expect(title).toHaveValue("Check status");
  await form.getByRole("button", { name: "Create", exact: true }).click();
  await expect(form).toBeHidden();
  await expect(panel.getByRole("tab", { name: "Task list", selected: true })).toBeFocused();
  await expect(page).toHaveURL(/\/runtime\/schedule$/);
  expect(created).toEqual(["Check status"]);
});

test("窄屏：旧任务链接、菜单搜索、返回内容与关闭", async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 667 });
  await page.goto("/runtime/schedule?view=templates");
  const panel = page.getByRole("dialog", { name: "Settings", exact: true });
  const toggle = panel.getByRole("button", { name: "Settings menu" });
  const menu = panel.getByRole("navigation", { name: "Settings menu" });
  await expect(panel.getByRole("tab", { name: "Templates" })).toHaveAttribute("aria-selected", "true");
  await toggle.click();
  await expect(menu.getByRole("button", { name: "Automation tasks" })).toBeFocused();
  const search = menu.getByRole("searchbox", { name: "Search settings" });
  await search.fill("not-an-option");
  await expect(menu.getByRole("status")).toContainText("No matching settings");
  await toggle.click();
  await toggle.click();
  await expect(search).toHaveValue("not-an-option");
  await expect(search).toBeFocused();
  await search.fill("");
  await expect(search).toBeFocused();
  await search.fill("theme");
  await menu.getByRole("button", { name: "Appearance" }).click();
  await expect(menu).toBeHidden();
  await expect(panel.getByRole("heading", { name: "Appearance", exact: true })).toBeFocused();
  await toggle.click();
  await expect(search).toHaveValue("");
  await expect(menu.getByRole("button", { name: "Appearance" })).toBeFocused();
  await toggle.click();
  await expect(panel.getByRole("region", { name: "Appearance" })).toBeVisible();
  await panel.getByRole("button", { name: "Close settings" }).click();
  await expect(page).toHaveURL(/\/workspace\/chats\/new$/);
});

test("切换分栏：缩窄时继续搜索，横屏操作内容后竖屏不再跳回菜单", async ({ page }) => {
  const wide = { width: 844, height: 390 };
  const narrow = { width: 375, height: 667 };
  await page.setViewportSize(wide);
  await page.goto("/runtime/schedule?view=templates");
  const panel = page.getByRole("dialog", { name: "Settings", exact: true });
  const menu = panel.getByRole("navigation", { name: "Settings menu" });
  const search = menu.getByRole("searchbox");
  const runs = panel.getByRole("tab", { name: "Run logs" });
  await expect(runs).toBeVisible();
  await search.fill("task");
  await page.setViewportSize(narrow);
  await expect(search).toBeFocused();
  await expect(search).toHaveValue("task");
  await expect(runs).toBeHidden();

  await page.setViewportSize(wide);
  await runs.click();
  await expect(runs).toBeFocused();
  await page.setViewportSize(narrow);
  await expect(menu).toBeHidden();
  await expect(runs).toHaveAttribute("aria-selected", "true");
  await expect(runs).toBeFocused();
  await expect(runs).toBeInViewport();
  await panel.getByRole("button", { name: "Settings menu" }).click();
  await expect(search).toHaveValue("task");
});

test("不完整的配置响应可在分区内重试，不覆盖草稿或挡住其他菜单", async ({ page }) => {
  await page.setViewportSize({ width: 900, height: 390 });
  const invalid = { json: { ok: true } };
  await page.route("**/api/runtime/config/document", r => r.fulfill(invalid), { times: 1 });
  await page.route("**/api/runtime/config/document/preview", r => r.fulfill(invalid), { times: 1 });
  await page.route("**/api/runtime/config/web-search", r => r.fulfill(invalid), { times: 1 });
  await page.goto("/runtime/config");
  const panel = page.getByRole("dialog", { name: "Settings", exact: true });
  const menu = panel.getByRole("navigation");
  await expect(panel.getByRole("alert")).toContainText("Failed to load backend config");
  await expect(panel.getByRole("button", { name: "Save to file", exact: true })).toBeDisabled();
  await panel.getByRole("button", { name: "Reload", exact: true }).click();
  await menu.getByRole("button", { name: "Raw YAML" }).click();
  const source = panel.getByRole("region", { name: "Raw YAML" }).getByRole("textbox");
  await expect(source).toHaveValue("providers: {}");
  const draft = "providers: {}\n# unsaved";
  await source.fill(draft);
  await menu.getByRole("button", { name: "Web search" }).click();
  const webSearch = panel.getByRole("region", { name: "Web search", exact: true });
  await expect(webSearch.getByRole("alert")).toContainText("Could not load search settings");
  await webSearch.getByRole("button", { name: "Retry", exact: true }).click();
  await expect(webSearch.getByRole("button", { name: "Save search settings" })).toBeVisible();
  await expect(webSearch.getByRole("alert")).toHaveCount(0);
  await panel.getByRole("button", { name: "Return to unsaved changes" }).click();
  await expect(source).toHaveValue(draft);

  // 在编辑器底部切换视图失败时，用户仍应看到原因，并能继续编辑原草稿。
  const yaml = panel.getByRole("region", { name: "Raw YAML" });
  await yaml.evaluate(r => { r.scrollTop = r.scrollHeight; });
  await expect(yaml.getByRole("button", { name: "Reload", exact: true })).not.toBeInViewport();
  await menu.getByRole("button", { name: "Provider config", exact: true }).click();
  await expect(yaml.getByRole("alert")).toContainText("Failed to sync draft");
  await expect(yaml.getByRole("alert")).toBeInViewport();
  await expect(yaml.getByRole("alert")).toBeFocused();
  await expect(menu.getByRole("button", { name: "Raw YAML" })).toHaveAttribute("aria-current", "page");
  await expect(source).toHaveValue(draft);
  await expect(source).toBeEditable();
});

test("联网搜索恢复原值后不再提示草稿，也不阻止关闭设置", async ({ page }) => {
  await page.goto("/settings");
  const panel = page.getByRole("dialog", { name: "Settings", exact: true });
  const menu = panel.getByRole("navigation", { name: "Settings menu" });
  await menu.getByRole("button", { name: "Web search" }).click();
  const count = panel.getByRole("spinbutton", { name: /Default result count/ });
  await expect(count).toHaveValue("5");
  await count.fill("8");
  await menu.getByRole("button", { name: "Notifications" }).click();
  const resume = panel.getByRole("button", { name: "Return to unsaved changes" });
  await resume.click();
  await count.fill("5");
  await menu.getByRole("button", { name: "Notifications" }).click();
  await expect(resume).toBeHidden();
  await panel.getByRole("button", { name: "Close settings" }).click();
  await expect(panel).toBeHidden();
});

test("联网搜索的表单跨分区保留，取消关闭可继续修改，保存后不再询问", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 568 });
  await page.goto("/settings");
  const panel = page.getByRole("dialog", { name: "Settings", exact: true });
  const toggle = panel.getByRole("button", { name: "Settings menu" });
  const menu = panel.getByRole("navigation", { name: "Settings menu" });
  const close = panel.getByRole("button", { name: "Close settings" });
  await toggle.click();
  await menu.getByRole("button", { name: "Web search" }).click();
  const count = panel.getByRole("spinbutton", { name: /Default result count/ });
  await expect(count).toHaveValue("5");
  await count.fill("7");
  await toggle.click();
  await menu.getByRole("button", { name: "Automation tasks" }).click();
  const resume = panel.getByRole("button", { name: "Return to unsaved changes" });
  await expect(resume).toBeInViewport({ ratio: 1 });
  await expect(close).toBeInViewport({ ratio: 1 });
  page.once("dialog", dialog => dialog.dismiss());
  await close.click();
  await resume.click();
  await expect(count).toHaveValue("7");

  await page.route("**/api/runtime/config/web-search", route => route.fulfill({ json: {
    ...route.request().postDataJSON(), adapters: [{ id: "bing", name: "Bing", configured: true }],
  } }));
  await panel.getByRole("button", { name: "Save search settings" }).click();
  await expect(panel.getByRole("status")).toContainText("Saved.");
  await close.click();
  await expect(panel).toBeHidden();
});

test("320px：长状态标签换行，切换设置后焦点和滚动回到新分区开头", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 568 });
  await page.goto("/settings");
  const panel = page.getByRole("dialog", { name: "Settings", exact: true });
  for (const [name, title] of [
    ["Harness", "Current workspace"],
    ["Transformer", "Transformer config"],
    ["Resource Manager", "Resource Manager config"],
    ["Provider Queue", "Provider Queue config"],
    ["Concurrency", "Concurrency config"],
    ["Auth config", "Admin authentication"],
    ["Web search", "Save search settings"],
  ]) {
    await panel.getByRole("button", { name: "Settings menu" }).click();
    await panel.getByRole("navigation").getByRole("button", { name, exact: true }).click();
    const region = panel.getByRole("region", { name, exact: true });
    await expect(region.getByText(title, { exact: true }).first()).toBeVisible();
    await expect(panel.getByRole("heading", { name, level: 3 })).toBeFocused();
    expect(await region.evaluate(r => r.scrollTop), name).toBe(0);
    expect(await region.evaluate(r => r.scrollWidth - r.clientWidth), name).toBeLessThanOrEqual(1);
    await region.evaluate(r => { r.scrollTop = r.scrollHeight; });
  }
});

test("短屏连接器：从路由、扫码逐层返回，编辑草稿和设置入口仍可用", async ({ page }) => {
  await page.setViewportSize({ width: 844, height: 390 });
  await page.goto("/workspace/chats/new");
  const settings = page.getByRole("dialog", { name: "Settings", exact: true });
  const trigger = page.getByRole("button", { name: "Settings", exact: true });
  await trigger.click();
  await settings.getByRole("navigation").getByRole("button", { name: "Connectors" }).click();
  const edit = settings.getByRole("button", { name: "Edit", exact: true });
  await edit.click();
  const editor = settings.getByRole("dialog", { name: /Edit connector/ });
  const name = editor.getByRole("textbox", { name: "Name", exact: true });
  await expect(name).toBeFocused();
  await name.fill("Draft name");
  const routing = editor.getByRole("button", { name: /global default/ });
  await routing.click();
  const picker = page.getByRole("dialog", { name: "Model routing" });
  const closePicker = picker.getByRole("button", { name: "Close", exact: true });
  // 在点击前验证，不让 Playwright 自动滚动掩盖被表单裁切的操作。
  await expect(closePicker).toBeInViewport({ ratio: 1 });
  const reasoning = picker.getByRole("button", { name: /Reasoning effort/ });
  await expect(reasoning).toBeFocused();
  await reasoning.click();
  const back = picker.getByRole("button", { name: "Back", exact: true });
  await expect(back).toBeInViewport({ ratio: 1 });
  await expect(closePicker).toBeInViewport({ ratio: 1 });
  await picker.getByRole("option", { name: "high", exact: true }).click();
  await back.click();
  await expect(reasoning).toBeFocused();
  await closePicker.click();
  await expect(picker).toBeHidden();
  await expect(routing).toBeFocused();
  await expect(routing).toBeInViewport({ ratio: 1 });

  const rescan = editor.getByRole("button", { name: /Re-scan/ });
  await rescan.click();
  const login = settings.getByRole("dialog", { name: /QR sign-in/ });
  await expect(login.getByRole("img", { name: "Sign-in QR code" })).toBeVisible();
  const close = login.getByRole("button", { name: "Close", exact: true });
  await expect(close).toBeInViewport({ ratio: 1 });
  await expect(close).toBeFocused();
  await close.click();
  await expect(rescan).toBeFocused();
  await expect(rescan).toBeInViewport({ ratio: 1 });
  await expect(name).toHaveValue("Draft name");
  await expect(routing).toContainText("high");
  await editor.getByRole("button", { name: "Cancel" }).click();
  await expect(edit).toBeFocused();
  await settings.getByRole("button", { name: "Close settings" }).click();
  await expect(trigger).toBeFocused();
});

test("320px 连接器：长列表只在路由面板内滚动，旋转后仍可返回和关闭", async ({ page, request }) => {
  const models = Array.from({ length: 18 }, (_, i) => `test-model-${i}`);
  await seedRuntimeModels(request, {
    providers: [{ name: "First", models }, { name: "Second", models }],
  });
  await page.setViewportSize({ width: 320, height: 568 });
  await page.goto("/runtime/connectors");
  const edit = page.getByRole("button", { name: "Edit", exact: true });
  await edit.click();
  const editor = page.getByRole("dialog", { name: /Edit connector/ });
  const trigger = editor.getByRole("button", { name: /global default/ });
  await trigger.click();
  const picker = page.getByRole("dialog", { name: "Model routing" });
  const close = picker.getByRole("button", { name: "Close", exact: true });
  await expect(close).toBeInViewport({ ratio: 1 });
  await picker.getByRole("button", { name: /Provider/ }).click();
  await picker.getByRole("option", { name: "Second" }).click();
  const filter = picker.getByRole("textbox");
  await expect(filter).toBeFocused();
  await filter.fill("not-found");
  await expect(picker.getByText("No matching models")).toBeInViewport();
  await expect(filter).toBeFocused();
  await filter.clear();
  const last = picker.getByRole("option", { name: "test-model-17" });
  await expect(last).not.toBeInViewport();
  await last.scrollIntoViewIfNeeded();
  await expect(last).toBeInViewport({ ratio: 1 });
  await expect(close).toBeInViewport({ ratio: 1 });
  await page.setViewportSize({ width: 844, height: 390 });
  await expect(picker).toBeInViewport({ ratio: 1 });
  const back = picker.getByRole("button", { name: "Back", exact: true });
  await expect(back).toBeInViewport({ ratio: 1 });
  await back.click();
  await expect(picker.getByRole("button", { name: /^Model / })).toBeFocused();
  await page.setViewportSize({ width: 320, height: 568 });
  await expect(close).toBeInViewport({ ratio: 1 });
  await close.click();
  await expect(trigger).toBeFocused();
  await expect(trigger).toBeInViewport({ ratio: 1 });
  await trigger.click();
  await expect(picker).toBeInViewport({ ratio: 1 });
  await page.mouse.click(5, 5); // 点遮罩只退一层，不触发后面的编辑窗和设置菜单。
  await expect(picker).toBeHidden();
  await expect(trigger).toBeFocused();
  await editor.getByRole("button", { name: "Cancel" }).click();
  await expect(edit).toBeFocused();
});
