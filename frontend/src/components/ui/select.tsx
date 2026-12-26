import {
  useCallback,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { CheckIcon, ChevronDownIcon } from "lucide-react";

import { cn } from "@/lib/utils";

import {
  fieldControlVariants,
  type FieldSize,
  type FieldSurface,
} from "./field-variants";
import {
  POPOVER_VIEWPORT_PADDING,
  resolvePopoverPosition,
  type PopoverPosition,
} from "./popover-position";

export type SelectOption = {
  value: string;
  label: string;
  description?: string;
  disabled?: boolean;
};

type SelectProps = {
  ariaLabel: string;
  /** Optional helper/error text ids announced with the trigger. */
  ariaDescribedBy?: string;
  /** Exposes an invalid state when the selected value fails form validation. */
  ariaInvalid?: boolean;
  options: readonly SelectOption[];
  value: string;
  onChange: (value: string) => void;
  /** 受控展开态（缺省由组件内部持有）。 */
  open?: boolean;
  /** 展开态变化回调；受控模式下宿主必须回写 `open`。 */
  onOpenChange?: (open: boolean) => void;
  placeholder?: string;
  disabled?: boolean;
  /** Inline visible field name; keeps toolbar controls self-identifying without an outside label. */
  triggerPrefix?: ReactNode;
  triggerPrefixClassName?: string;
  triggerValueClassName?: string;
  align?: "start" | "end" | "auto";
  side?: "top" | "bottom";
  className?: string;
  triggerClassName?: string;
  menuClassName?: string;
  optionClassName?: string;
  size?: FieldSize;
  surface?: FieldSurface;
  id?: string;
  title?: string;
  /** 触发器测试钩子（权限警示条等外部入口需要定位它来还焦）。 */
  triggerTestId?: string;
};

function findFirstEnabledOptionIndex(options: readonly SelectOption[]) {
  return options.findIndex((option) => !option.disabled);
}

function findLastEnabledOptionIndex(options: readonly SelectOption[]) {
  for (let index = options.length - 1; index >= 0; index -= 1) {
    if (!options[index]?.disabled) {
      return index;
    }
  }

  return -1;
}

function findNextEnabledOptionIndex(
  options: readonly SelectOption[],
  currentIndex: number,
  direction: 1 | -1,
) {
  if (options.length === 0) {
    return -1;
  }

  if (currentIndex < 0) {
    return direction === 1
      ? findFirstEnabledOptionIndex(options)
      : findLastEnabledOptionIndex(options);
  }

  let nextIndex = currentIndex;
  for (let checked = 0; checked < options.length; checked += 1) {
    nextIndex = (nextIndex + direction + options.length) % options.length;
    if (!options[nextIndex]?.disabled) {
      return nextIndex;
    }
  }

  return -1;
}

export function Select({
  ariaLabel,
  ariaDescribedBy,
  ariaInvalid = false,
  options,
  value,
  onChange,
  open: controlledOpen,
  onOpenChange,
  placeholder = "Select",
  disabled = false,
  triggerPrefix,
  triggerPrefixClassName,
  triggerValueClassName,
  align = "start",
  side = "bottom",
  className,
  triggerClassName,
  menuClassName,
  optionClassName,
  size = "md",
  surface = "default",
  id,
  title,
  triggerTestId,
}: SelectProps) {
  const rootRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const listboxRef = useRef<HTMLDivElement | null>(null);
  const listboxId = useId();
  const [uncontrolledOpen, setUncontrolledOpen] = useState(false);
  const open = controlledOpen ?? uncontrolledOpen;
  const setOpen = useCallback(
    (next: boolean) => {
      if (controlledOpen === undefined) {
        setUncontrolledOpen(next);
      }
      onOpenChange?.(next);
    },
    [controlledOpen, onOpenChange],
  );
  const [menuPosition, setMenuPosition] = useState<(PopoverPosition & { maxWidth?: string }) | null>(null);
  const selectedIndex = options.findIndex((option) => option.value === value);
  const selectedOption = selectedIndex >= 0 ? options[selectedIndex] : undefined;
  const triggerLabel = selectedOption?.label ?? (value || placeholder);
  const [activeIndex, setActiveIndex] = useState(() =>
    selectedIndex >= 0 ? selectedIndex : findFirstEnabledOptionIndex(options),
  );
  const isDisabled = disabled || options.length === 0;
  const resolvedActiveIndex =
    activeIndex >= 0 && activeIndex < options.length && !options[activeIndex]?.disabled
      ? activeIndex
      : selectedIndex >= 0
        ? selectedIndex
        : findFirstEnabledOptionIndex(options);

  function focusTrigger() {
    requestAnimationFrame(() => {
      triggerRef.current?.focus();
    });
  }

  const updateMenuPosition = useCallback(() => {
    if (typeof window === "undefined") {
      return;
    }

    const triggerRect = triggerRef.current?.getBoundingClientRect();
    if (!triggerRect) {
      return;
    }

    const resolvedAlign = align === "auto"
      ? (triggerRect.left + triggerRect.width / 2 > window.innerWidth / 2 ? "end" : "start")
      : align;
    const position = resolvePopoverPosition(triggerRect, { align: resolvedAlign, side });
    if (align === "auto") {
      // 紧凑筛选的触发器可能很窄；候选面向空间较多的一侧展开并限制在视口内。
      const edge = Number(resolvedAlign === "start" ? position.left : position.right);
      const availableWidth = Math.max(0, window.innerWidth - edge - POPOVER_VIEWPORT_PADDING);
      setMenuPosition({ ...position, maxWidth: `min(${availableWidth}px, 92vw, 560px)` });
    } else {
      setMenuPosition(position);
    }
  }, [align, side]);

  const closeMenu = useCallback(() => {
    setOpen(false);
  }, [setOpen]);

  function openMenu(initialIndex?: number) {
    if (isDisabled) {
      return;
    }

    updateMenuPosition();
    const fallbackIndex = findFirstEnabledOptionIndex(options);
    setActiveIndex(initialIndex ?? (selectedIndex >= 0 ? selectedIndex : fallbackIndex));
    setOpen(true);
  }

  function commitSelection(index: number) {
    const option = options[index];
    if (!option || option.disabled) {
      return;
    }

    if (option.value !== value) {
      onChange(option.value);
    }
    closeMenu();
    focusTrigger();
  }

  function handleTriggerKeyDown(event: ReactKeyboardEvent<HTMLButtonElement>) {
    if (isDisabled) {
      return;
    }

    switch (event.key) {
      case "ArrowDown":
        event.preventDefault();
        openMenu(selectedIndex >= 0 ? selectedIndex : findFirstEnabledOptionIndex(options));
        break;
      case "ArrowUp":
        event.preventDefault();
        openMenu(selectedIndex >= 0 ? selectedIndex : findLastEnabledOptionIndex(options));
        break;
      case "Enter":
      case " ":
        event.preventDefault();
        if (open) {
          closeMenu();
          return;
        }
        openMenu(selectedIndex >= 0 ? selectedIndex : findFirstEnabledOptionIndex(options));
        break;
      default:
        break;
    }
  }

  function handleListboxKeyDown(event: ReactKeyboardEvent<HTMLDivElement>) {
    switch (event.key) {
      case "ArrowDown":
        event.preventDefault();
        setActiveIndex((currentIndex) =>
          findNextEnabledOptionIndex(options, currentIndex, 1),
        );
        break;
      case "ArrowUp":
        event.preventDefault();
        setActiveIndex((currentIndex) =>
          findNextEnabledOptionIndex(options, currentIndex, -1),
        );
        break;
      case "Home":
        event.preventDefault();
        setActiveIndex(findFirstEnabledOptionIndex(options));
        break;
      case "End":
        event.preventDefault();
        setActiveIndex(findLastEnabledOptionIndex(options));
        break;
      case "Enter":
      case " ":
        event.preventDefault();
        if (resolvedActiveIndex >= 0) {
          commitSelection(resolvedActiveIndex);
        }
        break;
      case "Escape":
        event.preventDefault();
        closeMenu();
        focusTrigger();
        break;
      case "Tab":
        closeMenu();
        break;
      default:
        break;
    }
  }

  useEffect(() => {
    if (!open) {
      return;
    }

    listboxRef.current?.focus();
  }, [open]);

  useEffect(() => {
    if (!open) {
      return;
    }

    const handlePointerDown = (event: PointerEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) {
        return;
      }

      if (
        !rootRef.current?.contains(target) &&
        !listboxRef.current?.contains(target)
      ) {
        closeMenu();
      }
    };

    const handleWindowKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        closeMenu();
        focusTrigger();
      }
    };

    window.addEventListener("pointerdown", handlePointerDown);
    window.addEventListener("keydown", handleWindowKeyDown);

    return () => {
      window.removeEventListener("pointerdown", handlePointerDown);
      window.removeEventListener("keydown", handleWindowKeyDown);
    };
  }, [closeMenu, open]);

  useEffect(() => {
    if (!open || typeof window === "undefined") {
      return;
    }

    const handleViewportChange = () => {
      updateMenuPosition();
    };

    window.addEventListener("resize", handleViewportChange);
    window.addEventListener("scroll", handleViewportChange, true);

    const triggerNode = triggerRef.current;
    const resizeObserver =
      typeof ResizeObserver !== "undefined" && triggerNode
        ? new ResizeObserver(() => {
            handleViewportChange();
          })
        : null;

    if (resizeObserver && triggerNode) {
      resizeObserver.observe(triggerNode);
    }

    return () => {
      window.removeEventListener("resize", handleViewportChange);
      window.removeEventListener("scroll", handleViewportChange, true);
      resizeObserver?.disconnect();
    };
  }, [open, updateMenuPosition]);

  useEffect(() => {
    if (!open || resolvedActiveIndex < 0) {
      return;
    }

    const optionElement = document.getElementById(
      `${listboxId}-option-${resolvedActiveIndex}`,
    );
    optionElement?.scrollIntoView({ block: "nearest" });
  }, [listboxId, open, resolvedActiveIndex]);

  const menu = open ? (
    <div
      id={listboxId}
      ref={listboxRef}
      role="listbox"
      tabIndex={-1}
      aria-label={ariaLabel}
      aria-activedescendant={
        resolvedActiveIndex >= 0
          ? `${listboxId}-option-${resolvedActiveIndex}`
          : undefined
      }
      onKeyDown={handleListboxKeyDown}
      style={
        menuPosition
          ? {
              bottom: menuPosition.bottom,
              left: menuPosition.left,
              minWidth: menuPosition.minWidth,
              maxWidth: menuPosition.maxWidth,
              maxHeight: menuPosition.maxHeight,
              position: "fixed",
              right: menuPosition.right,
              top: menuPosition.top,
            }
          : undefined
      }
      className={cn(
        "z-[160] w-max max-w-[min(22rem,calc(100vw-1rem))] overflow-hidden rounded-card-lg border border-border bg-surface-overlay p-1.5 shadow-[0_10px_24px_rgba(0,0,0,0.24)] outline-none",
        menuClassName,
      )}
    >
      <div className="flex max-h-[inherit] flex-col overflow-y-auto">
        {options.map((option, index) => {
          const selected = option.value === value;
          const active = index === resolvedActiveIndex;

          return (
            <div
              key={option.value}
              title={option.label}
              id={`${listboxId}-option-${index}`}
              role="option"
              aria-selected={selected}
              aria-disabled={option.disabled || undefined}
              onMouseEnter={() => {
                if (!option.disabled) {
                  setActiveIndex(index);
                }
              }}
              onMouseDown={(event) => {
                event.preventDefault();
              }}
              onClick={() => commitSelection(index)}
              className={cn(
                "flex cursor-pointer items-center gap-2 rounded-control px-2.5 py-2 leading-5 text-muted-foreground transition",
                option.disabled
                  ? "cursor-not-allowed opacity-45"
                  : active
                    ? "bg-surface-soft text-foreground"
                    : "hover:bg-surface-soft hover:text-foreground",
                optionClassName,
              )}
            >
              <span className="flex size-4 shrink-0 items-center justify-center">
                {selected ? <CheckIcon size={13} /> : null}
              </span>
              <span className="min-w-0">
                <span className="block truncate">{option.label}</span>
                {option.description ? (
                  <span className="block text-xs leading-4 text-muted-foreground/80">
                    {option.description}
                  </span>
                ) : null}
              </span>
            </div>
          );
        })}
      </div>
    </div>
  ) : null;

  return (
    <>
      <div ref={rootRef} className={cn("relative inline-flex min-w-0", className)}>
        <button
          ref={triggerRef}
          id={id}
          type="button"
          data-testid={triggerTestId}
          aria-label={ariaLabel}
          aria-describedby={ariaDescribedBy}
          aria-invalid={ariaInvalid || undefined}
          aria-haspopup="listbox"
          aria-expanded={open}
          aria-controls={listboxId}
          title={title ?? triggerLabel}
          disabled={isDisabled}
          onClick={(event) => {
            event.stopPropagation();
            if (open) {
              closeMenu();
              return;
            }
            openMenu(selectedIndex >= 0 ? selectedIndex : findFirstEnabledOptionIndex(options));
          }}
          onKeyDown={(event) => {
            event.stopPropagation();
            handleTriggerKeyDown(event);
          }}
          className={cn(
            "inline-flex min-w-0 items-center justify-between gap-2 text-left",
            fieldControlVariants({ size, surface }),
            triggerClassName,
          )}
        >
          {triggerPrefix ? (
            <span
              className={cn(
                "shrink-0 text-muted-foreground app-text-9 uppercase tracking-[0.08em]",
                triggerPrefixClassName,
              )}
              data-select-trigger-prefix
            >
              {triggerPrefix}
            </span>
          ) : null}
          <span className={cn("min-w-0 flex-1 truncate", triggerValueClassName)}>
            {triggerLabel}
          </span>
          <ChevronDownIcon
            size={14}
            className={cn(
              "shrink-0 text-muted-foreground transition-transform duration-150",
              open ? "rotate-180" : "rotate-0",
            )}
          />
        </button>
      </div>
      {menu && typeof document !== "undefined" && document.body
        ? createPortal(menu, document.body)
        : menu}
    </>
  );
}
