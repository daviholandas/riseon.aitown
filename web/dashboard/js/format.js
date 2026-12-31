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
  message: 'Mensagem',
  error: 'Erro',
};

export const STEP_STATUS_LABELS = {
  info: 'Info',
  running: 'Em execução',
  ok: 'OK',
  failed: 'Falhou',
};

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
};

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
  if (item && typeof item.blocked_reason === 'string' && item.blocked_reason.trim()) {
    return sanitizeText(item.blocked_reason.trim());
  }
  if (run && typeof run.error === 'string' && run.error.trim()) {
    return sanitizeText(run.error.trim());
  }
  if (run && run.failure_kind && FAILURE_KIND_LABELS[run.failure_kind]) {
    return FAILURE_KIND_LABELS[run.failure_kind];
  }
  return 'A execução não foi concluída. Abra o histórico para ver o passo que falhou.';
}

export function guidanceForProblem({ item, run, trace }) {
  if (item && item.removed) {
    return 'A issue saiu da lista monitorada. Nenhuma ação está disponível aqui.';
  }
  if (item && item.owner_action === 'accept_history') {
    return 'Confira as labels atuais desta issue no GitHub. Se estiverem corretas, clique em "Aceitar histórico" para liberar o item.';
  }
  const problems = run && Array.isArray(run.problems) ? run.problems : [];
  if (problems.length > 0) {
    return 'O agente devolveu uma resposta fora do formato esperado. Veja os campos listados abaixo e a resposta completa no histórico. Depois, tente novamente ou ajuste o texto da issue.';
  }
  const fk = run && run.failure_kind ? run.failure_kind : '';
  if (fk === 'quota') {
    return run && run.retry_at
      ? `A cota do provedor acabou. Aguarde até ${formatDateTime(run.retry_at)} ou verifique o saldo antes de tentar novamente.`
      : 'A cota do provedor acabou. Aguarde a renovação da cota ou confira o plano do provedor antes de tentar novamente.';
  }
  if (fk === 'login' || fk === 'auth') {
    return 'Renove o login ou a chave do provedor no ambiente da Factory antes de tentar novamente.';
  }
  if (fk === 'unavailable') {
    return 'O provedor está temporariamente indisponível. Aguarde alguns minutos e tente novamente.';
  }
  if (fk === 'unknown_model') {
    return 'Confira o nome do modelo configurado para este agente antes de tentar novamente.';
  }
  if (fk === 'timeout') {
    return 'A execução passou do tempo limite. Abra o passo que falhou para ver onde parou e, se fizer sentido, divida a tarefa ou tente novamente.';
  }
  if (fk === 'sensitive') {
    return 'A alteração toca uma área sensível. Revise o conteúdo e confirme a liberação se estiver correto.';
  }
  if (fk === 'budget_exceeded' || fk === 'usage_missing') {
    return 'Verifique o limite de tokens da execução ou os logs do provedor antes de tentar novamente.';
  }
  const summary = trace ? summarizeTrace(trace, run) : null;
  if (summary && summary.failedCommands > 0) {
    return 'Um comando falhou durante a execução. Abra o passo que falhou para ler a saída e decidir se deve tentar novamente ou ajustar a tarefa.';
  }
  return 'Leia o motivo e o passo que falhou abaixo. Depois de resolver a causa, clique em "Tentar novamente".';
}

export function buildRunReportText({ item, run, trace }) {
  const lines = [];
  const summary = summarizeTrace(trace, run);
  const title = item ? sanitizeSingleLine(item.title) : NO_DATA;
  const repoRef = item ? `${item.repo} #${item.number}` : NO_DATA;
  const modelText =
    `${formatNullable(summary.activeProvider || run?.provider)} / ${formatNullable(summary.activeModel || run?.model)}`;
  const reason = problemReason({ item, run });

  lines.push(`Relatório de execução — ${repoRef}`);
  lines.push(`Item: ${title}`);
  lines.push(`Execução: ${run && run.id ? sanitizeSingleLine(run.id) : NO_DATA}`);
  lines.push(`Papel: ${roleLabel(run?.role)}`);
  lines.push(`Estado: ${RUN_STATE_LABELS[run?.state] || NO_DATA}`);
  lines.push(`Modelo: ${sanitizeSingleLine(modelText)}`);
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
