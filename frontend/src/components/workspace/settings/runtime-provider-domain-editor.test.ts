import { describe, expect, it } from "vitest";

import {
  buildProviderRecordFromDraft,
  type ProviderDraftInput,
} from "./runtime-provider-domain-form-utils";
import { emptyProviderModelDraft } from "./runtime-provider-domain-editor/model-capability-draft";
import { createProviderDraftInput } from "./runtime-provider-domain-editor/draft-utils";
import { listRuntimeProviderSummaries } from "./runtime-provider-config-utils";

function createDraft(overrides?: Partial<ProviderDraftInput>): ProviderDraftInput {
  return {
    name: "deepseek",
    enabled: true,
    protocol: "openai",
    baseUrl: "https://api.deepseek.com",
    apiPath: "/v1/chat/completions",
    forwardUrl: "/v1/chat/completions",
    apiKey: "${DEEPSEEK_API_KEY}",
    defaultModel: "deepseek-chat",
    proxyEnabled: false,
    proxyHttp: "",
    proxyHttps: "",
    proxyNoProxy: "",
    supportedModelsText: "deepseek-chat\ndeepseek-reasoner",
    supportTypesText: "openai, codex",
    timeout: "300s",
    truncationAdapter: "openai_local",
    headersJson: JSON.stringify({ "x-org": "runtime" }),
    modelCapabilityDrafts: {},
    privacy: { enabled: false, inherit_rules: true, rules: [] },
    sessionTitle: { enabled: true, model: "" },
    modelMappingsJson: JSON.stringify({ "*": "deepseek-chat" }),
    extraJson: JSON.stringify({ retries: 3 }),
    setAsDefault: true,
    siteType: "",
    siteTypeConfidence: "",
    siteTypeDetectedAt: "",
    siteTypeScores: {},
    accountAuthRef: "",
    account: null,
    systemAccessToken: "",
    subjectUserId: "",
    ...overrides,
  };
}

