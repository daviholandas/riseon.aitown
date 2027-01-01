// Agentes screen when the agent runtime is configured (GET /api/v1/clis + PUT/DELETE/POST
// /api/v1/clis/roles/{role}). It never asks for a credential: a login is renewed with a command.

import { ApiError } from '../api.js';
import { icon } from '../icons.js';
import { AGENT_STATE_LABELS, NO_DATA, formatDateTime, formatInt, formatNullable } from '../format.js';
import { confirmDialog, copyPlainText, el, errorCard, showToast } from '../ui.js';

const MAX_ENTRIES = 4;

const PROVIDER_LABELS = {
  anthropic: 'Anthropic',
  openai: 'OpenAI',
  'openai-codex': 'Codex',
  google: 'Google',
  zai: 'Z.AI',
  minimax: 'MiniMax',
  kilo: 'Kilo',
};

const RANK_LABELS = ['Principal', 'Reserva 1', 'Reserva 2', 'Reserva 3'];

const TEST_BADGES = {
  ok: ['badge-good', 'ok', 'respondeu'],
  quota: ['badge-warn', 'clock', 'cota esgotada'],
  login: ['badge-crit', 'alert', 'sem login'],
  unknown_model: ['badge-crit', 'alert', 'modelo recusado'],
  failed: ['badge-crit', 'alert', 'falhou'],
  unavailable: ['badge-crit', 'alert', 'indisponível'],
};

// Edit drafts and test results live here so background refreshes do not lose them.
const drafts = new Map();

function providerName(provider) {
  return PROVIDER_LABELS[provider] || formatNullable(provider);
}

function rankLabel(index) {
  return RANK_LABELS[index] || `Reserva ${index}`;
}

function entryKey(entry) {
  return `${entry.cli}\0${entry.provider}\0${entry.model.trim()}`;
}

function cleanEntry(entry) {
  return { cli: entry.cli, provider: entry.provider, model: String(entry.model || '').trim() };
}

function optionFor(role, cli) {
  return (role.options || []).find((o) => o.cli === cli) || null;
}

function draftError(entries) {
  for (let i = 0; i < entries.length; i += 1) {
    const e = entries[i];
    if (!e.model && (e.cli === 'hermes' || e.cli === 'omp')) {
      return `${rankLabel(i)}: informe o modelo.`;
    }
  }
  return '';
}

function badge(tone, iconName, text) {
  return el('span', { class: `badge ${tone}`.trim() }, icon(iconName, 'icon icon-xs'), el('span', { text }));
}

function note(tone, iconName, text, role = 'status') {
  return el(
    'div',
    { class: `inline-note ${tone}`.trim(), role },
    icon(iconName, 'icon icon-xs'),
    el('span', { text }),
  );
}

function button(label, focusKey, onClick, { kind = 'btn-secondary', iconName = null, disabled = false, ariaLabel = null } = {}) {
  return el(
    'button',
    {
      type: 'button',
      class: `btn ${kind} btn-sm`,
      disabled,
      'aria-label': ariaLabel,
      dataset: { focusKey },
      onClick,
    },
    iconName ? icon(iconName, 'icon icon-xs') : null,
    label,
  );
}

// ---- CLI cards ----------------------------------------------------------------

function loginText(cli) {
  if (!cli.signed_in) return 'Sem login válido';
  if (cli.expires_at) return `Conectado (vence em ${formatDateTime(cli.expires_at)})`;
  return 'Conectado';
}

function renderRenew(cli) {
  const box = el('div', { class: 'cli-renew' });
  if (cli.renew_note) {
    box.appendChild(el('p', { class: 'muted-text model-meta-line', text: cli.renew_note }));
  }
  if (cli.renew_command) {
    box.appendChild(el('span', { class: 'cli-renew-label', text: 'Para renovar o login, rode no terminal do servidor:' }));
    box.appendChild(
      el(
        'div',
        { class: 'cli-command' },
        el('code', { class: 'model-id-code', text: cli.renew_command }),
        button(
          'Copiar',
          `cli-copy-${cli.cli}`,
          async () => {
            const ok = await copyPlainText(cli.renew_command);
            showToast(ok ? 'Comando copiado.' : 'Não foi possível copiar. Selecione o texto.', ok ? 'good' : 'warn');
          },
          { iconName: 'copy', ariaLabel: `Copiar comando de login do ${cli.label}` },
        ),
      ),
    );
    box.appendChild(el('p', { class: 'muted-text model-meta-line', text: 'Depois de renovar, use Testar na ordem de um papel.' }));
  }
  return box;
}

