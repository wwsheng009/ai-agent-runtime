import type { TeamBlueprintValidationFinding } from "./team-blueprint-editor-state";

type Translate = (key: string, fallback: string) => string;

// 服务端 findings 的 severity / code 都是英文枚举值，
// 直接渲染会让用户在发布失败时读到生涩的英文原文，这里统一映射为可读文案。
const severityKeys: Record<string, string> = {
  error: "panels.teamsPanels.blueprints.validation.severityError",
  blocker: "panels.teamsPanels.blueprints.validation.severityBlocker",
  warning: "panels.teamsPanels.blueprints.validation.severityWarning",
  info: "panels.teamsPanels.blueprints.validation.severityInfo",
};

const findingKeys: Record<string, string> = {
  profile_unresolved: "panels.teamsPanels.blueprints.validation.finding.profile_unresolved",
  profile_version_unpinned: "panels.teamsPanels.blueprints.validation.finding.profile_version_unpinned",
  profile_version_unpublished:
    "panels.teamsPanels.blueprints.validation.finding.profile_version_unpublished",
  profile_version_unresolved:
    "panels.teamsPanels.blueprints.validation.finding.profile_version_unresolved",
  workflow_unresolved: "panels.teamsPanels.blueprints.validation.finding.workflow_unresolved",
  workflow_version_unpublished:
    "panels.teamsPanels.blueprints.validation.finding.workflow_version_unpublished",
  workflow_version_unresolved:
    "panels.teamsPanels.blueprints.validation.finding.workflow_version_unresolved",
};

export function blueprintSeverityLabel(
  severity: TeamBlueprintValidationFinding["severity"] | string | undefined,
  translate: Translate,
): string {
  const key = severity ? severityKeys[severity] : undefined;
  if (!key) return severity ?? "";
  return translate(key, severity as string);
}

export function blueprintFindingMessage(
  finding: TeamBlueprintValidationFinding,
  translate: Translate,
): string {
  const key = finding.code ? findingKeys[finding.code] : undefined;
  if (!key) return finding.message;
  return translate(key, finding.message);
}
