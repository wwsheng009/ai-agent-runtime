import {
  HistoryIcon,
  ListChecksIcon,
  PlusIcon,
  RefreshCwIcon,
  SparklesIcon,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Button, buttonVariants } from "@/components/ui/button";
import { ScheduleCreateDialog } from "@/components/workspace/schedule-panel/form-dialog";
import type { CreateFormState } from "@/components/workspace/schedule-panel/form-state";
import { useScheduleTasks } from "@/hooks/workspace/use-schedule-tasks";
import { cn } from "@/lib/utils";
import {
  createScheduleTemplate,
  deleteScheduleTemplate,
  fetchScheduleTemplates,
  updateScheduleTemplate,
} from "@/api/runtime/schedule";
import type {
  RuntimeScheduleTask,
  RuntimeScheduleTemplate,
} from "@/types/runtime";

import { AutomationListPanel } from "./automation/list-panel";
import { AutomationRunsPanel } from "./automation/runs-panel";
import { AutomationSummary } from "./automation/summary";
import {
  buildAutomationTemplates,
  emptyAutomationTemplateForm,
  templateFormFrom,
  templateRequestFromForm,
  validateAutomationTemplateForm,
  type AutomationTemplateForm,
  type AutomationTemplateFormErrors,
} from "./automation/templates";
import { TemplateEditorDialog } from "./automation/template-editor-dialog";
import { AutomationTemplatesPanel } from "./automation/templates-panel";
import type {
  AutomationView,
  AutomationStatusFilter,
  AutomationTargetFilter,
} from "./automation/types";
import { useAutomationNavigation, type AutomationLocation } from "./automation/use-automation-navigation";

const views: Array<{
  id: AutomationView;
  icon: typeof ListChecksIcon;
  labelKey: "list" | "runs" | "templates";
}> = [
  { id: "list", icon: ListChecksIcon, labelKey: "list" },
  { id: "runs", icon: HistoryIcon, labelKey: "runs" },
  { id: "templates", icon: SparklesIcon, labelKey: "templates" },
];

