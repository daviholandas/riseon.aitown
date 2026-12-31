// Repository preparation wizard rendered inside the Projetos screen (issue #120).
// Strict CSP compliant: DOM APIs only, no innerHTML, no inline styles.

import { ApiError } from '../api.js';
import { safeHttpsUrl } from '../format.js';
import { icon } from '../icons.js';
import { confirmDialog, el, errorCard, externalLink, loadingCard, showToast } from '../ui.js';

const PREPARE_STEPS = [
  { key: 'diagnose', num: 1, label: 'Diagnóstico' },
  { key: 'choices', num: 2, label: 'Escolhas' },
  { key: 'pr', num: 3, label: 'Pull request' },
  { key: 'connect', num: 4, label: 'Conexão' },
  { key: 'done', num: 5, label: 'Conectado' },
];

const KIND_OPTIONS = [
  'service',
  'web',
  'worker',
  'cli',
  'library',
  'mobile',
  'desktop',
  'static',
];

const DELIVERY_OPTIONS = [
  { value: 'compose', label: 'compose (imagens Docker / GHCR)' },
  { value: 'release', label: 'release (GitHub Release em tags v*)' },
  { value: 'package', label: 'package (artefato de pacote)' },
  { value: 'none', label: 'none (somente verificação e segurança)' },
];

const RESOLUTION_LABELS = {
  merge: 'Mesclar',
  overwrite: 'Sobrescrever',
  keep: 'Manter atual',
};

const FILE_ACTION_META = {
  create: { label: 'Criar', tone: 'badge-good' },
  merge: { label: 'Mesclar', tone: 'badge-info' },
  overwrite: { label: 'Sobrescrever', tone: 'badge-warn' },
  keep: { label: 'Manter atual', tone: 'badge' },
  unchanged: { label: 'Sem mudanças', tone: 'badge' },
  conflict: { label: 'Conflito', tone: 'badge-crit' },
};

// Module-local form draft survives refreshes.
const pui = {
  activeRepo: '',
  busy: false,
  error: '',
  draftRepo: '',
  draftStateKey: '',
  draft: null,
  creatingLabels: false,
};

function safeGitHubUrl(raw) {
  const safe = safeHttpsUrl(raw);
  if (!safe) return null;
  try {
    const u = new URL(safe);
    if (u.hostname.toLowerCase() !== 'github.com') return null;
    return u.toString();
  } catch {
    return null;
  }
}

function stepIndexFor(prep) {
  if (!prep) return 0;
  switch (prep.state) {
    case 'diagnosing':
      return 0;
    case 'choices':
      return 1;
    case 'pr_open':
      return 2;
    case 'merged':
      return 3;
    case 'connected':
      return 4;
    case 'failed':
      if (prep.error_kind === 'workflows_permission' || prep.error_kind === 'branch_conflict') {
        return prep.failed_state === 'pr_open' ? 2 : 1;
      }
      return 0;
    default:
      return 0;
  }
}

function isOpenState(st) {
  return st === 'diagnosing' || st === 'choices' || st === 'pr_open' || st === 'merged';
}

function prepStateBadge(st) {
  switch (st) {
    case 'diagnosing':
      return el('span', { class: 'badge badge-info' }, icon('clock', 'icon icon-xs'), el('span', { text: 'Diagnosticando' }));
    case 'choices':
      return el('span', { class: 'badge badge-warn' }, icon('info', 'icon icon-xs'), el('span', { text: 'Aguardando escolhas' }));
    case 'pr_open':
      return el('span', { class: 'badge badge-info' }, icon('pr', 'icon icon-xs'), el('span', { text: 'PR aberto' }));
    case 'merged':
      return el('span', { class: 'badge badge-warn' }, icon('ok', 'icon icon-xs'), el('span', { text: 'PR mesclado' }));
    case 'connected':
      return el('span', { class: 'badge badge-good' }, icon('ok', 'icon icon-xs'), el('span', { text: 'Conectado' }));
    case 'failed':
      return el('span', { class: 'badge badge-crit' }, icon('alert', 'icon icon-xs'), el('span', { text: 'Falhou' }));
    case 'cancelled':
      return el('span', { class: 'badge', text: 'Cancelado' });
    default:
      return el('span', { class: 'badge', text: st || 'Desconhecido' });
  }
}

