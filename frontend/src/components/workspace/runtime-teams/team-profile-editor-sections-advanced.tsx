import type { RuntimeTeammateProfile } from "@/types/runtime";

import {
  TeamProfileSection,
  TeamProfileSelectField,
  TeamProfileTextField,
  TeamProfileToggleField,
} from "./team-profile-form-fields";
import {
  TeamProfileComboField,
  TeamProfileTokensField,
} from "./team-profile-form-fields-extra";
import { useTeamProfileModelCatalog } from "./use-team-profile-model-catalog";

type ProfileDraftSetter = <K extends keyof RuntimeTeammateProfile>(
  key: K,
  value: RuntimeTeammateProfile[K],
) => void;

type TeamProfileAdvancedSectionsProps = {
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

/**
 * 角色表单的「行为 / 护栏 / 路由」三段，全部为可选项。
 * 交互取向：能用选项列表的就不再让用户手打（provider / model / 推理档 / 行为风格）。
 */
export function TeamProfileAdvancedSections({
  draft,
  isDisabled,
  isNew,
  setValue,
  t,
  validationErrors,
}: TeamProfileAdvancedSectionsProps) {
  const { modelsFor, providers } = useTeamProfileModelCatalog();
  const removeLabel = t("panels.teamsPanels.profiles.fields.removeToken");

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

  const approachSuggestions = [
    t("panels.teamsPanels.profiles.presets.approach.plan"),
    t("panels.teamsPanels.profiles.presets.approach.verify"),
    t("panels.teamsPanels.profiles.presets.approach.reproduce"),
  ];
  const verbositySuggestions = [
    t("panels.teamsPanels.profiles.presets.verbosity.concise"),
    t("panels.teamsPanels.profiles.presets.verbosity.normal"),
    t("panels.teamsPanels.profiles.presets.verbosity.detailed"),
  ];
  const autonomySuggestions = [
    t("panels.teamsPanels.profiles.presets.autonomy.advise"),
    t("panels.teamsPanels.profiles.presets.autonomy.confirm"),
    t("panels.teamsPanels.profiles.presets.autonomy.autonomous"),
  ];
  const effortSuggestions = [
    t("panels.teamsPanels.profiles.presets.effort.minimal"),
    t("panels.teamsPanels.profiles.presets.effort.low"),
    t("panels.teamsPanels.profiles.presets.effort.medium"),
    t("panels.teamsPanels.profiles.presets.effort.high"),
    t("panels.teamsPanels.profiles.presets.effort.max"),
  ];

  return (
    <fieldset disabled={isDisabled} className="min-w-0 space-y-3">
      <TeamProfileSection
        collapsible
        defaultOpen={!isNew}
        description={t("panels.teamsPanels.profiles.sections.behaviorDescription")}
        hint={t("panels.teamsPanels.profiles.sections.optionalBadge")}
        title={t("panels.teamsPanels.profiles.sections.behavior")}
      >
        <div className="grid gap-3 md:grid-cols-3">
          <TeamProfileComboField
            description={t("panels.teamsPanels.profiles.fields.approachHint")}
            label={t("panels.teamsPanels.profiles.fields.approach")}
            onChange={(value) =>
              setValue("working_style", {
                ...draft.working_style,
                approach: value,
              })
            }
            suggestions={approachSuggestions}
            value={draft.working_style?.approach ?? ""}
          />
          <TeamProfileComboField
            label={t("panels.teamsPanels.profiles.fields.verbosity")}
            onChange={(value) =>
              setValue("working_style", {
                ...draft.working_style,
                verbosity: value,
              })
            }
            suggestions={verbositySuggestions}
            value={draft.working_style?.verbosity ?? ""}
          />
          <TeamProfileComboField
            label={t("panels.teamsPanels.profiles.fields.autonomy")}
            onChange={(value) =>
              setValue("working_style", {
                ...draft.working_style,
                autonomy: value,
              })
            }
            suggestions={autonomySuggestions}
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
          <TeamProfileTokensField
            description={t("panels.teamsPanels.profiles.fields.tokensHint")}
            label={t("panels.teamsPanels.profiles.fields.requiredSections")}
            onChange={(values) =>
              setValue("output_contract", {
                ...draft.output_contract,
                required_sections: values,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.tokenPlaceholder")}
            removeLabel={removeLabel}
            values={draft.output_contract?.required_sections ?? []}
          />
        </div>
      </TeamProfileSection>

      <TeamProfileSection
        collapsible
        defaultOpen={!isNew}
        description={t("panels.teamsPanels.profiles.sections.guardrailsDescription")}
        hint={t("panels.teamsPanels.profiles.sections.optionalBadge")}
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
          <TeamProfileTokensField
            description={t("panels.teamsPanels.profiles.fields.tokensHint")}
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
            removeLabel={removeLabel}
            values={draft.tool_policy?.allowlist ?? []}
          />
          <TeamProfileTokensField
            description={t("panels.teamsPanels.profiles.fields.tokensHint")}
            label={t("panels.teamsPanels.profiles.fields.deniedTools")}
            onChange={(values) =>
              setValue("tool_policy", {
                ...draft.tool_policy,
                denylist: values,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.deniedToolsPlaceholder")}
            removeLabel={removeLabel}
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
        collapsible
        description={t("panels.teamsPanels.profiles.sections.routingDescription")}
        hint={t("panels.teamsPanels.profiles.sections.routingHint")}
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
          <TeamProfileComboField
            description={t("panels.teamsPanels.profiles.fields.providerHint")}
            label={t("panels.teamsPanels.profiles.fields.provider")}
            onChange={(value) =>
              setValue("model_preference", {
                ...draft.model_preference,
                provider: value,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.optionalPlaceholder")}
            suggestions={providers}
            value={draft.model_preference?.provider ?? ""}
          />
          <TeamProfileComboField
            description={t("panels.teamsPanels.profiles.fields.modelHint")}
            label={t("panels.teamsPanels.profiles.fields.model")}
            onChange={(value) =>
              setValue("model_preference", {
                ...draft.model_preference,
                model: value,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.optionalPlaceholder")}
            suggestions={modelsFor(draft.model_preference?.provider ?? "")}
            value={draft.model_preference?.model ?? ""}
          />
        </div>
        <div className="mt-3 grid gap-3 lg:grid-cols-3">
          <TeamProfileTokensField
            label={t("panels.teamsPanels.profiles.fields.preferredSkills")}
            onChange={(values) =>
              setValue("skill_policy", {
                ...draft.skill_policy,
                preferred: values,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.tokenPlaceholder")}
            removeLabel={removeLabel}
            values={draft.skill_policy?.preferred ?? []}
          />
          <TeamProfileTokensField
            label={t("panels.teamsPanels.profiles.fields.requiredSkills")}
            onChange={(values) =>
              setValue("skill_policy", {
                ...draft.skill_policy,
                required: values,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.tokenPlaceholder")}
            removeLabel={removeLabel}
            values={draft.skill_policy?.required ?? []}
          />
          <TeamProfileComboField
            label={t("panels.teamsPanels.profiles.fields.reasoningEffort")}
            onChange={(value) =>
              setValue("model_preference", {
                ...draft.model_preference,
                reasoning_effort: value,
              })
            }
            placeholder={t("panels.teamsPanels.profiles.fields.optionalPlaceholder")}
            suggestions={effortSuggestions}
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
