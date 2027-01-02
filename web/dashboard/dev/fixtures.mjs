// Mock fixtures for the Factory dashboard dev server (BOARD-CONTRACT.md).
// Uses only public placeholder identifiers (octo-org/*, example.com).

import { buildTaskScenario } from './fixtures-task.mjs';

const NOW = new Date('2026-12-29T21:00:00Z').getTime();
const ago = (mins) => new Date(NOW - mins * 60_000).toISOString();

function clone(obj) {
  return JSON.parse(JSON.stringify(obj));
}

function fixtureUsage() {
  const group = (runs, failed, hours, total) => ({ runs, failed, hours, total, input: total, cached_input: total * 0.9, output: 0, cached_pct: 98.2 });
  return {
    runs: 42,
    failed_runs: 3,
    agent_hours: 11.4,
    total: 132_500_000,
    cached_pct: 97.6,
    by_agent: [
      { cli: 'codex', provider: 'openai', model: 'gpt-codex', ...group(20, 1, 6.1, 84_000_000) },
      { cli: 'claude', provider: 'anthropic', model: 'claude-sonnet', ...group(14, 0, 3.9, 41_000_000) },
      { cli: 'pi', provider: 'minimax', model: 'um-modelo-com-um-nome-bem-comprido-preview', ...group(8, 2, 1.4, 7_500_000) },
    ],
    by_role: [
      { role: 'engineer', ...group(25, 3, 8, 100_000_000) },
      { role: 'reviewer', ...group(17, 0, 3.4, 32_500_000) },
    ],
    daily: [
      { date: '2026-03-01', runs: 6, tokens: 21_000_000 },
      { date: '2026-03-02', runs: 3, tokens: 9_530_000 },
    ],
    daily_limits: { runs: 12, tokens: 60_000_000 },
  };
}

function fixtureTask(number, title, stage, breakdown, lead) {
  return {
    repo: 'octo-org/example',
    number,
    title,
    stage,
    lead_time_hours: lead,
    agent_hours: breakdown.agents_hours,
    owner_wait_hours: breakdown.owner_hours,
    breakdown,
    tokens: { total: 9_530_000, cached_pct: 98 },
    corrections: { total: number === 53 ? 1 : 0, ci: number === 53 ? 1 : 0 },
  };
}

