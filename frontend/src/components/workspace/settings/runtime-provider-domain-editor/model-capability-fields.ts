import {
  resolveCompactMode,
  type CompactSessionStrategy,
  type ProviderAutoCompactMode,
  type ProviderAutoCompactRoundMode,
  type ProviderModelCapabilitySpec,
} from "@/types/runtime";

import { isConfigRecord } from "../runtime-provider-config-utils";
import { readInlineReasoningDraftFields } from "./model-inline-reasoning";
import { limits, readPolicy, requirements, type PolicyDraft } from "./session-policy";

export type ProviderModelUserAgentMode = "" | "inherit" | "codex" | "custom";

export type ProviderModelUserAgentValidationError =
  | "invalid_mode"
  | "codex_version_required"
  | "codex_version_invalid"
  | "user_agent_required";

/** 单模型能力草稿：所有字段都允许为空（未声明）。 */
export type ProviderModelDraft = {
  extraFields: Record<string, unknown>;
  /**
   * 空串表示模型原本没有 UA 配置，保存时不创建 model_capabilities.<model>。
   * 显式 inherit 则表示用户主动写入 user_agent_mode: inherit。
   */
  userAgentMode: ProviderModelUserAgentMode;
  userAgent: string;
  codexVersion: string;
  preferWebsockets: boolean | null;
  privacyEnabled: boolean | null;
  reasoningModel: boolean;
  /** 三态：null=未声明（回退启发式）；true=强制回传；false=禁止注入。 */
  replayReasoningContent: boolean | null;
  /** 内联思考识别模式：""=关闭；auto=内置标签+自定义；tags=仅配置标签。 */
  inlineReasoningMode: string;
  inlineReasoningTagsText: string;
  inlineReasoningAnswerTagsText: string;
  inlineReasoningUnclosedPolicy: string;
  inputModalities: string[];
  reasoningEffortsText: string;
  reasoningEffortBudgetsText: string;
  defaultReasoningEffort: string;
  compactReasoningEffort: string;
  maxContextTokensText: string;
  maxTokensText: string;
  autoCompactRatioText: string;
  autoCompactTokenLimitText: string;
  autoCompactRoundLimitText: string;
  policy: PolicyDraft;
  autoCompactRoundMode: ProviderAutoCompactRoundMode;
  autoCompactMode: ProviderAutoCompactMode | "";
  compactSessionStrategy: CompactSessionStrategy | "";
  compactSessionMigrated: boolean;
  autoCompactPrompt: string;
  autoCompactResumePrompt: string;
  supportsRemoteCompact: boolean | null;
  webSearch?: NonNullable<ProviderModelCapabilitySpec["native_tools"]>["web_search"];
  imageGeneration: boolean;
  imagesGenerationsApi: boolean;
};

/** 已建模的能力字段集合；其余 key 视为扩展字段原样保留。 */
const KNOWN_CAPABILITY_KEYS = new Set([
  ...limits,
  "session_requirements",
  "input_modalities",
  "native_tools",
  "reasoning_model",
  "replay_reasoning_content",
  "user_agent_mode",
  "user_agent",
  "codex_version",
  "prefer_websockets",
  "privacy_enabled",
  "inline_reasoning",
  "reasoning_efforts",
  "reasoning_effort_budgets",
  "default_reasoning_effort",
  "max_context_tokens",
  "max_tokens",
  "auto_compact_ratio",
  "auto_compact_token_limit",
  "auto_compact_round_limit",
  "auto_compact_round_mode",
  "auto_compact_mode",
  "compact_session_strategy",
  "compact_session_source",
  "effective_compact_session_strategy",
  "auto_compact_prompt",
  "auto_compact_resume_prompt",
  "supports_remote_compact",
  "compact_reasoning_effort",
]);

/** fetch-models metadata 的展示字段：不是能力声明，不进入 extraFields。 */
const NON_CAPABILITY_KEYS = new Set(["id", "name"]);

