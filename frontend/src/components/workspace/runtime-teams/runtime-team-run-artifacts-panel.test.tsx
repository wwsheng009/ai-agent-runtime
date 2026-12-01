import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
  RuntimeTeamRunArtifact,
  RuntimeTeamRunArtifactPolicy,
} from "@/types/runtime";

const mocks = vi.hoisted(() => ({
  deleteRuntimeTeamRunArtifact: vi.fn(),
  downloadRuntimeTeamRunArtifact: vi.fn(),
  isRuntimeTeamProductCapabilitySupported: (
    capabilities: Record<string, string> | undefined,
    capability: string,
  ) => capabilities?.[capability] === "supported",
  listRuntimeTeamRunArtifacts: vi.fn(),
  pruneRuntimeTeamRunArtifacts: vi.fn(),
  uploadRuntimeTeamRunArtifact: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  deleteRuntimeTeamRunArtifact: mocks.deleteRuntimeTeamRunArtifact,
  downloadRuntimeTeamRunArtifact: mocks.downloadRuntimeTeamRunArtifact,
  isRuntimeTeamProductCapabilitySupported:
    mocks.isRuntimeTeamProductCapabilitySupported,
  listRuntimeTeamRunArtifacts: mocks.listRuntimeTeamRunArtifacts,
  pruneRuntimeTeamRunArtifacts: mocks.pruneRuntimeTeamRunArtifacts,
  uploadRuntimeTeamRunArtifact: mocks.uploadRuntimeTeamRunArtifact,
}));

vi.mock("react-i18next", () => {
  const t = (key: string, values?: Record<string, unknown>) =>
    values ? `${key} ${Object.values(values).join(" ")}` : key;
  return { useTranslation: () => ({ t }) };
});

import { RuntimeTeamRunArtifactsPanel } from "./runtime-team-run-artifacts-panel";

const run: RuntimeTeamRun = {
  id: "run-artifacts-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: "Publish evidence",
  status: "active",
  phase: "running",
  compatibility_mode: "none",
  snapshot_schema_version: 1,
  config_snapshot: {},
  snapshot_checksum: "snapshot-checksum",
  version: 4,
  event_seq: 9,
  summary_state: "pending",
  created_at: "2026-11-27T10:00:00Z",
};

const policy: RuntimeTeamRunArtifactPolicy = {
  enabled: true,
  max_file_bytes: 1024,
  max_run_bytes: 4096,
  standard_retention_seconds: 2_592_000,
  ephemeral_retention_seconds: 86_400,
};

const artifact: RuntimeTeamRunArtifact = {
  id: "tart_1",
  run_id: run.id,
  task_id: "task.build",
  name: "evidence.txt",
  media_type: "text/plain",
  bytes: 8,
  sha256: "0123456789abcdef0123456789abcdef",
  retention_class: "standard",
  retention_until: "2026-12-27T10:00:00Z",
  visibility: "run_owner",
  created_by: "owner-1",
  created_at: "2026-11-27T10:01:00Z",
  expired: false,
  downloadable: true,
};

function listResponse() {
  return {
    run_id: run.id,
    artifacts: [artifact],
    count: 1,
    policy,
  };
}

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

