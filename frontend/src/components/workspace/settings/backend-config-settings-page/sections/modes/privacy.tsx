import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { getConfigValueAtPath, setConfigValueAtPath } from "../../../runtime-config-editor-utils";
import { readPrivacy, serializePrivacyRules, type PrivacyDraft } from "../../../runtime-provider-domain-editor/privacy-draft";
import { ProviderPrivacyFields } from "../../../runtime-provider-domain-editor/provider-privacy-fields";
import type { ConfigEditorCore } from "../../use-config-core";

const path = ["providers", "privacy"];

export function PrivacyModeSection({ core }: { core: ConfigEditorCore }) {
  const { t } = useTranslation("runtimeConfig", { keyPrefix: "editor.providers.privacy" });
  const defaults = core.document?.privacy_defaults;
  const value = readPrivacy(getConfigValueAtPath(core.draftParsed, path) ?? defaults);
  function change(next: PrivacyDraft) {
    const { enabled, rules } = next;
    core.setDraftParsed((current: unknown) => setConfigValueAtPath(current, path, {
      enabled,
      rules: serializePrivacyRules(rules),
    }));
  }

  return (
    <section className="space-y-3 rounded-panel border border-border bg-surface p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-base font-semibold">{t("title")}</h2>
        {defaults && (
          <Button variant="secondary" size="sm" onClick={() => {
            if (window.confirm(t("confirmRestore"))) {
              change({ ...value, rules: readPrivacy(defaults).rules });
            }
          }}>{t("restore")}</Button>
        )}
      </div>
      <ProviderPrivacyFields global value={value} onChange={change} />
    </section>
  );
}
