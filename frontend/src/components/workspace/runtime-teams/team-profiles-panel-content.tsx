import {
  ArchiveIcon,
  BookOpenIcon,
  CheckIcon,
  ChevronRightIcon,
  EyeIcon,
  LoaderCircleIcon,
  SparklesIcon,
  XIcon,
} from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import type {
  RuntimeBuiltInTeamProfile,
  RuntimeTeamProfile,
  RuntimeTeamProfileVersion,
} from "@/types/runtime";
import { cn } from "@/lib/utils";

type TeamProfilesCatalogProps = {
  builtIns: RuntimeBuiltInTeamProfile[];
  error: string | null;
  isBusy: boolean;
  isLoading: boolean;
  onCloneBuiltIn: (profile: RuntimeBuiltInTeamProfile) => void;
  onSelect: (profileId: string) => void;
  profiles: RuntimeTeamProfile[];
  selectedProfileId: string | null;
};

function profileStatusClass(status: RuntimeTeamProfile["status"]): string {
  if (status === "published") {
    return "border-accent-teal/25 bg-accent-teal/10 text-accent-teal";
  }
  if (status === "archived") {
    return "border-border bg-surface-soft text-muted-foreground";
  }
  return "border-accent-gold/25 bg-accent-gold/10 text-accent-orange";
}

function profileStatusLabel(
  status: RuntimeTeamProfile["status"],
  translate: (key: string) => string,
): string {
  if (status === "published") {
    return translate("panels.teamsPanels.profiles.status.published");
  }
  if (status === "archived") {
    return translate("panels.teamsPanels.profiles.status.archived");
  }
  if (status === "draft") {
    return translate("panels.teamsPanels.profiles.status.draft");
  }
  return status;
}

export function TeamProfilesCatalog({
  builtIns,
  error,
  isBusy,
  isLoading,
  onCloneBuiltIn,
  onSelect,
  profiles,
  selectedProfileId,
}: TeamProfilesCatalogProps) {
  const { t } = useTranslation("workspace");

  return (
    <aside className="space-y-3 rounded-panel-lg border border-border bg-surface-softer p-3">
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-sm font-semibold text-foreground">
          {t("panels.teamsPanels.profiles.customTitle")}
        </h3>
        <Badge>{profiles.length}</Badge>
      </div>
      {isLoading ? (
        <p className="text-xs text-muted-foreground">
          {t("panels.teamsPanels.profiles.loading")}
        </p>
      ) : profiles.length === 0 && !error ? (
        <p className="rounded-card border border-dashed border-border px-3 py-3 text-xs leading-5 text-muted-foreground">
          {t("panels.teamsPanels.profiles.empty")}
        </p>
      ) : (
        <div className="space-y-1.5">
          {profiles.map((profile) => (
            <button
              key={profile.id}
              type="button"
              aria-pressed={selectedProfileId === profile.id}
              disabled={isBusy}
              className={cn(
                "w-full rounded-card border px-3 py-2 text-left transition",
                selectedProfileId === profile.id
                  ? "border-accent-primary-border bg-accent-primary-soft"
                  : "border-border bg-surface-soft hover:border-border-strong hover:bg-surface-soft-hover",
              )}
              onClick={() => onSelect(profile.id)}
            >
              <span className="flex items-start justify-between gap-2">
                <span className="min-w-0">
                  <span className="block truncate text-sm font-medium text-foreground">
                    {profile.name}
                  </span>
                  <span className="mt-0.5 block truncate text-[11px] text-muted-foreground">
                    {profile.profile_key}
                  </span>
                </span>
                <span
                  className={cn(
                    "shrink-0 rounded-full border px-1.5 py-0.5 text-[10px] uppercase tracking-[0.08em]",
                    profileStatusClass(profile.status),
                  )}
                >
                  {profileStatusLabel(
                    profile.status,
                    (key) => String(t(key as never)),
                  )}
                </span>
              </span>
            </button>
          ))}
        </div>
      )}

      <div className="border-t border-border pt-3">
        <div className="mb-2 flex items-center gap-2">
          <SparklesIcon aria-hidden="true" className="text-accent-gold" size={14} />
          <h3 className="text-sm font-semibold text-foreground">
            {t("panels.teamsPanels.profiles.builtInTitle")}
          </h3>
        </div>
        <p className="mb-2 text-[11px] leading-5 text-muted-foreground">
          {t("panels.teamsPanels.profiles.builtInDescription")}
        </p>
        <div className="space-y-1.5">
          {builtIns.map((profile) => (
            <div
              key={profile.config.profile_key}
              className="rounded-card border border-border bg-surface-soft px-3 py-2"
            >
              <div className="flex items-start justify-between gap-2">
                <div className="min-w-0">
                  <div className="truncate text-sm font-medium text-foreground">
                    {profile.config.name}
                  </div>
                  <div className="mt-0.5 truncate text-[11px] text-muted-foreground">
                    {profile.config.profile_key}
                  </div>
                </div>
                <Badge className="shrink-0 normal-case">
                  {t("panels.teamsPanels.profiles.builtInBadge")}
                </Badge>
              </div>
              <Button
                className="mt-2 w-full"
                disabled={isBusy}
                size="sm"
                variant="ghost"
                onClick={() => onCloneBuiltIn(profile)}
              >
                <BookOpenIcon aria-hidden="true" size={14} />
                {t("panels.teamsPanels.profiles.cloneBuiltIn")}
              </Button>
            </div>
          ))}
        </div>
      </div>

    </aside>
  );
}

