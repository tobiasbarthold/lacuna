import { api } from '../api.js';
import { h, clear, seg, select, pageHead, skeleton, errorState, state, fmtInt, sourceName } from '../ui.js';
import { problemCard, moreButton } from '../components.js';
import { FIELDS } from './feed.js';
import { contributeDialog } from '../contrib.js';

export const SORTS = [
  ['score', 'Overall score', 'Weighted: 0.35 fame + 0.25 momentum + 0.20 centrality + 0.20 tractability.'],
  ['fame', 'Fame', 'Wikipedia pageviews, citations of the stating source and prize money.'],
  ['momentum', 'Momentum', 'Papers linked to the problem in the last 90 days.'],
  ['centrality', 'Centrality', 'PageRank in the problem graph – problems many others connect to.'],
  ['tractability', 'Tractability', 'Lean statement available, partial results, stated difficulty.'],
  ['prize', 'Prize', 'Problems with prize money, largest first.'],
  ['views', 'Most viewed', 'Wikipedia pageviews over the last 30 days.'],
  ['newest', 'Newest', 'Most recently added to the catalog.'],
];
const STATUSES = [['unsolved', 'Unsolved'], ['open', 'Open'], ['partial', 'Partial results'], ['solved', 'Solved'], ['any', 'Any status']];

export async function render(root, route, ctx) {
  if (route.params.contribute === 'new-problem') setTimeout(() => contributeDialog('new-problem'), 300);
  const p = { sort: 'score', field: '', source: '', status: 'unsolved', lean: '', ...route.params };
  const set = (k, v) => ctx.setParams('problems', { ...p, [k]: v });
  const sortInfo = SORTS.find((s) => s[0] === p.sort) || SORTS[0];
  const listEl = h('div', { class: 'list' });
  const railEl = h('aside', { class: 'rail' });
  const countEl = h('p', { class: 'count-line' });
  const moreEl = h('div');
  const sourceSel = h('span');
  root.append(
    pageHead('Open problems', 'The catalog of open problems in AI, mathematics and physics, linked to new papers and to each other.',
      h('button', { class: 'ghost', type: 'button', title: 'Propose a problem the catalog is missing (GitHub issue, reviewed by a maintainer)',
        onclick: () => contributeDialog('new-problem') }, '+ Propose a problem')),
    h('div', { class: 'controls' },
      h('span', { class: 'label' }, 'Sort'),
      select(SORTS.map(([v, t]) => [v, t]), p.sort, (v) => set('sort', v), 'Sort'),
      seg(FIELDS, p.field, (v) => set('field', v), 'Field'),
      select(STATUSES, p.status, (v) => set('status', v), 'Status'),
      sourceSel,
      h('label', { class: 'chip' + (p.lean ? ' on' : ''), title: 'Only problems with a formal Lean statement' },
        h('input', { type: 'checkbox', checked: !!p.lean, onchange: (e) => set('lean', e.target.checked ? '1' : ''), style: { margin: '0' } }), 'Lean statement')),
    h('div', { class: 'with-rail' }, h('div', null, countEl, listEl, moreEl), railEl));
  listEl.append(skeleton(6));
  let offset = 0;
  const load = async () => {
    const d = await api.get('problems', { ...p, offset, limit: 40 });
    if (!ctx.isCurrent()) return;
    if (offset === 0) {
      clear(listEl);
      countEl.textContent = `${fmtInt(d.total)} problems · sorted by ${sortInfo[1].toLowerCase()}`;
      const sources = Object.entries(d.counts.source || {}).sort((a, b) => b[1] - a[1]);
      sourceSel.replaceWith(select([['', 'All sources'], ...sources.map(([s, n]) => [s, `${sourceName(s)} (${fmtInt(n)})`])], p.source, (v) => set('source', v), 'Source'));
      renderRail(railEl, d, sortInfo);
      if (!d.problems.length) {
        listEl.append(state({
          icon: '∅', small: true, title: 'No problems match',
          text: p.sort === 'prize' ? 'No problem with prize money matches these filters.' : 'Try another field, source or status.',
          actions: [h('button', { class: 'ghost', type: 'button', onclick: () => ctx.setParams('problems', { sort: p.sort }) }, 'Reset filters')],
        }));
      }
    }
    d.problems.forEach((pr, i) => listEl.append(problemCard(pr, { rank: offset + i + 1, sort: p.sort })));
    offset = d.next_offset;
    clear(moreEl);
    if (offset > 0) moreEl.append(moreButton(load));
  };
  try {
    await load();
  } catch (e) {
    clear(root).append(errorState(e, () => render(clear(root), route, ctx)));
  }
}

function renderRail(rail, d, sortInfo) {
  clear(rail);
  rail.append(h('section', null, h('h3', null, sortInfo[1]), h('p', { class: 'hint' }, sortInfo[2])));
  const st = d.counts.status || {};
  const fields = d.counts.field || {};
  rail.append(h('section', null, h('h3', null, 'Catalog'),
    h('dl', { class: 'kv' },
      ['open', 'partial', 'solved', 'unknown'].filter((s) => st[s]).map((s) => [h('dt', null, s), h('dd', null, fmtInt(st[s]))]),
      ['ai', 'math', 'physics'].filter((f) => fields[f]).map((f) => [h('dt', null, { ai: 'AI', math: 'Math', physics: 'Physics' }[f]), h('dd', null, fmtInt(fields[f]))]))));
  rail.append(h('section', null, h('h3', null, 'Tip'),
    h('p', { class: 'hint' }, 'Press w on a selected problem (j / k) to add it to “Working on”: Lacuna then highlights new papers on it and can export a context pack for your agents.')));
}
