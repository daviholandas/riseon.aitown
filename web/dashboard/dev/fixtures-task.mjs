// The task page in every shape it can have: one item for each, in the scenario "task".

const NOW = Date.now();
const ago = (mins) => new Date(NOW - mins * 60_000).toISOString();
const repo = 'octo-org/example';
const claude = { cli: 'claude', provider: 'anthropic', model: 'claude-sonnet-5-6' };
const codex = { cli: 'codex', provider: 'openai', model: 'gpt-6.2-sol' };
const pi = { cli: 'pi', provider: 'zai', model: 'zai/glm-5.4' };

const run = (id, role, state, agent, from, to = null, extra = {}) => ({
  id, role, state, ...agent, attempt: 1, round: 1,
  started_at: ago(from), finished_at: to == null ? null : ago(to),
  input_tokens: 42000, output_tokens: 3100, summary: null, error: null,
  ...extra,
});

const part = (id, title, task, state, dependsOn, agent, extra = {}) => ({
  id, title, task, files: [`internal/${id}/**`], acceptance: ['Os testes da parte passam.'],
  depends_on: dependsOn, agent, token_budget: 60000, state, returns: 0, tokens: 0, runs: [], updated_at: ago(4),
  ...extra,
});

const message = (id, mins, from, to, mode, text, state) => ({ id, at: ago(mins), from, to, mode, text, state });

const item = (number, title, stage, extra = {}) => ({
  repo, number, title, stage,
  url: `https://github.com/${repo}/issues/${number}`,
  type: 'feature', priority: 'high', blocked: false, blocked_reason: null, sensitive: false,
  needs_owner: false, owner_action: null,
  created_at: ago(900), updated_at: ago(2), stage_since: ago(70), author: 'owner',
  pr: null, production_pr_url: null, run: null,
  allowed_moves: [], allowed_returns: [], allowed_actions: ['archive'], round: 1,
  body_markdown: '## Objetivo\n\nReceber pagamentos por **Pix** com QR Code.\n\n- Confirmar em até 10 segundos.\n- Guardar o comprovante.',
  work_status: { state: 'idle', label: 'Parada', since: ago(5) },
  runs: [], events: [{ at: ago(70), kind: 'moved', text: 'Item em desenvolvimento.', url: null }],
  rounds: [{ number: 1, started_at: ago(900), runs: 1, tokens: 45100, duration_hours: 1.2 }],
  ...extra,
});

const metrics = {
  started_at: ago(800), merged_at: null, lead_time_hours: null,
  stages: [
    { stage: 'refining', hours: 2.5, entries: 2 },
    { stage: 'in-progress', hours: 1.2, entries: 1 },
  ],
  agent_hours: 1.4, owner_wait_hours: 0.6,
  breakdown: { agents_hours: 1.4, ci_hours: 0.3, owner_hours: 0.6, other_hours: 0.2 },
  tokens: { input: 126000, fresh_input: 30000, cached_input: 96000, output: 9300, total: 135300, cached_pct: 76 },
  runs: 5, failed_runs: 1, corrections: { total: 2, ci: 1, review: 1, owner: 0, unknown: 0 },
  first_pass_checks: false, without_owner_fix: null, agent_changes: 1, blocked: 0, missing_info_stops: 0,
  readiness_rounds: 1, returns: 1,
};

const spec = '\n\n<!-- aitown:lead-spec -->\n## Especificação\n\nCriar a cobrança e o webhook.\n';
const planBlock = '<!-- aitown:plan -->\n{"parts":[]}\n<!-- /aitown:plan -->\n';
const body = 'Receber pagamentos por Pix com QR Code.';

const steps = (...titles) =>
  titles.map(([title, command], i) => ({
    seq: i + 1, at: ago(3 - i * 0.5), kind: command ? 'tool' : 'phase', status: i === titles.length - 1 ? 'running' : 'ok',
    title, ...(command ? { tool: 'terminal', command } : {}),
  }));

