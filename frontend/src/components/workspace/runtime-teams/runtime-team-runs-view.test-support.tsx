/* eslint react-refresh/only-export-components: off */

import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MemoryRouter, useSearchParams } from "react-router-dom";

import { RuntimeApiError } from "@/api/runtime/shared";
import type {
  RuntimeTeamProductCapabilities,
  RuntimeTeamRun,
} from "@/types/runtime";

import { RuntimeTeamRunsView } from "./runtime-team-runs-view";

export { MemoryRouter, RuntimeApiError, RuntimeTeamRunsView };

export const draftRun: RuntimeTeamRun = {
  id: "run-draft-1",
  owner_id: "owner-1",
  workspace_id: "workspace-1",
  goal: "Review the change",
  status: "draft",
  phase: "draft",
  snapshot_schema_version: 1,
  config_snapshot: {
    roles: ["reviewer"],
    members: [
      {
        id: "member-1",
        name: "Reviewer",
        profile: "secret-profile-must-not-render",
        session_id: "secret-session-must-not-render",
      },
    ],
    tasks: [
      {
        id: "task-1",
        title: "Review the change",
        goal: "Check the immutable snapshot.",
      },
    ],
  },
  snapshot_checksum: "snapshot-checksum",
  version: 7,
  event_seq: 0,
  summary_state: "not_applicable",
  created_at: "2026-11-22T12:00:00Z",
};

export const readyPreflight = {
  run_id: draftRun.id,
  version: draftRun.version,
  status: "draft",
  phase: "draft",
  snapshot_schema_version: 1,
  ready: true,
  blocker_count: 0,
  warning_count: 0,
  info_count: 0,
  findings: [],
  blockers: [],
  warnings: [],
  infos: [],
  route_preview_capability: "disabled",
};

export const readyPromptPreview = {
  run_id: draftRun.id,
  version: draftRun.version,
  task_id: "task-1",
  effective_prompt:
    "## Team goal\nReview the change\n\n## Task specification\nTask type: verify",
  manifest: {
    composer_version: "team-prompt-composer/v1",
    sections: [
      {
        key: "team_goal",
        source: "team_run.snapshot.goal",
        hash: "hash-goal",
        included: true,
        truncated: false,
        chars: 18,
        estimated_tokens: 5,
      },
      {
        key: "task_spec",
        source: "team_run.snapshot.config.tasks[]",
        hash: "hash-task",
        included: true,
        truncated: false,
        chars: 32,
        estimated_tokens: 8,
      },
    ],
    unavailable_sections: [
      {
        key: "profile_role",
        source: "team_run.snapshot.config.members[].profile",
        reason: "teammate_profile_not_frozen_in_run_snapshot",
      },
    ],
    total_estimated_tokens: 13,
    model_route: {},
    tool_policy: { source: "team_run.snapshot.config" },
    skill_policy: { source: "team_run.snapshot.config" },
    profile_version_pinned: false,
  },
  capabilities: { run_prompt_preview: "supported" },
};

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

export function Harness({
  initialEntry,
  run = draftRun,
  runStartCapability,
  runPreflightCapability,
  runPromptPreviewCapability = "unsupported",
  extraCapabilities = {},
}: {
  initialEntry: string;
  run?: RuntimeTeamRun;
  runStartCapability: string;
  runPreflightCapability: string;
  runPromptPreviewCapability?: string;
  extraCapabilities?: RuntimeTeamProductCapabilities;
}) {
  const [runs, setRuns] = useState([run]);

  return (
    <MemoryRouter initialEntries={[initialEntry]}>
      <RuntimeTeamRunsView
        capabilities={{
          run_draft_create: "unsupported",
          run_start: runStartCapability,
          run_preflight: runPreflightCapability,
          run_prompt_preview: runPromptPreviewCapability,
          worker_session_liveness: "unsupported",
          ...extraCapabilities,
        }}
        error={null}
        isLoading={false}
        onRetry={() => undefined}
        onRunUpdated={(run) =>
          setRuns((current) => {
            const existing = current.findIndex((item) => item.id === run.id);
            if (existing < 0) {
              return [run, ...current];
            }
            return current.map((item) => (item.id === run.id ? run : item));
          })
        }
        runs={runs}
      />
      <SearchParamsProbe />
    </MemoryRouter>
  );
}