export function AutomationPage({ location, onOpenSession }: {
  location: AutomationLocation;
  onOpenSession: (id: string) => void;
}) {
  const { t } = useTranslation("workspace");
  const controller = useScheduleTasks({ enabled: true, sessionId: "" });
  const { view, runsTaskId, openView, selectRunsTask } =
    useAutomationNavigation(controller.tasks, location);
  const [query, setQuery] = useState("");
  const [statusFilter, setStatusFilter] =
    useState<AutomationStatusFilter>("all");
  const [targetFilter, setTargetFilter] =
    useState<AutomationTargetFilter>("all");
  const [createPreset, setCreatePreset] = useState<Partial<CreateFormState> | null>(null);
  const [created, setCreated] = useState(false);
  const [templateRecords, setTemplateRecords] = useState<
    RuntimeScheduleTemplate[]
  >([]);
  const [templatesLoading, setTemplatesLoading] = useState(false);
  const [templatesError, setTemplatesError] = useState<string | null>(null);
  const [templateEditor, setTemplateEditor] = useState<{
    mode: "create" | "edit";
    form: AutomationTemplateForm;
  } | null>(null);
  const [templateSaving, setTemplateSaving] = useState(false);
  const [templateDeletingId, setTemplateDeletingId] = useState("");
  const [templateEditorError, setTemplateEditorError] = useState<string | null>(
    null,
  );
  const [templateFieldErrors, setTemplateFieldErrors] =
    useState<AutomationTemplateFormErrors>({});
  const templateLoadSequence = useRef(0);
  const tabRefs = useRef<Array<HTMLButtonElement | null>>([]);
  const pendingTabFocus = useRef<AutomationView | null>(null);
  const templates = useMemo(
    () => buildAutomationTemplates(templateRecords, t),
    [templateRecords, t],
  );

  const loadTemplates = useCallback(async () => {
    const sequence = ++templateLoadSequence.current;
    setTemplatesLoading(true);
    setTemplatesError(null);
    try {
      const response = await fetchScheduleTemplates();
      if (sequence === templateLoadSequence.current) {
        setTemplateRecords(response.templates);
      }
    } catch {
      if (sequence === templateLoadSequence.current) {
        setTemplatesError(t("panels.schedule.templates.loadError"));
      }
    } finally {
      if (sequence === templateLoadSequence.current) {
        setTemplatesLoading(false);
      }
    }
  }, [t]);

  useEffect(() => {
    void loadTemplates();
    return () => {
      templateLoadSequence.current += 1;
    };
  }, [loadTemplates]);

  const startCreateTemplate = useCallback(() => {
    setTemplateEditor({ mode: "create", form: emptyAutomationTemplateForm() });
    setTemplateFieldErrors({});
    setTemplateEditorError(null);
  }, []);

  const startEditTemplate = useCallback(
    (template: (typeof templates)[number]) => {
      setTemplateEditor({
        mode: "edit",
        form: templateFormFrom(template.source),
      });
      setTemplateFieldErrors({});
      setTemplateEditorError(null);
    },
    [],
  );

  const closeTemplateEditor = useCallback(() => {
    if (templateSaving) return;
    setTemplateEditor(null);
    setTemplateFieldErrors({});
    setTemplateEditorError(null);
  }, [templateSaving]);

  const changeTemplateForm = useCallback(
    (patch: Partial<AutomationTemplateForm>) => {
      setTemplateEditor((current) =>
        current ? { ...current, form: { ...current.form, ...patch } } : current,
      );
      setTemplateFieldErrors({});
    },
    [],
  );

  const submitTemplate = useCallback(async () => {
    if (!templateEditor || templateSaving) return;
    const errors = validateAutomationTemplateForm(templateEditor.form);
    setTemplateFieldErrors(errors);
    setTemplateEditorError(null);
    if (Object.keys(errors).length > 0) return;

    setTemplateSaving(true);
    try {
      const request = templateRequestFromForm(templateEditor.form);
      const response =
        templateEditor.mode === "create"
          ? await createScheduleTemplate(request)
          : await updateScheduleTemplate(templateEditor.form.id, request);
      setTemplateRecords((current) => [
        response.template,
        ...current.filter((template) => template.id !== response.template.id),
      ]);
      setTemplateEditor(null);
      setTemplateFieldErrors({});
    } catch (caught) {
      const message = caught instanceof Error ? caught.message : String(caught);
      setTemplateEditorError(
        t("panels.schedule.templates.saveFailed", { message }),
      );
    } finally {
      setTemplateSaving(false);
    }
  }, [templateEditor, templateSaving, t]);

  const removeTemplate = useCallback(
    async (template: (typeof templates)[number]) => {
      if (
        templateDeletingId ||
        !window.confirm(
          t("panels.schedule.templates.confirmDelete", {
            title: template.title,
          }),
        )
      ) {
        return;
      }
      setTemplateDeletingId(template.id);
      setTemplatesError(null);
      try {
        const response = await deleteScheduleTemplate(template.id);
        if (!response.deleted) {
          throw new Error("Template was not deleted");
        }
        setTemplateRecords((current) =>
          current.filter((item) => item.id !== template.id),
        );
      } catch (caught) {
        const message =
          caught instanceof Error ? caught.message : String(caught);
        setTemplatesError(
          t("panels.schedule.templates.deleteFailed", { message }),
        );
      } finally {
        setTemplateDeletingId("");
      }
    },
    [templateDeletingId, t],
  );

  const taskFilter = useCallback(
    (task: RuntimeScheduleTask) => {
      const targetKind = task.targetKind ?? "session";
      if (statusFilter !== "all" && task.status !== statusFilter) {
        return false;
      }
      if (targetFilter !== "all" && targetKind !== targetFilter) {
        return false;
      }
      const normalizedQuery = query.trim().toLocaleLowerCase();
      if (!normalizedQuery) {
        return true;
      }
      const searchable = [
        task.id,
        task.title,
        task.prompt,
        task.goal,
        task.targetWorkspace,
        task.targetProfile,
        ...(task.plan ?? []),
      ]
        .filter(Boolean)
        .join(" ")
        .toLocaleLowerCase();
      return searchable.includes(normalizedQuery);
    },
    [query, statusFilter, targetFilter],
  );

  const filteredCount = useMemo(
    () => controller.tasks.filter(taskFilter).length,
    [controller.tasks, taskFilter],
  );

  function startCreate(preset: Partial<CreateFormState> = {}) {
    setCreated(false);
    setCreatePreset(preset);
  }

  function handleCreated() {
    setCreatePreset(null);
    setCreated(true);
    if (view !== "list") {
      pendingTabFocus.current = "list";
      openView("list");
    }
  }

  useEffect(() => {
    if (!created) return;
    const timer = window.setTimeout(() => setCreated(false), 4_000);
    return () => window.clearTimeout(timer);
  }, [created]);

  const handleViewHistory = useCallback(
    (task: RuntimeScheduleTask) => {
      pendingTabFocus.current = "runs";
      selectRunsTask(task.id);
    },
    [selectRunsTask],
  );

  useEffect(() => {
    if (view !== pendingTabFocus.current) return;
    pendingTabFocus.current = null;
    tabRefs.current[views.findIndex(item => item.id === view)]?.focus();
  }, [view]);

  return (
    <>
      <div className="space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="min-w-0 text-sm text-muted-foreground">
                <p>{t("panels.schedule.description")}</p>
                {controller.loading ? (
                  <span className="text-xs text-muted-foreground" role="status">
                    {t("panels.schedule.syncing")}
                  </span>
                ) : null}
            </div>

            <nav
              aria-label={t("panels.schedule.title")}
              className="flex flex-wrap items-center gap-2"
            >
              <Button
                aria-haspopup="dialog"
                onClick={() => startCreate()}
                size="sm"
              >
                <PlusIcon aria-hidden="true" className="size-4" />
                {t("panels.schedule.create")}
              </Button>
              <Button
                aria-label={t("panels.schedule.refresh")}
                disabled={controller.loading}
                onClick={controller.refresh}
                size="icon"
                variant="secondary"
              >
                <RefreshCwIcon
                  aria-hidden="true"
                  className={cn("size-4", controller.loading && "animate-spin")}
                />
              </Button>
            </nav>
        </div>

        <div className="space-y-3">
          <AutomationSummary tasks={controller.tasks} />

          <div className="surface-panel rounded-panel-lg p-2 sm:p-2.5">
            <div
              aria-label={t("panels.schedule.tabListLabel")}
              className="flex flex-wrap gap-1"
              role="tablist"
            >
              {views.map(({ id, icon: Icon, labelKey }, index) => {
                const selected = view === id;
                return (
                  <button
                    aria-controls={`automation-tabpanel-${id}`}
                    aria-selected={selected}
                    className={cn(
                      buttonVariants({
                        size: "sm",
                        variant: selected ? "secondary" : "ghost",
                      }),
                      selected &&
                        "border-accent-primary-border bg-accent-primary-soft",
                    )}
                    id={`automation-tab-${id}`}
                    key={id}
                    onClick={() => openView(id)}
                    onKeyDown={(event) => {
                      let nextIndex: number | null = null;
                      if (event.key === "ArrowRight") {
                        nextIndex = (index + 1) % views.length;
                      } else if (event.key === "ArrowLeft") {
                        nextIndex = (index - 1 + views.length) % views.length;
                      } else if (event.key === "Home") {
                        nextIndex = 0;
                      } else if (event.key === "End") {
                        nextIndex = views.length - 1;
                      }
                      if (nextIndex === null) return;
                      event.preventDefault();
                      const nextView = views[nextIndex];
                      if (!nextView) return;
                      openView(nextView.id);
                      tabRefs.current[nextIndex]?.focus();
                    }}
                    role="tab"
                    ref={(element) => {
                      tabRefs.current[index] = element;
                    }}
                    tabIndex={selected ? 0 : -1}
                    type="button"
                  >
                    <Icon aria-hidden="true" className="size-3.5" />
                    {t(`panels.schedule.tabs.${labelKey}`)}
                  </button>
                );
              })}
            </div>
          </div>

          <div
            aria-labelledby={`automation-tab-${view}`}
            id={`automation-tabpanel-${view}`}
            role="tabpanel"
            tabIndex={0}
          >
            {view === "list" && created && (
              <p className="mb-2 rounded-field border border-border bg-surface-soft px-3 py-2 text-sm" role="status">
                {t("panels.schedule.created")}
              </p>
            )}
            {view === "list" ? (
              <AutomationListPanel
                controller={controller}
                emptyMessage={
                  controller.tasks.length > 0 && filteredCount === 0
                    ? t("panels.schedule.filters.noMatches")
                    : undefined
                }
                filteredCount={filteredCount}
                onOpenSession={onOpenSession}
                onViewHistory={handleViewHistory}
                onQueryChange={setQuery}
                onStatusFilterChange={setStatusFilter}
                onTargetFilterChange={setTargetFilter}
                query={query}
                statusFilter={statusFilter}
                targetFilter={targetFilter}
                taskFilter={taskFilter}
              />
            ) : null}
            {view === "runs" ? (
              <AutomationRunsPanel
                onSelectedTaskIdChange={selectRunsTask}
                selectedTaskId={runsTaskId}
                tasks={controller.tasks}
              />
            ) : null}
            {view === "templates" ? (
              <AutomationTemplatesPanel
                deletingId={templateDeletingId}
                error={templatesError}
                loading={templatesLoading}
                onCreate={startCreateTemplate}
                onDelete={removeTemplate}
                onEdit={startEditTemplate}
                onRetry={() => void loadTemplates()}
                onUse={(template) => startCreate(template.form)}
                templates={templates}
              />
            ) : null}
          </div>
        </div>
      </div>
      {createPreset && (
        <ScheduleCreateDialog
          controller={controller}
          sessionId=""
          preset={createPreset}
          onClose={() => setCreatePreset(null)}
          onCreated={handleCreated}
        />
      )}
      {templateEditor ? (
        <TemplateEditorDialog
          busy={templateSaving}
          error={templateEditorError}
          fieldErrors={templateFieldErrors}
          form={templateEditor.form}
          mode={templateEditor.mode}
          onChange={changeTemplateForm}
          onClearError={() => setTemplateEditorError(null)}
          onClose={closeTemplateEditor}
          onSubmit={() => void submitTemplate()}
        />
      ) : null}
    </>
  );
}
