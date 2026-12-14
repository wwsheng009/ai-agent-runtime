import { renderToStaticMarkup } from "react-dom/server";
import { beforeAll, describe, expect, it, vi } from "vitest";

vi.mock("@/components/ui/mermaid-diagram", () => ({
  MermaidDiagram: ({ code }: { code: string }) => (
    <div data-testid="mermaid-diagram">{code}</div>
  ),
}));

import { codeHighlightingReady } from "../ui/code-highlighting";
import { MessageMarkdown } from "./message-markdown";

describe("MessageMarkdown Mermaid fences", () => {
  beforeAll(async () => {
    await codeHighlightingReady;
  });

  it("renders a settled mermaid fence as a diagram", () => {
    const markup = renderToStaticMarkup(
      <MessageMarkdown
        content={["```mermaid", "flowchart TD", "  A-->B", "```"].join("\n")}
      />,
    );

    expect(markup).toContain('data-testid="mermaid-diagram"');
    expect(markup).toContain("flowchart TD");
    expect(markup).not.toContain("app-code-surface");
  });

  it("keeps an open mermaid fence as source while streaming", () => {
    const markup = renderToStaticMarkup(
      <MessageMarkdown
        content={["```mermaid", "flowchart TD", "  A-->B"].join("\n")}
        streaming
      />,
    );

    expect(markup).toContain("Streaming mermaid");
    expect(markup).toContain("flowchart TD");
    expect(markup).not.toContain('data-testid="mermaid-diagram"');
  });

  it("waits for the message to settle before rendering a closed fence", () => {
    const markup = renderToStaticMarkup(
      <MessageMarkdown
        content={["```mermaid", "flowchart TD", "  A-->B", "```"].join("\n")}
        streaming
      />,
    );

    expect(markup).toContain("app-code-surface");
    expect(markup).not.toContain('data-testid="mermaid-diagram"');
  });
});
