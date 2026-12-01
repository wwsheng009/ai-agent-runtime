import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  deleteRuntimeTeamRunArtifact,
  downloadRuntimeTeamRunArtifact,
  listRuntimeTeamRunArtifacts,
  pruneRuntimeTeamRunArtifacts,
  uploadRuntimeTeamRunArtifact,
} from "@/api/runtime/teams";
import { RuntimeApiError } from "@/api/runtime/shared";

describe("Team Run artifact Runtime API", () => {
  const originalFetch = globalThis.fetch;
  let calls: Array<{ url: string; init?: RequestInit }> = [];

  beforeEach(() => {
    calls = [];
    globalThis.fetch = vi.fn(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push({ url: String(input), init });
        return new Response(
          JSON.stringify({
            run_id: "run/one",
            artifacts: [],
            count: 0,
            policy: {
              enabled: true,
              max_file_bytes: 1024,
              max_run_bytes: 4096,
              standard_retention_seconds: 2592000,
              ephemeral_retention_seconds: 86400,
            },
            artifact: {
              id: "tart_1",
              run_id: "run/one",
              name: "evidence.txt",
              media_type: "text/plain",
              bytes: 8,
              sha256: "hash",
              retention_class: "standard",
              visibility: "run_owner",
              created_by: "owner",
              created_at: "2026-11-27T00:00:00Z",
              expired: false,
              downloadable: true,
            },
            replayed: false,
            prune: { pruned: 1, bytes_reclaimed: 8, limit: 50 },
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

  it("lists artifacts with an encoded Run ID and limit", async () => {
    await listRuntimeTeamRunArtifacts("run/one", { limit: 25 });

    expect(calls[0].url).toContain(
      "/api/runtime/team-runs/run%2Fone/artifacts?limit=25",
    );
    expect(calls[0].init?.method).toBeUndefined();
  });

  it("uploads one multipart file with idempotency and metadata", async () => {
    const file = new File(["evidence"], "evidence.txt", {
      type: "text/plain",
    });
    await uploadRuntimeTeamRunArtifact(
      "run/one",
      {
        file,
        taskId: "task-1",
        retentionClass: "ephemeral",
      },
      { idempotencyKey: " upload-1 " },
    );

    expect(calls[0].url).toContain("/api/runtime/team-runs/run%2Fone/artifacts");
    expect(calls[0].init?.method).toBe("POST");
    expect(calls[0].init?.headers).toMatchObject({
      "Idempotency-Key": "upload-1",
    });
    const body = calls[0].init?.body as FormData;
    expect(body).toBeInstanceOf(FormData);
    expect((body.get("file") as File).name).toBe("evidence.txt");
    expect(body.get("task_id")).toBe("task-1");
    expect(body.get("retention_class")).toBe("ephemeral");
  });

  it("refuses an empty upload idempotency key", async () => {
    await expect(
      uploadRuntimeTeamRunArtifact(
        "run/one",
        { file: new File(["x"], "x.txt") },
        { idempotencyKey: " " },
      ),
    ).rejects.toThrow("idempotencyKey is required");
  });

  it("downloads a blob and parses the RFC 5987 filename", async () => {
    globalThis.fetch = vi.fn(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        calls.push({ url: String(input), init });
        return new Response(new TextEncoder().encode("evidence"), {
          status: 200,
          headers: {
            "Content-Type": "text/plain",
            "Content-Disposition":
              "attachment; filename*=UTF-8''evidence%20final.txt",
          },
        });
      },
    ) as typeof fetch;

    const downloaded = await downloadRuntimeTeamRunArtifact(
      "run/one",
      "tart/1",
    );

    expect(calls[0].url).toContain(
      "/api/runtime/team-runs/run%2Fone/artifacts/tart%2F1/download",
    );
    expect(downloaded.filename).toBe("evidence final.txt");
    expect(downloaded.mediaType).toBe("text/plain");
    expect(downloaded.blob.size).toBe("evidence".length);
    expect(downloaded.blob.type).toBe("text/plain");
  });

  it("surfaces a tombstoned download as RuntimeApiError", async () => {
    globalThis.fetch = vi.fn(
      async () =>
        new Response(JSON.stringify({ code: "TEAM_RUN_ARTIFACT_DELETED" }), {
          status: 410,
          headers: { "Content-Type": "application/json" },
        }),
    ) as typeof fetch;

    await expect(
      downloadRuntimeTeamRunArtifact("run/one", "tart_1"),
    ).rejects.toBeInstanceOf(RuntimeApiError);
  });

  it("deletes one artifact and prunes with an encoded Run ID", async () => {
    await deleteRuntimeTeamRunArtifact("run/one", "tart/1");
    await pruneRuntimeTeamRunArtifacts("run/one", { limit: 10 });

    expect(calls[0].url).toContain(
      "/api/runtime/team-runs/run%2Fone/artifacts/tart%2F1",
    );
    expect(calls[0].init?.method).toBe("DELETE");
    expect(calls[1].url).toContain(
      "/api/runtime/team-runs/run%2Fone/artifacts/prune?limit=10",
    );
    expect(calls[1].init?.method).toBe("POST");
  });
});
