import type { Page } from "@playwright/test";

import { expect, test } from "./fixtures";
import { resetMockState } from "./support";

// Team 浏览器 E2E 使用构建后的 dist 与本地 mock server。
// 这些用例验证真实页面入口、URL view 选择、Team/Run 空目录和关闭行为；
// 不代表真实后端持久化、worker liveness 或 live Runtime 执行。

async function openRuntimeTeams(page: Page, query = "team_view=teams") {
  // `base: "./"` is intentional for mounted deployments, but a direct document
  // load at /workspace/chats/new makes Vite preview look for JS under
  // /workspace/chats/assets. Enter through the one-segment SPA route first.
  await page.goto("/workspace");
  await page.locator("textarea.app-chat-input").waitFor({
    state: "visible",
    timeout: 30_000,
  });
  // Apply the requested deep-link query after the SPA has booted so the
  // BrowserRouter can consume it without reloading the nested document.
  await page.evaluate((search) => {
    const next = new URL(window.location.href);
    for (const [key, value] of new URLSearchParams(search)) {
      next.searchParams.set(key, value);
    }
    window.history.pushState(null, "", next);
    window.dispatchEvent(new PopStateEvent("popstate"));
  }, query);

  const runtimeSection = page.getByRole("button", {
    name: "Runtime overview",
  });
  await expect(runtimeSection).toBeVisible({ timeout: 30_000 });
  await runtimeSection.click();

  await page
    .getByRole("button", { name: "Open runtime team details" })
    .click();
  await expect(
    page.getByRole("heading", { name: "Team details" }),
  ).toBeVisible({ timeout: 30_000 });
}

test.beforeEach(async ({ page }) => {
  await resetMockState(page.request);
});

test("opens Team details and renders the legacy Team empty state", async ({
  page,
}) => {
  const teamsResponsePromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return (
      response.request().method() === "GET" &&
      url.pathname === "/api/runtime/teams"
    );
  });
  const summaryResponsePromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return (
      response.request().method() === "GET" &&
      url.pathname === "/api/runtime/teams/summary"
    );
  });

  await openRuntimeTeams(page);

  const [teamsResponse, summaryResponse] = await Promise.all([
    teamsResponsePromise,
    summaryResponsePromise,
  ]);
  expect(teamsResponse.status()).toBe(200);
  expect(summaryResponse.status()).toBe(200);
  await expect(teamsResponse.json()).resolves.toMatchObject({
    teams: [],
    count: 0,
  });
  await expect(summaryResponse.json()).resolves.toMatchObject({
    teams: [],
    count: 0,
  });

  await expect(
    page.getByText(
      "No teams available. Switch to `Dispatch` to provision runnable teams.",
      { exact: true },
    ),
  ).toBeVisible();
  await expect(
    page.getByText("No team selected", { exact: true }),
  ).toBeVisible();
  await expect(page).toHaveURL(/team_view=teams/);
});

test("navigates from Teams to Runs and renders the API-backed empty Run directory", async ({
  page,
}) => {
  const teamRunsResponsePromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return (
      response.request().method() === "GET" &&
      url.pathname === "/api/runtime/team-runs"
    );
  });

  await openRuntimeTeams(page);
  const teamRunsResponse = await teamRunsResponsePromise;
  expect(teamRunsResponse.status()).toBe(200);
  await expect(teamRunsResponse.json()).resolves.toMatchObject({
    runs: [],
    count: 0,
    capabilities: {
      run_draft_list: "supported",
      run_draft_create: "unsupported",
    },
  });

  const navigation = page.getByRole("group", {
    name: "Runtime Team views",
  });
  await expect(
    navigation.getByRole("button", { name: "Teams", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");

  await navigation.getByRole("button", { name: "Runs", exact: true }).click();
  await expect(page).toHaveURL(/team_view=runs/);
  await expect(
    page.getByText("Team Run directory", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("No independent Team Runs are available.", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("Team Studio is disabled because this Runtime did not advertise run_draft_create.", {
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    navigation.getByRole("button", { name: "Runs", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
});

test("honors the Runs deep link and can return to Teams", async ({ page }) => {
  await openRuntimeTeams(page, "team_view=runs");

  const navigation = page.getByRole("group", {
    name: "Runtime Team views",
  });
  await expect(
    navigation.getByRole("button", { name: "Runs", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
  await expect(
    page.getByText("No independent Team Runs are available.", { exact: true }),
  ).toBeVisible();

  await navigation.getByRole("button", { name: "Teams", exact: true }).click();
  await expect(page).toHaveURL(/team_view=teams/);
  await expect(
    page.getByText(
      "No teams available. Switch to `Dispatch` to provision runnable teams.",
      { exact: true },
    ),
  ).toBeVisible();
});

test("opens Profiles and validates a new Profile before any write request", async ({
  page,
}) => {
  await openRuntimeTeams(page);

  const navigation = page.getByRole("group", {
    name: "Runtime Team views",
  });
  await navigation.getByRole("button", { name: "Profiles", exact: true }).click();
  await expect(page).toHaveURL(/team_view=profiles/);
  await expect(
    page.getByRole("heading", { name: "Teammate Profiles", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText(
      "No workspace Profiles yet. Create one or clone a built-in template.",
      { exact: true },
    ),
  ).toBeVisible();

  await page.getByRole("button", { name: "New Profile", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "New Profile", exact: true }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Create Profile", exact: true }).click();
  await expect(page.getByRole("alert")).toContainText(
    "Profile key must be lowercase kebab-case (up to 64 characters), for example backend-engineer.",
  );
});

test("closes Team details through its accessible close button", async ({
  page,
}) => {
  await openRuntimeTeams(page);

  await page
    .getByRole("button", { name: "Close runtime team details" })
    .click();
  await expect(
    page.getByRole("heading", { name: "Team details" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Open runtime team details" }),
  ).toBeVisible();
});
