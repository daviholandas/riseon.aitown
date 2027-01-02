import { NO_DATA, formatDateTime, sanitizeSingleLine, sanitizeText, type TaskDetail } from '../../../js/app/shell.js';
import { t } from '../../i18n';
import { Chip } from '../../ui/parts';
import {
  MESSAGE_MODE_LABELS,
  MESSAGE_STATE_LABELS,
  MESSAGE_STATE_TONES,
  messageFromLabel,
  messageToLabel,
  sortedMessages,
} from '../messages';

const FROM_CLASSES: Record<string, string> = {
  owner: 'conv-item-owner',
  lead: 'conv-item-lead',
  agent: 'conv-item-agent',
  factory: 'conv-item-factory',
};

export function Conversation({ task }: { task: TaskDetail }) {
  const list = sortedMessages(task.messages);
  const countLabel = t(list.length === 1 ? 'conversation.countOne' : 'conversation.countMany', {
    count: String(list.length),
  });

  return (
    <section className="af-card" aria-labelledby="conversation-heading">
      <div className="af-row task-section-head">
        <h2 id="conversation-heading" className="task-section-title af-display">
          {t('conversation.title')}
        </h2>
        <span className="task-section-count af-mono">{countLabel}</span>
      </div>

      {list.length === 0 ? (
        <p className="task-empty af-mono">{t('conversation.empty')}</p>
      ) : (
        <ol className="conv-list">
          {list.map((message) => {
            const stateLabel = MESSAGE_STATE_LABELS[message.state] ?? (message.state ? sanitizeSingleLine(message.state) : NO_DATA);
            const stateTone = MESSAGE_STATE_TONES[message.state];
            const modeLabel = message.mode ? MESSAGE_MODE_LABELS[message.mode] : undefined;
            const fromClass = FROM_CLASSES[message.from] ?? '';
            return (
              <li
                key={message.id}
                className={fromClass ? `conv-item ${fromClass}` : 'conv-item'}
                data-message-id={message.id || ''}
              >
                <div className="conv-head">
                  <strong className="conv-author">{messageFromLabel(message.from)}</strong>
                  <span className="conv-route af-mono">{`→ ${messageToLabel(message.to, task.plan)}`}</span>
                  {modeLabel && <Chip>{modeLabel}</Chip>}
                  <time className="conv-time af-mono" dateTime={message.at || ''}>
                    {formatDateTime(message.at)}
                  </time>
                  <Chip tone={stateTone}>{stateLabel}</Chip>
                </div>
                <p className="conv-text">{sanitizeText(message.text || '')}</p>
              </li>
            );
          })}
        </ol>
      )}
    </section>
  );
}
