// 预检发现的本地化：服务端只返回英文 message / remediation 与稳定的 code，
// 展示层按 code 换成当前语言；未收录的 code 或缺失的翻译自动回退服务端原文
// （与 team-template-finding-labels.ts 的 translate(key, fallback) 约定一致）。

/** i18next 的 t 语义收敛：第二个参数是「缺翻译时的兜底文案」。 */
export type PreflightTranslate = (key: string, fallback?: string) => string;

/** 结构最小化，兼容 details 面板与 runs 视图两套 finding 类型。 */
export type PreflightFindingLike = {
  code: string;
  message?: string | null;
  remediation?: string | null;
};

// 与服务端 backend/internal/team/preflight_contract.go 及 team_run_start.go
// 的 code 常量保持一致；新增 code 时两处同步，并补 zh-CN / en-US 文案。
export const knownPreflightCodes = [
  "run_not_found",
  "run_empty",
  "run_not_runnable",
  "run_active_workers_at_limit",
  "run_active_workers_limit_exceeded",
  "run_active_writers_limit_exceeded",
  "run_writer_limit_will_serialize",
  "run_workers_empty",
  "run_tasks_empty",
  "worker_id_missing",
  "worker_duplicate_id",
  "worker_run_mismatch",
  "worker_session_missing",
  "worker_duplicate_session",
  "worker_offline",
  "worker_blocked",
  "worker_busy",
  "worker_state_unknown",
  "task_id_missing",
  "task_duplicate_id",
  "task_run_mismatch",
  "task_unassigned",
  "task_assignee_unknown",
  "task_assignee_session_missing",
  "task_assignee_offline",
  "task_assignee_blocked",
  "task_assignee_busy",
  "dependency_self",
  "dependency_task_missing",
  "dependency_cross_run",
  "dependency_cycle",
  "path_write_conflict",
  "path_claim_conflict",
  "route_preview_unavailable",
  "route_preview_disabled",
  "route_preview_error",
  "team_run_invalid_limit",
  "team_run_no_ready_worker",
  "task_goal_missing",
  "task_difficulty_invalid",
  "task_status_invalid_for_start",
  "team_run_not_draft",
  "team_run_snapshot_invalid",
] as const;

export type KnownPreflightCode = (typeof knownPreflightCodes)[number];

const knownCodeSet: ReadonlySet<string> = new Set<string>(knownPreflightCodes);

export function isKnownPreflightCode(code: string): boolean {
  return knownCodeSet.has(code);
}

export type PreflightFindingText = {
  message: string;
  remediation: string | null;
  /** true 表示这条 finding 的 code 已被本地化覆盖。 */
  localized: boolean;
};

export function preflightFindingText(
  translate: PreflightTranslate,
  finding: PreflightFindingLike,
): PreflightFindingText {
  const serverMessage = (finding.message ?? "").trim();
  const serverRemediation = (finding.remediation ?? "").trim();
  if (!isKnownPreflightCode(finding.code)) {
    return {
      message: serverMessage,
      remediation: serverRemediation || null,
      localized: false,
    };
  }
  const base = `panels.teamsPanels.details.preflight.codes.${finding.code}`;
  return {
    message: translate(`${base}.message`, serverMessage),
    remediation: translate(`${base}.remediation`, serverRemediation) || null,
    localized: true,
  };
}

const severityKeys = new Set(["blocker", "warning", "info"]);

export function preflightSeverityLabel(
  translate: PreflightTranslate,
  severity: string,
): string {
  if (!severityKeys.has(severity)) {
    return severity;
  }
  return translate(
    `panels.teamsPanels.details.preflight.severity.${severity}`,
    severity,
  );
}