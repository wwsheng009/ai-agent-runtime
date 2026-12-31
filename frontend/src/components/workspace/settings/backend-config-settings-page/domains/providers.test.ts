import { describe, expect, it, vi } from "vitest";

import {
  getRuntimeDefaultProvider,
  getRuntimeProviderRecord,
  listRuntimeProviderSummaries,
  suggestProviderCopyName,
} from "../../runtime-provider-config-utils";
import type { ConfigEditorCore } from "../use-config-core";
import { createProvidersDomain } from "./providers";

function setup() {
  const settings = {
    enabled: false,
    protocol: "openai",
    headers: { "X-Test": "keep" },
    proxy: { enabled: true },
    model_capabilities: { model: { reasoning_model: true } },
    custom: { values: [1, 2] },
  };
  const original = {
    ...settings,
    headers: { ...settings.headers, Authorization: "bearer", "X-API-Key": "token" },
    api_key: "inline",
    api_keys: ["one", "two"],
    api_key_ref: "ref",
    auth_ref: "login",
    auth_mode: "api_key",
    account_auth_ref: "balance",
  };
  const source = { ...original, account: { balance_text: "cached" } };
  const draft = {
    providers: {
      default_provider: "primary",
      items: { primary: source, "Primary-Copy": {}, "primary-copy-2": {} },
    },
  };
  let current: unknown = draft;
  const providers = listRuntimeProviderSummaries(draft);
  const setDraftParsed = vi.fn((update: (value: unknown) => unknown) => {
    current = update(current);
  });
  const domain = createProvidersDomain({
    providers,
    setDraftParsed,
    setStatusMessage: vi.fn(),
    setError: vi.fn(),
    t: (key: string) => key,
  } as unknown as ConfigEditorCore);
  return { ...domain, providers, source, settings, original, setDraftParsed, read: () => current };
}

describe("duplicate provider", () => {
  it("suggests a free name and never overwrites an existing entry", () => {
    const { providers, handleDuplicateProvider, setDraftParsed } = setup();
    expect(suggestProviderCopyName("primary", providers)).toBe("primary-copy-3");
    for (const name of [" ", "primary", "PRIMARY", " primary-copy ", "__proto__", "${NAME}"]) {
      expect(handleDuplicateProvider("primary", name, false)).toBeTruthy();
    }
    expect(handleDuplicateProvider("missing", "new", false)).toBeTruthy();
    expect(setDraftParsed).not.toHaveBeenCalled();
  });

  it.each([false, true])("copies raw draft settings with includeAuth=%s", (includeAuth) => {
    const { handleDuplicateProvider, source, settings, original, read } = setup();
    const before = structuredClone(source);
    expect(handleDuplicateProvider("primary", " copy ", includeAuth)).toBeNull();
    const copy = getRuntimeProviderRecord(read(), "copy");
    expect(copy).toEqual(includeAuth ? original : settings);
    expect(copy?.model_capabilities).not.toBe(source.model_capabilities);
    expect(getRuntimeProviderRecord(read(), "primary")).toEqual(before);
    expect(getRuntimeDefaultProvider(read())).toBe("primary");
  });
});
