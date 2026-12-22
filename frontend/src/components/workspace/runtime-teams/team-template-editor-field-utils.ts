import type { TeamTemplateValidationFinding } from "./team-template-editor-state";

export function describedBy(
  id: string,
  description?: string,
  error?: string,
) {
  const ids = [
    description ? `${id}-description` : null,
    error ? `${id}-error` : null,
  ].filter((value): value is string => value !== null);
  return ids.length > 0 ? ids.join(" ") : undefined;
}

export function getFindingMessage(
  findings: readonly TeamTemplateValidationFinding[],
  path: string,
): string | undefined {
  return findings.find((finding) => finding.path === path)?.message;
}
