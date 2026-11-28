// P3：自动化任务表单的本地校验与错误码到字段的映射（纯函数，无 React 依赖）。

import type {
  CreateFormState,
  ScheduleFormErrors,
  ScheduleFormField,
} from "./form-state-types";

const CLOCK_TIME_PATTERN = /^(?:[01]\d|2[0-3]):[0-5]\d(?::[0-5]\d)?$/;
/** 形如 25:99 / 09:70 的「格式像时间但数值越界」，需与格式错误区分提示。 */
const CLOCK_SHAPE_PATTERN = /^\d{1,2}:\d{1,2}(?::\d{1,2})?$/;

/**
 * 把时间输入规范成后端要求的严格 `HH:MM:SS`。
 *
 * 后端 `parseLocalTime` 只接受零填充的 `HH:MM:SS`，而 `<input type="time">`
 * 在不填秒时返回 `HH:MM`。这里补齐秒并把单位数补零，避免「前端校验通过、
 * 后端 invalid_rule」的错位（P4）。
 *
 * 返回 null 表示无法规范成合法时间（越界或格式不可救）。
 */
export function normalizeClockTime(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const segments = trimmed.split(":");
  if (segments.length < 2 || segments.length > 3) return null;
  if (!segments.every((segment) => /^\d{1,2}$/.test(segment))) return null;
  const [hour, minute, second = "0"] = segments;
  const padded = [hour, minute, second].map((value) => value.padStart(2, "0"));
  const candidate = padded.join(":");
  return CLOCK_TIME_PATTERN.test(candidate) ? candidate : null;
}

/** 返回可直接绑定到输入控件的字段错误码；不负责本地化。 */
export function validateCreateForm(form: CreateFormState): ScheduleFormErrors {
  const errors: ScheduleFormErrors = {};
  if (!form.title.trim()) errors.title = "required";
  if (!form.prompt.trim()) errors.prompt = "required";
  if (form.targetKind === "session" && !form.sessionId.trim()) {
    errors.sessionId = "required";
  }
  if (form.targetKind !== "session" && !form.goal.trim()) {
    errors.goal = "required";
  }
  if (form.targetKind === "workspace" && !form.targetWorkspace.trim()) {
    errors.targetWorkspace = "required";
  }

  // 时间字段分开报错：空值=必填，形状像时间但越界=超出范围，其它=格式错误。
  const clockError = (): "required" | "clockRange" | "clock" | undefined => {
    const trimmed = form.clockTime.trim();
    if (!trimmed) return "required";
    if (normalizeClockTime(trimmed)) return undefined;
    return CLOCK_SHAPE_PATTERN.test(trimmed) ? "clockRange" : "clock";
  };

  switch (form.kind) {
    case "after": {
      const minutes = Number(form.amount);
      if (!Number.isFinite(minutes) || minutes <= 0) errors.amount = "positive";
      break;
    }
    case "every": {
      const minutes = Number(form.amount);
      if (!Number.isFinite(minutes) || minutes < 1) errors.amount = "positive";
      break;
    }
    case "at": {
      const parsed = new Date(form.atTime);
      if (!form.atTime || Number.isNaN(parsed.getTime())) errors.atTime = "required";
      break;
    }
    case "daily": {
      const error = clockError();
      if (error) errors.clockTime = error;
      if (!form.timeZone.trim()) errors.timeZone = "required";
      break;
    }
    case "weekly": {
      const error = clockError();
      if (error) errors.clockTime = error;
      if (!form.timeZone.trim()) errors.timeZone = "required";
      if (form.weekdays.length === 0) errors.weekdays = "required";
      break;
    }
    case "cron":
      if (!form.cron.trim()) errors.cron = "required";
      if (!form.timeZone.trim()) errors.timeZone = "required";
      break;
  }
  return errors;
}

function timingFieldFor(form: CreateFormState): ScheduleFormField {
  switch (form.kind) {
    case "after":
    case "every":
      return "amount";
    case "at":
      return "atTime";
    case "daily":
    case "weekly":
      return "clockTime";
    case "cron":
      return "cron";
  }
}

/** 把后端稳定错误码映射到最可能需要修正的表单字段。 */
export function scheduleErrorFields(
  code: string | undefined,
  form: CreateFormState,
): ScheduleFormErrors {
  switch (code) {
    case "invalid_prompt":
      return { title: "invalid", prompt: "invalid" };
    case "invalid_selector":
      return form.targetKind === "session"
        ? { sessionId: "invalid" }
        : { [timingFieldFor(form)]: "invalid" };
    case "invalid_rule":
      return {
        [timingFieldFor(form)]: "invalid",
        ...(form.targetKind === "workspace" && !form.targetWorkspace.trim()
          ? { targetWorkspace: "required" }
          : {}),
        ...(form.targetKind !== "session" && !form.goal.trim()
          ? { goal: "required" }
          : {}),
      };
    case "invalid_time_zone":
      return { timeZone: "invalid" };
    case "not_future":
      return { atTime: "invalid" };
    case "time_out_of_range":
      return { [timingFieldFor(form)]: "invalid" };
    case "frequency_too_high":
      return { amount: "invalid" };
    case "subagent_session":
      return { sessionId: "invalid" };
    default:
      return {};
  }
}

/** 把本地 datetime-local 值格式化成带当前本地 UTC offset 的 RFC3339。 */
export function localDateTimeToRfc3339(value: string): string | null {
  const parsed = new Date(value);
  if (!value || Number.isNaN(parsed.getTime())) return null;
  const offsetMinutes = -parsed.getTimezoneOffset();
  const sign = offsetMinutes >= 0 ? "+" : "-";
  const absoluteOffset = Math.abs(offsetMinutes);
  const offsetHours = String(Math.floor(absoluteOffset / 60)).padStart(2, "0");
  const offsetRemainder = String(absoluteOffset % 60).padStart(2, "0");
  const parts = [
    parsed.getFullYear(),
    String(parsed.getMonth() + 1).padStart(2, "0"),
    String(parsed.getDate()).padStart(2, "0"),
  ];
  const clock = [
    String(parsed.getHours()).padStart(2, "0"),
    String(parsed.getMinutes()).padStart(2, "0"),
    String(parsed.getSeconds()).padStart(2, "0"),
  ].join(":");
  return `${parts[0]}-${parts[1]}-${parts[2]}T${clock}${sign}${offsetHours}:${offsetRemainder}`;
}