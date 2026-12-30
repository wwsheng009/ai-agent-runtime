// 由 components/workspace/workspace-shell.tsx 机械拆分而来（P0-2），仅搬迁不改语义。

import { type Dispatch, type SetStateAction, Suspense, useContext } from "react";
import { type TFunction } from "i18next";

import { MessageBacktrackDialog } from "@/components/workspace/message-backtrack-dialog";
import { SettingsRouteContext } from "@/lib/workspace-route";

import {
  ArtifactDetailDialog,
  ArtifactDialogFallback,
  SettingsDialog,
  SettingsDialogFallback,
} from "./lazy-surfaces";
import { type WorkspaceShellProps } from "./types";

type WorkspaceOverlaysSectionProps = Pick<
  WorkspaceShellProps,
  | "backtrackDialog"
  | "modelOptions"
  | "onBacktrackEditPromptChange"
  | "onBacktrackModeChange"
  | "onBacktrackPrefillChange"
  | "onCloseBacktrackDialog"
  | "onConfirmBacktrack"
  | "onModelChange"
  | "onProviderChange"
  | "onResetRuntimeClientIdentity"
  | "providerOptions"
  | "runtimeClient"
  | "runtimeModelsError"
  | "runtimeModelsLoading"
  | "runtimeSessionsSummary"
  | "runtimeRuns"
  | "selectedArtifact"
  | "selectedModel"
  | "selectedProvider"
> & {
  artifactDialogOpen: boolean;
  setArtifactDialogOpen: Dispatch<SetStateAction<boolean>>;
  t: TFunction<"workspace">;
};

export function WorkspaceOverlaysSection({
  backtrackDialog,
  modelOptions,
  onBacktrackEditPromptChange,
  onBacktrackModeChange,
  onBacktrackPrefillChange,
  onCloseBacktrackDialog,
  onConfirmBacktrack,
  onModelChange,
  onProviderChange,
  onResetRuntimeClientIdentity,
  providerOptions,
  runtimeClient,
  runtimeModelsError,
  runtimeModelsLoading,
  runtimeSessionsSummary,
  runtimeRuns,
  selectedArtifact,
  selectedModel,
  selectedProvider,
  artifactDialogOpen,
  setArtifactDialogOpen,
  t,
}: WorkspaceOverlaysSectionProps) {
  const entry = useContext(SettingsRouteContext);
  return (
    <>
      {artifactDialogOpen && selectedArtifact ? (
        <Suspense fallback={<ArtifactDialogFallback message={t("shell.loadingArtifactDetails")} />}>
          <ArtifactDetailDialog
            artifact={selectedArtifact}
            onClose={() => setArtifactDialogOpen(false)}
            open={artifactDialogOpen}
          />
        </Suspense>
      ) : null}
      {entry ? (
        <Suspense fallback={<SettingsDialogFallback message={t("shell.loadingSettingsPanel")} />}>
          <SettingsDialog
            defaultSection={entry.section}
            modelOptions={modelOptions}
            onClose={entry.close}
            onModelChange={onModelChange}
            onProviderChange={onProviderChange}
            providerOptions={providerOptions}
            runtimeModelsError={runtimeModelsError}
            runtimeModelsLoading={runtimeModelsLoading}
            runtimeSessionsSummary={runtimeSessionsSummary}
            runtimeClient={runtimeClient}
            runtimeRuns={runtimeRuns}
            onResetRuntimeClientIdentity={onResetRuntimeClientIdentity}
            selectedModel={selectedModel}
            selectedProvider={selectedProvider}
          />
        </Suspense>
      ) : null}
      {backtrackDialog?.open &&
      onCloseBacktrackDialog &&
      onConfirmBacktrack &&
      onBacktrackEditPromptChange &&
      onBacktrackModeChange &&
      onBacktrackPrefillChange ? (
        <MessageBacktrackDialog
          onApply={onConfirmBacktrack}
          onClose={onCloseBacktrackDialog}
          onEditPromptChange={onBacktrackEditPromptChange}
          onModeChange={onBacktrackModeChange}
          onPrefillChange={onBacktrackPrefillChange}
          state={backtrackDialog}
        />
      ) : null}
    </>
  );
}
