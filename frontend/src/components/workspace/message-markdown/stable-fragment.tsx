// 由 components/workspace/message-markdown.tsx 机械拆分而来（P0-2），仅搬迁不改语义。
// 稳定区冻结渲染片段（memo 前缀复用）

import { Fragment, memo } from "react";
import ReactMarkdown, { type Components } from "react-markdown";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";
import { normalizeMarkdown } from "@/components/workspace/message-markdown-streaming";
import { rehypeCollapseBreakNewlines } from "./rehype-collapse-break-newlines";

// 仅直出能确定是单段纯文本的内容。缩进、段落边界和可能触发
// Markdown / GFM 的标点（含链接和产物指针）均交回完整解析器。
function isPlainParagraph(content: string) {
  return !/^ | $|^$/m.test(content) &&
    !/[^\p{L}\p{M}\p{N} \n,!?，。！？、；：“”‘’（）…—]/u.test(content);
}

/**
 * 稳定区渲染片段：content 在流式追加期间保持冻结（前缀复用），
 * memo 使 React 在 stableContent 未变化时跳过整棵子树的重渲染与重解析。
 */
export const StableMarkdownFragment = memo(function StableMarkdownFragment({
  components,
  content,
}: {
  components: Components;
  content: string;
}) {
  const Paragraph = components.p;
  if (Paragraph && isPlainParagraph(content)) {
    return (
      <Paragraph>
        {content.split("\n").map((line, index) => (
          <Fragment key={index}>{index > 0 && <br />}{line}</Fragment>
        ))}
      </Paragraph>
    );
  }
  return (
    <ReactMarkdown
      components={components}
      rehypePlugins={[rehypeCollapseBreakNewlines]}
      remarkPlugins={[remarkGfm, remarkBreaks]}
    >
      {normalizeMarkdown(content, false)}
    </ReactMarkdown>
  );
});
