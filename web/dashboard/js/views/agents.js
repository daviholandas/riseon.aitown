// Agents screen (GET /api/v1/agents + GET/PUT/DELETE/POST /api/v1/models*).

import { ApiError } from '../api.js';
import { icon } from '../icons.js';
import {
  AGENT_STATE_LABELS,
  NO_DATA,
  formatDateTime,
  formatNullable,
  formatRelative,
  roleLabel,
} from '../format.js';
import { confirmDialog, el, emptyCard, errorCard, loadingCard, showToast } from '../ui.js';
import { renderRolesView } from './roles.js';

const MODEL_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,95}$/;
const MAX_MODELS = 4;

const PROVIDER_LABELS = {
  'claude-subscription-directsdk-experimental': 'Claude',
  'claude-subscription-directsdk': 'Claude',
  anthropic: 'Claude',
  'openai-codex': 'Codex',
  minimax: 'MiniMax',
  zai: 'Z.AI',
  'z-ai': 'Z.AI',
  kilo: 'Kilo',
};

function joinPtBR(items) {
  if (items.length <= 1) return items.join('');
  return `${items.slice(0, -1).join(', ')} e ${items[items.length - 1]}`;
}

const RANK_LABELS = ['Principal', 'Reserva 1', 'Reserva 2', 'Reserva 3'];

const TEST_STATUS_LABELS = {
  ok: 'respondeu',
  quota: 'cota esgotada',
  login: 'login vencido',
  unknown_model: 'modelo inexistente ou sem acesso',
  unavailable: 'indisponível',
};

// Module-local edit drafts survive background board/agent refreshes.
const drafts = new Map();

export function providerDisplayName(provider) {
  if (!provider) return NO_DATA;
  return PROVIDER_LABELS[provider] || String(provider);
}

export function rankLabel(index) {
  return RANK_LABELS[index] || `Reserva ${index}`;
}

export function validateDraftChain(roleCfg, entries, kiloOwners) {
  if (!Array.isArray(entries) || entries.length < 1 || entries.length > MAX_MODELS) {
    return 'Escolha entre 1 e 4 modelos.';
  }
  const allowed = roleCfg?.allowed_providers || [];
  const owners = Array.isArray(kiloOwners) && kiloOwners.length > 0
    ? kiloOwners
    : ['xiaomi', 'qwen', 'moonshotai', 'google', 'deepseek'];
  const seen = new Set();
  for (let i = 0; i < entries.length; i += 1) {
    const entry = entries[i];
    const provider = String(entry?.provider || '').trim();
    const model = String(entry?.model || '').trim();
    if (!allowed.includes(provider)) {
      return `${rankLabel(i)}: o provedor ${providerDisplayName(provider)} não é permitido para ${roleCfg?.label || roleLabel(roleCfg?.role)}.`;
    }
    if (!model) {
      return `${rankLabel(i)}: informe o identificador do modelo.`;
    }
    if (!MODEL_ID_RE.test(model)) {
      return `${rankLabel(i)}: identificador inválido. Use apenas letras, números e . _ : / - (máximo de 96 caracteres).`;
    }
    if (provider === 'zai' && !model.toLowerCase().startsWith('glm-')) {
      return `${rankLabel(i)}: para Z.AI, o modelo precisa começar com "glm-".`;
    }
    if (provider === 'kilo') {
      const slash = model.indexOf('/');
      const owner = slash > 0 ? model.slice(0, slash).toLowerCase() : '';
      const name = slash > 0 ? model.slice(slash + 1) : '';
      if (!owner || !name || !owners.includes(owner)) {
        return `${rankLabel(i)}: no Kilo, use dono/modelo com um dos donos permitidos pela fábrica: ${owners.join(', ')}.`;
      }
    }
    const key = `${provider}\0${model.toLowerCase()}`;
    if (seen.has(key)) {
      return `${rankLabel(i)}: provedor e modelo repetidos na lista.`;
    }
    seen.add(key);
  }
  return '';
}

function entryKey(entry) {
  return `${entry.provider}\0${entry.model.trim()}`;
}

