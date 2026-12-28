import { useEffect, useRef, useState, type KeyboardEvent, type PointerEvent } from 'react';
import { INSPECTOR_ELEMENT_ID, RESIZE_KEYBOARD_STEP, clampInspectorWidth } from '../lib/layout';

interface ResizeHandleProps {
  /** Current inspector width in pixels (effective, already clamped). */
  width: number;
  min: number;
  max: number;
  viewportWidth: number;
  /** Live preview while dragging (does not persist). */
  onDragWidth: (width: number) => void;
  /** Commit after drag end or keyboard adjustment (updates + persists). */
  onCommitWidth: (width: number) => void;
  /** Double-click resets to the CSS default and clears the stored override. */
  onReset: () => void;
  /** Escape cancels an in-progress drag and restores the stored/default width. */
  onCancelDrag: () => void;
}

interface DragState {
  pointerId: number;
  startX: number;
  startWidth: number;
  lastWidth: number;
  moved: boolean;
}

/**
 * Vertical drag handle between the main column and the inspector.
 * Pointer drag resizes 1:1 (drag left widens the inspector); keyboard
 * ArrowLeft widens by 16px and ArrowRight narrows by 16px.
 */
export function ResizeHandle({
  width,
  min,
  max,
  viewportWidth,
  onDragWidth,
  onCommitWidth,
  onReset,
  onCancelDrag,
}: ResizeHandleProps) {
  const [dragging, setDragging] = useState(false);
  const dragRef = useRef<DragState | null>(null);
  const propsRef = useRef({
    viewportWidth,
    onDragWidth,
    onCommitWidth,
    onReset,
    onCancelDrag,
  });
  propsRef.current = {
    viewportWidth,
    onDragWidth,
    onCommitWidth,
    onReset,
    onCancelDrag,
  };

  useEffect(
    () => () => {
      document.body.classList.remove('is-resizing-inspector');
    },
    [],
  );

  useEffect(() => {
    if (!dragging) return undefined;
    document.body.classList.add('is-resizing-inspector');

    const finish = (pointerId: number | undefined): void => {
      const drag = dragRef.current;
      if (!drag || (pointerId !== undefined && pointerId !== drag.pointerId)) return;
      dragRef.current = null;
      document.body.classList.remove('is-resizing-inspector');
      setDragging(false);
      if (drag.moved) {
        propsRef.current.onCommitWidth(drag.lastWidth);
      }
    };

    const onPointerMove = (event: globalThis.PointerEvent): void => {
      const drag = dragRef.current;
      if (!drag || event.pointerId !== drag.pointerId) return;
      const delta = drag.startX - event.clientX;
      const next = clampInspectorWidth(
        drag.startWidth + delta,
        propsRef.current.viewportWidth,
      );
      if (next !== drag.lastWidth) {
        drag.moved = drag.moved || next !== drag.startWidth;
        drag.lastWidth = next;
        propsRef.current.onDragWidth(next);
      }
    };

    const onPointerUp = (event: globalThis.PointerEvent): void => {
      finish(event.pointerId);
    };

    const cancelDrag = (): void => {
      dragRef.current = null;
      document.body.classList.remove('is-resizing-inspector');
      setDragging(false);
      propsRef.current.onCancelDrag();
    };

    // pointercancel means the gesture was aborted (scroll, system gesture,
    // lost pointer): restore the pre-drag width like Escape, without persisting.
    const onPointerCancel = (event: globalThis.PointerEvent): void => {
      const drag = dragRef.current;
      if (!drag || event.pointerId !== drag.pointerId) return;
      cancelDrag();
    };

    const onKeyDown = (event: globalThis.KeyboardEvent): void => {
      if (event.key !== 'Escape' || !dragRef.current) return;
      event.preventDefault();
      cancelDrag();
    };

    window.addEventListener('pointermove', onPointerMove);
    window.addEventListener('pointerup', onPointerUp);
    window.addEventListener('pointercancel', onPointerCancel);
    window.addEventListener('keydown', onKeyDown);
    return () => {
      window.removeEventListener('pointermove', onPointerMove);
      window.removeEventListener('pointerup', onPointerUp);
      window.removeEventListener('pointercancel', onPointerCancel);
      window.removeEventListener('keydown', onKeyDown);
      document.body.classList.remove('is-resizing-inspector');
    };
  }, [dragging]);

  const handlePointerDown = (event: PointerEvent<HTMLDivElement>) => {
    if (event.button !== undefined && event.button !== 0) return;
    if (dragRef.current) return;
    // Do not call preventDefault here: canceling pointerdown can suppress the
    // compatibility mouse events that produce click/dblclick (double-click reset).
    event.currentTarget.focus({ preventScroll: true });
    document.body.classList.add('is-resizing-inspector');
    dragRef.current = {
      pointerId: event.pointerId,
      startX: event.clientX,
      startWidth: width,
      lastWidth: width,
      moved: false,
    };
    try {
      event.currentTarget.setPointerCapture?.(event.pointerId);
    } catch {
      /* pointer capture may be unavailable */
    }
    setDragging(true);
  };

  const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    let next: number | null = null;
    if (event.key === 'ArrowLeft') {
      next = clampInspectorWidth(width + RESIZE_KEYBOARD_STEP, viewportWidth);
    } else if (event.key === 'ArrowRight') {
      next = clampInspectorWidth(width - RESIZE_KEYBOARD_STEP, viewportWidth);
    } else if (event.key === 'Home') {
      next = min;
    } else if (event.key === 'End') {
      next = max;
    }
    if (next === null) return;
    event.preventDefault();
    // No-op at a clamp boundary: keep the stored preference untouched so a
    // wider viewport later can restore the original persisted width.
    if (next === width) return;
    onCommitWidth(next);
  };

  return (
    <div
      className={`resize-handle ${dragging ? 'is-dragging' : ''}`}
      role="separator"
      aria-orientation="vertical"
      aria-label="调整详情栏宽度"
      aria-controls={INSPECTOR_ELEMENT_ID}
      aria-valuemin={min}
      aria-valuemax={max}
      aria-valuenow={width}
      aria-valuetext={`${width}px`}
      tabIndex={0}
      title="拖动调整详情栏宽度（双击复位；← 加宽 / → 变窄）"
      onPointerDown={handlePointerDown}
      onKeyDown={handleKeyDown}
      onDoubleClick={(event) => {
        event.preventDefault();
        onReset();
      }}
    >
      <span className="resize-badge" aria-hidden="true">
        {dragging ? `${width}px` : ''}
      </span>
    </div>
  );
}
