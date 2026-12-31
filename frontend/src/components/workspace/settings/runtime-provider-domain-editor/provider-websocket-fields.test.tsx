// @vitest-environment jsdom
import { act, type SetStateAction } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

import { i18n } from "@/i18n";
import type { zhRuntimeConfigEditorProviders } from "@/i18n/resources/zh-CN/runtime-config/editor-providers";
import { listRuntimeProviderSummaries } from "../runtime-provider-config-utils";
import {
  buildProviderRecordFromDraft,
  type ProviderDraftInput,
} from "../runtime-provider-domain-form-utils";
import { createProviderDraftInput } from "./draft-utils";
import { ProviderCodexFields } from "./provider-websocket-fields";

const t = i18n.getFixedT(null, "runtimeConfig", "editor.providers.websocket");
type Label = keyof typeof zhRuntimeConfigEditorProviders.providers.websocket;
let host: HTMLDivElement;
let root: ReturnType<typeof createRoot>;
let draft: ProviderDraftInput;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  HTMLElement.prototype.scrollIntoView = vi.fn();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

function open(sample: Record<string, unknown>, extra?: string) {
  const [provider] = listRuntimeProviderSummaries({
    providers: { items: { sample: { protocol: "codex", ...sample } } },
  });
  const initial = createProviderDraftInput(provider, "sample");
  if (extra !== undefined) initial.extraJson = extra;
  function setDraft(update: SetStateAction<ProviderDraftInput>) {
    draft = typeof update === "function" ? update(draft) : update;
    root.render(<ProviderCodexFields draft={draft} setDraft={setDraft} />);
  }
  act(() => setDraft(initial));
}

const save = () => buildProviderRecordFromDraft(draft).record!;
const button = (key: Label) =>
  host.querySelector<HTMLButtonElement>(`button[aria-label="${t(key)}"]`)!;
function choose(key: Label, label: Label) {
  chooseOption(button(key), t(label));
}

function chooseOption(trigger: HTMLButtonElement, text: string) {
  act(() => trigger.click());
  const item = [...document.querySelectorAll<HTMLElement>('[role="option"]')]
    .find((item) => item.textContent === text);
  act(() => item!.click());
}

it("round-trips the Codex compaction protocol independently of HTTP, advanced fields and model capabilities", () => {
  const protocol = i18n.getFixedT(null, "runtimeConfig", "editor.providers.remoteCompaction");
  const select = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${protocol("label")}"]`)!;
  const codex = { request_profile: "cli", supports_websockets: false, websocket: { reuse: false } };
  const capabilities = { sample: { supports_remote_compact: true, auto_compact_mode: "auto" } };
  open({ codex, model_capabilities: capabilities });
  expect(select().textContent).toBe(protocol("default"));
  expect(save().codex).toEqual(codex);
  chooseOption(select(), protocol("v2"));
  expect(JSON.parse(draft.extraJson).codex).toEqual({ ...codex, remote_compaction: "v2" });
  expect(save().model_capabilities).toEqual(capabilities);
  open(save());
  expect(select().textContent).toBe(protocol("v2"));
  choose("transport", "prefer");
  expect(save().codex).toMatchObject({ remote_compaction: "v2", supports_websockets: true });
  chooseOption(select(), protocol("v1"));
  expect(save().codex).toMatchObject({ remote_compaction: "v1" });
  open(save());
  expect(select().textContent).toBe(protocol("v1"));
  chooseOption(select(), protocol("default"));
  expect(save().codex).toEqual({ ...codex, supports_websockets: true });
  open({}, '{"codex":{"remote_compaction":"v2"}}');
  expect(select().textContent).toBe(protocol("v2"));
  chooseOption(select(), protocol("default"));
  expect(save()).not.toHaveProperty("codex");
});

it("shows Codex WebSocket defaults without persisting them, and clears overrides", () => {
  open({});
  for (const [field, label] of [
    ["transport", "auto"], ["reuse", "reuseDefault"],
    ["incremental", "deltaDefault"], ["startup", "warmDefault"],
  ] as const) {
    expect(button(field).textContent).toBe(t(label));
  }
  expect(save()).not.toHaveProperty("codex");
  choose("transport", "prefer");
  choose("incremental", "full");
  choose("startup", "off");
  const saved = save();
  expect(saved.codex).toEqual({
    supports_websockets: true, websocket: { incremental: false, startup: "off" },
  });
  open(saved);
  expect(button("incremental").textContent).toBe(t("full"));
  expect(button("startup").textContent).toBe(t("off"));
  choose("transport", "auto");
  choose("incremental", "deltaDefault");
  choose("startup", "warmDefault");
  expect(save()).not.toHaveProperty("codex");
});

it("keeps advanced options and disables dependent choices when reuse or WS is off", () => {
  const advanced = { compression: false, connect_timeout: "5s", custom: 3 };
  const codex = { identity_mode: "headers", websocket: advanced };
  open({ codex, other: true });
  choose("startup", "connect");
  choose("incremental", "delta");
  choose("transport", "http");
  expect(button("reuse").disabled).toBe(true);
  expect(save().codex).toEqual({
    ...codex, supports_websockets: false,
    websocket: { ...advanced, incremental: true, startup: "connect" },
  });
  choose("transport", "auto");
  choose("reuse", "single");
  expect(button("incremental").disabled).toBe(true);
  expect(button("startup").disabled).toBe(true);
  expect(button("startup").textContent).toBe(t("inactive"));
  expect(save().codex).toEqual({ ...codex, websocket: { ...advanced, reuse: false } });
  choose("reuse", "reuseDefault");
  expect(save()).toMatchObject({ codex, other: true });
  expect(button("startup").textContent).toBe(t("warmDefault"));
});

it("leaves invalid advanced JSON untouched", () => {
  open({}, "{");
  expect(host.querySelector('[role="alert"]')?.textContent).toBe(t("invalidJson"));
  expect(draft.extraJson).toBe("{");
  expect(buildProviderRecordFromDraft(draft).error).toBeTruthy();
});
