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

test("navigates through the definition and run stages", async ({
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
  await expect(page).toHaveURL(/team_view=templates/);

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
  await expect(page).toHaveURL(/team_view=templates/);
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

test("composes a new team template with AI, applies it to the editor, and saves only after confirmation", async ({
  page,
}) => {
  const capabilities = {
    template_read: "supported",
    template_version_read: "supported",
    template_create: "supported",
    template_update: "supported",
    template_validate: "supported",
    template_publish: "supported",
    template_archive: "supported",
    template_compose: "supported",
  };
  const proposalTemplate = {
    schema_version: 1,
    template_key: "backend-review",
    name: "Backend Review",
    description: "Reviews backend changes",
    goal_template: "Review {{user_goal}}",
    planning_mode: "goal_driven",
    lead: {
      schema_version: 1,
      name: "Team Lead",
      role_prompt: "Coordinate the review.",
    },
    members: [
      {
        member_key: "security",
        display_name: "Security Reviewer",
        role: {
          schema_version: 1,
          name: "Security Reviewer",
          role_prompt: "Review security.",
        },
        task_assignment_mode: "pinned-or-role-match",
        capacity: 1,
        enabled: true,
      },
    ],
    limits: { max_teammates: 4, max_tasks: 30, max_replan_cycles: 2 },
  };
  let composePayload: Record<string, unknown> | null = null;
  let createPayload: Record<string, unknown> | null = null;
  let createdDefinition: Record<string, unknown> | null = null;

  const fulfillJson = async (
    route: Parameters<Parameters<Page["route"]>[1]>[0],
    status: number,
    body: unknown,
  ) => {
    await route.fulfill({
      status,
      contentType: "application/json",
      body: JSON.stringify(body),
    });
  };

  const handleTeamApi = async (
    route: Parameters<Parameters<Page["route"]>[1]>[0],
  ) => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname;
    const method = request.method();

    if (path === "/api/runtime/team-templates" && method === "GET") {
      await fulfillJson(route, 200, {
        templates: createdDefinition ? [createdDefinition] : [],
        count: createdDefinition ? 1 : 0,
        capabilities,
      });
      return;
    }
    if (path === "/api/runtime/team-templates" && method === "POST") {
      const payload = JSON.parse(request.postData() ?? "{}") as {
        name: string;
        description?: string;
        config: Record<string, unknown>;
      };
      createPayload = payload as unknown as Record<string, unknown>;
      createdDefinition = {
        id: "tdef_e2e_created",
        owner_id: "e2e",
        workspace_id: "e2e-workspace",
        name: payload.name,
        description: payload.description,
        status: "draft",
        version: 1,
        config: payload.config,
        created_at: "2026-12-19T00:00:00Z",
        updated_at: "2026-12-19T00:00:00Z",
      };
      await fulfillJson(route, 201, {
        template: createdDefinition,
        capabilities,
      });
      return;
    }
    if (
      path === "/api/runtime/team-templates/compose" &&
      method === "POST"
    ) {
      composePayload = JSON.parse(
        request.postData() ?? "{}",
      ) as Record<string, unknown>;
      const provenance = {
        request_id: "composer-e2e-1",
        adapter: "llm",
        lead_session_id: "session-e2e",
        provider: "mdkj",
        model: "gpt-6.3-astra",
        reasoning_effort: "medium",
      };
      await fulfillJson(route, 200, {
        proposal: {
          schema_version: 1,
          template: proposalTemplate,
          role_suggestions: [],
          risks: [],
          gaps: [],
          provenance,
          content_hash: "hash-e2e-1",
        },
        valid: true,
        findings: [],
        provenance,
      });
      return;
    }
    if (
      path.startsWith("/api/runtime/team-templates/") &&
      method === "GET" &&
      createdDefinition
    ) {
      await fulfillJson(route, 200, {
        template: createdDefinition,
        capabilities,
      });
      return;
    }
    if (path === "/api/runtime/team-role-presets" && method === "GET") {
      await fulfillJson(route, 200, {
        presets: [],
        count: 0,
      });
      return;
    }
    if (path === "/api/runtime/agent-definitions" && method === "GET") {
      await fulfillJson(route, 200, {
        action: "list",
        source: "e2e",
        count: 0,
        names: [],
      });
      return;
    }
    if (path === "/api/runtime/team-member-bindings" && method === "GET") {
      await fulfillJson(route, 200, { bindings: [], count: 0 });
      return;
    }
    await route.continue();
  };

  await page.route("**/api/runtime/team-templates**", handleTeamApi);
  await page.route("**/api/runtime/team-role-presets**", handleTeamApi);
  await page.route("**/api/runtime/agent-definitions**", handleTeamApi);
  await page.route("**/api/runtime/team-member-bindings**", handleTeamApi);

  const navigation = await openRuntimeTeams(page);
  await navigation
    .getByRole("button", { name: /Define capabilities/ })
    .click();
  await navigation
    .getByRole("button", { name: "Team templates", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Team templates", exact: true }),
  ).toBeVisible();

  await page
    .getByRole("button", { name: "AI compose template", exact: true })
    .click();
  const composerDialog = page.getByRole("dialog", {
    name: "Compose a team template with AI",
  });
  await expect(composerDialog).toBeVisible();
  await composerDialog
    .getByLabel("Request")
    .fill("Design a focused backend review team.");
  await composerDialog
    .getByRole("button", { name: "Generate proposal" })
    .click();

  await expect(composerDialog.getByText("Ready to apply")).toBeVisible();
  await expect(
    composerDialog.getByRole("heading", { name: "Backend Review", exact: true }),
  ).toBeVisible();
  expect(composePayload).toMatchObject({
    prompt: "Design a focused backend review team.",
  });
  expect(createPayload).toBeNull();

  await composerDialog
    .getByRole("button", { name: "Apply to draft" })
    .click();

  const editorDialog = page.getByRole("dialog", {
    name: "New team template",
  });
  await expect(editorDialog).toBeVisible();
  await expect(
    editorDialog.getByText(
      "AI proposal applied but not saved yet. Review it and save the draft manually.",
    ),
  ).toBeVisible();
  await expect(
    editorDialog.getByRole("textbox", { name: "Name", exact: true }),
  ).toHaveValue("Backend Review");
  await expect(
    editorDialog.getByRole("textbox", {
      name: "Team template key",
      exact: true,
    }),
  ).toHaveValue("backend-review");
  expect(createPayload).toBeNull();

  await editorDialog
    .getByRole("button", { name: "New team template", exact: true })
    .click();
  await expect(editorDialog).toHaveCount(0);
  expect(createPayload).toMatchObject({
    name: "Backend Review",
    description: "Reviews backend changes",
    config: expect.objectContaining({
      template_key: "backend-review",
      name: "Backend Review",
    }),
  });
});

test("generates, reviews, and applies a goal-driven Lead Plan proposal without starting the Run", async ({
  page,
}) => {
  const capabilities = {
    run_draft_list: "supported",
    run_draft_create: "unsupported",
    run_preflight: "supported",
    run_plan_read: "supported",
    run_plan_edit: "supported",
    planner_compile: "supported",
    run_start: "supported",
  };
  const goal =
    "Assess why deterministic route validation and parent fallback matter";
  const planConfig = {
    schema_version: 1,
    goal,
    template_key: "goal-live-assurance-v1",
    workflow_key: "goal-driven",
    role_assignments: [
      { role: "lead", member_key: "lead", capacity: 1 },
      { role: "analyst", member_key: "analyst", capacity: 1 },
      { role: "verifier", member_key: "verifier", capacity: 1 },
    ],
    tasks: [
      {
        id: "review.analyst",
        task_key: "analyst",
        phase_key: "review",
        phase_name: "Review",
        role: "analyst",
        assignee: "analyst",
        goal: "List two reasons deterministic validation matters.",
        required: true,
        priority: 1,
      },
      {
        id: "review.integrate",
        task_key: "integrate",
        phase_key: "review",
        phase_name: "Review",
        role: "lead",
        assignee: "lead",
        goal: "Integrate the findings into a short answer.",
        depends_on: ["review.analyst"],
        required: true,
        priority: 2,
      },
    ],
    limits: {
      max_tasks: 6,
      max_dynamic_tasks: 0,
      max_fix_cycles: 0,
      max_replan_cycles: 0,
    },
  };
  const proposalHash = "proposal-hash-e2e";
  let currentRun: Record<string, unknown> = {
    id: "trun_goal_e2e_1",
    owner_id: "e2e",
    workspace_id: "e2e-workspace",
    goal,
    status: "draft",
    phase: "draft",
    snapshot_schema_version: 1,
    config_snapshot: {
      template_config: { planning_mode: "goal_driven" },
    },
    snapshot_checksum: "snapshot-checksum-e2e",
    version: 3,
    event_seq: 0,
    summary_state: "not_applicable",
    created_at: "2026-12-20T00:00:00Z",
  };
  let planApplied = false;
  let proposePayload: Record<string, unknown> | null = null;
  let applyPayload: Record<string, unknown> | null = null;
  let startCalled = false;

  const fulfillJson = async (
    route: Parameters<Parameters<Page["route"]>[1]>[0],
    status: number,
    body: unknown,
  ) => {
    await route.fulfill({
      status,
      contentType: "application/json",
      body: JSON.stringify(body),
    });
  };
  const preflightFor = (run: Record<string, unknown>) => {
    const ready = planApplied;
    const blockers = ready
      ? []
      : [
          {
            severity: "error",
            code: "team_tasks_empty",
            message: "Apply a Lead Plan before starting a goal-driven Run.",
            remediation: "Generate and apply a plan.",
          },
        ];
    return {
      run,
      run_id: run.id,
      readiness: ready,
      capabilities,
      preflight: {
        run_id: run.id,
        version: run.version,
        status: run.status,
        phase: run.phase,
        snapshot_schema_version: 1,
        ready,
        blocker_count: blockers.length,
        warning_count: 0,
        info_count: 0,
        blockers,
        findings: blockers,
        route_preview_capability: "unsupported",
      },
    };
  };

  const handleTeamRunsApi = async (
    route: Parameters<Parameters<Page["route"]>[1]>[0],
  ) => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname;
    const method = request.method();

    if (path === "/api/runtime/team-runs" && method === "GET") {
      await fulfillJson(route, 200, {
        runs: [currentRun],
        count: 1,
        limit: Number(url.searchParams.get("limit") ?? 20),
        capabilities,
      });
      return;
    }
    if (
      path === "/api/runtime/team-runs/trun_goal_e2e_1" &&
      method === "GET"
    ) {
      await fulfillJson(route, 200, { run: currentRun, capabilities });
      return;
    }
    if (
      path === "/api/runtime/team-runs/trun_goal_e2e_1/preflight" &&
      method === "GET"
    ) {
      await fulfillJson(route, 200, preflightFor(currentRun));
      return;
    }
    if (
      path === "/api/runtime/team-runs/trun_goal_e2e_1/plan" &&
      method === "GET"
    ) {
      await fulfillJson(route, 200, {
        run: currentRun,
        capabilities,
      });
      return;
    }
    if (
      path === "/api/runtime/team-runs/trun_goal_e2e_1/plan/propose" &&
      method === "POST"
    ) {
      proposePayload = JSON.parse(
        request.postData() ?? "{}",
      ) as Record<string, unknown>;
      const provenance = {
        request_id: "goal-live-lead-plan-e2e",
        adapter: "llm-lead-plan-v1",
        provider: "magpie",
        model: "opencode-go/deepseek-v4.1-flash",
        reasoning_effort: "high",
        base_run_version: currentRun.version,
        base_snapshot_checksum: currentRun.snapshot_checksum,
        template_key: "goal-live-assurance-v1",
      };
      await fulfillJson(route, 200, {
        proposal: {
          schema_version: 1,
          plan_config: planConfig,
          rationale: [
            "Split analysis and verification, then integrate findings.",
          ],
          questions: [],
          valid: true,
          provenance,
          content_hash: proposalHash,
        },
        canonical_proposal: {
          schema_version: 1,
          plan_config: planConfig,
          content_hash: proposalHash,
        },
        valid: true,
        findings: [],
        provenance,
        base_run_version: currentRun.version,
        base_snapshot_checksum: currentRun.snapshot_checksum,
        planner: {
          adapter: "llm-lead-plan-v1",
          tools_enabled: false,
          skills_enabled: false,
          persisted: false,
        },
        request_id: "goal-live-lead-plan-e2e",
      });
      return;
    }
    if (
      path === "/api/runtime/team-runs/trun_goal_e2e_1/plan" &&
      method === "PUT"
    ) {
      applyPayload = JSON.parse(
        request.postData() ?? "{}",
      ) as Record<string, unknown>;
      currentRun = {
        ...currentRun,
        version: Number(currentRun.version) + 1,
        snapshot_checksum: "snapshot-checksum-e2e-applied",
        plan_content_hash: "saved-plan-hash-e2e",
        config_snapshot: {
          ...(currentRun.config_snapshot as Record<string, unknown>),
          plan_config: applyPayload.plan,
          plan_source: "manual",
        },
      };
      planApplied = true;
      await fulfillJson(route, 200, {
        run: currentRun,
        capabilities,
        proposal_hash: applyPayload.proposal_hash,
      });
      return;
    }
    if (
      path === "/api/runtime/team-runs/trun_goal_e2e_1/start" &&
      method === "POST"
    ) {
      startCalled = true;
    }
    await route.continue();
  };

  await page.route("**/api/runtime/team-runs**", handleTeamRunsApi);

  const navigation = await openRuntimeTeams(page);
  await navigation.getByRole("button", { name: "Runs", exact: true }).click();

  await expect(
    page.getByRole("heading", { name: goal, exact: true }),
  ).toBeVisible();
  const startButton = page.getByRole("button", {
    name: "Start Run",
    exact: true,
  });
  await expect(startButton).toBeDisabled();

  await page
    .getByRole("button", { name: "Generate AI plan proposal", exact: true })
    .click();
  await page
    .getByLabel("Additional instructions (optional)")
    .fill("Prioritize security review.");
  await page.locator("summary", { hasText: "Model settings" }).click();
  await page.getByLabel("Provider", { exact: true }).fill("magpie");
  await page
    .getByLabel("Model", { exact: true })
    .fill("opencode-go/deepseek-v4.1-flash");
  await page
    .getByLabel("Reasoning effort", { exact: true })
    .selectOption("high");
  await page
    .getByRole("button", { name: "Generate proposal", exact: true })
    .click();

  await expect(page.getByText("ready to apply", { exact: true })).toBeVisible();
  await expect(
    page.getByText(
      "Split analysis and verification, then integrate findings.",
      { exact: true },
    ),
  ).toBeVisible();
  expect(proposePayload).toEqual({
    expected_version: 3,
    instruction: "Prioritize security review.",
    provider: "magpie",
    model: "opencode-go/deepseek-v4.1-flash",
    reasoning_effort: "high",
  });
  expect(applyPayload).toBeNull();

  await page
    .getByRole("button", { name: "Apply to plan draft", exact: true })
    .click();

  await expect(
    page.getByText(
      "The AI proposal was applied to the current Run plan draft. Review the task graph and start the Run manually.",
      { exact: true },
    ),
  ).toBeVisible();
  expect(applyPayload).toEqual({
    expected_version: 3,
    plan: planConfig,
    proposal_hash: proposalHash,
  });
  await expect(startButton).toBeEnabled();
  expect(startCalled).toBe(false);
});