function ensureDraft(prep) {
  const key = `${prep.id}:${prep.updated_at || ''}:${prep.preview?.diff_hash || ''}`;
  if (pui.draftRepo === prep.repo && pui.draft && pui.draftStateKey === key) {
    return pui.draft;
  }
  const src = prep.choices || {};
  const imgs = Array.isArray(src.images) ? src.images.map((i) => ({ ...i })) : [];
  const draft = {
    kind: src.kind || 'service',
    delivery: src.delivery || 'none',
    commands: {
      restore: src.commands?.restore || '',
      build: src.commands?.build || '',
      lint: src.commands?.lint || '',
      test: src.commands?.test || '',
      integration: src.commands?.integration || '',
      bundle: src.commands?.bundle || '',
    },
    sensitiveText: Array.isArray(src.sensitive_paths) ? src.sensitive_paths.join('\n') : 'mise.toml',
    imagesText: imgs.map((i) => `${i.name}|${i.dockerfile}|${i.context}`).join('\n'),
    codeowner: src.codeowner || (prep.owner_handle ? `@${prep.owner_handle}` : ''),
    factoryCIRepo: src.factory_ci_repo || prep.factory_ci_repo || '',
    factoryCISHA: src.factory_ci_sha || prep.factory_ci_sha || '',
    conflictResolutions: { ...(src.conflict_resolutions || {}) },
  };
  pui.draftRepo = prep.repo;
  pui.draftStateKey = key;
  pui.draft = draft;
  return draft;
}

function buildChoicesPayload(draft) {
  const sensitive_paths = draft.sensitiveText
    .split('\n')
    .map((s) => s.trim())
    .filter(Boolean);
  const images = [];
  if (draft.delivery === 'compose' && draft.imagesText.trim()) {
    for (const line of draft.imagesText.split('\n')) {
      const trimmed = line.trim();
      if (!trimmed) continue;
      const parts = trimmed.split('|').map((p) => p.trim());
      if (parts.length === 3) {
        images.push({ name: parts[0], dockerfile: parts[1], context: parts[2] });
      } else {
        images.push({ name: parts[0] || '', dockerfile: parts[1] || '', context: parts[2] || '.' });
      }
    }
  }
  return {
    kind: draft.kind,
    delivery: draft.delivery,
    commands: { ...draft.commands },
    images,
    sensitive_paths,
    codeowner: draft.codeowner.trim(),
    factory_ci_repo: draft.factoryCIRepo.trim(),
    factory_ci_sha: draft.factoryCISHA.trim(),
    conflict_resolutions: { ...draft.conflictResolutions },
  };
}

export function openPrepareRepo(repo) {
  pui.activeRepo = repo;
  pui.error = '';
  if (pui.draftRepo !== repo) {
    pui.draft = null;
    pui.draftStateKey = '';
  }
}

export function getActivePrepareRepo() {
  return pui.activeRepo;
}

export function closePrepareRepo() {
  pui.activeRepo = '';
  pui.error = '';
}

function findPrep(state, repo) {
  const list = state.preparations?.data?.preparations || [];
  return list.find((p) => p.repo === repo) || null;
}

export function renderActivePreparationsList(state, actions) {
  const list = (state.preparations?.data?.preparations || []).filter((p) => isOpenState(p.state) || p.state === 'failed');
  if (list.length === 0) return null;

  const section = el('section', { class: 'prepare-list-section', 'aria-labelledby': 'active-preparations-heading' });
  section.appendChild(
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'active-preparations-heading', class: 'section-title', text: 'Preparações em andamento' }),
      el('span', { class: 'muted-text', text: `${state.preparations?.data?.open_count || 0}/${state.preparations?.data?.open_limit || 8}` }),
    ),
  );

  const ul = el('ul', { class: 'available-repo-list' });
  for (const p of list) {
    const selected = pui.activeRepo === p.repo;
    ul.appendChild(
      el(
        'li',
        { class: `available-repo-row ${selected ? 'available-repo-selected' : ''}`.trim() },
        el(
          'div',
          { class: 'available-repo-main' },
          el(
            'div',
            { class: 'available-repo-title-line' },
            el('span', { class: 'available-repo-name', text: p.repo }),
            prepStateBadge(p.state),
          ),
          p.default_branch
            ? el('p', { class: 'muted-text available-repo-branch', text: `Branch padrão: ${p.default_branch}` })
            : null,
        ),
        el(
          'button',
          {
            type: 'button',
            class: selected ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm',
            dataset: { focusKey: `prep-open-${p.repo}` },
            onClick: () => {
              openPrepareRepo(p.repo);
              actions.notifyUserAction();
            },
          },
          selected ? 'Aberto' : 'Continuar',
        ),
      ),
    );
  }
  section.appendChild(ul);
  return section;
}

