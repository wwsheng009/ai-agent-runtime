// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";

import { i18n } from "@/i18n";
import { readPrivacy, type PrivacyDraft } from "./privacy-draft";
import { ProviderPrivacyFields } from "./provider-privacy-fields";

it("edits provider-local rules and switches between local and global rules", () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const host = document.createElement("div");
  document.body.appendChild(host);
  const root = createRoot(host);
  const t = i18n.getFixedT(null, "runtimeConfig", "editor.providers.privacy");
  let saved: PrivacyDraft = readPrivacy({
    rules: [{ kind: "regex", pattern: "EMP-[0-9]+" }],
  });

  function Harness() {
    const [value, setValue] = useState(saved);
    return <ProviderPrivacyFields value={value} onChange={(next) => {
      saved = next;
      setValue(next);
    }} />;
  }

  function click(label: string) {
    const button = Array.from(host.querySelectorAll("button")).find(
      (item) => item.textContent === label && !item.disabled,
    );
    act(() => button!.click());
  }

  try {
    act(() => root.render(<Harness />));
    expect(saved.enabled).toBe(false);
    expect(saved.inherit_rules).toBe(false);
    expect(host.querySelector("fieldset")!.closest("[hidden]")).toBeNull();
    click(t("add"));
    const pattern = host.querySelectorAll("textarea")[2];
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(pattern, " 项目 X ");
      pattern.dispatchEvent(new Event("input", { bubbles: true }));
    });
    click(t("up"));
    expect(saved.rules.map((r) => r.pattern)).toEqual([" 项目 X ", "EMP-[0-9]+"]);
    click(t("remove"));
    const toggles = host.querySelectorAll<HTMLInputElement>('input[type="checkbox"]');
    expect(toggles).toHaveLength(2);
    act(() => toggles[1].click());
    expect(saved.rules[0].enabled).toBe(false);
    act(() => toggles[1].click());
    expect(saved.rules[0].enabled).toBe(true);
    act(() => toggles[0].click());
    expect(saved.inherit_rules).toBe(true);
    expect(host.querySelector("fieldset")!.closest("[hidden]")).toBeTruthy();
    act(() => toggles[0].click());
    expect(saved.inherit_rules).toBe(false);
    expect(saved).toEqual({
      enabled: false,
      inherit_rules: false,
      rules: [{ kind: "regex", pattern: "EMP-[0-9]+", replacement: "", enabled: true }],
    });
    expect(readPrivacy(null).inherit_rules).toBe(true);
  } finally {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  }
});
