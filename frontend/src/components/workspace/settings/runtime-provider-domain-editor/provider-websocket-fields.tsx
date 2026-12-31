import type { Dispatch, SetStateAction } from "react";
import { useTranslation } from "react-i18next";

import { Select } from "@/components/ui/select";
import { ConfigFormField } from "../config-form-field";
import { editorControlClassName } from "../editor-control-class";
import { isConfigRecord } from "../runtime-provider-config-utils";
import {
  parseJsonRecord,
  type ProviderDraftInput,
} from "../runtime-provider-domain-form-utils";

type Props = {
  draft: ProviderDraftInput;
  setDraft: Dispatch<SetStateAction<ProviderDraftInput>>;
};

type Field = "remote_compaction" | "supports_websockets" | "reuse" | "incremental" | "startup";

// The advanced JSON editor and these controls share one source of truth.
// Each parse returns a fresh object. Keep all unrelated fields intact.
function readSettings(json: string) {
  const { record } = parseJsonRecord(json, "");
  if (!record) return null;
  const codex = record.codex ?? {};
  if (!isConfigRecord(codex)) return null;
  const ws = codex.websocket ?? {};
  if (!isConfigRecord(ws)) return null;
  return { record, codex, ws };
}

function editSettings(json: string, field: Field, value: string) {
  const settings = readSettings(json);
  if (!settings) return json;
  const { record, codex, ws } = settings;
  const target = field === "supports_websockets" || field === "remote_compaction" ? codex : ws;
  if (!value) delete target[field];
  else target[field] = field === "startup" || field === "remote_compaction" ? value : value === "true";
  if (field === "reuse" && ws.reuse === false) {
    if (ws.incremental === true) delete ws.incremental;
    if (String(ws.startup).trim().toLowerCase() !== "off") delete ws.startup;
  }
  if (target === ws) {
    if (Object.keys(ws).length) codex.websocket = ws;
    else delete codex.websocket;
  }
  if (Object.keys(codex).length) record.codex = codex;
  else delete record.codex;
  return JSON.stringify(record, null, 2);
}

export function ProviderCodexFields({ draft, setDraft }: Props) {
  const { t } = useTranslation("runtimeConfig", { keyPrefix: "editor.providers" });
  const settings = readSettings(draft.extraJson);
  if (!settings) {
    return <p role="alert" className="text-sm text-analytics-warning">{t("websocket.invalidJson")}</p>;
  }
  const change = (field: Field, value: string) => setDraft((current) => ({
    ...current,
    extraJson: editSettings(current.extraJson, field, value),
  }));
  return (
    <>
      <ConfigFormField
        label={t("remoteCompaction.label")}
        description={t("remoteCompaction.hint")}
      >
        <Select
          ariaLabel={t("remoteCompaction.label")}
          className="w-full"
          triggerClassName={editorControlClassName}
          value={String(settings.codex.remote_compaction ?? "")}
          onChange={(value) => change("remote_compaction", value)}
          options={[
            { value: "", label: t("remoteCompaction.default") },
            { value: "v1", label: t("remoteCompaction.v1") },
            { value: "v2", label: t("remoteCompaction.v2") },
          ]}
        />
      </ConfigFormField>
      <ProviderWebSocketFields settings={settings} change={change} />
    </>
  );
}

function ProviderWebSocketFields({ settings, change }: {
  settings: NonNullable<ReturnType<typeof readSettings>>;
  change: (field: Field, value: string) => void;
}) {
  const { t } = useTranslation("runtimeConfig", { keyPrefix: "editor.providers.websocket" });
  const { codex, ws } = settings;
  const http = codex.supports_websockets === false;
  const single = ws.reuse === false;
  const fields = [
    ["supports_websockets", t("transport"), t("auto"), t("prefer"), t("http")],
    ["reuse", t("reuse"), t("reuseDefault"), t("session"), t("single")],
    ["incremental", t("incremental"), single ? t("inactive") : t("deltaDefault"), t("delta"), t("full")],
    ["startup", t("startup"), single ? t("inactive") : t("warmDefault"), t("prewarm"), t("off")],
  ] as const;

  return (
    <section aria-label={t("title")} className="space-y-2">
      <h3 className="text-sm font-semibold text-foreground">{t("title")}</h3>
      <p className="text-xs text-muted-foreground">{t("scope")}</p>
      <div className="grid gap-3 md:grid-cols-2">
        {fields.map(([field, label, fallback, on, off]) => {
          const value = field === "supports_websockets" ? codex[field] : ws[field];
          const dependent = field === "incremental" || field === "startup";
          return (
            <ConfigFormField key={field} label={label}>
              <Select
                ariaLabel={label}
                className="w-full"
                triggerClassName={editorControlClassName}
                disabled={(http && field !== "supports_websockets") || (single && dependent)}
                value={String(value ?? "").trim().toLowerCase()}
                onChange={(choice) => change(field, choice)}
                options={[
                  { value: "", label: fallback },
                  ...(field === "startup"
                    ? [
                        { value: "prewarm", label: on },
                        { value: "connect", label: t("connect") },
                        { value: "off", label: off },
                      ]
                    : [{ value: "true", label: on }, { value: "false", label: off }]),
                ]}
              />
            </ConfigFormField>
          );
        })}
      </div>
      <p aria-live="polite" className="text-xs text-muted-foreground">
        {http ? t("httpHint") : single ? t("singleHint") : t("usage")}
      </p>
    </section>
  );
}
