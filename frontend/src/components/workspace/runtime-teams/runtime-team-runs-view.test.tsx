import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MemoryRouter, useSearchParams } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  getRuntimeTeamRun: vi.fn(),
  getRuntimeTeamRunPreflight: vi.fn(),
  previewRuntimeTeamPrompt: vi.fn(),
  startRuntimeTeamRun: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  ...mocks,
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string> | undefined,
    capability: string,
  ) => capabilities?.[capability] === "supported",
}));

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, values?: Record<string, unknown>) =>
      values ? `${key} ${Object.values(values).join(" ")}` : key,
  }),
}));

import type { RuntimeTeamRun } from "@/types/runtime";
import { RuntimeApiError } from "@/api/runtime/shared";

import { RuntimeTeamRunsView } from "./runtime-team-runs-view";

const draftRun: RuntimeTeamRun = {
  id: "run-draft-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: "Review the change",
  status: "draft",
  phase: "draft",
  compatibility_mode: "none",
  snapshot_schema_version: 1,
  config_snapshot: {
    roles: ["reviewer"],
    members: [
      {
        id: "member-1",
        name: "Reviewer",
        profile: "secret-profile-must-not-render",
        session_id: "secret-session-must-not-render",
      },
    ],
    tasks: [
      {
        id: "task-1",
        title: "Review the change",
        goal: "Check the immutable snapshot.",
      },
    ],
  },
  snapshot_checksum: "snapshot-checksum",
  version: 7,
  event_seq: 0,
  summary_state: "not_applicable",
  created_at: "2026-11-22T12:00:00Z",
};

const readyPreflight = {
  run_id: draftRun.id,
  version: draftRun.version,
  status: "draft",
  phase: "draft",
  snapshot_schema_version: 1,
  ready: true,
  blocker_count: 0,
  warning_count: 0,
  info_count: 0,
  findings: [],
  blockers: [],
  warnings: [],
  infos: [],
  route_preview_capability: "disabled",
};

const readyPromptPreview = {
  run_id: draftRun.id,
  version: draftRun.version,
  task_id: "task-1",
  effective_prompt:
    "## Team goal\nReview the change\n\n## Task specification\nTask type: verify",
  manifest: {
    composer_version: "team-prompt-composer/v1",
    sections: [
      {
        key: "team_goal",
        source: "team_run.snapshot.goal",
        hash: "hash-goal",
        included: true,
        truncated: false,
        chars: 18,
        estimated_tokens: 5,
      },
      {
        key: "task_spec",
        source: "team_run.snapshot.config.tasks[]",
        hash: "hash-task",
        included: true,
        truncated: false,
        chars: 32,
        estimated_tokens: 8,
      },
    ],
    unavailable_sections: [
      {
        key: "profile_role",
        source: "team_run.snapshot.config.members[].profile",
        reason: "teammate_profile_not_frozen_in_run_snapshot",
      },
    ],
    total_estimated_tokens: 13,
    model_route: {},
    tool_policy: { source: "team_run.snapshot.config" },
    skill_policy: { source: "team_run.snapshot.config" },
    profile_version_pinned: false,
  },
  capabilities: { run_prompt_preview: "supported" },
};

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

function Harness({
  initialEntry,
  run = draftRun,
  runStartCapability,
  runPreflightCapability,
  runPromptPreviewCapability = "unsupported",
}: {
  initialEntry: string;
  run?: RuntimeTeamRun;
  runStartCapability: string;
  runPreflightCapability: string;
  runPromptPreviewCapability?: string;
}) {
  const [runs, setRuns] = useState([run]);

  return (
    <MemoryRouter initialEntries={[initialEntry]}>
      <RuntimeTeamRunsView
        capabilities={{
          run_draft_create: "unsupported",
          run_start: runStartCapability,
          run_preflight: runPreflightCapability,
          run_prompt_preview: runPromptPreviewCapability,
          worker_session_liveness: "unsupported",
        }}
        error={null}
        isLoading={false}
        onOpenLegacyTeam={() => undefined}
        onRetry={() => undefined}
        onRunUpdated={(run) =>
          setRuns((current) => {
            const existing = current.findIndex((item) => item.id === run.id);
            if (existing < 0) {
              return [run, ...current];
            }
            return current.map((item) => (item.id === run.id ? run : item));
          })
        }
        runs={runs}
      />
      <SearchParamsProbe />
    </MemoryRouter>
  );
}

