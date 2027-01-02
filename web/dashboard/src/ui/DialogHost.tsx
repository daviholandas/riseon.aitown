import { createElement, useState, useSyncExternalStore, type ReactNode } from 'react';
import { getDialogs, resolveDialog, subscribeDialogs, type CloseOptions, type ConfirmOptions } from '../../js/app/dialogs.js';
import { safeHttpsUrl, sanitizeSingleLine, sanitizeText } from '../../js/app/shell.js';
import { t } from '../i18n';
import { CreateTask } from '../shell/CreateTask';
import { Dialog } from './Dialog';

const previewTags = new Set(['div', 'span', 'h3', 'h4', 'h5', 'p', 'ul', 'ol', 'li', 'pre', 'code',
  'blockquote', 'strong', 'em', 'del', 'a', 'br']);
const previewClasses = new Set(['modal-body', 'markdown-body', 'approval-preview', 'modal-list',
  'project-labels-preview', 'md-pre', 'md-h', 'md-h1', 'md-h2', 'md-h3', 'md-quote', 'md-list', 'md-p',
  'md-code', 'md-link', 'md-blocked-link']);

function previewNode(node: Node, key: number): ReactNode {
  if (node.nodeType === Node.TEXT_NODE) return sanitizeText(node.textContent || '');
  if (!(node instanceof HTMLElement)) return null;
  const tag = node.tagName.toLowerCase();
  const safeTag = previewTags.has(tag) ? tag : 'span';
  const className = Array.from(node.classList).filter((name) => previewClasses.has(name)).join(' ');
  const href = safeTag === 'a' ? safeHttpsUrl(node.getAttribute('href')) : null;
  const label = node.getAttribute('aria-label');
  const children = Array.from(node.childNodes, previewNode);
  if (safeTag === 'a' && !href) return createElement('span', { key }, children);
  return createElement(safeTag, {
    key,
    ...(className ? { className } : {}),
    ...(node.hasAttribute('tabindex') ? { tabIndex: 0 } : {}),
    ...(label ? { 'aria-label': sanitizeSingleLine(label) } : {}),
    ...(href ? { href, target: '_blank', rel: 'noopener noreferrer' } : {}),
  }, ...children);
}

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
      {options.preview && previewNode(options.preview, 0)}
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
