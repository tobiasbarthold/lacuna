import { api } from '../api.js';
import { h, clear, pageHead, skeleton, errorState, state } from '../ui.js';
import { itemCard, problemCard } from '../components.js';

export async function render(root, route, ctx) {
  const q = (route.params.q || '').trim();
  const input = h('input', { type: 'text', value: q, placeholder: 'e.g. twin primes, Yang–Mills mass gap, sparse attention', 'aria-label': 'Search query' });
  const form = h('form', { class: 'big-search' }, input, h('button', { class: 'primary', type: 'submit' }, 'Search'));
  form.addEventListener('submit', (e) => { e.preventDefault(); ctx.setParams('search', { q: input.value.trim() }); });
  root.append(pageHead('Search', 'Keyword search (full text) over feed entries and open problems, plus search by meaning with the local embedding model.'), form);
  if (!q) {
    root.append(state({
      icon: '⌕', small: true, title: 'Search papers and open problems',
      text: 'Keyword matches use SQLite full-text search; “by meaning” embeds your query on this machine and finds similar statements even without shared words.',
      actions: ['Collatz', 'Riemann hypothesis', 'diffusion models', 'quantum error correction'].map((x) =>
        h('button', { class: 'chip', type: 'button', onclick: () => ctx.setParams('search', { q: x }) }, x)),
    }));
    setTimeout(() => input.focus(), 0);
    return;
  }
  const body = h('div', null, skeleton(4));
  root.append(body);
  let d;
  try {
    d = await api.get('search', { q });
  } catch (e) {
    clear(body).append(errorState(e, () => render(clear(root), route, ctx)));
    return;
  }
  if (!ctx.isCurrent()) return;
  clear(body);
  const sem = d.semantic || { items: [], problems: [] };
  const total = d.items.length + d.problems.length + sem.items.length + sem.problems.length;
  if (!total) {
    body.append(state({
      icon: '∅', small: true, title: `No results for “${q}”`,
      text: sem.error ? `Keyword search found nothing, and search by meaning is unavailable: ${sem.error}` :
        'Nothing matches the words, and nothing is close in meaning (cosine ≥ 0.5). Try fewer or more general words, or describe the idea on “Idea → problems”.',
      actions: [h('a', { class: 'btn', href: '#/idea?q=' + encodeURIComponent(q) }, 'Try Idea → problems')],
    }));
    return;
  }
  const col = (title, hint, els, empty) => h('section', { class: 'results-col' },
    h('div', { class: 'section-title' }, h('h3', null, title), h('span', { class: 'hint' }, hint)),
    els.length ? els : h('p', { class: 'hint' }, empty));
  body.append(h('div', { class: 'results-grid' },
    h('div', { class: 'stack' },
      col('Open problems – keyword', `${d.problems.length}`, d.problems.map((p) => problemCard(p)), 'No keyword match among the problems.'),
      col('Open problems – by meaning', sem.error ? 'unavailable' : `${sem.problems.length}`,
        sem.problems.map((p) => problemCard(p, { match: true })), sem.error ? `Unavailable: ${sem.error}` : 'Nothing close in meaning (cosine ≥ 0.5).')),
    h('div', { class: 'stack' },
      col('Feed – keyword', `${d.items.length}`, d.items.map((it) => itemCard(it)), 'No keyword match in the feed.'),
      col('Feed – by meaning', sem.error ? 'unavailable' : `${sem.items.length}`, sem.items.map((it) => itemCard(it)),
        sem.error ? `Unavailable: ${sem.error}` : 'Nothing close in meaning.'))));
}
