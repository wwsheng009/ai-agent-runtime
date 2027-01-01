/**
 * Provider 单模型能力草稿（`model_capabilities.<model>` 的编辑态）。
 *
 * 参照 aicli micro web client 的模型编辑器：模型列表的每一项都可以打开
 * 详情面板做深度配置，草稿与 config.yaml 的 `ModelCapabilitySpec` 字段一一对应。
 *
 * 设计口径：
 *   * 数值输入在草稿里保持字符串：空串 = 未声明；序列化时只写正数；
 *   * 布尔字段只有 true 会被写入配置（false 与空数组一样表示「移除该字段」）；
 *   * `replay_reasoning_content` 是三态：null = 未声明（回退内置启发式）；
 *   * 未识别的能力字段保留在 `extraFields`，保存时合并回去，避免丢手写字段；
 *   * 与 fetch-models / auto-import 的合并统一为「非空覆盖」：只写响应真正
 *     提供的（非空）字段，空值不抹平已有声明。
 */

import { concreteModelID } from "@/lib/runtime-model-id";
import type { ProviderModelCapabilitySpec, ProviderModelMetadata } from "@/types/runtime";

import { isConfigRecord } from "../runtime-provider-config-utils";
import {
  buildInlineReasoningSpec,
  effectiveInlineReasoningMode,
  mergeInlineReasoningDraftFields,
} from "./model-inline-reasoning";
import {
  effectiveProviderModelUserAgentMode,
  emptyProviderModelDraft,
  normalizeProviderModelIDs,
  parseAutoCompactRoundLimit,
  parseReasoningEffortBudgetsText,
  parseReasoningEffortsText,
  providerModelDraftFromCapabilityFields,
  type ProviderModelDraft,
} from "./model-capability-fields";
import { serializePolicy } from "./session-policy";

export * from "./model-capability-fields";

function mergeDraftText(base: string, incoming: string): string {
  return incoming.trim() ? incoming : base;
}

/**
 * 「非空覆盖」合并单个模型草稿：incoming 只覆盖自己有值的字段。
 * 布尔字段只有 true 视为有值（响应里的 false 视为未提供）；三态字段 null 不覆盖。
 */
export function mergeProviderModelDraft(
  base: ProviderModelDraft,
  incoming: ProviderModelDraft,
): ProviderModelDraft {
  const userAgentFields =
    incoming.userAgentMode !== undefined && incoming.userAgentMode !== ""
      ? {
          userAgentMode: incoming.userAgentMode,
          userAgent: incoming.userAgent,
          codexVersion: incoming.codexVersion,
        }
      : {
          userAgentMode: base.userAgentMode,
          userAgent: base.userAgent,
          codexVersion: base.codexVersion,
        };
  return {
    extraFields:
      Object.keys(incoming.extraFields).length > 0
        ? { ...base.extraFields, ...incoming.extraFields }
        : base.extraFields,
    ...userAgentFields,
    preferWebsockets:
      incoming.preferWebsockets !== null
        ? incoming.preferWebsockets
        : base.preferWebsockets,
    privacyEnabled: base.privacyEnabled,
    reasoningModel: base.reasoningModel || incoming.reasoningModel,
    replayReasoningContent:
      incoming.replayReasoningContent !== null
        ? incoming.replayReasoningContent
        : base.replayReasoningContent,
    ...mergeInlineReasoningDraftFields(base, incoming),
    inputModalities:
      incoming.inputModalities.length > 0
        ? [...incoming.inputModalities]
        : base.inputModalities,
    reasoningEffortsText: mergeDraftText(base.reasoningEffortsText, incoming.reasoningEffortsText),
    reasoningEffortBudgetsText: mergeDraftText(base.reasoningEffortBudgetsText, incoming.reasoningEffortBudgetsText),
    defaultReasoningEffort: mergeDraftText(base.defaultReasoningEffort, incoming.defaultReasoningEffort),
    compactReasoningEffort: mergeDraftText(base.compactReasoningEffort, incoming.compactReasoningEffort),
    maxContextTokensText: mergeDraftText(base.maxContextTokensText, incoming.maxContextTokensText),
    maxTokensText: mergeDraftText(base.maxTokensText, incoming.maxTokensText),
    autoCompactRatioText: mergeDraftText(base.autoCompactRatioText, incoming.autoCompactRatioText),
    autoCompactTokenLimitText: mergeDraftText(base.autoCompactTokenLimitText, incoming.autoCompactTokenLimitText),
    autoCompactRoundLimitText: mergeDraftText(
      base.autoCompactRoundLimitText,
      incoming.autoCompactRoundLimitText,
    ),
    policy: base.policy,
    autoCompactRoundMode: incoming.autoCompactRoundMode || base.autoCompactRoundMode,
    autoCompactMode: base.autoCompactMode || incoming.autoCompactMode,
    compactSessionStrategy: base.compactSessionStrategy,
    compactSessionMigrated: base.compactSessionMigrated,
    autoCompactPrompt: base.autoCompactPrompt || incoming.autoCompactPrompt,
    autoCompactResumePrompt: base.autoCompactResumePrompt || incoming.autoCompactResumePrompt,
    supportsRemoteCompact:
      base.supportsRemoteCompact ?? incoming.supportsRemoteCompact,
    webSearch: base.webSearch ?? incoming.webSearch,
    imageGeneration: base.imageGeneration || incoming.imageGeneration,
    imagesGenerationsApi:
      base.imagesGenerationsApi || incoming.imagesGenerationsApi,
  };
}

