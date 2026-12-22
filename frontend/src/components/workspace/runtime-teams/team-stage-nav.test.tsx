import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, values?: Record<string, unknown>) =>
      values ? `${key}:${String(values.label)}` : key,
  }),
}));

import { TeamStageNav } from "./team-stage-nav";
import type { RuntimeTeamsView } from "./types";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

describe("TeamStageNav", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  function render(activeView: RuntimeTeamsView, setActiveView = vi.fn()) {
    act(() => {
      root.render(
        createElement(TeamStageNav, { activeView, setActiveView }),
      );
    });
    return setActiveView;
  }

  function buttonByText(text: string) {
    return Array.from(container.querySelectorAll("button")).find((button) =>
      button.textContent?.includes(text),
    );
  }

  it("marks exactly one stage as current", () => {
    render("runs");

    const define = buttonByText("panels.teamsPanels.summary.stages.define");
    const run = buttonByText("panels.teamsPanels.summary.stages.run");

    expect(define?.getAttribute("aria-pressed")).toBe("false");
    expect(run?.getAttribute("aria-pressed")).toBe("true");
    expect(
      buttonByText("panels.teamsPanels.summary.stages.plan"),
    ).toBeUndefined();
  });

  it("shows the sub-views only for the current stage", () => {
    render("templates");

    expect(container.textContent).toContain(
      "panels.teamsPanels.summary.templatesTab",
    );
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.summary.profilesTab",
    );
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.summary.workflowsTab",
    );
    const pressedChips = Array.from(
      container.querySelectorAll("button[aria-pressed]"),
    ).map((button) => button.textContent ?? "");
    expect(pressedChips.some((text) => text.includes("plansTab"))).toBe(false);
  });

  it("jumps to the next stage from the current one", () => {
    const setActiveView = render("templates");

    const next = buttonByText("panels.teamsPanels.summary.stages.nextStep");
    act(() => next?.click());

    expect(setActiveView).toHaveBeenCalledWith("runs");
  });

  it("does not expose legacy team or bulk dispatch entries", () => {
    render("runs");

    expect(buttonByText("panels.teamsPanels.summary.teamsTab")).toBeUndefined();
    expect(buttonByText("panels.teamsPanels.summary.dispatchTab")).toBeUndefined();
    expect(buttonByText("panels.teamsPanels.summary.stages.more")).toBeUndefined();
  });
});
