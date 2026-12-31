import { useEffect, useMemo, useSyncExternalStore } from "react";
import { isRuntimeApiErrorCode, RuntimeApiError } from "@/api/runtime/shared";
import type { ComposerDraftController } from "./use-composer-draft";

const key = "aicli.workspace.submissions.v1";
const ttl = 30 * 60_000;
type Submission = {
  id: string;
  origin: string;
  thread: string;
  text: string;
  expires: number;
  state: "sending" | "unknown" | "creationUnknown" | "team" | "rejected";
  edited?: boolean;
  hadImages?: boolean;
};

export function rejection(error: unknown) {
  if (!(error instanceof RuntimeApiError) || error.status !== 400 ||
      !isRuntimeApiErrorCode(error, "VALIDATION_FAILED")) return;
  const context = error.payload?.context;
  if (context?.accepted === true) return;
  return context?.field === "team_ref" ? "team" : "rejected";
}

function load(scope: string): Submission[] {
  try {
    const saved = JSON.parse(sessionStorage.getItem(key) ?? "null");
    if (saved?.scope === scope && Array.isArray(saved.items)) {
      return saved.items.filter((item: Submission) =>
        item && typeof item.text === "string" && item.expires > Date.now()
      ).map((item: Submission) =>
        item.state === "sending" ? { ...item, state: "unknown" } : item);
    }
  } catch { /* unavailable or corrupt */ }
  return [];
}

export function submissionStore(scope: string) {
  let snapshot = { items: load(scope), volatile: false };
  const listeners = new Set<() => void>();
  let enabled = true;
  function save(items: Submission[]) {
    if (!enabled) return;
    let volatile = false;
    try {
      if (items.length) sessionStorage.setItem(key, JSON.stringify({ scope, items }));
      else sessionStorage.removeItem(key);
    } catch { volatile = true; }
    snapshot = { items, volatile };
    listeners.forEach((fn) => fn());
  }
  function update(id: string, changes?: Partial<Submission>) {
    if (!snapshot.items.some((item) => item.id === id)) return;
    save(snapshot.items.flatMap((item) =>
      item.id !== id ? [item] : changes ? [{ ...item, ...changes }] : []));
  }
  return {
    subscribe(fn: () => void) {
      listeners.add(fn);
      return () => { listeners.delete(fn); };
    },
    activate() {
      enabled = true;
      save(snapshot.items);
      return () => { enabled = false; };
    },
    snapshot: () => snapshot,
    update,
    expire: () => save(snapshot.items.filter((item) => item.expires > Date.now())),
    busy: (origin: string) => snapshot.items.some((item) =>
      item.origin === origin && item.state === "sending"),
    start(id: string, origin: string, thread: string, text: string, hadImages = false) {
      save([...snapshot.items.filter((item) => item.origin !== origin),
        { id, origin, thread, text, hadImages, state: "sending", expires: Date.now() + ttl }]);
    },
  };
}

export function useSubmissions(scope: string, composer: ComposerDraftController, attachmentCount: number) {
  const store = useMemo(() => submissionStore(scope), [scope]);
  const { items, volatile } = useSyncExternalStore(store.subscribe, store.snapshot);
  useEffect(() => store.activate(), [store]);
  useEffect(() => {
    if (!items.length) return;
    const expiry = Math.min(...items.map((item) => item.expires));
    const timer = setTimeout(store.expire, Math.max(0, expiry - Date.now()));
    return () => clearTimeout(timer);
  }, [items, store]);
  const item = items.find((s) => [s.origin, s.thread].includes(composer.threadKey ?? ""));
  // When session creation is uncertain, the prompt itself was never sent.
  const unsent = item?.state === "team" || item?.state === "rejected" || item?.state === "creationUnknown";
  const draft = unsent && !item.edited && !composer.draft ? item.text : composer.draft;
  const needsImages = !!item?.hadImages && !attachmentCount;
  const blockedReason = item?.state === "unknown" ? "uncertain" as const
    : item?.state === "creationUnknown" ? "creationUnknown" as const
    : needsImages ? "reselectImages" as const : undefined;
  function setDraft(text: string) {
    if (item && !item.edited) store.update(item.id, { edited: true });
    composer.setDraft(text);
  }
  return {
    store, draft, setDraft,
    recovery: item && (item.state !== "sending" || volatile) ? {
      ...item, volatile, needsImages, blockedReason,
      restore: () => setDraft(item.text),
      dismiss: () => store.update(item.id),
    } : undefined,
  };
}
