import { describe, expect, it } from "vitest";

import {
  buildProviderModelCapabilitiesRecord,
  CODEX_VERSION_PATTERN,
  emptyProviderModelDraft,
  extractCodexVersionFromUserAgent,
  formatProviderModelIDsText,
  formatReasoningEffortBudgetsText,
  mergeProviderModelDraft,
  mergeProviderModelDraftsWithCapabilities,
  mergeProviderModelDraftsWithMetadata,
  normalizeProviderModelIDs,
  parseProviderModelIDsText,
  parseReasoningEffortBudgetsText,
  parseReasoningEffortsText,
  providerModelDraftFromCapabilityFields,
  providerModelDraftIsEmpty,
  providerModelDraftToSpec,
  providerModelDraftsFromRecord,
  splitProviderModelIDInput,
  validateProviderModelUserAgent,
} from "./model-capability-draft";
import { parseInlineReasoningTagsText } from "./model-inline-reasoning";
import {
  formatTokenCount,
  summarizeProviderModelDraft,
  toggleProviderModality,
} from "./model-capability-summary";

describe("providerModelDraftFromCapabilityFields", () => {
  it("preserves explicit native search opt-out and protocol during metadata refresh", () => {
    const spec = { native_tools: { web_search: {
      supported: true, enabled: false, protocol: "responses", tool_type: "text",
    } } };
    const draft = providerModelDraftFromCapabilityFields(spec);
    expect(providerModelDraftIsEmpty(draft)).toBe(false);
    const refreshed = mergeProviderModelDraft(draft, emptyProviderModelDraft());
    expect(providerModelDraftToSpec(refreshed)).toEqual(spec);
  });

  it("accepts only automatic strategies without command-only modes or aliases", () => {
    for (const mode of ["auto", "summary", "native", "deterministic"]) {
      const draft = providerModelDraftFromCapabilityFields({ auto_compact_mode: mode });
      expect(providerModelDraftToSpec(draft)).toEqual({ auto_compact_mode: mode });
    }
    for (const mode of ["local", "remote", "off", "handoff"]) {
      expect(providerModelDraftFromCapabilityFields({ auto_compact_mode: mode }).autoCompactMode).toBe("");
    }
  });

  it("maps a full capability spec into a draft", () => {
    const draft = providerModelDraftFromCapabilityFields({
      reasoning_model: true,
      replay_reasoning_content: false,
      input_modalities: ["text", "image"],
      reasoning_efforts: ["low", "high"],
      reasoning_effort_budgets: { high: 32768, low: 2048 },
      default_reasoning_effort: "high",
      compact_reasoning_effort: "low",
      max_context_tokens: 128000,
      max_tokens: 8192,
      auto_compact_ratio: 0.75,
      auto_compact_token_limit: 100000,
      auto_compact_round_limit: 12,
      auto_compact_round_mode: "request",
      auto_compact_mode: "summary",
      supports_remote_compact: true,
      inline_reasoning: {
        mode: "auto",
        tags: ["analysis", "thinking"],
        answer_tags: ["final answer", "summary"],
        unclosed_policy: "tool_calls",
      },
      native_tools: { image_generation: true, images_generations_api: true },
    });

    expect(draft).toMatchObject({
      reasoningModel: true,
      replayReasoningContent: false,
      inputModalities: ["text", "image"],
      reasoningEffortsText: "low, high",
      reasoningEffortBudgetsText: "high: 32768\nlow: 2048",
      defaultReasoningEffort: "high",
      compactReasoningEffort: "low",
      maxContextTokensText: "128000",
      maxTokensText: "8192",
      autoCompactRatioText: "0.75",
      autoCompactTokenLimitText: "100000",
      autoCompactRoundLimitText: "12",
      autoCompactRoundMode: "request",
      autoCompactMode: "summary",
      supportsRemoteCompact: true,
      inlineReasoningMode: "auto",
      inlineReasoningTagsText: "analysis, thinking",
      inlineReasoningAnswerTagsText: "final answer, summary",
      inlineReasoningUnclosedPolicy: "tool_calls",
      imageGeneration: true,
      imagesGenerationsApi: true,
    });
  });

  it("keeps unknown capability fields for round-tripping", () => {
    const draft = providerModelDraftFromCapabilityFields({
      reasoning_model: true,
      future_capability: { nested: 1 },
    });
    expect(draft.extraFields).toEqual({ future_capability: { nested: 1 } });
    expect(providerModelDraftToSpec(draft)).toEqual({
      reasoning_model: true,
      future_capability: { nested: 1 },
    });
  });

  it("treats replay_reasoning_content as tri-state", () => {
    expect(
      providerModelDraftFromCapabilityFields({}).replayReasoningContent,
    ).toBeNull();
    expect(
      providerModelDraftFromCapabilityFields({
        replay_reasoning_content: true,
      }).replayReasoningContent,
    ).toBe(true);
    expect(
      providerModelDraftFromCapabilityFields({
        replay_reasoning_content: false,
      }).replayReasoningContent,
    ).toBe(false);
  });

  it("keeps legacy user_agent values as custom without inferring Codex", () => {
    const completeCodexUA = providerModelDraftFromCapabilityFields({
      user_agent: "codex_cli_rs/0.112.0 (Windows; x86_64)",
    });
    const plainVersion = providerModelDraftFromCapabilityFields({
      user_agent: "0.112.0",
    });

    expect(completeCodexUA).toMatchObject({
      userAgentMode: "custom",
      userAgent: "codex_cli_rs/0.112.0 (Windows; x86_64)",
      codexVersion: "",
    });
    expect(plainVersion).toMatchObject({
      userAgentMode: "custom",
      userAgent: "0.112.0",
      codexVersion: "",
    });
  });

  it("reads explicit UA modes as isolated groups", () => {
    expect(
      providerModelDraftFromCapabilityFields({
        user_agent_mode: "inherit",
        user_agent: "stale",
        codex_version: "stale",
      }),
    ).toMatchObject({
      userAgentMode: "inherit",
      userAgent: "",
      codexVersion: "",
    });
    expect(
      providerModelDraftFromCapabilityFields({
        user_agent_mode: "codex",
        codex_version: " 0.112.0-beta.1+build.7 ",
        user_agent: "stale",
      }),
    ).toMatchObject({
      userAgentMode: "codex",
      userAgent: "",
      codexVersion: "0.112.0-beta.1+build.7",
    });
    expect(
      providerModelDraftFromCapabilityFields({
        user_agent_mode: "custom",
        user_agent: "  AcmeClient/1.2.3  ",
        codex_version: "stale",
      }),
    ).toMatchObject({
      userAgentMode: "custom",
      userAgent: "AcmeClient/1.2.3",
      codexVersion: "",
    });
    expect(
      providerModelDraftFromCapabilityFields({
        codex_version: "0.112.0",
      }),
    ).toMatchObject({
      userAgentMode: "",
      userAgent: "",
      codexVersion: "",
    });
  });
});

