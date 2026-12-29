import { type Dispatch, type SetStateAction, useId } from "react";
import { useTranslation } from "react-i18next";

import { Select } from "@/components/ui/select";
import { CheckboxInput } from "@/components/ui/checkbox";

import { ConfigFormField } from "../config-form-field";
import { editorControlClassName } from "../editor-control-class";
import { type ProviderDraftInput } from "../runtime-provider-domain-form-utils";

import { providerProtocolOptions } from "./draft-utils";
import { normalizeProviderModelIDs, parseProviderModelIDsText } from "./model-capability-draft";

type ProviderBasicFieldsProps = {
  draft: ProviderDraftInput;
  setDraft: Dispatch<SetStateAction<ProviderDraftInput>>;
};

/** 「基础信息」Tab：路由与端点必需字段。 */
export function ProviderBasicFields({ draft, setDraft }: ProviderBasicFieldsProps) {
  const { t } = useTranslation("runtimeConfig");
  const listId = useId();
  const models = normalizeProviderModelIDs([
    ...parseProviderModelIDsText(draft.supportedModelsText),
    draft.defaultModel,
  ]);
  function updateTitle(change: Partial<ProviderDraftInput["sessionTitle"]>) {
    setDraft((current) => ({ ...current, sessionTitle: { ...current.sessionTitle, ...change } }));
  }
  return (
    <div className="grid gap-3 xl:grid-cols-2">
      <ConfigFormField
        label={t("editor.providers.fields.name")}
        description={t("editor.providers.fields.nameDescription")}
      >
        <input
          className={editorControlClassName}
          value={draft.name}
          onChange={(event) =>
            setDraft((current) => ({ ...current, name: event.target.value }))
          }
          placeholder={t("editor.providers.fields.namePlaceholder")}
        />
      </ConfigFormField>
      <ConfigFormField
        label={t("editor.providers.fields.protocol")}
        description={t("editor.providers.fields.protocolDescription")}
      >
        <Select
          ariaLabel={t("editor.providers.fields.protocolAria")}
          value={draft.protocol}
          onChange={(value) =>
            setDraft((current) => ({ ...current, protocol: value }))
          }
          options={providerProtocolOptions}
          className="w-full"
          triggerClassName={editorControlClassName}
          optionClassName="text-sm"
        />
      </ConfigFormField>
      <ConfigFormField label={t("editor.providers.fields.baseUrl")}>
        <input
          className={editorControlClassName}
          value={draft.baseUrl}
          onChange={(event) =>
            setDraft((current) => ({ ...current, baseUrl: event.target.value }))
          }
          placeholder={t("editor.providers.fields.baseUrlPlaceholder")}
        />
      </ConfigFormField>
      <ConfigFormField label={t("editor.providers.fields.defaultModel")}>
        <input
          className={editorControlClassName}
          value={draft.defaultModel}
          onChange={(event) =>
            setDraft((current) => ({ ...current, defaultModel: event.target.value }))
          }
          placeholder={t("editor.providers.fields.defaultModelPlaceholder")}
        />
      </ConfigFormField>
      <ConfigFormField label={t("editor.providers.fields.apiPath")}>
        <input
          className={editorControlClassName}
          value={draft.apiPath}
          onChange={(event) =>
            setDraft((current) => ({ ...current, apiPath: event.target.value }))
          }
          placeholder={t("editor.providers.fields.apiPathPlaceholder")}
        />
      </ConfigFormField>
      <ConfigFormField label={t("editor.providers.fields.forwardUrl")}>
        <input
          className={editorControlClassName}
          value={draft.forwardUrl}
          onChange={(event) =>
            setDraft((current) => ({ ...current, forwardUrl: event.target.value }))
          }
          placeholder={t("editor.providers.fields.forwardUrlPlaceholder")}
        />
      </ConfigFormField>
      <div className="space-y-1">
        <label className="flex items-center gap-2 text-sm text-foreground">
          <CheckboxInput
            checked={draft.sessionTitle.enabled}
            onChange={(event) => updateTitle({ enabled: event.target.checked })}
            aria-describedby={`${listId}-cost`}
          />
          {t("editor.providers.sessionTitle.enable")}
        </label>
        <p id={`${listId}-cost`} className="text-xs text-muted-foreground">
          {t("editor.providers.sessionTitle.cost")}
        </p>
      </div>
      <ConfigFormField
        label={t("editor.providers.sessionTitle.model")}
        description={t("editor.providers.sessionTitle.hint")}
      >
        <input
          aria-label={t("editor.providers.sessionTitle.model")}
          className={editorControlClassName}
          list={listId}
          disabled={!draft.sessionTitle.enabled}
          value={draft.sessionTitle.model}
          onChange={(event) => updateTitle({ model: event.target.value })}
          placeholder={t("editor.providers.sessionTitle.auto")}
        />
        <datalist id={listId}>
          {models.map((model) => <option key={model} value={model} />)}
        </datalist>
      </ConfigFormField>
    </div>
  );
}