function buildDefaultScenario() {
  const items = [
    {
      repo: 'octo-org/example',
      number: 101,
      title: 'Exportar extrato financeiro em CSV',
      url: 'https://github.com/octo-org/example/issues/101',
      type: 'feature',
      stage: 'refining',
      priority: 'high',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: true,
      owner_action: 'approve_spec',
      created_at: ago(320),
      updated_at: ago(18),
      stage_since: ago(45),
      author: 'lead-bot',
      pr: null,
      production_pr_url: null,
      run: {
        id: 'run-101-1',
        role: 'lead',
        state: 'succeeded',
        provider: 'anthropic',
        model: 'claude-sonnet',
        attempt: 1,
        started_at: ago(55),
        finished_at: ago(46),
        input_tokens: 4820,
        output_tokens: 1340,
        summary: 'Especificação refinada com 4 critérios de aceite e exemplos de formato CSV.',
        error: null,
      },
      allowed_moves: ['backlog', 'ready'],
      body_markdown: [
        '## Objetivo',
        'Permitir que o usuário exporte o extrato filtrado em **CSV UTF-8**.',
        '',
        '### Critérios de aceite',
        '- Cabeçalho com colunas padronizadas (`data`, `descricao`, `valor`)',
        '- Respeitar filtros ativos de período e categoria',
        '- Download direto sem travar a interface',
        '',
        'Referência: [Especificação RFC 4180](https://example.com/specs/csv).',
      ].join('\n'),
      runs: [
        {
          id: 'run-101-1',
          role: 'lead',
          state: 'succeeded',
          provider: 'anthropic',
          model: 'claude-sonnet',
          attempt: 1,
          started_at: ago(55),
          finished_at: ago(46),
          input_tokens: 4820,
          output_tokens: 1340,
          summary: 'Especificação refinada com 4 critérios de aceite e exemplos de formato CSV.',
          error: null,
        },
      ],
      events: [
        { at: ago(320), kind: 'moved', text: 'Feature criada em Backlog.', url: null },
        { at: ago(55), kind: 'run_started', text: 'Lead iniciou refinamento da feature.', url: null },
        { at: ago(46), kind: 'run_finished', text: 'Lead concluiu especificação e aguarda aprovação do dono.', url: null },
      ],
    },
    {
      repo: 'octo-org/example',
      number: 102,
      title: 'Corrigir filtro de datas no relatório mensal',
      url: 'https://github.com/octo-org/example/issues/102',
      metrics: {
        started_at: ago(170),
        merged_at: null,
        lead_time_hours: null,
        agent_hours: 0.78,
        owner_wait_hours: 0.2,
        breakdown: { agents_hours: 0.78, ci_hours: 0.21, owner_hours: 0.2, other_hours: 0.1 },
        stages: [
          { stage: 'ready', hours: 0.01, entries: 1 },
          { stage: 'in-progress', hours: 0.53, entries: 2 },
          { stage: 'review', hours: 0.45, entries: 2 },
        ],
        tokens: { total: 9_530_000, cached_pct: 98.1 },
        runs: 3,
        failed_runs: 0,
        corrections: { total: 1, ci: 1, review: 0, owner: 0, unknown: 0 },
        first_pass_checks: false,
      },
      type: 'bug',
      stage: 'in-progress',
      priority: 'high',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: false,
      owner_action: null,
      created_at: ago(180),
      updated_at: ago(4),
      stage_since: ago(26),
      author: 'owner',
      pr: {
        number: 204,
        url: 'https://github.com/octo-org/example/pull/204',
        checks: 'failing',
        review: 'pending',
      },
      production_pr_url: null,
      run: {
        id: 'run-102-2',
        role: 'engineer',
        state: 'succeeded',
        provider: 'minimax',
        model: 'minimax-m2',
        attempt: 2,
        started_at: ago(24),
        finished_at: ago(4),
        input_tokens: 18420,
        output_tokens: 4110,
        summary: 'Ajustei o fuso UTC no filtro de datas e todos os testes estão passando.',
        error: null,
      },
      allowed_moves: ['backlog', 'ready'],
      body_markdown: [
        'Ao selecionar o último dia do mês em fuso negativo, o intervalo descarta lançamentos após 21h.',
        '',
        '> Reproduzido em ambiente de homologação com 212 testes automatizados.',
      ].join('\n'),
      runs: [
        {
          id: 'run-102-2',
          role: 'engineer',
          state: 'succeeded',
          provider: 'minimax',
          model: 'minimax-m2',
          attempt: 2,
          started_at: ago(24),
          finished_at: ago(4),
          input_tokens: 18420,
          output_tokens: 4110,
          summary: 'Ajustei o fuso UTC no filtro de datas e todos os testes estão passando.',
          error: null,
        },
        {
          id: 'run-102-1',
          role: 'engineer',
          state: 'failed',
          provider: 'openai',
          model: 'codex-1',
          attempt: 1,
          started_at: ago(40),
          finished_at: ago(28),
          input_tokens: 9100,
          output_tokens: 1200,
          summary: null,
          error: 'Limite de cota atingido no provedor primário; alternado para reserva.',
        },
      ],
      events: [
        { at: ago(40), kind: 'run_started', text: 'Engineer iniciou execução em sandbox gVisor.', url: null },
        { at: ago(28), kind: 'run_finished', text: 'Troca de provedor após limite de cota.', url: null },
        { at: ago(7), kind: 'pr_opened', text: 'PR #204 aberto com 5 arquivos alterados.', url: 'https://github.com/octo-org/example/pull/204' },
        { at: ago(5), kind: 'comment', text: 'CI do GitHub reportou 1 teste falhando (timezone-edge).', url: 'https://github.com/octo-org/example/pull/204' },
      ],
    },
    {
      repo: 'octo-org/billing-api',
      number: 44,
      title: 'Atualizar webhook de confirmação de pagamento',
      url: 'https://github.com/octo-org/billing-api/issues/44',
      type: 'security',
      stage: 'in-progress',
      priority: 'high',
      blocked: true,
      blocked_reason: 'Item sensível de pagamento precisa de confirmação do segredo HMAC no repositório de deploy.',
      sensitive: true,
      needs_owner: true,
      owner_action: 'unblock',
      created_at: ago(410),
      updated_at: ago(15),
      stage_since: ago(95),
      author: 'security-bot',
      pr: {
        number: 89,
        url: 'https://github.com/octo-org/billing-api/pull/89',
        checks: 'passing',
        review: 'changes_requested',
      },
      production_pr_url: null,
      run: {
        id: 'run-44-1',
        role: 'engineer',
        state: 'failed',
        provider: 'anthropic',
        model: 'claude-sonnet',
        attempt: 1,
        started_at: ago(90),
        finished_at: ago(70),
        input_tokens: 14200,
        output_tokens: 2800,
        summary: 'Validação de assinatura implementada; aguardando confirmação de rotação.',
        error: 'Bloqueado por política de item sensível (pagamento).',
      },
      allowed_moves: ['backlog', 'ready'],
      body_markdown: 'Garantir verificação de assinatura **HMAC-SHA256** em tempo constante no endpoint de webhook.',
      runs: [
        {
          id: 'run-44-1',
          role: 'engineer',
          state: 'failed',
          provider: 'anthropic',
          model: 'claude-sonnet',
          attempt: 1,
          started_at: ago(90),
          finished_at: ago(70),
          input_tokens: 14200,
          output_tokens: 2800,
          summary: 'Validação de assinatura implementada; aguardando confirmação de rotação.',
          error: 'Bloqueado por política de item sensível (pagamento).',
        },
      ],
      events: [
        { at: ago(70), kind: 'blocked', text: 'Execução pausada: requer confirmação do dono para alteração sensível.', url: null },
      ],
    },
    {
      repo: 'octo-org/example',
      number: 98,
      title: 'Publicar versão 1.4 em produção',
      url: 'https://github.com/octo-org/example/issues/98',
      type: 'feature',
      stage: 'staging',
      priority: 'medium',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: true,
      owner_action: 'approve_production',
      created_at: ago(1440),
      updated_at: ago(12),
      stage_since: ago(35),
      author: 'owner',
      pr: {
        number: 199,
        url: 'https://github.com/octo-org/example/pull/199',
        checks: 'passing',
        review: 'approved',
      },
      production_pr_url: 'https://github.com/octo-org/deploy/pull/52',
      run: {
        id: 'run-98-3',
        role: 'reviewer',
        state: 'succeeded',
        provider: 'z-ai',
        model: 'glm-4.7',
        attempt: 1,
        started_at: ago(65),
        finished_at: ago(58),
        input_tokens: 11200,
        output_tokens: 1650,
        summary: 'Revisão concluída sem pendências; smoke tests em homologação verdes.',
        error: null,
        review: { decision: 'approved', findings: { low: 1 } },
      },
      allowed_moves: ['backlog'],
      body_markdown: 'Release 1.4 validada em homologação com testes de fumaça aprovados. Aprovação final ocorre exclusivamente no PR do repositório de deploy.',
      runs: [
        {
          id: 'run-98-3',
          role: 'reviewer',
          state: 'succeeded',
          provider: 'z-ai',
          model: 'glm-4.7',
          attempt: 1,
          started_at: ago(65),
          finished_at: ago(58),
          input_tokens: 11200,
          output_tokens: 1650,
          summary: 'Revisão concluída sem pendências; smoke tests em homologação verdes.',
          error: null,
          review: { decision: 'approved', findings: { low: 1 } },
        },
      ],
      events: [
        { at: ago(58), kind: 'moved', text: 'Movido para Homologação após aprovação no code review.', url: null },
        { at: ago(35), kind: 'pr_opened', text: 'PR #52 aberto no repositório de deploy para produção.', url: 'https://github.com/octo-org/deploy/pull/52' },
      ],
    },
    {
      repo: 'octo-org/example',
      number: 105,
      title: 'Adicionar paginação na listagem de categorias',
      url: 'https://github.com/octo-org/example/issues/105',
      type: 'improvement',
      stage: 'review',
      priority: 'medium',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: false,
      owner_action: null,
      created_at: ago(500),
      updated_at: ago(10),
      stage_since: ago(19),
      author: 'owner',
      pr: {
        number: 206,
        url: 'https://github.com/octo-org/example/pull/206',
        checks: 'passing',
        review: 'pending',
      },
      production_pr_url: null,
      run: {
        id: 'run-105-1',
        role: 'reviewer',
        state: 'running',
        provider: 'z-ai',
        model: 'glm-4.7',
        attempt: 1,
        started_at: ago(11),
        finished_at: null,
        input_tokens: 7400,
        output_tokens: 610,
        summary: null,
        error: null,
        activity: 'Enviado ao Hermes',
      },
      allowed_moves: ['in-progress'],
      body_markdown: 'Paginar categorias com cursor estável e limite padrão de 50 itens.',
      runs: [
        {
          id: 'run-105-1',
          role: 'reviewer',
          state: 'running',
          provider: 'z-ai',
          model: 'glm-4.7',
          attempt: 1,
          started_at: ago(11),
          finished_at: null,
          input_tokens: 7400,
          output_tokens: 610,
          summary: null,
          error: null,
          activity: 'Enviado ao Hermes',
        },
      ],
      events: [
        { at: ago(19), kind: 'moved', text: 'Movido para Code review.', url: null },
        { at: ago(11), kind: 'run_started', text: 'Reviewer iniciou análise do PR #206.', url: 'https://github.com/octo-org/example/pull/206' },
      ],
    },
    {
      repo: 'octo-org/billing-api',
      number: 53,
      title: 'Retentar webhook de cobrança com backoff',
      url: 'https://github.com/octo-org/billing-api/issues/53',
      type: 'improvement',
      stage: 'pull-request',
      priority: 'medium',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: false,
      owner_action: null,
      created_at: ago(420),
      updated_at: ago(8),
      stage_since: ago(14),
      author: 'owner',
      pr: {
        number: 207,
        url: 'https://github.com/octo-org/billing-api/pull/207',
        checks: 'passing',
        review: 'approved',
      },
      production_pr_url: null,
      run: {
        id: 'run-53-1',
        role: 'reviewer',
        state: 'succeeded',
        provider: 'zai',
        model: 'glm-5.4',
        attempt: 1,
        started_at: ago(25),
        finished_at: ago(15),
        input_tokens: 6800,
        fresh_input_tokens: 2400,
        cached_input_tokens: 4400,
        output_tokens: 520,
        summary: 'Revisão independente aprovada no commit atual.',
        warning: 'A execução excedeu a reserva de tokens (run_token_reserve: 5000; usados: 7320).',
        error: null,
        review: { decision: 'approved', findings: { low: 1 } },
      },
      allowed_moves: ['backlog'],
      body_markdown: 'Aplicar backoff exponencial com limite de tentativas para entregas de webhook.',
      runs: [
        {
          id: 'run-53-1',
          role: 'reviewer',
          state: 'succeeded',
          provider: 'zai',
          model: 'glm-5.4',
          attempt: 1,
          started_at: ago(25),
          finished_at: ago(15),
          input_tokens: 6800,
          fresh_input_tokens: 2400,
          cached_input_tokens: 4400,
          output_tokens: 520,
          summary: 'Revisão independente aprovada no commit atual.',
          warning: 'A execução excedeu a reserva de tokens (run_token_reserve: 5000; usados: 7320).',
          error: null,
          review: { decision: 'approved', findings: { low: 1 } },
        },
      ],
      events: [
        { at: ago(14), kind: 'moved', text: 'pull-request', url: null },
      ],
    },
    {
      repo: 'octo-org/billing-api',
      number: 47,
      title: 'Remover dependências obsoletas do cliente HTTP',
      url: 'https://github.com/octo-org/billing-api/issues/47',
      type: 'tech-debt',
      stage: 'ready',
      priority: 'low',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: false,
      owner_action: null,
      created_at: ago(610),
      updated_at: ago(60),
      stage_since: ago(60),
      author: 'owner',
      pr: null,
      production_pr_url: null,
      run: null,
      allowed_moves: ['backlog', 'in-progress'],
      body_markdown: 'Substituir biblioteca legada pela stdlib sem alterar contratos públicos.',
      runs: [],
      events: [{ at: ago(60), kind: 'moved', text: 'Pronto para execução pelo Engineer.', url: null }],
    },
    {
      repo: 'octo-org/example',
      number: 109,
      title: 'Notificação semanal de resumo por Telegram',
      url: 'https://github.com/octo-org/example/issues/109',
      type: 'feature',
      stage: 'backlog',
      priority: 'low',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: false,
      owner_action: null,
      created_at: ago(720),
      updated_at: ago(720),
      stage_since: ago(720),
      author: 'owner',
      pr: null,
      production_pr_url: null,
      run: null,
      allowed_moves: ['refining'],
      body_markdown: 'Enviar um resumo semanal curto das entregas concluídas.',
      runs: [],
      events: [],
    },
    {
      repo: 'octo-org/example',
      number: 91,
      title: 'Padronizar cabeçalhos de cache para assets estáticos',
      url: 'https://github.com/octo-org/example/issues/91',
      type: 'improvement',
      stage: 'done',
      priority: 'medium',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: false,
      owner_action: null,
      created_at: ago(4200),
      updated_at: ago(900),
      stage_since: ago(900),
      author: 'owner',
      pr: {
        number: 192,
        url: 'https://github.com/octo-org/example/pull/192',
        checks: 'passing',
        review: 'approved',
      },
      production_pr_url: null,
      run: {
        id: 'run-91-1',
        role: 'engineer',
        state: 'succeeded',
        provider: 'anthropic',
        model: 'claude-sonnet',
        attempt: 1,
        started_at: ago(1100),
        finished_at: ago(1060),
        input_tokens: 6100,
        output_tokens: 1420,
        summary: 'Cache-Control configurado e validado nos testes de integração.',
        error: null,
      },
      allowed_moves: [],
      body_markdown: 'Entregue em produção sem incidentes.',
      runs: [],
      events: [{ at: ago(900), kind: 'moved', text: 'Issue fechada e marcada como Concluído.', url: null }],
    },
  ];

  return {
    github_ok: true,
    stale: false,
    forceConflictOnMove: false,
    forceEndpointError: false,
    items,
    traces: buildDefaultTraces(),
    projects: [
      { repo: 'octo-org/example', open: 5, in_progress: 1, production_url: 'https://app.example.com', deploy_configured: true },
      { repo: 'octo-org/billing-api', open: 2, in_progress: 1, production_url: null, deploy_configured: false },
    ],
    agents: [
      {
        role: 'lead',
        state: 'idle',
        item: null,
        provider: 'anthropic',
        model: 'claude-sonnet',
        since: ago(46),
      },
      {
        role: 'engineer',
        state: 'running',
        item: { repo: 'octo-org/example', number: 102, title: 'Corrigir filtro de datas no relatório mensal' },
        provider: 'minimax',
        model: 'minimax-m2',
        since: ago(24),
      },
      {
        role: 'reviewer',
        state: 'running',
        item: { repo: 'octo-org/example', number: 105, title: 'Adicionar paginação na listagem de categorias' },
        provider: 'z-ai',
        model: 'glm-4.7',
        since: ago(11),
      },
      {
        role: 'housekeeper',
        state: 'unavailable',
        item: null,
        provider: null,
        model: null,
        since: ago(120),
      },
    ],
    models: {
      warning: '',
      slot_busy: false,
      kilo_allowed_owners: ['xiaomi', 'qwen', 'moonshotai', 'google', 'deepseek'],
      roles: [
        {
          role: 'lead',
          label: 'Lead',
          profile: 'architect-lead',
          allowed_providers: ['claude-subscription-directsdk-experimental', 'openai-codex', 'minimax'],
          default: [
            { provider: 'claude-subscription-directsdk-experimental', model: 'claude-sonnet-5-6' },
            { provider: 'openai-codex', model: 'gpt-6.2-sol' },
            { provider: 'minimax', model: 'MiniMax-M4' },
          ],
          current: [
            { provider: 'claude-subscription-directsdk-experimental', model: 'claude-sonnet-5-6' },
            { provider: 'openai-codex', model: 'gpt-6.2-sol' },
            { provider: 'minimax', model: 'MiniMax-M4' },
          ],
          customized: false,
          version: 0,
          changed_at: null,
          active_run: false,
        },
        {
          role: 'engineer',
          label: 'Engineer',
          profile: 'engineer',
          allowed_providers: ['openai-codex', 'minimax', 'claude-subscription-directsdk-experimental'],
          default: [
            { provider: 'openai-codex', model: 'gpt-6.2-sol' },
            { provider: 'minimax', model: 'MiniMax-M4' },
            { provider: 'claude-subscription-directsdk-experimental', model: 'claude-sonnet-5-6' },
          ],
          current: [
            { provider: 'minimax', model: 'MiniMax-M4' },
            { provider: 'openai-codex', model: 'gpt-6.2-sol' },
          ],
          customized: true,
          version: 2,
          changed_at: ago(180),
          active_run: true,
        },
        {
          role: 'reviewer',
          label: 'Reviewer',
          profile: 'reviewer',
          allowed_providers: ['zai', 'kilo'],
          default: [
            { provider: 'zai', model: 'glm-5.4' },
            { provider: 'kilo', model: 'xiaomi/mimo-v2.6-pro' },
            { provider: 'kilo', model: 'qwen/qwen3.8-flash' },
          ],
          current: [
            { provider: 'zai', model: 'glm-5.4' },
            { provider: 'kilo', model: 'xiaomi/mimo-v2.6-pro' },
            { provider: 'kilo', model: 'qwen/qwen3.8-flash' },
          ],
          customized: false,
          version: 0,
          changed_at: null,
          active_run: false,
        },
      ],
      catalog: {
        fetched_at: ago(12),
        cached: true,
        providers: [
          {
            provider: 'claude-subscription-directsdk-experimental',
            label: 'Claude',
            ok: true,
            error_kind: '',
            error: '',
            fetched_at: ago(12),
            models: [
              { id: 'claude-sonnet-5-6', name: 'Claude Sonnet 5.6' },
              { id: 'claude-opus-5-6', name: 'Claude Opus 5.6' },
            ],
          },
          {
            provider: 'openai-codex',
            label: 'Codex',
            ok: true,
            error_kind: '',
            error: '',
            fetched_at: ago(12),
            models: [
              { id: 'gpt-6.2-sol', name: 'GPT 6.2 Sol' },
              { id: 'gpt-6.1-mini', name: 'GPT 6.1 Mini' },
            ],
          },
          {
            provider: 'minimax',
            label: 'MiniMax',
            ok: false,
            error_kind: 'unavailable',
            error: 'Não foi possível consultar a lista agora. Você pode digitar o identificador exato.',
            fetched_at: ago(12),
            models: [],
          },
          {
            provider: 'zai',
            label: 'Z.AI',
            ok: true,
            error_kind: '',
            error: '',
            fetched_at: ago(12),
            models: [
              { id: 'glm-5.4', name: 'GLM 5.4' },
              { id: 'glm-5.5', name: 'GLM 5.5' },
            ],
          },
          {
            provider: 'kilo',
            label: 'Kilo',
            ok: true,
            error_kind: '',
            error: '',
            fetched_at: ago(12),
            models: [
              { id: 'deepseek/deepseek-r2', name: 'DeepSeek R2' },
              { id: 'google/gemini-3-flash', name: 'Gemini 3 Flash' },
              { id: 'moonshotai/kimi-k2', name: 'Kimi K2' },
              { id: 'qwen/qwen3.8-flash', name: 'Qwen 3.8 Flash' },
              { id: 'xiaomi/mimo-v2.6-pro', name: 'MiMo v2.6 Pro' },
            ],
          },
        ],
      },
    },
    metrics: {
      window_days: 30,
      operations: {
        done: 14,
        without_owner_fix_pct: 78.571,
        without_owner_fix_sample: 14,
        first_pass_checks_pct: 71.428,
        first_pass_checks_sample: 14,
        median_lead_time_hours: 9.2,
        lead_time_sample: 14,
        median_owner_wait_hours: 1.5,
        stage_hours: {
          backlog: 18.5,
          refining: 2.4,
          ready: 0.01,
          'in-progress': 0.53,
          review: 0.6,
          'pull-request': 1.5,
          staging: 0.38,
          done: null,
        },
        deploys_failed: null,
        owner_interventions: 3,
        provider_switches: 4,
      },
      usage: fixtureUsage(),
      tasks: [
        fixtureTask(102, 'Corrigir filtro de datas no relatório mensal', 'in-progress', { agents_hours: 0.4, ci_hours: 0.2, owner_hours: 0, other_hours: 0.1 }, null),
        fixtureTask(53, 'Exportar o extrato consolidado com filtros por período, categoria e responsável', 'done', { agents_hours: 0.78, ci_hours: 0.21, owner_hours: 1.5, other_hours: 0.01 }, 2.5),
        fixtureTask(48, 'UmIdentificadorMuitoLongoSemEspacosParaTestarQuebraDeLinhaNaListaDeTarefasRecentes', 'done', { agents_hours: 2, ci_hours: 0.5, owner_hours: 14, other_hours: 3 }, 19.5),
      ],
      nodes: [
        {
          name: 'bright',
          up: true,
          cpu_pct: 34,
          mem_pct: 61,
          disk_pct: 48,
          last_backup_at: ago(380),
          last_restore_test_at: ago(2880),
        },
        {
          name: 'handover',
          up: true,
          cpu_pct: 12,
          mem_pct: 38,
          disk_pct: 29,
          last_backup_at: ago(395),
          last_restore_test_at: null,
        },
      ],
    },
  };
}

function buildEmptyScenario() {
  return {
    github_ok: true,
    stale: false,
    forceConflictOnMove: false,
    forceEndpointError: false,
    items: [],
    projects: [],
    agents: [],
    models: {
      warning: '',
      slot_busy: false,
      kilo_allowed_owners: ['xiaomi', 'qwen', 'moonshotai', 'google', 'deepseek'],
      roles: [],
      catalog: { fetched_at: ago(5), cached: true, providers: [] },
    },
    metrics: {
      window_days: 30,
      operations: {
        done: 0,
        without_owner_fix_pct: null,
        without_owner_fix_sample: 0,
        first_pass_checks_pct: null,
        first_pass_checks_sample: 0,
        median_lead_time_hours: null,
        lead_time_sample: 0,
        median_owner_wait_hours: null,
        stage_hours: {
          backlog: null,
          refining: null,
          ready: null,
          'in-progress': null,
          review: null,
          staging: null,
        },
        deploys_failed: null,
        owner_interventions: 0,
        provider_switches: null,
      },
      nodes: [],
    },
  };
}

