// Login screen (POST /api/v1/login).

import { api, ApiError } from '../api.js';
import { icon } from '../icons.js';
import { state, toggleTheme } from '../state.js';
import { el } from '../ui.js';

export function renderLoginView({ onSuccess }) {
  const errBox = el('div', { class: 'form-error', role: 'alert', hidden: true });
  const passInput = el('input', {
    id: 'login-password',
    name: 'password',
    type: 'password',
    class: 'text-input',
    autocomplete: 'current-password',
    required: true,
    placeholder: 'Digite a senha de acesso',
  });
  const submitBtn = el(
    'button',
    { type: 'submit', class: 'btn btn-primary btn-block' },
    icon('lock', 'icon icon-sm'),
    el('span', { text: 'Entrar no painel' }),
  );

  const form = el(
    'form',
    {
      class: 'view-stack',
      onSubmit: async (ev) => {
        ev.preventDefault();
        const password = passInput.value;
        if (!password) {
          errBox.textContent = 'Informe a senha para continuar.';
          errBox.hidden = false;
          passInput.focus();
          return;
        }
        errBox.hidden = true;
        submitBtn.disabled = true;
        try {
          await api.login(password);
          passInput.value = '';
          onSuccess();
        } catch (err) {
          const msg = err instanceof ApiError ? err.message : 'Falha ao autenticar.';
          errBox.textContent = msg;
          errBox.hidden = false;
          passInput.focus();
        } finally {
          submitBtn.disabled = false;
        }
      },
    },
    el(
      'div',
      { class: 'form-field' },
      el('label', { for: 'login-password', text: 'Senha do painel' }),
      passInput,
    ),
    errBox,
    submitBtn,
  );

  const themeBtn = el(
    'button',
    {
      type: 'button',
      class: 'icon-btn',
      'aria-label': state.theme === 'dark' ? 'Ativar tema claro' : 'Ativar tema escuro',
      onClick: () => toggleTheme(),
    },
    icon(state.theme === 'dark' ? 'sun' : 'moon', 'icon icon-sm'),
  );

  return el(
    'main',
    { id: 'main-content', class: 'login-wrap' },
    el(
      'section',
      { class: 'login-card', 'aria-labelledby': 'login-heading' },
      el(
        'div',
        { class: 'login-head' },
        el(
          'div',
          { class: 'brand' },
          el('div', { class: 'brand-mark' }, icon('spark', 'icon')),
          el(
            'div',
            null,
            el('h1', { id: 'login-heading', class: 'brand-title', text: 'AI Town Factory' }),
            el('p', { class: 'brand-sub', text: 'Acesso restrito ao dono' }),
          ),
        ),
        themeBtn,
      ),
      el('p', {
        class: 'muted-text',
        text: 'Acompanhe features, aprovações e verificações sem depender só da palavra dos agentes.',
      }),
      form,
    ),
  );
}
