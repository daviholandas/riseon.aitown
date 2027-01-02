import { useState, useSyncExternalStore } from 'react';
import { getDialogs, resolveDialog, subscribeDialogs, type CloseOptions, type ConfirmOptions } from '../../js/app/dialogs.js';
import { sanitizeSingleLine, sanitizeText } from '../../js/app/shell.js';
import { t } from '../i18n';
import { CreateTask } from '../shell/CreateTask';
import { Dialog } from './Dialog';
import { Markdown } from './Markdown';

function Confirm({ options, finish }: { options: ConfirmOptions; finish: (value: boolean) => void }) {
  return (
    <Dialog kind="confirm" title={sanitizeSingleLine(options.title)} onClose={() => finish(false)} footer={<>
      <button type="button" className="af-btn" data-autofocus={Boolean(options.preview) || undefined}
        onClick={() => finish(false)}>{t('dialogs.cancel')}</button>
      <button type="button" className={options.danger ? 'af-btn af-btn-crit' : 'af-btn af-btn-forge'}
        data-autofocus={!options.preview || undefined} data-dialog-confirm onClick={() => finish(true)}>
        {options.confirmLabel ? sanitizeSingleLine(options.confirmLabel) : t('dialogs.confirm')}
      </button>
    </>}>
      <p>{sanitizeText(options.body)}</p>
      {options.preview && <div className="ta-approve-preview approval-preview" tabIndex={0}
        aria-label={t('taskActions.approvePreviewLabel')}>
        <h3>{sanitizeSingleLine(options.preview.title)}</h3>
        <Markdown text={options.preview.markdown} />
      </div>}
    </Dialog>
  );
}

function CloseTask({ options, finish }: { options: CloseOptions; finish: (value: unknown) => void }) {
  const { item, withoutStaging = false } = options;
  const [outcome, setOutcome] = useState(withoutStaging ? 'completed' : 'cancelled');
  const [closePr, setClosePr] = useState(false);
  const openPr = Boolean(item.pr?.number && !item.merged);
  const activeRun = item.run?.state === 'running' || item.run?.state === 'queued';
  const title = t(withoutStaging ? 'dialogs.finishTitle' : 'dialogs.closeTitle');
  const lines = [
    t(activeRun ? 'dialogs.activeRun' : 'dialogs.noActiveRun'),
    t(withoutStaging ? 'dialogs.finishConsequence' : 'dialogs.closeConsequence'),
    t('dialogs.noMerge'),
    t(item.sensitive ? 'dialogs.sensitive' : 'dialogs.preserved'),
  ];
  if (openPr) lines.push(t('dialogs.prConsequence', { number: String(item.pr?.number) }));
  return (
    <Dialog kind="close" title={title} onClose={() => finish(null)} footer={<>
      <button type="button" className="af-btn" data-autofocus onClick={() => finish(null)}>{t('dialogs.cancel')}</button>
      <button type="button" data-dialog-confirm className={withoutStaging ? 'af-btn af-btn-forge' : 'af-btn af-btn-crit'}
        onClick={() => finish({ outcome: withoutStaging ? 'completed' : outcome, closePr, withoutStaging })}>
        {title}
      </button>
    </>}>
      <p>{t(withoutStaging ? 'dialogs.finishPrompt' : 'dialogs.closePrompt', { title: sanitizeSingleLine(item.title) })}</p>
      {!withoutStaging && <fieldset className="close-task-options">
        <legend className="sr-only">{t('dialogs.outcome')}</legend>
        <label className="close-task-option">
          <input type="radio" name="close-outcome" value="completed" checked={outcome === 'completed'}
            onChange={() => setOutcome('completed')} />{t('dialogs.completed')}
        </label>
        <label className="close-task-option">
          <input type="radio" name="close-outcome" value="cancelled" checked={outcome === 'cancelled'}
            onChange={() => setOutcome('cancelled')} />{t('dialogs.cancelled')}
        </label>
      </fieldset>}
      <ul className="close-task-summary">{lines.map((line) => <li key={line}>{line}</li>)}</ul>
      {openPr && <label className="close-task-option close-task-pr-opt">
        <input id="close-task-pr" type="checkbox" checked={closePr} onChange={(event) => setClosePr(event.target.checked)} />
        {t('dialogs.closePr', { number: String(item.pr?.number) })}
      </label>}
    </Dialog>
  );
}

export function DialogHost() {
  const requests = useSyncExternalStore(subscribeDialogs, getDialogs);
  return <>{requests.map((request) => {
    const finish = (result: unknown) => resolveDialog(request.id, result);
    switch (request.kind) {
      case 'create': return <CreateTask key={request.id} options={request.options} onClose={() => finish(null)} />;
      case 'confirm': return <Confirm key={request.id} options={request.options} finish={finish} />;
      case 'close': return <CloseTask key={request.id} options={request.options} finish={finish} />;
    }
  })}</>;
}
