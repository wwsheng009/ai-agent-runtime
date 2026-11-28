import {
  archiveRuntimeTeamProfile,
  cloneRuntimeBuiltInTeamProfile,
  cloneRuntimeTeamProfile,
  createRuntimeTeamProfile,
  getRuntimeTeamProfile,
  getRuntimeTeamProfileVersion,
  listRuntimeTeamProfileVersions,
  listRuntimeTeamProfiles,
  publishRuntimeTeamProfile,
  updateRuntimeTeamProfile,
} from "@/api/runtime/teams";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const profileConfig = {
  schema_version: 1,
  profile_key: "backend-engineer",
  name: "Backend Engineer",
  description: "Backend services",
  role_prompt: "Implement the assigned backend change.",
};

function profileResponse() {
  return {
    profile: {
      id: "profile-1",
      owner_id: "owner-1",
      workspace_id: "workspace-1",
      profile_key: "backend-engineer",
      name: "Backend Engineer",
      status: "draft",
      latest_version: 1,
      created_at: "2026-11-27T00:00:00Z",
      updated_at: "2026-11-27T00:00:00Z",
    },
    version: {
      id: "version-1",
      profile_id: "profile-1",
      version: 1,
      schema_version: 1,
      config: profileConfig,
      content_hash: "hash-1",
      created_by: "owner-1",
      created_at: "2026-11-27T00:00:00Z",
      published: false,
    },
  };
}

describe("Runtime Team Profile API", () => {
  const originalFetch = globalThis.fetch;
  let calls: Array<{ url: string; init?: RequestInit }> = [];

  beforeEach(() => {
    calls = [];
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init });
      const url = String(input);
      const payload = url.endsWith("/versions/2")
        ? { version: { ...profileResponse().version, version: 2 }, request_id: "request-2" }
        : url.endsWith("/versions")
          ? { profile_id: "profile-1", versions: [profileResponse().version], count: 1 }
          : url.endsWith("/archive")
            ? { profile_id: "profile-1", archived: true }
            : url.includes("/team-profiles")
              ? profileResponse()
              : {};
      return new Response(JSON.stringify(payload), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }) as typeof fetch;
  });

  afterEach(() => {
    globalThis.fetch = originalFetch;
  });

  it("lists scoped profiles and built-in templates with query and cancellation", async () => {
    const controller = new AbortController();
    await listRuntimeTeamProfiles({
      limit: 20,
      status: "draft",
      signal: controller.signal,
    });

    expect(calls[0].url).toContain(
      "/api/runtime/team-profiles?limit=20&status=draft",
    );
    expect(calls[0].init?.headers).toEqual({ Accept: "application/json" });
    expect(calls[0].init?.signal).toBe(controller.signal);
  });

  it("keeps profile config typed and sends only the profile document", async () => {
    await createRuntimeTeamProfile({ config: profileConfig });
    expect(calls[0].init?.method).toBe("POST");
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      config: profileConfig,
    });

    await updateRuntimeTeamProfile("profile/1", {
      expected_version: 1,
      config: { ...profileConfig, name: "Backend Engineer v2" },
    });
    expect(calls[1].url).toContain("/api/runtime/team-profiles/profile%2F1");
    expect(calls[1].init?.method).toBe("PUT");
    expect(JSON.parse(String(calls[1].init?.body))).toEqual({
      expected_version: 1,
      config: { ...profileConfig, name: "Backend Engineer v2" },
    });
  });

  it("covers immutable versions and lifecycle endpoints", async () => {
    await getRuntimeTeamProfile("profile-1");
    await listRuntimeTeamProfileVersions("profile-1");
    const version = await getRuntimeTeamProfileVersion("profile-1", 2);
    expect(version.version.version).toBe(2);

    await publishRuntimeTeamProfile("profile-1", {
      expected_version: 1,
      version: 1,
    });
    await cloneRuntimeTeamProfile("profile-1", {
      source_version: 1,
      profile_key: "backend-engineer-copy",
    });
    await cloneRuntimeBuiltInTeamProfile("backend-engineer", {
      name: "My Backend Engineer",
    });
    await archiveRuntimeTeamProfile("profile-1");

    expect(calls.map((call) => call.url)).toEqual([
      "/api/runtime/team-profiles/profile-1",
      "/api/runtime/team-profiles/profile-1/versions",
      "/api/runtime/team-profiles/profile-1/versions/2",
      "/api/runtime/team-profiles/profile-1/publish",
      "/api/runtime/team-profiles/profile-1/clone",
      "/api/runtime/team-profiles/builtins/backend-engineer/clone",
      "/api/runtime/team-profiles/profile-1/archive",
    ].map((path) => expect.stringContaining(path)));
    expect(JSON.parse(String(calls[3].init?.body))).toEqual({
      expected_version: 1,
      version: 1,
    });
    expect(JSON.parse(String(calls[5].init?.body))).toEqual({
      name: "My Backend Engineer",
    });
  });
});
