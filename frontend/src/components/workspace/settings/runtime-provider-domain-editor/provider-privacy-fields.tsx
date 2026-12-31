import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { CheckboxInput } from "@/components/ui/checkbox";
import { Select } from "@/components/ui/select";

import { editorControlClassName, editorTextareaClassName } from "../editor-control-class";
import type { PrivacyDraft, PrivacyRule } from "./privacy-draft";

type Props = {
  global?: boolean;
  value: PrivacyDraft;
  onChange: (privacy: PrivacyDraft) => void;
};

export function ProviderPrivacyFields({ value, onChange, global = false }: Props) {
  const { t } = useTranslation("runtimeConfig", { keyPrefix: "editor.providers.privacy" });
  const { rules } = value;

  function update(index: number, patch: Partial<PrivacyRule>) {
    onChange({
      ...value,
      rules: rules.map((rule, i) => i === index ? { ...rule, ...patch } : rule),
    });
  }

  function move(index: number, to: number) {
    const next = [...rules];
    [next[index], next[to]] = [next[to], next[index]];
    onChange({ ...value, rules: next });
  }

  return (
    <div role={global ? undefined : "tabpanel"} className="space-y-3">
      {!global && (
        <div className="space-y-1 rounded-card border border-border p-3">
          <label className="flex items-center gap-2 text-sm font-medium">
            <CheckboxInput
              checked={value.inherit_rules}
              onChange={(event) => onChange({ ...value, inherit_rules: event.target.checked })}
            />
            {t("inheritRules")}
          </label>
          <p className="text-xs leading-5 text-muted-foreground">{t("inheritHint")}</p>
        </div>
      )}
      <div className="space-y-3" hidden={!global && value.inherit_rules}>
      {global && (
        <div className="space-y-2 rounded-card border border-border bg-surface-softer p-3">
          <label className="flex items-center gap-2 text-sm font-medium">
            <CheckboxInput
              checked={value.enabled}
              onChange={(event) => onChange({ ...value, enabled: event.target.checked })}
            />
            {t("globalEnable")}
          </label>
          <p className="text-xs leading-5 text-muted-foreground">{t("globalScope")}</p>
        </div>
      )}
      {!global && (
        <p className="text-xs leading-5 text-muted-foreground">{t("scope")}</p>
      )}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-sm font-semibold">{t("rules")}</h3>
        <Button
          type="button"
          size="sm"
          variant="secondary"
          onClick={() => onChange({
            ...value, rules: [...rules, { kind: "literal", pattern: "", replacement: "", enabled: true }],
          })}
        >
          {t("add")}
        </Button>
      </div>
      <p className="text-xs leading-5 text-muted-foreground">{t("hint")}</p>
      {rules.length === 0 && (
        <p className="rounded-card border border-dashed border-border p-4 text-center text-sm text-muted-foreground">
          {t("empty")}
        </p>
      )}
      {rules.map((rule, i) => (
        <fieldset key={i} className="min-w-0 space-y-2 rounded-card border border-border p-3">
          <legend className="px-1 text-xs text-muted-foreground">{t("number", { number: String(i + 1) })}</legend>
          <label className="flex items-center gap-2 text-xs font-medium">
            <CheckboxInput
              checked={rule.enabled !== false}
              onChange={(event) => update(i, { enabled: event.target.checked })}
            />
            {t("enabled")}
          </label>
          <div
            className={"grid items-start gap-3 md:grid-cols-[9rem_minmax(0,1fr)_minmax(0,1fr)]" + (rule.enabled === false ? " opacity-60" : "")}
          >
            <div className="grid gap-1 text-sm">
              {t("kind")}
              <Select
                ariaLabel={t("kind")}
                triggerClassName={editorControlClassName}
                value={rule.kind}
                onChange={(v) => update(i, { kind: v === "regex" ? "regex" : "literal" })}
                options={[
                  { value: "literal", label: t("literal") },
                  { value: "regex", label: t("regex") },
                ]}
              />
            </div>
            {(["pattern", "replacement"] as const).map((field) => (
              <label key={field} className="grid min-w-0 gap-1 text-sm">
                {t(field)}
                <textarea
                  rows={2}
                  className={editorTextareaClassName + " min-w-0 resize-y font-mono"}
                  aria-required={field === "pattern" && rule.enabled !== false || undefined}
                  aria-invalid={field === "pattern" && rule.enabled !== false && rule.pattern === "" || undefined}
                  value={rule[field]}
                  placeholder={field === "pattern" ? t(rule.kind === "regex" ? "regexExample" : "example") : "[PRIVATE_1]"}
                  spellCheck={false}
                  autoComplete="off"
                  onChange={(event) => update(i, { [field]: event.target.value })}
                />
              </label>
            ))}
          </div>
          <div className="flex flex-wrap justify-end gap-2">
            <Button type="button" size="sm" variant="ghost" disabled={!i} onClick={() => move(i, i - 1)}>{t("up")}</Button>
            <Button type="button" size="sm" variant="ghost" disabled={i === rules.length - 1} onClick={() => move(i, i + 1)}>{t("down")}</Button>
            <Button type="button" size="sm" variant="ghost" onClick={() => onChange({
              ...value, rules: rules.filter((_, index) => index !== i),
            })}>{t("remove")}</Button>
          </div>
        </fieldset>
      ))}
      </div>
    </div>
  );
}
