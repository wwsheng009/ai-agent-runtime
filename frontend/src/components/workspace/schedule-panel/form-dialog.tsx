// P3：自动化任务（Schedule）新建/编辑对话框。
//
// 新建与编辑复用同一套分组字段和弹层生命周期。字段按「任务内容 / 执行上下文 /
// 运行规则」组织，避免任务列表被长表单挤压，并统一焦点、键盘和错误反馈。

import {
  AlertCircleIcon,
  CalendarClockIcon,
  LoaderCircleIcon,
  XIcon,
} from "lucide-react";
import {
  useCallback,
  useEffect,
  useId,
  useRef,
  useState,
  type Dispatch,
  type FormEvent,
  type KeyboardEvent as ReactKeyboardEvent,
  type SetStateAction,
} from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { DialogOverlay, DialogPanel } from "@/components/ui/dialog-shell";
import { useDialogLifecycle } from "@/components/ui/use-dialog-lifecycle";
import type { ScheduleTasksController } from "@/hooks/workspace/use-schedule-tasks";

import { HelpTip } from "./help-tip";

import {
  ScheduleContentFields,
  ScheduleContextFields,
  ScheduleRuleFields,
} from "./form-dialog-fields";
import {
  createRequestFrom,
  emptyCreateForm,
  scheduleErrorFields,
  validateCreateForm,
  type CreateFormState,
  type ScheduleFormErrors,
} from "./form-state";
import { scheduleInputErrorKeys } from "./schedule-error-keys";

// 由发起创建的页面直接挂载，不必先切换到任务列表才能使用表单。
export function ScheduleCreateDialog({
  controller, sessionId, preset, onClose, onCreated,
}: {
  controller: Pick<ScheduleTasksController, "creating" | "createTask">;
  sessionId: string;
  preset?: Partial<CreateFormState>;
  onClose: () => void;
  onCreated: () => void;
}) {
  const { t } = useTranslation("workspace");
  const [form, setForm] = useState<CreateFormState | null>(
    () => ({ ...emptyCreateForm(sessionId), ...preset }),
  );
  const [error, setError] = useState<string | null>(null);
  const [fieldErrors, setFieldErrors] = useState<ScheduleFormErrors>({});

  async function submit() {
    if (!form || controller.creating) return;
    const request = createRequestFrom(form);
    if (!request) {
      const errors = validateCreateForm(form);
      setFieldErrors(errors);
      setError(Object.keys(errors).length > 0
        ? t("panels.schedule.createValidationFailed")
        : t(form.targetKind === "session"
          ? "panels.schedule.createIncomplete"
          : "panels.schedule.createIncompleteJob"));
      return;
    }
    const outcome = await controller.createTask(request);
    if (outcome.ok) {
      onCreated();
      return;
    }
    const key = outcome.code ? scheduleInputErrorKeys[outcome.code] : undefined;
    setFieldErrors(scheduleErrorFields(outcome.code, form));
    setError(key ? t(key as never) : t("panels.schedule.createFailedGeneric"));
  }

  return form && (
    <ScheduleFormDialog
      busy={controller.creating}
      createForm={form}
      error={error}
      fieldErrors={fieldErrors}
      mode="create"
      onClearError={() => { setError(null); setFieldErrors({}); }}
      onClose={() => { if (!controller.creating) onClose(); }}
      onSubmit={() => void submit()}
      setCreateForm={setForm}
    />
  );
}

const FOCUSABLE_SELECTOR = [
  "a[href]",
  "button:not([disabled])",
  "input:not([disabled]):not([type='hidden'])",
  "select:not([disabled])",
  "textarea:not([disabled])",
  "[tabindex]:not([tabindex='-1'])",
].join(",");

export type ScheduleFormDialogMode = "create" | "edit";

