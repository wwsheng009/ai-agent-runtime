export function readString(
  payload: Record<string, unknown> | undefined,
  ...keys: string[]
): string {
  if (!payload) {
    return "";
  }
  for (const key of keys) {
    const value = payload[key];
    if (typeof value === "string" && value.trim()) {
      return value.trim();
    }
    if (typeof value === "number" && Number.isFinite(value)) {
      return String(value);
    }
  }
  return "";
}

/** 计数字段：只接受非负有限数；缺失 / 非法回退 0（不伪造义务数）。 */
export function readCount(
  payload: Record<string, unknown> | undefined,
  ...keys: string[]
): number {
  if (!payload) {
    return 0;
  }
  for (const key of keys) {
    const value = payload[key];
    if (typeof value === "number" && Number.isFinite(value) && value > 0) {
      return Math.floor(value);
    }
  }
  return 0;
}

/** 布尔字段：只接受真布尔；缺失 / 非法回退 false（不把未知当终态）。 */
export function readBoolean(
  payload: Record<string, unknown> | undefined,
  ...keys: string[]
): boolean {
  if (!payload) {
    return false;
  }
  for (const key of keys) {
    const value = payload[key];
    if (typeof value === "boolean") {
      return value;
    }
  }
  return false;
}

/** 可选布尔字段：缺失 / 非法保持 undefined，避免把旧后端伪造成确定状态。 */
export function readOptionalBoolean(
  payload: Record<string, unknown> | undefined,
  ...keys: string[]
): boolean | undefined {
  if (!payload) {
    return undefined;
  }
  for (const key of keys) {
    const value = payload[key];
    if (typeof value === "boolean") {
      return value;
    }
  }
  return undefined;
}

/** 可选计数：0 是有效值，因此不能复用 readCount 的“缺失 = 0”口径。 */
export function readOptionalCount(
  payload: Record<string, unknown> | undefined,
  ...keys: string[]
): number | undefined {
  if (!payload) {
    return undefined;
  }
  for (const key of keys) {
    const value = payload[key];
    if (typeof value === "number" && Number.isFinite(value) && value >= 0) {
      return Math.floor(value);
    }
  }
  return undefined;
}

/** 字符串数组字段：逐项 trim、剔除空项；缺失 / 非法回退空数组。 */
export function readStringArray(
  payload: Record<string, unknown> | undefined,
  ...keys: string[]
): string[] {
  if (!payload) {
    return [];
  }
  for (const key of keys) {
    const value = payload[key];
    if (Array.isArray(value)) {
      return value
        .map((item) => (typeof item === "string" ? item.trim() : ""))
        .filter((item) => item !== "");
    }
  }
  return [];
}
