// @vitest-environment jsdom

import { afterEach, describe, expect, it, vi } from "vitest";
import { RuntimeApiError } from "@/api/runtime/shared";
import { rejection, submissionStore } from "./submissions";

describe("pre-stream chat rejection", () => {
  const code = "VALIDATION_FAILED";

  it("only names the team when the server identifies the field", () => {
    expect(rejection(new RuntimeApiError(400, { code }))).toBe("rejected");
    expect(rejection(new RuntimeApiError(400, {
      code, context: { accepted: false, field: "permission_mode" },
    }))).toBe("rejected");
    expect(rejection(new RuntimeApiError(400, {
      code, context: { accepted: false, field: "team_ref" },
    }))).toBe("team");
  });

  it("does not assume that a conflict, accepted request or transport failure is safe to resend", () => {
    expect(rejection(new RuntimeApiError(409, { code }))).toBeUndefined();
    expect(rejection(new RuntimeApiError(400, {
      code, context: { accepted: true, field: "team_ref" },
    }))).toBeUndefined();
    expect(rejection(new TypeError("network unavailable"))).toBeUndefined();
  });
});

describe("submission recovery", () => {
  const draft = "  原样保留\n  second line  ";
  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
    sessionStorage.clear();
  });

  it("locks only the origin and treats an interrupted reload as unknown, not rejected", () => {
    const store = submissionStore("user-a");
    store.start("turn", "new", "temp", draft, true);
    expect(store.busy("new")).toBe(true);
    expect(store.busy("session-b")).toBe(false);
    const reloaded = submissionStore("user-a");
    expect(reloaded.snapshot().items).toMatchObject([
      { id: "turn", text: draft, hadImages: true, state: "unknown" },
    ]);
    reloaded.update("turn");
    expect(submissionStore("user-a").snapshot().items).toEqual([]);
  });

  it("isolates scopes and ignores late responses after the user switches", () => {
    const previous = submissionStore("user-a");
    const deactivate = previous.activate();
    previous.start("old", "new", "temp", draft);
    deactivate();
    const next = submissionStore("user-b");
    expect(next.snapshot().items).toEqual([]);
    next.activate();
    next.start("current", "new", "temp", "other");
    previous.update("old", { state: "team" });
    expect(submissionStore("user-a").snapshot().items).toEqual([]);
    expect(submissionStore("user-b").snapshot().items).toMatchObject([{ id: "current" }]);
  });

  it("expires each snapshot after 30 minutes without clearing a newer thread", () => {
    vi.useFakeTimers();
    const store = submissionStore("workspace");
    store.start("first", "a", "a", draft);
    vi.advanceTimersByTime(60_000);
    store.update("first", { state: "rejected" });
    store.start("second", "b", "b", "newer");
    vi.advanceTimersByTime(29 * 60_000);
    expect(submissionStore("workspace").snapshot().items).toMatchObject([{ id: "second" }]);
    store.expire();
    expect(store.snapshot().items).toMatchObject([{ id: "second" }]);
    vi.advanceTimersByTime(60_000);
    store.expire();
    expect(sessionStorage.length).toBe(0);
  });

  it("retains an editable recovery snapshot in memory when writes are denied", () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("Storage unavailable", "QuotaExceededError");
    });
    const store = submissionStore("workspace");
    store.start("turn", "new", "temp", draft);
    store.update("turn", { state: "rejected" });
    expect(store.snapshot()).toMatchObject({
      volatile: true, items: [{ text: draft, state: "rejected" }],
    });
    expect(store.busy("new")).toBe(false);
  });
});
