// Formatting, pt-BR labels, null-safe display ("sem dados"), and strict HTTPS URL validation.

export const NO_DATA = 'sem dados';

export const STAGES = [
  { id: 'backlog', label: 'Backlog' },
  { id: 'refining', label: 'Refinamento' },
  { id: 'ready', label: 'Pronto' },
  { id: 'in-progress', label: 'Em desenvolvimento' },
  { id: 'review', label: 'Code review' },
  { id: 'pull-request', label: 'Pull request' },
  { id: 'staging', label: 'Homologação' },
  { id: 'done', label: 'Concluído' },
];

export const STAGE_MAP = Object.fromEntries(STAGES.map((s) => [s.id, s.label]));

export const TYPES = [
  { id: 'feature', label: 'Feature' },
  { id: 'bug', label: 'Bug' },
  { id: 'improvement', label: 'Melhoria' },
  { id: 'tech-debt', label: 'Débito técnico' },
  { id: 'security', label: 'Segurança' },
];

export const TYPE_MAP = Object.fromEntries(TYPES.map((t) => [t.id, t.label]));

export const PRIORITIES = [
  { id: 'high', label: 'Alta' },
  { id: 'medium', label: 'Média' },
  { id: 'low', label: 'Baixa' },
];

export const PRIORITY_MAP = Object.fromEntries(PRIORITIES.map((p) => [p.id, p.label]));

export const OWNER_ACTION_LABELS = {
  approve_spec: 'Aprovar feature',
  unblock: 'Desbloquear',
  accept_history: 'Aceitar histórico',
  approve_production: 'Revisar PR de produção',
};

export const RUN_STATE_LABELS = {
  queued: 'Na fila',
  running: 'Em execução',
  succeeded: 'Concluída',
  failed: 'Falhou',
  stopped: 'Interrompida',
};

export const AGENT_STATE_LABELS = {
  idle: 'Disponível',
  running: 'Trabalhando',
  unavailable: 'Indisponível',
};

export const ROLE_LABELS = {
  lead: 'Lead',
  engineer: 'Engineer',
  reviewer: 'Reviewer',
  housekeeper: 'Housekeeper',
};

export const CHECK_LABELS = {
  passing: 'Testes passaram',
  failing: 'Testes falharam',
  pending: 'Testes pendentes',
};

export const REVIEW_LABELS = {
  approved: 'Revisão aprovada',
  changes_requested: 'Ajustes pedidos',
  pending: 'Revisão pendente',
};

export const EVENT_KIND_LABELS = {
  moved: 'Movido',
  run_started: 'Execução iniciada',
  run_finished: 'Execução encerrada',
  pr_opened: 'PR aberto',
  blocked: 'Bloqueado',
  comment: 'Comentário',
};

export const STEP_KIND_LABELS = {
  phase: 'Etapa',
  model: 'Modelo',
  tool: 'Comando',
  provider_switch: 'Troca de provedor',
  sandbox: 'Ambiente de trabalho',
  message: 'Mensagem',
  error: 'Erro',
};

export const STEP_STATUS_LABELS = {
  info: 'Info',
  running: 'Em execução',
  ok: 'OK',
  failed: 'Falhou',
};

export const REVIEW_DECISION_LABELS = {
  approved: 'Aprovado',
  changes_requested: 'Ajustes pedidos',
};

export const FINDING_SEVERITY_ORDER = ['critical', 'high', 'medium', 'low'];

export const FINDING_SEVERITY_LABELS = {
  critical: ['crítico', 'críticos'],
  high: ['alto', 'altos'],
  medium: ['médio', 'médios'],
  low: ['baixo', 'baixos'],
};

export function formatReviewFindings(review) {
  if (!review || typeof review !== 'object') return null;
  const counts = review.findings && typeof review.findings === 'object' ? review.findings : {};
  const parts = [];
  for (const sev of FINDING_SEVERITY_ORDER) {
    const n = Number(counts[sev] || 0);
    if (Number.isFinite(n) && n > 0) {
      const [singular, plural] = FINDING_SEVERITY_LABELS[sev];
      parts.push(`${Math.round(n)} ${Math.round(n) === 1 ? singular : plural}`);
    }
  }
  return parts.length > 0 ? parts.join(' · ') : '0 achados';
}

export const RUN_SUMMARY_MAX_LEN = 220;

export function shortenRunSummary(raw, maxLen = RUN_SUMMARY_MAX_LEN) {
  const full = sanitizeText(raw).trim();
  if (!full) return { text: '', full: '', truncated: false };
  const single = sanitizeSingleLine(full);
  if (single.length <= maxLen) {
    return { text: single, full, truncated: full.includes('\n') && single !== full };
  }
  let cut = single.slice(0, maxLen - 1);
  const lastSpace = cut.lastIndexOf(' ');
  if (lastSpace >= Math.floor(maxLen * 0.6)) {
    cut = cut.slice(0, lastSpace);
  }
  return {
    text: `${cut.trimEnd()}…`,
    full,
    truncated: true,
  };
}

export function runCurrentActivity(run, trace = null) {
  if (trace && trace.available) {
    const summary = summarizeTrace(trace, run);
    if (summary.currentStep && summary.currentStep.title) {
      return sanitizeSingleLine(summary.currentStep.title, 140);
    }
  }
  if (run && typeof run.activity === 'string' && run.activity.trim()) {
    return sanitizeSingleLine(run.activity, 140);
  }
  if (run && run.state === 'queued') return 'Na fila para execução';
  return 'Em execução…';
}

export const AWAITING_OWNER_MERGE_CHIP = 'Aguardando seu merge';

export function isAwaitingOwnerMerge(item) {
  return Boolean(item && item.stage === 'pull-request' && !item.blocked && !item.removed && item.pr && item.pr.number);
}

export function awaitingOwnerMergeMessage(item) {
  if (!isAwaitingOwnerMerge(item)) return null;
  return `Aguardando você: revise e faça o merge do PR #${item.pr.number} no GitHub.`;
}

