import { PlusIcon, Trash2Icon } from "lucide-react";
import type { Dispatch, SetStateAction } from "react";
import { useTranslation } from "react-i18next";

import { StudioInput } from "./team-studio-fields";
import {
  nextId,
  taskDifficulties,
  taskTypes,
  updateAt,
  type StudioTask,
} from "./team-studio-model";

type Props = {
  tasks: StudioTask[];
  setTasks: Dispatch<SetStateAction<StudioTask[]>>;
};

export function TeamStudioTasksSection({
  tasks,
  setTasks,
}: Props) {
  const { t } = useTranslation("workspace");
  return (
    <fieldset className="min-w-0 rounded-card border border-border bg-surface-softer p-3">
      <legend className="px-1 text-xs font-semibold uppercase tracking-[0.12em] text-muted-foreground">
        {t("panels.teamsPanels.studio.tasksTitle")}
      </legend>
      <p className="mb-3 mt-1 text-xs leading-5 text-muted-foreground">
        {t("panels.teamsPanels.studio.tasksHint")}
      </p>
      <div className="space-y-3">
        {tasks.map((task, index) => (
          <div
            key={`${task.id}-${index}`}
            className="rounded-control border border-border bg-surface-solid p-2.5"
          >
            <div className="mb-2 flex items-center justify-between gap-2">
              <span className="text-xs font-semibold text-foreground">
                {t("panels.teamsPanels.studio.taskLabel", {
                  count: index + 1,
                })}
              </span>
              {tasks.length > 1 ? (
                <button
                  type="button"
                  onClick={() =>
                    setTasks((current) =>
                      current.filter(
                        (_, itemIndex) => itemIndex !== index,
                      ),
                    )
                  }
                  className="inline-flex min-h-11 items-center gap-1 rounded-control border border-border px-2 py-1 text-xs text-muted-foreground transition hover:border-accent-red/40 hover:text-accent-red"
                  aria-label={t(
                    "panels.teamsPanels.studio.removeTask",
                    { count: index + 1 },
                  )}
                >
                  <Trash2Icon size={13} aria-hidden="true" />
                  {t("panels.teamsPanels.studio.remove")}
                </button>
              ) : null}
            </div>
            <div className="grid gap-2 sm:grid-cols-2">
              <StudioInput
                label={t("panels.teamsPanels.studio.id")}
                value={task.id}
                onChange={(value) =>
                  setTasks((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      id: value,
                    })),
                  )
                }
              />
              <StudioInput
                label={t("panels.teamsPanels.studio.assignee")}
                value={task.assignee}
                onChange={(value) =>
                  setTasks((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      assignee: value,
                    })),
                  )
                }
              />
              <StudioInput
                label={t("panels.teamsPanels.studio.priority")}
                type="number"
                value={task.priority}
                onChange={(value) =>
                  setTasks((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      priority: value,
                    })),
                  )
                }
              />
              <label className="block text-xs text-muted-foreground">
                {t("panels.teamsPanels.studio.difficulty")}
                <select
                  value={task.difficulty}
                  onChange={(event) =>
                    setTasks((current) =>
                      updateAt(current, index, (item) => ({
                        ...item,
                        difficulty: event.target.value,
                      })),
                    )
                  }
                  className="mt-1 block min-h-11 w-full rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground outline-none focus:border-accent-teal/60"
                >
                  {taskDifficulties.map((difficulty) => (
                    <option key={difficulty} value={difficulty}>
                      {t(
                        `panels.teamsPanels.studio.difficultyOptions.${difficulty}`,
                      )}
                    </option>
                  ))}
                </select>
              </label>
              <label className="block text-xs text-muted-foreground">
                {t("panels.teamsPanels.studio.taskType")}
                <select
                  value={task.task_type}
                  onChange={(event) =>
                    setTasks((current) =>
                      updateAt(current, index, (item) => ({
                        ...item,
                        task_type: event.target.value,
                      })),
                    )
                  }
                  className="mt-1 block min-h-11 w-full rounded-control border border-border bg-surface-solid px-2.5 py-2 text-sm text-foreground outline-none focus:border-accent-teal/60"
                >
                  <option value="">
                    {t("panels.teamsPanels.studio.taskTypeNone")}
                  </option>
                  {taskTypes.map((taskType) => (
                    <option key={taskType} value={taskType}>
                      {t(
                        `panels.teamsPanels.studio.taskTypeOptions.${taskType}`,
                      )}
                    </option>
                  ))}
                </select>
              </label>
              <div className="sm:col-span-2">
                <StudioInput
                  label={t("panels.teamsPanels.studio.titleField")}
                  value={task.title}
                  onChange={(value) =>
                    setTasks((current) =>
                      updateAt(current, index, (item) => ({
                        ...item,
                        title: value,
                      })),
                    )
                  }
                />
              </div>
              <div className="sm:col-span-2">
                <StudioInput
                  label={t("panels.teamsPanels.studio.goalField")}
                  value={task.goal}
                  onChange={(value) =>
                    setTasks((current) =>
                      updateAt(current, index, (item) => ({
                        ...item,
                        goal: value,
                      })),
                    )
                  }
                />
              </div>
              <div className="sm:col-span-2">
                <StudioInput
                  label={t("panels.teamsPanels.studio.taskSubject")}
                  value={task.task_subject}
                  onChange={(value) =>
                    setTasks((current) =>
                      updateAt(current, index, (item) => ({
                        ...item,
                        task_subject: value,
                      })),
                    )
                  }
                />
              </div>
              <div className="sm:col-span-2">
                <StudioInput
                  label={t(
                    "panels.teamsPanels.studio.difficultyRationale",
                  )}
                  value={task.difficulty_rationale}
                  onChange={(value) =>
                    setTasks((current) =>
                      updateAt(current, index, (item) => ({
                        ...item,
                        difficulty_rationale: value,
                      })),
                    )
                  }
                />
              </div>
              <StudioInput
                label={t("panels.teamsPanels.studio.inputs")}
                value={task.inputs}
                onChange={(value) =>
                  setTasks((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      inputs: value,
                    })),
                  )
                }
              />
              <StudioInput
                label={t("panels.teamsPanels.studio.readPaths")}
                value={task.read_paths}
                onChange={(value) =>
                  setTasks((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      read_paths: value,
                    })),
                  )
                }
              />
              <StudioInput
                label={t("panels.teamsPanels.studio.writePaths")}
                value={task.write_paths}
                onChange={(value) =>
                  setTasks((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      write_paths: value,
                    })),
                  )
                }
              />
              <StudioInput
                label={t("panels.teamsPanels.studio.deliverables")}
                value={task.deliverables}
                onChange={(value) =>
                  setTasks((current) =>
                    updateAt(current, index, (item) => ({
                      ...item,
                      deliverables: value,
                    })),
                  )
                }
              />
            </div>
          </div>
        ))}
      </div>
      <button
        type="button"
        onClick={() =>
          setTasks((current) => [
            ...current,
            {
              id: nextId(
                "task",
                current.map((task) => task.id),
              ),
              title: "",
              goal: "",
              assignee: "",
              priority: "0",
              difficulty: "normal",
              difficulty_rationale: "",
              task_type: "",
              task_subject: "",
              inputs: "",
              read_paths: "",
              write_paths: "",
              deliverables: "",
            },
          ])
        }
        className="mt-3 inline-flex min-h-11 items-center gap-1.5 rounded-control border border-border px-3 py-2 text-xs font-medium text-muted-foreground transition hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground"
      >
        <PlusIcon size={13} aria-hidden="true" />
        {t("panels.teamsPanels.studio.addTask")}
      </button>
    </fieldset>
  );
}
