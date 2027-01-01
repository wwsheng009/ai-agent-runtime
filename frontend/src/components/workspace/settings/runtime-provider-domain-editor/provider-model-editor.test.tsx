// @vitest-environment jsdom

// 模型能力编辑器交互回归：手动增删模型、撤销、逐模型详情编辑与摘要 chip。
// 交互走真实受控回流（Harness 把 onChange 写回 state），覆盖组件与调用方契约。

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { i18n } from "@/i18n";

import {
  buildProviderModelCapabilitiesRecord,
  emptyProviderModelDraft,
  providerModelDraftFromCapabilityFields,
  providerModelDraftsFromRecord,
} from "./model-capability-draft";
import { ProviderModelEditor } from "./provider-model-editor";
import { Harness } from "./provider-model-editor-harness";

const t = i18n.getFixedT(null, "runtimeConfig") as unknown as (
  key: string,
  options?: Record<string, unknown>,
) => string;

function findButton(container: HTMLElement, label: string) {
  return Array.from(container.querySelectorAll("button")).find((button) =>
    (button.textContent ?? "").includes(label),
  );
}

function findButtonByAriaLabel(container: HTMLElement, label: string) {
  return Array.from(container.querySelectorAll("button")).find(
    (button) => button.getAttribute("aria-label") === label,
  );
}

function findModelRow(container: HTMLElement, model: string) {
  return Array.from(
    container.querySelectorAll<HTMLButtonElement>("button[aria-pressed]"),
  ).find((button) => (button.textContent ?? "").includes(model));
}