function draftsEqual(
  left: ProviderModelDraft,
  right: ProviderModelDraft,
): boolean {
  return JSON.stringify(left) === JSON.stringify(right);
}

/**
 * fetch-models 的 `metadata` → 合并进现有模型草稿（逐模型、逐字段非空覆盖）。
 * 无变化时返回 null，调用方跳过草稿写入。
 */
export function mergeProviderModelDraftsWithMetadata(
  current: Record<string, ProviderModelDraft>,
  metadata: Record<string, ProviderModelMetadata> | null | undefined,
): Record<string, ProviderModelDraft> | null {
  return mergeProviderModelDraftsWithEntries(
    current,
    Object.entries(metadata ?? {}).map(([model, fields]) => [
      model,
      fields as Record<string, unknown>,
    ]),
  );
}

/**
 * auto-import 的 `model_capabilities` → 合并进现有模型草稿。
 * 后端返回的是全量结构（零值字段代表未匹配），因此沿用「非空覆盖」。
 */
export function mergeProviderModelDraftsWithCapabilities(
  current: Record<string, ProviderModelDraft>,
  capabilities: Record<string, ProviderModelCapabilitySpec> | null | undefined,
): Record<string, ProviderModelDraft> | null {
  return mergeProviderModelDraftsWithEntries(
    current,
    Object.entries(capabilities ?? {}),
  );
}

function mergeProviderModelDraftsWithEntries(
  current: Record<string, ProviderModelDraft>,
  entries: Array<[string, Record<string, unknown>]>,
): Record<string, ProviderModelDraft> | null {
  let changed = false;
  const next: Record<string, ProviderModelDraft> = { ...current };
  for (const [rawModel, fields] of entries) {
    // Discovery must not change local defaults, even on legacy endpoints.
    const model = concreteModelID(rawModel);
    if (!model || !isConfigRecord(fields)) {
      continue;
    }
    const base = next[model] ?? emptyProviderModelDraft();
    const merged = mergeProviderModelDraft(
      base,
      providerModelDraftFromCapabilityFields(fields),
    );
    if (!draftsEqual(base, merged)) {
      next[model] = merged;
      changed = true;
    }
  }
  return changed ? next : null;
}

/** 草稿是否为空：空草稿不写入配置，避免留下 `model_capabilities: {model: {}}` 噪音。 */
export function providerModelDraftIsEmpty(draft: ProviderModelDraft): boolean {
  if (Object.keys(draft.extraFields).length > 0 || Object.values(draft.policy).some(Boolean)) {
    return false;
  }
  if (
    Boolean(draft.userAgentMode) ||
    draft.userAgent.trim() !== "" ||
    draft.privacyEnabled !== null ||
    draft.preferWebsockets !== null
  ) {
    return false;
  }
  if (
    draft.reasoningModel ||
    draft.supportsRemoteCompact !== null ||
    draft.webSearch ||
    draft.imageGeneration ||
    draft.imagesGenerationsApi
  ) {
    return false;
  }
  if (draft.replayReasoningContent !== null) {
    return false;
  }
  if (effectiveInlineReasoningMode(draft) !== "") {
    return false;
  }
  if (draft.inputModalities.length > 0) {
    return false;
  }
  const texts = [
    draft.reasoningEffortsText,
    draft.reasoningEffortBudgetsText,
    draft.defaultReasoningEffort,
    draft.compactReasoningEffort,
    draft.maxContextTokensText,
    draft.maxTokensText,
    draft.autoCompactRatioText,
    Number(draft.autoCompactTokenLimitText) > 0 ? draft.autoCompactTokenLimitText : "",
    draft.autoCompactRoundMode,
    draft.autoCompactMode,
    draft.compactSessionStrategy,
    draft.autoCompactPrompt,
    draft.autoCompactResumePrompt,
  ];
  return !parseAutoCompactRoundLimit(draft.autoCompactRoundLimitText) &&
    texts.every((text) => text.trim() === "");
}

/**
 * 草稿 → `model_capabilities.<model>` 记录；空草稿返回 null（不写节点）。
 * 只写有值的字段：清空一个字段 = 从配置移除该字段。
 */
