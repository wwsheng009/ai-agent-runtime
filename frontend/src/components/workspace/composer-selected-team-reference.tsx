import { XIcon } from "lucide-react";

import type { RuntimeAvailableTeam } from "@/types/runtime";

export function ComposerSelectedTeamReference({
  team,
  label,
  clearLabel,
  onClear,
}: {
  team: RuntimeAvailableTeam;
  label: string;
  clearLabel: string;
  onClear: () => void;
}) {
  return (
    <div className="flex flex-wrap items-center gap-2 px-3 pt-2" data-composer-team-reference>
      <span className="inline-flex min-h-8 max-w-full items-center gap-2 rounded-full border border-accent-teal/35 bg-accent-teal/10 px-3 text-sm text-foreground">
        <span className="truncate" title={team.blueprint_key}>
          {label}
        </span>
        <button
          type="button"
          aria-label={clearLabel}
          title={clearLabel}
          onClick={onClear}
          className="inline-flex size-8 shrink-0 items-center justify-center rounded-full text-muted-foreground hover:bg-surface-soft hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          <XIcon size={13} aria-hidden="true" />
        </button>
      </span>
    </div>
  );
}