export function emptyProviderModelDraft(): ProviderModelDraft {
  return {
    extraFields: {},
    userAgentMode: "",
    userAgent: "",
    codexVersion: "",
    preferWebsockets: null,
    privacyEnabled: null,
    reasoningModel: false,
    replayReasoningContent: null,
    inlineReasoningMode: "",
    inlineReasoningTagsText: "",
    inlineReasoningAnswerTagsText: "",
    inlineReasoningUnclosedPolicy: "",
    inputModalities: [],
    reasoningEffortsText: "",
    reasoningEffortBudgetsText: "",
    defaultReasoningEffort: "",
    compactReasoningEffort: "",
    maxContextTokensText: "",
    maxTokensText: "",
    autoCompactRatioText: "",
    autoCompactTokenLimitText: "",
    autoCompactRoundLimitText: "",
    policy: {},
    autoCompactRoundMode: "",
    autoCompactMode: "",
    compactSessionStrategy: "",
    compactSessionMigrated: false,
    autoCompactPrompt: "",
    autoCompactResumePrompt: "",
    supportsRemoteCompact: null,
    imageGeneration: false,
    imagesGenerationsApi: false,
  };
}

/** 去空 + 去重（保序）的模型 ID 列表。 */
export function normalizeProviderModelIDs(
  models: unknown,
): string[] {
  const result: string[] = [];
  if (!Array.isArray(models)) {
    return result;
  }
  for (const raw of models) {
    const id = String(raw ?? "").trim();
    if (id && !result.includes(id)) {
      result.push(id);
    }
  }
  return result;
}

/** 手动添加模型时的输入切分：空白 / 半角逗号 / 全角逗号都算分隔符。 */
export function splitProviderModelIDInput(text: string): string[] {
  return normalizeProviderModelIDs(text.split(/[\s,，]+/));
}

/** 支持模型文本（换行 / 逗号 / 空白混合）→ 模型 ID 列表。 */
export function parseProviderModelIDsText(text: string): string[] {
  return normalizeProviderModelIDs(text.split(/[\s,，]+/));
}

/** 列表 → 文本域内容（每行一个）。 */
export function formatProviderModelIDsText(models: string[]): string {
  return normalizeProviderModelIDs(models).join("\n");
}

/** reasoning 档位列表文本（逗号 / 空白分隔）→ 去重保序数组。 */
export function parseReasoningEffortsText(text: string): string[] {
  return normalizeProviderModelIDs(text.split(/[,，\s]+/));
}

/** 档位预算文本（每行 `effort: budget`）→ 正数 map；非法行忽略。 */
export function parseReasoningEffortBudgetsText(text: string): Record<string, number> {
  const budgets: Record<string, number> = {};
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) {
      continue;
    }
    const index = line.lastIndexOf(":");
    if (index <= 0) {
      continue;
    }
    const effort = line.slice(0, index).trim();
    const value = Number.parseInt(line.slice(index + 1).trim(), 10);
    if (effort && Number.isFinite(value) && value > 0) {
      budgets[effort] = value;
    }
  }
  return budgets;
}

/** 档位预算 map → 文本（按 key 排序，保证稳定 diff）。 */
export function formatReasoningEffortBudgetsText(
  budgets: Record<string, number> | null | undefined,
): string {
  return Object.keys(budgets ?? {})
    .sort()
    .flatMap((effort) => {
      const value = Number(budgets?.[effort]);
      return Number.isFinite(value) ? [`${effort}: ${value}`] : [];
    })
    .join("\n");
}

/** 正整数字符串：非正数 / 非有限值 → 空串（未声明）。 */
function positiveIntText(value: unknown): string {
  const number = Number(value);
  if (!Number.isFinite(number) || number <= 0) {
    return "";
  }
  return String(Math.floor(number));
}

/** 正浮点字符串：非正数 / 非有限值 → 空串（未声明）。 */
function positiveNumberText(value: unknown): string {
  const number = Number(value);
  if (!Number.isFinite(number) || number <= 0) {
    return "";
  }
  return String(number);
}

function readText(value: unknown): string {
  return typeof value === "string" ? value.trim() : "";
}

/** 空输入和 0 都关闭计数触发；不将小数截断为更早的压缩阈值。 */
export function parseAutoCompactRoundLimit(text: string): number | null {
  const limit = Number(text);
  return Number.isSafeInteger(limit) && limit >= 0 ? limit : null;
}

