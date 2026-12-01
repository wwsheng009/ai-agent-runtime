import { Badge } from "@/components/ui/badge";
import type { RuntimeTeamDefinition } from "@/types/runtime";
import { cn } from "@/lib/utils";

export function TeamBlueprintsCatalog({
  definitions,
  error,
  isLoading,
  selectedId,
  onSelect,
  translate,
}: {
  definitions: readonly RuntimeTeamDefinition[];
  error: string | null;
  isLoading: boolean;
  selectedId: string | null;
  onSelect: (id: string) => void;
  translate: (key: string) => string;
}) {
  return (
    <aside className="space-y-3 rounded-panel-lg border border-border bg-surface-softer p-3">
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-sm font-semibold text-foreground">
          {translate("panels.teamsPanels.blueprints.catalogTitle")}
        </h3>
        <Badge>{definitions.length}</Badge>
      </div>
      {isLoading ? (
        <p className="text-xs text-muted-foreground" role="status">
          {translate("panels.teamsPanels.blueprints.loading")}
        </p>
      ) : definitions.length === 0 && !error ? (
        <p className="rounded-card border border-dashed border-border px-3 py-3 text-xs leading-5 text-muted-foreground">
          {translate("panels.teamsPanels.blueprints.empty")}
        </p>
      ) : (
        <div className="space-y-1.5">
          {definitions.map((entry) => (
            <button
              key={entry.id}
              type="button"
              aria-pressed={selectedId === entry.id}
              className={cn(
                "min-h-11 w-full rounded-card border px-3 py-2 text-left transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
                selectedId === entry.id
                  ? "border-accent-primary-border bg-accent-primary-soft"
                  : "border-border bg-surface-soft hover:border-border-strong hover:bg-surface-soft-hover",
              )}
              onClick={() => onSelect(entry.id)}
            >
              <span className="flex items-start justify-between gap-2">
                <span className="min-w-0">
                  <span className="block break-words text-sm font-medium text-foreground">
                    {entry.name}
                  </span>
                  <span className="mt-0.5 block break-all text-[11px] text-muted-foreground">
                    {entry.id}
                  </span>
                </span>
                <Badge className="normal-case">
                  {translate(
                    `panels.teamsPanels.blueprints.status.${entry.status}`,
                  )}
                </Badge>
              </span>
              <span className="mt-2 block text-[11px] text-muted-foreground">
                {translate("panels.teamsPanels.blueprints.version").replace(
                  "{{version}}",
                  String(entry.version),
                )}
              </span>
            </button>
          ))}
        </div>
      )}
    </aside>
  );
}
