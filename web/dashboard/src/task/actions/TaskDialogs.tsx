import { useEffect, useRef, useState } from 'react';
import {
  PRIORITIES,
  STAGES,
  TYPES,
  actions,
  agentText,
  isClosed,
  itemKey,
  renderSafeMarkdown,
  sanitizeSingleLine,
  sanitizeText,
  stageLabel,
  state,
  type Stage,
  type TaskDetail,
} from '../../../js/app/shell.js';
import { t } from '../../i18n';
import { Dialog } from '../../ui/Dialog';

const SPEC_MARKER = '\n\n<!-- aitown:lead-spec -->\n';
const GENERATED_MARKERS = ['<!-- aitown:division -->\n', '<!-- aitown:plan -->\n'];
const RESERVED_MARKERS = [
  '<!-- aitown:lead-spec -->',
  '<!-- aitown:division -->',
  '<!-- /aitown:division -->',
  '<!-- aitown:plan -->',
  '<!-- /aitown:plan -->',
];
const encoder = new TextEncoder();

// Mirrors splitTaskBody in internal/dispatch/task_edit.go so generated blocks are never shown or sent.
function splitTaskBody(body: string): { description: string; spec: string; hasSpec: boolean } {
  let idx = body.indexOf(SPEC_MARKER);
  let source = body;
  if (idx < 0) {
    source = body.replaceAll('\r\n', '\n');
    idx = source.indexOf(SPEC_MARKER);
    if (idx < 0) return { description: body, spec: '', hasSpec: false };
  }
  const description = source.slice(0, idx);
  const after = source.slice(idx + SPEC_MARKER.length);
  let cut = after.length;
  for (const marker of GENERATED_MARKERS) {
    const pos = after.indexOf(marker);
    if (pos >= 0 && pos < cut) cut = pos;
  }
  return { description, spec: after.slice(0, cut), hasSpec: true };
}

function hasReservedMarker(text: string): boolean {
  return RESERVED_MARKERS.some((marker) => text.includes(marker));
}

function utf8Len(text: string): number {
  return encoder.encode(text).length;
}

function SafeMarkdown({ text }: { text: string }) {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    el.replaceChildren(renderSafeMarkdown(sanitizeText(text)));
  }, [text]);
  return <div ref={ref} className="markdown-body" />;
}

