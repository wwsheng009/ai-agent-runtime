// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { i18n } from "@/i18n";
import type { MonitorHistory, SessionMetrics } from "@/types/runtime";
import { SessionMonitor } from "./session-usage-panel-monitor";

const thread = { provider: "demo", generation: 2 };
const ledger = { archive_id: "book", revision: 23 };
const metrics = { ...ledger, current: thread } as SessionMetrics;
function page(id: number, extra: Partial<MonitorHistory> = {}) {
  const row = { ...thread, window_id: 0 };
  const data: MonitorHistory = {
    ...ledger, ...thread, pending: 1, archived: 3, expected: 5, archived_tools: 1, expected_tools: 2,
    partial_reasons: ["attempt_gap", "receipt_gap"], retention_since: 1700000000000,
    windows: [{ window_id: 0, attempts: 3, tools: 1, payload_bytes: 75,
      eligible: 3, cache_reports: 2, reported_input: 1000, cache_read: 90 }],
    requests: [{ ...row, id, transport: `archived-${id}`, status: "completed", sent_at: 1700000000000,
      duration_ms: 23, bytes: 42, full_bytes: 84, input: 0, output: 0, retry: false, compact: false }],
    tools: [{ ...thread, request_id: id, name: `tool-${id}`, bytes: 18, failed: false, duration_ms: 3 }],
    ...extra,
  };
  return new Response(JSON.stringify(data));
}

describe("session monitor archive", () => {
  let root: Root;
  let host: HTMLDivElement;
  const load = vi.fn<typeof fetch>();
  const last = () => new URL(String(load.mock.calls.at(-1)![0]), window.location.origin);
  const button = (label: string) => [...host.querySelectorAll("button")].find(b => b.textContent === label)!;
  const click = (label: string) => act(async () => { button(label).click(); });

  beforeEach(async () => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    vi.stubGlobal("fetch", load.mockReset());
    await i18n.changeLanguage("zh-CN");
    host = document.createElement("div");
    root = createRoot(host);
    await act(async () => { root.render(<SessionMonitor metrics={metrics} sessionId="s1" expanded />); });
  });

  afterEach(() => {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  });

  it("loads on demand, preserves thread coverage, and resets the cursor for window zero", async () => {
    expect(load).not.toHaveBeenCalled();
    load.mockResolvedValueOnce(page(12, { next_before: 12 })).mockResolvedValueOnce(page(6))
      .mockResolvedValueOnce(page(12, { next_before: 12 })).mockResolvedValueOnce(page(6))
      .mockResolvedValueOnce(page(10)).mockResolvedValueOnce(page(12));
    await click("归档与窗口趋势");
    expect(last().pathname).toMatch(/\/sessions\/s1\/monitor-history$/);
    expect(Object.fromEntries(last().searchParams)).toEqual({ provider: "demo", generation: "2", archive_id: "book", limit: "10" });
    expect(host.textContent).toContain("发送 3/5");
    expect(host.textContent).toContain("工具回执 1/2");
    expect(host.textContent).toContain("部分已结算发送尚未归档或已清理");
    expect(host.textContent).toContain("不能据此判定结果丢失");
    expect(host.textContent).toContain("归档保留起点");
    expect(host.textContent).toContain("9.0% · 上报覆盖 2/3");
    expect(host.textContent).toContain("18 字节");
    expect(button("上一页").disabled).toBe(true);
    await click("下一页");
    expect(last().searchParams.get("before")).toBe("12");
    expect(button("下一页").disabled).toBe(true);
    expect(host.textContent).toContain("tool-6");
    expect(host.textContent).not.toContain("archived-12");
    await click("上一页");
    expect(last().searchParams.has("before")).toBe(false);
    expect(host.textContent).toContain("archived-12");
    await click("下一页");
    await click("窗口 0 · 3 次发送");
    expect(last().searchParams.get("window_id")).toBe("0");
    expect(last().searchParams.has("before")).toBe(false);
    expect(button("窗口 0 · 3 次发送").getAttribute("aria-pressed")).toBe("true");
    await click("全部窗口");
    expect(last().searchParams.has("window_id")).toBe(false);
    expect(load).toHaveBeenCalledTimes(6);
  });

  it("keeps archived turn counts distinct from page counts and thread coverage", async () => {
    const totals = {
      sends: 3, no_output: 1, uncertain: 1, tool_failures: 0, retries: 1, completed_retries: 0,
      issues: 2, last_issue_id: 3, last_issue: { kind: "ws_close" as const, code: 1009 },
    };
    const archived = await page(5).json() as MonitorHistory;
    load.mockResolvedValueOnce(page(5, {
      requests: [{ ...archived.requests[0], turn_ref: 1 }], turns: { 1: totals },
    }));
    await click("归档与窗口趋势");
    expect(host.textContent).toContain("部分已结算发送尚未归档或已清理");
    expect(host.textContent).toContain("跨窗口归档 3 次发送 · 本页 1 次发送");
    expect(host.textContent).toContain("重发完成 0/1");
    expect(host.textContent).toContain("传输异常 2 · 最近一次 #3 · WS 关闭 1009");
    expect(load).toHaveBeenCalledTimes(1);
  });

  it("rejects stale or mismatched pages and retries failed reads without showing old data", async () => {
    load.mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValueOnce(page(1, { revision: 22 }))
      .mockResolvedValueOnce(page(2, { archive_id: "older" }))
      .mockResolvedValueOnce(page(3, { generation: 1 }))
      .mockResolvedValueOnce(page(4, { provider: "other" }))
      .mockResolvedValueOnce(page(5));
    await click("归档与窗口趋势");
    for (let i = 0; i < 5; i++) {
      expect(host.querySelector('[role="alert"]')?.textContent).toContain("未能读取归档");
      expect(host.textContent).not.toContain("archived-");
      await click("重试");
    }
    expect(host.textContent).toContain("archived-5");
    expect(host.querySelector('[role="alert"]')).toBeNull();
  });

  it("cancels an outstanding window filter and ignores its late response", async () => {
    let finish!: (value: Response) => void;
    load.mockResolvedValueOnce(page(5))
      .mockReturnValueOnce(new Promise(resolve => { finish = resolve; }))
      .mockResolvedValueOnce(page(7));
    await click("归档与窗口趋势");
    await click("窗口 0 · 3 次发送");
    expect(host.querySelector('[aria-busy="true"]')).not.toBeNull();
    expect(button("刷新").disabled).toBe(true);
    await click("全部窗口");
    expect(load.mock.calls[1][1]?.signal?.aborted).toBe(true);
    await act(async () => { finish(page(6)); });
    expect(host.textContent).toContain("archived-7");
    expect(host.textContent).not.toContain("archived-6");
  });
});
