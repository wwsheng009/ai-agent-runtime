// 渐进披露容器（UX 改造 Phase 1）：把「专家才需要」的区块收进默认折叠区，
// 第一屏只留「不填就不能跑」的字段。原生 <details> 实现，零状态、可访问。
import { ChevronDownIcon } from "lucide-react";
import type { ReactNode } from "react";

import { cn } from "@/lib/utils";

export function TeamDisclosure({
  children,
  className,
  defaultOpen = false,
  hint,
  id,
  summary,
}: {
  children: ReactNode;
  className?: string;
  defaultOpen?: boolean;
  /** 折叠标题右侧的补充说明，例如「可选，通常无需修改」。 */
  hint?: string;
  id?: string;
  /** 折叠标题。调用方负责传入已翻译文案。 */
  summary: string;
}) {
  return (
    <details
      className={cn(
        "group rounded-panel-lg border border-border bg-surface-softer px-3.5 py-2.5",
        className,
      )}
      id={id}
      {...(defaultOpen ? { open: true } : {})}
    >
      <summary
        className={cn(
          "flex cursor-pointer list-none items-center gap-1.5 text-sm font-medium text-foreground",
          "focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
        )}
      >
        <ChevronDownIcon
          aria-hidden="true"
          className="-rotate-90 shrink-0 text-muted-foreground transition-transform duration-200 group-open:rotate-0"
          size={14}
        />
        <span className="min-w-0 break-words">{summary}</span>
        {hint ? (
          <span className="ml-1 shrink-0 text-[11px] font-normal text-muted-foreground">
            {hint}
          </span>
        ) : null}
      </summary>
      <div className="mt-3">{children}</div>
    </details>
  );
}
