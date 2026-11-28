import type { RuntimeTeammateProfile } from "./team-profiles";

export type RuntimeTeamSummaryState =
  "pending" | "ready" | "failed" | "not_applicable" | "unknown";

export type RuntimeTeamCapabilityState =
  "supported" | "unsupported" | "unknown";

export type RuntimeTeamDefinition = {
  id: string;
  owner_id: string;
  workspace_id: string;
  name: string;
  description?: string;
  version: number;
  config: RuntimeTeamProductConfig;
  archived_at?: string | null;
  created_at: string;
  updated_at: string;
};

export type RuntimeTeamPolicy = {
  collaboration?: {
    peer_contact?:
      "never" | "when_blocked_or_dependency_needed" | "proactive" | string;
    mailbox_broadcast_allowed?: boolean;
    duplicate_work_policy?: "allow" | "avoid_and_report_overlap" | string;
  };
  quality?: {
    require_evidence_for_completion?: boolean;
    review_required_for_code_changes?: boolean;
    test_required_when_applicable?: boolean;
    review_severity_levels?: string[];
  };
  conflict_resolution?: {
    strategy?:
      | "lead_decides_after_evidence"
      | "consensus_after_evidence"
      | "first_reported_wins"
      | string;
    record_decision?: boolean;
  };
  failure_handling?: {
    max_retries?: number;
    retry_requires_reason?: boolean;
    escalate_after_exhaustion?: boolean;
  };
  delivery?: {
    must_report_unverified_items?: boolean;
    must_report_blockers?: boolean;
    must_include_task_summary?: boolean;
  };
};

export type RuntimeTeamPreferences = {
  execution?: {
    mode?: "dependency_aware_parallel" | "sequential" | "parallel" | string;
    max_concurrency?: number;
    max_writers?: number;
  };
  planning?: {
    planning_depth?: "light" | "standard" | "deep" | string;
    task_granularity?: "small" | "medium" | "large" | string;
    replan_on_blocker?: boolean;
  };
  communication?: {
    progress_updates?:
      "none" | "milestones_and_blockers" | "continuous" | string;
    peer_messages?: "task_relevant_only" | "allow_broadcast" | string;
  };
  model?: {
    provider?: string;
    model?: string;
    reasoning_effort?: "low" | "medium" | "high" | "max" | string;
  };
  budget?: {
    token_budget?: number;
    wall_time_seconds?: number;
    tool_call_budget?: number;
  };
  output?: {
    detail_level?: "concise" | "normal" | "detailed" | string;
    final_format?:
      "structured_markdown" | "markdown" | "json" | "text" | string;
  };
};

export type RuntimeTeamProductConfig = Record<string, unknown> & {
  policy?: RuntimeTeamPolicy;
  preferences?: RuntimeTeamPreferences;
};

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

export type RuntimeTeamRun = {
  id: string;
  owner_id: string;
  workspace_id: string;
  definition_id?: string;
  definition_version?: number;
  plan_id?: string;
  plan_revision?: number;
  plan_revision_id?: string;
  plan_content_hash?: string;
  blueprint_definition_id?: string;
  blueprint_version?: number;
  blueprint_revision_id?: string;
  blueprint_content_hash?: string;
  legacy_team_id?: string;
  goal: string;
  status: string;
  phase: string;
  compatibility_mode: string;
  snapshot_schema_version: number;
  config_snapshot: RuntimeTeamProductConfig;
  snapshot_checksum: string;
  version: number;
  event_seq: number;
  summary_state: RuntimeTeamSummaryState | string;
  request_id?: string;
  created_at: string;
  started_at?: string | null;
  terminal_at?: string | null;
};

export type RuntimeTeamProductCapabilities = Record<
  string,
  RuntimeTeamCapabilityState | string
>;

export type RuntimeTeamRunCapabilities = RuntimeTeamProductCapabilities & {
  run_execution?: RuntimeTeamCapabilityState | string;
  run_draft_read?: RuntimeTeamCapabilityState | string;
  run_draft_list?: RuntimeTeamCapabilityState | string;
  run_draft_create?: RuntimeTeamCapabilityState | string;
  run_preflight?: RuntimeTeamCapabilityState | string;
  run_prompt_preview?: RuntimeTeamCapabilityState | string;
  run_route_preview?: RuntimeTeamCapabilityState | string;
  run_event_cursor?: RuntimeTeamCapabilityState | string;
  run_history?: RuntimeTeamCapabilityState | string;
  run_start?: RuntimeTeamCapabilityState | string;
  run_retry?: RuntimeTeamCapabilityState | string;
  run_replan?: RuntimeTeamCapabilityState | string;
  run_pause?: RuntimeTeamCapabilityState | string;
  run_resume?: RuntimeTeamCapabilityState | string;
  run_cancel?: RuntimeTeamCapabilityState | string;
  worker_session_liveness?: RuntimeTeamCapabilityState | string;
  budget_hard_stop?: RuntimeTeamCapabilityState | string;
  event_stream?: RuntimeTeamCapabilityState | string;
  artifact_download?: RuntimeTeamCapabilityState | string;
  artifact_retention?: RuntimeTeamCapabilityState | string;
  attempt_lineage?: RuntimeTeamCapabilityState | string;
};

