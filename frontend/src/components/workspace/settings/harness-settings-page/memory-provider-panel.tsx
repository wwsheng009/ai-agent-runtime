import { type TFunction } from "i18next";
import { BrainIcon } from "lucide-react";
import { useCallback, useEffect, useId, useRef, useState } from "react";

import {
  getRuntimeMemorySettings,
  saveRuntimeMemorySettings,
  type RuntimeMemoryMode,
  type RuntimeMemoryProviderOption,
  type RuntimeMemoryProviderRoute,
  type RuntimeMemoryProviderSettings,
  type RuntimeMemorySettingsResponse,
} from "@/lib/runtime-api";
import { Button } from "@/components/ui/button";
import { CheckboxInput } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";

import { editorControlClassName } from "../editor-control-class";
import { SettingsPanelCard } from "../settings-panel-card";

type StageKey = "generation" | "consolidation" | "dreaming";

const STAGES: StageKey[] = ["generation", "consolidation", "dreaming"];
const DEFAULT_REASONING_EFFORTS = ["low", "medium", "high", "max"];

function emptyRoute(): RuntimeMemoryProviderRoute {
  return { provider: "", model: "", reasoning_effort: "" };
}

function emptySettings(): RuntimeMemoryProviderSettings {
  return {
    mode: "off",
    tools: { enabled: false },
    generation: emptyRoute(),
    consolidation: emptyRoute(),
    dreaming: emptyRoute(),
  };
}

function normalizeRoute(
  route: Partial<RuntimeMemoryProviderRoute> | undefined,
): RuntimeMemoryProviderRoute {
  return {
    provider: route?.provider ?? "",
    model: route?.model ?? "",
    reasoning_effort: route?.reasoning_effort ?? "",
  };
}

function normalizeSettings(
  settings: Partial<RuntimeMemoryProviderSettings> | undefined,
): RuntimeMemoryProviderSettings {
  return {
    mode: normalizeMode(settings?.mode),
    tools: { enabled: Boolean(settings?.tools?.enabled) },
    generation: normalizeRoute(settings?.generation),
    consolidation: normalizeRoute(settings?.consolidation),
    dreaming: normalizeRoute(settings?.dreaming),
  };
}

function normalizeMode(mode: string | undefined): RuntimeMemoryMode {
  return mode === "on" || mode === "shadow" ? mode : "off";
}

function errorMessage(error: unknown) {
  return error instanceof Error && error.message.trim()
    ? error.message
    : String(error);
}

type StageCopy = {
  title: string;
  emptyProvider: string;
  modelPlaceholder: string;
  emptyReasoning: string;
};

function stageCopy(t: TFunction<"settings">, stage: StageKey): StageCopy {
  if (stage === "generation") {
    return {
      title: t("harness.memoryProviderGeneration"),
      emptyProvider: t("harness.memoryProviderAutoRoute"),
      modelPlaceholder: t("harness.memoryProviderAutoRoute"),
      emptyReasoning: t("harness.memoryProviderDefaultReasoning"),
    };
  }
  if (stage === "consolidation") {
    return {
      title: t("harness.memoryProviderConsolidation"),
      emptyProvider: t("harness.memoryProviderInheritExtraction"),
      modelPlaceholder: t("harness.memoryProviderInheritExtraction"),
      emptyReasoning: t("harness.memoryProviderInheritExtraction"),
    };
  }
  return {
    title: t("harness.memoryProviderDreaming"),
    emptyProvider: t("harness.memoryProviderInheritUpstream"),
    modelPlaceholder: t("harness.memoryProviderInheritUpstream"),
    emptyReasoning: t("harness.memoryProviderInheritUpstream"),
  };
}

function providerModels(
  providers: RuntimeMemoryProviderOption[],
  providerName: string,
  currentModel: string,
): string[] {
  const selected = providerName
    ? providers.find((provider) => provider.name === providerName)
    : undefined;
  const source = selected
    ? [selected.default_model ?? "", ...(selected.models ?? [])]
    : providers.flatMap((provider) => [
        provider.default_model ?? "",
        ...(provider.models ?? []),
      ]);
  const seen = new Set<string>();
  const models: string[] = [];
  for (const raw of [...source, currentModel]) {
    const model = raw.trim();
    if (!model || seen.has(model)) continue;
    seen.add(model);
    models.push(model);
  }
  return models;
}