function buildManyScenario() {
  const base = buildDefaultScenario();
  const stages = ['backlog', 'refining', 'ready', 'in-progress', 'review', 'pull-request', 'staging', 'done'];
  const types = ['feature', 'bug', 'improvement', 'tech-debt', 'security', null];
  const priorities = ['high', 'medium', 'low'];
  const repos = ['octo-org/example', 'octo-org/billing-api', 'octo-org/portal-web'];

  for (let i = 1; i <= 32; i += 1) {
    const stage = stages[i % stages.length];
    const repo = repos[i % repos.length];
    base.items.push({
      repo,
      number: 300 + i,
      title: `Feature operacional #${300 + i}: melhoria de fluxo em ${repo.split('/')[1]}`,
      url: `https://github.com/${repo}/issues/${300 + i}`,
      type: types[i % types.length],
      stage,
      priority: priorities[i % priorities.length],
      blocked: i % 11 === 0,
      blocked_reason: i % 11 === 0 ? 'Aguardando definição de escopo pelo dono.' : null,
      sensitive: i % 9 === 0,
      needs_owner: stage === 'refining' && i % 4 === 0,
      owner_action: stage === 'refining' && i % 4 === 0 ? 'approve_spec' : null,
      created_at: ago(500 + i * 25),
      updated_at: ago(15 + i * 3),
      stage_since: ago(10 + i * 4),
      author: 'owner',
      pr: ['in-progress', 'review', 'pull-request', 'staging', 'done'].includes(stage)
        ? {
            number: 500 + i,
            url: `https://github.com/${repo}/pull/${500 + i}`,
            checks: i % 5 === 0 ? 'failing' : i % 3 === 0 ? 'pending' : 'passing',
            review: stage === 'done' || stage === 'staging' || stage === 'pull-request' ? 'approved' : 'pending',
          }
        : null,
      production_pr_url: stage === 'staging' ? `https://github.com/octo-org/deploy/pull/${700 + i}` : null,
      run: null,
      allowed_moves: stage === 'done' ? [] : ['backlog', 'ready'],
      body_markdown: `Descrição da tarefa **#${300 + i}** para validação de densidade no quadro.`,
      runs: [],
      events: [],
    });
  }
  base.projects.push({ repo: 'octo-org/portal-web', open: 10, in_progress: 2, production_url: 'https://portal.example.com' });
  return base;
}

function buildErrorScenario() {
  const base = buildDefaultScenario();
  base.github_ok = false;
  base.stale = true;
  base.forceEndpointError = true;
  return base;
}

function buildMaliciousScenario() {
  const base = buildDefaultScenario();
  base.items = [
    {
      repo: 'octo-org/example',
      number: 666,
      title: '<script>window.__xss="title"</script><img src=x onerror="window.__xss=\'img\'">Feature com payload hostil',
      url: 'javascript:window.__xss="item-url"',
      type: 'feature',
      stage: 'refining',
      priority: 'high',
      blocked: true,
      blocked_reason: '<svg onload="window.__xss=\'blocked\'">Motivo hostil',
      sensitive: true,
      needs_owner: true,
      owner_action: 'approve_production',
      created_at: ago(30),
      updated_at: ago(5),
      stage_since: ago(10),
      author: '<b onmouseover="window.__xss=\'author\'">attacker</b>',
      pr: {
        number: 999,
        url: 'javascript:window.__xss="pr-url"',
        checks: 'failing',
        review: 'changes_requested',
      },
      production_pr_url: 'javascript:window.__xss="prod-pr"',
      run: {
        id: 'run-xss-1',
        role: 'engineer',
        state: 'failed',
        provider: 'evil-provider',
        model: '<script>window.__xss="model"</script>',
        attempt: 1,
        started_at: ago(20),
        finished_at: ago(10),
        input_tokens: 100,
        output_tokens: 50,
        summary: '<img src=x onerror="window.__xss=\'summary\'">Tudo certo!',
        error: '<iframe src="javascript:window.__xss=\'err\'"></iframe>',
      },
      allowed_moves: ['ready'],
      body_markdown: [
        '# Título <script>window.__xss="md-h1"</script>',
        'Texto com <img src=x onerror="window.__xss=\'md-img\'"> e <svg onload="window.__xss=\'md-svg\'"></svg>.',
        '',
        '- [Clique malicioso](javascript:window.__xss="md-js")',
        '- [Data URL](data:text/html,<script>window.__xss="md-data"</script>)',
        '- [HTTP inseguro](http://example.com/inseguro)',
        '- [HTTPS seguro](https://example.com/seguro)',
        '',
        '```html',
        '<script>window.__xss="code"</script>',
        '```',
      ].join('\n'),
      runs: [
        {
          id: 'run-xss-1',
          role: 'engineer',
          state: 'failed',
          provider: 'evil-provider',
          model: '<script>window.__xss="model"</script>',
          attempt: 1,
          started_at: ago(20),
          finished_at: ago(10),
          input_tokens: 100,
          output_tokens: 50,
          summary: '<img src=x onerror="window.__xss=\'summary\'">Tudo certo!',
          error: '<iframe src="javascript:window.__xss=\'err\'"></iframe>',
        },
      ],
      events: [
        {
          at: ago(8),
          kind: 'comment',
          text: '<script>window.__xss="event"</script>Evento suspeito',
          url: 'javascript:window.__xss="event-url"',
        },
      ],
      plan: {
        contract: '<script>window.__xss="contract"</script>Contrato hostil <img src=x onerror="window.__xss=\'contract-img\'">',
        parts: [
          {
            id: 'a',
            title: '<script>window.__xss="part-title"</script>Parte A <img src=x onerror="window.__xss=\'part-title-img\'">',
            task: '<script>window.__xss="part-task"</script>Tarefa hostil <svg onload="window.__xss=\'part-task-svg\'"></svg>',
            files: ['<script>window.__xss="part-file"</script>internal/x.go'],
            acceptance: ['<img src=x onerror="window.__xss=\'part-accept\'">Aceite hostil'],
            depends_on: [],
            agent: { cli: '<script>window.__xss="part-cli"</script>pi', provider: '<b>p</b>', model: '<i>m</i>' },
            token_budget: 1000,
            state: 'joined',
            wait_reason: '',
            returns: 0,
            tokens: 500,
            runs: [],
            branch_url: 'javascript:window.__xss="part-branch"',
            decision: '<script>window.__xss="part-decision"</script>Decisão hostil',
            updated_at: ago(10),
          },
          {
            id: 'b',
            title: 'Parte B',
            task: 'Tarefa B',
            files: [],
            acceptance: [],
            depends_on: ['a', '<img src=x onerror="window.__xss=\'dep\'">'],
            agent: null,
            token_budget: 2000,
            state: 'failed',
            wait_reason: '<img src=x onerror="window.__xss=\'wait\'">Sem vaga',
            returns: 1,
            tokens: 100,
            runs: [
              {
                id: 'run-xss-part',
                role: 'engineer',
                state: 'failed',
                provider: 'evil',
                model: '<b>m</b>',
                attempt: 1,
                started_at: ago(12),
                finished_at: ago(10),
                input_tokens: 10,
                output_tokens: 5,
                summary: '<img src=x onerror="window.__xss=\'part-run-summary\'">falhou',
                error: '<iframe src="javascript:window.__xss=\'part-run-err\'"></iframe>',
              },
            ],
            branch_url: 'javascript:window.__xss="part-b-branch"',
            decision: '',
            updated_at: ago(9),
          },
        ],
        warnings: ['<script>window.__xss="warning"</script>Aviso hostil <img src=x onerror="window.__xss=\'warning-img\'">'],
        lead_turns: [
          {
            at: ago(9),
            source: '<script>window.__xss="source"</script>turn',
            run_id: 'run-xss-lead',
            summary: '<script>window.__xss="turn-summary"</script>Resumo hostil <svg onload="window.__xss=\'summary-svg\'"></svg>',
            actions: [
              {
                action: 'message',
                part: 'a',
                text: '<script>window.__xss="action-text"</script>Texto hostil <img src=x onerror="window.__xss=\'action-img\'">',
                refused: '<script>window.__xss="refusal"</script>Recusa hostil <iframe src="javascript:window.__xss=\'refusal-iframe\'"></iframe>',
              },
            ],
          },
        ],
      },
      messages: [
        {
          id: 'msg-xss-1',
          at: ago(7),
          from: 'owner',
          to: 'a',
          mode: 'guide',
          text: '<script>window.__xss="message-text"</script>Mensagem hostil <img src=x onerror="window.__xss=\'message-img\'">',
          state: 'not_delivered',
        },
        {
          id: 'msg-xss-2',
          at: ago(6),
          from: '<script>window.__xss="from"</script>agent',
          to: 'engineer',
          mode: 'guide',
          text: '<svg onload="window.__xss=\'message2-svg\'"></svg>Resposta hostil',
          state: 'delivered',
        },
      ],
    },
  ];
  base.traces = {
    'octo-org/example#666:run-xss-1': {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '\u001b[31mSTDERR\u001b[0m <script>window.__xss="diag"</script> \u202eGNIRUOS\u2066',
      steps: [
        {
          seq: 1,
          at: ago(19),
          kind: 'phase',
          status: 'info',
          title: 'Enviado ao Hermes \u001b[32mOK\u001b[0m \u202eoverride\u2066',
        },
        {
          seq: 2,
          at: ago(17),
          kind: 'tool',
          status: 'failed',
          tool: 'terminal',
          title: 'Comando com payload hostil',
          command: 'echo "\u001b[31m<img src=x onerror=window.__xss=1>\u001b[0m" \u0007\u0000\u202etest',
          output: [
            '\u001b[31mErro vermelho ANSI\u001b[0m',
            '\u001b]8;;javascript:window.__xss="osc"\u0007Link OSC falso\u001b]8;;\u0007',
            'Texto com bidi \u202eetset\u2066 e controle \u0000\u0007\u000b.',
            'URL em texto puro https://example.com/nao-deve-virar-link',
            '<script>window.__xss="step-out"</script><svg onload="window.__xss=\'svg\'"></svg>',
          ].join('\n'),
          exit_code: 1,
          duration_ms: 420,
          truncated: false,
        },
        {
          seq: 3,
          at: ago(14),
          kind: 'provider_switch',
          status: 'info',
          title: 'Troca de provedor \u001b[33malerta\u001b[0m',
          provider: 'minimax',
          model: 'minimax-m2',
          output: '\u001b[33mHTTP 429\u001b[0m <b>quota</b> \u202efalso',
        },
        {
          seq: 4,
          at: ago(12),
          kind: 'message',
          status: 'info',
          title: 'Resposta final do agente',
          output: '<iframe src="javascript:window.__xss=\'msg\'"></iframe> https://example.com/tambem-texto',
        },
        {
          seq: 5,
          at: ago(10),
          kind: 'error',
          status: 'failed',
          title: 'Execução falhou',
          output: '<script>window.__xss="step-err"</script>Falha \u001b[31mgrave\u001b[0m \u202e\u2066controle',
        },
      ],
    },
  };
  return base;
}

function buildHistoryScenario() {
  const base = buildDefaultScenario();
  const reasonHistory = 'O histórico de labels desta issue não pôde ser determinado; o dono precisa aceitar o histórico.';
  const vanishedText = 'A issue saiu da lista monitorada. Foi solicitada a parada da execução e a vaga foi liberada.';
  base.items = [
    {
      repo: 'octo-org/example',
      number: 201,
      title: 'Rotina de conciliação bancária',
      url: 'https://github.com/octo-org/example/issues/201',
      type: 'feature',
      stage: 'refining',
      priority: 'high',
      blocked: true,
      blocked_reason: reasonHistory,
      sensitive: false,
      needs_owner: true,
      owner_action: 'accept_history',
      removed: false,
      created_at: ago(240),
      updated_at: ago(12),
      stage_since: ago(30),
      author: 'lead-bot',
      pr: null,
      production_pr_url: null,
      run: null,
      allowed_moves: [],
      body_markdown: '## Objetivo\nConciliar os lançamentos bancários todas as noites.',
      runs: [],
      events: [{ at: ago(12), kind: 'comment', text: reasonHistory, url: null }],
    },
    {
      repo: 'octo-org/example',
      number: 202,
      title: 'Issue removida',
      url: 'https://github.com/octo-org/example/issues/202',
      type: 'bug',
      stage: 'backlog',
      priority: 'medium',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: false,
      owner_action: null,
      removed: true,
      created_at: ago(600),
      updated_at: ago(20),
      stage_since: ago(20),
      author: 'owner',
      pr: null,
      production_pr_url: null,
      run: {
        id: 'run-202-1',
        role: 'engineer',
        state: 'stopped',
        provider: 'anthropic',
        model: 'claude-sonnet',
        attempt: 1,
        started_at: ago(35),
        finished_at: ago(20),
        input_tokens: 1200,
        output_tokens: 300,
        summary: null,
        error: vanishedText,
      },
      allowed_moves: [],
      body_markdown: '',
      runs: [],
      events: [{ at: ago(20), kind: 'comment', text: vanishedText, url: null }],
    },
  ];
  return base;
}

