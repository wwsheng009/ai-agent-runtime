import type { RuntimeTeammateProfile } from "@/types/runtime";

import {
  TeamProfileSection,
  TeamProfileTextAreaField,
  TeamProfileTextField,
} from "./team-profile-form-fields";
import { TeamProfileTokensField } from "./team-profile-form-fields-extra";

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

/**
 * 角色表单的「基础 + 提示词」两段。
 * 只有 profile_key / name 是必填，其余分组默认收起，先把必填项摆在第一屏。
 */
export function TeamProfileEditorSections({
  draft,
  isDisabled,
  isNew,
  setValue,
  t,
  validationErrors,
}: TeamProfileEditorSectionsProps) {
  const removeLabel = t("panels.teamsPanels.profiles.fields.removeToken");

  return (
    <fieldset disabled={isDisabled} className="min-w-0 space-y-3">
      <TeamProfileSection
        description={t("panels.teamsPanels.profiles.sections.basicsDescription")}
        hint={t("panels.teamsPanels.profiles.sections.basicsBadge")}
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
        collapsible
        defaultOpen={!isNew}
        description={t("panels.teamsPanels.profiles.sections.promptDescription")}
        hint={t("panels.teamsPanels.profiles.sections.optionalBadge")}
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
          <TeamProfileTokensField
            description={t("panels.teamsPanels.profiles.fields.tokensHint")}
            label={t("panels.teamsPanels.profiles.fields.responsibilities")}
            onChange={(values) => setValue("responsibilities", values)}
            placeholder={t("panels.teamsPanels.profiles.fields.tokenPlaceholder")}
            removeLabel={removeLabel}
            values={draft.responsibilities ?? []}
          />
          <TeamProfileTokensField
            description={t("panels.teamsPanels.profiles.fields.tokensHint")}
            label={t("panels.teamsPanels.profiles.fields.expertise")}
            onChange={(values) => setValue("expertise", values)}
            placeholder={t("panels.teamsPanels.profiles.fields.tokenPlaceholder")}
            removeLabel={removeLabel}
            values={draft.expertise ?? []}
          />
        </div>
        <div className="mt-3">
          <TeamProfileTokensField
            description={t("panels.teamsPanels.profiles.fields.tokensHint")}
            label={t("panels.teamsPanels.profiles.fields.decisionPolicy")}
            onChange={(values) => setValue("decision_policy", values)}
            placeholder={t("panels.teamsPanels.profiles.fields.tokenPlaceholder")}
            removeLabel={removeLabel}
            values={draft.decision_policy ?? []}
          />
        </div>
      </TeamProfileSection>
    </fieldset>
  );
}
