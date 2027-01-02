import type { Preparation, PrepareChoices } from '../../../js/app/shell.js';

export interface Draft {
  choices: PrepareChoices;
  imagesText: string;
  sensitiveText: string;
  previewSignature: string;
}
const drafts = new Map<string, Draft>();
export function draftFor(prep: Preparation): Draft {
  let draft = drafts.get(prep.id);
  if (!draft) {
    const src = prep.choices;
    draft = {
      choices: {
        kind: src?.kind || 'service',
        delivery: src?.delivery || 'none',
        commands: { restore: '', build: '', lint: '', test: '', integration: '', bundle: '', ...src?.commands },
        sensitive_paths: src?.sensitive_paths || ['mise.toml'],
        codeowner: src?.codeowner || (prep.owner_handle ? `@${prep.owner_handle}` : ''),
        factory_ci_repo: src?.factory_ci_repo || prep.factory_ci_repo || '',
        factory_ci_sha: src?.factory_ci_sha || prep.factory_ci_sha || '',
        conflict_resolutions: { ...src?.conflict_resolutions },
      },
      imagesText: (src?.images || []).map((i) => `${i.name}|${i.dockerfile}|${i.context}`).join('\n'),
      sensitiveText: (src?.sensitive_paths || ['mise.toml']).join('\n'),
      previewSignature: '',
    };
    if (prep.preview) draft.previewSignature = JSON.stringify(payload(draft));
    drafts.set(prep.id, draft);
  }
  return draft;
}
export function payload(draft: Draft): PrepareChoices {
  const images = draft.imagesText
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean)
    .map((line) => {
      const [name = '', dockerfile = '', context = '.'] = line.split('|').map((part) => part.trim());
      return { name, dockerfile, context };
    });
  return {
    ...draft.choices,
    images: draft.choices.delivery === 'compose' ? images : [],
    sensitive_paths: draft.sensitiveText
      .split('\n')
      .map((v) => v.trim())
      .filter(Boolean),
  };
}
