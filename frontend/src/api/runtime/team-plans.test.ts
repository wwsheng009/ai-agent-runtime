import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  compileRuntimeTeamPlan,
  getRuntimeTeamPlan,
  getRuntimeTeamPlanRevision,
  listRuntimeTeamPlanRevisions,
  listRuntimeTeamPlans,
} from "@/api/runtime/teams";

describe("Team Plan Runtime API", () => {
  const originalFetch = globalThis.fetch;
  let calls: Array<{ url: string; init?: RequestInit }> = [];

  beforeEach(() => {
    calls = [];
    globalThis.fetch = vi.fn(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push({ url: String(input), init });
        return new Response(
          JSON.stringify({
            plan: {
              id: "plan/one",
              latest_revision: 3,
            },
            revision: {
              id: "revision-3",
              plan_id: "plan/one",
              revision: 3,
            },
            plans: [],
            revisions: [],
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

  it("lists plans and reads plan/revision resources with encoded ids", async () => {
    const controller = new AbortController();

    await listRuntimeTeamPlans({
      limit: 20,
      status: "compiled",
      signal: controller.signal,
    });
    await getRuntimeTeamPlan("plan/one?view=latest");
    await listRuntimeTeamPlanRevisions("plan/one?view=latest", {
      signal: controller.signal,
    });
    await getRuntimeTeamPlanRevision("plan/one?view=latest", 3);

    expect(calls[0].url).toContain(
      "/api/runtime/team-plans?limit=20&status=compiled",
    );
    expect(calls[0].init?.headers).toEqual({ Accept: "application/json" });
    expect(calls[0].init?.signal).toBe(controller.signal);
    expect(calls[1].url).toContain(
      "/api/runtime/team-plans/plan%2Fone%3Fview%3Dlatest",
    );
    expect(calls[2].url).toContain(
      "/api/runtime/team-plans/plan%2Fone%3Fview%3Dlatest/revisions",
    );
    expect(calls[3].url).toContain(
      "/api/runtime/team-plans/plan%2Fone%3Fview%3Dlatest/revisions/3",
    );
  });

  it("compiles a plan with an idempotency key and optional revision CAS", async () => {
    const controller = new AbortController();

    await compileRuntimeTeamPlan(
      {
        blueprint_id: "blueprint/one",
        blueprint_version: 4,
        plan_id: "plan/one",
        expected_revision: 3,
        goal: "Ship the API plan",
      },
      {
        idempotencyKey: " compile-plan-1 ",
        signal: controller.signal,
      },
    );

    expect(calls).toHaveLength(1);
    expect(calls[0].url).toContain("/api/runtime/team-plans");
    expect(calls[0].init?.method).toBe("POST");
    expect(calls[0].init?.headers).toEqual({
      Accept: "application/json",
      "Content-Type": "application/json",
      "Idempotency-Key": "compile-plan-1",
    });
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      blueprint_id: "blueprint/one",
      blueprint_version: 4,
      plan_id: "plan/one",
      expected_revision: 3,
      goal: "Ship the API plan",
    });
    expect(calls[0].init?.signal).toBe(controller.signal);
  });

  it("does not send a compile request without a non-empty idempotency key", async () => {
    await expect(
      compileRuntimeTeamPlan(
        {
          blueprint_id: "blueprint-1",
          blueprint_version: 1,
          goal: "Review",
        },
        { idempotencyKey: "  " },
      ),
    ).rejects.toThrow("idempotencyKey is required");
    expect(calls).toHaveLength(0);
  });
});
