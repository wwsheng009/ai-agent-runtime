import { afterEach, describe, expect, it, vi } from "vitest";

import {
  getAnalyticsOverview,
  getAnalyticsRuntimeSnapshot,
  getAnalyticsSubagents,
  getAnalyticsSummary,
  listAnalyticsErrors,
} from "./analytics";

const usage = { attached: true, degraded: true, ingested_total: 42 };
const efficiency = {
  captured_at: "2026-09-19T00:00:00Z",
  artifact_flow: { archives: { total: 7 } },
};

function statusResponse(runtime: unknown) {
  return new Response(JSON.stringify({ runtime }));
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("getAnalyticsRuntimeSnapshot", () => {
  it("projects both blocks from one status GET and reads a fresh snapshot on refresh", async () => {
    const fetchMock = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(statusResponse({ usage_analytics: usage, tool_efficiency: efficiency }))
      .mockResolvedValueOnce(statusResponse({ usage_analytics: { attached: false } }));
    vi.stubGlobal("fetch", fetchMock);
    const snapshot = await getAnalyticsRuntimeSnapshot({ signal: new AbortController().signal });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock.mock.calls[0][0]).toMatch(/\/api\/runtime\/status$/);
    expect(snapshot.health).toEqual({ ...usage, db_path: "", last_ingest_at: null, conflict_total: 0 });
    expect(snapshot.toolEfficiency).toMatchObject(efficiency);

    const refreshed = await getAnalyticsRuntimeSnapshot({ signal: new AbortController().signal });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(refreshed.health?.attached).toBe(false);
    expect(refreshed.toolEfficiency).toBeNull();
  });

  it("degrades malformed blocks independently", async () => {
    const fetchMock = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(statusResponse({ usage_analytics: { attached: 1 }, tool_efficiency: efficiency }))
      .mockResolvedValueOnce(statusResponse({ usage_analytics: usage, tool_efficiency: { captured_at: "missing-flow" } }));
    vi.stubGlobal("fetch", fetchMock);
    const first = await getAnalyticsRuntimeSnapshot();
    expect(first.health).toBeNull();
    expect(first.toolEfficiency).toMatchObject(efficiency);
    const second = await getAnalyticsRuntimeSnapshot();
    expect(second.health).toMatchObject(usage);
    expect(second.toolEfficiency).toBeNull();
  });

  it("does not fabricate health or counts on missing data, 403 or network failure", async () => {
    const fetchMock = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(statusResponse(null))
      .mockResolvedValueOnce(new Response("{}", { status: 403 }))
      .mockRejectedValueOnce(new Error("offline"));
    vi.stubGlobal("fetch", fetchMock);
    for (let attempt = 0; attempt < 3; attempt++) {
      await expect(getAnalyticsRuntimeSnapshot()).resolves.toEqual({ health: null, toolEfficiency: null });
    }
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });
});

describe("overview request ownership", () => {
  it.each([
    ["overview", getAnalyticsOverview],
    ["summary", getAnalyticsSummary],
    ["errors", listAnalyticsErrors],
    ["subagents", getAnalyticsSubagents],
    ["status", getAnalyticsRuntimeSnapshot],
  ] as const)("isolates overlapping %s GETs even when only the token changes", async (_, request) => {
    const fetchMock = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(statusResponse({}))
      .mockResolvedValueOnce(statusResponse({}));
    vi.stubGlobal("fetch", fetchMock);
    const first = new AbortController();
    const second = new AbortController();
    const previous = request({ signal: first.signal });
    const current = request({ signal: second.signal, adminToken: "synthetic" });
    first.abort();
    await Promise.all([previous, current]);

    expect(fetchMock).toHaveBeenCalledTimes(2);
    const [[url, oldInit], [nextUrl, nextInit]] = fetchMock.mock.calls;
    expect(nextUrl).toBe(url);
    expect(new Headers(oldInit?.headers).has("Authorization")).toBe(false);
    expect(new Headers(nextInit?.headers).has("Authorization")).toBe(true);
    expect(oldInit?.signal?.aborted).toBe(true);
    expect(nextInit?.signal?.aborted).toBe(false);
  });

  it("keeps the 30s deadline separate from cancellation of the whole overview", async () => {
    const deadline = new AbortController();
    const timeout = vi.spyOn(AbortSignal, "timeout").mockReturnValue(deadline.signal);
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValueOnce(statusResponse({}));
    vi.stubGlobal("fetch", fetchMock);
    const request = new AbortController();
    const pending = getAnalyticsOverview({ signal: request.signal });
    expect(timeout).toHaveBeenCalledWith(30_000);
    deadline.abort();
    expect(fetchMock.mock.calls[0][1]?.signal?.aborted).toBe(true);
    expect(request.signal.aborted).toBe(false);
    await pending;
  });
});