function SearchParamsProbe() {
  const [searchParams] = useSearchParams();
  return (
    <output data-testid="team-run-search">{searchParams.toString()}</output>
  );
}

describe("RuntimeTeamRunsView", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.getRuntimeTeamRun.mockReset();
    mocks.getRuntimeTeamRunPreflight.mockReset().mockResolvedValue({
      run: draftRun,
      run_id: draftRun.id,
      preflight: readyPreflight,
      readiness: true,
      capabilities: {
        run_start: "supported",
        run_preflight: "supported",
        worker_session_liveness: "unsupported",
      },
    });
    mocks.previewRuntimeTeamPrompt.mockReset();
    mocks.startRuntimeTeamRun.mockReset().mockResolvedValue({
      run: {
        ...draftRun,
        status: "active",
        phase: "running",
        started_at: "2026-11-22T12:01:00Z",
      },
      capabilities: { run_start: "supported" },
    });
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  async function render(
    runStartCapability: string,
    runPreflightCapability = "supported",
    initialEntry = "/workspace?team_view=runs",
    runPromptPreviewCapability = "unsupported",
    run = draftRun,
  ) {
    await act(async () => {
      root.render(
        <Harness
          initialEntry={initialEntry}
          run={run}
          runStartCapability={runStartCapability}
          runPreflightCapability={runPreflightCapability}
          runPromptPreviewCapability={runPromptPreviewCapability}
        />,
      );
    });
  }

  it("renders Start only when the server advertises run_start", async () => {
    await render("unsupported");

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.startUnsupported",
    );
    expect(
      Array.from(container.querySelectorAll("button")).some(
        (button) => button.textContent === "panels.teamsPanels.runs.start",
      ),
    ).toBe(false);
  });

  it("starts a draft with the current version and an idempotency key", async () => {
    await render("supported");

    expect(mocks.getRuntimeTeamRunPreflight).toHaveBeenCalledWith(
      "run-draft-1",
      { signal: expect.any(AbortSignal) },
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.workerSessionLivenessUnsupported",
    );
    const startButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(startButton).toBeDefined();
    expect(startButton?.disabled).toBe(false);

    await act(async () => {
      startButton?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(mocks.startRuntimeTeamRun).toHaveBeenCalledWith(
      "run-draft-1",
      { expected_version: 7 },
      {
        idempotencyKey: expect.stringMatching(
          /^web-team-run-start-run-draft-1-/,
        ),
      },
    );
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.runs.startUnsupported",
    );
  });

  it("shows the immutable Plan and Blueprint revision binding", async () => {
    const plannedRun: RuntimeTeamRun = {
      ...draftRun,
      plan_id: "plan-1",
      plan_revision: 3,
      plan_revision_id: "plan-revision-3",
      plan_content_hash: "plan-content-hash",
      blueprint_definition_id: "blueprint-1",
      blueprint_version: 2,
      blueprint_revision_id: "blueprint-revision-2",
      blueprint_content_hash: "blueprint-content-hash",
    };
    await render(
      "unsupported",
      "supported",
      "/workspace?team_view=runs",
      "unsupported",
      plannedRun,
    );

    const binding = container.querySelector(
      '[aria-labelledby="team-run-plan-binding-title"]',
    );
    expect(binding).not.toBeNull();
    expect(binding?.textContent).toContain("planBindingTitle");
    expect(binding?.textContent).toContain("planBindingBoundary");
    expect(binding?.textContent).toContain("plan-1");
    expect(binding?.textContent).toContain("3");
    expect(binding?.textContent).toContain("plan-revision-3");
    expect(binding?.textContent).toContain("plan-content-hash");
    expect(binding?.textContent).toContain("blueprint-1");
    expect(binding?.textContent).toContain("blueprint-revision-2");
    expect(binding?.textContent).toContain("blueprint-content-hash");
  });

  it("does not imply a Plan binding for a standalone Run snapshot", async () => {
    await render("unsupported");

    expect(
      container.querySelector(
        '[aria-labelledby="team-run-plan-binding-title"]',
      ),
    ).toBeNull();
  });

  it("opens a snapshot-only prompt preview and renders safe result metadata", async () => {
    mocks.previewRuntimeTeamPrompt.mockResolvedValueOnce(readyPromptPreview);
    await render(
      "unsupported",
      "supported",
      "/workspace?team_view=runs",
      "supported",
    );

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.promptPreviewOpen",
    );
    expect(container.textContent).not.toContain(
      "secret-profile-must-not-render",
    );
    expect(container.textContent).not.toContain(
      "secret-session-must-not-render",
    );
    const trigger = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent ===
        "panels.teamsPanels.runs.promptPreviewOpen",
    );
    expect(trigger).toBeDefined();

    await act(async () => {
      trigger?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const dialog = document.querySelector(
      '[role="dialog"][aria-labelledby="team-run-prompt-preview-title"]',
    );
    expect(dialog).not.toBeNull();
    expect(dialog?.textContent).toContain(
      "panels.teamsPanels.runs.promptPreviewSubmit",
    );

    const submit = Array.from(dialog?.querySelectorAll("button") ?? []).find(
      (button) =>
        button.textContent ===
        "panels.teamsPanels.runs.promptPreviewSubmit",
    );
    await act(async () => {
      submit?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(mocks.previewRuntimeTeamPrompt).toHaveBeenCalledWith(
      "run-draft-1",
      { member_id: "member-1", task_id: "task-1" },
      { signal: expect.any(AbortSignal) },
    );
    expect(dialog?.textContent).toContain(
      "panels.teamsPanels.runs.promptPreviewReady",
    );
    expect(dialog?.textContent).toContain("## Team goal");
    expect(dialog?.textContent).toContain("profile_role");
    expect(dialog?.textContent).not.toContain("secret-profile-must-not-render");
    expect(dialog?.textContent).not.toContain("secret-session-must-not-render");
  });

  it("shows prompt preview loading state while the read-only request is pending", async () => {
    let resolvePreview: (value: typeof readyPromptPreview) => void = () => {
      throw new Error("preview resolver was not assigned");
    };
    mocks.previewRuntimeTeamPrompt.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolvePreview = resolve;
        }),
    );
    await render(
      "unsupported",
      "supported",
      "/workspace?team_view=runs",
      "supported",
    );

    const trigger = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent ===
        "panels.teamsPanels.runs.promptPreviewOpen",
    );
    await act(async () => {
      trigger?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const dialog = document.querySelector(
      '[role="dialog"][aria-labelledby="team-run-prompt-preview-title"]',
    );
    const submit = Array.from(dialog?.querySelectorAll("button") ?? []).find(
      (button) =>
        button.textContent ===
        "panels.teamsPanels.runs.promptPreviewSubmit",
    );
    await act(async () => {
      submit?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(dialog?.textContent).toContain(
      "panels.teamsPanels.runs.promptPreviewLoading",
    );
    await act(async () => {
      resolvePreview(readyPromptPreview);
      await Promise.resolve();
    });
    expect(dialog?.textContent).toContain(
      "panels.teamsPanels.runs.promptPreviewReady",
    );
  });

  it("shows prompt preview errors without exposing a result", async () => {
    mocks.previewRuntimeTeamPrompt.mockRejectedValueOnce(
      new Error("preview service unavailable"),
    );
    await render(
      "unsupported",
      "supported",
      "/workspace?team_view=runs",
      "supported",
    );

    const trigger = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent ===
        "panels.teamsPanels.runs.promptPreviewOpen",
    );
    await act(async () => {
      trigger?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const dialog = document.querySelector(
      '[role="dialog"][aria-labelledby="team-run-prompt-preview-title"]',
    );
    const submit = Array.from(dialog?.querySelectorAll("button") ?? []).find(
      (button) =>
        button.textContent ===
        "panels.teamsPanels.runs.promptPreviewSubmit",
    );
    await act(async () => {
      submit?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(dialog?.textContent).toContain(
      "panels.teamsPanels.runs.promptPreviewErrorWithReason preview service unavailable",
    );
    expect(dialog?.textContent).not.toContain(
      "panels.teamsPanels.runs.promptPreviewReady",
    );
  });

  it("does not request prompt preview when the snapshot has no valid selections", async () => {
    const emptySnapshotRun: RuntimeTeamRun = {
      ...draftRun,
      config_snapshot: { roles: ["reviewer"] },
      snapshot_checksum: "empty-snapshot-checksum",
    };
    await render(
      "unsupported",
      "supported",
      "/workspace?team_view=runs",
      "supported",
      emptySnapshotRun,
    );

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.promptPreviewEmpty",
    );
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.runs.promptPreviewOpen",
    );
    expect(mocks.previewRuntimeTeamPrompt).not.toHaveBeenCalled();
  });

  it("shows server blockers and keeps Start disabled", async () => {
    mocks.getRuntimeTeamRunPreflight.mockResolvedValueOnce({
      run: draftRun,
      run_id: draftRun.id,
      preflight: {
        ...readyPreflight,
        ready: false,
        blocker_count: 1,
        findings: [
          {
            severity: "blocker",
            code: "task_assignee_offline",
            message: "The assigned teammate is offline.",
            remediation: "Bind an available teammate.",
            task_id: "task-1",
          },
        ],
        blockers: [
          {
            severity: "blocker",
            code: "task_assignee_offline",
            message: "The assigned teammate is offline.",
            remediation: "Bind an available teammate.",
            task_id: "task-1",
          },
        ],
      },
      readiness: false,
      capabilities: { run_start: "supported", run_preflight: "supported" },
    });
    await render("supported");

    const startButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(startButton?.disabled).toBe(true);
    // 预检发现明细默认收在弹出面板里：摘要行先给出首个阻塞项，逐条发现
    // （含 code 与修复建议）在打开弹层后才渲染。
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightFirstBlocker The assigned teammate is offline.",
    );
    expect(container.textContent).not.toContain("task_assignee_offline");

    const detailsTrigger = Array.from(
      container.querySelectorAll("button"),
    ).find((button) =>
      button.textContent?.startsWith(
        "panels.teamsPanels.runs.preflightShowDetails",
      ),
    );
    expect(detailsTrigger).toBeDefined();
    expect(detailsTrigger?.getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      detailsTrigger?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    const dialog = document.querySelector(
      '[role="dialog"][aria-labelledby="team-run-preflight-details-title"]',
    );
    expect(dialog).not.toBeNull();
    expect(dialog?.textContent).toContain("task_assignee_offline");
    expect(dialog?.textContent).toContain("The assigned teammate is offline.");
    expect(dialog?.textContent).toContain("Bind an available teammate.");
    expect(startButton?.disabled).toBe(true);
    expect(mocks.startRuntimeTeamRun).not.toHaveBeenCalled();

    // Esc 关闭弹层并把焦点交还触发器。
    await act(async () => {
      document.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await Promise.resolve();
    });
    expect(
      document.querySelector(
        '[role="dialog"][aria-labelledby="team-run-preflight-details-title"]',
      ),
    ).toBeNull();
  });

  it("retains a same-version preflight after refresh failure but disables Start", async () => {
    await render("supported");

    const startButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(startButton?.disabled).toBe(false);

    mocks.getRuntimeTeamRunPreflight.mockRejectedValueOnce(
      new Error("preflight refresh unavailable"),
    );
    const retryPreflight = Array.from(
      container.querySelectorAll("button"),
    ).find(
      (button) =>
        button.textContent === "panels.teamsPanels.runs.retryPreflight",
    );
    expect(retryPreflight).toBeDefined();
    await act(async () => {
      retryPreflight?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightError preflight refresh unavailable",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightLastKnownGood",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightReady",
    );
    expect(startButton?.disabled).toBe(true);
    expect(mocks.startRuntimeTeamRun).not.toHaveBeenCalled();
  });

  it("keeps Start disabled when preflight is unsupported or unavailable", async () => {
    await render("supported", "unsupported");

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightUnsupported",
    );
    const unsupportedStart = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.textContent === "panels.teamsPanels.runs.start");
    expect(unsupportedStart?.disabled).toBe(true);

    mocks.getRuntimeTeamRunPreflight.mockRejectedValueOnce(
      new Error("preflight service unavailable"),
    );
    await act(async () => {
      root.render(
        <Harness
          initialEntry="/workspace?team_view=runs"
          runStartCapability="supported"
          runPreflightCapability="supported"
        />,
      );
      await Promise.resolve();
    });
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.preflightError preflight service unavailable",
    );
    const retryStart = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(retryStart?.disabled).toBe(true);

    const retryPreflight = Array.from(
      container.querySelectorAll("button"),
    ).find(
      (button) =>
        button.textContent === "panels.teamsPanels.runs.retryPreflight",
    );
    expect(retryPreflight).toBeDefined();
    await act(async () => {
      retryPreflight?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
    });
    const recoveredStart = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.textContent === "panels.teamsPanels.runs.start");
    expect(recoveredStart?.disabled).toBe(false);
  });

  it("refreshes the Runtime version and preflight after a Start failure", async () => {
    const refreshedRun: RuntimeTeamRun = {
      ...draftRun,
      version: draftRun.version + 1,
    };
    const activeRun: RuntimeTeamRun = {
      ...refreshedRun,
      status: "active",
      phase: "running",
      version: refreshedRun.version + 1,
    };
    let preflightCalls = 0;
    mocks.getRuntimeTeamRun.mockResolvedValueOnce({ run: refreshedRun });
    mocks.getRuntimeTeamRunPreflight.mockImplementation(async () => {
      preflightCalls += 1;
      const run = preflightCalls === 1 ? draftRun : refreshedRun;
      return {
        run,
        run_id: run.id,
        preflight: {
          ...readyPreflight,
          version: run.version,
        },
        readiness: true,
        capabilities: {
          run_start: "supported",
          run_preflight: "supported",
        },
      };
    });
    mocks.startRuntimeTeamRun
      .mockRejectedValueOnce(new Error("Team Run version conflict"))
      .mockResolvedValueOnce({ run: activeRun });

    await render("supported");
    const startButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(startButton?.disabled).toBe(false);

    await act(async () => {
      startButton?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledWith(refreshedRun.id, {
      signal: expect.any(AbortSignal),
    });
    expect(mocks.getRuntimeTeamRunPreflight).toHaveBeenCalled();
    expect(preflightCalls).toBeGreaterThanOrEqual(2);
    expect(container.textContent).toContain(
      `panels.teamsPanels.runs.version${refreshedRun.version}`,
    );
    const recoveredStart = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.textContent === "panels.teamsPanels.runs.start");
    expect(recoveredStart?.disabled).toBe(false);

    await act(async () => {
      recoveredStart?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(mocks.startRuntimeTeamRun).toHaveBeenCalledTimes(2);
    expect(mocks.startRuntimeTeamRun).toHaveBeenLastCalledWith(
      refreshedRun.id,
      { expected_version: refreshedRun.version },
      {
        idempotencyKey: expect.stringMatching(
          /^web-team-run-start-run-draft-1-/,
        ),
      },
    );
  });

  it("disables Start when Runtime refresh fails after a Start failure", async () => {
    mocks.getRuntimeTeamRun.mockRejectedValueOnce(
      new Error("Runtime refresh unavailable"),
    );
    mocks.startRuntimeTeamRun.mockRejectedValueOnce(
      new Error("Team Run version conflict"),
    );

    await render("supported");
    const startButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent === "panels.teamsPanels.runs.start",
    );
    expect(startButton?.disabled).toBe(false);

    await act(async () => {
      startButton?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.stale Runtime refresh unavailable",
    );
    const recoveredStart = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.textContent === "panels.teamsPanels.runs.start");
    expect(recoveredStart?.disabled).toBe(true);
    expect(mocks.getRuntimeTeamRunPreflight).toHaveBeenCalledTimes(1);
  });

  it("restores a linked Run outside the recent list from the URL", async () => {
    const linkedRun = {
      ...draftRun,
      id: "run-outside-recent-list",
      goal: "Restore this exact Run",
    };
    mocks.getRuntimeTeamRun.mockResolvedValueOnce({ run: linkedRun });
    await render(
      "unsupported",
      "supported",
      `/workspace?team_view=runs&team_run_id=${linkedRun.id}`,
    );

    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.getRuntimeTeamRun).toHaveBeenCalledWith(linkedRun.id, {
      signal: expect.any(AbortSignal),
    });
    expect(container.textContent).toContain(linkedRun.goal);
  });

  it("backs off active Run polling from one to eight seconds", async () => {
    vi.useFakeTimers();
    const activeRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-active-backoff",
      status: "active",
      phase: "running",
    };
    mocks.getRuntimeTeamRun.mockResolvedValue({ run: activeRun });

    const advance = async (milliseconds: number) => {
      await act(async () => {
        vi.advanceTimersByTime(milliseconds);
        await Promise.resolve();
        await Promise.resolve();
      });
    };

    try {
      await act(async () => {
        root.render(
          <MemoryRouter
            initialEntries={[
              `/workspace?team_view=runs&team_run_id=${activeRun.id}`,
            ]}
          >
            <RuntimeTeamRunsView
              capabilities={{
                run_start: "unsupported",
                run_preflight: "unsupported",
              }}
              error={null}
              isLoading={false}
              onOpenLegacyTeam={() => undefined}
              onRetry={() => undefined}
              onRunUpdated={() => undefined}
              runs={[activeRun]}
            />
          </MemoryRouter>,
        );
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      await advance(999);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      await advance(1);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
      await advance(1_999);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
      await advance(1);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(3);
      await advance(3_999);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(3);
      await advance(1);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(4);
      await advance(7_999);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(4);
      await advance(1);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(5);
    } finally {
      vi.useRealTimers();
    }
  });

  it("resets the active Run polling delay when the snapshot cursor advances", async () => {
    vi.useFakeTimers();
    const activeRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-active-progress",
      status: "active",
      phase: "running",
    };
    const progressedRun: RuntimeTeamRun = {
      ...activeRun,
      event_seq: 1,
      version: activeRun.version + 1,
    };
    mocks.getRuntimeTeamRun
      .mockResolvedValueOnce({ run: activeRun })
      .mockResolvedValueOnce({ run: progressedRun })
      .mockResolvedValue({ run: progressedRun });

    try {
      await act(async () => {
        root.render(
          <MemoryRouter
            initialEntries={[
              `/workspace?team_view=runs&team_run_id=${activeRun.id}`,
            ]}
          >
            <RuntimeTeamRunsView
              capabilities={{
                run_start: "unsupported",
                run_preflight: "unsupported",
              }}
              error={null}
              isLoading={false}
              onOpenLegacyTeam={() => undefined}
              onRetry={() => undefined}
              onRunUpdated={() => undefined}
              runs={[activeRun]}
            />
          </MemoryRouter>,
        );
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);

      await act(async () => {
        vi.advanceTimersByTime(1_000);
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);

      await act(async () => {
        vi.advanceTimersByTime(999);
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
      await act(async () => {
        vi.advanceTimersByTime(1);
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(3);
    } finally {
      vi.useRealTimers();
    }
  });

  it("applies parent snapshots when summary and event sequence change without a version change", async () => {
    const initialRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-parent-summary-progress",
    };
    const updatedRun: RuntimeTeamRun = {
      ...initialRun,
      event_seq: initialRun.event_seq + 1,
      summary_state: "ready",
    };
    const renderRun = (run: RuntimeTeamRun) => (
      <MemoryRouter
        initialEntries={[
          `/workspace?team_view=runs&team_run_id=${initialRun.id}`,
        ]}
      >
        <RuntimeTeamRunsView
          capabilities={{
            run_start: "unsupported",
            run_preflight: "unsupported",
          }}
          error={null}
          isLoading={false}
          onOpenLegacyTeam={() => undefined}
          onRetry={() => undefined}
          onRunUpdated={() => undefined}
          runs={[run]}
        />
      </MemoryRouter>
    );

    await act(async () => {
      root.render(renderRun(initialRun));
      await Promise.resolve();
      await Promise.resolve();
    });

    const versionLabel = Array.from(container.querySelectorAll("dt")).find(
      (label) => label.textContent === "panels.teamsPanels.runs.version",
    );
    expect(versionLabel?.nextElementSibling?.textContent).toBe(
      String(initialRun.version),
    );
    expect(container.textContent).toContain("summaryStates.not_applicable");
    expect(container.textContent).toContain(String(initialRun.event_seq));

    await act(async () => {
      root.render(renderRun(updatedRun));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(versionLabel?.nextElementSibling?.textContent).toBe(
      String(updatedRun.version),
    );
    expect(container.textContent).toContain("summaryStates.ready");
    expect(container.textContent).toContain(String(updatedRun.event_seq));
  });

  it("does not let a late older Run snapshot overwrite newer observed state", async () => {
    vi.useFakeTimers();
    const activeRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-out-of-order-read",
      status: "active",
      phase: "running",
    };
    const newerRun: RuntimeTeamRun = {
      ...activeRun,
      version: activeRun.version + 1,
      event_seq: activeRun.event_seq + 1,
    };
    const onRunUpdated = vi.fn();
    mocks.getRuntimeTeamRun
      .mockResolvedValueOnce({ run: newerRun })
      .mockResolvedValueOnce({ run: activeRun })
      .mockResolvedValue({ run: newerRun });

    try {
      await act(async () => {
        root.render(
          <MemoryRouter
            initialEntries={[
              `/workspace?team_view=runs&team_run_id=${activeRun.id}`,
            ]}
          >
            <RuntimeTeamRunsView
              capabilities={{
                run_start: "unsupported",
                run_preflight: "unsupported",
              }}
              error={null}
              isLoading={false}
              onOpenLegacyTeam={() => undefined}
              onRetry={() => undefined}
              onRunUpdated={onRunUpdated}
              runs={[activeRun]}
            />
          </MemoryRouter>,
        );
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      expect(onRunUpdated).toHaveBeenCalledTimes(1);
      expect(onRunUpdated).toHaveBeenLastCalledWith(newerRun);

      const versionLabel = Array.from(container.querySelectorAll("dt")).find(
        (label) => label.textContent === "panels.teamsPanels.runs.version",
      );
      expect(versionLabel?.nextElementSibling?.textContent).toBe(
        String(newerRun.version),
      );

      await act(async () => {
        vi.advanceTimersByTime(1_000);
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
      expect(onRunUpdated).toHaveBeenCalledTimes(1);
      expect(versionLabel?.nextElementSibling?.textContent).toBe(
        String(newerRun.version),
      );
      expect(container.textContent).toContain(String(newerRun.event_seq));
      expect(container.textContent).toContain(
        "panels.teamsPanels.runs.compatibilityTeamEventSequence",
      );
      expect(container.textContent).not.toContain(
        "panels.teamsPanels.runs.eventCursor",
      );
    } finally {
      vi.useRealTimers();
    }
  });

  it("honors Retry-After on 503 and keeps the last Run status", async () => {
    vi.useFakeTimers();
    const activeRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-temporarily-unavailable",
      status: "active",
      phase: "running",
    };
    mocks.getRuntimeTeamRun
      .mockRejectedValueOnce(
        new RuntimeApiError(
          503,
          { error: "temporarily unavailable" },
          new Headers({ "Retry-After": "3" }),
        ),
      )
      .mockResolvedValue({ run: activeRun });

    try {
      await act(async () => {
        root.render(
          <MemoryRouter
            initialEntries={[
              `/workspace?team_view=runs&team_run_id=${activeRun.id}`,
            ]}
          >
            <RuntimeTeamRunsView
              capabilities={{
                run_start: "unsupported",
                run_preflight: "unsupported",
              }}
              error={null}
              isLoading={false}
              onOpenLegacyTeam={() => undefined}
              onRetry={() => undefined}
              onRunUpdated={() => undefined}
              runs={[activeRun]}
            />
          </MemoryRouter>,
        );
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      expect(container.textContent).toContain(
        "panels.teamsPanels.runs.temporarilyUnavailable temporarily unavailable",
      );
      expect(container.textContent).toContain("active");

      await act(async () => {
        vi.advanceTimersByTime(2_999);
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      await act(async () => {
        vi.advanceTimersByTime(1);
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);
      expect(container.textContent).toContain("active");
      expect(container.textContent).not.toContain("failed");
    } finally {
      vi.useRealTimers();
    }
  });

  it("cancels Run polling while hidden and resumes on visibility", async () => {
    vi.useFakeTimers();
    const activeRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-hidden-poll",
      status: "active",
      phase: "running",
    };
    const visibility = vi
      .spyOn(document, "visibilityState", "get")
      .mockReturnValue("hidden");
    let resolveRead: ((value: { run: RuntimeTeamRun }) => void) | undefined;
    mocks.getRuntimeTeamRun.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveRead = resolve;
        }),
    );

    try {
      await act(async () => {
        root.render(
          <MemoryRouter
            initialEntries={[
              `/workspace?team_view=runs&team_run_id=${activeRun.id}`,
            ]}
          >
            <RuntimeTeamRunsView
              capabilities={{
                run_start: "unsupported",
                run_preflight: "unsupported",
              }}
              error={null}
              isLoading={false}
              onOpenLegacyTeam={() => undefined}
              onRetry={() => undefined}
              onRunUpdated={() => undefined}
              runs={[activeRun]}
            />
          </MemoryRouter>,
        );
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).not.toHaveBeenCalled();

      await act(async () => {
        vi.advanceTimersByTime(60_000);
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).not.toHaveBeenCalled();

      visibility.mockReturnValue("visible");
      await act(async () => {
        document.dispatchEvent(new Event("visibilitychange"));
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);

      const signal = mocks.getRuntimeTeamRun.mock.calls[0][1]?.signal;
      visibility.mockReturnValue("hidden");
      await act(async () => {
        document.dispatchEvent(new Event("visibilitychange"));
      });
      expect(signal?.aborted).toBe(true);

      await act(async () => {
        resolveRead?.({ run: activeRun });
        await Promise.resolve();
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      visibility.mockRestore();
      vi.useRealTimers();
    }
  });

  it("bounds terminal summary polling without changing the pending state", async () => {
    vi.useFakeTimers();
    const terminalPendingRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-terminal-pending",
      status: "done",
      phase: "terminal",
      summary_state: "pending",
    };
    mocks.getRuntimeTeamRun.mockResolvedValue({
      run: terminalPendingRun,
    });

    try {
      await act(async () => {
        root.render(
          <MemoryRouter
            initialEntries={[
              `/workspace?team_view=runs&team_run_id=${terminalPendingRun.id}`,
            ]}
          >
            <RuntimeTeamRunsView
              capabilities={{
                run_start: "unsupported",
                run_preflight: "unsupported",
              }}
              error={null}
              isLoading={false}
              onOpenLegacyTeam={() => undefined}
              onRetry={() => undefined}
              onRunUpdated={() => undefined}
              runs={[terminalPendingRun]}
            />
          </MemoryRouter>,
        );
        await Promise.resolve();
      });

      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      for (let observation = 1; observation < 8; observation += 1) {
        await act(async () => {
          vi.advanceTimersByTime(5_000);
          await Promise.resolve();
          await Promise.resolve();
        });
      }
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(8);
      expect(container.textContent).toContain(
        "panels.teamsPanels.runs.summaryStates.pending",
      );

      await act(async () => {
        vi.advanceTimersByTime(30_000);
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(8);

      const refreshButton = Array.from(
        container.querySelectorAll("button"),
      ).find(
        (button) => button.textContent === "panels.teamsPanels.runs.refresh",
      );
      expect(refreshButton).toBeDefined();
      await act(async () => {
        refreshButton?.dispatchEvent(
          new MouseEvent("click", { bubbles: true }),
        );
        await Promise.resolve();
      });
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(9);
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not reset terminal summary observation after a transient read failure", async () => {
    vi.useFakeTimers();
    const activeRun: RuntimeTeamRun = {
      ...draftRun,
      id: "run-terminal-after-progress",
      status: "active",
      phase: "running",
    };
    const terminalPendingRun: RuntimeTeamRun = {
      ...activeRun,
      status: "done",
      phase: "terminal",
      event_seq: activeRun.event_seq + 1,
      version: activeRun.version + 1,
      summary_state: "pending",
    };
    mocks.getRuntimeTeamRun
      .mockResolvedValueOnce({ run: terminalPendingRun })
      .mockRejectedValue(new Error("summary service temporarily unavailable"));

    const flushObservation = async (milliseconds: number) => {
      await act(async () => {
        vi.advanceTimersByTime(milliseconds);
        await Promise.resolve();
        await Promise.resolve();
      });
    };

    try {
      await act(async () => {
        root.render(
          <MemoryRouter
            initialEntries={[
              `/workspace?team_view=runs&team_run_id=${activeRun.id}`,
            ]}
          >
            <RuntimeTeamRunsView
              capabilities={{
                run_start: "unsupported",
                run_preflight: "unsupported",
              }}
              error={null}
              isLoading={false}
              onOpenLegacyTeam={() => undefined}
              onRetry={() => undefined}
              onRunUpdated={() => undefined}
              runs={[activeRun]}
            />
          </MemoryRouter>,
        );
        await Promise.resolve();
        await Promise.resolve();
      });

      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(1);
      await flushObservation(5_000);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(2);

      for (const delay of [1_000, 2_000, 4_000, 8_000, 8_000, 8_000]) {
        await flushObservation(delay);
      }
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(8);

      await flushObservation(30_000);
      expect(mocks.getRuntimeTeamRun).toHaveBeenCalledTimes(8);
      expect(container.textContent).toContain(
        "panels.teamsPanels.runs.summaryStates.pending",
      );
    } finally {
      vi.useRealTimers();
    }
  });

  it("writes the selected Run ID to the URL", async () => {
    const secondRun = {
      ...draftRun,
      id: "run-draft-2",
      goal: "Second Run",
    };
    await act(async () => {
      root.render(
        <MemoryRouter initialEntries={["/workspace?team_view=runs"]}>
          <RuntimeTeamRunsView
            capabilities={{
              run_start: "unsupported",
              run_preflight: "unsupported",
            }}
            error={null}
            isLoading={false}
            onOpenLegacyTeam={() => undefined}
            onRetry={() => undefined}
            onRunUpdated={() => undefined}
            runs={[draftRun, secondRun]}
          />
          <SearchParamsProbe />
        </MemoryRouter>,
      );
    });

    const secondRunButton = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.textContent?.includes(secondRun.id));
    expect(secondRunButton).toBeDefined();
    await act(async () => {
      secondRunButton?.dispatchEvent(
        new MouseEvent("click", { bubbles: true }),
      );
    });

    expect(
      container.querySelector('[data-testid="team-run-search"]')?.textContent,
    ).toContain(`team_run_id=${secondRun.id}`);
  });
});
