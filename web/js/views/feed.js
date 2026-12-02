import { api } from '../api.js';
import { h, clear, seg, select, pageHead, skeleton, errorState, state, fmtInt, fieldDot, KIND_NAMES, relTime } from '../ui.js';
import { itemCard, moreButton } from '../components.js';

export const FIELDS = [['', 'All fields'], ['ai', 'AI', fieldDot('ai')], ['math', 'Math', fieldDot('math')], ['physics', 'Physics', fieldDot('physics')]];
const PERIODS = [['', 'Any time'], ['day', '24 h'], ['week', '7 days'], ['month', '30 days']];

export async function render(root, route, ctx) {
  const p = { view: 'top', period: '', field: '', kind: '', tag: '', ...route.params };
  const set = (k, v) => ctx.setParams('feed', { ...p, [k]: v });
  const listEl = h('div', { class: 'list' });
  const railEl = h('aside', { class: 'rail' });
  const countEl = h('p', { class: 'count-line' });
  const moreEl = h('div');
  const sub = p.view === 'new'
    ? 'Newest first, by publication date.'
    : 'Ranked by predicted impact without upvotes: a LightGBM model for papers, signal formulas for repos, models and posts.';
  root.append(
    pageHead(p.view === 'new' ? 'New' : 'Top', sub),
    h('div', { class: 'controls' },
      seg([['top', 'Top'], ['new', 'New']], p.view, (v) => set('view', v), 'Order'),
      seg(FIELDS, p.field, (v) => set('field', v), 'Field'),
      seg(PERIODS, p.period, (v) => set('period', v), 'Period'),
      select([['', 'All kinds'], ...Object.entries(KIND_NAMES)], p.kind, (v) => set('kind', v), 'Kind'),
      p.tag && h('button', { type: 'button', class: ['chip', 'on'], onclick: () => set('tag', ''), title: 'Remove tag filter' }, p.tag, ' ✕')),
    h('div', { class: 'with-rail' }, h('div', null, countEl, listEl, moreEl), railEl));
  listEl.append(skeleton(6));

  let offset = 0;
  let ref = null;
  const load = async () => {
    const d = await api.get('feed', { ...p, offset, limit: 30 });
    if (!ctx.isCurrent()) return;
    if (offset === 0) {
      clear(listEl);
      ref = d.ref_time;
      countEl.textContent = `${fmtInt(d.total)} entries` + (d.hidden ? ` · ${d.hidden} hidden by you` : '') +
        (ref ? ` · data as of ${relTime(ref)}` : '');
      renderRail(railEl, d, p, set);
      if (!d.items.length) {
        listEl.append(state({
          icon: '∅', small: true, title: 'Nothing matches these filters',
          text: p.period === 'day' ? 'No entries in the last 24 hours of the snapshot. Try 7 days or any time.' : 'Try another field, kind or period, or remove the tag filter.',
          actions: [h('button', { class: 'ghost', type: 'button', onclick: () => ctx.setParams('feed', { view: p.view }) }, 'Reset filters')],
        }));
      }
    }
    d.items.forEach((it, i) => listEl.append(itemCard(it, { rank: p.view === 'top' ? offset + i + 1 : 0, tag: p.tag, onTag: (t) => set('tag', t) })));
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

function renderRail(rail, d, p, set) {
  clear(rail);
  if (d.tags && d.tags.length) {
    rail.append(h('section', null, h('h3', null, 'Tags'),
      h('div', { class: 'chips' }, d.tags.map((t) => h('button', {
        type: 'button', class: ['chip', p.tag === t.tag && 'on'], onclick: () => set('tag', p.tag === t.tag ? '' : t.tag),
      }, t.tag, h('span', { class: 'n' }, t.count))))));
  }
  const kinds = Object.entries(d.kinds || {}).sort((a, b) => b[1] - a[1]);
  if (kinds.length) {
    rail.append(h('section', null, h('h3', null, 'Kinds'),
      h('div', { class: 'chips' }, kinds.map(([k, n]) => h('button', {
        type: 'button', class: ['chip', p.kind === k && 'on'], onclick: () => set('kind', p.kind === k ? '' : k),
      }, KIND_NAMES[k] || k, h('span', { class: 'n' }, n))))));
  }
  rail.append(h('section', null, h('h3', null, 'How “Top” works'),
    h('p', { class: 'hint' }, 'Each entry gets an impact percentile within its kind and field over the last 30 days (“top 3%”). ' +
      'Top = that percentile with a 3-day half-life; with a period selected, entries are ordered by percentile inside the period. ' +
      'Star (s) or hide (h) entries to train “For you” – it stays on this machine.')));
}
