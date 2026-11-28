import type { RuntimeTeammateProfile } from "@/types/runtime";

import {
  TeamProfileListField,
  TeamProfileSection,
  TeamProfileSelectField,
  TeamProfileTextAreaField,
  TeamProfileTextField,
  TeamProfileToggleField,
} from "./team-profile-form-fields";

type ProfileDraftSetter = <K extends keyof RuntimeTeammateProfile>(
  key: K,
  value: RuntimeTeammateProfile[K],
) => void;

type TeamProfileEditorSectionsProps = {
  draft: RuntimeTeammateProfile;
  isDisabled: boolean;
  isNew: boolean;
  setValue: ProfileDraftSetter;
  t: (key: string) => string;
  validationErrors: {
    context_budget?: string;
    name?: string;
    profile_key?: string;
    tool_policy?: string;
  };
};

export function TeamProfileEditorSections({
  draft,
  isDisabled,
  isNew,
  setValue,
  t,
  validationErrors,
}: TeamProfileEditorSectionsProps) {
  const formatOptions = [
    { value: "markdown", label: t("panels.teamsPanels.profiles.formats.markdown") },
    { value: "json", label: t("panels.teamsPanels.profiles.formats.json") },
    { value: "text", label: t("panels.teamsPanels.profiles.formats.text") },
  ];
  const skillModeOptions = [
    { value: "auto", label: t("panels.teamsPanels.profiles.skillModes.auto") },
    {
      value: "preferred",
      label: t("panels.teamsPanels.profiles.skillModes.preferred"),
    },
    {
      value: "required",
      label: t("panels.teamsPanels.profiles.skillModes.required"),
    },
  ];

  return (
    <fieldset disabled={isDisabled} className="min-w-0 space-y-3">
      <TeamProfileSection
        description={t("panels.teamsPanels.profiles.sections.basicsDescription")}
        title={t("panels.teamsPanels.profiles.sections.basics")}
      >
        <div className="grid gap-3 md:grid-cols-2">
          <TeamProfileTextField
            description={t("panels.teamsPanels.profiles.fields.profileKeyHint")}
            disabled={!isNew}
            error={validationErrors.profile_key}
            id="team-profile-key"
            label={t("panels.teamsPanels.profiles.fields.profileKey")}
            onChange={(value) => setValue("profile_key", value)}
            placeholder={t("panels.teamsPanels.profiles.fields.profileKeyPlaceholder")}
            required
            value={draft.profile_key}
          />
          <TeamProfileTextField
            error={validationErrors.name}
            id="team-profile-name"
            label={t("panels.teamsPanels.profiles.fields.name")}
            onChange={(value) => setValue("name", value)}
            placeholder={t("panels.teamsPanels.profiles.fields.namePlaceholder")}
            required
            value={draft.name}
          />
        </div>
        <div className="mt-3">
          <TeamProfileTextAreaField
            label={t("panels.teamsPanels.profiles.fields.description")}
            onChange={(value) => setValue("description", value)}
            rows={3}
            value={draft.description ?? ""}
          />
        </div>
      </TeamProfileSection>

      <TeamProfileSection
        description={t("panels.teamsPanels.profiles.sections.promptDescription")}
        title={t("panels.teamsPanels.profiles.sections.prompt")}
      >
        <TeamProfileTextAreaField
          label={t("panels.teamsPanels.profiles.fields.rolePrompt")}
          onChange={(value) => setValue("role_prompt", value)}
          placeholder={t("panels.teamsPanels.profiles.fields.rolePromptPlaceholder")}
          rows={8}
          value={draft.role_prompt ?? ""}
        />
        <div className="mt-3 grid gap-3 lg:grid-cols-2">
          <TeamProfileListField
            description={t("panels.teamsPanels.profiles.fields.listHint")}
            label={t("panels.teamsPanels.profiles.fields.responsibilities")}
            onChange={(values) => setValue("responsibilities", values)}
            placeholder={t("panels.teamsPanels.profiles.fields.listPlaceholder")}
            values={draft.responsibilities ?? []}
          />
          <TeamProfileListField
            description={t("panels.teamsPanels.profiles.fields.listHint")}
            label={t("panels.teamsPanels.profiles.fields.expertise")}
            onChange={(values) => setValue("expertise", values)}
            placeholder={t("panels.teamsPanels.profiles.fields.listPlaceholder")}
            values={draft.expertise ?? []}
          />
        </div>
        <div className="mt-3">
          <TeamProfileListField
            description={t("panels.teamsPanels.profiles.fields.listHint")}
            label={t("panels.teamsPanels.profiles.fields.decisionPolicy")}
            onChange={(values) => setValue("decision_policy", values)}
            placeholder={t("panels.teamsPanels.profiles.fields.listPlaceholder")}
            values={draft.decision_policy ?? []}
          />
        </div>
      </TeamProfileSection>

      <TeamProfileSection
        description={t("panels.teamsPanels.profiles.sections.behaviorDescription")}
        title={t("panels.teamsPanels.profiles.sections.behavior")}
      >
        <div className="grid gap-3 md:grid-cols-3">
          <TeamProfileTextField
            label={t("panels.teamsPanels.profiles.fields.approach")}
            onChange={(value) =>
              setValue("working_style", {
                ...draft.working_style,
                approach: value,
              })
            }
            value={draft.working_style?.approach ?? ""}
          />
          <TeamProfileTextField
            label={t("panels.teamsPanels.profiles.fields.verbosity")}
            onChange={(value) =>
              setValue("working_style", {
                ...draft.working_style,
                verbosity: value,
              })
            }
            value={draft.working_style?.verbosity ?? ""}
          />
          <TeamProfileTextField
            label={t("panels.teamsPanels.profiles.fields.autonomy")}
            onChange={(value) =>
              setValue("working_style", {
                ...draft.working_style,
                autonomy: value,
              })
            }
            value={draft.working_style?.autonomy ?? ""}
          />
        </div>
        <div className="mt-3 grid gap-3 lg:grid-cols-2">
          <TeamProfileSelectField
            disabled={isDisabled}
            label={t("panels.teamsPanels.profiles.fields.outputFormat")}
            onChange={(value) =>
              setValue("output_contract", {
                ...draft.output_contract,
                format: value,
              })
            }
            options={formatOptions}
            value={draft.output_contract?.format ?? "markdown"}
          />
          <TeamProfileListField
            description={t("panels.teamsPanels.profiles.fields.listHint")}
            label={t("panels.teamsPanels.profiles.fields.requiredSections")}
            onChange={(values) =>
              setValue("output_contract", {
                ...draft.output_contract,
                required_sections: values,
              })
            }
            values={draft.output_contract?.required_sections ?? []}
          />
        </div>
      </TeamProfileSection>

      <TeamProfileSection
        description={t("panels.teamsPanels.profiles.sections.guardrailsDescription")}
        title={t("panels.teamsPanels.profiles.sections.guardrails")}
      >
        <p className="mb-3 text-[11px] leading-5 text-muted-foreground">
          {t("panels.teamsPanels.profiles.fields.toolPolicyBoundary")}
        </p>
        <div className="grid gap-3 lg:grid-cols-2">
          <TeamProfileToggleField
            checked={Boolean(draft.review_policy?.self_review_required)}
            description={t("panels.teamsPanels.profiles.fields.selfReviewHint")}
            label={t("panels.teamsPanels.profiles.fields.selfReview")}
            onChange={(checked) =>
              setValue("review_policy", {
                ...draft.review_policy,
                self_review_required: checked,
              })
            }
          />
          <TeamProfileToggleField
            checked={Boolean(draft.review_policy?.evidence_required)}
            description={t("panels.teamsPanels.profiles.fields.evidenceHint")}
            label={t("panels.teamsPanels.profiles.fields.evidence")}
            onChange={(checked) =>
              setValue("review_policy", {
                ...draft.review_policy,
                evidence_required: checked,
              })
            }
          />
        </div>
        <div className="mt-3 grid gap-3 lg:grid-cols-2">
          <TeamProfileListField
            description={t("panels.teamsPanels.profiles.fields.listHint")}
            error={validationErrors.tool_policy}
            id="team-profile-allowed-tools"
            label={t("panels.teamsPanels.profiles.fields.allowedTools")}
            onChange={(values) =>
              setValue("tool_policy", {
                ...draft.tool_policy,
                allowlist: values,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.allowedToolsPlaceholder")}
            values={draft.tool_policy?.allowlist ?? []}
          />
          <TeamProfileListField
            description={t("panels.teamsPanels.profiles.fields.listHint")}
            label={t("panels.teamsPanels.profiles.fields.deniedTools")}
            onChange={(values) =>
              setValue("tool_policy", {
                ...draft.tool_policy,
                denylist: values,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.deniedToolsPlaceholder")}
            values={draft.tool_policy?.denylist ?? []}
          />
        </div>
        <div className="mt-3">
          <TeamProfileToggleField
            checked={Boolean(draft.tool_policy?.inherit_team_policy)}
            description={t("panels.teamsPanels.profiles.fields.inheritTeamPolicyHint")}
            label={t("panels.teamsPanels.profiles.fields.inheritTeamPolicy")}
            onChange={(checked) =>
              setValue("tool_policy", {
                ...draft.tool_policy,
                inherit_team_policy: checked,
              })
            }
          />
        </div>
      </TeamProfileSection>

      <TeamProfileSection
        description={t("panels.teamsPanels.profiles.sections.routingDescription")}
        title={t("panels.teamsPanels.profiles.sections.routing")}
      >
        <div className="grid gap-3 lg:grid-cols-3">
          <TeamProfileSelectField
            disabled={isDisabled}
            label={t("panels.teamsPanels.profiles.fields.skillMode")}
            onChange={(value) =>
              setValue("skill_policy", {
                ...draft.skill_policy,
                mode: value,
              })
            }
            options={skillModeOptions}
            value={draft.skill_policy?.mode ?? "auto"}
          />
          <TeamProfileTextField
            label={t("panels.teamsPanels.profiles.fields.provider")}
            onChange={(value) =>
              setValue("model_preference", {
                ...draft.model_preference,
                provider: value,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.optionalPlaceholder")}
            value={draft.model_preference?.provider ?? ""}
          />
          <TeamProfileTextField
            label={t("panels.teamsPanels.profiles.fields.model")}
            onChange={(value) =>
              setValue("model_preference", {
                ...draft.model_preference,
                model: value,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.optionalPlaceholder")}
            value={draft.model_preference?.model ?? ""}
          />
        </div>
        <div className="mt-3 grid gap-3 lg:grid-cols-3">
          <TeamProfileListField
            label={t("panels.teamsPanels.profiles.fields.preferredSkills")}
            onChange={(values) =>
              setValue("skill_policy", {
                ...draft.skill_policy,
                preferred: values,
              })
            }
            values={draft.skill_policy?.preferred ?? []}
          />
          <TeamProfileListField
            label={t("panels.teamsPanels.profiles.fields.requiredSkills")}
            onChange={(values) =>
              setValue("skill_policy", {
                ...draft.skill_policy,
                required: values,
              })
            }
            values={draft.skill_policy?.required ?? []}
          />
          <TeamProfileTextField
            label={t("panels.teamsPanels.profiles.fields.reasoningEffort")}
            onChange={(value) =>
              setValue("model_preference", {
                ...draft.model_preference,
                reasoning_effort: value,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.optionalPlaceholder")}
            value={draft.model_preference?.reasoning_effort ?? ""}
          />
        </div>
        <div className="mt-3 grid gap-3 lg:grid-cols-2">
          <TeamProfileToggleField
            checked={Boolean(draft.context_policy?.include_task_context)}
            label={t("panels.teamsPanels.profiles.fields.includeTaskContext")}
            onChange={(checked) =>
              setValue("context_policy", {
                ...draft.context_policy,
                include_task_context: checked,
              })
            }
          />
          <TeamProfileToggleField
            checked={Boolean(draft.context_policy?.include_team_digest)}
            label={t("panels.teamsPanels.profiles.fields.includeTeamDigest")}
            onChange={(checked) =>
              setValue("context_policy", {
                ...draft.context_policy,
                include_team_digest: checked,
              })
            }
          />
          <TeamProfileToggleField
            checked={Boolean(draft.context_policy?.include_dependency_outcomes)}
            label={t("panels.teamsPanels.profiles.fields.includeDependencyOutcomes")}
            onChange={(checked) =>
              setValue("context_policy", {
                ...draft.context_policy,
                include_dependency_outcomes: checked,
              })
            }
          />
          <TeamProfileTextField
            description={t("panels.teamsPanels.profiles.fields.contextBudgetHint")}
            error={validationErrors.context_budget}
            id="team-profile-context-budget"
            label={t("panels.teamsPanels.profiles.fields.contextBudget")}
            onChange={(value) => {
              const contextPolicy = { ...draft.context_policy };
              const trimmed = value.trim();
              if (trimmed) {
                contextPolicy.max_context_budget = Number(trimmed);
              } else {
                delete contextPolicy.max_context_budget;
              }
              setValue("context_policy", contextPolicy);
            }}
            placeholder="120000"
            type="number"
            value={
              draft.context_policy?.max_context_budget === undefined
                ? ""
                : String(draft.context_policy.max_context_budget)
            }
          />
        </div>
      </TeamProfileSection>
    </fieldset>
  );
}
