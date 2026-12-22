import { describe, expect, it } from "vitest";

import {
  resolveRuntimeTeamsView,
  shouldPersistDefaultRuntimeTeamsView,
} from "./types";

describe("resolveRuntimeTeamsView", () => {
  it.each(["runs", "templates"] as const)(
    "preserves an explicit %s view",
    (view) => {
      expect(resolveRuntimeTeamsView(view)).toBe(view);
    },
  );

  it.each(["unknown", "other", null, ""])(
    "normalizes unknown view %s to runs",
    (view) => {
      expect(resolveRuntimeTeamsView(view)).toBe("runs");
    },
  );
});

describe("shouldPersistDefaultRuntimeTeamsView", () => {
  it("persists runs when the URL has no view", () => {
    expect(shouldPersistDefaultRuntimeTeamsView(null)).toBe(true);
  });

  it.each(["runs", "templates"])(
    "preserves the explicit %s view",
    (view) => {
      expect(shouldPersistDefaultRuntimeTeamsView(view)).toBe(false);
    },
  );
});