function renderCliCard(cli) {
  const hermes = cli.cli === 'hermes';
  const card = el('article', {
    class: 'card agent-card cli-card',
    dataset: { cli: cli.cli },
    'aria-label': `CLI ${cli.label}`,
  });
  card.appendChild(
    el(
      'div',
      { class: 'agent-head' },
      el('h3', { class: 'owner-card-title', text: cli.label }),
      cli.eligible ? badge('badge-good', 'ok', 'Pode receber trabalho') : badge('badge-warn', 'alert', 'Fora da escolha'),
    ),
  );
  if (!cli.eligible && cli.reason) {
    card.appendChild(note('inline-note-warn', 'alert', cli.reason));
  }
  if (hermes) {
    card.appendChild(el('p', { class: 'muted-text model-meta-line', text: 'Usa o despachante do Hermes, sem o runtime de agentes.' }));
  } else {
    const facts = el('dl', { class: 'cli-facts' });
    const fact = (term, value) => {
      facts.appendChild(el('dt', { text: term }));
      facts.appendChild(el('dd', { text: value }));
    };
    fact('Versão', formatNullable(cli.version));
    fact('Login', loginText(cli));
    fact(
      'Última verificação',
      cli.checked_at ? `${formatDateTime(cli.checked_at)}: ${cli.check_ok ? 'passou' : 'falhou'}` : 'nunca verificada',
    );
    // Capacity is information only: nobody chooses a number of agents.
    fact('Em execução', cli.max_runs > 0 ? `${formatInt(cli.running)} de ${formatInt(cli.max_runs)} que cabem agora` : NO_DATA);
    card.appendChild(facts);
    if (cli.check_error) {
      card.appendChild(el('p', { class: 'muted-text model-meta-line', text: `Erro da verificação: ${cli.check_error}` }));
    }
    if (Array.isArray(cli.models) && cli.models.length > 0) {
      const list = el('ul', { class: 'cli-models', 'aria-label': `Modelos testados no ${cli.label}` });
      for (const m of cli.models) {
        list.appendChild(
          el(
            'li',
            null,
            el('code', { class: 'model-id-code', text: m.model || 'modelo padrão' }),
            m.ok ? badge('badge-good', 'ok', 'passou') : badge('badge-crit', 'alert', 'falhou'),
          ),
        );
      }
      card.appendChild(list);
    }
  }
  card.appendChild(renderRenew(cli));
  return card;
}

// ---- Role order ---------------------------------------------------------------

function renderEntryList(role) {
  const list = el('ol', { class: 'model-chain-list', 'aria-label': `Ordem dos agentes de ${role.label}` });
  (role.entries || []).forEach((entry, index) => {
    const cliName = optionFor(role, entry.cli)?.label || entry.cli;
    list.appendChild(
      el(
        'li',
        { class: 'model-chain-item' },
        el('span', { class: 'model-rank-pill', text: rankLabel(index) }),
        el('strong', { text: cliName }),
        el('span', { class: 'model-provider-tag', text: providerName(entry.provider) }),
        el('code', { class: 'model-id-code', text: entry.model || 'modelo padrão da CLI' }),
        entry.eligible ? badge('badge-good', 'ok', 'Pronto') : badge('badge-warn', 'alert', 'Fora agora'),
        !entry.eligible && entry.reason ? el('span', { class: 'entry-note', text: entry.reason }) : null,
        entry.warning ? el('span', { class: 'entry-note entry-warning', text: entry.warning }) : null,
      ),
    );
  });
  return list;
}

function startDraft(role) {
  drafts.set(role.role, {
    entries: (role.entries || []).map(cleanEntry),
    version: role.version ?? 0,
    testing: '',
    saving: false,
    error: '',
    results: new Map(),
  });
}