function buildDefaultTraces() {
  const stepAt = (baseMinsAgo, offsetSec) =>
    new Date(NOW - baseMinsAgo * 60_000 + offsetSec * 1000).toISOString();

  return {
    'octo-org/example#101:run-101-1': {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: stepAt(55, 0), kind: 'phase', status: 'ok', title: 'Na fila do despachante' },
        { seq: 2, at: stepAt(55, 12), kind: 'phase', status: 'ok', title: 'Enviado ao Hermes' },
        { seq: 3, at: stepAt(54, 40), kind: 'model', status: 'ok', title: 'Chamada ao modelo', provider: 'anthropic', model: 'claude-sonnet', duration_ms: 4200, input_tokens: 4820, output_tokens: 1340 },
        { seq: 4, at: stepAt(47, 5), kind: 'message', status: 'ok', title: 'Especificação enviada', output: 'Especificação refinada com 4 critérios de aceite e exemplos de formato CSV.' },
        { seq: 5, at: stepAt(46, 0), kind: 'phase', status: 'ok', title: 'Resposta validada e publicada' },
      ],
    },
    'octo-org/example#102:run-102-2': {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: stepAt(24, 0), kind: 'phase', status: 'ok', title: 'Preparando código' },
        { seq: 2, at: stepAt(23, 30), kind: 'model', status: 'ok', title: 'Planejamento da correção', provider: 'minimax', model: 'minimax-m2', duration_ms: 3100, input_tokens: 9200, output_tokens: 1850 },
        { seq: 3, at: stepAt(20, 10), kind: 'tool', status: 'ok', tool: 'terminal', title: 'Rodar testes unitários', command: 'npm test -- --grep timezone', output: 'PASS src/report/date-filter.test.js (42 tests)\nAll passed in 1.8s.', exit_code: 0, duration_ms: 1840 },
        { seq: 4, at: stepAt(15, 4), kind: 'tool', status: 'failed', tool: 'terminal', title: 'Testes de borda de fuso', command: 'npm test -- --grep timezone-edge', output: 'FAIL src/report/timezone-edge.test.js\nExpected: 2026-12-31T23:59:59Z\nReceived: 2026-12-31T20:59:59Z\nAssertionError: 1 of 6 tests failed', exit_code: 1, duration_ms: 2150 },
        { seq: 5, at: stepAt(6, 0), kind: 'model', status: 'ok', title: 'Resumo final', provider: 'minimax', model: 'minimax-m2', duration_ms: 2600, input_tokens: 9220, output_tokens: 2260 },
        { seq: 6, at: stepAt(4, 0), kind: 'phase', status: 'ok', title: 'Publicada no PR #204' },
      ],
    },
    'octo-org/example#102:run-102-1': {
      available: true,
      live: false,
      truncated: false,
      diagnostics: 'launcher: provider openai returned HTTP 429 quota exceeded',
      steps: [
        { seq: 1, at: stepAt(40, 0), kind: 'phase', status: 'ok', title: 'Enviado ao Hermes' },
        { seq: 2, at: stepAt(38, 12), kind: 'model', status: 'failed', title: 'Chamada ao provedor primário', provider: 'openai', model: 'codex-1', duration_ms: 1200, input_tokens: 9100, output_tokens: 0 },
        { seq: 3, at: stepAt(38, 13), kind: 'provider_switch', status: 'info', title: 'Trocou de openai para minimax', provider: 'minimax', model: 'minimax-m2', output: 'Cota esgotada (HTTP 429) no provedor primário openai/codex-1.' },
        { seq: 4, at: stepAt(28, 0), kind: 'error', status: 'failed', title: 'Execução encerrada por erro de cota', output: 'Limite de cota atingido no provedor primário; alternado para reserva.' },
      ],
    },
    'octo-org/billing-api#44:run-44-1': {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: stepAt(90, 0), kind: 'phase', status: 'ok', title: 'Preparando checkout' },
        { seq: 2, at: stepAt(88, 20), kind: 'tool', status: 'ok', tool: 'terminal', title: 'Ler testes de webhook', command: 'git diff --stat', output: ' src/webhook/hmac.js | 28 +++++++++++++++++++++++++---\n 1 file changed, 25 insertions(+), 3 deletions(-)', exit_code: 0, duration_ms: 190 },
        { seq: 3, at: stepAt(71, 10), kind: 'phase', status: 'failed', title: 'Validando política de arquivos sensíveis' },
        { seq: 4, at: stepAt(70, 0), kind: 'error', status: 'failed', title: 'Bloqueado por política de pagamento', output: 'O diff altera a validação HMAC de pagamento. Confirme a rotação do segredo antes de publicar.' },
      ],
    },
    'octo-org/example#105:run-105-1': {
      available: true,
      live: true,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: stepAt(11, 0), kind: 'phase', status: 'ok', title: 'Na fila do despachante' },
        { seq: 2, at: stepAt(10, 45), kind: 'phase', status: 'ok', title: 'Enviado ao Hermes' },
        { seq: 3, at: stepAt(9, 10), kind: 'tool', status: 'ok', tool: 'terminal', title: 'Inspecionar diff do PR #206', command: 'git diff main...HEAD --stat', output: ' src/categories/list.js | 44 +++++++++++++++++++++++++++\n test/categories.test.js | 61 +++++++++++++++++++++++++++++++++++++', exit_code: 0, duration_ms: 280 },
        { seq: 4, at: stepAt(6, 20), kind: 'model', status: 'running', title: 'Analisando paginação e cursor', provider: 'z-ai', model: 'glm-4.7', input_tokens: 7400, output_tokens: 610 },
      ],
    },
    'octo-org/example#91:run-91-1': {
      available: false,
      live: false,
      truncated: false,
      steps: [],
      diagnostics: '',
    },
    'octo-org/billing-api#53:run-53-1': {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: stepAt(25, 0), kind: 'phase', status: 'ok', title: 'Enviado ao Hermes' },
        { seq: 2, at: stepAt(20, 0), kind: 'model', status: 'ok', title: 'Análise do PR #207', provider: 'zai', model: 'glm-5.4', duration_ms: 3100, input_tokens: 6800, output_tokens: 520 },
        { seq: 3, at: stepAt(15, 0), kind: 'phase', status: 'ok', title: 'Publicado no GitHub' },
      ],
    },
  };
}

