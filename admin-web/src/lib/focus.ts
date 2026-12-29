export const FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';

/**
 * Visible fallback targets when the element that opened a modal/drawer is
 * gone or hidden after a layout change (e.g. three-pane → tablet drawer).
 */
export const FOCUS_RESTORE_FALLBACK_SELECTORS = [
  '#release-inspector.is-open .inspector-close',
  '#release-inspector.is-open',
  '#release-inspector.inspector-fullscreen .insp-back',
  '#release-inspector.inspector-fullscreen',
  '.vselect[aria-pressed="true"]',
];

/** Whether an element is connected, visible and not inside an inert/hidden tree. */
export function isElementVisible(element: HTMLElement | null): boolean {
  if (!element || !element.isConnected) return false;
  if (element.closest('[hidden], [aria-hidden="true"], [inert]')) return false;
  let node: HTMLElement | null = element;
  while (node) {
    const style = window.getComputedStyle(node);
    if (
      style.display === 'none' ||
      style.visibility === 'hidden' ||
      style.visibility === 'collapse'
    ) {
      return false;
    }
    node = node.parentElement;
  }
  if (typeof element.checkVisibility === 'function' && !element.checkVisibility()) return false;
  return true;
}

/** Whether focus is on the document root/body rather than a real control. */
export function isBodyFocusTarget(element: Element | null): boolean {
  return element === null || element === document.body || element === document.documentElement;
}

/** Focus an element if it is usable; returns whether focus actually moved there. */
export function focusElement(element: HTMLElement | null): boolean {
  if (!element || isBodyFocusTarget(element)) return false;
  if (!isElementVisible(element)) return false;
  element.focus({ preventScroll: true });
  return document.activeElement === element;
}

/**
 * Restore focus to the previously focused element, falling back to visible
 * drawer/trigger targets when it is stale, hidden or no longer focusable.
 * `body`/`html` are never valid restore targets (they report focus while
 * nothing useful is actually focused).
 */
export function restoreFocus(
  preferred: HTMLElement | null,
  fallbackSelectors: string[] = [],
): HTMLElement | null {
  if (preferred && !isBodyFocusTarget(preferred) && focusElement(preferred)) return preferred;
  for (const selector of [...fallbackSelectors, ...FOCUS_RESTORE_FALLBACK_SELECTORS]) {
    for (const candidate of Array.from(document.querySelectorAll<HTMLElement>(selector))) {
      if (focusElement(candidate)) return candidate;
    }
  }
  return null;
}

/** Enabled, tabbable descendants in DOM order. */
export function listFocusable(container: ParentNode | null): HTMLElement[] {
  if (!container) return [];
  return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
    (el) => el.tabIndex >= 0,
  );
}

/** Focus the first matching/focusable descendant, or the container itself. */
export function focusInitialTarget(
  container: HTMLElement,
  initialFocusSelector?: string,
): HTMLElement {
  const selectorTarget = initialFocusSelector
    ? container.querySelector<HTMLElement>(initialFocusSelector)
    : null;
  const target = selectorTarget ?? listFocusable(container)[0] ?? container;
  target.focus({ preventScroll: true });
  return target;
}

/**
 * Keep Tab focus trapped inside `container` (shared by Modal and the narrow
 * inspector drawer). Returns true when the browser default was prevented.
 */
export function trapTabKey(event: KeyboardEvent, container: HTMLElement): boolean {
  if (event.key !== 'Tab') return false;
  const nodes = listFocusable(container);
  if (nodes.length === 0) {
    event.preventDefault();
    container.focus({ preventScroll: true });
    return true;
  }
  const first = nodes[0];
  const last = nodes[nodes.length - 1];
  const active = document.activeElement;
  const activeInside = container.contains(active);
  if (event.shiftKey) {
    if (active === first || active === container || !activeInside) {
      event.preventDefault();
      last.focus();
      return true;
    }
  } else if (active === last || active === container || !activeInside) {
    event.preventDefault();
    first.focus();
    return true;
  }
  return false;
}
