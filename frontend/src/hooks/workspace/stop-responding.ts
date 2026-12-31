import { fetchSessionRuntimeEvents } from "@/api/runtime/session-event-window";
import { getSessionRuntimeState } from "@/api/runtime/session-runtime";
import { interruptSessionTurn } from "@/api/runtime/session-turn-control";
import { RuntimeApiError } from "@/api/runtime/shared";
import { getRuntimeEventTurnId } from "@/lib/thread-state/events-live";
import type { SessionRuntimeEvent } from "@/types/runtime";
import type { SessionTurnRegistry } from "./agent-chat-turn/session-turn-registry";

export type StopTarget = {
  sessionId: string;
  turnId: string;
  // The actor may replace the client-generated turn id in the meta frame.
  localId?: string;
};

export type StopNotice = StopTarget & {
  status: "waiting" | "stopping" | "unknown" | "changed";
  busy: boolean;
  idle?: boolean;
};

export function isUserCancellation(payload: Record<string, unknown>, turnId: string) {
  return !!turnId && payload.turn_id === turnId && payload.cancel_source === "user_interrupt";
}

type Observation = (target: StopTarget, result: "refresh" | "cancelled" | "finished") => void;

/** Page-owned, not tied to the lifetime of a POST, selection or stream. */
export function createTurnStops() {
  let notices: StopNotice[] = [];
  const listeners = new Set<() => void>();
  const observers = new Set<Observation>();
  const timers = new Map<StopNotice, ReturnType<typeof setTimeout>>();
  const notify = (target: StopTarget, result: Parameters<Observation>[1]) => {
    for (const observer of observers) observer(target, result);
  };

  function replace(previous?: StopNotice, next?: StopNotice) {
    if (previous) {
      clearTimeout(timers.get(previous));
      timers.delete(previous);
      notices = notices.filter((item) => item !== previous);
    }
    if (next) notices = [...notices, next];
    for (const listener of listeners) listener();
  }

  function finish(sessionId: string, turnId: string, cancelled = false) {
    const current = notices.find((item) =>
      item.sessionId === sessionId && item.turnId === turnId);
    if (!current) return;
    replace(current);
    notify(current, cancelled ? "cancelled" : "finished");
  }

  function observe(event: SessionRuntimeEvent) {
    const id = getRuntimeEventTurnId(event);
    const sid = event.session_id;
    if (!sid || !id || !notices.length) return;
    const interrupted = event.type === "session_interrupted" && event.payload?.final === true;
    if (interrupted || event.type === "chat.sse.error" ||
        event.type === "chat.sse.done" || event.type === "session_end") {
      finish(sid, id, interrupted || isUserCancellation(event.payload ?? {}, id));
    }
  }

  async function send(attempt: StopNotice) {
    const { sessionId, turnId } = attempt;
    if (!sessionId || !turnId || !notices.includes(attempt)) return;
    let acknowledged = false;
    let delay = 0;
    try {
      const result = await interruptSessionTurn(sessionId, { turnId });
      acknowledged = result.ok && (result.turn_id ?? result.turn?.turn_id) === turnId &&
        (!result.turn?.session_id || result.turn.session_id === sessionId) &&
        (!result.turn?.turn_id || result.turn.turn_id === turnId) &&
        (result.reason === "already_cancelled" || (result.reason === "cancelled" && result.cancelled));
    } catch (error) {
      if (error instanceof RuntimeApiError) delay = error.retryAfterMs ?? 0;
    }
    // Never let a late command result overwrite the terminal frame or another attempt.
    if (!notices.includes(attempt)) return;
    const pending: StopNotice = { ...attempt, status: acknowledged ? "stopping" : "unknown", busy: false };
    replace(attempt, pending);
    schedule(pending, 0, delay);
  }

  function schedule(item: StopNotice, index: number, delay = 0) {
    const intervals = [500, 1500, 3000];
    if (index >= intervals.length) return;
    timers.set(item, setTimeout(() => void check(item, false, index), Math.max(intervals[index], delay)));
  }

  async function check(item: StopNotice, retry = false, index = 2) {
    if (!notices.includes(item) || item.busy || !item.sessionId) return;
    const pending = { ...item, busy: true };
    replace(item, pending);
    const { sessionId, turnId } = item;
    let delay = 0;
    let active: string | undefined;
    try {
      const snapshot = await getSessionRuntimeState(sessionId);
      if (!notices.includes(pending)) return;
      active = snapshot?.activeTurn?.turnId ?? snapshot?.state?.currentTurnId ?? "";
      if (turnId && active === turnId &&
          (item.status === "waiting" || (retry && item.status === "unknown"))) {
        const stopping: StopNotice = { ...pending, idle: false, status: "stopping" };
        replace(pending, stopping);
        await send(stopping);
        return;
      }
      if (active !== turnId || !active) {
        const { events } = await fetchSessionRuntimeEvents(sessionId, { tail: true, limit: 32 });
        if (!notices.includes(pending)) return;
        for (const event of events) {
          if (getRuntimeEventTurnId(event) === turnId) observe({ session_id: sessionId, ...event });
        }
      }
    } catch (error) {
      if (error instanceof RuntimeApiError) delay = error.retryAfterMs ?? 0;
    }
    if (!notices.includes(pending)) return;
    notify(pending, "refresh");
    const changed = !!active && active !== turnId;
    const next: StopNotice = {
      ...item, busy: false, idle: active === "" && item.status !== "waiting",
      status: changed ? "changed" : index === 2 ? "unknown" : item.status,
    };
    replace(pending, next);
    if (!changed) schedule(next, index + 1, delay);
  }

  function stop(target: StopTarget, verifyFirst = false) {
    if (!target.turnId || (!target.sessionId && !target.localId)) return;
    const current = notices.find((item) =>
      (target.localId && item.localId === target.localId) ||
      (target.sessionId && item.sessionId === target.sessionId));
    if (current && (current.turnId === target.turnId || current.busy)) return;
    const waiting = !target.sessionId || verifyFirst;
    const item: StopNotice = { ...target, status: waiting ? "waiting" : "stopping", busy: !verifyFirst };
    replace(current, item);
    if (verifyFirst) void check(item, false, 0);
    else if (!waiting) void send(item);
  }

  return {
    stop, check, finish, observe,
    bind(localId: string, sessionId: string, turnId: string) {
      const item = notices.find((entry) => entry.localId === localId && entry.status === "waiting");
      if (item && sessionId && turnId) {
        replace(item);
        stop({ localId, sessionId, turnId });
      }
    },
    releaseLocal(localId: string) {
      const item = notices.find((entry) => entry.localId === localId && !entry.sessionId);
      if (item) replace(item);
    },
    getSnapshot: () => notices,
    subscribe(fn: () => void) {
      listeners.add(fn);
      return () => { listeners.delete(fn); };
    },
    onObservation(fn: Observation) {
      observers.add(fn);
      return () => { observers.delete(fn); };
    },
    reset() {
      for (const timer of timers.values()) clearTimeout(timer);
      timers.clear();
      notices = [];
    },
  };
}

export type TurnStops = ReturnType<typeof createTurnStops>;

export function stopWorkspaceTurn(
  stops: TurnStops, registry: SessionTurnRegistry, key: string, remoteId?: string,
) {
  const entry = registry.getSnapshot(key).entry;
  if (!entry) {
    if (remoteId) stops.stop({ sessionId: key, turnId: remoteId });
    return;
  }
  const { currentSessionId: sessionId, imagePrompt, serverTurnId } = entry.turnState;
  if (imagePrompt && !sessionId) {
    // Only the session setup is in progress; no prompt was dispatched.
    entry.controller.abort();
    return;
  }
  // For submit_prompt there is no meta frame. Verify the proposed ID against
  // the actor before sending anything; never borrow a different active ID.
  stops.stop({ sessionId, localId: entry.turnId, turnId: serverTurnId || entry.turnId }, imagePrompt);
}
