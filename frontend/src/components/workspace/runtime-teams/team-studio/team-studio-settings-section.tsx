import type { Dispatch, SetStateAction } from "react";
import { useTranslation } from "react-i18next";

import { TeamDisclosure } from "../team-disclosure";
import {
  StudioCheckbox,
  StudioInput,
  StudioSelect,
} from "./team-studio-fields";
import {
  executionModes,
  outputDetailLevels,
  planningDepths,
  reasoningEfforts,
  type PolicySettings,
  type PreferenceSettings,
} from "./team-studio-model";

type Props = {
  policySettings: PolicySettings;
  setPolicySettings: Dispatch<SetStateAction<PolicySettings>>;
  preferenceSettings: PreferenceSettings;
  setPreferenceSettings: Dispatch<SetStateAction<PreferenceSettings>>;
};

export function TeamStudioSettingsSection({
  policySettings,
  setPolicySettings,
  preferenceSettings,
  setPreferenceSettings,
}: Props) {
  const { t } = useTranslation("workspace");
  // UX 改造 P1-1：14 个设置字段全部收进「高级设置」折叠区。第一屏只保留
  // 「不填就不能跑」的目标、成员与任务；预算/并发/推理档等由默认值兜底。
  return (
    <TeamDisclosure
      className="mt-4"
      hint={t("panels.teamsPanels.studio.settingsAdvancedHint")}
      id="team-studio-advanced-settings"
      summary={t("panels.teamsPanels.studio.settingsAdvancedTitle")}
    >
      <div className="grid gap-4 xl:grid-cols-2">
      <fieldset className="min-w-0 rounded-card border border-accent-gold/30 bg-accent-gold/5 p-3">
        <legend className="px-1 text-xs font-semibold uppercase tracking-[0.12em] text-foreground">
          {t("panels.teamsPanels.studio.policyTitle")}
        </legend>
        <p className="mb-3 mt-1 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.studio.policyHint")}
        </p>
        <div className="space-y-2">
          <StudioCheckbox
            checked={policySettings.mailboxBroadcastAllowed}
            label={t("panels.teamsPanels.studio.policyBroadcast")}
            onChange={(checked) =>
              setPolicySettings((current) => ({
                ...current,
                mailboxBroadcastAllowed: checked,
              }))
            }
          />
          <StudioCheckbox
            checked={policySettings.requireEvidenceForCompletion}
            label={t("panels.teamsPanels.studio.policyEvidence")}
            onChange={(checked) =>
              setPolicySettings((current) => ({
                ...current,
                requireEvidenceForCompletion: checked,
              }))
            }
          />
          <StudioCheckbox
            checked={policySettings.reviewRequiredForCodeChanges}
            label={t("panels.teamsPanels.studio.policyReview")}
            onChange={(checked) =>
              setPolicySettings((current) => ({
                ...current,
                reviewRequiredForCodeChanges: checked,
              }))
            }
          />
          <StudioCheckbox
            checked={policySettings.testRequiredWhenApplicable}
            label={t("panels.teamsPanels.studio.policyTest")}
            onChange={(checked) =>
              setPolicySettings((current) => ({
                ...current,
                testRequiredWhenApplicable: checked,
              }))
            }
          />
        </div>
        <div className="mt-3 max-w-xs">
          <StudioInput
            label={t("panels.teamsPanels.studio.policyMaxRetries")}
            type="number"
            value={policySettings.maxRetries}
            onChange={(value) =>
              setPolicySettings((current) => ({
                ...current,
                maxRetries: value,
              }))
            }
          />
        </div>
      </fieldset>

      <fieldset className="min-w-0 rounded-card border border-accent-teal/30 bg-accent-teal/5 p-3">
        <legend className="px-1 text-xs font-semibold uppercase tracking-[0.12em] text-foreground">
          {t("panels.teamsPanels.studio.preferencesTitle")}
        </legend>
        <p className="mb-3 mt-1 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.studio.preferencesHint")}
        </p>
        <div className="grid gap-2 sm:grid-cols-2">
          <StudioSelect
            label={t("panels.teamsPanels.studio.executionMode")}
            onChange={(value) =>
              setPreferenceSettings((current) => ({
                ...current,
                executionMode: value,
              }))
            }
            options={executionModes.map((mode) => ({
              value: mode,
              label: t(
                `panels.teamsPanels.studio.executionModeOptions.${mode}`,
              ),
            }))}
            value={preferenceSettings.executionMode}
          />
          <StudioSelect
            label={t("panels.teamsPanels.studio.planningDepth")}
            onChange={(value) =>
              setPreferenceSettings((current) => ({
                ...current,
                planningDepth: value,
              }))
            }
            options={planningDepths.map((depth) => ({
              value: depth,
              label: t(
                `panels.teamsPanels.studio.planningDepthOptions.${depth}`,
              ),
            }))}
            value={preferenceSettings.planningDepth}
          />
          <StudioInput
            label={t("panels.teamsPanels.studio.maxConcurrency")}
            type="number"
            value={preferenceSettings.maxConcurrency}
            onChange={(value) =>
              setPreferenceSettings((current) => ({
                ...current,
                maxConcurrency: value,
              }))
            }
          />
          <StudioInput
            label={t("panels.teamsPanels.studio.maxWriters")}
            type="number"
            value={preferenceSettings.maxWriters}
            onChange={(value) =>
              setPreferenceSettings((current) => ({
                ...current,
                maxWriters: value,
              }))
            }
          />
          <StudioSelect
            label={t("panels.teamsPanels.studio.reasoningEffort")}
            onChange={(value) =>
              setPreferenceSettings((current) => ({
                ...current,
                reasoningEffort: value,
              }))
            }
            options={reasoningEfforts.map((effort) => ({
              value: effort,
              label: t(
                `panels.teamsPanels.studio.reasoningEffortOptions.${effort}`,
              ),
            }))}
            value={preferenceSettings.reasoningEffort}
          />
          <StudioInput
            label={t("panels.teamsPanels.studio.tokenBudget")}
            type="number"
            value={preferenceSettings.tokenBudget}
            onChange={(value) =>
              setPreferenceSettings((current) => ({
                ...current,
                tokenBudget: value,
              }))
            }
          />
          <StudioInput
            label={t("panels.teamsPanels.studio.toolCallBudget")}
            type="number"
            value={preferenceSettings.toolCallBudget}
            onChange={(value) =>
              setPreferenceSettings((current) => ({
                ...current,
                toolCallBudget: value,
              }))
            }
          />
          <StudioInput
            label={t("panels.teamsPanels.studio.wallTimeBudget")}
            type="number"
            value={preferenceSettings.wallTimeSeconds}
            onChange={(value) =>
              setPreferenceSettings((current) => ({
                ...current,
                wallTimeSeconds: value,
              }))
            }
          />
          <StudioSelect
            label={t("panels.teamsPanels.studio.outputDetailLevel")}
            onChange={(value) =>
              setPreferenceSettings((current) => ({
                ...current,
                outputDetailLevel: value,
              }))
            }
            options={outputDetailLevels.map((level) => ({
              value: level,
              label: t(
                `panels.teamsPanels.studio.outputDetailOptions.${level}`,
              ),
            }))}
            value={preferenceSettings.outputDetailLevel}
          />
        </div>
      </fieldset>
      </div>
    </TeamDisclosure>
  );
}