/** Codex CLI 版本的严格 semver 子集，和运行时 user-agent 契约保持一致。 */
export const CODEX_VERSION_PATTERN =
  /^\d+\.\d+\.\d+(?:-[A-Za-z0-9.-]+)?(?:\+[A-Za-z0-9.-]+)?$/;

const CODEX_USER_AGENT_VERSION_PATTERN = new RegExp(
  `^codex_cli_rs\\/(${CODEX_VERSION_PATTERN.source.slice(1, -1)})(?:\\s|\\(|$)`,
);

/**
 * 从旧的完整 `codex_cli_rs/<version> (...)` UA 中提取版本。
 * 仅由用户从「自定义 UA」手动切换到 Codex 模式时调用；解析旧配置时绝不
 * 自动转换模式。
 */
export function extractCodexVersionFromUserAgent(userAgent: string): string {
  return userAgent.trim().match(CODEX_USER_AGENT_VERSION_PATTERN)?.[1] ?? "";
}

/** 草稿显示模式：空草稿默认继承，但不把默认继承写入配置。 */
export function effectiveProviderModelUserAgentMode(
  draft: ProviderModelDraft,
): Exclude<ProviderModelUserAgentMode, ""> {
  if (
    draft.userAgentMode === "inherit" ||
    draft.userAgentMode === "codex" ||
    draft.userAgentMode === "custom"
  ) {
    return draft.userAgentMode;
  }
  // 兼容调用方手工构造旧草稿：有 userAgent 时仍按自定义处理，但不从
  // 纯 codexVersion 推断 Codex 模式。
  return draft.userAgent.trim() ? "custom" : "inherit";
}

/** UA 模式校验错误码；空草稿 / 显式 inherit 均可保存。 */
export function validateProviderModelUserAgent(
  draft: ProviderModelDraft,
): ProviderModelUserAgentValidationError | null {
  const rawMode = draft.userAgentMode;
  if (
    rawMode !== undefined &&
    rawMode !== "" &&
    rawMode !== "inherit" &&
    rawMode !== "codex" &&
    rawMode !== "custom"
  ) {
    return "invalid_mode";
  }
  const mode = effectiveProviderModelUserAgentMode(draft);
  if (mode === "codex") {
    const version = draft.codexVersion.trim();
    if (!version) {
      return "codex_version_required";
    }
    if (!CODEX_VERSION_PATTERN.test(version)) {
      return "codex_version_invalid";
    }
  }
  if (mode === "custom" && !draft.userAgent.trim()) {
    return "user_agent_required";
  }
  return null;
}

/**
 * 能力字段对象（config 里的 spec / fetch-models metadata / auto-import 返回的
 * `model_capabilities.<model>`）→ 草稿。未识别字段收进 `extraFields`。
 */