export function MemoryProviderPanel({
  t,
  workspacePath,
}: {
  t: TFunction<"settings">;
  workspacePath: string;
}) {
  const baseId = useId();
  const [settings, setSettings] = useState<RuntimeMemoryProviderSettings>(
    emptySettings,
  );
  const [providers, setProviders] = useState<RuntimeMemoryProviderOption[]>([]);
  const [reasoningEfforts, setReasoningEfforts] = useState<string[]>(
    DEFAULT_REASONING_EFFORTS,
  );
  const [configPath, setConfigPath] = useState("");
  const [warnings, setWarnings] = useState<string[]>([]);
  const [restartRequired, setRestartRequired] = useState(false);
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const requestSeq = useRef(0);

  const applyResponse = useCallback(
    (response: RuntimeMemorySettingsResponse) => {
      setSettings(normalizeSettings(response.settings));
      setProviders(response.providers ?? []);
      if (response.reasoning_efforts?.length) {
        setReasoningEfforts(response.reasoning_efforts);
      }
      setConfigPath(response.config_path ?? "");
      setWarnings(response.warnings ?? []);
      setRestartRequired(Boolean(response.restart_required));
    },
    [],
  );

  const reload = useCallback(async () => {
    if (!workspacePath) {
      setSettings(emptySettings());
      setProviders([]);
      setConfigPath("");
      setWarnings([]);
      setRestartRequired(false);
      setError(null);
      setNotice(null);
      return;
    }
    const requestId = ++requestSeq.current;
    setLoading(true);
    setError(null);
    try {
      const response = await getRuntimeMemorySettings(workspacePath);
      if (requestId !== requestSeq.current) return;
      applyResponse(response);
    } catch (loadError) {
      if (requestId === requestSeq.current) {
        setError(
          `${t("harness.memoryProviderLoadFailed")}: ${errorMessage(loadError)}`,
        );
      }
    } finally {
      if (requestId === requestSeq.current) setLoading(false);
    }
  }, [applyResponse, t, workspacePath]);

  useEffect(() => {
    void reload();
  }, [reload]);

  function updateRoute(
    stage: StageKey,
    field: keyof RuntimeMemoryProviderRoute,
    value: string,
  ) {
    setSettings((current) => ({
      ...current,
      [stage]: { ...current[stage], [field]: value },
    }));
  }

  async function save() {
    if (!workspacePath) return;
    setSaving(true);
    setError(null);
    setNotice(null);
    try {
      const response = await saveRuntimeMemorySettings(
        {
          mode: settings.mode,
          tools: { ...settings.tools },
          generation: { ...settings.generation },
          consolidation: { ...settings.consolidation },
          dreaming: { ...settings.dreaming },
        },
        workspacePath,
      );
      applyResponse(response);
      setNotice(t("harness.memoryProviderSaved"));
    } catch (saveError) {
      setError(
        `${t("harness.memoryProviderSaveFailed")}: ${errorMessage(saveError)}`,
      );
    } finally {
      setSaving(false);
    }
  }

  const disabled = loading || saving;
  const visibleWarnings =
    warnings.length > 0
      ? warnings
      : restartRequired
        ? [t("harness.memoryProviderRestartRequired")]
        : [];

  return (
    <SettingsPanelCard
      title={t("harness.memoryProviderTitle")}
      icon={
        <BrainIcon aria-hidden="true" size={16} className="text-accent-primary" />
      }
    >
      <p className="text-xs text-muted-foreground">
        {t("harness.memoryProviderDescription")}
      </p>
      <div className="mt-3 flex flex-wrap items-end gap-3">
        <label className="block min-w-[220px] space-y-1">
          <span className="text-xs text-muted-foreground">
            {t("harness.memoryProviderMode")}
          </span>
          <select
            aria-label={t("harness.memoryProviderMode")}
            className={editorControlClassName}
            disabled={disabled}
            value={settings.mode}
            onChange={(event) =>
              setSettings((current) => ({
                ...current,
                mode: normalizeMode(event.target.value),
              }))
            }
          >
            <option value="off">{t("harness.memoryProviderModeOff")}</option>
            <option value="shadow">{t("harness.memoryProviderModeShadow")}</option>
            <option value="on">{t("harness.memoryProviderModeOn")}</option>
          </select>
        </label>
        <p className="max-w-xl text-xs text-muted-foreground">
          {t("harness.memoryProviderModeHint")}
        </p>
      </div>
      <div className="mt-3 rounded-card border border-border bg-surface-softer px-3 py-2.5">
        <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
          <label
            htmlFor={`${baseId}-memory-tools-enabled`}
            className="flex cursor-pointer items-center gap-2 text-xs font-medium text-foreground"
          >
            <CheckboxInput
              id={`${baseId}-memory-tools-enabled`}
              aria-describedby={`${baseId}-memory-tools-hint`}
              disabled={disabled}
              checked={settings.tools.enabled}
              onChange={(event) =>
                setSettings((current) => ({
                  ...current,
                  tools: { enabled: event.target.checked },
                }))
              }
            />
            {t("harness.memoryProviderToolsEnabled")}
          </label>
          <p
            id={`${baseId}-memory-tools-hint`}
            className={
              settings.tools.enabled && settings.mode !== "on"
                ? "max-w-xl text-xs text-accent-orange"
                : "max-w-xl text-xs text-muted-foreground"
            }
          >
            {settings.tools.enabled && settings.mode !== "on"
              ? t("harness.memoryProviderToolsModeWarning", {
                  mode: settings.mode,
                })
              : t("harness.memoryProviderToolsHint")}
          </p>
        </div>
      </div>
      <div className="mt-3 grid gap-3 lg:grid-cols-3" aria-busy={disabled}>
        {STAGES.map((stage) => {
          const copy = stageCopy(t, stage);
          const route = settings[stage];
          const knownProvider = providers.some(
            (provider) => provider.name === route.provider,
          );
          const knownReasoning = reasoningEfforts.includes(route.reasoning_effort);
          const modelListId = `${baseId}-${stage}-models`;
          return (
            <fieldset
              key={stage}
              className="min-w-0 rounded-card border border-border bg-surface-softer p-3"
            >
              <legend className="px-1 text-xs font-semibold text-foreground">
                {copy.title}
              </legend>
              <div className="space-y-2.5">
                <label className="block space-y-1">
                  <span className="text-xs text-muted-foreground">
                    {t("harness.memoryProviderProvider")}
                  </span>
                  <select
                    aria-label={`${copy.title} ${t("harness.memoryProviderProvider")}`}
                    className={editorControlClassName}
                    disabled={disabled}
                    value={route.provider}
                    onChange={(event) =>
                      updateRoute(stage, "provider", event.target.value)
                    }
                  >
                    <option value="">{copy.emptyProvider}</option>
                    {providers.map((provider) => (
                      <option key={provider.name} value={provider.name}>
                        {provider.enabled
                          ? provider.name
                          : `${provider.name} (${t("harness.memoryProviderDisabled")})`}
                      </option>
                    ))}
                    {route.provider && !knownProvider ? (
                      <option value={route.provider}>
                        {route.provider} ({t("harness.memoryProviderCurrent")})
                      </option>
                    ) : null}
                  </select>
                </label>
                <label className="block space-y-1">
                  <span className="text-xs text-muted-foreground">
                    {t("harness.memoryProviderModel")}
                  </span>
                  <Input
                    aria-label={`${copy.title} ${t("harness.memoryProviderModel")}`}
                    disabled={disabled}
                    list={modelListId}
                    placeholder={copy.modelPlaceholder}
                    value={route.model}
                    onChange={(event) =>
                      updateRoute(stage, "model", event.target.value)
                    }
                  />
                  <datalist id={modelListId}>
                    {providerModels(
                      providers,
                      route.provider,
                      route.model,
                    ).map((model) => (
                      <option key={model} value={model} />
                    ))}
                  </datalist>
                </label>
                <label className="block space-y-1">
                  <span className="text-xs text-muted-foreground">
                    {t("harness.memoryProviderReasoning")}
                  </span>
                  <select
                    aria-label={`${copy.title} ${t("harness.memoryProviderReasoning")}`}
                    className={editorControlClassName}
                    disabled={disabled}
                    value={route.reasoning_effort}
                    onChange={(event) =>
                      updateRoute(stage, "reasoning_effort", event.target.value)
                    }
                  >
                    <option value="">{copy.emptyReasoning}</option>
                    {reasoningEfforts.map((effort) => (
                      <option key={effort} value={effort}>
                        {effort}
                      </option>
                    ))}
                    {route.reasoning_effort && !knownReasoning ? (
                      <option value={route.reasoning_effort}>
                        {route.reasoning_effort}
                      </option>
                    ) : null}
                  </select>
                </label>
              </div>
            </fieldset>
          );
        })}
      </div>

      {error ? (
        <p
          role="alert"
          className="mt-3 rounded-card border border-danger/30 bg-danger/5 px-3 py-2 text-xs text-danger"
        >
          {error}
        </p>
      ) : null}
      {notice ? (
        <p
          role="status"
          className="mt-3 rounded-card border border-accent/30 bg-accent/5 px-3 py-2 text-xs text-foreground"
        >
          {notice}
        </p>
      ) : null}
      {visibleWarnings.length > 0 ? (
        <p
          role="status"
          className="mt-3 rounded-card border border-border bg-surface-softer px-3 py-2 text-xs text-muted-foreground"
        >
          {visibleWarnings.join(" ")}
        </p>
      ) : null}
      <div className="mt-3 flex flex-wrap items-center justify-between gap-2">
        <span className="text-xs text-muted-foreground">
          {configPath
            ? t("harness.memoryProviderConfigPath", { path: configPath })
            : loading
              ? t("harness.memoryProviderLoading")
              : null}
        </span>
        <Button
          size="sm"
          disabled={disabled || !workspacePath}
          onClick={() => void save()}
        >
          {saving
            ? t("harness.memoryProviderSaving")
            : t("harness.memoryProviderSave")}
        </Button>
      </div>
    </SettingsPanelCard>
  );
}
