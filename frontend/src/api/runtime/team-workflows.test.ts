import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  getRuntimeTeamWorkflow,
  getRuntimeTeamWorkflowVersion,
  listRuntimeTeamWorkflowVersions,
  listRuntimeTeamWorkflows,
} from "@/api/runtime";

describe("Team Workflow Runtime API", () => {
  const originalFetch = globalThis.fetch;
  let calls: Array<{ url: string; init?: RequestInit }> = [];

  beforeEach(() => {
    calls = [];
    globalThis.fetch = vi.fn(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push({ url: String(input), init });
        return new Response(
          JSON.stringify({
            workflow: { id: "workflow/one", latest_version: 2 },
            version: {
              id: "version-2",
              workflow_id: "workflow/one",
              version: 2,
            },
            workflows: [],
            versions: [],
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

  it("lists workflows and reads workflow/version resources with encoded ids", async () => {
    const controller = new AbortController();

    await listRuntimeTeamWorkflows({
      limit: 20,
      status: "published",
      signal: controller.signal,
    });
    await getRuntimeTeamWorkflow("workflow/one?view=latest", {
      signal: controller.signal,
    });
    await listRuntimeTeamWorkflowVersions("workflow/one?view=latest", {
      signal: controller.signal,
    });
    await getRuntimeTeamWorkflowVersion("workflow/one?view=latest", 2, {
      signal: controller.signal,
    });

    expect(calls).toHaveLength(4);
    expect(calls[0].url).toContain(
      "/api/runtime/team-workflows?limit=20&status=published",
    );
    expect(calls[0].init?.headers).toEqual({ Accept: "application/json" });
    expect(calls[0].init?.signal).toBe(controller.signal);
    expect(calls[1].url).toContain(
      "/api/runtime/team-workflows/workflow%2Fone%3Fview%3Dlatest",
    );
    expect(calls[1].init?.signal).toBe(controller.signal);
    expect(calls[2].url).toContain(
      "/api/runtime/team-workflows/workflow%2Fone%3Fview%3Dlatest/versions",
    );
    expect(calls[2].init?.signal).toBe(controller.signal);
    expect(calls[3].url).toContain(
      "/api/runtime/team-workflows/workflow%2Fone%3Fview%3Dlatest/versions/2",
    );
    expect(calls[3].init?.signal).toBe(controller.signal);
  });
});
