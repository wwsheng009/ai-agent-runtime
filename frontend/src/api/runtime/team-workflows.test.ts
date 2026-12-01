import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  archiveRuntimeTeamWorkflow,
  cloneRuntimeTeamWorkflow,
  createRuntimeTeamWorkflow,
  getRuntimeTeamWorkflow,
  getRuntimeTeamWorkflowVersion,
  listRuntimeTeamWorkflowVersions,
  listRuntimeTeamWorkflows,
  publishRuntimeTeamWorkflow,
  updateRuntimeTeamWorkflow,
} from "@/api/runtime";
import type { RuntimeTeamWorkflowConfig } from "@/types/runtime";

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

  it("sends Workflow mutations with their version fences, encoded ids, and cancellation", async () => {
    const controller = new AbortController();
    const config: RuntimeTeamWorkflowConfig = {
      schema_version: 1,
      workflow_key: "review-flow",
      name: "Review flow",
      description: "Build then review.",
      phases: [
        {
          phase_key: "review",
          name: "Review",
          task_templates: [
            {
              task_key: "inspect",
              role: "reviewer",
              goal_template: "Inspect the change",
              deliverables: ["review.md"],
              depends_on: ["implement"],
              required: true,
            },
          ],
          gate: {
            gate_key: "review-complete",
            condition: "review_passed",
            on_fail: "block",
            reviewer_role: "lead",
          },
        },
      ],
      limits: { max_fix_cycles: 2, max_dynamic_tasks: 3 },
    };
    const id = "workflow/one?view=latest";

    await createRuntimeTeamWorkflow({ config }, { signal: controller.signal });
    await updateRuntimeTeamWorkflow(
      id,
      { expected_version: 4, config },
      { signal: controller.signal },
    );
    await publishRuntimeTeamWorkflow(
      id,
      { expected_version: 5, version: 4 },
      { signal: controller.signal },
    );
    await archiveRuntimeTeamWorkflow(id, { signal: controller.signal });
    await cloneRuntimeTeamWorkflow(
      id,
      {
        workflow_key: "review-flow-copy",
        name: "Review flow copy",
        description: "An editable copy.",
        source_version: 4,
      },
      { signal: controller.signal },
    );

    const encodedId =
      "/api/runtime/team-workflows/workflow%2Fone%3Fview%3Dlatest";
    expect(calls).toHaveLength(5);
    expect(calls.map((call) => call.init?.method)).toEqual([
      "POST",
      "PUT",
      "POST",
      "POST",
      "POST",
    ]);
    expect(calls[0].url).toContain("/api/runtime/team-workflows");
    expect(calls[0].init?.headers).toEqual({
      Accept: "application/json",
      "Content-Type": "application/json",
    });
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ config });
    expect(calls[1].url).toContain(encodedId);
    expect(JSON.parse(String(calls[1].init?.body))).toEqual({
      expected_version: 4,
      config,
    });
    expect(calls[2].url).toContain(`${encodedId}/publish`);
    expect(JSON.parse(String(calls[2].init?.body))).toEqual({
      expected_version: 5,
      version: 4,
    });
    expect(calls[3].url).toContain(`${encodedId}/archive`);
    expect(calls[3].init?.body).toBeUndefined();
    expect(calls[4].url).toContain(`${encodedId}/clone`);
    expect(JSON.parse(String(calls[4].init?.body))).toEqual({
      workflow_key: "review-flow-copy",
      name: "Review flow copy",
      description: "An editable copy.",
      source_version: 4,
    });
    for (const call of calls) {
      expect(call.init?.headers).toEqual(
        call === calls[0]
          ? {
              Accept: "application/json",
              "Content-Type": "application/json",
            }
          : {
              Accept: "application/json",
              "Content-Type": "application/json",
            },
      );
      expect(call.init?.signal).toBe(controller.signal);
    }
  });
});
