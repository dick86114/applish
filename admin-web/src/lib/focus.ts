export const FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';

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