function startDraft(roleCfg) {
  drafts.set(roleCfg.role, {
    entries: (roleCfg.current || []).map((e) => ({ provider: e.provider, model: e.model })),
    version: roleCfg.version ?? 0,
    testing: false,
    saving: false,
    error: '',
    testResults: new Map(), // key -> { status, label, latency_ms, retry_at }
    testedAt: null,
  });
}

function getProviderCatalog(modelsData, provider) {
  const list = modelsData?.catalog?.providers || [];
  return list.find((p) => p.provider === provider) || null;
}

function testBadgeTone(status) {
  if (status === 'ok') return 'badge-good';
  if (status === 'quota') return 'badge-warn';
  if (status === 'login' || status === 'unknown_model' || status === 'unavailable') return 'badge-crit';
  return '';
}

function renderTestChip(result) {
  if (!result) {
    return el('span', { class: 'badge model-test-badge', text: 'Não testado' });
  }
  const label = result.label || TEST_STATUS_LABELS[result.status] || 'indisponível';
  const parts = [label];
  if (result.status === 'ok' && Number.isFinite(result.latency_ms) && result.latency_ms > 0) {
    parts.push(`${result.latency_ms} ms`);
  }
  if (result.status === 'quota' && result.retry_at) {
    parts.push(`volta em ${formatDateTime(result.retry_at)}`);
  }
  return el(
    'span',
    {
      class: `badge model-test-badge ${testBadgeTone(result.status)}`.trim(),
      role: 'status',
      'aria-live': 'polite',
    },
    icon(result.status === 'ok' ? 'ok' : result.status === 'quota' ? 'clock' : 'alert', 'icon icon-xs'),
    el('span', { text: parts.join(' · ') }),
  );
}

function buildSaveConfirmationBody(draft, roleCfg) {
  const untested = [];
  const failed = [];
  for (let i = 0; i < draft.entries.length; i += 1) {
    const entry = draft.entries[i];
    const clean = { provider: entry.provider, model: entry.model.trim() };
    const result = draft.testResults.get(entryKey(clean));
    const desc = `${rankLabel(i)} (${providerDisplayName(clean.provider)} · ${clean.model})`;
    if (!result) {
      untested.push(desc);
    } else if (result.status !== 'ok') {
      const reason = result.label || TEST_STATUS_LABELS[result.status] || 'falhou';
      failed.push(`${desc}: ${reason}`);
    }
  }
  const lines = [`Você está salvando os modelos do papel ${roleCfg.label}.`];
  if (failed.length > 0) {
    lines.push(`Entradas com falha no teste: ${failed.join('; ')}.`);
  }
  if (untested.length > 0) {
    lines.push(`Entradas ainda não testadas: ${untested.join('; ')}.`);
  }
  lines.push('Cota temporariamente esgotada ou falta de teste não impede salvar, mas as próximas execuções podem falhar até o provedor responder. Deseja salvar mesmo assim?');
  return lines.join(' ');
}

function filterCatalogModels(catalogProvider, query) {
  const items = Array.isArray(catalogProvider?.models) ? catalogProvider.models : [];
  const needle = String(query || '').trim().toLowerCase();
  if (!needle) return items;
  return items.filter(
    (m) =>
      String(m.id || '').toLowerCase().includes(needle) ||
      String(m.name || '').toLowerCase().includes(needle),
  );
}

