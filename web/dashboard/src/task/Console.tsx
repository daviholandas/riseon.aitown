import { useEffect, useRef, useState } from 'react';
import { actions, isClosed, isRemoved, sanitizeSingleLine, sanitizeText, state, type TaskDetail } from '../../js/app/shell.js';
import { t } from '../i18n';
import {
  MESSAGE_MODES,
  MESSAGE_MODE_LABELS,
  availableMessageModes,
  availableMessageReceivers,
  type MessageMode,
  type MessageReceiver,
} from './messages';

function receiverButtonText(receiver: MessageReceiver): string {
  if (receiver.kind === 'lead') return t('console.receiverLead');
  if (receiver.kind === 'engineer') return t('console.receiverEngineer');
  const short = receiver.label.replace(/^Parte:\s*/i, '');
  return `${sanitizeSingleLine(short, 14)}:`;
}

function estimateRows(text: string): number {
  const lines = text.split('\n');
  let total = lines.length;
  for (const line of lines) {
    if (line.length > 42) total += Math.floor((line.length - 1) / 42);
  }
  return Math.min(4, Math.max(1, total));
}

export function Console({ task }: { task: TaskDetail }) {
  const [, bump] = useState(0);
  const [menuOpen, setMenuOpen] = useState(false);
  const pickerRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLTextAreaElement>(null);

  const visible = Boolean(state.clis.data?.enabled) && !isClosed(task) && !isRemoved(task);
  const receivers = visible ? availableMessageReceivers(task, task.plan) : [];

  useEffect(() => {
    if (!menuOpen) return undefined;
    const onPointerDown = (event: PointerEvent) => {
      if (pickerRef.current && !pickerRef.current.contains(event.target as Node)) {
        setMenuOpen(false);
      }
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') setMenuOpen(false);
    };
    document.addEventListener('pointerdown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [menuOpen]);

  if (!visible || receivers.length === 0) return null;

  const draft = state.detailUi.messageDraft;
  const lead = receivers.find((r) => r.kind === 'lead') ?? receivers[0];
  const activeReceiver = receivers.find((r) => r.value === draft.to) ?? lead;
  const activeTo = activeReceiver.value;
  if (draft.to !== activeTo) draft.to = activeTo;

  const allowedModes = availableMessageModes(task, activeTo, task.plan);
  const activeMode: MessageMode = allowedModes.includes(draft.mode) ? draft.mode : allowedModes[0];
  if (draft.mode !== activeMode) draft.mode = activeMode;

  const showScope = draft.text.trim().length > 0 || draft.changesScope;
  const canSend = !draft.sending && draft.text.trim().length > 0;
  const rows = estimateRows(draft.text);

  const submit = () => {
    if (!canSend) return;
    void actions.sendMessage(task, {
      to: activeTo,
      mode: activeMode,
      text: draft.text,
      changesScope: draft.changesScope,
    });
  };

  const retry = () => {
    if (draft.sending) return;
    const payload = draft.pendingPayload
      ? { ...draft.pendingPayload }
      : { to: activeTo, mode: activeMode, text: draft.text, changesScope: draft.changesScope };
    void actions.sendMessage(task, payload);
  };

  return (
    <section className="sticky-console" aria-label={t('console.label')}>
      {draft.error && (
        <div className="console-error" role="alert">
          <span className="console-error-text">{sanitizeText(draft.error)}</span>
          {draft.pendingId && (
            <button
              type="button"
              className="af-btn af-btn-xs"
              data-focus-key="message-retry"
              disabled={draft.sending}
              onClick={retry}
            >
              {t('console.retry')}
            </button>
          )}
        </div>
      )}

      <div className="console-modes">
        <div ref={pickerRef} className="console-receiver-wrap">
          <button
            type="button"
            className="console-receiver-btn af-mono"
            data-focus-key="console-receiver"
            aria-label={t('console.receiverLabel')}
            aria-haspopup="listbox"
            aria-expanded={menuOpen}
            disabled={draft.sending}
            onClick={() => setMenuOpen((prev) => !prev)}
          >
            <span>{receiverButtonText(activeReceiver)}</span>
            <span className="console-receiver-caret" aria-hidden="true">▾</span>
          </button>
          {menuOpen && (
            <div className="console-receiver-menu" role="listbox" aria-label={t('console.receiverLabel')}>
              {receivers.map((receiver) => {
                const selected = receiver.value === activeTo;
                return (
                  <button
                    key={receiver.value}
                    type="button"
                    role="option"
                    aria-selected={selected}
                    className={selected ? 'console-receiver-opt is-selected' : 'console-receiver-opt'}
                    onClick={() => {
                      draft.to = receiver.value;
                      setMenuOpen(false);
                      actions.notifyUserAction();
                    }}
                  >
                    {receiver.label}
                  </button>
                );
              })}
            </div>
          )}
        </div>

        <div className="console-mode-group" role="group" aria-label={t('console.modesLabel')}>
          {MESSAGE_MODES.map((mode) => {
            const allowed = allowedModes.includes(mode);
            const active = activeMode === mode;
            return (
              <button
                key={mode}
                type="button"
                className={active ? 'console-mode-btn is-active' : 'console-mode-btn'}
                data-focus-key={`message-mode:${mode}`}
                data-mode={mode}
                aria-pressed={active}
                disabled={draft.sending || !allowed}
                onClick={() => {
                  if (!allowed) return;
                  draft.mode = mode;
                  actions.notifyUserAction();
                }}
              >
                {MESSAGE_MODE_LABELS[mode]}
              </button>
            );
          })}
        </div>
      </div>

      {showScope && (
        <div className="console-scope">
          <label className="console-scope-label" htmlFor="console-changes-scope">
            <input
              id="console-changes-scope"
              type="checkbox"
              checked={draft.changesScope}
              disabled={draft.sending}
              data-focus-key="message-changes-scope"
              onChange={(event) => {
                draft.changesScope = Boolean(event.target.checked);
                bump((n) => n + 1);
              }}
            />
            <span>{t('console.scope')}</span>
          </label>
          {draft.changesScope && (
            <p className="console-scope-warning" role="status">
              {t('console.scopeWarning')}
            </p>
          )}
        </div>
      )}

      <form
        className="console-form"
        onSubmit={(event) => {
          event.preventDefault();
          submit();
        }}
      >
        <textarea
          ref={inputRef}
          id="console-message-text"
          className="console-input"
          rows={rows}
          maxLength={4000}
          placeholder={t('console.placeholder')}
          aria-label={t('console.label')}
          autoComplete="off"
          disabled={draft.sending}
          value={draft.text}
          data-focus-key="message-text"
          onChange={(event) => {
            draft.text = event.target.value;
            bump((n) => n + 1);
          }}
          onKeyDown={(event) => {
            if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing) {
              event.preventDefault();
              submit();
            }
          }}
        />
        <button
          type="submit"
          className="af-btn af-btn-forge console-send-btn"
          aria-label={t('console.send')}
          disabled={!canSend}
          data-focus-key="message-send"
        >
          {t('console.sendGlyph')}
        </button>
      </form>
    </section>
  );
}
