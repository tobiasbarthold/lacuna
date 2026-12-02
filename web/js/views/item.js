import { tex } from '../tex.js';
import { api } from '../api.js';
import { h, clear, enc, skeleton, errorState, fieldLabel, fmtDate, impactLabel, sourceName, KIND_NAMES, statusBadge, toast } from '../ui.js';
import { watchButton } from '../components.js';
import { voteWidget, contributeRow } from '../contrib.js';

const SIGNAL_NAMES = {
  hn_points: 'HN points', hn_comments: 'HN comments', gh_stars: 'GitHub stars', gh_forks: 'forks', gh_star_velocity: 'stars / day',
  gh_stars_today: 'stars today', hf_likes: 'HF likes', hf_downloads: 'HF downloads', hf_upvotes: 'HF upvotes', hf_trending: 'HF trending',
  mo_score: 'MO score', mo_views: 'MO views', mo_answers: 'MO answers', citations: 'citations',
};

export async function render(root, route, ctx) {
  root.classList.add('narrow');
  root.append(skeleton(3));
  let d;
  try {
    d = await api.get('item', { id: route.arg });
  } catch (e) {
    clear(root).append(e.status === 404
      ? errorState({ message: `No feed entry with id “${route.arg}” in this snapshot.` })
      : errorState(e, () => render(clear(root), route, ctx)));
    return;
  }
  if (!ctx.isCurrent()) return;
  const it = d.item;
  clear(root);
  let fb = it.feedback || '';
  const star = h('button', { type: 'button', class: 'ghost' });
  const hide = h('button', { type: 'button', class: 'ghost' });
  const paint = () => {
    star.textContent = fb === 'star' ? '★ Starred' : '☆ Star';
    hide.textContent = fb === 'hide' ? '⊘ Hidden' : '⊘ Hide';
  };
  const setFb = async (a) => {
    const next = fb === a ? '' : a;
    try { await api.post('feedback', { kind: 'item', id: it.id, action: next }); fb = next; paint(); toast(next ? `Marked: ${next}` : 'Mark removed'); } catch (e) { toast(e.message); }
  };
  star.addEventListener('click', () => setFb('star'));
  hide.addEventListener('click', () => setFb('hide'));
  paint();

  const signals = Object.entries(it.signals || {}).filter(([, v]) => v);
  const authors = d.authors || [];
  root.append(
    h('div', { class: 'detail-head' },
      h('div', { class: 'crumbs' }, h('a', { href: '#/feed' }, 'Feed'), h('span', null, '›'), h('span', null, KIND_NAMES[it.kind] || it.kind)),
      h('h1', null, tex(it.title || it.id)),
      h('div', { class: 'meta' },
        h('span', { class: 'badge' }, KIND_NAMES[it.kind] || it.kind),
        it.field && fieldLabel(it.field),
        it.date && h('span', null, fmtDate(it.date)),
        (it.sources || []).length > 0 && h('span', null, 'via ' + it.sources.map(sourceName).join(', ')),
        impactLabel(it.impact) && h('span', { class: ['impact', it.impact >= 0.9 && 'hot'] }, impactLabel(it.impact) + ' impact')),
      h('div', { class: 'row' },
        it.url && h('a', { class: 'btn', href: it.url, target: '_blank', rel: 'noopener noreferrer' }, 'Open source ↗'),
        star, hide, h('span', { class: 'spacer' }), voteWidget('item', it.id, it.votes, d.my_vote))),
    h('div', { class: 'stack' },
      authors.length > 0 && h('p', { class: 'hint' }, authors.slice(0, 20).join(', ') + (authors.length > 20 ? ` and ${authors.length - 20} more` : '')),
      it.summary && h('div', { class: 'panel' }, h('h3', null, 'Summary'), h('p', { class: 'statement' }, tex(it.summary))),
      h('div', { class: 'panel' },
        h('div', { class: 'section-title' }, h('h3', null, 'Linked open problems'), h('span', { class: 'hint' }, `${d.problems.length}`)),
        d.problems.length
          ? h('div', { class: 'mini-list' }, d.problems.map((l) => problemRow(l)))
          : h('p', { class: 'hint' }, 'No open problem in the catalog is close to this entry (cosine ≥ 0.65) or cites it.'),
        it.kind === 'paper' && contributeRow([['Link this paper to a problem', 'paper-link',
          { paper: it.url || it.id, paper_title: it.title, relation: 'addresses' }, 'Tell Lacuna which open problem this paper works on (GitHub issue, reviewed)']])),
      h('div', { class: 'panel' },
        h('h3', null, 'Details'),
        h('dl', { class: 'kv' },
          h('dt', null, 'ID'), h('dd', null, h('code', null, it.id)),
          (it.fields || []).length > 0 && [h('dt', null, 'Fields'), h('dd', null, it.fields.join(', '))],
          (it.tags || []).length > 0 && [h('dt', null, 'Tags'), h('dd', null, it.tags.join(', '))],
          it.license && [h('dt', null, 'License'), h('dd', null, it.license)],
          signals.length > 0 && [h('dt', null, 'Signals'), h('dd', null, signals.map(([k, v]) => `${SIGNAL_NAMES[k] || k} ${Math.round(v).toLocaleString('en-US')}`).join(' · '))],
          (d.source_refs || []).length > 0 && [h('dt', null, 'Seen at'), h('dd', null, d.source_refs.map((r, i) => [i ? ', ' : '',
            r.url ? h('a', { href: r.url, target: '_blank', rel: 'noopener noreferrer' }, sourceName(r.source)) : `${sourceName(r.source)} (${r.ref})`]))]))));
}

function problemRow(l) {
  const p = l.problem;
  const how = l.origin === 'embed'
    ? `${l.type === 'addresses' ? 'likely addresses' : 'similar'} · cos ${l.weight.toFixed(2)}`
    : `${l.type} · ${l.origin}`;
  const row = h('div', { class: ['mini-row', 'selectable'] },
    h('div', { class: 't' }, h('a', { href: '#/problem/' + enc(p.id) }, tex(p.title))),
    watchButton(p.id, p.watched),
    h('div', { class: 'm' }, statusBadge(p.status), sourceName(p.source), h('span', null, how)));
  row._open = () => { location.hash = '#/problem/' + enc(p.id); };
  return row;
}
