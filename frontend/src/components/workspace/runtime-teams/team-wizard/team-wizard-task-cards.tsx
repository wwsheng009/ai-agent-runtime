import { PlusIcon, Trash2Icon } from "lucide-react";
import { useTranslation } from "react-i18next";

import type { StudioMember, StudioTask } from "../team-studio/team-studio-model";

type Props = {
  members: StudioMember[];
  tasks: StudioTask[];
  onAdd: () => void;
  onRemove: (index: number) => void;
  onUpdateAssignee: (index: number, assignee: string) => void;
  onUpdateTitle: (index: number, title: string) => void;
};

// 向导第 3 步：任务卡片。标题与负责人可就地改，顺序即执行顺序（依赖自动串联）。
export function TeamWizardTaskCards({
  members,
  tasks,
  onAdd,
  onRemove,
  onUpdateAssignee,
  onUpdateTitle,
}: Props) {
  const { t } = useTranslation("workspace");

  return (
    <div className="space-y-3">
      <p className="text-xs leading-5 text-muted-foreground">
        {t("panels.teamsPanels.studio.wizard.tasksHint")}
      </p>
      {tasks.map((task, index) => (
        <div
          className="rounded-card border border-border bg-surface-solid p-3"
          key={task.id}
        >
          <div className="mb-2 flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-muted-foreground tabular-nums">
              {t("panels.teamsPanels.studio.wizard.taskOrder", {
                index: index + 1,
              })}
            </span>
            <button
              aria-label={t("panels.teamsPanels.studio.wizard.removeTask", {
                title: task.title,
              })}
              className="min-h-9 min-w-9 rounded-control border border-border text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
              type="button"
              onClick={() => onRemove(index)}
            >
              <Trash2Icon aria-hidden="true" className="mx-auto" size={14} />
            </button>
          </div>
          <div className="grid gap-2 sm:grid-cols-[minmax(0,1fr)_12rem]">
            <label className="min-w-0">
              <span className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
                {t("panels.teamsPanels.studio.wizard.taskTitle")}
              </span>
              <input
                className="mt-1.5 min-h-11 w-full rounded-control border border-border bg-surface-solid px-3 py-2 text-sm text-foreground outline-none transition focus:border-accent-teal/60"
                placeholder={t(
                  "panels.teamsPanels.studio.wizard.taskTitlePlaceholder",
                )}
                value={task.title}
                onChange={(event) => onUpdateTitle(index, event.target.value)}
              />
            </label>
            <label>
              <span className="text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
                {t("panels.teamsPanels.studio.wizard.taskOwner")}
              </span>
              <select
                className="mt-1.5 min-h-11 w-full rounded-control border border-border bg-surface-solid px-2 py-2 text-sm text-foreground outline-none transition focus:border-accent-teal/60"
                value={task.assignee}
                onChange={(event) =>
                  onUpdateAssignee(index, event.target.value)
                }
              >
                <option value="">
                  {t("panels.teamsPanels.studio.wizard.taskOwnerUnassigned")}
                </option>
                {members.map((member) => (
                  <option key={member.id} value={member.id}>
                    {member.name}
                  </option>
                ))}
              </select>
            </label>
          </div>
          <p className="mt-2 text-xs leading-5 text-muted-foreground">
            {task.goal}
          </p>
        </div>
      ))}
      <button
        className="min-h-11 rounded-control border border-dashed border-border px-3 py-2 text-sm font-medium text-muted-foreground transition hover:border-border-strong hover:text-foreground"
        type="button"
        onClick={onAdd}
      >
        <PlusIcon aria-hidden="true" className="mr-1 inline" size={15} />
        {t("panels.teamsPanels.studio.wizard.addTask")}
      </button>
    </div>
  );
}