function buildTracesScenario() {
  const base = buildDefaultScenario();
  const stepAt = (baseMinsAgo, offsetSec) =>
    new Date(NOW - baseMinsAgo * 60_000 + offsetSec * 1000).toISOString();

  const rejectedRun = {
    id: 'run-401-1',
    role: 'lead',
    state: 'failed',
    provider: 'anthropic',
    model: 'claude-sonnet',
    attempt: 1,
    started_at: ago(18),
    finished_at: ago(15),
    input_tokens: 6420,
    output_tokens: 1890,
    summary: null,
    error: 'A resposta do Lead foi rejeitada porque dois campos violaram o contrato.',
    failure_kind: 'invalid_output',
    problems: [
      { field: 'acceptance_criteria[0]', problem: 'tem 535 caracteres; o máximo é 500' },
      { field: 'summary', problem: 'está vazio; informe um resumo curto da especificação' },
    ],
  };

  const quotaRun = {
    id: 'run-402-1',
    role: 'engineer',
    state: 'failed',
    provider: 'minimax',
    model: 'minimax-m2',
    attempt: 2,
    started_at: ago(25),
    finished_at: ago(21),
    input_tokens: 11200,
    output_tokens: 480,
    summary: null,
    error: 'Todos os provedores da cadeia atingiram o limite de cota.',
    failure_kind: 'quota',
    retry_at: new Date(NOW + 90 * 60_000).toISOString(),
  };

  const cmdFailRun = {
    id: 'run-403-1',
    role: 'engineer',
    state: 'failed',
    provider: 'anthropic',
    model: 'claude-sonnet',
    attempt: 1,
    started_at: ago(32),
    finished_at: ago(27),
    input_tokens: 15800,
    output_tokens: 3100,
    summary: null,
    error: 'Os testes da suíte principal falharam com exit code 2.',
    failure_kind: null,
  };

  const timeoutRun = {
    id: 'run-404-1',
    role: 'engineer',
    state: 'failed',
    provider: 'z-ai',
    model: 'glm-4.7',
    attempt: 1,
    started_at: ago(75),
    finished_at: ago(15),
    input_tokens: 42100,
    output_tokens: 8300,
    summary: null,
    error: 'A execução ultrapassou o limite de 60 minutos e foi interrompida.',
    failure_kind: 'timeout',
  };

  const liveRun = {
    id: 'run-405-1',
    role: 'engineer',
    state: 'running',
    provider: 'anthropic',
    model: 'claude-sonnet',
    attempt: 1,
    started_at: new Date(Date.now() - 145_000).toISOString(),
    finished_at: null,
    input_tokens: 5200,
    output_tokens: 740,
    summary: null,
    error: null,
    activity: 'Enviado ao Hermes',
  };

  const reviewChangesRun = {
    id: 'run-408-1',
    role: 'reviewer',
    state: 'succeeded',
    provider: 'zai',
    model: 'glm-4.7',
    attempt: 1,
    started_at: ago(22),
    finished_at: ago(19),
    input_tokens: 4800,
    output_tokens: 920,
    summary: 'Encontrei um problema de validação de entrada e duas melhorias de clareza antes de aprovar o pull request. ' +
      'Os testes existentes passam, mas falta cobrir o caso de payload vazio e corrigir o tratamento de erro HTTP 400 na borda da API. ' +
      'Também recomendo simplificar o helper de formatação para evitar duplicação entre os módulos de relatório e exportação.',
    error: null,
    review: { decision: 'changes_requested', findings: { critical: 1, high: 1, medium: 2, low: 1 } },
  };

  const oldRun = {
    id: 'run-406-1',
    role: 'engineer',
    state: 'succeeded',
    provider: 'anthropic',
    model: 'claude-sonnet',
    attempt: 1,
    started_at: ago(50000),
    finished_at: ago(49980),
    input_tokens: 9100,
    output_tokens: 1800,
    summary: 'Migração concluída e publicada antes da ativação do histórico detalhado.',
    error: null,
  };

  const errTraceRun = {
    id: 'run-407-1',
    role: 'reviewer',
    state: 'failed',
    provider: 'z-ai',
    model: 'glm-4.7',
    attempt: 1,
    started_at: ago(14),
    finished_at: ago(12),
    input_tokens: 3400,
    output_tokens: 210,
    summary: null,
    error: 'Falha ao ler histórico do despachante para validar esta tela.',
    failure_kind: 'factory',
  };

  base.items = [
    {
      repo: 'octo-org/example',
      number: 401,
      title: 'Filtro de exportação por centro de custo',
      url: 'https://github.com/octo-org/example/issues/401',
      type: 'feature',
      stage: 'refining',
      priority: 'high',
      blocked: true,
      blocked_reason: 'A resposta do Lead foi rejeitada porque dois campos violaram o contrato.',
      sensitive: false,
      needs_owner: true,
      owner_action: 'unblock',
      created_at: ago(100),
      updated_at: ago(15),
      stage_since: ago(18),
      author: 'owner',
      pr: null,
      production_pr_url: null,
      run: rejectedRun,
      allowed_moves: ['backlog', 'ready'],
      body_markdown: 'Permitir filtrar a exportação mensal por centro de custo.',
      runs: [rejectedRun],
      events: [{ at: ago(15), kind: 'blocked', text: 'Resposta rejeitada na validação.', url: null }],
    },
    {
      repo: 'octo-org/example',
      number: 402,
      title: 'Reenvio automático de webhooks com backoff',
      url: 'https://github.com/octo-org/example/issues/402',
      type: 'improvement',
      stage: 'in-progress',
      priority: 'high',
      blocked: true,
      blocked_reason: 'Todos os provedores da cadeia atingiram o limite de cota.',
      sensitive: false,
      needs_owner: true,
      owner_action: 'unblock',
      created_at: ago(120),
      updated_at: ago(21),
      stage_since: ago(30),
      author: 'owner',
      pr: null,
      production_pr_url: null,
      run: quotaRun,
      allowed_moves: ['backlog', 'ready'],
      body_markdown: 'Reenviar webhooks com backoff exponencial até 5 tentativas.',
      runs: [quotaRun],
      events: [{ at: ago(21), kind: 'blocked', text: 'Cota esgotada em todos os provedores.', url: null }],
    },
    {
      repo: 'octo-org/example',
      number: 403,
      title: 'Validação de moeda estrangeira no pedido',
      url: 'https://github.com/octo-org/example/issues/403',
      type: 'bug',
      stage: 'in-progress',
      priority: 'medium',
      blocked: true,
      blocked_reason: 'Os testes da suíte principal falharam com exit code 2.',
      sensitive: false,
      needs_owner: true,
      owner_action: 'unblock',
      created_at: ago(180),
      updated_at: ago(27),
      stage_since: ago(40),
      author: 'owner',
      pr: null,
      production_pr_url: null,
      run: cmdFailRun,
      allowed_moves: ['backlog', 'ready'],
      body_markdown: 'Corrigir arredondamento ao converter moedas com 3 casas decimais.',
      runs: [cmdFailRun],
      events: [{ at: ago(27), kind: 'run_finished', text: 'engineer · failed', url: null }],
    },
    {
      repo: 'octo-org/example',
      number: 404,
      title: 'Reindexar buscas em lotes menores',
      url: 'https://github.com/octo-org/example/issues/404',
      type: 'tech-debt',
      stage: 'in-progress',
      priority: 'low',
      blocked: true,
      blocked_reason: 'A execução ultrapassou o limite de 60 minutos e foi interrompida.',
      sensitive: false,
      needs_owner: true,
      owner_action: 'unblock',
      created_at: ago(220),
      updated_at: ago(15),
      stage_since: ago(75),
      author: 'owner',
      pr: null,
      production_pr_url: null,
      run: timeoutRun,
      allowed_moves: ['backlog', 'ready'],
      body_markdown: 'Processar reindexação em lotes de 500 registros.',
      runs: [timeoutRun],
      events: [{ at: ago(15), kind: 'blocked', text: 'Tempo limite esgotado.', url: null }],
    },
    {
      repo: 'octo-org/example',
      number: 405,
      title: 'Execução ao vivo de busca avançada',
      url: 'https://github.com/octo-org/example/issues/405',
      type: 'feature',
      stage: 'in-progress',
      priority: 'high',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: false,
      owner_action: null,
      created_at: ago(60),
      updated_at: ago(1),
      stage_since: ago(10),
      author: 'owner',
      pr: null,
      production_pr_url: null,
      run: liveRun,
      allowed_moves: ['backlog'],
      body_markdown: 'Adicionar filtro combinado por data e categoria na busca.',
      runs: [liveRun],
      events: [{ at: ago(3), kind: 'run_started', text: 'engineer', url: null }],
    },
    {
      repo: 'octo-org/example',
      number: 406,
      title: 'Execução antiga sem histórico detalhado',
      url: 'https://github.com/octo-org/example/issues/406',
      type: 'improvement',
      stage: 'done',
      priority: 'low',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: false,
      owner_action: null,
      created_at: ago(50100),
      updated_at: ago(49980),
      stage_since: ago(49980),
      author: 'owner',
      pr: null,
      production_pr_url: null,
      run: oldRun,
      allowed_moves: [],
      body_markdown: 'Item concluído antes da existência do histórico passo a passo.',
      runs: [oldRun],
      events: [],
    },
    {
      repo: 'octo-org/example',
      number: 407,
      title: 'Item com falha no endpoint de histórico',
      url: 'https://github.com/octo-org/example/issues/407',
      type: 'bug',
      stage: 'review',
      priority: 'medium',
      blocked: true,
      blocked_reason: null,
      sensitive: false,
      needs_owner: true,
      owner_action: 'unblock',
      created_at: ago(90),
      updated_at: ago(12),
      stage_since: ago(20),
      author: 'owner',
      pr: null,
      production_pr_url: null,
      run: errTraceRun,
      allowed_moves: ['backlog'],
      body_markdown: 'Simula falha HTTP 502 ao carregar os passos da execução.',
      runs: [errTraceRun],
      events: [],
    },
    {
      repo: 'octo-org/example',
      number: 408,
      title: 'Revisão com ajustes pedidos por severidade',
      url: 'https://github.com/octo-org/example/issues/408',
      type: 'feature',
      stage: 'review',
      priority: 'high',
      blocked: false,
      blocked_reason: null,
      sensitive: false,
      needs_owner: false,
      owner_action: null,
      created_at: ago(80),
      updated_at: ago(19),
      stage_since: ago(25),
      author: 'owner',
      pr: {
        number: 210,
        url: 'https://github.com/octo-org/example/pull/210',
        checks: 'passing',
        review: 'changes_requested',
      },
      production_pr_url: null,
      run: reviewChangesRun,
      allowed_moves: ['backlog', 'in-progress'],
      body_markdown: 'Validação de entrada e melhorias sugeridas pelo Reviewer.',
      runs: [reviewChangesRun],
      events: [],
    },
  ];

  base.traces = {
    'octo-org/example#401:run-401-1': {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: stepAt(18, 0), kind: 'phase', status: 'ok', title: 'Na fila do despachante' },
        { seq: 2, at: stepAt(18, 5), kind: 'phase', status: 'ok', title: 'Enviado ao Hermes' },
        { seq: 3, at: stepAt(16, 10), kind: 'model', status: 'ok', title: 'Geração da especificação', provider: 'anthropic', model: 'claude-sonnet', duration_ms: 4820, input_tokens: 6420, output_tokens: 1890 },
        { seq: 4, at: stepAt(15, 30), kind: 'message', status: 'info', title: 'Resposta final do agente (rejeitada)', output: '{\n  "summary": "",\n  "acceptance_criteria": [\n    "Quando o usuário exportar os dados do relatório financeiro mensal com múltiplos filtros combinados de período, categoria, conta bancária, moeda e centro de custo..."\n  ]\n}' },
        { seq: 5, at: stepAt(15, 10), kind: 'phase', status: 'failed', title: 'Validando resposta' },
        { seq: 6, at: stepAt(15, 0), kind: 'error', status: 'failed', title: 'Formato da resposta rejeitado', output: 'acceptance_criteria[0]: tem 535 caracteres; o máximo é 500\nsummary: está vazio; informe um resumo curto da especificação' },
      ],
    },
    'octo-org/example#402:run-402-1': {
      available: true,
      live: false,
      truncated: false,
      diagnostics: 'provider fallback chain exhausted',
      steps: [
        { seq: 1, at: stepAt(25, 0), kind: 'phase', status: 'ok', title: 'Enviado ao Hermes' },
        { seq: 2, at: stepAt(24, 10), kind: 'model', status: 'failed', title: 'Tentativa em anthropic / claude-sonnet', provider: 'anthropic', model: 'claude-sonnet', duration_ms: 820, input_tokens: 5600, output_tokens: 0 },
        { seq: 3, at: stepAt(24, 11), kind: 'provider_switch', status: 'info', title: 'Trocou de anthropic para minimax por cota', provider: 'minimax', model: 'minimax-m2', output: 'HTTP 429: cota diária atingida no provedor anthropic.' },
        { seq: 4, at: stepAt(22, 0), kind: 'model', status: 'failed', title: 'Tentativa em minimax / minimax-m2', provider: 'minimax', model: 'minimax-m2', duration_ms: 910, input_tokens: 5600, output_tokens: 480 },
        { seq: 5, at: stepAt(21, 0), kind: 'error', status: 'failed', title: 'Cadeia de provedores sem cota', output: 'Todos os provedores configurados responderam HTTP 429 (cota esgotada).' },
      ],
    },
    'octo-org/example#403:run-403-1': {
      available: true,
      live: false,
      truncated: true,
      diagnostics: 'exit_code=2 tests_failed=3',
      steps: [
        { seq: 1, at: stepAt(32, 0), kind: 'phase', status: 'ok', title: 'Preparando checkout' },
        { seq: 2, at: stepAt(30, 12), kind: 'tool', status: 'ok', tool: 'terminal', title: 'Listar arquivos do módulo', command: 'ls -la src/orders/', output: 'currency.js\ntotals.js\nvalidators.js', exit_code: 0, duration_ms: 140 },
        { seq: 3, at: stepAt(28, 30), kind: 'tool', status: 'failed', tool: 'terminal', title: 'Executar suíte de testes', command: 'npm run test:unit -- --reporter=verbose --filter=currency-conversion-and-rounding-for-very-long-command-line-check-at-390px-viewport', output: `${Array.from({ length: 18 }, (_, i) => `[TEST ${i + 1}] ok currency_case_${i + 1}`).join('\n')}\n... [saída cortada no meio] ...\nFAIL currency_rounding_three_decimals: expected 10.125 got 10.13\nFAIL currency_negative_discount: expected -0.005 got -0.01\nSuperLongTokenWithoutSpaces_${'X'.repeat(220)}\nProcess exited with status 2`, exit_code: 2, duration_ms: 6340, truncated: true },
        { seq: 4, at: stepAt(27, 0), kind: 'error', status: 'failed', title: 'Execução encerrada com falha nos testes', output: 'Comando retornou exit code 2.' },
      ],
    },
    'octo-org/example#404:run-404-1': {
      available: true,
      live: false,
      truncated: false,
      diagnostics: 'SIGTERM sent after 3600s timeout\ncleanup completed in 4.2s',
      steps: [
        { seq: 1, at: stepAt(75, 0), kind: 'phase', status: 'ok', title: 'Enviado ao Hermes' },
        { seq: 2, at: stepAt(45, 0), kind: 'tool', status: 'ok', tool: 'terminal', title: 'Reindexar lote 1', command: 'node scripts/reindex.mjs --batch=1', output: 'Processed 500 records.', exit_code: 0, duration_ms: 18400 },
        { seq: 3, at: stepAt(15, 5), kind: 'phase', status: 'failed', title: 'Tempo limite atingido' },
        { seq: 4, at: stepAt(15, 0), kind: 'error', status: 'failed', title: 'Execução interrompida por timeout', output: 'Limite de 60 minutos atingido; sandbox encerrado com segurança.' },
      ],
    },
    'octo-org/example#405:run-405-1': {
      available: true,
      live: true,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: new Date(Date.now() - 140_000).toISOString(), kind: 'phase', status: 'ok', title: 'Na fila do despachante' },
        { seq: 2, at: new Date(Date.now() - 125_000).toISOString(), kind: 'phase', status: 'ok', title: 'Enviado ao Hermes' },
        { seq: 3, at: new Date(Date.now() - 95_000).toISOString(), kind: 'tool', status: 'ok', tool: 'terminal', title: 'Ler testes existentes', command: 'npm test -- --list', output: 'search.test.js\nfilters.test.js', exit_code: 0, duration_ms: 310 },
        { seq: 4, at: new Date(Date.now() - 35_000).toISOString(), kind: 'model', status: 'running', title: 'Escrevendo implementação do filtro', provider: 'anthropic', model: 'claude-sonnet', input_tokens: 5200, output_tokens: 740 },
      ],
    },
    'octo-org/example#406:run-406-1': {
      available: false,
      live: false,
      truncated: false,
      steps: [],
      diagnostics: '',
    },
    'octo-org/example#408:run-408-1': {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: stepAt(22, 0), kind: 'phase', status: 'ok', title: 'Enviado ao Hermes' },
        { seq: 2, at: stepAt(21, 0), kind: 'model', status: 'ok', title: 'Análise do diff', provider: 'zai', model: 'glm-4.7', duration_ms: 3400, input_tokens: 4800, output_tokens: 920 },
        { seq: 3, at: stepAt(19, 0), kind: 'phase', status: 'ok', title: 'Publicado no GitHub' },
      ],
    },
  };
  base.traceErrors = {
    'octo-org/example#407:run-407-1': { status: 502, error: 'Não foi possível ler o histórico no servidor agora.' },
  };
  return base;
}

function buildConflictScenario() {
  const base = buildDefaultScenario();
  base.forceConflictOnMove = true;
  return base;
}

// The agent runtime is configured: GET /api/v1/clis answers, and runs say which CLI did the work.
function buildRuntimeScenario() {
  const base = buildDefaultScenario();
  const entry = (cli, provider, model, extra = {}) => ({
    cli,
    provider,
    model,
    label: `${cli} (${model || 'padrão'})`,
    eligible: true,
    ...extra,
  });
  const options = [
    { cli: 'claude', label: 'Claude Code', providers: ['anthropic'] },
    { cli: 'codex', label: 'Codex', providers: ['openai'] },
    { cli: 'pi', label: 'pi', providers: ['zai', 'minimax', 'kilo'] },
    { cli: 'agy', label: 'agy', providers: ['google'] },
  ];
  const role = (id, label, entries, extra = {}) => ({
    role: id,
    label,
    version: 0,
    customized: false,
    changed_at: null,
    entries,
    default: entries.map(({ cli, provider, model }) => ({ cli, provider, model })),
    options,
    ...extra,
  });
  const cli = (id, label, extra = {}) => ({
    cli: id,
    label,
    version: '1.0.0',
    available: true,
    signed_in: true,
    checked_at: ago(12),
    check_ok: true,
    eligible: true,
    running: 0,
    max_runs: 3,
    ...extra,
  });
  base.clis = {
    enabled: true,
    warning: '',
    limits: { agent_changes: 4, task_tokens: 400000 },
    clis: [
      cli('claude', 'Claude Code', {
        signed_in: false,
        eligible: false,
        reason: 'Sem login válido. Renove o login no servidor.',
        renew_command: 'aitown agent login claude',
        renew_note: 'O comando roda no terminal da sua estação de trabalho.',
      }),
      cli('codex', 'Codex', {
        running: 1,
        renew_command: 'aitown agent login codex',
        renew_note: 'O comando roda no terminal da sua estação de trabalho.',
        models: [{ model: 'gpt-6.2-sol', ok: true, checked_at: ago(12) }],
      }),
      cli('pi', 'pi', { renew_note: 'O pi não tem login.' }),
      cli('agy', 'agy', { check_ok: false, eligible: false, reason: 'A verificação desta versão falhou.', check_error: 'sem resposta' }),
      cli('hermes', 'Hermes', { version: undefined, checked_at: undefined, max_runs: 0, renew_note: 'Os logins do Hermes são renovados no servidor.' }),
    ],
    roles: [
      role('engineer', 'Engineer', [
        entry('claude', 'anthropic', 'claude-sonnet-5-6', { eligible: false, reason: 'Sem login válido.' }),
        entry('codex', 'openai', 'gpt-6.2-sol'),
        entry('pi', 'zai', 'zai/glm-5.4', { warning: 'Este modelo ainda não foi testado nesta versão.' }),
      ]),
      role('reviewer', 'Reviewer', [entry('pi', 'zai', 'zai/glm-5.4'), entry('codex', 'openai', 'gpt-6.2-sol')]),
      role('lead', 'Lead', [entry('hermes', 'zai', 'glm-5.4'), entry('hermes', 'minimax', 'MiniMax-M4')], {
        options: [{ cli: 'hermes', label: 'Hermes', providers: ['zai', 'minimax', 'openai-codex'] }, ...options],
      }),
      role('housekeeper', 'Housekeeper', [entry('pi', 'zai', 'zai/glm-5.4'), entry('codex', 'openai', 'gpt-6.2-sol')]),
    ],
  };

  const item = base.items.find((i) => i.number === 101);
  const failed = {
    ...item.run,
    id: 'run-101-1',
    role: 'engineer',
    state: 'failed',
    cli: 'claude',
    provider: 'anthropic',
    model: 'claude-sonnet-5-6',
    error: 'O login do provedor foi recusado.',
    failure_kind: 'login',
    next_step: 'change',
    work_saved: true,
    work_note: 'O trabalho desta execução está guardado na branch.',
  };
  const takeover = {
    ...item.run,
    id: 'run-101-2',
    role: 'engineer',
    attempt: 2,
    cli: 'codex',
    provider: 'openai',
    model: 'gpt-6.2-sol',
    took_over_from: 'Claude Code (claude-sonnet-5-6)',
    takeover_reason: 'O login foi recusado.',
  };
  item.runs = [failed, takeover];
  item.run = takeover;
  return base;
}

