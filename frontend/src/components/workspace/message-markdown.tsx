// 由 components/workspace/message-markdown.tsx 机械拆分而来（P0-2），仅搬迁不改语义。
// 入口导出面保持不变（MessageMarkdown）；内部实现见 ./message-markdown/ 各域模块。

import { useDeferredValue, memo, useMemo, type ComponentProps } from "react";
import { useTranslation } from "react-i18next";
import { SquareIcon } from "lucide-react";
import ReactMarkdown from "react-markdown";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";
import { CodeBlock } from "@/components/ui/code-block";
import {
  normalizeMarkdown,
  parseStreamingCodeFence,
  parseStreamingPlainTail,
  parseStreamingStructuredTail,
  splitStreamingMarkdown,
} from "@/components/workspace/message-markdown-streaming";
import { cn } from "@/lib/utils";
import { type MessageMarkdownProps } from "./message-markdown/types";
import { createMarkdownComponents } from "./message-markdown/markdown-components";
import { renderStreamingStructuredTail, renderStreamingPlainTail } from "./message-markdown/streaming-tails";
import { rehypeCollapseBreakNewlines } from "./message-markdown/rehype-collapse-break-newlines";
import { StableMarkdownFragment } from "./message-markdown/stable-fragment";
import { SettledMarkdownBlocks } from "./message-markdown/settled-blocks";
import { markdownBlockKey } from "./message-markdown/block-key";

// 仅在已定稿的行内延迟历史改写。流式结束时首次挂载就使用完整正文，
// 否则 React 会在这一帧读回落后于打字机的旧前缀，再补一次解析与绘制。
function SettledMarkdown({ components, content }: ComponentProps<typeof StableMarkdownFragment>) {
  const deferredContent = useDeferredValue(content);
  return <StableMarkdownFragment components={components} content={deferredContent} />;
}

