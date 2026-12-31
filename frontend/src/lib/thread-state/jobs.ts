import type { Thread } from "@/data/mock";
import type { RuntimeJobStatus, SessionHistoryMessage, SessionRuntimeEvent } from "@/types/runtime";
import type { ToolMessageSegment } from "./messages";

// 使用内部 id 而非模型看到的别名。这里只传递生命周期，不从输出/提示词中匹配文本。
export type ToolJobState = {
  id: string;
  status: RuntimeJobStatus;
  exitCode?: number;
  nonZeroExit?: boolean;
};

type Metadata = Record<string, unknown>;

function readJob(meta?: Metadata): ToolJobState | undefined {
  const id = typeof meta?.job_id === "string" ? meta.job_id.trim() : "";
  if (!id || !meta) return;
  const raw = meta.job_status || meta.status;
  // mailbox 使用 canceled，background manager 使用 cancelled。
  const status = raw === "canceled" ? "cancelled" : raw;
  switch (status) {
    case "pending": case "paused": case "running": case "completed": case "failed":
    case "cancelled": case "timed_out": case "interrupted": case "orphaned":
    case "expired": case "abandoned":
      break;
    default:
      return;
  }
  const code = meta.job_exit_code ?? meta.exit_code;
  return {
    id, status,
    ...(typeof code === "number" && Number.isInteger(code) ? { exitCode: code } : {}),
    ...(meta.error_class === "non_zero_exit" ? { nonZeroExit: true } : {}),
  };
}

function rowStatus(job: ToolJobState): ToolMessageSegment["status"] {
  switch (job.status) {
    case "pending": case "paused": return "started";
    case "running": return "running";
    // 进程正常退出不等于命令成功。
    case "completed": return job.nonZeroExit || job.exitCode ? "error" : "finished";
    default: return "error";
  }
}

function mergeJob(current: ToolJobState | undefined, update: ToolJobState) {
  if (!current || current.id !== update.id) return update;
  const state = rowStatus(current);
  if (state === "finished" || state === "error") {
    // 迟到的启动回执不能回退终态；同一终态允许补入退出码。
    // Mailbox 将多个终态归并为 canceled / failed，工具回执或实时事件可补全原因。
    if ((current.status === "cancelled" && (update.status === "interrupted" || update.status === "abandoned")) ||
        (current.status === "failed" && (update.status === "expired" || update.status === "orphaned"))) {
      return { ...current, ...update };
    }
    if (current.status !== update.status) return current;
    if (current.exitCode == null && update.exitCode != null) return { ...current, exitCode: update.exitCode };
    if (update.nonZeroExit && !current.nonZeroExit) return { ...current, nonZeroExit: true };
  }
  if (state === "running" && update.status === "pending") return current;
  return current.status === update.status ? current : update;
}

export function withToolJob(segment: ToolMessageSegment, update?: ToolJobState): ToolMessageSegment {
  if (!update) return segment;
  const job = mergeJob(segment.job, update);
  const status = rowStatus(job);
  return segment.job === job && segment.status === status ? segment : { ...segment, job, status };
}

export function bindToolJob(segment: ToolMessageSegment, meta?: Metadata): ToolMessageSegment {
  // 普通同步 shell 也有 job_id，只有提升到后台的 shell 才继续跟踪。
  if (segment.status !== "finished" || !meta) return segment;
  if (segment.name !== "job_start" && meta.promoted !== true) return segment;
  return withToolJob(segment, readJob(meta));
}

// 一次历史页只扫描一次消息。未匹配的状态短暂保留，已匹配的状态随原行保存，
// 不依赖最新助手消息是否还在 streaming，也不为通知创建消息或工具行。
function projectJobs(thread: Thread, updates: ToolJobState[]): Thread {
  const pending = thread.pendingJobUpdates ?? [];
  if (!updates.length && !pending.length) return thread;
  const jobs = new Map(pending.map((job) => [job.id, job]));
  for (const job of updates) jobs.set(job.id, mergeJob(jobs.get(job.id), job));
  // 同一交互进程可以被多次 job_start 复用，扫描完所有调用后再移除已匹配的更新。
  const matched = new Set<string>();
  let messages = thread.messages;
  for (const [i, message] of thread.messages.entries()) {
    if (message.role !== "assistant") continue;
    let segments = message.segments;
    for (const [j, segment] of message.segments.entries()) {
      if (segment.type !== "tool" || !segment.job) continue;
      const update = jobs.get(segment.job.id);
      if (!update) continue;
      matched.add(update.id);
      const next = withToolJob(segment, update);
      if (next === segment) continue;
      if (segments === message.segments) segments = segments.slice();
      segments[j] = next;
    }
    if (segments !== message.segments) {
      if (messages === thread.messages) messages = messages.slice();
      messages[i] = { ...message, segments };
    }
  }
  for (const id of matched) jobs.delete(id);
  if (jobs.size === pending.length && pending.every((job) => jobs.get(job.id) === job)) {
    return messages === thread.messages ? thread : { ...thread, messages };
  }
  return { ...thread, messages, pendingJobUpdates: [...jobs.values()].slice(-100) };
}

export function applyToolJobReceipt(thread: Thread, name: string, meta?: Metadata) {
  if (!meta?.job_id) return thread;
  if (name === "job_output" || name === "job_input") {
    const job = readJob(meta);
    return job ? projectJobs(thread, [job]) : thread;
  }
  return name === "job_start" || meta.promoted === true ? projectJobs(thread, []) : thread;
}

export function applyJobEvent(thread: Thread, event: SessionRuntimeEvent) {
  // job_output 是高频 stdout 事件，不是 job_output 工具回执。
  if (event.type === "job_output" ||
      (!event.type.startsWith("job_") && event.type !== "parent.turn.waiting")) return thread;
  const job = readJob(event.payload);
  return job ? projectJobs(thread, [job]) : thread;
}

function isJobNotice(item: SessionHistoryMessage) {
  return item?.role === "developer" && item.metadata?.instruction_source === "background_job";
}

export function applyJobHistory(thread: Thread, history: SessionHistoryMessage[]) {
  if (!Array.isArray(history)) return thread;
  const updates: ToolJobState[] = [];
  for (const item of history) {
    const receipt = item?.role === "tool" && (item.metadata?.job_output_id || item.metadata?.job_input_id);
    if (!isJobNotice(item) && !receipt) continue;
    const job = readJob(item.metadata);
    if (job) updates.push(job);
  }
  return projectJobs(thread, updates);
}
