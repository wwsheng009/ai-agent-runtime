// @vitest-environment jsdom

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { i18n } from "@/i18n";
import { listRuntimeLogs, streamRuntimeLogs } from "@/lib/runtime-api";
import { LogsPage } from "@/pages/logs-page";
import type { RuntimeLogsResponse } from "@/types/runtime";

vi.mock("@/core/settings", () => ({
  useAppSettings: () => ({ resolvedLocale: "en-US" }),
}));
vi.mock("@/lib/runtime-api", () => ({
  listRuntimeLogs: vi.fn(),
  streamRuntimeLogs: vi.fn(),
}));

const mockList = vi.mocked(listRuntimeLogs);
const mockStream = vi.mocked(streamRuntimeLogs);
const latest = { cursor: 8, raw_text: "Newest event", level: "info" };
const older = { cursor: 0, raw_text: "Earlier event", request_id: "sample-request" };
const logs: RuntimeLogsResponse = {
  entries: [latest, older],
  count: 2,
  next_cursor: 9,
};

let root: Root;
let container: HTMLDivElement;
let media: EventTarget & { matches: boolean };

function region(name: string) {
  const element = container.querySelector<HTMLElement>(`section[aria-label="${name}"]`);
  if (!element) throw new Error(`Missing region: ${name}`);
  return element;
}

function button(text: string) {
  const element = Array.from(container.querySelectorAll("button")).find(
    (node) => node.textContent?.includes(text) && !node.closest("[hidden]"),
  );
  if (!element) throw new Error(`Missing button: ${text}`);
  return element;
}

async function renderPage(path = "/logs") {
  await act(async () => {
    root.render(
      <MemoryRouter initialEntries={[path]}>
        <LogsPage />
      </MemoryRouter>,
    );
  });
  // The detail panel loads on initial desktop render or the first mobile click.
  await act(async () => vi.dynamicImportSettled());
}

async function click(target: HTMLButtonElement) {
  await act(async () => {
    target.focus();
    target.click();
  });
  await act(async () => vi.dynamicImportSettled());
}

function resize(desktop: boolean) {
  act(() => {
    media.matches = desktop;
    media.dispatchEvent(Object.assign(new Event("change"), { matches: desktop }));
  });
}