export function hasCacheTokenSplit(run) {
  if (!run || typeof run !== 'object') return false;
  return (
    (typeof run.fresh_input_tokens === 'number' && run.fresh_input_tokens > 0) ||
    (typeof run.cached_input_tokens === 'number' && run.cached_input_tokens > 0)
  );
}

export function formatInputTokensLine(run, totalInput) {
  const total = formatInt(totalInput);
  if (totalInput === null || totalInput === undefined || total === NO_DATA) {
    return `Entrada: ${NO_DATA}`;
  }
  if (!hasCacheTokenSplit(run)) {
    return `Entrada: ${total} tokens`;
  }
  const cached = typeof run.cached_input_tokens === 'number' && run.cached_input_tokens > 0
    ? run.cached_input_tokens
    : 0;
  return `Entrada: ${total} tokens (${formatInt(cached)} em cache)`;
}

export const STAGING_UNCONFIGURED_MESSAGE =
  'Este projeto ainda não tem ambiente de homologação configurado, e nada será publicado. O código já está na branch principal: use “Concluir sem homologação” ou deixe o cartão aqui até o ambiente existir.';
export const STAGING_UNCONFIGURED_CHIP = 'Homologação não configurada';

export function isStagingUnconfigured(item, projects) {
  if (!item || item.stage !== 'staging') return false;
  if (!Array.isArray(projects)) return false;
  const project = projects.find((p) => p && p.repo === item.repo);
  return Boolean(project && project.deploy_configured === false);
}

export function isClosed(item) {
  return Boolean(item && item.closed);
}

export function canFinishWithoutStaging(item, projects) {
  if (!item || item.closed || item.removed) return false;
  if (item.stage !== 'staging' || !item.merged) return false;
  return isStagingUnconfigured(item, projects);
}

export function closureOutcomeLabel(item) {
  if (!item || !item.closed) return null;
  if (item.closed.outcome === 'cancelled') return 'Cancelada';
  if (item.closed.without_staging) return 'Concluída sem homologação';
  return 'Concluída';
}

export function workStatusMeta(item, projects = null) {
  if (!item) return { state: 'idle', label: 'Sem status', since: null, isRunning: false, tone: 'idle' };
  const ws = item.work_status;
  if (ws && typeof ws === 'object' && ws.state) {
    const isRunning = ws.state === 'running';
    const since = ws.since || null;
    let label = ws.label || '';
    if (!label) {
      if (ws.state === 'running') label = 'Agente trabalhando';
      else if (ws.state === 'blocked') label = 'Bloqueado';
      else if (ws.state === 'closed') label = closureOutcomeLabel(item) || 'Encerrada';
      else if (ws.state === 'waiting') label = 'Aguardando';
      else label = 'Na fila do Backlog';
    }
    return {
      state: ws.state,
      waitKind: ws.wait_kind || null,
      label,
      since,
      isRunning,
      tone: ws.state,
    };
  }
  // Fallback when work_status is absent (e.g. older fixtures).
  if (item.closed) {
    return { state: 'closed', waitKind: null, label: closureOutcomeLabel(item) || 'Concluída', since: item.closed.at || null, isRunning: false, tone: 'closed' };
  }
  if (item.run && item.run.state === 'running') {
    return { state: 'running', waitKind: null, label: 'Agente trabalhando', since: item.run.started_at || null, isRunning: true, tone: 'running' };
  }
  if (item.blocked) {
    return { state: 'blocked', waitKind: null, label: 'Bloqueado', since: (item.run && item.run.finished_at) || item.stage_since || null, isRunning: false, tone: 'blocked' };
  }
  if (item.run && item.run.state === 'queued') {
    return { state: 'waiting', waitKind: 'queued', label: 'Aguardando início da execução', since: item.run.started_at || null, isRunning: false, tone: 'waiting' };
  }
  if (isAwaitingOwnerMerge(item)) {
    return { state: 'waiting', waitKind: 'owner', label: 'Aguardando você (merge do PR)', since: item.stage_since || null, isRunning: false, tone: 'waiting' };
  }
  if (item.owner_action === 'approve_spec' || item.owner_action === 'approve_production') {
    return { state: 'waiting', waitKind: 'owner', label: 'Aguardando você (aprovação)', since: item.stage_since || null, isRunning: false, tone: 'waiting' };
  }
  if (item.stage === 'staging') {
    if (isStagingUnconfigured(item, projects)) {
      return { state: 'waiting', waitKind: 'owner', label: 'Aguardando você (homologação não configurada)', since: item.stage_since || null, isRunning: false, tone: 'waiting' };
    }
    return { state: 'waiting', waitKind: 'environment', label: 'Aguardando ambiente de homologação', since: item.stage_since || null, isRunning: false, tone: 'waiting' };
  }
  if (item.stage === 'review' && item.pr && item.pr.checks === 'pending') {
    return { state: 'waiting', waitKind: 'ci', label: 'Aguardando CI', since: item.stage_since || null, isRunning: false, tone: 'waiting' };
  }
  if (isProjectPaused(item, projects) && ['refining', 'ready', 'in-progress', 'review'].includes(item.stage)) {
    return { state: 'waiting', waitKind: 'paused', label: 'Aguardando retomada do projeto', since: item.stage_since || null, isRunning: false, tone: 'waiting' };
  }
  if (item.stage === 'done') {
    return { state: 'closed', waitKind: null, label: 'Concluída', since: item.stage_since || null, isRunning: false, tone: 'closed' };
  }
  return { state: 'idle', waitKind: null, label: 'Na fila do Backlog', since: item.stage_since || null, isRunning: false, tone: 'idle' };
}

export const PROJECT_PAUSED_CHIP = 'Projeto pausado';
export const PROJECT_PAUSED_MESSAGE =
  'Projeto pausado: nenhuma nova execução começará até você retomar o projeto na aba Projetos.';
export const PROJECT_PAUSED_RESUME_NOTE =
  'O projeto está pausado: a execução só começa quando o projeto for retomado.';

export function isProjectPaused(item, projects) {
  if (!item || !Array.isArray(projects)) return false;
  const project = projects.find((p) => p && p.repo === item.repo);
  return Boolean(project && project.paused === true);
}

