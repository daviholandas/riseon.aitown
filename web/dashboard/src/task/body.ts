const SPEC_MARKER = '\n\n<!-- aitown:lead-spec -->\n';
const SPEC_LINE = '<!-- aitown:lead-spec -->';
const GENERATED_MARKERS = ['<!-- aitown:division -->\n', '<!-- aitown:plan -->\n'];
const BLOCK_PAIRS = [
  ['<!-- aitown:division -->', '<!-- /aitown:division -->'],
  ['<!-- aitown:plan -->', '<!-- /aitown:plan -->'],
] as const;

export const RESERVED_MARKERS = [
  SPEC_LINE,
  '<!-- aitown:division -->',
  '<!-- /aitown:division -->',
  '<!-- aitown:plan -->',
  '<!-- /aitown:plan -->',
] as const;

// Mirrors splitTaskBody in internal/dispatch/task_edit.go so generated blocks are never shown or sent.
export function splitTaskBody(body: string): { description: string; spec: string; hasSpec: boolean } {
  let idx = body.indexOf(SPEC_MARKER);
  let source = body;
  if (idx < 0) {
    source = body.replaceAll('\r\n', '\n');
    idx = source.indexOf(SPEC_MARKER);
    if (idx < 0) return { description: body, spec: '', hasSpec: false };
  }
  const description = source.slice(0, idx);
  const after = source.slice(idx + SPEC_MARKER.length);
  let cut = after.length;
  for (const marker of GENERATED_MARKERS) {
    const pos = after.indexOf(marker);
    if (pos >= 0 && pos < cut) cut = pos;
  }
  return { description, spec: after.slice(0, cut), hasSpec: true };
}

// stripGeneratedBlocks drops only the factory's own exact marker lines and closed division/plan blocks.
// Any other HTML comment stays visible as text, and an unclosed opening marker keeps its text visible.
export function stripGeneratedBlocks(body: string): string {
  const lines = body.replaceAll('\r\n', '\n').split('\n');
  const out: string[] = [];
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i];
    if (line === SPEC_LINE) continue;
    const pair = BLOCK_PAIRS.find(([open]) => open === line);
    if (pair) {
      const closeIdx = lines.indexOf(pair[1], i + 1);
      if (closeIdx >= 0) {
        i = closeIdx;
        continue;
      }
    }
    out.push(line);
  }
  return out.join('\n').replace(/\n{3,}/g, '\n\n').trim();
}
