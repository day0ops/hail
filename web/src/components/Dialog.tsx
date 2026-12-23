import { useLayoutEffect, useRef, type ReactNode } from "react";

interface DialogProps {
  /** Accessible name. */
  label: string;
  /** Asked to close, by Escape or a click on the backdrop. The owner closes the dialog by unmounting it. */
  onClose: () => void;
  children: ReactNode;
}

/**
 * A modal over the whole page, open for as long as it is mounted. The native
 * modal keeps focus inside, makes the page behind it inert, and returns focus
 * to the opener when it closes.
 */
export function Dialog({ label, onClose, children }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null);

  // A layout effect, because only a dialog closed while still in the document returns focus.
  useLayoutEffect(() => {
    const dialog = ref.current!;
    dialog.showModal();
    return () => dialog.close();
  }, []);

  return (
    <dialog
      ref={ref}
      className="dialog"
      aria-label={label}
      onCancel={(e) => {
        e.preventDefault();
        onClose();
      }}
      onClose={({ currentTarget: dialog }) => {
        // Chrome closes on a repeated Escape whatever onCancel says; an owner that declined still shows it.
        if (dialog.isConnected && !dialog.open) dialog.showModal();
      }}
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="dialog__panel">{children}</div>
    </dialog>
  );
}
