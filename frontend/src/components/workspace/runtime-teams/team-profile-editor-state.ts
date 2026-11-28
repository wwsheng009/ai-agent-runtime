import type { RuntimeTeammateProfile } from "@/types/runtime";

export const profileKeyPattern = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;

export function createTeamProfileDraft(
  source?: RuntimeTeammateProfile | null,
): RuntimeTeammateProfile {
  return {
    schema_version: 1,
    profile_key: source?.profile_key ?? "",
    name: source?.name ?? "",
    description: source?.description ?? "",
    role_prompt: source?.role_prompt ?? "",
    responsibilities: [...(source?.responsibilities ?? [])],
    expertise: [...(source?.expertise ?? [])],
    working_style: {
      approach: "",
      verbosity: "",
      autonomy: "",
      ...source?.working_style,
    },
    decision_policy: [...(source?.decision_policy ?? [])],
    output_contract: {
      format: source?.output_contract?.format ?? "markdown",
      required_sections: [
        ...(source?.output_contract?.required_sections ?? []),
      ],
    },
    review_policy: {
      self_review_required: false,
      evidence_required: false,
      ...source?.review_policy,
    },
    tool_policy: {
      inherit_team_policy: source?.tool_policy?.inherit_team_policy ?? true,
      allowlist: [...(source?.tool_policy?.allowlist ?? [])],
      denylist: [...(source?.tool_policy?.denylist ?? [])],
    },
    skill_policy: {
      mode: source?.skill_policy?.mode ?? "auto",
      preferred: [...(source?.skill_policy?.preferred ?? [])],
      required: [...(source?.skill_policy?.required ?? [])],
    },
    model_preference: {
      provider: "",
      model: "",
      reasoning_effort: "",
      ...source?.model_preference,
    },
    context_policy: {
      include_task_context: true,
      include_team_digest: true,
      include_dependency_outcomes: true,
      ...source?.context_policy,
    },
  };
}

export function normalizeProfileConfig(
  source: RuntimeTeammateProfile,
): RuntimeTeammateProfile {
  const trimList = (values: readonly string[] | undefined) =>
    (values ?? []).map((value) => value.trim()).filter(Boolean);
  const trimOptional = (value: string | undefined) => value?.trim() || undefined;
  return {
    ...source,
    schema_version: 1,
    profile_key: source.profile_key.trim(),
    name: source.name.trim(),
    description: source.description?.trim() ?? "",
    role_prompt: source.role_prompt?.trim() ?? "",
    responsibilities: trimList(source.responsibilities),
    expertise: trimList(source.expertise),
    working_style: {
      approach: source.working_style?.approach?.trim() ?? "",
      verbosity: source.working_style?.verbosity?.trim() ?? "",
      autonomy: source.working_style?.autonomy?.trim() ?? "",
    },
    decision_policy: trimList(source.decision_policy),
    output_contract: {
      format: source.output_contract?.format?.trim() || "markdown",
      required_sections: trimList(source.output_contract?.required_sections),
    },
    review_policy: {
      self_review_required: Boolean(source.review_policy?.self_review_required),
      evidence_required: Boolean(source.review_policy?.evidence_required),
    },
    tool_policy: {
      allowlist: trimList(source.tool_policy?.allowlist),
      denylist: trimList(source.tool_policy?.denylist),
      inherit_team_policy: Boolean(source.tool_policy?.inherit_team_policy),
    },
    skill_policy: {
      mode: source.skill_policy?.mode?.trim() || "auto",
      preferred: trimList(source.skill_policy?.preferred),
      required: trimList(source.skill_policy?.required),
    },
    model_preference: {
      provider: trimOptional(source.model_preference?.provider),
      model: trimOptional(source.model_preference?.model),
      reasoning_effort: trimOptional(source.model_preference?.reasoning_effort),
    },
    context_policy: {
      include_task_context: Boolean(source.context_policy?.include_task_context),
      include_team_digest: Boolean(source.context_policy?.include_team_digest),
      include_dependency_outcomes: Boolean(
        source.context_policy?.include_dependency_outcomes,
      ),
      ...(source.context_policy?.max_context_budget !== undefined
        ? { max_context_budget: source.context_policy.max_context_budget }
        : {}),
    },
  };
}

export function updateProfileList(value: string[], next: string[]): string[] {
  return next.length === 0 && value.length === 0 ? value : next;
}
