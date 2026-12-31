// @vitest-environment jsdom

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Artifact, MessageSegment } from "@/data/mock";
import { i18n } from "@/i18n";

import { MessageSegmentFallback } from "./message-list/segment-components";
import { renderRelatedArtifactSection } from "./message-list/segment-rendering";
import {
  MessageRelatedArtifacts,
  MessageRichSegment,
} from "./message-rich-content";

function extractAttribute(markup: string, attribute: string) {
  const match = markup.match(new RegExp(`${attribute}="([^"]+)"`));

  expect(match).not.toBeNull();

  return match?.[1] ?? "";
}

describe("MessageRichSegment", () => {
  it("renders generated image segments with captions and accessible alt text", () => {
    const image: MessageSegment = {
      type: "image",
      src: "/api/runtime/sessions/session-1/generated-images/image_1",
      alt: "a tiny robot",
      caption: "a tiny robot",
      artifactId: "generated-image:session-1:image_1",
      imageId: "image_1",
    };

    const markup = renderToStaticMarkup(
      <MessageRichSegment segment={image} />,
    );

    expect(markup).toContain("generated-images/image_1");
    expect(markup).toContain('alt="a tiny robot"');
    expect(markup).toContain("a tiny robot");
    expect(markup).toContain("figure");
  });

  it("renders image placeholders with progress and failure state", () => {
    const placeholder: MessageSegment = {
      type: "image-placeholder",
      imageId: "image_1",
      phase: "partial",
      progress: 0.5,
      caption: "a tiny robot",
    };

    const markup = renderToStaticMarkup(
      <MessageRichSegment segment={placeholder} />,
    );

    expect(markup).toContain("图片生成中");
    expect(markup).toContain("a tiny robot");
    expect(markup).toContain("width:50%");

    const failed: MessageSegment = {
      type: "image-placeholder",
      imageId: "image_2",
      phase: "failed",
      errorMessage: "image save warning",
    };

    const failedMarkup = renderToStaticMarkup(
      <MessageRichSegment segment={failed} />,
    );

    expect(failedMarkup).toContain("图片生成失败");
    expect(failedMarkup).toContain("image save warning");
    expect(failedMarkup).toContain("没有可显示的图片。");
    expect(failedMarkup).not.toContain("等待生成结果");
    expect(failedMarkup).not.toContain("animate-pulse");
  });

  it.each([
    ["started", "Image generation started"],
    ["partial", "Generating image"],
    ["completed", "Saving generated image"],
    ["failed", "Image generation failed"],
  ] as const)("localizes the %s image status and its accessible description", async (phase, label) => {
    await i18n.changeLanguage("en-US");
    const markup = renderToStaticMarkup(
      <MessageRichSegment segment={{ type: "image-placeholder", imageId: "img", phase }} />,
    );
    const doc = new DOMParser().parseFromString(markup, "text/html");
    expect(doc.querySelector('[role="status"]')).not.toBeNull();
    expect(doc.getElementById(extractAttribute(markup, "aria-labelledby"))?.textContent).toBe(label);
    expect(doc.getElementById(extractAttribute(markup, "aria-describedby"))?.textContent).toBe(
      phase === "failed"
        ? "No image is available to display."
        : "Waiting for the image to appear in this session.",
    );
  });

  it("adds labels to checklist sections", () => {
    const checklist: MessageSegment = {
      type: "checklist",
      title: "Review steps",
      items: ["Check stream state", "Confirm markdown output"],
    };

    const markup = renderToStaticMarkup(
      <MessageRichSegment segment={checklist} />,
    );

    const labelId = extractAttribute(markup, "aria-labelledby");

    expect(markup).toContain(`id="${labelId}"`);
    expect(markup).toContain('role="list"');
    expect(markup).toContain("Review steps");
  });

  it.each([
    ["zh-CN", "正在加载 图片生成状态", "正在加载 停止确认", "响应已停止", "运行时已确认取消"],
    ["en-US", "Loading image generation status", "Loading stop confirmation", "Response stopped", "The runtime confirmed cancellation"],
  ])("localizes loading announcements and the stop note in %s", async (locale, image, loading, title, description) => {
    await i18n.changeLanguage(locale);
    const stop = { type: "callout", source: "user-stop", title: "", content: "" } as const;
    const fallback = renderToStaticMarkup(
      <MessageSegmentFallback segment={{ type: "image-placeholder", imageId: "img", phase: "started" }} />,
    );
    expect(fallback).toContain(image);
    expect(renderToStaticMarkup(<MessageSegmentFallback segment={stop} />)).toContain(loading);
    const note = renderToStaticMarkup(<MessageRichSegment segment={stop} />);
    expect(note).toContain(title);
    expect(note).toContain(description);
  });

  it("adds note semantics to callouts", () => {
    const callout: MessageSegment = {
      type: "callout",
      title: "Runtime note",
      tone: "info",
      content: "Use **structured tails** while streaming.",
    };

    const markup = renderToStaticMarkup(
      <MessageRichSegment segment={callout} />,
    );

    const labelId = extractAttribute(markup, "aria-labelledby");
    const descriptionId = extractAttribute(markup, "aria-describedby");

    expect(markup).toContain('role="note"');
    expect(markup).toContain(`id="${labelId}"`);
    expect(markup).toContain(`id="${descriptionId}"`);
    expect(markup).toContain("structured tails");
  });
});

