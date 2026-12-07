import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const profileApi = vi.hoisted(() => ({
  archiveRuntimeTeamProfile: vi.fn(),
  cloneRuntimeBuiltInTeamProfile: vi.fn(),
  cloneRuntimeTeamProfile: vi.fn(),
  createRuntimeTeamProfile: vi.fn(),
  getRuntimeTeamProfile: vi.fn(),
  getRuntimeTeamProfileVersion: vi.fn(),
  listRuntimeTeamProfileVersions: vi.fn(),
  listRuntimeTeamProfiles: vi.fn(),
  publishRuntimeTeamProfile: vi.fn(),
  updateRuntimeTeamProfile: vi.fn(),
}));
const i18n = vi.hoisted(() => ({
  t: (key: string, options?: Record<string, unknown>) =>
    options
      ? `${key} ${Object.values(options).map((value) => String(value)).join(" ")}`
      : key,
}));

vi.mock("@/api/runtime/teams", () => profileApi);
vi.mock("react-i18next", () => ({
  useTranslation: () => i18n,
}));

import { TeamProfilesPanel } from "./team-profiles-panel";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

const profile = {
  id: "profile-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  profile_key: "backend-engineer",
  name: "Backend Engineer",
  status: "draft",
  latest_version: 1,
  created_at: "2026-11-27T00:00:00Z",
  updated_at: "2026-11-27T00:00:00Z",
};

const config = {
  schema_version: 1,
  profile_key: "backend-engineer",
  name: "Backend Engineer",
  role_prompt: "Build reliable services.",
};

const version = {
  id: "version-1",
  profile_id: "profile-1",
  version: 1,
  schema_version: 1,
  config,
  content_hash: "hash-1",
  created_by: "owner-1",
  created_at: "2026-11-27T00:00:00Z",
  published: false,
};

const profileResponse = { profile, version };
const builtIn = {
  built_in: true,
  version: 1,
  config: {
    ...config,
    profile_key: "researcher",
    name: "Researcher",
    description: "Research and summarize evidence.",
  },
};
const clonedResponse = {
  profile: {
    ...profile,
    id: "cloned-profile",
    profile_key: "researcher-custom",
    name: "Researcher Custom",
  },
  version: {
    ...version,
    id: "cloned-version",
    profile_id: "cloned-profile",
    config: {
      ...builtIn.config,
      profile_key: "researcher-custom",
      name: "Researcher Custom",
    },
  },
};

async function flushEffects() {
  await new Promise((resolve) => setTimeout(resolve, 0));
}

