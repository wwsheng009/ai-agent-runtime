import { i18n } from "@/i18n";
import { sessionPolicyState } from "./runtime-provider-domain-editor/session-policy";
import type { ProviderAccountCache } from "@/types/runtime";
import { serializePrivacyRules, type PrivacyDraft } from "./runtime-provider-domain-editor/privacy-draft";

import {
  isConfigRecord,
  normalizeStringArrayInput,
} from "./runtime-provider-config-utils";
import {
  buildProviderModelCapabilitiesRecord,
  parseAutoCompactRoundLimit,
  validateProviderModelUserAgent,
  type ProviderModelDraft,
} from "./runtime-provider-domain-editor/model-capability-draft";
import {
  buildRuntimeProxyRecord,
  hasRuntimeProxyConfig,
  type RuntimeProxyConfigSummary,
} from "./runtime-proxy-domain-utils";

export type ProviderDraftInput = {
  account: ProviderAccountCache | null;
  accountAuthRef: string;
  apiKey: string;
  apiPath: string;
  baseUrl: string;
  defaultModel: string;
  enabled: boolean;
  extraJson: string;
  forwardUrl: string;
  headersJson: string;
  /** 每模型能力草稿（model_capabilities.<model> 的编辑态），保存时按非空字段序列化。 */
  modelCapabilityDrafts: Record<string, ProviderModelDraft>;
  privacy: PrivacyDraft;
  sessionTitle: { enabled: boolean; model: string };
  modelMappingsJson: string;
  name: string;
  protocol: string;
  proxyEnabled: boolean;
  proxyHttp: string;
  proxyHttps: string;
  proxyNoProxy: string;
  setAsDefault: boolean;
  siteType: string;
  siteTypeConfidence: string;
  siteTypeDetectedAt: string;
  siteTypeScores: Record<string, number>;
  /** Ephemeral NewAPI subject user id; request-only / auth-store via refresh. */
  subjectUserId: string;
  supportedModelsText: string;
  supportTypesText: string;
  /** Ephemeral NewAPI system token; never persisted into provider config. */
  systemAccessToken: string;
  timeout: string;
  truncationAdapter: string;
};