function renderEditorRow(role, draft, index, actions) {
  const entry = draft.entries[index];
  const busy = Boolean(draft.testing) || draft.saving;
  const id = (name) => `agent-${name}-${role.role}-${index}`;
  const rank = rankLabel(index);

  const resultSlot = el('div', { class: 'model-chip-slot' });
  const resultText = el('p', { class: 'entry-note', role: 'status' });
  const showResult = () => {
    while (resultSlot.firstChild) resultSlot.removeChild(resultSlot.firstChild);
    const result = draft.results.get(entryKey(entry));
    resultSlot.appendChild(
      result
        ? badge(...(TEST_BADGES[result.status] || TEST_BADGES.unavailable))
        : el('span', { class: 'badge model-test-badge', text: 'Não testado' }),
    );
    resultText.textContent = result?.message || '';
  };
  showResult();

  const select = (name, value, options, onPick) =>
    el(
      'select',
      {
        id: id(name),
        class: 'select-input',
        disabled: busy,
        dataset: { focusKey: id(name) },
        onChange: (ev) => {
          onPick(ev.target.value);
          draft.error = '';
          actions.notifyUserAction();
        },
        onBlur: () => actions.flushPendingRender(),
      },
      ...options.map(([v, text]) => el('option', { value: v, text, selected: v === value ? true : null })),
    );

  const cliSelect = select(
    'cli',
    entry.cli,
    (role.options || []).map((o) => [o.cli, o.label]),
    (cli) => {
      entry.cli = cli;
      const providers = optionFor(role, cli)?.providers || [];
      if (!providers.includes(entry.provider)) {
        entry.provider = providers[0] || '';
        entry.model = '';
      }
    },
  );
  const providerSelect = select(
    'provider',
    entry.provider,
    (optionFor(role, entry.cli)?.providers || []).map((p) => [p, providerName(p)]),
    (provider) => {
      entry.provider = provider;
      entry.model = '';
    },
  );
  const modelInput = el('input', {
    id: id('model'),
    type: 'text',
    class: 'text-input model-id-input',
    value: entry.model,
    maxlength: '96',
    autocomplete: 'off',
    spellcheck: 'false',
    disabled: busy,
    placeholder: entry.cli === 'omp' ? `${entry.provider}/modelo` : entry.cli === 'hermes' ? 'Ex.: glm-5.4' : 'Vazio usa o padrão da CLI',
    dataset: { focusKey: id('model') },
    onInput: (ev) => {
      entry.model = ev.target.value;
      draft.error = '';
      showResult();
    },
  });

  const move = (to) => {
    [draft.entries[index], draft.entries[to]] = [draft.entries[to], draft.entries[index]];
    actions.notifyUserAction();
  };
  const onTest = async () => {
    const asked = cleanEntry(entry);
    draft.error = draftError([asked]);
    if (!draft.error) {
      draft.testing = entryKey(asked);
      actions.notifyUserAction();
      try {
        draft.results.set(entryKey(asked), await actions.testRoleAgent(role.role, asked));
      } catch (err) {
        if (actions.handleAuthError(err)) return;
        draft.error = err instanceof ApiError ? err.message : 'Não foi possível testar agora.';
      } finally {
        draft.testing = '';
      }
    }
    actions.notifyUserAction();
  };

  const field = (name, label, control, grow = false) =>
    el(
      'div',
      { class: `model-field ${grow ? 'model-field-grow' : ''}`.trim() },
      el('label', { for: id(name), text: label }),
      control,
    );
  const control = (name, iconName, title, disabled, onClick) =>
    el(
      'button',
      {
        type: 'button',
        class: 'icon-btn',
        title,
        'aria-label': title,
        disabled: disabled || busy,
        dataset: { focusKey: id(name) },
        onClick,
      },
      icon(iconName, 'icon icon-xs'),
    );

  return el(
    'fieldset',
    { class: 'model-editor-row agent-editor-row' },
    el('legend', { class: 'model-rank-label', text: rank }),
    el(
      'div',
      { class: 'model-row-head' },
      resultSlot,
      button(draft.testing === entryKey(entry) ? 'Testando…' : 'Testar', id('test'), onTest, {
        iconName: 'play',
        disabled: busy,
        ariaLabel: `Testar ${rank} de ${role.label}`,
      }),
      el(
        'div',
        { class: 'model-row-controls' },
        control('up', 'up', `Mover ${rank} para cima`, index === 0, () => move(index - 1)),
        control('down', 'down', `Mover ${rank} para baixo`, index === draft.entries.length - 1, () => move(index + 1)),
        control('remove', 'trash', `Remover ${rank}`, draft.entries.length <= 1, () => {
          draft.entries.splice(index, 1);
          draft.error = '';
          actions.notifyUserAction();
        }),
      ),
    ),
    el(
      'div',
      { class: 'agent-row-fields' },
      field('cli', 'CLI', cliSelect),
      field('provider', 'Provedor', providerSelect),
      field('model', 'Modelo', modelInput, true),
    ),
    resultText,
  );
}

