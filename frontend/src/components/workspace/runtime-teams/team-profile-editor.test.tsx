import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string) => key,
  }),
}));

import {
  TeamProfileEditor,
} from "./team-profile-editor";
import {
  createTeamProfileDraft,
  normalizeProfileConfig,
} from "./team-profile-editor-state";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

const version = {
  id: "version-1",
  profile_id: "profile-1",
  version: 1,
  schema_version: 1,
  config: {
    schema_version: 1,
    profile_key: "backend-engineer",
    name: "Backend Engineer",
    role_prompt: "Build reliable services.",
  },
  content_hash: "hash-1",
  created_by: "owner-1",
  created_at: "2026-11-27T00:00:00Z",
  published: false,
};

const profile = {
  id: "profile-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  profile_key: "backend-engineer",
  name: "Backend Engineer",
  status: "draft" as const,
  latest_version: 1,
  created_at: "2026-11-27T00:00:00Z",
  updated_at: "2026-11-27T00:00:00Z",
};

describe("TeamProfileEditor", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  it("creates an independent schema-aware draft with safe policy defaults", () => {
    const source = createTeamProfileDraft({
      schema_version: 1,
      profile_key: "backend-engineer",
      name: "Backend Engineer",
      responsibilities: ["ship services"],
      tool_policy: { allowlist: ["read_file"], inherit_team_policy: true },
    });

    expect(source.schema_version).toBe(1);
    expect(source.profile_key).toBe("backend-engineer");
    expect(source.tool_policy).toEqual({
      allowlist: ["read_file"],
      denylist: [],
      inherit_team_policy: true,
    });
    expect(source.output_contract?.format).toBe("markdown");

    source.responsibilities?.push("review changes");
    expect(source.responsibilities).toEqual(["ship services", "review changes"]);
  });

  it("normalizes editable lists and optional model fields without changing the schema", () => {
    const normalized = normalizeProfileConfig({
      schema_version: 1,
      profile_key: "  backend-engineer ",
      name: " Backend Engineer ",
      responsibilities: [" ship services ", "", "review"],
      model_preference: {
        provider: "  ",
        model: "  gpt-test  ",
        reasoning_effort: " high ",
      },
      context_policy: {
        include_task_context: true,
        max_context_budget: 120000,
      },
    });

    expect(normalized).toMatchObject({
      schema_version: 1,
      profile_key: "backend-engineer",
      name: "Backend Engineer",
      responsibilities: ["ship services", "review"],
      model_preference: {
        provider: undefined,
        model: "gpt-test",
        reasoning_effort: "high",
      },
    });
    expect(normalized.context_policy?.max_context_budget).toBe(120000);
    expect(
      normalizeProfileConfig({
        schema_version: 1,
        profile_key: "backend-engineer",
        name: "Backend Engineer",
        context_policy: { max_context_budget: 0 },
      }).context_policy?.max_context_budget,
    ).toBe(0);
  });

  it("rejects an empty new Profile before invoking save", () => {
    const onSave = vi.fn();
    act(() => {
      root.render(
        createElement(TeamProfileEditor, {
          error: null,
          isBusy: false,
          onArchive: vi.fn(),
          onCancel: vi.fn(),
          onClone: vi.fn(),
          onPublish: vi.fn(),
          onSave,
          profile: null,
          statusMessage: null,
          version: null,
        }),
      );
    });

    const saveButton = Array.from(container.querySelectorAll("button")).find(
      (button) =>
        button.textContent?.includes("panels.teamsPanels.profiles.actions.create"),
    );
    expect(saveButton).not.toBeUndefined();
    act(() => saveButton?.click());

    expect(onSave).not.toHaveBeenCalled();
    expect(container.textContent).toContain(
      "panels.teamsPanels.profiles.validation.profileKey",
    );
    const profileKeyInput = container.querySelector(
      'input[placeholder="panels.teamsPanels.profiles.fields.profileKeyPlaceholder"]',
    );
    expect(profileKeyInput?.getAttribute("aria-invalid")).toBe("true");
    expect(profileKeyInput?.getAttribute("aria-describedby")).toBe(
      "team-profile-key-description team-profile-key-error",
    );
    expect(profileKeyInput?.hasAttribute("required")).toBe(true);
    expect(document.activeElement).toBe(container.querySelector('[role="alert"]'));
    expect(
      container.querySelector('[role="alert"] a')?.getAttribute("href"),
    ).toBe("#team-profile-key");
  });

  it("disables all editing controls for archived Profiles", () => {
    act(() => {
      root.render(
        createElement(TeamProfileEditor, {
          error: null,
          isBusy: false,
          onArchive: vi.fn(),
          onCancel: vi.fn(),
          onClone: vi.fn(),
          onPublish: vi.fn(),
          onSave: vi.fn(),
          profile: { ...profile, status: "archived" },
          statusMessage: null,
          version,
        }),
      );
    });

    expect(container.querySelector("fieldset[disabled]")).not.toBeNull();
    expect(
      container
        .querySelector(
          'button[aria-label="panels.teamsPanels.profiles.fields.outputFormat"]',
        )
        ?.hasAttribute("disabled"),
    ).toBe(true);
    expect(container.textContent).toContain(
      "panels.teamsPanels.profiles.editor.immutability",
    );
    expect(container.textContent).not.toContain(
      "panels.teamsPanels.profiles.actions.publish",
    );
  });

  it("locks editing controls while a Profile mutation is in flight", () => {
    act(() => {
      root.render(
        createElement(TeamProfileEditor, {
          error: null,
          isBusy: true,
          onArchive: vi.fn(),
          onCancel: vi.fn(),
          onClone: vi.fn(),
          onPublish: vi.fn(),
          onSave: vi.fn(),
          profile,
          statusMessage: null,
          version,
        }),
      );
    });

    expect(container.querySelector("fieldset[disabled]")).not.toBeNull();
    expect(
      container
        .querySelector(
          'button[aria-label="panels.teamsPanels.profiles.fields.outputFormat"]',
        )
        ?.hasAttribute("disabled"),
    ).toBe(true);
    expect(
      Array.from(container.querySelectorAll("button")).some(
        (button) =>
          button.textContent?.includes(
            "panels.teamsPanels.profiles.actions.save",
          ) && button.hasAttribute("disabled"),
      ),
    ).toBe(true);
  });

  it("keeps the stable profile key editable only while creating a Profile", () => {
    const renderEditor = (currentProfile: typeof profile | null) => {
      act(() => {
        root.render(
          createElement(TeamProfileEditor, {
            error: null,
            isBusy: false,
            onArchive: vi.fn(),
            onCancel: vi.fn(),
            onClone: vi.fn(),
            onPublish: vi.fn(),
            onSave: vi.fn(),
            profile: currentProfile,
            statusMessage: null,
            version: currentProfile ? version : null,
          }),
        );
      });
    };

    renderEditor(null);
    const profileKeyInput = container.querySelector(
      'input[placeholder="panels.teamsPanels.profiles.fields.profileKeyPlaceholder"]',
    );
    expect(profileKeyInput).not.toBeNull();
    expect(profileKeyInput).not.toHaveProperty("disabled", true);

    renderEditor(profile);
    const existingProfileKeyInput = container.querySelector(
      'input[placeholder="panels.teamsPanels.profiles.fields.profileKeyPlaceholder"]',
    );
    expect(existingProfileKeyInput).toHaveProperty("disabled", true);
  });
});
