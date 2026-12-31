// @vitest-environment jsdom

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { type Artifact } from "@/data/mock";
import { i18n } from "@/i18n";
import { getSessionPlanMode, type RuntimeSessionPlanMode } from "@/lib/runtime-api";

import { ArtifactPanel } from "./artifact-panel";
import { type ArtifactPanelSurface } from "./artifact-panel/types";

// 附着会话后计划/还原/回溯审计会各自拉一次数据；这里静默返回空态，避免测试触发真实网络。
vi.mock("@/lib/runtime-api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/runtime-api")>();
  return {
    ...actual,
    getSessionPlanMode: vi.fn().mockResolvedValue({
      session_id: "session-usage-1",
      active: false,
      status: "off",
      permission_mode: "default",
      plan_content: "",
      plan_content_available: false,
    }),
    listSessionBacktrackAudit: vi.fn().mockResolvedValue({ entries: [] }),
    listSessionCheckpoints: vi.fn().mockResolvedValue({ checkpoints: [] }),
  };
});
vi.mock("@/components/workspace/file-browser-surface", () => ({
  FileBrowserSurface: () => <div data-testid="file-browser-surface" />,
}));

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

describe("ArtifactPanel", () => {
  let container: HTMLDivElement;
  let root: Root | null;

  beforeEach(() => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = null;
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
  });

  afterEach(async () => {
    if (root) {
      act(() => {
        root?.unmount();
      });
    }
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
    await i18n.changeLanguage("zh-CN");
  });

  function renderArtifactPanel(
    artifacts: Artifact[],
    options?: {
      activeSurface?: ArtifactPanelSurface;
      onOpenArtifact?: (artifactId: string) => void;
      selectedArtifactId?: string | null;
      sessionId?: string;
    },
  ) {
    root ??= createRoot(container);

    act(() => {
      root?.render(
        <ArtifactPanel
          artifacts={artifacts}
          activeSurface={options?.activeSurface}
          onOpenArtifact={options?.onOpenArtifact ?? (() => {})}
          selectedArtifactId={options?.selectedArtifactId ?? null}
          sessionId={options?.sessionId}
        />,
      );
    });
  }

  it("renders a compact artifact rail without inline detail copy", () => {
    const artifacts: Artifact[] = [
      {
        id: "artifact-1",
        name: "runtime-summary.json",
        path: "runtime/runtime-summary.json",
        summary: "Structured runtime evidence snapshot",
        kind: "json",
        language: "json",
        content: '{"ok":true}',
      },
    ];

    renderArtifactPanel(artifacts, {
      selectedArtifactId: "artifact-1",
    });

    expect(container.textContent).toContain("文件产物");
    expect(container.textContent).toContain("runtime-summary.json");
    expect(container.textContent).not.toContain("Thin artifact rail");
    expect(container.textContent).not.toContain("打开详情对话框");
    expect(container.textContent).not.toContain("last event:");
    expect(container.textContent).not.toContain("session ");
    expect(container.textContent).not.toContain("Source reader");
  });

  it("opens artifacts through the callback when an item is clicked", () => {
    const onOpenArtifact = vi.fn();
    const artifacts: Artifact[] = [
      {
        id: "artifact-2",
        name: "preview-report.html",
        path: "outputs/preview-report.html",
        summary: "Generated preview output",
        kind: "html",
        language: "html",
        content: "<html><body>preview</body></html>",
        previewHtml: "<html><body>preview</body></html>",
      },
    ];

    renderArtifactPanel(artifacts, {
      onOpenArtifact,
      selectedArtifactId: "artifact-2",
    });

    const artifactButton = Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes("preview-report.html"),
    );

    expect(artifactButton).toBeInstanceOf(HTMLButtonElement);

    act(() => {
      artifactButton?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });

    expect(onOpenArtifact).toHaveBeenCalledWith("artifact-2");
  });

  it("defaults to files for runtime-only evidence and allows switching to details", () => {
    const artifacts: Artifact[] = [
      {
        id: "artifact-3",
        name: "runtime-log.json",
        path: "runtime/runtime-log.json",
        summary: "Structured runtime evidence log",
        kind: "json",
        language: "json",
        content: '{"ok":true}',
      },
    ];

    renderArtifactPanel(artifacts, {
      selectedArtifactId: "artifact-3",
    });

    const evidenceTab = Array.from(container.querySelectorAll('[role="tab"]')).find(
      (button) => button.textContent?.includes("条目"),
    );

    expect(container.querySelector('[role="tablist"]')).toBeInstanceOf(HTMLElement);
    expect(container.querySelector('[data-testid="artifact-panel-tab-files"]')
      ?.getAttribute("aria-selected")).toBe("true");
    expect(evidenceTab?.getAttribute("aria-selected")).toBe("false");
    act(() => { (evidenceTab as HTMLButtonElement).click(); });
    expect(evidenceTab?.getAttribute("aria-selected")).toBe("true");
    expect(container.querySelector("details")?.open).toBe(false);
    expect(
      container.querySelector('[data-testid="artifact-panel-tab-plan"]'),
    ).toBeNull();

    const moreTrigger = container.querySelector(
      '[data-testid="artifact-panel-more-trigger"]',
    ) as HTMLButtonElement | null;
    act(() => {
      moreTrigger?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    const planTab = container.querySelector(
      '[data-testid="artifact-panel-more-item-plan"]',
    );
    const restorePointsTab = container.querySelector(
      '[data-testid="artifact-panel-more-item-checkpoints"]',
    );
    expect(planTab).toBeInstanceOf(HTMLButtonElement);
    expect((planTab as HTMLButtonElement).disabled).toBe(true);
    expect(restorePointsTab).toBeInstanceOf(HTMLButtonElement);
    expect((restorePointsTab as HTMLButtonElement).disabled).toBe(true);
  });

  it("without a session defaults to a usable global surface", async () => {
    renderArtifactPanel([]);

    const filesTab = container.querySelector<HTMLButtonElement>(
      '[data-testid="artifact-panel-tab-files"]',
    );
    expect(filesTab?.getAttribute("aria-selected")).toBe("true");
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    expect(container.querySelector('[data-testid="file-browser-surface"]')).not.toBeNull();
  });

  it("falls back to a global surface if the selected panel requires a session", () => {
    renderArtifactPanel([], { activeSurface: "plan" });

    expect(
      container
        .querySelector('[data-testid="artifact-panel-tab-files"]')
        ?.getAttribute("aria-selected"),
    ).toBe("true");
    expect(
      container.querySelector('[data-testid="artifact-panel-tab-plan"]'),
    ).toBeNull();
  });

  function delayPlan() {
    let resolve!: (plan: RuntimeSessionPlanMode) => void;
    vi.mocked(getSessionPlanMode).mockReturnValueOnce(
      new Promise((done) => { resolve = done; }),
    );
    return async (active: boolean) => {
      await act(async () => {
        resolve({
          session_id: "session-usage-1",
          active,
          status: active ? "active" : "inactive",
          permission_mode: active ? "plan" : "default",
          plan_content: "",
          plan_content_available: false,
        });
      });
      await act(async () => { await vi.dynamicImportSettled(); });
    };
  }

  it.each([false, true])("uses late output and plan unless files were pinned (%s)", async (pin) => {
    const finish = delayPlan();
    const options = { sessionId: "session-usage-1" };
    const tab = (id: string) => container.querySelector<HTMLButtonElement>(
      `[data-testid="artifact-panel-tab-${id}"]`,
    )!;
    renderArtifactPanel([], options);
    expect(tab("files").getAttribute("aria-selected")).toBe("true");
    if (pin) act(() => { tab("files").click(); });
    renderArtifactPanel([{
      id: "report", name: "result.json", path: "output/result.json",
      summary: "Report", kind: "json", language: "json", content: "{}",
    }], options);
    expect(tab(pin ? "files" : "artifacts").getAttribute("aria-selected")).toBe("true");
    await finish(true);
    expect(tab("files").getAttribute("aria-selected")).toBe(String(pin));
    expect(Boolean(container.querySelector("#artifact-panel-plan-notes"))).toBe(!pin);
    if (!pin) {
      expect(container.textContent).toContain("已进入计划模式，计划文件尚未就绪。");
      expect(container.textContent).toContain("进行中");
    }
  });

  it.each([
    ["zh-CN", "加载中", "此会话没有进行中的计划。", "未启用", "默认"],
    ["en-US", "Loading", "No active plan for this session.", "Inactive", "Default"],
  ])("does not announce an empty plan until loaded, or offer decisions (%s)", async (locale, loading, empty, status, permission) => {
    await i18n.changeLanguage(locale);
    const finish = delayPlan();
    renderArtifactPanel([], { sessionId: "session-usage-1", activeSurface: "plan" });
    await act(async () => { await vi.dynamicImportSettled(); });
    const panel = container.querySelector('[role="tabpanel"]:not([hidden])')!;
    const announcement = panel.querySelector('[role="status"]');
    expect(announcement?.textContent).toBe(loading);
    expect(panel.textContent).not.toContain(empty);
    await finish(false);
    expect(panel.textContent).toContain(empty);
    expect(announcement?.textContent).toBe(status);
    expect(panel.textContent).toContain(permission);
    expect(panel.querySelector("textarea")).toBeNull();
    expect(panel.querySelectorAll("button")).toHaveLength(1); // Refresh only.
  });

  // 会话用量已从合并面板中移除（改由会话详情面呈现），这里守住「页签不再回归」。
  it("不再把会话用量作为合并面板的页签", async () => {
    await act(async () => {
      renderArtifactPanel([], { sessionId: "session-usage-1" });
    });

    const usageTab = Array.from(container.querySelectorAll('[role="tab"]')).find(
      (button) => button.textContent?.includes("会话用量"),
    );

    expect(usageTab).toBeUndefined();
    expect(container.querySelector('[data-testid="artifact-panel-tab-usage"]')).toBeNull();
  });
});
