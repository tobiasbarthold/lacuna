import { api } from '../api.js';
import { h, clear, pageHead, skeleton, errorState, state, fmtInt } from '../ui.js';
import { itemCard, problemCard } from '../components.js';

const EXAMPLES = ['Alcubierre warp drive', 'bounded gaps between primes', 'spectral gap of random regular graphs', 'length generalization in transformers', 'black hole information paradox'];

export async function render(root, route, ctx) {
  const q = (route.params.q || '').trim();
  const ta = h('textarea', { placeholder: 'Describe an idea, a technique you master or a question you care about – e.g. “negative energy densities for faster-than-light travel”.', 'aria-label': 'Your idea' });
  ta.value = q;
  const go = () => ctx.setParams('idea', { q: ta.value.trim() });
  ta.addEventListener('keydown', (e) => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); go(); } });
  const backend = ctx.status && ctx.status.expander;
  root.classList.add('narrow');
  root.append(
    pageHead('Idea → problems', 'Find the open problems your idea could attack.'),
    h('div', { class: 'idea-box' }, ta,
      h('div', { class: 'row' },
        h('span', { class: 'hint' }, backend ? `Expanded into sub-queries by ${backend}, then matched by embeddings. ` : 'Matched by embeddings on this machine (no LLM backend configured). ',
          h('a', { href: '#/settings' }, backend ? 'Change' : 'Add an LLM')),
        h('span', { class: 'spacer' }),
        h('button', { class: 'primary', type: 'button', onclick: go }, 'Find problems'))));
  if (!q) {
    root.append(h('div', { class: 'stack', style: { marginTop: '20px' } },
      h('div', { class: 'chips' }, EXAMPLES.map((x) => h('button', { class: 'chip', type: 'button', onclick: () => ctx.setParams('idea', { q: x }) }, x))),
      h('p', { class: 'hint' }, 'Results are labelled by similarity: strong (cosine ≥ 0.65), match (≥ 0.5). Below 0.5 nothing in the catalog is really about your idea – Lacuna then says so and shows the closest entries as weak, instead of an empty page.')));
    setTimeout(() => ta.focus(), 0);
    return;
  }
  const body = h('div', { class: 'stack', style: { marginTop: '22px' } }, skeleton(4));
  root.append(body);
  let d;
  try {
    d = await api.get('idea', { q });
  } catch (e) {
    clear(body).append(errorState(e, () => render(clear(root), route, ctx)));
    return;
  }
  if (!ctx.isCurrent()) return;
  clear(body);
  if (d.error) {
    body.append(state({ icon: '!', kind: 'error', small: true, title: 'Idea search is unavailable', text: d.error,
      code: 'lacuna update   # downloads the data snapshot and the embedding model' }));
    return;
  }
  const r = d.result;
  if (r.expand_error) {
    body.append(h('div', { class: 'callout warn' }, h('span', { class: 'ico' }, '!'),
      h('div', null, h('b', null, 'The LLM backend failed – fell back to embeddings only. '), r.expand_error)));
  }
  if (r.queries && r.queries.length > 1) {
    body.append(h('div', { class: 'callout info' }, h('span', { class: 'ico' }, '→'),
      h('div', null, h('b', null, `Searched ${r.queries.length} queries (${r.expander}): `), r.queries.slice(1).join(' · '))));
  }
  if (d.matches.length) {
    body.append(h('div', { class: 'section-title' }, h('h3', null, `${d.matches.length} matching problems`),
      h('span', { class: 'hint' }, `best cosine ${r.best.toFixed(2)} · ${fmtInt(r.indexed)} problems searched`)));
    body.append(h('div', { class: 'list' }, d.matches.map((p) => problemCard(p, { match: true }))));
  } else {
    body.append(h('div', { class: 'callout warn' }, h('span', { class: 'ico' }, '∅'),
      h('div', null, h('b', null, 'No open problem in the catalog is about this idea. '),
        `The best similarity is ${r.best.toFixed(2)}, below the 0.5 threshold where matches start to mean something. `,
        'The entries below are the closest ones and are probably unrelated. Try describing the underlying mathematics or physics (e.g. “negative energy density”, “exotic matter”), or add the problem to the catalog via a GitHub issue.')));
  }
  if (d.weak.length) {
    body.append(h('div', { class: 'section-title' }, h('h3', null, d.matches.length ? 'Weaker candidates' : 'Closest entries (weak)'),
      h('span', { class: 'hint' }, 'cosine < 0.5 – probably unrelated')));
    body.append(h('div', { class: ['list', 'weak-list'] }, d.weak.map((p) => problemCard(p, { match: true }))));
  }
  if (d.papers.length) {
    body.append(h('div', { class: 'section-title' }, h('h3', null, 'Recent papers close to the idea'), h('span', { class: 'hint' }, `${d.papers.length}`)));
    body.append(h('div', { class: 'list' }, d.papers.map((it) => itemCard(it))));
  }
}
