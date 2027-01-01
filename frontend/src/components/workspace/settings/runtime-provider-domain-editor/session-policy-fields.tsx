import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { ConfigFormField } from "../config-form-field";
import { editorControlClassName } from "../editor-control-class";
import type { ProviderModelDraft } from "./model-capability-fields";
import {
  budgetTemplate, invalidCount, invalidRatio, limits, requirements, requirementTemplate, windowCounts,
  type PolicyDraft, type PolicyKey,
} from "./session-policy";

const fields = "editor.providers.models.editor.fields";
const prefix = `${fields}.policy`;

export function SessionPolicyFields({ codex, draft, wildcard, section, requests, setRequests, update }: {
  codex?: boolean;
  draft: ProviderModelDraft;
  wildcard?: ProviderModelDraft;
  section: "conditions" | "checks";
  requests: string;
  setRequests: (value: string) => void;
  update: (patch: Partial<ProviderModelDraft>) => void;
}) {
  const { t } = useTranslation("runtimeConfig");
  const patch = (values: PolicyDraft) => update({ policy: { ...draft.policy, ...values } });
  const toggle = (value: string) => t(`${prefix}.${value === "true" ? "required" : "optional"}`);
  const inherit = (key: PolicyKey) => {
    const inherited = wildcard?.policy[key];
    const { legacy } = windowCounts(draft, wildcard);
    if (key === limits[0] && legacy) return t(`${prefix}.legacyValue`, { value: legacy });
    return t(`${fields}.compactSessionInherit`, {
      value: key.startsWith("require_") ? toggle(inherited || "false") : inherited || "0",
      source: inherited ? "*" : t(`${fields}.compactSessionDefault`),
    });
  };
  const invalid = (text: string) => invalidCount(text) ? t(`${prefix}.invalid`) : undefined;
  function field(key: PolicyKey) {
    const boolean = key.startsWith("require_");
    const placeholder = inherit(key);
    const props = { name: key, value: draft.policy[key] ?? "", className: editorControlClassName };
    return (
      <ConfigFormField key={key} label={t(`${prefix}.${key}`)} description={key} error={boolean ? undefined : invalid(props.value)}>
        {boolean ? (
          <select {...props} onChange={(e) => patch({ [key]: e.target.value })}>
            <option value="">{placeholder}</option>
            <option value="true">{toggle("true")}</option>
            <option value="false">{toggle("false")}</option>
          </select>
        ) : (
          <input {...props} inputMode="numeric" placeholder={placeholder}
            onChange={(e) => patch({ [key]: e.target.value })} />
        )}
      </ConfigFormField>
    );
  }
  const grid = "grid min-w-0 grid-cols-1 gap-3 md:grid-cols-2";
  const hint = "text-xs leading-relaxed text-muted-foreground";
  const legend = "mb-2 w-full border-b border-border pb-1 font-semibold";
  const template = "h-auto min-h-9 max-w-full py-1 max-md:min-h-11";
  if (section === "checks") {
    return <div className="space-y-3">
      <p>{t(`${prefix}.checksHint`)}</p>
      <p className={hint}>{t(`${prefix}.evidence`)}</p>
      <Button type="button" className={template} variant="secondary" onClick={() => patch(requirementTemplate)}>
        {t(`${prefix}.template`)}
      </Button>
      <div className={grid}>{requirements.map(field)}</div>
    </div>;
  }
  const { autoCompactRatioText: ratio, autoCompactTokenLimitText: tokens } = draft;
  return <div className="space-y-4">
    <p>{t(`${prefix}.triggers`)}</p>
    <fieldset className={grid}>
      <legend className={legend}>{t(`${prefix}.tokenUsage`)}</legend>
      <ConfigFormField label={t(`${fields}.autoCompactRatio`)} description={t(`${fields}.autoCompactRatioHint`)}
        error={invalidRatio(ratio) ? t(`${prefix}.ratioError`) : undefined}>
        <input name="auto_compact_ratio" inputMode="decimal" className={editorControlClassName}
          placeholder="0.8" value={ratio} onChange={e => update({ autoCompactRatioText: e.target.value })} />
      </ConfigFormField>
      <ConfigFormField label={t(`${fields}.autoCompactTokenLimit`)} description={t(`${fields}.autoCompactTokenLimitHint`)} error={invalid(tokens)}>
        <input name="auto_compact_token_limit" inputMode="numeric" className={editorControlClassName}
          value={tokens} onChange={e => update({ autoCompactTokenLimitText: e.target.value })} />
      </ConfigFormField>
      <p className={`${hint} md:col-span-2`}>{t(`${prefix}.${Number(tokens) > 0 ? "precedence" : "ratioHint"}`)}</p>
    </fieldset>
    <fieldset className={grid}>
      <legend className={legend}>{t(`${prefix}.windowCounts`)}</legend>
      <ConfigFormField label={t(`${prefix}.request`)} description={t(`${fields}.autoCompactRoundRequestHint`)} error={invalid(requests)}>
        <input name="auto_compact_round_limit" inputMode="numeric" className={editorControlClassName}
          placeholder={t(`${prefix}.disabled`)} value={requests} onChange={e => setRequests(e.target.value)} />
      </ConfigFormField>
      {field(limits[0])}
      <div className={`${hint} space-y-1 md:col-span-2`}>
        <p>{t(`${prefix}.windowHint`)}</p>
        <p>{t(`${fields}.autoCompactRoundRequestHint`)}</p>
        <p>{t(`${fields}.autoCompactRoundTurnHint`)}</p>
      </div>
    </fieldset>
    {codex && <fieldset className="min-w-0 space-y-3">
      <legend className={legend}>{t(`${prefix}.budget`)}</legend>
      <p>{t(`${prefix}.rotationHint`)}</p>
      <p className={hint}>{t(`${prefix}.inherit`)}</p>
      <Button type="button" className={template} variant="secondary" onClick={() => patch(budgetTemplate)}>
        {t(`${prefix}.preset`)}
      </Button>
      <div className={grid}>{limits.slice(1).map(field)}</div>
      <p className={hint}>{t(`${prefix}.counting`)}</p>
    </fieldset>}
  </div>;
}
