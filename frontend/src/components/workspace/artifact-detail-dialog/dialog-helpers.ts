// 由 components/workspace/artifact-detail-dialog.tsx 机械拆分而来（P0-2），仅搬迁不改语义。

import { type Artifact } from "@/data/mock";
import { type TFunction } from "i18next";
import {
  classifyArtifactCategory,
  formatArtifactCategory,
} from "@/lib/workspace-artifacts";

import type {
  ArtifactDetailView,
  ArtifactMetadataLabel,
  ArtifactMetaItem,
} from "./types";

export function translateArtifactMetadataLabel(
  t: TFunction<"workspace">,
  labelKey: ArtifactMetadataLabel,
): string {
  switch (labelKey) {
    case "category":
      return t("panels.artifacts.detail.metadata.category");
    case "path":
      return t("panels.artifacts.detail.metadata.path");
    case "language":
      return t("panels.artifacts.detail.metadata.language");
    case "format":
      return t("panels.artifacts.detail.metadata.format");
    case "readingMode":
      return t("panels.artifacts.detail.metadata.readingMode");
    case "lines":
      return t("panels.artifacts.detail.metadata.lines");
    case "byteCount":
      return t("panels.artifacts.detail.metadata.byteCount");
    case "revisedPrompt":
      return t("panels.artifacts.detail.metadata.revisedPrompt");
    case "mimeType":
      return t("panels.artifacts.detail.metadata.mimeType");
    case "sha256":
      return t("panels.artifacts.detail.metadata.sha256");
  }
}

export function buildMetaItems(
  artifact: Artifact,
  view: ArtifactDetailView,
): ArtifactMetaItem[] {
  const lines = artifact.kind === "image" ? null : artifact.content.split(/\r?\n/).length;
  const category = classifyArtifactCategory(artifact);
  const readingMode =
    artifact.kind === "image"
      ? "Image"
      : view === "preview"
        ? "Preview"
        : "Source";

  return [
    { labelKey: "category", value: formatArtifactCategory(category) },
    { labelKey: "path", value: artifact.path },
    { labelKey: "language", value: artifact.language ?? "—" },
    { labelKey: "format", value: artifact.kind },
    { labelKey: "readingMode", value: readingMode },
    {
      labelKey: artifact.kind === "image" ? "byteCount" : "lines",
      value:
        artifact.kind === "image"
          ? artifact.byteCount != null
            ? formatBytes(artifact.byteCount)
            : "—"
          : `${lines}`,
    },
  ];
}

export function formatBytes(value: number) {
  if (!Number.isFinite(value) || value < 0) {
    return "—";
  }
  if (value < 1024) {
    return `${value} B`;
  }
  const units = ["KB", "MB", "GB", "TB"];
  let current = value / 1024;
  let unitIndex = 0;
  while (current >= 1024 && unitIndex < units.length - 1) {
    current /= 1024;
    unitIndex++;
  }
  return `${current.toFixed(current >= 10 ? 0 : 1)} ${units[unitIndex]}`;
}
