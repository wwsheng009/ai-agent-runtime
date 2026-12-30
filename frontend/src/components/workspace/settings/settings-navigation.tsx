import { SearchIcon } from "lucide-react";
import { useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { cn } from "@/lib/utils";
import type { SettingsSectionId, useSettingsGroups } from "./settings-sections";

type SettingsNavigationProps = {
  active: SettingsSectionId;
  groups: ReturnType<typeof useSettingsGroups>;
  disabled: boolean;
  mobileOpen: boolean;
  onFocus?: () => void;
  onSelect: (id: SettingsSectionId) => void;
};

function searchKey(text: string) {
  const lower = text.trim().toLowerCase();
  return lower.replace(/[\s_-]+/g, "") || lower;
}

export function SettingsNavigation({ active, groups, disabled, mobileOpen, onFocus, onSelect }: SettingsNavigationProps) {
  const { t } = useTranslation("settings");
  const [filter, setFilter] = useState<{ section: SettingsSectionId; query: string } | null>(null);
  // 从内容区跳转或返回草稿也要露出当前项；只收起窄屏菜单则保留搜索词。
  if (filter && filter.section !== active) setFilter(null);
  const current = useRef<HTMLButtonElement>(null);
  const search = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const needle = searchKey(filter?.query ?? "");
  const results = !needle ? groups : groups.map(group => ({
    ...group,
    items: group.items.filter(item =>
      [item.id, group.label, item.label, item.description, ...(item.keywords ?? [])]
        .some(value => value && searchKey(value).includes(needle)),
    ),
  })).filter(group => group.items.length);

  useLayoutEffect(() => {
    if (needle && list.current) list.current.scrollTop = 0;
    else current.current?.scrollIntoView?.({ block: "nearest" });
  }, [active, needle]);

  // 分栏中用户已点到具体控件时，不能再滚动或抢焦点，否则会打断这次点击。
  useLayoutEffect(() => {
    if (!mobileOpen || search.current === document.activeElement || list.current?.contains(document.activeElement)) return;
    const target = current.current ?? search.current;
    target?.scrollIntoView?.({ block: "nearest" });
    target?.focus({ preventScroll: true });
  }, [mobileOpen]);

  return (
    <nav
      aria-label={t("dialog.menu")}
      onFocus={onFocus}
      className={cn(
        "min-h-0 min-w-0 flex-col border-border bg-surface-softer md:flex md:border-r",
        mobileOpen ? "flex" : "hidden",
      )}
    >
      <label className="mx-3 my-3 flex shrink-0 items-center gap-2 rounded-control border border-border bg-surface-solid px-3 text-muted-foreground focus-within:ring-2 focus-within:ring-ring">
        <SearchIcon size={16} aria-hidden="true" />
        <input
          aria-label={t("dialog.search")}
          className="h-11 min-w-0 flex-1 bg-transparent text-sm text-foreground outline-none md:h-9"
          onChange={event => setFilter({ section: active, query: event.target.value })}
          placeholder={t("dialog.search")}
          ref={search}
          type="search"
          value={filter?.query ?? ""}
        />
      </label>
      <div className="min-h-0 flex-1 space-y-4 overflow-y-auto overscroll-contain px-2 pb-4" ref={list}>
        {!results.length && <p className="p-2 text-sm text-muted-foreground" role="status">{t("dialog.noMatch")}</p>}
        {results.map(group => (
          <div key={group.id}>
            <div className="mb-1 px-3 text-xs font-medium text-muted-foreground">{group.label}</div>
            {group.items.map(({ id, icon: Icon, label, description, badge }) => (
              <button
                aria-current={id === active ? "page" : undefined}
                className={cn(
                  "flex min-h-11 w-full items-center gap-2.5 rounded-control border px-2.5 py-1.5 text-left text-sm transition-colors focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring md:min-h-9",
                  id === active
                    ? "border-accent-primary-border bg-accent-primary-soft font-semibold text-accent-primary"
                    : "border-transparent hover:bg-surface-soft",
                )}
                disabled={disabled}
                key={id}
                onClick={() => { setFilter(null); onSelect(id); }}
                ref={id === active ? current : undefined}
                title={description}
                type="button"
              >
                <Icon aria-hidden="true" className="shrink-0" size={16} />
                <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{label}</span>
                {badge && <span aria-hidden="true" className="max-w-16 truncate text-xs text-muted-foreground" title={badge}>{badge}</span>}
              </button>
            ))}
          </div>
        ))}
      </div>
    </nav>
  );
}
