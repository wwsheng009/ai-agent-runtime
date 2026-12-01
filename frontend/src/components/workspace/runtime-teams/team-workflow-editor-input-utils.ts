import type { WorkflowValidationIssue } from "./team-workflow-editor-state";

type Translate = (key: string) => string;

export function issueFor(
  issues: readonly WorkflowValidationIssue[],
  path: string,
  translate: Translate,
  base: string,
): string | null {
  const issue = issues.find(
    (entry) => entry.path === path || entry.path.startsWith(`${path}[`),
  );
  if (!issue) {
    return null;
  }
  return translate(`${base}.validation.${issue.code}`);
}