function renderStepper(prep) {
  const curIdx = stepIndexFor(prep);
  const failed = prep.state === 'failed';
  const ol = el('ol', { class: 'prepare-stepper', 'aria-label': 'Etapas de preparação' });
  for (let i = 0; i < PREPARE_STEPS.length; i++) {
    const step = PREPARE_STEPS[i];
    let cls = 'prepare-step';
    if (i < curIdx) cls += ' prepare-step-done';
    else if (i === curIdx) cls += failed ? ' prepare-step-error' : ' prepare-step-current';
    ol.appendChild(
      el(
        'li',
        { class: cls, 'aria-current': i === curIdx ? 'step' : null },
        el('span', { class: 'prepare-step-num', text: String(step.num) }),
        el('span', { class: 'prepare-step-label', text: step.label }),
      ),
    );
  }
  return ol;
}

function renderDiagnosisStep(prep, actions) {
  const box = el('div', { class: 'prepare-step-body' });
  if (prep.state === 'diagnosing') {
    box.appendChild(loadingCard(`Analisando ${prep.repo} em modo somente leitura…`));
    box.appendChild(
      el('p', {
        class: 'muted-text',
        text: 'O Lead lê a branch padrão sem alterar nada e identifica stack, comandos, Dockerfiles, áreas sensíveis e pendências.',
      }),
    );
    box.appendChild(
      el(
        'div',
        { class: 'prepare-actions' },
        el(
          'button',
          {
            type: 'button',
            class: 'btn btn-secondary btn-sm',
            disabled: pui.busy,
            dataset: { focusKey: 'prep-refresh-diag' },
            onClick: async () => {
              pui.busy = true;
              actions.notifyUserAction();
              try {
                await actions.loadPreparations(true);
              } finally {
                pui.busy = false;
                actions.notifyUserAction();
              }
            },
          },
          icon('refresh', 'icon icon-xs'),
          'Atualizar status',
        ),
        el(
          'button',
          {
            type: 'button',
            class: 'btn btn-danger btn-sm',
            disabled: pui.busy,
            dataset: { focusKey: 'prep-cancel' },
            onClick: () => runCancel(prep.repo, actions),
          },
          'Cancelar preparação',
        ),
      ),
    );
    return box;
  }

  // Failed diagnosis / unsupported / missing toolchain
  const isUnsupported = prep.error_kind === 'unsupported';
  const isMissingTC = prep.error_kind === 'missing_toolchain';
  const title = isUnsupported
    ? 'Stack ainda não suportada'
    : isMissingTC
      ? 'Faltam toolchains no inventário do sandbox'
      : 'Diagnóstico falhou';

  box.appendChild(
    el(
      'div',
      { class: 'alert-banner alert-banner-crit', role: 'alert' },
      el('div', { class: 'alert-banner-main' }, icon('alert', 'icon icon-sm'), el('strong', { text: title })),
      prep.error ? el('p', { class: 'prepare-banner-text', text: prep.error }) : null,
    ),
  );

  if (Array.isArray(prep.error_actions) && prep.error_actions.length > 0) {
    box.appendChild(el('h4', { class: 'prepare-subtitle', text: 'O que fazer para liberar' }));
    box.appendChild(
      el(
        'ul',
        { class: 'prepare-bullet-list' },
        ...prep.error_actions.map((a) => el('li', { text: a })),
      ),
    );
  }

  if (Array.isArray(prep.missing_toolchains) && prep.missing_toolchains.length > 0) {
    box.appendChild(el('h4', { class: 'prepare-subtitle', text: 'Ferramentas ausentes no inventário' }));
    box.appendChild(
      el(
        'ul',
        { class: 'readiness-items' },
        ...prep.missing_toolchains.map((mt) =>
          el('li', { text: `${mt.name} ${mt.requested_version}${mt.suggested_override ? ` → bright_sandbox_tools: { ${mt.suggested_override} }` : ''}` }),
        ),
      ),
    );
  }

  box.appendChild(
    el(
      'div',
      { class: 'prepare-actions' },
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          disabled: pui.busy,
          dataset: { focusKey: 'prep-retry' },
          onClick: async () => {
            pui.busy = true;
            pui.error = '';
            actions.notifyUserAction();
            try {
              await actions.retryPreparation(prep.repo);
              showToast('Diagnóstico reiniciado.', 'good');
            } catch (err) {
              if (actions.handleAuthError(err)) return;
              pui.error = err instanceof ApiError ? err.message : 'Falha ao reiniciar diagnóstico.';
            } finally {
              pui.busy = false;
              actions.notifyUserAction();
            }
          },
        },
        icon('refresh', 'icon icon-xs'),
        'Tentar novamente',
      ),
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          disabled: pui.busy,
          dataset: { focusKey: 'prep-dismiss' },
          onClick: () => {
            closePrepareRepo();
            actions.notifyUserAction();
          },
        },
        'Fechar',
      ),
    ),
  );
  return box;
}

function labeledInput(id, label, value, placeholder, onInput, extraClass = '') {
  return el(
    'label',
    { class: `project-option-field ${extraClass}`.trim(), for: id },
    el('span', { class: 'muted-text', text: label }),
    el('input', {
      id,
      type: 'text',
      class: 'input',
      value,
      placeholder,
      disabled: pui.busy,
      onInput: (ev) => onInput(ev.target.value),
    }),
  );
}

