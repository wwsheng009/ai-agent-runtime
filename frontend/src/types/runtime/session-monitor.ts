import type { ProviderSessionPolicy } from "./provider-ops";

export type SessionAllowance = {
  used: number;
  limit: number;
  remaining: number;
  until_handoff: number;
};

export type RequirementStatus = "met" | "unmet" | "unknown" | "not_applicable";
export type SessionAssessment = {
  version: number;
  status: RequirementStatus;
  passed: number;
  checks?: {
    name: "user_interactions" | "history_assistant_messages" | "system_instruction" | "valid_tool_definition" | "paired_tool_calls";
    actual: number;
    minimum: number;
    missing: number;
    status: RequirementStatus;
    source: "input" | "submissions" | "receipt" | "wire";
  }[] | null;
};

export type SessionBudgetSummary = {
  revision: number;
  generation: number;
  calls?: SessionAllowance;
  turns?: SessionAllowance;
  requirements: RequirementStatus;
  partial: boolean;
  missing_pairs?: boolean;
  pending_pairs?: number;
};

export type SessionMetricTotals = {
  assistant_turns: number;
  model_attempts: number;
  logical_requests: number;
  retry_attempts: number;
  compact_attempts: number;
  tool_continuations: number;
  tool_executions: number;
  tool_failures: number;
  tool_pairs: number;
  user_interactions: number;
  user_messages: number;
  payload_bytes: number;
  input_tokens: number;
  output_tokens: number;
  cache_read: number;
  cache_reports: number;
  reported_input: number;
  successes: number;
};

export type UpstreamSessionProgress = SessionMetricTotals & {
  provider: string;
  generation: number;
  policy: ProviderSessionPolicy;
  unknown: boolean;
  pending: number;
  pending_pairs?: number;
  uncertain: number;
  reasons?: string[];
  requirements?: SessionAssessment;
  calls?: SessionAllowance;
  turns?: SessionAllowance;
};

type TransportIssue = {
  kind: "http" | "ws_close" | "ws_write" | "ws_protocol" | "ws_terminal" | "network" | "timeout" | "cancelled";
  code?: number;
};

type MonitorTurns = Record<number, {
  sends: number;
  no_output: number;
  uncertain: number;
  tool_failures: number;
  retries: number;
  completed_retries: number;
  issues: number;
  last_issue_id?: number;
  last_issue?: TransportIssue;
}>;

export type SessionMetrics = {
  archive_id?: string;
  revision: number;
  updated_at: number;
  scope: string;
  local: SessionMetricTotals;
  current: UpstreamSessionProgress;
  window_id: number;
  window: { known: boolean; users: number; assistants: number; model_outputs?: number };
  input_request_id?: number;
  message_bytes: number;
  recent_turns?: MonitorTurns;
  attachments?: { count: number; known_bytes: number; unknown: number };
  largest?: { role: string; index: number; bytes: number }[] | null;
  tools?: {
    name: string; provider: string; generation: number; request_id?: number;
    duration_ms: number; failed: boolean; bytes: number;
  }[] | null;
  requests?: {
    id: number; provider: string; window_id: number; generation: number;
    turn_ref?: number;
    retry_of?: number;
    issue?: TransportIssue;
    transport: string; sent_at: number; bytes: number; full_bytes: number;
    status: "completed" | "pending" | "uncertain" | "no_output";
    duration_ms: number; input: number; output: number; cached?: number | null;
    retry: boolean; compact: boolean; prewarm?: boolean; usage_reported?: boolean;
    requirements?: SessionAssessment;
  }[] | null;
  rotations?: UpstreamSessionProgress[] | null;
};

export type MonitorHistory = {
  archive_id: string;
  revision: number;
  provider: string;
  generation: number;
  archived: number;
  archived_tools: number;
  expected: number;
  expected_tools: number;
  pending: number;
  retention_since?: number;
  partial_reasons: ("attempt_gap" | "receipt_gap" | "unknown_thread" | "collection_off" | "legacy_ledger" | "legacy_archive")[];
  windows: {
    window_id: number;
    attempts: number;
    tools: number;
    payload_bytes: number;
    eligible: number;
    cache_reports: number;
    reported_input: number;
    cache_read: number;
  }[];
  requests: NonNullable<SessionMetrics["requests"]>;
  tools: NonNullable<SessionMetrics["tools"]>;
  turns?: MonitorTurns;
  next_before?: number;
};
