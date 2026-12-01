import { PlusIcon, Trash2Icon } from "lucide-react";
import type { Dispatch, SetStateAction } from "react";
import { useTranslation } from "react-i18next";

import { StudioInput } from "./team-studio-fields";
import { updateAt, type StudioDependency } from "./team-studio-model";

type Props = {
  dependencies: StudioDependency[];
  setDependencies: Dispatch<SetStateAction<StudioDependency[]>>;
};

export function TeamStudioDependenciesSection({
  dependencies,
  setDependencies,
}: Props) {
  const { t } = useTranslation("workspace");
  return (
    <fieldset className="mt-4 rounded-card border border-border bg-surface-softer p-3">
      <legend className="px-1 text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
        {t("panels.teamsPanels.studio.dependenciesTitle")}
      </legend>
      <p className="mb-3 mt-1 text-xs leading-5 text-muted-foreground">
        {t("panels.teamsPanels.studio.dependenciesHint")}
      </p>
      <div className="space-y-2">
        {dependencies.map((dependency, index) => (
          <div
            key={`dependency-${index}`}
            className="grid gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]"
          >
            <StudioInput
              label={t("panels.teamsPanels.studio.taskIdField")}
              value={dependency.task_id}
              onChange={(value) =>
                setDependencies((current) =>
                  updateAt(current, index, (item) => ({
                    ...item,
                    task_id: value,
                  })),
                )
              }
            />
            <StudioInput
              label={t("panels.teamsPanels.studio.dependsOnField")}
              value={dependency.depends_on_id}
              onChange={(value) =>
                setDependencies((current) =>
                  updateAt(current, index, (item) => ({
                    ...item,
                    depends_on_id: value,
                  })),
                )
              }
            />
            <button
              type="button"
              onClick={() =>
                setDependencies((current) =>
                  current.filter((_, itemIndex) => itemIndex !== index),
                )
              }
              className="mt-5 inline-flex min-h-11 items-center justify-center gap-1 rounded-control border border-border px-2 py-1 text-xs text-muted-foreground transition hover:border-accent-red/40 hover:text-accent-red"
              aria-label={t(
                "panels.teamsPanels.studio.removeDependency",
                { count: index + 1 },
              )}
            >
              <Trash2Icon size={13} aria-hidden="true" />
              {t("panels.teamsPanels.studio.remove")}
            </button>
          </div>
        ))}
      </div>
      <button
        type="button"
        onClick={() =>
          setDependencies((current) => [
            ...current,
            { task_id: "", depends_on_id: "" },
          ])
        }
        className="mt-3 inline-flex min-h-11 items-center gap-1.5 rounded-control border border-border px-3 py-2 text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
      >
        <PlusIcon size={13} aria-hidden="true" />
        {t("panels.teamsPanels.studio.addDependency")}
      </button>
    </fieldset>
  );
}