describe("runtime-provider-domain-editor", () => {
  it("migrates old Codex handoffs once and validates the inherited session strategy", () => {
    const [provider] = listRuntimeProviderSummaries({ providers: { items: { sample: {
      protocol: "codex", model_capabilities: { chat: {
        auto_compact_mode: "custom", auto_compact_prompt: "write", auto_compact_resume_prompt: "read",
      } },
    } } } });
    const draft = createProviderDraftInput(provider, "sample");
    const chat = draft.modelCapabilityDrafts.chat;
    expect(chat.compactSessionMigrated).toBe(true);
    expect(chat.compactSessionStrategy).toBe("new_session");
    chat.compactSessionStrategy = "";
    const saved = buildProviderRecordFromDraft(draft).record!;
    expect(saved.compact_session_version).toBe(1);
    expect(saved.model_capabilities).not.toHaveProperty("chat.compact_session_strategy");
    const reloaded = createProviderDraftInput({ ...provider, raw: saved }, "sample");
    expect(reloaded.modelCapabilityDrafts.chat.compactSessionStrategy).toBe("");
    draft.modelCapabilityDrafts["*"] = { ...emptyProviderModelDraft(), compactSessionStrategy: "new_session" };
    chat.autoCompactMode = "native";
    expect(buildProviderRecordFromDraft(draft).error).toContain("chat");
    chat.compactSessionStrategy = "codex";
    expect(buildProviderRecordFromDraft(draft).record?.model_capabilities).toMatchObject({
      chat: { compact_session_strategy: "codex", auto_compact_prompt: "write", auto_compact_resume_prompt: "read" },
      "*": { compact_session_strategy: "new_session" },
    });
  });

  it("leaves the Codex title model unset even when Luna is available", () => {
    const luna = "gpt-5.6-luna";
    const [provider] = listRuntimeProviderSummaries({
      providers: { items: { sample: {
        protocol: "codex", default_model: luna, supported_models: [luna, "chat"],
      } } },
    });
    const draft = createProviderDraftInput(provider, "sample");
    expect(draft.sessionTitle).toEqual({ enabled: true, model: "" });
    expect(buildProviderRecordFromDraft(draft).record).not.toHaveProperty("session_title");
    draft.sessionTitle.model = luna;
    expect(buildProviderRecordFromDraft(draft).record?.session_title).toEqual({ enabled: true, model: luna });
  });

  it("defaults to automatic titles and round-trips provider overrides", () => {
    const initial = createProviderDraftInput(null, "sample");
    expect(initial.sessionTitle).toEqual({ enabled: true, model: "" });
    expect(buildProviderRecordFromDraft(createDraft()).record).not.toHaveProperty("session_title");
    const session_title = { enabled: false, model: "mini" };
    const [provider] = listRuntimeProviderSummaries({
      providers: { items: { sample: { session_title } } },
    });
    const draft = createProviderDraftInput(provider, "sample");
    expect(draft.sessionTitle).toEqual(session_title);
    expect(draft.extraJson).not.toContain("session_title");
    expect(buildProviderRecordFromDraft(draft).record?.session_title).toEqual(session_title);
    draft.sessionTitle = { enabled: true, model: "  " };
    expect(buildProviderRecordFromDraft(draft).record).not.toHaveProperty("session_title");
  });

  it("preserves provider-local rules and per-model opt-outs across edits", () => {
    expect(buildProviderRecordFromDraft(createDraft()).record).not.toHaveProperty("privacy");
    const sample = {
      privacy: { inherit_rules: false, rules: [
        { kind: "literal", pattern: " 项目 X ", replacement: "Project" },
        { kind: "regex", pattern: "EMP-[0-9]+", replacement: "" },
      ] },
      model_capabilities: {
        test: { privacy_enabled: true },
        other: { privacy_enabled: false },
      },
    };
    const [provider] = listRuntimeProviderSummaries({ providers: { items: { sample } } });
    const draft = createProviderDraftInput(provider, "sample");
    expect(draft.extraJson).not.toContain("项目 X");
    expect(buildProviderRecordFromDraft(draft).record).toMatchObject(sample);
    draft.modelCapabilityDrafts.test.privacyEnabled = null;
    draft.privacy.rules[0].pattern = "";
    expect(buildProviderRecordFromDraft(draft).error).toBeTruthy();
    draft.privacy.rules[0].pattern = " 项目 X ";
    draft.privacy.inherit_rules = true;
    const saved = buildProviderRecordFromDraft(draft);
    expect(saved.error).toBeNull();
    expect(saved.record?.model_capabilities).toEqual({ other: { privacy_enabled: false } });
    expect(saved.record).not.toHaveProperty("privacy");
  });

  it("preserves Codex WebSocket options when editing unrelated fields", () => {
    for (const supports of [true, false, undefined]) {
      const codex = {
        ...(supports === undefined ? {} : { supports_websockets: supports }),
        websocket: { reuse: true, incremental: false, startup: "off", compression: false },
      };
      const sample = {
        protocol: "codex",
        default_model: "test",
        base_url: "https://example.invalid",
        model_capabilities: { test: { prefer_websockets: false } },
        codex,
      };
      const [provider] = listRuntimeProviderSummaries({ providers: { items: { sample } } });
      const draft = createProviderDraftInput(provider, "sample");
      const saved = buildProviderRecordFromDraft({ ...draft, timeout: "60s" });
      expect(saved.error).toBeNull();
      expect(saved.record?.codex).toStrictEqual(codex);
      expect(saved.record?.model_capabilities).toEqual(sample.model_capabilities);
    }
  });

  it("builds a provider record from the modal draft", () => {
    const result = buildProviderRecordFromDraft(createDraft());

    expect(result.error).toBeNull();
    expect(result.record).toMatchObject({
      enabled: true,
      protocol: "openai",
      base_url: "https://api.deepseek.com",
      api_path: "/v1/chat/completions",
      forward_url: "/v1/chat/completions",
      api_key: "${DEEPSEEK_API_KEY}",
      default_model: "deepseek-chat",
      supported_models: ["deepseek-chat", "deepseek-reasoner"],
      support_types: ["openai", "codex"],
      timeout: "300s",
      truncation_adapter: "openai_local",
      headers: { "x-org": "runtime" },
      model_mappings: { "*": "deepseek-chat" },
      retries: 3,
    });
  });

  it("includes provider-level proxy override when configured", () => {
    const result = buildProviderRecordFromDraft(
      createDraft({
        proxyEnabled: true,
        proxyHttp: "http://127.0.0.1:10810",
        proxyHttps: "socks5://127.0.0.1:10811",
        proxyNoProxy: "localhost,127.0.0.1",
      }),
    );

    expect(result.error).toBeNull();
    expect(result.record).toMatchObject({
      proxy: {
        enabled: true,
        http: "http://127.0.0.1:10810",
        https: "socks5://127.0.0.1:10811",
        no_proxy: "localhost,127.0.0.1",
      },
    });
  });

  it("omits timeout key when the timeout input is cleared", () => {
    const result = buildProviderRecordFromDraft(createDraft({ timeout: "" }));

    expect(result.error).toBeNull();
    expect(result.record).not.toHaveProperty("timeout");
  });

  it("keeps raw timeout string preserving whitespace trimming", () => {
    const result = buildProviderRecordFromDraft(
      createDraft({ timeout: "  90s  " }),
    );

    expect(result.error).toBeNull();
    expect(result.record).toMatchObject({ timeout: "90s" });
  });

  it("rejects invalid provider JSON fields", () => {
    const result = buildProviderRecordFromDraft(
      createDraft({
        headersJson: "[1,2,3]",
      }),
    );

    expect(result.record).toBeNull();
    expect(result.error).toContain("headers");
  });

  it("includes site type and account cache fields from the draft", () => {
    const result = buildProviderRecordFromDraft(
      createDraft({
        siteType: "sub2api",
        siteTypeConfidence: "high",
        siteTypeDetectedAt: "2026-07-29T00:00:00Z",
        siteTypeScores: { sub2api: 3, newapi: 1 },
        accountAuthRef: "deepseek-account",
        account: {
          source: "sub2api",
          mode: "wallet",
          currency: "USD",
          wallet_balance: 12.5,
          fetched_at: "2026-07-29T00:01:00Z",
        },
      }),
    );

    expect(result.error).toBeNull();
    expect(result.record).toMatchObject({
      site_type: "sub2api",
      site_type_confidence: "high",
      site_type_detected_at: "2026-07-29T00:00:00Z",
      site_type_scores: { sub2api: 3, newapi: 1 },
      account_auth_ref: "deepseek-account",
      account: {
        source: "sub2api",
        mode: "wallet",
        currency: "USD",
        wallet_balance: 12.5,
        fetched_at: "2026-07-29T00:01:00Z",
      },
    });
  });

  it("serializes per-model capability drafts into model_capabilities", () => {
    const result = buildProviderRecordFromDraft(
      createDraft({
        modelCapabilityDrafts: {
          "deepseek-chat": {
            ...emptyProviderModelDraft(),
            maxContextTokensText: "128000",
            autoCompactRoundMode: "request",
            autoCompactRoundLimitText: "10",
            autoCompactMode: "native",
            inputModalities: ["text", "image"],
            replayReasoningContent: true,
          },
          "deepseek-reasoner": {
            ...emptyProviderModelDraft(),
            reasoningModel: true,
            autoCompactMode: "custom",
            autoCompactPrompt: "  记录目标\n进度到 notes/next.md\n",
            autoCompactResumePrompt: "读取 notes/next.md",
            reasoningEffortsText: "low, high",
            reasoningEffortBudgetsText: "high: 32768",
          },
          unconfigured: emptyProviderModelDraft(),
        },
      }),
    );

    expect(result.error).toBeNull();
    expect(result.record?.model_capabilities).toEqual({
      "deepseek-chat": {
        max_context_tokens: 128000,
        auto_compact_round_mode: "request",
        auto_compact_round_limit: 10,
        auto_compact_mode: "native",
        input_modalities: ["text", "image"],
        replay_reasoning_content: true,
      },
      "deepseek-reasoner": {
        reasoning_model: true,
        auto_compact_mode: "custom",
        auto_compact_prompt: "  记录目标\n进度到 notes/next.md\n",
        auto_compact_resume_prompt: "读取 notes/next.md",
        reasoning_efforts: ["low", "high"],
        reasoning_effort_budgets: { high: 32768 },
      },
    });
  });

  it.each([[" ", "{{file}}"], ["write", " \n"]])("rejects incomplete custom handoff prompts", (prompt, resume) => {
    const result = buildProviderRecordFromDraft(createDraft({
      modelCapabilityDrafts: {
        "deepseek-chat": {
          ...emptyProviderModelDraft(),
          autoCompactMode: "custom",
          autoCompactPrompt: prompt,
          autoCompactResumePrompt: resume,
        },
      },
    }));
    expect(result.record).toBeNull();
    expect(result.error).toContain("deepseek-chat");
  });

  it.each(["-1", "2.5", "1e20"])("rejects invalid count threshold %s", (limit) => {
    const result = buildProviderRecordFromDraft(
      createDraft({
        modelCapabilityDrafts: {
          "deepseek-chat": {
            ...emptyProviderModelDraft(),
            autoCompactRoundMode: "request",
            autoCompactRoundLimitText: limit,
          },
        },
      }),
    );
    expect(result.record).toBeNull();
    expect(result.error).toContain("deepseek-chat");
  });

  it("blocks saving incomplete or invalid User-Agent model settings", () => {
    const incomplete = buildProviderRecordFromDraft(
      createDraft({
        modelCapabilityDrafts: {
          "deepseek-chat": {
            ...emptyProviderModelDraft(),
            userAgentMode: "codex",
            codexVersion: "0.112",
          },
        },
      }),
    );
    expect(incomplete.record).toBeNull();
    expect(incomplete.error).toContain("User-Agent");

    const missingCustom = buildProviderRecordFromDraft(
      createDraft({
        modelCapabilityDrafts: {
          "deepseek-chat": {
            ...emptyProviderModelDraft(),
            userAgentMode: "custom",
          },
        },
      }),
    );
    expect(missingCustom.record).toBeNull();
    expect(missingCustom.error).toContain("User-Agent");
  });

  it("writes explicit inherit and only the selected UA group", () => {
    const result = buildProviderRecordFromDraft(
      createDraft({
        modelCapabilityDrafts: {
          inherit: {
            ...emptyProviderModelDraft(),
            userAgentMode: "inherit",
            userAgent: "stale",
            codexVersion: "stale",
          },
          codex: {
            ...emptyProviderModelDraft(),
            userAgentMode: "codex",
            codexVersion: " 0.112.0 ",
          },
          custom: {
            ...emptyProviderModelDraft(),
            userAgentMode: "custom",
            userAgent: " 0.112.0 ",
          },
        },
      }),
    );

    expect(result.error).toBeNull();
    expect(result.record?.model_capabilities).toEqual({
      inherit: { user_agent_mode: "inherit" },
      codex: { user_agent_mode: "codex", codex_version: "0.112.0" },
      custom: { user_agent_mode: "custom", user_agent: "0.112.0" },
    });
  });
});
