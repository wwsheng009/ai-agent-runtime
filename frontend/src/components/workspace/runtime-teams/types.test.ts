import { describe, expect, it } from "vitest";

import {
  resolveRuntimeTeamsView,
  shouldPersistDefaultRuntimeTeamsView,
} from "./types";

describe("resolveRuntimeTeamsView", () => {
  it.each([
    "teams",
    "runs",
    "dispatch",
    "profiles",
    "plans",
    "workflows",
    "blueprints",
  ] as const)(
    "preserves an explicit %s view",
    (view) => {
      expect(resolveRuntimeTeamsView(view, false, false, true)).toBe(view);
    },
  );

  it("opens a run deep link in the Runs view", () => {
    expect(resolveRuntimeTeamsView(null, true, true, true)).toBe("runs");
  });

  it("keeps the directory view while the initial team list is loading", () => {
    expect(resolveRuntimeTeamsView(null, false, false, true)).toBe("teams");
  });

  it("opens Runs when loading completes without legacy teams", () => {
    expect(resolveRuntimeTeamsView(null, false, false, false)).toBe("runs");
  });

  it("opens the directory when teams are available", () => {
    expect(resolveRuntimeTeamsView(null, false, true, false)).toBe("teams");
  });
});

describe("shouldPersistDefaultRuntimeTeamsView", () => {
  it("does not persist a provisional view while teams are loading", () => {
    expect(
      shouldPersistDefaultRuntimeTeamsView({
        requestedView: null,
        hasRunDeepLink: false,
        hasTeams: false,
        isLoading: true,
      }),
    ).toBe(false);
  });

  it("persists Runs after an empty team list has finished loading", () => {
    expect(
      shouldPersistDefaultRuntimeTeamsView({
        requestedView: null,
        hasRunDeepLink: false,
        hasTeams: false,
        isLoading: false,
      }),
    ).toBe(true);
  });

  it.each([
    { requestedView: "teams", hasRunDeepLink: false, hasTeams: false },
    { requestedView: null, hasRunDeepLink: true, hasTeams: false },
    { requestedView: null, hasRunDeepLink: false, hasTeams: true },
  ])("preserves existing navigation state: %o", (state) => {
    expect(
      shouldPersistDefaultRuntimeTeamsView({ ...state, isLoading: false }),
    ).toBe(false);
  });
});