function populateSuggestionList(listNode, catalogProvider, query, currentValue, onPick) {
  while (listNode.firstChild) listNode.removeChild(listNode.firstChild);
  if (!catalogProvider) {
    listNode.appendChild(
      el('p', { class: 'muted-text model-picker-empty', text: 'Catálogo não carregado. Digite o identificador exato.' }),
    );
    return;
  }
  if (!catalogProvider.ok) {
    listNode.appendChild(
      el('p', {
        class: 'muted-text model-picker-empty',
        text: catalogProvider.error || 'Lista indisponível agora. Digite o identificador exato.',
      }),
    );
    return;
  }
  const matches = filterCatalogModels(catalogProvider, query);
  if (matches.length === 0) {
    listNode.appendChild(
      el('p', {
        class: 'muted-text model-picker-empty',
        text: query
          ? 'Nenhum modelo da lista combina com o filtro. Você pode usar o identificador digitado.'
          : 'Nenhum modelo disponível na lista deste provedor.',
      }),
    );
    return;
  }
  const maxShown = 40;
  for (const model of matches.slice(0, maxShown)) {
    const selected = model.id === String(currentValue || '').trim();
    const btn = el(
      'button',
      {
        type: 'button',
        class: `model-option ${selected ? 'model-option-selected' : ''}`.trim(),
        role: 'option',
        'aria-selected': selected ? 'true' : 'false',
        onClick: () => onPick(model.id),
      },
      el('span', { class: 'model-option-id', text: model.id }),
      model.name && model.name !== model.id
        ? el('span', { class: 'model-option-name', text: model.name })
        : null,
    );
    listNode.appendChild(btn);
  }
  if (matches.length > maxShown) {
    listNode.appendChild(
      el('p', {
        class: 'muted-text model-picker-empty',
        text: `Mostrando ${maxShown} de ${matches.length} modelos. Digite para filtrar.`,
      }),
    );
  }
}

function renderCatalogStrip(modelsData, refreshing, actions) {
  const providers = modelsData?.catalog?.providers || [];
  if (providers.length === 0) return null;

  const strip = el('section', { class: 'card model-catalog-card', 'aria-labelledby': 'catalog-heading' });
  strip.appendChild(
    el(
      'div',
      { class: 'model-catalog-head' },
      el(
        'div',
        null,
        el('h2', { id: 'catalog-heading', class: 'owner-card-title', text: 'Catálogo de provedores' }),
        el('p', {
          class: 'muted-text',
          text: modelsData.catalog?.fetched_at
            ? `Atualizado em ${formatDateTime(modelsData.catalog.fetched_at)}${modelsData.catalog.cached ? ' (cache de até 1 h)' : ''}`
            : 'Consultando modelos ao vivo dos provedores conectados.',
        }),
      ),
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          disabled: refreshing,
          dataset: { focusKey: 'models-refresh-catalog' },
          onClick: () => actions.refreshModelsCatalog(),
        },
        icon('refresh', 'icon icon-xs'),
        refreshing ? 'Atualizando…' : 'Atualizar lista',
      ),
    ),
  );

  const pills = el('div', { class: 'model-provider-grid' });
  for (const p of providers) {
    const count = Array.isArray(p.models) ? p.models.length : 0;
    const statusText = p.ok ? `${count} ${count === 1 ? 'modelo' : 'modelos'}` : (p.error || 'indisponível');
    pills.appendChild(
      el(
        'div',
        {
          class: `model-provider-pill ${p.ok ? 'model-provider-ok' : 'model-provider-err'}`,
          title: statusText,
        },
        el('span', { class: `status-dot ${p.ok ? 'status-dot-live' : 'status-dot-crit'}` }),
        el('span', { class: 'model-provider-name', text: p.label || providerDisplayName(p.provider) }),
        el('span', { class: 'model-provider-meta', text: p.ok ? `${count}` : 'falha' }),
      ),
    );
  }
  strip.appendChild(pills);
  return strip;
}