export function buildProviderRecordFromDraft(
  draft: ProviderDraftInput,
): { error: string | null; record: Record<string, unknown> | null } {
  const headers = parseJsonRecord(draft.headersJson, "`headers` 必须是 JSON 对象。");
  if (!headers.record) {
    return { error: headers.error, record: null };
  }

  const modelMappings = parseJsonRecord(
    draft.modelMappingsJson,
    "`model_mappings` 必须是 JSON 对象。",
  );
  if (!modelMappings.record) {
    return { error: modelMappings.error, record: null };
  }

  const extraFields = parseJsonRecord(
    draft.extraJson,
    "`扩展字段 JSON` 必须是 JSON 对象。",
  );
  if (!extraFields.record) {
    return { error: extraFields.error, record: null };
  }

  const proxyConfig: RuntimeProxyConfigSummary = {
    enabled: draft.proxyEnabled,
    http: draft.proxyHttp,
    https: draft.proxyHttps,
    noProxy: draft.proxyNoProxy,
  };
  const proxyRecord = hasRuntimeProxyConfig(proxyConfig)
    ? buildRuntimeProxyRecord(proxyConfig)
    : null;

  const siteType = draft.siteType.trim();
  const siteTypeConfidence = draft.siteTypeConfidence.trim();
  const siteTypeDetectedAt = draft.siteTypeDetectedAt.trim();
  const accountAuthRef = draft.accountAuthRef.trim();
  for (const [rawModel, modelDraft] of Object.entries(
    draft.modelCapabilityDrafts,
  )) {
    const model = rawModel.trim();
    const { error } = sessionPolicyState(modelDraft, model === "*" ? undefined : draft.modelCapabilityDrafts["*"],
      draft.protocol.trim().toLowerCase() === "codex");
    if (error) {
      const key = error === "native" ? "compactSessionInvalid" : `policy.${error}` as const;
      return {
        error: `${model}: ${i18n.t(`runtimeConfig:editor.providers.models.editor.fields.${key}`)}`,
        record: null,
      };
    }
    const userAgentError = validateProviderModelUserAgent(modelDraft);
    if (userAgentError) {
      return {
        error: `模型 ${model || rawModel} 的 User-Agent 配置无效（${userAgentError}）。`,
        record: null,
      };
    }
    if (modelDraft.autoCompactMode === "custom" &&
      (!modelDraft.autoCompactPrompt.trim() || !modelDraft.autoCompactResumePrompt.trim())) {
      return {
        error: `${model || rawModel}: ${i18n.t("runtimeConfig:editor.providers.models.editor.fields.autoCompactCustomInvalid")}`,
        record: null,
      };
    }
    if (parseAutoCompactRoundLimit(modelDraft.autoCompactRoundLimitText) === null) {
      return {
        error: `${model || rawModel}: ${i18n.t("runtimeConfig:editor.providers.models.editor.fields.autoCompactRoundLimitInvalid")}`,
        record: null,
      };
    }
  }
  if (draft.privacy.inherit_rules === false) {
    const missing = draft.privacy.rules.findIndex((rule) => rule.enabled !== false && !rule.pattern);
    if (missing >= 0) {
      return {
        error: i18n.t("runtimeConfig:editor.providers.privacy.missing", { number: String(missing + 1) }),
        record: null,
      };
    }
  }
  const modelCapabilities = buildProviderModelCapabilitiesRecord(
    draft.modelCapabilityDrafts,
  );
  const privacy = draft.privacy.inherit_rules === false
    ? { inherit_rules: false, rules: serializePrivacyRules(draft.privacy.rules) }
    : undefined;

  return {
    error: null,
    record: {
      ...extraFields.record,
      ...(draft.protocol.trim().toLowerCase() === "codex" ? { compact_session_version: 1 } : {}),
      enabled: draft.enabled,
      ...(!draft.sessionTitle.enabled || draft.sessionTitle.model.trim()
        ? { session_title: {
            enabled: draft.sessionTitle.enabled,
            ...(draft.sessionTitle.model.trim() ? { model: draft.sessionTitle.model.trim() } : {}),
          } }
        : {}),
      ...(privacy ? { privacy } : {}),
      protocol: draft.protocol.trim(),
      base_url: draft.baseUrl.trim(),
      api_path: draft.apiPath.trim(),
      forward_url: draft.forwardUrl.trim(),
      api_key: draft.apiKey,
      default_model: draft.defaultModel.trim(),
      supported_models: normalizeStringArrayInput(draft.supportedModelsText),
      support_types: normalizeStringArrayInput(draft.supportTypesText),
      ...(draft.timeout.trim()
        ? { timeout: draft.timeout.trim() }
        : {}),
      truncation_adapter: draft.truncationAdapter.trim(),
      headers: headers.record,
      model_mappings: modelMappings.record,
      ...(Object.keys(modelCapabilities).length > 0
        ? { model_capabilities: modelCapabilities }
        : {}),
      ...(proxyRecord ? { proxy: proxyRecord } : {}),
      ...(siteType ? { site_type: siteType } : {}),
      ...(siteTypeConfidence ? { site_type_confidence: siteTypeConfidence } : {}),
      ...(siteTypeDetectedAt ? { site_type_detected_at: siteTypeDetectedAt } : {}),
      ...(Object.keys(draft.siteTypeScores).length > 0
        ? { site_type_scores: draft.siteTypeScores }
        : {}),
      ...(accountAuthRef ? { account_auth_ref: accountAuthRef } : {}),
      ...(draft.account ? { account: draft.account } : {}),
    },
  };
}

export function parseJsonRecord(
  value: string,
  errorMessage: string,
): { error: string | null; record: Record<string, unknown> | null } {
  const trimmed = value.trim();
  if (!trimmed) {
    return { error: null, record: {} };
  }

  try {
    const parsed = JSON.parse(trimmed) as unknown;
    if (!isConfigRecord(parsed)) {
      return { error: errorMessage, record: null };
    }
    return { error: null, record: parsed };
  } catch {
    return { error: errorMessage, record: null };
  }
}
