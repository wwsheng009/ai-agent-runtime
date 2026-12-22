import type {
  RuntimeComposeTeamTemplateRequest,
  RuntimeTeamTemplateComposeResponse,
} from "@/types/runtime";

import {
  createTeamTemplateDraft,
  type TeamTemplateConfig,
} from "./team-template-editor-state";

export const teamComposerPromptLimit = 4096;

export type TeamTemplateComposerPromptError = "required" | "too_long" | null;

export function countTeamComposerPromptCharacters(value: string): number {
  return Array.from(value.trim()).length;
}

export function validateTeamTemplateComposerPrompt(
  prompt: string,
): TeamTemplateComposerPromptError {
  const trimmed = prompt.trim();
  if (!trimmed) return "required";
  if (Array.from(trimmed).length > teamComposerPromptLimit) return "too_long";
  return null;
}

export function buildTeamTemplateComposerRequest(input: {
  prompt: string;
  provider?: string;
  model?: string;
  reasoningEffort?: string;
}): RuntimeComposeTeamTemplateRequest {
  const request: RuntimeComposeTeamTemplateRequest = {
    prompt: input.prompt.trim(),
  };
  const provider = input.provider?.trim() ?? "";
  const model = input.model?.trim() ?? "";
  const reasoningEffort = input.reasoningEffort?.trim() ?? "";
  if (provider) request.provider = provider;
  if (model) request.model = model;
  if (reasoningEffort) request.reasoning_effort = reasoningEffort;
  return request;
}

export function teamComposerProposalConfig(
  response: RuntimeTeamTemplateComposeResponse,
): TeamTemplateConfig {
  return createTeamTemplateDraft(
    (response.proposal?.template ?? {}) as Partial<TeamTemplateConfig>,
  );
}

export function canApplyTeamComposerResponse(
  response: RuntimeTeamTemplateComposeResponse | null | undefined,
): boolean {
  if (!response || !response.valid || !response.proposal) return false;
  return ![...(response.findings ?? []), ...(response.proposal.findings ?? [])].some(
    (finding) => finding.severity === "error" || finding.severity === "blocker",
  );
}
