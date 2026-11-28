import { ChevronDownIcon, LoaderCircleIcon } from "lucide-react";

import { cn } from "@/lib/utils";

import type {
  TeamDetailsGroupProps,
  TeamDetailsSectionProps,
} from "./types";

export function TeamDetailsSection({
  badge,
  children,
  footer,
  loading = false,
  onToggle,
  open,
  subtitle,
  title,
  tone = "secondary",
}: TeamDetailsSectionProps) {
  return (
    <section
      className={cn(
        "rounded-card border px-3 py-2.5",
        tone === "primary"
          ? "border-border-strong bg-surface-soft"
          : "border-border bg-surface-softer/60",
      )}
    >
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={open}
        className="flex w-full items-center justify-between gap-3 text-left"
      >
        <div className="min-w-0">
          <div
            className={cn(
              "flex items-center gap-2 uppercase tracking-[0.14em]",
              tone === "primary"
                ? "text-base font-semibold text-foreground"
                : "app-text-11 text-muted-foreground",
            )}
          >
            <span>{title}</span>
            {loading ? (
              <LoaderCircleIcon size={14} className="animate-spin" />
            ) : null}
          </div>
          {subtitle ? (
            <div className="mt-1.5 text-xs leading-5 text-muted-foreground">
              {subtitle}
            </div>
          ) : null}
        </div>
        <div className="flex shrink-0 items-center gap-2">
          {badge}
          <ChevronDownIcon
            size={16}
            className={cn(
              "text-muted-foreground transition-transform duration-200",
              open ? "rotate-0" : "-rotate-90",
            )}
          />
        </div>
      </button>

      {open ? (
        <div className="mt-2.5">
          {children}
          {footer ? (
            <div className="mt-2 text-xs text-muted-foreground/80">{footer}</div>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}

/**
 * Collapsible group header that gives the details panel a visible two-level
 * structure: group (overview / execution / diagnostics) above section.
 */
export function TeamDetailsGroup({
  badge,
  children,
  hint,
  onToggle,
  open,
  title,
}: TeamDetailsGroupProps) {
  return (
    <section className="border-t border-border pt-3 first:border-t-0 first:pt-0">
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={open}
        className="flex w-full items-center justify-between gap-3 text-left"
      >
        <div className="flex min-w-0 items-center gap-2">
          <ChevronDownIcon
            size={14}
            className={cn(
              "shrink-0 text-muted-foreground transition-transform duration-200",
              open ? "rotate-0" : "-rotate-90",
            )}
          />
          <div className="app-text-10 uppercase tracking-[0.18em] text-accent-secondary">
            {title}
          </div>
          {badge}
        </div>
        {hint ? (
          <span className="shrink-0 text-xs text-muted-foreground">
            {hint}
          </span>
        ) : null}
      </button>

      {open ? <div className="mt-2 space-y-2">{children}</div> : null}
    </section>
  );
}
