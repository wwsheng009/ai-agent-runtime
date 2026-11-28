import type {
  TeamDetailsGroupState,
  TeamDetailsSectionState,
} from "./types";

import { fieldControlVariants } from "@/components/ui/field-variants";

export const detailControlClass = fieldControlVariants({ size: "md" });

export const detailCardClass =
  "rounded-card border border-border bg-surface-soft px-3 py-2.5";

export const detailStatusPillClass =
  "rounded-control border px-2 py-0.5 app-text-10 uppercase tracking-[0.12em]";

export const detailMetaPillClass =
  "rounded-control border border-border bg-surface-solid px-2 py-0.5 app-text-10 uppercase tracking-[0.12em] text-muted-foreground";

export function createInitialOpenSections(): TeamDetailsSectionState {
  // Only the sections that answer "what happened / what do I do next" open by
  // default. Everything else stays one click away so the panel does not open
  // as a full-page scroll.
  return {
    roster: false,
    tasks: false,
    preflight: false,
    mailbox: false,
    claims: false,
    timeline: false,
    results: false,
    summary: true,
  };
}

export function createInitialOpenGroups(): TeamDetailsGroupState {
  return {
    overview: true,
    execution: false,
    diagnostics: false,
  };
}
