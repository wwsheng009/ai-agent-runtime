import { describe, expect, it } from "vitest";

import {
  emptyProviderModelDraft,
  mergeProviderModelDraft,
  mergeProviderModelDraftsWithCapabilities,
  mergeProviderModelDraftsWithMetadata,
  providerModelDraftFromCapabilityFields,
} from "./model-capability-draft";
import { summarizeProviderModelDraft } from "./model-capability-summary";

describe("mergeProviderModelDraft", () => {
  it("only lets non-blank incoming fields overwrite", () => {
    const base = {
      ...emptyProviderModelDraft(),
      maxTokensText: "4096",
      imageGeneration: true,
      replayReasoningContent: true as boolean | null,
    };
    const incoming = providerModelDraftFromCapabilityFields({
      reasoning_model: false,
      max_tokens: 0,
      input_modalities: null,
      native_tools: { image_generation: false },
      max_context_tokens: 128000,
    });
    const merged = mergeProviderModelDraft(base, incoming);
    expect(merged).toMatchObject({
      maxTokensText: "4096",
      imageGeneration: true,
      replayReasoningContent: true,
      maxContextTokensText: "128000",
      reasoningModel: false,
    });
  });
});

describe("mergeProviderModelDraftsWithMetadata", () => {
  it("imports count settings without letting missing metadata reset the unit", () => {
    const drafts = mergeProviderModelDraftsWithMetadata({}, {
      m: { id: "m", auto_compact_round_mode: "request", auto_compact_round_limit: 4 },
    })!;
    expect(summarizeProviderModelDraft(drafts.m)).toMatchObject({
      autoCompactRoundMode: "request", autoCompactRoundLimit: 4,
    });
    expect(mergeProviderModelDraftsWithCapabilities(drafts, {
      m: { auto_compact_round_mode: "", auto_compact_round_limit: 0 },
    })).toBeNull();
    expect(mergeProviderModelDraftsWithCapabilities(drafts, {
      m: { auto_compact_round_mode: "turn" },
    })?.m.autoCompactRoundMode).toBe("turn");
  });

  it("merges metadata field by field and reports no change", () => {
    const current = {
      m: { ...emptyProviderModelDraft(), maxTokensText: "4096" },
    };
    const merged = mergeProviderModelDraftsWithMetadata(current, {
      m: { id: "m", reasoning_model: true, max_context_tokens: 128000 },
    });
    expect(merged?.m).toMatchObject({
      reasoningModel: true,
      maxContextTokensText: "128000",
      maxTokensText: "4096",
    });
    expect(
      mergeProviderModelDraftsWithMetadata(merged ?? current, {
        m: { id: "m", reasoning_model: true, max_context_tokens: 128000 },
      }),
    ).toBeNull();
  });

  it("returns null for empty or missing metadata", () => {
    expect(mergeProviderModelDraftsWithMetadata({}, undefined)).toBeNull();
    expect(mergeProviderModelDraftsWithMetadata({}, {})).toBeNull();
  });
});

describe("mergeProviderModelDraftsWithCapabilities", () => {
  it("ignores zero values from the auto-import payload", () => {
    const current = {
      m: { ...emptyProviderModelDraft(), maxTokensText: "4096" },
    };
    expect(
      mergeProviderModelDraftsWithCapabilities(current, {
        m: { max_tokens: 0, input_modalities: null },
      }),
    ).toBeNull();
    const merged = mergeProviderModelDraftsWithCapabilities(current, {
      m: { reasoning_model: true, max_tokens: 0 },
    });
    expect(merged?.m).toMatchObject({
      reasoningModel: true,
      maxTokensText: "4096",
    });
  });
});
