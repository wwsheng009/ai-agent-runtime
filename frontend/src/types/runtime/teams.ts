export * from "./team-product";
export * from "./team-role-spec";
export * from "./agent-definitions";

export type RuntimeTeamRunRoutePreview = {
  task_id?: string;
  worker_id?: string;
  session_id?: string;
  capability: string;
  route?: Record<string, unknown>;
  disabled?: boolean;
  strict?: boolean;
  error?: string;
};

export type RuntimeTeamRunWorkerRecord = {
  id: string;
  run_id: string;
  name?: string;
  member_key?: string;
  session_id?: string;
  state?: string;
  last_heartbeat?: string;
  capabilities?: string[];
  created_at?: string;
  updated_at?: string;
};

export type RuntimeTeamRunTask = {
  id: string;
  run_id?: string;
  parent_task_id?: string | null;
  title?: string;
  goal?: string;
  inputs?: string[];
  status?: string;
  priority?: number;
  assignee?: string | null;
  lease_until?: string;
  retry_count?: number;
  attempt?: number;
  read_paths?: string[];
  write_paths?: string[];
  deliverables?: string[];
  summary?: string;
  result_ref?: string | null;
  version?: number;
  created_at?: string;
  updated_at?: string;
};

/**
 * 嵌套错误体：`/api/runtime/fs/*`、`/api/runtime/git/*` 等端点使用
 * `{"error":{"code":…,"message":…}}`；部分旧端点仍返回字符串形式的 error。
 * 读取一律走 `readErrorEnvelope()`（api/runtime/shared.ts）。
 */
export type RuntimeErrorEnvelope = {
  code?: string;
  message?: string;
  error?: string;
  category?:
    | "validation"
    | "authorization"
    | "not_found"
    | "conflict"
    | "unavailable"
    | "unsupported"
    | "internal"
    | string;
  retryable?: boolean;
  request_id?: string;
  resource_id?: string;
  current_version?: number;
  expected_version?: number;
  field_errors?: Record<string, string[]>;
  remediation?: string;
};

export type RuntimeErrorPayload = {
  error?: string | RuntimeErrorEnvelope;
  code?: string;
  context?: Record<string, unknown>;
  request_id?: string;
};
