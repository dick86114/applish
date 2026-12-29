import { useEffect, useRef, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { focusInitialTarget, restoreFocus, trapTabKey } from '../lib/focus';

interface ModalProps {
  onClose: () => void;
  labelledBy: string;
  children: ReactNode;
  variant?: 'sheet' | 'dialog' | 'bottom-sheet';
  size?: 'sm' | 'md' | 'lg';
  busy?: boolean;
  initialFocusSelector?: string;
}

/**
 * Accessible modal rendered into document.body (the admin window has
 * overflow/backdrop-filter, which would otherwise clip fixed overlays).
 * Handles initial focus, focus trap, Escape and backdrop dismissal.
 */
export function Modal({
  onClose,
  labelledBy,
  children,
  variant = 'sheet',
  size = 'md',
  busy = false,
  initialFocusSelector,
}: ModalProps) {
  const dialogRef = useRef<HTMLDivElement>(null);
  const previouslyFocused = useRef<HTMLElement | null>(null);
  const onCloseRef = useRef(onClose);
  const busyRef = useRef(busy);
  onCloseRef.current = onClose;
  busyRef.current = busy;

  useEffect(() => {
    previouslyFocused.current =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const dialog = dialogRef.current;
    if (dialog) focusInitialTarget(dialog, initialFocusSelector);

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        if (!busyRef.current) {
          event.preventDefault();
          onCloseRef.current();
        }
        return;
      }
      if (event.key !== 'Tab' || !dialogRef.current) return;
      trapTabKey(event, dialogRef.current);
    };

    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('keydown', onKeyDown);
      // The opener may have become hidden/unmounted while the modal was open
      // (e.g. resizing from three-pane into the closed tablet drawer).
      restoreFocus(previouslyFocused.current);
    };
  }, [initialFocusSelector]);

  return createPortal(
    <div
      className={`overlay ${variant === 'dialog' ? 'overlay-center' : ''} ${
        variant === 'bottom-sheet' ? 'overlay-bottom-sheet' : ''
      }`}
      onMouseDown={(event) => {
        if (event.target !== event.currentTarget) return;
        // Keep focus from blurring to <body> so the cleanup's restoreFocus
        // returns it to the opener after the overlay unmounts.
        event.preventDefault();
        if (!busy) onClose();
      }}
    >
      <div
        ref={dialogRef}
        className={
          variant === 'bottom-sheet'
            ? 'bottom-sheet'
            : variant === 'sheet'
              ? 'sheet'
              : `dialog ${size === 'sm' ? 'dialog-sm' : size === 'lg' ? 'dialog-lg' : ''}`
        }
        role="dialog"
        aria-modal="true"
        aria-labelledby={labelledBy}
        tabIndex={-1}
      >
        {children}
      </div>
    </div>,
    document.body,
  );
}
