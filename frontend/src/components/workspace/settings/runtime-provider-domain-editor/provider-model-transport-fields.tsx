import { useTranslation } from "react-i18next";

import type { TFunction } from "i18next";

import { Select } from "@/components/ui/select";

import { ConfigFormField } from "../config-form-field";
import { editorControlClassName } from "../editor-control-class";
import {
  effectiveProviderModelUserAgentMode,
  extractCodexVersionFromUserAgent,
  type ProviderModelDraft,
  type ProviderModelUserAgentMode,
  validateProviderModelUserAgent,
} from "./model-capability-draft";

export function ProviderModelTransportFields({
  draft,
  onChange: update,
}: {
  draft: ProviderModelDraft;
  onChange: (patch: Partial<ProviderModelDraft>) => void;
}) {
  const { t } = useTranslation("runtimeConfig");
  const userAgentMode = effectiveProviderModelUserAgentMode(draft);
  const userAgentError = userAgentValidationMessage(
    validateProviderModelUserAgent(draft),
    t,
  );

  function handleUserAgentModeChange(value: string) {
    const mode = value as Exclude<ProviderModelUserAgentMode, "">;
    if (mode === "codex") {
      const version =
        userAgentMode === "custom"
          ? extractCodexVersionFromUserAgent(draft.userAgent)
          : draft.codexVersion.trim();
      update({
        userAgentMode: "codex",
        userAgent: "",
        codexVersion: version,
      });
      return;
    }
    update({
      userAgentMode: mode,
      userAgent: "",
      codexVersion: "",
    });
  }

  return (
    <div className="grid gap-2 md:grid-cols-2">
      <ConfigFormField
        label={t("editor.providers.models.editor.fields.userAgentMode")}
        description={t(
          "editor.providers.models.editor.fields.userAgentModeHint",
        )}
      >
        <Select
          ariaLabel={t(
            "editor.providers.models.editor.fields.userAgentMode",
          )}
          value={userAgentMode}
          onChange={handleUserAgentModeChange}
          options={[
            {
              value: "inherit",
              label: t(
                "editor.providers.models.editor.fields.userAgentModeInherit",
              ),
            },
            {
              value: "codex",
              label: t(
                "editor.providers.models.editor.fields.userAgentModeCodex",
              ),
            },
            {
              value: "custom",
              label: t(
                "editor.providers.models.editor.fields.userAgentModeCustom",
              ),
            },
          ]}
          className="w-full"
          triggerClassName={editorControlClassName}
          optionClassName="text-sm"
        />
      </ConfigFormField>
      {userAgentMode === "codex" ? (
        <>
          <ConfigFormField
            label={t("editor.providers.models.editor.fields.codexVersion")}
            description={t(
              "editor.providers.models.editor.fields.codexVersionHint",
            )}
            error={userAgentError}
          >
            <input
              className={editorControlClassName}
              value={draft.codexVersion}
              onChange={(event) =>
                update({
                  userAgentMode: "codex",
                  userAgent: "",
                  codexVersion: event.target.value,
                })
              }
              placeholder={t(
                "editor.providers.models.editor.fields.codexVersionPlaceholder",
              )}
              spellCheck={false}
            />
          </ConfigFormField>
          <p
            className="self-end pb-3 text-xs text-muted-foreground"
            aria-live="polite"
          >
            {t("editor.providers.models.editor.fields.codexExample", {
              version:
                draft.codexVersion.trim() ||
                t(
                  "editor.providers.models.editor.fields.codexVersionPlaceholder",
                ),
            })}
          </p>
        </>
      ) : userAgentMode === "custom" ? (
        <ConfigFormField
          label={t("editor.providers.models.editor.fields.customUserAgent")}
          description={t(
            "editor.providers.models.editor.fields.customUserAgentHint",
          )}
          error={userAgentError}
        >
          <input
            className={editorControlClassName}
            value={draft.userAgent}
            onChange={(event) =>
              update({
                userAgentMode: "custom",
                userAgent: event.target.value,
                codexVersion: "",
              })
            }
            placeholder={t(
              "editor.providers.models.editor.fields.customUserAgentPlaceholder",
            )}
            spellCheck={false}
          />
        </ConfigFormField>
      ) : null}
      <ConfigFormField
        label={t("editor.providers.privacy.title")}
        description={t("editor.providers.privacy.overrideHint")}
      >
        <Select
          ariaLabel={t("editor.providers.privacy.title")}
          className="w-full"
          triggerClassName={editorControlClassName}
          value={String(draft.privacyEnabled ?? "")}
          onChange={(value) => update({
            privacyEnabled: value === "" ? null : value === "true",
          })}
          options={[
            { value: "", label: t("editor.providers.privacy.inherit") },
            { value: "true", label: t("editor.providers.privacy.on") },
            { value: "false", label: t("editor.providers.privacy.off") },
          ]}
        />
      </ConfigFormField>
      <ConfigFormField
        label={t("editor.providers.models.editor.fields.preferWebsockets")}
        description={t(
          "editor.providers.models.editor.fields.preferWebsocketsHint",
        )}
      >
        <Select
          ariaLabel={t("editor.providers.models.editor.fields.preferWebsockets")}
          className="w-full"
          triggerClassName={editorControlClassName}
          value={String(draft.preferWebsockets ?? "")}
          onChange={(value) => update({
            preferWebsockets: value === "" ? null : value === "true",
          })}
          options={[
            { value: "", label: t("editor.providers.models.editor.fields.preferWebsocketsUnset") },
            { value: "true", label: t("editor.providers.models.editor.fields.preferWebsocketsToggle") },
            { value: "false", label: t("editor.providers.models.editor.fields.preferWebsocketsHttp") },
          ]}
        />
      </ConfigFormField>
    </div>
  );
}

function userAgentValidationMessage(
  error: ReturnType<typeof validateProviderModelUserAgent>,
  t: TFunction<"runtimeConfig">,
): string | undefined {
  switch (error) {
    case "codex_version_required":
      return t("editor.providers.models.editor.fields.codexVersionRequired");
    case "codex_version_invalid":
      return t("editor.providers.models.editor.fields.codexVersionInvalid");
    case "user_agent_required":
      return t("editor.providers.models.editor.fields.userAgentRequired");
    case "invalid_mode":
      return t("editor.providers.models.editor.fields.userAgentModeInvalid");
    default:
      return undefined;
  }
}
