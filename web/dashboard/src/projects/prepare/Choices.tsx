import { useState } from 'react';
import {
  actions,
  safeHttpsUrl,
  sanitizeSingleLine,
  sanitizeText,
  type PrepareCommands,
} from '../../../js/app/shell.js';
import { t, type MessageKey } from '../../i18n';
import { Chip } from '../../ui/parts';
import { Dialog } from '../../ui/Dialog';
import { draftFor, payload } from './draft';
import type { StepProps } from './types';

const kinds = ['service', 'web', 'worker', 'cli', 'library', 'mobile', 'desktop', 'static'];
const deliveries: [string, MessageKey][] = [
  ['compose', 'prep.compose'],
  ['release', 'prep.release'],
  ['package', 'prep.package'],
  ['none', 'prep.none'],
];
const commands: [keyof PrepareCommands, MessageKey][] = [
  ['restore', 'prep.restore'],
  ['build', 'prep.build'],
  ['lint', 'prep.lint'],
  ['test', 'prep.test'],
  ['integration', 'prep.integration'],
  ['bundle', 'prep.bundle'],
];
const resolutionKeys: Record<string, MessageKey> = {
  merge: 'prep.merge',
  overwrite: 'prep.overwrite',
  keep: 'prep.keep',
};
const fileKeys: Record<string, MessageKey> = {
  create: 'prep.create',
  merge: 'prep.merge',
  overwrite: 'prep.overwrite',
  keep: 'prep.keep',
  unchanged: 'prep.unchanged',
  conflict: 'prep.fileConflict',
};