// write runs a save or a reset; both answer with the whole screen.
async function write(role, draft, actions, call, done) {
  draft.saving = true;
  draft.error = '';
  actions.notifyUserAction();
  try {
    await call();
    drafts.delete(role.role);
    showToast(done, 'good');
  } catch (err) {
    if (actions.handleAuthError(err)) return;
    draft.error = err instanceof ApiError ? err.message : 'Não foi possível salvar.';
    if (err instanceof ApiError && err.status === 409) {
      await actions.loadCLIs(true);
      // The next save is over what is there now, after the owner looked at the message.
      const current = actions.roleAgents(role.role);
      if (current) draft.version = current.version;
    }
  } finally {
    draft.saving = false;
    actions.notifyUserAction();
  }
}

async function confirmReset(role) {
  return confirmDialog({
    title: `Restaurar padrão de ${role.label}`,
    body: `Voltar ${role.label} para a ordem padrão da fábrica?`,
    confirmLabel: 'Restaurar padrão',
  });
}

function renderEditor(role, actions) {
  const draft = drafts.get(role.role);
  const busy = Boolean(draft.testing) || draft.saving;
  const editor = el('div', {
    class: 'model-editor agent-editor',
    role: 'group',
    'aria-label': `Editar agentes de ${role.label}`,
  });
  const rows = el('div', { class: 'model-editor-rows' });
  draft.entries.forEach((_, index) => rows.appendChild(renderEditorRow(role, draft, index, actions)));
  editor.appendChild(rows);
  if (draft.error) {
    editor.appendChild(note('model-editor-error', 'alert', draft.error, 'alert'));
  }

  const onSave = async () => {
    const entries = draft.entries.map(cleanEntry);
    draft.error = draftError(entries);
    if (draft.error) {
      actions.notifyUserAction();
      return;
    }
    const unproven = entries.filter((e) => draft.results.get(entryKey(e))?.status !== 'ok');
    if (unproven.length > 0) {
      const ok = await confirmDialog({
        title: `Salvar agentes de ${role.label}`,
        body: `${unproven.length === 1 ? 'Há 1 opção' : `Há ${unproven.length} opções`} sem teste aprovado nesta edição. Uma CLI sem login ou sem verificação é pulada até ficar pronta. Deseja salvar mesmo assim?`,
        confirmLabel: 'Salvar mesmo assim',
      });
      if (!ok) return;
    }
    await write(
      role,
      draft,
      actions,
      () => actions.saveRoleAgents(role.role, entries, draft.version),
      `Agentes de ${role.label} salvos.`,
    );
  };

  editor.appendChild(
    el(
      'div',
      { class: 'model-editor-actions' },
      button(
        'Adicionar reserva',
        `agent-add-${role.role}`,
        () => {
          const first = (role.options || [])[0];
          draft.entries.push({ cli: first?.cli || '', provider: first?.providers?.[0] || '', model: '' });
          draft.error = '';
          actions.notifyUserAction();
        },
        { iconName: 'plus', disabled: busy || draft.entries.length >= MAX_ENTRIES },
      ),
      el(
        'div',
        { class: 'model-editor-actions-right' },
        button(draft.saving ? 'Salvando…' : 'Salvar', `agent-save-${role.role}`, onSave, {
          kind: 'btn-primary',
          iconName: 'ok',
          disabled: busy,
        }),
        button(
          'Cancelar',
          `agent-cancel-${role.role}`,
          () => {
            drafts.delete(role.role);
            actions.notifyUserAction();
          },
          { kind: 'btn-ghost', disabled: busy },
        ),
      ),
    ),
  );
  return editor;
}

function renderRoleActivity(activity, actions) {
  const working = activity.filter((a) => a.state === 'running' && a.item);
  if (working.length === 0) {
    const unavailable = activity.some((a) => a.state === 'unavailable');
    return el(
      'p',
      { class: 'muted-text model-meta-line' },
      unavailable ? AGENT_STATE_LABELS.unavailable : 'Nenhum agente deste papel trabalhando agora.',
    );
  }
  const list = el('ul', { class: 'role-activity' });
  for (const a of working) {
    list.appendChild(
      el(
        'li',
        null,
        el(
          'button',
          {
            type: 'button',
            class: 'btn btn-secondary btn-sm btn-wrap',
            dataset: { focusKey: `role-item-${a.role}-${a.item.repo}-${a.item.number}` },
            onClick: () => actions.openItem(a.item.repo, a.item.number),
          },
          `${a.item.repo} #${a.item.number}`,
        ),
        el('span', { class: 'muted-text', text: `${formatNullable(a.cli)} · ${formatNullable(a.model)}` }),
      ),
    );
  }
  return list;
}

