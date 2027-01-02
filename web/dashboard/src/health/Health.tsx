import { t } from '../i18n';

export function Health() {
  return (
    <main id="main-content" className="af-main" tabIndex={-1}>
      <div className="af-stack">
        <h1 className="af-title">{t('health.title')}</h1>
      </div>
    </main>
  );
}
