import type { RuntimeTeamRun } from "./team-product-runs";
import type { RuntimeTeamRunCapabilities } from "./team-product-core";
import type { RuntimeTeamPlanConfig } from "./team-product-plans";

export type RuntimeTeamPlanFinding = {
  path: string;
  code: string;
  message: string;
  severity: string;
};

export type RuntimeLeadPlanProvenance = {
  request_id: string;
  adapter: string;
  provider: string;
  model: string;
  reasoning_effort: string;
  base_run_version: number;
  base_snapshot_checksum: string;
  template_key?: string;
  template_revision_id?: string;
  template_content_hash?: string;
  lead_role_name?: string;
  trace_id?: string;
};

export type RuntimeLeadPlanProposal = {
  schema_version: number;
  plan_config: RuntimeTeamPlanConfig;
  rationale?: string[];
  questions?: string[];
  findings?: RuntimeTeamPlanFinding[];
  valid: boolean;
  provenance: RuntimeLeadPlanProvenance;
  content_hash: string;
};

export type RuntimeTeamRunPlanProposalPlanner = {
  adapter: string;
  tools_enabled: boolean;
  skills_enabled: boolean;
  persisted: boolean;
};

export type RuntimeTeamRunPlanProposalResponse = {
  proposal: RuntimeLeadPlanProposal;
  canonical_proposal?: Record<string, unknown> | null;
  valid: boolean;
  findings: RuntimeTeamPlanFinding[];
  provenance: RuntimeLeadPlanProvenance;
  base_run_version: number;
  base_snapshot_checksum: string;
  capabilities?: RuntimeTeamRunCapabilities;
  planner: RuntimeTeamRunPlanProposalPlanner;
  request_id?: string;
};

export type RuntimeTeamRunPlanResponse = {
  run: RuntimeTeamRun;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeUpdateTeamRunPlanRequest = {
  expected_version: number;
  plan: RuntimeTeamPlanConfig;
  proposal_hash?: string;
};

export type RuntimeProposeTeamRunPlanRequest = {
  expected_version: number;
  instruction?: string;
  provider?: string;
  model?: string;
  reasoning_effort?: string;
};
