import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { useComposerTeamDirectory } from "./use-composer-team-directory";

const mocks = vi.hoisted(() => ({
  listRuntimeTeamDirectory: vi.fn(),
}));

vi.mock("@/lib/runtime-api", () => ({
  ...mocks,
}));

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string) => key,
  }),
}));

type ActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

let container: HTMLDivElement;
let root: Root;
let mounted = false;

function Harness({ enabled }: { enabled: boolean }) {
  const { group, status, teams } = useComposerTeamDirectory(enabled);
  return (
    <output data-testid="team-directory">
      {JSON.stringify({
        status,
        counts: teams.length,
        groupStatus: group.status,
        statusText: group.statusText,
        emptyText: group.emptyText,
        insertTexts: group.items.map((item) => item.insertText),
      })}
    </output>
  );
}

async function renderHarness(enabled: boolean) {
  await act(async () => {
    root.render(<Harness enabled={enabled} />);
    await Promise.resolve();
    await Promise.resolve();
  });
}

function output() {
  return container.querySelector('[data-testid="team-directory"]')?.textContent ?? "";
}

beforeEach(() => {
  (globalThis as ActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  mounted = true;
  mocks.listRuntimeTeamDirectory.mockReset();
});

afterEach(() => {
  if (mounted) {
    act(() => root.unmount());
  }
  container.remove();
  delete (globalThis as ActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  vi.restoreAllMocks();
});

describe("useComposerTeamDirectory", () => {
  it("maps the fetched directory into composer reference items", async () => {
    mocks.listRuntimeTeamDirectory.mockResolvedValue({
      teams: [
        {
          definition_id: "tdef-1",
          blueprint_key: "review-squad",
          name: "Review Squad",
          capability: "Code review",
          goal_template: "Review {{user_goal}}",
          members: [{ member_key: "architecture", display_name: "Architect" }],
        },
      ],
    });

    await renderHarness(true);

    expect(mocks.listRuntimeTeamDirectory).toHaveBeenCalledWith({
      limit: 100,
      signal: expect.any(AbortSignal),
    });
    expect(output()).toContain('"status":"ready"');
    expect(output()).toContain('"counts":1');
    expect(output()).toContain("review-squad");
  });

  it("exposes an error state while preserving the last empty team list", async () => {
    mocks.listRuntimeTeamDirectory.mockRejectedValue(new Error("network down"));

    await renderHarness(true);

    expect(output()).toContain('"status":"error"');
    expect(output()).toContain('"groupStatus":"error"');
    expect(output()).toContain("composer.references.teamsError");
  });

  it("does not fetch when disabled and aborts the request on unmount", async () => {
    let capturedSignal: AbortSignal | undefined;
    mocks.listRuntimeTeamDirectory.mockImplementation(
      async (options: { signal?: AbortSignal }) => {
        capturedSignal = options.signal;
        return { teams: [] };
      },
    );

    await renderHarness(false);
    expect(mocks.listRuntimeTeamDirectory).not.toHaveBeenCalled();

    await renderHarness(true);
    expect(capturedSignal).toBeDefined();
    expect(capturedSignal?.aborted).toBe(false);
    act(() => root.unmount());
    mounted = false;
    expect(capturedSignal?.aborted).toBe(true);
  });
});
