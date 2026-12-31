import { useState } from "react";
import { useTranslation } from "react-i18next";

import { CheckboxInput } from "@/components/ui/checkbox";

import { ConfigDomainDialog } from "../config-domain-dialog";
import { ConfigFormField } from "../config-form-field";
import { editorControlClassName } from "../editor-control-class";
import {
  suggestProviderCopyName,
  type RuntimeProviderSummary,
} from "../runtime-provider-config-utils";
import { SettingsDialogFooter } from "../settings-dialog-footer";

export type DuplicateProvider = (
  source: string,
  target: string,
  includeAuth: boolean,
) => string | null;

export function ProviderDuplicateDialog({
  source,
  providers,
  onClose,
  onDuplicate,
}: {
  source: string;
  providers: RuntimeProviderSummary[];
  onClose: () => void;
  onDuplicate: DuplicateProvider;
}) {
  const { t } = useTranslation("runtimeConfig");
  const [target, setTarget] = useState(() => suggestProviderCopyName(source, providers));
  const [includeAuth, setIncludeAuth] = useState(false);
  const [error, setError] = useState<string | null>(null);

  function handleDuplicate() {
    const message = onDuplicate(source, target, includeAuth);
    if (message) {
      setError(message);
      return;
    }
    onClose();
  }

  return (
    <ConfigDomainDialog
      open
      onClose={onClose}
      title={t("editor.providers.duplicate.title")}
      description={t("editor.providers.duplicate.description", { name: source })}
      widthClassName="max-w-lg"
      footer={
        <SettingsDialogFooter
          buttonSize="sm"
          confirmLabel={t("editor.providers.duplicate.confirm")}
          onCancel={onClose}
          onConfirm={handleDuplicate}
        />
      }
    >
      <form
        className="space-y-3"
        onSubmit={(event) => {
          event.preventDefault();
          handleDuplicate();
        }}
      >
        <ConfigFormField label={t("editor.providers.fields.name")} error={error ?? undefined}>
          <input
            data-dialog-initial-focus
            autoComplete="off"
            className={editorControlClassName}
            value={target}
            onFocus={(event) => event.target.select()}
            onChange={(event) => {
              setTarget(event.target.value);
              setError(null);
            }}
          />
        </ConfigFormField>
        <label className="flex items-center gap-2 text-sm text-foreground">
          <CheckboxInput
            checked={includeAuth}
            onChange={(event) => setIncludeAuth(event.target.checked)}
          />
          {t("editor.providers.duplicate.includeAuth")}
        </label>
      </form>
    </ConfigDomainDialog>
  );
}