// Orchestration: plans with parts, Lead turns, and the conversation with the owner.
function buildOrchestrationScenario() {
  const base = buildRuntimeScenario();
  const repo = 'octo-org/example';
  const agentSpec = (cli, provider, model) => ({ cli, provider, model });
  const branchUrl = (number, partId) => `https://github.com/${repo}/tree/factory/${number}-part-${partId}`;
  const makeRun = (id, role, state, startMins, endMins, opts = {}) => {
    const { extra, ...rest } = opts;
    return {
      id,
      role,
      state,
      provider: 'openai',
      model: 'gpt-6.2-sol',
      attempt: 1,
      started_at: ago(startMins),
      finished_at: endMins == null ? null : ago(endMins),
      input_tokens: 1000,
      output_tokens: 400,
      summary: null,
      error: null,
      ...rest,
      ...(extra || {}),
    };
  };
  const makePart = (id, title, task, files, acceptance, dependsOn, agent, tokenBudget, extra = {}) => ({
    id,
    title,
    task,
    files,
    acceptance,
    depends_on: dependsOn,
    agent,
    token_budget: tokenBudget,
    state: 'waiting',
    wait_reason: '',
    returns: 0,
    tokens: 0,
    runs: [],
    branch_url: '',
    decision: '',
    updated_at: ago(18),
    ...extra,
  });
  const makeMessage = (id, minsAgo, from, to, mode, text, state, runId = '') => ({
    id,
    at: ago(minsAgo),
    from,
    to,
    mode,
    text,
    state,
    ...(runId ? { run_id: runId } : {}),
  });
  const makeItem = (number, title, extra = {}) => ({
    repo,
    number,
    title,
    url: `https://github.com/${repo}/issues/${number}`,
    type: 'feature',
    stage: 'in-progress',
    priority: 'high',
    blocked: false,
    blocked_reason: null,
    sensitive: false,
    needs_owner: false,
    owner_action: null,
    created_at: ago(360),
    updated_at: ago(12),
    stage_since: ago(60),
    author: 'owner',
    pr: null,
    production_pr_url: null,
    run: null,
    allowed_moves: ['backlog', 'ready', 'review'],
    body_markdown: 'Relatório mensal com filtros ativos, exportação e conferência de totais.',
    work_status: { state: 'running', label: 'Agente trabalhando', since: ago(30) },
    runs: [],
    events: [{ at: ago(60), kind: 'moved', text: 'Item em desenvolvimento.', url: null }],
    ...extra,
  });

  const items = [];

  // 501: one part, waiting for approval.
  items.push(
    makeItem(501, 'Exportar extrato financeiro em CSV', {
      stage: 'refining',
      needs_owner: true,
      owner_action: 'approve_spec',
      allowed_moves: ['backlog', 'ready'],
      stage_since: ago(45),
      work_status: { state: 'waiting', wait_kind: 'owner', label: 'Aguardando você (aprovação)', since: ago(45) },
      plan: {
        contract:
          'A exportação grava CSV em UTF-8 com cabeçalho fixo data, descricao, valor. As rotas existentes não mudam.',
        parts: [
          makePart(
            'csv',
            'Exportar o extrato em CSV',
            'Criar a exportação do extrato filtrado em CSV UTF-8, mantendo os filtros ativos de período e categoria.',
            ['internal/export/**', 'web/handlers/export.go'],
            ['O arquivo sai em UTF-8 com cabeçalho data, descricao, valor.', 'Os filtros ativos são respeitados.', 'Um teste cobre o fuso local.'],
            [],
            agentSpec('codex', 'openai', 'gpt-6.2-sol'),
            60000,
            { updated_at: ago(18) },
          ),
        ],
        warnings: [],
        lead_turns: [
          {
            at: ago(25),
            source: 'turn',
            run_id: 'run-501-lead',
            summary: 'Especifiquei a exportação como uma única parte e pedi a aprovação do dono.',
            actions: [{ action: 'ask_owner', text: 'Confirme o plano de uma parte só antes de eu começar.' }],
          },
        ],
      },
      messages: [makeMessage('msg-501-1', 20, 'lead', 'owner', '', 'O plano está pronto para aprovação.', 'delivered')],
    }),
  );

  // 502: five parts with two levels, waiting for approval, with warnings and a refused action.
  items.push(
    makeItem(502, 'Relatório mensal com filtros combinados', {
      stage: 'refining',
      needs_owner: true,
      owner_action: 'approve_spec',
      allowed_moves: ['backlog', 'ready'],
      stage_since: ago(38),
      work_status: { state: 'waiting', wait_kind: 'owner', label: 'Aguardando você (aprovação)', since: ago(38) },
      plan: {
        contract:
          'Todas as partes usam o mesmo formato de linha do relatório: data, categoria, valor.\nA API expõe GET /reports/monthly?from=&to=&category= e devolve linhas já filtradas.',
        parts: [
          makePart(
            'api',
            'Criar a API de relatórios',
            'Criar GET /reports/monthly com os filtros de período e categoria.',
            ['internal/reports/**', 'internal/api/reports.go'],
            ['A rota aceita from, to e category.', 'Os filtros podem ser combinados.'],
            [],
            agentSpec('codex', 'openai', 'gpt-6.2-sol'),
            30000,
          ),
          makePart(
            'schema',
            'Criar o esquema de dados',
            'Adicionar o índice e o modelo das linhas do relatório mensal.',
            ['internal/db/**'],
            ['A consulta mensal usa o índice novo.', 'A migração é reversível.'],
            [],
            agentSpec('pi', 'zai', 'glm-5.4'),
            25000,
          ),
          makePart(
            'textos',
            'Revisar os textos da tela',
            'Ajustar os rótulos e mensagens da tela de relatórios em português simples.',
            ['web/dashboard/js/views/overview.js'],
            ['Nenhum texto usa termos técnicos.'],
            [],
            null,
            15000,
          ),
          makePart(
            'front',
            'Montar a tela do relatório',
            'Montar os filtros combinados e a tabela do relatório mensal.',
            ['web/dashboard/js/views/overview.js'],
            ['Os filtros combinados funcionam na tela.', 'O estado vazio explica o que fazer.'],
            ['api'],
            agentSpec('claude', 'anthropic', 'claude-sonnet-5-6'),
            40000,
          ),
          makePart(
            'testes',
            'Cobrir o relatório com testes',
            'Escrever testes de integração para filtros combinados e totais.',
            ['internal/reports/**', 'internal/reports/csv.go'],
            ['Os testes cobrem dois filtros juntos.', 'O total confere com as linhas exibidas.'],
            ['api', 'schema'],
            agentSpec('pi', 'zai', 'glm-5.4'),
            35000,
          ),
        ],
        warnings: [
          'As partes "api" e "testes" podem alterar os mesmos arquivos: internal/reports/** e internal/reports/csv.go.',
          'A parte "textos" não informa arquivo: o Lead deve confirmar onde as mensagens ficam.',
        ],
        lead_turns: [
          {
            at: ago(40),
            source: 'coordinator',
            run_id: 'run-502-lead-1',
            summary: 'Dividi a tarefa em cinco partes: três começam juntas e duas esperam a API e o esquema.',
            actions: [
              { action: 'assign', part: 'front', agent: agentSpec('claude', 'anthropic', 'claude-sonnet-5-6') },
              {
                action: 'assign',
                part: 'schema',
                agent: agentSpec('claude', 'anthropic', 'claude-sonnet-5-6'),
                refused: 'O agente escolhido não está disponível para o papel Engineer.',
              },
              { action: 'ask_owner', text: 'Confirme as cinco partes e o orçamento total antes de começar.' },
            ],
          },
          {
            at: ago(10),
            source: 'turn',
            run_id: 'run-502-lead-2',
            summary: 'Ajustei a ordem das partes para a API e o esquema rodarem antes da interface.',
            actions: [{ action: 'message', part: 'front', text: 'Aguarde a API ficar pronta antes de começar.' }],
          },
        ],
      },
      messages: [
        makeMessage('msg-502-1', 30, 'owner', 'lead', 'guide', 'Quero os testes de integração na segunda parte.', 'delivered'),
        makeMessage('msg-502-2', 15, 'lead', 'testes', 'guide', 'Inclua testes de integração no relatório mensal.', 'next_run'),
      ],
    }),
  );

  // 503: twenty parts across four levels, mixed states, runs, and a selected part with a run.
  const titles20 = [
    'Preparar os dados de vendas',
    'Normalizar categorias',
    'Somar os totais por mês',
    'Conferir moedas',
    'Limpar duplicidades',
    'Calcular o total por categoria',
    'Montar os quadros',
    'Exportar o resumo',
    'Conferir os descontos',
    'Agrupar por filial',
    'Montar a tabela mensal',
    'Gerar o PDF',
    'Desenhar os filtros',
    'Revisar o estado vazio',
    'Ajustar o texto do rodapé',
    'Conferir os totais gerais',
    'Validar o período',
    'Testar a exportação',
    'Montar a tela de detalhes',
    'Fechar a revisão final',
  ];
  const agents20 = [
    agentSpec('codex', 'openai', 'gpt-6.2-sol'),
    agentSpec('pi', 'zai', 'glm-5.4'),
    agentSpec('claude', 'anthropic', 'claude-sonnet-5-6'),
    null,
  ];
  const parts20 = [];
  for (let i = 1; i <= 20; i += 1) {
    const id = `p${String(i).padStart(2, '0')}`;
    const level = Math.floor((i - 1) / 5);
    const deps = level === 0 ? [] : [`p${String(Math.max(1, i - 5)).padStart(2, '0')}`];
    const extra = { updated_at: ago(14) };
    if (i === 1) {
      extra.state = 'joined';
      extra.tokens = 12000;
      extra.runs = [
        makeRun('run-503-1', 'engineer', 'succeeded', 55, 40, {
          cli: 'codex',
          provider: 'openai',
          model: 'gpt-6.2-sol',
          input_tokens: 9000,
          output_tokens: 3000,
          summary: 'Parte de vendas pronta com testes passando.',
        }),
      ];
      extra.branch_url = branchUrl(503, id);
      extra.decision = 'Parte unida à branch da tarefa.';
    } else if (i === 2) {
      extra.state = 'joined';
      extra.tokens = 8000;
      extra.runs = [
        makeRun('run-503-2', 'engineer', 'succeeded', 50, 36, {
          cli: 'pi',
          provider: 'zai',
          model: 'glm-5.4',
          summary: 'Categorias normalizadas.',
        }),
      ];
      extra.branch_url = branchUrl(503, id);
      extra.decision = 'Parte unida sem conflitos.';
    } else if (i === 3) {
      extra.state = 'running';
      extra.tokens = 3000;
      extra.runs = [
        makeRun('run-503-3', 'engineer', 'running', 8, null, {
          cli: 'pi',
          provider: 'zai',
          model: 'glm-5.4',
          input_tokens: 2200,
          output_tokens: 800,
          activity: 'Rodando go test ./internal/reports/...',
        }),
      ];
      extra.branch_url = branchUrl(503, id);
      extra.decision = 'Parte liberada para execução.';
    } else if (i === 4) {
      extra.state = 'delivered';
      extra.tokens = 14000;
      extra.runs = [
        makeRun('run-503-4', 'engineer', 'succeeded', 38, 20, {
          cli: 'codex',
          provider: 'openai',
          model: 'gpt-6.2-sol',
          input_tokens: 10000,
          output_tokens: 4000,
          summary: 'Relatório mensal pronto com testes passando.',
        }),
      ];
      extra.branch_url = branchUrl(503, id);
      extra.decision = 'Recebi a entrega e estou revisando.';
    } else if (i === 5) {
      extra.state = 'queued';
      extra.wait_reason = 'no_room';
      extra.decision = 'Aguardando memória livre para começar.';
    } else if (i === 6) {
      extra.state = 'accepted';
      extra.tokens = 9000;
      extra.runs = [
        makeRun('run-503-6', 'engineer', 'succeeded', 32, 18, {
          cli: 'codex',
          provider: 'openai',
          model: 'gpt-6.2-sol',
          summary: 'Total por categoria conferido.',
        }),
      ];
      extra.branch_url = branchUrl(503, id);
      extra.decision = 'Aceitei a parte; ela entra na união depois das anteriores.';
    } else if (i === 7) {
      extra.state = 'running';
      extra.tokens = 4000;
      extra.runs = [
        makeRun('run-503-7', 'engineer', 'running', 5, null, {
          cli: 'codex',
          provider: 'openai',
          model: 'gpt-6.2-sol',
          input_tokens: 2600,
          output_tokens: 1400,
          activity: 'Gerando os quadros do relatório…',
        }),
      ];
      extra.branch_url = branchUrl(503, id);
      extra.decision = 'Parte em execução.';
    } else if (i === 8) {
      extra.decision = 'Aguarda a parte 03 ficar pronta.';
    }
    parts20.push(
      makePart(
        id,
        `Parte ${String(i).padStart(2, '0')}: ${titles20[i - 1]}`,
        `Executar a etapa "${titles20[i - 1]}" do relatório mensal, dentro do contrato das partes.`,
        [`internal/reports/part${String(i).padStart(2, '0')}.go`],
        ['A parte compila e passa nos testes próprios.', 'O contrato das partes é respeitado.'],
        deps,
        agents20[(i - 1) % agents20.length],
        20000 + ((i % 4) * 5000),
        extra,
      ),
    );
  }
  items.push(
    makeItem(503, 'Relatório mensal em vinte partes', {
      stage: 'in-progress',
      plan: {
        contract:
          'Todas as partes usam o mesmo formato de linha do relatório: data, categoria, valor. Nenhuma parte altera o esquema depois de unido.',
        parts: parts20,
        warnings: ['As partes 19 e 20 podem alterar o mesmo arquivo: internal/reports/monthly.go.'],
        lead_turns: [
          {
            at: ago(70),
            source: 'turn',
            run_id: 'run-503-lead-1',
            summary: 'Dividi o relatório mensal em vinte partes em quatro ondas.',
            actions: [
              { action: 'accept', part: 'p01' },
              { action: 'accept', part: 'p02' },
              { action: 'message', part: 'p03', text: 'Priorize os testes de integração.' },
            ],
          },
          {
            at: ago(12),
            source: 'turn',
            run_id: 'run-503-lead-2',
            summary: 'Aceitei a parte 06 e mantive as demais em espera até as anteriores serem unidas.',
            actions: [{ action: 'accept', part: 'p06' }],
          },
        ],
      },
      messages: [
        makeMessage('msg-503-1', 6, 'owner', 'p03', 'guide', 'Foque nos testes de integração antes de entregar.', 'sent', 'run-503-3'),
        makeMessage('msg-503-2', 18, 'lead', 'p04', 'guide', 'A entrega está boa; aguarde a revisão.', 'delivered'),
      ],
    }),
  );

  // 504: a failed part.
  items.push(
    makeItem(504, 'Migrar o relatório antigo', {
      stage: 'in-progress',
      work_status: { state: 'waiting', wait_kind: 'owner', label: 'Aguardando você', since: ago(8) },
      plan: {
        contract: 'A migração converte os relatórios antigos para o formato novo sem perder linhas.',
        parts: [
          makePart(
            'base',
            'Preparar a base da migração',
            'Criar a leitura dos arquivos antigos.',
            ['internal/migrate/**'],
            ['A leitura aceita o formato antigo.'],
            [],
            agentSpec('codex', 'openai', 'gpt-6.2-sol'),
            30000,
            {
              state: 'joined',
              tokens: 11000,
              runs: [
                makeRun('run-504-0', 'engineer', 'succeeded', 70, 50, {
                  cli: 'codex',
                  provider: 'openai',
                  model: 'gpt-6.2-sol',
                  summary: 'Leitura dos arquivos antigos pronta.',
                }),
              ],
              branch_url: branchUrl(504, 'base'),
              decision: 'Parte unida à branch da tarefa.',
            },
          ),
          makePart(
            'migracao',
            'Converter os relatórios antigos',
            'Converter cada relatório antigo para o formato novo, corrigindo o fuso das datas.',
            ['internal/migrate/**', 'internal/migrate/dates.go'],
            ['Todas as linhas antigas aparecem no formato novo.', 'As datas respeitam o fuso local.'],
            ['base'],
            agentSpec('claude', 'anthropic', 'claude-sonnet-5-6'),
            50000,
            {
              state: 'failed',
              tokens: 48000,
              returns: 3,
              runs: [
                makeRun('run-504-1', 'engineer', 'failed', 30, 8, {
                  cli: 'claude',
                  provider: 'anthropic',
                  model: 'claude-sonnet-5-6',
                  input_tokens: 36000,
                  output_tokens: 12000,
                  summary: 'Tentei ajustar a migração, mas os testes continuam falhando no fuso local.',
                  error: 'O agente não entregou a parte depois de três voltas.',
                  failure_kind: 'agent',
                }),
              ],
              branch_url: branchUrl(504, 'migracao'),
              decision: 'Devolvi a parte duas vezes; na terceira volta ela falhou e aguarda sua decisão.',
            },
          ),
        ],
        warnings: [],
        lead_turns: [
          {
            at: ago(9),
            source: 'turn',
            run_id: 'run-504-lead-1',
            summary: 'Devolvi a migração para ajustes duas vezes; agora a parte falhou.',
            actions: [
              { action: 'return', part: 'migracao', text: 'Corrija o fuso antes de rodar os testes.' },
              { action: 'ask_owner', text: 'A migração falhou depois de três voltas. Quer tentar de novo ou cancelar a parte?' },
            ],
          },
        ],
      },
      messages: [
        makeMessage('msg-504-1', 12, 'owner', 'migracao', 'guide', 'Rode os testes de fuso antes de entregar.', 'next_run'),
        makeMessage('msg-504-2', 8, 'agent', 'owner', '', 'Ainda não consegui corrigir o fuso; os testes falham.', 'delivered', 'run-504-1'),
      ],
    }),
  );

  // 505: a conflict while joining a part.
  items.push(
    makeItem(505, 'Unir o relatório com o painel', {
      stage: 'in-progress',
      work_status: { state: 'running', label: 'Agente trabalhando', since: ago(6) },
      plan: {
        contract: 'A tela usa a mesma chave de categoria da API. Nenhuma parte muda a chave.',
        parts: [
          makePart(
            'api',
            'Publicar a API do relatório',
            'Publicar GET /reports/monthly.',
            ['internal/reports/**'],
            ['A rota responde em até 2 s.'],
            [],
            agentSpec('codex', 'openai', 'gpt-6.2-sol'),
            30000,
            {
              state: 'joined',
              tokens: 9500,
              runs: [
                makeRun('run-505-0', 'engineer', 'succeeded', 45, 25, {
                  cli: 'codex',
                  provider: 'openai',
                  model: 'gpt-6.2-sol',
                  summary: 'API do relatório publicada.',
                }),
              ],
              branch_url: branchUrl(505, 'api'),
              decision: 'Parte unida à branch da tarefa.',
            },
          ),
          makePart(
            'web',
            'Montar o painel do relatório',
            'Montar a tela que consome a API do relatório.',
            ['internal/reports/csv.go', 'web/dashboard/js/views/overview.js'],
            ['A tela mostra os filtros e os totais.'],
            ['api'],
            agentSpec('pi', 'zai', 'glm-5.4'),
            35000,
            {
              state: 'joining',
              tokens: 18000,
              runs: [
                makeRun('run-505-1', 'engineer', 'running', 6, null, {
                  cli: 'pi',
                  provider: 'zai',
                  model: 'glm-5.4',
                  input_tokens: 12000,
                  output_tokens: 6000,
                  activity: 'Resolvendo conflito de merge em internal/reports/csv.go',
                }),
              ],
              branch_url: branchUrl(505, 'web'),
              decision: 'A parte entrou em conflito ao unir; um Engineer está resolvendo no checkout.',
            },
          ),
          makePart(
            'docs',
            'Documentar o relatório',
            'Documentar os filtros e a exportação do relatório.',
            ['docs/report.md'],
            ['A documentação tem um exemplo por filtro.'],
            ['web'],
            null,
            15000,
          ),
        ],
        warnings: ['Conflito ao unir a parte "web" em internal/reports/csv.go; um Engineer está resolvendo.'],
        lead_turns: [
          {
            at: ago(7),
            source: 'turn',
            run_id: 'run-505-lead-1',
            summary: 'A parte web entrou em conflito ao unir com a API; abri um Engineer para resolver.',
            actions: [
              { action: 'accept', part: 'api' },
              {
                action: 'stop',
                part: 'api',
                text: 'Pare a parte da API.',
                refused: 'A parte já foi unida e não pode ser parada.',
              },
              { action: 'message', part: 'web', text: 'Resolva o conflito mantendo a chave da API.' },
            ],
          },
        ],
      },
      messages: [
        makeMessage('msg-505-1', 6, 'lead', 'web', 'guide', 'Resolva o conflito mantendo a chave da API.', 'sent', 'run-505-1'),
      ],
    }),
  );

  // 506: a waiting part with the reason shown.
  items.push(
    makeItem(506, 'Fechar o mês com gráficos', {
      stage: 'in-progress',
      plan: {
        contract: 'As três partes do gráfico usam o mesmo eixo de datas do relatório.',
        parts: [
          makePart(
            'coleta',
            'Coletar os dados do mês',
            'Coletar os lançamentos do mês atual.',
            ['internal/reports/collect.go'],
            ['Os lançamentos do mês atual chegam completos.'],
            [],
            agentSpec('codex', 'openai', 'gpt-6.2-sol'),
            40000,
            {
              state: 'running',
              tokens: 15000,
              runs: [
                makeRun('run-506-1', 'engineer', 'running', 7, null, {
                  cli: 'codex',
                  provider: 'openai',
                  model: 'gpt-6.2-sol',
                  input_tokens: 9000,
                  output_tokens: 6000,
                  activity: 'Coletando dados do mês…',
                }),
              ],
              branch_url: branchUrl(506, 'coleta'),
              decision: 'Parte em execução.',
            },
          ),
          makePart(
            'calculo',
            'Calcular os totais do gráfico',
            'Calcular os totais por categoria para o gráfico.',
            ['internal/reports/chart.go'],
            ['Cada barra mostra o total da categoria.'],
            [],
            agentSpec('pi', 'zai', 'glm-5.4'),
            30000,
            {
              state: 'queued',
              wait_reason: 'no_room',
              decision: 'Aguardando vaga de memória para começar.',
            },
          ),
          makePart(
            'grafico',
            'Desenhar o gráfico na tela',
            'Desenhar o gráfico com os totais calculados.',
            ['web/dashboard/js/views/metrics.js'],
            ['O gráfico aparece depois dos totais prontos.'],
            ['calculo'],
            null,
            20000,
            { decision: 'Aguarda o cálculo dos totais.' },
          ),
        ],
        warnings: [],
        lead_turns: [
          {
            at: ago(10),
            source: 'turn',
            run_id: 'run-506-lead-1',
            summary: 'Coloquei a coleta em execução; o cálculo espera memória livre e o gráfico espera o cálculo.',
            actions: [{ action: 'message', part: 'coleta', text: 'Priorize o mês atual.' }],
          },
        ],
      },
      messages: [makeMessage('msg-506-1', 9, 'owner', 'calculo', 'guide', 'Assim que começar, use a moeda do pedido.', 'next_run')],
    }),
  );

  // 507: long texts everywhere.
  const longText =
    'A conferência precisa comparar cada linha do relatório com o total do mês e mostrar uma explicação curta quando os números não fecharem. ';
  const longTask = `${longText.repeat(4)}Ao final, a parte deve registrar o que comparou e o que ficou pendente para a revisão.`;
  const longContract = `${longText.repeat(5)}Todas as partes seguem este mesmo contrato sem alterar o formato das linhas.`;
  const longDecision = `${longText.repeat(2)}Decidi manter a conferência em partes separadas para facilitar a revisão e pedi testes com dois filtros combinados.`;
  const longSummary = `${longText.repeat(2)}Separei o motor e a conferência em duas partes nesta rodada.`;
  const longRefusal = `${longText.repeat(2)}O agente pedido não estava disponível para o papel Engineer e a ação foi recusada.`;
  items.push(
    makeItem(507, 'Reescrever o motor de relatórios com filtros combinados e conferência de totais', {
      stage: 'in-progress',
      work_status: { state: 'waiting', wait_kind: 'owner', label: 'Aguardando revisão', since: ago(15) },
      body_markdown: longTask,
      plan: {
        contract: longContract,
        parts: [
          makePart(
            'motor',
            'Reescrever o motor de relatórios com suporte a filtros combinados, exportação e conferência de totais',
            longTask,
            ['internal/reports/engine.go', 'internal/reports/engine_test.go', 'internal/reports/filters/**'],
            [
              'Os filtros de período e categoria funcionam juntos em qualquer combinação.',
              'A exportação mantém o cabeçalho e o fuso local.',
              `${longText}O total conferido aparece no rodapé.`,
            ],
            [],
            agentSpec('codex', 'openai', 'gpt-6.2-sol'),
            80000,
            {
              state: 'delivered',
              tokens: 42000,
              branch_url: branchUrl(507, 'motor'),
              runs: [
                makeRun('run-507-1', 'engineer', 'succeeded', 40, 15, {
                  cli: 'codex',
                  provider: 'openai',
                  model: 'gpt-6.2-sol',
                  input_tokens: 28000,
                  output_tokens: 14000,
                  summary: longTask,
                }),
              ],
              decision: longDecision,
            },
          ),
          makePart(
            'conferencia',
            'Conferir os totais do relatório com uma explicação para cada diferença encontrada',
            `${longText.repeat(3)}A parte deve mostrar uma explicação curta e um resumo para o dono.`,
            ['internal/reports/check.go', 'internal/reports/check_test.go'],
            ['Cada diferença encontrada tem uma explicação curta.', `${longText}O resumo final lista quantas linhas conferiram.`],
            ['motor'],
            agentSpec('pi', 'zai', 'glm-5.4'),
            60000,
            {
              state: 'waiting',
              decision: longDecision,
            },
          ),
        ],
        warnings: [
          `${longText}As partes "motor" e "conferencia" podem alterar o mesmo arquivo: internal/reports/engine.go.`,
          'A parte "conferencia" depende da "motor" e não começa antes de a entrega ser aceita.',
        ],
        lead_turns: [
          {
            at: ago(20),
            source: 'turn',
            run_id: 'run-507-lead-1',
            summary: longSummary,
            actions: [
              { action: 'accept', part: 'motor' },
              { action: 'assign', part: 'conferencia', agent: agentSpec('claude', 'anthropic', 'claude-sonnet-5-6'), refused: longRefusal },
              { action: 'message', part: 'conferencia', text: longTask },
            ],
          },
        ],
      },
      messages: [
        makeMessage('msg-507-1', 35, 'owner', 'motor', 'guide', longTask, 'delivered'),
        makeMessage('msg-507-2', 10, 'agent', 'owner', '', `${longText.repeat(3)}A entrega está pronta para revisão.`, 'sent', 'run-507-1'),
      ],
    }),
  );

  // 508: no plan, conversation in every delivery state.
  items.push(
    makeItem(508, 'Conferir o cabeçalho do CSV exportado', {
      stage: 'in-progress',
      work_status: { state: 'waiting', wait_kind: 'owner', label: 'Aguardando revisão', since: ago(15) },
      run: makeRun('run-508-1', 'engineer', 'succeeded', 45, 20, {
        cli: 'codex',
        provider: 'openai',
        model: 'gpt-6.2-sol',
        input_tokens: 8200,
        output_tokens: 3100,
        summary: 'Ajustei o cabeçalho do CSV e os testes passaram.',
      }),
      runs: [
        makeRun('run-508-1', 'engineer', 'succeeded', 45, 20, {
          cli: 'codex',
          provider: 'openai',
          model: 'gpt-6.2-sol',
          input_tokens: 8200,
          output_tokens: 3100,
          summary: 'Ajustei o cabeçalho do CSV e os testes passaram.',
        }),
      ],
      messages: [
        makeMessage('msg-508-1', 50, 'owner', 'engineer', 'guide', 'Rode os testes de integração antes de entregar.', 'delivered'),
        makeMessage('msg-508-2', 40, 'owner', 'engineer', 'guide', 'Também confira o fuso de São Paulo.', 'sent'),
        makeMessage('msg-508-3', 35, 'lead', 'engineer', 'guide', 'O dono pediu atenção ao fuso.', 'next_run'),
        makeMessage('msg-508-4', 30, 'owner', 'lead', 'pause', 'Pare e ajuste o escopo do relatório.', 'not_delivered'),
        makeMessage('msg-508-5', 25, 'owner', 'engineer', 'adjust', 'Depois de entregar, ajuste o cabeçalho do CSV.', 'next_run'),
        makeMessage('msg-508-6', 20, 'agent', 'owner', '', 'Os testes de integração passaram; o fuso ainda falha em um caso.', 'delivered', 'run-508-1'),
        makeMessage('msg-508-7', 15, 'lead', 'owner', '', 'Pedi ao Engineer que ajuste o fuso.', 'delivered'),
        makeMessage('msg-508-8', 10, 'factory', 'lead', '', 'O Engineer entregou a branch.', 'delivered'),
      ],
    }),
  );

  base.items = items;
  base.traces = {
    [`${repo}#503:run-503-1`]: {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: ago(52), kind: 'phase', status: 'info', title: 'Preparando a parte de vendas' },
        { seq: 2, at: ago(46), kind: 'tool', status: 'ok', tool: 'terminal', title: 'Rodar testes da parte', command: 'go test ./internal/reports/...', output: 'ok', exit_code: 0, duration_ms: 1800 },
        { seq: 3, at: ago(41), kind: 'message', status: 'info', title: 'Resumo final', output: 'Parte de vendas pronta com testes passando.' },
      ],
    },
    [`${repo}#503:run-503-3`]: {
      available: true,
      live: true,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: ago(8), kind: 'phase', status: 'info', title: 'Preparando os dados de vendas' },
        { seq: 2, at: ago(6), kind: 'tool', status: 'running', tool: 'terminal', title: 'Rodar testes do relatório', command: 'go test ./internal/reports/...', output: '' },
      ],
    },
    [`${repo}#503:run-503-4`]: {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: ago(34), kind: 'phase', status: 'info', title: 'Montar o relatório mensal' },
        { seq: 2, at: ago(24), kind: 'tool', status: 'ok', tool: 'terminal', title: 'Rodar testes do relatório', command: 'go test ./internal/reports/...', output: 'ok', exit_code: 0, duration_ms: 1600 },
        { seq: 3, at: ago(21), kind: 'message', status: 'info', title: 'Resumo final', output: 'Relatório mensal pronto com testes passando.' },
      ],
    },
    [`${repo}#504:run-504-1`]: {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: ago(28), kind: 'phase', status: 'info', title: 'Ajustar o fuso da migração' },
        { seq: 2, at: ago(14), kind: 'tool', status: 'failed', tool: 'terminal', title: 'Rodar testes de fuso', command: 'go test ./internal/migrate/...', output: '--- FAIL: TestConvertDate (0.02s)\n    dates_test.go:42: esperado 21:00, obtido 00:00', exit_code: 1, duration_ms: 2100 },
        { seq: 3, at: ago(9), kind: 'error', status: 'failed', title: 'Parte não entregue', output: 'O agente não entregou a parte depois de três voltas.' },
      ],
    },
    [`${repo}#505:run-505-1`]: {
      available: true,
      live: true,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: ago(5), kind: 'phase', status: 'ok', title: 'Iniciar união da parte' },
        { seq: 2, at: ago(4), kind: 'error', status: 'failed', title: 'Conflito de merge', output: 'Conflito em internal/reports/csv.go na linha 42.' },
        { seq: 3, at: ago(2), kind: 'phase', status: 'running', title: 'Resolver conflito no checkout' },
      ],
    },
    [`${repo}#506:run-506-1`]: {
      available: true,
      live: true,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: ago(6), kind: 'phase', status: 'ok', title: 'Coletar lançamentos do mês' },
        { seq: 2, at: ago(3), kind: 'tool', status: 'running', tool: 'terminal', title: 'Consultar vendas do mês', command: 'go run ./cmd/collect --month current', output: 'Coletando 1.240 lançamentos…' },
      ],
    },
    [`${repo}#507:run-507-1`]: {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: ago(38), kind: 'phase', status: 'info', title: 'Reescrever o motor de relatórios' },
        { seq: 2, at: ago(16), kind: 'message', status: 'info', title: 'Resumo final', output: longTask },
      ],
    },
    [`${repo}#508:run-508-1`]: {
      available: true,
      live: false,
      truncated: false,
      diagnostics: '',
      steps: [
        { seq: 1, at: ago(43), kind: 'phase', status: 'info', title: 'Ajustar o cabeçalho do CSV' },
        { seq: 2, at: ago(30), kind: 'tool', status: 'ok', tool: 'terminal', title: 'Rodar testes', command: 'go test ./internal/export/...', output: 'ok', exit_code: 0, duration_ms: 1200 },
        { seq: 3, at: ago(21), kind: 'message', status: 'info', title: 'Resumo final', output: 'Ajustei o cabeçalho do CSV e os testes passaram.' },
      ],
    },
  };
  return base;
}