export function providerModelDraftToSpec(
  draft: ProviderModelDraft,
): Record<string, unknown> | null {
  if (providerModelDraftIsEmpty(draft)) {
    return null;
  }
  const spec: Record<string, unknown> = {
    ...draft.extraFields, ...serializePolicy(draft.policy, draft.extraFields.session_requirements),
  };
  if (draft.privacyEnabled !== null) {
    spec.privacy_enabled = draft.privacyEnabled;
  }
  // UA 字段是一个原子组：即使旧调用方把已知 UA key 留在 extraFields，
  // 也不能让它们跨模式串入最终配置。
  delete spec.user_agent_mode;
  delete spec.user_agent;
  delete spec.codex_version;
  const userAgentMode = effectiveProviderModelUserAgentMode(draft);
  if (draft.userAgentMode === "inherit") {
    spec.user_agent_mode = "inherit";
  } else if (userAgentMode === "codex") {
    spec.user_agent_mode = "codex";
    spec.codex_version = draft.codexVersion.trim();
  } else if (userAgentMode === "custom") {
    spec.user_agent_mode = "custom";
    spec.user_agent = draft.userAgent.trim();
  }
  if (draft.preferWebsockets !== null) {
    spec.prefer_websockets = draft.preferWebsockets;
  }
  if (draft.reasoningModel) {
    spec.reasoning_model = true;
  }
  if (draft.replayReasoningContent !== null) {
    spec.replay_reasoning_content = draft.replayReasoningContent;
  }
  const inlineReasoning = buildInlineReasoningSpec(draft);
  if (inlineReasoning) {
    spec.inline_reasoning = inlineReasoning;
  }
  const modalities = normalizeProviderModelIDs(draft.inputModalities);
  if (modalities.length > 0) {
    spec.input_modalities = modalities;
  }
  const efforts = parseReasoningEffortsText(draft.reasoningEffortsText);
  if (efforts.length > 0) {
    spec.reasoning_efforts = efforts;
  }
  const budgets = parseReasoningEffortBudgetsText(
    draft.reasoningEffortBudgetsText,
  );
  if (Object.keys(budgets).length > 0) {
    spec.reasoning_effort_budgets = budgets;
  }
  if (draft.defaultReasoningEffort.trim()) {
    spec.default_reasoning_effort = draft.defaultReasoningEffort.trim();
  }
  if (draft.compactReasoningEffort.trim()) {
    spec.compact_reasoning_effort = draft.compactReasoningEffort.trim();
  }
  const maxContext = Number(draft.maxContextTokensText);
  if (Number.isFinite(maxContext) && maxContext > 0) {
    spec.max_context_tokens = Math.floor(maxContext);
  }
  const maxTokens = Number(draft.maxTokensText);
  if (Number.isFinite(maxTokens) && maxTokens > 0) {
    spec.max_tokens = Math.floor(maxTokens);
  }
  const compactRatio = Number(draft.autoCompactRatioText);
  if (Number.isFinite(compactRatio) && compactRatio > 0) {
    spec.auto_compact_ratio = compactRatio;
  }
  const compactLimit = Number(draft.autoCompactTokenLimitText);
  if (Number.isFinite(compactLimit) && compactLimit > 0) {
    spec.auto_compact_token_limit = Math.floor(compactLimit);
  }
  const compactRoundLimit = parseAutoCompactRoundLimit(draft.autoCompactRoundLimitText);
  if (compactRoundLimit) {
    spec.auto_compact_round_limit = compactRoundLimit;
  }
  if (draft.autoCompactRoundMode) {
    spec.auto_compact_round_mode = draft.autoCompactRoundMode;
  }
  if (draft.autoCompactMode) {
    spec.auto_compact_mode = draft.autoCompactMode;
  }
  if (draft.compactSessionStrategy) {
    spec.compact_session_strategy = draft.compactSessionStrategy;
  }
  if (draft.autoCompactPrompt.trim()) {
    spec.auto_compact_prompt = draft.autoCompactPrompt;
  }
  if (draft.autoCompactResumePrompt.trim()) {
    spec.auto_compact_resume_prompt = draft.autoCompactResumePrompt;
  }
  if (draft.supportsRemoteCompact !== null) {
    spec.supports_remote_compact = draft.supportsRemoteCompact;
  }
  const nativeTools: Record<string, unknown> = {};
  if (draft.webSearch) {
    nativeTools.web_search = { ...draft.webSearch };
  }
  if (draft.imageGeneration) {
    nativeTools.image_generation = true;
  }
  if (draft.imagesGenerationsApi) {
    nativeTools.images_generations_api = true;
  }
  if (Object.keys(nativeTools).length > 0) {
    spec.native_tools = nativeTools;
  }
  return spec;
}

/** 全部模型草稿 → `model_capabilities` 记录（跳过空草稿）。 */
export function buildProviderModelCapabilitiesRecord(
  drafts: Record<string, ProviderModelDraft>,
): Record<string, unknown> {
  const record: Record<string, unknown> = {};
  for (const [rawModel, draft] of Object.entries(drafts)) {
    const model = rawModel.trim();
    if (!model) {
      continue;
    }
    const spec = providerModelDraftToSpec(draft);
    if (spec) {
      record[model] = spec;
    }
  }
  return record;
}
