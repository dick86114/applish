import { useEffect, useState } from 'react';

/**
 * Layout constants shared by the resizable desktop shell.
 *
 * Keep WIDE_SHELL_MIN_WIDTH in sync with the `max-width: 1180px` media query in
 * styles.css: the separator only exists when the three-pane layout (sidebar,
 * main column, inspector) is active.
 */
export const WIDE_SHELL_MIN_WIDTH = 1181;
export const DRAWER_MIN_WIDTH = 769;
export const DRAWER_MAX_WIDTH = 1180;
/** <=768px uses the mobile shell (topbar + bottom tabs + full-screen drill pages). */
export const MOBILE_MAX_WIDTH = 768;
export const INSPECTOR_WIDTH_KEY = 'applist.inspectorWidth';
export const INSPECTOR_ELEMENT_ID = 'release-inspector';
export const INSPECTOR_MIN_WIDTH = 360;
export const INSPECTOR_MAX_WIDTH = 720;
export const INSPECTOR_DEFAULT_MIN = 400;
export const INSPECTOR_DEFAULT_MAX = 460;
export const INSPECTOR_DEFAULT_RATIO = 0.3;
export const INSPECTOR_MAX_VIEWPORT_RATIO = 0.55;
export const INSPECTOR_MAIN_MIN_WIDTH = 480;
export const RESIZE_HANDLE_WIDTH = 8;
export const RESIZE_KEYBOARD_STEP = 16;
export const SIDEBAR_WIDTH_WIDE = 232;
export const SIDEBAR_WIDTH_MID = 208;
export const SIDEBAR_WIDTH_NARROW = 196;

/** Where the inspector lives at a given viewport width (mirrors CSS breakpoints). */
export type InspectorLayoutMode = 'three-pane' | 'drawer' | 'stacked';

export function inspectorLayoutModeFor(viewportWidth: number): InspectorLayoutMode {
  if (viewportWidth >= WIDE_SHELL_MIN_WIDTH) return 'three-pane';
  if (viewportWidth >= DRAWER_MIN_WIDTH) return 'drawer';
  return 'stacked';
}

/** Whether a viewport width falls in the <=768px mobile shell. */
export function isMobileViewport(viewportWidth: number): boolean {
  return viewportWidth <= MOBILE_MAX_WIDTH;
}

/** Rendered sidebar width in the three-pane layout (1181px and above). */
export function sidebarWidthFor(viewportWidth: number): number {
  if (viewportWidth >= 1281) return SIDEBAR_WIDTH_WIDE;
  if (viewportWidth >= WIDE_SHELL_MIN_WIDTH) return SIDEBAR_WIDTH_MID;
  return SIDEBAR_WIDTH_NARROW;
}

/** Default inspector width: CSS `clamp(400px, 30vw, 460px)` evaluated in pixels. */
export function defaultInspectorWidth(viewportWidth: number): number {
  if (!Number.isFinite(viewportWidth) || viewportWidth <= 0) {
    return INSPECTOR_DEFAULT_MIN;
  }
  const preferred = Math.min(
    INSPECTOR_DEFAULT_MAX,
    Math.max(INSPECTOR_DEFAULT_MIN, viewportWidth * INSPECTOR_DEFAULT_RATIO),
  );
  return Math.round(preferred);
}

export interface InspectorWidthBounds {
  min: number;
  max: number;
}

/**
 * Effective draggable bounds: absolute 360–720px intersected with a 55%
 * viewport cap and the space left after sidebar, handle and the main column's
 * minimum width (so dragging never introduces horizontal scrolling).
 */
export function inspectorBounds(viewportWidth: number): InspectorWidthBounds {
  const vw =
    Number.isFinite(viewportWidth) && viewportWidth > 0
      ? viewportWidth
      : WIDE_SHELL_MIN_WIDTH;
  const maxByViewport = Math.floor(vw * INSPECTOR_MAX_VIEWPORT_RATIO);
  const maxByMainColumn = Math.floor(
    vw - sidebarWidthFor(vw) - RESIZE_HANDLE_WIDTH - INSPECTOR_MAIN_MIN_WIDTH,
  );
  const max = Math.max(0, Math.min(INSPECTOR_MAX_WIDTH, maxByViewport, maxByMainColumn));
  const min = Math.min(INSPECTOR_MIN_WIDTH, max);
  return { min, max };
}

/** Clamp a requested inspector width into the effective draggable bounds. */
export function clampInspectorWidth(width: number, viewportWidth: number): number {
  const { min, max } = inspectorBounds(viewportWidth);
  const requested = Number.isFinite(width) ? width : defaultInspectorWidth(viewportWidth);
  return Math.round(Math.min(max, Math.max(min, requested)));
}

/** Parse a stored preference; non-numeric or out-of-range values fall back to default. */
export function parseStoredInspectorWidth(raw: string | null | undefined): number | null {
  if (raw === null || raw === undefined) return null;
  const trimmed = raw.trim();
  if (trimmed === '') return null;
  const value = Number(trimmed);
  if (!Number.isFinite(value)) return null;
  if (value < INSPECTOR_MIN_WIDTH || value > INSPECTOR_MAX_WIDTH) return null;
  return Math.round(value);
}

export function readStoredInspectorWidth(): number | null {
  try {
    return parseStoredInspectorWidth(window.localStorage.getItem(INSPECTOR_WIDTH_KEY));
  } catch {
    /* storage may be blocked or unavailable */
    return null;
  }
}

export function writeStoredInspectorWidth(width: number | null): void {
  try {
    if (width === null) window.localStorage.removeItem(INSPECTOR_WIDTH_KEY);
    else window.localStorage.setItem(INSPECTOR_WIDTH_KEY, String(Math.round(width)));
  } catch {
    /* storage may be blocked or unavailable */
  }
}

/** Track window.innerWidth with a resize listener (test-friendly in jsdom). */
export function useViewportWidth(): number {
  const [width, setWidth] = useState(() =>
    typeof window === 'undefined' ? 0 : window.innerWidth,
  );

  useEffect(() => {
    if (typeof window === 'undefined') return undefined;
    const onResize = () => setWidth(window.innerWidth);
    window.addEventListener('resize', onResize);
    return () => window.removeEventListener('resize', onResize);
  }, []);

  return width;
}
