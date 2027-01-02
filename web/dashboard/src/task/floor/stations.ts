import {
  agentLabel,
  agentText,
  layoutPlanParts,
  partWaitLines,
  roleLabel,
  runCurrentActivity,
  sanitizeSingleLine,
  shortenRunSummary,
  type Part,
  type PartState,
  type ReviewStatus,
  type Run,
  type TaskDetail,
} from '../../../js/app/shell.js';
import { t } from '../../i18n';
import type { Tone } from '../../ui/parts';
import { PART_STATES } from '../parts';

export interface Station {
  id: string;
  code: string;
  title: string;
  kind: 'part' | 'gate';
  state: PartState;
  label: string;
  tone?: Tone;
  doing: string;
  disagreement?: string;
  agent: string;
  role: string;
  startedAt: string | null;
  finishedAt: string | null;
  dependsOn: string[];
  runId: string | null;
  run: Run | null;
  level: number;
  slot: number;
  levelSize: number;
}

function lastRun(runs: Run[] | undefined): Run | null {
  if (!Array.isArray(runs) || runs.length === 0) return null;
  return runs[runs.length - 1] || null;
}

function partDoing(part: Part, task: TaskDetail, run: Run | null): string {
  const waits = partWaitLines(part, task, task.plan);
  if (part.state === 'running' && run) return runCurrentActivity(run);
  if ((part.state === 'waiting' || part.state === 'queued') && waits.length > 0) return waits.join(' · ');
  if (part.state === 'failed' && run?.error) return sanitizeSingleLine(run.error, 220);
  if (part.decision) return sanitizeSingleLine(part.decision, 220);
  if (part.state === 'joining' && run?.activity) return sanitizeSingleLine(run.activity, 220);
  if (run?.summary && (part.state === 'accepted' || part.state === 'joined' || part.state === 'delivered')) {
    return shortenRunSummary(run.summary, 180).text;
  }
  return sanitizeSingleLine(part.task || '', 220);
}

function taskOnlyState(task: TaskDetail, run: Run | null): PartState {
  if (task.closed) return task.closed.outcome === 'cancelled' ? 'cancelled' : 'accepted';
  if (task.blocked) return 'failed';
  if (run?.state === 'running') return 'running';
  if (run?.state === 'queued') return 'queued';
  if (run?.state === 'failed') return 'failed';
  if (task.stage === 'done') return 'accepted';
  if (run?.state === 'succeeded' && (task.stage === 'review' || task.stage === 'pull-request' || task.stage === 'staging')) {
    return 'delivered';
  }
  return 'waiting';
}

function reviewStateToPart(state: ReviewStatus['state'] | undefined): PartState {
  if (state === 'approved') return 'accepted';
  if (state === 'changes_requested') return 'returned';
  if (state === 'running') return 'running';
  return 'waiting';
}

function reviewerRunState(run: Run): PartState {
  if (run.state === 'running') return 'running';
  if (run.state === 'queued') return 'queued';
  if (run.state === 'failed') return 'failed';
  if (run.state === 'succeeded') {
    const decision = run.review?.decision;
    if (decision === 'approved' || decision === 'approve') return 'accepted';
    if (decision === 'changes_requested' || decision === 'request_changes') return 'returned';
    return 'delivered';
  }
  return 'waiting';
}

function buildGateStation(opts: {
  id: string;
  code: string;
  title: string;
  review: ReviewStatus | null;
  run: Run | null;
  task: TaskDetail;
  dependsOn: string[];
  depNames: string[];
  level: number;
  slot: number;
  levelSize: number;
  disagreement?: string;
}): Station {
  const { id, code, title, review, run, task, dependsOn, depNames, level, slot, levelSize, disagreement } = opts;

  let st: PartState = 'waiting';
  if (review) {
    st = reviewStateToPart(review.state);
  } else if (run) {
    st = reviewerRunState(run);
  } else if (task.stage === 'review' && task.pr?.checks === 'failing') {
    st = 'failed';
  } else if (task.merged || task.stage === 'done') {
    st = 'accepted';
  }

  const meta = PART_STATES[st];
  let doing = '';
  if (st === 'running') {
    doing = run ? runCurrentActivity(run) : t('floor.reviewRunning');
  } else if (st === 'accepted') {
    doing = t('floor.reviewApproved');
  } else if (st === 'returned') {
    doing = t('floor.reviewChanges');
  } else if (st === 'failed') {
    doing = run?.error ? sanitizeSingleLine(run.error, 200) : t('floor.reviewFailed');
  } else {
    doing = depNames.length > 0
      ? t('floor.reviewWaiting', { deps: depNames.join(', ') })
      : t('floor.reviewWaitingEmpty');
  }

  const agent = review?.agent
    ? sanitizeSingleLine(review.agent)
    : run
      ? sanitizeSingleLine(agentText(run))
      : agentLabel(null);

  return {
    id,
    code,
    title,
    kind: 'gate',
    state: st,
    label: meta ? t(meta.label) : st,
    tone: disagreement ? 'warn' : meta?.tone,
    doing,
    disagreement,
    agent,
    role: roleLabel('reviewer'),
    startedAt: run?.started_at || null,
    finishedAt: run?.finished_at || null,
    dependsOn,
    runId: review?.run_id || run?.id || null,
    run,
    level,
    slot,
    levelSize,
  };
}