function MoveDialog({ task, pending, onClose }: { task: TaskDetail; pending: boolean; onClose: () => void }) {
  const order = STAGES.map((s) => s.id);
  const currentIdx = order.indexOf(task.stage);
  const allowedMoves = Array.isArray(task.allowed_moves) ? task.allowed_moves : [];
  const allowedReturns = Array.isArray(task.allowed_returns) ? task.allowed_returns : [];
  const advanceStages = allowedMoves.filter((s) => order.indexOf(s) > currentIdx);
  const backMoveStages = allowedMoves.filter((s) => order.indexOf(s) < currentIdx);
  const returnStages: Stage[] = [];
  for (const s of [...allowedReturns, ...backMoveStages]) {
    if (!returnStages.includes(s)) returnStages.push(s);
  }
  const hasCode = Boolean(task.pr || task.branch_url || task.runs?.some((r) => r.role === 'engineer'));

  const [selectedReturn, setSelectedReturn] = useState<Stage | null>(null);
  const [reason, setReason] = useState('');
  const [keepCode, setKeepCode] = useState(true);
  const [reasonError, setReasonError] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const selectedNeedsReason = Boolean(selectedReturn && allowedReturns.includes(selectedReturn));

  const submitMove = async (target: Stage) => {
    if (target === 'ready' && task.owner_action === 'approve_spec') {
      actions.openDialog('approve');
      return;
    }
    setError(null);
    const ok = await actions.moveItem(task, target, { onError: setError });
    if (ok) onClose();
  };

  const submitReturn = async (ev: React.FormEvent) => {
    ev.preventDefault();
    if (!selectedReturn) return;
    if (!selectedNeedsReason) {
      await submitMove(selectedReturn);
      return;
    }
    const trimmed = reason.trim();
    const len = Array.from(trimmed).length;
    if (len < 1 || len > 2000) {
      setReasonError(t('taskActions.moveReturnReasonError'));
      return;
    }
    setReasonError(null);
    setError(null);
    const answer = await actions.returnItem(task, { to: selectedReturn, reason: trimmed, keepCode }, setError);
    if (answer) onClose();
  };

  const nothingAvailable = advanceStages.length === 0 && returnStages.length === 0;
  const reasonCount = Array.from(reason.trim()).length;

  return (
    <Dialog
      title={t('taskActions.moveTitle', { number: String(task.number) })}
      onClose={onClose}
      error={error}
      busy={pending}
      footer={
        <>
          <button type="button" className="af-btn" disabled={pending} onClick={onClose}>
            {t('taskActions.cancel')}
          </button>
          {selectedReturn && (
            <button
              type="submit"
              form="ta-return-form"
              className="af-btn af-btn-forge"
              disabled={pending}
            >
              {t(selectedNeedsReason ? 'taskActions.moveReturnSubmit' : 'taskActions.moveBackSubmit', {
                stage: stageLabel(selectedReturn),
              })}
            </button>
          )}
        </>
      }
    >
      {nothingAvailable && <p className="owner-card-copy">{t('taskActions.moveEmpty')}</p>}

      {advanceStages.length > 0 && (
        <div className="ta-move-group">
          <div className="owner-card-label af-mono">{t('taskActions.moveAdvance')}</div>
          <div className="ta-move-list">
            {advanceStages.map((stage) => (
              <button
                key={stage}
                type="button"
                className={stage === 'ready' ? 'af-btn af-btn-forge' : 'af-btn'}
                data-move-target={stage}
                disabled={pending}
                onClick={() => void submitMove(stage)}
              >
                {t('taskActions.moveTargetLabel', { stage: stageLabel(stage) })}
              </button>
            ))}
          </div>
        </div>
      )}

      {returnStages.length > 0 && (
        <div className="ta-move-group">
          <div className="owner-card-label af-mono">{t('taskActions.moveReturn')}</div>
          <div className="ta-move-list">
            {returnStages.map((stage) => (
              <button
                key={stage}
                type="button"
                className="af-btn"
                data-return-target={stage}
                aria-pressed={selectedReturn === stage}
                disabled={pending}
                onClick={() => {
                  setSelectedReturn(stage);
                  setReasonError(null);
                  setError(null);
                }}
              >
                {stageLabel(stage)}
              </button>
            ))}
          </div>
        </div>
      )}

      <form id="ta-return-form" className={selectedReturn && selectedNeedsReason ? 'ta-return-form' : undefined} noValidate onSubmit={(ev) => void submitReturn(ev)}>
        {selectedReturn && selectedNeedsReason && (
          <>
            <div className="ta-field">
              <div className="ta-label-row">
                <label htmlFor="ta-return-reason" className="ta-label">
                  {t('taskActions.moveReturnReasonLabel')}
                </label>
                <span className={`ta-count af-mono${reasonCount > 2000 ? ' ta-count-over' : ''}`}>
                  {t('taskActions.moveReturnReasonCount', { count: String(reasonCount) })}
                </span>
              </div>
              <textarea
                id="ta-return-reason"
                className="ta-textarea"
                rows={3}
                data-autofocus
                placeholder={t('taskActions.moveReturnReasonPlaceholder')}
                disabled={pending}
                aria-invalid={reasonError ? 'true' : undefined}
                aria-describedby={reasonError ? 'ta-return-reason-err' : undefined}
                value={reason}
                onChange={(ev) => {
                  setReason(ev.target.value);
                  if (reasonError) setReasonError(null);
                }}
              />
              {reasonError && (
                <p id="ta-return-reason-err" className="ta-field-error" role="alert">
                  {reasonError}
                </p>
              )}
            </div>

            {hasCode && (
              <fieldset className="ta-return-options">
                <legend className="ta-label">{t('taskActions.moveReturnCodeLegend')}</legend>
                <label className="owner-radio-row">
                  <input
                    type="radio"
                    name="ta-keep-code"
                    checked={keepCode}
                    disabled={pending}
                    onChange={() => setKeepCode(true)}
                  />
                  <span>
                    <strong>{t('taskActions.moveReturnKeepCode')}</strong>
                    <span className="owner-radio-hint">{t('taskActions.moveReturnKeepCodeHint')}</span>
                  </span>
                </label>
                <label className="owner-radio-row">
                  <input
                    type="radio"
                    name="ta-keep-code"
                    checked={!keepCode}
                    disabled={pending}
                    onChange={() => setKeepCode(false)}
                  />
                  <span>
                    <strong>{t('taskActions.moveReturnFreshCode')}</strong>
                    <span className="owner-radio-hint">{t('taskActions.moveReturnFreshCodeHint')}</span>
                  </span>
                </label>
              </fieldset>
            )}
          </>
        )}
      </form>
    </Dialog>
  );
}

