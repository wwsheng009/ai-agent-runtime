/**
 * 模型能力草稿的展示层工具：列表行摘要、token 展示格式化、输入模态词表。
 * 与 `model-capability-draft.ts` 的读写转换分开，便于独立测试与行数门禁。
 */

import {
  effectiveProviderModelUserAgentMode,
  parseAutoCompactRoundLimit,
  parseReasoningEffortsText,
  providerModelDraftIsEmpty,
  type ProviderModelDraft,
} from "./model-capability-draft";
import type { ProviderAutoCompactMode } from "@/types/runtime";
import { sessionPolicyState, windowCounts } from "./session-policy";
import { effectiveInlineReasoningMode } from "./model-inline-reasoning";

/** 列表行摘要（组件据此渲染 chip 文案）。 */
export type ProviderModelDraftSummary = {
  autoCompactRoundLimit: number;
  messageLimit: number;
  autoCompactRoundMode: "turn" | "request";
  autoCompactMode: ProviderAutoCompactMode | "";
  compactSessionStrategy: ProviderModelDraft["compactSessionStrategy"];
  thresholds: ReturnType<typeof sessionPolicyState>["thresholds"];
  autoCompactRatio: number;
  autoCompactTokenLimit: number;
  compactReasoningEffort: string;
  defaultReasoningEffort: string;
  imageGeneration: boolean;
  imagesGenerationsApi: boolean;
  inlineReasoningMode: string;
  inputModalities: string[];
  maxContextTokens: number;
  maxTokens: number;
  reasoningEffortCount: number;
  reasoningModel: boolean;
  replayReasoningContent: boolean | null;
  supportsRemoteCompact: boolean | null;
  privacyEnabled: boolean | null;
  userAgentMode: "inherit" | "codex" | "custom";
};

// The wildcard supplies the whole card only if no exact card would be saved.
export function effectivePolicyCard(draft: ProviderModelDraft, wildcard?: ProviderModelDraft) {
  return wildcard && providerModelDraftIsEmpty(draft) ? wildcard : draft;
}

export function summarizeProviderModelDraft(
  draft: ProviderModelDraft,
  wildcard?: ProviderModelDraft,
): ProviderModelDraftSummary {
  const card = effectivePolicyCard(draft, wildcard);
  return {
    userAgentMode: effectiveProviderModelUserAgentMode(draft),
    reasoningModel: draft.reasoningModel,
    reasoningEffortCount: parseReasoningEffortsText(draft.reasoningEffortsText)
      .length,
    defaultReasoningEffort: draft.defaultReasoningEffort.trim(),
    compactReasoningEffort: draft.compactReasoningEffort.trim(),
    maxContextTokens: Number(draft.maxContextTokensText) || 0,
    maxTokens: Number(draft.maxTokensText) || 0,
    autoCompactRatio: Number(card.autoCompactRatioText) || 0,
    autoCompactTokenLimit: Number(card.autoCompactTokenLimitText) || 0,
    messageLimit: parseAutoCompactRoundLimit(windowCounts(card, wildcard).messages) ?? 0,
    autoCompactRoundLimit: parseAutoCompactRoundLimit(card.autoCompactRoundLimitText) ?? 0,
    autoCompactRoundMode: card.autoCompactRoundMode || "turn",
    autoCompactMode: card.autoCompactMode,
    compactSessionStrategy: card.compactSessionStrategy || wildcard?.compactSessionStrategy || "",
    thresholds: sessionPolicyState(card, wildcard, true).thresholds,
    supportsRemoteCompact: card.supportsRemoteCompact,
    privacyEnabled: draft.privacyEnabled,
    replayReasoningContent: draft.replayReasoningContent,
    inlineReasoningMode: effectiveInlineReasoningMode(draft),
    inputModalities: [...draft.inputModalities],
    imageGeneration: draft.imageGeneration,
    imagesGenerationsApi: draft.imagesGenerationsApi,
  };
}

/** 128000 → "128K"，1048576 → "1M"，其余原样。纯展示，不影响提交值。 */
export function formatTokenCount(value: number): string {
  const number = Number(value) || 0;
  if (number >= 1_000_000) {
    return `${Math.round((number / 1_000_000) * 10) / 10}M`;
  }
  if (number >= 1_000) {
    return `${Math.round((number / 1_000) * 10) / 10}K`;
  }
  return String(number);
}

/** 输入模态词表；honored 标注该值是否真被运行时消费（纯展示提示）。 */
export const PROVIDER_MODALITY_VOCAB = [
  { code: "text", label: "text", honored: true },
  { code: "image", label: "image", honored: true },
  { code: "audio", label: "audio", honored: false },
  { code: "video", label: "video", honored: false },
  { code: "file", label: "file", honored: false },
] as const;

/** 切换模态勾选（保持词表顺序归一化，便于 diff 与断言）。 */
export function toggleProviderModality(
  modalities: string[],
  modality: string,
  checked: boolean,
): string[] {
  const next = new Set(modalities);
  if (checked) {
    next.add(modality);
  } else {
    next.delete(modality);
  }
  const order: string[] = PROVIDER_MODALITY_VOCAB.map((entry) => entry.code);
  return [...next].sort(
    (left, right) =>
      (order.indexOf(left) + 1 || order.length + 1) -
      (order.indexOf(right) + 1 || order.length + 1),
  );
}