export const ROLE_STAGES = {
  lead: 'refining',
  engineer: 'in-progress',
  reviewer: 'review',
};

export function stageForRunRole(role) {
  return ROLE_STAGES[role] || null;
}

export function isHistoricalFailedRun(item, run) {
  if (!item || item.blocked || !run || run.state !== 'failed') return false;
  const order = STAGES.map((s) => s.id);
  const currentIdx = order.indexOf(item.stage);
  if (currentIdx === -1) return false;
  if (item.stage === 'staging' || item.stage === 'done') return true;
  const runStage = stageForRunRole(run.role);
  if (!runStage) return false;
  const runIdx = order.indexOf(runStage);
  return runIdx !== -1 && currentIdx > runIdx;
}

export function historicalRunNotice(item, run) {
  if (!isHistoricalFailedRun(item, run)) return null;
  if (item.stage === 'staging' || item.stage === 'done') {
    if (run.role === 'reviewer') {
      return 'A última revisão não foi concluída. O PR já foi aprovado e mergeado.';
    }
    return 'A última execução não foi concluída. O PR já foi aprovado e mergeado.';
  }
  if (run.role === 'reviewer') {
    return `A última revisão não foi concluída, mas o item já avançou para ${stageLabel(item.stage)}.`;
  }
  return `A última execução do ${roleLabel(run.role)} não foi concluída, mas o item já avançou para ${stageLabel(item.stage)}.`;
}

export const FAILURE_KIND_LABELS = {
  quota: 'Limite de cota atingido',
  login: 'Falha de autenticação no provedor',
  auth: 'Falha de autenticação no provedor',
  unavailable: 'Provedor indisponível',
  unknown_model: 'Modelo desconhecido',
  timeout: 'Tempo limite esgotado',
  invalid_output: 'Resposta em formato inválido',
  format: 'Resposta em formato inválido',
  usage_missing: 'Uso de tokens não reportado',
  budget_exceeded: 'Orçamento de tokens excedido',
  sensitive: 'Alteração sensível bloqueada',
  factory: 'Falha interna da Factory',
  human_input: 'Decisão do dono necessária',
  provider: 'O provedor recusou a execução',
  agent: 'O agente travou ou não entregou',
  infra: 'Falha na infraestrutura da Factory',
};

export const CLI_LABELS = { hermes: 'Hermes', claude: 'Claude Code', codex: 'Codex', pi: 'pi', agy: 'agy' };

const NEXT_STEP_TEXT = {
  retry: 'Nenhuma ação necessária: a Factory tenta mais uma vez com o mesmo agente.',
  change: 'Nenhuma ação necessária: a Factory passa o trabalho para outro agente.',
};

// agentText names who did a run: the CLI, when the run says it, then provider and model.
export function agentText(run, provider = run?.provider, model = run?.model) {
  const cli = run?.cli ? `${CLI_LABELS[run.cli] || run.cli} · ` : '';
  return `${cli}${formatNullable(provider)} / ${formatNullable(model)}`;
}

// runAgentNotes is what the factory recorded about the choice of agent and the saved work of a run.
export function runAgentNotes(run) {
  const notes = [];
  if (run?.queue_note && run.state === 'queued') notes.push(run.queue_note);
  if (run?.took_over_from) {
    const why = run.takeover_reason ? ` Motivo: ${run.takeover_reason}` : '';
    notes.push(`Assumiu o trabalho de ${run.took_over_from}.${why}`);
  }
  if (run?.work_note) notes.push(run.work_note);
  if (NEXT_STEP_TEXT[run?.next_step]) notes.push(NEXT_STEP_TEXT[run.next_step]);
  if (run?.usage_unknown) notes.push('A CLI não informou o consumo de tokens desta execução.');
  return notes.map((note) => sanitizeSingleLine(note));
}

export const PROBLEM_TYPE_LABELS = {
  infrastructure: 'Infraestrutura',
  provider: 'Provedor',
  task: 'Tarefa',
  decision: 'Decisão',
  unknown: 'Não identificado',
};

export function problemMeta(item, run = null) {
  const p = item && item.problem && typeof item.problem === 'object' ? item.problem : null;
  if (p && p.type) {
    const type = PROBLEM_TYPE_LABELS[p.type] ? p.type : 'unknown';
    return {
      type,
      typeLabel: p.type_label || PROBLEM_TYPE_LABELS[type],
      reasonId: p.reason_id || 'unknown',
      reason: p.reason || '',
      actor: p.actor || 'Operador / Dono',
      ownerAction: p.owner_action || '',
      needsOwner: Boolean(p.needs_owner),
    };
  }
  const r = run || (item && item.run) || null;
  if (r && r.problem_type) {
    const type = PROBLEM_TYPE_LABELS[r.problem_type] ? r.problem_type : 'unknown';
    return {
      type,
      typeLabel: PROBLEM_TYPE_LABELS[type],
      reasonId: r.problem_reason_id || 'unknown',
      reason: r.error || '',
      actor: r.problem_actor || 'Operador / Dono',
      ownerAction: r.problem_owner_action || '',
      needsOwner: type !== 'unknown' ? true : true,
    };
  }
  return null;
}