function renderModelEditor(roleCfg, modelsData, actions) {
  const role = roleCfg.role;
  const draft = drafts.get(role);
  const kiloOwners = modelsData?.kilo_allowed_owners || [];
  const slotBusy = Boolean(modelsData?.slot_busy);

  const editor = el('div', {
    class: 'model-editor',
    role: 'region',
    'aria-label': `Editar modelos de ${roleCfg.label}`,
  });

  const errorBox = el('div', {
    class: 'inline-note model-editor-error',
    role: 'alert',
    hidden: !draft.error,
  });
  if (draft.error) {
    errorBox.appendChild(icon('alert', 'icon icon-xs'));
    errorBox.appendChild(el('span', { text: draft.error }));
  }

  const setInlineError = (message) => {
    draft.error = message || '';
    while (errorBox.firstChild) errorBox.removeChild(errorBox.firstChild);
    if (draft.error) {
      errorBox.hidden = false;
      errorBox.appendChild(icon('alert', 'icon icon-xs'));
      errorBox.appendChild(el('span', { text: draft.error }));
    } else {
      errorBox.hidden = true;
    }
  };

  const rowsWrap = el('div', { class: 'model-editor-rows' });

  draft.entries.forEach((entry, index) => {
    const providerSelectId = `model-provider-${role}-${index}`;
    const modelInputId = `model-input-${role}-${index}`;
    const listId = `model-list-${role}-${index}`;
    const catalogProvider = getProviderCatalog(modelsData, entry.provider);
    const chipSlot = el('div', { class: 'model-chip-slot' });
    const result = draft.testResults.get(entryKey({ provider: entry.provider, model: entry.model }));
    chipSlot.appendChild(renderTestChip(result));

    const updateChip = () => {
      while (chipSlot.firstChild) chipSlot.removeChild(chipSlot.firstChild);
      chipSlot.appendChild(renderTestChip(draft.testResults.get(entryKey(entry))));
    };

    const providerSelect = el(
      'select',
      {
        id: providerSelectId,
        class: 'select-input',
        dataset: { focusKey: `model-provider-${role}-${index}` },
        disabled: draft.testing || draft.saving,
        onChange: (ev) => {
          entry.provider = ev.target.value;
          draft.error = '';
          actions.notifyUserAction();
        },
      },
      ...(roleCfg.allowed_providers || []).map((prov) =>
        el('option', {
          value: prov,
          selected: prov === entry.provider ? true : null,
          text: providerDisplayName(prov),
        }),
      ),
    );

    const modelInput = el('input', {
      id: modelInputId,
      type: 'text',
      class: 'text-input model-id-input',
      value: entry.model,
      placeholder: entry.provider === 'kilo' ? 'Ex.: qwen/qwen3.8-flash' : 'Filtre ou digite o ID exato',
      autocomplete: 'off',
      spellcheck: 'false',
      disabled: draft.testing || draft.saving,
      dataset: { focusKey: `model-input-${role}-${index}` },
      'aria-controls': listId,
    });

    const suggestionList = el('div', {
      id: listId,
      class: 'model-options-list',
      role: 'listbox',
      'aria-label': `Modelos disponíveis para ${providerDisplayName(entry.provider)}`,
    });

    const pickerDetails = el(
      'details',
      { class: 'model-picker-details', open: catalogProvider && catalogProvider.ok && !entry.model ? true : null },
      el('summary', {
        class: 'model-picker-summary',
        text: catalogProvider?.ok
          ? `Escolher da lista ao vivo (${catalogProvider.models.length})`
          : 'Lista ao vivo indisponível (digite o ID exato)',
      }),
      suggestionList,
    );

    const refreshSuggestions = (query) => {
      populateSuggestionList(suggestionList, catalogProvider, query, entry.model, (pickedId) => {
        entry.model = pickedId;
        modelInput.value = pickedId;
        pickerDetails.open = false;
        updateChip();
        setInlineError('');
        refreshSuggestions(pickedId);
      });
    };
    refreshSuggestions(entry.model);

    modelInput.addEventListener('input', (ev) => {
      entry.model = ev.target.value;
      updateChip();
      setInlineError('');
      refreshSuggestions(ev.target.value);
    });

    const rowControls = el(
      'div',
      { class: 'model-row-controls' },
      el(
        'button',
        {
          type: 'button',
          class: 'icon-btn',
          title: `Mover ${rankLabel(index)} para cima`,
          'aria-label': `Mover ${rankLabel(index)} para cima`,
          disabled: index === 0 || draft.testing || draft.saving,
          dataset: { focusKey: `model-up-${role}-${index}` },
          onClick: () => {
            const copy = draft.entries[index];
            draft.entries[index] = draft.entries[index - 1];
            draft.entries[index - 1] = copy;
            actions.notifyUserAction();
          },
        },
        icon('up', 'icon icon-xs'),
      ),
      el(
        'button',
        {
          type: 'button',
          class: 'icon-btn',
          title: `Mover ${rankLabel(index)} para baixo`,
          'aria-label': `Mover ${rankLabel(index)} para baixo`,
          disabled: index === draft.entries.length - 1 || draft.testing || draft.saving,
          dataset: { focusKey: `model-down-${role}-${index}` },
          onClick: () => {
            const copy = draft.entries[index];
            draft.entries[index] = draft.entries[index + 1];
            draft.entries[index + 1] = copy;
            actions.notifyUserAction();
          },
        },
        icon('down', 'icon icon-xs'),
      ),
      el(
        'button',
        {
          type: 'button',
          class: 'icon-btn model-remove-btn',
          title: `Remover ${rankLabel(index)}`,
          'aria-label': `Remover ${rankLabel(index)}`,
          disabled: draft.entries.length <= 1 || draft.testing || draft.saving,
          dataset: { focusKey: `model-remove-${role}-${index}` },
          onClick: () => {
            draft.entries.splice(index, 1);
            draft.error = '';
            actions.notifyUserAction();
          },
        },
        icon('trash', 'icon icon-xs'),
      ),
    );

    const hint = entry.provider === 'kilo'
      ? el('p', {
          class: 'muted-text model-field-hint',
          text: `Donos permitidos no Kilo: ${kiloOwners.join(', ')}.`,
        })
      : entry.provider === 'zai'
        ? el('p', {
            class: 'muted-text model-field-hint',
            text: 'Modelos Z.AI devem começar com "glm-".',
          })
        : null;

    rowsWrap.appendChild(
      el(
        'div',
        { class: 'model-editor-row' },
        el(
          'div',
          { class: 'model-row-head' },
          el('span', { class: 'model-rank-label', text: rankLabel(index) }),
          chipSlot,
          rowControls,
        ),
        el(
          'div',
          { class: 'model-row-fields' },
          el(
            'div',
            { class: 'model-field' },
            el('label', { for: providerSelectId, text: 'Provedor' }),
            providerSelect,
          ),
          el(
            'div',
            { class: 'model-field model-field-grow' },
            el('label', { for: modelInputId, text: 'Modelo' }),
            modelInput,
          ),
        ),
        hint,
        pickerDetails,
      ),
    );
  });

  editor.appendChild(rowsWrap);
  editor.appendChild(errorBox);

  if (draft.testing) {
    editor.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-warn', role: 'status', 'aria-live': 'polite' },
        icon('clock', 'icon icon-xs'),
        el('span', {
          text: 'Testando modelos… pode levar até 2 minutos.',
        }),
      ),
    );
  }

  if (slotBusy) {
    editor.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-warn', role: 'status' },
        icon('alert', 'icon icon-xs'),
        el('span', {
          text: 'Há uma execução em andamento ocupando a única vaga. Você pode salvar agora, mas aguarde terminar para testar os modelos.',
        }),
      ),
    );
  }

  const cleanEntries = () =>
    draft.entries.map((e) => ({ provider: e.provider, model: String(e.model || '').trim() }));

  const onTest = async () => {
    const entries = cleanEntries();
    const validationError = validateDraftChain(roleCfg, entries, kiloOwners);
    if (validationError) {
      setInlineError(validationError);
      return;
    }
    draft.testing = true;
    draft.error = '';
    actions.notifyUserAction();
    try {
      const report = await actions.testRoleModels(role, entries);
      for (const item of report?.results || []) {
        draft.testResults.set(entryKey(item), item);
      }
      draft.testedAt = report?.tested_at || new Date().toISOString();
      if (report?.all_ok) {
        showToast(`Todos os modelos de ${roleCfg.label} responderam.`, 'good');
      } else {
        showToast(`Teste de ${roleCfg.label} concluído com alertas.`, 'warn');
      }
    } catch (err) {
      if (actions.handleAuthError(err)) return;
      draft.error = err instanceof ApiError ? err.message : 'Não foi possível testar os modelos agora.';
    } finally {
      draft.testing = false;
      actions.notifyUserAction();
    }
  };

  const onSave = async () => {
    const entries = cleanEntries();
    const validationError = validateDraftChain(roleCfg, entries, kiloOwners);
    if (validationError) {
      setInlineError(validationError);
      return;
    }
    const needsConfirm = entries.some((entry) => {
      const res = draft.testResults.get(entryKey(entry));
      return !res || res.status !== 'ok';
    });
    if (needsConfirm) {
      const ok = await confirmDialog({
        title: `Salvar modelos de ${roleCfg.label}`,
        body: buildSaveConfirmationBody(draft, roleCfg),
        confirmLabel: 'Salvar mesmo assim',
      });
      if (!ok) return;
    }
    draft.saving = true;
    draft.error = '';
    actions.notifyUserAction();
    try {
      await actions.saveRoleModels(role, entries, draft.version);
      drafts.delete(role);
      showToast(`Modelos de ${roleCfg.label} salvos para a próxima execução.`, 'good');
    } catch (err) {
      if (actions.handleAuthError(err)) return;
      draft.error = err instanceof ApiError ? err.message : 'Não foi possível salvar os modelos.';
      if (err instanceof ApiError && err.status === 409) {
        await actions.loadModels(true);
      }
    } finally {
      draft.saving = false;
      actions.notifyUserAction();
    }
  };

  const onReset = async () => {
    const ok = await confirmDialog({
      title: `Restaurar padrão de ${roleCfg.label}`,
      body: `Voltar ${roleCfg.label} para os modelos padrão da imagem a partir da próxima execução?`,
      confirmLabel: 'Restaurar padrão',
    });
    if (!ok) return;
    draft.saving = true;
    draft.error = '';
    actions.notifyUserAction();
    try {
      await actions.resetRoleModels(role, draft.version);
      drafts.delete(role);
      showToast(`Modelos padrão restaurados para ${roleCfg.label}.`, 'good');
    } catch (err) {
      if (actions.handleAuthError(err)) return;
      draft.error = err instanceof ApiError ? err.message : 'Não foi possível restaurar o padrão.';
      if (err instanceof ApiError && err.status === 409) {
        await actions.loadModels(true);
      }
    } finally {
      draft.saving = false;
      actions.notifyUserAction();
    }
  };

  editor.appendChild(
    el(
      'div',
      { class: 'model-editor-actions' },
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          disabled: draft.entries.length >= MAX_MODELS || draft.testing || draft.saving,
          dataset: { focusKey: `model-add-${role}` },
          onClick: () => {
            const firstAllowed = (roleCfg.allowed_providers || [])[0] || '';
            draft.entries.push({ provider: firstAllowed, model: '' });
            draft.error = '';
            actions.notifyUserAction();
          },
        },
        icon('plus', 'icon icon-xs'),
        'Adicionar reserva',
      ),
      el(
        'div',
        { class: 'model-editor-actions-right' },
        el(
          'button',
          {
            type: 'button',
            class: 'btn btn-secondary btn-sm',
            disabled: draft.testing || draft.saving || slotBusy,
            dataset: { focusKey: `model-test-${role}` },
            onClick: onTest,
          },
          icon('play', 'icon icon-xs'),
          draft.testing ? 'Testando (pode levar até 2 min)…' : 'Testar',
        ),
        el(
          'button',
          {
            type: 'button',
            class: 'btn btn-primary btn-sm',
            disabled: draft.testing || draft.saving,
            dataset: { focusKey: `model-save-${role}` },
            onClick: onSave,
          },
          icon('ok', 'icon icon-xs'),
          draft.saving ? 'Salvando…' : 'Salvar',
        ),
        el(
          'button',
          {
            type: 'button',
            class: 'btn btn-secondary btn-sm',
            disabled: draft.testing || draft.saving || !roleCfg.customized,
            dataset: { focusKey: `model-reset-${role}` },
            onClick: onReset,
          },
          icon('refresh', 'icon icon-xs'),
          'Restaurar padrão',
        ),
        el(
          'button',
          {
            type: 'button',
            class: 'btn btn-ghost btn-sm',
            disabled: draft.testing || draft.saving,
            dataset: { focusKey: `model-cancel-${role}` },
            onClick: () => {
              drafts.delete(role);
              actions.notifyUserAction();
            },
          },
          'Cancelar',
        ),
      ),
    ),
  );

  return editor;
}

