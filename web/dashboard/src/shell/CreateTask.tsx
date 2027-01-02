import { useState, type FormEvent } from 'react';
import { ApiError, PRIORITIES, TYPES, api, sanitizeSingleLine, showToast } from '../../js/app/shell.js';
import type { CreateOptions } from '../../js/app/dialogs.js';
import { t } from '../i18n';
import { Dialog } from '../ui/Dialog';

export function CreateTask({ options, onClose }: { options: CreateOptions; onClose: () => void }) {
  const [repo, setRepo] = useState(options.repos[0] ?? '');
  const [title, setTitle] = useState('');
  const [body, setBody] = useState('');
  const [type, setType] = useState('feature');
  const [priority, setPriority] = useState('medium');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (!title.trim()) {
      setError(t('dialogs.titleRequired'));
      return;
    }
    if (!repo || busy) return;
    setError(null);
    setBusy(true);
    try {
      const created = await api.createItem({ repo, title: title.trim(), body, type, priority });
      showToast(t('dialogs.created', { number: String(created.number) }), 'good');
      onClose();
      options.onCreated?.(created);
    } catch (err) {
      setError(err instanceof ApiError ? sanitizeSingleLine(err.message) : t('dialogs.createError'));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog
      kind="create"
      title={t('dialogs.createTitle')}
      onClose={onClose}
      busy={busy}
      error={error}
      footer={<>
        <button type="button" className="af-btn" onClick={onClose} disabled={busy} data-autofocus={!repo || undefined}>
          {t('dialogs.cancel')}
        </button>
        {repo && <button type="submit" form="create-task-form" className="af-btn af-btn-forge" disabled={busy}>
          {t('dialogs.create')}
        </button>}
      </>}
    >
      {!repo ? (
        <p>{t('dialogs.noProject')} <a href="#projects" onClick={onClose}>{t('dialogs.projects')}</a></p>
      ) : (
        <form id="create-task-form" className="owner-form" onSubmit={(event) => void submit(event)} noValidate>
          <div className="ta-field">
            <label className="ta-label" htmlFor="new-item-repo">{t('dialogs.project')}</label>
            <select id="new-item-repo" className="ta-select" value={repo} disabled={busy}
              onChange={(event) => setRepo(event.target.value)}>
              {options.repos.map((entry) => <option key={entry} value={entry}>{sanitizeSingleLine(entry)}</option>)}
            </select>
          </div>
          <div className="ta-field">
            <label className="ta-label" htmlFor="new-item-title">{t('dialogs.title')}</label>
            <input id="new-item-title" className="ta-input" maxLength={200} data-autofocus value={title}
              disabled={busy} placeholder={t('dialogs.titlePlaceholder')} onChange={(event) => setTitle(event.target.value)} />
          </div>
          <div className="ta-row-2">
            <div className="ta-field">
              <label className="ta-label" htmlFor="new-item-type">{t('dialogs.type')}</label>
              <select id="new-item-type" className="ta-select" value={type} disabled={busy}
                onChange={(event) => setType(event.target.value)}>
                {TYPES.map((entry) => <option key={entry.id} value={entry.id}>{entry.label}</option>)}
              </select>
            </div>
            <div className="ta-field">
              <label className="ta-label" htmlFor="new-item-priority">{t('dialogs.priority')}</label>
              <select id="new-item-priority" className="ta-select" value={priority} disabled={busy}
                onChange={(event) => setPriority(event.target.value)}>
                {PRIORITIES.map((entry) => <option key={entry.id} value={entry.id}>{entry.label}</option>)}
              </select>
            </div>
          </div>
          <div className="ta-field">
            <label className="ta-label" htmlFor="new-item-body">{t('dialogs.description')}</label>
            <textarea id="new-item-body" className="ta-textarea" value={body} disabled={busy}
              placeholder={t('dialogs.bodyPlaceholder')} onChange={(event) => setBody(event.target.value)} />
          </div>
        </form>
      )}
    </Dialog>
  );
}