export type RuntimeTeamDefinitionResponse = {
  definition: RuntimeTeamDefinition;
  capabilities?: RuntimeTeamProductCapabilities;
  request_id?: string;
};

export type RuntimeTeamDefinitionsResponse = {
  definitions: RuntimeTeamDefinition[];
  count: number;
  limit?: number;
  capabilities?: RuntimeTeamProductCapabilities;
  request_id?: string;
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

export type RuntimeTeamRunResponse = {
  run: RuntimeTeamRun;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
  operation_id?: string;
  operation?: RuntimeTeamOperation;
};

export type RuntimeTeamOperation = {
  id: string;
  kind: string;
  status: "requested" | "accepted" | "rejected" | "completed" | string;
  run_id: string;
  event_seq: number;
  request_id?: string;
};

export type RuntimeTeamRunsResponse = {
  runs: RuntimeTeamRun[];
  count: number;
  limit?: number;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunPreflightFinding = {
  severity: "blocker" | "warning" | "info" | string;
  code: string;
  message: string;
  remediation?: string;
  team_id?: string;
  teammate_id?: string;
  related_teammate_id?: string;
  task_id?: string;
  related_task_id?: string;
  depends_on_id?: string;
  path?: string;
  related_path?: string;
  existing_owner?: string;
  existing_mode?: string;
};

export type RuntimeTeamRunPreflightReport = {
  run_id: string;
  legacy_team_id?: string;
  version: number;
  status: string;
  phase: string;
  snapshot_schema_version: number;
  ready: boolean;
  blocker_count: number;
  warning_count: number;
  info_count: number;
  findings?: RuntimeTeamRunPreflightFinding[];
  blockers?: RuntimeTeamRunPreflightFinding[];
  warnings?: RuntimeTeamRunPreflightFinding[];
  infos?: RuntimeTeamRunPreflightFinding[];
  route_preview_capability: string;
};

export type RuntimeTeamRunPreflightResponse = {
  run: RuntimeTeamRun;
  run_id: string;
  preflight: RuntimeTeamRunPreflightReport;
  readiness: boolean;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunPromptPreviewSection = {
  key: string;
  source: string;
  source_version?: number;
  hash: string;
  included: boolean;
  truncated: boolean;
  truncation_reason?: string;
  chars: number;
  estimated_tokens: number;
};

export type RuntimeTeamRunPromptPreviewManifest = {
  composer_version: string;
  sections: RuntimeTeamRunPromptPreviewSection[];
  unavailable_sections?: Array<{
    key: string;
    source: string;
    reason: string;
  }>;
  total_estimated_tokens: number;
  truncation?: string[];
  model_route: Record<string, { value?: string; source: string }>;
  tool_policy: {
    source: string;
    allowlist?: string[];
    denylist?: string[];
  };
  skill_policy: {
    source: string;
    mode?: string;
    preferred?: string[];
    required?: string[];
  };
  profile_version_pinned: boolean;
};

export type RuntimeTeamRunPromptPreviewResponse = {
  run_id: string;
  version: number;
  task_id: string;
  effective_prompt: string;
  manifest: RuntimeTeamRunPromptPreviewManifest;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunPromptPreviewRequest = {
  member_id: string;
  task_id: string;
};

export type RuntimeCreateTeamDefinitionRequest = {
  name: string;
  description?: string;
  config: RuntimeTeamProductConfig;
};

export type RuntimeUpdateTeamDefinitionRequest =
  RuntimeCreateTeamDefinitionRequest & {
    expected_version: number;
  };

export type RuntimeCreateTeamRunDraftRequest = {
  definition_id?: string;
  expected_definition_version?: number;
  plan_id?: string;
  plan_revision?: number;
  goal: string;
  config?: RuntimeTeamProductConfig;
};

export type RuntimeTeamProductListQuery = {
  limit?: number;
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

export type RuntimeStartTeamRunRequest = {
  expected_version: number;
};

export type RuntimeStartTeamRunOptions = {
  idempotencyKey: string;
  signal?: AbortSignal;
};
