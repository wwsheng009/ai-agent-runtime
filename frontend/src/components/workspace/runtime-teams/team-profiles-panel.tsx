import {
  PlusIcon,
  RefreshCcwIcon,
} from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  archiveRuntimeTeamProfile,
  cloneRuntimeBuiltInTeamProfile,
  cloneRuntimeTeamProfile,
  createRuntimeTeamProfile,
  getRuntimeTeamProfile,
  getRuntimeTeamProfileVersion,
  listRuntimeTeamProfileVersions,
  listRuntimeTeamProfiles,
  publishRuntimeTeamProfile,
  updateRuntimeTeamProfile,
} from "@/api/runtime/teams";
import { Button } from "@/components/ui/button";
import type {
  RuntimeBuiltInTeamProfile,
  RuntimeTeamProfile,
  RuntimeTeamProfileVersion,
  RuntimeTeamProfileVersionResponse,
  RuntimeTeammateProfile,
} from "@/types/runtime";
import { cn } from "@/lib/utils";

import {
  TeamProfileEditor,
  type TeamProfileEditorProps,
} from "./team-profile-editor";
import {
  TeamProfileVersionHistory,
  TeamProfilesCatalog,
  TeamProfilesEmptyState,
} from "./team-profiles-panel-content";

export type TeamProfilesPanelProps = {
  className?: string;
};

type EditorMode = "new" | "existing" | null;

type ProfileDetails = {
  profile: RuntimeTeamProfile;
  version: RuntimeTeamProfileVersion;
  versions: RuntimeTeamProfileVersion[];
};

function getErrorMessage(error: unknown, fallback: string): string {
  return error instanceof Error && error.message.trim()
    ? error.message
    : fallback;
}

