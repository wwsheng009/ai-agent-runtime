import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import type { ProviderModelDraft } from "./model-capability-draft";
import { effectivePolicyCard } from "./model-capability-summary";
import { ProviderModelCompactFields } from "./provider-model-compact-fields";
import { invalidCount, invalidRatio, sessionPolicyState, windowCounts, withRequestLimit } from "./session-policy";
import { SessionPolicyFields } from "./session-policy-fields";

const fields = "editor.providers.models.editor.fields";
const policy = `${fields}.policy`;
const sections = ["conditions", "method", "checks", "prompts"] as const;
const modes = { "": "Inherit", auto: "Auto", native: "Native", summary: "Summary", deterministic: "Deterministic", custom: "Custom" } as const;
export type PolicyTarget = { model: string; trigger: HTMLButtonElement };
type Props = { draft: ProviderModelDraft; wildcard?: ProviderModelDraft; codex?: boolean };

export function PolicySummary({ draft, wildcard, codex, preview }: Props & { preview?: boolean }) {
  const { t } = useTranslation("runtimeConfig");
  const card = effectivePolicyCard(draft, wildcard);
  const { thresholds, error, enabledChecks } = sessionPolicyState(card, wildcard, codex);
  const { requests, messages } = windowCounts(card, wildcard);
  const ratio = Number(card.autoCompactRatioText) || 0.8;
  const triggers = [
    Number(card.autoCompactTokenLimitText) > 0 ? `${card.autoCompactTokenLimitText} tokens`
      : card.autoCompactRatioText || card.maxContextTokensText ? t(`${policy}.ratio`, { value: String(Number((ratio * 100).toPrecision(10))) })
      : t(`${policy}.defaultToken`),
    Number(requests) > 0 && t(`${policy}.requests`, { value: requests }),
    Number(messages) > 0 && t(`${policy}.messages`, { value: messages }),
    ...(codex ? thresholds.map(({ dimension, start, limit }) =>
      t(`${policy}.preview_${dimension}`, { start: String(start), limit: String(limit) })) : []),
  ].filter(Boolean).join(t(`${policy}.or`));
  const strategy = card.compactSessionStrategy || wildcard?.compactSessionStrategy;
  const method = [card.autoCompactMode ? t(`${fields}.autoCompactMode${modes[card.autoCompactMode]}`) : t(`${fields}.compactSessionDefault`),
    codex && t(`${fields}.${strategy === "new_session" ? "compactSessionNew" : "compactSessionCodex"}`)].filter(Boolean).join(" · ");
  const rows = [
    [t(`${policy}.conditions`), triggers], [t(`${policy}.method`), method],
    [t(`${policy}.checks`), enabledChecks ? t(`${policy}.activeChecks`, { value: String(enabledChecks) }) : t(`${policy}.disabled`)],
  ];
  return <dl role={preview ? "status" : undefined} className="grid grid-cols-[minmax(0,auto)_minmax(0,1fr)] gap-x-3 gap-y-1.5 text-xs leading-relaxed">
    {rows.map(([label, value]) => <div className="contents" key={label}>
      <dt className="text-muted-foreground">{label}</dt><dd className="break-words tabular-nums">{value}</dd>
    </div>)}
    {!preview && error && <div className="col-span-2 text-destructive">{t(error === "native" ? `${fields}.compactSessionInvalid` : `${policy}.${error}`)}</div>}
  </dl>;
}

