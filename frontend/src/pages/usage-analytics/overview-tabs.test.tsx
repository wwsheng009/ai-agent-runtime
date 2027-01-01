// @vitest-environment jsdom

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const { overviewMock, summaryMock, errorsMock, snapshotMock, subagentsMock } = vi.hoisted(() => ({
  overviewMock: vi.fn(),
  summaryMock: vi.fn(),
  errorsMock: vi.fn(),
  snapshotMock: vi.fn(),
  subagentsMock: vi.fn(),
}));
vi.mock("@/lib/runtime-api", () => ({ getAnalyticsOverview: overviewMock, getAnalyticsSummary: summaryMock }));
vi.mock("@/api/runtime/analytics", () => ({
  getAnalyticsSubagents: subagentsMock,
  listAnalyticsErrors: errorsMock,
  getAnalyticsRuntimeSnapshot: snapshotMock,
}));
vi.mock("@/pages/usage-analytics-charts", () => ({
  UsageAnalyticsCharts: ({ failurePatterns }: { failurePatterns: { failure_category: string }[] }) => (
    <div data-testid="overview-chart">{failurePatterns.map((pattern) => pattern.failure_category).join(",")}</div>
  ),
}));
vi.mock("./provider-model-analysis", () => ({
  ProviderModelAnalysis: ({ onSelectProvider, providerGroups, modelGroups }: {
    onSelectProvider: (value: string) => void;
    providerGroups: { key: string }[];
    modelGroups: { key: string }[];
  }) => (
    <button data-testid="model-chart" onClick={() => onSelectProvider("selected-provider")}>
      select provider {providerGroups[0]?.key} / {modelGroups[0]?.key}
    </button>
  ),
}));
vi.mock("./quota", () => ({ UsageQuotaPanel: () => <div data-testid="quota-panel" /> }));
vi.mock("./request-analysis", () => ({ RequestAnalysisPanel: () => <div data-testid="request-analysis-panel" /> }));
vi.mock("./routing-observability-panel", () => ({ RoutingObservabilityPanel: () => <div data-testid="routing-panel" /> }));
vi.mock("./lsp-observability-panel", () => ({ LspObservabilityPanel: () => <div data-testid="lsp-panel" /> }));

import { UsageOverview } from "./overview";
import { AnalyticsHeader } from "./primitives";
import { emptyCoverage, emptyDimensions, emptyTotals } from "./defaults";
import { overviewViews, resetOverviewFilters, resolveOverviewView, selectOverviewView } from "./overview-navigation";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function overviewResult(total: number) {
  return {
    sessions: { sessions: [], totals: emptyTotals, coverage: emptyCoverage, total, scanned: total },
    summary: { groups: [], totals: emptyTotals, coverage: emptyCoverage },
    dimensions: emptyDimensions,
  };
}

function LocationProbe() {
  const location = useLocation();
  const navigate = useNavigate();
  return <><output data-testid="location">{location.search}</output><button data-testid="back" onClick={() => navigate(-1)}>back</button></>;
}

