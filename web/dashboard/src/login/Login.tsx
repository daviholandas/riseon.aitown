import { useRef, useState, type FormEvent } from 'react';
import { api, ApiError, signedIn } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Logo } from '../ui/Logo';
import { Scanner } from './Scanner';

// How long the unlocked state stays on screen before the panel opens.
const GRANTED_MS = 700;

export function Login() {
  const password = useRef<HTMLInputElement>(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [granted, setGranted] = useState(false);
  const [visible, setVisible] = useState(false);

  async function submit(event: FormEvent) {
    event.preventDefault();
    const input = password.current;
    if (!input) return;
    if (!input.value) {
      setError(t('login.empty'));
      input.focus();
      return;
    }
    setError('');
    setBusy(true);
    try {
      await api.login(input.value);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : t('login.failed'));
      setBusy(false);
      input.focus();
      return;
    }
    input.value = '';
    // Only the answer of the server unlocks the screen.
    setGranted(true);
    const still = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    await new Promise((resolve) => setTimeout(resolve, still ? 0 : GRANTED_MS));
    await signedIn();
  }

  return (
    <main id="main-content" tabIndex={-1} className="login-wrap">
      <div className="login-stage">
        <div className="login-hero">
          <div className="login-logo">
            <Logo size={56} />
          </div>
          <h1 id="login-heading">{t('brand.name')}</h1>
          <div className="login-tagline">{t('brand.tagline')}</div>
          <div className="horizon" aria-hidden="true" />
        </div>
        <section className="login-card" aria-labelledby="login-heading">
          <Scanner granted={granted} />
          <form noValidate onSubmit={(event) => void submit(event)}>
            <div>
              <label className="login-label" htmlFor="login-password">
                {t('login.password')}
              </label>
              <div className="password-row">
                <input
                  ref={password}
                  id="login-password"
                  name="password"
                  className="login-input"
                  type={visible ? 'text' : 'password'}
                  autoComplete="current-password"
                  placeholder={t('login.placeholder')}
                  required
                />
                <button
                  type="button"
                  className="login-toggle"
                  aria-label={t(visible ? 'login.hideLabel' : 'login.showLabel')}
                  aria-controls="login-password"
                  onClick={() => setVisible(!visible)}
                >
                  {t(visible ? 'login.hide' : 'login.show')}
                </button>
              </div>
            </div>
            <div className="form-error" role="alert" hidden={!error}>
              {error}
            </div>
            <button type="submit" className="login-submit" disabled={busy}>
              {t(granted ? 'login.submitted' : 'login.submit')}
            </button>
          </form>
        </section>
        <footer className="creator">
          {t('login.createdBy')} <strong>Davi Holanda</strong>
        </footer>
      </div>
    </main>
  );
}
