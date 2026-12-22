import { Button } from "@/components/ui/button";
import type {
  RuntimeTeamTemplate,
  RuntimeTeamTemplateVersion,
} from "@/types/runtime";

type Translate = (key: string) => string;

type TeamTemplateDetailHeaderProps = {
  definition: RuntimeTeamTemplate;
  revision: RuntimeTeamTemplateVersion | null;
  error: string | null;
  isStale: boolean;
  isBusy: boolean;
  translate: Translate;
  onReloadLatest: () => void;
};

export function TeamTemplateDetailHeader({
  definition,
  revision,
  error,
  isStale,
  isBusy,
  translate,
  onReloadLatest,
}: TeamTemplateDetailHeaderProps) {
  return (
    <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {translate("panels.teamsPanels.templates.detailEyebrow")}
          </div>
          <p className="mt-1 break-all text-xs text-muted-foreground">
            {translate("panels.teamsPanels.templates.definitionId").replace("{{id}}", definition.id)}
          </p>
        </div>
        {isStale ? (
          <Button disabled={isBusy} size="sm" variant="secondary" onClick={onReloadLatest}>
            {translate("panels.teamsPanels.templates.reloadLatest")}
          </Button>
        ) : null}
      </div>
      {revision ? (
        <p className="mt-2 break-all text-xs text-muted-foreground">
          {translate("panels.teamsPanels.templates.publishedRevision")
            .replace("{{version}}", String(revision.version))
            .replace("{{hash}}", revision.content_hash)}
        </p>
      ) : null}
      {error ? (
        <p className="mt-2 text-sm leading-6 text-accent-orange" role="alert">
          {error}
        </p>
      ) : null}
    </div>
  );
}