describe("Logs responsive panes", () => {
  beforeEach(async () => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    media = Object.assign(new EventTarget(), { matches: false });
    vi.stubGlobal("matchMedia", vi.fn(() => media));
    container = document.body.appendChild(document.createElement("div"));
    root = createRoot(container);
    await i18n.changeLanguage("en-US");
    mockList.mockResolvedValue(logs);
    mockStream.mockImplementation(() => new Promise<void>(() => {}));
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    vi.unstubAllGlobals();
    vi.resetAllMocks();
  });

  it("opens only on explicit selection and restores the same row on Back", async () => {
    await renderPage();
    expect(window.matchMedia).toHaveBeenCalledWith("(min-width: 64rem)");
    const list = region("Log list");
    const details = region("Log details");
    expect(list.hidden).toBe(false);
    expect(details.hidden).toBe(true);
    expect(button("Newest event").getAttribute("aria-current")).toBe("true");

    const row = button("Earlier event");
    await click(row);
    expect(list.hidden).toBe(true);
    expect(details.hidden).toBe(false);
    expect(document.activeElement).toBe(button("Back to log list"));
    expect(details.querySelector("h2")?.textContent).toBe("Earlier event");
    expect(details.textContent).toContain("sample-request");

    await click(button("Back to log list"));
    expect(details.hidden).toBe(true);
    expect(list.hidden).toBe(false);
    expect(document.activeElement).toBe(row);
    expect(row.getAttribute("aria-current")).toBe("true");
    await click(row);
    expect(details.hidden).toBe(false);
    expect(mockList).toHaveBeenCalledTimes(1);
    expect(mockStream).toHaveBeenCalledTimes(1);
  });

  it("keeps loading, missing file, empty list and refresh errors visible", async () => {
    mockList.mockReturnValueOnce(new Promise(() => {}));
    await renderPage();
    const list = region("Log list");
    expect(list.textContent).toContain("Reading logs...");
    expect(region("Log details").hidden).toBe(true);

    mockList.mockResolvedValueOnce({ ...logs, entries: [], count: 0, exists: false });
    await click(button("Refresh"));
    expect(container.textContent).toContain("Waiting for log file");
    expect(list.textContent).toContain("No logs match");

    await click(button("Refresh"));
    await click(button("Newest event"));
    mockList.mockRejectedValueOnce(new Error("Synthetic load failure"));
    const refresh = button("Refresh");
    await click(refresh);
    expect(list.hidden).toBe(false);
    expect(list.textContent).toContain("Log load failed");
    expect(list.textContent).toContain("Synthetic load failure");
    expect(document.activeElement).toBe(refresh);
    await click(refresh);
    expect(region("Log details").hidden).toBe(true);
  });

  it("returns to the list if a refresh replaces the selected row", async () => {
    await renderPage("/logs?follow=false&cursor=0");
    expect(region("Log details").hidden).toBe(true);
    await click(button("Earlier event"));
    mockList.mockResolvedValueOnce({ ...logs, entries: [latest], count: 1 });
    await act(async () => {
      mockStream.mock.calls[0][0].onReset?.({});
    });
    expect(region("Log details").hidden).toBe(true);
    expect(region("Log list").hidden).toBe(false);
    expect(button("Newest event").getAttribute("aria-current")).toBe("true");
    expect(document.activeElement).toBe(region("Log list"));
  });

  it("returns to the filtered list from an identifier action without reopening", async () => {
    await renderPage();
    await click(button("Earlier event"));
    mockList.mockResolvedValueOnce({ ...logs, entries: [older], count: 1 });
    await click(button("Filter same value"));
    expect(mockList.mock.calls.at(-1)?.[0]?.query).toBe("sample-request");
    expect(region("Log details").hidden).toBe(true);
    expect(region("Log list").textContent).toContain("Earlier event");
    expect(region("Log list").textContent).not.toContain("Newest event");
    expect(document.activeElement).toBe(region("Log list"));
  });

  it("follows the stream without opening details or moving focus on each event", async () => {
    await renderPage();
    const stream = mockStream.mock.calls[0][0];
    await act(async () => stream.onLog?.({ cursor: 9, raw_text: "Next event" }));
    expect(region("Log details").hidden).toBe(true);
    await click(button("Next event"));
    const copy = button("Copy JSON");
    copy.focus();
    await act(async () => stream.onLog?.({ cursor: 10, raw_text: "New arrival" }));
    expect(region("Log details").querySelector("h2")?.textContent).toBe("New arrival");
    expect(document.activeElement).toBe(copy);
  });

  it("keeps the empty desktop prompt and moves focus out of it on narrow screens", async () => {
    media.matches = true;
    mockList.mockResolvedValueOnce({ ...logs, entries: [], count: 0 });
    await renderPage();
    const details = region("Log details");
    expect(details.hidden).toBe(false);
    expect(details.textContent).toContain("Select a log on the left");
    details.focus();
    resize(false);
    expect(details.hidden).toBe(true);
    expect(document.activeElement).toBe(region("Log list"));
    await click(button("Refresh"));
    expect(details.hidden).toBe(true);
  });

  it("shows a localized Back control and leaves the search field focused on resize", async () => {
    await i18n.changeLanguage("zh-CN");
    await renderPage();
    await click(button("Newest event"));
    expect(document.activeElement).toBe(button("返回日志列表"));
    const search = container.querySelector<HTMLInputElement>("input:not([type])");
    if (!search) throw new Error("Missing search input");
    act(() => search.focus());
    resize(true);
    resize(false);
    expect(region("日志列表").hidden).toBe(false);
    expect(document.activeElement).toBe(search);
  });

  it("keeps both panes on desktop and respects focus when crossing lg", async () => {
    media.matches = true;
    await renderPage();
    const list = region("Log list");
    const details = region("Log details");
    expect(list.hidden).toBe(false);
    expect(details.hidden).toBe(false);
    expect(details.querySelector("h2")?.textContent).toBe("Newest event");
    expect(container.textContent).not.toContain("Back to log list");

    const row = button("Earlier event");
    await click(row);
    expect(document.activeElement).toBe(row);
    expect(details.querySelector("h2")?.textContent).toBe("Earlier event");
    resize(false);
    expect(details.hidden).toBe(true);
    expect(document.activeElement).toBe(row);
    resize(true);
    const copy = button("Copy JSON");
    copy.focus();
    resize(false);
    expect(list.hidden).toBe(true);
    expect(details.hidden).toBe(false);
    expect(document.activeElement).toBe(copy);

    button("Back to log list").focus();
    resize(true);
    expect(document.activeElement).toBe(details);
    expect(list.hidden).toBe(false);
    expect(details.hidden).toBe(false);
  });
});
