import { useEffect, useId, useRef, type ReactNode } from 'react';
import { t } from '../i18n';
import { Icon } from './Icon';

interface DialogProps {
  title: string;
  onClose: () => void;
  error?: string | null;
  busy?: boolean;
  children: ReactNode;
  footer?: ReactNode;
  describedBy?: string;
  kind?: string;
}

// Dialog wraps the native <dialog> element with modal focus trapping, focus restoration, Escape/backdrop close,
// and an inline error banner for server refusals.
export function Dialog({ title, onClose, error, busy = false, children, footer, describedBy, kind }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null);
  const pressedOnBackdrop = useRef(false);
  const onCloseRef = useRef(onClose);
  const busyRef = useRef(busy);
  const titleId = useId();

  onCloseRef.current = onClose;
  busyRef.current = busy;

  useEffect(() => {
    const dialog = ref.current;
    if (!dialog) return undefined;
    const prevFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    if (!dialog.open) dialog.showModal();

    const first = dialog.querySelector<HTMLElement>('[data-autofocus]');
    if (first) first.focus();

    const handleCancel = (ev: Event) => {
      ev.preventDefault();
      if (!busyRef.current) onCloseRef.current();
    };
    dialog.addEventListener('cancel', handleCancel);

    return () => {
      dialog.removeEventListener('cancel', handleCancel);
      if (dialog.open) dialog.close();
      if (prevFocus && prevFocus.isConnected) prevFocus.focus();
    };
  }, []);

  return (
    <dialog
      ref={ref}
      className="ta-dialog"
      data-dialog-kind={kind}
      aria-labelledby={titleId}
      aria-describedby={describedBy}
      aria-busy={busy ? 'true' : undefined}
      onPointerDown={(ev) => {
        pressedOnBackdrop.current = ev.target === ref.current;
      }}
      onClick={(ev) => {
        const startedOnBackdrop = pressedOnBackdrop.current;
        pressedOnBackdrop.current = false;
        if (startedOnBackdrop && ev.target === ref.current && !busy) onClose();
      }}
    >
      <div className="ta-dialog-head">
        <h2 id={titleId} className="ta-dialog-title">
          {title}
        </h2>
        <button
          type="button"
          className="ta-dialog-close"
          aria-label={t('taskActions.closeDialog')}
          disabled={busy}
          onClick={() => {
            if (!busy) onClose();
          }}
        >
          <Icon name="close" className="icon icon-sm" />
        </button>
      </div>
      <div className="ta-dialog-body">
        {error && (
          <p className="ta-error-banner" role="alert">
            {error}
          </p>
        )}
        {children}
      </div>
      {footer && <div className="ta-dialog-foot">{footer}</div>}
    </dialog>
  );
}