// Health of the factory itself (GET /api/v1/health/factory).
function buildHealth(name) {
  const ago = (hours) => new Date(Date.now() - hours * 3600_000).toISOString();
  const unknown = {
    feed_known: false, feed_at: null, open: [], repaired: [], cases: [], waiting: [],
    solved_alone_30d: null, solved_since: null,
    investigator: { available: false, reason: 'O repositório da factory não está configurado.', used_today: 0, per_day: 3 },
  };
  if (name === 'empty' || name === 'error') return unknown;
  const hostile = '<img src=x onerror="window.__xss=1"> javascript:alert(1)';
  const text = (normal) => (name === 'malicious' ? `${hostile} ${normal}` : normal);
  return {
    feed_known: true,
    feed_at: ago(0.01),
    open: [
      {
        fingerprint: 'aaaa000000000001', kind: 'health', title: text('hermes parou'), since: ago(5),
        detail: 'O reparo automático desistiu depois de 3 tentativa(s). Aconteceu 4 vezes em 7 dias.', tasks: [],
        investigation: 'diagnosed', can_investigate: true,
      },
      {
        fingerprint: 'aaaa000000000002', kind: 'health', title: 'O certificado precisa de atenção', since: ago(1),
        detail: 'Não há reparo automático para este problema.', tasks: [], investigation: '', can_investigate: true,
      },
      {
        fingerprint: 'aaaa000000000003', kind: 'stop', title: 'Tarefa parada: A factory falhou durante a execução', since: ago(2),
        detail: '1 tarefa(s) parada(s) por esta causa.', tasks: [{ repo: 'octo-org/example', number: 102 }],
        investigation: 'running', can_investigate: false,
      },
    ],
    repaired: [
      { id: 'container-stopped:sandbox-broker', code: 'container-stopped', target: 'sandbox-broker', title: 'sandbox-broker parou', repair: 'restart', repair_text: 'serviço reiniciado', at: ago(20) },
      { id: 'disk', code: 'disk', target: '', title: 'O disco está quase cheio', repair: 'prune', repair_text: 'cache antigo removido', at: ago(200) },
    ],
    cases: [
      {
        fingerprint: 'aaaa000000000001', title: text('hermes parou'), status: 'diagnosed', started_at: ago(3),
        diagnosis: {
          cause: text('O reparo reinicia o serviço antes de o volume estar pronto, então ele cai de novo.'),
          evidence: [{ where: 'nodes/bright/watchdog/repair.go:42', detail: text('Não espera o volume antes do restart.') }],
          confidence: 'high', fix: 'changed', fix_summary: 'Esperar o volume antes de reiniciar o serviço.',
          owner_action: 'Revise o pull request e faça o merge se concordar.', tests_run: [],
        },
        failure: '', not_published: '', pull_url: name === 'malicious' ? 'javascript:alert(1)' : 'https://github.com/octo-org/factory/pull/41',
        pull_closed: false, open: true, can_investigate: true,
      },
      {
        fingerprint: 'aaaa000000000004', title: 'Há pouca memória livre', status: 'diagnosed', started_at: ago(50),
        diagnosis: {
          cause: 'Não ficou claro o que consumiu a memória.', evidence: [], confidence: 'low', fix: 'none', fix_summary: '',
          owner_action: 'Acompanhe o uso de memória do servidor.', tests_run: [],
        },
        failure: '', not_published: 'Confiança baixa: só o diagnóstico.', pull_url: '', pull_closed: false, open: false, can_investigate: false,
      },
    ],
    waiting: [
      {
        fingerprint: 'aaaa000000000001', title: text('hermes parou'), action: 'Revise o pull request e faça o merge se concordar.',
        pull_url: 'https://github.com/octo-org/factory/pull/41',
      },
      { fingerprint: 'aaaa000000000002', title: 'O certificado precisa de atenção', action: 'Confira o servidor: não há reparo automático.', pull_url: '' },
    ],
    solved_alone_30d: 2,
    solved_since: ago(300),
    investigator: { available: true, reason: '', used_today: 2, per_day: 3 },
  };
}