describe("providerModelDraftToSpec", () => {
  it("omits empty fields and returns null for an empty draft", () => {
    expect(providerModelDraftToSpec(emptyProviderModelDraft())).toBeNull();
    expect(providerModelDraftIsEmpty(emptyProviderModelDraft())).toBe(true);
  });

  it("keeps an explicit native opt-out across save and capability refresh", () => {
    const draft = {
      ...emptyProviderModelDraft(),
      reasoningModel: false,
      supportsRemoteCompact: false,
      imageGeneration: false,
    };
    const spec = { supports_remote_compact: false };
    expect(providerModelDraftToSpec(draft)).toEqual(spec);
    const loaded = providerModelDraftFromCapabilityFields(spec);
    expect(providerModelDraftIsEmpty(loaded)).toBe(false);
    const refreshed = mergeProviderModelDraft(loaded, { ...draft, supportsRemoteCompact: true });
    expect(providerModelDraftToSpec(refreshed)).toEqual(spec);
  });

  it("round-trips a configured draft through the spec record", () => {
    const draft = {
      ...emptyProviderModelDraft(),
      reasoningModel: true,
      reasoningEffortsText: "low, medium, high",
      maxContextTokensText: "200000",
      autoCompactRoundLimitText: "16",
      imageGeneration: true,
    };
    expect(providerModelDraftToSpec(draft)).toEqual({
      reasoning_model: true,
      reasoning_efforts: ["low", "medium", "high"],
      max_context_tokens: 200000,
      auto_compact_round_limit: 16,
      native_tools: { image_generation: true },
    });
  });

  it("round-trips the count unit separately from the compaction strategy", () => {
    const fields = {
      auto_compact_round_mode: "request",
      auto_compact_round_limit: 8,
      auto_compact_mode: "native",
    };
    const draft = providerModelDraftFromCapabilityFields(fields);
    expect(draft.extraFields).toEqual({});
    expect(providerModelDraftToSpec(draft)).toEqual(fields);
    expect(providerModelDraftToSpec({ ...draft, autoCompactRoundMode: "turn" })).toEqual({
      ...fields, auto_compact_round_mode: "turn",
    });
    expect(providerModelDraftToSpec({ ...draft, autoCompactRoundMode: "" })).toEqual({
      auto_compact_round_limit: 8, auto_compact_mode: "native",
    });
    expect(providerModelDraftToSpec({ ...draft, autoCompactRoundLimitText: "0" })).toEqual({
      auto_compact_round_mode: "request", auto_compact_mode: "native",
    });
    expect(providerModelDraftToSpec({
      ...emptyProviderModelDraft(), autoCompactRoundLimitText: "0",
    })).toBeNull();
  });

  it("round-trips inline_reasoning and omits disabled or empty tag modes", () => {
    const configured = {
      ...emptyProviderModelDraft(),
      inlineReasoningMode: "auto",
      inlineReasoningTagsText: "analysis, <THINKING>",
      inlineReasoningAnswerTagsText: "final answer, summary",
      inlineReasoningUnclosedPolicy: "tool_calls",
    };
    expect(providerModelDraftToSpec(configured)).toEqual({
      inline_reasoning: {
        mode: "auto",
        tags: ["analysis", "thinking"],
        answer_tags: ["final answer", "summary"],
        unclosed_policy: "tool_calls",
      },
    });

    expect(
      providerModelDraftToSpec({
        ...emptyProviderModelDraft(),
        inlineReasoningMode: "tags",
      }),
    ).toBeNull();
    expect(
      providerModelDraftToSpec({
        ...emptyProviderModelDraft(),
        inlineReasoningMode: "off",
      }),
    ).toBeNull();
  });

  it("serializes each explicit UA mode atomically", () => {
    expect(
      providerModelDraftToSpec({
        ...emptyProviderModelDraft(),
        userAgentMode: "inherit",
        userAgent: "stale",
        codexVersion: "stale",
      }),
    ).toEqual({ user_agent_mode: "inherit" });
    expect(
      providerModelDraftToSpec({
        ...emptyProviderModelDraft(),
        userAgentMode: "codex",
        codexVersion: " 0.112.0 ",
        userAgent: "stale",
      }),
    ).toEqual({
      user_agent_mode: "codex",
      codex_version: "0.112.0",
    });
    expect(
      providerModelDraftToSpec({
        ...emptyProviderModelDraft(),
        userAgentMode: "custom",
        userAgent: " 0.112.0 ",
        codexVersion: "stale",
      }),
    ).toEqual({
      user_agent_mode: "custom",
      user_agent: "0.112.0",
    });
  });
});