function renderChoicesStep(prep, actions) {
  const box = el('div', { class: 'prepare-step-body' });
  const diag = prep.diagnosis;
  const draft = ensureDraft(prep);

  if (prep.state === 'failed' && prep.error_kind === 'workflows_permission') {
    const safeInstall = safeGitHubUrl(prep.install_url);
    box.appendChild(
      el(
        'div',
        { class: 'alert-banner alert-banner-crit', role: 'alert' },
        el('div', { class: 'alert-banner-main' }, icon('alert', 'icon icon-sm'), el('strong', { text: 'Permissão Workflows ausente' })),
        el('p', { class: 'prepare-banner-text', text: prep.error }),
      ),
    );
    if (Array.isArray(prep.error_actions) && prep.error_actions.length > 0) {
      box.appendChild(
        el(
          'ol',
          { class: 'prepare-ordered-list' },
          ...prep.error_actions.map((step) => el('li', { text: step })),
        ),
      );
    }
    if (safeInstall) {
      box.appendChild(externalLink(safeInstall, 'Abrir configurações do GitHub App', 'btn btn-secondary btn-sm'));
    }
  } else if (prep.state === 'failed' && prep.error_kind === 'branch_conflict') {
    box.appendChild(
      el(
        'div',
        { class: 'alert-banner alert-banner-crit', role: 'alert' },
        el('div', { class: 'alert-banner-main' }, icon('alert', 'icon icon-sm'), el('strong', { text: 'Conflito na branch de adoção' })),
        el('p', { class: 'prepare-banner-text', text: prep.error }),
      ),
    );
  }

  if (diag) {
    const diagCard = el('div', { class: 'prepare-summary-box' });
    diagCard.appendChild(el('strong', { text: 'Resumo do diagnóstico' }));
    diagCard.appendChild(el('p', { text: diag.summary }));
    const meta = [];
    if (Array.isArray(diag.languages) && diag.languages.length > 0) meta.push(`Linguagens: ${diag.languages.join(', ')}`);
    if (diag.tests_need_docker) meta.push('Testes exigem Docker (use verify:integration)');
    if (meta.length > 0) {
      diagCard.appendChild(el('p', { class: 'muted-text', text: meta.join(' · ') }));
    }
    if (Array.isArray(diag.risks) && diag.risks.length > 0) {
      diagCard.appendChild(el('span', { class: 'prepare-subtitle', text: 'Riscos identificados' }));
      diagCard.appendChild(el('ul', { class: 'prepare-bullet-list' }, ...diag.risks.map((r) => el('li', { text: r }))));
    }
    box.appendChild(diagCard);
  }

  box.appendChild(
    el(
      'div',
      { class: 'inline-note inline-note-warn' },
      icon('alert', 'icon icon-xs'),
      el('span', { text: 'Atenção: os comandos confirmados serão executados no sandbox (sem Docker) e no CI.' }),
    ),
  );

  // Kind & Delivery selectors
  const kindSelect = el(
    'select',
    {
      id: 'prepare-kind',
      class: 'input',
      disabled: pui.busy,
      onChange: (ev) => { draft.kind = ev.target.value; },
    },
    ...KIND_OPTIONS.map((k) => el('option', { value: k, text: k, selected: draft.kind === k })),
  );

  const deliverySelect = el(
    'select',
    {
      id: 'prepare-delivery',
      class: 'input',
      disabled: pui.busy,
      onChange: (ev) => {
        draft.delivery = ev.target.value;
        actions.notifyUserAction();
      },
    },
    ...DELIVERY_OPTIONS.map((d) => el('option', { value: d.value, text: d.label, selected: draft.delivery === d.value })),
  );

  box.appendChild(
    el(
      'div',
      { class: 'project-options-grid' },
      el('label', { class: 'project-option-field', for: 'prepare-kind' }, el('span', { class: 'muted-text', text: 'Tipo (kind)' }), kindSelect),
      el('label', { class: 'project-option-field', for: 'prepare-delivery' }, el('span', { class: 'muted-text', text: 'Entrega (delivery)' }), deliverySelect),
      labeledInput('prepare-codeowner', 'CODEOWNERS (@usuario ou @org/equipe)', draft.codeowner, '@owner', (v) => { draft.codeowner = v; }),
      labeledInput('prepare-ci-repo', 'Repositório central Factory CI', draft.factoryCIRepo, 'octo-org/factory-ci', (v) => { draft.factoryCIRepo = v; }),
      labeledInput('prepare-ci-sha', 'SHA do workflow central (40 hex)', draft.factoryCISHA, '0123abcd...', (v) => { draft.factoryCISHA = v; }),
    ),
  );

  box.appendChild(el('h4', { class: 'prepare-subtitle', text: 'Comandos (uma linha cada)' }));
  box.appendChild(
    el(
      'div',
      { class: 'project-options-grid' },
      labeledInput('prepare-cmd-restore', 'Restore', draft.commands.restore, 'npm ci', (v) => { draft.commands.restore = v; }),
      labeledInput('prepare-cmd-build', 'Build', draft.commands.build, 'go build ./...', (v) => { draft.commands.build = v; }),
      labeledInput('prepare-cmd-lint', 'Lint', draft.commands.lint, 'go vet ./...', (v) => { draft.commands.lint = v; }),
      labeledInput('prepare-cmd-test', 'Test', draft.commands.test, 'go test ./...', (v) => { draft.commands.test = v; }),
      labeledInput('prepare-cmd-integration', 'Integração (Docker / CI)', draft.commands.integration, 'bash integration.sh', (v) => { draft.commands.integration = v; }),
      labeledInput('prepare-cmd-bundle', 'Bundle (release/package)', draft.commands.bundle, 'cargo build --release', (v) => { draft.commands.bundle = v; }),
    ),
  );

  if (draft.delivery === 'compose') {
    const imgArea = el('textarea', {
      id: 'prepare-images',
      class: 'input prepare-textarea',
      rows: 3,
      disabled: pui.busy,
      placeholder: 'api|services/api/Dockerfile|services/api',
      onInput: (ev) => { draft.imagesText = ev.target.value; },
    });
    imgArea.value = draft.imagesText;
    box.appendChild(
      el(
        'label',
        { class: 'project-option-field', for: 'prepare-images' },
        el('span', { class: 'muted-text', text: 'Imagens Compose (opcional, uma por linha: nome|Dockerfile|contexto)' }),
        imgArea,
      ),
    );
  }

  const sensHints = Array.isArray(diag?.sensitive_paths) ? diag.sensitive_paths : [];
  const sensArea = el('textarea', {
    id: 'prepare-sensitive',
    class: 'input prepare-textarea',
    rows: 4,
    disabled: pui.busy,
    onInput: (ev) => { draft.sensitiveText = ev.target.value; },
  });
  sensArea.value = draft.sensitiveText;
  box.appendChild(
    el(
      'label',
      { class: 'project-option-field', for: 'prepare-sensitive' },
      el('span', { class: 'muted-text', text: 'Caminhos sensíveis (um caminho relativo por linha)' }),
      sensArea,
    ),
  );
  if (sensHints.length > 0) {
    box.appendChild(
      el(
        'ul',
        { class: 'prepare-hint-list' },
        ...sensHints.map((s) => el('li', { text: `${s.path} — ${s.reason}` })),
      ),
    );
  }

  const previewBtn = el(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary',
      disabled: pui.busy,
      dataset: { focusKey: 'prep-preview' },
      onClick: async () => {
        pui.busy = true;
        pui.error = '';
        actions.notifyUserAction();
        try {
          await actions.previewPreparation(prep.repo, buildChoicesPayload(draft));
          showToast('Prévia e diff atualizados.', 'good');
        } catch (err) {
          if (actions.handleAuthError(err)) return;
          pui.error = err instanceof ApiError ? err.message : 'Erro ao gerar prévia.';
        } finally {
          pui.busy = false;
          actions.notifyUserAction();
        }
      },
    },
    icon('refresh', 'icon icon-xs'),
    pui.busy ? 'Gerando prévia…' : 'Gerar prévia e diff',
  );

  // Preview diff section
  const preview = prep.preview;
  if (preview) {
    box.appendChild(el('h4', { class: 'prepare-subtitle', text: 'Prévia do commit de adoção' }));
    if (!preview.self_check_ok && Array.isArray(preview.self_check_errors) && preview.self_check_errors.length > 0) {
      box.appendChild(
        el(
          'div',
          { class: 'alert-banner alert-banner-crit', role: 'alert' },
          el('strong', { text: 'Pendências nos arquivos gerados' }),
          el('ul', { class: 'prepare-bullet-list' }, ...preview.self_check_errors.map((e) => el('li', { text: e }))),
        ),
      );
    }
    const filesWrap = el('div', { class: 'prepare-files' });
    for (const f of preview.files || []) {
      const meta = FILE_ACTION_META[f.action] || { label: f.action, tone: 'badge' };
      const fileCard = el('div', { class: `prepare-file-card ${f.needs_choice ? 'prepare-file-conflict' : ''}`.trim() });
      fileCard.appendChild(
        el(
          'div',
          { class: 'prepare-file-head' },
          el('code', { class: 'prepare-file-path', text: f.path }),
          el('span', { class: `badge ${meta.tone}`, text: meta.label }),
        ),
      );
      if (f.conflict_reason) {
        fileCard.appendChild(el('p', { class: 'muted-text prepare-conflict-reason', text: f.conflict_reason }));
      }
      if (f.needs_choice && Array.isArray(f.allowed_resolutions) && f.allowed_resolutions.length > 0) {
        const resGroup = el('div', { class: 'prepare-res-group' });
        for (const opt of f.allowed_resolutions) {
          const active = (draft.conflictResolutions[f.path] || '') === opt;
          resGroup.appendChild(
            el(
              'button',
              {
                type: 'button',
                class: active ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm',
                disabled: pui.busy,
                dataset: { focusKey: `prep-res-${f.path}-${opt}` },
                onClick: async () => {
                  draft.conflictResolutions[f.path] = opt;
                  pui.busy = true;
                  pui.error = '';
                  actions.notifyUserAction();
                  try {
                    await actions.previewPreparation(prep.repo, buildChoicesPayload(draft));
                  } catch (err) {
                    if (actions.handleAuthError(err)) return;
                    pui.error = err instanceof ApiError ? err.message : 'Erro ao aplicar escolha.';
                  } finally {
                    pui.busy = false;
                    actions.notifyUserAction();
                  }
                },
              },
              RESOLUTION_LABELS[opt] || opt,
            ),
          );
        }
        fileCard.appendChild(resGroup);
      }
      if (f.diff) {
        fileCard.appendChild(el('pre', { class: 'prepare-diff-pre', text: f.diff }));
      }
      filesWrap.appendChild(fileCard);
    }
    box.appendChild(filesWrap);
  }

  const canOpenPR = Boolean(preview && preview.self_check_ok && !preview.has_conflicts && preview.diff_hash);
  const actionsRow = el(
    'div',
    { class: 'prepare-actions' },
    previewBtn,
    el(
      'button',
      {
        type: 'button',
        class: 'btn btn-primary',
        disabled: !canOpenPR || pui.busy,
        dataset: { focusKey: 'prep-open-pr' },
        onClick: async () => {
          const ok = await confirmDialog({
            title: `Abrir PR de adoção em ${prep.repo}`,
            body: `Um único commit será enviado para a branch factory/prepare e um pull request será aberto contra ${prep.default_branch}. Nada entra na branch padrão sem o seu merge.`,
            confirmLabel: 'Confirmar e abrir PR',
          });
          if (!ok) return;
          pui.busy = true;
          pui.error = '';
          actions.notifyUserAction();
          try {
            await actions.openPreparationPR(prep.repo, preview.diff_hash);
            showToast('Pull request de adoção aberto.', 'good');
          } catch (err) {
            if (actions.handleAuthError(err)) return;
            pui.error = err instanceof ApiError ? err.message : 'Não foi possível abrir o PR.';
          } finally {
            pui.busy = false;
            actions.notifyUserAction();
          }
        },
      },
      icon('pr', 'icon icon-xs'),
      'Confirmar e abrir PR',
    ),
    el(
      'button',
      {
        type: 'button',
        class: 'btn btn-danger btn-sm',
        disabled: pui.busy,
        dataset: { focusKey: 'prep-cancel' },
        onClick: () => runCancel(prep.repo, actions),
      },
      'Cancelar',
    ),
  );
  box.appendChild(actionsRow);
  return box;
}