export function createScenarioState(name = 'default') {
  return { ...buildScenario(name), health: buildHealth(name) };
}

function buildScenario(name) {
  switch (name) {
    case 'empty':
      return clone(buildEmptyScenario());
    case 'orchestration':
      return clone(buildOrchestrationScenario());
    case 'task':
      return clone(buildTaskScenario(buildRuntimeScenario()));
    case 'many':
      return clone(buildManyScenario());
    case 'error':
      return clone(buildErrorScenario());
    case 'malicious':
      return clone(buildMaliciousScenario());
    case 'conflict':
      return clone(buildConflictScenario());
    case 'history':
      return clone(buildHistoryScenario());
    case 'traces':
      return clone(buildTracesScenario());
    case 'agents-read': {
      const fixture = buildRuntimeScenario();
      fixture.clis.warning = 'Aviso do runtime';
      fixture.clis.roles[0].review_warning = 'Poucos revisores independentes de OpenAI.';
      fixture.clis.roles[0].entries[0].good_at = ['testes', '<img src=x onerror=alert(1)>'];
      fixture.clis.roles[1].review_warning = 'Poucos revisores independentes de OpenAI.';
      return clone(fixture);
    }
    case 'runtime':
      return clone(buildRuntimeScenario());
    case 'default':
    default:
      return clone(buildDefaultScenario());
  }
}