describe("User-Agent validation helpers", () => {
  it("validates Codex versions using the runtime contract", () => {
    expect(CODEX_VERSION_PATTERN.test("0.112.0")).toBe(true);
    expect(CODEX_VERSION_PATTERN.test("0.112.0-beta.1+build.7")).toBe(true);
    expect(CODEX_VERSION_PATTERN.test("0.112")).toBe(false);
    expect(CODEX_VERSION_PATTERN.test("v0.112.0")).toBe(false);
    expect(
      validateProviderModelUserAgent({
        ...emptyProviderModelDraft(),
        userAgentMode: "codex",
        codexVersion: " 0.112.0 ",
      }),
    ).toBeNull();
    expect(
      validateProviderModelUserAgent({
        ...emptyProviderModelDraft(),
        userAgentMode: "codex",
        codexVersion: "0.112",
      }),
    ).toBe("codex_version_invalid");
  });

  it("requires values for custom and Codex modes but permits inherit", () => {
    expect(
      validateProviderModelUserAgent({
        ...emptyProviderModelDraft(),
        userAgentMode: "custom",
      }),
    ).toBe("user_agent_required");
    expect(
      validateProviderModelUserAgent({
        ...emptyProviderModelDraft(),
        userAgentMode: "codex",
      }),
    ).toBe("codex_version_required");
    expect(
      validateProviderModelUserAgent({
        ...emptyProviderModelDraft(),
        userAgentMode: "inherit",
      }),
    ).toBeNull();
    expect(validateProviderModelUserAgent(emptyProviderModelDraft())).toBeNull();
  });

  it("extracts a Codex version only for manual legacy-mode switching", () => {
    expect(
      extractCodexVersionFromUserAgent(
        " codex_cli_rs/0.112.0-beta.1+build.7 (Windows; x86_64) ",
      ),
    ).toBe("0.112.0-beta.1+build.7");
    expect(extractCodexVersionFromUserAgent("0.112.0")).toBe("");
    expect(
      extractCodexVersionFromUserAgent("Acme/codex_cli_rs/0.112.0"),
    ).toBe("");
  });
});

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

