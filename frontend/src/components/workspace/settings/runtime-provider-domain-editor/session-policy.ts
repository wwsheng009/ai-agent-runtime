import type { ProviderModelDraft } from './model-capability-fields';
import { isConfigRecord } from '../runtime-provider-config-utils';

export const limits = ['auto_compact_message_limit', 'auto_compact_assistant_turn_limit',
  'auto_compact_assistant_turn_reserve', 'auto_compact_call_limit', 'auto_compact_call_reserve'] as const;
export const requirements = ['min_user_interactions', 'min_history_assistant_messages',
  'require_system_instruction', 'require_valid_tool_definition', 'min_paired_tool_calls'] as const;
export type PolicyKey = typeof limits[number] | typeof requirements[number];
export type PolicyDraft = Partial<Record<PolicyKey, string>>;
export const invalidCount = (text: string) => !!text && (!/^\d+$/.test(text) || !Number.isSafeInteger(Number(text)));
export const invalidRatio = (text: string) => !!text && (!/^0?\.\d+$/.test(text) || !(Number(text) > 0 && Number(text) < 1));
export const budgetTemplate: PolicyDraft = {
  auto_compact_assistant_turn_limit: '80', auto_compact_assistant_turn_reserve: '5',
  auto_compact_call_limit: '95', auto_compact_call_reserve: '5',
};
export const requirementTemplate: PolicyDraft = {
  min_user_interactions: '2', min_history_assistant_messages: '15', require_system_instruction: 'true',
  require_valid_tool_definition: 'true', min_paired_tool_calls: '1',
};

export function readPolicy(fields: Record<string, unknown>) {
  const draft: PolicyDraft = {};
  const rule = fields.session_requirements;
  for (const key of limits) if (fields[key] != null) draft[key] = String(fields[key]);
  if (isConfigRecord(rule)) {
    for (const key of requirements) if (rule[key] != null) draft[key] = String(rule[key]);
  }
  return draft;
}

export function serializePolicy(policy: PolicyDraft, extraRequirements?: unknown) {
  const spec: Record<string, unknown> = {};
  for (const key of limits) if (policy[key]) spec[key] = Number(policy[key]);
  const rule: Record<string, unknown> = isConfigRecord(extraRequirements) ? { ...extraRequirements } : {};
  for (const key of requirements) {
    const raw = policy[key];
    if (raw) rule[key] = key.startsWith('require_') ? raw === 'true' : Number(raw);
  }
  if (Object.keys(rule).length) spec.session_requirements = rule;
  return spec;
}

// Keep legacy turn cards untouched until a positive request limit needs their
// slot. The independent message setting (including inherited "0") wins first.
export function windowCounts(draft: ProviderModelDraft, wildcard?: ProviderModelDraft) {
  const request = draft.autoCompactRoundMode === 'request';
  const oldLimit = draft.autoCompactRoundLimitText;
  const legacy = request || wildcard?.policy.auto_compact_message_limit ? '' : oldLimit;
  return {
    requests: request ? oldLimit : '',
    legacy,
    messages: draft.policy.auto_compact_message_limit || wildcard?.policy.auto_compact_message_limit || legacy,
  };
}

export function withRequestLimit(draft: ProviderModelDraft, wildcard: ProviderModelDraft | undefined, text: string) {
  if (draft.autoCompactRoundMode === 'request') return { ...draft, autoCompactRoundLimitText: text };
  if (!(Number(text) > 0)) return draft;
  const { legacy } = windowCounts(draft, wildcard);
  return {
    ...draft, autoCompactRoundMode: 'request' as const, autoCompactRoundLimitText: text,
    policy: legacy && !draft.policy.auto_compact_message_limit
      ? { ...draft.policy, auto_compact_message_limit: legacy } : draft.policy,
  };
}

export function sessionPolicyState(draft: ProviderModelDraft, wildcard?: ProviderModelDraft, codex = false) {
  const raw = (key: PolicyKey) => draft.policy[key] || wildcard?.policy[key] || '';
  const value = (key: PolicyKey) => Number(raw(key));
  const strategy = draft.compactSessionStrategy || wildcard?.compactSessionStrategy;
  // Exact cards inherit policy and strategy, not the wildcard's compression mode.
  const mode = draft.autoCompactMode;
  const thresholds = (['assistant_turn', 'call'] as const).map((dimension) => {
    const limit = value(`auto_compact_${dimension}_limit`);
    const reserve = value(`auto_compact_${dimension}_reserve`);
    return { dimension, limit, reserve, start: limit - reserve };
  }).filter((item) => item.limit > 0);
  const minHistory = Math.max(value('min_history_assistant_messages'), value('min_paired_tool_calls') > 0 ? 1 : 0);
  function validate(): 'invalid' | 'protocol' | 'strategy' | 'reserve' | 'impossible' | 'native' | null {
    for (const key of [...limits, ...requirements]) {
      if (!raw(key)) continue;
      if (key.startsWith('require_') ? !['true', 'false'].includes(raw(key)) : invalidCount(raw(key))) return 'invalid';
    }
    if (!codex && (thresholds.length || strategy)) return 'protocol';
    if (thresholds.length && strategy !== 'new_session') return 'strategy';
    if (thresholds.some(({ start }) => start <= 0)) return 'reserve';
    if (thresholds.some(({ start }) => start <= minHistory)) return 'impossible';
    if (strategy === 'new_session' && mode === 'native') return 'native';
    return null;
  }
  const enabledChecks = requirements.filter(key => raw(key) === 'true' || value(key) > 0).length;
  return { thresholds, enabledChecks, error: validate() };
}
