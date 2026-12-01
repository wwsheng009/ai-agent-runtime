import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  bindRuntimeTeamRunPlan,
  getRuntimeTeamRunPlan,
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
            plan_edit: {
              revision: 1,
              source: "manual",
              plan_config: { schema_version: 1, tasks: [] },
            },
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

  it("binds a plan revision with a trimmed idempotency key", async () => {
    await bindRuntimeTeamRunPlan(
      "run/one",
      {
        expected_version: 1,
        source: "bound_revision",
        plan_id: "plan/one",
        plan_revision: 2,
      },
      { idempotencyKey: " bind-run-plan " },
    );
    expect(calls[0].init?.method).toBe("POST");
    expect(calls[0].init?.headers).toEqual({
      Accept: "application/json",
      "Content-Type": "application/json",
      "Idempotency-Key": "bind-run-plan",
    });
    expect(JSON.parse(String(calls[0].init?.body))).toMatchObject({
      expected_version: 1,
      source: "bound_revision",
      plan_id: "plan/one",
      plan_revision: 2,
    });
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

  it("does not bind without an idempotency key", async () => {
    await expect(
      bindRuntimeTeamRunPlan(
        "run/one",
        {
          expected_version: 1,
          plan_id: "plan/one",
          plan_revision: 1,
        },
        { idempotencyKey: "  " },
      ),
    ).rejects.toThrow("idempotencyKey is required");
    expect(calls).toHaveLength(0);
  });
});
