import { actions } from '../../js/app/shell.js';
import { t } from '../i18n';

export function FactoryEmpty() {
  return (
    <main id="main-content" tabIndex={-1}>
      <section className="factory-empty" aria-labelledby="factory-empty-heading">
        <div className="factory-empty-eyebrow">{t('factory.emptyEyebrow')}</div>
        <h1 id="factory-empty-heading">{t('factory.emptyTitle')}</h1>
        <p>{t('factory.emptyBody')}</p>
        <button type="button" className="btn btn-secondary" onClick={() => actions.navigate('board')}>
          {t('factory.emptyAction')}
        </button>
      </section>
    </main>
  );
}
