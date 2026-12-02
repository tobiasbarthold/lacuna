// DOM helpers, formatting and shared components. Untrusted text is only ever set via textContent.

export function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  setAttrs(el, attrs);
  append(el, children);
  return el;
}

const SVGNS = 'http://www.w3.org/2000/svg';
export function svg(tag, attrs, ...children) {
  const el = document.createElementNS(SVGNS, tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, String(v));
  }
  append(el, children);
  return el;
}

function setAttrs(el, attrs) {
  if (!attrs) return;
  for (const [k, v] of Object.entries(attrs)) {
    if (v == null || v === false) continue;
    if (k === 'class') el.className = Array.isArray(v) ? v.filter(Boolean).join(' ') : v;
    else if (k === 'style') Object.assign(el.style, v);
    else if (k === 'dataset') Object.assign(el.dataset, v);
    else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'text') el.textContent = v;
    else if (v === true) el.setAttribute(k, '');
    else el.setAttribute(k, String(v));
  }
}

function append(el, children) {
  for (const c of children.flat(Infinity)) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
}

export function clear(el) { while (el.firstChild) el.firstChild.remove(); return el; }

// --- formatting ---

const FIELD_NAMES = { ai: 'AI', math: 'Mathematics', physics: 'Physics' };
export const fieldName = (f) => FIELD_NAMES[f] || f || 'Other';
export const KIND_NAMES = { paper: 'Paper', repo: 'Repo', model: 'Model', post: 'Discussion', article: 'Article', question: 'Question' };
export const SOURCE_NAMES = {
  lefttosolve: 'lefttosolve', 'formal-conjectures': 'Formal Conjectures', erdosproblems: 'Erdős Problems',
  wikipedia: 'Wikipedia', 'paper-questions': 'Paper questions', opg: 'Open Problem Garden',
  arxiv: 'arXiv', 'hf-papers': 'HF Daily Papers', 'hf-models': 'HF Models', hn: 'Hacker News', github: 'GitHub',
  'github-trending': 'GitHub Trending', quanta: 'Quanta', mathoverflow: 'MathOverflow', inspire: 'INSPIRE-HEP', labs: 'AI labs',
};
export const sourceName = (s) => SOURCE_NAMES[s] || s;

export function fieldDot(f) { return h('span', { class: ['dot', f] }); }
export function fieldLabel(f) { return h('span', { class: 'field-label' }, fieldDot(f), fieldName(f)); }

export function relTime(iso, ref) {
  if (!iso) return '';
  const t = new Date(iso).getTime();
  const now = ref ? new Date(ref).getTime() : Date.now();
  const d = (now - t) / 1000;
  if (d < -3600) return fmtDate(iso);
  if (d < 3600) return `${Math.max(1, Math.round(d / 60))} min ago`;
  if (d < 86400) return `${Math.round(d / 3600)} h ago`;
  if (d < 86400 * 14) return `${Math.round(d / 86400)} d ago`;
  return fmtDate(iso);
}
export function fmtDate(iso) {
  if (!iso) return '';
  return new Date(iso).toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric' });
}
export const fmtInt = (n) => (n == null ? '–' : Number(n).toLocaleString('en-US'));

// impactLabel turns the within-kind × field percentile into "top 3 %" / "p62".
export function impactLabel(impact) {
  if (!impact) return null;
  if (impact >= 0.9) return `top ${Math.max(1, Math.round((1 - impact) * 100))}%`;
  return `p${Math.round(impact * 100)}`;
}

export function bar(v, max = 1) {
  const pct = Math.max(0, Math.min(1, (v || 0) / max)) * 100;
  return h('span', { class: 'bar' }, h('i', { style: { width: pct.toFixed(1) + '%' } }));
}

export function statusBadge(s) { return h('span', { class: ['badge', 'status-' + s] }, s || 'unknown'); }

export function strengthBadge(m) {
  if (!m) return null;
  const text = { strong: 'strong match', match: 'match', weak: 'weak – probably unrelated' }[m.strength] || m.strength;
  return h('span', { class: ['badge', m.strength], title: `cosine similarity ${m.score.toFixed(3)}` }, text);
}

// --- states ---

export function state({ icon = '◌', title, text, code, actions, kind = '', small = false }) {
  return h('div', { class: ['state', kind, small && 'small'] },
    h('div', { class: 'state-ico' }, icon),
    h('h2', null, title),
    text && h('p', null, text),
    code && h('pre', null, code),
    actions && h('div', { class: 'row' }, actions));
}

export function skeleton(n = 5) {
  return h('div', { class: 'list' }, Array.from({ length: n }, () => h('div', { class: 'skeleton' })));
}

// errorState renders an API error: no data (run lacuna update), offline (server gone) or other.
export function errorState(err, retry) {
  const retryBtn = retry && h('button', { class: 'ghost', type: 'button', onclick: retry }, 'Try again');
  if (err && err.code === 'no_data') {
    return state({
      icon: '⇣', title: 'No data yet',
      text: 'Lacuna needs a data snapshot before it can show the feed and the open-problem catalog. Download the latest one (about a minute), then reload this page:',
      code: 'lacuna update\n\n# or build the data yourself (slow, uses the network):\nlacuna crawl && lacuna link && lacuna rank',
      actions: [h('button', { class: 'primary', type: 'button', onclick: () => location.reload() }, 'Reload')],
    });
  }
  if (err && err.offline) {
    return state({
      icon: '⚡', kind: 'offline', title: 'Can’t reach Lacuna',
      text: 'The local Lacuna server is not responding. It probably stopped – start it again in a terminal:',
      code: 'lacuna serve', actions: [retryBtn],
    });
  }
  return state({
    icon: '!', kind: 'error', title: 'Something went wrong',
    text: (err && err.message) || 'The request failed.', actions: [retryBtn],
  });
}

let toastTimer;
export function toast(msg) {
  const el = document.getElementById('toast');
  el.textContent = msg;
  el.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { el.hidden = true; }, 2200);
}

export function pageHead(title, sub, right) {
  return h('div', { class: 'page-head' },
    h('div', null, h('h1', null, title), sub && h('p', { class: 'sub' }, sub)),
    right && h('div', { class: 'row' }, right));
}

// seg renders a segmented control; onPick(value).
export function seg(options, value, onPick, label) {
  return h('div', { class: 'seg', role: 'group', 'aria-label': label || '' },
    options.map(([v, text, extra]) => h('button', {
      type: 'button', class: v === value ? 'on' : '', onclick: () => onPick(v), 'aria-pressed': v === value ? 'true' : 'false',
    }, extra, text)));
}

export function select(options, value, onPick, label) {
  const el = h('select', { 'aria-label': label || '', onchange: (e) => onPick(e.target.value) },
    options.map(([v, text]) => h('option', { value: v, selected: v === value }, text)));
  return el;
}

export function enc(id) { return encodeURIComponent(id); }
