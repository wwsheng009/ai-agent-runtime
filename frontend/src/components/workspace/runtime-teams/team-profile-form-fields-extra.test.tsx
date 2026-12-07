import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  TeamProfileComboField,
  TeamProfileTokensField,
} from "./team-profile-form-fields-extra";

type ReactActEnvironmentGlobal = typeof globalThis & {
  IS_REACT_ACT_ENVIRONMENT?: boolean;
};

function setInputValue(input: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(
    HTMLInputElement.prototype,
    "value",
  )?.set;
  setter?.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

function pressEnter(input: HTMLInputElement) {
  input.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Enter" }));
}

describe("TeamProfileTokensField", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  function renderTokens(values: string[], onChange = vi.fn()) {
    act(() => {
      root.render(
        createElement(TeamProfileTokensField, {
          id: "tokens",
          label: "职责",
          onChange,
          removeLabel: "移除",
          values,
        }),
      );
    });
    return onChange;
  }

  it("adds one token per Enter instead of parsing a comma string", () => {
    const onChange = renderTokens(["ship services"]);
    const input = container.querySelector<HTMLInputElement>("#tokens");
    expect(input).not.toBeNull();

    act(() => setInputValue(input as HTMLInputElement, "review"));
    act(() => pressEnter(input as HTMLInputElement));

    expect(onChange).toHaveBeenCalledWith(["ship services", "review"]);
  });

  it("splits pasted separator characters", () => {
    const onChange = renderTokens([]);
    const input = container.querySelector<HTMLInputElement>("#tokens");

    act(() => setInputValue(input as HTMLInputElement, "a；b , c"));
    act(() => pressEnter(input as HTMLInputElement));

    expect(onChange).toHaveBeenCalledWith(["a", "b", "c"]);
  });

  it("removes a token from its chip", () => {
    const onChange = renderTokens(["a", "b"]);
    const removeButton = Array.from(
      container.querySelectorAll("button"),
    ).find((button) => button.getAttribute("aria-label") === "移除：a");

    act(() => removeButton?.click());

    expect(onChange).toHaveBeenCalledWith(["b"]);
  });
});

describe("TeamProfileComboField", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
    document.body.innerHTML = "";
    delete (globalThis as ReactActEnvironmentGlobal).IS_REACT_ACT_ENVIRONMENT;
  });

  it("offers suggestions while still accepting free text", () => {
    const onChange = vi.fn();
    act(() => {
      root.render(
        createElement(TeamProfileComboField, {
          id: "model",
          label: "首选模型",
          onChange,
          suggestions: ["gpt-6.1-terra", "deepseek-v4.1"],
          value: "",
        }),
      );
    });

    const input = container.querySelector<HTMLInputElement>("#model");
    expect(input?.getAttribute("list")).toBe("model-options");
    const options = Array.from(container.querySelectorAll("option")).map(
      (option) => option.getAttribute("value"),
    );
    expect(options).toEqual(["gpt-6.1-terra", "deepseek-v4.1"]);

    act(() => setInputValue(input as HTMLInputElement, "custom-model"));
    expect(onChange).toHaveBeenCalledWith("custom-model");
  });
});
