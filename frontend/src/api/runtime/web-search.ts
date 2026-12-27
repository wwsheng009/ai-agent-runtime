import { buildRuntimeUrl, fetchRuntimeJson, RUNTIME_FETCH_TIMEOUT_MS } from "./shared";

const url = buildRuntimeUrl("/api/runtime/config/web-search");

// "force" is the legacy forced native attempt, not an adapter lock.
export type WebSearchMode = "off" | "prefer" | "adapters_only" | "force";

type SearchSettings = {
  providers: string[];
  nativeMode?: WebSearchMode;
  defaultCount: number;
  requestTimeoutMs: number;
  chainTimeoutMs: number;
  strictMultiQuery: boolean;
};

type AdapterOptions = {
  baseURL?: string;
  maxResults?: number;
  summaryLimit?: number;
  model?: string;
};

export type SearchAdapter = AdapterOptions & {
  id: string;
  name: string;
  defaultURL?: string;
  keyEnv?: string;
  configured: boolean;
  credential?: "env" | "store" | "inline";
};

export type WebSearchSettings = SearchSettings & {
  adapters: SearchAdapter[];
  environmentOverride: boolean;
};

export function getWebSearchSettings(signal?: AbortSignal) {
  // A focus refresh needs a fresh request, not a shared GET from before the policy changed.
  return fetchRuntimeJson<WebSearchSettings>(url, {
    cache: "no-store",
    signal: signal && AbortSignal.any([signal, AbortSignal.timeout(RUNTIME_FETCH_TIMEOUT_MS)]),
  });
}

export function saveWebSearchSettings(
  update: SearchSettings & AdapterOptions & { apiKey?: string; resetKey?: boolean },
) {
  return fetchRuntimeJson<WebSearchSettings>(url, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(update),
  });
}