// Single source of truth for known dispatcher failure/block reasons -> plain pt-BR explanation & next step.
export const KNOWN_FAILURE_REASONS = [
  {
    id: 'removed',
    test: ({ item }) => Boolean(item && item.removed),
    what: () => 'Issue removida',
    why: () => 'A issue saiu da lista monitorada. A execução foi parada e a vaga foi liberada.',
    next: () => 'Nenhuma ação está disponível aqui.',
  },
  {
    id: 'accept_history',
    test: ({ item, raw }) =>
      Boolean(item && item.owner_action === 'accept_history') ||
      /histórico de labels.*não pôde ser determinado/i.test(raw),
    what: () => 'Histórico de labels pendente',
    next: () =>
      'Confira as labels atuais desta issue no GitHub. Se estiverem corretas, clique em "Aceitar histórico" para liberar o item.',
  },
  {
    id: 'agent_next',
    test: ({ run }) => Boolean(run && NEXT_STEP_TEXT[run.next_step]),
    next: ({ run }) => NEXT_STEP_TEXT[run.next_step],
  },
  {
    id: 'tamper',
    test: ({ raw }) => /aliviou o controle desta issue/i.test(raw),
    next: () =>
      'Revise no GitHub quem alterou as labels ou o controle desta issue. Se estiver correto, desbloqueie e mova o item para continuar.',
  },
  {
    id: 'too_many_edits',
    test: ({ raw }) => /mais de 1\.000 edições/i.test(raw),
    next: () => 'Abra uma nova issue com o texto atualizado para que a verificação automática possa continuar.',
  },
  {
    id: 'sensitive',
    kinds: ['sensitive'],
    test: ({ raw }) => /caminhos sensíveis|item sensível|política de pagamento/i.test(raw),
    next: () => 'Revise as alterações sensíveis no GitHub e, se estiverem corretas, aprove movendo o item para Pronto.',
  },
  {
    id: 'approval',
    test: ({ raw }) => /precisa aprovar o conteúdo atual da issue/i.test(raw),
    next: () => 'Leia a versão atual da issue e, se estiver correta, mova o item para Pronto.',
  },
  {
    id: 'branch_changed',
    test: ({ raw }) => /mudou fora do despachante/i.test(raw),
    next: () =>
      'Confira a branch e o PR no GitHub para ver o que mudou fora da Factory. Desfaça a alteração externa e tente novamente, ou encerre a task.',
  },
  {
    id: 'merged_during_review',
    test: ({ raw }) => /pr foi mesclado durante a revisão/i.test(raw),
    next: () => 'O PR já foi mesclado e não há nova revisão a executar. Confira o item em Homologação.',
  },
  {
    id: 'pr_closed',
    test: ({ raw }) => /pr foi fechado sem merge/i.test(raw),
    next: () => 'Reabra o PR no GitHub e tente novamente, ou encerre a task.',
  },
  {
    id: 'unsafe',
    test: ({ raw }) => /arquivos protegidos|repositório inseguro/i.test(raw),
    next: () =>
      'Abra "Ver detalhes técnicos" para ver o que foi recusado. Ajuste a tarefa para não alterar arquivos protegidos, links simbólicos ou submódulos e tente novamente.',
  },
  {
    id: 'revisions',
    test: ({ raw }) => /três voltas de ci ou revisão/i.test(raw),
    next: () =>
      'Revise os apontamentos do CI e da revisão no GitHub. Para liberar novas rodadas, mova o item para Refinamento.',
  },
  {
    id: 'prompt_size',
    test: ({ raw }) => /excede 120\s*kib/i.test(raw),
    next: () => 'Reduza o texto da issue ou divida a tarefa em issues menores e tente novamente.',
  },
  {
    id: 'spec_size',
    test: ({ raw }) => /especificação excede o limite/i.test(raw),
    next: () => 'Encurte a issue e tente novamente, ou encerre a task e crie features menores.',
  },
  {
    id: 'invalid_spec',
    test: ({ raw }) => /especificação inválida ou a issue mudou/i.test(raw),
    next: () => 'Confira se a issue foi editada durante o refinamento. Revise o conteúdo atual e tente novamente.',
  },
  {
    id: 'run_limit',
    test: ({ raw }) => /limite de execuções deste item atingido/i.test(raw),
    next: () => 'Este item atingiu o limite máximo de 50 execuções. Abra uma nova issue para continuar o trabalho.',
  },
  {
    id: 'run_token_limit',
    test: ({ raw }) => /limite rígido de tokens|run_token_limit/i.test(raw),
    next: () =>
      'Divida a tarefa em partes menores ou aumente o limite run_token_limit na configuração da Factory antes de tentar novamente.',
  },
  {
    id: 'budget_exceeded',
    kinds: ['budget_exceeded', 'usage_missing'],
    test: ({ raw }) => /excedeu a reserva de tokens|run_token_reserve|limite de tokens|orçamento de tokens|tokens?.*(exced|esgot|atingid)/i.test(raw),
    next: () =>
      'Verifique o limite de reserva de tokens na configuração da Factory ou divida a tarefa em partes menores antes de tentar novamente.',
  },
  {
    id: 'sandbox_memory',
    test: ({ raw }) => /limite de memória do ambiente de trabalho/i.test(raw),
    next: () =>
      'O ambiente onde o agente trabalha passou do limite de memória, mesmo depois de recriado. Rode testes e builds com menos paralelismo e tente novamente.',
  },
  {
    id: 'unexpected_provider',
    test: ({ raw }) => /provedor ou modelo inesperado/i.test(raw),
    next: () => 'Confira a configuração de modelos permitidos para este papel na tela Agentes antes de tentar novamente.',
  },
  {
    id: 'checkout_lost',
    test: ({ raw }) => /checkout preservado do engineer/i.test(raw),
    next: () => 'Clique em "Tentar novamente" para iniciar a execução com um checkout novo.',
  },
  {
    id: 'engineer_blocked',
    test: ({ raw }) => /engineer relatou um impedimento/i.test(raw),
    next: () => 'Leia o resumo do Engineer para entender o impedimento. Resolva a pendência na issue e tente novamente.',
  },
  {
    id: 'no_changes',
    test: ({ raw }) => /árvore sem alterações/i.test(raw),
    next: () => 'Confira se a tarefa já estava resolvida ou se a especificação ficou vaga. Ajuste a issue se preciso e tente novamente.',
  },
  {
    id: 'sensitive_policy',
    test: ({ raw }) => /política de caminhos sensíveis/i.test(raw),
    next: () => 'Corrija ou restaure o arquivo factory.yaml na branch padrão do repositório e tente novamente.',
  },
  {
    id: 'review_not_independent',
    test: ({ raw }) => /provedor independente no head esperado/i.test(raw),
    next: () => 'Confira na tela Agentes se o Reviewer usa um provedor diferente do Engineer e clique em "Tentar novamente".',
  },
  {
    id: 'invalid_output',
    kinds: ['invalid_output', 'format'],
    test: ({ run, raw }) =>
      Boolean(run && Array.isArray(run.problems) && run.problems.length > 0) ||
      /foi recusada:|violou o contrato|violaram o contrato/i.test(raw),
    next: () =>
      'O agente respondeu fora do formato esperado. Confira os campos listados em Problemas encontrados e a resposta completa em "Ver detalhes técnicos". Depois, tente novamente ou ajuste o texto da issue.',
  },
  {
    id: 'quota',
    kinds: ['quota'],
    test: ({ raw }) => /atingiu a cota|limite de cota|limite de uso/i.test(raw),
    next: ({ run }) =>
      run && run.retry_at
        ? `A cota do provedor acabou. Aguarde até ${formatDateTime(run.retry_at)} ou escolha outro provedor na tela Agentes.`
        : 'A cota do provedor acabou. Aguarde a renovação da cota ou escolha outro provedor na tela Agentes.',
  },
  {
    id: 'login',
    kinds: ['login', 'auth'],
    test: ({ raw }) => /login válido|autenticação/i.test(raw),
    next: () => 'Renove o login ou a chave desse provedor no Hermes antes de tentar novamente.',
  },
  {
    id: 'unavailable',
    kinds: ['unavailable'],
    test: ({ raw }) => /está indisponível|temporariamente indisponível/i.test(raw),
    next: () => 'O provedor está temporariamente indisponível. Aguarde alguns minutos ou escolha outro provedor na tela Agentes.',
  },
  {
    id: 'unknown_model',
    kinds: ['unknown_model'],
    test: ({ raw }) => /não reconheceu o modelo/i.test(raw),
    next: () => 'Confira o nome do modelo configurado para este papel na tela Agentes antes de tentar novamente.',
  },
  {
    id: 'timeout',
    kinds: ['timeout'],
    test: ({ raw }) => /tempo limite|limite de 60 minutos|timeout/i.test(raw),
    next: () =>
      'A execução passou do tempo limite. Abra "Ver detalhes técnicos" para ver onde parou e, se fizer sentido, divida a tarefa ou tente novamente.',
  },
  {
    id: 'human_input',
    kinds: ['human_input'],
    test: ({ raw }) => /entrada humana/i.test(raw),
    next: () =>
      'O despachante só executa tarefas autônomas. Responda às dúvidas na própria issue para deixá-la completa e tente novamente.',
  },
  {
    id: 'factory',
    kinds: ['factory'],
    test: ({ raw }) => /infraestrutura da factory|recusada pelo launcher/i.test(raw),
    next: () =>
      'Peça ao operador para verificar os serviços e logs locais da Factory (runner, broker e Hermes) antes de tentar novamente.',
  },
  {
    id: 'unconfirmed_result',
    test: ({ raw }) => /sem confirmar o resultado ou o consumo/i.test(raw),
    next: () => 'Tente novamente. Se persistir, peça ao operador para verificar os logs locais do Hermes.',
  },
  {
    id: 'hermes_generic',
    test: ({ raw }) => /não concluiu a execução|execução falhou no hermes/i.test(raw),
    next: () =>
      'Tente novamente. Se persistir, abra "Ver detalhes técnicos" ou peça ao operador para verificar os logs locais.',
  },
  {
    id: 'interrupted',
    test: ({ raw }) => /foi interrompida/i.test(raw),
    next: () => 'Clique em "Tentar novamente" para retomar a execução.',
  },
  {
    id: 'stopped',
    test: ({ raw }) => /foi parada/i.test(raw),
    next: () => 'Quando quiser retomar o trabalho, clique em "Tentar novamente".',
  },
  {
    id: 'command_failed',
    test: ({ raw }) => /comando.*falh|exit(?:\s+code)?\s*[1-9]|testes?.*falh/i.test(raw),
    next: () =>
      'Um comando falhou durante a execução. Abra "Ver detalhes técnicos" para ler a saída e decidir se deve tentar novamente ou ajustar a tarefa.',
  },
];

