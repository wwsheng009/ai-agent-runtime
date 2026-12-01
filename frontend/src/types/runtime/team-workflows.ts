import type { RuntimeTeamProductCapabilities } from "./team-product";

export type RuntimeTeamWorkflowTaskTemplate = {
  task_key: string;
  role: string;
  goal_template: string;
  deliverables?: string[];
  depends_on?: string[];
  required: boolean;
};

export type RuntimeTeamWorkflowGate = {
  gate_key: string;
  condition: string;
  on_fail: string;
  reviewer_role?: string;
};

export type RuntimeTeamWorkflowPhase = {
  phase_key: string;
  name: string;
  task_templates: RuntimeTeamWorkflowTaskTemplate[];
  gate?: RuntimeTeamWorkflowGate | null;
};

export type RuntimeTeamWorkflowConfig = {
  schema_version: number;
  workflow_key: string;
  name: string;
  description?: string;
  phases: RuntimeTeamWorkflowPhase[];
  limits: {
    max_fix_cycles: number;
    max_dynamic_tasks: number;
  };
};

export type RuntimeTeamWorkflowStatus =
  | "draft"
  | "published"
  | "archived"
  | string;

export type RuntimeTeamWorkflow = {
  id: string;
  owner_id: string;
  workspace_id: string;
  workflow_key: string;
  name: string;
  description?: string;
  status: RuntimeTeamWorkflowStatus;
  latest_version: number;
  published_version?: number;
  created_at: string;
  updated_at: string;
  archived_at?: string | null;
};

export type RuntimeTeamWorkflowVersion = {
  id: string;
  workflow_id: string;
  version: number;
  schema_version: number;
  config: RuntimeTeamWorkflowConfig;
  content_hash: string;
  created_by: string;
  created_at: string;
  published: boolean;
};

export type RuntimeTeamWorkflowResponse = {
  workflow: RuntimeTeamWorkflow;
  version: RuntimeTeamWorkflowVersion;
  capabilities?: RuntimeTeamProductCapabilities;
  request_id?: string;
};

export type RuntimeTeamWorkflowsResponse = {
  workflows: RuntimeTeamWorkflow[];
  count: number;
  limit?: number;
  capabilities?: RuntimeTeamProductCapabilities;
  request_id?: string;
};

export type RuntimeTeamWorkflowVersionsResponse = {
  workflow_id: string;
  versions: RuntimeTeamWorkflowVersion[];
  count: number;
  capabilities?: RuntimeTeamProductCapabilities;
  request_id?: string;
};

export type RuntimeTeamWorkflowVersionResponse = {
  version: RuntimeTeamWorkflowVersion;
  capabilities?: RuntimeTeamProductCapabilities;
  request_id?: string;
};

export type RuntimeTeamWorkflowListQuery = {
  limit?: number;
  status?: string;
  signal?: AbortSignal;
};

export type RuntimeCreateTeamWorkflowRequest = {
  config: RuntimeTeamWorkflowConfig;
};

export type RuntimeUpdateTeamWorkflowRequest = {
  expected_version: number;
  config: RuntimeTeamWorkflowConfig;
};

export type RuntimePublishTeamWorkflowRequest = {
  expected_version: number;
  version?: number;
};

export type RuntimeCloneTeamWorkflowRequest = {
  workflow_key?: string;
  name?: string;
  description?: string;
  source_version?: number;
};
