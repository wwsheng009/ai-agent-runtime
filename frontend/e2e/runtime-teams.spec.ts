import type { Page } from "@playwright/test";

import { expect, test } from "./fixtures";
import { resetMockState } from "./support";

// Team browser E2E follows the current unified product surface:
// definition/configuration stages -> plans -> runs. It deliberately does not
// assert the removed legacy Team directory, dispatch console, or team_view=teams
// screen.

async function openRuntimeTeams(page: Page) {
  await page.goto("/workspace");
  await page.locator("textarea.app-chat-input").waitFor({
    state: "visible",
    timeout: 30_000,
  });

  const runtimeSection = page.getByRole("button", {
    name: "Runtime overview",
  });
  await expect(runtimeSection).toBeVisible({ timeout: 30_000 });
  await runtimeSection.click();

  await page
    .getByRole("button", { name: "Open runtime team details" })
    .click();

  const navigation = page.getByRole("group", {
    name: "runtime team views",
  });
  await expect(navigation).toBeVisible({ timeout: 30_000 });
  await expect(
    page.getByRole("heading", { name: "Team details", exact: true }),
  ).toBeVisible({ timeout: 30_000 });
  return navigation;
}

test.beforeEach(async ({ page }) => {
  await resetMockState(page.request);
});

test("opens the current Runs surface and renders the API-backed empty directory", async ({
  page,
}) => {
  const teamRunsResponsePromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return (
      response.request().method() === "GET" &&
      url.pathname === "/api/runtime/team-runs"
    );
  });

  const navigation = await openRuntimeTeams(page);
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

  await expect(
    navigation.getByRole("button", { name: "Runs", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
  await expect(
    page.getByText("Run directory", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("No independent runs are available.", { exact: true }),
  ).toBeVisible();
});

test("opens from a Runs deep link and clears it when the dialog closes", async ({
  page,
}) => {
  await page.goto("/workspace");
  await page.locator("textarea.app-chat-input").waitFor({
    state: "visible",
    timeout: 30_000,
  });
  await page.evaluate(() => {
    const next = new URL(window.location.href);
    next.searchParams.set("team_view", "runs");
    window.history.pushState(null, "", next);
    window.dispatchEvent(new PopStateEvent("popstate"));
  });

  const navigation = page.getByRole("group", {
    name: "runtime team views",
  });
  await expect(
    page.getByRole("heading", { name: "Team details", exact: true }),
  ).toBeVisible({ timeout: 30_000 });
  await expect(navigation).toBeVisible({ timeout: 30_000 });
  await expect(
    navigation.getByRole("button", { name: "Runs", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
  await expect(
    page.getByText("Run directory", { exact: true }),
  ).toBeVisible();

  await page
    .getByRole("button", { name: "Close runtime team details" })
    .click();
  await expect(
    page.getByRole("heading", { name: "Team details", exact: true }),
  ).toHaveCount(0);
  await expect(page).not.toHaveURL(/team_view=/);
});

test("navigates through the definition, plan, and run stages", async ({
  page,
}) => {
  const navigation = await openRuntimeTeams(page);

  await navigation
    .getByRole("button", { name: /Define capabilities/ })
    .click();
  await expect(
    navigation.getByRole("button", { name: "Team templates", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
  await expect(
    page.getByRole("heading", { name: "Team templates", exact: true }),
  ).toBeVisible();
  await expect(page).toHaveURL(/team_view=blueprints/);

  await navigation
    .getByRole("button", { name: /Generate a plan/ })
    .click();
  await expect(
    navigation.getByRole("button", { name: "Execution plans", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
  await expect(
    page.getByRole("heading", { name: "Execution plans", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("No execution plans are available.", { exact: true }),
  ).toBeVisible();
  await expect(page).toHaveURL(/team_view=plans/);

  await navigation.getByRole("button", { name: /Create and run/ }).click();
  await expect(
    navigation.getByRole("button", { name: "Runs", exact: true }),
  ).toHaveAttribute("aria-pressed", "true");
  await expect(page).toHaveURL(/team_view=runs/);
  await expect(
    page.getByText("Run directory", { exact: true }),
  ).toBeVisible();
});

test("opens the Team templates view and closes the unified Team dialog", async ({
  page,
}) => {
  const navigation = await openRuntimeTeams(page);

  await navigation
    .getByRole("button", { name: /Define capabilities/ })
    .click();
  await navigation
    .getByRole("button", { name: "Team templates", exact: true })
    .click();
  await expect(page).toHaveURL(/team_view=blueprints/);
  await expect(
    page.getByRole("heading", { name: "Team templates", exact: true }),
  ).toBeVisible();

  await page
    .getByRole("button", { name: "Close runtime team details" })
    .click();
  await expect(
    page.getByRole("heading", { name: "Team details", exact: true }),
  ).toHaveCount(0);
  await expect(page).not.toHaveURL(/team_view=/);
  await expect(
    page.getByRole("button", { name: "Open runtime team details" }),
  ).toBeVisible();
});