// The four parts of the prototype: one accepted, one being built, one being joined and one waiting for both.
function diamond() {
  const schema = run('run-601-schema', 'engineer', 'succeeded', claude, 60, 40, { summary: 'Criei as migrações e o índice idempotente.' });
  const api = run('run-601-api', 'engineer', 'running', codex, 3, null, { activity: 'Rodando os testes do endpoint de cobrança' });
  const hook = run('run-601-hook', 'engineer', 'succeeded', pi, 38, 6, { summary: 'Assinei o webhook com HMAC e cobri a repetição.' });
  const lead = run('run-601-lead', 'lead', 'succeeded', claude, 90, 84, { summary: 'Dividi em quatro partes.' });
  return item(601, 'Integração Pix Instantâneo', 'in-progress', {
    allowed_returns: ['refining', 'ready'],
    parts: { total: 4, accepted: 1 },
    pr: { number: 88, url: `https://github.com/${repo}/pull/88`, checks: 'passing', review: 'pending' },
    branch_url: `https://github.com/${repo}/tree/factory/601`,
    run: api,
    runs: [lead, schema, hook, api],
    work_status: { state: 'running', label: 'Agente trabalhando', since: ago(3) },
    division: { mode: 'lead', agents: [], reason: 'O esquema, a API e o webhook não mudam os mesmos arquivos.', editable: false },
    plan: {
      contract: 'A API grava a cobrança com a chave idempotente do esquema. O webhook só muda o estado da cobrança.',
      parts: [
        part('schema', 'Schema & Migrations Pix', 'Criar as tabelas de cobrança e o índice idempotente.', 'accepted', [], claude, {
          runs: [schema], tokens: 45100, decision: 'Aceita: as migrações são reversíveis.', branch_url: `https://github.com/${repo}/tree/factory/601-part-schema`,
        }),
        part('api', 'API Pix + QR Dinâmico', 'Criar POST /pix/charge com o QR Code dinâmico.', 'running', ['schema'], codex, { runs: [api], tokens: 18200 }),
        part('hook', 'Webhook Assinado (HMAC)', 'Receber a confirmação do banco com assinatura HMAC.', 'joining', ['schema'], pi, { runs: [hook], tokens: 39000, returns: 1 }),
        part('e2e', 'Testes E2E', 'Cobrir o pagamento do início ao fim.', 'waiting', ['api', 'hook'], codex),
      ],
      warnings: ['As partes api e hook mudam o mesmo pacote.'],
      lead_turns: [
        { at: ago(84), source: 'turn', run_id: 'run-601-lead', summary: 'Dividi em quatro partes porque três podem andar ao mesmo tempo.', actions: [{ action: 'add', parts: [{ id: 'schema', title: 'Schema & Migrations Pix' }] }] },
        { at: ago(6), source: 'turn', run_id: 'run-601-lead-2', summary: 'Aceitei o esquema e devolvi o webhook uma vez.', actions: [{ action: 'accept', part: 'schema' }, { action: 'assign', part: 'hook', agent: pi, refused: 'O agente já é o desta parte.' }] },
      ],
    },
    messages: [
      message('m1', 50, 'owner', 'lead', 'guide', 'Use o sandbox do banco, não o de produção.', 'delivered'),
      message('m2', 49, 'lead', 'owner', '', 'Certo. As partes api e hook usam o sandbox.', 'delivered'),
      message('m3', 2, 'owner', 'api', 'guide', 'O QR Code precisa expirar em 30 minutos.', 'sent'),
    ],
    metrics,
  });
}

function many() {
  const states = ['joined', 'joined', 'accepted', 'accepted', 'delivered', 'running', 'running', 'returned', 'failed', 'queued', 'waiting', 'waiting', 'waiting', 'waiting', 'waiting', 'waiting', 'waiting', 'waiting', 'cancelled', 'waiting'];
  const agents = [claude, codex, pi];
  const parts = states.map((state, i) => {
    const level = Math.floor(i / 4);
    return part(`p${i + 1}`, `Módulo ${i + 1} do painel de relatórios com um nome longo`, `Construir o módulo ${i + 1}.`, state,
      level === 0 ? [] : [`p${(level - 1) * 4 + (i % 4) + 1}`], agents[i % 3],
      state === 'running' ? { runs: [run(`run-603-${i}`, 'engineer', 'running', agents[i % 3], 12, null, { activity: 'Escrevendo os testes' })], tokens: 9000 }
        : state === 'failed' ? { runs: [run(`run-603-${i}`, 'engineer', 'failed', agents[i % 3], 20, 9, { error: 'Os testes da parte falharam.' })] }
          : state === 'queued' ? { wait_reason: 'no_room' } : {});
  });
  return item(603, 'Painel de relatórios com vinte módulos', 'in-progress', {
    parts: { total: 20, accepted: 4 }, allowed_returns: ['refining', 'ready'], run: parts[5].runs[0],
    work_status: { state: 'running', label: 'Agente trabalhando', since: ago(12) },
    plan: { contract: '', parts, warnings: [] },
  });
}

