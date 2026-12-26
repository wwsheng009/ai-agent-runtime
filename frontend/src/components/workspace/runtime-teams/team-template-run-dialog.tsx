import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  createRuntimeTeamRunDraft,
  type RuntimeTeamRun,
} from "@/lib/runtime-api";

import { TeamFormDialog } from "./team-form-dialog";
import { useTeamDraftKey } from "./use-team-draft-key";

type TeamTemplateRunDialogProps = {
  templateId: string;
  templateVersion: number;
  name: string;
  onCancel: () => void;
  onCreated: (run: RuntimeTeamRun) => void;
};

export function TeamTemplateRunDialog({
  templateId,
  templateVersion,
  name,
  onCancel,
  onCreated,
}: TeamTemplateRunDialogProps) {
  const { t } = useTranslation("workspace");
  const [goal, setGoal] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [isCreating, setIsCreating] = useState(false);
  const goalRef = useRef<HTMLTextAreaElement>(null);
  const draftKey = useTeamDraftKey();

  async function handleCreate() {
    const normalizedGoal = goal.trim();
    if (isCreating) return;
    if (!normalizedGoal) {
      setError(t("panels.teamsPanels.templates.runGoalRequired"));
      goalRef.current?.focus();
      return;
    }
    const request = {
      template_id: templateId,
      expected_template_version: templateVersion,
      goal: normalizedGoal,
    };
    setIsCreating(true);
    setError(null);
    try {
      const response = await createRuntimeTeamRunDraft(request, {
        idempotencyKey: draftKey(request),
      });
      draftKey.clear();
      onCreated(response.run);
    } catch (createError) {
      setError(
        createError instanceof Error
          ? createError.message
          : t("panels.teamsPanels.templates.runCreateFailed"),
      );
    } finally {
      setIsCreating(false);
    }
  }

  return (
    <TeamFormDialog
      eyebrow={t("panels.teamsPanels.templates.publishNextTitle", {
        name, version: templateVersion,
      })}
      hint={t("panels.teamsPanels.templates.runHint")}
      label={t("panels.teamsPanels.templates.createRunFromPublished")}
      size="narrow"
      title={t("panels.teamsPanels.templates.createRunFromPublished")}
      titleId="team-template-run-title"
      footer={
        <div className="flex justify-end gap-2">
          <button
            className="min-h-11 rounded-control border border-border px-3 py-2 text-sm font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
            type="button"
            disabled={isCreating}
            onClick={onCancel}
          >
            {t("panels.teamsPanels.studio.cancel")}
          </button>
          <button
            className="min-h-11 rounded-control border border-accent-teal/35 bg-accent-teal/10 px-3 py-2 text-sm font-medium text-foreground transition hover:bg-accent-teal/20 disabled:cursor-wait disabled:opacity-60"
            disabled={isCreating}
            type="button"
            onClick={() => void handleCreate()}
          >
            {isCreating
              ? t("panels.teamsPanels.studio.creating")
              : t("panels.teamsPanels.studio.create")}
          </button>
        </div>
      }
      onClose={() => { if (!isCreating) onCancel(); }}
    >
      <label className="block">
        <span className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
          {t("panels.teamsPanels.templates.runGoalLabel")}
        </span>
        <textarea
          ref={goalRef}
          aria-describedby={error ? "team-template-run-error" : undefined}
          aria-invalid={Boolean(error && !goal.trim())}
          required
          disabled={isCreating}
          className="mt-1.5 min-h-[7rem] w-full rounded-control border border-border bg-surface-solid px-3 py-2 text-sm text-foreground outline-none transition focus:border-accent-teal/60"
          value={goal}
          onChange={(event) => {
            setGoal(event.target.value);
            setError(null);
          }}
          placeholder={t("panels.teamsPanels.templates.runGoalPlaceholder")}
        />
      </label>
      {error ? (
        <p
          id="team-template-run-error"
          className="mt-3 rounded-control border border-accent-red/25 bg-accent-red/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
          role="alert"
        >
          {error}
        </p>
      ) : null}
    </TeamFormDialog>
  );
}
