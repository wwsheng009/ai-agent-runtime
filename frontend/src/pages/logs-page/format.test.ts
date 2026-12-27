import { describe, expect, it } from "vitest";

import { levelStatTone, levelTone } from "./format";

describe("logs semantic tones", () => {
  it("uses theme-aware semantic tokens for every log level", () => {
    expect(levelTone("error")).toContain("analytics-danger");
    expect(levelTone("warn")).toContain("analytics-warning");
    expect(levelTone("debug")).toContain("analytics-info");
    expect(levelTone("info")).toContain("analytics-success");
    expect(levelTone("unknown")).toContain("text-muted-foreground");
  });

  it("keeps the aggregate fallback neutral", () => {
    expect(levelStatTone("other")).toBe(
      "border-border bg-surface-soft text-muted-foreground",
    );
  });
});
