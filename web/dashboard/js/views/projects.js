// Projects screen: list connected projects, pause/resume/disconnect, and connect prepared repositories.
// Strict CSP compliant: DOM APIs only, no innerHTML, no inline styles.

import { ApiError } from '../api.js';
import { formatDateTime, safeHttpsUrl } from '../format.js';
import { icon } from '../icons.js';
import { confirmDialog, el, emptyCard, errorCard, externalLink, loadingCard, showToast } from '../ui.js';
import { openPrepareRepo, renderActivePreparationsList, renderPreparePanel } from './prepare.js';

// Module-local UI state survives background board refreshes.
const ui = {
  filter: '',
  selectedRepo: '',
  checking: false,
  checkError: '',
  readiness: null, // ReadinessReport for selectedRepo
  creatingLabels: false,
  connecting: false,
  busyRepos: new Set(),
  options: {
    deployRepo: '',
    deployActor: '',
    productionUrl: '',
    checkApp: '',
    checks: '',
  },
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

function statusMeta(status, blocking) {
  if (status === 'ok') {
    return { label: 'OK', tone: 'badge-good', ic: 'ok' };
  }
  if (status === 'unverified') {
    return { label: 'Não foi possível verificar', tone: 'badge-warn', ic: 'alert' };
  }
  if (blocking) {
    return { label: 'Faltando', tone: 'badge-crit', ic: 'no' };
  }
  return { label: 'Recomendado', tone: 'badge-warn', ic: 'info' };
}

function openPauseChoiceDialog({ repo, activeRuns }) {
  return new Promise((resolve) => {
    const root = document.getElementById('modal-root');
    if (!root) {
      resolve(null);
      return;
    }
    const prevFocus = document.activeElement;
    const dialog = el('dialog', {
      class: 'modal-dialog',
      'aria-labelledby': 'pause-project-title',
      'aria-describedby': 'pause-project-desc',
    });

    const close = (choice) => {
      dialog.close();
      dialog.remove();
      if (prevFocus && typeof prevFocus.focus === 'function') prevFocus.focus();
      resolve(choice);
    };

    dialog.addEventListener('cancel', (ev) => {
      ev.preventDefault();
      close(null);
    });
    dialog.addEventListener('click', (ev) => {
      if (ev.target === dialog) close(null);
    });

    const finishBtn = el('button', {
      type: 'button',
      class: 'btn btn-primary',
      text: 'Deixar terminar',
      onClick: () => close('finish'),
    });
    const stopBtn = el('button', {
      type: 'button',
      class: 'btn btn-danger',
      text: 'Parar agora',
      onClick: () => close('stop'),
    });
    const cancelBtn = el('button', {
      type: 'button',
      class: 'btn btn-secondary',
      text: 'Cancelar',
      onClick: () => close(null),
    });

    dialog.appendChild(
      el(
        'div',
        { class: 'modal-card' },
        el(
          'div',
          { class: 'modal-head' },
          el('h2', { id: 'pause-project-title', text: `Pausar ${repo}` }),
          el(
            'button',
            { type: 'button', class: 'icon-btn', 'aria-label': 'Fechar', onClick: () => close(null) },
            icon('close', 'icon icon-sm'),
          ),
        ),
        el('p', {
          id: 'pause-project-desc',
          class: 'modal-body',
          text: `Este projeto tem ${activeRuns} ${activeRuns === 1 ? 'execução em andamento' : 'execuções em andamento'}. Nenhuma nova execução começará enquanto estiver pausado e todo o histórico será mantido. O que deseja fazer com o que já está rodando?`,
        }),
        el('div', { class: 'modal-actions' }, cancelBtn, stopBtn, finishBtn),
      ),
    );

    root.appendChild(dialog);
    dialog.showModal();
    finishBtn.focus();
  });
}

function renderInstallationHint(url) {
  const safe = safeGitHubUrl(url);
  return el(
    'div',
    { class: 'project-install-hint' },
    icon('info', 'icon icon-sm'),
    el(
      'div',
      { class: 'project-install-hint-body' },
      el('span', { text: 'Não encontrou um repositório na lista? Conceda acesso ao GitHub App nas configurações do GitHub e atualize a lista.' }),
      safe
        ? externalLink(safe, 'Abrir configurações do GitHub App', 'ext-link project-install-link')
        : el('span', { class: 'muted-text', text: 'Link de instalação indisponível pela API do GitHub no momento.' }),
    ),
  );
}

function renderReadinessPanel(state, actions) {
  if (!ui.selectedRepo) {
    return null;
  }

  const panel = el('section', {
    id: 'project-readiness-panel',
    class: 'card project-readiness-card',
    'aria-labelledby': 'readiness-heading',
  });

  const head = el(
    'div',
    { class: 'section-head project-readiness-head' },
    el(
      'div',
      null,
      el('h3', { id: 'readiness-heading', class: 'section-title', text: `Verificação de ${ui.selectedRepo}` }),
      ui.readiness && ui.readiness.default_branch
        ? el('p', {
            class: 'muted-text',
            text: `Branch padrão: ${ui.readiness.default_branch}${ui.readiness.kind ? ` · ${ui.readiness.kind}` : ''}${ui.readiness.delivery ? ` · delivery: ${ui.readiness.delivery}` : ''}`,
          })
        : null,
    ),
    el(
      'button',
      {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        disabled: ui.checking || ui.creatingLabels || ui.connecting,
        dataset: { focusKey: 'project-recheck' },
        onClick: async () => {
          await runCheck(ui.selectedRepo, actions);
        },
      },
      icon('refresh', 'icon icon-xs'),
      ui.checking ? 'Verificando…' : 'Verificar novamente',
    ),
  );
  panel.appendChild(head);

  if (ui.checking) {
    panel.appendChild(loadingCard(`Verificando contrato e permissões de ${ui.selectedRepo}…`));
    return panel;
  }

  if (ui.checkError) {
    panel.appendChild(errorCard(ui.checkError, () => runCheck(ui.selectedRepo, actions)));
    return panel;
  }

  const report = ui.readiness;
  if (!report || report.repo !== ui.selectedRepo) {
    return panel;
  }

  const connectedList = state.projects.data?.projects || [];
  const alreadyConnected = connectedList.some((p) => p.repo === report.repo);

  const summary = el(
    'div',
    {
      class: `alert-banner project-readiness-summary ${report.ready ? 'project-summary-ready' : 'alert-banner-crit'}`,
      role: 'status',
      'aria-live': 'polite',
    },
    el(
      'div',
      { class: 'alert-banner-main' },
      icon(report.ready ? 'ok' : 'alert', 'icon icon-sm'),
      el('span', {
        text: report.ready
          ? alreadyConnected
            ? 'Todas as verificações obrigatórias estão prontas.'
            : 'Repositório pronto para conectar sem reiniciar o despachante.'
          : 'Existem pendências obrigatórias antes de conectar este repositório.',
      }),
    ),
  );
  panel.appendChild(summary);

  const checksList = el('ul', { class: 'readiness-list', 'aria-label': 'Itens verificados' });
  let missingLabels = [];
  for (const check of report.checks || []) {
    if (check.id === 'labels' && check.status === 'missing' && Array.isArray(check.items)) {
      missingLabels = check.items.slice();
    }
    const meta = statusMeta(check.status, check.blocking);
    const itemsList =
      Array.isArray(check.items) && check.items.length > 0
        ? el(
            'ul',
            { class: 'readiness-items' },
            ...check.items.map((entry) => el('li', { text: entry })),
          )
        : null;

    checksList.appendChild(
      el(
        'li',
        { class: `readiness-row readiness-${check.status}` },
        el(
          'div',
          { class: 'readiness-row-head' },
          el(
            'div',
            { class: 'readiness-row-title' },
            el('span', { class: 'readiness-label', text: check.label }),
            el('span', {
              class: 'badge readiness-req-badge',
              text: check.blocking ? 'Obrigatório' : 'Recomendado',
            }),
          ),
          el(
            'span',
            { class: `badge ${meta.tone}` },
            icon(meta.ic, 'icon icon-xs'),
            el('span', { text: meta.label }),
          ),
        ),
        check.detail ? el('p', { class: 'readiness-detail', text: check.detail }) : null,
        check.action ? el('p', { class: 'muted-text readiness-action', text: check.action }) : null,
        itemsList,
      ),
    );
  }
  panel.appendChild(checksList);

  const footerActions = el('div', { class: 'project-connect-actions' });

  if (missingLabels.length > 0) {
    footerActions.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary',
          disabled: ui.creatingLabels || ui.connecting,
          dataset: { focusKey: 'project-create-labels' },
          onClick: async () => {
            const listPreview = el(
              'ul',
              { class: 'modal-list project-labels-preview' },
              ...missingLabels.map((lbl) => el('li', { text: lbl })),
            );
            const ok = await confirmDialog({
              title: 'Criar labels faltantes',
              body: `As ${missingLabels.length} labels abaixo serão criadas em ${report.repo}. Labels que já existem não são alteradas.`,
              preview: listPreview,
              confirmLabel: `Criar ${missingLabels.length} labels`,
            });
            if (!ok) return;
            ui.creatingLabels = true;
            actions.notifyUserAction();
            try {
              const res = await actions.createProjectLabels(report.repo, missingLabels);
              if (res && res.readiness) {
                ui.readiness = res.readiness;
              }
              const createdCount = Array.isArray(res?.created) ? res.created.length : 0;
              const failedCount = Array.isArray(res?.failed) ? res.failed.length : 0;
              if (failedCount > 0) {
                showToast(`${createdCount} labels criadas; ${failedCount} falharam.`, 'warn');
              } else {
                showToast(`${createdCount} labels criadas com sucesso.`, 'good');
              }
            } catch (err) {
              if (actions.handleAuthError(err)) return;
              showToast(err instanceof ApiError ? err.message : 'Não foi possível criar as labels.', 'error');
            } finally {
              ui.creatingLabels = false;
              actions.notifyUserAction();
            }
          },
        },
        icon('plus', 'icon icon-xs'),
        ui.creatingLabels ? 'Criando labels…' : `Criar labels faltantes (${missingLabels.length})`,
      ),
    );
  }

  if (!alreadyConnected) {
    const details = el(
      'details',
      { class: 'project-options-details' },
      el('summary', { class: 'run-details-summary', text: 'Configurações opcionais de entrega e checks' }),
      el(
        'div',
        { class: 'project-options-grid' },
        optionField('project-opt-deploy-repo', 'Repositório de deploy (opcional)', 'octo-org/deploy', ui.options.deployRepo, (v) => { ui.options.deployRepo = v; }),
        optionField('project-opt-deploy-actor', 'Ator de deploy (opcional)', 'deployer[bot]', ui.options.deployActor, (v) => { ui.options.deployActor = v; }),
        optionField('project-opt-prod-url', 'URL de produção HTTPS (opcional)', 'https://app.example.com', ui.options.productionUrl, (v) => { ui.options.productionUrl = v; }),
        optionField('project-opt-check-app', 'App de checks (padrão: github-actions)', 'github-actions', ui.options.checkApp, (v) => { ui.options.checkApp = v; }),
        optionField('project-opt-checks', 'Checks obrigatórios (separados por vírgula)', 'verify / verify, security / security', ui.options.checks, (v) => { ui.options.checks = v; }),
      ),
    );
    panel.appendChild(details);

    footerActions.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary',
          disabled: !report.ready || ui.connecting || ui.creatingLabels,
          dataset: { focusKey: 'project-connect-confirm' },
          onClick: async () => {
            const payload = { repo: report.repo };
            if (ui.options.deployRepo.trim()) payload.deploy_repo = ui.options.deployRepo.trim();
            if (ui.options.deployActor.trim()) payload.deploy_actor = ui.options.deployActor.trim();
            if (ui.options.productionUrl.trim()) payload.production_url = ui.options.productionUrl.trim();
            if (ui.options.checkApp.trim()) payload.check_app = ui.options.checkApp.trim();
            if (ui.options.checks.trim()) {
              payload.checks = ui.options.checks
                .split(',')
                .map((s) => s.trim())
                .filter(Boolean);
            }
            ui.connecting = true;
            actions.notifyUserAction();
            try {
              await actions.connectProject(payload);
              showToast(`Projeto ${report.repo} conectado ao quadro.`, 'good');
              ui.selectedRepo = '';
              ui.readiness = null;
              ui.options = { deployRepo: '', deployActor: '', productionUrl: '', checkApp: '', checks: '' };
            } catch (err) {
              if (actions.handleAuthError(err)) return;
              if (err instanceof ApiError && err.data?.readiness) {
                ui.readiness = err.data.readiness;
              }
              showToast(err instanceof ApiError ? err.message : 'Não foi possível conectar o projeto.', 'error');
            } finally {
              ui.connecting = false;
              actions.notifyUserAction();
            }
          },
        },
        icon('ok', 'icon icon-xs'),
        ui.connecting ? 'Conectando…' : 'Conectar projeto',
      ),
    );
  }

  if (footerActions.childNodes.length > 0) {
    panel.appendChild(footerActions);
  }

  return panel;
}

