// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it } from "vitest";
import { i18n } from "@/i18n";
import type { SessionMetrics } from "@/types/runtime";
import { BudgetLabel, SessionMonitor } from "./session-usage-panel-monitor";

const current = {
  provider: "demo", generation: 2, unknown: false, pending: 0, uncertain: 0,
  calls: { used: 90, limit: 95, remaining: 5, until_handoff: 0 },
  requirements: { status: "unmet", passed: 0, checks: [
    { name: "user_interactions", minimum: 2, actual: 1, missing: 1, status: "unmet" },
    { name: "paired_tool_calls", minimum: 1, actual: 0, missing: 0, status: "unknown" },
  ] },
  cache_read: 90, reported_input: 1000, successes: 3, cache_reports: 2,
};
const metrics = {
  current, revision: 9, window_id: 3,
  requests: [
    { provider: "demo", generation: 1, id: 1, status: "completed", transport: "old-generation" },
    { provider: "other", generation: 2, id: 2, status: "completed", transport: "other-provider" },
    { provider: "demo", generation: 2, id: 3, status: "completed", cached: 0, transport: "HTTP" },
    { provider: "demo", generation: 2, id: 4, status: "completed", cached: null, transport: "WS" },
  ],
} as unknown as SessionMetrics;

function render(value: SessionMetrics) {
  const container = document.createElement("div");
  container.innerHTML = renderToStaticMarkup(<SessionMonitor metrics={value} expanded />);
  return container.textContent ?? "";
}

