import type { TeamTemplateValidationFinding } from "./team-template-editor-state";

type Translate = (key: string, fallback: string) => string;

// 服务端 findings 的 severity / code 都是英文枚举值，
// 直接渲染会让用户在发布失败时读到生涩的英文原文，这里统一映射为可读文案。
const severityKeys: Record<string, string> = {
  error: "panels.teamsPanels.templates.validation.severityError",
  blocker: "panels.teamsPanels.templates.validation.severityBlocker",
  warning: "panels.teamsPanels.templates.validation.severityWarning",
  info: "panels.teamsPanels.templates.validation.severityInfo",
};

const findingKeys: Record<string, string> = {
  invalid_role: "panels.teamsPanels.templates.validation.finding.invalid_role",
  invalid_role_name: "panels.teamsPanels.templates.validation.finding.invalid_role_name",
};

export function templateSeverityLabel(
  severity: TeamTemplateValidationFinding["severity"] | string | undefined,
  translate: Translate,
): string {
  const key = severity ? severityKeys[severity] : undefined;
  if (!key) return severity ?? "";
  return translate(key, severity as string);
}

export function templateFindingMessage(
  finding: TeamTemplateValidationFinding,
  translate: Translate,
): string {
  const key = finding.code ? findingKeys[finding.code] : undefined;
  if (!key) return finding.message;
  return translate(key, finding.message);
}