describe("text parsing helpers", () => {
  it("parses and formats reasoning efforts", () => {
    expect(parseReasoningEffortsText("low, high low")).toEqual(["low", "high"]);
    expect(parseReasoningEffortBudgetsText("low: 2048\n\nbad\nhigh: 32768")).toEqual({
      low: 2048,
      high: 32768,
    });
    expect(formatReasoningEffortBudgetsText({ high: 32768, low: 2048 })).toBe(
      "high: 32768\nlow: 2048",
    );
  });

  it("parses inline reasoning tags by comma/newline and preserves spaces", () => {
    expect(
      parseInlineReasoningTagsText("analysis, <THINKING>\nfinal answer，summary"),
    ).toEqual(["analysis", "thinking", "final answer", "summary"]);
  });

  it("parses model lists from text and add-box input", () => {
    expect(parseProviderModelIDsText("a, b\nc a")).toEqual(["a", "b", "c"]);
    expect(splitProviderModelIDInput("a b，c")).toEqual(["a", "b", "c"]);
    expect(normalizeProviderModelIDs([" a ", "a", "", "b"])).toEqual(["a", "b"]);
    expect(formatProviderModelIDsText(["a", "b", "a"])).toBe("a\nb");
    expect(normalizeProviderModelIDs(undefined)).toEqual([]);
  });

  it("toggles modalities in vocabulary order", () => {
    expect(toggleProviderModality(["text"], "image", true)).toEqual([
      "text",
      "image",
    ]);
    expect(toggleProviderModality(["text", "image"], "text", false)).toEqual([
      "image",
    ]);
    expect(toggleProviderModality(["video"], "text", true)).toEqual([
      "text",
      "video",
    ]);
  });
});

describe("providerModelDraftsFromRecord", () => {
  it("reads valid entries and skips malformed ones", () => {
    const drafts = providerModelDraftsFromRecord({
      m1: { reasoning_model: true },
      " m2 ": { max_tokens: 4096 },
      broken: 42,
      "": { reasoning_model: true },
    });
    expect(Object.keys(drafts).sort()).toEqual(["m1", "m2"]);
    expect(drafts.m2.maxTokensText).toBe("4096");
  });
});

describe("buildProviderModelCapabilitiesRecord", () => {
  it("skips empty drafts and keeps configured ones", () => {
    const record = buildProviderModelCapabilitiesRecord({
      configured: {
        ...emptyProviderModelDraft(),
        maxContextTokensText: "128000",
      },
      blank: emptyProviderModelDraft(),
    });
    expect(record).toEqual({ configured: { max_context_tokens: 128000 } });
  });
});

describe("summarizeProviderModelDraft", () => {
  it("exposes display-friendly values", () => {
    const summary = summarizeProviderModelDraft({
      ...emptyProviderModelDraft(),
      reasoningModel: true,
      reasoningEffortsText: "low, high",
      maxContextTokensText: "128000",
      autoCompactTokenLimitText: "100000",
      inlineReasoningMode: "auto",
    });
    expect(summary).toMatchObject({
      reasoningModel: true,
      reasoningEffortCount: 2,
      maxContextTokens: 128000,
      autoCompactTokenLimit: 100000,
      inlineReasoningMode: "auto",
    });
    expect(formatTokenCount(128000)).toBe("128K");
    expect(formatTokenCount(1048576)).toBe("1M");
    expect(formatTokenCount(512)).toBe("512");
  });
});
