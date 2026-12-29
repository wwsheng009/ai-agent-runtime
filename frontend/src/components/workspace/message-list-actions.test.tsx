import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";

import type { ChatMessage } from "@/data/mock";

import { MessageList } from "./message-list";
import * as assistant from "./message-list/assistant-message-card";
import * as user from "./message-list/user-message-bubble";

it("updates list positions when the first answer chunk arrives without rerendering old cards", () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const container = document.createElement("div");
  const root = createRoot(container);
  const card = vi.spyOn(assistant, "AssistantMessageCard");
  const bubble = vi.spyOn(user, "UserMessageBubble");
  const select = vi.fn();
  const messages: ChatMessage[] = [
    { id: "old", role: "assistant", author: "Runtime", label: "answer", segments: [{ type: "text", content: "old answer" }] },
    { id: "q", role: "user", author: "You", label: "prompt", segments: [{ type: "text", content: "question" }] },
    { id: "new", role: "assistant", author: "Runtime", label: "answer", segments: [], streaming: true },
  ];
  const render = () => act(() => root.render(
    <MessageList artifacts={[]} isResponding messages={[...messages]} onSelectArtifact={select} />,
  ));
  try {
    render();
    expect(container.querySelector("article")?.getAttribute("aria-setsize")).toBe("2");
    card.mockClear();
    bubble.mockClear();
    messages[2] = { ...messages[2], segments: [{ type: "text", content: "first token" }] };
    render();
    expect(container.querySelector("article")?.getAttribute("aria-setsize")).toBe("3");
    expect(container.querySelector('[aria-posinset="3"]')?.textContent).toContain("first token");
    expect(card.mock.calls.map(([props]) => props.message.id)).toEqual(["new"]);
    expect(bubble).not.toHaveBeenCalled();
  } finally {
    act(() => root.unmount());
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  }
});

it("keeps history rows memoized while their actions target the latest committed handlers", () => {
  const container = document.createElement("div");
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const root = createRoot(container);
  const card = vi.spyOn(assistant, "AssistantMessageCard");
  const bubble = vi.spyOn(user, "UserMessageBubble");
  const select = vi.fn();
  const messages: ChatMessage[] = [
    { id: "q", role: "user", author: "You", label: "prompt", segments: [{ type: "text", content: "question" }] },
    { id: "a", role: "assistant", author: "Runtime", label: "answer", segments: [{ type: "text", content: "answer" }] },
  ];
  function render(handler?: (id: string) => void) {
    act(() => root.render(
      <MessageList
        artifacts={[]}
        canBacktrack
        isResponding={false}
        messages={messages}
        onBacktrackToMessage={handler}
        onBranchFromMessage={handler}
        onSelectArtifact={select}
        onSelectBacktrackNavigationMessage={handler}
      />,
    ));
  }
  try {
    const first = vi.fn();
    const latest = vi.fn();
    render(first);
    card.mockClear();
    bubble.mockClear();
    render(latest);
    expect(card).not.toHaveBeenCalled();
    expect(bubble).not.toHaveBeenCalled();

    const branch = '[data-branch-state="available"]';
    const backtrack = '[aria-label="回溯到该用户轮次"]';
    act(() => {
      container.querySelector<HTMLButtonElement>(branch)!.click();
      container.querySelector<HTMLButtonElement>(backtrack)!.click();
    });
    expect(first).not.toHaveBeenCalled();
    expect(latest.mock.calls).toEqual([["a"], ["q", "conversation"]]);
    render();
    expect(container.querySelector(branch)).toBeNull();
    expect(container.querySelector(backtrack)).toBeNull();
  } finally {
    act(() => root.unmount());
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  }
});