function renderPROpenStep(prep, actions) {
  const box = el('div', { class: 'prepare-step-body' });
  const prUrl = safeGitHubUrl(prep.pr?.url);
  box.appendChild(
    el(
      'div',
      { class: 'alert-banner project-summary-ready', role: 'status' },
      el('div', { class: 'alert-banner-main' }, icon('pr', 'icon icon-sm'), el('strong', { text: `Pull request #${prep.pr?.number || '?'} aberto` })),
      el('p', {
        class: 'prepare-banner-text',
        text: `Revise e faça o merge na branch padrão (${prep.default_branch}). Nada entra na branch padrão sem a sua aprovação.`,
      }),
    ),
  );
  if (prUrl) {
    box.appendChild(externalLink(prUrl, `Abrir PR #${prep.pr?.number} no GitHub`, 'btn btn-primary btn-sm'));
  }
  box.appendChild(
    el(
      'div',
      { class: 'prepare-actions' },
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary',
          disabled: pui.busy,
          dataset: { focusKey: 'prep-check-merge' },
          onClick: async () => {
            pui.busy = true;
            pui.error = '';
            actions.notifyUserAction();
            try {
              const updated = await actions.refreshPreparation(prep.repo);
              if (updated?.state === 'merged') {
                showToast('Merge detectado! Confira as regras e conecte o projeto.', 'good');
              } else {
                showToast('O PR ainda está aberto.', 'info');
              }
            } catch (err) {
              if (actions.handleAuthError(err)) return;
              pui.error = err instanceof ApiError ? err.message : 'Falha ao verificar PR.';
            } finally {
              pui.busy = false;
              actions.notifyUserAction();
            }
          },
        },
        icon('refresh', 'icon icon-xs'),
        'Verificar merge',
      ),
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-danger btn-sm',
          disabled: pui.busy,
          dataset: { focusKey: 'prep-cancel' },
          onClick: () => runCancel(prep.repo, actions),
        },
        'Cancelar',
      ),
    ),
  );
  return box;
}

