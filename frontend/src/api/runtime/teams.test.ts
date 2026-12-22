import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  archiveRuntimeTeamTemplate,
  composeNewRuntimeTeamTemplate,
  composeRuntimeTeamTemplate,
  createRuntimeTeamTemplate,
  createRuntimeTeamRunDraft,
  getRuntimeTeamTemplate,
  getRuntimeTeamTemplateVersion,
  getRuntimeTeamRun,
  getRuntimeTeamRunPreflight,
  isRuntimeTeamProductCapabilitySupported,
  listRuntimeTeamTemplates,
  listRuntimeTeamRuns,
  previewRuntimeTeamPrompt,
  publishRuntimeTeamTemplate,
  startRuntimeTeamRun,
  updateRuntimeTeamTemplate,
  validateRuntimeTeamTemplate,
} from "@/api/runtime/teams";
import * as runtimeTeamApi from "@/api/runtime/teams";

describe("team run api", () => {
  const originalFetch = globalThis.fetch;
  let calls: Array<{ url: string; init?: RequestInit }> = [];

  beforeEach(() => {
    calls = [];
    globalThis.fetch = vi.fn(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push({ url: String(input), init });
        const isStartRequest = String(input).includes("/start");
        return new Response(
          JSON.stringify(
            isStartRequest
              ? {
                  run: {
                    id: "run/one",
                    status: "active",
                  },
                  capabilities: { run_start: "supported" },
                  request_id: "request-start-1",
                  operation_id: "op-start-1",
                  operation: {
                    id: "op-start-1",
                    kind: "team_run.start",
                    status: "completed",
                    run_id: "run/one",
                    event_seq: 3,
                    request_id: "request-start-1",
                  },
                }
              : {
                  team: {
                    id: "team/one",
                    workspace_id: "workspace-1",
                    status: "active",
                  },
                },
          ),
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

  it("uses the independent Team Run preflight endpoint and forwards cancellation", async () => {
    const controller = new AbortController();

    await getRuntimeTeamRunPreflight("run/one", {
      signal: controller.signal,
    });

    expect(calls[0].url).toContain(
      "/api/runtime/team-runs/run%2Fone/preflight",
    );
    expect(calls[0].init?.headers).toEqual({
      Accept: "application/json",
    });
    expect(calls[0].init?.signal).toBe(controller.signal);
  });

  it("uses the snapshot-scoped prompt preview endpoint and sends only the selection", async () => {
    const controller = new AbortController();

    await previewRuntimeTeamPrompt(
      "run/one",
      { member_id: "member-1", task_id: "task-1" },
      { signal: controller.signal },
    );

    expect(calls[0].url).toContain(
      "/api/runtime/team-runs/run%2Fone/prompt-preview",
    );
    expect(calls[0].init?.method).toBe("POST");
    expect(calls[0].init?.headers).toEqual({
      Accept: "application/json",
      "Content-Type": "application/json",
    });
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      member_id: "member-1",
      task_id: "task-1",
    });
    expect(calls[0].init?.signal).toBe(controller.signal);
  });

  it("strips caller-supplied ownership fields from Definition requests", async () => {
    const request = {
      name: "Review team",
      description: "Two-role review",
      config: { roles: ["reviewer", "tester"] },
      owner_id: "forged-owner",
      workspace_id: "forged-workspace",
    } as Parameters<typeof createRuntimeTeamTemplate>[0];

    await createRuntimeTeamTemplate(request);

    expect(calls[0].url).toContain("/api/runtime/team-templates");
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      name: "Review team",
      description: "Two-role review",
      config: { roles: ["reviewer", "tester"] },
    });
    expect(calls[0].init?.headers).toEqual({
      Accept: "application/json",
      "Content-Type": "application/json",
    });
  });

  it("sends an idempotency key and omits caller-supplied ownership/attribution", async () => {
    const request = {
      goal: "Review the change",
      config: { roles: ["reviewer"] },
      owner_id: "forged-owner",
      workspace_id: "forged-workspace",
      source_session_id: "forged-session",
      requested_by: "forged-requester",
    } as Parameters<typeof createRuntimeTeamRunDraft>[0];

    await createRuntimeTeamRunDraft(request, {
      idempotencyKey: "create-draft-1",
    });

    expect(calls[0].url).toContain("/api/runtime/team-runs");
    expect(calls[0].init?.headers).toEqual({
      Accept: "application/json",
      "Content-Type": "application/json",
      "Idempotency-Key": "create-draft-1",
    });
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      goal: "Review the change",
      config: { roles: ["reviewer"] },
    });
  });

  it("creates a Run draft from a published Team Template", async () => {
    await createRuntimeTeamRunDraft(
      {
        template_id: "def/one",
        expected_template_version: 2,
        goal: "Review the change",
      },
      { idempotencyKey: "create-draft-from-definition-1" },
    );

    expect(calls[0].init?.headers).toEqual({
      Accept: "application/json",
      "Content-Type": "application/json",
      "Idempotency-Key": "create-draft-from-definition-1",
    });
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      template_id: "def/one",
      expected_template_version: 2,
      goal: "Review the change",
    });
  });

  it("covers Definition/Run list, read, and versioned update routes", async () => {
    const controller = new AbortController();
    await listRuntimeTeamTemplates({ limit: 20, signal: controller.signal });
    await getRuntimeTeamTemplate("def/one");
    await updateRuntimeTeamTemplate("def/one", {
      expected_version: 4,
      name: "Review team v2",
      description: "updated",
      config: { roles: ["reviewer", "tester"] },
    });
    await listRuntimeTeamRuns({
      limit: 10,
      sourceSessionId: "session/current",
    });
    await getRuntimeTeamRun("run/one");

    expect(calls[0].url).toContain("/api/runtime/team-templates?limit=20");
    expect(calls[0].init?.signal).toBe(controller.signal);
    expect(calls[1].url).toContain("/api/runtime/team-templates/def%2Fone");
    expect(calls[2].init?.method).toBe("PATCH");
    expect(JSON.parse(String(calls[2].init?.body))).toEqual({
      expected_version: 4,
      name: "Review team v2",
      description: "updated",
      config: { roles: ["reviewer", "tester"] },
    });
    expect(calls[3].url).toContain(
      "/api/runtime/team-runs?limit=10&source_session_id=session%2Fcurrent",
    );
    expect(calls[4].url).toContain("/api/runtime/team-runs/run%2Fone");
  });

  it("omits the source-session filter when no chat session is selected", async () => {
    await listRuntimeTeamRuns({ limit: 10, sourceSessionId: "  " });

    expect(calls[0].url).toContain("/api/runtime/team-runs?limit=10");
    expect(calls[0].url).not.toContain("source_session_id");
  });

  it("uses the registered Definition validate, publish, version, and archive contracts", async () => {
    const controller = new AbortController();
    await validateRuntimeTeamTemplate(
      "def/one",
      { expected_version: 8 },
      { signal: controller.signal },
    );
    await publishRuntimeTeamTemplate("def/one", { expected_version: 8 });
    await getRuntimeTeamTemplateVersion("def/one", 3, {
      signal: controller.signal,
    });
    await archiveRuntimeTeamTemplate("def/one", {
      signal: controller.signal,
    });

    expect(calls[0].url).toContain(
      "/api/runtime/team-templates/def%2Fone/validate",
    );
    expect(calls[0].init?.method).toBe("POST");
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      expected_version: 8,
    });
    expect(calls[0].init?.signal).toBe(controller.signal);
    expect(calls[1].url).toContain(
      "/api/runtime/team-templates/def%2Fone/publish",
    );
    expect(calls[1].init?.method).toBe("POST");
    expect(JSON.parse(String(calls[1].init?.body))).toEqual({
      expected_version: 8,
    });
    expect(calls[2].url).toContain(
      "/api/runtime/team-templates/def%2Fone/versions/3",
    );
    expect(calls[2].init?.method).toBeUndefined();
    expect(calls[2].init?.signal).toBe(controller.signal);
    expect(calls[3].url).toContain("/api/runtime/team-templates/def%2Fone");
    expect(calls[3].init?.method).toBe("DELETE");
    expect(calls[3].init?.signal).toBe(controller.signal);
  });

  it("requests a Team Composer proposal without treating it as a saved definition", async () => {
    const controller = new AbortController();
    const response = await composeRuntimeTeamTemplate(
      "def/one",
      {
        prompt: "Design a focused review team.",
        provider: "mdkj",
        model: "gpt-6.3-astra",
        reasoning_effort: "medium",
        lead_session_id: "session-1",
      },
      { signal: controller.signal },
    );

    expect(response).toMatchObject({ team: { id: "team/one" } });
    expect(calls).toHaveLength(1);
    expect(calls[0].url).toContain(
      "/api/runtime/team-templates/def%2Fone/compose",
    );
    expect(calls[0].init?.method).toBe("POST");
    expect(calls[0].init?.signal).toBe(controller.signal);
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      prompt: "Design a focused review team.",
      provider: "mdkj",
      model: "gpt-6.3-astra",
      reasoning_effort: "medium",
      lead_session_id: "session-1",
    });
  });

  it("requests a new Team Composer proposal without requiring a target definition", async () => {
    await composeNewRuntimeTeamTemplate({
      prompt: "Design a new review team.",
      provider: "mdkj",
      model: "gpt-6.3-astra",
    });

    expect(calls).toHaveLength(1);
    expect(calls[0].url).toContain("/api/runtime/team-templates/compose");
    expect(calls[0].url).toMatch(/\/api\/runtime\/team-templates\/compose$/);
    expect(calls[0].init?.method).toBe("POST");
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      prompt: "Design a new review team.",
      provider: "mdkj",
      model: "gpt-6.3-astra",
    });
  });

  it("starts a Run with an encoded id, expected version, idempotency key, and signal", async () => {
    const controller = new AbortController();
    const response = await startRuntimeTeamRun(
      "run/one?view=detail",
      { expected_version: 1 },
      {
        idempotencyKey: " start-run-1 ",
        signal: controller.signal,
      },
    );

    expect(calls[0].url).toContain(
      "/api/runtime/team-runs/run%2Fone%3Fview%3Ddetail/start",
    );
    expect(calls[0].init?.method).toBe("POST");
    expect(calls[0].init?.headers).toEqual({
      Accept: "application/json",
      "Content-Type": "application/json",
      "Idempotency-Key": "start-run-1",
    });
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      expected_version: 1,
    });
    expect(calls[0].init?.signal).toBe(controller.signal);
    expect(response).toEqual({
      run: {
        id: "run/one",
        status: "active",
      },
      capabilities: { run_start: "supported" },
      request_id: "request-start-1",
      operation_id: "op-start-1",
      operation: {
        id: "op-start-1",
        kind: "team_run.start",
        status: "completed",
        run_id: "run/one",
        event_seq: 3,
        request_id: "request-start-1",
      },
    });
  });

  it("requires a non-empty idempotency key before sending a Start request", async () => {
    await expect(
      startRuntimeTeamRun(
        "run/one",
        { expected_version: 1 },
        {
          idempotencyKey: "  ",
        },
      ),
    ).rejects.toThrow("idempotencyKey is required");
    expect(calls).toHaveLength(0);
  });

  it("requires a non-empty idempotency key before sending a draft request", async () => {
    await expect(
      createRuntimeTeamRunDraft({ goal: "Review" }, { idempotencyKey: "  " }),
    ).rejects.toThrow("idempotencyKey is required");
    expect(calls).toHaveLength(0);
  });

  it("resolves server capabilities and exposes verified Run lifecycle clients", () => {
    const capabilities = {
      run_start: "supported",
      run_pause: "unsupported",
      run_resume: "unsupported",
      run_cancel: "unsupported",
    };

    expect(
      isRuntimeTeamProductCapabilitySupported(capabilities, "run_start"),
    ).toBe(true);
    expect(
      isRuntimeTeamProductCapabilitySupported(
        { ...capabilities, run_draft_read: "supported" },
        "run_draft_read",
      ),
    ).toBe(true);
    expect(runtimeTeamApi).toHaveProperty("startRuntimeTeamRun");
    expect(runtimeTeamApi).toHaveProperty("pauseRuntimeTeamRun");
    expect(runtimeTeamApi).toHaveProperty("resumeRuntimeTeamRun");
    expect(runtimeTeamApi).toHaveProperty("cancelRuntimeTeamRun");
    expect(runtimeTeamApi).toHaveProperty("retryRuntimeTeamRun");
    expect(runtimeTeamApi).toHaveProperty("replanRuntimeTeamRun");
    expect(runtimeTeamApi).toHaveProperty("listRuntimeTeamRunEvents");
    expect(runtimeTeamApi).toHaveProperty("listRuntimeTeamRunGates");
    expect(runtimeTeamApi).toHaveProperty("getRuntimeTeamRunBudget");
    expect(runtimeTeamApi).toHaveProperty("listRuntimeTeamRunAttempts");
    expect(runtimeTeamApi).toHaveProperty("streamRuntimeTeamEvents");
  });
});
