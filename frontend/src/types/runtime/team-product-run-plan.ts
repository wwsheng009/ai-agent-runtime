import type { RuntimeTeamRun } from "./team-product-runs";
import type { RuntimeTeamRunCapabilities } from "./team-product-core";
import type { RuntimeTeamPlanConfig } from "./team-product-plans";

export type RuntimeTeamRunPlanEdit = {
  id: string;
  run_id: string;
  revision: number;
  source: "bound_revision" | "compiled" | "manual" | string;
  plan_id?: string;
  plan_revision?: number;
  plan_content_hash?: string;
  plan_config: RuntimeTeamPlanConfig;
  content_hash: string;
  created_by: string;
  created_at: string;
};

export type RuntimeTeamRunExecutionSnapshot = {
  run_id: string;
  snapshot_id: string;
  schema_version: number;
  snapshot: Record<string, unknown>;
  checksum: string;
  frozen_by: string;
  frozen_at: string;
};

export type RuntimeTeamRunPlanResponse = {
  run: RuntimeTeamRun;
  plan_edit?: RuntimeTeamRunPlanEdit | null;
  execution_snapshot?: RuntimeTeamRunExecutionSnapshot | null;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeBindTeamRunPlanRequest = {
  expected_version: number;
  source?: "bound_revision" | "compiled";
  plan_id?: string;
  plan_revision?: number;
  blueprint_id?: string;
  blueprint_version?: number;
  goal?: string;
};

export type RuntimeUpdateTeamRunPlanRequest = {
  expected_version: number;
  plan: RuntimeTeamPlanConfig;
};