type TeamProfileVersionHistoryProps = {
  details: {
    versions: RuntimeTeamProfileVersion[];
  };
  isLoadingVersion: boolean;
  onClearVersion: () => void;
  onSelectVersion: (version: number) => void;
  selectedVersion: number | null;
  selectedVersionDetails: RuntimeTeamProfileVersion | null;
  versionError: string | null;
};

export function TeamProfileVersionHistory({
  details,
  isLoadingVersion,
  onClearVersion,
  onSelectVersion,
  selectedVersion,
  selectedVersionDetails,
  versionError,
}: TeamProfileVersionHistoryProps) {
  const { t } = useTranslation("workspace");
  const translate = (key: string, options?: Record<string, string>) =>
    String(t(key as never, options as never));
  const selectedHistoryVersion =
    selectedVersion === null
      ? null
      : details.versions.find((version) => version.version === selectedVersion) ??
        null;
  const previousVersion =
    selectedHistoryVersion === null
      ? null
      : [...details.versions]
          .filter((version) => version.version < selectedHistoryVersion.version)
          .sort((left, right) => right.version - left.version)[0] ?? null;
  const selectedConfig = selectedVersionDetails?.config;
  const previousConfig = previousVersion?.config;
  const changes =
    selectedConfig && selectedVersionDetails
      ? collectProfileVersionChanges(
          previousConfig,
          selectedConfig,
          previousVersion !== null,
        )
      : [];

  return (
    <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3">
      <div className="mb-2 flex items-center justify-between gap-2">
        <div>
          <h3 className="text-sm font-semibold text-foreground">
            {t("panels.teamsPanels.profiles.versionsTitle")}
          </h3>
          <p className="mt-1 text-xs text-muted-foreground">
            {t("panels.teamsPanels.profiles.versionsHint")}
          </p>
          <p className="mt-1 text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.profiles.inspectionHint")}
          </p>
        </div>
        <Badge>{details.versions.length}</Badge>
      </div>
      <div className="flex flex-wrap gap-1.5">
        {details.versions.map((version) => (
          <button
            key={version.id}
            type="button"
            aria-pressed={selectedVersion === version.version}
            aria-label={translate(
              "panels.teamsPanels.profiles.inspectVersion",
              { version: String(version.version) },
            )}
            disabled={isLoadingVersion}
            className={cn(
              "inline-flex min-h-11 items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
              selectedVersion === version.version
                ? "border-accent-primary-border bg-accent-primary-soft text-foreground"
                : "border-border bg-surface-soft text-muted-foreground hover:border-border-strong hover:bg-surface-soft-hover hover:text-foreground",
              version.published &&
                selectedVersion !== version.version &&
                "border-accent-teal/25 text-accent-teal",
            )}
            onClick={() => onSelectVersion(version.version)}
          >
            {selectedVersion === version.version ? (
              <EyeIcon aria-hidden="true" size={13} />
            ) : (
              <ChevronRightIcon aria-hidden="true" size={13} />
            )}
            <span>
              {t("panels.teamsPanels.profiles.versionBadge", {
                version: String(version.version),
              })}
            </span>
            {version.published ? (
              <span className="text-accent-teal">
                · {t("panels.teamsPanels.profiles.publishedBadge")}
              </span>
            ) : null}
          </button>
        ))}
      </div>

      {selectedVersion !== null ? (
        <div
          aria-busy={isLoadingVersion}
          className="mt-3 rounded-card border border-accent-primary-border/60 bg-surface-soft p-3"
        >
          <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-2">
                <h4 className="text-sm font-semibold text-foreground">
                  {t("panels.teamsPanels.profiles.diffTitle")}
                </h4>
                <Badge className="normal-case">
                  {t("panels.teamsPanels.profiles.versionBadge", {
                    version: String(selectedVersion),
                  })}
                </Badge>
                {selectedVersionDetails?.published ? (
                  <Badge className="normal-case border-accent-teal/25 text-accent-teal">
                    {t("panels.teamsPanels.profiles.publishedBadge")}
                  </Badge>
                ) : null}
              </div>
              <p className="mt-1 text-xs leading-5 text-muted-foreground">
                {previousVersion
                  ? t("panels.teamsPanels.profiles.diffAgainst", {
                      version: String(previousVersion.version),
                    })
                  : t("panels.teamsPanels.profiles.initialRevision")}
              </p>
            </div>
            <Button
              aria-label={t(
                "panels.teamsPanels.profiles.clearVersionInspection",
              )}
              className="min-h-11 shrink-0"
              size="sm"
              variant="ghost"
              onClick={onClearVersion}
            >
              <XIcon aria-hidden="true" size={14} />
              <span className="sr-only sm:not-sr-only">
                {t("panels.teamsPanels.profiles.closeDiff")}
              </span>
            </Button>
          </div>

          {isLoadingVersion ? (
            <div className="mt-3 flex items-center gap-2 text-xs text-muted-foreground">
              <LoaderCircleIcon aria-hidden="true" className="animate-spin" size={14} />
              {t("panels.teamsPanels.profiles.loadingVersion")}
            </div>
          ) : versionError ? (
            <div className="mt-3 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-xs leading-5 text-muted-foreground" role="alert">
              {versionError}
            </div>
          ) : selectedVersionDetails ? (
            <div className="mt-3 space-y-2">
              <div className="flex flex-wrap items-center gap-2 text-[11px] text-muted-foreground">
                <span>
                  {t("panels.teamsPanels.profiles.versionCreated", {
                    date: selectedVersionDetails.created_at,
                  })}
                </span>
                <span aria-hidden="true">·</span>
                <span className="break-all">
                  {t("panels.teamsPanels.profiles.contentHash", {
                    hash: selectedVersionDetails.content_hash,
                  })}
                </span>
              </div>
              {changes.length === 0 ? (
                <div className="rounded-card border border-border bg-surface-softer px-3 py-3 text-xs leading-5 text-muted-foreground">
                  <CheckIcon aria-hidden="true" className="mr-1 inline text-accent-teal" size={14} />
                  {t("panels.teamsPanels.profiles.noChanges")}
                </div>
              ) : (
                <ul className="space-y-2" aria-label={t("panels.teamsPanels.profiles.diffTitle")}>
                  {changes.map((change) => (
                    <li
                      key={change.path}
                      className="rounded-card border border-border bg-surface-softer px-3 py-2"
                    >
                      <div className="flex flex-wrap items-center gap-2">
                        <code className="min-w-0 break-all text-xs font-semibold text-foreground">
                          {change.path}
                        </code>
                        <Badge className="normal-case">
                          {t(
                            `panels.teamsPanels.profiles.changeKinds.${change.kind}`,
                          )}
                        </Badge>
                      </div>
                      <div className="mt-2 grid gap-2 text-xs sm:grid-cols-2">
                        {change.before !== undefined ? (
                          <div className="min-w-0 rounded-control border border-border px-2 py-1.5">
                            <div className="text-[10px] uppercase tracking-[0.08em] text-muted-foreground">
                              {t("panels.teamsPanels.profiles.before")}
                            </div>
                            <pre className="mt-1 max-h-40 overflow-auto whitespace-pre-wrap break-words font-mono text-[11px] leading-5 text-muted-foreground">
                              {formatProfileVersionValue(change.before)}
                            </pre>
                          </div>
                        ) : null}
                        {change.after !== undefined ? (
                          <div className="min-w-0 rounded-control border border-accent-primary-border/60 bg-accent-primary-soft/30 px-2 py-1.5">
                            <div className="text-[10px] uppercase tracking-[0.08em] text-muted-foreground">
                              {t("panels.teamsPanels.profiles.after")}
                            </div>
                            <pre className="mt-1 max-h-40 overflow-auto whitespace-pre-wrap break-words font-mono text-[11px] leading-5 text-foreground">
                              {formatProfileVersionValue(change.after)}
                            </pre>
                          </div>
                        ) : null}
                      </div>
                    </li>
                  ))}
                </ul>
              )}
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

type ProfileVersionChange = {
  after?: unknown;
  before?: unknown;
  kind: "added" | "changed" | "removed";
  path: string;
};

function collectProfileVersionChanges(
  before: RuntimeTeamProfileVersion["config"] | undefined,
  after: RuntimeTeamProfileVersion["config"],
  hasPreviousVersion: boolean,
): ProfileVersionChange[] {
  const beforeValues = flattenProfileVersionConfig(before);
  const afterValues = flattenProfileVersionConfig(after);
  const paths = new Set([...beforeValues.keys(), ...afterValues.keys()]);

  return [...paths]
    .sort()
    .flatMap<ProfileVersionChange>((path) => {
      const beforeValue = beforeValues.get(path);
      const afterValue = afterValues.get(path);
      const hasBefore = beforeValues.has(path);
      const hasAfter = afterValues.has(path);
      if (
        hasBefore &&
        hasAfter &&
        serializeProfileVersionValue(beforeValue) ===
          serializeProfileVersionValue(afterValue)
      ) {
        return [];
      }
      if (!hasBefore && !hasPreviousVersion) {
        return [
          {
            after: afterValue,
            kind: "added" as const,
            path,
          },
        ];
      }
      return [
        {
          after: hasAfter ? afterValue : undefined,
          before: hasBefore ? beforeValue : undefined,
          kind: !hasBefore
            ? "added"
            : !hasAfter
              ? "removed"
              : "changed",
          path,
        },
      ];
    });
}

function flattenProfileVersionConfig(
  value: unknown,
  path = "",
  result = new Map<string, unknown>(),
): Map<string, unknown> {
  if (
    value === null ||
    typeof value !== "object" ||
    Array.isArray(value)
  ) {
    if (path) {
      result.set(path, value);
    }
    return result;
  }

  const entries = Object.entries(value);
  if (entries.length === 0) {
    if (path) {
      result.set(path, value);
    }
    return result;
  }
  for (const [key, child] of entries) {
    flattenProfileVersionConfig(child, path ? `${path}.${key}` : key, result);
  }
  return result;
}

function serializeProfileVersionValue(value: unknown): string {
  if (value === null || typeof value !== "object") {
    return JSON.stringify(value);
  }
  if (Array.isArray(value)) {
    return `[${value.map(serializeProfileVersionValue).join(",")}]`;
  }
  return `{${Object.entries(value)
    .sort(([left], [right]) =>
      left < right ? -1 : left > right ? 1 : 0,
    )
    .map(
      ([key, child]) =>
        `${JSON.stringify(key)}:${serializeProfileVersionValue(child)}`,
    )
    .join(",")}}`;
}

function formatProfileVersionValue(value: unknown): string {
  if (typeof value === "string") {
    return value;
  }
  return JSON.stringify(value, null, 2) ?? String(value);
}

export function TeamProfilesEmptyState() {
  const { t } = useTranslation("workspace");

  return (
    <div className="rounded-panel-lg border border-dashed border-border bg-surface-softer px-3.5 py-8 text-center">
      <ArchiveIcon aria-hidden="true" className="mx-auto text-muted-foreground" size={20} />
      <p className="mt-2 text-sm font-medium text-foreground">
        {t("panels.teamsPanels.profiles.noSelection")}
      </p>
      <p className="mx-auto mt-1 max-w-md text-xs leading-5 text-muted-foreground">
        {t("panels.teamsPanels.profiles.noSelectionHint")}
      </p>
    </div>
  );
}