export function providerModelDraftFromCapabilityFields(
  fields: Record<string, unknown> | null | undefined,
): ProviderModelDraft {
  const draft = emptyProviderModelDraft();
  if (!isConfigRecord(fields)) {
    return draft;
  }

  draft.reasoningModel = fields.reasoning_model === true;
  const rawUserAgentMode = fields.user_agent_mode;
  const hasUserAgentMode =
    rawUserAgentMode === "inherit" ||
    rawUserAgentMode === "codex" ||
    rawUserAgentMode === "custom";
  const hasLegacyUserAgent = Object.prototype.hasOwnProperty.call(
    fields,
    "user_agent",
  );
  if (hasUserAgentMode) {
    draft.userAgentMode = rawUserAgentMode;
  } else if (hasLegacyUserAgent) {
    // 只有 user_agent 的旧配置一律视为自定义；即便它恰好是完整
    // codex_cli_rs/... 或纯版本号，也不能在读取时自动改写。
    draft.userAgentMode = "custom";
  }
  if (draft.userAgentMode === "custom") {
    draft.userAgent = readText(fields.user_agent);
  } else if (draft.userAgentMode === "codex") {
    draft.codexVersion = readText(fields.codex_version);
  }
  const preferWebsockets = fields.prefer_websockets;
  draft.privacyEnabled = typeof fields.privacy_enabled === "boolean" ? fields.privacy_enabled : null;
  draft.preferWebsockets =
    preferWebsockets === true || preferWebsockets === false
      ? preferWebsockets
      : null;
  const replay = fields.replay_reasoning_content;
  draft.replayReasoningContent =
    replay === true || replay === false ? replay : null;
  Object.assign(draft, readInlineReasoningDraftFields(fields.inline_reasoning));
  draft.inputModalities = normalizeProviderModelIDs(fields.input_modalities);
  draft.reasoningEffortsText = normalizeProviderModelIDs(
    fields.reasoning_efforts,
  ).join(", ");
  draft.reasoningEffortBudgetsText = formatReasoningEffortBudgetsText(
    isConfigRecord(fields.reasoning_effort_budgets)
      ? (fields.reasoning_effort_budgets as Record<string, number>)
      : null,
  );
  draft.defaultReasoningEffort = readText(fields.default_reasoning_effort);
  draft.compactReasoningEffort = readText(fields.compact_reasoning_effort);
  draft.maxContextTokensText = positiveIntText(fields.max_context_tokens);
  draft.maxTokensText = positiveIntText(fields.max_tokens);
  draft.autoCompactRatioText = positiveNumberText(fields.auto_compact_ratio);
  draft.autoCompactTokenLimitText = positiveIntText(
    fields.auto_compact_token_limit,
  );
  draft.autoCompactRoundLimitText = positiveIntText(fields.auto_compact_round_limit);
  draft.policy = readPolicy(fields);
  if (isConfigRecord(fields.session_requirements)) {
    const extra = { ...fields.session_requirements };
    for (const key of requirements) delete extra[key];
    if (Object.keys(extra).length) draft.extraFields.session_requirements = extra;
  }
  const roundMode = readText(fields.auto_compact_round_mode).toLowerCase();
  draft.autoCompactRoundMode = roundMode === "turn" || roundMode === "request" ? roundMode : "";
  draft.autoCompactMode = resolveCompactMode(fields.auto_compact_mode);
  const strategy = readText(fields.compact_session_strategy).toLowerCase();
  draft.compactSessionStrategy = strategy === "codex" || strategy === "new_session" ? strategy : "";
  draft.compactSessionMigrated = fields.compact_session_source === "legacy_custom";
  draft.autoCompactPrompt = typeof fields.auto_compact_prompt === "string" ? fields.auto_compact_prompt : "";
  draft.autoCompactResumePrompt = typeof fields.auto_compact_resume_prompt === "string" ? fields.auto_compact_resume_prompt : "";
  draft.supportsRemoteCompact = typeof fields.supports_remote_compact === "boolean"
    ? fields.supports_remote_compact : null;

  const nativeTools = isConfigRecord(fields.native_tools)
    ? fields.native_tools
    : {};
  draft.imageGeneration = nativeTools.image_generation === true;
  draft.imagesGenerationsApi = nativeTools.images_generations_api === true;
  if (isConfigRecord(nativeTools.web_search)) {
    draft.webSearch = { ...nativeTools.web_search };
  }

  for (const [key, value] of Object.entries(fields)) {
    if (!KNOWN_CAPABILITY_KEYS.has(key) && !NON_CAPABILITY_KEYS.has(key)) {
      draft.extraFields[key] = value;
    }
  }
  return draft;
}

/** `providers.items.<name>.model_capabilities` 原始值 → 模型 ID → 草稿。 */
export function providerModelDraftsFromRecord(
  value: unknown,
  migrateLegacy = false,
): Record<string, ProviderModelDraft> {
  if (!isConfigRecord(value)) {
    return {};
  }
  const drafts: Record<string, ProviderModelDraft> = {};
  for (const [rawModel, fields] of Object.entries(value)) {
    const model = rawModel.trim();
    if (model && isConfigRecord(fields)) {
      drafts[model] = providerModelDraftFromCapabilityFields(fields);
    }
  }
  if (migrateLegacy && !drafts["*"]?.compactSessionStrategy) {
    for (const draft of Object.values(drafts)) {
      if (draft.autoCompactMode === "custom" && !draft.compactSessionStrategy) {
        draft.compactSessionStrategy = "new_session";
        draft.compactSessionMigrated = true;
      }
    }
  }
  return drafts;
}
