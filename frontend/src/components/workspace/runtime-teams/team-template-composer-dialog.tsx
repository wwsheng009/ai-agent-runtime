import { CheckIcon, RefreshCcwIcon, SparklesIcon } from "lucide-react";
import { useCallback, useEffect, useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  composeNewRuntimeTeamTemplate,
  composeRuntimeTeamTemplate,
} from "@/api/runtime/teams";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import type {
  RuntimeTeamTemplate,
  RuntimeTeamTemplateComposeResponse,
} from "@/types/runtime";

import { TeamTemplateComposerResult } from "./team-template-composer-result";
import {
  buildTeamTemplateComposerRequest,
  canApplyTeamComposerResponse,
  countTeamComposerPromptCharacters,
  teamComposerPromptLimit,
  teamComposerProposalConfig,
  validateTeamTemplateComposerPrompt,
  type TeamTemplateComposerPromptError,
} from "./team-template-composer-state";
import type { TeamTemplateConfig } from "./team-template-editor-state";
import { localizeTeamTemplateError } from "./team-templates-panel-utils";
import { TeamDisclosure } from "./team-disclosure";
import { TeamFormDialog } from "./team-form-dialog";
import { TeamFormField } from "./team-form-fields";
import { TeamFormComboField } from "./team-form-fields-extra";
import { useTeamModelCatalog } from "./use-team-model-catalog";
import { cn } from "@/lib/utils";

type TeamTemplateComposerDialogProps = {
  /** null composes a new Template proposal; otherwise the proposal targets this draft. */
  definition: RuntimeTeamTemplate | null;
  onClose: () => void;
  onApply: (
    config: TeamTemplateConfig,
    response: RuntimeTeamTemplateComposeResponse,
  ) => void;
};

type ComposerTranslate = (key: string, fallback?: string) => string;

const reasoningOptions = [
  { value: "", key: "reasoningDefault" },
  { value: "low", key: "reasoningLow" },
  { value: "medium", key: "reasoningMedium" },
  { value: "high", key: "reasoningHigh" },
  { value: "max", key: "reasoningMax" },
] as const;