function optionField(id, label, placeholder, value, onInput) {
  return el(
    'label',
    { class: 'project-option-field', for: id },
    el('span', { class: 'muted-text', text: label }),
    el('input', {
      id,
      type: 'text',
      class: 'input',
      placeholder,
      value,
      onInput: (ev) => onInput(ev.target.value),
    }),
  );
}

async function runCheck(repo, actions) {
  ui.selectedRepo = repo;
  ui.checking = true;
  ui.checkError = '';
  ui.readiness = null;
  actions.notifyUserAction();
  try {
    const report = await actions.checkProject(repo);
    if (ui.selectedRepo === repo) {
      ui.readiness = report;
    }
  } catch (err) {
    if (actions.handleAuthError(err)) return;
    if (ui.selectedRepo === repo) {
      ui.checkError = err instanceof ApiError ? err.message : 'Não foi possível verificar o repositório.';
    }
  } finally {
    if (ui.selectedRepo === repo) {
      ui.checking = false;
      actions.notifyUserAction();
    }
  }
}

export function renderProjectsView(state, actions) {
  const wrap = el('div', { class: 'view-stack' });

  wrap.appendChild(
    el(
      'div',
      { class: 'section-head project-page-head' },
      el(
        'div',
        null,
        el('h1', { class: 'page-title', text: 'Projetos' }),
        el('p', {
          class: 'muted-text',
          text: 'Conecte repositórios preparados, pause ou desconecte projetos sem reiniciar o despachante.',
        }),
      ),
      el(
        'div',
        { class: 'project-head-actions' },
        el(
          'button',
          {
            type: 'button',
            class: 'btn btn-secondary btn-sm',
            dataset: { focusKey: 'projects-refresh' },
            onClick: () => {
              void actions.loadProjects(false);
              void actions.refreshAvailableProjects();
              void actions.loadPreparations(false);
            },
          },
          icon('refresh', 'icon icon-xs'),
          'Atualizar',
        ),
      ),
    ),
  );

  // 1. Connected projects
  const connectedSection = el('section', { 'aria-labelledby': 'connected-projects-heading' });
  connectedSection.appendChild(
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'connected-projects-heading', class: 'section-title', text: 'Projetos conectados' }),
      state.projects.data?.projects
        ? el('span', { class: 'muted-text', text: `${state.projects.data.projects.length}` })
        : null,
    ),
  );

  if (state.projects.loading && !state.projects.data) {
    connectedSection.appendChild(loadingCard('Carregando projetos conectados…'));
  } else if (state.projects.error && !state.projects.data) {
    connectedSection.appendChild(errorCard(state.projects.error, () => actions.loadProjects(false)));
  } else {
    const projects = state.projects.data?.projects || [];
    if (projects.length === 0) {
      connectedSection.appendChild(
        emptyCard(
          'Nenhum projeto conectado',
          'Selecione um repositório preparado abaixo para começar a monitorar issues.',
        ),
      );
    } else {
      const grid = el('div', { class: 'project-grid' });
      for (const proj of projects) {
        const isBusy = ui.busyRepos.has(proj.repo);
        const ghUrl = safeGitHubUrl(`https://github.com/${proj.repo}`);
        const statusBadge = proj.paused
          ? el('span', { class: 'badge badge-warn' }, icon('clock', 'icon icon-xs'), el('span', { text: 'Pausado' }))
          : el('span', { class: 'badge badge-good' }, icon('ok', 'icon icon-xs'), el('span', { text: 'Ativo' }));

        const deployBadge = proj.deploy_configured
          ? el('span', { class: 'badge', text: 'Homologação configurada' })
          : el('span', { class: 'badge', text: 'Sem homologação' });

        const metaParts = [
          `${proj.open || 0} ${proj.open === 1 ? 'aberto' : 'abertos'}`,
          `${proj.in_progress || 0} em andamento`,
        ];
        if (proj.active_runs > 0) {
          metaParts.push(`${proj.active_runs} ${proj.active_runs === 1 ? 'execução ativa' : 'execuções ativas'}`);
        }
        if (proj.default_branch) {
          metaParts.push(`branch: ${proj.default_branch}`);
        }
        if (proj.source === 'yaml') {
          metaParts.push('importado do YAML');
        } else if (proj.source === 'dashboard') {
          metaParts.push('conectado pelo painel');
        }
        if (proj.paused && proj.paused_at) {
          metaParts.push(`pausado em ${formatDateTime(proj.paused_at)}`);
        }

        const cardActions = el(
          'div',
          { class: 'project-card-actions' },
          el(
            'button',
            {
              type: 'button',
              class: 'btn btn-secondary btn-sm',
              disabled: isBusy || ui.checking,
              dataset: { focusKey: `project-check-${proj.repo}` },
              onClick: () => runCheck(proj.repo, actions),
            },
            'Verificar',
          ),
          proj.paused
            ? el(
                'button',
                {
                  type: 'button',
                  class: 'btn btn-primary btn-sm',
                  disabled: isBusy,
                  dataset: { focusKey: `project-resume-${proj.repo}` },
                  onClick: async () => {
                    ui.busyRepos.add(proj.repo);
                    actions.notifyUserAction();
                    try {
                      await actions.resumeProject(proj.repo);
                      showToast(`Projeto ${proj.repo} retomado.`, 'good');
                    } catch (err) {
                      if (actions.handleAuthError(err)) return;
                      showToast(err instanceof ApiError ? err.message : 'Falha ao retomar projeto.', 'error');
                    } finally {
                      ui.busyRepos.delete(proj.repo);
                      actions.notifyUserAction();
                    }
                  },
                },
                icon('play', 'icon icon-xs'),
                'Retomar',
              )
            : el(
                'button',
                {
                  type: 'button',
                  class: 'btn btn-secondary btn-sm',
                  disabled: isBusy,
                  dataset: { focusKey: `project-pause-${proj.repo}` },
                  onClick: async () => {
                    let activeRunAction = 'finish';
                    if (proj.active_runs > 0) {
                      const choice = await openPauseChoiceDialog({ repo: proj.repo, activeRuns: proj.active_runs });
                      if (!choice) return;
                      activeRunAction = choice;
                    } else {
                      const ok = await confirmDialog({
                        title: `Pausar ${proj.repo}`,
                        body: 'Novas execuções não serão iniciadas enquanto o projeto estiver pausado. O histórico será mantido.',
                        confirmLabel: 'Pausar projeto',
                      });
                      if (!ok) return;
                    }
                    ui.busyRepos.add(proj.repo);
                    actions.notifyUserAction();
                    try {
                      await actions.pauseProject(proj.repo, activeRunAction);
                      showToast(`Projeto ${proj.repo} pausado.`, 'warn');
                    } catch (err) {
                      if (actions.handleAuthError(err)) return;
                      showToast(err instanceof ApiError ? err.message : 'Falha ao pausar projeto.', 'error');
                    } finally {
                      ui.busyRepos.delete(proj.repo);
                      actions.notifyUserAction();
                    }
                  },
                },
                icon('stop', 'icon icon-xs'),
                'Pausar',
              ),
          el(
            'button',
            {
              type: 'button',
              class: 'btn btn-danger btn-sm',
              disabled: isBusy || proj.active_runs > 0,
              title: proj.active_runs > 0 ? 'Pause e aguarde terminar ou pare a execução antes de desconectar.' : 'Remover da fábrica sem apagar nada no GitHub',
              dataset: { focusKey: `project-disconnect-${proj.repo}` },
              onClick: async () => {
                const ok = await confirmDialog({
                  title: `Desconectar ${proj.repo}`,
                  body: 'O projeto sairá do quadro da fábrica. Nada será apagado ou alterado no GitHub e o histórico local permanece salvo.',
                  confirmLabel: 'Desconectar',
                  danger: true,
                });
                if (!ok) return;
                ui.busyRepos.add(proj.repo);
                actions.notifyUserAction();
                try {
                  await actions.disconnectProject(proj.repo);
                  showToast(`Projeto ${proj.repo} desconectado.`, 'good');
                  if (ui.selectedRepo === proj.repo) {
                    ui.selectedRepo = '';
                    ui.readiness = null;
                  }
                } catch (err) {
                  if (actions.handleAuthError(err)) return;
                  showToast(err instanceof ApiError ? err.message : 'Falha ao desconectar projeto.', 'error');
                } finally {
                  ui.busyRepos.delete(proj.repo);
                  actions.notifyUserAction();
                }
              },
            },
            'Desconectar',
          ),
        );

        grid.appendChild(
          el(
            'article',
            { class: 'card project-card' },
            el(
              'div',
              { class: 'project-card-head' },
              ghUrl
                ? externalLink(ghUrl, proj.repo, 'project-repo-link')
                : el('span', { class: 'project-repo-link', text: proj.repo }),
              el('div', { class: 'project-card-badges' }, statusBadge, deployBadge),
            ),
            el('p', { class: 'muted-text project-meta', text: metaParts.join(' · ') }),
            proj.active_runs > 0
              ? el('p', {
                  class: 'muted-text project-hint',
                  text: 'Desconexão indisponível enquanto houver execução ativa.',
                })
              : null,
            cardActions,
          ),
        );
      }
      connectedSection.appendChild(grid);
    }
  }
  wrap.appendChild(connectedSection);

  // 2. Connect a project
  const connectSection = el('section', { 'aria-labelledby': 'connect-project-heading' });
  const availState = state.availableProjects;
  const availData = availState.data;
  const installUrl = availData?.installation_url || state.projects.data?.installation_url || '';

  connectSection.appendChild(
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'connect-project-heading', class: 'section-title', text: 'Conectar projeto' }),
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          disabled: availState.loading || availState.refreshing,
          dataset: { focusKey: 'projects-refresh-available' },
          onClick: () => actions.refreshAvailableProjects(),
        },
        icon('refresh', 'icon icon-xs'),
        availState.refreshing ? 'Atualizando…' : 'Atualizar lista',
      ),
    ),
  );

  connectSection.appendChild(renderInstallationHint(installUrl));

  if (availData?.warning) {
    connectSection.appendChild(
      el(
        'div',
        { class: 'alert-banner', role: 'status' },
        el('div', { class: 'alert-banner-main' }, icon('alert', 'icon icon-sm'), el('span', { text: availData.warning })),
      ),
    );
  }

  if (availState.loading && !availData) {
    connectSection.appendChild(loadingCard('Consultando repositórios acessíveis ao GitHub App…'));
  } else if (availState.error && !availData) {
    connectSection.appendChild(errorCard(availState.error, () => actions.loadAvailableProjects(false)));
  } else if (availData) {
    const allRepos = Array.isArray(availData.repositories) ? availData.repositories : [];
    const filterInput = el('input', {
      id: 'available-repo-filter',
      type: 'search',
      class: 'input project-filter-input',
      placeholder: 'Filtrar repositórios por nome…',
      'aria-label': 'Filtrar repositórios disponíveis',
      value: ui.filter,
      dataset: { focusKey: 'available-repo-filter' },
      onInput: (ev) => {
        ui.filter = ev.target.value;
        actions.notifyUserAction();
      },
    });
    if (allRepos.length > 0) {
      connectSection.appendChild(filterInput);
    }

    const needle = ui.filter.trim().toLowerCase();
    const filtered = needle
      ? allRepos.filter((r) => r.repo.toLowerCase().includes(needle) || (r.description || '').toLowerCase().includes(needle))
      : allRepos;

    if (allRepos.length === 0) {
      connectSection.appendChild(
        emptyCard(
          'Nenhum repositório disponível',
          `O GitHub App ainda não tem repositórios acessíveis para ${availData.owner || 'este dono'}. Conceda acesso no link acima e atualize a lista.`,
        ),
      );
    } else if (filtered.length === 0) {
      connectSection.appendChild(
        emptyCard('Nenhum resultado', `Nenhum repositório corresponde a "${ui.filter.trim()}".`),
      );
    } else {
      const list = el('ul', { class: 'available-repo-list', 'aria-label': 'Repositórios do GitHub App' });
      for (const r of filtered) {
        const disabled = r.archived || r.disabled;
        const selected = ui.selectedRepo === r.repo;
        const badges = [
          r.private ? el('span', { class: 'badge', text: 'Privado' }) : el('span', { class: 'badge', text: 'Público' }),
        ];
        if (r.connected) badges.push(el('span', { class: 'badge badge-good', text: r.paused ? 'Conectado (pausado)' : 'Conectado' }));
        if (r.archived) badges.push(el('span', { class: 'badge badge-warn', text: 'Arquivado' }));
        if (r.disabled) badges.push(el('span', { class: 'badge badge-crit', text: 'Desabilitado' }));

        list.appendChild(
          el(
            'li',
            { class: `available-repo-row ${selected ? 'available-repo-selected' : ''}`.trim() },
            el(
              'div',
              { class: 'available-repo-main' },
              el(
                'div',
                { class: 'available-repo-title-line' },
                el('span', { class: 'available-repo-name', text: r.repo }),
                ...badges,
              ),
              r.description ? el('p', { class: 'muted-text available-repo-desc', text: r.description }) : null,
              r.default_branch
                ? el('p', { class: 'muted-text available-repo-branch', text: `Branch padrão: ${r.default_branch}` })
                : null,
            ),
            el(
              'div',
              { class: 'available-repo-actions' },
              !r.connected
                ? el(
                    'button',
                    {
                      type: 'button',
                      class: 'btn btn-primary btn-sm',
                      disabled: disabled || ui.checking,
                      dataset: { focusKey: `avail-prepare-${r.repo}` },
                      onClick: async () => {
                        const existing = (state.preparations?.data?.preparations || []).find(
                          (p) => p.repo === r.repo && ['diagnosing', 'choices', 'pr_open', 'merged'].includes(p.state),
                        );
                        openPrepareRepo(r.repo);
                        if (existing) {
                          actions.notifyUserAction();
                          return;
                        }
                        try {
                          await actions.startPreparation(r.repo);
                          showToast(`Diagnóstico iniciado para ${r.repo}.`, 'good');
                        } catch (err) {
                          if (actions.handleAuthError(err)) return;
                          if (err instanceof ApiError && err.status === 409) {
                            await actions.loadPreparations(true);
                          }
                          showToast(err instanceof ApiError ? err.message : 'Não foi possível iniciar a preparação.', 'error');
                        }
                      },
                    },
                    'Preparar repositório',
                  )
                : null,
              el(
                'button',
                {
                  type: 'button',
                  class: selected ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm',
                  disabled: disabled || ui.checking,
                  dataset: { focusKey: `avail-check-${r.repo}` },
                  onClick: () => runCheck(r.repo, actions),
                },
                r.connected ? 'Verificar' : 'Verificar prontidão',
              ),
            ),
          ),
        );
      }
      connectSection.appendChild(list);
    }
  }

  const activePreps = renderActivePreparationsList(state, actions);
  if (activePreps) {
    wrap.appendChild(activePreps);
  }

  wrap.appendChild(connectSection);

  const preparePanel = renderPreparePanel(state, actions);
  if (preparePanel) {
    wrap.appendChild(preparePanel);
  }

  const readinessPanel = renderReadinessPanel(state, actions);
  if (readinessPanel) {
    wrap.appendChild(readinessPanel);
  }

  return wrap;
}