describe("MessageRelatedArtifacts", () => {
  let container: HTMLDivElement;
  let root: Root | null;

  const relatedArtifacts: Artifact[] = [
    {
      id: "artifact-1",
      name: "runtime-summary.md",
      path: "artifacts/runtime-summary.md",
      summary: "Streaming summary snapshot",
      kind: "code",
      language: "ts",
      content: "console.log('runtime');",
    },
  ];

  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    container = document.createElement("div");
    document.body.appendChild(container);
    root = null;
  });

  afterEach(() => {
    if (root) {
      act(() => {
        root?.unmount();
      });
    }
    container.remove();
    document.body.innerHTML = "";
    vi.unstubAllGlobals();
  });

  function renderMessageRelatedArtifacts(artifacts = relatedArtifacts) {
    root = createRoot(container);

    act(() => {
      root?.render(
        <MessageRelatedArtifacts
          onSelectArtifact={() => {}}
          relatedArtifacts={artifacts}
        />,
      );
    });
  }

  function dispatchClick(target: EventTarget) {
    act(() => {
      target.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
  }

  it("renders related evidence collapsed by default", () => {
    const markup = renderToStaticMarkup(
      <MessageRelatedArtifacts
        onSelectArtifact={() => {}}
        relatedArtifacts={relatedArtifacts}
      />,
    );

    const labelId = extractAttribute(markup, "aria-labelledby");
    const descriptionId = extractAttribute(markup, "aria-describedby");

    expect(markup).toContain(`id="${labelId}"`);
    expect(markup).toContain(`id="${descriptionId}"`);
    expect(markup).toContain('aria-expanded="false"');
    expect(markup).toContain('hidden=""');
    expect(markup).toContain("相关证据");
    expect(markup).toContain("1 条相关证据，已折叠");
    expect(markup).not.toContain("runtime-summary.md");
    expect(markup).not.toContain("Streaming summary snapshot");
  });

  it.each([
    ["en-US", 1, "Evidence: 1 · collapsed", "Evidence: 1 · expanded"],
    ["en-US", 2, "Evidence: 2 · collapsed", "Evidence: 2 · expanded"],
    ["zh-CN", 1, "1 条相关证据，已折叠", "1 条相关证据，已展开"],
    ["zh-CN", 2, "2 条相关证据，已折叠", "2 条相关证据，已展开"],
  ] as const)("keeps %s evidence count %i and its accessible description in sync", async (locale, count, closed, open) => {
    await i18n.changeLanguage(locale);
    expect(renderRelatedArtifactSection([], () => {})).toBeNull();
    renderMessageRelatedArtifacts(Array.from({ length: count }, (_, index) => ({
      ...relatedArtifacts[0], id: `artifact-${index}`,
    })));
    const button = container.querySelector("button")!;
    const description = document.getElementById(button.getAttribute("aria-describedby")!);
    expect(button.textContent).toContain(closed);
    expect(description?.textContent).toBe(closed);
    dispatchClick(button);
    expect(button.textContent).toContain(open);
    expect(description?.textContent).toBe(open);
    expect(container.querySelectorAll("li")).toHaveLength(count);
  });

  it("expands related evidence on demand", () => {
    renderMessageRelatedArtifacts();

    const toggle = container.querySelector('button[aria-expanded="false"]');
    expect(toggle).toBeInstanceOf(HTMLButtonElement);

    dispatchClick(toggle as HTMLButtonElement);

    expect(container.textContent).toContain("runtime-summary.md");
    expect(container.textContent).toContain("Streaming summary snapshot");
    expect(container.querySelector('button[aria-expanded="true"]')).toBeInstanceOf(
      HTMLButtonElement,
    );
  });
});