describe("usage overview categories", () => {
  let container: HTMLDivElement;
  let root: Root;
  const originalScrollIntoView = Element.prototype.scrollIntoView;

  beforeEach(() => {
    (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;
    vi.useFakeTimers();
    vi.clearAllMocks();
    window.localStorage.clear();
    overviewMock.mockResolvedValue(overviewResult(120));
    summaryMock.mockResolvedValue({ groups: [] });
    errorsMock.mockResolvedValue({ patterns: [] });
    subagentsMock.mockResolvedValue({ summary: null });
    snapshotMock.mockResolvedValue({ health: null, toolEfficiency: null });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    Element.prototype.scrollIntoView = vi.fn();
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    Element.prototype.scrollIntoView = originalScrollIntoView;
    vi.unstubAllGlobals();
    vi.useRealTimers();
    delete (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT;
  });

  async function mount(entry = "/usage") {
    await act(async () => {
      root.render(<MemoryRouter initialEntries={[entry]}><LocationProbe /><Routes><Route path="/usage" element={<UsageOverview />} /></Routes></MemoryRouter>);
    });
    await act(async () => { await vi.advanceTimersByTimeAsync(300); });
  }

  async function click(element: Element | null) {
    expect(element).not.toBeNull();
    await act(async () => { element?.dispatchEvent(new MouseEvent("click", { bubbles: true })); });
  }

  async function changeInput(value: string, type = "text") {
    const input = container.querySelector<HTMLInputElement>(`form input[type="${type}"]`);
    expect(input).not.toBeNull();
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(input, value);
      input?.dispatchEvent(new Event("input", { bubbles: true }));
    });
  }

  const refresh = () => container.querySelector<HTMLButtonElement>('button[aria-label="刷新"]')!;
  const patterns = () => container.querySelector('[data-testid="overview-chart"]')?.textContent;

  const params = () => new URLSearchParams(container.querySelector('[data-testid="location"]')?.textContent ?? "");
  const selected = () => container.querySelector('[role="tab"][aria-selected="true"]')?.id;

  it("keeps the shared filters outside all tabs and renders only the selected category", async () => {
    await mount();
    const form = container.querySelector('form[aria-label="分析范围与筛选"]');
    expect(form).not.toBeNull();
    expect(form?.closest('[role="tabpanel"]')).toBeNull();
    expect(container.querySelectorAll('[role="tab"]')).toHaveLength(8);
    expect(container.querySelector('[data-testid="overview-chart"]')).not.toBeNull();
    expect(container.querySelector('[data-testid="quota-panel"]')).toBeNull();
    expect(container.querySelector('[data-testid="routing-panel"]')).toBeNull();
    expect(container.querySelector("#usage-sessions-title")).toBeNull();

    for (const view of overviewViews) {
      await click(container.querySelector(`#usage-view-${view}-tab`));
      expect(container.querySelector("form")).toBe(form);
      expect(container.querySelectorAll('[role="tabpanel"]')).toHaveLength(1);
      const panel = container.querySelector('[role="tabpanel"]');
      expect(panel?.id).toBe(`usage-view-${view}-panel`);
      expect(panel?.getAttribute("aria-labelledby")).toBe(`usage-view-${view}-tab`);
      expect(container.querySelectorAll('[role="tab"][tabindex="0"]')).toHaveLength(1);
      expect(Boolean(container.querySelector('[data-testid="overview-chart"]'))).toBe(view === "overview");
      expect(Boolean(container.querySelector('[data-testid="request-analysis-panel"]'))).toBe(view === "requests");
      expect(Boolean(container.querySelector('[data-testid="model-chart"]'))).toBe(view === "models");
      expect(Boolean(container.querySelector("#usage-sessions-title"))).toBe(view === "sessions");
      expect(Boolean(container.querySelector('[data-testid="quota-panel"]'))).toBe(view === "quota");
      expect(Boolean(container.querySelector('[data-testid="routing-panel"]'))).toBe(view === "routing");
      expect(Boolean(container.querySelector('[data-testid="lsp-panel"]'))).toBe(view === "lsp");
    }
    expect(container.querySelector('[role="status"]')?.textContent).toContain("暂时无法读取工件流快照");
    // 分类变化不应成为主分析请求的依赖。
    expect(overviewMock).toHaveBeenCalledTimes(1);
    expect(summaryMock).toHaveBeenCalledTimes(2);
    expect(snapshotMock).toHaveBeenCalledTimes(1);
    expect(subagentsMock).toHaveBeenCalledTimes(1);
    expect(errorsMock).toHaveBeenCalledTimes(1);
  });

  it("scopes the monitor filter to sessions and resets pagination on change", async () => {
    await mount("/usage?view=sessions&monitor=missing_pairs&offset=50");
    expect(overviewMock).toHaveBeenLastCalledWith(expect.objectContaining({ monitor: "missing_pairs", offset: 50 }));
    const select = container.querySelector('button[aria-label="上游会话"]');
    expect(select?.textContent).toContain("配对数不足");
    await click(select);
    const options = [...document.querySelectorAll('[role="option"]')];
    await click(options.find((item) => item.textContent?.includes("接近或已达上限")) ?? null);
    await act(async () => { await vi.advanceTimersByTimeAsync(300); });
    expect(params().get("monitor")).toBe("near_limit");
    expect(overviewMock).toHaveBeenLastCalledWith(expect.objectContaining({ monitor: "near_limit", offset: 0 }));
    expect(summaryMock).not.toHaveBeenCalled();
  });

  it("keeps every filter accessible in the compact grid, including grouped dates and the password field", async () => {
    await mount("/usage?view=models&q=needle&from=2026-09-01&to=2026-09-30&group_by=provider");
    const form = container.querySelector("form");
    expect(form?.querySelectorAll('input, button[aria-haspopup="listbox"]')).toHaveLength(10);
    const range = form?.querySelector('[role="group"][aria-label="日期范围"]');
    const dates = range?.querySelectorAll<HTMLInputElement>('input[type="date"]');
    expect(dates).toHaveLength(2);
    expect(dates?.[0]?.value).toBe("2026-09-01");
    expect(dates?.[1]?.value).toBe("2026-09-30");
    expect(dates?.[0]?.closest("label")?.textContent).toBe("开始日期");
    expect(dates?.[1]?.closest("label")?.textContent).toBe("结束日期");
    expect(form?.querySelector('button[aria-label="分组"]')?.textContent).toContain("Provider");
    const token = form?.querySelector('input[type="password"]');
    expect(token?.getAttribute("autocomplete")).toBe("off");
    expect(token?.closest("label")?.textContent).toContain("Admin token");
    expect(token?.closest("label")?.classList.contains("h-8")).toBe(true);
  });

  it("scopes the failure category distribution to the active filters and refetches when they change", async () => {
    await mount("/usage?q=needle&provider=openai&model=gpt-5.4&from=2026-09-01&to=2026-09-30&status=error&directory=E%3A%2Fproj&project=E%3A%2Fproj%2Fapp");
    expect(errorsMock).toHaveBeenCalledWith(expect.objectContaining({
      q: "needle",
      provider: "openai",
      model: "gpt-5.4",
      from: "2026-09-01",
      to: "2026-09-30",
      status: "error",
      directory: "E:/proj",
      project: "E:/proj/app",
      top: 10,
    }));

    // 改搜索词 → 失败分类分布必须按新筛选重取，而不是停留在首次快照。
    await changeInput("updated");
    await act(async () => { await vi.advanceTimersByTimeAsync(300); });
    expect(errorsMock).toHaveBeenLastCalledWith(expect.objectContaining({ q: "updated", provider: "openai", from: "2026-09-01" }));
  });

  it("ignores stale main successes, errors and finally while the latest filter is loading", async () => {
    const first = deferred<ReturnType<typeof overviewResult>>();
    const second = deferred<ReturnType<typeof overviewResult>>();
    const latest = deferred<ReturnType<typeof overviewResult>>();
    overviewMock.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise).mockReturnValueOnce(latest.promise);
    await mount();
    await changeInput("intermediate");
    await changeInput("latest");
    expect(overviewMock).toHaveBeenCalledTimes(3);

    await act(async () => { second.reject(new Error("stale failure")); });
    expect(container.querySelector('[role="alert"]')).toBeNull();
    expect(refresh().disabled).toBe(true);
    await act(async () => { first.resolve(overviewResult(91)); });
    expect(container.textContent).not.toContain("匹配 91");
    expect(summaryMock).not.toHaveBeenCalled();
    expect(refresh().disabled).toBe(true);

    await act(async () => { latest.resolve(overviewResult(37)); });
    expect(container.textContent).toContain("匹配 37");
    expect(summaryMock).toHaveBeenCalledTimes(2);
    expect(refresh().disabled).toBe(false);
  });

  it("keeps the latest main error until a main-only retry succeeds", async () => {
    const first = deferred<ReturnType<typeof overviewResult>>();
    overviewMock.mockReturnValueOnce(first.promise).mockRejectedValueOnce(new Error("database is locked"));
    await mount();
    await changeInput("new");
    await act(async () => { first.reject(new Error("obsolete")); });
    const alert = container.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain("分析查询超时");
    await click(alert?.querySelector("button") ?? null);
    expect(container.querySelector('[role="alert"]')).toBeNull();
    expect(container.textContent).toContain("匹配 120");
    expect(overviewMock).toHaveBeenCalledTimes(3);
    expect(errorsMock).toHaveBeenCalledTimes(1);
  });

  it("keeps refreshed provider and model distributions when older summaries settle late", async () => {
    const oldModel = deferred<{ groups: { key: string }[] }>();
    summaryMock.mockResolvedValueOnce({ groups: [{ key: "old-provider" }] }).mockReturnValueOnce(oldModel.promise)
      .mockResolvedValueOnce({ groups: [{ key: "new-provider" }] })
      .mockResolvedValueOnce({ groups: [{ key: "new-model" }] });
    await mount("/usage?view=models");
    await click(refresh());
    const chart = () => container.querySelector('[data-testid="model-chart"]')?.textContent;
    expect(chart()).toContain("new-provider / new-model");
    await act(async () => { oldModel.resolve({ groups: [{ key: "old-model" }] }); });
    expect(chart()).toContain("new-provider / new-model");
    expect(summaryMock).toHaveBeenCalledTimes(4);
  });

  it("invalidates pending classification immediately and cancels the debounce on manual refresh", async () => {
    const original = deferred<unknown>();
    const filtered = deferred<unknown>();
    errorsMock.mockReturnValueOnce(original.promise).mockReturnValueOnce(filtered.promise)
      .mockResolvedValueOnce({ patterns: [{ failure_category: "current" }] });
    await mount();
    await changeInput("one");
    await act(async () => { original.resolve({ patterns: [{ failure_category: "obsolete" }] }); });
    expect(patterns()).toBe("");
    await act(async () => { await vi.advanceTimersByTimeAsync(299); });
    expect(errorsMock).toHaveBeenCalledTimes(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(errorsMock).toHaveBeenCalledTimes(2);
    await changeInput("two");
    await click(refresh());
    expect(errorsMock).toHaveBeenCalledTimes(3);
    expect(patterns()).toBe("current");
    await act(async () => { filtered.reject(new Error("stale classification")); });
    await act(async () => { await vi.advanceTimersByTimeAsync(300); });
    expect(errorsMock).toHaveBeenCalledTimes(3);
    expect(patterns()).toBe("current");
    expect(container.querySelector('[role="alert"]')).toBeNull();
  });

  it.each(["input", "storage"])("clears visible sessions on credential change via %s even if the new read fails", async (source) => {
    const prior = overviewResult(1);
    const pending = deferred<unknown>();
    overviewMock.mockResolvedValueOnce({
      ...prior, sessions: { ...prior.sessions, sessions: [{ session_id: "private", title: "prior-only" }] },
    }).mockReturnValueOnce(pending.promise);
    await mount("/usage?view=sessions");
    expect(container.textContent).toContain("prior-only");
    if (source === "input") {
      await changeInput("next", "password");
    } else {
      const key = "runtime.logs.adminToken";
      window.localStorage.setItem(key, "next");
      await act(async () => { window.dispatchEvent(new StorageEvent("storage", { key })); });
    }
    expect(overviewMock).toHaveBeenLastCalledWith(expect.objectContaining({ adminToken: "next" }));
    expect(container.textContent).not.toContain("prior-only");
    await act(async () => { pending.reject(new Error("scope denied")); });
    expect(container.textContent).toContain("scope denied");
    expect(container.textContent).not.toContain("prior-only");
  });

  it("ignores old token errors and snapshots while the next observability request is pending", async () => {
    const oldSubagents = deferred<unknown>();
    const oldStatus = deferred<unknown>();
    const currentStatus = deferred<unknown>();
    subagentsMock.mockReturnValueOnce(oldSubagents.promise)
      .mockResolvedValueOnce({ summary: { failed: 2, succeeded: 6, failure_rate: 0.25 } });
    snapshotMock.mockReturnValueOnce(oldStatus.promise).mockReturnValueOnce(currentStatus.promise);
    await mount();
    await changeInput("synthetic", "password");
    expect(snapshotMock.mock.calls[0][0].signal.aborted).toBe(true);
    await act(async () => { await vi.advanceTimersByTimeAsync(300); });
    expect(snapshotMock).toHaveBeenCalledTimes(2);
    expect(subagentsMock).toHaveBeenLastCalledWith(expect.objectContaining({ limit: 200, adminToken: "synthetic" }));
    await act(async () => {
      oldSubagents.reject(new Error("old token error"));
      oldStatus.resolve({ health: { attached: false }, toolEfficiency: null });
    });
    expect(refresh().disabled).toBe(true);
    expect(container.querySelector('[role="alert"]')).toBeNull();
    expect(container.querySelector('[data-testid="usage-analytics-health-banner"]')).toBeNull();
    await click(container.querySelector("#usage-view-artifacts-tab"));
    expect(container.querySelector('[data-testid="artifact-flow-loading"]')).not.toBeNull();
    await act(async () => { currentStatus.resolve({ health: null, toolEfficiency: null }); });
    expect(refresh().disabled).toBe(false);
    expect(container.querySelector('[role="status"]')?.textContent).toContain("暂时无法读取工件流快照");
    await click(container.querySelector("#usage-view-overview-tab"));
    expect(container.textContent).toContain("失败 2 / 已知结果 8");
  });

  it("uses one status GET per token and keeps both panels on the latest snapshot", async () => {
    const { getAnalyticsRuntimeSnapshot } =
      await vi.importActual<typeof import("@/api/runtime/analytics")>("@/api/runtime/analytics");
    snapshotMock.mockImplementation(getAnalyticsRuntimeSnapshot);
    const oldStatus = deferred<Response>();
    const oldOverview = deferred<ReturnType<typeof overviewResult>>();
    overviewMock.mockReturnValueOnce(oldOverview.promise);
    const fetchMock = vi.fn<typeof fetch>().mockReturnValueOnce(oldStatus.promise)
      .mockResolvedValueOnce(new Response(JSON.stringify({
        runtime: {
          usage_analytics: { attached: false, db_path: "current-db" },
          tool_efficiency: {
            captured_at: "2026-09-19T00:00:00Z",
            artifact_flow: { archives: { total: 17 } },
          },
        },
      })));
    vi.stubGlobal("fetch", fetchMock);
    await mount();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    await changeInput("synthetic", "password");
    await act(async () => { await vi.advanceTimersByTimeAsync(300); });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(fetchMock.mock.calls[1][0]).toMatch(/\/api\/runtime\/status$/);
    expect(container.textContent).toContain("current-db");

    // The transport can still resolve after cancellation.
    await act(async () => {
      oldStatus.resolve(new Response(JSON.stringify({ runtime: {} })));
      oldOverview.resolve(overviewResult(91));
    });
    expect(container.textContent).toContain("current-db");
    expect(container.textContent).toContain("匹配 120");
    expect(summaryMock).toHaveBeenCalledTimes(2);
    await click(container.querySelector("#usage-view-artifacts-tab"));
    expect(container.querySelector('[data-testid="artifact-flow-archives"]')?.textContent).toContain("17");
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("recovers classification independently while keeping subagent errors and available status blocks", async () => {
    subagentsMock.mockRejectedValueOnce(new Error("subagents unavailable"));
    errorsMock.mockRejectedValueOnce(new Error("classification unavailable"))
      .mockResolvedValueOnce({ patterns: [{ failure_category: "recovered" }] });
    snapshotMock.mockResolvedValueOnce({ health: { attached: false }, toolEfficiency: null });
    await mount();
    expect(container.textContent).toContain("classification unavailable");
    expect(container.textContent).toContain("subagents unavailable");
    expect(container.querySelector('[data-testid="usage-analytics-health-banner"]')).not.toBeNull();
    await changeInput("next");
    await act(async () => { await vi.advanceTimersByTimeAsync(300); });
    expect(patterns()).toBe("recovered");
    expect(container.textContent).not.toContain("classification unavailable");
    expect(container.textContent).toContain("subagents unavailable");
    expect(snapshotMock).toHaveBeenCalledTimes(1);
    expect(subagentsMock).toHaveBeenCalledTimes(1);

    snapshotMock.mockRejectedValueOnce(new Error("optional status unavailable"));
    subagentsMock.mockResolvedValueOnce({ summary: { failed: 1, succeeded: 3, failure_rate: 0.25 } });
    await click(refresh());
    expect(snapshotMock).toHaveBeenCalledTimes(2);
    expect(container.querySelector('[data-testid="usage-analytics-health-banner"]')).toBeNull();
    expect(container.querySelector('[role="alert"]')).toBeNull();
    expect(container.textContent).toContain("失败 1 / 已知结果 4");
    expect(refresh().disabled).toBe(false);
  });

  it("aborts all scopes on unmount and never starts summaries for a late overview", async () => {
    const pending = deferred<ReturnType<typeof overviewResult>>();
    overviewMock.mockReturnValueOnce(pending.promise);
    await mount();
    await act(async () => { root.render(null); });
    for (const request of [overviewMock, subagentsMock, snapshotMock, errorsMock]) {
      expect(request.mock.calls[0][0].signal.aborted).toBe(true);
    }
    await act(async () => { pending.resolve(overviewResult(100)); });
    expect(summaryMock).not.toHaveBeenCalled();
  });

  it("preserves filters and pagination across tabs and resets filters without changing the category", async () => {
    await mount("/usage?view=sessions&q=needle&provider=openai&from=2026-09-01&offset=50");
    expect(selected()).toBe("usage-view-sessions-tab");
    const search = container.querySelector<HTMLInputElement>('form input[type="text"]');
    expect(search?.value).toBe("needle");
    await click(container.querySelector("#usage-view-models-tab"));
    expect(params().get("provider")).toBe("openai");
    expect(params().get("from")).toBe("2026-09-01");
    expect(params().get("offset")).toBe("50");
    expect(search?.value).toBe("needle");
    expect(overviewMock).toHaveBeenCalledTimes(1);

    const reset = Array.from(container.querySelectorAll("form button")).find((button) => button.textContent?.includes("重置筛选"));
    await click(reset ?? null);
    expect(params().toString()).toBe("view=models");
    expect(search?.value).toBe("");
    expect(selected()).toBe("usage-view-models-tab");
    expect(overviewMock).toHaveBeenLastCalledWith(expect.objectContaining({ provider: undefined, q: undefined, from: undefined, offset: 0 }));

    await click(container.querySelector('[data-testid="model-chart"]'));
    expect(params().get("view")).toBe("models");
    expect(params().get("provider")).toBe("selected-provider");
    expect(overviewMock).toHaveBeenLastCalledWith(expect.objectContaining({ provider: "selected-provider" }));
  });

  it("restores the selected category from browser history without discarding the search scope", async () => {
    await mount("/usage?q=kept&offset=50");
    await click(container.querySelector("#usage-view-models-tab"));
    await click(container.querySelector("#usage-view-sessions-tab"));
    await click(container.querySelector('[data-testid="back"]'));
    expect(selected()).toBe("usage-view-models-tab");
    expect(params().get("q")).toBe("kept");
    expect(params().get("offset")).toBe("50");
    expect(overviewMock).toHaveBeenCalledTimes(1);
  });

  it("supports arrow keys, Home and End with a single focusable selected tab", async () => {
    await mount();
    const transitions = [
      ["ArrowRight", "requests"],
      ["ArrowLeft", "overview"],
      ["End", "artifacts"],
      ["Home", "overview"],
    ];
    for (const [key, view] of transitions) {
      const active = container.querySelector<HTMLButtonElement>('[role="tab"][aria-selected="true"]');
      await act(async () => {
        active?.focus();
        active?.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
      });
      expect(selected()).toBe(`usage-view-${view}-tab`);
      expect(document.activeElement?.id).toBe(`usage-view-${view}-tab`);
    }
    expect(overviewMock).toHaveBeenCalledTimes(1);
  });

  it("falls back safely for an unknown view and ignores session-detail tab values", async () => {
    await mount("/usage?view=unknown&tab=routing&model=test-model");
    expect(selected()).toBe("usage-view-overview-tab");
    expect(container.querySelector('[data-testid="routing-panel"]')).toBeNull();
    expect(overviewMock).toHaveBeenCalledWith(expect.objectContaining({ model: "test-model" }));
  });

  it.each([
    "/usage/sessions/test?tab=routing&provider=openai&offset=50",
    "/usage/sessions/test?view=sessions&tab=diagnostics&error_category=timeout&provider=openai&offset=50",
  ])("returns to the session-list category without leaking detail-tab filters: %s", async (entry) => {
    await act(async () => {
      root.render(
        <MemoryRouter initialEntries={[entry]}>
          <Routes><Route path="/usage/sessions/:sessionId" element={<AnalyticsHeader onRefresh={vi.fn()} refreshing={false} />} /></Routes>
        </MemoryRouter>,
      );
    });
    const href = container.querySelector('[aria-label="返回会话列表"]')?.getAttribute("href");
    const target = new URL(href ?? "", "http://localhost");
    expect(target.pathname).toBe("/usage");
    expect(target.searchParams.get("view")).toBe("sessions");
    expect(target.searchParams.get("provider")).toBe("openai");
    expect(target.searchParams.get("offset")).toBe("50");
    expect(target.searchParams.has("tab")).toBe(false);
    expect(target.searchParams.has("error_category")).toBe(false);
  });

  it("keeps URL transformations immutable and resets only the category-independent state", () => {
    const original = new URLSearchParams("q=kept&offset=50&view=sessions");
    expect(selectOverviewView(original, "models").get("offset")).toBe("50");
    expect(original.get("view")).toBe("sessions");
    expect(selectOverviewView(original, "overview").has("view")).toBe(false);
    expect(resetOverviewFilters(original).toString()).toBe("view=sessions");
    expect(resolveOverviewView(null)).toBe("overview");
    expect(resolveOverviewView("invalid")).toBe("overview");
  });
});