export function buildTaskScenario(base) {
  const single = run('run-602', 'engineer', 'running', codex, 8, null, { activity: 'Corrigindo o formato da data' });
  const failed = run('run-604', 'engineer', 'failed', claude, 30, 12, {
    error: 'O teste de integração falhou.', failure_kind: 'command', problem_type: 'task', work_saved: true,
    risks: ['A migração ainda não foi testada em produção.'], tests_run: [{ command: 'go test ./...', passed: false, details: '2 testes falharam' }],
  });
  const fixed = run('run-607', 'engineer', 'succeeded', codex, 300, 240, { summary: 'Terminei o filtro.', round: 1 });
  const review = (id, kind, decision, agent) =>
    run(id, 'reviewer', 'succeeded', agent, 30, 20, { review_kind: kind, review: { decision, findings: decision === 'approve' ? {} : { high: 1 } }, summary: 'Revisão terminada.' });
  const built = run('run-608', 'engineer', 'succeeded', claude, 80, 50, { summary: 'Criei o login por chave de acesso. Todos os testes passaram.' });
  const readiness = (state, extra) => ({ state, rounds: 1, questions: [], answers: [], missing: [], updated_at: ago(3), ...extra });

  const items = [
    diamond(),
    item(602, 'Corrigir o fuso do extrato', 'in-progress', {
      type: 'bug', run: single, runs: [single], allowed_returns: ['refining', 'ready'],
      work_status: { state: 'running', label: 'Agente trabalhando', since: ago(8) },
    }),
    many(),
    item(604, 'Importar extratos OFX', 'in-progress', {
      blocked: true, blocked_reason: 'O teste de integração falhou.', needs_owner: true, allowed_returns: ['refining', 'ready'],
      pr: { number: 91, url: `https://github.com/${repo}/pull/91`, checks: 'failing', review: 'pending' },
      run: failed, runs: [failed],
      work_status: { state: 'blocked', label: 'Bloqueada', since: ago(12) },
      problem: { type: 'task', type_label: 'Task', reason_id: 'command', reason: 'O teste de integração falhou.', actor: 'owner', owner_action: 'Leia o erro e tente de novo ou devolva a task.', needs_owner: true },
      plan: {
        contract: '', warnings: [],
        parts: [
          part('parser', 'Ler o arquivo OFX', 'Ler o arquivo e normalizar as datas.', 'failed', [], claude, { runs: [failed] }),
          part('ui', 'Tela de importação', 'Enviar o arquivo pela tela.', 'waiting', ['parser'], codex, { wait_reason: 'O arquivo internal/import/ofx.go tem conflito.' }),
        ],
      },
    }),
    item(605, 'Exportar o relatório mensal', 'refining', {
      needs_owner: true, owner_action: 'answer_readiness', allowed_actions: ['edit', 'archive'], allowed_moves: ['backlog'],
      body_markdown: body,
      work_status: { state: 'waiting', wait_kind: 'owner', label: 'Aguardando você', since: ago(3) },
      readiness: readiness('questions', {
        missing: ['access_and_data', 'verification'],
        questions: [
          { id: 'q1', topic: 'access_and_data', question: 'De qual sistema vêm os dados do relatório?', options: ['Banco da aplicação', 'Arquivo enviado pelo usuário'] },
          { id: 'q2', topic: 'verification', question: 'Como você confere que o relatório está certo?' },
        ],
        answers: [{ id: 'q0', topic: 'goal', answer: 'O contador usa o relatório todo mês.', at: ago(60) }],
      }),
    }),
    item(606, 'Cobrança recorrente', 'refining', {
      needs_owner: true, owner_action: 'approve_spec', allowed_moves: ['backlog', 'ready'], allowed_actions: ['edit', 'archive'],
      body_markdown: body + spec + planBlock,
      work_status: { state: 'waiting', wait_kind: 'owner', label: 'Aguardando você (aprovação)', since: ago(20) },
      readiness: readiness('ready', { check: { goal: 'Cobrar todo mês sem o cliente voltar.', criteria: 'Três critérios testáveis.', verification: 'Testes e uma cobrança no sandbox.', access_and_data: 'Chave do sandbox.', dependencies: 'Nenhuma.', risks: 'Cobrar duas vezes.', size: 'Duas partes.', checked: ['Issue', 'Código'] } }),
      division: { mode: 'lead', agents: [], reason: 'O agendador e a cobrança não mudam os mesmos arquivos.', editable: true },
      plan: {
        contract: 'O agendador só chama a cobrança; ela guarda a chave idempotente.', warnings: [],
        parts: [
          part('charge', 'Cobrança idempotente', 'Criar a cobrança com chave idempotente.', 'waiting', [], claude),
          part('scheduler', 'Agendador mensal', 'Chamar a cobrança uma vez por mês.', 'waiting', ['charge'], null),
        ],
      },
    }),
    item(607, 'Filtro combinado do extrato', 'refining', {
      needs_owner: true, owner_turn: true, round: 2, allowed_moves: ['backlog'], allowed_actions: ['edit', 'archive'],
      runs: [fixed], run: fixed, body_markdown: body + spec,
      work_status: { state: 'waiting', wait_kind: 'owner', label: 'Aguardando você', since: ago(30) },
      rounds: [
        { number: 1, started_at: ago(900), ended_at: ago(30), pr: 77, pr_url: `https://github.com/${repo}/pull/77`, outcome: 'returned', runs: 3, tokens: 135300, duration_hours: 14.5 },
        { number: 2, started_at: ago(30), origin: { reason: 'Faltou o filtro por categoria.', from: 'review', to: 'refining', keep_code: true, actor: 'owner', source: 'dashboard' }, runs: 0, tokens: 0, duration_hours: 0.5 },
      ],
      metrics,
    }),
    item(608, 'Login por chave de acesso', 'review', {
      sensitive: true, allowed_returns: ['refining', 'ready', 'in-progress'],
      pr: { number: 95, url: `https://github.com/${repo}/pull/95`, checks: 'passing', review: 'changes_requested' },
      runs: [built, review('run-608-a', 'behavior', 'approve', pi), review('run-608-b', 'security', 'request_changes', codex)], run: built,
      reviews: [
        { kind: 'behavior', state: 'approved', agent: 'pi (zai/glm-5.4)', run_id: 'run-608-a', tokens: 21000 },
        { kind: 'security', state: 'changes_requested', agent: 'Codex (gpt-6.2-sol)', run_id: 'run-608-b', tokens: 34000 },
      ],
      work_status: { state: 'waiting', wait_kind: 'agent', label: 'Aguardando correção', since: ago(20) },
    }),
    item(609, 'Comprovante em PDF', 'done', {
      merged: true, closed: { outcome: 'completed', at: ago(600), by_owner: true }, allowed_actions: ['archive', 'follow_up'],
      pr: { number: 70, url: `https://github.com/${repo}/pull/70`, checks: 'passing', review: 'approved' },
      related: [{ repo, number: 610, title: 'Comprovante por e-mail', url: `https://github.com/${repo}/issues/610`, relation: 'follow_up' }],
      work_status: { state: 'closed', label: 'Encerrada', since: ago(600) }, metrics: { ...metrics, merged_at: ago(600), lead_time_hours: 3.3 },
    }),
    item(610, 'Comprovante por e-mail', 'backlog', {
      allowed_moves: ['refining'], allowed_actions: ['edit', 'archive', 'delete'], body_markdown: body,
      related: [{ repo, number: 609, title: 'Comprovante em PDF', url: `https://github.com/${repo}/issues/609`, relation: 'origin' }],
    }),
    item(611, '<img src=x onerror=alert(1)> \u202eTítulo hostil', 'in-progress', {
      allowed_actions: ['archive'], body_markdown: '<script>alert(1)</script>\n\n[link](javascript:alert(1))',
      run: run('run-611', 'engineer', 'running', codex, 2, null, { activity: '<b>negrito</b>\u001b[31m' }),
      work_status: { state: 'running', label: 'Agente trabalhando', since: ago(2) },
      plan: { contract: '<i>contrato</i>', warnings: ['<b>aviso</b>'], parts: [part('x"><img', '<img src=x onerror=alert(2)>', '<script>alert(3)</script>', 'running', [], codex)] },
      messages: [message('h1', 1, 'agent', 'owner', '', '<script>alert(4)</script>', 'delivered')],
    }),
  ];
  const key = (id, number) => `${repo}#${number}:${id}`;
  return {
    ...base,
    items,
    archive: [{
      repo, number: 590, title: 'Tema escuro do site', url: `https://github.com/${repo}/issues/590`, type: 'feature', stage: 'done',
      priority: 'low', sensitive: false, outcome: 'completed', archived_at: ago(3000), archived_reason: 'Entregue.', archived_by: 'owner',
      item: item(590, 'Tema escuro do site', 'done', { allowed_actions: [] }),
    }],
    traces: {
      [key('run-601-api', 601)]: { live: true, steps: steps(['Sandbox pronto', ''], ['Rodar os testes', 'pytest tests/test_pix_qr.py -q'], ['Editar o endpoint', 'apply_patch api/pix.py']) },
      [key('run-602', 602)]: { live: true, steps: steps(['Sandbox pronto', ''], ['Rodar os testes', 'go test ./internal/statement/...']) },
      [key('run-604', 604)]: { live: false, steps: [{ seq: 1, at: ago(13), kind: 'tool', status: 'failed', tool: 'terminal', title: 'Rodar os testes', command: 'go test ./...', output: 'FAIL internal/import', exit_code: 1, duration_ms: 5300 }] },
    },
  };
}