describe("RuntimeTeamRunArtifactsPanel", () => {
  let container: HTMLDivElement;
  let root: Root;
  let anchorClick: ReturnType<typeof vi.spyOn>;
  const originalCreateObjectURL = URL.createObjectURL;
  const originalRevokeObjectURL = URL.revokeObjectURL;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.listRuntimeTeamRunArtifacts.mockReset();
    mocks.uploadRuntimeTeamRunArtifact.mockReset();
    mocks.downloadRuntimeTeamRunArtifact.mockReset();
    mocks.deleteRuntimeTeamRunArtifact.mockReset();
    mocks.pruneRuntimeTeamRunArtifacts.mockReset();
    mocks.listRuntimeTeamRunArtifacts.mockResolvedValue(listResponse());
    mocks.pruneRuntimeTeamRunArtifacts.mockResolvedValue({
      run_id: run.id,
      prune: { run_id: run.id, pruned: 1, bytes_reclaimed: 8, limit: 50 },
      policy,
    });
    URL.createObjectURL = vi.fn(() => "blob:artifact") as typeof URL.createObjectURL;
    URL.revokeObjectURL = vi.fn() as typeof URL.revokeObjectURL;
    anchorClick = vi
      .spyOn(HTMLAnchorElement.prototype, "click")
      .mockImplementation(() => {});
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    anchorClick.mockRestore();
    URL.createObjectURL = originalCreateObjectURL;
    URL.revokeObjectURL = originalRevokeObjectURL;
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  async function render(capabilities: RuntimeTeamProductCapabilities) {
    await act(async () => {
      root.render(
        <RuntimeTeamRunArtifactsPanel
          capabilities={capabilities}
          run={run}
        />,
      );
      await Promise.resolve();
      await Promise.resolve();
    });
  }

  function button(key: string): HTMLButtonElement | undefined {
    return Array.from(container.querySelectorAll("button")).find((item) =>
      item.textContent?.includes(key),
    );
  }

  it("does not request artifacts when artifact_download is unsupported", async () => {
    await render({ artifact_retention: "supported" });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.artifactsUnsupported",
    );
    expect(mocks.listRuntimeTeamRunArtifacts).not.toHaveBeenCalled();
  });

  it("renders metadata, policy, and only capability-gated controls", async () => {
    await render({ artifact_download: "supported" });

    expect(mocks.listRuntimeTeamRunArtifacts).toHaveBeenCalledWith(run.id, {
      signal: expect.any(AbortSignal),
    });
    expect(container.textContent).toContain("evidence.txt");
    expect(container.textContent).toContain("task.build");
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.artifactsPolicy",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.artifactsRetentionUnsupported",
    );
    expect(button("panels.teamsPanels.runs.artifactsDownload")).toBeDefined();
    expect(button("panels.teamsPanels.runs.artifactsDelete")).toBeUndefined();
    expect(button("panels.teamsPanels.runs.artifactsUpload")).toBeUndefined();
    expect(button("panels.teamsPanels.runs.artifactsPrune")).toBeUndefined();
  });

  it("downloads through the Runtime client and triggers a browser download", async () => {
    const blob = new Blob(["evidence"], { type: "text/plain" });
    mocks.downloadRuntimeTeamRunArtifact.mockResolvedValueOnce({
      blob,
      filename: "evidence.txt",
      mediaType: "text/plain",
    });
    await render({
      artifact_download: "supported",
      artifact_retention: "supported",
    });

    await act(async () => {
      button("panels.teamsPanels.runs.artifactsDownload")?.click();
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.downloadRuntimeTeamRunArtifact).toHaveBeenCalledWith(
      run.id,
      artifact.id,
      { fallbackName: artifact.name },
    );
    expect(URL.createObjectURL).toHaveBeenCalledWith(blob);
    expect(anchorClick).toHaveBeenCalled();
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.artifactsDownloaded evidence.txt",
    );
  });

  it("uploads the selected file with a fresh idempotency key", async () => {
    const file = new File(["evidence"], "evidence.txt", {
      type: "text/plain",
    });
    mocks.uploadRuntimeTeamRunArtifact.mockResolvedValueOnce({
      run_id: run.id,
      artifact,
      replayed: false,
      policy,
    });
    await render({
      artifact_download: "supported",
      artifact_retention: "supported",
    });
    const input = container.querySelector<HTMLInputElement>('input[type="file"]');
    expect(input).not.toBeNull();
    if (!input) {
      throw new Error("expected artifact file input");
    }
    Object.defineProperty(input, "files", {
      configurable: true,
      value: [file],
    });
    await act(async () => {
      input.dispatchEvent(new Event("change", { bubbles: true }));
      await Promise.resolve();
    });

    await act(async () => {
      button("panels.teamsPanels.runs.artifactsUpload")?.click();
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(mocks.uploadRuntimeTeamRunArtifact).toHaveBeenCalledWith(
      run.id,
      expect.objectContaining({
        file,
        taskId: "",
        retentionClass: "standard",
      }),
      {
        idempotencyKey: expect.stringContaining(
          `web-team-artifact-${run.id}-`,
        ),
      },
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.artifactsUploaded",
    );
  });

  it("deletes and prunes only when retention is supported", async () => {
    mocks.deleteRuntimeTeamRunArtifact.mockResolvedValueOnce({
      run_id: run.id,
      artifact,
      deleted: true,
    });
    await render({
      artifact_download: "supported",
      artifact_retention: "supported",
    });

    await act(async () => {
      button("panels.teamsPanels.runs.artifactsDelete")?.click();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(mocks.deleteRuntimeTeamRunArtifact).toHaveBeenCalledWith(
      run.id,
      artifact.id,
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.artifactsDeleted evidence.txt",
    );

    await act(async () => {
      button("panels.teamsPanels.runs.artifactsPrune")?.click();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(mocks.pruneRuntimeTeamRunArtifacts).toHaveBeenCalledWith(run.id, {
      limit: 50,
    });
    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.artifactsPruneResult 1 8 B",
    );
  });

  it("surfaces a load error without inventing artifact rows", async () => {
    mocks.listRuntimeTeamRunArtifacts.mockRejectedValueOnce(
      new Error("artifact store unavailable"),
    );
    await render({
      artifact_download: "supported",
      artifact_retention: "supported",
    });

    expect(container.textContent).toContain(
      "panels.teamsPanels.runs.artifactsError artifact store unavailable",
    );
    expect(container.textContent).not.toContain("evidence.txt");
  });
});