function renderRoleCard(role, activity, actions) {
  const editing = drafts.has(role.role);
  const card = el('article', { class: 'card agent-card', dataset: { role: role.role } });
  card.appendChild(
    el(
      'div',
      { class: 'agent-head' },
      el(
        'div',
        { class: 'agent-title-group' },
        el('div', { class: 'agent-avatar' }, icon('bot', 'icon')),
        el('h3', { class: 'owner-card-title', text: role.label }),
        el('span', {
          class: `badge ${role.customized ? 'badge-accent' : ''}`.trim(),
          text: role.customized ? 'Personalizado' : 'Padrão',
        }),
      ),
      editing
        ? null
        : el(
            'div',
            { class: 'model-section-btns' },
            role.customized
              ? button(
                  'Restaurar padrão',
                  `agent-reset-${role.role}`,
                  async () => {
                    if (!(await confirmReset(role))) return;
                    try {
                      await actions.resetRoleAgents(role.role, role.version);
                      showToast(`Ordem padrão restaurada para ${role.label}.`, 'good');
                    } catch (err) {
                      if (actions.handleAuthError(err)) return;
                      showToast(err instanceof ApiError ? err.message : 'Não foi possível restaurar.', 'error');
                      if (err instanceof ApiError && err.status === 409) await actions.loadCLIs(true);
                    }
                  },
                  { kind: 'btn-ghost', iconName: 'refresh' },
                )
              : null,
            button(
              'Editar',
              `agent-edit-${role.role}`,
              () => {
                startDraft(role);
                actions.notifyUserAction();
              },
              { iconName: 'edit', ariaLabel: `Editar agentes de ${role.label}` },
            ),
          ),
    ),
  );
  card.appendChild(renderRoleActivity(activity, actions));
  if (role.changed_at && role.customized) {
    card.appendChild(el('p', { class: 'muted-text model-meta-line', text: `Alterado em ${formatDateTime(role.changed_at)}` }));
  }
  card.appendChild(editing ? renderEditor(role, actions) : renderEntryList(role));
  return card;
}

export function renderRolesView(state, actions) {
  const data = state.clis.data;
  const wrap = el('div', { class: 'view-stack' });
  wrap.appendChild(
    el(
      'div',
      { class: 'section-head' },
      el('h1', { class: 'section-title', text: 'Agentes da Factory' }),
      button(
        'Atualizar',
        'agents-refresh',
        () => {
          actions.loadAgents(true);
          actions.loadCLIs(true);
        },
        { iconName: 'refresh' },
      ),
    ),
  );
  if (state.clis.error) {
    wrap.appendChild(errorCard(state.clis.error, () => actions.loadCLIs()));
  }
  if (data.warning) {
    wrap.appendChild(note('inline-note-warn', 'alert', data.warning, 'alert'));
  }
  wrap.appendChild(
    el('p', {
      class: 'muted-text',
      text: `A ordem vale para a próxima execução; a que está em andamento termina como começou. Limites por tarefa: ${formatInt(data.limits?.agent_changes)} trocas de agente por etapa e ${formatInt(data.limits?.task_tokens)} tokens.`,
    }),
  );

  const activity = state.agents.data?.agents || [];
  const roles = el('section', { class: 'agents-stack', 'aria-labelledby': 'roles-heading' });
  roles.appendChild(el('h2', { id: 'roles-heading', class: 'section-title', text: 'Ordem por papel' }));
  for (const role of data.roles || []) {
    roles.appendChild(renderRoleCard(role, activity.filter((a) => a.role === role.role), actions));
  }
  wrap.appendChild(roles);

  const clis = el('section', { class: 'agents-stack', 'aria-labelledby': 'clis-heading' });
  clis.appendChild(el('h2', { id: 'clis-heading', class: 'section-title', text: 'CLIs e logins' }));
  clis.appendChild(el('div', { class: 'project-grid' }, ...(data.clis || []).map(renderCliCard)));
  wrap.appendChild(clis);
  return wrap;
}
