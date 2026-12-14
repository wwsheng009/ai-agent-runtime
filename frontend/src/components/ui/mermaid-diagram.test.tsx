// @vitest-environment jsdom

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const { initializeMock, loadMermaidRuntimeMock, renderMock } = vi.hoisted(() => {
  const initialize = vi.fn();
  const render = vi.fn();
  return {
    initializeMock: initialize,
    loadMermaidRuntimeMock: vi.fn(async () => ({
      initialize,
      render,
    })),
    renderMock: render,
  };
});

vi.mock("@/lib/mermaid-runtime", () => ({
  loadMermaidRuntime: loadMermaidRuntimeMock,
}));

import { MermaidDiagram } from "./mermaid-diagram";

(
  globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT?: boolean }
).IS_REACT_ACT_ENVIRONMENT = true;

describe("MermaidDiagram", () => {
  let container: HTMLDivElement;
  let root: Root | null;

  beforeAll(() => {
    Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });
  });

  beforeEach(() => {
    container = document.createElement("div");
    document.body.appendChild(container);
    document.documentElement.dataset.theme = "dark";
    root = null;
    initializeMock.mockReset();
    loadMermaidRuntimeMock.mockClear();
    renderMock.mockReset();
    renderMock.mockResolvedValue({
      svg: '<svg data-testid="mock-mermaid-svg"></svg>',
    });
  });

  afterEach(() => {
    if (root) {
      act(() => {
        root?.unmount();
      });
    }
    container.remove();
    delete document.documentElement.dataset.theme;
    document.body.innerHTML = "";
  });

  async function flush() {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
  }

  async function renderDiagram(code = "flowchart TD\n  A-->B") {
    root = createRoot(container);
    await act(async () => {
      root?.render(<MermaidDiagram code={code} />);
    });
    await flush();
  }

  it("renders mermaid output with the strict security profile", async () => {
    await renderDiagram();

    expect(initializeMock).toHaveBeenCalledWith(
      expect.objectContaining({
        htmlLabels: false,
        securityLevel: "strict",
        startOnLoad: false,
        theme: "dark",
      }),
    );
    expect(renderMock).toHaveBeenCalledWith(
      expect.stringMatching(/^aicli-mermaid-/),
      "flowchart TD\n  A-->B",
    );
    expect(
      container.querySelector('[data-testid="mock-mermaid-svg"]'),
    ).not.toBeNull();
    expect(container.textContent).toContain("Mermaid");
  });

  it("uses the light mermaid theme when the app resolves to light", async () => {
    document.documentElement.dataset.theme = "light";

    await renderDiagram("graph LR\n  A-->B");

    expect(initializeMock).toHaveBeenCalledWith(
      expect.objectContaining({
        darkMode: false,
        theme: "neutral",
      }),
    );
  });

  it("falls back to the source block when mermaid cannot parse the diagram", async () => {
    renderMock.mockRejectedValueOnce(new Error("Parse error on line 1"));

    await renderDiagram("this is not a diagram");

    expect(
      container.querySelector('[data-mermaid-error="true"]'),
    ).not.toBeNull();
    expect(container.textContent).toContain("该 Mermaid 图表无法渲染");
    expect(container.textContent).toContain("Parse error on line 1");
    expect(container.textContent).toContain("this is not a diagram");
  });

  it("toggles between the rendered diagram and its source", async () => {
    await renderDiagram();

    const showSource = container.querySelector<HTMLButtonElement>(
      'button[aria-label="查看图表源码"]',
    );
    expect(showSource).toBeInstanceOf(HTMLButtonElement);
    expect(container.textContent).not.toContain("flowchart TD");

    act(() => {
      showSource?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });

    expect(container.textContent).toContain("flowchart TD");
    expect(
      container.querySelector('button[aria-label="收起图表源码"]'),
    ).not.toBeNull();
  });
});
