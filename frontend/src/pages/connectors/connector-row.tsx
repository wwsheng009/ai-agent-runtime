import { MoreHorizontalIcon } from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";
import type {
  ConnectorActionSpec,
  ConnectorBindingView,
  ConnectorSchema,
  ConnectorView,
} from "@/types/runtime";

import { ConnectorBindingsList } from "./bindings-list";
import { ConnectorRuntimeSummary } from "./runtime-summary";
import { findProviderSchema } from "./shared";

const actionClassName =
  "block min-h-9 w-full cursor-pointer rounded-control px-2 py-1.5 text-left text-sm whitespace-normal wrap-anywhere hover:bg-surface-softer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50";

type ConnectorRowProps = {
  item: ConnectorView;
  schema: ConnectorSchema | null;
  bindings: ConnectorBindingView[];
  busy: boolean;
  onRunAction: (item: ConnectorView, action: ConnectorActionSpec) => void;
  onSetLogs: (item: ConnectorView) => void;
  onToggle: (item: ConnectorView) => void;
  onEdit: (item: ConnectorView) => void;
  onSetTest: (item: ConnectorView) => void;
  onTakeover: (item: ConnectorView) => void;
  onReload: (item: ConnectorView) => void;
  onDelete: (item: ConnectorView) => void;
};

export function ConnectorRow({
  item,
  schema,
  bindings,
  busy,
  onRunAction,
  onSetLogs,
  onToggle,
  onEdit,
  onSetTest,
  onTakeover,
  onReload,
  onDelete,
}: ConnectorRowProps) {
  const { t } = useTranslation("connectors");
  const providerActions = findProviderSchema(schema, item.provider)?.actions ?? [];
  const takeoverVisible =
    item.enabled && !item.owned_by_current_host && Boolean(item.active_owner);
  const actionsId = useId();
  const [trigger, setTrigger] = useState<HTMLButtonElement | null>(null);
  const actionsRef = useRef<HTMLDivElement>(null);

  if (busy && trigger) {
    setTrigger(null);
  }

  useEffect(() => {
    if (!trigger) {
      return;
    }

    const actions = actionsRef.current;
    actions?.querySelector("button")?.focus();

    // 等外部点击落到目标后再收起，避免行高变化让相邻行的按钮错过点击。
    const handleClick = (event: MouseEvent) => {
      const target = event.target;
      if (
        target instanceof Node &&
        !trigger.contains(target) &&
        !actions?.contains(target)
      ) {
        setTrigger(null);
      }
    };
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        event.stopPropagation();
        setTrigger(null);
        trigger.focus();
      }
    };
    document.addEventListener("click", handleClick, true);
    document.addEventListener("keydown", handleKeyDown, true);
    return () => {
      document.removeEventListener("click", handleClick, true);
      document.removeEventListener("keydown", handleKeyDown, true);
    };
  }, [trigger]);

  function selectAction(run: (connector: ConnectorView) => void) {
    setTrigger(null);
    // 先回到触发器，让随后打开的弹窗接管焦点。
    trigger?.focus();
    run(item);
  }

  return (
    <li className="@container grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-2 rounded-card border border-border bg-surface-soft px-3 py-2.5">
      <div className="col-span-2 flex min-w-0 flex-col gap-1 @xl:col-span-1">
        <div className="flex flex-wrap items-center gap-2 wrap-anywhere">
          <span className="truncate text-sm font-medium text-foreground">
            {item.name}
          </span>
          <Badge>{item.provider}</Badge>
          {item.mode ? <Badge>{item.mode}</Badge> : null}
          <Badge>{item.enabled ? t("page.enabled") : t("page.disabled")}</Badge>
          {item.policy.runtime_owner ? (
            <span className="text-xs text-muted-foreground">
              {t("page.owner", { owner: item.policy.runtime_owner })}
            </span>
          ) : null}
          {/* 运行归属（active_owner）：本宿主高亮，空=未运行。 */}
          <span
            className={cn(
              "text-xs",
              item.owned_by_current_host
                ? "font-medium text-accent-primary"
                : "text-muted-foreground",
            )}
          >
            {item.active_owner
              ? t("page.activeOwner", { owner: item.active_owner })
              : t("page.unclaimed")}
          </span>
        </div>
        <span className="truncate text-xs text-muted-foreground">{item.id}</span>
        {/* 运行计数与最近错误（runtime additive；缺失时不展示）。 */}
        <ConnectorRuntimeSummary runtime={item.runtime} />
        {/* 所在会话与节点（docs/bots/09 §5.3）。 */}
        <ConnectorBindingsList bindings={bindings} />
      </div>

      <div className="col-span-2 flex min-w-0 flex-wrap items-center gap-1.5 @xl:col-span-1">
        <Button
          variant="secondary"
          size="sm"
          disabled={busy}
          onClick={() => void onToggle(item)}
        >
          {item.enabled ? t("page.disable") : t("page.enable")}
        </Button>
        <Button
          variant="secondary"
          size="sm"
          disabled={!schema || busy}
          onClick={() => onEdit(item)}
        >
          {t("page.edit")}
        </Button>
        <Button
          variant="secondary"
          size="sm"
          disabled={busy}
          onClick={() => onSetTest(item)}
        >
          {t("page.test")}
        </Button>
        <Button
          id={`${actionsId}-trigger`}
          variant="secondary"
          size="sm"
          aria-label={`${t("page.more")} · ${item.name}`}
          aria-expanded={trigger !== null}
          aria-controls={actionsId}
          disabled={busy}
          onClick={(event) => setTrigger(trigger ? null : event.currentTarget)}
        >
          <MoreHorizontalIcon size={14} aria-hidden="true" />
          {t("page.more")}
        </Button>
      </div>

      <div
        id={actionsId}
        ref={actionsRef}
        role="group"
        aria-labelledby={`${actionsId}-trigger`}
        hidden={!trigger}
        className="surface-panel col-span-2 max-h-[min(20rem,50dvh)] w-full min-w-0 max-w-xs overflow-y-auto overscroll-contain rounded-panel p-1 @xl:justify-self-end"
      >
        <button
          type="button"
          className={actionClassName}
          disabled={busy}
          onClick={() => selectAction(onSetLogs)}
        >
          {t("page.logs")}
        </button>
        {providerActions.map((action) => (
          <button
            key={action.key}
            type="button"
            className={actionClassName}
            disabled={busy || !item.enabled}
            onClick={() => selectAction((connector) => onRunAction(connector, action))}
          >
            {action.label}
          </button>
        ))}
        {takeoverVisible ? (
          <button
            type="button"
            className={actionClassName}
            disabled={busy}
            onClick={() => selectAction(onTakeover)}
          >
            {t("page.takeover")}
          </button>
        ) : null}
        <button
          type="button"
          className={actionClassName}
          disabled={busy}
          onClick={() => selectAction(onReload)}
        >
          {t("page.reload")}
        </button>
        <button
          type="button"
          className={cn(
            actionClassName,
            "mt-1 border-t border-border text-accent-orange hover:bg-accent-orange/8",
          )}
          disabled={busy}
          onClick={() => selectAction(onDelete)}
        >
          {t("page.remove")}
        </button>
      </div>
    </li>
  );
}