export const MessageMarkdown = memo(function MessageMarkdown({
  className,
  content,
  interrupted = false,
  streaming = false,
  onSelectArtifact,
}: MessageMarkdownProps) {
  const { t } = useTranslation("workspace");
  const markdownComponents = useMemo(
    () => createMarkdownComponents(streaming, onSelectArtifact),
    [onSelectArtifact, streaming],
  );
  const streamingParts = useMemo(
    () =>
      streaming
        ? splitStreamingMarkdown(content)
        : {
            stableContent: content,
            stableBlocks: [],
            stableEndOffset: 0,
            tailContent: "",
            tailMode: null,
            tailBlocks: [],
            totalOffset: content.length,
          },
    [content, streaming],
  );
  const renderedStableContent = streamingParts.stableContent;
  // 不稳定区可能含多个块（尾块 + 它可能继续吞并的空行续块）。前面的块内容已定稿，
  // 按绝对 offset 各自成片（key 与冻结块同源，跨边界移动时不 remount）；只有尾块
  // 需要走流式路径（code fence / 结构块 / plain）。
  const leadingTailBlocks = streamingParts.tailBlocks.slice(0, -1);
  const lastTailBlock =
    streamingParts.tailBlocks[streamingParts.tailBlocks.length - 1];
  const tailBaseOffset = streamingParts.stableEndOffset;
  const lastTailContent = lastTailBlock
    ? streamingParts.tailContent.slice(lastTailBlock.start - tailBaseOffset)
    : "";
  // 冻结块与不稳定区首块拼成同一个 keyed 列表：块从「尾块前块」滑进「冻结前缀」时
  // key 与元素类型都不变，React 因此复用 fiber（memo 直接跳过重渲染），不会重解析。
  const settledBlocks = [...streamingParts.stableBlocks, ...leadingTailBlocks];
  const tailSpacing = settledBlocks.length > 0 ? "mt-3" : undefined;
  const settledBlockContent = (block: { start: number; end: number }) =>
    block.end <= tailBaseOffset
      ? renderedStableContent.slice(block.start, block.end)
      : streamingParts.tailContent.slice(
          block.start - tailBaseOffset,
          block.end - tailBaseOffset,
        );
  // key 只认块内容（见 block-key.ts）：块 offset 随解析重排漂移、冻结代因尾部
  // 回退而递增，两者都会让整段前缀在同一帧集体 remount。
  const settledOccurrences = new Map<string, number>();
  const settledEntries = settledBlocks.map((block) => {
    const blockContent = settledBlockContent(block);
    const occurrence = settledOccurrences.get(blockContent) ?? 0;
    settledOccurrences.set(blockContent, occurrence + 1);
    return { key: markdownBlockKey(blockContent, occurrence), content: blockContent };
  });
  const activeStreamingCodeFence = useMemo(
    () =>
      streaming && streamingParts.tailMode === "markdown"
        ? parseStreamingCodeFence(lastTailContent)
        : null,
    [lastTailContent, streaming, streamingParts.tailMode],
  );
  const activeStreamingPlainTail = useMemo(
    () =>
      streaming && streamingParts.tailMode === "plain"
        ? parseStreamingPlainTail(lastTailContent)
        : null,
    [lastTailContent, streaming, streamingParts.tailMode],
  );
  const activeStreamingStructuredTail = useMemo(
    () =>
      streaming &&
      streamingParts.tailMode === "markdown" &&
      !activeStreamingCodeFence
        ? parseStreamingStructuredTail(lastTailContent)
        : null,
    [
      activeStreamingCodeFence,
      lastTailContent,
      streaming,
      streamingParts.tailMode,
    ],
  );

  return (
    <div
      aria-busy={streaming ? "true" : undefined}
      className={cn(
        "app-chat-copy min-w-0 text-foreground",
        className,
      )}
    >
      {streaming ? (
        // 前缀按块渲染：key = 块内容（跨 offset 漂移 / 冻结边界移动都稳定），
        // 块内容本身逐字不变，因此 memo 让每块只解析一次，而不是随每个 chunk
        // 重解析整段前缀；块真的被改写时只有该块换 key。
        <SettledMarkdownBlocks
          blocks={settledEntries}
          components={markdownComponents}
        />
      ) : renderedStableContent ? (
        <SettledMarkdown
          components={markdownComponents}
          content={renderedStableContent}
        />
      ) : null}

      {lastTailContent ? (
        activeStreamingCodeFence ? (
          <CodeBlock
            className={tailSpacing}
            code={activeStreamingCodeFence.stableCode}
            language={activeStreamingCodeFence.language}
            partialLine={activeStreamingCodeFence.partialLine || undefined}
            streaming
            title={
              activeStreamingCodeFence.info
                ? `Streaming ${activeStreamingCodeFence.info}`
                : "Streaming code"
            }
          />
        ) : activeStreamingStructuredTail ? (
          renderStreamingStructuredTail(
            activeStreamingStructuredTail,
            tailSpacing,
          )
        ) : activeStreamingPlainTail ? (
          renderStreamingPlainTail(activeStreamingPlainTail, tailSpacing)
        ) : streamingParts.tailMode === "markdown" ? (
          <div className={tailSpacing}>
            <ReactMarkdown
              components={markdownComponents}
              rehypePlugins={[rehypeCollapseBreakNewlines]}
              remarkPlugins={[remarkGfm, remarkBreaks]}
            >
              {normalizeMarkdown(lastTailContent, streaming)}
            </ReactMarkdown>
          </div>
        ) : (
          renderStreamingPlainTail(
            {
              activeText: lastTailContent,
              mode: "sentence",
              stableText: "",
            },
            tailSpacing,
          )
        )
      ) : null}

      {!streaming && interrupted ? (
        <div
          aria-label={t("panels.messages.markdown.stoppedAriaLabel")}
          className="mt-4 inline-flex items-center gap-1.5 rounded-full border border-border bg-surface-solid px-2.5 py-1 app-text-10 font-medium uppercase tracking-[0.12em] text-muted-foreground"
          role="status"
        >
          <SquareIcon aria-hidden="true" size={11} />
          {t("panels.messages.markdown.stopped")}
        </div>
      ) : null}
    </div>
  );
});

