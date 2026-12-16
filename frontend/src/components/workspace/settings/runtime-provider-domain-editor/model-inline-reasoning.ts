/**
 * 内联思考识别（inline_reasoning）配置的纯函数工具。
 *
 * 单独成文件，供模型能力草稿、摘要与单元测试共享，避免继续膨胀
 * `model-capability-draft.ts`。
 */

import type { ProviderModelDraft } from "./model-capability-draft";

export type ProviderInlineReasoningDraftFields = Pick<
  ProviderModelDraft,
  | "inlineReasoningMode"
  | "inlineReasoningTagsText"
  | "inlineReasoningAnswerTagsText"
  | "inlineReasoningUnclosedPolicy"
>;

function readText(value: unknown): string {
  return typeof value === "string" ? value.trim() : "";
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function normalizeInlineReasoningMode(value: unknown): string {
  const mode = readText(value).toLowerCase();
  return mode === "auto" || mode === "tags" ? mode : "";
}

export function normalizeInlineReasoningUnclosedPolicy(
  value: unknown,
): string {
  const policy = readText(value).toLowerCase();
  return policy === "keep" || policy === "tool_calls" || policy === "always"
    ? policy
    : "";
}

export function normalizeInlineReasoningTagName(value: unknown): string {
  return readText(value)
    .replace(/^<\/?/, "")
    .replace(/>$/, "")
    .trim()
    .toLowerCase()
    .replace(/\s+/g, " ");
}

export function normalizeInlineReasoningTagValues(value: unknown): string[] {
  if (!Array.isArray(value)) {
    return [];
  }
  const result: string[] = [];
  for (const raw of value) {
    const tag = normalizeInlineReasoningTagName(raw);
    if (tag && !result.includes(tag)) {
      result.push(tag);
    }
  }
  return result;
}

/**
 * 内联思考标签按逗号/换行分隔（不能按空白切分，因为标签名本身可包含空格，
 * 例如 `final answer`）。
 */
export function parseInlineReasoningTagsText(text: string): string[] {
  const result: string[] = [];
  for (const part of String(text ?? "").split(/[,，\r\n]+/)) {
    const tag = normalizeInlineReasoningTagName(part);
    if (tag && !result.includes(tag)) {
      result.push(tag);
    }
  }
  return result;
}

export function formatInlineReasoningTagsText(value: unknown): string {
  return normalizeInlineReasoningTagValues(value).join(", ");
}

export function emptyInlineReasoningDraftFields(): ProviderInlineReasoningDraftFields {
  return {
    inlineReasoningMode: "",
    inlineReasoningTagsText: "",
    inlineReasoningAnswerTagsText: "",
    inlineReasoningUnclosedPolicy: "",
  };
}

export function readInlineReasoningDraftFields(
  inline: unknown,
): ProviderInlineReasoningDraftFields {
  if (!isRecord(inline)) {
    return emptyInlineReasoningDraftFields();
  }
  return {
    inlineReasoningMode: normalizeInlineReasoningMode(inline.mode),
    inlineReasoningTagsText: formatInlineReasoningTagsText(inline.tags),
    inlineReasoningAnswerTagsText: formatInlineReasoningTagsText(
      inline.answer_tags,
    ),
    inlineReasoningUnclosedPolicy: normalizeInlineReasoningUnclosedPolicy(
      inline.unclosed_policy,
    ),
  };
}

export function mergeInlineReasoningDraftFields(
  base: ProviderInlineReasoningDraftFields,
  incoming: ProviderInlineReasoningDraftFields,
): ProviderInlineReasoningDraftFields {
  return {
    inlineReasoningMode:
      normalizeInlineReasoningMode(incoming.inlineReasoningMode) ||
      base.inlineReasoningMode,
    inlineReasoningTagsText:
      incoming.inlineReasoningTagsText.trim() !== ""
        ? incoming.inlineReasoningTagsText
        : base.inlineReasoningTagsText,
    inlineReasoningAnswerTagsText:
      incoming.inlineReasoningAnswerTagsText.trim() !== ""
        ? incoming.inlineReasoningAnswerTagsText
        : base.inlineReasoningAnswerTagsText,
    inlineReasoningUnclosedPolicy:
      normalizeInlineReasoningUnclosedPolicy(
        incoming.inlineReasoningUnclosedPolicy,
      ) || base.inlineReasoningUnclosedPolicy,
  };
}

/**
 * 仅配置标签模式下，如果两个标签列表都为空，后端会把它当作无效果配置；
 * 这里同步收敛为空串（关闭），避免出现「选了 tags 但保存后消失」。
 */
export function effectiveInlineReasoningMode(
  draft: ProviderInlineReasoningDraftFields,
): string {
  const mode = normalizeInlineReasoningMode(draft.inlineReasoningMode);
  if (mode === "tags") {
    const hasTags =
      parseInlineReasoningTagsText(draft.inlineReasoningTagsText).length > 0 ||
      parseInlineReasoningTagsText(draft.inlineReasoningAnswerTagsText).length >
        0;
    return hasTags ? mode : "";
  }
  return mode;
}

export function buildInlineReasoningSpec(
  draft: ProviderInlineReasoningDraftFields,
): Record<string, unknown> | null {
  const mode = effectiveInlineReasoningMode(draft);
  if (!mode) {
    return null;
  }
  const spec: Record<string, unknown> = { mode };
  const tags = parseInlineReasoningTagsText(draft.inlineReasoningTagsText);
  if (tags.length > 0) {
    spec.tags = tags;
  }
  const answerTags = parseInlineReasoningTagsText(
    draft.inlineReasoningAnswerTagsText,
  );
  if (answerTags.length > 0) {
    spec.answer_tags = answerTags;
  }
  const unclosedPolicy = normalizeInlineReasoningUnclosedPolicy(
    draft.inlineReasoningUnclosedPolicy,
  );
  if (unclosedPolicy) {
    spec.unclosed_policy = unclosedPolicy;
  }
  return spec;
}
