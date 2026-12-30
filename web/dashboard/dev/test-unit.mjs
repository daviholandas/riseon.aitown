#!/usr/bin/env node
// Fast unit tests for formatting, URL sanitization, and safe Markdown rendering.

import test from 'node:test';
import assert from 'node:assert/strict';
import {
  NO_DATA,
  OWNER_ACTION_LABELS,
  eventText,
  formatHours,
  formatInt,
  formatNullable,
  formatPercent,
  isRemoved,
  needsMoveConfirmation,
  safeHttpsUrl,
} from '../js/format.js';
import { renderSafeMarkdown } from '../js/markdown.js';
import { renderMetricsView } from '../js/views/metrics.js';
import { renderDetailView } from '../js/views/detail.js';

test('safeHttpsUrl allows only valid https URLs', () => {
  assert.equal(safeHttpsUrl('https://github.com/octo-org/example/pull/1'), 'https://github.com/octo-org/example/pull/1');
  assert.equal(safeHttpsUrl('  https://example.com/a?b=1  '), 'https://example.com/a?b=1');
  assert.equal(safeHttpsUrl('http://example.com'), null);
  assert.equal(safeHttpsUrl('javascript:alert(1)'), null);
  assert.equal(safeHttpsUrl('JAVASCRIPT:alert(1)'), null);
  assert.equal(safeHttpsUrl('data:text/html,<script>alert(1)</script>'), null);
  assert.equal(safeHttpsUrl('vbscript:msgbox(1)'), null);
  assert.equal(safeHttpsUrl('//example.com/proto-relative'), null);
  assert.equal(safeHttpsUrl(''), null);
  assert.equal(safeHttpsUrl(null), null);
});

test('null values always render as "sem dados", never as 0', () => {
  assert.equal(formatNullable(null), NO_DATA);
  assert.equal(formatNullable(undefined), NO_DATA);
  assert.equal(formatNullable(''), NO_DATA);
  assert.equal(formatPercent(null), NO_DATA);
  assert.equal(formatHours(null), NO_DATA);
  assert.equal(formatInt(null), NO_DATA);
  assert.equal(formatInt(0), '0');
  assert.match(formatPercent(78.6), /78,6%/);
});

test('needsMoveConfirmation flags work-releasing and sensitive moves', () => {
  assert.equal(needsMoveConfirmation({ sensitive: false }, 'ready'), true);
  assert.equal(needsMoveConfirmation({ sensitive: false }, 'in-progress'), true);
  assert.equal(needsMoveConfirmation({ sensitive: false }, 'refining'), true);
  assert.equal(needsMoveConfirmation({ sensitive: true }, 'backlog'), true);
  assert.equal(needsMoveConfirmation({ sensitive: false }, 'backlog'), false);
});

test('accept_history has its own owner action label', () => {
  assert.equal(OWNER_ACTION_LABELS.accept_history, 'Aceitar histórico');
  assert.equal(OWNER_ACTION_LABELS.unblock, 'Desbloquear');
});

test('isRemoved only trusts an explicit removed flag', () => {
  assert.equal(isRemoved({ removed: true }), true);
  assert.equal(isRemoved({ removed: false }), false);
  assert.equal(isRemoved({}), false);
  assert.equal(isRemoved(null), false);
});

test('eventText renders the raw ids the dispatcher sends in pt-BR', () => {
  assert.equal(eventText({ kind: 'moved', text: 'in-progress' }), 'Movido para Em desenvolvimento.');
  assert.equal(eventText({ kind: 'run_started', text: 'engineer' }), 'Engineer iniciou a execução.');
  assert.equal(eventText({ kind: 'run_finished', text: 'engineer · failed' }), 'Engineer: Falhou.');
  assert.equal(eventText({ kind: 'comment', text: 'Item bloqueado.' }), 'Item bloqueado.');
  assert.equal(eventText({ kind: 'run_finished', text: 'unknown · weird' }), 'unknown · weird');
  assert.equal(eventText({ kind: 'comment', text: '' }), NO_DATA);
  assert.equal(eventText(null), NO_DATA);
});

// Minimal fake DOM to test renderSafeMarkdown in Node without external libs
function makeFakeDoc() {
  class FakeNode {
    constructor(tag) {
      this.tagName = tag;
      this.children = [];
      this.className = '';
      this.textContent = '';
      this.href = '';
      this.target = '';
      this.rel = '';
    }
    appendChild(child) {
      this.children.push(child);
      return child;
    }
  }
  return {
    createDocumentFragment: () => new FakeNode('#fragment'),
    createElement: (tag) => new FakeNode(tag),
    createTextNode: (text) => {
      const n = new FakeNode('#text');
      n.textContent = text;
      return n;
    },
  };
}

function collectNodes(node, out = []) {
  out.push(node);
  for (const ch of node.children) collectNodes(ch, out);
  return out;
}