function defaultFailureWhat({ item, run }) {
  if (item && item.removed) return 'Issue removida';
  if (run && run.state === 'failed') {
    const r = roleLabel(run.role);
    return r && r !== NO_DATA ? `Execução do ${r} falhou` : 'A execução falhou';
  }
  return 'Item bloqueado';
}

function rawFailureReason({ item, run }) {
  if (item && typeof item.blocked_reason === 'string' && item.blocked_reason.trim()) {
    return sanitizeText(item.blocked_reason.trim());
  }
  if (run && typeof run.error === 'string' && run.error.trim()) {
    return sanitizeText(run.error.trim());
  }
  if (run && run.failure_kind && FAILURE_KIND_LABELS[run.failure_kind]) {
    return FAILURE_KIND_LABELS[run.failure_kind];
  }
  return '';
}

export function explainFailure({ item, run, trace } = {}) {
  const raw = rawFailureReason({ item, run });
  const fk = run && run.failure_kind ? run.failure_kind : '';
  const ctx = { item, run, trace, raw };
  const matched = KNOWN_FAILURE_REASONS.find(
    (entry) => (Array.isArray(entry.kinds) && fk && entry.kinds.includes(fk)) || entry.test(ctx),
  );
  if (matched) {
    return {
      id: matched.id,
      what: matched.what ? matched.what(ctx) : defaultFailureWhat(ctx),
      why: matched.why ? matched.why(ctx) : raw || (FAILURE_KIND_LABELS[fk] || 'Motivo não informado.'),
      next: matched.next(ctx),
      known: true,
    };
  }
  return {
    id: 'unknown',
    what: defaultFailureWhat(ctx),
    why: raw || 'A execução não foi concluída. Abra "Ver detalhes técnicos" para ver o passo que falhou.',
    next: 'Se o problema persistir, abra "Ver detalhes técnicos" para investigar. Depois de resolver a causa, clique em "Tentar novamente".',
    known: false,
  };
}