describe("TeamProfilesPanel", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    vi.clearAllMocks();
    profileApi.listRuntimeTeamProfiles.mockResolvedValue({
      profiles: [profile],
      built_in_profiles: [builtIn],
    });
    profileApi.getRuntimeTeamProfile.mockResolvedValue(profileResponse);
    profileApi.listRuntimeTeamProfileVersions.mockResolvedValue({
      profile_id: profile.id,
      versions: [version],
      count: 1,
    });
    profileApi.getRuntimeTeamProfileVersion.mockImplementation(
      (_profileId: string, versionNumber: number) =>
        Promise.resolve({
          version: { ...version, version: versionNumber },
        }),
    );
    profileApi.getRuntimeTeamProfile.mockImplementation((profileId: string) =>
      profileId === "cloned-profile"
        ? clonedResponse
        : profileResponse,
    );
    profileApi.publishRuntimeTeamProfile.mockResolvedValue({
      profile: { ...profile, status: "published", published_version: 1 },
      version: { ...version, published: true },
    });
    profileApi.cloneRuntimeBuiltInTeamProfile.mockResolvedValue(clonedResponse);
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  async function renderPanel() {
    act(() => {
      root.render(createElement(TeamProfilesPanel));
    });
    await act(async () => {
      await flushEffects();
    });
  }

  async function openEditor() {
    const editButton = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent?.includes("panels.teamsPanels.profiles.actions.edit"),
    );
    expect(editButton).toBeDefined();
    await act(async () => {
      editButton?.click();
      await flushEffects();
    });
  }

  it("shows workspace Profiles and built-in templates, and clones built-ins", async () => {
    await renderPanel();
    expect(profileApi.listRuntimeTeamProfiles).toHaveBeenCalledTimes(1);
    expect(container.textContent).toContain("Backend Engineer");
    expect(container.textContent).toContain("Researcher");

    const cloneButton = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent?.includes(
          "panels.teamsPanels.profiles.cloneBuiltIn",
        ),
    );
    expect(cloneButton).toBeDefined();
    await act(async () => {
      cloneButton?.click();
      await flushEffects();
    });

    expect(profileApi.cloneRuntimeBuiltInTeamProfile).toHaveBeenCalledWith(
      "researcher",
    );
    expect(container.textContent).toContain("Researcher Custom");
  });

  it("publishes the selected immutable version with the expected version fence", async () => {
    await renderPanel();
    const profileButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent?.includes("Backend Engineer"),
    );
    await act(async () => {
      profileButton?.click();
      await flushEffects();
    });
    await openEditor();

    const publishButton = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent?.includes("panels.teamsPanels.profiles.actions.publish"),
    );
    expect(publishButton).toBeDefined();
    await act(async () => {
      publishButton?.click();
      await flushEffects();
    });

    expect(profileApi.publishRuntimeTeamProfile).toHaveBeenCalledWith(
      "profile-1",
      { expected_version: 1, version: 1 },
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.profiles.publishSucceeded",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.profiles.status.published",
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.profiles.publishedBadge",
    );
  });

  it("loads and displays a read-only field diff for a selected immutable revision", async () => {
    const secondVersion = {
      ...version,
      id: "version-2",
      version: 2,
      config: {
        ...config,
        name: "Backend Engineer v2",
        role_prompt: "Design resilient services.",
      },
      content_hash: "hash-2",
      published: true,
    };
    const latestProfile = {
      ...profile,
      name: "Backend Engineer v2",
      status: "published",
      latest_version: 2,
      published_version: 2,
    };
    profileApi.getRuntimeTeamProfile.mockResolvedValue({
      profile: latestProfile,
      version: secondVersion,
    });
    profileApi.listRuntimeTeamProfileVersions.mockResolvedValue({
      profile_id: profile.id,
      versions: [secondVersion, version],
      count: 2,
    });
    profileApi.getRuntimeTeamProfileVersion.mockResolvedValue({
      version: secondVersion,
    });

    await renderPanel();
    const profileButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent?.includes("Backend Engineer"),
    );
    await act(async () => {
      profileButton?.click();
      await flushEffects();
    });

    const versionButtons = Array.from(
      container.querySelectorAll<HTMLButtonElement>("button"),
    ).filter((button) =>
      button
        .getAttribute("aria-label")
        ?.startsWith("panels.teamsPanels.profiles.inspectVersion"),
    );
    expect(versionButtons).toHaveLength(2);
    await act(async () => {
      versionButtons[0].click();
      await flushEffects();
    });

    expect(profileApi.getRuntimeTeamProfileVersion).toHaveBeenCalledWith(
      "profile-1",
      2,
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    );
    expect(container.textContent).toContain(
      "panels.teamsPanels.profiles.diffTitle",
    );
    expect(container.textContent).toContain("role_prompt");
    expect(container.textContent).toContain("Build reliable services.");
    expect(container.textContent).toContain("Design resilient services.");
    expect(container.textContent).toContain(
      "panels.teamsPanels.profiles.changeKinds.changed",
    );
    expect(container.textContent).toContain("hash-2");
    await openEditor();
    expect(container.querySelector("#team-profile-key")).toHaveProperty(
      "value",
      "backend-engineer",
    );
  });

  it("keeps the latest selected Profile when an older details request resolves late", async () => {
    const secondProfile = {
      ...profile,
      id: "profile-2",
      profile_key: "frontend-engineer",
      name: "Frontend Engineer",
    };
    const secondVersion = {
      ...version,
      id: "version-2",
      profile_id: secondProfile.id,
      config: {
        ...config,
        profile_key: secondProfile.profile_key,
        name: secondProfile.name,
      },
    };
    let resolveFirstProfile:
      | ((response: typeof profileResponse) => void)
      | undefined;
    let resolveFirstVersions:
      | ((response: {
          profile_id: string;
          versions: typeof version[];
          count: number;
        }) => void)
      | undefined;

    profileApi.listRuntimeTeamProfiles.mockResolvedValueOnce({
      profiles: [profile, secondProfile],
      built_in_profiles: [builtIn],
    });
    profileApi.getRuntimeTeamProfile.mockImplementation((profileId: string) =>
      profileId === profile.id
        ? new Promise((resolve) => {
            resolveFirstProfile = resolve;
          })
        : Promise.resolve({
            profile: secondProfile,
            version: secondVersion,
          }),
    );
    profileApi.listRuntimeTeamProfileVersions.mockImplementation(
      (profileId: string) =>
        profileId === profile.id
          ? new Promise((resolve) => {
              resolveFirstVersions = resolve;
            })
          : Promise.resolve({
              profile_id: secondProfile.id,
              versions: [secondVersion],
              count: 1,
            }),
    );

    await renderPanel();
    const profileButtons = Array.from(container.querySelectorAll("button"));
    const firstProfileButton = profileButtons.find((button) =>
      button.textContent?.includes("Backend Engineer"),
    );
    const secondProfileButton = profileButtons.find((button) =>
      button.textContent?.includes("Frontend Engineer"),
    );

    act(() => firstProfileButton?.click());
    act(() => secondProfileButton?.click());
    await act(async () => {
      await flushEffects();
    });

    expect(container.textContent).toContain("Frontend Engineer");
    await openEditor();
    expect(container.querySelector("#team-profile-key")).toHaveProperty(
      "value",
      "frontend-engineer",
    );

    await act(async () => {
      resolveFirstProfile?.(profileResponse);
      resolveFirstVersions?.({
        profile_id: profile.id,
        versions: [version],
        count: 1,
      });
      await flushEffects();
    });

    expect(container.querySelector("#team-profile-key")).toHaveProperty(
      "value",
      "frontend-engineer",
    );
  });

  it("refreshes the catalog and applies the latest response", async () => {
    let resolveRefresh:
      | ((response: {
          profiles: typeof profile[];
          built_in_profiles: typeof builtIn[];
        }) => void)
      | undefined;
    const refreshedProfile = {
      ...profile,
      id: "profile-2",
      profile_key: "refreshed-profile",
      name: "Refreshed Profile",
    };

    profileApi.listRuntimeTeamProfiles.mockReset();
    profileApi.listRuntimeTeamProfiles
      .mockResolvedValueOnce({
        profiles: [profile],
        built_in_profiles: [builtIn],
      })
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveRefresh = resolve;
          }),
      );

    await renderPanel();
    const refreshButton = container.querySelector<HTMLButtonElement>(
      'button[aria-label="panels.teamsPanels.profiles.refresh"]',
    );
    expect(refreshButton).not.toBeNull();

    await act(async () => {
      refreshButton?.click();
      resolveRefresh?.({
        profiles: [refreshedProfile],
        built_in_profiles: [],
      });
      await flushEffects();
    });

    expect(container.textContent).toContain("Refreshed Profile");
    expect(profileApi.listRuntimeTeamProfiles).toHaveBeenCalledTimes(2);
  });

  it("prevents switching Profiles while a mutation is in flight", async () => {
    let resolvePublish:
      | ((response: typeof profileResponse) => void)
      | undefined;
    profileApi.publishRuntimeTeamProfile.mockImplementationOnce(
      () =>
        new Promise<typeof profileResponse>((resolve) => {
          resolvePublish = resolve;
        }),
    );

    await renderPanel();
    const profileButton = Array.from(container.querySelectorAll("button")).find(
      (button) => button.textContent?.includes("Backend Engineer"),
    );
    await act(async () => {
      profileButton?.click();
      await flushEffects();
    });
    await openEditor();

    const publishButton = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent?.includes("panels.teamsPanels.profiles.actions.publish"),
    );
    act(() => publishButton?.click());

    expect(profileButton).toHaveProperty("disabled", true);

    await act(async () => {
      resolvePublish?.({
        profile: { ...profile, status: "published" },
        version: { ...version, published: true },
      });
      await flushEffects();
    });
  });

  it("reports catalog loading errors instead of showing a misleading empty state", async () => {
    profileApi.listRuntimeTeamProfiles.mockRejectedValueOnce(
      new Error("Runtime unavailable"),
    );
    await renderPanel();

    expect(container.textContent).toContain("Runtime unavailable");
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.profiles.empty",
    );
  });
});