export function Choices({ prep, busy, error, readOnly, run, onCancel }: StepProps) {
  const draft = draftFor(prep);
  const [, redraw] = useState(0);
  const [confirm, setConfirm] = useState(false);
  const update = () => redraw((value) => value + 1);
  const preview = async () => {
    const choices = payload(draft);
    const signature = JSON.stringify(choices);
    const result = await run(() => actions.previewPreparation(prep.repo, choices));
    if (result) draft.previewSignature = signature;
    update();
  };
  const currentPreview = prep.preview;
  const canOpen =
    !!currentPreview?.self_check_ok &&
    !currentPreview.has_conflicts &&
    !!currentPreview.diff_hash &&
    (!draft.previewSignature || draft.previewSignature === JSON.stringify(payload(draft)));
  const install = safeHttpsUrl(prep.install_url || '');
  const installUrl = install && new URL(install).hostname.toLowerCase() === 'github.com' ? install : null;
  const diag = prep.diagnosis;
  return (
    <div className="prepare-body">
      {prep.state === 'failed' &&
        (prep.error_kind === 'workflows_permission' || prep.error_kind === 'branch_conflict') && (
          <div role="alert">
            <strong>{t(prep.error_kind === 'workflows_permission' ? 'prep.workflows' : 'prep.conflict')}</strong>
            {prep.error && <p>{sanitizeText(prep.error)}</p>}
            {!!prep.error_actions?.length && (
              <ol>
                {prep.error_actions.map((item, i) => (
                  <li key={i}>{sanitizeText(item)}</li>
                ))}
              </ol>
            )}
            {installUrl && (
              <a className="af-btn" href={installUrl} target="_blank" rel="noopener noreferrer">
                {t('projects.installLink')}
              </a>
            )}
          </div>
        )}
      {diag && (
        <div className="chain-slot prepare-summary">
          <strong>{t('prep.summary')}</strong>
          <p>{sanitizeText(diag.summary)}</p>
          {!!diag.languages?.length && (
            <p>{t('prep.languages', { languages: diag.languages.map(sanitizeSingleLine).join(', ') })}</p>
          )}
          {diag.tests_need_docker && <p>{t('prep.docker')}</p>}
          {!!diag.risks?.length && (
            <>
              <strong>{t('prep.risks')}</strong>
              <ul>
                {diag.risks.map((risk, i) => (
                  <li key={i}>{sanitizeText(risk)}</li>
                ))}
              </ul>
            </>
          )}
          {!!diag.missing?.length && (
            <>
              <strong>{t('prep.missing')}</strong>
              <ul>
                {diag.missing.map((item, i) => (
                  <li key={i}>{sanitizeText(item)}</li>
                ))}
              </ul>
            </>
          )}
        </div>
      )}
      <p>{t('prep.commandNotice')}</p>
      <div className="projects-fields prepare-fields">
        <label>
          {t('prep.kind')}
          <select
            id="prepare-kind"
            className="af-select"
            value={draft.choices.kind}
            disabled={busy || readOnly}
            onChange={(e) => {
              draft.choices.kind = e.target.value;
              update();
            }}
          >
            {kinds.map((kind) => (
              <option key={kind} value={kind}>
                {kind}
              </option>
            ))}
          </select>
        </label>
        <label>
          {t('prep.delivery')}
          <select
            id="prepare-delivery"
            className="af-select"
            value={draft.choices.delivery}
            disabled={busy || readOnly}
            onChange={(e) => {
              draft.choices.delivery = e.target.value;
              update();
            }}
          >
            {deliveries.map(([value, label]) => (
              <option key={value} value={value}>
                {t(label)}
              </option>
            ))}
          </select>
        </label>
        {(
          [
            ['codeowner', 'prep.codeowner'],
            ['factory_ci_repo', 'prep.ciRepo'],
            ['factory_ci_sha', 'prep.ciSha'],
          ] as const
        ).map(([field, label]) => (
          <label key={field}>
            {t(label)}
            <input
              className="af-input"
              id={`prepare-${field}`}
              disabled={busy || readOnly}
              value={draft.choices[field]}
              onChange={(e) => {
                draft.choices[field] = e.target.value;
                update();
              }}
            />
          </label>
        ))}
      </div>
      <h3>{t('prep.commands')}</h3>
      <div className="projects-fields prepare-fields">
        {commands.map(([field, label]) => (
          <label key={field}>
            {t(label)}
            <input
              id={`prepare-cmd-${field}`}
              className="af-input"
              disabled={busy || readOnly}
              value={draft.choices.commands[field] || ''}
              onChange={(e) => {
                draft.choices.commands[field] = e.target.value;
                update();
              }}
            />
          </label>
        ))}
      </div>
      {draft.choices.delivery === 'compose' && (
        <label>
          {t('prep.images')}
          <textarea
            id="prepare-images"
            className="af-input"
            rows={3}
            disabled={busy || readOnly}
            value={draft.imagesText}
            onChange={(e) => {
              draft.imagesText = e.target.value;
              update();
            }}
          />
        </label>
      )}
      <label>
        {t('prep.sensitive')}
        <textarea
          id="prepare-sensitive"
          className="af-input"
          rows={4}
          disabled={busy || readOnly}
          value={draft.sensitiveText}
          onChange={(e) => {
            draft.sensitiveText = e.target.value;
            update();
          }}
        />
      </label>
      {!!diag?.sensitive_paths?.length && (
        <ul>
          {diag.sensitive_paths.map((item, i) => (
            <li key={i}>
              {sanitizeSingleLine(item.path)} — {sanitizeSingleLine(item.reason)}
            </li>
          ))}
        </ul>
      )}
      {currentPreview && (
        <>
          <h3>{t('prep.diff')}</h3>
          {!!currentPreview.self_check_errors?.length && (
            <div role="alert">
              <strong>{t('prep.selfCheck')}</strong>
              <ul>
                {currentPreview.self_check_errors.map((item, i) => (
                  <li key={i}>{sanitizeText(item)}</li>
                ))}
              </ul>
            </div>
          )}
          {!!currentPreview.warnings?.length && (
            <ul>
              {currentPreview.warnings.map((item, i) => (
                <li key={i}>{sanitizeText(item)}</li>
              ))}
            </ul>
          )}
          {currentPreview.command_notice && <p>{sanitizeText(currentPreview.command_notice)}</p>}
          {currentPreview.files?.map((file, i) => (
            <div className="chain-slot prepare-file" key={`${file.path}-${i}`}>
              <div className="af-row">
                <code>{sanitizeSingleLine(file.path)}</code>
                <Chip tone={file.needs_choice ? 'crit' : undefined}>
                  {Object.hasOwn(fileKeys, file.action) ? t(fileKeys[file.action]) : sanitizeSingleLine(file.action)}
                </Chip>
              </div>
              {file.conflict_reason && <p>{sanitizeText(file.conflict_reason)}</p>}
              {file.needs_choice && (
                <div className="projects-actions">
                  {file.allowed_resolutions?.map((option) => (
                    <button
                      key={option}
                      type="button"
                      className="af-btn"
                      data-focus-key={`prep-res-${file.path}-${option}`}
                      disabled={busy || readOnly}
                      onClick={() => {
                        (draft.choices.conflict_resolutions ??= {})[file.path] = option;
                        update();
                        void preview();
                      }}
                    >
                      {Object.hasOwn(resolutionKeys, option) ? t(resolutionKeys[option]) : sanitizeSingleLine(option)}
                    </button>
                  ))}
                </div>
              )}
              {file.diff && (
                <pre className="prepare-diff" tabIndex={0}>
                  {sanitizeText(file.diff)}
                </pre>
              )}
            </div>
          ))}
        </>
      )}
      {!readOnly && (
        <div className="projects-actions">
          <button
            type="button"
            className="af-btn"
            data-focus-key="prep-preview"
            disabled={busy}
            onClick={() => void preview()}
          >
            {t('prep.preview')}
          </button>
          <button
            type="button"
            className="af-btn af-btn-forge"
            data-focus-key="prep-open-pr"
            disabled={busy || !canOpen}
            onClick={() => setConfirm(true)}
          >
            {t('prep.openPR')}
          </button>
          <button
            type="button"
            className="af-btn af-btn-crit"
            data-focus-key="prep-cancel"
            disabled={busy}
            onClick={onCancel}
          >
            {t('prep.cancel')}
          </button>
        </div>
      )}
      {confirm && (
        <Dialog
          title={t('prep.openTitle', { repo: sanitizeSingleLine(prep.repo) })}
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
                className="af-btn af-btn-forge"
                data-focus-key="prep-open-confirm"
                disabled={busy}
                onClick={() =>
                  void run(async () => {
                    await actions.openPreparationPR(prep.repo, currentPreview!.diff_hash);
                    setConfirm(false);
                  })
                }
              >
                {t('prep.openPR')}
              </button>
            </>
          }
        >
          <p>{t('prep.openBody', { branch: sanitizeSingleLine(prep.default_branch) })}</p>
        </Dialog>
      )}
    </div>
  );
}
