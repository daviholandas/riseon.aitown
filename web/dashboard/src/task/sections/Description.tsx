import { useEffect, useRef } from 'react';
import {
  NO_DATA,
  actions,
  formatDateTime,
  formatNullable,
  renderSafeMarkdown,
  safeHttpsUrl,
  sanitizeSingleLine,
  sanitizeText,
  state,
  type TaskDetail,
} from '../../../js/app/shell.js';
import { t, type MessageKey } from '../../i18n';
import { Chip } from '../../ui/parts';

const PLAN_BLOCK_RE = /\n?<!-- aitown:plan -->[\s\S]*?<!-- \/aitown:plan -->\n?/g;

const RELATION_LABELS: Record<string, MessageKey> = {
  follow_up: 'desc.relation.follow_up',
  origin: 'desc.relation.origin',
};

function stripPlanBlock(markdown: string): string {
  return markdown.replace(PLAN_BLOCK_RE, '\n');
}

export function Description({ task }: { task: TaskDetail }) {
  const cleaned = sanitizeText(stripPlanBlock(task.body_markdown || ''));
  const hasBody = cleaned.trim().length > 0;
  const mdRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const node = mdRef.current;
    if (!node) return;
    if (hasBody) {
      node.replaceChildren(renderSafeMarkdown(cleaned));
    } else {
      node.replaceChildren();
    }
  }, [cleaned, hasBody]);

  const related = Array.isArray(task.related) ? task.related : [];
  const boardItems = state.board.data?.items ?? [];

  return (
    <div className="af-stack">
      <section className="af-card" aria-labelledby="desc-heading">
        <div className="af-row task-section-head">
          <h2 id="desc-heading" className="task-section-title af-display">
            {t('desc.title')}
          </h2>
        </div>

        <div className="desc-meta af-mono">
          <span>{t('desc.author', { value: sanitizeSingleLine(formatNullable(task.author)) })}</span>
          <span>{t('desc.created', { value: formatDateTime(task.created_at) })}</span>
          <span>{t('desc.updated', { value: formatDateTime(task.updated_at) })}</span>
          <span>{t('desc.stageSince', { value: formatDateTime(task.stage_since) })}</span>
        </div>

        <div ref={mdRef} className="markdown-body desc-body" hidden={!hasBody} />
        {!hasBody && <p className="task-empty af-mono">{NO_DATA}</p>}
      </section>

      {related.length > 0 && (
        <section className="af-card" aria-labelledby="related-heading">
          <div className="af-row task-section-head">
            <h2 id="related-heading" className="task-section-title af-display">
              {t('desc.relatedTitle')}
            </h2>
          </div>
          <ul className="desc-related-list">
            {related.map((rel) => {
              const key = `${rel.repo}#${rel.number}`;
              const onBoard = boardItems.some((it) => it.repo === rel.repo && it.number === rel.number);
              const safeUrl = safeHttpsUrl(rel.url);
              const relationKey = RELATION_LABELS[rel.relation];
              const label = sanitizeSingleLine(`#${rel.number} · ${rel.title}`);
              return (
                <li key={`${rel.relation}:${key}`} className="desc-related-item">
                  <Chip>{relationKey ? t(relationKey) : sanitizeSingleLine(rel.relation)}</Chip>
                  {onBoard ? (
                    <button
                      type="button"
                      className="af-btn af-btn-xs desc-related-link"
                      data-focus-key={`related:${key}`}
                      onClick={() => actions.openItem(rel.repo, rel.number)}
                    >
                      {label}
                    </button>
                  ) : safeUrl ? (
                    <a
                      className="af-btn af-btn-xs desc-related-link"
                      href={safeUrl}
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      {label}
                    </a>
                  ) : (
                    <span className="desc-related-text">{label}</span>
                  )}
                </li>
              );
            })}
          </ul>
        </section>
      )}
    </div>
  );
}
