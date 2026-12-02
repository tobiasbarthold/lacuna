import { texPlain } from './tex.js';
// Small radial graph of a problem's neighbourhood (inline SVG, no library).
import { h, svg, enc } from './ui.js';

const W = 860, H = 400;

function trunc(s, n) { return s.length > n ? s.slice(0, n - 1) + '…' : s; }

export function graphView(g, onOpen) {
  const nodes = g.nodes || [];
  if (nodes.length <= 1) return null;
  const pos = new Map();
  const cx = W / 2, cy = H / 2;
  const d1 = nodes.filter((n) => n.depth === 1);
  const d2 = nodes.filter((n) => n.depth >= 2);
  pos.set(g.root, { x: cx, y: cy, a: 0 });
  const r1x = d2.length ? 160 : 250, r1y = d2.length ? 100 : 140;
  d1.forEach((n, i) => {
    const a = -Math.PI / 2 + (2 * Math.PI * i) / d1.length;
    pos.set(n.id, { x: cx + r1x * Math.cos(a), y: cy + r1y * Math.sin(a), a });
  });
  // depth-2 nodes fan out around their first depth-1 neighbour.
  const parentOf = new Map();
  for (const e of g.edges) {
    for (const [a, b] of [[e.src, e.dst], [e.dst, e.src]]) {
      const na = nodes.find((n) => n.id === a), nb = nodes.find((n) => n.id === b);
      if (na && nb && na.depth >= 2 && nb.depth === 1 && !parentOf.has(a)) parentOf.set(a, b);
    }
  }
  const kids = new Map();
  for (const n of d2) {
    const p = parentOf.get(n.id) || g.root;
    if (!kids.has(p)) kids.set(p, []);
    kids.get(p).push(n);
  }
  for (const [p, list] of kids) {
    const base = pos.get(p) || { a: 0 };
    list.forEach((n, i) => {
      const spread = 0.42;
      const a = base.a + (i - (list.length - 1) / 2) * spread / Math.max(1, list.length / 2);
      pos.set(n.id, { x: cx + 285 * Math.cos(a), y: cy + 172 * Math.sin(a), a });
    });
  }
  const edgeEls = g.edges.filter((e) => pos.has(e.src) && pos.has(e.dst)).map((e) => {
    const a = pos.get(e.src), b = pos.get(e.dst);
    return svg('line', { x1: a.x, y1: a.y, x2: b.x, y2: b.y, class: 'g-edge' + (e.origin !== 'embed' ? ' source' : '') },
      svg('title', null, `${e.type} (${e.origin}${e.origin === 'embed' ? ', cos ' + e.weight.toFixed(2) : ''})`));
  });
  const color = (n) => n.status === 'solved' ? 'var(--text-3)' : `var(--${(n.fields && n.fields[0]) || 'math'})`;
  const nodeEls = nodes.map((n) => {
    const p = pos.get(n.id);
    if (!p) return null;
    const root = n.id === g.root;
    const r = root ? 11 : 4.5 + Math.min(6, (n.score || 0) * 14);
    const right = Math.cos(p.a) >= -0.01;
    const above = root || n.depth === 1; // depth-2 children fan out sideways, so depth-1 labels go above
    const labelX = above ? 0 : (right ? r + 5 : -(r + 5));
    const labelY = above ? -(r + 6) : 4;
    return svg('g', {
      class: 'g-node' + (root ? ' root' : ''), transform: `translate(${p.x.toFixed(1)},${p.y.toFixed(1)})`,
      onclick: () => onOpen(n.id), role: 'link', tabindex: 0,
      onkeydown: (e) => { if (e.key === 'Enter') onOpen(n.id); },
    },
    svg('title', null, `${texPlain(n.title)} (${n.status})`),
    svg('circle', { r, fill: color(n), 'fill-opacity': n.depth >= 2 ? 0.7 : 1 }),
    svg('text', { x: labelX, y: labelY, 'text-anchor': above ? 'middle' : (right ? 'start' : 'end') }, trunc(texPlain(n.title || n.id), root ? 48 : n.depth >= 2 ? 22 : 26)));
  });
  return h('div', { class: 'graph-wrap' },
    svg('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': 'Problem graph neighbourhood' }, edgeEls, nodeEls));
}

export function graphLegend() {
  return h('div', { class: 'legend' },
    h('span', null, h('span', { class: 'dot math' }), 'Math'),
    h('span', null, h('span', { class: 'dot physics' }), 'Physics'),
    h('span', null, h('span', { class: 'dot ai' }), 'AI'),
    h('span', null, h('span', { class: 'dot' }), 'Solved'),
    h('span', null, 'Blue lines: stated by the source (variants, parts) · grey: similar statements · size: problem score'));
}

export const problemHref = (id) => '#/problem/' + enc(id);
