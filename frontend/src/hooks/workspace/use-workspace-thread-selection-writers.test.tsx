import { act, useLayoutEffect } from "react";
import { createRoot } from "react-dom/client";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { expect, it, vi } from "vitest";

import { useWorkspaceThreadSelection } from "./use-workspace-thread-selection";

it("retains early writes to a deep link without duplicating its pending thread", () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const root = createRoot(document.createElement("div"));
  let selection!: ReturnType<typeof useWorkspaceThreadSelection>;
  function Harness({ loaded }: { loaded: boolean }) {
    const current = useWorkspaceThreadSelection({
      initialThreads: [],
      runtimeSessions: loaded ? [{
        id: "early", state: "active", metadata: { title: "From directory" },
        updatedAt: "2026-03-31T10:00:00Z",
      }] : [],
    });
    useLayoutEffect(() => { selection = current; });
    return null;
  }
  function render(loaded: boolean) {
    act(() => root.render(
      <MemoryRouter initialEntries={["/workspace/sessions/early"]}>
        <Routes>
          <Route path="/workspace/sessions/:sessionId" element={<Harness loaded={loaded} />} />
        </Routes>
      </MemoryRouter>,
    ));
  }
  try {
    render(false);
    const { setThreads, setThreadsLive } = selection;
    expect(selection.selectedThread?.id).toBe("early");
    act(() => setThreads((current) => current));
    expect(selection.threads).toHaveLength(0);
    act(() => {
      setThreadsLive((current) => current.map((thread) => ({ ...thread, runtimeEventCount: 1 })));
      setThreads((current) => current.map((thread) => ({
        ...thread, messages: [{
          id: "history", role: "assistant", author: "Runtime", label: "answer", segments: [],
        }],
      })));
    });
    expect(selection.threads).toHaveLength(1);
    expect(selection.selectedThread?.messages[0]?.id).toBe("history");
    render(true);
    expect(selection.setThreads).toBe(setThreads);
    expect(selection.setThreadsLive).toBe(setThreadsLive);
    expect(selection.threads).toHaveLength(1);
    expect(selection.selectedThread).toMatchObject({
      id: "early", title: "From directory", runtimeEventCount: 1, messages: [{ id: "history" }],
    });
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});

it("keeps thread writers stable across directory refreshes and uses the latest sessions", () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const root = createRoot(document.createElement("div"));
  let selection!: ReturnType<typeof useWorkspaceThreadSelection>;
  function Harness({ title }: { title: string }) {
    const current = useWorkspaceThreadSelection({
      initialThreads: [],
      runtimeSessions: [{
        id: "session-42",
        state: "active",
        metadata: { title },
        updatedAt: "2026-03-31T10:00:00Z",
      }],
    });
    useLayoutEffect(() => { selection = current; });
    return null;
  }
  function render(title: string) {
    act(() => root.render(<MemoryRouter><Harness title={title} /></MemoryRouter>));
  }
  try {
    render("Before");
    const { setThreads, setThreadsLive } = selection;
    render("After");
    expect(selection.setThreads).toBe(setThreads);
    expect(selection.setThreadsLive).toBe(setThreadsLive);
    act(() => setThreads((threads) => threads));
    expect(selection.threadStore.getLiveThread("session-42")?.title).toBe("After");
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});
