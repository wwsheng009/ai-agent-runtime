// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { i18n } from "@/i18n";
import { buildProviderRecordFromDraft } from "../runtime-provider-domain-form-utils";
import { createProviderDraftInput } from "./draft-utils";
import {
  mergeProviderModelDraft, providerModelDraftFromCapabilityFields as read,
  providerModelDraftToSpec as spec, providerModelDraftsFromRecord,
} from "./model-capability-draft";
import { Harness } from "./provider-model-editor-harness";
import { summarizeProviderModelDraft } from "./model-capability-summary";
import { withRequestLimit } from "./session-policy";

const base = { compact_session_strategy: "new_session", auto_compact_call_limit: 95,
  auto_compact_call_reserve: 5, session_requirements: { require_system_instruction: true } };

afterEach(() => vi.unstubAllGlobals());

it.each(["turn", "request"])("round-trips %s without inventing a lifetime limit on refresh", (mode) => {
  const saved = { auto_compact_round_mode: mode, auto_compact_round_limit: 8,
    auto_compact_message_limit: 0, session_requirements: { min_paired_tool_calls: 0, require_system_instruction: false } };
  const refreshed = mergeProviderModelDraft(read(saved), read(base));
  expect(spec(refreshed)).toEqual(saved);
  refreshed.policy = { auto_compact_message_limit: "", require_system_instruction: "" };
  expect(spec(refreshed)).toEqual({ auto_compact_round_mode: mode, auto_compact_round_limit: 8 });
  expect(spec(read({ session_requirements: { require_system_instruction: false } })))
    .toEqual({ session_requirements: { require_system_instruction: false } });
});

it("blocks invalid effective policies in the actual provider save path", () => {
  const draft = createProviderDraftInput(null, "");
  draft.protocol = "codex";
  const save = (card: Record<string, unknown>) => {
    draft.modelCapabilityDrafts = providerModelDraftsFromRecord({ "*": base, sample: card });
    return buildProviderRecordFromDraft(draft);
  };
  for (const card of [
    { auto_compact_call_limit: 5 }, { auto_compact_call_reserve: -1 }, { auto_compact_message_limit: 1.5 },
    { compact_session_strategy: "codex" }, { auto_compact_mode: "native" },
    { session_requirements: { min_history_assistant_messages: 90 } },
  ]) expect(save(card).error).toContain("sample");
  expect(save({ auto_compact_call_limit: 0 }).record?.model_capabilities).toEqual({ "*": base, sample: { auto_compact_call_limit: 0 } });
  draft.protocol = "openai";
  expect(save({}).record).toBeNull();
});

it("only moves an effective legacy threshold when a positive request limit needs its slot", () => {
  const old = { auto_compact_round_mode: "turn", auto_compact_round_limit: 37, future_field: "keep" };
  const requests = { auto_compact_round_mode: "request", auto_compact_round_limit: 12, future_field: "keep" };
  const draft = read(old);
  for (const raw of ["", "0"]) expect(spec(withRequestLimit(draft, undefined, raw))).toEqual(old);
  expect(spec(withRequestLimit(draft, undefined, "12"))).toEqual({ ...requests, auto_compact_message_limit: 37 });
  for (const count of [0, 23]) {
    const override = { auto_compact_message_limit: count };
    expect(spec(withRequestLimit(draft, read(override), "12"))).toEqual(requests);
    expect(spec(withRequestLimit(read({ ...old, ...override }), undefined, "12"))).toEqual({ ...requests, ...override });
    expect(summarizeProviderModelDraft(draft, read(override)).messageLimit).toBe(count);
    expect(summarizeProviderModelDraft(read({ ...old, ...override })).messageLimit).toBe(count);
  }
  expect(summarizeProviderModelDraft(read({}), draft).messageLimit).toBe(37);
  expect(summarizeProviderModelDraft(read({ max_tokens: 100 }), draft).messageLimit).toBe(0);
  expect(spec(draft)).toEqual(old);
});

it("previews inherited thresholds, applies both templates and keeps per-model changes", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("fetch", async () => Response.json({ nativeMode: "off" }));
  const el = document.createElement("div");
  const root = createRoot(el);
  const click = async (selector: string) => act(async () => { el.querySelector<HTMLButtonElement>(selector)!.click(); });
  const calls = () => el.querySelector<HTMLInputElement>('[name="auto_compact_call_limit"]')!;
  async function open(model: string) {
    await click(`[data-model-row="${model}"] [data-model-select]`);
    await click("[data-policy-open]");
  }
  try {
    const alpha = read({ auto_compact_round_mode: "request", auto_compact_round_limit: 31, auto_compact_message_limit: 42 });
    act(() => root.render(<Harness codex models={["alpha", "beta"]} drafts={{ "*": read(base), alpha }} />));
    await open("alpha");
    expect(Array.from(el.querySelectorAll<HTMLElement>("[data-policy-section]"), node => node.dataset.policySection))
      .toEqual(["conditions", "method", "checks", "prompts"]);
    expect(el.querySelector('[data-policy-section="conditions"][aria-current="page"]')).not.toBeNull();
    expect(calls().closest("fieldset")?.querySelector("legend")?.textContent)
      .toBe(i18n.t("runtimeConfig:editor.providers.models.editor.fields.policy.budget"));
    expect(calls().placeholder).toContain("95");
    expect(calls().placeholder).toContain("*");
    for (const key of ["preset", "template"] as const) {
      if (key === "template") await click('[data-policy-section="checks"]');
      const label = i18n.t(`runtimeConfig:editor.providers.models.editor.fields.policy.${key}`);
      act(() => Array.from(el.querySelectorAll("button")).find((b) => b.textContent === label)!.click());
    }
    expect(el.querySelector('[data-policy-panel] [role="status"] dd')?.textContent).toMatch(/31.*42.*75.*90/);
    await click("[data-policy-apply]");
    await open("beta");
    expect(calls().value).toBe("");
    await click("[data-policy-cancel]");
    await open("alpha");
    expect(calls().value).toBe("95");
    expect(el.querySelector<HTMLInputElement>('[name="auto_compact_message_limit"]')?.value).toBe("42");
    await click('[data-policy-section="checks"]');
    expect(el.querySelector<HTMLInputElement>('[name="min_history_assistant_messages"]')?.value).toBe("15");
    await click("[data-policy-reset]");
    expect(calls().value).toBe("");
    await click("[data-policy-cancel]");
    await click("[data-policy-open]");
    expect(calls().value).toBe("95");
  } finally { act(() => root.unmount()); }
});
