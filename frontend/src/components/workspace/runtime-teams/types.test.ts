import { describe, expect, it } from "vitest";

import {
  resolveRuntimeTeamsView,
  shouldPersistDefaultRuntimeTeamsView,
} from "./types";

describe("resolveRuntimeTeamsView", () => {
  it.each(["runs", "profiles", "plans", "workflows", "blueprints"] as const)(
    "preserves an explicit %s view",
    (view) => {
      expect(resolveRuntimeTeamsView(view)).toBe(view);
    },
  );

  it.each(["teams", "dispatch", "unknown", null, ""])(
    "normalizes legacy or unknown view %s to runs",
    (view) => {
      expect(resolveRuntimeTeamsView(view)).toBe("runs");
    },
  );
});

describe("shouldPersistDefaultRuntimeTeamsView", () => {
  it("persists runs when the URL has no view", () => {
    expect(shouldPersistDefaultRuntimeTeamsView(null)).toBe(true);
  });

  it.each(["teams", "dispatch"])(
    "rewrites the legacy %s view to runs",
    (view) => {
      expect(shouldPersistDefaultRuntimeTeamsView(view)).toBe(true);
    },
  );

  it.each(["runs", "plans", "profiles", "workflows", "blueprints"])(
    "preserves the explicit %s view",
    (view) => {
      expect(shouldPersistDefaultRuntimeTeamsView(view)).toBe(false);
    },
  );
});
