// Small, safe Markdown-to-DOM renderer.
// Never uses innerHTML. Treats all raw HTML as plain text.
// Only https:// links become clickable anchors.

import { safeHttpsUrl } from './format.js';

/**
 * Renders untrusted Markdown into a DocumentFragment using DOM nodes only.
 * Supported subset: headings (#..###), paragraphs, unordered/ordered lists,
 * blockquotes, fenced code blocks, inline code, bold, italic, strikethrough,
 * and https:// links.
 */
export function renderSafeMarkdown(text, doc = document) {
  const frag = doc.createDocumentFragment();
  if (typeof text !== 'string' || !text.trim()) {
    return frag;
  }

  const lines = text.replace(/\r\n?/g, '\n').split('\n');
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];

    // Blank line
    if (!line.trim()) {
      i += 1;
      continue;
    }

    // Fenced code block ```
    if (/^\s*```/.test(line)) {
      const codeLines = [];
      i += 1;
      while (i < lines.length && !/^\s*```/.test(lines[i])) {
        codeLines.push(lines[i]);
        i += 1;
      }
      if (i < lines.length) i += 1; // closing ```
      const pre = doc.createElement('pre');
      pre.className = 'md-pre';
      const code = doc.createElement('code');
      code.textContent = codeLines.join('\n');
      pre.appendChild(code);
      frag.appendChild(pre);
      continue;
    }

    // Heading (#, ##, ###) -> map to h3, h4, h5 so we don't break page heading hierarchy
    const headingMatch = line.match(/^\s*(#{1,3})\s+(.+)$/);
    if (headingMatch) {
      const level = headingMatch[1].length;
      const tag = level === 1 ? 'h3' : level === 2 ? 'h4' : 'h5';
      const h = doc.createElement(tag);
      h.className = `md-h md-h${level}`;
      appendInline(h, headingMatch[2].trim(), doc);
      frag.appendChild(h);
      i += 1;
      continue;
    }

    // Blockquote
    if (/^\s*>\s?/.test(line)) {
      const quoteLines = [];
      while (i < lines.length && /^\s*>\s?/.test(lines[i])) {
        quoteLines.push(lines[i].replace(/^\s*>\s?/, ''));
        i += 1;
      }
      const bq = doc.createElement('blockquote');
      bq.className = 'md-quote';
      const p = doc.createElement('p');
      appendInline(p, quoteLines.join(' '), doc);
      bq.appendChild(p);
      frag.appendChild(bq);
      continue;
    }

    // Unordered list
    if (/^\s*[-*]\s+/.test(line)) {
      const ul = doc.createElement('ul');
      ul.className = 'md-list';
      while (i < lines.length && /^\s*[-*]\s+/.test(lines[i])) {
        const li = doc.createElement('li');
        appendInline(li, lines[i].replace(/^\s*[-*]\s+/, ''), doc);
        ul.appendChild(li);
        i += 1;
      }
      frag.appendChild(ul);
      continue;
    }

    // Ordered list
    if (/^\s*\d+\.\s+/.test(line)) {
      const ol = doc.createElement('ol');
      ol.className = 'md-list';
      while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
        const li = doc.createElement('li');
        appendInline(li, lines[i].replace(/^\s*\d+\.\s+/, ''), doc);
        ol.appendChild(li);
        i += 1;
      }
      frag.appendChild(ol);
      continue;
    }

    // Paragraph (collect consecutive non-special lines)
    const paraLines = [];
    while (
      i < lines.length &&
      lines[i].trim() &&
      !/^\s*(```|#{1,3}\s|>\s?|[-*]\s+|\d+\.\s+)/.test(lines[i])
    ) {
      paraLines.push(lines[i]);
      i += 1;
    }
    const p = doc.createElement('p');
    p.className = 'md-p';
    appendInline(p, paraLines.join('\n'), doc);
    frag.appendChild(p);
  }

  return frag;
}

// Tokenize inline markdown safely without backtracking hazards.
const INLINE_RE = /(`[^`\n]+`)|(\[([^\]\n]+)\]\(([^)\s]+)\))|(\*\*([^*\n]+)\*\*)|(~~([^~\n]+)~~)|(\*([^*\n]+)\*)/g;

function appendInline(parent, text, doc) {
  let lastIndex = 0;
  INLINE_RE.lastIndex = 0;
  let match;

  while ((match = INLINE_RE.exec(text)) !== null) {
    if (match.index > lastIndex) {
      appendTextWithBreaks(parent, text.slice(lastIndex, match.index), doc);
    }

    if (match[1]) {
      // Inline code
      const code = doc.createElement('code');
      code.className = 'md-code';
      code.textContent = match[1].slice(1, -1);
      parent.appendChild(code);
    } else if (match[2]) {
      // Link [label](url)
      const label = match[3];
      const rawUrl = match[4];
      const safeUrl = safeHttpsUrl(rawUrl);
      if (safeUrl) {
        const a = doc.createElement('a');
        a.href = safeUrl;
        a.target = '_blank';
        a.rel = 'noopener noreferrer';
        a.className = 'md-link';
        a.textContent = label;
        parent.appendChild(a);
      } else {
        // Unsafe link protocol: render inert plain text
        const span = doc.createElement('span');
        span.className = 'md-blocked-link';
        span.textContent = `${label} (link bloqueado)`;
        parent.appendChild(span);
      }
    } else if (match[5]) {
      const strong = doc.createElement('strong');
      strong.textContent = match[6];
      parent.appendChild(strong);
    } else if (match[7]) {
      const del = doc.createElement('del');
      del.textContent = match[8];
      parent.appendChild(del);
    } else if (match[9]) {
      const em = doc.createElement('em');
      em.textContent = match[10];
      parent.appendChild(em);
    }

    lastIndex = INLINE_RE.lastIndex;
  }

  if (lastIndex < text.length) {
    appendTextWithBreaks(parent, text.slice(lastIndex), doc);
  }
}

function appendTextWithBreaks(parent, segment, doc) {
  const parts = segment.split('\n');
  parts.forEach((part, idx) => {
    if (part) parent.appendChild(doc.createTextNode(part));
    if (idx < parts.length - 1) parent.appendChild(doc.createElement('br'));
  });
}
