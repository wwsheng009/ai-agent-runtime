import type {
  RuntimeProposeTeamRunPlanRequest,
  RuntimeTeamPlanConfig,
  RuntimeTeamPlanFinding,
  RuntimeTeamRun,
  RuntimeTeamRunPlanProposalResponse,
} from "@/types/runtime";

export const teamRunPlanProposalInstructionLimit = 4096;

export type TeamRunPlanProposalInstructionError = "too_long" | null;

export function validateTeamRunPlanProposalInstruction(
  instruction: string,
): TeamRunPlanProposalInstructionError {
  if (Array.from(instruction.trim()).length > teamRunPlanProposalInstructionLimit) {
    return "too_long";
  }
  return null;
}

export function teamRunPlanningMode(
  run: Pick<RuntimeTeamRun, "config_snapshot">,
): string {
  const snapshot = run.config_snapshot;
  if (!snapshot || typeof snapshot !== "object") {
    return "workflow";
  }
  const templateConfig = (snapshot as Record<string, unknown>).template_config;
  if (
    !templateConfig ||
    typeof templateConfig !== "object" ||
    Array.isArray(templateConfig)
  ) {
    return "workflow";
  }
  const mode = (templateConfig as Record<string, unknown>).planning_mode;
  if (typeof mode !== "string" || !mode.trim()) {
    return "workflow";
  }
  return mode.trim().toLowerCase();
}

export function isGoalDrivenTeamRun(
  run: Pick<RuntimeTeamRun, "config_snapshot">,
): boolean {
  return teamRunPlanningMode(run) === "goal_driven";
}

export function buildTeamRunPlanProposalRequest(input: {
  expectedVersion: number;
  instruction?: string;
  provider?: string;
  model?: string;
  reasoningEffort?: string;
}): RuntimeProposeTeamRunPlanRequest {
  const request: RuntimeProposeTeamRunPlanRequest = {
    expected_version: input.expectedVersion,
  };
  const instruction = input.instruction?.trim() ?? "";
  const provider = input.provider?.trim() ?? "";
  const model = input.model?.trim() ?? "";
  const reasoningEffort = input.reasoningEffort?.trim() ?? "";
  if (instruction) request.instruction = instruction;
  if (provider) request.provider = provider;
  if (model) request.model = model;
  if (reasoningEffort) request.reasoning_effort = reasoningEffort;
  return request;
}

export function teamRunPlanProposalFindings(
  response: RuntimeTeamRunPlanProposalResponse,
): RuntimeTeamPlanFinding[] {
  return [...(response.findings ?? []), ...(response.proposal?.findings ?? [])];
}

export function hasBlockingTeamRunPlanFinding(
  findings: RuntimeTeamPlanFinding[],
): boolean {
  return findings.some((finding) => {
    const severity = finding.severity.trim().toLowerCase();
    return severity === "error" || severity === "blocker";
  });
}

export function teamRunPlanProposalStale(
  response: RuntimeTeamRunPlanProposalResponse,
  run: Pick<RuntimeTeamRun, "version" | "snapshot_checksum">,
): boolean {
  if (response.base_run_version !== run.version) {
    return true;
  }
  return Boolean(
    response.base_snapshot_checksum &&
      run.snapshot_checksum &&
      response.base_snapshot_checksum !== run.snapshot_checksum,
  );
}

export function canApplyTeamRunPlanProposal(
  response: RuntimeTeamRunPlanProposalResponse | null | undefined,
  run: Pick<RuntimeTeamRun, "version" | "snapshot_checksum">,
): boolean {
  if (!response || response.valid !== true) {
    return false;
  }
  if (!response.canonical_proposal) {
    return false;
  }
  if (!response.proposal?.plan_config) {
    return false;
  }
  if (teamRunPlanProposalStale(response, run)) {
    return false;
  }
  return !hasBlockingTeamRunPlanFinding(teamRunPlanProposalFindings(response));
}

export function teamRunPlanProposalConfig(
  response: RuntimeTeamRunPlanProposalResponse,
): RuntimeTeamPlanConfig | null {
  const canonical = response.canonical_proposal;
  if (canonical && typeof canonical === "object") {
    const candidate = canonical.plan_config;
    if (candidate && typeof candidate === "object" && !Array.isArray(candidate)) {
      return candidate as RuntimeTeamPlanConfig;
    }
  }
  return response.proposal?.plan_config ?? null;
}
