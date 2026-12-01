import { PlusIcon, RefreshCcwIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

type TeamProfilesPanelHeaderProps = {
  isBusy: boolean;
  isRefreshing: boolean;
  onCreate: () => void;
  onRefresh: () => void;
};

export function TeamProfilesPanelHeader({
  isBusy,
  isRefreshing,
  onCreate,
  onRefresh,
}: TeamProfilesPanelHeaderProps) {
  const { t } = useTranslation("workspace");

  return (
    <div className="flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-start sm:justify-between">
      <div>
        <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
          {t("panels.teamsPanels.profiles.eyebrow")}
        </div>
        <h2 className="mt-1 text-base font-semibold text-foreground">
          {t("panels.teamsPanels.profiles.title")}
        </h2>
        <p className="mt-1 max-w-3xl text-xs text-muted-foreground">
          {t("panels.teamsPanels.profiles.description")}
        </p>
      </div>
      <div className="flex shrink-0 flex-wrap gap-2">
        <Button disabled={isBusy} size="sm" variant="secondary" onClick={onCreate}>
          <PlusIcon aria-hidden="true" size={14} />
          {t("panels.teamsPanels.profiles.newProfile")}
        </Button>
        <Button
          aria-label={t("panels.teamsPanels.profiles.refresh")}
          disabled={isRefreshing || isBusy}
          size="sm"
          variant="ghost"
          onClick={onRefresh}
        >
          <RefreshCcwIcon
            aria-hidden="true"
            className={cn(isRefreshing && "animate-spin")}
            size={14}
          />
        </Button>
      </div>
    </div>
  );
}