export function SessionPolicyPanel({ draft: original, wildcard, codex, model, onCancel, onApply }: Props & {
  model: string;
  onCancel: () => void;
  onApply: (draft: ProviderModelDraft) => void;
}) {
  const { t } = useTranslation("runtimeConfig");
  const [section, select] = useState<typeof sections[number]>("conditions");
  const [changes, setChanges] = useState<Partial<ProviderModelDraft>>({});
  const update = (patch: Partial<ProviderModelDraft>) => setChanges(prev => ({ ...prev, ...patch }));
  const draft = { ...original, ...changes };
  const [requests, setRequests] = useState(() => windowCounts(original).requests);
  const next = withRequestLimit(draft, wildcard, requests);
  const { error } = sessionPolicyState(effectivePolicyCard(next, wildcard), wildcard, codex);
  const message = invalidRatio(draft.autoCompactRatioText) ? t(`${policy}.ratioError`)
    : invalidCount(requests) || invalidCount(draft.autoCompactTokenLimitText) ? t(`${fields}.autoCompactRoundLimitInvalid`)
    : error ? t(error === "native" ? `${fields}.compactSessionInvalid` : `${policy}.${error}`)
    : draft.autoCompactMode === "custom" && (!draft.autoCompactPrompt.trim() || !draft.autoCompactResumePrompt.trim())
    ? t(`${fields}.autoCompactCustomInvalid`) : null;
  function reset() {
    setRequests("");
    setChanges({ autoCompactRatioText: "", autoCompactTokenLimitText: "", autoCompactRoundMode: "", autoCompactRoundLimitText: "",
      autoCompactMode: "", compactSessionStrategy: "", compactSessionMigrated: false, supportsRemoteCompact: null,
      autoCompactPrompt: "", autoCompactResumePrompt: "", policy: {} });
    select("conditions");
  }
  return <section data-policy-panel className="flex h-[clamp(30rem,calc(100dvh-8rem),39rem)] flex-col text-sm text-foreground">
    <div className="grid min-h-0 flex-1 grid-cols-1 grid-rows-[auto_minmax(0,1fr)] md:grid-cols-[12rem_minmax(0,1fr)] md:grid-rows-1">
      <nav aria-label={t(`${policy}.title`)} className="flex flex-wrap gap-1 border-b border-border bg-surface-softer p-2 md:flex-col md:flex-nowrap md:overflow-y-auto md:border-r md:border-b-0">
        <strong className="w-full truncate px-2 py-1 font-mono text-xs" title={model}>{model}</strong>
        {sections.map(name =>
          <button type="button" key={name} data-policy-section={name} aria-current={name === section ? "page" : undefined}
            autoFocus={name === "conditions"} onClick={() => select(name)}
            className="min-h-11 cursor-pointer rounded-card px-2 text-left text-xs hover:bg-surface focus-visible:ring-2 focus-visible:ring-accent-primary aria-[current=page]:bg-surface aria-[current=page]:font-semibold aria-[current=page]:text-accent-primary md:text-sm">
            {t(`${policy}.${name}`)}
          </button>)}
      </nav>
      <div key={section} className="min-w-0 space-y-4 overflow-y-auto p-3 sm:p-5">
        <h3 className="font-semibold">{t(`${policy}.${section}`)}</h3>
        {section === "method" || section === "prompts"
          ? <ProviderModelCompactFields codex={codex} draft={draft} wildcard={wildcard} prompts={section === "prompts"} onChange={update} />
          : <SessionPolicyFields codex={codex} draft={draft} wildcard={wildcard} section={section}
              requests={requests} setRequests={setRequests} update={update} />}
        {!message && <div className="space-y-2 rounded-card border border-border bg-surface-softer p-3">
          <h4 className="text-xs font-semibold text-accent-primary">{t(`${policy}.preview`)}</h4>
          <PolicySummary draft={next} wildcard={wildcard} codex={codex} preview />
        </div>}
      </div>
    </div>
    <div className="space-y-2 border-t border-border p-3">
      {message ? <p className="text-xs text-destructive" role="alert">{message}</p>
        : <p className="text-xs text-muted-foreground">{t(`${policy}.draft`)}</p>}
      <div className="flex flex-wrap gap-2">
        <Button type="button" data-policy-reset variant="ghost" className="mr-auto" onClick={reset}>{t(`${policy}.reset`)}</Button>
        <Button type="button" data-policy-cancel variant="secondary" onClick={onCancel}>{t(`${policy}.cancel`)}</Button>
        <Button type="button" data-policy-apply disabled={!!message} onClick={() => onApply(next)}>{t(`${policy}.apply`)}</Button>
      </div>
    </div>
  </section>;
}
