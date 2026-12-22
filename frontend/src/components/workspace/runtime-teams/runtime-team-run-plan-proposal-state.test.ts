import { describe, expect, it } from "vitest";

import type {
  RuntimeTeamPlanConfig,
  RuntimeTeamRunPlanProposalResponse,
} from "@/types/runtime";

import {
  buildTeamRunPlanProposalRequest,
  canApplyTeamRunPlanProposal,
  isGoalDrivenTeamRun,
  teamRunPlanProposalConfig,
  teamRunPlanProposalStale,
  teamRunPlanningMode,
  validateTeamRunPlanProposalInstruction,
} from "./runtime-team-run-plan-proposal-state";

const planConfig: RuntimeTeamPlanConfig = {
  schema_version: 1,
  goal: "Ship",
  template_key: "engineering",
  workflow_key: "goal-driven",
  role_assignments: [{ role: "lead", member_key: "lead", capacity: 1 }],
  tasks: [
    {
      id: "build",
      task_key: "build",
      phase_key: "build",
      phase_name: "Build",
      role: "lead",
      assignee: "lead",
      goal: "Build it",
      required: true,
      priority: 1,
    },
  ],
  limits: {
    max_tasks: 10,
    max_dynamic_tasks: 0,
    max_fix_cycles: 0,
    max_replan_cycles: 1,
  },
};

function proposalResponse(
  overrides: Partial<RuntimeTeamRunPlanProposalResponse> = {},
): RuntimeTeamRunPlanProposalResponse {
  return {
    proposal: {
      schema_version: 1,
      plan_config: planConfig,
      valid: true,
      provenance: {
        request_id: "req-1",
        adapter: "llm-lead-plan-v1",
        provider: "mdkj",
        model: "gpt-6",
        reasoning_effort: "high",
        base_run_version: 5,
        base_snapshot_checksum: "snapshot-checksum",
      },
      content_hash: "proposal-hash",
    },
    canonical_proposal: {
      schema_version: 1,
      plan_config: planConfig,
      content_hash: "proposal-hash",
    },
    valid: true,
    findings: [],
    provenance: {
      request_id: "req-1",
      adapter: "llm-lead-plan-v1",
      provider: "mdkj",
      model: "gpt-6",
      reasoning_effort: "high",
      base_run_version: 5,
      base_snapshot_checksum: "snapshot-checksum",
    },
    base_run_version: 5,
    base_snapshot_checksum: "snapshot-checksum",
    planner: {
      adapter: "llm-lead-plan-v1",
      tools_enabled: false,
      skills_enabled: false,
      persisted: false,
    },
    ...overrides,
  };
}

describe("runtime team run plan proposal state", () => {
  it("detects goal_driven planning mode from the frozen Template snapshot", () => {
    expect(
      isGoalDrivenTeamRun({
        config_snapshot: {
          template_config: { planning_mode: "goal_driven" },
        },
      }),
    ).toBe(true);
    expect(
      teamRunPlanningMode({
        config_snapshot: { template_config: { planning_mode: "WORKFLOW" } },
      }),
    ).toBe("workflow");
    expect(teamRunPlanningMode({ config_snapshot: {} })).toBe("workflow");
  });

  it("validates and trims the proposal request", () => {
    expect(validateTeamRunPlanProposalInstruction("x".repeat(4097))).toBe(
      "too_long",
    );
    expect(validateTeamRunPlanProposalInstruction("short")).toBeNull();
    expect(
      buildTeamRunPlanProposalRequest({
        expectedVersion: 5,
        instruction: " focus on review ",
        provider: " mdkj ",
        model: "",
        reasoningEffort: " high ",
      }),
    ).toEqual({
      expected_version: 5,
      instruction: "focus on review",
      provider: "mdkj",
      reasoning_effort: "high",
    });
  });

  it("only allows applying valid canonical proposals for the current Run base", () => {
    const run = { version: 5, snapshot_checksum: "snapshot-checksum" };
    const response = proposalResponse();

    expect(canApplyTeamRunPlanProposal(response, run)).toBe(true);
    expect(teamRunPlanProposalConfig(response)).toEqual(planConfig);

    expect(
      canApplyTeamRunPlanProposal({ ...response, canonical_proposal: null }, run),
    ).toBe(false);
    expect(canApplyTeamRunPlanProposal({ ...response, valid: false }, run)).toBe(
      false,
    );
    expect(
      canApplyTeamRunPlanProposal(
        {
          ...response,
          findings: [
            {
              path: "plan_config.tasks",
              code: "invalid_task",
              message: "bad task",
              severity: "error",
            },
          ],
        },
        run,
      ),
    ).toBe(false);
    expect(
      canApplyTeamRunPlanProposal(response, {
        version: 6,
        snapshot_checksum: "snapshot-checksum",
      }),
    ).toBe(false);
    expect(
      teamRunPlanProposalStale(response, {
        version: 5,
        snapshot_checksum: "other-checksum",
      }),
    ).toBe(true);
  });
});
