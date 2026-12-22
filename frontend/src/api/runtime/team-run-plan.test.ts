import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  getRuntimeTeamRunPlan,
  proposeRuntimeTeamRunPlan,
  updateRuntimeTeamRunPlan,
} from "@/api/runtime/teams";

describe("Team Run Plan Runtime API", () => {
  const originalFetch = globalThis.fetch;
  let calls: Array<{ url: string; init?: RequestInit }> = [];

  beforeEach(() => {
    calls = [];
    globalThis.fetch = vi.fn(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push({ url: String(input), init });
        return new Response(
          JSON.stringify({
            run: { id: "run/one", version: 2 },
          }),
          {
            status: 200,
            headers: { "Content-Type": "application/json" },
          },
        );
      },
    ) as typeof fetch;
  });

  afterEach(() => {
    globalThis.fetch = originalFetch;
  });

  it("reads a scoped Run plan", async () => {
    const controller = new AbortController();
    await getRuntimeTeamRunPlan("run/one?view=draft", {
      signal: controller.signal,
    });
    expect(calls[0].url).toContain(
      "/api/runtime/team-runs/run%2Fone%3Fview%3Ddraft/plan",
    );
    expect(calls[0].init?.signal).toBe(controller.signal);
  });

  it("updates a manually edited plan with CAS", async () => {
    await updateRuntimeTeamRunPlan("run/one", {
      expected_version: 2,
      plan: { schema_version: 1, tasks: [] } as never,
    });
    expect(calls[0].init?.method).toBe("PUT");
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      expected_version: 2,
      plan: { schema_version: 1, tasks: [] },
    });
  });

  it("forwards proposal_hash when applying a reviewed AI proposal", async () => {
    await updateRuntimeTeamRunPlan("run/one", {
      expected_version: 2,
      plan: { schema_version: 1, tasks: [] } as never,
      proposal_hash: " proposal-hash-1 ",
    });
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      expected_version: 2,
      plan: { schema_version: 1, tasks: [] },
      proposal_hash: "proposal-hash-1",
    });
  });

  it("requests a read-only Lead plan proposal with trimmed route options", async () => {
    const controller = new AbortController();
    await proposeRuntimeTeamRunPlan(
      "run/one",
      {
        expected_version: 3,
        instruction: " prioritize review ",
        provider: " mdkj ",
        model: " gpt-6 ",
        reasoning_effort: " high ",
      },
      { signal: controller.signal },
    );
    expect(calls[0].url).toContain(
      "/api/runtime/team-runs/run%2Fone/plan/propose",
    );
    expect(calls[0].init?.method).toBe("POST");
    expect(calls[0].init?.signal).toBe(controller.signal);
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      expected_version: 3,
      instruction: "prioritize review",
      provider: "mdkj",
      model: "gpt-6",
      reasoning_effort: "high",
    });
  });

});