export function SearchParamsProbe() {
  const [searchParams] = useSearchParams();
  return (
    <output data-testid="team-run-search">{searchParams.toString()}</output>
  );
}

export let container: HTMLDivElement;
export let root: Root;

type RuntimeTeamRunsMocks = {
  getRuntimeTeamRun: { mockReset: () => unknown };
  getRuntimeTeamRunPreflight: {
    mockReset: () => { mockResolvedValue: (value: unknown) => unknown };
  };
  getRuntimeTeamRunBudget: { mockReset: () => unknown };
  listRuntimeTeamRunAttempts: { mockReset: () => unknown };
  listRuntimeTeamRunEvents: { mockReset: () => unknown };
  listRuntimeTeamRunTasks: {
    mockReset: () => { mockResolvedValue: (value: unknown) => unknown };
  };
  listRuntimeTeamRunTeammates: {
    mockReset: () => { mockResolvedValue: (value: unknown) => unknown };
  };
  listRuntimeTeamRunGates: { mockReset: () => unknown };
  previewRuntimeTeamPrompt: { mockReset: () => unknown };
  startRuntimeTeamRun: {
    mockReset: () => { mockResolvedValue: (value: unknown) => unknown };
  };
  streamRuntimeTeamEvents: { mockReset: () => unknown };
};

export function setupRuntimeTeamRunsTest(mocks: RuntimeTeamRunsMocks) {
  (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  mocks.getRuntimeTeamRun.mockReset();
  mocks.getRuntimeTeamRunPreflight.mockReset().mockResolvedValue({
    run: draftRun,
    run_id: draftRun.id,
    preflight: readyPreflight,
    readiness: true,
    capabilities: {
      run_start: "supported",
      run_preflight: "supported",
      worker_session_liveness: "unsupported",
    },
  });
  mocks.getRuntimeTeamRunBudget.mockReset();
  mocks.listRuntimeTeamRunAttempts.mockReset();
  mocks.listRuntimeTeamRunEvents.mockReset();
  mocks.listRuntimeTeamRunTasks.mockReset().mockResolvedValue({
    run_id: draftRun.id,
    legacy_team_id: "",
    tasks: [],
    count: 0,
    limit: 50,
    capabilities: { run_tasks_read: "supported" },
  });
  mocks.listRuntimeTeamRunTeammates.mockReset().mockResolvedValue({
    run_id: draftRun.id,
    legacy_team_id: "",
    teammates: [],
    count: 0,
    limit: 50,
    capabilities: { run_teammates_read: "supported" },
  });
  mocks.listRuntimeTeamRunGates.mockReset();
  mocks.previewRuntimeTeamPrompt.mockReset();
  mocks.startRuntimeTeamRun.mockReset().mockResolvedValue({
    run: {
      ...draftRun,
      status: "active",
      phase: "running",
      started_at: "2026-11-22T12:01:00Z",
    },
    capabilities: { run_start: "supported" },
  });
  mocks.streamRuntimeTeamEvents.mockReset();
}

export function cleanupRuntimeTeamRunsTest() {
  act(() => root.unmount());
  container.remove();
  document.body.innerHTML = "";
  delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
}

export async function render(
  runStartCapability: string,
  runPreflightCapability = "supported",
  initialEntry = "/workspace?team_view=runs",
  runPromptPreviewCapability = "unsupported",
  run = draftRun,
  extraCapabilities: RuntimeTeamProductCapabilities = {},
) {
  await act(async () => {
    root.render(
      <Harness
        initialEntry={initialEntry}
        run={run}
        runStartCapability={runStartCapability}
        runPreflightCapability={runPreflightCapability}
        runPromptPreviewCapability={runPromptPreviewCapability}
        extraCapabilities={extraCapabilities}
      />,
    );
  });
}
