// 后端稳定错误码 → i18n 文案键的显式映射。
//
// 必须白名单化（不能用 `t(`...${code}`)` 动态拼键）：i18n 的 missing-key
// handler 在键缺失时会原样返回 key 文本且忽略 defaultValue，导致用户看到
// `panels.schedule.createErrorCode.request_failed` 这类裸 key。

/** 创建/编辑任务时后端会返回的输入校验错误码。 */
export const scheduleInputErrorKeys: Record<string, string> = {
  invalid_prompt: "panels.schedule.createErrorCode.invalid_prompt",
  invalid_selector: "panels.schedule.createErrorCode.invalid_selector",
  invalid_rule: "panels.schedule.createErrorCode.invalid_rule",
  invalid_time_zone: "panels.schedule.createErrorCode.invalid_time_zone",
  not_future: "panels.schedule.createErrorCode.not_future",
  time_out_of_range: "panels.schedule.createErrorCode.time_out_of_range",
  frequency_too_high: "panels.schedule.createErrorCode.frequency_too_high",
  subagent_session: "panels.schedule.createErrorCode.subagent_session",
  request_timeout: "panels.schedule.createErrorCode.request_timeout",
};