export function TeamProfilesPanel({ className }: TeamProfilesPanelProps) {
  const { t } = useTranslation("workspace");
  const [profiles, setProfiles] = useState<RuntimeTeamProfile[]>([]);
  const [builtIns, setBuiltIns] = useState<RuntimeBuiltInTeamProfile[]>([]);
  const [selectedProfileId, setSelectedProfileId] = useState<string | null>(null);
  const [editorMode, setEditorMode] = useState<EditorMode>(null);
  const [details, setDetails] = useState<ProfileDetails | null>(null);
  const [selectedVersion, setSelectedVersion] = useState<number | null>(null);
  const [selectedVersionDetails, setSelectedVersionDetails] =
    useState<RuntimeTeamProfileVersion | null>(null);
  const [isLoadingVersion, setIsLoadingVersion] = useState(false);
  const [versionError, setVersionError] = useState<string | null>(null);
  const [isLoading, setIsLoading] = useState(true);
  const [isLoadingDetails, setIsLoadingDetails] = useState(false);
  const [isBusy, setIsBusy] = useState(false);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [statusMessage, setStatusMessage] = useState<string | null>(null);
  const catalogSequence = useRef(0);
  const detailsSequence = useRef(0);
  const versionSequence = useRef(0);
  const versionController = useRef<AbortController | null>(null);

  const refreshCatalog = useCallback(async () => {
    const sequence = catalogSequence.current + 1;
    catalogSequence.current = sequence;
    setIsRefreshing(true);
    setError(null);
    try {
      const response = await listRuntimeTeamProfiles();
      if (catalogSequence.current !== sequence) {
        return;
      }
      setProfiles(response.profiles ?? []);
      setBuiltIns(response.built_in_profiles ?? []);
    } catch (loadError) {
      if (catalogSequence.current === sequence) {
        setError(getErrorMessage(loadError, t("panels.teamsPanels.profiles.loadFailed")));
      }
    } finally {
      if (catalogSequence.current === sequence) {
        setIsLoading(false);
        setIsRefreshing(false);
      }
    }
  }, [t]);

  useEffect(() => {
    void refreshCatalog();
  }, [refreshCatalog]);

  useEffect(() => {
    if (editorMode !== "existing" || !selectedProfileId) {
      setDetails(null);
      setIsLoadingDetails(false);
      return;
    }

    const controller = new AbortController();
    const sequence = detailsSequence.current + 1;
    detailsSequence.current = sequence;
    setIsLoadingDetails(true);
    setError(null);
    void Promise.all([
      getRuntimeTeamProfile(selectedProfileId, { signal: controller.signal }),
      listRuntimeTeamProfileVersions(selectedProfileId, { signal: controller.signal }),
    ])
      .then(([profileResponse, versionsResponse]) => {
        if (
          controller.signal.aborted ||
          detailsSequence.current !== sequence
        ) {
          return;
        }
        setDetails({
          profile: profileResponse.profile,
          version: profileResponse.version,
          versions: versionsResponse.versions ?? [],
        });
      })
      .catch((loadError) => {
        if (!controller.signal.aborted && detailsSequence.current === sequence) {
          setError(
            getErrorMessage(
              loadError,
              t("panels.teamsPanels.profiles.loadDetailsFailed"),
            ),
          );
        }
      })
      .finally(() => {
        if (!controller.signal.aborted && detailsSequence.current === sequence) {
          setIsLoadingDetails(false);
        }
      });

    return () => controller.abort();
  }, [editorMode, selectedProfileId, t]);

  useEffect(
    () => () => {
      versionController.current?.abort();
    },
    [],
  );

  function clearVersionInspection() {
    versionSequence.current += 1;
    versionController.current?.abort();
    versionController.current = null;
    setSelectedVersion(null);
    setSelectedVersionDetails(null);
    setIsLoadingVersion(false);
    setVersionError(null);
  }

  async function inspectVersion(version: number) {
    const profileId = details?.profile.id;
    if (!profileId || !Number.isInteger(version) || version <= 0) {
      return;
    }
    versionController.current?.abort();
    const controller = new AbortController();
    versionController.current = controller;
    const sequence = versionSequence.current + 1;
    versionSequence.current = sequence;
    setSelectedVersion(version);
    setSelectedVersionDetails(null);
    setIsLoadingVersion(true);
    setVersionError(null);
    try {
      const response: RuntimeTeamProfileVersionResponse =
        await getRuntimeTeamProfileVersion(profileId, version, {
          signal: controller.signal,
        });
      if (
        controller.signal.aborted ||
        versionSequence.current !== sequence
      ) {
        return;
      }
      if (
        response.version.profile_id !== profileId ||
        response.version.version !== version
      ) {
        throw new Error(
          t("panels.teamsPanels.profiles.invalidVersionResponse"),
        );
      }
      setSelectedVersionDetails(response.version);
    } catch (loadError) {
      if (!controller.signal.aborted && versionSequence.current === sequence) {
        setVersionError(
          getErrorMessage(
            loadError,
            t("panels.teamsPanels.profiles.loadVersionFailed"),
          ),
        );
      }
    } finally {
      if (!controller.signal.aborted && versionSequence.current === sequence) {
        setIsLoadingVersion(false);
      }
    }
  }

  function startNewProfile() {
    detailsSequence.current += 1;
    clearVersionInspection();
    setSelectedProfileId(null);
    setDetails(null);
    setEditorMode("new");
    setError(null);
    setStatusMessage(null);
  }

  function selectProfile(profileId: string) {
    detailsSequence.current += 1;
    clearVersionInspection();
    setSelectedProfileId(profileId);
    setDetails(null);
    setEditorMode("existing");
    setError(null);
    setStatusMessage(null);
  }

  function cancelEditor() {
    detailsSequence.current += 1;
    clearVersionInspection();
    setSelectedProfileId(null);
    setDetails(null);
    setEditorMode(null);
    setError(null);
    setStatusMessage(null);
  }

  function applyProfileResponse(response: {
    profile: RuntimeTeamProfile;
    version: RuntimeTeamProfileVersion;
  }) {
    clearVersionInspection();
    setSelectedProfileId(response.profile.id);
    setEditorMode("existing");
    setDetails((current) => {
      const previousVersions =
        current?.profile.id === response.profile.id ? current.versions : [];
      const versions = previousVersions.some(
        (version) => version.id === response.version.id,
      )
        ? previousVersions.map((version) =>
            version.id === response.version.id ? response.version : version,
          )
        : [...previousVersions, response.version];
      return {
        profile: response.profile,
        version: response.version,
        versions,
      };
    });
    setProfiles((current) => {
      const exists = current.some((profile) => profile.id === response.profile.id);
      return exists
        ? current.map((profile) =>
            profile.id === response.profile.id ? response.profile : profile,
          )
        : [response.profile, ...current];
    });
  }

  async function handleSave(config: RuntimeTeammateProfile) {
    if (isBusy) {
      return;
    }
    setIsBusy(true);
    setError(null);
    setStatusMessage(null);
    try {
      const response =
        editorMode === "new"
          ? await createRuntimeTeamProfile({ config })
          : details
            ? await updateRuntimeTeamProfile(details.profile.id, {
                expected_version: details.version.version,
                config,
              })
            : null;
      if (!response) {
        throw new Error(t("panels.teamsPanels.profiles.noProfileSelected"));
      }
      applyProfileResponse(response);
      setStatusMessage(t("panels.teamsPanels.profiles.saveSucceeded"));
      await refreshCatalog();
    } catch (saveError) {
      setError(
        getErrorMessage(saveError, t("panels.teamsPanels.profiles.saveFailed")),
      );
    } finally {
      setIsBusy(false);
    }
  }

  async function handleCloneProfile() {
    if (!details || isBusy) {
      return;
    }
    setIsBusy(true);
    setError(null);
    setStatusMessage(null);
    try {
      const response = await cloneRuntimeTeamProfile(details.profile.id, {
        source_version: details.version.version,
      });
      applyProfileResponse(response);
      setStatusMessage(t("panels.teamsPanels.profiles.cloneSucceeded"));
      await refreshCatalog();
    } catch (cloneError) {
      setError(
        getErrorMessage(cloneError, t("panels.teamsPanels.profiles.cloneFailed")),
      );
    } finally {
      setIsBusy(false);
    }
  }

  async function handleCloneBuiltIn(profile: RuntimeBuiltInTeamProfile) {
    if (isBusy) {
      return;
    }
    setIsBusy(true);
    setError(null);
    setStatusMessage(null);
    try {
      const response = await cloneRuntimeBuiltInTeamProfile(
        profile.config.profile_key,
      );
      applyProfileResponse(response);
      setStatusMessage(t("panels.teamsPanels.profiles.cloneSucceeded"));
      await refreshCatalog();
    } catch (cloneError) {
      setError(
        getErrorMessage(cloneError, t("panels.teamsPanels.profiles.cloneFailed")),
      );
    } finally {
      setIsBusy(false);
    }
  }

  async function handlePublish() {
    if (!details || isBusy) {
      return;
    }
    setIsBusy(true);
    setError(null);
    setStatusMessage(null);
    try {
      const response = await publishRuntimeTeamProfile(details.profile.id, {
        expected_version: details.version.version,
        version: details.version.version,
      });
      applyProfileResponse(response);
      setStatusMessage(t("panels.teamsPanels.profiles.publishSucceeded"));
      await refreshCatalog();
    } catch (publishError) {
      setError(
        getErrorMessage(
          publishError,
          t("panels.teamsPanels.profiles.publishFailed"),
        ),
      );
    } finally {
      setIsBusy(false);
    }
  }

  async function handleArchive() {
    if (!details || isBusy) {
      return;
    }
    setIsBusy(true);
    setError(null);
    setStatusMessage(null);
    try {
      await archiveRuntimeTeamProfile(details.profile.id);
      cancelEditor();
      setStatusMessage(t("panels.teamsPanels.profiles.archiveSucceeded"));
      await refreshCatalog();
    } catch (archiveError) {
      setError(
        getErrorMessage(
          archiveError,
          t("panels.teamsPanels.profiles.archiveFailed"),
        ),
      );
    } finally {
      setIsBusy(false);
    }
  }

  const editorProps: TeamProfileEditorProps | null =
    editorMode === "new"
      ? {
          error,
          isBusy,
          onArchive: () => undefined,
          onCancel: cancelEditor,
          onClone: () => undefined,
          onPublish: () => undefined,
          onSave: (config) => void handleSave(config),
          profile: null,
          statusMessage,
          version: null,
        }
      : editorMode === "existing" && details
        ? {
            error,
            isBusy,
            onArchive: () => void handleArchive(),
            onCancel: cancelEditor,
            onClone: () => void handleCloneProfile(),
            onPublish: () => void handlePublish(),
            onSave: (config) => void handleSave(config),
            profile: details.profile,
            statusMessage,
            version: details.version,
          }
        : null;

  return (
    <section className={cn("space-y-3", className)}>
      <div className="flex flex-col gap-3 rounded-panel-lg border border-border bg-surface-softer px-3.5 py-3 sm:flex-row sm:items-start sm:justify-between">
        <div>
          <div className="app-text-10 uppercase tracking-[0.16em] text-muted-foreground">
            {t("panels.teamsPanels.profiles.eyebrow")}
          </div>
          <h2 className="mt-1 text-base font-semibold text-foreground">
            {t("panels.teamsPanels.profiles.title")}
          </h2>
          <p className="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">
            {t("panels.teamsPanels.profiles.description")}
          </p>
        </div>
        <div className="flex shrink-0 flex-wrap gap-2">
          <Button disabled={isBusy} size="sm" variant="secondary" onClick={startNewProfile}>
            <PlusIcon aria-hidden="true" size={14} />
            {t("panels.teamsPanels.profiles.newProfile")}
          </Button>
          <Button
            aria-label={t("panels.teamsPanels.profiles.refresh")}
            disabled={isRefreshing || isBusy}
            size="sm"
            variant="ghost"
            onClick={() => void refreshCatalog()}
          >
            <RefreshCcwIcon
              aria-hidden="true"
              className={cn(isRefreshing && "animate-spin")}
              size={14}
            />
          </Button>
        </div>
      </div>

      {statusMessage && !editorProps ? (
        <div
          className="rounded-card border border-accent-teal/25 bg-accent-teal/8 px-3 py-2 text-sm leading-6 text-muted-foreground"
          role="status"
        >
          {statusMessage}
        </div>
      ) : null}

      <div className="grid gap-3 xl:grid-cols-[minmax(15rem,0.38fr)_minmax(0,1fr)]">
        <TeamProfilesCatalog
          builtIns={builtIns}
          error={error}
          isBusy={isBusy}
          isLoading={isLoading}
          onCloneBuiltIn={(profile) => void handleCloneBuiltIn(profile)}
          onSelect={selectProfile}
          profiles={profiles}
          selectedProfileId={selectedProfileId}
        />

        <div className="min-w-0">
          {error && !editorProps ? (
            <div className="mb-3 rounded-card border border-accent-gold/25 bg-accent-gold/8 px-3 py-2 text-sm leading-6 text-muted-foreground" role="alert">
              {error}
            </div>
          ) : null}
          {isLoadingDetails ? (
            <div className="rounded-panel-lg border border-border bg-surface-softer px-3.5 py-4 text-sm text-muted-foreground">
              {t("panels.teamsPanels.profiles.loadingDetails")}
            </div>
          ) : editorProps ? (
            <TeamProfileEditor
              key={
                editorMode === "new"
                  ? "new"
                  : (details?.profile.id ?? selectedProfileId ?? "profile")
              }
              {...editorProps}
            />
          ) : (
            <TeamProfilesEmptyState />
          )}
        </div>
      </div>

      {details && editorMode === "existing" ? (
        <TeamProfileVersionHistory
          details={details}
          isLoadingVersion={isLoadingVersion}
          onClearVersion={clearVersionInspection}
          onSelectVersion={(version) => void inspectVersion(version)}
          selectedVersion={selectedVersion}
          selectedVersionDetails={selectedVersionDetails}
          versionError={versionError}
        />
      ) : null}
    </section>
  );
}
