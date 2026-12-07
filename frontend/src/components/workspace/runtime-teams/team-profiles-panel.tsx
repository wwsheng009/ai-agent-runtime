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
import type {
  RuntimeBuiltInTeamProfile,
  RuntimeTeamProfile,
  RuntimeTeamProfileVersion,
  RuntimeTeamProfileVersionResponse,
  RuntimeTeammateProfile,
} from "@/types/runtime";
import { cn } from "@/lib/utils";

import { TeamProfileDetailSummary } from "./team-profile-detail-summary";
import type { TeamProfileEditorProps } from "./team-profile-editor";
import { TeamProfilesEditorDialog } from "./team-profiles-editor-dialog";
import {
  TeamProfileVersionHistory,
  TeamProfilesCatalog,
  TeamProfilesEmptyState,
} from "./team-profiles-panel-content";
import { TeamProfilesPanelHeader } from "./team-profiles-panel-header";
import { getErrorMessage, type ProfileDetails } from "./team-profiles-panel-utils";

export type TeamProfilesPanelProps = {
  className?: string;
};

type EditorMode = "new" | "existing" | null;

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
    if (!selectedProfileId) {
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
  }, [selectedProfileId, t]);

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
    // 选中只做「看」；进入编辑是用户显式的第二步（openEditor）。
    setEditorMode(null);
    setError(null);
    setStatusMessage(null);
  }

  function openEditor() {
    if (!details) return;
    clearVersionInspection();
    setError(null);
    setStatusMessage(null);
    setEditorMode("existing");
  }

  function closeEditor() {
    setEditorMode(null);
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

  function applyProfileResponse(
    response: {
      profile: RuntimeTeamProfile;
      version: RuntimeTeamProfileVersion;
    },
    options?: { closeEditor?: boolean },
  ) {
    clearVersionInspection();
    setSelectedProfileId(response.profile.id);
    setEditorMode(options?.closeEditor ? null : "existing");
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
      applyProfileResponse(response, { closeEditor: editorMode === "new" });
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
      <TeamProfilesPanelHeader
        isBusy={isBusy}
        isRefreshing={isRefreshing}
        onCreate={startNewProfile}
        onRefresh={() => void refreshCatalog()}
      />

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
          ) : details ? (
            <TeamProfileDetailSummary
              canEdit={!isBusy}
              details={details}
              isBusy={isBusy}
              translate={(key) => String(t(key as never))}
              onEdit={openEditor}
            />
          ) : (
            <TeamProfilesEmptyState />
          )}
        </div>
      </div>

      {details && !isLoadingDetails ? (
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

      {editorProps ? (
        <TeamProfilesEditorDialog
          editorProps={editorProps}
          isNew={editorMode === "new"}
          profileKey={details?.profile.id ?? selectedProfileId ?? "profile"}
          onClose={closeEditor}
        />
      ) : null}
    </section>
  );
}
