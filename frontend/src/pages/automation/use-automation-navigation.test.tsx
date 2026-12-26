// @vitest-environment jsdom

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { RuntimeScheduleTask } from "@/types/runtime";

vi.mock("./runs-panel", () => ({ AUTOMATION_RUNS_ALL_TASKS: "__all_tasks__" }));

import { useAutomationNavigation } from "./use-automation-navigation";

const tasks: RuntimeScheduleTask[] = [{
  id: "task-a", sessionId: "fixture-session", title: "Task A", prompt: "Inspect fixtures", kind: "every",
  scheduledAt: "2026-12-26T00:00:00Z", status: "active", targetKind: "headless",
}];

function NavigationProbe({ catalog }: { catalog: RuntimeScheduleTask[] }) {
  const navigation = useAutomationNavigation(catalog);
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <output data-testid="state">{navigation.view}|{navigation.runsTaskId}</output>
      <output data-testid="location">{location.search}</output>
      <button onClick={() => navigation.openView("runs", "task-a")}>history</button>
      <button onClick={() => navigation.openView("runs")}>runs</button>
      <button onClick={() => navigation.openView("templates")}>templates</button>
      <button onClick={() => navigation.openView("list")}>list</button>
      <button onClick={() => navigation.selectRunsTask("task-a")}>select task</button>
      <button onClick={() => navigation.selectRunsTask("__all_tasks__")}>all tasks</button>
      <button onClick={() => navigate(-1)}>back</button>
      <button onClick={() => navigate(1)}>forward</button>
    </>
  );
}

describe("automation URL navigation", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    delete (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT;
  });

  function mount(entry = "/automation", catalog = tasks) {
    act(() => root.render(
      <MemoryRouter initialEntries={[entry]}>
        <NavigationProbe catalog={catalog} />
      </MemoryRouter>,
    ));
  }

  function click(label: string) {
    const button = Array.from(container.querySelectorAll("button"))
      .find((candidate) => candidate.textContent === label);
    expect(button).toBeDefined();
    act(() => button?.click());
  }

  const state = () => container.querySelector('[data-testid="state"]')?.textContent;
  const params = () => new URLSearchParams(container.querySelector('[data-testid="location"]')?.textContent ?? "");

  it("restores runs and task selection from a shared URL", () => {
    mount("/automation?view=runs&runsTaskId=task-a&keep=yes");
    expect(state()).toBe("runs|task-a");
    expect(params().get("keep")).toBe("yes");
  });

  it("retains a deep link while the catalog is loading", () => {
    mount("/automation?view=runs&runsTaskId=task-a", []);
    expect(state()).toBe("runs|__all_tasks__");
    expect(params().get("runsTaskId")).toBe("task-a");
    mount("/automation?view=runs&runsTaskId=task-a", tasks);
    expect(state()).toBe("runs|task-a");
  });

  it("uses a stable list fallback for an invalid view", () => {
    mount("/automation?view=unknown&runsTaskId=task-a");
    expect(state()).toBe("list|__all_tasks__");
  });

  it("falls back to all tasks for an unknown history task", () => {
    mount("/automation?view=runs&runsTaskId=missing");
    expect(state()).toBe("runs|__all_tasks__");
  });

  it("restores navigation with back and forward while preserving unrelated parameters", () => {
    mount("/automation?keep=yes");
    click("history");
    expect(state()).toBe("runs|task-a");
    click("templates");
    expect(params().has("runsTaskId")).toBe(false);
    click("back");
    expect(state()).toBe("runs|task-a");
    click("back");
    expect(state()).toBe("list|__all_tasks__");
    click("forward");
    expect(state()).toBe("runs|task-a");
    expect(params().get("keep")).toBe("yes");
  });

  it("clears old history selection on ordinary tab navigation and all-task selection", () => {
    mount("/automation?view=runs&runsTaskId=task-a");
    click("runs");
    expect(state()).toBe("runs|__all_tasks__");
    expect(params().has("runsTaskId")).toBe(false);
    click("select task");
    expect(params().get("runsTaskId")).toBe("task-a");
    click("all tasks");
    expect(params().has("runsTaskId")).toBe(false);
    click("list");
    expect(params().has("view")).toBe(false);
  });
});
