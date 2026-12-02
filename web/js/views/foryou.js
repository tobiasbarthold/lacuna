import { api } from '../api.js';
import { h, clear, seg, pageHead, skeleton, errorState, state, fmtInt } from '../ui.js';
import { itemCard, moreButton } from '../components.js';
import { FIELDS } from './feed.js';

export async function render(root, route, ctx) {
  const p = { field: '', ...route.params };
  const listEl = h('div', { class: 'list' });
  const countEl = h('p', { class: 'count-line' });
  const moreEl = h('div');
  root.append(
    pageHead('For you', 'The last 30 days re-ranked by what you starred and the problems you work on – computed on this machine, nothing leaves it.'),
    h('div', { class: 'controls' }, seg(FIELDS, p.field, (v) => ctx.setParams('foryou', { field: v }), 'Field')),
    countEl, listEl, moreEl);
  listEl.append(skeleton(5));
  let offset = 0;
  const load = async () => {
    const d = await api.get('foryou', { ...p, offset, limit: 30 });
    if (!ctx.isCurrent()) return;
    if (offset === 0) {
      clear(listEl);
      if (d.needs_feedback) {
        countEl.remove();
        listEl.append(state({
          icon: '★', title: 'Teach Lacuna what you care about',
          text: d.no_vectors
            ? 'Your starred entries have no embeddings in this snapshot yet. Star a few more recent entries in the feed.'
            : 'Star a few entries in the feed (☆ or s) or add problems to “Working on”. Lacuna then re-ranks the last 30 days by similarity to them, using the local embedding model. Hidden entries (h) push similar ones down.',
          actions: [h('a', { class: 'btn', href: '#/feed' }, 'Go to the feed'), h('a', { class: 'btn', href: '#/problems' }, 'Browse problems')],
        }));
        return;
      }
      countEl.textContent = `${fmtInt(d.total)} entries from the last 30 days · based on ${d.stars} starred, ${d.watched} watched, ${d.hides} hidden`;
      if (!d.items.length) listEl.append(state({ icon: '∅', small: true, title: 'Nothing left to recommend', text: 'Everything recent in this field is already starred or hidden. Try another field.' }));
    }
    d.items.forEach((it) => listEl.append(itemCard(it, { why: true })));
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