// Strip ANSI/OSC/DCS escapes, bidi overrides/isolates, and control chars (keep \n and \t).
const ANSI_OSC_RE = /\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g;
const ANSI_DCS_RE = /\x1b[P^_X][\s\S]*?\x1b\\/g;
const ANSI_CSI_RE = /(?:\x1b\[|\x9b)[0-?]*[ -/]*[@-~]/g;
const ANSI_ESC_RE = /\x1b[@-Z\\-_]/g;
const BIDI_RE = /[\u061C\u200E\u200F\u202A-\u202E\u2066-\u2069\uFEFF]/g;
const CTRL_RE = /[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f]/g;

export function sanitizeText(raw) {
  if (raw === null || raw === undefined) return '';
  return String(raw)
    .replace(/\r\n/g, '\n')
    .replace(/\r/g, '')
    .replace(ANSI_OSC_RE, '')
    .replace(ANSI_DCS_RE, '')
    .replace(ANSI_CSI_RE, '')
    .replace(ANSI_ESC_RE, '')
    .replace(BIDI_RE, '')
    .replace(CTRL_RE, '');
}

export function sanitizeSingleLine(raw, maxLen = 0) {
  const cleaned = sanitizeText(raw).replace(/[\n\t]+/g, ' ').replace(/\s{2,}/g, ' ').trim();
  if (maxLen > 0 && cleaned.length > maxLen) {
    return `${cleaned.slice(0, maxLen - 1).trimEnd()}…`;
  }
  return cleaned;
}

export function stageLabel(stage) {
  return STAGE_MAP[stage] || NO_DATA;
}

export function typeLabel(type) {
  if (type == null || type === '') return NO_DATA;
  return TYPE_MAP[type] || String(type);
}

export function priorityLabel(priority) {
  if (priority == null || priority === '') return NO_DATA;
  return PRIORITY_MAP[priority] || String(priority);
}

export function roleLabel(role) {
  if (role == null || role === '') return NO_DATA;
  return ROLE_LABELS[role] || String(role);
}

export function isRemoved(item) {
  return Boolean(item && item.removed === true);
}

const NOTIFY_REASON_TEXT = {
  auth_failed: 'Falha de autenticação no bot do Telegram.',
  forbidden: 'Bot sem permissão para enviar mensagens ao chat configurado.',
  bad_request: 'Chat ou requisição recusada pelo Telegram.',
  rate_limited: 'Limite de taxa do Telegram atingido.',
  unavailable: 'Gateway de notificações ou Telegram indisponível.',
};

export function notifyMeta(notifications) {
  if (!notifications || typeof notifications !== 'object' || notifications.state === 'off') {
    return {
      state: 'off',
      label: 'Alertas: desligados',
      dot: 'status-dot-idle',
      title: 'Notificações no Telegram não estão configuradas.',
    };
  }
  if (notifications.state === 'failing') {
    const reason = (typeof notifications.reason === 'string' && NOTIFY_REASON_TEXT[notifications.reason])
      || 'Falha ao enviar notificações no Telegram.';
    return {
      state: 'failing',
      label: 'Alertas: falha',
      dot: 'status-dot-crit',
      title: reason,
    };
  }
  return {
    state: 'on',
    label: 'Alertas: ativos',
    dot: 'status-dot-live',
    title: 'Notificações no Telegram ativas.',
  };
}

// The dispatcher sends raw ids in event texts (stage, role, run state): render them in pt-BR.
export function eventText(ev) {
  const text = ev && typeof ev.text === 'string' ? ev.text.trim() : '';
  if (!text) return NO_DATA;
  if (ev.kind === 'moved' && STAGE_MAP[text]) return `Movido para ${STAGE_MAP[text]}.`;
  if (ev.kind === 'run_started' && ROLE_LABELS[text]) return `${ROLE_LABELS[text]} iniciou a execução.`;
  if (ev.kind === 'run_finished') {
    const [role, state] = text.split('·').map((part) => part.trim());
    if (ROLE_LABELS[role] && RUN_STATE_LABELS[state]) return `${ROLE_LABELS[role]}: ${RUN_STATE_LABELS[state]}.`;
  }
  return text;
}

export function formatNullable(val, formatter) {
  if (val === null || val === undefined || val === '') return NO_DATA;
  if (typeof val === 'number' && Number.isNaN(val)) return NO_DATA;
  return formatter ? formatter(val) : String(val);
}

export function formatPercent(val) {
  return formatNullable(val, (n) => `${Number(n).toLocaleString('pt-BR', { maximumFractionDigits: 1 })}%`);
}

export function formatHours(val) {
  return formatNullable(val, (n) => `${Number(n).toLocaleString('pt-BR', { maximumFractionDigits: 1 })} h`);
}

// formatSpan reads a duration given in hours: "47 min", "2 h 30 min", "3 d 4 h".
export function formatSpan(hours) {
  return formatNullable(hours, (h) => {
    const minutes = Math.round(Number(h) * 60);
    if (minutes < 1) return Number(h) > 0 ? 'menos de 1 min' : '0 min';
    if (minutes < 60) return `${minutes} min`;
    if (minutes < 48 * 60) return `${Math.floor(minutes / 60)} h${minutes % 60 ? ` ${minutes % 60} min` : ''}`;
    const total = Math.round(minutes / 60);
    return `${Math.floor(total / 24)} d${total % 24 ? ` ${total % 24} h` : ''}`;
  });
}

export function formatTokens(val) {
  return formatNullable(val, (n) =>
    Number(n).toLocaleString('pt-BR', { notation: 'compact', maximumFractionDigits: 2 }));
}

export function formatCorrections(c) {
  if (!c) return NO_DATA;
  const causes = [['ci', 'CI'], ['review', 'revisão'], ['owner', 'você'], ['unknown', 'causa não registrada']]
    .filter(([key]) => c[key] > 0)
    .map(([key, label]) => `${c[key]} por ${label}`);
  return causes.length ? `${c.total} (${causes.join(', ')})` : '0';
}

export function formatInt(val) {
  return formatNullable(val, (n) => Math.round(Number(n)).toLocaleString('pt-BR'));
}

export function formatDateTime(iso) {
  if (!iso) return NO_DATA;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return NO_DATA;
  return d.toLocaleString('pt-BR', {
    day: '2-digit',
    month: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}

export function formatTime(iso) {
  if (!iso) return NO_DATA;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return NO_DATA;
  return d.toLocaleTimeString('pt-BR', { hour: '2-digit', minute: '2-digit' });
}

export function formatRelative(iso, nowMs = Date.now()) {
  if (!iso) return NO_DATA;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return NO_DATA;
  const diffSec = Math.round((nowMs - d.getTime()) / 1000);
  if (diffSec < 0) return formatDateTime(iso);
  if (diffSec < 60) return 'agora';
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) return `há ${mins} min`;
  const hrs = Math.floor(mins / 60);
  if (hrs < 24) return `há ${hrs} h`;
  const days = Math.floor(hrs / 24);
  return `há ${days} d`;
}

/**
 * Validates that a URL is strictly https:// and returns the normalized href, or null.
 * Rejects javascript:, data:, http:, vbscript:, file:, protocol-relative, and malformed URLs.
 */
export function safeHttpsUrl(raw) {
  if (typeof raw !== 'string') return null;
  const trimmed = raw.trim();
  if (!trimmed || !trimmed.toLowerCase().startsWith('https://')) return null;
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol !== 'https:') return null;
    if (!parsed.hostname) return null;
    return parsed.href;
  } catch {
    return null;
  }
}

