import { useEffect, useId, useRef, type ReactNode } from "react";
import { useT } from "../lib/i18n";

/**
 * Copied from Push Hub; the title id is per dialog here, since a screen may hold more than one.
 * Native <dialog> opened with showModal(): focus trap, Escape and backdrop for free.
 * `dismissible` false (a task is running) blocks Escape and the backdrop; the caller ends the task itself.
 * `showClose` false drops the header Close button when the footer has its own way out.
 */
export function Dialog({ open, onClose, title, children, footer, dismissible = true, showClose = true }: {
  open: boolean; onClose: () => void; title: string; children: ReactNode; footer?: ReactNode;
  dismissible?: boolean; showClose?: boolean;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const t = useT();
  useEffect(() => {
    const d = ref.current;
    if (!d) return;
    if (open && !d.open) d.showModal();
    if (!open && d.open) d.close();
  }, [open]);
  return (
    <dialog ref={ref} className="dialog" aria-labelledby={titleId}
      // Escape fires `cancel` first; refusing it keeps the dialog open.
      onKeyDown={(e) => { if (!dismissible && e.key === "Escape") e.preventDefault(); }}
      onCancel={(e) => { if (!dismissible) e.preventDefault(); }}
      onClose={() => {
        // A browser may close it anyway (a second Escape is not cancelable): the caller still wants it open, so
        // open it again instead of leaving the state and the dialog out of step.
        const d = ref.current;
        if (open && !dismissible && d && !d.open) { d.showModal(); return; }
        onClose();
      }}
      onClick={(e) => { if (dismissible && e.target === ref.current) onClose(); }}>
      {open && (
        <div>
          <div className="panel__head">
            <h2 id={titleId} className="panel__title">{title}</h2>
            {showClose && <button type="button" className="btn btn--ghost btn--sm" onClick={onClose} aria-label={t("common.close")}>{t("common.close")}</button>}
          </div>
          <div className="panel__body">{children}</div>
          {footer && <div className="dialog__foot">{footer}</div>}
        </div>
      )}
    </dialog>
  );
}
