import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from 'react';
import { createPortal } from 'react-dom';
import { FOCUSABLE_SELECTOR } from '../lib/focus';
import { IconMore } from './Icons';

export interface RowMenuItem {
  key: string;
  /** Visible label text. */
  label: ReactNode;
  /** Overrides the accessible name (kept compatible with older row actions). */
  ariaLabel?: string;
  icon?: ReactNode;
  onSelect?: () => void;
  /** Render as an external link menuitem instead of a button. */
  href?: string;
}

export const ROW_MENU_WIDTH = 204;
export const ROW_MENU_ITEM_HEIGHT = 38;
export const ROW_MENU_PADDING = 12;

export interface RowMenuPosition {
  top: number;
  left: number;
}

/**
 * Fixed-position menu placement: align to the trigger's right edge, open
 * below, flip above when there is not enough room (avoids `.list-scroll`
 * clipping because the menu is rendered into document.body via a portal).
 */
export function computeRowMenuPosition(
  rect: Pick<DOMRect, 'top' | 'bottom' | 'right'>,
  itemCount: number,
  viewportWidth: number,
  viewportHeight: number,
): RowMenuPosition {
  const menuHeight = Math.min(360, itemCount * ROW_MENU_ITEM_HEIGHT + ROW_MENU_PADDING);
  const margin = 8;
  const gap = 4;
  const vw = Number.isFinite(viewportWidth) && viewportWidth > 0 ? viewportWidth : 1024;
  const vh = Number.isFinite(viewportHeight) && viewportHeight > 0 ? viewportHeight : 768;
  const maxTop = Math.max(margin, vh - menuHeight - margin);
  const maxLeft = Math.max(margin, vw - ROW_MENU_WIDTH - margin);
  let top = rect.bottom + gap;
  if (top > maxTop) {
    const above = rect.top - menuHeight - gap;
    top = above >= margin ? above : maxTop;
  }
  let left = rect.right - ROW_MENU_WIDTH;
  const clamp = (value: number, min: number, max: number) =>
    Math.min(Math.max(value, min), max);
  top = clamp(top, margin, maxTop);
  left = clamp(left, margin, maxLeft);
  return { top: Math.round(top), left: Math.round(left) };
}

interface RowMenuProps {
  /** Accessible name of the trigger, e.g. 更多操作 v6.5.8（macOS · stable）. */
  triggerLabel: string;
  menuLabel: string;
  items: RowMenuItem[];
  triggerClassName?: string;
  onOpenChange?: (open: boolean) => void;
}

const MENU_ITEM_SELECTOR = '[role="menuitem"]';