export function itemKey(item) {
  return `${item.repo}#${item.number}`;
}

export function splitRepo(repo) {
  const idx = String(repo || '').indexOf('/');
  if (idx <= 0) return { owner: '', name: String(repo || '') };
  return { owner: repo.slice(0, idx), name: repo.slice(idx + 1) };
}

export function needsMoveConfirmation(item, toStage) {
  if (toStage === 'ready' || toStage === 'in-progress' || toStage === 'refining') return true;
  if (item && item.sensitive) return true;
  return false;
}

export function moveConfirmationText(item, toStage) {
  const target = stageLabel(toStage);
  if (toStage === 'ready') {
    return `Mover "${item.title}" para ${target} libera o item para a fila de execução dos agentes (consome cota). Deseja confirmar?`;
  }
  if (toStage === 'in-progress' || toStage === 'refining') {
    return `Mover "${item.title}" para ${target} aciona agentes e consome cota. Deseja confirmar?`;
  }
  if (item.sensitive) {
    return `Este item é sensível (banco, login ou pagamento). Confirmar movimentação para ${target}?`;
  }
  return `Confirmar movimentação de "${item.title}" para ${target}?`;
}

export function formatTimeSec(iso) {
  if (!iso) return NO_DATA;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return NO_DATA;
  return d.toLocaleTimeString('pt-BR', {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  });
}

export function formatDurationMs(ms) {
  if (ms === null || ms === undefined || typeof ms !== 'number' || Number.isNaN(ms) || ms < 0) {
    return NO_DATA;
  }
  if (ms < 1000) return `${Math.round(ms)} ms`;
  const totalSec = ms / 1000;
  if (totalSec < 60) {
    return `${totalSec.toLocaleString('pt-BR', { maximumFractionDigits: 1 })} s`;
  }
  const wholeSec = Math.floor(totalSec);
  const mins = Math.floor(wholeSec / 60);
  const secs = wholeSec % 60;
  if (mins < 60) {
    return secs > 0 ? `${mins} min ${secs} s` : `${mins} min`;
  }
  const hrs = Math.floor(mins / 60);
  const remMins = mins % 60;
  return remMins > 0 ? `${hrs} h ${remMins} min` : `${hrs} h`;
}

export function formatDurationBetween(startIso, endIso, nowMs = Date.now()) {
  if (!startIso) return NO_DATA;
  const start = new Date(startIso).getTime();
  if (Number.isNaN(start)) return NO_DATA;
  const end = endIso ? new Date(endIso).getTime() : nowMs;
  if (Number.isNaN(end)) return NO_DATA;
  return formatDurationMs(Math.max(0, end - start));
}

export function isRunActive(run, trace = null) {
  if (trace && trace.live === true) return true;
  return Boolean(run && (run.state === 'running' || run.state === 'queued'));
}

export function isProblemStep(step) {
  if (!step) return false;
  return (
    step.status === 'failed' ||
    step.kind === 'error' ||
    step.kind === 'provider_switch'
  );
}

export function findFailingStep(trace) {
  const steps = trace && Array.isArray(trace.steps) ? trace.steps : [];
  if (steps.length === 0) return null;
  for (let i = steps.length - 1; i >= 0; i -= 1) {
    if (steps[i].status === 'failed') return steps[i];
  }
  for (let i = steps.length - 1; i >= 0; i -= 1) {
    if (steps[i].kind === 'error') return steps[i];
  }
  return null;
}

export function findFailingPhaseLabel(trace) {
  const steps = trace && Array.isArray(trace.steps) ? trace.steps : [];
  for (let i = steps.length - 1; i >= 0; i -= 1) {
    if (steps[i].kind === 'phase' && steps[i].status === 'failed' && steps[i].title) {
      return sanitizeSingleLine(steps[i].title);
    }
  }
  const failing = findFailingStep(trace);
  if (failing && failing.title) {
    return sanitizeSingleLine(failing.title);
  }
  return null;
}