function renderRoleModelsSection(roleCfg, modelsData, actions) {
  const role = roleCfg.role;
  const editing = drafts.has(role);
  const section = el('div', { class: 'model-section' });

  const allowedNames = joinPtBR((roleCfg.allowed_providers || []).map(providerDisplayName));
  const kiloOwners = modelsData?.kilo_allowed_owners || [];

  section.appendChild(
    el(
      'div',
      { class: 'model-section-head' },
      el(
        'div',
        { class: 'model-section-title-group' },
        el('h3', { class: 'model-section-title', text: 'Modelos configurados' }),
        el('span', {
          class: `badge ${roleCfg.customized ? 'badge-accent' : ''}`.trim(),
          text: roleCfg.customized ? 'Personalizado' : 'Padrão',
        }),
      ),
      !editing
        ? el(
            'div',
            { class: 'model-section-btns' },
            roleCfg.customized
              ? el(
                  'button',
                  {
                    type: 'button',
                    class: 'btn btn-ghost btn-sm',
                    dataset: { focusKey: `model-quick-reset-${role}` },
                    onClick: async () => {
                      const ok = await confirmDialog({
                        title: `Restaurar padrão de ${roleCfg.label}`,
                        body: `Voltar ${roleCfg.label} para os modelos padrão da imagem a partir da próxima execução?`,
                        confirmLabel: 'Restaurar padrão',
                      });
                      if (!ok) return;
                      try {
                        await actions.resetRoleModels(role, roleCfg.version);
                        showToast(`Modelos padrão restaurados para ${roleCfg.label}.`, 'good');
                      } catch (err) {
                        if (actions.handleAuthError(err)) return;
                        showToast(err instanceof ApiError ? err.message : 'Não foi possível restaurar o padrão.', 'error');
                        if (err instanceof ApiError && err.status === 409) {
                          await actions.loadModels(true);
                        }
                      }
                    },
                  },
                  icon('refresh', 'icon icon-xs'),
                  'Restaurar padrão',
                )
              : null,
            el(
              'button',
              {
                type: 'button',
                class: 'btn btn-secondary btn-sm',
                dataset: { focusKey: `model-edit-${role}` },
                onClick: () => {
                  startDraft(roleCfg);
                  actions.notifyUserAction();
                },
              },
              icon('edit', 'icon icon-xs'),
              'Editar',
            ),
          )
        : null,
    ),
  );

  if (roleCfg.changed_at && roleCfg.customized) {
    section.appendChild(
      el('p', {
        class: 'muted-text model-meta-line',
        text: `Alterado em ${formatDateTime(roleCfg.changed_at)} (${formatRelative(roleCfg.changed_at)})`,
      }),
    );
  }

  section.appendChild(
    el('p', {
      class: 'muted-text model-meta-line',
      text: 'Alterações valem a partir da próxima execução. Execuções em andamento mantêm os modelos com que começaram.',
    }),
  );

  if (roleCfg.active_run) {
    section.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-warn', role: 'status' },
        icon('clock', 'icon icon-xs'),
        el('span', {
          text: 'Execução em andamento agora: ela continuará usando os modelos com que começou.',
        }),
      ),
    );
  }

  if (editing) {
    section.appendChild(renderModelEditor(roleCfg, modelsData, actions));
    return section;
  }

  const list = el('ol', { class: 'model-chain-list', 'aria-label': `Ordem de modelos de ${roleCfg.label}` });
  (roleCfg.current || []).forEach((entry, index) => {
    list.appendChild(
      el(
        'li',
        { class: 'model-chain-item' },
        el('span', { class: 'model-rank-pill', text: rankLabel(index) }),
        el('span', { class: 'model-provider-tag', text: providerDisplayName(entry.provider) }),
        el('code', { class: 'model-id-code', text: entry.model }),
      ),
    );
  });
  section.appendChild(list);

  const policyText = role === 'reviewer'
    ? `Provedores permitidos: ${allowedNames} (mantém o Reviewer independente do Lead e do Engineer). Donos permitidos no Kilo: ${kiloOwners.join(', ')}.`
    : `Provedores permitidos: ${allowedNames}.`;
  section.appendChild(el('p', { class: 'muted-text model-policy-note', text: policyText }));

  return section;
}