export function RowMenu({
  triggerLabel,
  menuLabel,
  items,
  triggerClassName = 'row-icon-btn v-more-btn',
  onOpenChange,
}: RowMenuProps) {
  const [open, setOpen] = useState(false);
  const [position, setPosition] = useState<RowMenuPosition>({ top: 0, left: 0 });
  const triggerRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const menuId = useId();
  const openRef = useRef(open);
  openRef.current = open;
  const onOpenChangeRef = useRef(onOpenChange);
  onOpenChangeRef.current = onOpenChange;

  const setMenuOpen = useCallback((next: boolean) => {
    setOpen((prev) => {
      if (prev === next) return prev;
      onOpenChangeRef.current?.(next);
      return next;
    });
  }, []);

  const closeMenu = useCallback(
    (restoreFocus: boolean) => {
      setMenuOpen(false);
      if (restoreFocus) triggerRef.current?.focus({ preventScroll: true });
    },
    [setMenuOpen],
  );

  const updatePosition = useCallback(() => {
    const trigger = triggerRef.current;
    if (!trigger) return;
    const rect = trigger.getBoundingClientRect();
    setPosition(
      computeRowMenuPosition(rect, items.length, window.innerWidth, window.innerHeight),
    );
  }, [items.length]);

  useLayoutEffect(() => {
    if (!open) return;
    updatePosition();
    const first = menuRef.current?.querySelector<HTMLElement>(MENU_ITEM_SELECTOR);
    first?.focus({ preventScroll: true });
  }, [open, updatePosition]);

  useEffect(() => {
    if (!open) return undefined;
    const onPointerDown = (event: MouseEvent) => {
      const target = event.target as Node | null;
      if (menuRef.current?.contains(target)) return;
      if (triggerRef.current?.contains(target)) return;
      const targetElement = target instanceof Element ? target : null;
      if (targetElement?.closest(FOCUSABLE_SELECTOR)) {
        // Let the browser move focus to the clicked control's default target.
        closeMenu(false);
        return;
      }
      // Prevent the browser's default focus correction on a non-focusable
      // target (which would clear focus to <body> after we restore the trigger).
      event.preventDefault();
      closeMenu(true);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        closeMenu(true);
        return;
      }
      if (event.key === 'Tab') {
        // Restore the trigger before the browser advances focus from it.
        closeMenu(true);
        return;
      }
      const menu = menuRef.current;
      if (!menu) return;
      const nodes = Array.from(menu.querySelectorAll<HTMLElement>(MENU_ITEM_SELECTOR));
      if (nodes.length === 0) return;
      const active = document.activeElement;
      const index = nodes.findIndex((node) => node === active);
      let nextIndex: number | null = null;
      if (event.key === 'ArrowDown') nextIndex = index < 0 ? 0 : (index + 1) % nodes.length;
      else if (event.key === 'ArrowUp') nextIndex = index < 0 ? nodes.length - 1 : (index - 1 + nodes.length) % nodes.length;
      else if (event.key === 'Home') nextIndex = 0;
      else if (event.key === 'End') nextIndex = nodes.length - 1;
      if (nextIndex !== null) {
        event.preventDefault();
        nodes[nextIndex]?.focus({ preventScroll: true });
      }
    };
    const onViewportChange = () => {
      const trigger = triggerRef.current;
      if (!trigger) return;
      const rect = trigger.getBoundingClientRect();
      if (
        rect.bottom < 0 ||
        rect.top > window.innerHeight ||
        rect.right < 0 ||
        rect.left > window.innerWidth
      ) {
        closeMenu(true);
        return;
      }
      updatePosition();
    };
    document.addEventListener('mousedown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    window.addEventListener('resize', onViewportChange);
    window.addEventListener('scroll', onViewportChange, true);
    return () => {
      document.removeEventListener('mousedown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
      window.removeEventListener('resize', onViewportChange);
      window.removeEventListener('scroll', onViewportChange, true);
    };
  }, [open, closeMenu, updatePosition]);

  const handleAction = (item: RowMenuItem) => {
    // Restore focus to the trigger before opening a nested modal so the modal
    // captures the row trigger as its opener and returns focus there on cancel.
    closeMenu(true);
    item.onSelect?.();
  };

  return (
    <>
      <button
        ref={triggerRef}
        className={triggerClassName}
        type="button"
        aria-label={triggerLabel}
        title="更多操作"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        onClick={() => {
          if (open) closeMenu(false);
          else setMenuOpen(true);
        }}
      >
        <IconMore />
      </button>
      {open
        ? createPortal(
            <div
              ref={menuRef}
              id={menuId}
              className="menu row-menu"
              role="menu"
              aria-label={menuLabel}
              style={{ position: 'fixed', top: `${position.top}px`, left: `${position.left}px` }}
            >
              {items.map((item) =>
                item.href ? (
                  <a
                    key={item.key}
                    className="menu-item"
                    role="menuitem"
                    href={item.href}
                    target="_blank"
                    rel="noopener noreferrer"
                    aria-label={item.ariaLabel}
                    onClick={() => closeMenu(true)}
                  >
                    {item.icon}
                    <span>{item.label}</span>
                  </a>
                ) : (
                  <button
                    key={item.key}
                    className="menu-item"
                    type="button"
                    role="menuitem"
                    aria-label={item.ariaLabel}
                    onClick={() => handleAction(item)}
                  >
                    {item.icon}
                    <span>{item.label}</span>
                  </button>
                ),
              )}
            </div>,
            document.body,
          )
        : null}
    </>
  );
}