function renderMergedStep(prep, actions) {
  const box = el('div', { class: 'prepare-step-body' });
  box.appendChild(
    el(
      'div',
      { class: 'alert-banner project-summary-ready', role: 'status' },
      el('div', { class: 'alert-banner-main' }, icon('ok', 'icon icon-sm'), el('strong', { text: 'PR mesclado na branch padrão' })),
      el('p', {
        class: 'prepare-banner-text',
        text: 'Conclua as regras de branch no GitHub, crie as labels faltantes e conecte o projeto ao quadro.',
      }),
    ),
  );

  if (Array.isArray(prep.branch_rules_steps) && prep.branch_rules_steps.length > 0) {
    box.appendChild(el('h4', { class: 'prepare-subtitle', text: 'Regras da branch (passos no GitHub)' }));
    box.appendChild(
      el(
        'ol',
        { class: 'prepare-ordered-list' },
        ...prep.branch_rules_steps.map((s) => el('li', { text: s })),
      ),
    );
  }

  let missingLabels = [];
  const report = prep.readiness;
  if (report && Array.isArray(report.checks)) {
    const ul = el('ul', { class: 'readiness-list', 'aria-label': 'Verificações pós-merge' });
    for (const check of report.checks) {
      if (check.id === 'labels' && check.status === 'missing' && Array.isArray(check.items)) {
        missingLabels = check.items.slice();
      }
      const badgeTone = check.status === 'ok' ? 'badge-good' : check.status === 'unverified' ? 'badge-warn' : check.blocking ? 'badge-crit' : 'badge-warn';
      const badgeText = check.status === 'ok' ? 'OK' : check.status === 'unverified' ? 'Não verificado' : check.blocking ? 'Faltando' : 'Recomendado';
      ul.appendChild(
        el(
          'li',
          { class: `readiness-row readiness-${check.status}` },
          el(
            'div',
            { class: 'readiness-row-head' },
            el('span', { class: 'readiness-label', text: check.label }),
            el('span', { class: `badge ${badgeTone}`, text: badgeText }),
          ),
          check.detail ? el('p', { class: 'readiness-detail', text: check.detail }) : null,
          check.action ? el('p', { class: 'muted-text readiness-action', text: check.action }) : null,
        ),
      );
    }
    box.appendChild(ul);
  }

  const actionsRow = el('div', { class: 'prepare-actions' });
  actionsRow.appendChild(
    el(
      'button',
      {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        disabled: pui.busy,
        dataset: { focusKey: 'prep-recheck' },
        onClick: async () => {
          pui.busy = true;
          pui.error = '';
          actions.notifyUserAction();
          try {
            await actions.refreshPreparation(prep.repo);
          } catch (err) {
            if (actions.handleAuthError(err)) return;
            pui.error = err instanceof ApiError ? err.message : 'Falha ao verificar prontidão.';
          } finally {
            pui.busy = false;
            actions.notifyUserAction();
          }
        },
      },
      icon('refresh', 'icon icon-xs'),
      'Verificar novamente',
    ),
  );

  if (missingLabels.length > 0) {
    actionsRow.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          disabled: pui.creatingLabels || pui.busy,
          dataset: { focusKey: 'prep-create-labels' },
          onClick: async () => {
            const listPreview = el(
              'ul',
              { class: 'modal-list project-labels-preview' },
              ...missingLabels.map((lbl) => el('li', { text: lbl })),
            );
            const ok = await confirmDialog({
              title: 'Criar labels faltantes',
              body: `As ${missingLabels.length} labels abaixo serão criadas em ${prep.repo}.`,
              preview: listPreview,
              confirmLabel: `Criar ${missingLabels.length} labels`,
            });
            if (!ok) return;
            pui.creatingLabels = true;
            actions.notifyUserAction();
            try {
              await actions.createProjectLabels(prep.repo, missingLabels);
              await actions.refreshPreparation(prep.repo);
              showToast('Labels verificadas.', 'good');
            } catch (err) {
              if (actions.handleAuthError(err)) return;
              pui.error = err instanceof ApiError ? err.message : 'Erro ao criar labels.';
            } finally {
              pui.creatingLabels = false;
              actions.notifyUserAction();
            }
          },
        },
        icon('plus', 'icon icon-xs'),
        `Criar labels faltantes (${missingLabels.length})`,
      ),
    );
  }

  actionsRow.appendChild(
    el(
      'button',
      {
        type: 'button',
        class: 'btn btn-primary',
        disabled: !report?.ready || pui.busy,
        dataset: { focusKey: 'prep-connect' },
        onClick: async () => {
          pui.busy = true;
          pui.error = '';
          actions.notifyUserAction();
          try {
            await actions.connectPreparedProject(prep.repo);
            showToast(`Projeto ${prep.repo} conectado!`, 'good');
          } catch (err) {
            if (actions.handleAuthError(err)) return;
            pui.error = err instanceof ApiError ? err.message : 'Não foi possível conectar o projeto.';
          } finally {
            pui.busy = false;
            actions.notifyUserAction();
          }
        },
      },
      icon('ok', 'icon icon-xs'),
      'Conectar projeto',
    ),
  );
  box.appendChild(actionsRow);
  return box;
}

