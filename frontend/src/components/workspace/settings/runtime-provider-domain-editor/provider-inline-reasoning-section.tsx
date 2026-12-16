/**
 * 单模型「内联思考识别」配置区（从 provider-model-detail-panel.tsx 抽出，
 * 控制详情面板文件行数）。
 */

import { useTranslation } from "react-i18next";

import { Select } from "@/components/ui/select";

import { ConfigFormField } from "../config-form-field";
import { editorControlClassName } from "../editor-control-class";
import { type ProviderModelDraft } from "./model-capability-draft";

type ProviderInlineReasoningSectionProps = {
  draft: ProviderModelDraft;
  onChange: (patch: Partial<ProviderModelDraft>) => void;
};

export function ProviderInlineReasoningSection({
  draft,
  onChange,
}: ProviderInlineReasoningSectionProps) {
  const { t } = useTranslation("runtimeConfig");
  return (
    <section className="space-y-2">
      <SectionTitle
        text={t("editor.providers.models.editor.sections.inlineReasoning")}
      />
      <div className="grid gap-2 md:grid-cols-2">
        <ConfigFormField
          label={t(
            "editor.providers.models.editor.fields.inlineReasoningMode",
          )}
          description={t(
            "editor.providers.models.editor.fields.inlineReasoningModeHint",
          )}
        >
          <Select
            ariaLabel={t(
              "editor.providers.models.editor.fields.inlineReasoningMode",
            )}
            value={draft.inlineReasoningMode || "off"}
            onChange={(value) =>
              onChange({
                inlineReasoningMode: value === "off" ? "" : value,
              })
            }
            options={[
              {
                value: "off",
                label: t(
                  "editor.providers.models.editor.fields.inlineReasoningModeOff",
                ),
              },
              {
                value: "auto",
                label: t(
                  "editor.providers.models.editor.fields.inlineReasoningModeAuto",
                ),
              },
              {
                value: "tags",
                label: t(
                  "editor.providers.models.editor.fields.inlineReasoningModeTags",
                ),
              },
            ]}
            className="w-full"
            triggerClassName={editorControlClassName}
            optionClassName="text-sm"
          />
        </ConfigFormField>
        {draft.inlineReasoningMode ? (
          <>
            <ConfigFormField
              label={t(
                "editor.providers.models.editor.fields.inlineReasoningTags",
              )}
              description={t(
                "editor.providers.models.editor.fields.inlineReasoningTagsHint",
              )}
            >
              <input
                className={editorControlClassName}
                value={draft.inlineReasoningTagsText}
                onChange={(event) =>
                  onChange({ inlineReasoningTagsText: event.target.value })
                }
                placeholder={t(
                  "editor.providers.models.editor.fields.inlineReasoningTagsPlaceholder",
                )}
                spellCheck={false}
              />
            </ConfigFormField>
            <ConfigFormField
              label={t(
                "editor.providers.models.editor.fields.inlineReasoningAnswerTags",
              )}
              description={t(
                "editor.providers.models.editor.fields.inlineReasoningAnswerTagsHint",
              )}
            >
              <input
                className={editorControlClassName}
                value={draft.inlineReasoningAnswerTagsText}
                onChange={(event) =>
                  onChange({
                    inlineReasoningAnswerTagsText: event.target.value,
                  })
                }
                placeholder={t(
                  "editor.providers.models.editor.fields.inlineReasoningAnswerTagsPlaceholder",
                )}
                spellCheck={false}
              />
            </ConfigFormField>
            <ConfigFormField
              label={t(
                "editor.providers.models.editor.fields.inlineReasoningUnclosedPolicy",
              )}
              description={t(
                "editor.providers.models.editor.fields.inlineReasoningUnclosedPolicyHint",
              )}
            >
              <Select
                ariaLabel={t(
                  "editor.providers.models.editor.fields.inlineReasoningUnclosedPolicy",
                )}
                value={draft.inlineReasoningUnclosedPolicy || "default"}
                onChange={(value) =>
                  onChange({
                    inlineReasoningUnclosedPolicy:
                      value === "default" ? "" : value,
                  })
                }
                options={[
                  {
                    value: "default",
                    label: t(
                      "editor.providers.models.editor.fields.inlineReasoningUnclosedDefault",
                    ),
                  },
                  {
                    value: "tool_calls",
                    label: t(
                      "editor.providers.models.editor.fields.inlineReasoningUnclosedToolCalls",
                    ),
                  },
                  {
                    value: "keep",
                    label: t(
                      "editor.providers.models.editor.fields.inlineReasoningUnclosedKeep",
                    ),
                  },
                  {
                    value: "always",
                    label: t(
                      "editor.providers.models.editor.fields.inlineReasoningUnclosedAlways",
                    ),
                  },
                ]}
                className="w-full"
                triggerClassName={editorControlClassName}
                optionClassName="text-sm"
              />
            </ConfigFormField>
          </>
        ) : null}
      </div>
      <p className="text-xs text-muted-foreground">
        {t("editor.providers.models.editor.fields.inlineReasoningNote")}
      </p>
    </section>
  );
}

function SectionTitle({ text }: { text: string }) {
  return (
    <div className="flex items-center gap-2">
      <span className="app-text-11 font-semibold uppercase tracking-[0.14em] text-accent-secondary">
        {text}
      </span>
      <span className="h-px flex-1 bg-border" />
    </div>
  );
}