export type ScheduleFormDialogProps = {
  createForm: CreateFormState;
  busy: boolean;
  error: string | null;
  fieldErrors?: ScheduleFormErrors;
  mode: ScheduleFormDialogMode;
  onClearError: () => void;
  onClose: () => void;
  onSubmit: () => void;
  setCreateForm: Dispatch<SetStateAction<CreateFormState | null>>;
};

export function ScheduleFormDialog({
  busy,
  createForm,
  error,
  fieldErrors = {},
  mode,
  onClearError,
  onClose,
  onSubmit,
  setCreateForm,
}: ScheduleFormDialogProps) {
  const { t } = useTranslation("workspace");
  const titleId = useId();
  const panelRef = useRef<HTMLDivElement>(null);
  const titleInputRef = useRef<HTMLInputElement>(null);
  const errorRef = useRef<HTMLDivElement>(null);
  const openerRef = useRef<HTMLElement | null>(null);
  const lastErrorRef = useRef<string | null>(null);

  useDialogLifecycle(true, onClose);

  useEffect(() => {
    openerRef.current =
      document.activeElement instanceof HTMLElement
        ? document.activeElement
        : null;
    titleInputRef.current?.focus();
    return () => {
      openerRef.current?.focus();
    };
  }, []);

  useEffect(() => {
    if (error && error !== lastErrorRef.current) {
      errorRef.current?.focus();
    }
    lastErrorRef.current = error;
  }, [error]);

  // 字段级校验失败时把视线带到第一个出错控件：原先只在顶部弹一条总错误，
  // 长表单里出错字段可能在折叠区之外，用户看不到该改哪里（P3）。
  // 直接复用各字段已注入的 aria-invalid，无需再维护一份 ref 注册表。
  const fieldErrorSignature = Object.entries(fieldErrors)
    .filter(([, value]) => Boolean(value))
    .map(([key]) => key)
    .join(",");
  useEffect(() => {
    if (!fieldErrorSignature) {
      return;
    }
    const panel = panelRef.current;
    if (!panel) {
      return;
    }
    const invalid = panel.querySelector<HTMLElement>(
      "[aria-invalid='true']",
    );
    if (!invalid) {
      return;
    }
    // jsdom（单测环境）没有实现 scrollIntoView/focus 的可选参数语义，
    // 这里按能力判断，避免测试环境抛错而掩盖真实断言。
    invalid.scrollIntoView?.({ block: "center", behavior: "smooth" });
    invalid.focus?.({ preventScroll: true });
  }, [fieldErrorSignature]);

  const patchForm = useCallback(
    (patch: Partial<CreateFormState>) => {
      onClearError();
      setCreateForm((form) => (form ? { ...form, ...patch } : form));
    },
    [onClearError, setCreateForm],
  );

  const handlePanelKeyDown = useCallback(
    (event: ReactKeyboardEvent<HTMLDivElement>) => {
      if (event.key !== "Tab") {
        return;
      }
      const panel = panelRef.current;
      if (!panel) {
        return;
      }
      const focusable = Array.from(
        panel.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR),
      );
      if (focusable.length === 0) {
        return;
      }
      const first = focusable[0];
      const last = focusable[focusable.length - 1];
      const active = document.activeElement;

      if (event.shiftKey) {
        if (active === first || !panel.contains(active)) {
          event.preventDefault();
          last.focus();
        }
        return;
      }
      if (active === last || !panel.contains(active)) {
        event.preventDefault();
        first.focus();
      }
    },
    [],
  );

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) {
      return;
    }
    onSubmit();
  };

  const editing = mode === "edit";
  const titleLabel = editing
    ? t("panels.schedule.editTitle")
    : t("panels.schedule.create");
  const description = editing
    ? t("panels.schedule.editDescription")
    : t("panels.schedule.createTitle");
  const closeLabel = editing
    ? t("panels.schedule.closeEdit")
    : t("panels.schedule.closeCreate");
  const busyLabel = editing
    ? t("panels.schedule.saving")
    : t("panels.schedule.creating");
  const submitLabel = editing
    ? t("panels.schedule.save")
    : t("panels.schedule.createSubmit");

  if (typeof document === "undefined") {
    return null;
  }

  return createPortal(
    <DialogOverlay className="z-[120] backdrop-blur-sm" onDismiss={onClose}>
      <DialogPanel
        aria-labelledby={titleId}
        aria-modal="true"
        className="max-h-[calc(100dvh-2rem)] max-w-3xl"
        data-mode={mode}
        data-testid={`schedule-${mode}-dialog`}
        elevation="lg"
        onKeyDown={handlePanelKeyDown}
        ref={panelRef}
        role="dialog"
      >
        <form
          className="flex min-h-0 flex-1 flex-col"
          noValidate
          onSubmit={handleSubmit}
        >
          <header className="flex items-start gap-3 border-b border-border bg-surface-softer px-4 py-4 sm:px-5">
            <span className="grid size-10 shrink-0 place-items-center rounded-panel border border-accent-primary-border bg-accent-primary-soft text-accent-primary shadow-[0_8px_24px_var(--accent-primary-shadow)]">
              <CalendarClockIcon aria-hidden="true" size={18} />
            </span>
            <div className="flex min-w-0 flex-1 items-center gap-1.5">
              <h2
                className="min-w-0 text-[15px] font-semibold tracking-[-0.02em] text-foreground"
                id={titleId}
              >
                {titleLabel}
              </h2>
              {/* 头部只保留标题：整段说明收进问号气泡，需要时再看。 */}
              <HelpTip label={t("panels.schedule.dialogHelpLabel")} text={description} />
            </div>
            <Button
              aria-label={closeLabel}
              disabled={busy}
              onClick={onClose}
              size="icon"
              variant="ghost"
            >
              <XIcon aria-hidden="true" size={16} />
            </Button>
          </header>

          <div className="app-scrollbar min-h-0 flex-1 overflow-y-auto px-4 py-4 sm:px-5">
            {error ? (
              <div
                className="mb-4 flex items-start gap-2 rounded-field border border-accent-orange/30 bg-accent-orange/10 px-3 py-2.5 text-sm leading-5 text-accent-orange focus-visible:ring-2 focus-visible:ring-ring"
                data-testid={`schedule-${mode}-error`}
                ref={errorRef}
                role="alert"
                tabIndex={-1}
              >
                <AlertCircleIcon
                  aria-hidden="true"
                  className="mt-0.5 size-4 shrink-0"
                />
                <span>{error}</span>
              </div>
            ) : null}

            <div className="space-y-4">
              <ScheduleContentFields
                createForm={createForm}
                errors={fieldErrors}
                patchForm={patchForm}
                titleInputRef={titleInputRef}
              />
              <ScheduleContextFields
                createForm={createForm}
                errors={fieldErrors}
                patchForm={patchForm}
              />
              <ScheduleRuleFields
                createForm={createForm}
                errors={fieldErrors}
                patchForm={patchForm}
              />
            </div>
          </div>

          {/* 底部只留操作按钮：原先左侧那行提示信息量低，长期占据首屏视线。 */}
          <footer className="flex flex-col-reverse gap-3 border-t border-border bg-surface-softer px-4 py-3 sm:flex-row sm:items-center sm:justify-between sm:px-5">
            <div className="flex items-center justify-end gap-2 sm:ml-auto">
              <Button
                disabled={busy}
                onClick={onClose}
                size="sm"
                variant="ghost"
              >
                {t("panels.schedule.cancel")}
              </Button>
              <Button disabled={busy} size="sm" type="submit">
                {busy ? (
                  <LoaderCircleIcon
                    aria-hidden="true"
                    className="size-4 animate-spin"
                  />
                ) : null}
                {busy ? busyLabel : submitLabel}
              </Button>
            </div>
          </footer>
        </form>
      </DialogPanel>
    </DialogOverlay>,
    document.body,
  );
}