function renderConnectedStep(prep, actions) {
  return el(
    'div',
    { class: 'prepare-step-body' },
    el(
      'div',
      { class: 'alert-banner project-summary-ready', role: 'status' },
      el('div', { class: 'alert-banner-main' }, icon('ok', 'icon icon-sm'), el('strong', { text: `${prep.repo} conectado à fábrica!` })),
      el('p', { class: 'prepare-banner-text', text: 'As issues com labels do quadro já aparecem automaticamente.' }),
    ),
    el(
      'div',
      { class: 'prepare-actions' },
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          onClick: () => {
            closePrepareRepo();
            actions.navigate('board');
          },
        },
        'Ir para o quadro',
      ),
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          onClick: () => {
            closePrepareRepo();
            actions.notifyUserAction();
          },
        },
        'Fechar',
      ),
    ),
  );
}

async function runCancel(repo, actions) {
  const ok = await confirmDialog({
    title: `Cancelar preparação de ${repo}`,
    body: 'A preparação será cancelada. Nenhum PR já aberto será apagado do GitHub.',
    confirmLabel: 'Cancelar preparação',
    danger: true,
  });
  if (!ok) return;
  pui.busy = true;
  pui.error = '';
  actions.notifyUserAction();
  try {
    await actions.cancelPreparation(repo);
    showToast('Preparação cancelada.', 'warn');
    closePrepareRepo();
  } catch (err) {
    if (actions.handleAuthError(err)) return;
    pui.error = err instanceof ApiError ? err.message : 'Não foi possível cancelar.';
  } finally {
    pui.busy = false;
    actions.notifyUserAction();
  }
}

