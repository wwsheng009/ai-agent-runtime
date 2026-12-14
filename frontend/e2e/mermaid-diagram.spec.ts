import type { Page } from "@playwright/test";

import { expect, test } from "./fixtures";
import { resetMockState } from "./support";

// Mermaid 只在消息落定后渲染，且运行时是点击/可见后才注入的独立脚本资产。
// 这里用 mock SSE 走完整链路：流式源码 -> done 落定 -> dynamic asset load ->
// mermaid.initialize -> mermaid.render -> SVG injection。

const composer = (page: Page) => page.locator("textarea.app-chat-input");

async function waitForPromptVisible(page: Page) {
  await expect(composer(page)).toBeVisible({ timeout: 30_000 });
}

test.beforeEach(async ({ page }) => {
  await resetMockState(page.request);
  await page.goto("/workspace");
  await waitForPromptVisible(page);
});

test("renders a settled Mermaid fence and can reveal its source", async ({
  page,
}) => {
  await composer(page).fill("mermaid render");
  await composer(page).press("Control+Enter");

  const diagram = page.locator('[data-mermaid-diagram="true"]').first();
  await expect(diagram).toBeVisible({ timeout: 30_000 });
  const svg = diagram.locator(".app-mermaid-canvas svg").first();
  await expect(svg).toBeVisible({ timeout: 30_000 });
  await expect(svg).toContainText("E2E_MERMAID_START");
  await expect(svg).toContainText("Render?");

  await diagram.getByRole("button", { name: "Show diagram source" }).click();
  await expect(diagram).toContainText("flowchart TD");
  await expect(
    diagram.getByRole("button", { name: "Hide diagram source" }),
  ).toBeVisible();
});
