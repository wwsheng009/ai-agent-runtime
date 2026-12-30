import { useEffect, useId, useLayoutEffect, useRef, useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";

import {
  getWebSearchSettings,
  saveWebSearchSettings,
  type SearchAdapter,
  type WebSearchMode,
  type WebSearchSettings,
} from "@/api/runtime/web-search";
import { Button } from "@/components/ui/button";
import { editorControlClassName as control } from "./editor-control-class";

const grid = "grid min-w-0 grid-cols-1 gap-3 sm:grid-cols-2";
const card = "space-y-3 rounded-card border border-border bg-surface p-4";
const hint = "text-xs leading-relaxed text-muted-foreground";

function hasPrimaryAdapter(data: WebSearchSettings) {
  return Array.isArray(data?.providers) && Array.isArray(data.adapters)
    && data.adapters.every(adapter => typeof adapter?.id === "string")
    && data.adapters.some(adapter => adapter.id === data.providers[0]);
}

function hasSearchEdits(form: HTMLFormElement, saved: WebSearchSettings, adapter: SearchAdapter, providers: string[]) {
  if (providers.length !== saved.providers.length ||
      providers.some((id, index) => id !== saved.providers[index])) return true;

  const fields = new FormData(form);
  const changed = (name: string, initial?: number | string) =>
    fields.has(name) && fields.get(name) !== String(initial ?? "");
  return changed("nativeMode", saved.nativeMode ?? "off")
    || changed("defaultCount", saved.defaultCount)
    || changed("requestTimeoutMs", saved.requestTimeoutMs)
    || changed("chainTimeoutMs", saved.chainTimeoutMs)
    || fields.has("strictMultiQuery") !== Boolean(saved.strictMultiQuery)
    || fields.has("resetKey") || Boolean(fields.get("apiKey"))
    || changed("baseURL", adapter.baseURL)
    || changed("maxResults", adapter.maxResults)
    || changed("model", adapter.model)
    || changed("summaryLimit", adapter.summaryLimit);
}

type WebSearchSettingsProps = {
  onDirtyChange?: (dirty: boolean) => void;
  onSavingChange?: (saving: boolean) => void;
};

export function WebSearchSettingsPage({ onDirtyChange, onSavingChange }: WebSearchSettingsProps) {
  const { t } = useTranslation("settings", { keyPrefix: "webSearch" });
  const [settings, setSettings] = useState<WebSearchSettings>();
  const [pendingProviders, setPendingProviders] = useState<string[]>();
  const providers = pendingProviders ?? settings?.providers;
  const formRef = useRef<HTMLFormElement>(null);
  const [editVersion, setEditVersion] = useState(0);
  const policyHintId = useId();
  const [pendingMode, setPendingMode] = useState<WebSearchMode>();
  const nativeMode = pendingMode ?? settings?.nativeMode ?? "off";
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(true);
  const [saved, setSaved] = useState(false);
  const [saveVersion, setSaveVersion] = useState(0);
  const [revision, setRevision] = useState(0);

  useEffect(() => {
    let active = true;
    getWebSearchSettings().then(
      (data) => {
        if (!active) return;
        if (hasPrimaryAdapter(data)) setSettings(data);
        setBusy(false);
      },
      (err: Error) => { if (active) { setError(err.message); setBusy(false); } },
    );
    return () => { active = false; };
  }, [revision]);

  const adapter = settings?.adapters.find((a) => a.id === providers?.[0]);
  // 等切换主搜索源、重置凭据等操作更新了实际控件后再比较。只向设置窗口传递布尔值。
  useLayoutEffect(() => {
    if (busy || !formRef.current || !settings || !adapter || !providers) return;
    onDirtyChange?.(hasSearchEdits(formRef.current, settings, adapter, providers));
  }, [adapter, busy, editVersion, onDirtyChange, providers, settings]);

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!settings || !adapter || !providers || busy) return;
    const fields = new FormData(event.currentTarget);
    const resetKey = fields.has("resetKey");
    setError("");
    setBusy(true);
    onSavingChange?.(true);
    try {
      const result = await saveWebSearchSettings({
        providers,
        nativeMode,
        defaultCount: Number(fields.get("defaultCount")),
        requestTimeoutMs: Number(fields.get("requestTimeoutMs")),
        chainTimeoutMs: Number(fields.get("chainTimeoutMs")),
        strictMultiQuery: fields.has("strictMultiQuery"),
        ...(adapter.keyEnv && {
          baseURL: resetKey ? adapter.defaultURL : String(fields.get("baseURL")),
          apiKey: String(fields.get("apiKey") ?? "").trim(),
          resetKey,
          maxResults: Number(fields.get("maxResults")),
          model: String(fields.get("model") ?? "").trim(),
          summaryLimit: Number(fields.get("summaryLimit")),
        }),
      });
      if (!hasPrimaryAdapter(result)) {
        setError(t("failed"));
        return;
      }
      setSettings(result);
      setPendingProviders(undefined);
      setPendingMode(undefined);
      setSaveVersion((n) => n + 1);
      setSaved(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : t("failed"));
    } finally {
      setBusy(false);
      onSavingChange?.(false);
    }
  }

  return (
    <section className="space-y-4 text-sm text-foreground">
      <p className={hint}>{t("description")}</p>
      {settings?.environmentOverride && <p role="status" className="text-analytics-warning">{t("override")}</p>}
      {settings && adapter && providers ? (
        <form ref={formRef} onSubmit={save} onChange={() => {
          setEditVersion(n => n + 1);
          setSaved(false);
          setError("");
        }}>
          <fieldset disabled={busy} className="min-w-0 space-y-4">
            <div className={card}>
              <label className="block">{t("nativeMode")}
                <select className={control} name="nativeMode" value={nativeMode}
                  aria-describedby={policyHintId}
                  onChange={(e) => setPendingMode(e.target.value as WebSearchMode)}>
                  <option value="off">{t("policy.off.label")}</option>
                  <option value="prefer">{t("policy.prefer.label")}</option>
                  <option value="adapters_only">{t("policy.adapters_only.label")}</option>
                  {settings.nativeMode === "force" && <option value="force">{t("policy.force.label")}</option>}
                </select>
              </label>
              <p id={policyHintId} className={hint} aria-live="polite">{t(`policy.${nativeMode}.hint`)}</p>
              <div className={grid}>
                <label>{t("primary")}
                  <select className={control} name="primary" value={adapter.id} onChange={(e) => {
                    const id = e.target.value;
                    setPendingProviders([id, ...providers.slice(1).filter((p) => p !== id)]);
                  }}>
                    {settings.adapters.map((a) => <option key={a.id} value={a.id}>{a.name}</option>)}
                  </select>
                </label>
                <label>{t("count")}
                  <input key={saveVersion} className={control} name="defaultCount" type="number" min={1} max={10} required defaultValue={settings.defaultCount} />
                </label>
              </div>
              {adapter.keyEnv ? (
                <AdapterFields key={`${adapter.id}-${saveVersion}`} adapter={adapter} />
              ) : <p className={hint}>{t("noKey")}</p>}
            </div>
            <div className={card}>
              <h3 className="font-medium">{t("fallback")}</h3>
              <p className={hint}>{t("order")}</p>
              <div className="flex flex-wrap gap-x-4 gap-y-2">
                {settings.adapters.filter((a) => a.id !== adapter.id).map((a) => {
                  const rank = providers.indexOf(a.id);
                  return <label className="flex items-center gap-1.5" key={a.id}>
                    <input type="checkbox" checked={rank > 0} disabled={!a.configured && rank < 0}
                      onChange={(e) => setPendingProviders(e.target.checked
                        ? [...providers, a.id] : providers.filter((p) => p !== a.id))} />
                    {rank > 0 && `${rank}. `}{a.name}{!a.configured && t("missing")}
                  </label>;
                })}
              </div>
            </div>
            <details className={card}>
              <summary className="cursor-pointer font-medium">{t("advanced")}</summary>
              <div className={grid} key={saveVersion}>
                <label>{t("requestTimeout")}
                  <input className={control} type="number" name="requestTimeoutMs" min={1} max={120000} required defaultValue={settings.requestTimeoutMs} />
                </label>
                <label>{t("chainTimeout")}
                  <input className={control} type="number" name="chainTimeoutMs" min={1} max={120000} required defaultValue={settings.chainTimeoutMs} />
                </label>
              </div>
              <label className="flex items-center gap-2"><input key={saveVersion} type="checkbox" name="strictMultiQuery" defaultChecked={settings.strictMultiQuery} />{t("strict")}</label>
            </details>
            <Button type="submit">{busy ? t("saving") : t("save")}</Button>
          </fieldset>
        </form>
      ) : busy ? <p role="status">{t("loading")}</p> : (
        <>
          <p role="alert" className="text-analytics-danger">{error || t("loadFailed")}</p>
          <Button onClick={() => { setError(""); setBusy(true); setRevision(revision + 1); }}>{t("retry")}</Button>
        </>
      )}
      {settings && error && <p role="alert" className="text-analytics-danger">{error}</p>}
      {saved && <p role="status">{t("saved")}</p>}
    </section>
  );
}

