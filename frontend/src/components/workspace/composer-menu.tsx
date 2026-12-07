// P1-4 子片 3：Composer 触发菜单的展示层（`/` 命令、`@` 引用、`+` 按钮三入口同源）。
// 键盘所有权在 textarea（aria-activedescendant），此处只负责渲染、指针高亮与点选。

import { CheckIcon, ChevronLeftIcon, ChevronRightIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import {
  COMPOSER_MENU_LISTBOX_ID,
  composerMenuItemDomId,
} from "@/hooks/workspace/composer/use-composer-menu";
import {
  type ComposerMenuGroup,
  type ComposerMenuItem,
  type ComposerMenuSnapshot,
} from "@/lib/composer-menu";
import { cn } from "@/lib/utils";

type ComposerMenuProps = {
  activeId: string | null;
  onBack: () => void;
  onHover: (itemId: string) => void;
  onSelect: (itemId: string) => void;
  snapshot: ComposerMenuSnapshot;
};

export function ComposerMenu({
  activeId,
  onBack,
  onHover,
  onSelect,
  snapshot,
}: ComposerMenuProps) {
  const { t } = useTranslation("workspace");

  function resolveLabel(label: string, labelKey?: string): string {
    // i18n key 来自模型层（字符串），此处收口成类型化 key 的显式断言。
    return labelKey ? (t(labelKey as never) as string) : label;
  }

  const sectionTitle =
    snapshot.level.kind === "group"
      ? snapshot.level.groupId === "references"
        ? t("composer.references.files")
        : snapshot.groups[0]
          ? resolveLabel(snapshot.groups[0].label, snapshot.groups[0].labelKey)
          : t("composer.menu.label")
      : "";

  return (
    <div
      data-composer-menu
      data-composer-menu-level={snapshot.level.kind}
      className="absolute bottom-full left-0 z-40 flex max-h-[min(70vh,34rem)] w-[min(30rem,calc(100vw-1rem))] min-w-[min(17rem,calc(100vw-1rem))] flex-col overflow-hidden rounded-panel border border-border [background:var(--workspace-composer-bg)] p-1 shadow-[0_16px_40px_rgba(0,0,0,0.4)]"
    >
      {snapshot.level.kind === "group" ? (
        <header
          className="flex shrink-0 items-center gap-2 border-b border-border px-1 pb-1.5"
          data-composer-menu-header
        >
          <button
            type="button"
            data-composer-menu-back
            aria-label={t("composer.modelPanel.back")}
            title={t("composer.modelPanel.back")}
            onMouseDown={(event) => event.preventDefault()}
            onClick={onBack}
            className="inline-flex size-7 shrink-0 items-center justify-center rounded-control text-muted-foreground transition hover:bg-surface-soft hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <ChevronLeftIcon size={14} aria-hidden="true" />
          </button>
          <span
            id={`${COMPOSER_MENU_LISTBOX_ID}-heading`}
            className="min-w-0 truncate app-text-10 font-medium uppercase tracking-[0.1em] text-muted-foreground"
          >
            {sectionTitle}
          </span>
        </header>
      ) : null}
      <div
        id={COMPOSER_MENU_LISTBOX_ID}
        role="listbox"
        aria-label={
          snapshot.level.kind === "root" ? t("composer.menu.label") : undefined
        }
        aria-labelledby={
          snapshot.level.kind === "group"
            ? `${COMPOSER_MENU_LISTBOX_ID}-heading`
            : undefined
        }
        className="min-h-0 flex-1 overflow-y-auto py-1"
      >
        {snapshot.empty && snapshot.groups.length === 0 ? (
          <div
            role="presentation"
            data-composer-menu-empty
            className="px-2 py-2 text-base text-muted-foreground"
          >
            {t("composer.menu.empty")}
          </div>
        ) : null}
        {snapshot.groups.map((group) => (
          <ComposerMenuGroupBlock
            key={group.id}
            activeId={activeId}
            group={group}
            onHover={onHover}
            onSelect={onSelect}
            resolveLabel={resolveLabel}
          />
        ))}
      </div>
      {!snapshot.empty ? (
        <div className="shrink-0 border-t border-border px-2 pb-1 pt-2 app-text-10 text-muted-foreground">
          {t("composer.menu.hint")}
        </div>
      ) : null}
    </div>
  );
}

type ComposerMenuGroupBlockProps = {
  activeId: string | null;
  group: ComposerMenuGroup;
  onHover: (itemId: string) => void;
  onSelect: (itemId: string) => void;
  resolveLabel: (label: string, labelKey?: string) => string;
};

function ComposerMenuGroupBlock({
  activeId,
  group,
  onHover,
  onSelect,
  resolveLabel,
}: ComposerMenuGroupBlockProps) {
  const { t } = useTranslation("workspace");
  const label = resolveLabel(group.label, group.labelKey);
  const message = group.statusText ?? group.emptyText;
  const launcherGroup =
    group.items.length > 0 &&
    group.items.every((item) => item.level === "launcher");
  return (
    <div role="group" aria-label={label} data-composer-menu-group={group.id}>
      {!launcherGroup ? (
        <div className="px-2 pb-1 pt-2 app-text-10 font-medium text-muted-foreground">
          {label}
        </div>
      ) : null}
      {group.items.length === 0 && message ? (
        <div
          role="presentation"
          data-composer-menu-group-note={group.id}
          className="px-2 py-1 app-text-10 text-muted-foreground/80"
        >
          {message}
        </div>
      ) : null}
      {group.items.map((item) => (
        <ComposerMenuOption
          key={item.id}
          active={item.id === activeId}
          item={item}
          onHover={onHover}
          onSelect={onSelect}
          resolveLabel={resolveLabel}
          countLabel={
            item.count ? t("composer.menu.count", { count: item.count }) : null
          }
        />
      ))}
      {group.items.length > 0 && message ? (
        <div
          role="presentation"
          data-composer-menu-group-status={group.id}
          className="px-2 pb-1 app-text-10 text-muted-foreground/80"
        >
          {message}
        </div>
      ) : null}
      {group.truncated || group.hasMore ? (
        <div
          role="presentation"
          data-composer-menu-group-truncated={group.id}
          className="px-2 pb-1 app-text-9 text-muted-foreground/70"
        >
          {group.truncatedText ?? t("composer.menu.moreResults")}
        </div>
      ) : null}
    </div>
  );
}

type ComposerMenuOptionProps = {
  active: boolean;
  countLabel: string | null;
  item: ComposerMenuItem;
  onHover: (itemId: string) => void;
  onSelect: (itemId: string) => void;
  resolveLabel: (label: string, labelKey?: string) => string;
};

function ComposerMenuOption({
  active,
  countLabel,
  item,
  onHover,
  onSelect,
  resolveLabel,
}: ComposerMenuOptionProps) {
  const { t } = useTranslation("workspace");
  const dataAttribute =
    item.level === "launcher"
      ? { "data-composer-menu-launcher": item.groupId }
      : item.action.kind === "attach"
        ? { "data-composer-attach": "" }
        : item.action.kind === "workspace"
          ? {
              "data-composer-workspace-option": item.action.directoryId ?? "",
              "data-composer-workspace-selected": item.selected
                ? "true"
                : "false",
            }
          : item.action.kind === "command"
            ? { "data-composer-command-option": item.action.name }
            : item.action.kind === "command-option"
              ? {
                  "data-composer-command-option": item.action.name,
                  "data-composer-command-option-value": item.action.value,
                }
              : item.action.kind === "skill"
                ? { "data-composer-skill-option": item.action.name }
                : item.action.kind === "team"
                  ? {
                      "data-composer-team-option":
                        item.action.team.blueprint_key,
                    }
                : { "data-composer-reference-option": item.action.text };
  // `$` 技能行：名称优先完整展示（必要时按字符折行，绝不省略号截断），
  // 描述降为次级信息并限宽截断，避免长描述把技能名挤没。
  const isSkill = item.action.kind === "skill";
  const isWorkspace = item.action.kind === "workspace";
  return (
    <div
      id={composerMenuItemDomId(item.id)}
      role="option"
      aria-haspopup={item.level === "launcher" ? "listbox" : undefined}
      // listbox 的 aria-selected 表示持久选择；其它菜单项沿用既有 active descendant 语义。
      aria-selected={isWorkspace ? item.selected === true : active}
      data-composer-menu-item={item.id}
      {...dataAttribute}
      onMouseDown={(event) => {
        // 保住 textarea 焦点：否则点选会先触发 blur 关闭菜单，点击落空。
        event.preventDefault();
      }}
      onMouseMove={() => onHover(item.id)}
      onClick={() => onSelect(item.id)}
      className={cn(
        "flex cursor-pointer items-center gap-2 rounded-[0.5rem] px-2 py-1.5 text-base",
        active
          ? "bg-surface-soft text-foreground"
          : "text-muted-foreground hover:bg-surface-soft",
      )}
    >
      <span className={cn(isSkill ? "min-w-0 break-all" : "min-w-0 truncate")}>
        {resolveLabel(item.label, item.labelKey)}
      </span>
      {item.descriptionKey ? (
        <span
          className={cn(
            "truncate app-text-9 text-muted-foreground/70",
            isSkill && "max-w-[40%]",
          )}
        >
          {t(item.descriptionKey as never) as string}
        </span>
      ) : item.description ? (
        <span
          className={cn(
            "truncate app-text-9 text-muted-foreground/70",
            isSkill && "max-w-[40%]",
          )}
        >
          {item.description}
        </span>
      ) : null}
      <span className="ml-auto flex shrink-0 items-center gap-1 app-text-9 text-muted-foreground/70">
        {countLabel}
        {isWorkspace && item.selected ? (
          <CheckIcon aria-hidden="true" size={13} />
        ) : null}
        {item.level === "launcher" ? (
          <ChevronRightIcon size={12} aria-hidden="true" />
        ) : null}
      </span>
    </div>
  );
}
