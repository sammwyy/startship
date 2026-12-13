import { useEffect, useLayoutEffect, useRef, type ReactNode } from "react";
import { NavLink, useHref } from "react-router-dom";
import { Icon } from "./Icon";

export interface SidebarItem {
  key: string;
  to: string;
  name: string;
  icon: string;
  end?: boolean;
}

export interface SidebarMenuState {
  item: SidebarItem;
  x: number;
  y: number;
  mobile: boolean;
  trigger: HTMLElement;
}

const longPressDelay = 500;

export function SidebarLink({
  item,
  onMenu,
}: {
  item: SidebarItem;
  onMenu: (
    item: SidebarItem,
    x: number,
    y: number,
    trigger: HTMLElement,
  ) => void;
}) {
  const press = useRef<{ timer: number; x: number; y: number } | null>(null);
  const suppressClick = useRef(false);
  const cancel = () => {
    if (press.current) window.clearTimeout(press.current.timer);
    press.current = null;
  };
  useEffect(() => cancel, []);
  return (
    <NavLink
      to={item.to}
      end={item.end}
      aria-label={item.name}
      title={item.name}
      onContextMenu={(event) => {
        event.preventDefault();
        cancel();
        const target = event.currentTarget;
        if (event.clientX || event.clientY) {
          onMenu(item, event.clientX, event.clientY, target);
        } else {
          const box = target.getBoundingClientRect();
          onMenu(item, box.left + 16, box.bottom, target);
        }
      }}
      onTouchStart={(event) => {
        const touch = event.touches[0];
        const target = event.currentTarget;
        suppressClick.current = false;
        cancel();
        if (!touch || event.touches.length > 1) return;
        press.current = {
          x: touch.clientX,
          y: touch.clientY,
          timer: window.setTimeout(() => {
            press.current = null;
            suppressClick.current = true;
            onMenu(item, touch.clientX, touch.clientY, target);
          }, longPressDelay),
        };
      }}
      onTouchMove={(event) => {
        const touch = event.touches[0];
        if (
          press.current &&
          touch &&
          Math.hypot(
            touch.clientX - press.current.x,
            touch.clientY - press.current.y,
          ) > 10
        )
          cancel();
      }}
      onTouchEnd={cancel}
      onTouchCancel={cancel}
      onClick={(event) => {
        if (!suppressClick.current) return;
        suppressClick.current = false;
        event.preventDefault();
      }}
    >
      <Icon name={item.icon} />
      <span>{item.name}</span>
    </NavLink>
  );
}

export function SidebarMenu({
  menu,
  favorite,
  hidden,
  canMoveUp,
  canMoveDown,
  onClose,
  onFavorite,
  onMove,
  onHidden,
}: {
  menu: SidebarMenuState;
  favorite: boolean;
  hidden: boolean;
  canMoveUp: boolean;
  canMoveDown: boolean;
  onClose: (restoreFocus?: boolean) => void;
  onFavorite: (favorite: boolean) => void;
  onMove: (offset: -1 | 1) => void;
  onHidden: (hidden: boolean) => void;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const href = useHref(menu.item.to);
  const close = useRef(onClose);
  close.current = onClose;
  useLayoutEffect(() => {
    const node = ref.current;
    if (!node) return;
    node.showPopover?.();
    const box = node.getBoundingClientRect();
    node.style.left = `${Math.max(8, Math.min(menu.x, window.innerWidth - box.width - 8))}px`;
    node.style.top = `${Math.max(8, Math.min(menu.y, window.innerHeight - box.height - 8))}px`;
    node.querySelector<HTMLElement>("a, button:not(:disabled)")?.focus();
  }, [menu]);
  useEffect(() => {
    const dismiss = (event: Event) => {
      if (!ref.current?.contains(event.target as Node)) close.current();
    };
    const key = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        close.current(true);
      }
    };
    const blur = () => close.current();
    document.addEventListener("pointerdown", dismiss, true);
    document.addEventListener("scroll", dismiss, true);
    document.addEventListener("keydown", key);
    window.addEventListener("resize", blur);
    window.addEventListener("blur", blur);
    return () => {
      document.removeEventListener("pointerdown", dismiss, true);
      document.removeEventListener("scroll", dismiss, true);
      document.removeEventListener("keydown", key);
      window.removeEventListener("resize", blur);
      window.removeEventListener("blur", blur);
    };
  }, []);
  const action = (
    label: string,
    icon: string,
    run: () => void,
    disabled = false,
  ): ReactNode => (
    <button
      type="button"
      role="menuitem"
      disabled={disabled}
      onClick={() => {
        run();
        onClose(true);
      }}
    >
      <Icon name={icon} />
      {label}
    </button>
  );
  return (
    <div
      ref={ref}
      className="sidebar-menu sidebar-context-menu"
      role="menu"
      aria-label={`${menu.item.name} options`}
      popover="manual"
      onKeyDown={(event) => {
        if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
        event.preventDefault();
        const items = [
          ...event.currentTarget.querySelectorAll<HTMLElement>(
            "a, button:not(:disabled)",
          ),
        ];
        const index = items.indexOf(document.activeElement as HTMLElement);
        const next = event.key === "ArrowDown" ? index + 1 : index - 1;
        items[(next + items.length) % items.length]?.focus();
      }}
    >
      <a
        role="menuitem"
        href={href}
        target="_blank"
        rel="noreferrer"
        onClick={() => onClose()}
      >
        <Icon name="arrow" />
        Open in new tab
      </a>
      <div className="menu-divider" role="separator" />
      {favorite ? (
        <>
          {action("Remove from favorites", "star-off", () => onFavorite(false))}
          {action("Move up", "up", () => onMove(-1), !canMoveUp)}
          {action("Move down", "down", () => onMove(1), !canMoveDown)}
        </>
      ) : (
        action("Add to favorites", "star", () => onFavorite(true))
      )}
      {hidden
        ? action("Show in sidebar", "eye", () => onHidden(false))
        : action("Hide from sidebar", "eye-off", () => onHidden(true))}
    </div>
  );
}
