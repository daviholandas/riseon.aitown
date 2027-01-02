// The mock of the actions of a task besides moving it: internal/dispatch return.go, task_*.go, readiness.go and
// division.go. It answers with the same shapes and the same refusals.

const ROUTE = /^\/api\/v1\/items\/([^/]+)\/([^/]+)\/(\d+)(?:\/(return|refine|archive|unarchive|follow-up|readiness\/answers|division|parts\/([^/]+)\/agent))?$/;
const METHODS = {
  return: 'POST', refine: 'POST', archive: 'POST', unarchive: 'POST', 'follow-up': 'POST', 'readiness/answers': 'POST', division: 'PUT', agent: 'PUT',
};
const SPEC = '\n\n<!-- aitown:lead-spec -->\n';

export async function handleTaskRequest(ctx) {
  const { req, res, pathname, db, sendJson, readJsonBody, checkWriteHeaders, actionControl, contentVersion, stripDetailFields, broadcastBoard } = ctx;
  db.archive ||= [];
  if (req.method === 'GET' && pathname === '/api/v1/archive') {
    sendJson(res, 200, { items: db.archive });
    return true;
  }
  const match = pathname.match(ROUTE);
  if (!match) return false;
  const action = match[5] ? 'agent' : match[4] || { PATCH: 'edit', DELETE: 'delete' }[req.method];
  if (!action || (METHODS[action] && METHODS[action] !== req.method)) return false;
  if (!checkWriteHeaders(req)) {
    sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
    return true;
  }
  const repo = `${decodeURIComponent(match[1])}/${decodeURIComponent(match[2])}`;
  const number = Number(match[3]);
  const same = (it) => it.repo === repo && it.number === number;
  const body = (await readJsonBody(req)) || {};
  actionControl.count += 1;
  if (actionControl.delayMs > 0) await new Promise((r) => setTimeout(r, actionControl.delayMs));
  if (actionControl.errorStatus > 0) {
    sendJson(res, actionControl.errorStatus, { error: actionControl.errorMessage || 'Erro simulado na ação.' });
    return true;
  }

  if (action === 'unarchive') {
    const entry = db.archive.find(same);
    if (!entry) {
      sendJson(res, 404, { error: 'Task arquivada não encontrada.' });
      return true;
    }
    db.archive = db.archive.filter((it) => it !== entry);
    db.items.push({ ...entry.item, allowed_actions: ['archive'] });
    broadcastBoard();
    sendJson(res, 200, stripDetailFields(entry.item));
    return true;
  }

  const item = db.items.find(same);
  if (!item) {
    sendJson(res, 404, { error: 'Issue não encontrada.' });
    return true;
  }
  const now = new Date().toISOString();
  const refuse = (status, error) => sendJson(res, status, { error, item: stripDetailFields(item) });
  const answer = (status = 200) => {
    item.updated_at = now;
    broadcastBoard();
    sendJson(res, status, stripDetailFields(item));
  };
  const stale = () => body.content_version !== contentVersion(item);
  const allowed = (name) => (item.allowed_actions || []).includes(name);

  switch (action) {
    case 'return': {
      const reason = String(body.reason || '').trim();
      if (!reason || reason.length > 2000) return sendJson(res, 400, { error: 'Informe o motivo da devolução (entre 1 e 2000 caracteres).' }), true;
      if (body.from !== item.stage || !(item.allowed_returns || []).includes(body.to)) return refuse(409, 'Esta devolução não é permitida agora.'), true;
      const round = (item.round || 1) + 1;
      item.rounds = [
        ...(item.rounds || []).map((r) => (r.ended_at ? r : { ...r, ended_at: now, outcome: 'returned' })),
        { number: round, started_at: now, runs: 0, tokens: 0, duration_hours: 0, origin: { reason, from: item.stage, to: body.to, keep_code: body.keep_code !== false, actor: 'owner', source: 'dashboard' } },
      ];
      Object.assign(item, { stage: body.to, stage_since: now, round, owner_turn: body.to === 'refining', needs_owner: body.to === 'refining', owner_action: null, allowed_returns: [], blocked: false, blocked_reason: null, problem: null });
      return answer(202), true;
    }
    case 'refine':
      if (item.stage !== 'refining' || !item.owner_turn) return refuse(409, 'Esta task não está aguardando pedido de refinamento.'), true;
      Object.assign(item, { owner_turn: false, needs_owner: false, readiness: { state: 'checking', rounds: 0 } });
      return answer(202), true;
    case 'edit': {
      if (!allowed('edit')) return refuse(409, 'Devolva a task para editar'), true;
      if (stale()) return refuse(409, 'O texto da task mudou no GitHub. Leia a versão atual antes de editar.'), true;
      if (body.title !== undefined && !String(body.title).trim()) return sendJson(res, 400, { error: 'O título não pode ficar vazio.' }), true;
      const [description, after] = (item.body_markdown || '').split(SPEC);
      if (body.specification !== undefined && after === undefined) return refuse(409, 'Esta task ainda não tem especificação.'), true;
      const cut = after === undefined ? -1 : after.search(/<!-- aitown:(division|plan) -->\n/);
      const tail = cut < 0 ? '' : after.slice(cut);
      const spec = cut < 0 ? after : after.slice(0, cut);
      item.title = body.title ?? item.title;
      item.body_markdown = (body.description ?? description) + (after === undefined ? '' : SPEC + (body.specification ?? spec) + tail);
      return answer(), true;
    }
    case 'archive':
      db.items = db.items.filter((it) => it !== item);
      db.archive.unshift({ ...stripDetailFields(item), outcome: item.stage === 'done' ? 'completed' : 'cancelled', archived_at: now, archived_reason: body.reason || '', archived_by: 'owner', item });
      broadcastBoard();
      return sendJson(res, 200, db.archive[0]), true;
    case 'delete':
      if (body.confirm !== String(number)) return sendJson(res, 400, { error: 'Digite o número da task para confirmar a exclusão.' }), true;
      if (!allowed('delete')) return refuse(409, 'Uma task que já foi executada só pode ser arquivada'), true;
      if (stale()) return refuse(409, 'O texto da task mudou no GitHub. Leia a versão atual antes de excluir.'), true;
      db.items = db.items.filter((it) => it !== item);
      broadcastBoard();
      return sendJson(res, 200, { deleted: true, repo, number }), true;
    case 'follow-up': {
      if (!allowed('follow_up')) return refuse(409, 'Só é possível criar um acompanhamento a partir de uma task em Concluído.'), true;
      if (!String(body.title || '').trim()) return sendJson(res, 400, { error: 'Informe o título.' }), true;
      const created = {
        ...item, number: 900 + db.items.length, title: body.title, type: body.type, priority: body.priority, sensitive: Boolean(body.sensitive), stage: 'backlog',
        body_markdown: `Continuação de #${number}\n\n${body.body || ''}`, pr: null, merged: false, closed: null, run: null, runs: [], metrics: null, rounds: [],
        allowed_moves: ['refining'], allowed_actions: ['edit', 'archive', 'delete'], created_at: now, work_status: { state: 'idle', label: 'Parada', since: now },
        related: [{ repo, number, title: item.title, url: item.url, relation: 'origin' }],
      };
      item.related = [...(item.related || []), { repo, number: created.number, title: created.title, url: created.url, relation: 'follow_up' }];
      db.items.unshift(created);
      broadcastBoard();
      return sendJson(res, 201, stripDetailFields(created)), true;
    }
    case 'readiness/answers': {
      const open = item.readiness?.questions || [];
      if (stale()) return refuse(409, 'O texto da task mudou. Leia a versão atual antes de responder.'), true;
      const answers = body.answers || [];
      if (answers.length !== open.length || !open.every((q) => answers.some((a) => a.id === q.id && String(a.answer).trim()))) {
        return sendJson(res, 400, { error: 'Responda todas as perguntas desta rodada juntas.' }), true;
      }
      item.readiness = { ...item.readiness, state: 'checking', questions: [], missing: [], answers: [...(item.readiness.answers || []), ...answers.map((a) => ({ ...a, at: now }))] };
      Object.assign(item, { needs_owner: false, owner_action: null });
      return answer(), true;
    }
    case 'division':
      if (!item.division?.editable) return refuse(409, 'A escolha de divisão não pode mudar depois que o primeiro Engineer começou.'), true;
      item.division = { ...item.division, mode: body.mode, agents: body.agents || [] };
      return answer(), true;
    case 'agent': {
      const part = item.plan?.parts.find((p) => p.id === decodeURIComponent(match[5]));
      if (!part) return sendJson(res, 404, { error: 'Parte não encontrada.' }), true;
      if (item.owner_action !== 'approve_spec') return refuse(409, 'O agente de uma parte só pode ser alterado enquanto o plano aguarda aprovação.'), true;
      part.agent = body.cli ? body : null;
      return answer(), true;
    }
    default:
      return false;
  }
}
