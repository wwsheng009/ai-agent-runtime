// @vitest-environment jsdom

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { TFunction } from "i18next";

import { MemoryProviderPanel } from "./memory-provider-panel";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

function jsonResponse(payload: unknown) {
  return new Response(JSON.stringify(payload), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

function translator(): TFunction<"settings"> {
  return ((key: string, options?: Record<string, unknown>) =>
    options?.path ? `${key}:${options.path}` : key) as TFunction<"settings">;
}

const initialResponse = {
  workspace_path: "/tmp/w",
  config_path: "/tmp/w/.aicli/runtime.yaml",
  scope: "workspace",
  settings: {
    mode: "shadow",
    tools: { enabled: false },
    generation: { provider: "alpha", model: "m-b", reasoning_effort: "high" },
    consolidation: { provider: "", model: "", reasoning_effort: "" },
    dreaming: { provider: "legacy", model: "dream-model", reasoning_effort: "xhigh" },
  },
  providers: [
    {
      name: "alpha",
      enabled: true,
      default_model: "m-a",
      models: ["m-a", "m-b"],
    },
    { name: "beta", enabled: false, models: ["m-c"] },
  ],
  reasoning_efforts: ["low", "medium", "high", "max"],
};

function generationFieldset(container: HTMLDivElement): HTMLFieldSetElement {
  const fieldset = container.querySelector("fieldset");
  if (!fieldset) {
    throw new Error("generation fieldset not found");
  }
  return fieldset as HTMLFieldSetElement;
}

describe("MemoryProviderPanel", () => {
  let container: HTMLDivElement;
  let root: Root | null;
  const originalFetch = globalThis.fetch;

  beforeEach(() => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
  });

  afterEach(() => {
    if (root) {
      act(() => root?.unmount());
    }
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
    globalThis.fetch = originalFetch;
    vi.restoreAllMocks();
  });

  it("loads provider routes, filters models by provider and saves the full payload", async () => {
    let putBody: Record<string, unknown> | null = null;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/api/runtime/config/memory") && init?.method === "PUT") {
        putBody = JSON.parse(String(init.body));
        return jsonResponse({
          ...initialResponse,
          settings: {
            mode: "on",
            tools: { enabled: true },
            generation: { provider: "beta", model: "m-c", reasoning_effort: "medium" },
            consolidation: { provider: "", model: "", reasoning_effort: "" },
            dreaming: { provider: "legacy", model: "dream-model", reasoning_effort: "xhigh" },
          },
          updated: true,
          changed: true,
          restart_required: true,
          warnings: ["saved; restart runtime"],
        });
      }
      if (url.includes("/api/runtime/config/memory")) {
        return jsonResponse(initialResponse);
      }
      return jsonResponse({ error: "not found" });
    });
    globalThis.fetch = fetchMock as typeof fetch;

    await act(async () => {
      root?.render(<MemoryProviderPanel t={translator()} workspacePath="/tmp/w" />);
      await Promise.resolve();
    });

    const generation = generationFieldset(container);
    const modeSelect = container.querySelector(
      'select[aria-label="harness.memoryProviderMode"]',
    ) as HTMLSelectElement;
    expect(modeSelect.value).toBe("shadow");
    const toolsCheckbox = container.querySelector(
      'input[type="checkbox"]',
    ) as HTMLInputElement;
    expect(toolsCheckbox.checked).toBe(false);
    const generationProvider = generation.querySelectorAll("select")[0] as HTMLSelectElement;
    expect(generationProvider.value).toBe("alpha");

    const generationModel = generation.querySelector("input") as HTMLInputElement;
    const generationReasoning = generation.querySelectorAll("select")[1] as HTMLSelectElement;
    expect(generationModel.value).toBe("m-b");
    expect(generationReasoning.value).toBe("high");
    expect(
      Array.from(generation.querySelectorAll("datalist option")).map(
        (option) => (option as HTMLOptionElement).value,
      ),
    ).toEqual(["m-a", "m-b"]);

    await act(async () => {
      generationProvider.value = "beta";
      generationProvider.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(
      Array.from(generation.querySelectorAll("datalist option")).map(
        (option) => (option as HTMLOptionElement).value,
      ),
    ).toContain("m-c");
    expect(
      Array.from(generation.querySelectorAll("datalist option")).map(
        (option) => (option as HTMLOptionElement).value,
      ),
    ).not.toContain("m-a");

    await act(async () => {
      const modelValueSetter = Object.getOwnPropertyDescriptor(
        HTMLInputElement.prototype,
        "value",
      )?.set;
      modelValueSetter?.call(generationModel, "m-c");
      generationModel.dispatchEvent(new Event("input", { bubbles: true }));
      generationReasoning.value = "medium";
      generationReasoning.dispatchEvent(new Event("change", { bubbles: true }));
      modeSelect.value = "on";
      modeSelect.dispatchEvent(new Event("change", { bubbles: true }));
      toolsCheckbox.click();
    });

    const saveButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent?.includes("harness.memoryProviderSave"),
    );
    expect(saveButton).toBeTruthy();
    await act(async () => {
      saveButton?.click();
      await Promise.resolve();
    });

    expect(putBody).toMatchObject({
      workspace_path: "/tmp/w",
      scope: "workspace",
      mode: "on",
      tools: { enabled: true },
      generation: { provider: "beta", model: "m-c", reasoning_effort: "medium" },
      consolidation: { provider: "", model: "", reasoning_effort: "" },
    });
    expect(toolsCheckbox.checked).toBe(true);
    expect(container.textContent).toContain("harness.memoryProviderSaved");
    expect(container.textContent).toContain("saved; restart runtime");
  });

  it("renders saved custom values and reports load errors", async () => {
    globalThis.fetch = vi.fn(async () =>
      jsonResponse(initialResponse),
    ) as typeof fetch;
    await act(async () => {
      root?.render(<MemoryProviderPanel t={translator()} workspacePath="/tmp/w" />);
      await Promise.resolve();
    });
    const legacyProvider = Array.from(container.querySelectorAll("select")).find(
      (select) => select.value === "legacy",
    );
    expect(legacyProvider).toBeTruthy();
    const legacyReasoning = Array.from(container.querySelectorAll("select")).find(
      (select) => select.value === "xhigh",
    );
    expect(legacyReasoning).toBeTruthy();

    globalThis.fetch = vi.fn(async () => new Response(
      JSON.stringify({ error: "load failed" }),
      { status: 500, headers: { "Content-Type": "application/json" } },
    )) as typeof fetch;
    await act(async () => {
      root?.unmount();
      root = createRoot(container);
      root.render(<MemoryProviderPanel t={translator()} workspacePath="/tmp/other" />);
      await Promise.resolve();
    });
    expect(container.querySelector('[role="alert"]')?.textContent).toContain(
      "load failed",
    );
  });

  it("defaults missing tools to disabled and warns when enabled outside on mode", async () => {
    const settingsWithoutTools = {
      mode: initialResponse.settings.mode,
      generation: initialResponse.settings.generation,
      consolidation: initialResponse.settings.consolidation,
      dreaming: initialResponse.settings.dreaming,
    };
    globalThis.fetch = vi.fn(async () =>
      jsonResponse({
        ...initialResponse,
        settings: settingsWithoutTools,
      }),
    ) as typeof fetch;
    await act(async () => {
      root?.render(<MemoryProviderPanel t={translator()} workspacePath="/tmp/w" />);
      await Promise.resolve();
    });

    const toolsCheckbox = container.querySelector(
      'input[type="checkbox"]',
    ) as HTMLInputElement;
    expect(toolsCheckbox.checked).toBe(false);
    await act(async () => {
      toolsCheckbox.click();
    });
    expect(container.textContent).toContain("harness.memoryProviderToolsModeWarning");

    const modeSelect = container.querySelector(
      'select[aria-label="harness.memoryProviderMode"]',
    ) as HTMLSelectElement;
    await act(async () => {
      modeSelect.value = "on";
      modeSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(container.textContent).toContain("harness.memoryProviderToolsHint");
  });
});