describe("upstream session monitor", () => {
  afterEach(async () => { await i18n.changeLanguage("zh-CN"); });
  it.each(["zh-CN", "en-US"])("keeps missing evidence distinct from zero in %s", async (locale) => {
    await i18n.changeLanguage(locale);
    const text = render(metrics);
    expect(text).toContain("9.0%");
    expect(text).toContain("2/3");
    expect(text).toContain("90/95");
    expect(text).toContain("1/2");
    expect(text).not.toContain("0/1");
    expect(text).toContain(locale === "en-US" ? "Awaiting pairing —" : "待配对 —");
    expect(text).toContain(locale === "en-US" ? "Cache read 0" : "缓存读取 0");
    expect(text).toContain(locale === "en-US" ? "Cache read —" : "缓存读取 —");
    expect(text).not.toMatch(/old-generation|other-provider|monitor\.|undefined|NaN/);
    expect(render({ ...metrics, current: { ...metrics.current, unknown: true } })).not.toContain("90/95");
  });
  it.each(["zh-CN", "en-US"])("distinguishes missing, zero and uncertain image sizes in %s", async (locale) => {
    await i18n.changeLanguage(locale);
    const en = locale === "en-US";
    const input = { ...metrics, window: { known: true, users: 1, assistants: 0 }, message_bytes: 4 };
    const label = en ? "Image attachments" : "图片附件";
    expect(render(input)).toContain(`${label} —`);
    expect(render({ ...input, attachments: { count: 0, known_bytes: 0, unknown: 0 } })).toContain(`${label} 0`);
    const unknown = render({ ...input, attachments: { count: 2, known_bytes: 0, unknown: 2 } });
    expect(unknown).toContain(en ? "Image attachments 2 · Size unknown" : "图片附件 2 · 大小未知");
    expect(unknown).not.toContain("0 B");
    const known = render({ ...input, attachments: { count: 2, known_bytes: 6, unknown: 0 } });
    expect(known).toContain(en ? "Image attachments 2 · 6 B total" : "图片附件 2 · 共 6 B");
    const mixed = { ...input, attachments: { count: 4, known_bytes: 6, unknown: 2 } };
    const summary = en ? "Image attachments 4 · 6 B known · 2 of unknown size" : "图片附件 4 · 已知 6 B · 2 张大小未知";
    expect(render(mixed)).toContain(en ? "Message text 4 B" : "消息正文 4 B");
    expect(render(mixed)).toContain(summary);
    expect(renderToStaticMarkup(<SessionMonitor metrics={mixed} />)).toContain(summary);
  });
  it.each(["zh-CN", "en-US"])("locates the largest text in the last measured input in %s", async (locale) => {
    await i18n.changeLanguage(locale);
    const en = locale === "en-US";
    const largest = [6, 3, 0, 2, 1, 4].map((index, i) => ({
      role: i ? "user" : "tool", bytes: [12345, 50, 50, 4, 0, 0][i], index,
    }));
    const input = { ...metrics, largest, input_request_id: 3, window: { known: true, users: 2, assistants: 3 } };
    const host = document.createElement("div");
    host.innerHTML = renderToStaticMarkup(<SessionMonitor metrics={input} expanded />);
    const list = host.querySelector("ol")!;
    expect(list.children).toHaveLength(5);
    expect(list.firstElementChild?.textContent).toContain(en ? "12345 B" : "12345 字节");
    expect([...list.children].map(item => item.textContent?.match(/#\d+/)?.[0])).toEqual(["#7", "#4", "#1", "#3", "#2"]);
    expect(host.textContent).toContain(en ? "Input #3" : "输入请求 #3");
    expect(render({ ...input, largest: null })).not.toContain("Top 5");
    expect(render({ ...input, window: { ...input.window, known: false } })).not.toContain("Top 5");
    expect(render({ ...input, input_request_id: undefined })).not.toMatch(/undefined|#0\b|NaN/);
  });
  it.each(["zh-CN", "en-US"])("links failures, retries and receipts without inferring recovery in %s", async (locale) => {
    await i18n.changeLanguage(locale);
    const en = locale === "en-US";
    const [a, b] = metrics.requests!.slice(-2);
    const text = render({ ...metrics, requests: [
      { ...a, turn_ref: 3, status: "no_output", issue: { kind: "http", code: 429 } },
      { ...b, turn_ref: 3, retry: true, retry_of: 3, status: "uncertain", issue: { kind: "ws_close", code: 1009 } },
    ] });
    expect(text).toContain("HTTP 429");
    expect(text).toContain(en ? "WS closed 1009" : "WS 关闭 1009");
    expect(text).toContain(en ? "Retry of #3" : "重发自 #3");
    expect(text).toContain(en ? "Turn #3" : "轮次 #3");
    expect(text).toContain(en ? "Sends on this page: 2" : "本页 2 次发送");
    expect(text).toContain(en ? "No output 1 · Uncertain 1" : "无输出 1 · 不确定 1");
    expect(text).not.toMatch(/monitor\.|undefined|NaN/);
  });
  it.each(["zh-CN", "en-US"])("shows retained turn evidence even when the first send is on another page in %s", async (locale) => {
    await i18n.changeLanguage(locale);
    const en = locale === "en-US";
    const base = metrics.requests!.at(-1)!;
    const text = render({
      ...metrics,
      requests: Array.from({ length: 11 }, (_, index) => ({
        ...base, id: index + 1, turn_ref: 1, status: index ? "completed" : "no_output",
      })),
      recent_turns: { 1: {
        sends: 11, no_output: 1, uncertain: 0, tool_failures: 2, retries: 1, completed_retries: 1,
        issues: 1, last_issue_id: 1, last_issue: { kind: "http", code: 429 },
      } },
    });
    expect(text).toContain(en ? "Recent sends: 11 · Sends on this page: 10" : "近期 11 次发送 · 本页 10 次发送");
    expect(text).toContain(en ? "No output 1 · Uncertain 0 · Tool failures 2" : "无输出 1 · 不确定 0 · 工具失败 2");
    expect(text).toContain(en ? "Retries completed 1/1" : "重发完成 1/1");
    expect(text).toContain(en ? "Latest #1 · HTTP 429" : "最近一次 #1 · HTTP 429");
    expect(text).not.toMatch(/monitor\.|undefined|NaN|recovered|已恢复/i);
  });
  it("shows the same requirement on root and child rows regardless of cost rollup", () => {
    const budget = { revision: 2, generation: 1, requirements: "unmet" as const, missing_pairs: true, partial: false };
    const markup = renderToStaticMarkup(<BudgetLabel budget={budget} />);
    expect(markup).toContain("未达标");
    expect(markup).toContain("配对数不足");
  });
});
