import { useId } from "react";
import { useTranslation } from "react-i18next";
import { Select } from "@/components/ui/select";
import { COMPACT_MODES, resolveCompactMode } from "@/types/runtime";
import { ConfigFormField } from "../config-form-field";
import { editorControlClassName } from "../editor-control-class";
import type { ProviderModelDraft } from "./model-capability-draft";

const fields = "editor.providers.models.editor.fields";
const modeKeys = { "": "Inherit", auto: "Auto", summary: "Summary", native: "Native", deterministic: "Deterministic", custom: "Custom" } as const;

export function ProviderModelCompactFields({ codex, wildcard, draft, prompts, onChange: update }: {
  codex?: boolean;
  wildcard?: ProviderModelDraft;
  draft: ProviderModelDraft;
  prompts: boolean;
  onChange: (patch: Partial<ProviderModelDraft>) => void;
}) {
  const { t } = useTranslation("runtimeConfig");
  const hint = useId();
  const same = t(`${fields}.compactSessionCodex`);
  const fresh = t(`${fields}.compactSessionNew`);
  const options = (["", ...COMPACT_MODES] as const).map((value) => ({
    value,
    label: t(`${fields}.autoCompactMode${modeKeys[value]}`),
    description: value === "native" && draft.supportsRemoteCompact === false
      ? t(`${fields}.nativeDisabledHint`)
      : t(`${fields}.autoCompactMode${modeKeys[value]}Description`),
  }));
  if (prompts) {
    if (draft.autoCompactMode !== "custom") return <p>{t(`${fields}.policy.customHint`)}</p>;
    return <div className="space-y-3">
      <p>{t(`${fields}.autoCompactModeCustomDescription`)}</p>
      <ConfigFormField label={t(`${fields}.autoCompactPrompt`)}>
        <textarea className={`${editorControlClassName} min-h-28`} rows={4} value={draft.autoCompactPrompt}
          placeholder={t(`${fields}.autoCompactPromptExample`)} onChange={e => update({ autoCompactPrompt: e.target.value })} />
      </ConfigFormField>
      <ConfigFormField label={t(`${fields}.autoCompactResumePrompt`)}>
        <textarea className={`${editorControlClassName} min-h-28`} rows={4} value={draft.autoCompactResumePrompt}
          placeholder={t(`${fields}.autoCompactResumeExample`)} onChange={e => update({ autoCompactResumePrompt: e.target.value })} />
      </ConfigFormField>
    </div>;
  }
  const select = { className: "w-full", triggerClassName: editorControlClassName };
  return (
    <div className="grid items-start gap-3 md:grid-cols-2">
      <ConfigFormField label={t(`${fields}.autoCompactMode`)} description={t(`${fields}.autoCompactModeHint`)}>
        <div>
          <Select {...select} ariaLabel={t(`${fields}.autoCompactMode`)} ariaDescribedBy={hint}
            options={options} value={draft.autoCompactMode} onChange={value => {
              const autoCompactMode = resolveCompactMode(value);
              if (autoCompactMode === "custom" && !draft.autoCompactPrompt && !draft.autoCompactResumePrompt) {
                update({ autoCompactMode, autoCompactPrompt: t(`${fields}.autoCompactPromptExample`),
                  autoCompactResumePrompt: t(`${fields}.autoCompactResumeExample`) });
              } else update({ autoCompactMode });
            }} />
          <p id={hint} className="mt-2 text-xs leading-relaxed text-muted-foreground">
            {options.find(option => option.value === draft.autoCompactMode)?.description}
          </p>
        </div>
      </ConfigFormField>
      {codex && (
        <ConfigFormField label={t(`${fields}.compactSession`)} description={t(`${fields}.compactSessionHint`)}>
          <div>
            <Select {...select} ariaLabel={t(`${fields}.compactSession`)} value={draft.compactSessionStrategy}
              onChange={value => update({
                compactSessionStrategy: value === "new_session" || value === "codex" ? value : "",
                compactSessionMigrated: false,
              })}
              options={[
                { value: "", label: t(`${fields}.compactSessionInherit`, {
                  value: wildcard?.compactSessionStrategy === "new_session" ? fresh : same,
                  source: wildcard?.compactSessionStrategy ? "*" : t(`${fields}.compactSessionDefault`),
                }) },
                { value: "codex", label: same }, { value: "new_session", label: fresh },
              ]} />
            {draft.compactSessionMigrated && <p className="text-xs">{t(`${fields}.compactSessionLegacy`)}</p>}
          </div>
        </ConfigFormField>
      )}
      <ConfigFormField label={t(`${fields}.supportsRemoteCompact`)} description={t(`${fields}.supportsRemoteCompactHint`)}>
        <Select {...select} ariaLabel={t(`${fields}.supportsRemoteCompact`)} value={String(draft.supportsRemoteCompact ?? "")}
          onChange={value => update({ supportsRemoteCompact: value === "" ? null : value === "true" })}
          options={[
            { value: "", label: t(`${fields}.autoCompactModeInherit`) },
            { value: "true", label: t(`${fields}.nativeEnabled`) },
            { value: "false", label: t(`${fields}.nativeDisabled`) },
          ]} />
      </ConfigFormField>
    </div>
  );
}