function AdapterFields({ adapter }: { adapter: SearchAdapter }) {
  const { t } = useTranslation("settings", { keyPrefix: "webSearch" });
  const [reset, setReset] = useState(false);
  const [url, setUrl] = useState(adapter.baseURL ?? "");
  const changed = url.trim().replace(/\/+$/, "") !== adapter.baseURL;
  return (
    <>
      <div className={grid}>
        <label>{t("baseURL")}
          <input className={control} name="baseURL" type="url" pattern="https://.*" required disabled={reset}
            value={reset ? adapter.defaultURL : url} onChange={(e) => setUrl(e.target.value)} />
        </label>
        <label>{t("apiKey")}
          <input className={control} name="apiKey" type="password" autoComplete="new-password" disabled={reset}
            required={!reset && (changed || !adapter.configured)}
            placeholder={changed ? t("newKey") : adapter.configured ? t("keepKey") : adapter.keyEnv} />
        </label>
        <label>{t("maxResults")}
          <input className={control} name="maxResults" type="number" min={1} max={10} required defaultValue={adapter.maxResults} />
        </label>
        {adapter.id === "deepseek" && <label>{t("summaryLimit")}
          <input className={control} name="summaryLimit" type="number" min={-1} max={800} required defaultValue={adapter.summaryLimit} />
        </label>}
        {adapter.id === "perplexity" && <label>{t("model")}
          <input className={control} name="model" maxLength={200} required defaultValue={adapter.model} />
        </label>}
      </div>
      <p className={hint}>{t("secretHint", { env: adapter.keyEnv ?? "" })}</p>
      {(adapter.credential !== "env" || adapter.baseURL !== adapter.defaultURL) && (
        <label className="flex items-center gap-2"><input type="checkbox" name="resetKey" checked={reset}
          onChange={(e) => setReset(e.target.checked)} />{t("reset")}</label>
      )}
    </>
  );
}
