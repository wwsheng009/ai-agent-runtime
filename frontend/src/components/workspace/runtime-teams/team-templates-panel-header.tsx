import { PlusIcon, RefreshCcwIcon, SparklesIcon } from "lucide-react";

import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

export function TeamTemplatesPanelHeader({
  canCompose,
  canCreate,
  isRefreshing,
  translate,
  onComposeNew,
  onCreate,
  onRefresh,
}: {
  canCompose: boolean;
  canCreate: boolean;
  isRefreshing: boolean;
  translate: (key: string) => string;
  onComposeNew: () => void;
  onCreate: () => void;
  onRefresh: () => void;
}) {
  return (
    <header className="flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-start sm:justify-between">
      <div>
        <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
          {translate("panels.teamsPanels.templates.eyebrow")}
        </div>
        <h2 className="mt-1 text-base font-semibold text-foreground">
          {translate("panels.teamsPanels.templates.title")}
        </h2>
        <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
          {translate("panels.teamsPanels.templates.description")}
        </p>
      </div>
      <div className="flex flex-wrap gap-2">
        <Button
          aria-label={translate("panels.teamsPanels.templates.refresh")}
          className="min-h-11"
          disabled={isRefreshing}
          size="sm"
          variant="ghost"
          onClick={onRefresh}
        >
          <RefreshCcwIcon
            aria-hidden="true"
            className={cn(isRefreshing && "animate-spin")}
            size={14}
          />
          {translate("panels.teamsPanels.templates.refresh")}
        </Button>
        {canCreate && canCompose ? (
          <Button
            className="min-h-11"
            size="sm"
            variant="secondary"
            onClick={onComposeNew}
          >
            <SparklesIcon aria-hidden="true" size={14} />
            {translate("panels.teamsPanels.templates.actions.composeNew")}
          </Button>
        ) : null}
        {canCreate ? (
          <Button className="min-h-11" size="sm" onClick={onCreate}>
            <PlusIcon aria-hidden="true" size={14} />
            {translate("panels.teamsPanels.templates.actions.create")}
          </Button>
        ) : (
          <p
            className="max-w-xs self-center text-xs leading-5 text-muted-foreground"
            role="note"
          >
            {translate("panels.teamsPanels.templates.createUnsupported")}
          </p>
        )}
      </div>
    </header>
  );
}
