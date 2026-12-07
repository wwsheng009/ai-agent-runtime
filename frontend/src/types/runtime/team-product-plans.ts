import type { RuntimeTeamProductCapabilities } from "./team-product-core";
import type { RuntimeTeammateProfile } from "./team-profiles";

export type RuntimeTeamPlan = {
  id: string;
  owner_id: string;
  workspace_id: string;
  blueprint_definition_id: string;
  blueprint_version: number;
  goal: string;
  status: "compiled" | string;
  latest_revision: number;
  created_at: string;
  updated_at: string;
};

export type RuntimeTeamPlanResolvedProfileReference = {
  path: string;
  profile_key: string;
  profile_id: string;
  version_id: string;
  version: number;
  content_hash: string;
  config: RuntimeTeammateProfile;
};

export type RuntimeTeamPlanResolvedWorkflowReference = {
  path: string;
  workflow_key: string;
  workflow_id: string;
  version_id: string;
  version: number;
  content_hash: string;
  config: Record<string, unknown>;
};

export type RuntimeTeamPlanRoleAssignment = {
  role: string;
  member_key: string;
  capacity: number;
};

export type RuntimeTeamPlanTask = {
  id: string;
  task_key: string;
  phase_key: string;
  phase_name: string;
  kind?: string;
  gate_key?: string;
  role: string;
  assignee: string;
  goal: string;
  depends_on?: string[];
  deliverables?: string[];
  acceptance_condition?: string;
  required: boolean;
  priority: number;
  read_paths?: string[];
  write_paths?: string[];
};

export type RuntimeTeamPlanGate = {
  phase_key: string;
  gate_key: string;
  condition: string;
  on_fail: string;
  task_ids?: string[];
  reviewer_role?: string;
  review_task_id?: string;
};

export type RuntimeTeamPlanLimits = {
  max_tasks: number;
  max_dynamic_tasks: number;
  max_fix_cycles: number;
  max_replan_cycles: number;
};

export type RuntimeTeamPlanConfig = {
  schema_version: number;
  goal: string;
  blueprint_key: string;
  workflow_key: string;
  role_assignments: RuntimeTeamPlanRoleAssignment[];
  tasks: RuntimeTeamPlanTask[];
  gates?: RuntimeTeamPlanGate[];
  limits: RuntimeTeamPlanLimits;
};

export type RuntimeTeamPlanRevision = {
  id: string;
  plan_id: string;
  revision: number;
  schema_version: number;
  blueprint_definition_id: string;
  blueprint_version: number;
  blueprint_revision_id: string;
  blueprint_content_hash: string;
  resolved_profiles: RuntimeTeamPlanResolvedProfileReference[];
  resolved_workflow: RuntimeTeamPlanResolvedWorkflowReference | null;
  config: RuntimeTeamPlanConfig;
  content_hash: string;
  created_by: string;
  created_at: string;
  compiled: boolean;
};

export type RuntimeTeamPlanResponse = {
  plan: RuntimeTeamPlan;
  revision?: RuntimeTeamPlanRevision;
  capabilities?: RuntimeTeamProductCapabilities;
  request_id?: string;
};

export type RuntimeTeamPlansResponse = {
  plans: RuntimeTeamPlan[];
  count: number;
  limit?: number;
  capabilities?: RuntimeTeamProductCapabilities;
  request_id?: string;
};

export type RuntimeTeamPlanRevisionsResponse = {
  plan_id: string;
  revisions: RuntimeTeamPlanRevision[];
  count: number;
  capabilities?: RuntimeTeamProductCapabilities;
  request_id?: string;
};

export type RuntimeTeamPlanRevisionResponse = {
  revision: RuntimeTeamPlanRevision;
  capabilities?: RuntimeTeamProductCapabilities;
  request_id?: string;
};

export type RuntimeTeamProductListQuery = {
  limit?: number;
  sourceSessionId?: string;
  signal?: AbortSignal;
};

export type RuntimeTeamPlanListQuery = {
  limit?: number;
  status?: string;
  signal?: AbortSignal;
};

export type RuntimeCreateTeamRunDraftOptions = {
  idempotencyKey: string;
  signal?: AbortSignal;
};

export type RuntimeCompileTeamPlanRequest = {
  blueprint_id: string;
  blueprint_version: number;
  plan_id?: string;
  expected_revision?: number;
  goal: string;
};

export type RuntimeCompileTeamPlanOptions = {
  idempotencyKey: string;
  signal?: AbortSignal;
};