export function taskStations(task: TaskDetail): Station[] {
  const parts = Array.isArray(task.plan?.parts) ? task.plan!.parts!.filter((p): p is Part => Boolean(p && p.id)) : [];
  const allRuns = Array.isArray(task.runs) ? task.runs : [];
  const stations: Station[] = [];
  let sinkIds: string[] = [];
  let nextLevel = 1;

  if (parts.length > 0) {
    const columns = layoutPlanParts(parts);
    const idSet = new Set(parts.map((p) => p.id));
    let seq = 1;
    columns.forEach((col, level) => {
      col.forEach((part, slot) => {
        const run = lastRun(part.runs);
        const meta = PART_STATES[part.state];
        stations.push({
          id: part.id,
          code: `P${seq++}`,
          title: sanitizeSingleLine(part.title || part.id),
          kind: 'part',
          state: part.state,
          label: meta ? t(meta.label) : part.state,
          tone: meta?.tone,
          doing: partDoing(part, task, run),
          agent: run ? sanitizeSingleLine(agentText(run)) : agentLabel(part.agent),
          role: roleLabel(run?.role || 'engineer'),
          startedAt: run?.started_at || null,
          finishedAt: run?.finished_at || null,
          dependsOn: (Array.isArray(part.depends_on) ? part.depends_on : []).filter((d) => idSet.has(d)),
          runId: run?.id || null,
          run,
          level,
          slot,
          levelSize: col.length,
        });
      });
    });

    const dependedUpon = new Set<string>();
    for (const st of stations) {
      for (const dep of st.dependsOn) dependedUpon.add(dep);
    }
    sinkIds = stations.filter((st) => !dependedUpon.has(st.id)).map((st) => st.id);
    if (sinkIds.length === 0 && stations.length > 0) sinkIds = [stations[stations.length - 1].id];
    nextLevel = columns.length;
  } else {
    const workRuns = allRuns.filter((r) => r.role !== 'reviewer');
    const run = (task.run && task.run.role !== 'reviewer' ? task.run : lastRun(workRuns)) || null;
    const st = taskOnlyState(task, run);
    const meta = PART_STATES[st];
    const doing = st === 'running' && run
      ? runCurrentActivity(run)
      : st === 'failed' && (task.blocked_reason || run?.error)
        ? sanitizeSingleLine(task.blocked_reason || run?.error || '', 220)
        : run?.summary
          ? shortenRunSummary(run.summary, 180).text
          : sanitizeSingleLine(task.title, 220);

    stations.push({
      id: 'task',
      code: 'P1',
      title: sanitizeSingleLine(task.title),
      kind: 'part',
      state: st,
      label: meta ? t(meta.label) : st,
      tone: meta?.tone,
      doing,
      agent: run ? sanitizeSingleLine(agentText(run)) : agentLabel(null),
      role: roleLabel(run?.role || 'engineer'),
      startedAt: run?.started_at || null,
      finishedAt: run?.finished_at || null,
      dependsOn: [],
      runId: run?.id || null,
      run,
      level: 0,
      slot: 0,
      levelSize: 1,
    });
    sinkIds = ['task'];
    nextLevel = 1;
  }

  const byId = new Map(stations.map((s) => [s.id, s]));
  const depNames = sinkIds.map((id) => byId.get(id)?.code || id);

  const reviews = Array.isArray(task.reviews) ? task.reviews : [];
  const reviewerRuns = allRuns.filter((r) => r.role === 'reviewer');
  const isSensitiveGate = Boolean(task.sensitive) || reviews.some((r) => r.kind === 'behavior' || r.kind === 'security');

  if (isSensitiveGate) {
    const beh = reviews.find((r) => r.kind === 'behavior') || null;
    const sec = reviews.find((r) => r.kind === 'security') || null;
    const behRun = (beh?.run_id ? allRuns.find((r) => r.id === beh.run_id) : null) || reviewerRuns.find((r) => r.review_kind === 'behavior') || null;
    const secRun = (sec?.run_id ? allRuns.find((r) => r.id === sec.run_id) : null) || reviewerRuns.find((r) => r.review_kind === 'security') || null;

    const behSt = beh ? reviewStateToPart(beh.state) : behRun ? reviewerRunState(behRun) : 'waiting';
    const secSt = sec ? reviewStateToPart(sec.state) : secRun ? reviewerRunState(secRun) : 'waiting';
    const disagree =
      (behSt === 'accepted' && secSt === 'returned') ||
      (behSt === 'returned' && secSt === 'accepted');
    const disagreement = disagree ? t('floor.reviewsDisagree') : undefined;

    stations.push(
      buildGateStation({
        id: 'qa-behavior',
        code: 'QA1',
        title: t('floor.reviewBehavior'),
        review: beh,
        run: behRun,
        task,
        dependsOn: sinkIds,
        depNames,
        level: nextLevel,
        slot: 0,
        levelSize: 2,
        disagreement,
      }),
      buildGateStation({
        id: 'qa-security',
        code: 'QA2',
        title: t('floor.reviewSecurity'),
        review: sec,
        run: secRun,
        task,
        dependsOn: sinkIds,
        depNames,
        level: nextLevel,
        slot: 1,
        levelSize: 2,
        disagreement,
      }),
    );
  } else {
    const full = reviews.find((r) => r.kind === 'full') || reviews[0] || null;
    const fullRun = (full?.run_id ? allRuns.find((r) => r.id === full.run_id) : null) || lastRun(reviewerRuns);
    stations.push(
      buildGateStation({
        id: 'qa',
        code: 'QA',
        title: t('floor.qaGate'),
        review: full,
        run: fullRun,
        task,
        dependsOn: sinkIds,
        depNames,
        level: nextLevel,
        slot: 0,
        levelSize: 1,
      }),
    );
  }

  return stations;
}
