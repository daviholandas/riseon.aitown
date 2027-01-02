import { useEffect, useRef, useState } from 'react';
import { actions, sanitizeSingleLine, type Preparation as PreparationRecord } from '../../js/app/shell.js';
import { t, type MessageKey } from '../i18n';
import { Chip } from '../ui/parts';
import { Dialog } from '../ui/Dialog';
import { useAction } from './useAction';
import { Diagnosis } from './prepare/Diagnosis';
import { Choices } from './prepare/Choices';
import { PullRequest } from './prepare/PullRequest';
import { Connection } from './prepare/Connection';
import { Done } from './prepare/Done';

const steps: MessageKey[] = ['prep.diag', 'prep.choices', 'prep.pr', 'prep.connection', 'prep.done'];
function stepFor(prep: PreparationRecord): number {
  if (prep.state === 'connected') return 4;
  if (prep.state === 'merged') return 3;
  if (prep.state === 'pr_open') return 2;
  if (prep.state === 'choices') return 1;
  if (prep.state === 'failed' && ['workflows_permission', 'branch_conflict'].includes(prep.error_kind || '')) {
    return prep.failed_state === 'pr_open' ? 2 : 1;
  }
  return 0;
}

export function Preparation({
  prep,
  focus,
  onFocused,
  onDismiss,
}: {
  prep: PreparationRecord;
  focus: boolean;
  onFocused: () => void;
  onDismiss: () => void;
}) {
  const current = stepFor(prep);
  const [view, setView] = useState<number | null>(null);
  const [confirm, setConfirm] = useState(false);
  const card = useRef<HTMLElement>(null);
  const { busy, error, run } = useAction();
  const selected = view === null || view > current ? current : view;
  useEffect(() => {
    if (!focus || !card.current) return;
    card.current.scrollIntoView({ block: 'start' });
    card.current.focus({ preventScroll: true });
    onFocused();
  }, [focus, onFocused]);
  const props = { prep, busy, error, run, readOnly: selected < current, onCancel: () => setConfirm(true), onDismiss };
  const next = () => {
    if (selected < current) {
      setView(null);
      return;
    }
    const target =
      current === 0
        ? prep.state === 'failed'
          ? 'prep-retry'
          : 'prep-refresh-diag'
        : current === 1
          ? prep.preview?.self_check_ok && !prep.preview.has_conflicts
            ? 'prep-open-pr'
            : 'prep-preview'
          : current === 2
            ? 'prep-check-merge'
            : current === 3
              ? 'prep-connect'
              : 'prep-board';
    const button = card.current?.querySelector<HTMLButtonElement>(`[data-focus-key="${target}"]`);
    if (current === 1 && button?.disabled) {
      card.current?.querySelector<HTMLButtonElement>('[data-focus-key="prep-preview"]')?.click();
    } else {
      button?.click();
    }
  };
  return (
    <section
      ref={card}
      tabIndex={-1}
      className="af-card af-rail-plasma preparation-card"
      data-prepare-repo={prep.repo}
      aria-label={sanitizeSingleLine(prep.repo)}
    >
      <div className="af-row">
        <strong className="af-mono projects-name">{sanitizeSingleLine(prep.repo)}</strong>
        <div className="projects-actions">
          <button
            type="button"
            className="af-btn af-btn-xs"
            data-focus-key="projects-refresh"
            aria-label={t('prep.refresh')}
            disabled={busy}
            onClick={() => void run(() => actions.loadPreparations(true))}
          >
            ↻
          </button>
          <Chip tone="plasma">{t('prep.step', { step: String(current + 1) })}</Chip>
        </div>
      </div>
      <div className="prepare-stepper af-mono" aria-label={t('prep.step', { step: String(current + 1) })}>
        {steps.map((label, index) => (
          <button
            key={label}
            type="button"
            className={
              index === current
                ? 'prepare-step prepare-step-current'
                : index < current
                  ? 'prepare-step prepare-step-done'
                  : 'prepare-step'
            }
            data-focus-key={`prep-step-${index + 1}`}
            aria-current={index === current ? 'step' : undefined}
            aria-pressed={selected === index}
            disabled={index > current || busy}
            onClick={() => setView(index === current ? null : index)}
          >
            {t(label)}
          </button>
        ))}
      </div>
      <button
        type="button"
        className="af-btn af-btn-forge prepare-next"
        data-focus-key="prep-next"
        disabled={busy}
        onClick={next}
      >
        {t('prep.next')}
      </button>
      {selected < current && <p className="af-mono">{t('prep.readOnly')}</p>}
      {error && (
        <p className="projects-error" role="alert">
          {error}
        </p>
      )}
      {selected === 0 && <Diagnosis {...props} />}
      {selected === 1 && <Choices {...props} />}
      {selected === 2 && <PullRequest {...props} />}
      {selected === 3 && <Connection {...props} />}
      {selected === 4 && <Done {...props} />}
      {confirm && (
        <Dialog
          title={t('prep.cancelTitle', { repo: sanitizeSingleLine(prep.repo) })}
          onClose={() => setConfirm(false)}
          busy={busy}
          error={error}
          footer={
            <>
              <button type="button" className="af-btn" disabled={busy} onClick={() => setConfirm(false)}>
                {t('projects.cancel')}
              </button>
              <button
                type="button"
                className="af-btn af-btn-crit"
                data-focus-key="prep-cancel-confirm"
                disabled={busy}
                onClick={() =>
                  void run(async () => {
                    await actions.cancelPreparation(prep.repo);
                    setConfirm(false);
                  })
                }
              >
                {t('prep.cancel')}
              </button>
            </>
          }
        >
          <p>{t('prep.cancelBody')}</p>
        </Dialog>
      )}
    </section>
  );
}
