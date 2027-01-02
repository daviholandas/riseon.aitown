import type { PartState } from '../../js/app/shell.js';
import type { MessageKey } from '../i18n';
import type { Tone } from '../ui/parts';

// How each state of a part shows on the floor and in the lists: the words and the colors of the prototype.
export const PART_STATES: Record<PartState, { label: MessageKey; tone?: Tone }> = {
  waiting: { label: 'part.waiting' },
  queued: { label: 'part.queued' },
  running: { label: 'part.running', tone: 'plasma' },
  delivered: { label: 'part.delivered', tone: 'plasma' },
  returned: { label: 'part.returned', tone: 'warn' },
  accepted: { label: 'part.accepted', tone: 'acid' },
  joining: { label: 'part.joining', tone: 'warn' },
  joined: { label: 'part.joined', tone: 'acid' },
  failed: { label: 'part.failed', tone: 'crit' },
  cancelled: { label: 'part.cancelled' },
};
