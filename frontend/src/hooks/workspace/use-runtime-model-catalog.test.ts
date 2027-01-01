import { describe, expect, it, vi } from "vitest";

import { listRuntimeModels } from "@/api/runtime/models";
import type { RuntimeModelsResponse } from "@/types/runtime";
import {
  findProviderForModel,
  readStoredRuntimeModelSelection,
  resolveRuntimeModelSelection,
  writeStoredRuntimeModelSelection,
} from "@/hooks/workspace/use-runtime-model-catalog";

class MemoryStorage implements Storage {
  private values = new Map<string, string>();

  get length() {
    return this.values.size;
  }

  clear() {
    this.values.clear();
  }

  getItem(key: string) {
    return this.values.get(key) ?? null;
  }

  key(index: number) {
    return [...this.values.keys()][index] ?? null;
  }

  removeItem(key: string) {
    this.values.delete(key);
  }

  setItem(key: string, value: string) {
    this.values.set(key, value);
  }
}

const runtimeModelsCatalog: RuntimeModelsResponse = {
  default_provider: "openai",
  default_model: "gpt-4o",
  providers: [
    {
      name: "openai",
      default_model: "gpt-4o",
      models: ["gpt-4.1", "gpt-4o"],
      model_count: 2,
    },
    {
      name: "anthropic",
      default_model: "claude-3-7-sonnet",
      models: ["claude-3-7-sonnet"],
      model_count: 1,
    },
  ],
  count: 3,
};

const overlappingRuntimeModelsCatalog: RuntimeModelsResponse = {
  default_provider: "CODEX_04",
  default_model: "gpt-5.4",
  providers: [
    {
      name: "CODEX_04",
      default_model: "gpt-5.4",
      models: ["gpt-5.2-codex", "gpt-5.4", "gpt-5.4-mini"],
      model_count: 3,
    },
    {
      name: "codex_fox",
      default_model: "gpt-5.2-codex",
      models: ["gpt-5.2-codex", "gpt-5.4", "gpt-5.4-mini"],
      model_count: 3,
    },
  ],
  count: 6,
};

describe("runtime model catalog helpers", () => {
  it("filters legacy picker options without deleting the default capability card", async () => {
    const cards = { "*": { max_tokens: 512 } };
    vi.stubGlobal("fetch", async () => Response.json({
      default_model: "*", count: 3,
      providers: [{ name: "local", models: ["*", "local-*", "real"], default_model: "*", model_capabilities: cards }],
    }));
    try {
      expect(await listRuntimeModels()).toMatchObject({
        default_model: "", count: 1,
        providers: [{ models: ["real"], model_count: 1, default_model: "", model_capabilities: cards }],
      });
    } finally { vi.unstubAllGlobals(); }
  });

  it("ignores patterns from legacy catalogs, defaults and stored selections", () => {
    const catalog: RuntimeModelsResponse = {
      default_provider: "local", default_model: "*", count: 3,
      providers: [{ name: "local", default_model: "local-*", models: ["*", "local-*", "real"] }],
    };
    for (const model of ["*", "local-*"]) {
      expect(findProviderForModel(catalog.providers, model)).toBe("");
      expect(resolveRuntimeModelSelection(catalog, { provider: "local", model }))
        .toEqual({ provider: "local", model: "real" });
    }
    catalog.providers[0].models = ["*"];
    expect(resolveRuntimeModelSelection(catalog)).toEqual({ provider: "local", model: "" });
  });

  it("resolves the provider from a stored model alias", () => {
    expect(findProviderForModel(runtimeModelsCatalog.providers, "gpt-4.1")).toBe(
      "openai",
    );
    expect(
      resolveRuntimeModelSelection(runtimeModelsCatalog, { model: "gpt-4.1" }),
    ).toEqual({
      provider: "openai",
      model: "gpt-4.1",
    });
  });

  it("falls back to the provider default model when the current model does not belong to that provider", () => {
    expect(
      resolveRuntimeModelSelection(runtimeModelsCatalog, {
        provider: "anthropic",
        model: "gpt-4o",
      }),
    ).toEqual({
      provider: "anthropic",
      model: "claude-3-7-sonnet",
    });

    expect(
      resolveRuntimeModelSelection(runtimeModelsCatalog, {
        provider: "anthropic",
      }),
    ).toEqual({
      provider: "anthropic",
      model: "claude-3-7-sonnet",
    });
  });

  it("never auto-selects protocol examples even as old defaults or stored choices", () => {
    const catalog: RuntimeModelsResponse = {
      default_provider: "local", default_model: "gpt-4", count: 2,
      providers: [{ name: "local", default_model: "gpt-4", models: ["gpt-4", "ux-model"],
        model_sources: { "gpt-4": "example", "ux-model": "configured" } }],
    };
    expect(findProviderForModel(catalog.providers, "gpt-4")).toBe("");
    expect(resolveRuntimeModelSelection(catalog, { provider: "local", model: "gpt-4" }))
      .toEqual({ provider: "local", model: "ux-model" });
  });

  it("keeps the preferred provider when the selected model is shared", () => {
    expect(
      resolveRuntimeModelSelection(overlappingRuntimeModelsCatalog, {
        provider: "codex_fox",
        model: "gpt-5.4-mini",
      }),
    ).toEqual({
      provider: "codex_fox",
      model: "gpt-5.4-mini",
    });
  });

  it("round-trips selection through storage", () => {
    const storage = new MemoryStorage();

    writeStoredRuntimeModelSelection(storage, {
      provider: "openai",
      model: "gpt-4o",
    });

    expect(readStoredRuntimeModelSelection(storage)).toEqual({
      provider: "openai",
      model: "gpt-4o",
    });
  });

  it("tolerates providers that return null model lists", () => {
    const unsafeCatalog = {
      ...runtimeModelsCatalog,
      providers: [
        {
          name: "broken-provider",
          default_model: "broken-default",
          models: null,
          model_count: 0,
        },
      ],
    } as unknown as RuntimeModelsResponse;

    expect(() =>
      resolveRuntimeModelSelection(unsafeCatalog, { provider: "broken-provider" }),
    ).not.toThrow();
    expect(
      resolveRuntimeModelSelection(unsafeCatalog, { provider: "broken-provider" }),
    ).toEqual({
      provider: "broken-provider",
      model: "broken-default",
    });
  });
});