function ApproveDialog({ task, pending, onClose }: { task: TaskDetail; pending: boolean; onClose: () => void }) {
  const [shownVersion, setShownVersion] = useState(task.content_version);
  const [error, setError] = useState<string | null>(null);
  const versionChanged = Boolean(task.content_version && shownVersion && task.content_version !== shownVersion);
  const parts = task.plan?.parts || [];
  const warnings = task.plan?.warnings || [];

  const handleApprove = async () => {
    setError(null);
    const ok = await actions.moveItem(task, 'ready', {
      contentVersion: shownVersion,
      skipConfirm: true,
      onError: setError,
    });
    if (ok) onClose();
  };

  return (
    <Dialog
      title={t('taskActions.approveTitle')}
      onClose={onClose}
      error={error}
      busy={pending}
      footer={
        <>
          <button type="button" className="af-btn" data-autofocus disabled={pending} onClick={onClose}>
            {t('taskActions.cancel')}
          </button>
          {versionChanged ? (
            <button
              type="button"
              className="af-btn af-btn-forge"
              disabled={pending}
              onClick={() => {
                setShownVersion(task.content_version);
                setError(null);
              }}
            >
              {t('taskActions.approveAckBtn')}
            </button>
          ) : (
            <button
              type="button"
              className="af-btn af-btn-forge"
              disabled={pending}
              onClick={() => void handleApprove()}
            >
              {t('taskActions.approveSubmit')}
            </button>
          )}
        </>
      }
    >
      {versionChanged && (
        <p className="ta-inline-notice" role="alert">
          {t('taskActions.approveChangedNotice')}
        </p>
      )}

      <div className="ta-approve-preview" tabIndex={0} aria-label={t('taskActions.approvePreviewLabel')}>
        <h3>{sanitizeSingleLine(task.title)}</h3>
        {task.body_markdown && task.body_markdown.trim() ? (
          <SafeMarkdown text={task.body_markdown} />
        ) : (
          <p className="owner-card-copy">{t('taskActions.approveEmptyBody')}</p>
        )}
      </div>

      {parts.length > 0 && (
        <div className="ta-move-group">
          <div className="owner-card-label af-mono">
            {t('taskActions.approvePartsTitle', { count: String(parts.length) })}
          </div>
          <ul className="ta-approve-parts">
            {parts.map((part) => (
              <li key={part.id} className="ta-approve-part">
                <span>{sanitizeSingleLine(part.title)}</span>
                <span className="ta-approve-part-agent af-mono">
                  {part.agent
                    ? sanitizeSingleLine(agentText({ cli: part.agent.cli, provider: part.agent.provider, model: part.agent.model }))
                    : t('taskActions.approvePartDefaultAgent')}
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}

      {warnings.length > 0 && (
        <div className="ta-move-group">
          <div className="owner-card-label af-mono">{t('taskActions.approveWarningsTitle')}</div>
          <ul className="ta-warnings">
            {warnings.map((w, idx) => (
              <li key={idx}>{sanitizeSingleLine(w)}</li>
            ))}
          </ul>
        </div>
      )}
    </Dialog>
  );
}

function EditDialog({ task, pending, onClose }: { task: TaskDetail; pending: boolean; onClose: () => void }) {
  const initialSplit = useRef(splitTaskBody(task.body_markdown || ''));
  const initialTitle = useRef(task.title);
  const initialVersion = useRef(task.content_version);

  const [title, setTitle] = useState(initialTitle.current);
  const [description, setDescription] = useState(initialSplit.current.description);
  const [specification, setSpecification] = useState(initialSplit.current.spec);
  const [fieldErrors, setFieldErrors] = useState<{ title?: string; description?: string; specification?: string }>({});
  const [error, setError] = useState<string | null>(null);

  const versionChanged = Boolean(task.content_version && initialVersion.current && task.content_version !== initialVersion.current);
  const hasSpec = initialSplit.current.hasSpec;

  const handleSubmit = async (ev: React.FormEvent) => {
    ev.preventDefault();
    const errs: { title?: string; description?: string; specification?: string } = {};
    if (!title.trim()) errs.title = t('taskActions.editTitleRequired');
    else if (utf8Len(title) > 256) errs.title = t('taskActions.editTitleTooLong');
    else if (hasReservedMarker(title)) errs.title = t('taskActions.editReservedMarker');

    if (utf8Len(description) > 48000) errs.description = t('taskActions.editBodyTooLong');
    else if (hasReservedMarker(description)) errs.description = t('taskActions.editReservedMarker');

    if (hasSpec) {
      if (utf8Len(specification) > 48000) errs.specification = t('taskActions.editBodyTooLong');
      else if (hasReservedMarker(specification)) errs.specification = t('taskActions.editReservedMarker');
    }

    if (Object.keys(errs).length > 0) {
      setFieldErrors(errs);
      return;
    }

    const payload: { title?: string; description?: string; specification?: string; contentVersion?: string } = {
      contentVersion: initialVersion.current,
    };
    let changed = false;
    if (title !== initialTitle.current) {
      payload.title = title;
      changed = true;
    }
    if (description !== initialSplit.current.description) {
      payload.description = description;
      changed = true;
    }
    if (hasSpec && specification !== initialSplit.current.spec) {
      payload.specification = specification;
      changed = true;
    }
    if (!changed) {
      setError(t('taskActions.editNoChanges'));
      return;
    }

    setFieldErrors({});
    setError(null);
    const answer = await actions.editItem(task, payload, setError);
    if (answer) onClose();
  };

  return (
    <Dialog
      title={t('taskActions.editTitle', { number: String(task.number) })}
      onClose={onClose}
      error={error}
      busy={pending}
      footer={
        <>
          <button type="button" className="af-btn" disabled={pending} onClick={onClose}>
            {t('taskActions.cancel')}
          </button>
          <button type="submit" form="ta-edit-form" className="af-btn af-btn-forge" disabled={pending}>
            {t('taskActions.editSave')}
          </button>
        </>
      }
    >
      {task.stage === 'ready' && (
        <p className="ta-inline-notice" role="status">
          {t('taskActions.editReadyNotice')}
        </p>
      )}
      {versionChanged && (
        <p className="ta-inline-notice" role="alert">
          {t('taskActions.editChangedNotice')}
        </p>
      )}
      <form id="ta-edit-form" className="owner-form" noValidate onSubmit={(ev) => void handleSubmit(ev)}>
        <div className="ta-field">
          <label htmlFor="ta-edit-title" className="ta-label">
            {t('taskActions.editFieldTitle')}
          </label>
          <input
            id="ta-edit-title"
            type="text"
            className="ta-input"
            data-autofocus
            disabled={pending}
            aria-invalid={fieldErrors.title ? 'true' : undefined}
            aria-describedby={fieldErrors.title ? 'ta-edit-title-err' : undefined}
            value={title}
            onChange={(ev) => {
              setTitle(ev.target.value);
              if (fieldErrors.title) setFieldErrors((p) => ({ ...p, title: undefined }));
              if (error) setError(null);
            }}
          />
          {fieldErrors.title && (
            <p id="ta-edit-title-err" className="ta-field-error" role="alert">
              {fieldErrors.title}
            </p>
          )}
        </div>

        <div className="ta-field">
          <label htmlFor="ta-edit-desc" className="ta-label">
            {t('taskActions.editFieldDesc')}
          </label>
          <textarea
            id="ta-edit-desc"
            className="ta-textarea ta-textarea-lg"
            disabled={pending}
            aria-invalid={fieldErrors.description ? 'true' : undefined}
            aria-describedby={fieldErrors.description ? 'ta-edit-desc-err' : undefined}
            value={description}
            onChange={(ev) => {
              setDescription(ev.target.value);
              if (fieldErrors.description) setFieldErrors((p) => ({ ...p, description: undefined }));
              if (error) setError(null);
            }}
          />
          {fieldErrors.description && (
            <p id="ta-edit-desc-err" className="ta-field-error" role="alert">
              {fieldErrors.description}
            </p>
          )}
        </div>

        {hasSpec && (
          <div className="ta-field">
            <label htmlFor="ta-edit-spec" className="ta-label">
              {t('taskActions.editFieldSpec')}
            </label>
            <textarea
              id="ta-edit-spec"
              className="ta-textarea ta-textarea-lg"
              disabled={pending}
              aria-invalid={fieldErrors.specification ? 'true' : undefined}
              aria-describedby={fieldErrors.specification ? 'ta-edit-spec-err' : undefined}
              value={specification}
              onChange={(ev) => {
                setSpecification(ev.target.value);
                if (fieldErrors.specification) setFieldErrors((p) => ({ ...p, specification: undefined }));
                if (error) setError(null);
              }}
            />
            {fieldErrors.specification && (
              <p id="ta-edit-spec-err" className="ta-field-error" role="alert">
                {fieldErrors.specification}
              </p>
            )}
          </div>
        )}
      </form>
    </Dialog>
  );
}

function ArchiveDialog({ task, pending, onClose }: { task: TaskDetail; pending: boolean; onClose: () => void }) {
  const [reason, setReason] = useState('');
  const [error, setError] = useState<string | null>(null);
  const open = !isClosed(task);

  const handleSubmit = async (ev: React.FormEvent) => {
    ev.preventDefault();
    setError(null);
    const answer = await actions.archiveItem(task, reason.trim(), setError);
    if (answer) onClose();
  };

  return (
    <Dialog
      title={t('taskActions.archiveTitle', { number: String(task.number) })}
      onClose={onClose}
      error={error}
      busy={pending}
      footer={
        <>
          <button type="button" className="af-btn" disabled={pending} onClick={onClose}>
            {t('taskActions.cancel')}
          </button>
          <button type="submit" form="ta-archive-form" className={open ? 'af-btn af-btn-crit' : 'af-btn af-btn-forge'} disabled={pending}>
            {t('taskActions.archiveSubmit')}
          </button>
        </>
      }
    >
      <p className={open ? 'ta-inline-notice' : 'owner-card-copy'}>
        {t(open ? 'taskActions.archiveOpenWarning' : 'taskActions.archiveClosedNote')}
      </p>
      <form id="ta-archive-form" className="owner-form" noValidate onSubmit={(ev) => void handleSubmit(ev)}>
        <div className="ta-field">
          <label htmlFor="ta-archive-reason" className="ta-label">
            {t('taskActions.archiveReasonLabel')}
          </label>
          <textarea
            id="ta-archive-reason"
            className="ta-textarea"
            rows={3}
            maxLength={1000}
            data-autofocus
            placeholder={t('taskActions.archiveReasonPlaceholder')}
            disabled={pending}
            value={reason}
            onChange={(ev) => setReason(ev.target.value)}
          />
        </div>
      </form>
    </Dialog>
  );
}

function DeleteDialog({ task, pending, onClose }: { task: TaskDetail; pending: boolean; onClose: () => void }) {
  const expected = String(task.number);
  const [confirm, setConfirm] = useState('');
  const [fieldError, setFieldError] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const handleSubmit = async (ev: React.FormEvent) => {
    ev.preventDefault();
    if (confirm.trim() !== expected) {
      setFieldError(t('taskActions.deleteConfirmError'));
      return;
    }
    setFieldError(null);
    setError(null);
    const answer = await actions.deleteItem(task, confirm.trim(), setError);
    if (answer) onClose();
  };

  return (
    <Dialog
      title={t('taskActions.deleteTitle', { number: expected })}
      onClose={onClose}
      error={error}
      busy={pending}
      footer={
        <>
          <button type="button" className="af-btn" disabled={pending} onClick={onClose}>
            {t('taskActions.cancel')}
          </button>
          <button type="submit" form="ta-delete-form" className="af-btn af-btn-crit" disabled={pending}>
            {t('taskActions.deleteSubmit')}
          </button>
        </>
      }
    >
      <p className="ta-inline-notice">{t('taskActions.deleteWarning')}</p>
      <form id="ta-delete-form" className="owner-form" noValidate onSubmit={(ev) => void handleSubmit(ev)}>
        <div className="ta-field">
          <label htmlFor="ta-delete-confirm" className="ta-label">
            {t('taskActions.deleteConfirmLabel', { number: expected })}
          </label>
          <input
            id="ta-delete-confirm"
            type="text"
            inputMode="numeric"
            className="ta-input af-mono"
            data-autofocus
            disabled={pending}
            aria-invalid={fieldError ? 'true' : undefined}
            aria-describedby={fieldError ? 'ta-delete-confirm-err' : undefined}
            value={confirm}
            onChange={(ev) => {
              setConfirm(ev.target.value);
              if (fieldError) setFieldError(null);
            }}
          />
          {fieldError && (
            <p id="ta-delete-confirm-err" className="ta-field-error" role="alert">
              {fieldError}
            </p>
          )}
        </div>
      </form>
    </Dialog>
  );
}

function FollowUpDialog({ task, pending, onClose }: { task: TaskDetail; pending: boolean; onClose: () => void }) {
  const [title, setTitle] = useState('');
  const [body, setBody] = useState('');
  const [type, setType] = useState(TYPES[0]?.id || 'feature');
  const [priority, setPriority] = useState('medium');
  const [sensitive, setSensitive] = useState(false);
  const [titleError, setTitleError] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const handleSubmit = async (ev: React.FormEvent) => {
    ev.preventDefault();
    if (!title.trim()) {
      setTitleError(t('taskActions.followUpFieldTitleRequired'));
      return;
    }
    setTitleError(null);
    setError(null);
    const created = await actions.followUpItem(task, { title: title.trim(), body, type, priority, sensitive }, setError);
    if (created) onClose();
  };

  return (
    <Dialog
      title={t('taskActions.followUpTitle')}
      onClose={onClose}
      error={error}
      busy={pending}
      footer={
        <>
          <button type="button" className="af-btn" disabled={pending} onClick={onClose}>
            {t('taskActions.cancel')}
          </button>
          <button type="submit" form="ta-followup-form" className="af-btn af-btn-forge" disabled={pending}>
            {t('taskActions.followUpSubmit')}
          </button>
        </>
      }
    >
      <form id="ta-followup-form" className="owner-form" noValidate onSubmit={(ev) => void handleSubmit(ev)}>
        <div className="ta-field">
          <label htmlFor="ta-fu-title" className="ta-label">
            {t('taskActions.followUpFieldTitle')}
          </label>
          <input
            id="ta-fu-title"
            type="text"
            className="ta-input"
            maxLength={256}
            data-autofocus
            disabled={pending}
            aria-invalid={titleError ? 'true' : undefined}
            aria-describedby={titleError ? 'ta-fu-title-err' : undefined}
            value={title}
            onChange={(ev) => {
              setTitle(ev.target.value);
              if (titleError) setTitleError(null);
            }}
          />
          {titleError && (
            <p id="ta-fu-title-err" className="ta-field-error" role="alert">
              {titleError}
            </p>
          )}
        </div>

        <div className="ta-field">
          <label htmlFor="ta-fu-body" className="ta-label">
            {t('taskActions.followUpFieldBody')}
          </label>
          <textarea
            id="ta-fu-body"
            className="ta-textarea"
            rows={4}
            maxLength={48000}
            placeholder={t('taskActions.followUpFieldBodyPlaceholder', { number: String(task.number) })}
            disabled={pending}
            value={body}
            onChange={(ev) => setBody(ev.target.value)}
          />
        </div>

        <div className="ta-row-2">
          <div className="ta-field">
            <label htmlFor="ta-fu-type" className="ta-label">
              {t('taskActions.followUpFieldType')}
            </label>
            <select
              id="ta-fu-type"
              className="ta-select"
              disabled={pending}
              value={type}
              onChange={(ev) => setType(ev.target.value)}
            >
              {TYPES.map((opt) => (
                <option key={opt.id} value={opt.id}>
                  {opt.label}
                </option>
              ))}
            </select>
          </div>

          <div className="ta-field">
            <label htmlFor="ta-fu-priority" className="ta-label">
              {t('taskActions.followUpFieldPriority')}
            </label>
            <select
              id="ta-fu-priority"
              className="ta-select"
              disabled={pending}
              value={priority}
              onChange={(ev) => setPriority(ev.target.value)}
            >
              {PRIORITIES.map((opt) => (
                <option key={opt.id} value={opt.id}>
                  {opt.label}
                </option>
              ))}
            </select>
          </div>
        </div>

        <label className="ta-check-row">
          <input
            type="checkbox"
            checked={sensitive}
            disabled={pending}
            onChange={(ev) => setSensitive(ev.target.checked)}
          />
          <span>{t('taskActions.followUpFieldSensitive')}</span>
        </label>
      </form>
    </Dialog>
  );
}

export function TaskDialogs({ task }: { task: TaskDetail }) {
  const open = state.detailUi.dialog;
  if (!open) return null;
  const pending = Boolean(state.pendingItems[itemKey(task.repo, task.number)]);
  const onClose = () => actions.closeDialog();

  switch (open) {
    case 'move':
      return <MoveDialog key="move" task={task} pending={pending} onClose={onClose} />;
    case 'approve':
      return <ApproveDialog key="approve" task={task} pending={pending} onClose={onClose} />;
    case 'edit':
      return <EditDialog key="edit" task={task} pending={pending} onClose={onClose} />;
    case 'archive':
      return <ArchiveDialog key="archive" task={task} pending={pending} onClose={onClose} />;
    case 'delete':
      return <DeleteDialog key="delete" task={task} pending={pending} onClose={onClose} />;
    case 'follow_up':
      return <FollowUpDialog key="follow_up" task={task} pending={pending} onClose={onClose} />;
    default:
      return null;
  }
}