export function summarizeTrace(trace, run = null) {
  const available = Boolean(trace && trace.available === true);
  const steps = available && Array.isArray(trace.steps) ? trace.steps : [];
  let commands = 0;
  let failedCommands = 0;
  let switches = 0;
  let errors = 0;
  let traceInput = 0;
  let traceOutput = 0;
  let hasTraceTokens = false;
  let currentStep = null;
  let lastRunningNonPhase = null;
  let lastRunningPhase = null;
  let lastNonPhase = null;
  let activeProvider = run && run.provider ? run.provider : null;
  let activeModel = run && run.model ? run.model : null;

  for (const step of steps) {
    if (step.kind === 'tool') {
      commands += 1;
      if (step.status === 'failed' || (typeof step.exit_code === 'number' && step.exit_code !== 0)) {
        failedCommands += 1;
      }
    }
    if (step.kind === 'provider_switch') {
      switches += 1;
      if (step.provider) activeProvider = step.provider;
      if (step.model) activeModel = step.model;
    }
    if (step.kind === 'model') {
      if (step.provider) activeProvider = step.provider;
      if (step.model) activeModel = step.model;
    }
    if (step.kind === 'error') errors += 1;
    if (typeof step.input_tokens === 'number' && step.input_tokens >= 0) {
      traceInput += step.input_tokens;
      hasTraceTokens = true;
    }
    if (typeof step.output_tokens === 'number' && step.output_tokens >= 0) {
      traceOutput += step.output_tokens;
      hasTraceTokens = true;
    }
    if (step.kind !== 'phase') {
      lastNonPhase = step;
      if (step.status === 'running') lastRunningNonPhase = step;
    } else if (step.status === 'running') {
      lastRunningPhase = step;
    }
  }

  // Never let the dispatcher's "Enviado ao Hermes" phase hide the agent's current command/step.
  const waitingInHermes = lastRunningPhase && lastRunningPhase.title === 'Enviado ao Hermes';
  if (lastRunningNonPhase) {
    currentStep = lastRunningNonPhase;
  } else if (lastRunningPhase && !(waitingInHermes && lastNonPhase)) {
    currentStep = lastRunningPhase;
  } else if (lastNonPhase && waitingInHermes) {
    currentStep = lastNonPhase;
  } else if (steps.length > 0) {
    currentStep = steps[steps.length - 1];
  }

  const runInput = run && typeof run.input_tokens === 'number' ? run.input_tokens : null;
  const runOutput = run && typeof run.output_tokens === 'number' ? run.output_tokens : null;
  const inputTokens =
    hasTraceTokens || runInput !== null
      ? Math.max(runInput || 0, hasTraceTokens ? traceInput : 0)
      : null;
  const outputTokens =
    hasTraceTokens || runOutput !== null
      ? Math.max(runOutput || 0, hasTraceTokens ? traceOutput : 0)
      : null;
  const totalTokens =
    inputTokens !== null || outputTokens !== null
      ? (inputTokens || 0) + (outputTokens || 0)
      : null;

  return {
    available,
    stepCount: steps.length,
    commands,
    failedCommands,
    switches,
    errors,
    inputTokens,
    outputTokens,
    totalTokens,
    currentStep,
    activeProvider,
    activeModel,
  };
}

export function shortReason(item, maxLen = 110) {
  if (!item || !item.blocked) return null;
  const raw =
    (typeof item.blocked_reason === 'string' && item.blocked_reason.trim())
      ? item.blocked_reason
      : (item.run && typeof item.run.error === 'string' && item.run.error.trim())
        ? item.run.error
        : '';
  if (!raw) return 'Motivo não informado';
  return sanitizeSingleLine(raw, maxLen);
}

export function problemReason({ item, run }) {
  return explainFailure({ item, run }).why;
}

export function guidanceForProblem({ item, run, trace }) {
  return explainFailure({ item, run, trace }).next;
}

export function buildRunReportText({ item, run, trace }) {
  const lines = [];
  const summary = summarizeTrace(trace, run);
  const title = item ? sanitizeSingleLine(item.title) : NO_DATA;
  const repoRef = item ? `${item.repo} #${item.number}` : NO_DATA;
  const modelText = agentText(run, summary.activeProvider || run?.provider, summary.activeModel || run?.model);
  const reason = problemReason({ item, run });

  lines.push(`Relatório de execução — ${repoRef}`);
  lines.push(`Item: ${title}`);
  lines.push(`Execução: ${run && run.id ? sanitizeSingleLine(run.id) : NO_DATA}`);
  lines.push(`Papel: ${roleLabel(run?.role)}`);
  lines.push(`Estado: ${RUN_STATE_LABELS[run?.state] || NO_DATA}`);
  lines.push(`Modelo: ${sanitizeSingleLine(modelText)}`);
  for (const note of runAgentNotes(run)) lines.push(note);
  lines.push(`Duração: ${formatDurationBetween(run?.started_at, run?.finished_at)}`);
  lines.push(`Tokens: ${formatInt(summary.totalTokens)}`);
  if (run?.retry_at) {
    lines.push(`Tentar novamente após: ${formatDateTime(run.retry_at)} (${run.retry_at})`);
  }
  lines.push(`Motivo: ${sanitizeSingleLine(reason)}`);

  const problems = run && Array.isArray(run.problems) ? run.problems : [];
  if (problems.length > 0) {
    lines.push('');
    lines.push('Problemas encontrados:');
    for (const p of problems) {
      lines.push(`- ${sanitizeSingleLine(p.field)}: ${sanitizeSingleLine(p.problem)}`);
    }
  }

  const steps = trace && trace.available && Array.isArray(trace.steps) ? trace.steps : [];
  const switches = steps.filter((s) => s.kind === 'provider_switch');
  if (switches.length > 0) {
    lines.push('');
    lines.push('Trocas de provedor:');
    for (const sw of switches) {
      const target = `${formatNullable(sw.provider)} / ${formatNullable(sw.model)}`;
      const why = sw.output ? ` — ${sanitizeSingleLine(sw.output, 300)}` : '';
      lines.push(`- [${formatTimeSec(sw.at)}] ${sanitizeSingleLine(sw.title)} (${sanitizeSingleLine(target)})${why}`);
    }
  }

  const failedSteps = steps.filter((s) => s.status === 'failed' || s.kind === 'error');
  if (failedSteps.length > 0) {
    lines.push('');
    lines.push('Passos com falha:');
    for (const st of failedSteps) {
      const exitPart = typeof st.exit_code === 'number' ? ` | exit ${st.exit_code}` : '';
      lines.push(`- #${st.seq} [${formatTimeSec(st.at)}] ${STEP_KIND_LABELS[st.kind] || st.kind}: ${sanitizeSingleLine(st.title)}${exitPart}`);
      if (st.command) {
        lines.push(`  Comando: ${sanitizeSingleLine(st.command, 400)}`);
      }
      if (st.output) {
        const excerpt = sanitizeText(st.output).trim().slice(0, 800);
        if (excerpt) {
          lines.push(`  Saída: ${excerpt}${st.truncated ? ' [cortado]' : ''}`);
        }
      }
    }
  }

  return lines.join('\n');
}
