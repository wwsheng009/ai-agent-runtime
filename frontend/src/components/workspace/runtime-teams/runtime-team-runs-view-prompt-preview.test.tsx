import { act } from "react";
import { describe, expect, it, afterEach, beforeEach, vi } from "vitest";
import type { RuntimeTeamRun } from "@/types/runtime";
import { container, draftRun, readyPromptPreview, render, setupRuntimeTeamRunsTest, cleanupRuntimeTeamRunsTest } from "./runtime-team-runs-view.test-support";
const mocks = vi.hoisted(() => ({
  getRuntimeTeamRun: vi.fn(),
  getRuntimeTeamRunBudget: vi.fn(),
  getRuntimeTeamRunPreflight: vi.fn(),
  listRuntimeTeamRunAttempts: vi.fn(),
  listRuntimeTeamRunEvents: vi.fn(),
  listRuntimeTeamRunTasks: vi.fn(),
  listRuntimeTeamRunWorkers: vi.fn(),
  listRuntimeTeamRunGates: vi.fn(),
  previewRuntimeTeamPrompt: vi.fn(),
  startRuntimeTeamRun: vi.fn(),
  streamRuntimeTeamEvents: vi.fn(),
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

beforeEach(() => setupRuntimeTeamRunsTest(mocks));
afterEach(cleanupRuntimeTeamRunsTest);


describe("RuntimeTeamRunsView", () => {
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
    expect(dialog?.textContent).toContain("role_spec");
    expect(dialog?.textContent).not.toContain("secret-role-must-not-render");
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
      config_snapshot: {
        schema_version: 6,
        config: {},
        members: [{ id: "wrong-level" }],
        tasks: [{ id: "wrong-level" }],
      },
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
});