export function renderPreparePanel(state, actions) {
  if (!pui.activeRepo) return null;
  const prep = findPrep(state, pui.activeRepo);
  const panel = el('section', {
    id: 'project-prepare-panel',
    class: 'card prepare-card',
    'aria-labelledby': 'prepare-heading',
  });

  panel.appendChild(
    el(
      'div',
      { class: 'section-head project-readiness-head' },
      el(
        'div',
        null,
        el('h3', { id: 'prepare-heading', class: 'section-title', text: `Preparar ${pui.activeRepo}` }),
        prep ? el('div', { class: 'prepare-head-meta' }, prepStateBadge(prep.state)) : null,
      ),
      el(
        'button',
        {
          type: 'button',
          class: 'icon-btn',
          'aria-label': 'Fechar preparação',
          onClick: () => {
            closePrepareRepo();
            actions.notifyUserAction();
          },
        },
        icon('close', 'icon icon-sm'),
      ),
    ),
  );

  if (!prep) {
    panel.appendChild(loadingCard(`Carregando preparação de ${pui.activeRepo}…`));
    return panel;
  }

  panel.appendChild(renderStepper(prep));

  if (pui.error) {
    panel.appendChild(errorCard(pui.error, null));
  }

  if (prep.state === 'diagnosing' || (prep.state === 'failed' && prep.error_kind !== 'workflows_permission' && prep.error_kind !== 'branch_conflict')) {
    panel.appendChild(renderDiagnosisStep(prep, actions));
  } else if (prep.state === 'choices' || prep.state === 'failed') {
    panel.appendChild(renderChoicesStep(prep, actions));
  } else if (prep.state === 'pr_open') {
    panel.appendChild(renderPROpenStep(prep, actions));
  } else if (prep.state === 'merged') {
    panel.appendChild(renderMergedStep(prep, actions));
  } else if (prep.state === 'connected') {
    panel.appendChild(renderConnectedStep(prep, actions));
  }

  return panel;
}
