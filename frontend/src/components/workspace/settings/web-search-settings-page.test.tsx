// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { i18n } from "@/i18n";
import { WebSearchSettingsPage } from "./web-search-settings-page";

it("tracks remaining changes, including fallback order, and resets to the saved response", async () => {
  const data = {
    providers: ["bing", "ddg", "other"], nativeMode: "off", defaultCount: 5,
    requestTimeoutMs: 2000, chainTimeoutMs: 6000, strictMultiQuery: false,
    adapters: ["bing", "ddg", "other", "spare"].map(id => ({ id, name: id, configured: true })),
  };
  vi.stubGlobal("fetch", vi.fn(async (_url, init?: RequestInit) => Response.json(
    init?.method === "PUT" ? { ...data, defaultCount: 6 } : data,
  )));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const dirty = vi.fn();
  const container = document.createElement("div");
  const root = createRoot(container);
  try {
    await act(async () => root.render(<WebSearchSettingsPage onDirtyChange={dirty} />));
    const form = container.querySelector("form")!;
    function select(name: string, value: string) {
      const control = form.elements.namedItem(name) as HTMLSelectElement;
      act(() => {
        control.value = value;
        control.dispatchEvent(new Event("change", { bubbles: true }));
      });
    }
    expect(dirty).toHaveBeenLastCalledWith(false);
    select("primary", "spare");
    expect(dirty).toHaveBeenLastCalledWith(true);
    select("primary", "bing");
    expect(dirty).toHaveBeenLastCalledWith(false);
    const strict = form.elements.namedItem("strictMultiQuery") as HTMLInputElement;
    act(() => strict.click());
    select("nativeMode", "prefer");
    act(() => strict.click());
    expect(dirty).toHaveBeenLastCalledWith(true);
    select("nativeMode", "off");
    expect(dirty).toHaveBeenLastCalledWith(false);

    const [ddg, other] = form.querySelectorAll<HTMLInputElement>('input[type="checkbox"]:not([name])');
    act(() => ddg.click());
    act(() => ddg.click());
    expect(dirty).toHaveBeenLastCalledWith(true);
    act(() => other.click());
    act(() => other.click());
    expect(dirty).toHaveBeenLastCalledWith(false);

    (form.elements.namedItem("defaultCount") as HTMLInputElement).value = "7";
    await act(async () => form.requestSubmit());
    expect((form.elements.namedItem("defaultCount") as HTMLInputElement).value).toBe("6");
    expect(dirty).toHaveBeenLastCalledWith(false);
  } finally {
    await act(async () => root.unmount());
    vi.unstubAllGlobals();
  }
});

it("switches adapters without carrying a secret and saves only the chosen settings", async () => {
  const baseURL = "https://api.deepseek.com/v1";
  const data = {
    providers: ["bing", "duckduckgo"], nativeMode: "off", defaultCount: 5, requestTimeoutMs: 30000,
    chainTimeoutMs: 60000, strictMultiQuery: false,
    adapters: [
      { id: "bing", name: "Bing", configured: true },
      { id: "duckduckgo", name: "DuckDuckGo", configured: true },
      { id: "deepseek", name: "DeepSeek", keyEnv: "DEEPSEEK_SEARCH_API_KEY", configured: false,
        baseURL, defaultURL: baseURL, maxResults: 10, summaryLimit: 500 },
    ],
  };
  const fetchMock = vi.fn(async (url: string, init?: RequestInit) => {
    expect(String(url)).toContain("/api/runtime/config/web-search");
    if (init?.method === "PUT") {
      data.nativeMode = JSON.parse(String(init.body)).nativeMode;
      data.providers = ["deepseek", "duckduckgo"];
      data.adapters[2].configured = true;
    }
    return Response.json(data);
  });
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const container = document.createElement("div");
  const root = createRoot(container);
  try {
    await act(async () => root.render(<WebSearchSettingsPage />));
    const primary = container.querySelector<HTMLSelectElement>('select[name="primary"]')!;
    const policy = container.querySelector<HTMLSelectElement>('select[name="nativeMode"]')!;
    const hint = container.querySelector(`[id="${policy.getAttribute("aria-describedby")}"]`)!;
    const t = i18n.getFixedT(null, "settings");
    function choosePolicy(mode: string) {
      act(() => {
        policy.value = mode;
        policy.dispatchEvent(new Event("change", { bubbles: true }));
      });
    }
    expect(policy.value).toBe("off");
    expect(Array.from(policy.options, (o) => o.value)).toEqual(["off", "prefer", "adapters_only"]);
    expect(hint.textContent).toBe(t("webSearch.policy.off.hint"));
    choosePolicy("prefer");
    expect(hint.textContent).toBe(t("webSearch.policy.prefer.hint"));
    const input = (name: string) => container.querySelector<HTMLInputElement>(`input[name="${name}"]`)!;
    function select(id: string) {
      act(() => {
        primary.value = id;
        primary.dispatchEvent(new Event("change", { bubbles: true }));
      });
    }
    expect(input("apiKey")).toBeNull();
    select("deepseek");
    expect(input("baseURL").value).toBe(baseURL);
    input("apiKey").value = "discarded";
    select("bing");
    select("deepseek");
    expect(input("apiKey").value).toBe("");
    input("apiKey").value = "test-only";
    input("summaryLimit").value = "150";
    await act(async () => { container.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); });
    const put = fetchMock.mock.calls.find(([, init]) => init?.method === "PUT");
    const payload = JSON.parse(String(put?.[1]?.body));
    expect(payload).toMatchObject({ nativeMode: "prefer", providers: ["deepseek", "duckduckgo"], apiKey: "test-only", summaryLimit: 150, baseURL });
    expect(payload).not.toHaveProperty("adapters");
    expect(input("apiKey").value).toBe("");
    expect(input("apiKey").required).toBe(false);
    choosePolicy("adapters_only");
    expect(hint.textContent).toBe(t("webSearch.policy.adapters_only.hint"));
    await act(async () => { container.querySelector("form")!.requestSubmit(); });
    expect(data.nativeMode).toBe("adapters_only");
    expect(policy.value).toBe("adapters_only");
  } finally {
    await act(async () => root.unmount());
    vi.unstubAllGlobals();
  }
});
