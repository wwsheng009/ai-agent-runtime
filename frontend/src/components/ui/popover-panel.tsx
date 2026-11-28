// 通用「锚定弹出面板」：把详情/诊断这类次要但可展开的内容从主流程里挪到
// 触发器旁边，避免长页面被内联明细挤压。
//
// 与 settings 域的 DialogOverlay 区别：不做全屏遮罩、不锁 body 滚动，只做
// 视口夹取的定位（复用 popover-position 的共享算法）+ Esc / 外点关闭 +
// 焦点回位，因此可以安全地嵌在监控面板里当"查看详情"用。

import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";

import {
  POPOVER_GAP,
  POPOVER_VIEWPORT_PADDING,
  type PopoverAlign,
  type PopoverPosition,
  type PopoverSide,
  resolvePopoverPosition,
} from "@/components/ui/popover-position";
import { useFocusRestore } from "@/hooks/workspace/use-focus-restore";
import { cn } from "@/lib/utils";

export type PopoverPanelProps = {
  align?: PopoverAlign;
  children: ReactNode;
  className?: string;
  /** 触发元素：用于定位，也是外点判定与焦点回位的基准。 */
  anchor: HTMLElement | null;
  labelledBy?: string;
  maxHeight?: number;
  onClose: () => void;
  open: boolean;
  side?: PopoverSide;
  width?: number;
};

const DEFAULT_WIDTH = 340;
const DEFAULT_MAX_HEIGHT = 420;

export function PopoverPanel({
  align = "start",
  anchor,
  children,
  className,
  labelledBy,
  maxHeight = DEFAULT_MAX_HEIGHT,
  onClose,
  open,
  side = "bottom",
  width = DEFAULT_WIDTH,
}: PopoverPanelProps) {
  const panelRef = useRef<HTMLDivElement | null>(null);
  const [position, setPosition] = useState<PopoverPosition | null>(null);

  useFocusRestore(open);

  useLayoutEffect(() => {
    if (!open || !anchor) {
      setPosition(null);
      return;
    }
    const place = () => {
      const rect = anchor.getBoundingClientRect();
      setPosition(
        resolvePopoverPosition(rect, {
          align,
          gap: POPOVER_GAP,
          maxHeight,
          minWidth: Math.min(width, Math.max(0, window.innerWidth - POPOVER_VIEWPORT_PADDING * 2)),
          side,
          viewportPadding: POPOVER_VIEWPORT_PADDING,
        }),
      );
    };
    place();
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    return () => {
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
    };
  }, [align, anchor, maxHeight, open, side, width]);

  useEffect(() => {
    if (!open) {
      return;
    }
    const handlePointerDown = (event: MouseEvent | TouchEvent) => {
      const target = event.target as Node | null;
      if (!target) {
        return;
      }
      if (panelRef.current?.contains(target)) {
        return;
      }
      if (anchor?.contains(target)) {
        // 触发器自己负责开关，避免"关闭后立刻被再次打开"。
        return;
      }
      onClose();
    };
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") {
        return;
      }
      // 浮层是最上层：捕获阶段接管 Esc 并阻止冒泡，避免外层 Dialog 同时被关闭。
      event.preventDefault();
      event.stopPropagation();
      onClose();
    };
    document.addEventListener("mousedown", handlePointerDown, true);
    document.addEventListener("touchstart", handlePointerDown, true);
    document.addEventListener("keydown", handleKeyDown, true);
    return () => {
      document.removeEventListener("mousedown", handlePointerDown, true);
      document.removeEventListener("touchstart", handlePointerDown, true);
      document.removeEventListener("keydown", handleKeyDown, true);
    };
  }, [anchor, onClose, open]);

  if (!open || typeof document === "undefined") {
    return null;
  }

  return createPortal(
    <div
      ref={panelRef}
      role="dialog"
      aria-modal="false"
      aria-labelledby={labelledBy}
      style={{
        bottom: position?.bottom,
        left: position?.left,
        maxHeight: position?.maxHeight ?? maxHeight,
        minWidth: position?.minWidth,
        right: position?.right,
        top: position?.top,
      }}
      className={cn(
        "fixed z-[120] flex flex-col overflow-hidden rounded-panel border border-border shadow-[0_14px_38px_rgba(0,0,0,0.28)] [background:var(--dialog-bg)]",
        position ? "opacity-100" : "pointer-events-none opacity-0",
        className,
      )}
    >
      {children}
    </div>,
    document.body,
  );
}
