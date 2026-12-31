import { useId } from "react";
import { useTranslation } from "react-i18next";

import { Select } from "@/components/ui/select";
import { COMPACT_MODES, resolveCompactMode } from "@/types/runtime";

import { ConfigFormField } from "../config-form-field";
import { editorControlClassName } from "../editor-control-class";
import {
  parseAutoCompactRoundLimit,
  type ProviderModelDraft,
} from "./model-capability-draft";

export function ProviderModelCompactFields({
  codex,
  wildcard,
  draft,
  onChange: update,
}: {
  codex?: boolean;
  wildcard?: ProviderModelDraft["compactSessionStrategy"];
  draft: ProviderModelDraft;
  onChange: (patch: Partial<ProviderModelDraft>) => void;
}) {
  const { t } = useTranslation("runtimeConfig");
  const roundHintId = useId();
  const compactModeHintId = useId();
  const sessionKey = "editor.providers.models.editor.fields";
  const same = t(`${sessionKey}.compactSessionCodex`);
  const fresh = t(`${sessionKey}.compactSessionNew`);
  const incompatible = (draft.compactSessionStrategy || wildcard) === "new_session" &&
    draft.autoCompactMode === "native";
  const roundMode = draft.autoCompactRoundMode || "turn";
  const modeKeys = { "": "Inherit", auto: "Auto", summary: "Summary", native: "Native", deterministic: "Deterministic", custom: "Custom" } as const;
  const compactModeOptions = (["", ...COMPACT_MODES] as const).map((value) => ({
    value,
    label: t(`editor.providers.models.editor.fields.autoCompactMode${modeKeys[value]}`),
    description: value === "native" && draft.supportsRemoteCompact === false
      ? t("editor.providers.models.editor.fields.nativeDisabledHint")
      : t(`editor.providers.models.editor.fields.autoCompactMode${modeKeys[value]}Description`),
  }));

  return (
    <div className="grid gap-2 md:grid-cols-2">
      <ConfigFormField
        label={t(
          "editor.providers.models.editor.fields.autoCompactRatio",
        )}
        description={t(
          "editor.providers.models.editor.fields.autoCompactRatioHint",
        )}
      >
        <input
          type="number"
          min={0}
          step="any"
          className={editorControlClassName}
          value={draft.autoCompactRatioText}
          onChange={(event) =>
            update({ autoCompactRatioText: event.target.value })
          }
          placeholder="0.75"
        />
      </ConfigFormField>
      <ConfigFormField
        label={t(
          "editor.providers.models.editor.fields.autoCompactTokenLimit",
        )}
        description={t(
          "editor.providers.models.editor.fields.autoCompactTokenLimitHint",
        )}
      >
        <input
          type="number"
          min={0}
          className={editorControlClassName}
          value={draft.autoCompactTokenLimitText}
          onChange={(event) =>
            update({ autoCompactTokenLimitText: event.target.value })
          }
          placeholder="200000"
        />
      </ConfigFormField>
      <ConfigFormField
        label={t("editor.providers.models.editor.fields.autoCompactRoundMode")}
        description={t("editor.providers.models.editor.fields.autoCompactRoundModeHint")}
      >
        <Select
          ariaLabel={t("editor.providers.models.editor.fields.autoCompactRoundMode")}
          ariaDescribedBy={roundHintId}
          value={roundMode}
          onChange={(value) =>
            update({ autoCompactRoundMode: value === "request" ? "request" : "turn" })
          }
          options={[
            { value: "turn", label: t("editor.providers.models.editor.fields.autoCompactRoundTurn") },
            { value: "request", label: t("editor.providers.models.editor.fields.autoCompactRoundRequest") },
          ]}
          className="w-full"
          triggerClassName={editorControlClassName}
          optionClassName="text-sm"
        />
      </ConfigFormField>
      <ConfigFormField
        label={t("editor.providers.models.editor.fields.autoCompactRoundLimit")}
        description={t("editor.providers.models.editor.fields.autoCompactRoundLimitHint")}
        error={
          parseAutoCompactRoundLimit(draft.autoCompactRoundLimitText) === null
            ? t("editor.providers.models.editor.fields.autoCompactRoundLimitInvalid")
            : undefined
        }
      >
        <input
          type="number"
          min={0}
          step={1}
          aria-describedby={roundHintId}
          className={editorControlClassName}
          value={draft.autoCompactRoundLimitText}
          onChange={(event) => update({ autoCompactRoundLimitText: event.target.value })}
          placeholder="0"
        />
      </ConfigFormField>
      <p id={roundHintId} className="text-xs leading-relaxed text-muted-foreground md:col-span-2">
        {roundMode === "request"
          ? t("editor.providers.models.editor.fields.autoCompactRoundRequestHint")
          : t("editor.providers.models.editor.fields.autoCompactRoundTurnHint")}{" "}
        {t("editor.providers.models.editor.fields.autoCompactRoundTriggerHint")}
      </p>
      <ConfigFormField
        label={t("editor.providers.models.editor.fields.autoCompactMode")}
        description={t(
          "editor.providers.models.editor.fields.autoCompactModeHint",
        )}
      >
        <div>
          <Select
            ariaLabel={t("editor.providers.models.editor.fields.autoCompactMode")}
            ariaDescribedBy={compactModeHintId}
            value={draft.autoCompactMode}
            onChange={(value) => {
              const autoCompactMode = resolveCompactMode(value);
              if (autoCompactMode === "custom" && !draft.autoCompactPrompt && !draft.autoCompactResumePrompt) {
                update({
                  autoCompactMode,
                  autoCompactPrompt: t("editor.providers.models.editor.fields.autoCompactPromptExample"),
                  autoCompactResumePrompt: t("editor.providers.models.editor.fields.autoCompactResumeExample"),
                });
              } else {
                update({ autoCompactMode });
              }
            }}
            options={compactModeOptions}
            className="w-full"
            triggerClassName={editorControlClassName}
            optionClassName="text-sm"
          />
          <p
            id={compactModeHintId}
            className="mt-1.5 text-xs leading-relaxed text-muted-foreground"
          >
            {compactModeOptions.find((option) => option.value === draft.autoCompactMode)?.description}
          </p>
        </div>
      </ConfigFormField>
      {codex && (
        <ConfigFormField label={t(`${sessionKey}.compactSession`)} description={t(`${sessionKey}.compactSessionHint`)}>
          <div>
            <Select
              ariaLabel={t(`${sessionKey}.compactSession`)}
              className="w-full"
              triggerClassName={editorControlClassName}
              value={draft.compactSessionStrategy}
              onChange={(value) => update({
                compactSessionStrategy: value === "new_session" || value === "codex" ? value : "",
                compactSessionMigrated: false,
              })}
              options={[
                { value: "", label: t(`${sessionKey}.compactSessionInherit`, {
                  value: wildcard === "new_session" ? fresh : same,
                  source: wildcard ? "*" : t(`${sessionKey}.compactSessionDefault`),
                }) },
                { value: "codex", label: same },
                { value: "new_session", label: fresh },
              ]}
            />
            {draft.compactSessionMigrated && <p className="text-xs">{t(`${sessionKey}.compactSessionLegacy`)}</p>}
            {incompatible && <p role="alert" className="text-xs text-destructive">{t(`${sessionKey}.compactSessionInvalid`)}</p>}
          </div>
        </ConfigFormField>
      )}
      <ConfigFormField
        label={t(
          "editor.providers.models.editor.fields.supportsRemoteCompact",
        )}
        description={t(
          "editor.providers.models.editor.fields.supportsRemoteCompactHint",
        )}
      >
        <Select
          ariaLabel={t("editor.providers.models.editor.fields.supportsRemoteCompact")}
          className="w-full"
          triggerClassName={editorControlClassName}
          value={String(draft.supportsRemoteCompact ?? "")}
          onChange={(value) => update({
            supportsRemoteCompact: value === "" ? null : value === "true",
          })}
          options={[
            { value: "", label: t("editor.providers.models.editor.fields.autoCompactModeInherit") },
            { value: "true", label: t("editor.providers.models.editor.fields.nativeEnabled") },
            { value: "false", label: t("editor.providers.models.editor.fields.nativeDisabled") },
          ]}
        />
      </ConfigFormField>
      {draft.autoCompactMode === "custom" && (
        <>
          <ConfigFormField label={t("editor.providers.models.editor.fields.autoCompactPrompt")}>
            <textarea
              className={`${editorControlClassName} min-h-24`}
              rows={4}
              value={draft.autoCompactPrompt}
              placeholder={t("editor.providers.models.editor.fields.autoCompactPromptExample")}
              onChange={(event) => update({ autoCompactPrompt: event.target.value })}
            />
          </ConfigFormField>
          <ConfigFormField label={t("editor.providers.models.editor.fields.autoCompactResumePrompt")}>
            <textarea
              className={`${editorControlClassName} min-h-24`}
              rows={4}
              value={draft.autoCompactResumePrompt}
              placeholder={t("editor.providers.models.editor.fields.autoCompactResumeExample")}
              onChange={(event) => update({ autoCompactResumePrompt: event.target.value })}
            />
          </ConfigFormField>
        </>
      )}
    </div>
  );
}