test('renderSafeMarkdown blocks raw HTML and non-https links', () => {
  const doc = makeFakeDoc();
  const md = [
    '# Heading <script>alert(1)</script>',
    '- [bad js](javascript:alert(1))',
    '- [bad http](http://example.com)',
    '- [good https](https://example.com/ok)',
    '<img src=x onerror=alert(1)>',
  ].join('\n');

  const frag = renderSafeMarkdown(md, doc);
  const all = collectNodes(frag);

  assert.equal(all.some((n) => n.tagName === 'script' || n.tagName === 'img'), false);
  const anchors = all.filter((n) => n.tagName === 'a');
  assert.equal(anchors.length, 1);
  assert.equal(anchors[0].href, 'https://example.com/ok');
  assert.equal(anchors[0].rel, 'noopener noreferrer');
  assert.equal(anchors[0].target, '_blank');

  const blocked = all.filter((n) => n.className === 'md-blocked-link');
  assert.equal(blocked.length, 2);
});

function makeViewDoc() {
  class FakeNode {
    constructor(tag) {
      this.tagName = tag;
      this.children = [];
      this.className = '';
      this.textContent = '';
      this.attrs = {};
      this.dataset = {};
    }
    setAttribute(k, v) { this.attrs[k] = v; }
    addEventListener() {}
    appendChild(child) {
      this.children.push(child);
      return child;
    }
  }
  return {
    createDocumentFragment: () => new FakeNode('#fragment'),
    createElement: (tag) => new FakeNode(tag),
    createElementNS: (_ns, tag) => new FakeNode(tag),
    createTextNode: (text) => {
      const n = new FakeNode('#text');
      n.textContent = text;
      return n;
    },
  };
}

function nodeText(node) {
  return (node.textContent || '') + node.children.map(nodeText).join('');
}

function withFakeDoc(fn) {
  const prev = globalThis.document;
  globalThis.document = makeViewDoc();
  try {
    return fn();
  } finally {
    if (prev === undefined) delete globalThis.document;
    else globalThis.document = prev;
  }
}

test('renderMetricsView distinguishes online, offline, and unknown node.up states', () => {
  const state = {
    metrics: {
      loading: false,
      error: null,
      data: {
        window_days: 30,
        operations: {},
        nodes: [
          { name: 'node-up', up: true },
          { name: 'node-down', up: false },
          { name: 'node-null', up: null },
          { name: 'node-undef' },
        ],
      },
    },
  };
  const root = withFakeDoc(() => renderMetricsView(state, { loadMetrics() {} }));
  const cards = collectNodes(root).filter((n) => n.tagName === 'article');
  assert.equal(cards.length, 4);

  const badgeOf = (card) => collectNodes(card).find((n) => n.className.startsWith('badge'));
  assert.equal(badgeOf(cards[0]).className, 'badge badge-good');
  assert.match(nodeText(badgeOf(cards[0])), /Online/);
  assert.equal(badgeOf(cards[1]).className, 'badge badge-crit');
  assert.match(nodeText(badgeOf(cards[1])), /Fora do ar/);
  assert.equal(badgeOf(cards[2]).className, 'badge');
  assert.equal(nodeText(badgeOf(cards[2])), NO_DATA);
  assert.equal(badgeOf(cards[3]).className, 'badge');
  assert.equal(nodeText(badgeOf(cards[3])), NO_DATA);
});

test('renderDetailView uses latest run fallback and enables retry on stopped and stop on queued', () => {
  const render = (item) =>
    withFakeDoc(() =>
      renderDetailView(
        { detail: { loading: false, error: null, data: item }, route: { repo: item.repo, number: item.number } },
        { navigate() {}, openItem() {}, moveItem() {}, acceptHistory() {}, retryItem() {}, stopItem() {} },
      ),
    );
  const buttons = (root) => collectNodes(root).filter((n) => n.tagName === 'button').map((b) => nodeText(b));
  const base = { repo: 'octo-org/example', number: 42, title: 'Fix', stage: 'in-progress', blocked: false, allowed_moves: [] };

  const stoppedRoot = render({
    ...base,
    runs: [
      { id: '1', role: 'engineer', attempt: 1, state: 'failed', summary: 'old summary' },
      { id: '2', role: 'engineer', attempt: 2, state: 'stopped', summary: 'latest summary' },
    ],
  });
  const claim = collectNodes(stoppedRoot).find((n) => n.className.includes('vs-card-claim'));
  assert.match(nodeText(claim), /latest summary/);
  assert.equal(buttons(stoppedRoot).some((t) => t.includes('Tentar novamente')), true);
  assert.equal(buttons(stoppedRoot).some((t) => t.includes('Parar execução')), false);

  const queuedRoot = render({
    ...base,
    runs: [
      { id: '1', role: 'engineer', attempt: 1, state: 'failed', summary: 'old' },
      { id: '2', role: 'engineer', attempt: 2, state: 'queued', summary: 'queued summary' },
    ],
  });
  assert.equal(buttons(queuedRoot).some((t) => t.includes('Parar execução')), true);
  assert.equal(buttons(queuedRoot).some((t) => t.includes('Tentar novamente')), false);

  const removedRoot = render({
    ...base,
    removed: true,
    runs: [{ id: '1', role: 'engineer', attempt: 1, state: 'stopped', summary: 'stopped' }],
  });
  assert.equal(buttons(removedRoot).some((t) => t.includes('Tentar novamente')), false);
  assert.equal(buttons(removedRoot).some((t) => t.includes('Parar execução')), false);
});