export function renderAgentsView(state, actions) {
  // With the agent runtime the screen is another one. Waiting for the answer avoids showing one and then the other.
  if (state.clis.data?.enabled) return renderRolesView(state, actions);

  const wrap = el('div', { class: 'view-stack' });
  if (!state.clis.data && state.clis.loading) {
    wrap.appendChild(loadingCard('Carregando status dos agentes…'));
    return wrap;
  }
  if (!state.clis.data && state.clis.error) {
    wrap.appendChild(errorCard(state.clis.error, () => actions.loadCLIs()));
  }

  wrap.appendChild(
    el(
      'div',
      { class: 'section-head' },
      el('h1', { class: 'section-title', text: 'Agentes da Factory' }),
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          dataset: { focusKey: 'agents-refresh' },
          onClick: () => {
            actions.loadAgents();
            actions.loadModels();
          },
        },
        icon('refresh', 'icon icon-xs'),
        'Atualizar',
      ),
    ),
  );

  if (state.agents.loading && !state.agents.data) {
    wrap.appendChild(loadingCard('Carregando status dos agentes…'));
    return wrap;
  }

  if (state.agents.error) {
    wrap.appendChild(errorCard(state.agents.error, () => actions.loadAgents()));
    if (!state.agents.data || (state.agents.data.agents || []).length === 0) {
      return wrap;
    }
  }

  const modelsData = state.models?.data || null;
  if (modelsData?.warning) {
    wrap.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-warn', role: 'alert' },
        icon('alert', 'icon icon-sm'),
        el('span', { text: modelsData.warning }),
      ),
    );
  }
  if (state.models?.error && !modelsData) {
    wrap.appendChild(errorCard(state.models.error, () => actions.loadModels()));
  }

  const catalogStrip = renderCatalogStrip(modelsData, Boolean(state.models?.refreshing), actions);
  if (catalogStrip) {
    wrap.appendChild(catalogStrip);
  }

  const agents = state.agents.data?.agents || [];
  if (agents.length === 0) {
    wrap.appendChild(emptyCard('Nenhum agente reportado', 'Os agentes conectados ao despachante aparecerão aqui.'));
    return wrap;
  }

  const rolesById = new Map((modelsData?.roles || []).map((r) => [r.role, r]));
  const grid = el('div', { class: 'agents-stack' });
  for (const ag of agents) {
    const tone =
      ag.state === 'running' ? 'badge-good' : ag.state === 'unavailable' ? 'badge-crit' : '';
    const dotClass =
      ag.state === 'running' ? 'status-dot-live' : ag.state === 'unavailable' ? 'status-dot-crit' : 'status-dot-idle';

    let itemNode;
    if (ag.item && ag.item.repo && ag.item.number != null) {
      itemNode = el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm btn-wrap',
          onClick: () => actions.openItem(ag.item.repo, ag.item.number),
        },
        `${ag.item.repo} #${ag.item.number}${ag.item.title ? ` — ${ag.item.title}` : ''}`,
      );
    } else {
      itemNode = el('span', { class: 'muted-text', text: NO_DATA });
    }

    const card = el(
      'article',
      { class: 'card agent-card', dataset: { role: ag.role } },
      el(
        'div',
        { class: 'agent-head' },
        el(
          'div',
          { class: 'agent-title-group' },
          el('div', { class: 'agent-avatar' }, icon('bot', 'icon')),
          el(
            'div',
            null,
            el('h2', { class: 'owner-card-title', text: roleLabel(ag.role) }),
            el('p', { class: 'muted-text', text: `Desde: ${formatDateTime(ag.since)} (${formatRelative(ag.since)})` }),
          ),
        ),
        el(
          'span',
          { class: `badge ${tone}` },
          el('span', { class: `status-dot ${dotClass}` }),
          AGENT_STATE_LABELS[ag.state] || NO_DATA,
        ),
      ),
      el(
        'div',
        { class: 'kv-row' },
        el('span', { text: `Provedor em uso: ${formatNullable(ag.provider, providerDisplayName)}` }),
        el('span', { text: `Modelo em uso: ${formatNullable(ag.model)}` }),
      ),
      el(
        'div',
        { class: 'form-field' },
        el('span', { class: 'muted-text', text: 'Item atual' }),
        itemNode,
      ),
    );

    const roleCfg = rolesById.get(ag.role);
    if (roleCfg) {
      card.appendChild(renderRoleModelsSection(roleCfg, modelsData, actions));
    }

    grid.appendChild(card);
  }

  wrap.appendChild(grid);
  return wrap;
}
