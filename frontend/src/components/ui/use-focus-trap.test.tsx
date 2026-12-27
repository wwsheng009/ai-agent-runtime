// @vitest-environment jsdom

import { act, useRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { useFocusTrap } from "./use-focus-trap";

function TrapHarness() {
  const ref = useRef<HTMLDivElement | null>(null);
  useFocusTrap(ref, true);

  return (
    <div ref={ref} tabIndex={-1}>
      <button data-testid="first" type="button">
        First
      </button>
      <button data-testid="last" type="button">
        Last
      </button>
    </div>
  );
}

describe("useFocusTrap", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    (globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    act(() => {
      root.render(<TrapHarness />);
    });
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
  });

  it("wraps forward and reverse Tab focus within the active panel", () => {
    const first = container.querySelector<HTMLButtonElement>(
      '[data-testid="first"]',
    );
    const last = container.querySelector<HTMLButtonElement>(
      '[data-testid="last"]',
    );
    const panel = container.firstElementChild;
    expect(first).not.toBeNull();
    expect(last).not.toBeNull();
    expect(panel).toBeInstanceOf(HTMLElement);

    act(() => {
      last?.focus();
      panel?.dispatchEvent(
        new KeyboardEvent("keydown", {
          bubbles: true,
          cancelable: true,
          key: "Tab",
        }),
      );
    });
    expect(document.activeElement).toBe(first);

    act(() => {
      first?.focus();
      panel?.dispatchEvent(
        new KeyboardEvent("keydown", {
          bubbles: true,
          cancelable: true,
          key: "Tab",
          shiftKey: true,
        }),
      );
    });
    expect(document.activeElement).toBe(last);
  });
});