export function TeamTemplateComposerDialog({
  definition,
  onClose,
  onApply,
}: TeamTemplateComposerDialogProps) {
  const { t } = useTranslation("workspace");
  const translate: ComposerTranslate = useCallback(
    (key, fallback) =>
      String(t(key as never, { defaultValue: fallback } as never)),
    [t],
  );
  const formId = useId();
  const promptId = useId();
  const reasoningId = useId();
  const titleId = useId();
  const promptHelpId = `${promptId}-help`;
  const promptErrorId = `${promptId}-error`;
  const promptCounterId = `${promptId}-count`;
  const promptRef = useRef<HTMLTextAreaElement | null>(null);
  const controllerRef = useRef<AbortController | null>(null);
  const sequenceRef = useRef(0);

  const [prompt, setPrompt] = useState("");
  const [promptError, setPromptError] =
    useState<TeamTemplateComposerPromptError>(null);
  const [provider, setProvider] = useState("");
  const [model, setModel] = useState("");
  const [reasoningEffort, setReasoningEffort] = useState("");
  const [isSubmitting, setIsSubmitting] = useState(false);
  const [response, setResponse] =
    useState<RuntimeTeamTemplateComposeResponse | null>(null);
  const [requestError, setRequestError] = useState<string | null>(null);
  const [announcement, setAnnouncement] = useState("");
  const { providers, modelsFor } = useTeamModelCatalog();
  const modelSuggestions = provider.trim() ? modelsFor(provider.trim()) : [];
  const isEdit = Boolean(definition);
  const promptLength = countTeamComposerPromptCharacters(prompt);
  const canApply = canApplyTeamComposerResponse(response);

  useEffect(() => {
    return () => {
      sequenceRef.current += 1;
      controllerRef.current?.abort();
      controllerRef.current = null;
    };
  }, []);

  function cancelPending() {
    sequenceRef.current += 1;
    controllerRef.current?.abort();
    controllerRef.current = null;
    setIsSubmitting(false);
  }

  function handleClose() {
    cancelPending();
    onClose();
  }

  function promptErrorMessage(
    error: TeamTemplateComposerPromptError,
  ): string | null {
    if (error === "required") {
      return translate(
        "panels.teamsPanels.templates.composer.validation.promptRequired",
      );
    }
    if (error === "too_long") {
      return translate(
        "panels.teamsPanels.templates.composer.validation.promptTooLong",
      ).replace("{{limit}}", String(teamComposerPromptLimit));
    }
    return null;
  }

  function handlePromptChange(next: string) {
    setPrompt(next);
    if (promptError) {
      setPromptError(validateTeamTemplateComposerPrompt(next));
    }
  }

  function handleProviderChange(next: string) {
    setProvider(next);
    if (model && !modelsFor(next.trim()).includes(model)) {
      setModel("");
    }
  }

  async function submitProposal() {
    const validationError = validateTeamTemplateComposerPrompt(prompt);
    if (validationError) {
      setPromptError(validationError);
      requestAnimationFrame(() => promptRef.current?.focus());
      return;
    }
    setPromptError(null);
    controllerRef.current?.abort();
    const controller = new AbortController();
    controllerRef.current = controller;
    const sequence = sequenceRef.current + 1;
    sequenceRef.current = sequence;
    setIsSubmitting(true);
    setRequestError(null);
    setAnnouncement("");
    const request = buildTeamTemplateComposerRequest({
      prompt,
      provider,
      model,
      reasoningEffort,
    });
    try {
      const next = definition
        ? await composeRuntimeTeamTemplate(definition.id, request, {
            signal: controller.signal,
          })
        : await composeNewRuntimeTeamTemplate(request, {
            signal: controller.signal,
          });
      if (controller.signal.aborted || sequenceRef.current !== sequence) {
        return;
      }
      setResponse(next);
      setAnnouncement(
        translate(
          "panels.teamsPanels.templates.composer.resultAnnouncement",
        ),
      );
    } catch (error) {
      if (controller.signal.aborted || sequenceRef.current !== sequence) {
        return;
      }
      setRequestError(
        localizeTeamTemplateError(
          error,
          translate(
            "panels.teamsPanels.templates.composer.errors.generationFailed",
          ),
          translate,
        ),
      );
    } finally {
      if (sequenceRef.current === sequence) {
        setIsSubmitting(false);
        if (controllerRef.current === controller) {
          controllerRef.current = null;
        }
      }
    }
  }

  function handleApply() {
    if (!response || !canApply) return;
    onApply(teamComposerProposalConfig(response), response);
  }

  const title = translate(
    isEdit
      ? "panels.teamsPanels.templates.composer.editTitle"
      : "panels.teamsPanels.templates.composer.newTitle",
  );
  const hint = translate(
    isEdit
      ? "panels.teamsPanels.templates.composer.editHint"
      : "panels.teamsPanels.templates.composer.newHint",
  ).replace("{{name}}", definition?.name ?? "");
  const promptErrorText = promptErrorMessage(promptError);
  const describedBy = [
    promptHelpId,
    promptCounterId,
    promptErrorText ? promptErrorId : null,
  ]
    .filter(Boolean)
    .join(" ");

  const footer = (
    <div className="flex flex-wrap items-center justify-end gap-2">
      <Button size="sm" variant="ghost" onClick={handleClose}>
        {translate("panels.teamsPanels.templates.composer.actions.cancel")}
      </Button>
      {response ? (
        <>
          <Button
            disabled={isSubmitting}
            size="sm"
            variant="secondary"
            onClick={() => void submitProposal()}
          >
            <RefreshCcwIcon
              aria-hidden="true"
              className={cn(isSubmitting && "animate-spin")}
              size={14}
            />
            {translate(
              isSubmitting
                ? "panels.teamsPanels.templates.composer.actions.regenerating"
                : "panels.teamsPanels.templates.composer.actions.regenerate",
            )}
          </Button>
          <Button
            disabled={!canApply || isSubmitting}
            size="sm"
            onClick={handleApply}
          >
            <CheckIcon aria-hidden="true" size={14} />
            {translate("panels.teamsPanels.templates.composer.actions.apply")}
          </Button>
        </>
      ) : (
        <Button
          disabled={isSubmitting}
          size="sm"
          type="button"
          onClick={() => void submitProposal()}
        >
          {isSubmitting ? (
            <RefreshCcwIcon
              aria-hidden="true"
              className="animate-spin"
              size={14}
            />
          ) : (
            <SparklesIcon aria-hidden="true" size={14} />
          )}
          {translate(
            isSubmitting
              ? "panels.teamsPanels.templates.composer.generating"
              : "panels.teamsPanels.templates.composer.actions.generate",
          )}
        </Button>
      )}
    </div>
  );

  return (
    <TeamFormDialog
      eyebrow={translate("panels.teamsPanels.templates.composer.eyebrow")}
      footer={footer}
      hint={hint}
      label={title}
      size="wide"
      titleId={titleId}
      title={title}
      onClose={handleClose}
    >
      <form
        className="space-y-4"
        id={formId}
        noValidate
        onSubmit={(event) => {
          event.preventDefault();
          void submitProposal();
        }}
      >
        <div className="space-y-1.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <label
              className="block text-xs font-medium text-foreground"
              htmlFor={promptId}
            >
              {translate(
                "panels.teamsPanels.templates.composer.requestLabel",
              )}
              <span aria-hidden="true" className="ml-1 text-accent-orange">
                *
              </span>
            </label>
            <span
              className={cn(
                "text-[11px] tabular-nums text-muted-foreground",
                promptLength > teamComposerPromptLimit && "text-accent-orange",
              )}
              id={promptCounterId}
            >
              {translate(
                "panels.teamsPanels.templates.composer.requestCount",
              )
                .replace("{{count}}", String(promptLength))
                .replace("{{limit}}", String(teamComposerPromptLimit))}
            </span>
          </div>
          <Textarea
            aria-describedby={describedBy}
            aria-invalid={promptErrorText ? true : undefined}
            className="min-h-[8.5rem] leading-6"
            disabled={isSubmitting}
            id={promptId}
            placeholder={translate(
              "panels.teamsPanels.templates.composer.requestPlaceholder",
            )}
            ref={promptRef}
            rows={5}
            value={prompt}
            onChange={(event) => handlePromptChange(event.target.value)}
          />
          <p
            className="text-[11px] leading-5 text-muted-foreground"
            id={promptHelpId}
          >
            {translate(
              "panels.teamsPanels.templates.composer.requestDescription",
            ).replace("{{limit}}", String(teamComposerPromptLimit))}
          </p>
          {promptErrorText ? (
            <p
              className="text-xs leading-5 text-accent-orange"
              id={promptErrorId}
              role="alert"
            >
              {promptErrorText}
            </p>
          ) : null}
        </div>

        <TeamDisclosure
          hint={translate(
            "panels.teamsPanels.templates.composer.modelSettings.hint",
          )}
          id="team-composer-model-settings"
          summary={translate(
            "panels.teamsPanels.templates.composer.modelSettings.summary",
          )}
        >
          <div className="grid gap-3 md:grid-cols-2">
            <TeamFormComboField
              description={translate(
                "panels.teamsPanels.templates.composer.modelSettings.providerDescription",
              )}
              disabled={isSubmitting}
              label={translate(
                "panels.teamsPanels.templates.composer.modelSettings.provider",
              )}
              placeholder={translate(
                "panels.teamsPanels.templates.composer.modelSettings.providerPlaceholder",
              )}
              suggestions={providers}
              value={provider}
              onChange={handleProviderChange}
            />
            <TeamFormComboField
              description={translate(
                "panels.teamsPanels.templates.composer.modelSettings.modelDescription",
              )}
              disabled={isSubmitting}
              label={translate(
                "panels.teamsPanels.templates.composer.modelSettings.model",
              )}
              placeholder={translate(
                "panels.teamsPanels.templates.composer.modelSettings.modelPlaceholder",
              )}
              suggestions={modelSuggestions}
              value={model}
              onChange={setModel}
            />
            <TeamFormField
              description={translate(
                "panels.teamsPanels.templates.composer.modelSettings.reasoningDescription",
              )}
              id={reasoningId}
              label={translate(
                "panels.teamsPanels.templates.composer.modelSettings.reasoning",
              )}
            >
              <select
                aria-describedby={`${reasoningId}-description`}
                className="min-h-11 w-full rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground outline-none focus:border-accent-teal/60"
                disabled={isSubmitting}
                id={reasoningId}
                value={reasoningEffort}
                onChange={(event) => setReasoningEffort(event.target.value)}
              >
                {reasoningOptions.map((option) => (
                  <option key={option.key} value={option.value}>
                    {translate(
                      `panels.teamsPanels.templates.composer.modelSettings.${option.key}`,
                    )}
                  </option>
                ))}
              </select>
            </TeamFormField>
          </div>
        </TeamDisclosure>

        {requestError ? (
          <div
            className="rounded-card border border-accent-orange/30 bg-accent-orange/8 px-3 py-2 text-sm leading-6 text-accent-orange"
            role="alert"
          >
            {requestError}
          </div>
        ) : null}

        {isSubmitting && !response ? (
          <p className="text-xs leading-5 text-muted-foreground" role="status">
            {translate("panels.teamsPanels.templates.composer.generating")}
          </p>
        ) : null}

        {response ? <TeamTemplateComposerResult response={response} /> : null}

        <div aria-live="polite" className="sr-only" role="status">
          {announcement}
        </div>
      </form>
    </TeamFormDialog>
  );
}
