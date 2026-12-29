import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";

import { clearLiveStreamText, resetLiveStreamTextStore, setLiveStreamText } from "@/lib/live-stream-text";
import { useLiveStreamTextRef } from "./use-live-stream-text-ref";
import { useTypewriter } from "./use-typewriter";

function Row({ id, content, active = true }: { id: string; content: string; active?: boolean }) {
  const live = useLiveStreamTextRef(active ? id : null);
  return useTypewriter(content, active, live);
}

it("uses frame timestamps when a busy callback runs close to the next frame", () => {
  vi.useFakeTimers();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  let callback!: FrameRequestCallback;
  vi.stubGlobal("requestAnimationFrame", (next: FrameRequestCallback) => {
    callback = next;
    return 1;
  });
  const container = document.createElement("div");
  const root = createRoot(container);
  try {
    act(() => root.render(<Row id="busy" content="a" />));
    setLiveStreamText("busy", "a".repeat(600));
    // The first callback starts 8ms late. Both display opportunities are still available.
    act(() => { vi.advanceTimersByTime(24); callback(16); });
    const first = container.textContent!.length;
    expect(first).toBeGreaterThan(1);
    act(() => { vi.advanceTimersByTime(8); callback(32); });
    expect(container.textContent!.length).toBeGreaterThan(first);
  } finally {
    act(() => root.unmount());
    resetLiveStreamTextStore();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  }
});

it("spreads a burst across available frames before the terminal commit", () => {
  vi.useFakeTimers();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const container = document.createElement("div");
  const root = createRoot(container);
  const answer = "始" + "中文增量".repeat(180);
  try {
    act(() => root.render(<Row id="burst" content="始" />));
    let previous = "始";
    const lengths = [];
    for (const end of [1, 153, 153, 555, 555, 700, 700, 700, 721, 721]) {
      setLiveStreamText("burst", answer.slice(0, end));
      act(() => { vi.advanceTimersByTime(16); });
      const visible = container.textContent ?? "";
      expect(visible.startsWith(previous)).toBe(true);
      expect(answer.slice(0, end).startsWith(visible)).toBe(true);
      lengths.push(visible.length);
      previous = visible;
    }
    // Most of the reply should be visible before done, with a small tail still typing.
    expect(previous.length).toBeGreaterThan(answer.length * 0.8);
    expect(previous.length).toBeLessThan(answer.length);
    expect(new Set(lengths).size).toBeGreaterThan(5);
    act(() => root.render(<Row id="burst" content={answer} active={false} />));
    expect(container.textContent).toBe(answer);
  } finally {
    act(() => root.unmount());
    resetLiveStreamTextStore();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  }
});

it("keeps the visible prefix between live cleanup and the terminal React commit", () => {
  vi.useFakeTimers();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const container = document.createElement("div");
  const root = createRoot(container);
  const tick = () => act(() => { vi.advanceTimersByTime(80); });
  try {
    act(() => root.render(<Row id="a" content="OBS" />));
    setLiveStreamText("a", "OBS".repeat(100));
    tick();
    const prefix = container.textContent ?? "";
    expect(prefix.length).toBeGreaterThan(3);
    clearLiveStreamText("a");
    setLiveStreamText("unrelated", "another answer");
    tick();
    expect(container.textContent?.startsWith(prefix)).toBe(true);
    act(() => root.render(<Row id="a" content="corrected" active={false} />));
    expect(container.textContent).toBe("corrected");
    act(() => root.render(<Row id="b" content="next" />));
    tick();
    expect(container.textContent).toBe("next");
    setLiveStreamText("b", "next draft");
    tick();
    expect(container.textContent).not.toBe("next");
    setLiveStreamText("b", "");
    tick();
    expect(container.textContent).toBe("next");
  } finally {
    act(() => root.unmount());
    resetLiveStreamTextStore();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  }
});
