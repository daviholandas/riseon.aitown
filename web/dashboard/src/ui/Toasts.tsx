import { useEffect, useRef, useState, useSyncExternalStore } from 'react';
import { createPortal } from 'react-dom';
import { acknowledgeNotice, getNotices, setToastPaused, subscribeNotices, type ToastNotice } from '../../js/app/notices.js';
import { sanitizeText } from '../../js/app/shell.js';
import { Icon } from './Icon';

const tones: Record<string, { className: string; icon: string }> = {
  info: { className: 'toast-info', icon: 'ok' },
  good: { className: 'toast-good', icon: 'ok' },
  warn: { className: 'toast-warn', icon: 'alert' },
  error: { className: 'toast-error', icon: 'no' },
};

export function Toasts() {
  const { toasts, announcements } = useSyncExternalStore(subscribeNotices, getNotices);
  const announcement = announcements[0];
  const dialogOrder = useRef<HTMLDialogElement[]>([]);
  const [liveText, setLiveText] = useState('');
  const [modal, setModal] = useState<HTMLDialogElement | null>(null);

  useEffect(() => {
    setLiveText('');
    if (!announcement) return;
    const timer = window.setTimeout(() => setLiveText(sanitizeText(announcement.message)), 20);
    const next = window.setTimeout(() => acknowledgeNotice(announcement.id), 1200);
    return () => { window.clearTimeout(timer); window.clearTimeout(next); };
  }, [announcement]);

  useEffect(() => {
    const update = () => {
      const dialogs = Array.from(document.querySelectorAll<HTMLDialogElement>('dialog[open]'));
      const ordered = dialogOrder.current.filter((dialog) => dialogs.includes(dialog));
      for (const dialog of dialogs) if (!ordered.includes(dialog)) ordered.push(dialog);
      dialogOrder.current = ordered;
      setModal(ordered.at(-1) ?? null);
    };
    const observer = new MutationObserver(update);
    observer.observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ['open'] });
    update();
    return () => observer.disconnect();
  }, []);

  const live = <div className="sr-only" role="status" aria-live="polite" aria-atomic="true">{liveText}</div>;
  const visual = <div id="toast-region" className="toast-region">
    {toasts.map((toast) => <Toast key={toast.id} toast={toast} />)}
  </div>;
  return <>
    <div id="live-announcer" className="sr-only" role="status" aria-live="polite" aria-atomic="true">{liveText}</div>
    {modal ? createPortal(<>{live}{visual}</>, modal) : visual}
  </>;
}

function Toast({ toast }: { toast: ToastNotice }) {
  const tone = tones[toast.tone] ?? tones.info;
  useEffect(() => () => {
    setToastPaused(toast.id, 'pointer', false);
    setToastPaused(toast.id, 'focus', false);
  }, [toast.id]);
  return <div className={`toast ${tone.className}${toast.leaving ? ' toast-leave' : ''}`} tabIndex={0}
    onPointerEnter={() => setToastPaused(toast.id, 'pointer', true)}
    onPointerLeave={() => setToastPaused(toast.id, 'pointer', false)}
    onFocus={() => setToastPaused(toast.id, 'focus', true)}
    onBlur={(event) => {
      if (!event.currentTarget.contains(event.relatedTarget)) setToastPaused(toast.id, 'focus', false);
    }}>
    <Icon name={tone.icon} className="icon icon-sm" />
    <span>{sanitizeText(toast.message)}</span>
  </div>;
}
