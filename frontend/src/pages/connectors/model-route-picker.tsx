// D6 连接器级模型路由选择器（docs/bots/09-multi-instance-binding.md §7.4.2）。
//
// 交互与聊天页 composer 的模型面板同构（复用 lib/composer/model-panel-model.ts
// 的纯逻辑：分段构建 / 换供应商后的「待重选」推进），但形态适配对话框内嵌：
//   * 一级 = provider / model / 推理档位 三行摘要，点行进二级候选列表；
//   * 换供应商 → 模型候选按新供应商过滤（仍被支持的保留），并自动下钻模型列表
//     引导重选；推理档位为固定枚举；
//   * 「(全局默认)」选项代表清空该项（回落宿主全局默认）。
// 候选来自 runtime 模型目录（宿主投影），不推断、不缓存到 localStorage。

import type { ComponentProps, KeyboardEvent as ReactKeyboardEvent } from "react";
import { useId, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { CheckIcon, ChevronDownIcon, ChevronLeftIcon, ChevronRightIcon, XIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { DialogOverlay, DialogPanel } from "@/components/ui/dialog-shell";
import { fieldControlVariants } from "@/components/ui/field-variants";
import { Input } from "@/components/ui/input";
import { useDialogLifecycle } from "@/components/ui/use-dialog-lifecycle";
import { useFocusTrap } from "@/components/ui/use-focus-trap";
import type { ConnectorRoutePolicyView } from "@/types/runtime";
import {
  advanceAfterModelSelect,
  advanceAfterProviderSelect,
  advanceAfterReasoningSelect,
  buildComposerModelSections,
  type ComposerModelPanelPending,
  type ComposerModelPanelSection,
  type ComposerModelPanelSectionId,
  type ComposerModelPanelView,
} from "@/lib/composer/model-panel-model";
import { cn } from "@/lib/utils";

export interface ModelRoutePickerProps {
  /** 当前路由值（来自连接器 policy.route）。 */
  value: {
    provider?: string;
    model?: string;
    reasoning_effort?: string;
  };
  /** runtime 模型目录投影：providers 名单 + 每个 provider 的模型清单。 */
  catalog: {
    providers: readonly { name: string; models: readonly string[] }[];
    defaultReasoningEffort?: string;
  };
  onChange: (value: ConnectorRoutePolicyView) => void;
}

const REASONING_EFFORTS = ["low", "medium", "high", "xhigh"] as const;

// 表单本身可滚动。将选择器放到编辑窗外，短屏只滚动候选，保留返回和关闭。
function RouteDialog({ onDismiss, ...props }: ComponentProps<typeof DialogPanel> & {
  onDismiss: () => void;
}) {
  return createPortal(
    <DialogOverlay className="z-[130]" onDismiss={onDismiss}>
      <DialogPanel {...props} aria-modal="true" className="max-h-full max-w-md outline-none" />
    </DialogOverlay>,
    document.body,
  );
}

/** 选中 provider 的模型清单（无 provider 或目录缺失 = 空）。 */
function modelsFor(
  catalog: ModelRoutePickerProps["catalog"],
  provider: string,
): readonly string[] {
  if (!provider) {
    return [];
  }
  const record = catalog.providers.find((item) => item.name === provider);
  return record ? record.models : [];
}

export function ModelRoutePicker({ value, catalog, onChange }: ModelRoutePickerProps) {
  const { t } = useTranslation("connectors");
  // 返回/关闭两个无障碍标签取自 workspace 命名空间（与工作区模型面板同文案）；
  // connectors 命名空间下没有这两条词条，直接用 t() 会在运行时把键名当文案渲染。
  const { t: tWorkspace } = useTranslation("workspace");
  const [open, setOpen] = useState(false);
  const [view, setView] = useState<ComposerModelPanelView>({ level: "root" });
  const [pending, setPending] = useState<ComposerModelPanelPending>({
    model: false,
    reasoning: false,
  });
  const [providerQuery, setProviderQuery] = useState("");
  const [modelQuery, setModelQuery] = useState("");
  const panelId = useId();
  const panelRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);

  const selectedProvider = value.provider ?? "";
  const selectedModel = value.model ?? "";
  const selectedReasoning = value.reasoning_effort ?? "";

  // 模型候选跟随当前 provider（换 provider 由推进逻辑引导重选）。
  const modelOptions = modelsFor(catalog, selectedProvider);

  function commit(next: ConnectorRoutePolicyView) {
    onChange(next);
  }

  function handleProviderSelect(provider: string) {
    const changed = provider !== selectedProvider;
    // 换供应商后旧 model 大概率不被新 provider 支持：清空并由推进逻辑下钻引导。
    const keepModel = changed ? "" : selectedModel;
    commit({
      provider,
      model: keepModel,
      reasoning_effort: selectedReasoning,
    });
    setProviderQuery("");
    setModelQuery("");
    const advance = advanceAfterProviderSelect({
      providerChanged: changed,
      // 当前 sections 还是旧供应商的，不能据此跳过新供应商的模型列表。
      hasModel: modelsFor(catalog, provider).length > 0,
      hasReasoning: hasSection("reasoning"),
    });
    if (advance.pending) {
      setPending(advance.pending);
    }
    setView(advance.view);
  }

  function handleModelSelect(model: string) {
    commit({
      provider: selectedProvider,
      model,
      reasoning_effort: selectedReasoning,
    });
    setModelQuery("");
    const advance = advanceAfterModelSelect({
      pendingModel: pending.model,
      hasReasoning: hasSection("reasoning"),
    });
    if (!advance) {
      return;
    }
    setPending(advance.pending);
    setView(advance.view);
  }

  function handleReasoningSelect(effort: string) {
    commit({
      provider: selectedProvider,
      model: selectedModel,
      reasoning_effort: effort,
    });
    const advance = advanceAfterReasoningSelect(pending.reasoning);
    if (!advance) {
      return;
    }
    setPending(advance.pending);
    setView(advance.view);
  }

  const reasoningOptions = REASONING_EFFORTS;
  const defaultEffortLabel =
    catalog.defaultReasoningEffort ||
    t("connectorDialog.routeDefaultEffortFallback");
  const reasoningLabel = selectedReasoning || defaultEffortLabel;
  const unselectedLabel = t("connectorDialog.routeUnselected");

  const sections: ComposerModelPanelSection[] = buildComposerModelSections({
    defaultEffortLabel,
    labels: {
      provider: t("connectorDialog.routeProvider"),
      model: t("connectorDialog.routeModel"),
      reasoning: t("connectorDialog.routeReasoning"),
    },
    modelOptions,
    modelQuery,
    onModelSelect: handleModelSelect,
    onProviderSelect: handleProviderSelect,
    onReasoningSelect: handleReasoningSelect,
    providerOptions: catalog.providers.map((item) => item.name),
    providerQuery,
    reasoningEffortOptions: reasoningOptions,
    reasoningValue: reasoningLabel,
    selectedModel,
    selectedProvider,
    selectedReasoningEffort: selectedReasoning,
    unselectedLabel,
  });

  const modelPending = pending.model && hasSection("model");
  const reasoningPending = pending.reasoning && hasSection("reasoning");
  const activeSection =
    view.level === "section"
      ? sections.find((section) => section.id === view.section)
      : undefined;

  // 摘要触发器：三项各取当前生效值（空项显示「全局默认」占位）。
  const summaryLabel = [
    selectedProvider || t("connectorDialog.routeGlobalDefault"),
    selectedModel || t("connectorDialog.routeGlobalDefault"),
    reasoningLabel,
  ].join(" · ");

  function hasSection(id: ComposerModelPanelSectionId) {
    return sections.some((section) => section.id === id);
  }

  function goBackToRoot() {
    setView({ level: "root", returnTo: activeSection?.id });
    setProviderQuery("");
    setModelQuery("");
  }

  function openPanel() {
    setView({ level: "root" });
    setProviderQuery("");
    setModelQuery("");
    setOpen(true);
  }

  function closePanel() {
    setOpen(false);
    requestAnimationFrame(() => triggerRef.current?.focus());
  }

  useDialogLifecycle(open, () => {
    if (view.level === "section") goBackToRoot();
    else closePanel();
  });
  useFocusTrap(panelRef, open);
  // 只在换层时交接焦点，不因筛选或刷新候选而打断用户。
  useLayoutEffect(() => {
    const panel = panelRef.current;
    if (!open || !panel) return;
    const target = view.level === "section"
      ? panel.querySelector<HTMLElement>("[data-composer-model-panel-filter]")
        ?? panel.querySelector<HTMLElement>('[aria-selected="true"]')
        ?? panel.querySelector<HTMLElement>('[role="option"]')
      : view.returnTo && panel.querySelector<HTMLElement>(`[data-composer-model-panel-row="${view.returnTo}"]`);
    (target ?? panel.querySelector<HTMLElement>("[data-composer-model-panel-row]") ?? panel).focus();
  }, [open, view]);

  function handlePanelKeyDown(event: ReactKeyboardEvent<HTMLDivElement>) {
    const filterFocused =
      event.target instanceof Element &&
      event.target.hasAttribute("data-composer-model-panel-filter");
    if (event.key === "ArrowLeft" && activeSection && !filterFocused) {
      event.preventDefault();
      goBackToRoot();
      return;
    }
    if (event.key !== "ArrowDown" && event.key !== "ArrowUp") {
      return;
    }
    const selector = activeSection
      ? `[data-composer-model-panel-option="${activeSection.id}"]`
      : "[data-composer-model-panel-row]";
    const nodes = panelRef.current?.querySelectorAll<HTMLButtonElement>(selector);
    if (!nodes || nodes.length === 0) {
      return;
    }
    event.preventDefault();
    const values = Array.from(nodes);
    const currentIndex = values.indexOf(document.activeElement as HTMLButtonElement);
    const step = event.key === "ArrowDown" ? 1 : -1;
    const nextIndex =
      currentIndex < 0
        ? step === 1
          ? 0
          : values.length - 1
        : (currentIndex + step + values.length) % values.length;
    values[nextIndex]?.focus();
  }

  return (
    <div className="min-w-0">
      <p className="mb-1 text-xs text-muted-foreground">{t("connectorDialog.routeTitle")}</p>
      <button
        ref={triggerRef}
        type="button"
        aria-haspopup="dialog"
        aria-controls={open ? panelId : undefined}
        aria-expanded={open}
        onClick={openPanel}
        title={summaryLabel}
        className={cn(
          "flex min-h-11 items-center justify-between gap-2",
          fieldControlVariants({ size: "md", surface: "soft" }),
        )}
      >
        <span className="min-w-0 truncate">{summaryLabel}</span>
        <ChevronDownIcon size={14} className="shrink-0 text-muted-foreground" />
      </button>

      {open ? (
        <RouteDialog
          ref={panelRef}
          id={panelId}
          role="dialog"
          aria-label={t("connectorDialog.routeTitle")}
          data-connector-route-panel
          data-connector-route-panel-level={activeSection ? "section" : "root"}
          onDismiss={closePanel}
          onKeyDown={handlePanelKeyDown}
          tabIndex={-1}
        >
          <header className="flex shrink-0 items-center gap-2 border-b border-border px-2 py-1">
            {activeSection ? (
              <Button
                variant="ghost"
                size="icon"
                aria-label={tWorkspace("composer.modelPanel.back")}
                onClick={goBackToRoot}
                className="size-11 shrink-0"
              >
                <ChevronLeftIcon size={18} aria-hidden="true" />
              </Button>
            ) : null}
            <h2 className="px-2 text-sm font-semibold text-foreground">
              {activeSection?.label ?? t("connectorDialog.routeTitle")}
            </h2>
            <Button
              variant="ghost"
              size="icon"
              aria-label={tWorkspace("composer.modelPanel.close")}
              onClick={closePanel}
              className="ml-auto size-11 shrink-0"
            >
              <XIcon size={18} aria-hidden="true" />
            </Button>
          </header>

          {activeSection ? (
            <div key={activeSection.id} className="flex min-h-0 flex-col">
              {activeSection.id === "provider" || activeSection.id === "model" ? (
                <div className="flex shrink-0 items-center gap-1.5 border-b border-border/60 px-2.5 py-2">
                  <Input
                    autoComplete="off"
                    size="md"
                    surface="soft"
                    aria-label={t("connectorDialog.routeFilterPlaceholder")}
                    data-composer-model-panel-filter={activeSection.id}
                    placeholder={t("connectorDialog.routeFilterPlaceholder")}
                    type="text"
                    value={activeSection.id === "provider" ? providerQuery : modelQuery}
                    onChange={(event) => {
                      if (activeSection.id === "provider") {
                        setProviderQuery(event.currentTarget.value);
                      } else {
                        setModelQuery(event.currentTarget.value);
                      }
                    }}
                    className="min-w-0 flex-1"
                  />
                </div>
              ) : null}
              <div
                role="listbox"
                aria-label={activeSection.label}
                className="flex h-64 min-h-0 flex-col gap-0.5 overflow-y-auto overscroll-contain p-1.5"
              >
                {activeSection.options.length === 0 && (
                  <div role="option" aria-disabled="true" className="px-2.5 py-2 text-sm text-muted-foreground">
                    {activeSection.id === "provider"
                      ? tWorkspace("composer.modelPanel.providerFilterEmpty")
                      : tWorkspace("composer.modelPanel.modelFilterEmpty")}
                  </div>
                )}
                {activeSection.options.map((option) => (
                  <button
                    key={`${activeSection.id}\u0000${option.value}`}
                    type="button"
                    role="option"
                    data-composer-model-panel-option={activeSection.id}
                    aria-selected={option.selected}
                    onClick={option.onSelect}
                    title={option.label}
                    className={cn(
                      "flex min-h-11 w-full shrink-0 cursor-pointer items-center gap-2 rounded-control px-2.5 py-2 text-left leading-5 transition",
                      option.selected
                        ? "bg-surface-soft text-foreground"
                        : "text-muted-foreground hover:bg-surface-soft hover:text-foreground",
                    )}
                  >
                    <span className="flex size-4 shrink-0 items-center justify-center">
                      {option.selected ? <CheckIcon size={13} aria-hidden="true" /> : null}
                    </span>
                    <span className="min-w-0 text-sm [overflow-wrap:anywhere]">{option.label}</span>
                  </button>
                ))}
              </div>
            </div>
          ) : (
            <div
              role="group"
              className="flex min-h-0 flex-col gap-0.5 overflow-y-auto overscroll-contain p-1.5"
            >
              {sections.map((section) => {
                const sectionPending =
                  section.id === "model"
                    ? modelPending
                    : section.id === "reasoning"
                      ? reasoningPending
                      : false;
                return (
                  <button
                    key={section.id}
                    type="button"
                    aria-haspopup="listbox"
                    data-composer-model-panel-row={section.id}
                    onClick={() => setView({ level: "section", section: section.id })}
                    className={cn(
                      "flex min-h-11 w-full shrink-0 cursor-pointer items-center gap-2 rounded-control px-2.5 py-2 text-left transition",
                      "text-muted-foreground hover:bg-surface-soft hover:text-foreground",
                    )}
                  >
                    <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="text-xs">{section.label}</span>
                      <span className="truncate text-sm text-foreground">{section.value}</span>
                    </span>
                    {sectionPending ? (
                      <span className="shrink-0 rounded-chip border border-accent-orange/40 px-1.5 text-xs text-accent-orange">
                        {t("connectorDialog.routePendingConfirm")}
                      </span>
                    ) : null}
                    <ChevronRightIcon
                      size={13}
                      aria-hidden="true"
                      className="shrink-0 text-muted-foreground"
                    />
                  </button>
                );
              })}
            </div>
          )}
        </RouteDialog>
      ) : null}
      <p className="mt-1 text-xs text-muted-foreground">{t("dialog.routeHint")}</p>
    </div>
  );
}
