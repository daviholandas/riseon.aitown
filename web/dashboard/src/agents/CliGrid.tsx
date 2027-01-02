import {
  copyPlainText,
  formatDateTime,
  formatInt,
  NO_DATA,
  sanitizeSingleLine,
  showToast,
  type CliView,
} from '../../js/app/shell.js';
import { t } from '../i18n';
import { CliLogo } from '../ui/CliLogo';
import { Chip } from '../ui/parts';

export function CliGrid({ clis }: { clis: CliView[] | undefined }) {
  return (
    <section aria-labelledby="agents-clis-heading">
      <div className="af-row agents-section-head">
        <h2 id="agents-clis-heading" className="agents-label af-mono">{t('agents.clis')}</h2>
        <span className="agents-ready-count af-mono">
          {clis ? t('agents.readyCount', {
            ready: formatInt(clis.filter(cli => cli.eligible).length), total: formatInt(clis.length),
          }) : NO_DATA}
        </span>
      </div>
      {clis && clis.length > 0 ? (
        <div className="agents-cli-grid">
          {clis.map(cli => (
            <article className={cli.eligible ? 'agents-cli-card' : 'agents-cli-card agents-cli-card-crit'} key={cli.cli} data-cli={cli.cli}>
              <div className="af-row">
                <CliLogo cli={cli.cli} size="md" />
                <Chip tone={cli.eligible ? 'acid' : 'crit'}>
                  {t(cli.eligible ? 'agents.ok' : cli.available && !cli.signed_in ? 'agents.noLogin' : 'agents.unavailable')}
                </Chip>
              </div>
              <div>
                <div className="agents-cli-name">{sanitizeSingleLine(cli.label)}</div>
                <div className="agents-cli-version af-mono">{sanitizeSingleLine(cli.version || NO_DATA)}</div>
              </div>
              {!cli.eligible && (
                <>
                  {cli.reason && <p className="agents-cli-reason">{sanitizeSingleLine(cli.reason)}</p>}
                  {cli.renew_note && <p className="agents-cli-note">{sanitizeSingleLine(cli.renew_note)}</p>}
                  {cli.renew_command && (
                    <button
                      type="button"
                      className="af-btn af-btn-xs"
                      data-focus-key={`cli-copy-${cli.cli}`}
                      onClick={() => void copyPlainText(cli.renew_command!).then(ok =>
                        showToast(t(ok ? 'agents.copySuccess' : 'agents.copyFailure'), ok ? 'good' : 'warn'))}
                    >
                      {t('agents.copyLogin')}
                    </button>
                  )}
                </>
              )}
              <details className="agents-cli-details">
                <summary>{t('agents.details')}</summary>
                <dl>
                  {cli.renew_command && <><dt>{t('agents.loginCommand')}</dt><dd><code>{sanitizeSingleLine(cli.renew_command)}</code></dd></>}
                  <dt>{t('agents.expiry')}</dt>
                  <dd>{formatDateTime(cli.expires_at)}</dd>
                  <dt>{t('agents.checked')}</dt>
                  <dd>{cli.checked_at ? `${formatDateTime(cli.checked_at)} · ${t(cli.check_ok ? 'agents.checkedOk' : 'agents.checkedFailed')}` : NO_DATA}</dd>
                  {cli.check_error && <><dt>{t('agents.checkError')}</dt><dd>{sanitizeSingleLine(cli.check_error)}</dd></>}
                  <dt>{t('agents.runs')}</dt>
                  <dd>{cli.running == null || cli.max_runs == null ? NO_DATA : `${formatInt(cli.running)} / ${formatInt(cli.max_runs)}`}</dd>
                  <dt>{t('agents.modelsTested')}</dt>
                  <dd>
                    {cli.models?.length ? (
                      <ul>
                        {cli.models.map((model, index) => (
                          <li key={`${model.model}-${index}`}>
                            {sanitizeSingleLine(model.model || t('agents.modelDefault'))} · {t(model.ok ? 'agents.checkedOk' : 'agents.checkedFailed')}
                            {model.error && ` · ${sanitizeSingleLine(model.error)}`}
                          </li>
                        ))}
                      </ul>
                    ) : NO_DATA}
                  </dd>
                </dl>
              </details>
            </article>
          ))}
        </div>
      ) : <p className="agents-empty af-mono">{NO_DATA}</p>}
    </section>
  );
}
