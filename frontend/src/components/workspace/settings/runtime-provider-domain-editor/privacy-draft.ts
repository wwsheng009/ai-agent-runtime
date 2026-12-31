import { isConfigRecord } from "../runtime-provider-config-utils";

export type PrivacyRule = {
  kind: "literal" | "regex";
  pattern: string;
  replacement: string;
  enabled: boolean;
};

export type PrivacyDraft = { enabled: boolean; inherit_rules: boolean; rules: PrivacyRule[] };

export function readPrivacy(raw: unknown): PrivacyDraft {
  const source = isConfigRecord(raw) ? raw : {};
  const rules = Array.isArray(source.rules) ? source.rules : [];
  const rawInherit = typeof source.inherit_rules === "boolean"
    ? source.inherit_rules
    : typeof source.inherit_global === "boolean"
      ? source.inherit_global
      : rules.length === 0;
  return {
    enabled: source.enabled === true,
    inherit_rules: rawInherit,
    rules: rules.filter(isConfigRecord).map((rule) => ({
      kind: rule.kind === "regex" ? "regex" : "literal",
      pattern: typeof rule.pattern === "string" ? rule.pattern : "",
      replacement: typeof rule.replacement === "string" ? rule.replacement : "",
      enabled: rule.enabled !== false,
    })),
  };
}

/** Enabled defaults to true in the backend; only persist explicit opt-outs. */
export function serializePrivacyRules(rules: PrivacyRule[]) {
  return rules.map(({ kind, pattern, replacement, enabled }) => ({
    kind,
    pattern,
    replacement,
    ...(enabled ? {} : { enabled: false }),
  }));
}
