export type RuntimeTeamSummaryState =
  "pending" | "ready" | "failed" | "not_applicable" | "unknown";

export type RuntimeTeamCapabilityState =
  "supported" | "unsupported" | "unknown";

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

export type RuntimeTeamProductCapabilities = Record<
  string,
  RuntimeTeamCapabilityState | string
>;

export type RuntimeTeamProductListQuery = {
  limit?: number;
  sourceSessionId?: string;
  signal?: AbortSignal;
};

export type RuntimeTeamTemplateCapabilities =
  RuntimeTeamProductCapabilities & {
    template_read?: RuntimeTeamCapabilityState | string;
    template_create?: RuntimeTeamCapabilityState | string;
    template_update?: RuntimeTeamCapabilityState | string;
    template_archive?: RuntimeTeamCapabilityState | string;
    template_validate?: RuntimeTeamCapabilityState | string;
    template_publish?: RuntimeTeamCapabilityState | string;
    template_compose?: RuntimeTeamCapabilityState | string;
    template_version_read?: RuntimeTeamCapabilityState | string;
  };

export type RuntimeTeamRunCapabilities = RuntimeTeamProductCapabilities & {
  run_execution?: RuntimeTeamCapabilityState | string;
  run_draft_read?: RuntimeTeamCapabilityState | string;
  run_draft_list?: RuntimeTeamCapabilityState | string;
  run_draft_create?: RuntimeTeamCapabilityState | string;
  run_preflight?: RuntimeTeamCapabilityState | string;
  run_prompt_preview?: RuntimeTeamCapabilityState | string;
  run_plan_read?: RuntimeTeamCapabilityState | string;
  run_plan_edit?: RuntimeTeamCapabilityState | string;
  planner_compile?: RuntimeTeamCapabilityState | string;
  snapshot_freeze?: RuntimeTeamCapabilityState | string;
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
  gate_read?: RuntimeTeamCapabilityState | string;
  gate_runtime?: RuntimeTeamCapabilityState | string;
  review_gate?: RuntimeTeamCapabilityState | string;
  bounded_fix_cycle?: RuntimeTeamCapabilityState | string;
};
