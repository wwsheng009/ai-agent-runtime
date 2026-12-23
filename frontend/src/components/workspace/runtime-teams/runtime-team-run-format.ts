// Run 视图共享的展示格式化：标识截断、事件类型与事件负载摘要。

import { type RuntimeTeamRunEventRecord } from "@/lib/runtime-api";

export function truncateIdentifier(value: string | undefined, length = 14) {
  if (!value) {
    return "";
  }
  if (value.length <= length) {
    return value;
  }
  return `${value.slice(0, length)}...`;
}

export function prettyEventType(value: string) {
  return value.replaceAll(".", " / ");
}

export function describeEventPayload(event: RuntimeTeamRunEventRecord) {
  const payload = event.payload ?? {};
  const stringKeys = [
    "summary",
    "title",
    "task_id",
    "worker_id",
    "assignee",
    "from_agent",
    "to_agent",
    "message_id",
    "workspace_id",
  ] as const;

  for (const key of stringKeys) {
    const raw = payload[key];
    if (typeof raw === "string" && raw.trim()) {
      return `${key}: ${raw.trim()}`;
    }
  }

  if (typeof payload.count === "number") {
    return `count: ${payload.count}`;
  }

  const keys = Object.keys(payload);
  if (keys.length === 0) {
    return "no payload";
  }

  return keys.slice(0, 3).join(", ");
}
