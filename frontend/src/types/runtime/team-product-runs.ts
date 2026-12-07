import type {
  RuntimeTeamProductConfig,
  RuntimeTeamRunCapabilities,
  RuntimeTeamSummaryState,
} from "./team-product-core";
import type {
  RuntimeTeamRoutePreview,
  RuntimeTeamTask,
  RuntimeTeammateRecord,
} from "./teams";

export type RuntimeTeamRun = {
  id: string;
  owner_id: string;
  workspace_id: string;
  source_session_id?: string;
  requested_by?: string;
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
  plan_edit_revision?: number;
  execution_snapshot_id?: string;
  execution_snapshot_checksum?: string;
  legacy_team_id?: string;
  goal: string;
  status: string;
  phase: string;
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

export type RuntimeTeamRunOperation = {
  id: string;
  run_id: string;
  kind: "pause" | "resume" | "cancel" | "retry" | "replan" | string;
  status: "requested" | "completed" | string;
  event_seq: number;
  result_run_id?: string;
  request_id?: string;
  created_at: string;
  completed_at?: string | null;
};

export type RuntimeTeamRunOperationResponse = {
  run: RuntimeTeamRun;
  operation: RuntimeTeamRunOperation;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunAttempt = {
  run_id: string;
  retry_of_run_id?: string;
  attempt_number: number;
  status: string;
  phase: string;
  plan_edit_revision?: number;
  execution_snapshot_checksum?: string;
  created_at: string;
  started_at?: string | null;
  terminal_at?: string | null;
};

export type RuntimeTeamRunAttemptsResponse = {
  run_id: string;
  attempts: RuntimeTeamRunAttempt[];
  count: number;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunEventRecord = {
  seq: number;
  type: string;
  team_id: string;
  payload?: Record<string, unknown>;
  timestamp: string;
};

export type RuntimeTeamRunEventsResponse = {
  run_id: string;
  legacy_team_id?: string;
  events: RuntimeTeamRunEventRecord[];
  count: number;
  after_seq: number;
  next_cursor: number;
  limit?: number;
  event_type?: string;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunGateStatus =
  | "pending"
  | "waiting_review"
  | "approved"
  | "fix_required"
  | "failed"
  | string;

export type RuntimeTeamRunGateFinding = {
  severity?: string;
  summary: string;
  file?: string;
  line?: number;
};

export type RuntimeTeamRunGate = {
  id: string;
  run_id: string;
  legacy_team_id: string;
  gate_key: string;
  phase_key: string;
  condition: string;
  on_fail: string;
  reviewer_member_key: string;
  review_task_id: string;
  phase_task_ids?: string[];
  status: RuntimeTeamRunGateStatus;
  verdict?: string;
  fix_cycle: number;
  max_fix_cycles: number;
  findings?: RuntimeTeamRunGateFinding[];
  version: number;
  created_at: string;
  updated_at: string;
};

export type RuntimeTeamRunGatesResponse = {
  run_id: string;
  gates: RuntimeTeamRunGate[];
  count: number;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunBudgetLimits = {
  token_budget: number;
  tool_call_budget: number;
  wall_time_seconds: number;
};

export type RuntimeTeamRunBudgetUsage = {
  tokens: number;
  tool_calls: number;
  elapsed_ms: number;
};

export type RuntimeTeamRunBudgetRemaining = {
  tokens?: number;
  tool_calls?: number;
  wall_time_ms?: number;
};

export type RuntimeTeamRunBudget = {
  run_id: string;
  legacy_team_id?: string;
  active: boolean;
  configured: boolean;
  limits: RuntimeTeamRunBudgetLimits;
  used: RuntimeTeamRunBudgetUsage;
  remaining: RuntimeTeamRunBudgetRemaining;
  exhausted: boolean;
  exhausted_reason?: string;
  exhausted_at?: string | null;
  started_at?: string | null;
  terminal_at?: string | null;
  updated_at: string;
};

export type RuntimeTeamRunBudgetResponse = {
  run_id: string;
  budget: RuntimeTeamRunBudget;
  capabilities?: RuntimeTeamRunCapabilities;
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
  source_session_id?: string;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunTasksResponse = {
  run_id: string;
  legacy_team_id?: string;
  tasks: RuntimeTeamTask[];
  count: number;
  limit?: number;
  status?: string[];
  assignee?: string | null;
  parent_task_id?: string | null;
  task_ids?: string[];
  include_dependencies?: boolean;
  include_dependents?: boolean;
  dependencies?: Record<string, string[]>;
  dependents?: Record<string, string[]>;
  capabilities?: RuntimeTeamRunCapabilities;
  request_id?: string;
};

export type RuntimeTeamRunTeammatesResponse = {
  run_id: string;
  legacy_team_id?: string;
  teammates: RuntimeTeammateRecord[];
  count: number;
  limit?: number;
  state?: string | null;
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
  route_previews?: RuntimeTeamRoutePreview[];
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
  manifest_hash?: string;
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

export type RuntimeTeamRunLifecycleRequest = {
  expected_version: number;
  reason?: string;
  summary?: string;
};

export type RuntimeTeamRunAttemptRequest = {
  expected_version: number;
  reason?: string;
  goal?: string;
};

export type RuntimeTeamRunMutationOptions = {
  idempotencyKey: string;
  signal?: AbortSignal;
};

export type RuntimeTeamRunEventsQuery = {
  afterSeq?: number;
  eventType?: string;
  limit?: number;
  signal?: AbortSignal;
};

export type RuntimeTeamRunEventStreamHandlers = {
  after?: number;
  idleTimeoutMs?: number;
  signal?: AbortSignal;
  onClose?: () => void;
  onEvent?: (event: RuntimeTeamRunEventRecord) => void;
  onOpen?: () => void;
};

export type RuntimeCreateTeamRunDraftRequest = {
  definition_id?: string;
  expected_definition_version?: number;
  plan_id?: string;
  plan_revision?: number;
  goal: string;
  config?: RuntimeTeamProductConfig;
};

export type RuntimeStartTeamRunRequest = {
  expected_version: number;
};

export type RuntimeStartTeamRunOptions = {
  idempotencyKey: string;
  signal?: AbortSignal;
};