function setInputValue(input: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(
    Object.getPrototypeOf(input),
    "value",
  )?.set;
  setter?.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

describe("ProviderModelEditor", () => {
  let container: HTMLDivElement;
  let root: Root | null;
  const click = (selector: string) => act(() => container.querySelector<HTMLButtonElement>(selector)!.click());
  const section = (name: string) => click(`[data-policy-section="${name}"]`);

  beforeEach(() => {
    vi.stubGlobal("fetch", async () => Response.json({ nativeMode: "off" }));
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  });

  afterEach(() => {
    if (root) {
      act(() => root?.unmount());
    }
    container.remove();
    vi.unstubAllGlobals();
  });

  it("limits session selection to Codex and flags native incompatibility without changing the mode", async () => {
    const drafts = providerModelDraftsFromRecord({ sample: { auto_compact_mode: "native" }, "*": { compact_session_strategy: "codex" } });
    const fields = "editor.providers.models.editor.fields";
    const selector = () => findButtonByAriaLabel(container, t(`${fields}.compactSession`));
    act(() => root?.render(<Harness models={["sample"]} drafts={drafts} />));
    await act(async () => { findModelRow(container, "sample")!.click(); });
    click("[data-policy-open]");
    expect(container.querySelector('[name="auto_compact_message_limit"]')).not.toBeNull();
    expect(container.querySelector('[name="auto_compact_call_limit"], [name="auto_compact_assistant_turn_limit"]')).toBeNull();
    expect(container.textContent).not.toContain(t(`${fields}.policy.preset`));
    section("method");
    expect(selector()).toBeUndefined();
    act(() => root?.render(<Harness codex models={["sample"]} drafts={drafts} />));
    expect(selector()?.textContent).toContain("*");
    act(() => selector()!.click());
    const option = Array.from(document.querySelectorAll<HTMLElement>('[role="option"]'))
      .find((item) => item.textContent?.startsWith(t(`${fields}.compactSessionNew`)));
    act(() => option!.click());
    expect(container.textContent).toContain(t(`${fields}.compactSessionInvalid`));
    expect(container.querySelector<HTMLButtonElement>("[data-policy-apply]")!.disabled).toBe(true);
    expect(findButtonByAriaLabel(container, t(`${fields}.autoCompactMode`))?.textContent).toContain(t(`${fields}.autoCompactModeNative`));
  });

  it("ignores a late policy response after a focus refresh locks native search", async () => {
    let finishInitial!: (response: Response) => void;
    const initial = new Promise<Response>((resolve) => { finishInitial = resolve; });
    vi.stubGlobal("fetch", vi.fn()
      .mockReturnValueOnce(initial)
      .mockResolvedValueOnce(Response.json({ nativeMode: "adapters_only" })));
    act(() => root?.render(<Harness models={["sample"]} />));
    await act(async () => { findModelRow(container, "sample")!.click(); });
    await act(async () => { window.dispatchEvent(new Event("focus")); });
    const locked = t("editor.providers.models.editor.fields.searchLocked");
    expect(container.textContent).toContain(locked);
    await act(async () => { finishInitial(Response.json({ nativeMode: "prefer" })); });
    expect(container.textContent).toContain(locked);
  });

  it("shows the inherited policy and preserves the model override while locked", async () => {
    let nativeMode = "prefer";
    vi.stubGlobal("fetch", async () => nativeMode === "error"
      ? Response.json({ message: "offline" }, { status: 500 })
      : Response.json({ nativeMode }));
    const fields = "editor.providers.models.editor.fields";
    const search = i18n.getFixedT(null, "settings");
    async function refresh(mode: string) {
      nativeMode = mode;
      await act(async () => { window.dispatchEvent(new Event("focus")); });
    }
    act(() => root?.render(<Harness models={["sample"]} />));
    await act(async () => { findModelRow(container, "sample")!.click(); });
    const select = Array.from(container.querySelectorAll("select")).find(
      (el) => el.options[1]?.text === t(`${fields}.searchPrefer`),
    )!;
    const hint = document.getElementById(select.getAttribute("aria-describedby")!)!;
    expect(select.value).toBe("");
    expect(select.options[0].text).toContain(search("webSearch.policy.prefer.label"));
    expect(hint.textContent).toBe(t(`${fields}.searchInheritHint`));
    act(() => {
      select.value = "true";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(hint.textContent).toBe(t(`${fields}.searchPreferHint`));
    await refresh("adapters_only");
    expect(select.disabled).toBe(true);
    expect(select.value).toBe("true");
    expect(hint.textContent).toBe(t(`${fields}.searchLocked`));
    await refresh("error");
    expect(select.disabled).toBe(true);
    expect(hint.textContent).toBe(t(`${fields}.searchUnavailable`));
    await refresh("off");
    expect(select.disabled).toBe(false);
    expect(select.value).toBe("true");
    expect(select.options[0].text).toContain(search("webSearch.policy.off.label"));
    act(() => {
      select.value = "false";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(hint.textContent).toBe(t(`${fields}.searchExternalHint`));
  });

  it("renders summary chips and pins the default model", () => {
    act(() =>
      root?.render(
        <Harness
          defaultModel="gpt-4o"
          drafts={{
            "gpt-4o": {
              ...emptyProviderModelDraft(),
              reasoningModel: true,
              maxContextTokensText: "128000",
            },
          }}
          models={["gpt-4o", "o3"]}
        />,
      ),
    );

    expect(container.textContent).toContain("ctx 128K");
    expect(container.textContent).toContain(
      t("editor.providers.models.editor.defaultBadge"),
    );
    // 列表头摘要：已配置计数与「未配置」行弱化配套（不改旧文案语义）。
    expect(container.textContent).toContain(
      t("editor.providers.models.editor.configuredCount", {
        configured: "1",
        total: "2",
      }),
    );
    // 默认模型固定：不提供移除按钮。
    expect(
      findButtonByAriaLabel(
        container,
        t("editor.providers.models.editor.removeTitle", { model: "gpt-4o" }),
      ),
    ).toBeUndefined();
  });

  it("adds multiple models from one paste and reports duplicates", async () => {
    act(() => root?.render(<Harness models={["gpt-4o"]} />));

    const addInput = Array.from(container.querySelectorAll("input")).find(
      (input) =>
        input.getAttribute("placeholder") ===
        t("editor.providers.models.editor.addPlaceholder"),
    ) as HTMLInputElement;
    expect(addInput).toBeTruthy();
    act(() => setInputValue(addInput, "o3, new-model"));

    const addButton = findButton(
      container,
      t("editor.providers.models.editor.add"),
    );
    await act(async () => { addButton?.click(); });

    const rows = Array.from(
      container.querySelectorAll<HTMLButtonElement>("button[aria-pressed]"),
    ).map((button) => button.textContent ?? "");
    expect(rows.some((text) => text.includes("o3"))).toBe(true);
    expect(rows.some((text) => text.includes("new-model"))).toBe(true);
    // 新添加的首个模型自动展开详情面板。
    expect(container.textContent).toContain("o3");

    const nextAddInput = Array.from(container.querySelectorAll("input")).find(
      (input) =>
        input.getAttribute("placeholder") ===
        t("editor.providers.models.editor.addPlaceholder"),
    ) as HTMLInputElement;
    act(() => setInputValue(nextAddInput, "o3"));
    act(() =>
      findButton(container, t("editor.providers.models.editor.add"))?.dispatchEvent(
        new MouseEvent("click", { bubbles: true }),
      ),
    );
    expect(container.textContent).toContain(
      t("editor.providers.models.editor.addDuplicate", { models: "o3" }),
    );
  });

  it("removes a model with its draft and restores both via undo", () => {
    act(() =>
      root?.render(
        <Harness
          drafts={{
            "o3": {
              ...emptyProviderModelDraft(),
              maxContextTokensText: "128000",
            },
          }}
          models={["gpt-4o", "o3"]}
        />,
      ),
    );

    act(() =>
      findButtonByAriaLabel(
        container,
        t("editor.providers.models.editor.removeTitle", { model: "o3" }),
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true })),
    );
    expect(
      Array.from(
        container.querySelectorAll<HTMLButtonElement>("button[aria-pressed]"),
      ).some((button) => (button.textContent ?? "").includes("o3")),
    ).toBe(false);
    expect(container.textContent).toContain(
      t("editor.providers.models.editor.removed", {
        model: "o3",
        configured: t("editor.providers.models.editor.removedConfigured"),
      }),
    );

    act(() =>
      findButton(container, t("editor.providers.models.editor.undo"))?.dispatchEvent(
        new MouseEvent("click", { bubbles: true }),
      ),
    );
    const restoredRow = findModelRow(container, "o3");
    expect(restoredRow).toBeTruthy();
    // 草稿一并恢复：摘要 chip 仍是移除前的 ctx 128K。
    expect(restoredRow?.textContent).toContain("ctx 128K");
  });

  it("edits a per-model field from the detail panel", async () => {
    act(() => root?.render(<Harness models={["o3"]} />));

    await act(async () => { findModelRow(container, "o3")?.click(); });
    const contextInput = Array.from(container.querySelectorAll("input")).find(
      (input) => input.getAttribute("placeholder") === "128000",
    ) as HTMLInputElement;
    expect(contextInput).toBeTruthy();
    act(() => setInputValue(contextInput, "32000"));

    const row = findModelRow(container, "o3");
    expect(row?.textContent).toContain("ctx 32K");
  });

  it("switches privacy for one model without changing its neighbor", async () => {
    HTMLElement.prototype.scrollIntoView = vi.fn();
    act(() => root?.render(<Harness models={["private", "ordinary"]} />));
    await act(async () => { findModelRow(container, "private")!.click(); });
    const control = () => findButtonByAriaLabel(container, t("editor.providers.privacy.title"))!;
    for (const key of ["on", "off", "inherit"]) {
      act(() => control().click());
      const label = t(`editor.providers.privacy.${key}`);
      const option = Array.from(document.querySelectorAll<HTMLElement>('[role="option"]'))
        .find((item) => item.textContent === label)!;
      act(() => option.click());
      expect(control().textContent).toBe(label);
      await act(async () => { findModelRow(container, "ordinary")!.click(); });
      expect(control().textContent).toBe(t("editor.providers.privacy.inherit"));
      await act(async () => { findModelRow(container, "private")!.click(); });
      expect(control().textContent).toBe(label);
    }
  });

  it("reopens each Codex WebSocket choice from the saved model capabilities", async () => {
    HTMLElement.prototype.scrollIntoView = vi.fn();
    const fields = "editor.providers.models.editor.fields";
    let saved: Record<string, unknown> = {};
    const transport = () =>
      findButtonByAriaLabel(container, t(`${fields}.preferWebsockets`))!;
    async function reopen(key: string) {
      act(() => root?.render(
        <ProviderModelEditor
          key={key}
          onEditPolicy={vi.fn()}
          defaultModel=""
          models={["sample"]}
          drafts={providerModelDraftsFromRecord(saved)}
          onChange={({ drafts }) => { saved = buildProviderModelCapabilitiesRecord(drafts); }}
        />,
      ));
      await act(async () => { findModelRow(container, "sample")!.click(); });
    }
    await reopen("initial");
    expect(transport()?.textContent).toBe(t(`${fields}.preferWebsocketsUnset`));
    for (const [choice, value] of [
      ["preferWebsocketsToggle", true],
      ["preferWebsocketsHttp", false],
      ["preferWebsocketsUnset", null],
    ] as const) {
      const label = t(`${fields}.${choice}`);
      act(() => transport().click());
      const option = Array.from(document.querySelectorAll<HTMLElement>('[role="option"]'))
        .find((item) => item.textContent === label)!;
      act(() => option.click());
      expect(saved).toEqual(value === null ? {} : { sample: { prefer_websockets: value } });
      await reopen(choice);
      expect(transport().textContent).toBe(label);
    }
  });

  it("applies independent request/message triggers and preserves custom prompts across sections", async () => {
    HTMLElement.prototype.scrollIntoView = vi.fn();
    const key = "editor.providers.models.editor";
    const fields = `${key}.fields`;
    const draft = providerModelDraftFromCapabilityFields({
      auto_compact_round_mode: "request",
      auto_compact_round_limit: 8,
      auto_compact_mode: "native",
    });
    act(() => root?.render(<Harness models={["o3", "legacy"]} drafts={{ o3: draft }} />));
    const limit = () => container.querySelector<HTMLInputElement>('[name="auto_compact_round_limit"]')!;
    const messages = () => container.querySelector<HTMLInputElement>('[name="auto_compact_message_limit"]')!;
    const compactMode = () =>
      findButtonByAriaLabel(container, t(`${fields}.autoCompactMode`))!;
    const nativeMode = t(`${fields}.autoCompactModeNative`);
    const inheritMode = t(`${fields}.autoCompactModeInherit`);
    function chooseCompactMode(option: string) {
      act(() => compactMode().click());
      const item = Array.from(document.querySelectorAll<HTMLElement>('[role="option"]'))
        .find((el) => el.textContent?.startsWith(option))!;
      act(() => item.click());
    }
    await act(async () => { findModelRow(container, "legacy")!.click(); });
    expect(limit()).toBeNull();
    click("[data-policy-open]");
    expect(limit().value).toBe("");
    click("[data-policy-cancel]");
    act(() => findModelRow(container, "o3")!.click());
    click("[data-policy-open]");
    expect(limit().value).toBe("8");
    expect(container.textContent).toContain(t(`${fields}.autoCompactRoundRequestHint`));
    expect(container.textContent).toContain(t(`${fields}.autoCompactRoundTurnHint`));
    section("method");
    expect(compactMode().textContent).toBe(nativeMode);
    expect(container.textContent).toContain(
      t(`${fields}.autoCompactModeNativeDescription`),
    );
    const nativeGate = findButtonByAriaLabel(container, t(`${fields}.supportsRemoteCompact`))!;
    expect(nativeGate.textContent).toBe(inheritMode);
    act(() => nativeGate.click());
    const off = Array.from(document.querySelectorAll<HTMLElement>('[role="option"]'))
      .find((el) => el.textContent === t(`${fields}.nativeDisabled`))!;
    act(() => off.click());
    expect(container.textContent).toContain(t(`${fields}.nativeDisabledHint`));
    expect(compactMode().textContent).toBe(nativeMode);
    section("conditions");
    expect(findModelRow(container, "o3")?.textContent).toContain(
      t(`${key}.chipCompactRequests`, { rounds: "8" }),
    );
    act(() => setInputValue(messages(), "8"));
    act(() => setInputValue(limit(), "2.5"));
    expect(limit().getAttribute("aria-invalid")).toBe("true");
    expect(container.querySelector<HTMLButtonElement>("[data-policy-apply]")!.disabled).toBe(true);
    act(() => setInputValue(limit(), "12"));
    const chip = t(`${key}.chipCompactRequests`, { rounds: "12" });
    expect(findModelRow(container, "o3")?.textContent).not.toContain(chip);
    click("[data-policy-apply]");
    expect(findModelRow(container, "o3")?.textContent).toContain(t(`${key}.chipCompactRounds`, { rounds: "8" }));
    expect(findModelRow(container, "o3")?.textContent).toContain(chip);
    click("[data-policy-open]");
    act(() => setInputValue(limit(), "0"));
    click("[data-policy-apply]");
    expect(findModelRow(container, "o3")?.textContent).not.toContain(chip);
    expect(findModelRow(container, "o3")?.textContent).toContain(
      t(`${key}.chipCompactModeNative`),
    );
    click("[data-policy-open]");
    section("method");
    chooseCompactMode(t(`${fields}.autoCompactModeCustom`));
    section("prompts");
    expect(container.textContent).toContain(t(`${fields}.autoCompactPrompt`));
    expect(container.textContent).toContain("./.tmp/{{file}}");
    const prompts = () => ["autoCompactPromptExample", "autoCompactResumeExample"].map(
      (key) => container.querySelector<HTMLTextAreaElement>(`textarea[placeholder="${t(`${fields}.${key}`)}"]`)!,
    );
    expect(prompts().map((field) => field.value)).toEqual([
      t(`${fields}.autoCompactPromptExample`),
      t(`${fields}.autoCompactResumeExample`),
    ]);
    expect(prompts()[0].value).not.toMatch(/\bwrite\b/i);
    expect(prompts()[0].value).toContain("./.tmp/{{file}}");
    expect(prompts()[1].value).toContain("./.tmp/{{file}}");
    act(() => setInputValue(prompts()[0], "Write notes/next.md"));
    act(() => setInputValue(prompts()[1], "Read notes/next.md"));
    section("method");
    chooseCompactMode(inheritMode);
    chooseCompactMode(t(`${fields}.autoCompactModeCustom`));
    section("prompts");
    expect(prompts().map((field) => field.value)).toEqual(["Write notes/next.md", "Read notes/next.md"]);
    section("method");
    chooseCompactMode(inheritMode);
    expect(compactMode().textContent).toBe(inheritMode);
    section("prompts");
    expect(prompts()[0]).toBeNull();
    click("[data-policy-apply]");
    expect(findModelRow(container, "o3")?.textContent).not.toContain(
      t(`${key}.chipCompactModeNative`),
    );
    expect(findModelRow(container, "o3")?.textContent).toContain(t(`${key}.chipCompactRounds`, { rounds: "8" }));
  });

  it("toggles a modality chip on the detail panel", async () => {
    act(() => root?.render(<Harness models={["o3"]} />));

    await act(async () => { findModelRow(container, "o3")?.click(); });
    const imageChip = Array.from(
      container.querySelectorAll<HTMLButtonElement>("button[aria-pressed]"),
    ).find((button) => button.textContent?.trim() === "image" && !button.hasAttribute("aria-label"));
    expect(imageChip).toBeTruthy();
    act(() =>
      imageChip?.dispatchEvent(new MouseEvent("click", { bubbles: true })),
    );
    expect(imageChip?.getAttribute("aria-pressed")).toBe("true");
    expect(findModelRow(container, "o3")?.textContent).toContain("image");
  });

  it("navigates model rows with arrow keys and opens with Enter", async () => {
    act(() => root?.render(<Harness models={["gpt-4o", "o3", "claude"]} />));

    // roving tabindex：只有当前行在 Tab 顺序里。
    expect(findModelRow(container, "gpt-4o")?.getAttribute("tabindex")).toBe("0");
    expect(findModelRow(container, "o3")?.getAttribute("tabindex")).toBe("-1");

    const first = findModelRow(container, "gpt-4o");
    act(() => first?.focus());
    act(() =>
      first?.dispatchEvent(
        new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }),
      ),
    );
    const afterDown = document.activeElement as HTMLElement | null;
    expect(afterDown?.textContent).toContain("o3");

    act(() =>
      afterDown?.dispatchEvent(
        new KeyboardEvent("keydown", { key: "End", bubbles: true }),
      ),
    );
    const afterEnd = document.activeElement as HTMLElement | null;
    expect(afterEnd?.textContent).toContain("claude");

    await act(async () => {
      afterEnd?.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", bubbles: true }),
      );
    });
    // Enter 打开详情面板：面板头显示该模型对应的配置路径。
    expect(container.textContent).toContain(
      t("editor.providers.models.editor.panelHint", {
        key: "providers.items.<name>.model_capabilities.claude",
      }),
    );
  });

  it("clears the filter from the zero-hit empty state", () => {
    act(() => root?.render(<Harness models={["o3"]} />));

    const filterInput = Array.from(container.querySelectorAll("input")).find(
      (input) =>
        input.getAttribute("placeholder") ===
        t("editor.providers.models.editor.filterPlaceholder"),
    ) as HTMLInputElement;
    act(() => setInputValue(filterInput, "zzz"));
    expect(container.textContent).toContain(
      t("editor.providers.models.editor.emptyFiltered", { filter: "zzz" }),
    );

    act(() =>
      findButton(
        container,
        t("editor.providers.models.editor.clearFilter"),
      )?.dispatchEvent(new MouseEvent("click", { bubbles: true })),
    );
    expect(findModelRow(container, "o3")).toBeTruthy();
  });
});
