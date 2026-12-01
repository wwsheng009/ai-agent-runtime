import { Button } from "@/components/ui/button";
import type {
  RuntimeTeamDefinition,
  RuntimeTeamDefinitionVersion,
} from "@/types/runtime";

type Translate = (key: string) => string;

type TeamBlueprintDetailHeaderProps = {
  definition: RuntimeTeamDefinition;
  revision: RuntimeTeamDefinitionVersion | null;
  error: string | null;
  isStale: boolean;
  isBusy: boolean;
  translate: Translate;
  onReloadLatest: () => void;
};

export function TeamBlueprintDetailHeader({
  definition,
  revision,
  error,
  isStale,
  isBusy,
  translate,
  onReloadLatest,
}: TeamBlueprintDetailHeaderProps) {
  return (
    <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {translate("panels.teamsPanels.blueprints.detailEyebrow")}
          </div>
          <p className="mt-1 break-all text-xs text-muted-foreground">
            {translate("panels.teamsPanels.blueprints.definitionId").replace("{{id}}", definition.id)}
          </p>
        </div>
        {isStale ? (
          <Button disabled={isBusy} size="sm" variant="secondary" onClick={onReloadLatest}>
            {translate("panels.teamsPanels.blueprints.reloadLatest")}
          </Button>
        ) : null}
      </div>
      {revision ? (
        <p className="mt-2 break-all text-xs text-muted-foreground">
          {translate("panels.teamsPanels.blueprints.publishedRevision")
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
