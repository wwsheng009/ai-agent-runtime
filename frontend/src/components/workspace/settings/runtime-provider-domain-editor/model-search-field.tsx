import { useEffect, useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { getWebSearchSettings, type WebSearchMode } from "@/api/runtime/web-search";
import { editorControlClassName } from "../editor-control-class";
import type { ProviderModelDraft } from "./model-capability-draft";

type ModelSearchFieldProps = {
  preference: ProviderModelDraft["webSearch"];
  onChange: (next: ProviderModelDraft["webSearch"]) => void;
};

export function ModelSearchField({ preference, onChange }: ModelSearchFieldProps) {
  const { t } = useTranslation("runtimeConfig", {
    keyPrefix: "editor.providers.models.editor.fields",
  });
  const { t: search } = useTranslation("settings", { keyPrefix: "webSearch" });
  const hintId = useId();
  const [mode, setMode] = useState<WebSearchMode | "error">();

  // A second client can change the policy. Refresh only this field, not the draft.
  useEffect(() => {
    let request: AbortController | undefined;
    function refresh() {
      request?.abort();
      request = new AbortController();
      const { signal } = request;
      getWebSearchSettings(signal).then(
        (settings) => { if (!signal.aborted) setMode(settings.nativeMode ?? "off"); },
        () => { if (!signal.aborted) setMode("error"); },
      );
    }
    refresh();
    window.addEventListener("focus", refresh);
    return () => {
      request?.abort();
      window.removeEventListener("focus", refresh);
    };
  }, []);

  const disabled = !mode || mode === "error" || mode === "adapters_only";
  const inherit = mode && mode !== "error"
    ? t("searchCurrent", { policy: search(`policy.${mode}.label`) })
    : t("searchInherit");

  function hint() {
    if (!mode) return t("searchLoading");
    if (mode === "error") return t("searchUnavailable");
    if (mode === "adapters_only") return t("searchLocked");
    if (preference?.enabled === true) return t("searchPreferHint");
    if (preference?.enabled === false) return t("searchExternalHint");
    return t("searchInheritHint");
  }

  return (
    <>
      <label className="block space-y-1 text-sm">
        {t("webSearch")}
        <select
          className={editorControlClassName}
          aria-describedby={hintId}
          disabled={disabled}
          value={String(preference?.enabled ?? "")}
          onChange={(event) => {
            if (disabled) return;
            const value = event.target.value;
            const next = { ...preference };
            if (!value) delete next.enabled;
            else next.enabled = value === "true";
            if (next.enabled) next.supported = true;
            onChange(Object.keys(next).length ? next : undefined);
          }}
        >
          <option value="">{inherit}</option>
          <option value="true">{t("searchPrefer")}</option>
          <option value="false">{t("searchExternal")}</option>
        </select>
      </label>
      <p id={hintId} className="text-xs leading-relaxed text-muted-foreground" aria-live="polite">
        {hint()}
      </p>
    </>
  );
}
