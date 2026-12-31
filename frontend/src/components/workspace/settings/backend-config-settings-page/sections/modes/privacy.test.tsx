// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";

import { i18n } from "@/i18n";
import { saveRuntimeConfigDocument } from "@/lib/runtime-api";
import { useConfigEditorCore } from "../../use-config-core";
import { SettingsNavigation } from "../../../settings-navigation";
import { isDocumentMode, useSettingsGroups } from "../../../settings-sections";
import { ConfigEditorControlBar } from "../control-bar";
import { ConfigDraftValidationPanel } from "../validation-panel";
import { PrivacyModeSection } from "./privacy";

const { presets, parsed } = vi.hoisted(() => ({
  presets: { enabled: false, rules: [{ kind: "regex", pattern: "skey=[a-z]+", replacement: "hidden" }] },
  parsed: { providers: { items: { alpha: { privacy: { inherit_rules: true } } } } },
}));
vi.mock("@/lib/runtime-client", () => ({ useRuntimeClientIdentity: () => ({}) }));
vi.mock("@/lib/runtime-model-catalog-sync", () => ({ notifyRuntimeModelCatalogChanged: vi.fn() }));
vi.mock("@/api/runtime/config", () => ({ saveRuntimeShellSettings: vi.fn() }));
vi.mock("@/lib/runtime-api", () => ({
  getRuntimeConfigDocument: async () => ({ raw: "", parsed, privacy_defaults: presets }),
  getRuntimeServiceStatus: async () => null,
  saveRuntimeConfigDocument: vi.fn(async (request) => ({ ...request, raw: "", privacy_defaults: presets })),
}));

function Editor() {
  const core = useConfigEditorCore();
  const groups = useSettingsGroups(core);
  return <>
    <SettingsNavigation
      active={core.mode}
      disabled={core.isModeSwitching}
      groups={groups}
      mobileOpen={false}
      onSelect={id => { if (isDocumentMode(id)) void core.switchMode(id); }}
    />
    <ConfigEditorControlBar core={core} />
    <ConfigDraftValidationPanel core={core} />
    {core.mode === "privacy" && <PrivacyModeSection core={core} />}
  </>;
}

it("opens the global tab, validates, saves an empty list and restores presets without changing providers", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const confirm = vi.spyOn(window, "confirm").mockReturnValueOnce(false).mockReturnValueOnce(true);
  const host = document.createElement("div");
  document.body.appendChild(host);
  const root = createRoot(host);
  const t = i18n.getFixedT(null, "runtimeConfig", "editor.providers.privacy");
  const save = i18n.t("runtimeConfig:editor.controls.save");
  const expected = (rules: unknown[]) => ({
    mode: "structured", changed_by: "workspace_frontend",
    parsed: { providers: { ...parsed.providers, privacy: { enabled: true, rules } } },
  });
  const click = async (text: string) => {
    const button = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes(text));
    expect(button, text).toBeDefined();
    await act(async () => button!.click());
  };
  try {
    await act(async () => root.render(<Editor />));
    await click(t("title"));
    expect(host.querySelector("textarea")?.value).toBe(presets.rules[0].pattern);
    const checkboxes = host.querySelectorAll<HTMLInputElement>('input[type="checkbox"]');
    const toggle = Array.from(checkboxes).find(
      (input) => input.closest("label")?.textContent?.includes(t("globalEnable")),
    )!;
    expect(toggle.checked).toBe(false);
    expect(checkboxes).toHaveLength(2);
    expect(checkboxes[1].closest("label")?.textContent).toContain(t("enabled"));
    act(() => toggle.click());
    await click(t("add"));
    expect(host.querySelector('[aria-invalid="true"]')).toBeTruthy();
    await click(save);
    expect(saveRuntimeConfigDocument).not.toHaveBeenCalled();
    const ruleToggles = () => Array.from(host.querySelectorAll<HTMLInputElement>('fieldset input[type="checkbox"]'));
    act(() => ruleToggles()[0].click());
    expect(ruleToggles()[0].checked).toBe(false);
    expect(host.querySelector('[aria-invalid="true"]')).toBeTruthy();
    act(() => ruleToggles()[1].click());
    expect(host.querySelector('[aria-invalid="true"]')).toBeNull();
    await click(save);
    expect(saveRuntimeConfigDocument).toHaveBeenLastCalledWith(expected([
      { ...presets.rules[0], enabled: false },
      { kind: "literal", pattern: "", replacement: "", enabled: false },
    ]));
    await click(t("remove"));
    await click(t("remove"));
    await click(save);
    expect(saveRuntimeConfigDocument).toHaveBeenLastCalledWith(expected([]));
    await click(t("restore"));
    expect(host.querySelector("textarea")).toBeNull();
    await click(t("restore"));
    expect(toggle.checked).toBe(true);
    await click(save);
    expect(saveRuntimeConfigDocument).toHaveBeenLastCalledWith(expected(presets.rules));
    expect(confirm).toHaveBeenCalledTimes(2);
  } finally {
    act(() => root.unmount());
    host.remove();
    confirm.mockRestore();
    vi.unstubAllGlobals();
  }
});
